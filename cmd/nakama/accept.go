package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// accept 只读地把 Owner 交接包的 nakama-acceptance 索引与各回报的 nakama-evidence 证据对齐，逐项报告结果与有效性。
// 不写台账与任务目录、不执行 check、不投递。最终裁决由 Owner 作出，输出从不包含 ACCEPTED。

type snapFunc func(repo, base string, paths []string) (snapshot, error)

var (
	acceptVias    = map[string]bool{"local": true, "ci": true, "browser": true, "manual": true, "review": true}
	acceptResults = map[string]bool{"pass": true, "fail": true, "not_run": true, "blocked": true}
)

func (a *app) cmdAccept(args []string) error {
	v, help, err := a.parseArgs(args, L("用法：nakama accept --team <id> --task <task_id> [--strict]\n"), []string{"--team", "--task"}, []string{"--strict"})
	if help || err != nil {
		return err
	}
	task := first(v["--task"])
	if task == "" {
		return a.fail(L("accept 需要 --task。"))
	}
	id, err := a.resolveTeam(first(v["--team"]), "", "")
	if err != nil {
		return err
	}
	t, err := a.st.load(id)
	if err != nil {
		return a.fail("%v", err)
	}
	sub, _, err := a.taskSubdir(t, task, false)
	if err != nil {
		return err
	}
	if len(v["--strict"]) > 0 {
		return a.runAcceptStrict(sub, task, takeSnapshot, strictContext(t))
	}
	return a.runAccept(sub, task, takeSnapshot)
}

// ---- 块提取：围栏独占一行，内容按行解析 ----

type acceptLine struct {
	no   int // 文件内行号，从 1 起
	text string
}

type fencedBlock struct {
	kind   string // acceptance | evidence
	start  int
	lines  []acceptLine
	closed bool
}

func extractFenced(text string) []fencedBlock {
	src := strings.Split(text, "\n")
	var out []fencedBlock
	for i := 0; i < len(src); i++ {
		var kind string
		switch strings.TrimSpace(src[i]) {
		case "```nakama-acceptance":
			kind = "acceptance"
		case "```nakama-evidence":
			kind = "evidence"
		case "```nakama-declaration":
			kind = "declaration"
		default:
			continue
		}
		b := fencedBlock{kind: kind, start: i + 1}
		j := i + 1
		for ; j < len(src); j++ {
			if strings.TrimSpace(src[j]) == "```" {
				b.closed = true
				break
			}
			b.lines = append(b.lines, acceptLine{no: j + 1, text: src[j]})
		}
		out = append(out, b)
		i = j
	}
	return out
}

func hasAcceptBlock(text string) bool {
	for _, b := range extractFenced(text) {
		if b.kind == "acceptance" {
			return true
		}
	}
	return false
}

// ---- 索引 ----

type indexItem struct {
	ID       string
	Required bool
	Via      string
	Repo     string
	Base     string
	All      bool
	Paths    []string // 规范化（排序、去重）后的集合
	Reviewer string   // 仅 review 项：advisor|owner，缺省 advisor；其他 via 为空
	Waiver   string   // 仅 review 项：A|B|no-code，空表示无豁免
}

func (it indexItem) pathsArg() []string {
	if it.All {
		return nil
	}
	return it.Paths
}

// normalizePaths 把路径视为集合：排序、去重。
func normalizePaths(paths []string) []string {
	out := append([]string(nil), paths...)
	sort.Strings(out)
	return slices.Compact(out)
}

// optString 区分缺省（未出现，ok 且 present 为假）、字符串，以及 null 或非字符串（不 ok）。
func optString(raw json.RawMessage) (val string, present, ok bool) {
	if len(raw) == 0 {
		return "", false, true
	}
	if string(raw) == "null" || json.Unmarshal(raw, &val) != nil {
		return "", true, false
	}
	return val, true, true
}

func parseIndexBlock(b fencedBlock, file string, seen map[string]bool) ([]indexItem, []string) {
	if !b.closed {
		return nil, []string{fmt.Sprintf("%s:%d %s", file, b.start, L("块未闭合：到正文末尾没有结束 ```"))}
	}
	var items []indexItem
	var errs []string
	for _, ln := range b.lines {
		s := strings.TrimSpace(ln.text)
		if s == "" {
			continue
		}
		fail := func(reason string) { errs = append(errs, fmt.Sprintf("%s:%d %s", file, ln.no, reason)) }
		var raw struct {
			ID       *string `json:"id"`
			Required *bool   `json:"required"`
			Via      *string `json:"via"`
			Scope    *struct {
				Repo  *string         `json:"repo"`
				Base  *string         `json:"base"`
				Paths json.RawMessage `json:"paths"`
			} `json:"scope"`
			Reviewer     json.RawMessage `json:"reviewer"`
			Waiver       json.RawMessage `json:"waiver"`
			WaiverReason json.RawMessage `json:"waiver_reason"`
		}
		if err := json.Unmarshal([]byte(s), &raw); err != nil {
			fail(L("无法解析的索引行"))
			continue
		}
		switch {
		case raw.ID == nil || *raw.ID == "":
			fail(L("索引行缺少 id"))
			continue
		case raw.Required == nil:
			fail(L("索引行缺少 required"))
			continue
		case raw.Via == nil || !acceptVias[*raw.Via]:
			fail(L("索引行 via 取值非法"))
			continue
		case raw.Scope == nil || raw.Scope.Repo == nil || *raw.Scope.Repo == "" || !filepath.IsAbs(*raw.Scope.Repo):
			fail(L("索引行 scope.repo 须为绝对路径"))
			continue
		case raw.Scope.Base == nil || *raw.Scope.Base == "":
			fail(L("索引行缺少 scope.base"))
			continue
		}
		it := indexItem{ID: *raw.ID, Required: *raw.Required, Via: *raw.Via, Repo: *raw.Scope.Repo, Base: *raw.Scope.Base}
		// 缺省（未出现）与显式非法（null、非字符串）分开判定。
		reviewer, hasReviewer, revOK := optString(raw.Reviewer)
		waiver, hasWaiver, waiverOK := optString(raw.Waiver)
		waiverReason, hasWaiverReason, reasonOK := optString(raw.WaiverReason)
		if (hasReviewer || hasWaiver) && *raw.Via != "review" {
			fail(L("索引行 reviewer 与 waiver 只能用于 review 项"))
			continue
		}
		if hasReviewer && (!revOK || (reviewer != "advisor" && reviewer != "owner")) {
			fail(L("索引行 reviewer 取值非法"))
			continue
		}
		if hasWaiver {
			if !waiverOK || (waiver != "A" && waiver != "B" && waiver != "no-code") {
				fail(L("索引行 waiver 取值非法"))
				continue
			}
			if !hasWaiverReason || !reasonOK || strings.TrimSpace(waiverReason) == "" {
				fail(L("索引行带 waiver 时 waiver_reason 必须非空"))
				continue
			}
			it.Waiver = waiver
		}
		if it.Via == "review" {
			it.Reviewer = "advisor"
			if hasReviewer {
				it.Reviewer = reviewer
			}
		}
		var star string
		if json.Unmarshal(raw.Scope.Paths, &star) == nil && star == "*" {
			it.All = true
		} else {
			var list []string
			if json.Unmarshal(raw.Scope.Paths, &list) != nil || len(list) == 0 || slices.Contains(list, "") {
				fail(L("索引行 scope.paths 须为非空字符串数组或 \"*\""))
				continue
			}
			if isStar(list) {
				it.All = true
			} else {
				it.Paths = normalizePaths(list)
			}
		}
		if seen[it.ID] {
			fail(L("索引行 id 重复"))
			continue
		}
		seen[it.ID] = true
		items = append(items, it)
	}
	return items, errs
}

// ---- 证据 ----

type evidence struct {
	ID, Result, Check, Env, Via, Artifact, ArtifactSHA string
	Snapshot                                           json.RawMessage
	Line                                               int
}

func evidenceVia(env string) (string, bool) {
	via, rest, colon := strings.Cut(env, ":")
	switch via {
	case "local":
		return via, !colon
	case "ci":
		return via, colon && rest != ""
	case "browser", "manual", "review":
		return via, !colon || rest != ""
	}
	return "", false
}

func parseEvidenceBlock(b fencedBlock, file string) ([]evidence, []string) {
	if !b.closed {
		return nil, []string{fmt.Sprintf("%s:%d %s", file, b.start, L("块未闭合：到正文末尾没有结束 ```"))}
	}
	var out []evidence
	var errs []string
	for _, ln := range b.lines {
		s := strings.TrimSpace(ln.text)
		if s == "" {
			continue
		}
		fail := func(reason string) { errs = append(errs, fmt.Sprintf("%s:%d %s", file, ln.no, reason)) }
		var raw struct {
			ID          *string         `json:"id"`
			Result      *string         `json:"result"`
			Check       string          `json:"check"`
			Env         *string         `json:"env"`
			Artifact    string          `json:"artifact"`
			ArtifactSHA string          `json:"artifact_sha256"`
			Snapshot    json.RawMessage `json:"snapshot"`
		}
		if err := json.Unmarshal([]byte(s), &raw); err != nil {
			fail(L("无法解析的证据行"))
			continue
		}
		switch {
		case raw.ID == nil || *raw.ID == "":
			fail(L("证据行缺少 id"))
			continue
		case raw.Result == nil || !acceptResults[*raw.Result]:
			fail(L("证据行 result 取值非法"))
			continue
		case raw.Env == nil:
			fail(L("证据行缺少 env"))
			continue
		}
		via, ok := evidenceVia(*raw.Env)
		if !ok {
			fail(L("证据行 env 取值非法"))
			continue
		}
		out = append(out, evidence{ID: *raw.ID, Result: *raw.Result, Check: raw.Check, Env: *raw.Env, Via: via,
			Artifact: raw.Artifact, ArtifactSHA: raw.ArtifactSHA, Snapshot: raw.Snapshot, Line: ln.no})
	}
	return out, errs
}

// ---- 快照 ----

