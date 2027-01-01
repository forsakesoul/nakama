package main

// usage 给面板和命令行汇总各编组当前任务与今天合计的用量。任务的交接、token、费用走 report 的采集与归并，
// 只把读会话记录换成增量缓存；不做严格判定，不写任何状态或成员记录。

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const usageSchema = 1

// TeamUsage.Scope 的取值。
const (
	usageScopeTask = "task"
	usageScopeTeam = "team"
)

// UsageInput 指明要汇总的编组任务。
type UsageInput struct {
	Runtime string `json:"runtime"`
	TeamID  string `json:"team_id"`
	TaskID  string `json:"task_id"` // 空：没有任务，只参与今天合计
}

// UsageAmount 是 token 与金额。
type UsageAmount struct {
	Tokens     *tokenUsage `json:"tokens"` // nil：读不到
	CostUSD    *float64    `json:"cost_usd"`
	LowerBound bool        `json:"lower_bound"`
	Reason     string      `json:"reason,omitempty"` // 稳定原因码
	// MissingRecords 只和 summary_overlap 一起出现：可能重复计算，同时还缺会话记录。
	MissingRecords bool `json:"missing_records,omitempty"`
}

// UsageCount 是次数。
type UsageCount struct {
	N          *int   `json:"n"`
	LowerBound bool   `json:"lower_bound"`
	Reason     string `json:"reason,omitempty"`
}

// MemberUsage 是一个成员在任务里的用量。
type MemberUsage struct {
	Key   string     `json:"key"`
	Talks UsageCount `json:"talks"` // 用户发给它几条
	// Active 是它在本任务里处理请求的时间；Running 时还在走。nil：没有处理过请求或读不出。
	Active  *int64 `json:"active_seconds,omitempty"`
	Running bool   `json:"running,omitempty"`
	UsageAmount
}

// TeamUsage 是一个编组当前任务的用量。
type TeamUsage struct {
	Input UsageInput `json:"input"`
	// Scope：task 为当前任务的用量，team 为编组累计；读不出编组时为空。
	Scope    string     `json:"scope,omitempty"`
	Handoffs UsageCount `json:"handoffs"`
	Talks    UsageCount `json:"talks"`
	UsageAmount
	Members []MemberUsage `json:"members"`
	// Timing 只在任务用量里有。
	Timing *TaskTiming `json:"timing,omitempty"`
}

// UsageSnapshot 是一次汇总。
type UsageSnapshot struct {
	AsOf  time.Time   `json:"as_of"`
	Today UsageAmount `json:"today"`
	Teams []TeamUsage `json:"teams"`
}

// 每个进程只能有一个读取器：Snapshot 期间改全局 GOGC，两个并发汇总会还原成错的值。
type usageReader struct {
	mu    sync.Mutex // 一次只做一个汇总
	a     *app
	cache *usageCache
	index *sessionIndex
	// totals 按编组缓存累计结果。
	totals map[string]usageTotal
}

func newUsageReader(a *app) *usageReader {
	return &usageReader{a: a, cache: newUsageCache(), index: newSessionIndex(), totals: map[string]usageTotal{}}
}

// child 是指向指定运行时的只读 app。
func (u *usageReader) child(ctx context.Context, runtime string) *app {
	c := &app{stdout: io.Discard, stderr: io.Discard, root: u.a.root, st: u.a.st.sub(runtime), transcripts: u.cache.reader(ctx), parsed: func(kind, path string) (*parsedTranscript, error) { return u.cache.load(ctx, kind, path) }, sessions: u.index.files, bgSession: u.index.bgSession, ownedLedger: u.index.ledger}
	c.rt = panelHost(runtime, io.Discard)
	c.historyEntries = func() ([]historyEntry, int, error) { return u.index.history(c.historyFile()) }
	return c
}