// decodeSnapshot 逐项校验快照：必需字段非空，paths 为 "*" 或非空字符串数组，untracked 每条含非空 path 与 sha256。
func decodeSnapshot(raw json.RawMessage) (snapshot, string) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return snapshot{}, L("快照不是 JSON 对象")
	}
	for _, k := range []string{"repo", "base", "head", "paths", "patch_sha256", "untracked"} {
		if _, ok := m[k]; !ok {
			return snapshot{}, fmt.Sprintf(L("快照缺少 %s"), k)
		}
	}
	var v struct {
		Repo      *string         `json:"repo"`
		Base      *string         `json:"base"`
		Head      *string         `json:"head"`
		Paths     json.RawMessage `json:"paths"`
		Patch     *string         `json:"patch_sha256"`
		Untracked *[]struct {
			Path   *string `json:"path"`
			Sha256 *string `json:"sha256"`
		} `json:"untracked"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return snapshot{}, L("快照字段类型不合法")
	}
	bad := L("快照字段为空或类型不合法")
	if v.Repo == nil || *v.Repo == "" || v.Base == nil || *v.Base == "" || v.Head == nil || *v.Head == "" || v.Patch == nil || *v.Patch == "" {
		return snapshot{}, bad
	}
	var s snapshot
	s.Repo, s.Base, s.Head, s.PatchSha = *v.Repo, *v.Base, *v.Head, *v.Patch
	var star string
	if json.Unmarshal(v.Paths, &star) == nil {
		if star != "*" {
			return snapshot{}, bad
		}
		s.Paths = "*"
	} else {
		var list []string
		if json.Unmarshal(v.Paths, &list) != nil || len(list) == 0 || slices.Contains(list, "") {
			return snapshot{}, bad
		}
		if isStar(list) {
			s.Paths = "*"
		} else {
			s.Paths = list
		}
	}
	if v.Untracked == nil {
		return snapshot{}, bad
	}
	s.Untracked = []snapFile{}
	for _, u := range *v.Untracked {
		if u.Path == nil || *u.Path == "" || u.Sha256 == nil || *u.Sha256 == "" {
			return snapshot{}, bad
		}
		s.Untracked = append(s.Untracked, snapFile{Path: *u.Path, Sha256: *u.Sha256})
	}
	return s, ""
}

// pathsKey 把快照或索引的范围归一为可比较的键：「*」或排序去重后的路径集合。
func pathsKey(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []string:
		return "list:" + strings.Join(normalizePaths(x), "\x00")
	}
	return fmt.Sprint(v)
}

func pathsMatch(raw any, it indexItem) bool {
	if it.All {
		s, ok := raw.(string)
		return ok && s == "*"
	}
	list, ok := raw.([]string)
	return ok && slices.Equal(normalizePaths(list), it.Paths)
}

// diffFields 返回两个快照身份中不同的项：解析后的 base、paths 集合、patch_sha256、untracked。head 不比较。
func diffFields(a, b snapshot) []string {
	var out []string
	if a.Base != b.Base {
		out = append(out, L("解析后的 base"))
	}
	if pathsKey(a.Paths) != pathsKey(b.Paths) {
		out = append(out, L("paths 集合"))
	}
	if a.PatchSha != b.PatchSha {
		out = append(out, "patch_sha256")
	}
	if !slices.Equal(a.Untracked, b.Untracked) {
		out = append(out, "untracked")
	}
	return out
}

// ---- 运行态：快照缓存。判定用第一次结果；判定后对每个键再取一次。 ----

type snapResult struct {
	snap snapshot
	err  error
}

// snapCacheKey 分字段比较：路径与文件名拼进同一个字符串时，普通键与还原键会撞在一起。
type snapCacheKey struct{ repo, base, paths, restore string }

type snapCall struct {
	key        snapCacheKey
	repo, base string
	paths      []string
	untracked  []string // 非空表示还原快照
}

type acceptRun struct {
	snap  snapFunc
	cache map[snapCacheKey]snapResult
	calls []snapCall
	cause snapCause // 最近一次 judge 的不匹配原因
	// 以下两项由 moved 填写。
	identityChanged, readFailed bool
}

// snapCause 是快照未匹配里仍能说明“证据本身没问题”的原因；其余为 causeOther。
type snapCause int

const (
	causeOther snapCause = iota
	causeCodeChanged
	causeUnreadable // 索引指向的代码目录或基线读不到
)

func (r *acceptRun) snapshotOf(repo, base string, paths []string) (snapshot, error) {
	key := snapCacheKey{repo: repo, base: base, paths: "*"}
	if paths != nil {
		key.paths = pathsKey(paths)
	}
	if res, ok := r.cache[key]; ok {
		return res.snap, res.err
	}
	s, err := r.snap(repo, base, paths)
	r.cache[key] = snapResult{snap: s, err: err}
	r.calls = append(r.calls, snapCall{key: key, repo: repo, base: base, paths: paths})
	return s, err
}

// restoredOf 同 snapshotOf，取还原快照；同样记入二次读取。
func (r *acceptRun) restoredOf(repo, base string, paths []string, was []snapFile) snapResult {
	names := make([]string, len(was))
	for i, f := range was {
		names[i] = f.Path
	}
	key := snapCacheKey{repo, base, pathsKey(paths), strings.Join(names, "\x00")}
	if res, ok := r.cache[key]; ok {
		return res
	}
	s, err := restoreSnapshot(repo, base, paths, names)
	res := snapResult{s, err}
	r.cache[key] = res
	r.calls = append(r.calls, snapCall{key, repo, base, paths, names})
	return res
}

// moved 对每个键再取一次快照，不在首个失败或差异处返回；返回全部原因。空结果表示未变化。
func (r *acceptRun) moved() []string {
	var out []string
	for _, c := range r.calls {
		name := c.repo + " " + pathsKey(c.paths)
		first := r.cache[c.key]
		if first.err != nil {
			r.readFailed = true
			out = append(out, fmt.Sprintf(L("首轮读取失败：%s：%v"), name, first.err))
		}
		var s snapshot
		var err error
		if c.untracked == nil {
			s, err = r.snap(c.repo, c.base, c.paths)
		} else {
			s, err = restoreSnapshot(c.repo, c.base, c.paths, c.untracked)
		}
		if err != nil {
			r.readFailed = true
			out = append(out, fmt.Sprintf(L("次轮读取失败：%s：%v"), name, err))
			continue
		}
		if first.err == nil {
			if d := diffFields(first.snap, s); len(d) > 0 {
				r.identityChanged = true
				out = append(out, fmt.Sprintf(L("身份不同：%s（%s）"), name, strings.Join(d, ", ")))
			}
		}
	}
	return out
}

// checkSnapshot 比对证据快照与当前快照（3.4 第 2 步）。
func (r *acceptRun) checkSnapshot(it indexItem, raw json.RawMessage) (string, string) {
	if raw == nil {
		return "unknown", L("快照缺失")
	}
	s, why := decodeSnapshot(raw)
	if why != "" {
		return "unknown", fmt.Sprintf(L("快照不完整：%s"), why)
	}
	si, err1 := os.Stat(s.Repo)
	ri, err2 := os.Stat(it.Repo)
	if err2 != nil {
		r.cause = causeUnreadable
	}
	if err1 != nil || err2 != nil {
		return "unknown", L("无法核对仓库")
	}
	if !os.SameFile(si, ri) {
		return "stale", L("仓库不符")
	}
	cur, err := r.snapshotOf(it.Repo, it.Base, it.pathsArg())
	if err != nil {
		r.cause = causeUnreadable
		return "unknown", fmt.Sprintf(L("重算快照失败：%v"), err)
	}
	if cur.Base != s.Base {
		return "stale", L("base 不符")
	}
	if !pathsMatch(s.Paths, it) {
		return "unknown", L("范围不符")
	}
	if cur.PatchSha == s.PatchSha && slices.Equal(cur.Untracked, s.Untracked) {
		return "match", ""
	}
	if len(s.Untracked) > 0 {
		res := r.restoredOf(it.Repo, it.Base, it.pathsArg(), s.Untracked)
		// 还原本身出错时不能说代码已变。
		if res.err != nil {
			return "unknown", fmt.Sprintf(L("重算快照失败：%v"), res.err)
		}
		if res.snap.PatchSha == s.PatchSha && slices.Equal(res.snap.Untracked, s.Untracked) {
			return "match", ""
		}
	}
	r.cause = causeCodeChanged
	return "stale", L("代码已变")
}

func artifactCheck(it indexItem, ev evidence) (string, string) {
	if ev.ArtifactSHA == "" {
		return "unknown", L("产物缺少 artifact_sha256")
	}
	p := ev.Artifact
	if !filepath.IsAbs(p) {
		p = filepath.Join(it.Repo, p)
	}
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return "unknown", L("产物不是可读的普通文件")
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return "unknown", L("产物不可读")
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != strings.ToLower(ev.ArtifactSHA) {
		return "stale", L("产物已改写")
	}
	return "", ""
}

// judge 按 3.4 判定有效性；缺 check 排在快照与产物失败之后。
func (r *acceptRun) judge(it indexItem, ev evidence) (validity, reason string, snapUsed bool) {
	r.cause = causeOther
	if ev.Artifact != "" {
		if v, why := artifactCheck(it, ev); v != "" {
			return v, why, false
		}
	}
	note := ""
	if it.Via == "local" || it.Via == "review" || ev.Snapshot != nil {
		snapUsed = true
		v, why := r.checkSnapshot(it, ev.Snapshot)
		if v != "match" {
			return v, why, true
		}
		note = L("代码未变")
	}
	if ev.Result == "pass" && strings.TrimSpace(ev.Check) == "" {
		return "unknown", L("pass 证据缺少 check"), snapUsed
	}
	if it.Via == "local" || it.Via == "review" {
		return "match", "", snapUsed
	}
	return "external", note, snapUsed
}

// ---- 台账输入边界 ----

// readOwnedLedger 按原始行号读取台账。空 req、外任务 req、实例段不合法、实例与发送者不符、非成员键的行给出带行号的诊断，不参与核对；其余行交给 indexLedger。
// readOwnedLedger 的第三个返回值只在台账存在但读取失败时非空（不存在与空台账都为空）。
func readOwnedLedger(path, task string) ([]message, []string, string) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, ""
		}
		return nil, nil, err.Error()
	}
	var rows []message
	var diags []string
	for i, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var m message
		if json.Unmarshal([]byte(line), &m) != nil {
			diags = append(diags, fmt.Sprintf("%s:%d %s", path, i+1, L("无法解析的台账行")))
			continue
		}
		if reason := ledgerRowFault(task, m); reason != "" {
			diags = append(diags, fmt.Sprintf("%s:%d %s", path, i+1, reason))
			continue
		}
		rows = append(rows, m)
	}
	return rows, diags, ""
}

func ledgerRowFault(task string, m message) string {
	if m.Req == "" {
		return L("req 为空")
	}
	t, inst, ok := strings.Cut(m.Req, "/")
	if !ok || t != task {
		return L("req 不属于本任务")
	}
	if !msgIDRe.MatchString(inst) {
		return L("req 实例段不合法")
	}
	if inst[:strings.LastIndex(inst, "-")] != m.From {
		return L("req 实例与发送者不符")
	}
	if !memberKeyRe.MatchString(m.From) {
		return L("发送者不是成员键")
	}
	if !memberKeyRe.MatchString(m.To) && !crossRow(m) {
		return L("收件人不是成员键")
	}
	return ""
}

// crossRow 报告台账行是否为本组 Owner 发出的跨编组消息（收件人 <编组>:<Owner 键>）。
func crossRow(m message) bool {
	team, key := splitCross(m.To)
	return isCross(m.To) && team != "" && m.Fields["to_team"] == team &&
		memberKeyRe.MatchString(m.From) && kindOf(m.From) == "owner" && memberKeyRe.MatchString(key) && kindOf(key) == "owner"
}

// ---- 分组、归属与输出 ----

type acceptHandoff struct {
	m        ledgerMessage
	items    []indexItem
	errs     []string
	hasBlock bool
	unread   bool
	eff      *acceptHandoff // 生效索引来源：自身带块则是自身，否则是此前最近的带块交接
}

type acceptCand struct {
	ev       evidence
	r        ledgerMessage // 回报
	q        ledgerMessage // 所答复的请求（其 reviews 列表供审查范围判定）
	validity string        // 仅严格模式填写
	reason   string
	snapUsed bool
	// 覆盖“核对期间”结论之前的首轮判定，仅严格模式填写。
	firstValidity string
	cause         snapCause
}

type acceptRow struct {
	item     indexItem
	cur      *acceptCand
	validity string
	reason   string
	snapUsed bool
}

type acceptNote struct {
	id, req, validity, reason string
	flagged                   bool // 全局段：id 不在任何有效索引中
}

type acceptGroup struct {
	recipient string
	handoffs  []*acceptHandoff
	cur       *acceptHandoff
	unreadReq string
	cands     map[string][]acceptCand
	rows      []acceptRow
	history   []acceptNote
	unindexed []acceptNote
}

func (g *acceptGroup) displayable() bool { return g.cur != nil && g.unreadReq == "" }

func (g *acceptGroup) handoffFor(req string) *acceptHandoff {
	for _, h := range g.handoffs {
		if h.m.Req == req {
			return h
		}
	}
	return nil
}

func (g *acceptGroup) item(id string) *indexItem {
	for i := range g.cur.items {
		if g.cur.items[i].ID == id {
			return &g.cur.items[i]
		}
	}
	return nil
}

func splitReqs(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func acceptBodyPath(sub, req string) string {
	_, inst, _ := strings.Cut(req, "/")
	return filepath.Join(sub, inst+".md")
}

func readAcceptBody(sub, req string) (string, error) {
	p := acceptBodyPath(sub, req)
	fi, err := os.Lstat(p)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s", L("消息正文不是普通文件"))
	}
	b, err := os.ReadFile(p)
	return string(b), err
}

// parse 读出交接正文里的索引块。
func (h *acceptHandoff) parse(text, file string) {
	seen := map[string]bool{}
	for _, b := range extractFenced(text) {
		if b.kind != "acceptance" {
			continue
		}
		h.hasBlock = true
		items, es := parseIndexBlock(b, file, seen)
		h.items = append(h.items, items...)
		h.errs = append(h.errs, es...)
	}
}

// indexed 是严格判定眼里的“带块”：有块但既无有效项也无错误行的交接按无块处理，可被补录，也不参与要求谱系。
func (h *acceptHandoff) indexed() bool { return h.hasBlock && (len(h.items) > 0 || len(h.errs) > 0) }

// buildGroups 把 Owner→Worker 的合格交接按收件人分组，并取生效索引来源。
func buildGroups(sub string, delivered []ledgerMessage) (map[string]*acceptGroup, []string) {
	groups := map[string]*acceptGroup{}
	var errs []string
	for _, m := range delivered {
		if m.Delivery != "SENT" || kindOf(m.From) != "owner" || m.Fields["handoff"] == "" || m.Fields["reply"] != "async" {
			continue
		}
		text, err := readAcceptBody(sub, m.Req)
		if kindOf(m.To) != "worker" {
			if err == nil && hasAcceptBlock(text) {
				errs = append(errs, fmt.Sprintf(L("%s 不是 Owner→Worker 交接，索引块不生效"), m.Req))
			}
			continue
		}
		g := groups[m.To]
		if g == nil {
			g = &acceptGroup{recipient: m.To, cands: map[string][]acceptCand{}}
			groups[m.To] = g
		}
		h := &acceptHandoff{m: m}
		g.handoffs = append(g.handoffs, h)
		if err != nil {
			h.unread = true
			if g.unreadReq == "" {
				g.unreadReq = m.Req
			}
			continue
		}
		h.parse(text, acceptBodyPath(sub, m.Req))
		if h.hasBlock {
			h.eff = h
			g.cur = h
		} else {
			h.eff = g.cur
		}
	}
	return groups, errs
}

// attributable：回报 rep 对请求 q 的证据能否填入组 g 的索引项（回报方向与版本已由调用方核对）。
func attributable(g *acceptGroup, rep, q ledgerMessage) (bool, string) {
	if kindOf(rep.From) == "advisor" {
		if kindOf(q.From) != "owner" {
			return false, L("审查请求不是 Owner 发出")
		}
		reviews := splitReqs(q.Fields["reviews"])
		if len(reviews) == 0 {
			return false, L("审查未引用执行请求")
		}
		old := false
		for _, p := range reviews {
			h := g.handoffFor(p)
			if h == nil {
				continue
			}
			if h.eff == g.cur {
				return true, ""
			}
			old = true
		}
		if old {
			return false, L("旧索引")
		}
		return false, L("审查引用的执行请求不存在或不合格")
	}
	h := g.handoffFor(q.Req)
	if h == nil {
		return false, L("执行请求不是合格交接")
	}
	if h.eff != g.cur {
		return false, L("旧索引")
	}
	return true, ""
}

// roleReason：按回报方角色与证据行的 env 判定（先于与索引项 via 的比较）。
func roleReason(rep ledgerMessage, e evidence) string {
	switch kindOf(rep.From) {
	case "worker":
		if e.Via == "review" {
			return L("review 只接受 Advisor")
		}
	case "advisor":
		if e.Via != "review" {
			return L("Advisor 只能填 review 项")
		}
	}
	return ""
}

// answerReason：与 send.go answers(q,false) 的严格规则一一对应，给出拒绝原因。
func answerReason(rep, q ledgerMessage) string {
	switch {
	case rep.From != q.To || rep.To != q.From:
		return L("回报方向不符")
	case q.Fields["handoff"] != "" && rep.Fields["handoff"] != q.Fields["handoff"]:
		return L("版本不符")
	case rep.Delivery != "SENT" && rep.Delivery != "SYNC":
		return L("回报未送达")
	case rep.deliveredFrom < q.deliveredFrom:
		return L("回报早于请求生效")
	}
	return L("回报与请求不匹配")
}

// routeEvidence 把每条回报的证据行归入组（候选或历史），无法归入可展示组的进入全局段。
func routeEvidence(sub string, delivered []ledgerMessage, last map[string]ledgerMessage, dead map[string]bool, groups map[string]*acceptGroup) ([]acceptNote, []string) {
	var globals []acceptNote
	var errs []string
	for _, m := range delivered {
		if (m.Delivery != "SENT" && m.Delivery != "SYNC") || m.Fields["status"] == "" {
			continue
		}
		file := acceptBodyPath(sub, m.Req)
		text, err := readAcceptBody(sub, m.Req)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s %s", file, L("正文无法读取，未计入证据")))
			continue
		}
		var evs []evidence
		for _, b := range extractFenced(text) {
			if b.kind != "evidence" {
				continue
			}
			es, ee := parseEvidenceBlock(b, file)
			evs = append(evs, es...)
			errs = append(errs, ee...)
		}
		if len(evs) == 0 {
			continue
		}
		q, found := last[m.Fields["responds_to"]]
		reject := ""
		switch {
		case !found:
			reject = L("回报指向的请求不存在")
		case q.Delivery != "SENT" && q.Delivery != "SYNC":
			reject = L("回报指向的请求未送达")
		case !m.answers(q.message, false):
			reject = answerReason(m, q)
		case m.deliveredFrom < q.deliveredFrom:
			reject = L("回报早于请求生效")
		}
		// 目标组：按被引用的交接（Worker）或 reviews 引用的交接（Advisor）定位，不要求回报者等于收件人。
		var targets []*acceptGroup
		add := func(k string) {
			if g := groups[k]; g != nil && g.displayable() && !slices.Contains(targets, g) {
				targets = append(targets, g)
			}
		}
		if found {
			add(q.To)
			if kindOf(m.From) == "advisor" {
				for _, p := range splitReqs(q.Fields["reviews"]) {
					if pm, ok := last[p]; ok {
						add(pm.To)
					}
				}
			}
		}
		slices.SortFunc(targets, func(a, b *acceptGroup) int { return strings.Compare(a.recipient, b.recipient) })
		if len(targets) == 0 {
			why := reject
			if why == "" {
				switch {
				case kindOf(m.From) == "advisor" && found && len(splitReqs(q.Fields["reviews"])) > 0:
					why = L("审查引用的执行请求不存在或不合格")
				case kindOf(m.From) == "advisor":
					why = L("审查未引用执行请求")
				case !found || groups[q.To] == nil:
					why = L("执行请求不是合格交接")
				default:
					why = L("收件人没有可展示的索引")
				}
			}
			for _, e := range evs {
				globals = append(globals, acceptNote{id: e.ID, req: m.Req, reason: why, flagged: !indexHas(groups, e.ID)})
			}
			continue
		}
		for _, e := range evs {
			type outcome struct {
				g         *acceptGroup
				unindexed bool
				stale     bool
				reason    string
			}
			var outs []outcome
			accepted := false
			for _, g := range targets {
				why := reject
				if why == "" {
					why = roleReason(m, e)
				}
				ok := false
				if why == "" {
					ok, why = attributable(g, m, q)
				}
				it := g.item(e.ID)
				switch {
				case it == nil:
					outs = append(outs, outcome{g: g, unindexed: true, reason: why})
				case ok && e.Via != it.Via:
					outs = append(outs, outcome{g: g, reason: L("via 不符")})
				case ok && (!requestLiveWith(dead, m.message) || !requestLiveWith(dead, q.message)):
					outs = append(outs, outcome{g: g, stale: true, reason: L("已有替代/取消记录（可能尚未送达），待核对")})
				case ok:
					g.cands[e.ID] = append(g.cands[e.ID], acceptCand{ev: e, r: m, q: q})
					accepted = true
				default:
					outs = append(outs, outcome{g: g, reason: why})
				}
			}
			if accepted {
				continue
			}
			if len(outs) == 1 {
				o := outs[0]
				if o.unindexed {
					o.g.unindexed = append(o.g.unindexed, acceptNote{id: e.ID, req: m.Req, reason: o.reason})
				} else {
					validity := "-"
					if o.stale {
						validity = "stale"
					}
					o.g.history = append(o.g.history, acceptNote{id: e.ID, req: m.Req, validity: validity, reason: o.reason})
				}
				continue
			}
			parts := make([]string, 0, len(outs))
			for _, o := range outs {
				why := o.reason
				if why == "" {
					why = L("id 不在该组的索引中")
				}
				if o.stale {
					why = fmt.Sprintf(L("%s，有效性 stale"), why)
				}
				parts = append(parts, o.g.recipient+": "+why)
			}
			globals = append(globals, acceptNote{id: e.ID, req: m.Req, reason: strings.Join(parts, "; "), flagged: !indexHas(groups, e.ID)})
		}
	}
	return globals, errs
}

// indexHas 报告 id 是否出现在任一可展示组的当前索引中。
func indexHas(groups map[string]*acceptGroup, id string) bool {
	for _, g := range groups {
		if g.displayable() && g.item(id) != nil {
			return true
		}
	}
	return false
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// acceptView 是一次只读核对的结果，纯计算、不输出。普通 accept 与 #138 的严格判定共用。
type acceptView struct {
	indexed   bool
	ledgerErr string
	last      map[string]ledgerMessage // 每个请求号的最终台账行（含生效送达位置）
	dead      map[string]bool
	groups    map[string]*acceptGroup
	globals   []acceptNote
	errs      []string
	moved     []string
	// moved 的原因分类：两次身份不同、读取失败，可同时成立。
	movedChanged, movedUnreadable bool
	decls                         []acceptDecl // 每条声明带 state：valid | history | invalid
	declErrs                      []acceptDeclErr
	delivered                     []ledgerMessage // 已生效送达的台账行（严格判定的请求状态）

	// 以下两项由 requirementGaps 填写。
	transferred map[string]bool // 已移出原组的要求：键为当时的索引来源交接与 id
	handovers   []handover
}

// evalAccept 计算每组的当前证据、有效性与核对结果；每项的全部候选保留在 g.cands 中。
func evalAccept(sub, task string, snap snapFunc, strict bool) *acceptView {
	rows, errs, ledgerErr := readOwnedLedger(filepath.Join(sub, ledgerName), task)
	// 跨编组行的对方不在本组，不参与任何证据、声明与请求状态核对。
	rows = slices.DeleteFunc(rows, crossRow)
	last, _, delivered := indexLedger(rows)
	dead := deadRequests(rows)
	groups, gerrs := buildGroups(sub, delivered)
	errs = append(errs, gerrs...)
	globals, rerrs := routeEvidence(sub, delivered, last, dead, groups)
	errs = append(errs, rerrs...)
	v := &acceptView{ledgerErr: ledgerErr, last: last, dead: dead, groups: groups, globals: globals, errs: errs, delivered: delivered}
	v.decls, v.declErrs = collectDeclarations(sub, delivered)
	v.classifyDecls()

	for _, g := range groups {
		if g.cur != nil || g.unreadReq != "" {
			v.indexed = true
		}
	}
	if !v.indexed {
		return v
	}

	// 选取当前证据：可展示组内，失效候选入历史（stale），只在剩余候选中取最后一条。
	run := &acceptRun{snap: snap, cache: map[snapCacheKey]snapResult{}}
	for _, k := range sortedKeys(groups) {
		g := groups[k]
		if !g.displayable() {
			continue
		}
		for _, it := range g.cur.items {
			cands := g.cands[it.ID]
			sort.SliceStable(cands, func(i, j int) bool {
				if cands[i].r.registered != cands[j].r.registered {
					return cands[i].r.registered < cands[j].r.registered
				}
				return cands[i].ev.Line < cands[j].ev.Line
			})
			pool := cands
			row := acceptRow{item: it}
			if len(pool) > 0 {
				c := pool[len(pool)-1]
				for _, o := range pool[:len(pool)-1] {
					g.history = append(g.history, acceptNote{id: it.ID, req: o.r.Req, validity: "-", reason: L("被较新证据取代")})
				}
				row.cur = &c
			}
			g.rows = append(g.rows, row)
		}
	}

	// 判定前一次性取齐当前索引全部不同的 scope 快照（含首轮失败）；判定只用这份。
	for _, k := range sortedKeys(groups) {
		g := groups[k]
		if !g.displayable() {
			continue
		}
		for _, it := range g.cur.items {
			_, _ = run.snapshotOf(it.Repo, it.Base, it.pathsArg())
		}
	}
	for _, k := range sortedKeys(groups) {
		g := groups[k]
		for i := range g.rows {
			if row := &g.rows[i]; row.cur != nil {
				row.validity, row.reason, row.snapUsed = run.judge(row.item, row.cur.ev)
			}
		}
	}

	// 判定后对每个键再取一次；任一失败或不同，所有快照相关项为 unknown。
	if strict {
		// 严格模式：每条已归属候选与 self_review/waiver 声明都按同一份快照判定（ACC-19 两轮之间完成）。
		for _, k := range sortedKeys(groups) {
			g := groups[k]
			if !g.displayable() {
				continue
			}
			for _, it := range g.cur.items {
				cands := g.cands[it.ID]
				for i := range cands {
					cands[i].validity, cands[i].reason, cands[i].snapUsed = run.judge(it, cands[i].ev)
					cands[i].firstValidity, cands[i].cause = cands[i].validity, run.cause
				}
			}
		}
		for i := range v.decls {
			d := &v.decls[i]
			if d.state != "valid" || (d.kind != "self_review" && d.kind != "waiver") {
				continue
			}
			g := groups[d.msg.To]
			if g == nil || g.cur == nil {
				continue
			}
			if it := g.item(d.id); it != nil {
				d.snapValidity, d.snapWhy = run.checkSnapshot(*it, d.snapshot)
			}
		}
	}

	v.moved = run.moved()
	v.movedChanged, v.movedUnreadable = run.identityChanged, run.readFailed
	if len(v.moved) > 0 {
		note := v.movedNote()
		for _, k := range sortedKeys(groups) {
			g := groups[k]
			for i := range g.rows {
				if g.rows[i].snapUsed {
					g.rows[i].validity, g.rows[i].reason = "unknown", note
				}
			}
			for _, cands := range g.cands {
				for i := range cands {
					if cands[i].snapUsed {
						cands[i].validity, cands[i].reason = "unknown", note
					}
				}
			}
		}
		for i := range v.decls {
			if v.decls[i].snapValidity != "" {
				v.decls[i].snapValidity, v.decls[i].snapWhy = "unknown", note
			}
		}
	}
	return v
}

// movedNote 区分两次读到的内容不同与读不到，后者重跑没有用。
func (v *acceptView) movedNote() string {
	switch {
	case !v.movedUnreadable:
		return L("核对期间代码变化")
	case !v.movedChanged:
		return L("代码目录或基线无法读取")
	}
	return L("核对期间代码变化，且有代码目录或基线无法读取")
}

func (a *app) runAccept(sub, task string, snap snapFunc) error {
	a.printAccept(evalAccept(sub, task, snap, false))
	return nil
}

func (a *app) printAccept(v *acceptView) {
	if !v.indexed {
		a.outf("%s\n", L("本任务未启用验收索引"))
		return
	}
	if len(v.moved) > 0 {
		a.outf("%s\n", v.movedNote())
		for _, r := range v.moved {
			a.outf(L("  核对：%s\n"), r)
		}
	}
	for _, k := range sortedKeys(v.groups) {
		g := v.groups[k]
		if g.unreadReq != "" {
			a.outf(L("== 收件人 %s ==\n  索引来源 %s 正文无法读取：unknown\n"), g.recipient, g.unreadReq)
			continue
		}
		if !g.displayable() {
			continue
		}
		incomplete := ""
		if len(g.cur.errs) > 0 {
			incomplete = L("（索引不完整）")
		}
		a.outf(L("== 收件人 %s：索引来源 %s%s ==\n"), g.recipient, g.cur.m.Req, incomplete)
		for _, e := range g.cur.errs {
			a.outf("  %s\n", e)
		}
		var M, N, K, X int
		for _, row := range g.rows {
			req, res := "-", L("缺证据")
			if row.cur != nil {
				req, res = row.cur.r.Req, row.cur.ev.Result
			}
			kind := L("可选")
			if row.item.Required {
				kind = L("必需")
				M++
				if row.cur == nil {
					X++
				} else if res == "pass" && row.validity == "match" {
					N++
				}
			}
			if row.cur != nil && row.validity == "external" {
				K++
			}
			val := row.validity
			if val == "" {
				val = "-"
			}
			if row.reason != "" {
				a.outf(L("  %s（%s）：结果 %s，有效性 %s，证据 %s，%s\n"), row.item.ID, kind, res, val, req, row.reason)
			} else {
				a.outf(L("  %s（%s）：结果 %s，有效性 %s，证据 %s\n"), row.item.ID, kind, res, val, req)
			}
		}
		for _, h := range g.history {
			a.outf(L("  历史 %s 证据 %s：有效性 %s，%s\n"), h.id, h.req, h.validity, h.reason)
		}
		for _, u := range g.unindexed {
			if u.reason != "" {
				a.outf(L("  未索引 %s 证据 %s：%s\n"), u.id, u.req, u.reason)
			} else {
				a.outf(L("  未索引 %s 证据 %s\n"), u.id, u.req)
			}
		}
		a.outf(L("  汇总：必需 %d；已记录且快照匹配 %d/%d；外部证据 %d 项需人工核对；必需项缺证据 %d%s\n"), M, N, M, K, X, incomplete)
	}
	if len(v.globals) > 0 {
		a.outf("%s\n", L("未归属证据："))
		for _, n := range v.globals {
			a.outf(L("  证据 %s（%s）：%s"), n.id, n.req, n.reason)
			if n.flagged {
				a.outf("%s", L("（未索引）"))
			}
			a.outf("\n")
		}
	}
	if len(v.errs) > 0 {
		a.outf("%s\n", L("错误行："))
		for _, e := range v.errs {
			a.outf("  %s\n", e)
		}
	}
	a.outf("%s\n", L("最终裁决由 Owner 作出"))
}

// ---- 声明块（nakama-declaration）：解析、通道归位与语义分类 ----

var declKinds = map[string]bool{"self_review": true, "waiver": true, "external": true, "ruling": true, "change": true}

// acceptDecl 是一条已解析的声明。state 由 classifyDecls 填写：valid 生效，history 进历史（不生效、不报错），invalid 不生效并给出原因。
type acceptDecl struct {
	kind, handoff, id, result, reason, evidence, target, auth string
	snapshot                                                  json.RawMessage
	msg                                                       ledgerMessage // 声明消息；交接内联时为所在交接
	inline                                                    bool
	state, why                                                string
	snapValidity, snapWhy                                     string // 仅 self_review、waiver 且严格模式：快照对组内当前索引项的核对
}

// acceptDeclErr 是声明的错误行。gap 为真表示解析失败（计入 declaration_malformed）；位置无效只作为错误行。
type acceptDeclErr struct {
	req, reason string
	gap         bool
}

// collectDeclarations 按来源通道提取声明：声明消息（Owner→Worker、无 handoff/reply/status、已送达）与合格交接正文内联（仅 change）。
func collectDeclarations(sub string, delivered []ledgerMessage) ([]acceptDecl, []acceptDeclErr) {
	var decls []acceptDecl
	var errs []acceptDeclErr
	for _, m := range delivered {
		text, err := readAcceptBody(sub, m.Req)
		if err != nil {
			continue
		}
		var blocks []fencedBlock
		for _, b := range extractFenced(text) {
			if b.kind == "declaration" {
				blocks = append(blocks, b)
			}
		}
		if len(blocks) == 0 {
			continue
		}
		file := acceptBodyPath(sub, m.Req)
		toWorker := kindOf(m.From) == "owner" && kindOf(m.To) == "worker"
		channel := toWorker && m.Delivery == "SENT" && m.Fields["handoff"] == "" && m.Fields["reply"] == "" && m.Fields["status"] == ""
		inline := toWorker && m.Delivery == "SENT" && m.Fields["handoff"] != "" && m.Fields["reply"] == "async"
		for _, b := range blocks {
			if channel || inline {
				ds, es := parseDeclBlock(b, file, m, inline)
				decls = append(decls, ds...)
				errs = append(errs, es...)
				continue
			}
			errs = append(errs, acceptDeclErr{req: m.Req, reason: fmt.Sprintf("%s:%d %s", file, b.start, L("声明位置无效：只接受 Owner 发给 Worker 的声明消息或合格交接正文内的 change 声明"))})
		}
	}
	return decls, errs
}

func parseDeclBlock(b fencedBlock, file string, m ledgerMessage, inline bool) ([]acceptDecl, []acceptDeclErr) {
	return parseDeclBlockAt(b, file, m, inline, false)
}

// parseDeclBlockAt 的 preflight 只用于投递前：请求号尚未分配，内联 change 的显式 target 只校验格式，
// 与 m.Req 的比对留给分配之后的 accept。
func parseDeclBlockAt(b fencedBlock, file string, m ledgerMessage, inline, preflight bool) ([]acceptDecl, []acceptDeclErr) {
	if !b.closed {
		return nil, []acceptDeclErr{{req: m.Req, reason: fmt.Sprintf("%s:%d %s", file, b.start, L("块未闭合：到正文末尾没有结束 ```")), gap: true}}
	}
	var out []acceptDecl
	var errs []acceptDeclErr
	for _, ln := range b.lines {
		s := strings.TrimSpace(ln.text)
		if s == "" {
			continue
		}
		bad := func(reason string, gap bool) {
			errs = append(errs, acceptDeclErr{req: m.Req, reason: fmt.Sprintf("%s:%d %s", file, ln.no, reason), gap: gap})
		}
		var raw struct {
			Kind     string          `json:"kind"`
			Handoff  string          `json:"handoff"`
			ID       string          `json:"id"`
			Result   string          `json:"result"`
			Reason   string          `json:"reason"`
			Snapshot json.RawMessage `json:"snapshot"`
			Evidence string          `json:"evidence"`
			Target   string          `json:"target"`
			Auth     string          `json:"auth"`
		}
		if err := json.Unmarshal([]byte(s), &raw); err != nil {
			bad(L("无法解析的声明行"), true)
			continue
		}
		if !declKinds[raw.Kind] {
			bad(L("声明 kind 取值非法"), true)
			continue
		}
		if inline && raw.Kind != "change" {
			bad(L("交接正文内只接受 change 声明"), false)
			continue
		}
		target := raw.Target
		if inline && raw.Kind == "change" {
			if blank(target) {
				target = m.Req
			} else if preflight {
				if !validReqID(target) {
					bad(L("声明 target 须为完整请求号（如 op_x/W1-001）"), true)
					continue
				}
			} else if target != m.Req {
				bad(L("声明 target 与所在交接不符"), true)
				continue
			}
		}
		if why := checkDecl(raw.Kind, raw.Handoff, raw.ID, raw.Result, raw.Reason, raw.Evidence, target, raw.Auth, raw.Snapshot); why != "" {
			bad(why, true)
			continue
		}
		out = append(out, acceptDecl{kind: raw.Kind, handoff: raw.Handoff, id: raw.ID, result: raw.Result, reason: raw.Reason,
			evidence: raw.Evidence, target: target, auth: raw.Auth, snapshot: raw.Snapshot, msg: m, inline: inline})
	}
	return out, errs
}