// Snapshot 汇总 inputs 指定的任务与今天全部编组的合计。
func (u *usageReader) Snapshot(ctx context.Context, inputs []UsageInput, now time.Time) (UsageSnapshot, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	// 解析记录的临时分配多：汇总期间让回收更勤，首次汇总的峰值内存少三成左右，CPU 基本不变。
	defer debug.SetGCPercent(debug.SetGCPercent(50))
	u.index.next()
	u.cache.begin()
	out := UsageSnapshot{AsOf: now, Teams: []TeamUsage{}}
	for _, in := range inputs {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		out.Teams = append(out.Teams, u.team(ctx, in, now))
	}
	today, err := u.today(ctx, now)
	if err != nil {
		return out, err
	}
	out.Today = today
	u.cache.release()
	return out, ctx.Err()
}

func (u *usageReader) team(ctx context.Context, in UsageInput, now time.Time) TeamUsage {
	out := TeamUsage{Input: in, Members: []MemberUsage{}}
	unreadable := func(why string) TeamUsage {
		out.Reason, out.Handoffs.Reason, out.Talks.Reason = why, why, why
		return out
	}
	if in.Runtime != "" && !validRuntime(in.Runtime) {
		return unreadable("team_invalid")
	}
	a := u.child(ctx, in.Runtime)
	t, err := a.st.load(in.TeamID)
	if err != nil {
		return unreadable("team_invalid")
	}
	if in.TaskID == "" {
		if a.isOrca() {
			return unreadable("orca_unsupported")
		}
		return u.total(ctx, a, t, in, now)
	}
	out.Scope = usageScopeTask
	sub, _, err := a.taskSubdir(t, in.TaskID, false)
	if err != nil {
		return unreadable("task_unreadable")
	}
	tasks := teamTasks(a, t)
	mark := usageMark(a, t, tasks, teamSources(a, t, tasks))
	if last, ok := u.cached(in, mark); ok {
		return last
	}
	before := u.cache.unsettled.Load()
	r, rows, err := a.collectReport(t, sub, in.TaskID, now)
	if err != nil {
		return unreadable("task_unreadable")
	}
	badLedger := slices.ContainsFunc(r.Errors, func(e reportError) bool { return e.Code == "bad_ledger_line" })
	n := r.Handoffs.Rounds
	out.Handoffs = UsageCount{N: &n}
	if badLedger {
		out.Handoffs.LowerBound, out.Handoffs.Reason = true, "bad_ledger_line"
	}

	talks, byMember := u.talks(a, t, in.TaskID, rows, now)
	out.Talks, out.Timing = talks, r.Timing
	out.CostUSD = r.CostUSD
	out.LowerBound = r.CostLowerBound || r.tokensLowerBound
	why := ""
	for _, m := range r.Members {
		said, ok := byMember[m.Key]
		if !ok {
			said.Reason = "no_session"
		}
		x := MemberUsage{Key: m.Key, Talks: said, Active: m.Busy, Running: m.working, UsageAmount: UsageAmount{Tokens: m.Tokens, CostUSD: m.CostUSD, LowerBound: m.LowerBound || m.CostLowerBound}}
		if m.TokensReason != nil {
			x.Reason = *m.TokensReason
		} else if len(m.CostReasons) > 0 {
			x.Reason = m.CostReasons[0]
		}
		out.Members = append(out.Members, x)
		if m.Tokens != nil {
			if out.Tokens == nil {
				out.Tokens = &tokenUsage{}
			}
			out.Tokens.add(*m.Tokens)
		}
		// 与 report 同一口径：没参加本任务又没有用量的成员不解释任务的缺口。
		took := len(m.Models) > 0 || slices.ContainsFunc(rows, func(row message) bool { return row.From == m.Key || row.To == m.Key })
		if why == "" && took && (x.LowerBound || x.Tokens == nil) {
			why = x.Reason
		}
	}
	if out.LowerBound || out.Tokens == nil {
		out.Reason = why
	}
	u.remember(ctx, in, mark, before, out)
	return out
}