func blank(s string) bool { return strings.TrimSpace(s) == "" }

// checkDecl 返回字段层面的问题（空串表示通过）。依据类字段（reason、auth）按去空白后判空。
func checkDecl(kind, handoff, id, result, reason, evidence, target, auth string, snap json.RawMessage) string {
	switch {
	case blank(handoff):
		return L("声明缺少 handoff")
	case blank(id):
		return L("声明缺少 id")
	case blank(reason):
		return L("声明缺少 reason")
	}
	snapOK := func() string {
		if len(snap) == 0 || string(snap) == "null" {
			return L("声明缺少 snapshot")
		}
		if _, why := decodeSnapshot(snap); why != "" {
			return why
		}
		return ""
	}
	switch kind {
	case "self_review":
		if result != "pass" && result != "fail" {
			return L("声明 result 取值非法")
		}
		return snapOK()
	case "waiver":
		if result != "pass" {
			return L("声明 result 取值非法")
		}
		return snapOK()
	case "external":
		if result != "pass" {
			return L("声明 result 取值非法")
		}
		if blank(evidence) {
			return L("声明缺少 evidence")
		}
	case "change":
		if blank(auth) {
			return L("声明缺少 auth")
		}
		if blank(target) {
			return L("声明缺少 target")
		}
	}
	return ""
}

// classifyDecls 按 #137 h2 裁决给每条声明标记 valid / history / invalid。change 绑定早期来源，不受当前谱系限制。
func (v *acceptView) classifyDecls() {
	lineage := map[string]map[*acceptHandoff]*acceptHandoff{}
	for k, g := range v.groups {
		lineage[k] = g.execLineage()
	}
	for i := range v.decls {
		d := &v.decls[i]
		d.state, d.why = v.judgeDecl(d, lineage)
	}
}

// isSyncAnswer 报告台账行是否为对同步请求的实际同步答复（与 indexLedger 的 syncAnswer 判定一致）。
func (v *acceptView) isSyncAnswer(m ledgerMessage) bool {
	return m.Delivery == "SYNC" && m.Fields["status"] != "" && v.last[m.Fields["responds_to"]].Fields["reply"] == "sync"
}

func (v *acceptView) judgeDecl(d *acceptDecl, lineage map[string]map[*acceptHandoff]*acceptHandoff) (string, string) {
	g := v.groups[d.msg.To]
	if g == nil {
		return "invalid", L("声明收件人不是有合格交接的 Worker 组")
	}
	src := g.handoffFor(d.handoff)
	if src == nil && d.kind == "change" {
		src = v.takenSource(g, d.handoff, d.target)
	}
	if src == nil {
		return "invalid", L("声明指向的交接不是该组的合格交接")
	}
	if !requestLiveWith(v.dead, d.msg.message) {
		return "invalid", L("声明消息已取消、替代或失效")
	}
	// 换版会使旧交接失效，但它的要求仍留在谱系里（见 groupGaps），所以 change 须能指向它，否则缺口无法消除。
	// 只豁免来源自身：它关联的请求失效时仍无效。
	if (d.kind != "change" && v.dead[d.handoff]) || !relatedRequestsLive(v.dead, src.m.message) {
		return "invalid", L("所指交接已取消、替代或失效")
	}
	if !src.isExec() {
		return "invalid", L("声明指向的交接必须是真实执行交接")
	}
	if d.target != "" {
		dst := g.handoffFor(d.target)
		if dst == nil || v.dead[d.target] || !requestLiveWith(v.dead, dst.m.message) {
			return "invalid", L("target 不是该组存活的合格交接")
		}
		if !dst.isExec() {
			return "invalid", L("target 必须是真实执行交接")
		}
	}
	if d.evidence != "" {
		ev, ok := v.last[d.evidence]
		delivered := ok && ev.deliveredFrom > 0 && (ev.Delivery == "SENT" || v.isSyncAnswer(ev))
		if !delivered || v.dead[d.evidence] || !requestLiveWith(v.dead, ev.message) {
			return "invalid", L("evidence 未送达或已失效")
		}
		if d.kind == "external" && (ev.Fields["status"] == "" || d.msg.deliveredFrom <= 0 || ev.deliveredFrom >= d.msg.deliveredFrom) {
			return "invalid", L("external 的 evidence 必须是已送达回报，且生效行早于声明")
		}
	}
	if d.kind == "change" {
		return "valid", ""
	}
	if lineage[d.msg.To][src] != g.execCur() {
		return "history", L("旧索引")
	}
	return "valid", ""
}

// ---- 要求谱系与缺口（#137） ----

type strictCtx struct {
	hadAdvisor bool            // 编组曾有 Advisor（在册或已停用）
	hasAdvisor bool            // 编组当前在册有 Advisor
	retired    map[string]bool // 已停用成员键；实例号不复用
}

// acceptGap 是 requirementGaps 的一条缺口。Code 为稳定英文标识，Detail 为本地化说明。
type acceptGap struct {
	Group, Req, ID, Code, Detail, Fix string
}

// requirementGaps 只读地判定要求谱系缺口。普通 accept 输出不依赖它。
func (v *acceptView) requirementGaps(ctx strictCtx) []acceptGap {
	var gaps []acceptGap
	add := func(group, req, id, code, detail string) {
		gaps = append(gaps, acceptGap{Group: group, Req: req, ID: id, Code: code, Detail: detail})
	}
	if v.ledgerErr != "" {
		add("", "", "", "ledger_unreadable", L("台账存在但无法读取"))
	}
	for _, e := range v.declErrs {
		if e.gap && !v.dead[e.req] {
			add("", e.req, "", "declaration_malformed", e.reason)
		}
	}
	approved := v.approvedChanges()

	anyExec, anyIndex, firstExec := false, false, ""
	for _, k := range sortedKeys(v.groups) {
		g := v.groups[k]
		for _, h := range g.handoffs {
			if !h.isExec() && h.hasBlock && !h.unread {
				add(g.recipient, h.m.Req, "", "control_block", L("控制消息不得携带索引块"))
			}
		}
		if slices.ContainsFunc(g.executions(), func(h *acceptHandoff) bool { return h.hasBlock }) {
			anyIndex = true
		}
		if ex := g.executions(); len(ex) > 0 {
			anyExec = true
			if firstExec == "" {
				firstExec = ex[0].m.Req
			}
		}
	}
	if anyExec && !anyIndex {
		add("", firstExec, "", "no_index", L("有真实执行交接，但没有任何索引块"))
	}
	lineage := v.lineages(ctx, approved)
	backfilled := v.backfilled()
	for _, k := range sortedKeys(v.groups) {
		pend := v.groupGaps(ctx, v.groups[k], lineage, approved, backfilled, add)
		gaps = append(gaps, pend...)
	}
	v.mergedReviewGaps(add)
	return gaps
}

func changeKey(handoff, id, target string) string { return handoff + "\x00" + id + "\x00" + target }

// approvedChanges 返回 valid 的 change 声明绑定键 (handoff, id, target)。绑定是一次性的：只匹配这一次变更。
func (v *acceptView) approvedChanges() map[string]bool {
	out := map[string]bool{}
	for _, d := range v.decls {
		if d.kind == "change" && d.state == "valid" {
			out[changeKey(d.handoff, d.id, d.target)] = true
		}
	}
	return out
}

func (h *acceptHandoff) isExec() bool {
	return h.m.Fields["execution_request"] == "" && h.m.Fields["resumes"] == ""
}

// executions 返回真实执行交接（不带 execution_request 或 resumes），按生效送达顺序。
func (g *acceptGroup) executions() []*acceptHandoff {
	var out []*acceptHandoff
	for _, h := range g.handoffs {
		if h.isExec() {
			out = append(out, h)
		}
	}
	return out
}

// execCur 是真实执行交接中最后一个带块的交接：严格判定的索引来源，不受控制消息影响。
func (g *acceptGroup) execCur() *acceptHandoff {
	var cur *acceptHandoff
	for _, h := range g.executions() {
		if h.indexed() {
			cur = h
		}
	}
	return cur
}

// execLineage 给每条真实执行交接标出其生效来源（ACC-10，只在真实执行交接上计算）。
func (g *acceptGroup) execLineage() map[*acceptHandoff]*acceptHandoff {
	out := map[*acceptHandoff]*acceptHandoff{}
	var cur *acceptHandoff
	for _, h := range g.executions() {
		if h.indexed() {
			cur = h
		}
		out[h] = cur
	}
	return out
}

// weakens：H 相对 P 是否弱化。包括：非必需、via/仓库/基线变化、范围未覆盖原范围、新增或换档豁免，
// 以及 reviewer 由 advisor 改为 owner（任何编组都需要声明，#137 h2 裁决）。
func weakens(p, h indexItem) bool {
	switch {
	case !h.Required, p.Via != h.Via, p.Repo != h.Repo, p.Base != h.Base:
		return true
	case !(h.All || (!p.All && subsetOf(p.Paths, h.Paths))):
		return true
	case p.Reviewer == "advisor" && h.Reviewer == "owner":
		return true
	}
	return h.Waiver != "" && h.Waiver != p.Waiver
}

func subsetOf(a, b []string) bool {
	for _, x := range a {
		if !slices.Contains(b, x) {
			return false
		}
	}
	return true
}