// teamTasks 读编组任务目录里全部任务的台账。
func teamTasks(a *app, t *Team) map[string][]message {
	out := map[string][]message{}
	if !taskDirUsable(t) {
		return out
	}
	dirs, _ := readDir(t.TaskDir)
	for _, d := range dirs {
		if d.IsDir() && taskNameRe.MatchString(d.Name()) {
			out[d.Name()], _, _ = a.ledgerOf(filepath.Join(t.TaskDir, d.Name(), ledgerName), d.Name())
		}
	}
	return out
}

// talkWindow 是任务的对话时段：从上一任务台账末行之后（没有上一任务则从编组创建）到下一任务接手之前。
func talkWindow(a *app, t *Team, task string, tasks map[string][]message, now time.Time) (w timeRange, exact bool) {
	spans := map[string]timeRange{}
	for name, rows := range tasks {
		if s := ledgerSpan(rowTimes(rows)); !s.from.IsZero() {
			spans[name] = s
		}
	}
	// 已清理任务只剩历史小结。
	entries, _, _ := a.history()
	for _, e := range entries {
		if e.Runtime != a.runtimeName() || e.Team != t.TeamID || e.Start == nil || e.Task == task {
			continue
		}
		from, e1 := time.Parse(time.RFC3339, *e.Start)
		to, e2 := time.Parse(time.RFC3339, deref(e.End))
		if _, ok := spans[e.Task]; !ok && e1 == nil && e2 == nil {
			spans[e.Task] = timeRange{from, to.Add(time.Second)}
		}
	}
	me := spans[task]
	w = timeRange{to: now.Add(time.Second)}
	later := false
	for name, s := range spans {
		switch {
		case name == task:
		case !me.from.IsZero() && !s.to.After(me.from):
			if s.to.After(w.from) {
				w.from = s.to
			}
		// 与本任务并行的任务不算下一任务，否则本任务末行之后的话两边都不计。
		case !me.from.IsZero() && !s.from.Before(me.to):
			later = true
		}
	}
	// 之后还有任务时，本任务末行之后的话归下一任务。
	if later && me.to.Before(w.to) {
		w.to = me.to
	}
	if !w.from.IsZero() {
		return w, true
	}
	// 规则快照在建组时写入，之后可能重写（restore-rules）：晚于首行就不是建组时间。台账时间截到秒，留一秒余量。
	if fi, err := os.Stat(a.st.ruleFile(t.TeamID)); err == nil && (me.from.IsZero() || !fi.ModTime().After(me.from.Add(time.Second))) {
		w.from = fi.ModTime()
		return w, true
	}
	w.from = me.from
	return w, false
}

// memberSource 是一个成员可读的记录文件与缺口。
type memberSource struct {
	files map[string]string // 路径 → 引擎
	gap   string
	lost  bool // 整个成员读不到
}

// teamSources 按全部任务的台账与当前身份找出每个成员用过的会话记录。
func teamSources(a *app, t *Team, tasks map[string][]message) map[string]*memberSource {
	var rows []message
	for _, name := range slices.Sorted(maps.Keys(tasks)) {
		rows = append(rows, tasks[name]...)
	}
	engines := map[string]string{}
	for _, k := range t.members() {
		engines[k] = t.role(k).Engine
	}
	for _, x := range t.Retired {
		engines[memberKey(x.Role, x.Instance)] = x.Engine
	}
	recorded := a.recordedSessions(t.TeamID)
	for k := range recorded {
		if _, ok := engines[k]; !ok {
			engines[k] = ""
		}
	}
	used := map[string]bool{}
	for _, m := range rows {
		used[m.From] = true
		if !isCross(m.To) {
			used[m.To] = true
		}
	}
	for k := range used {
		if _, ok := engines[k]; !ok {
			engines[k] = ""
		}
	}
	out := map[string]*memberSource{}
	for key, engine := range engines {
		s := &memberSource{files: map[string]string{}}
		ids := a.memberSessions(t, rows, key)
		for _, id := range recorded[key] {
			if !slices.ContainsFunc(ids, func(x Ident) bool { return x.Kind == id.Kind && x.Session == id.Session }) {
				ids = append(ids, id)
			}
		}
		g, known := parseEngine(engine)
		unsupported := known && !readsUsage(g.kind())
		// 从没收发过又没有会话的停用实例不算缺口。
		if len(ids) == 0 && !used[key] && t.role(key) == nil {
			continue
		}
		switch {
		case a.isOrca():
			s.gap, ids = "orca_unsupported", nil
		case len(ids) == 0 && unsupported:
			s.gap = "unsupported_engine"
		case len(ids) == 0:
			s.gap = "no_session"
		}
		for _, id := range ids {
			if !readsUsage(id.Kind) {
				s.gap = "unsupported_engine"
				continue
			}
			files, main := a.filesOf(id)
			if !main {
				s.gap = "transcript_missing"
			}
			for _, f := range files {
				s.files[f] = id.Kind
			}
		}
		s.lost = s.gap != "" && len(s.files) == 0
		out[key] = s
	}
	return out
}