// backfillable 报告 h 能否补录 p：本组更早的无块执行交接，或 h 接手的组里不晚于被接手交接 Q 的无块执行交接。
func (v *acceptView) backfillable(g *acceptGroup, h *acceptHandoff, p string) bool {
	if h.unread || len(h.items) == 0 {
		return false
	}
	blockless := func(x *acceptHandoff) bool { return x != nil && x.isExec() && !x.indexed() && !x.unread }
	if x := g.handoffFor(p); x != nil {
		execs := g.executions()
		return blockless(x) && slices.Index(execs, x) < slices.Index(execs, h)
	}
	return slices.ContainsFunc(v.takeovers(g, h), func(t takeover) bool {
		x := t.from.handoffFor(p)
		return blockless(x) && x.m.deliveredFrom <= t.q.m.deliveredFrom
	})
}

// backfilled 先汇总全部组的补录，缺口结果才不取决于组的遍历顺序。
func (v *acceptView) backfilled() map[string]bool {
	out := map[string]bool{}
	for _, g := range v.groups {
		for _, h := range g.executions() {
			for _, p := range splitReqs(h.m.Fields["backfills"]) {
				if v.backfillable(g, h, p) {
					out[p] = true
				}
			}
		}
	}
	return out
}

func (v *acceptView) groupGaps(ctx strictCtx, g *acceptGroup, lineages map[string]*groupLineage, approved, backfilled map[string]bool, add func(group, req, id, code, detail string)) []acceptGap {
	l := lineages[g.recipient]
	execs := g.executions()
	if len(execs) == 0 {
		return nil
	}
	for i, h := range execs {
		// 之后已有带有效项的交接时，写错的 backfills 只是没起作用，不再要求改正。
		superseded := slices.ContainsFunc(execs[i+1:], func(x *acceptHandoff) bool { return !x.unread && len(x.items) > 0 })
		for _, p := range splitReqs(h.m.Fields["backfills"]) {
			if !superseded && !backfilled[p] && !v.backfillable(g, h, p) {
				add(g.recipient, h.m.Req, p, "backfill_invalid", L("补录无效：只能由带块的交接补录同组更早的无块执行交接，或它所接手的组里不晚于被接手交接的无块执行交接"))
			}
		}
	}

	for _, h := range execs {
		switch {
		case h.unread:
			add(g.recipient, h.m.Req, "", "body_unreadable", L("交接正文无法读取"))
		case !h.hasBlock:
			if !backfilled[h.m.Req] {
				add(g.recipient, h.m.Req, "", "handoff_without_block", L("执行交接没有 nakama-acceptance 索引块"))
			}
		case !h.indexed():
			if !backfilled[h.m.Req] {
				add(g.recipient, h.m.Req, "", "empty_block", L("索引块内没有有效项"))
			}
		default:
			if len(h.items) == 0 {
				add(g.recipient, h.m.Req, "", "empty_block", L("索引块内没有有效项"))
			}
			if len(h.errs) > 0 {
				add(g.recipient, h.m.Req, "", "index_incomplete", L("索引块有错误行"))
			}
		}
	}

	var out []acceptGap
	for _, id := range sortedKeys(l.pending) {
		p := l.pending[id]
		r, fix := l.required[id], ""
		detail := L("必需项被删除或弱化，且没有有效的 change 声明")
		if p.code == "reviewer_owner_unauthorized" {
			detail = L("编组曾有 Advisor，该项首次为 owner 未获授权，之后也没有获准或恢复")
		}
		if len(r.adds) > 0 && g.execCur().satisfies(r.orig) {
			detail = fmt.Sprintf(L("%s 新增的要求被去掉，且没有有效的 change 声明"), strings.Join(r.adds, ", "))
		}
		// 接手组此后可能已经解决自己的待决而未再接手，这时按普通缺口提示。
		waiting := p.blocked && lineages[p.taker.recipient].waiting(id)
		if waiting {
			if p.granted {
				detail = fmt.Sprintf(L("声明已获准，但 %s 的 %s 尚未被接受"), p.taker.recipient, id)
			} else {
				detail = fmt.Sprintf(L("%s 的 %s 尚未被接受"), p.taker.recipient, id)
			}
		}
		// 已停用的接手组收不到消息，也结不了自己的待决：提示里不再指向它。
		gone, live := []string(nil), p
		if ctx.retired[g.recipient] {
			gone = append(gone, g.recipient)
		}
		if p.taker != nil && ctx.retired[p.taker.recipient] {
			live.taker = nil
			if len(gone) > 0 {
				gone = append(gone, p.taker.recipient)
			}
		}
		toTaker := false
		if waiting && live.taker != nil {
			fix, toTaker = fmt.Sprintf(L("先处理 %s 的 %s 待决，本项会随之移出"), p.taker.recipient, id), true
		} else {
			// 接手组自己的要求与本项的 via、repo、base 不同时，没有交接能同时满足两边。
			conflict := false
			if live.taker != nil {
				own, ok := lineages[live.taker.recipient].required[id]
				conflict = ok && !samePin(own.item, r.item)
			}
			fix, toTaker = v.changeFix(g, r, id, live, conflict, approved)
		}
		if !toTaker && len(gone) > 0 {
			fix = v.takeoverFix(gone, nil) + fmt.Sprintf(L("；其中 %s 项：%s"), id, restoreCond(r))
		}
		out = append(out, acceptGap{Group: g.recipient, Req: p.req, ID: id, Code: p.code, Detail: detail, Fix: fix})
	}
	return out
}

// satisfies 报告该交接是否带有不弱于 p 的同 id 必需项。
func (h *acceptHandoff) satisfies(p indexItem) bool {
	return h != nil && slices.ContainsFunc(h.items, func(it indexItem) bool { return it.ID == p.ID && it.Required && !weakens(p, it) })
}

// samePin 报告两项的 via、repo、base 是否一致，即能否由同一项同时满足。
func samePin(a, b indexItem) bool { return a.Via == b.Via && a.Repo == b.Repo && a.Base == b.Base }

// mergeRequirement 并入未获准版本新增的范围与审查要求；base 沿用 p 的。
func mergeRequirement(p, h indexItem) indexItem {
	j := p
	if j.All = p.All || h.All; j.All {
		j.Paths = nil
	} else {
		j.Paths = normalizePaths(append(slices.Clone(p.Paths), h.Paths...))
	}
	if h.Reviewer == "advisor" {
		j.Reviewer = "advisor"
	}
	if p.Waiver != h.Waiver {
		j.Waiver = ""
	}
	return j
}

type reqEntry struct {
	item indexItem
	src  string    // 要求来源交接
	orig indexItem // 来源交接给出的要求，不含之后并入的部分
	adds []string  // 之后哪些交接向 item 并入了新要求，按生效顺序
}

func newReq(it indexItem, src string) reqEntry { return reqEntry{item: it, src: src, orig: it} }

type pendingReq struct {
	req, code string
	taker     *acceptGroup // 最近一次试图接手但未满足的组
	blocked   bool         // 只差接手组接受该项，补发声明无用
	granted   bool         // 该次接手的 change 声明已获准
}

// groupLineage 是一组的当前必需要求与待决项。
type groupLineage struct {
	required map[string]reqEntry
	pending  map[string]pendingReq
}

func (l *groupLineage) waiting(id string) bool {
	_, ok := l.pending[id]
	return ok
}

type takeover struct {
	from *acceptGroup
	q    *acceptHandoff // 被接手组在当时的最后一个真实执行交接
}

type handover struct {
	from, to, req, id string
}

// execBefore 返回生效早于 at 的最后一个满足 keep 的真实执行交接。
func (g *acceptGroup) execBefore(at int, keep func(*acceptHandoff) bool) *acceptHandoff {
	var out *acceptHandoff
	for _, h := range g.executions() {
		if h.m.deliveredFrom < at && keep(h) && (out == nil || h.m.deliveredFrom > out.m.deliveredFrom) {
			out = h
		}
	}
	return out
}

// takeovers 返回 b 组的真实执行交接 h 接手的组。条件：b 在 h 生效时或之前有带块交接 N，N 的 replaces
// 指向该组早于 N 的交接 Q，且 Q 在 h 生效前仍是该组最后一个真实执行交接（原组此后另有交接即不再接手）。
func (v *acceptView) takeovers(b *acceptGroup, h *acceptHandoff) []takeover {
	if !h.isExec() || h.unread || !h.indexed() {
		return nil
	}
	var out []takeover
	for _, k := range sortedKeys(v.groups) {
		a := v.groups[k]
		if a == b {
			continue
		}
		q := a.execBefore(h.m.deliveredFrom, func(*acceptHandoff) bool { return true })
		if q == nil {
			continue
		}
		if slices.ContainsFunc(b.executions(), func(n *acceptHandoff) bool {
			return !n.unread && n.indexed() && n.m.deliveredFrom <= h.m.deliveredFrom && q.m.deliveredFrom < n.m.deliveredFrom &&
				slices.Contains(splitReqs(n.m.Fields["replaces"]), q.m.Req)
		}) {
			out = append(out, takeover{a, q})
		}
	}
	return out
}

// takenSource：change 声明的来源在另一组时，target 必须接手该组，且来源不晚于被接手的 Q。
func (v *acceptView) takenSource(g *acceptGroup, source, target string) *acceptHandoff {
	dst := g.handoffFor(target)
	if dst == nil {
		return nil
	}
	for _, t := range v.takeovers(g, dst) {
		if s := t.from.handoffFor(source); s != nil && s.m.deliveredFrom <= t.q.m.deliveredFrom {
			return s
		}
	}
	return nil
}

// lineages 按全部组的生效顺序推进要求谱系（只跟踪必需项）。变更须有绑定 (源交接, id, 本交接) 的 valid change 声明；
// 未获准的变更保留原要求并按项记为待决，恢复为同等或更强、或获准后移除。首版即未获授权的 owner 按“要求是 advisor、
// 本版弱化了它”记入，之后走同一规则，否则该版被取代后没有任何声明能消除缺口。
// 要求只能因“被接手组的同等或更强项承接”或“有效 change 声明”离开原组。
func (v *acceptView) lineages(ctx strictCtx, approved map[string]bool) map[string]*groupLineage {
	v.transferred, v.handovers = map[string]bool{}, nil
	type step struct {
		g *acceptGroup
		h *acceptHandoff
	}
	var steps []step
	out := map[string]*groupLineage{}
	for _, k := range sortedKeys(v.groups) {
		out[k] = &groupLineage{required: map[string]reqEntry{}, pending: map[string]pendingReq{}}
		for _, h := range v.groups[k].executions() {
			if !h.unread && h.indexed() {
				steps = append(steps, step{v.groups[k], h})
			}
		}
	}
	slices.SortStableFunc(steps, func(a, b step) int { return a.h.m.deliveredFrom - b.h.m.deliveredFrom })

	for _, s := range steps {
		g, h, l := s.g, s.h, out[s.g.recipient]
		R, pending := l.required, l.pending
		takes := v.takeovers(g, h)
		cur := map[string]indexItem{}
		for _, it := range h.items {
			cur[it.ID] = it
		}
		prev := make(map[string]bool, len(R))
		for id := range R {
			prev[id] = true
		}
		for _, id := range sortedKeys(R) {
			P := R[id]
			H, ok := cur[id]
			if ok && H.Required && !weakens(P.item, H) {
				delete(pending, id)
				R[id] = newReq(H, h.m.Req)
				continue
			}
			if approved[changeKey(P.src, id, h.m.Req)] {
				delete(pending, id)
				if ok && H.Required {
					R[id] = newReq(H, h.m.Req)
				} else {
					delete(R, id)
				}
				continue
			}
			if ok && H.Required && H.Via == P.item.Via && H.Repo == P.item.Repo {
				if J := mergeRequirement(P.item, H); weakens(J, P.item) {
					P.item, P.adds = J, append(slices.Clone(P.adds), h.m.Req)
					R[id] = P
				}
			}
			// 本版未满足本组要求时，此前“只差接手组接受”的结论已不成立。
			if p, seen := pending[id]; seen {
				p.taker, p.blocked, p.granted = nil, false, false
				pending[id] = p
			} else {
				pending[id] = pendingReq{req: h.m.Req, code: "undeclared_change"}
			}
		}
		for _, id := range sortedKeys(cur) {
			H := cur[id]
			if prev[id] || !H.Required {
				continue
			}
			// 接手时经 change 声明获准的 owner 不再要求自绑定声明。
			carried := slices.ContainsFunc(takes, func(t takeover) bool {
				P, ok := out[t.from.recipient].required[id]
				return ok && approved[changeKey(P.src, id, h.m.Req)]
			})
			if ctx.hadAdvisor && H.Reviewer == "owner" && !carried && !approved[changeKey(h.m.Req, id, h.m.Req)] {
				pending[id] = pendingReq{req: h.m.Req, code: "reviewer_owner_unauthorized"}
				H.Reviewer = "advisor"
			}
			R[id] = newReq(H, h.m.Req)
		}

		for _, t := range takes {
			from := out[t.from.recipient]
			for _, id := range sortedKeys(from.required) {
				P := from.required[id]
				H, ok := cur[id]
				_, open := pending[id]
				// 接手方仍要求该项时，必须已被它接受；change 声明只批准变更，不代替接受。
				needed, granted := ok && H.Required, approved[changeKey(P.src, id, h.m.Req)]
				unaccepted := needed && (open || R[id].src != h.m.Req)
				if unaccepted || !granted && (!needed || weakens(P.item, H)) {
					p, seen := from.pending[id]
					if !seen {
						p = pendingReq{req: h.m.Req, code: "undeclared_change"}
					}
					p.taker, p.blocked, p.granted = g, unaccepted && (granted || !weakens(P.item, H)), granted
					from.pending[id] = p
					continue
				}
				delete(from.required, id)
				delete(from.pending, id)
				if src := t.from.execBefore(h.m.deliveredFrom, func(x *acceptHandoff) bool { return x.indexed() }); src != nil {
					v.transferred[transferKey(src.m.Req, id)] = true
				}
				v.handovers = append(v.handovers, handover{from: t.from.recipient, to: g.recipient, req: h.m.Req, id: id})
			}
		}
	}
	return out
}

func transferKey(source, id string) string { return source + "\x00" + id }

// strictSource 是严格判定使用的索引来源：已移出本组的项视为非必需。只在 requirementGaps 之后使用；
// 普通报告仍按原索引输出。
func (v *acceptView) strictSource(g *acceptGroup) *acceptHandoff {
	ec := g.execCur()
	if ec == nil || !slices.ContainsFunc(ec.items, func(it indexItem) bool { return v.transferred[transferKey(ec.m.Req, it.ID)] }) {
		return ec
	}
	h := *ec
	h.items = slices.Clone(ec.items)
	for i := range h.items {
		if v.transferred[transferKey(ec.m.Req, h.items[i].ID)] {
			h.items[i].Required = false
		}
	}
	return &h
}

// changeFix 给出待决项的补救提示。声明能否生效直接问 judgeDecl，避免另写一套存活规则而提示出照做也无效的声明。
// 来源即 target 或声明已获准时，再发一次不会改变结果，只提示发新交接；首次 owner 的自绑定声明（ACC-32）除外。
// toTaker 表示提示只要求接手组行动。
func (v *acceptView) changeFix(g *acceptGroup, r reqEntry, id string, p pendingReq, conflict bool, approved map[string]bool) (fix string, toTaker bool) {
	src, taker := r.src, p.taker
	covers := reqCovers(r)
	if taker != nil {
		if tc := taker.execCur(); tc != nil {
			d := acceptDecl{kind: "change", handoff: src, id: id, target: tc.m.Req,
				msg: ledgerMessage{message: message{To: taker.recipient}}}
			if state, _ := v.judgeDecl(&d, nil); state == "valid" {
				spent := approved[changeKey(src, id, tc.m.Req)]
				switch {
				case !spent && !conflict:
					return fmt.Sprintf(L("向 %s 发 change 声明（handoff=%s、id=%s、target=%s），或给 %s 发带完整索引的新交接，该项不弱于来源交接 %s"),
						taker.recipient, src, id, tc.m.Req, taker.recipient, src) + covers, true
				case !spent:
					return fmt.Sprintf(L("向 %s 发 change 声明（handoff=%s、id=%s、target=%s）"), taker.recipient, src, id, tc.m.Req), true
				case !conflict:
					return fmt.Sprintf(L("给 %s 发带完整索引的新交接，该项不弱于来源交接 %s"), taker.recipient, src) + covers, true
				}
			}
		}
	}
	restore := L("发带完整索引的新交接恢复：") + restoreCond(r)
	d := acceptDecl{kind: "change", handoff: src, id: id, target: g.execCur().m.Req,
		msg: ledgerMessage{message: message{To: g.recipient}}}
	selfBound := p.code == "reviewer_owner_unauthorized" && p.req == src
	if src == d.target && !selfBound || approved[changeKey(src, id, d.target)] {
		return fmt.Sprintf(L("给 %s %s"), g.recipient, restore), false
	}
	if state, _ := v.judgeDecl(&d, nil); state == "valid" {
		return fmt.Sprintf(L("补发 change 声明（handoff=%s、id=%s、target=%s），或%s"), src, id, d.target, restore), false
	}
	target := d.target
	d.target = ""
	if state, _ := v.judgeDecl(&d, nil); state == "valid" {
		return fmt.Sprintf(L("target %s 已失效，%s；或在该新交接内联 change 声明（handoff=%s、id=%s）"), target, restore, src, id), false
	}
	return fmt.Sprintf(L("来源交接 %s 无法再绑定声明，%s"), src, restore), false
}

// reqCovers 是照抄来源交接仍不够的条件。
func reqCovers(r reqEntry) string {
	covers := ""
	if len(r.adds) > 0 {
		covers = fmt.Sprintf(L("，并覆盖 %s 新增的要求"), strings.Join(r.adds, ", "))
	}
	if r.item.Reviewer == "advisor" {
		covers += L("，且 reviewer=advisor")
	}
	if r.orig.Waiver != "" && r.item.Waiver == "" {
		covers += L("，且不带 waiver")
	}
	return covers
}

// restoreCond 是恢复一项待决要求的新交接须满足的条件。
func restoreCond(r reqEntry) string {
	cond := L("该项须为必需，且 via、repo、base、paths、waiver 不弱于来源交接 %s")
	if r.orig.Waiver != "" && r.item.Waiver == "" {
		cond = L("该项须为必需，且 via、repo、base、paths 不弱于来源交接 %s")
	}
	return fmt.Sprintf(cond, r.src) + reqCovers(r)
}

// mergedReviewGaps：同一 repo 下两个及以上 Worker 组（取真实执行的索引来源）含必需 review 项时，须共享一个 review id，
// 其 repo/base/paths 一致且覆盖各组索引路径并集。
func (v *acceptView) mergedReviewGaps(add func(group, req, id, code, detail string)) {
	byRepo := map[string][]*acceptHandoff{}
	for _, k := range sortedKeys(v.groups) {
		ec := v.strictSource(v.groups[k])
		if ec == nil {
			continue
		}
		repos := map[string]bool{}
		for _, it := range ec.items {
			if it.Required && it.Via == "review" {
				repos[it.Repo] = true
			}
		}
		for _, r := range sortedKeys(repos) {
			byRepo[r] = append(byRepo[r], ec)
		}
	}
	for _, repo := range sortedKeys(byRepo) {
		if hs := byRepo[repo]; len(hs) >= 2 && !sharedReviewScope(hs, repo) {
			add(repo, "", "", "merged_review_scope", L("多个 Worker 组的必需 review 项没有共享的 id，或 repo/base/paths 不一致，或 paths 未覆盖各组索引路径的并集"))
		}
	}
}

func findReview(h *acceptHandoff, id, repo string) *indexItem {
	for i := range h.items {
		it := &h.items[i]
		if it.ID == id && it.Repo == repo && it.Required && it.Via == "review" {
			return it
		}
	}
	return nil
}

func sharedReviewScope(hs []*acceptHandoff, repo string) bool {
	unionAll := false
	var union []string
	for _, h := range hs {
		for _, it := range h.items {
			if it.Repo == repo {
				unionAll = unionAll || it.All
				union = append(union, it.Paths...)
			}
		}
	}
	union = normalizePaths(union)
	for _, ref := range hs[0].items {
		if ref.Repo != repo || !ref.Required || ref.Via != "review" {
			continue
		}
		shared := true
		for _, h := range hs[1:] {
			o := findReview(h, ref.ID, repo)
			if o == nil || o.Base != ref.Base || o.All != ref.All || !slices.Equal(o.Paths, ref.Paths) {
				shared = false
				break
			}
		}
		if shared && (ref.All || (!unionAll && subsetOf(union, ref.Paths))) {
			return true
		}
	}
	return false
}

// ---- 严格判定（#138 accept --strict）：在 requirementGaps 之上增加证据类缺口，只读，结果为结构化缺口 ----

// strictContext 从编组事实构造 strictCtx：在册 Advisor，或已停用实例中有 advisor。
func strictContext(t *Team) strictCtx {
	ctx := strictCtx{hadAdvisor: t.hasAdvisor(), hasAdvisor: t.hasAdvisor()}
	for _, x := range t.Retired {
		if ctx.retired == nil {
			ctx.retired = map[string]bool{}
		}
		ctx.retired[memberKey(x.Role, x.Instance)] = true
		if x.Role == "advisor" {
			ctx.hadAdvisor = true
		}
	}
	return ctx
}

// strictGaps 返回严格缺口与信息行（不计缺口）。只能用于严格模式的 view（evalAccept(..., true)）。
func (v *acceptView) strictGaps(ctx strictCtx) ([]acceptGap, []string) {
	gaps := v.requirementGaps(ctx)
	var infos []string
	if len(v.errs) > 0 {
		gaps = append(gaps, acceptGap{Code: "record_errors", Detail: fmt.Sprintf(L("存在 %d 条无法核对的记录（台账归属、证据块或正文），不能确认其中不含失败"), len(v.errs))})
	}
	if len(v.moved) > 0 {
		gap := acceptGap{Code: "moved_during_check", Detail: L("核对期间代码变化，快照相关判定不能沿用")}
		if v.movedUnreadable {
			gap.Detail = fmt.Sprintf(L("%s，快照相关判定不能沿用"), v.movedNote())
			gap.Fix = L("恢复代码目录，检查访问权限与基线后重新运行 accept --strict")
			if v.movedChanged {
				gap.Fix = L("恢复代码目录，检查访问权限与基线，停止改动代码后重新运行 accept --strict")
			}
		}
		gaps = append(gaps, gap)
	}
	if v.hasExecution() {
		gaps = append(gaps, v.strictItemGaps(ctx, &infos)...)
		gaps = append(gaps, v.strictRequestGaps()...)
		gaps = append(gaps, v.strictReviewAnswerGaps()...)
	} else if len(gaps) == 0 {
		infos = append(infos, L("无执行交接，严格检查通过"))
	}
	for i := range gaps {
		if gaps[i].Detail == "" {
			gaps[i].Detail = codeDetail(gaps[i].Code)
		}
		if gaps[i].Fix == "" {
			gaps[i].Fix = v.gapFix(ctx, gaps[i])
		}
		gaps[i].Detail += v.declNote(gaps[i])
	}
	return gaps, append(infos, v.handoverInfos()...)
}

func (v *acceptView) hasExecution() bool {
	for _, g := range v.groups {
		if len(g.executions()) > 0 {
			return true
		}
	}
	return false
}

// strictItemGaps 逐组检查真实执行的索引来源中的必需项（ACC-31 之外的证据判定）。
func (v *acceptView) strictItemGaps(ctx strictCtx, infos *[]string) []acceptGap {
	var out []acceptGap
	for _, k := range sortedKeys(v.groups) {
		g := v.groups[k]
		ec := v.strictSource(g)
		if ec == nil {
			continue
		}
		for _, it := range ec.items {
			if !it.Required {
				continue
			}
			req := ec.m.Req
			code, reqs, info := "", []string(nil), ""
			switch {
			case it.Waiver != "":
				if !v.waiverConfirmed(g, it) {
					code = "waiver_unconfirmed"
				}
			case it.Via == "ci" || it.Via == "browser" || it.Via == "manual":
				code, reqs = v.externalCheck(g, it)
			case it.Via == "review" && it.Reviewer == "owner":
				code, reqs, info = v.ownerCheck(ctx, g, it)
			default:
				code, reqs = v.advisorCheck(g, it)
			}
			if info != "" {
				*infos = append(*infos, info)
			}
			if code == "" {
				continue
			}
			if len(reqs) > 0 {
				req = strings.Join(reqs, ",")
			}
			out = append(out, acceptGap{Group: g.recipient, Req: req, ID: it.ID, Code: code})
		}
	}
	return out
}

func (v *acceptView) waiverConfirmed(g *acceptGroup, it indexItem) bool {
	for _, d := range v.decls {
		if d.kind == "waiver" && d.state == "valid" && d.msg.To == g.recipient && d.id == it.ID && d.snapValidity == "match" {
			return true
		}
	}
	return false
}

// coverReqs 返回同仓所有含同 id 必需 review 项的 Worker 组的真实执行来源请求号；审查请求的 reviews 必须全部覆盖。
func (v *acceptView) coverReqs(it indexItem) []string {
	var out []string
	for _, k := range sortedKeys(v.groups) {
		ec := v.strictSource(v.groups[k])
		if ec == nil {
			continue
		}
		for _, o := range ec.items {
			if o.ID == it.ID && o.Required && o.Via == "review" && o.Repo == it.Repo {
				out = append(out, ec.m.Req)
				break
			}
		}
	}
	return out
}

// advisorCheck 判定 local 项与 Advisor 审查的 review 项：任一有效候选 fail/blocked/not_run 即失败（与到达顺序无关）；
// 否则需要至少一条有效 pass，review 项的 pass 还须来自覆盖全部相关执行请求的审查。
func (v *acceptView) advisorCheck(g *acceptGroup, it indexItem) (string, []string) {
	need := []string(nil)
	if it.Via == "review" {
		need = v.coverReqs(it)
	}
	var fails []string
	pass, partial := false, false
	for _, c := range g.cands[it.ID] {
		if c.validity != "match" {
			continue
		}
		if c.ev.Result != "pass" {
			fails = append(fails, c.r.Req)
			continue
		}
		if it.Via == "review" && !coversAll(splitReqs(c.q.Fields["reviews"]), need) {
			partial = true
			continue
		}
		pass = true
	}
	switch {
	case len(fails) > 0:
		return "effective_failure", fails
	case pass:
		return "", nil
	case partial:
		return "merged_review_partial", nil
	}
	return "no_valid_pass", nil
}

// ownerCheck：reviewer=owner 先看 Advisor 证据；否则仅在编组无在册 Advisor 时允许有效 self_review 声明（单列为非独立）。
func (v *acceptView) ownerCheck(ctx strictCtx, g *acceptGroup, it indexItem) (string, []string, string) {
	code, reqs := v.advisorCheck(g, it)
	if code == "effective_failure" {
		return code, reqs, ""
	}
	if code == "" {
		return "", nil, ""
	}
	if ctx.hasAdvisor {
		return "owner_self_review_with_advisor", nil, ""
	}
	var fails, passes []string
	for _, d := range v.decls {
		if d.kind != "self_review" || d.state != "valid" || d.msg.To != g.recipient || d.id != it.ID || d.snapValidity != "match" {
			continue
		}
		if d.result == "fail" {
			fails = append(fails, d.msg.Req)
		} else {
			passes = append(passes, d.msg.Req)
		}
	}
	switch {
	case len(fails) > 0:
		return "effective_failure", fails, ""
	case len(passes) > 0:
		return "", nil, fmt.Sprintf(L("Owner 自审（非独立审查）：%s %s %s"), g.recipient, it.ID, passes[0])
	}
	return "no_valid_pass", nil, ""
}