func (u *usageReader) talks(a *app, t *Team, task string, rows []message, now time.Time) (UsageCount, map[string]UsageCount) {
	tasks := teamTasks(a, t)
	tasks[task] = rows
	w, exact := talkWindow(a, t, task, tasks, now)
	team, byMember, _ := a.countTalks(teamSources(a, t, tasks), w)
	if !exact {
		team.LowerBound, team.Reason = true, "no_period"
	}
	return team, byMember
}

// today 是本地零点起全部编组（含已解散）成员会话的合计：先按文件去重，再按消息 id 合并，不是各任务小计相加。
func (u *usageReader) today(ctx context.Context, now time.Time) (UsageAmount, error) {
	y, m, d := now.Date()
	midnight := time.Date(y, m, d, 0, 0, 0, 0, now.Location())
	w := timeRange{midnight, farFuture}
	files := map[string]string{}
	reason := ""
	gap := func(why string) {
		if reason == "" {
			reason = why
		}
	}
	changed := func(path string) bool {
		fi, err := os.Stat(path)
		return err != nil || !fi.ModTime().Before(midnight)
	}
	var book priceBook
	cfg, err := loadConfig()
	if err != nil {
		return UsageAmount{}, err
	}
	book.cache = loadPriceCache(u.a.st.base().dir)
	if book.custom, err = cfg.tokenPrices(); err != nil {
		return UsageAmount{}, err
	}
	if book.overrides, err = cfg.priceModels(); err != nil {
		return UsageAmount{}, err
	}
	for _, rt := range runtimeNames {
		a := u.child(ctx, rt)
		for _, dir := range []string{a.st.teamsDir(), a.st.archiveDir()} {
			ents, err := readDir(dir)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				gap("team_invalid")
			}
			for _, e := range ents {
				if err := ctx.Err(); err != nil {
					return UsageAmount{}, err
				}
				id, ok := strings.CutSuffix(e.Name(), ".json")
				if !ok || !e.Type().IsRegular() || strings.Contains(e.Name(), ".tmp.") {
					continue
				}
				path := filepath.Join(dir, e.Name())
				t, err := u.index.team(a.st, path, id)
				if err != nil {
					if changed(path) {
						gap("team_invalid")
					}
					continue
				}
				tasks := teamTasks(a, t)
				// 缺口只算今天还在活动的编组：早年编组的记录被清掉不该让今天永远是下限。
				active := changed(path)
				for _, rows := range tasks {
					active = active || slices.ContainsFunc(rowTimes(rows), func(at time.Time) bool { return !at.Before(midnight) })
				}
				for _, s := range teamSources(a, t, tasks) {
					if active && s.gap != "" && s.gap != "no_session" {
						gap(s.gap)
					}
					maps.Copy(files, s.files)
				}
			}
		}
	}

	paths := slices.DeleteFunc(slices.Sorted(maps.Keys(files)), func(p string) bool { return !changed(p) })
	var used usageSet
	read, estimated, bad := 0, false, false
	for _, path := range paths {
		p, err := u.cache.load(ctx, files[path], path)
		if ctx.Err() != nil {
			return UsageAmount{}, ctx.Err()
		}
		if err != nil {
			gap(usageWhy(err))
		}
		if p == nil {
			continue
		}
		res := p.usage(w)
		read++
		estimated = estimated || res.estimated
		bad = bad || res.bad > 0
		if p.kind == "codex" && res.events == 0 {
			gap("no_token_events")
		}
		for _, x := range res.usage.records {
			used.add(*x)
		}
	}
	if bad {
		gap("transcript_bad_lines")
	}
	if estimated {
		gap("no_request_records")
	}
	if read == 0 && reason != "" {
		return UsageAmount{LowerBound: true, Reason: reason}, nil
	}
	sum := &reportMember{}
	sum.priceMember(used, book)
	if len(sum.CostReasons) > 0 {
		gap(sum.CostReasons[0])
	}
	return UsageAmount{Tokens: sum.Tokens, CostUSD: sum.CostUSD, LowerBound: reason != "", Reason: reason}, nil
}