// externalCheck：ci/browser/manual 项须当前候选为有效 pass 且被绑定的 external 声明确认；所有有效候选中的非 pass 结论都阻断。
func (v *acceptView) externalCheck(g *acceptGroup, it indexItem) (string, []string) {
	var fails []string
	for _, c := range g.cands[it.ID] {
		if (c.validity == "match" || c.validity == "external") && c.ev.Result != "pass" {
			fails = append(fails, c.r.Req)
		}
	}
	if len(fails) > 0 {
		return "effective_failure", fails
	}
	var row *acceptRow
	for i := range g.rows {
		if g.rows[i].item.ID == it.ID {
			row = &g.rows[i]
		}
	}
	if row == nil || row.cur == nil || row.cur.ev.Result != "pass" || row.validity != "external" {
		return "no_valid_pass", nil
	}
	for _, d := range v.decls {
		if d.kind == "external" && d.state == "valid" && d.msg.To == g.recipient && d.id == it.ID && d.evidence == row.cur.r.Req {
			return "", nil
		}
	}
	return "external_unconfirmed", nil
}

// snapshotGapsOnly 报告缺口是否只因当前代码与证据快照不同或代码目录读不到，而各必需项最近一次证据都是通过。任何一条不能证明即为 false。
func (v *acceptView) snapshotGapsOnly(gaps []acceptGap) bool {
	if len(gaps) == 0 || v.movedChanged {
		return false
	}
	gapped := map[[2]string]bool{}
	for _, g := range gaps {
		if g.Code != "no_valid_pass" && g.Code != "moved_during_check" {
			return false
		}
		gapped[[2]string{g.Group, g.ID}] = true
	}
	proven := false
	for _, k := range sortedKeys(v.groups) {
		g := v.groups[k]
		ec := v.strictSource(g)
		if ec == nil {
			continue
		}
		for _, it := range ec.items {
			if !it.Required {
				continue
			}
			// 只有 local 与 Advisor 审查项的缺口能由快照解释；其他类型靠声明放行，声明不能代替通过证据。
			explainable := it.Waiver == "" && (it.Via == "local" || it.Via == "review" && it.Reviewer != "owner")
			if !explainable && gapped[[2]string{g.recipient, it.ID}] {
				return false
			}
			// 声明里的失败也是失败，不论它的快照是否仍匹配、与通过证据谁先谁后。
			if slices.ContainsFunc(v.decls, func(d acceptDecl) bool {
				return d.kind == "self_review" && d.state == "valid" && d.msg.To == g.recipient && d.id == it.ID && d.result == "fail"
			}) {
				return false
			}
			c, ok := latestPass(g.cands[it.ID])
			if !ok {
				return false
			}
			if explainable {
				if !v.passStillHolds(it, c) {
					return false
				}
				proven = true
			}
		}
	}
	return proven
}

var fullSHARe = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// latestPass 返回当前候选，要求它是带 check 的 pass，且没有任何非 pass 候选可能仍然适用。
func latestPass(cands []acceptCand) (acceptCand, bool) {
	if len(cands) == 0 {
		return acceptCand{}, false
	}
	c := cands[len(cands)-1]
	if c.ev.Result != "pass" || strings.TrimSpace(c.ev.Check) == "" {
		return c, false
	}
	s, why := decodeSnapshot(c.ev.Snapshot)
	for _, o := range cands {
		if o.ev.Result == "pass" {
			continue
		}
		// 只有确实比对过代码、判定为代码已变的非通过结论才能忽略；其余情况都无法证明它不再适用。
		if o.cause != causeCodeChanged {
			return c, false
		}
		// 不比仓库路径：符号链接与大小写别名无法只凭字面区分，按同一份代码处理。
		f, oWhy := decodeSnapshot(o.ev.Snapshot)
		if why != "" || oWhy != "" || len(diffFields(s, f)) == 0 || maybeSameContent(s, f) {
			return c, false
		}
	}
	return c, true
}

// maybeSameContent 报告两份快照的差别是否可能只是同样的文件从 untracked 转成了已跟踪：
// untracked 路径集合不同、patch 也不同，且没有哪个共有路径的内容确实不同。
func maybeSameContent(a, b snapshot) bool {
	if a.PatchSha == b.PatchSha {
		return false
	}
	sums := map[string]string{}
	for _, f := range a.Untracked {
		sums[f.Path] = f.Sha256
	}
	common := 0
	for _, f := range b.Untracked {
		if sum, ok := sums[f.Path]; ok {
			if sum != f.Sha256 {
				return false
			}
			common++
		}
	}
	return common != len(a.Untracked) || common != len(b.Untracked)
}

// passStillHolds 报告这条 pass 是否只因代码已变或目录读不到而不匹配（或仍匹配），且审查范围完整。
func (v *acceptView) passStillHolds(it indexItem, c acceptCand) bool {
	if c.firstValidity != "match" && c.cause == causeOther {
		return false
	}
	// 目录读不到时没有做过仓库、base、paths 核对，只能按字面比对；base 允许写成 7 位以上的短 SHA。
	if c.cause == causeUnreadable {
		s, why := decodeSnapshot(c.ev.Snapshot)
		if why != "" || s.Repo != it.Repo || !pathsMatch(s.Paths, it) ||
			len(it.Base) < 7 || !fullSHARe.MatchString(s.Base) || !strings.HasPrefix(s.Base, it.Base) {
			return false
		}
	}
	return it.Via != "review" || coversAll(splitReqs(c.q.Fields["reviews"]), v.coverReqs(it))
}

// openState 返回请求的未结状态（WAITING、PAUSED、BLOCKED），已结或未送达返回空串。
func (v *acceptView) openState(req string) string {
	m, ok := v.last[req]
	if !ok || m.Fields["reply"] == "" || m.Delivery == "NOT_SENT" || m.Delivery == "UNKNOWN" {
		return ""
	}
	switch st := replyState(req, v.last, v.delivered, "WAITING"); st {
	case "WAITING", "PAUSED", "BLOCKED":
		return st
	}
	return ""
}

// lineageReqs 返回各组真实执行谱系中（execCur 及其后、未被取消或替代）的执行请求号。
func (v *acceptView) lineageReqs() map[string]bool {
	out := map[string]bool{}
	for _, g := range v.groups {
		ec := g.execCur()
		if ec == nil {
			continue
		}
		seen := false
		for _, h := range g.executions() {
			seen = seen || h == ec
			if seen && !v.dead[h.m.Req] {
				out[h.m.Req] = true
			}
		}
	}
	return out
}

// strictRequestGaps：当前谱系中的执行交接，以及引用它们的 Owner→Advisor 审查请求，仍未结时单列。
func (v *acceptView) strictRequestGaps() []acceptGap {
	lineage := v.lineageReqs()
	var out []acceptGap
	for _, k := range sortedKeys(v.groups) {
		g := v.groups[k]
		for _, h := range g.executions() {
			if lineage[h.m.Req] && v.openState(h.m.Req) != "" {
				out = append(out, acceptGap{Group: g.recipient, Req: h.m.Req, Code: "request_open"})
			}
		}
	}
	for _, m := range v.delivered {
		if kindOf(m.From) != "owner" || kindOf(m.To) != "advisor" || v.dead[m.Req] {
			continue
		}
		for _, p := range splitReqs(m.Fields["reviews"]) {
			if lineage[p] && v.openState(m.Req) != "" {
				out = append(out, acceptGap{Req: m.Req, Code: "request_open"})
				break
			}
		}
	}
	return out
}

// strictReviewAnswerGaps：已答复（REPLIED）的 Owner→Advisor 审查请求，若没有为任何相关必需 review 项贡献有效候选，单列。
func (v *acceptView) strictReviewAnswerGaps() []acceptGap {
	lineage := v.lineageReqs()
	var out []acceptGap
	for _, m := range v.delivered {
		if kindOf(m.From) != "owner" || kindOf(m.To) != "advisor" || v.dead[m.Req] {
			continue
		}
		relevant := false
		for _, p := range splitReqs(m.Fields["reviews"]) {
			if lineage[p] && v.reviewsRequired(p) {
				relevant = true
			}
		}
		if !relevant || replyState(m.Req, v.last, v.delivered, "WAITING") != "REPLIED" || v.answersRequired(m.Req, splitReqs(m.Fields["reviews"])) {
			continue
		}
		out = append(out, acceptGap{Req: m.Req, Code: "review_no_valid_answer"})
	}
	return out
}

// deadSourceFix：组的索引来源已取消或失效、要求仍留在本组时的补救；不适用时返回空串。
func (v *acceptView) deadSourceFix(group string) string {
	g := v.groups[group]
	if g == nil || g.execCur() == nil || !v.dead[g.execCur().m.Req] {
		return ""
	}
	execs := g.executions()
	return fmt.Sprintf(L("发给其他 Worker 的新交接带 replaces=%s，或给 %s 发带块的新交接恢复该项（删除或改弱时另声明 change）"), execs[len(execs)-1].m.Req, group)
}

func (v *acceptView) handoverInfos() []string {
	var out []string
	for i := 0; i < len(v.handovers); {
		h := v.handovers[i]
		ids := []string{h.id}
		for i++; i < len(v.handovers) && v.handovers[i].from == h.from && v.handovers[i].req == h.req; i++ {
			ids = append(ids, v.handovers[i].id)
		}
		out = append(out, fmt.Sprintf(L("%s 的 %s 已随 %s 的交接 %s 移出（接手或 change 声明）"), h.from, strings.Join(ids, ","), h.to, h.req))
	}
	return out
}

// declNote 为缺口附上最后一条本应消除它、却没有起作用的声明及原因。
func (v *acceptView) declNote(gap acceptGap) string {
	g := v.groups[gap.Group]
	if g == nil {
		return ""
	}
	kind := ""
	switch gap.Code {
	case "external_unconfirmed":
		kind = "external"
	case "waiver_unconfirmed":
		kind = "waiver"
	case "owner_self_review_with_advisor":
		kind = "self_review"
	case "no_valid_pass":
		if ec := g.execCur(); ec != nil && slices.ContainsFunc(ec.items, func(it indexItem) bool { return it.ID == gap.ID && it.Reviewer == "owner" }) {
			kind = "self_review"
		}
	case "undeclared_change", "reviewer_owner_unauthorized":
		kind = "change"
	}
	if kind == "" {
		return ""
	}
	req, why := "", ""
	for _, d := range v.decls {
		if d.kind != kind || d.id != gap.ID || (d.msg.To != gap.Group && g.handoffFor(d.handoff) == nil) {
			continue
		}
		reason := ""
		switch {
		case d.state != "valid":
			reason = d.why
		case d.snapValidity != "" && d.snapValidity != "match":
			reason = d.snapWhy
		case d.kind == "external":
			for _, row := range g.rows {
				if row.item.ID == gap.ID && row.cur != nil && row.cur.r.Req != d.evidence {
					reason = fmt.Sprintf(L("绑定的回报 %s 不是当前候选 %s"), d.evidence, row.cur.r.Req)
				}
			}
		}
		if reason != "" {
			req, why = d.msg.Req, reason
		}
	}
	if req == "" {
		return ""
	}
	return fmt.Sprintf(L("；声明 %s 未起作用：%s"), req, why)
}

// codeDetail 是严格判定缺口的说明文案（需求编码的 Detail 由 requirementGaps 给出）。
func codeDetail(code string) string {
	switch code {
	case "effective_failure":
		return L("存在有效的失败、阻塞或未执行结论；较晚的通过不能覆盖它")
	case "no_valid_pass":
		return L("缺少有效的通过证据")
	case "merged_review_partial":
		return L("审查请求没有覆盖同仓全部相关 Worker 组的执行请求，局部通过不计入")
	case "waiver_unconfirmed":
		return L("豁免缺少有效的 waiver 声明，或快照与当前代码不符")
	case "owner_self_review_with_advisor":
		return L("编组有在册 Advisor，不能以 Owner 自审代替独立审查")
	case "external_unconfirmed":
		return L("外部证据缺少绑定当前候选回报的 external 确认")
	case "request_open":
		return L("相关请求仍在等待、暂停或阻塞")
	case "review_no_valid_answer":
		return L("审查请求已答复，但答复没有为任何相关必需 review 项贡献有效候选")
	}
	return code
}

// gapFix 按证据来源、请求是否已结、收件人是否已停用给出补救提示；要求类缺口的提示已由 groupGaps 给出。
// 提示里不加反引号（会被 shell 当命令替换），照做不得抹掉失败结论或让必需要求消失。
func (v *acceptView) gapFix(ctx strictCtx, gap acceptGap) string {
	switch gap.Code {
	case "control_block", "index_incomplete":
		return permanentFix()
	case "body_unreadable":
		return remedy(gap.Code)
	case "declaration_malformed":
		return v.malformedFix(ctx, gap.Req)
	case "merged_review_scope":
		return v.mergedScopeFix(ctx, gap.Group)
	case "review_no_valid_answer":
		to := v.last[gap.Req].To
		again := fmt.Sprintf(L("发新审查请求带 replaces=%s"), gap.Req)
		if !ctx.retired[to] {
			again = fmt.Sprintf(L("请 %s 对请求 %s 补一份带 review 证据的答复，或"), to, gap.Req) + again
		}
		return needAdvisor(ctx, again)
	}

	group := gap.Group
	if gap.Code == "no_index" {
		group = v.last[gap.Req].To
	}
	if gap.Code == "request_open" && group == "" {
		if ctx.retired[v.last[gap.Req].To] {
			return needAdvisor(ctx, fmt.Sprintf(L("发新审查请求带 replaces=%s"), gap.Req))
		}
		return remedy(gap.Code)
	}
	gone := ctx.retired[group]
	g := v.groups[group]
	if gap.Code == "empty_block" {
		if h := g.handoffFor(gap.Req); len(h.errs) > 0 {
			return permanentFix()
		}
	}
	if gap.Code == "backfill_invalid" {
		if gone {
			return v.retiredBackfillFix(ctx, group, gap.ID)
		}
		return remedy(gap.Code)
	}
	// 带项 id 的是证据类缺口。
	var item indexItem
	if gap.ID != "" {
		if fix := v.deadSourceFix(group); fix != "" {
			if gone {
				return v.takeoverFix([]string{group}, nil)
			}
			return fix
		}
		if ec := v.strictSource(g); ec != nil {
			if i := slices.IndexFunc(ec.items, func(it indexItem) bool { return it.ID == gap.ID }); i >= 0 {
				item = ec.items[i]
			}
		}
	}
	byAdvisor := item.Via == "review" && item.Reviewer != "owner"
	switch gap.Code {
	case "merged_review_partial":
		return needAdvisor(ctx, remedy(gap.Code))
	case "owner_self_review_with_advisor":
		return remedy(gap.Code)
	case "effective_failure":
		reqs := splitReqs(gap.Req)
		if kindOf(v.last[reqs[0]].From) == "advisor" {
			return needAdvisor(ctx, v.reviewFailureFix(item, reqs))
		}
		if gone {
			break
		}
		if kindOf(v.last[reqs[0]].From) == "owner" {
			return fmt.Sprintf(L("确认已修复后重新发 self_review 声明，消息带 replaces=%s；原消息整条失效，同一消息里的其他声明要一并重发"), gap.Req)
		}
		return v.workerFailureFix(group, reqs)
	case "no_valid_pass":
		if byAdvisor {
			return needAdvisor(ctx, remedy(gap.Code))
		}
		if !gone && !ctx.hasAdvisor && item.Via == "review" {
			return fmt.Sprintf(L("由 Owner 对当前代码发 self_review 声明（handoff=%s、id=%s）"), gap.Req, gap.ID)
		}
	}
	if gone {
		return v.takeoverFix([]string{group}, nil)
	}
	if gap.Code == "no_index" {
		return fmt.Sprintf(L("向原 Worker 补发带 nakama-acceptance 索引块的交接，并用 --set backfills=%s 关联该执行请求"), gap.Req)
	}
	return remedy(gap.Code)
}

func permanentFix() string {
	return L("历史记录已写坏，无法用新消息消除；由 Owner 核对并在任务记录中说明")
}

// needAdvisor 给需要派审查的提示补上前提。
func needAdvisor(ctx strictCtx, fix string) string {
	if ctx.hasAdvisor {
		return fix
	}
	return L("先加入一位 Advisor；") + fix
}

// takeoverFix：gone 里的组已停用，由其他 Worker 接手。replaces 列各组最后一个执行交接、仍未结的执行交接和 extra；
// 随目标交接一起失效的获准变更须重写，其来源组若仍可接手也要一并列入，否则重写的声明绑定不上。
func (v *acceptView) takeoverFix(gone, extra []string) string {
	groups := slices.Clone(gone)
	backfilled := v.backfilled()
	replaced := map[string]int{}
	// extra 可能是控制消息，不在执行交接里。
	for _, req := range extra {
		replaced[req] = v.last[req].deliveredFrom
	}
	var backfills, decls []string
	for i := 0; i < len(groups); i++ {
		g := v.groups[groups[i]]
		execs := g.executions()
		for j, h := range execs {
			if j == len(execs)-1 || !v.dead[h.m.Req] && v.openState(h.m.Req) != "" {
				replaced[h.m.Req] = h.m.deliveredFrom
			}
			if !h.unread && !h.indexed() && !backfilled[h.m.Req] {
				backfills = append(backfills, h.m.Req)
			}
		}
		for _, d := range v.decls {
			dst := g.handoffFor(d.target)
			if d.kind != "change" || d.state != "valid" || dst == nil {
				continue
			}
			if _, ok := replaced[d.target]; !ok && !slices.Contains(extra, d.msg.Req) {
				continue
			}
			bound := g.handoffFor(d.handoff) != nil
			for _, k := range sortedKeys(v.groups) {
				from := v.groups[k]
				if from == g || from.handoffFor(d.handoff) == nil {
					continue
				}
				if all := from.executions(); !slices.Contains(groups, k) && len(all) > 0 && all[len(all)-1].m.deliveredFrom < dst.m.deliveredFrom {
					groups = append(groups, k)
				}
				bound = slices.Contains(groups, k)
			}
			// 来源组之后另有交接时不能再接手，重写的声明绑定不上，不列。
			if line := fmt.Sprintf("(handoff=%s, id=%s)", d.handoff, d.id); bound && !slices.Contains(decls, line) {
				decls = append(decls, line)
			}
		}
	}
	reqs := sortedKeys(replaced)
	slices.SortStableFunc(reqs, func(a, b string) int { return replaced[a] - replaced[b] })
	fix := fmt.Sprintf(L("%s 已停用：由在册的其他 Worker 接手（优先选还没有交接的），发带完整索引的新交接，带 replaces=%s"), strings.Join(gone, ","), strings.Join(reqs, ","))
	if len(backfills) > 0 {
		fix += fmt.Sprintf(L("，另带 backfills=%s"), strings.Join(backfills, ","))
	}
	fix += fmt.Sprintf(L("，包含 %s 与接手者自己的全部必需项"), strings.Join(groups, ","))
	if len(decls) > 0 {
		fix += L("，并在该新交接内联重写 change 声明（省略 target）：") + strings.Join(decls, " ")
	}
	return fix
}

// retiredBackfillFix：组已停用时，只有目标仍是无块执行交接才能靠新交接消除。
func (v *acceptView) retiredBackfillFix(ctx strictCtx, group, target string) string {
	for _, k := range sortedKeys(v.groups) {
		h := v.groups[k].handoffFor(target)
		if h == nil || !h.isExec() || h.indexed() || h.unread {
			continue
		}
		if ctx.retired[k] {
			return v.takeoverFix([]string{k}, nil)
		}
		return fmt.Sprintf(L("给 %s 发带块的新交接，并用 --set backfills=%s 关联"), k, target)
	}
	return permanentFix()
}

// workerFailureFix：请求未结时不能提 replaces=<失败回报>，未恢复就重报会让请求停住，还会让之后的失败不计。
func (v *acceptView) workerFailureFix(group string, fails []string) string {
	var asked, open []string
	for _, r := range fails {
		q := v.last[r].Fields["responds_to"]
		if slices.Contains(asked, q) {
			continue
		}
		asked = append(asked, q)
		if v.openState(q) != "" {
			open = append(open, q)
		}
	}
	if len(open) > 0 {
		return fmt.Sprintf(L("先恢复并结清请求 %s，或给 %s 发新的带完整索引的交接"), strings.Join(open, ","), group)
	}
	fix := fmt.Sprintf(L("确认已修复后，由 %s 对请求 %s 重新回报，带 replaces=%s；原回报整份失效，须重报其中全部项（含其他失败项）"),
		group, strings.Join(asked, ","), strings.Join(fails, ","))
	// 恢复后的回报经 resumes 指向失败回报，会跟着失效，里面的失败也要重报。
	var resumed []string
	for _, m := range v.delivered {
		if m.From == group && m.Fields["status"] != "" && slices.Contains(fails, m.Fields["resumes"]) && requestLiveWith(v.dead, m.message) && !slices.Contains(resumed, m.Req) {
			resumed = append(resumed, m.Req)
		}
	}
	if len(resumed) > 0 {
		fix += fmt.Sprintf(L("；恢复后的回报 %s 也随之失效，其中的项须一并全部重报"), strings.Join(resumed, ","))
	}
	return fix + fmt.Sprintf(L("；或给 %s 发新的带完整索引的交接"), group)
}

// reviewFailureFix：新审查须覆盖原审查请求仍现行的全部执行请求，只覆盖本项会让同一回报里其他组的失败留下。
func (v *acceptView) reviewFailureFix(it indexItem, fails []string) string {
	lineage := v.lineageReqs()
	var asked []string
	reviews := v.coverReqs(it)
	for _, r := range fails {
		q := v.last[r].Fields["responds_to"]
		if slices.Contains(asked, q) {
			continue
		}
		asked = append(asked, q)
		for _, p := range splitReqs(v.last[q].Fields["reviews"]) {
			if lineage[p] {
				reviews = append(reviews, p)
			}
		}
	}
	slices.Sort(reviews)
	return fmt.Sprintf(L("修复后发新审查请求，带 replaces=%s，reviews 列全 %s；原审查答复整份失效，其中全部 review 项都要重新给结论"), strings.Join(asked, ","), strings.Join(slices.Compact(reviews), ","))
}

func (v *acceptView) malformedFix(ctx strictCtx, req string) string {
	m := v.last[req]
	gone := ctx.retired[m.To]
	switch {
	case m.Fields["handoff"] == "" && gone:
		// 原消息里绑定旧交接的声明改投给别人会被 send 拒绝；组里有执行交接时只能接手。
		if g := v.groups[m.To]; g != nil && len(g.executions()) > 0 {
			return v.takeoverDeclFix(m.To, req)
		}
		return fmt.Sprintf(L("原收件人已停用：改正后的声明消息发给其他在册 Worker，并带 replaces=%s"), req)
	case m.Fields["handoff"] == "":
		return fmt.Sprintf(L("改正后重发该消息的全部声明，并带 replaces=%s"), req)
	case gone:
		return v.takeoverFix([]string{m.To}, []string{req}) + L("；原来内联的有效声明一并重写")
	}
	return fmt.Sprintf(L("给 %s 发带完整索引的新交接，带 replaces=%s，原来内联的有效声明一并重写"), m.To, req)
}

// takeoverDeclFix 接手停用组，并把原声明消息 req 一并失效；其中仍有效的声明要重写。
func (v *acceptView) takeoverDeclFix(group, req string) string {
	fix := v.takeoverFix([]string{group}, []string{req})
	var again []string
	for _, d := range v.decls {
		if d.msg.Req == req && d.state == "valid" && d.kind != "change" {
			if line := fmt.Sprintf("%s(id=%s)", d.kind, d.id); !slices.Contains(again, line) {
				again = append(again, line)
			}
		}
	}
	if len(again) > 0 {
		fix += L("；原消息里仍有效的这些声明在接手后按新交接重新声明：") + strings.Join(again, " ")
	}
	return fix
}

func (v *acceptView) mergedScopeFix(ctx strictCtx, repo string) string {
	fix := remedy("merged_review_scope")
	var gone []string
	for _, k := range sortedKeys(v.groups) {
		ec := v.strictSource(v.groups[k])
		if ctx.retired[k] && ec != nil && slices.ContainsFunc(ec.items, func(it indexItem) bool {
			return it.Required && it.Via == "review" && it.Repo == repo
		}) {
			gone = append(gone, k)
		}
	}
	if len(gone) > 0 {
		return v.takeoverFix(gone, nil) + L("；") + fix
	}
	return fix
}

// remedy 是不随台账变化的补救文字。
func remedy(code string) string {
	switch code {
	case "ledger_unreadable":
		return L("修复台账读取权限后重新核对")
	case "handoff_without_block":
		return L("补发带索引块的补录交接，并用 --set backfills=<旧 req> 关联；改派给其他 Worker 时，由带 replaces 的新交接同时写 backfills")
	case "empty_block":
		return L("发带有效项的新交接并用 backfills 关联")
	case "body_unreadable":
		return L("只能恢复原正文文件后重新核对；补发新交接不能消除")
	case "backfill_invalid":
		return L("给该 Worker 发带块的新交接，改正 backfills 与 replaces")
	case "merged_review_scope":
		return L("给相关 Worker 各发新交接，统一必需 review 项的 id、repo、base，让 paths 覆盖各组路径并集；改 id 时在该交接内联 change 声明")
	case "no_valid_pass":
		return L("补派验证或审查，取得该项的有效通过证据")
	case "merged_review_partial":
		return L("补派审查，并在 reviews 中列全部相关执行 req")
	case "waiver_unconfirmed":
		return L("Owner 对当前代码重新发送 waiver 声明（快照需匹配）")
	case "owner_self_review_with_advisor":
		return L("改由 Advisor 独立审查")
	case "external_unconfirmed":
		return L("Owner 对当前候选的回报发送 external 声明确认")
	case "request_open":
		return L("等待、补读或处理该请求的回报后再判定")
	case "record_errors":
		return L("恢复丢失的正文后重新核对；写坏的历史行无法用新消息改正，由 Owner 核对并在任务记录中说明")
	case "moved_during_check":
		return L("代码在核对期间变化，重新运行 accept --strict")
	}
	return ""
}

// runAcceptStrict 先输出普通报告，再输出严格段；有缺口返回 errExit。
func (a *app) runAcceptStrict(sub, task string, snap snapFunc, ctx strictCtx) error {
	v := evalAccept(sub, task, snap, true)
	a.printAccept(v)
	gaps, infos := v.strictGaps(ctx)
	if len(gaps) == 0 {
		a.outf("%s\n", L("严格检查：满足"))
	} else {
		a.outf(L("严格检查：未满足（%d 项）\n"), len(gaps))
	}
	for _, in := range infos {
		a.outf("  %s\n", in)
	}
	for _, g := range gaps {
		a.outf(L("  [%s] %s %s %s：%s；补救：%s\n"), g.Code, g.Group, g.Req, g.ID, g.Detail, g.Fix)
	}
	if len(gaps) > 0 {
		return errExit
	}
	return nil
}

// coversAll 报告 have 是否包含 need 的全部请求号。
func coversAll(have, need []string) bool {
	for _, n := range need {
		if !slices.Contains(have, n) {
			return false
		}
	}
	return true
}

// reviewsRequired 报告某执行请求的真实执行交接中是否含必需 review 项。
func (v *acceptView) reviewsRequired(req string) bool {
	for _, g := range v.groups {
		if ec := v.strictSource(g); ec != nil && ec.m.Req == req {
			for _, it := range ec.items {
				if it.Required && it.Via == "review" {
					return true
				}
			}
		}
	}
	return false
}

// answersRequired 报告审查请求 req 是否为所引用组真实执行的必需 review 项归属了候选（不看快照是否放行）。
func (v *acceptView) answersRequired(req string, reviews []string) bool {
	for _, g := range v.groups {
		ec := v.strictSource(g)
		if ec == nil || !slices.Contains(reviews, ec.m.Req) {
			continue
		}
		for _, it := range ec.items {
			if !it.Required || it.Via != "review" {
				continue
			}
			for _, c := range g.cands[it.ID] {
				if c.q.Req == req {
					return true
				}
			}
		}
	}
	return false
}