func (a *app) cmdUsage(args []string) error {
	v, help, err := a.parseArgs(args, L("用法：nakama usage [--json]\n"), nil, []string{"--json"})
	if help || err != nil {
		return err
	}
	var inputs []UsageInput
	for _, rt := range runtimeNames {
		s := a.st.sub(rt)
		for _, id := range s.list() {
			in := UsageInput{Runtime: rt, TeamID: id}
			// 读不出的编组照样列出，由 Snapshot 给原因。
			if t, err := s.load(id); err == nil {
				in.TaskID = (&app{stdout: io.Discard, stderr: io.Discard, st: s}).currentTask(t)
			}
			inputs = append(inputs, in)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	snap, err := newUsageReader(a).Snapshot(ctx, inputs, time.Now())
	if err != nil {
		return a.fail("%v", err)
	}
	if _, ok := v["--json"]; ok {
		a.writeJSON(struct {
			Schema int `json:"schema"`
			UsageSnapshot
		}{usageSchema, snap})
		return nil
	}
	a.printUsage(snap)
	return nil
}

func (a *app) printUsage(s UsageSnapshot) {
	count := func(c UsageCount) string {
		switch {
		case c.N == nil:
			return "—"
		case c.LowerBound:
			return "≥" + strconv.Itoa(*c.N)
		}
		return strconv.Itoa(*c.N)
	}
	amount := func(x UsageAmount) (tokens, cost string) {
		tokens, cost = "—", "—"
		bound := ""
		if x.LowerBound {
			bound = "≥"
		}
		if x.Tokens != nil {
			tokens = bound + strconv.FormatInt(x.Tokens.Input+x.Tokens.CacheRead+x.Tokens.CacheWrite+x.Tokens.Output, 10)
		}
		if x.CostUSD != nil {
			cost = bound + "$" + strconv.FormatFloat(*x.CostUSD, 'f', 2, 64)
		}
		return tokens, cost
	}
	tokens, cost := amount(s.Today)
	a.outf(L("今天合计：tokens %s，费用 %s\n"), tokens, cost)
	for _, t := range s.Teams {
		tokens, cost := amount(t.UsageAmount)
		task := t.Input.TaskID
		if task == "" {
			task = "—"
		}
		if t.Scope == usageScopeTeam {
			a.outf(L("%s %s 编组累计：交接 %s，对话 %s，tokens %s，费用 %s"), t.Input.Runtime, t.Input.TeamID, count(t.Handoffs), count(t.Talks), tokens, cost)
		} else {
			a.outf(L("%s %s 任务 %s：交接 %s，对话 %s，tokens %s，费用 %s"), t.Input.Runtime, t.Input.TeamID, task, count(t.Handoffs), count(t.Talks), tokens, cost)
		}
		if t.Reason != "" {
			a.outf(" (%s)", t.Reason)
		}
		a.outf("\n")
	}
}
