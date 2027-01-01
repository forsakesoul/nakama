package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
)

// reopen：按编组 id 或角色名找回已关闭的角色，在新 pane 续接原会话。
// 不变量：一段会话任何时候只有一个写者；恢复命令只运行一次；不静默开出空白会话；不补发旧消息。
// 在册成员走「回到编组」（改写该成员的 pane 与冻结身份）；已停用成员与归档编组只打开历史对话，不写编组状态。

// pending 为 {role, reopen, UNKNOWN}：从 split 之前一直保留到观测到冻结会话。
const reopenStep = "reopen"

func reopenUsage() string {
	return L("用法：nakama reopen <编组 id | 角色名> [--member <成员键>]... [--all] [--yes]\n")
}

type reopenHit struct {
	runtime  string
	archived bool
	team     *Team
	member   string // 按角色名命中时的成员键
}

// reopenMember 是一个可查找的成员实例：在册、已停用，或归档编组里的成员。
type reopenMember struct {
	key, name, engine string
	retired           *RetiredRole
}

func (s store) archived(id string) string {
	return filepath.Join(s.archiveDir(), safeName(id)+".json")
}

func reopenMembers(t *Team) []reopenMember {
	var out []reopenMember
	for _, k := range t.members() {
		r := t.role(k)
		out = append(out, reopenMember{key: k, name: r.Name, engine: r.Engine})
	}
	for i := range t.Retired {
		x := &t.Retired[i]
		out = append(out, reopenMember{key: memberKey(x.Role, x.Instance), name: x.Name, engine: x.Engine, retired: x})
	}
	return out
}

func findReopenMember(t *Team, ref string) (reopenMember, bool) {
	for _, m := range reopenMembers(t) {
		if strings.EqualFold(m.key, ref) || m.name == ref {
			return m, true
		}
	}
	return reopenMember{}, false
}

// findReopen 先查各运行时的在册编组，一个都没有再查归档。id 只做精确匹配：编组 id，或记录过的角色名。
func (a *app) findReopen(id string) ([]reopenHit, error) {
	runtimes := runtimeNames
	if v := os.Getenv("NAKAMA_RUNTIME"); v != "" {
		if !validRuntime(v) {
			return nil, a.fail("%s", invalidRuntime(v))
		}
		runtimes = []string{v}
	}
	if rt := a.pinned[id]; rt != "" {
		runtimes = []string{rt}
	}
	for _, archived := range []bool{false, true} {
		var hits []reopenHit
		for _, rt := range runtimes {
			s := a.st.sub(rt)
			dir := s.teamsDir()
			if archived {
				dir = s.archiveDir()
			}
			ents, err := os.ReadDir(dir)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, a.fail(L("无法读取状态目录 %s：%v"), dir, err)
			}
			for _, e := range ents {
				name, ok := strings.CutSuffix(e.Name(), ".json")
				if !ok || !e.Type().IsRegular() || strings.Contains(e.Name(), ".tmp.") {
					continue
				}
				t, err := s.loadFrom(filepath.Join(dir, e.Name()), name)
				if err != nil {
					// 文件名就是所找的 id：不能当作没有记录。
					if name == id {
						return nil, a.fail("%v", err)
					}
					a.warnf("%v", err)
					continue
				}
				hit := reopenHit{runtime: rt, archived: archived, team: t}
				if t.TeamID != id {
					m, ok := findReopenMember(t, id)
					if !ok || m.name != id {
						continue
					}
					hit.member = m.key
				}
				hits = append(hits, hit)
			}
		}
		if len(hits) > 0 {
			return hits, nil
		}
	}
	return nil, nil
}

func (a *app) cmdReopen(args []string) error {
	id, refs, all, yes := "", []string(nil), false, false
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "-h" || arg == "--help":
			a.outf("%s", reopenUsage())
			return nil
		case arg == "--all":
			all = true
		case arg == "--yes":
			yes = true
		case arg == "--member":
			if i+1 >= len(args) {
				return a.fail(L("参数 %s 缺少取值"), arg)
			}
			i++
			refs = append(refs, args[i])
		case strings.HasPrefix(arg, "-") || id != "":
			return a.fail(L("未知参数：%s"), arg)
		default:
			id = arg
		}
	}
	if id == "" {
		return a.fail("%s", strings.TrimSpace(reopenUsage()))
	}
	if all && len(refs) > 0 {
		return a.fail(L("--all 与 --member 只能选一个。"))
	}
	id, err := a.teamArg(id)
	if err != nil {
		return err
	}
	hits, err := a.findReopen(id)
	if err != nil {
		return err
	}
	switch {
	case len(hits) == 0:
		return a.fail(L("没有 %s 的记录（状态目录 %s）。编组记录只在建组的那台机器上：请回到原机器运行，或找回原状态目录后设置 HERDR_PLUGIN_STATE_DIR。"), id, a.st.base().dir)
	case len(hits) > 1:
		for _, h := range hits {
			a.outf("  %s runtime=%s archived=%t member=%s cwd=%s\n", h.team.TeamID, h.runtime, h.archived, h.member, h.team.CWD)
		}
		return a.fail(L("%s 命中多条记录；用编组 id 指定，跨运行时同名时设置 NAKAMA_RUNTIME=<运行时>。"), id)
	}
	hit := hits[0]
	if hit.runtime == "orca" {
		return a.fail(L("编组 %s 运行在 Orca 上，reopen 暂不支持：Orca 无法确证终端已关闭。请在原工作目录用引擎自身的 resume 打开历史对话。"), hit.team.TeamID)
	}
	a.useRuntime(hit.runtime)
	cfg, err := loadConfig()
	if err != nil {
		return a.fail("%v", err)
	}
	a.piProvider, a.ccEnvFile, a.ccEnvFiles = cfg.piProvider(), cfg.ccEnvFile(), cfg.ccEnvFiles()

	t := hit.team
	var picked []reopenMember
	for _, ref := range refs {
		m, ok := findReopenMember(t, ref)
		if !ok {
			return a.fail(L("编组 %s 没有记录过成员 %s。"), t.TeamID, ref)
		}
		picked = append(picked, m)
	}
	if all {
		for _, m := range reopenMembers(t) {
			if m.retired == nil {
				picked = append(picked, m)
			}
		}
	}
	if len(picked) == 0 {
		a.listReopen(t, hit.archived, hit.member)
		return nil
	}
	return a.reopenPicked(t.TeamID, hit.archived, picked, yes)
}

// reopenPicked 按锁序取锁（anchor → 重设锚点时的新 anchor → team），重读状态后逐个处理；首个失败即停。
func (a *app) reopenPicked(id string, archived bool, picked []reopenMember, yes bool) error {
	path := a.st.file(id)
	if archived {
		path = a.st.archived(id)
	}
	t, err := a.st.loadFrom(path, id)
	if err != nil {
		return a.fail("%v", err)
	}
	newAnchor := ""
	if !archived {
		if err := a.lock("anchor-"+t.Anchor.PaneID, reopenStep); err != nil {
			return err
		}
		if a.allClosed(t) {
			if _, pane, rt := a.callerHost(); rt == a.runtimeName() && pane != "" {
				// Herdr 复用 pane ID 时调用者可能与旧锚点同号，这把锁已经持有。
				if pane != t.Anchor.PaneID {
					if err := a.lock("anchor-"+pane, reopenStep); err != nil {
						return err
					}
				}
				newAnchor = pane
			}
		}
	}
	if err := a.lock("team-"+id, reopenStep); err != nil {
		return err
	}
	if t, err = a.st.loadFrom(path, id); err != nil {
		return a.fail("%v", err)
	}
	// 上次没确认的那个成员先收尾：它的 pending 挡着其他成员。
	if p := t.Pending; p != nil && p.Step == reopenStep {
		sort.SliceStable(picked, func(i, j int) bool { return picked[i].key == p.Role && picked[j].key != p.Role })
	}
	rejoined := false
	for i, m := range picked {
		var err error
		cur, ok := findReopenMember(t, m.key)
		switch {
		case !ok:
			err = a.fail(L("编组 %s 没有记录过成员 %s。"), id, m.key)
		case archived || cur.retired != nil:
			err = a.openHistory(t, cur, yes)
		default:
			var did bool
			did, err = a.rejoin(t, cur.key, newAnchor, yes)
			rejoined = rejoined || did
		}
		if err != nil {
			var rest []string
			for _, x := range picked[i+1:] {
				rest = append(rest, x.key)
			}
			if len(rest) > 0 {
				a.warnf(L("在 %s 处停止，以下成员未执行：%s"), m.key, strings.Join(rest, ", "))
			}
			a.reopenFooter(t, rejoined)
			return err
		}
	}
	a.reopenFooter(t, rejoined)
	return nil
}

func (a *app) reopenFooter(t *Team, rejoined bool) {
	if !rejoined {
		return
	}
	a.outf("%s", L("此前未送达的消息不会自动重发：请用 status 核对后手工补发。\n"))
	// 后面的成员停在未确认的副作用上时 init 会拒绝。
	if p := t.Pending; p != nil && p.Delivery != "SENT" {
		return
	}
	// init 会把仍关闭的成员记为 stale，全部回来之后才建议运行。
	for _, k := range t.members() {
		if r := t.role(k); r.Pane != "" && r.Identity != nil && a.paneState(t, string(r.Pane), r.Identity.TerminalID) == paneClosed {
			a.outf(L("%s 仍处于关闭状态：先 reopen 它，再投递 [TEAM_UPDATE]。\n"), k)
			return
		}
	}
	a.outf(L("投递 [TEAM_UPDATE]：%s init --team %s\n"), a.cliPrefix(), t.TeamID)
}

// ---- pane 关闭证据 ----
type paneState int

const (
	paneOpen paneState = iota
	paneClosed
	paneUnreadable
)

// paneState：宿主明确报告不存在才算关闭。Herdr 会复用 pane ID，terminal 与 workspace/tab/cwd 同时对不上记录也算；
// 同一 tab 里换了 terminal 仍算存在（那是 rebind 的场景）。读不到绝不算关闭。
func (a *app) paneState(t *Team, pane, terminal string) paneState {
	if a.rt.PaneGone(pane) {
		return paneClosed
	}
	p, ok := a.rt.Pane(pane)
	if !ok {
		return paneUnreadable
	}
	differs := terminal != "" && p.TerminalID != "" && p.TerminalID != terminal
	// 复用了 workspace 号时，新 pane 可能拿到另一成员记录过的 ID：该 pane 已记给现在这个 terminal 的成员。
	if differs && slices.ContainsFunc(t.members(), func(k string) bool {
		r := t.role(k)
		return string(r.Pane) == pane && r.Identity != nil && r.Identity.TerminalID == p.TerminalID
	}) {
		return paneClosed
	}
	if a.named() && differs &&
		(p.WorkspaceID != t.Anchor.WorkspaceID || p.TabID != t.Anchor.TabID || realPath(p.CWD) != t.Anchor.CWD) {
		return paneClosed
	}
	return paneOpen
}

// recordedTerminal 是成员记录的 terminal：有冻结身份时以身份为准。
func recordedTerminal(r *Role) string {
	if r.Identity != nil {
		return r.Identity.TerminalID
	}
	return r.PaneTerminal
}

// allClosed：锚点与全部在册成员都已确证关闭，此时才允许把锚点改到调用者所在的 pane。
func (a *app) allClosed(t *Team) bool {
	if a.paneState(t, t.Anchor.PaneID, t.Anchor.TerminalID) != paneClosed {
		return false
	}
	for _, k := range t.members() {
		r := t.role(k)
		if r.Pane != "" && a.paneState(t, string(r.Pane), recordedTerminal(r)) != paneClosed {
			return false
		}
	}
	return true
}

// callerHost 返回调用者所在的宿主、pane 与运行时名，不改变当前选定的编组运行时；定位不到时 pane 为空。
func (a *app) callerHost() (runtime.Host, string, string) {
	st, rt, done, handle := a.st, a.rt, a.callerDone, a.callerH
	defer func() { a.st, a.rt, a.callerDone, a.callerH = st, rt, done, handle }()
	// 从 Herdr 状态根起按注入上下文重新选择，与不带 --team 的命令同一套规则。
	a.useRuntime("herdr")
	if a.selectHost() != nil {
		return nil, "", ""
	}
	return a.rt, a.callerPane(), a.runtimeName()
}

// ---- 共同前提 ----
// sessionBlocker 返回不能续接这段会话的原因（空串表示可以），warn 是放行时需要告知的限制。
func (a *app) sessionBlocker(t *Team, engineRaw string, id Ident) (reason, warn string) {
	if id.Session == "" || id.Kind == "" {
		return L("没有记录会话"), ""
	}
	if eng, ok := parseEngine(engineRaw); !ok || eng.kind() != id.Kind {
		return fmt.Sprintf(L("引擎 %s 与记录的会话种类 %s 不符"), engineRaw, id.Kind), ""
	}
	if msg := a.engineProblem(engineRaw); msg != "" {
		return msg, ""
	}
	if !isDir(t.CWD) {
		return fmt.Sprintf(L("工作目录不存在：%s（恢复该目录后重试）"), t.CWD), ""
	}
	if id.Kind == "qodercli" {
		return "", L("qoder 没有可查的会话记录，无法预先确认它仍在。")
	}
	if _, _, why := sessionTranscript(id.Kind, id.Session); why != "" {
		return fmt.Sprintf(L("找不到会话 %s 的对话记录（%s）"), id.Session, why), ""
	}
	return "", ""
}

// liveBlocker：会话仍在运行或无法证明已结束即拒绝。pi 没有可查证据，只有它接受 --yes。
func liveBlocker(id Ident, yes bool) string {
	switch l := probeSession(id.Kind, id.Session); {
	case l.state == sessionLive:
		return fmt.Sprintf(L("会话仍在运行（pid %d）"), l.pid)
	case l.state == sessionDead || id.Kind == "pi" && yes:
		return ""
	case id.Kind == "pi":
		return L("pi 无法确认该会话是否仍在运行；确认没有其他进程打开它之后加 --yes")
	}
	return L("无法确认该会话是否仍在运行")
}

func (a *app) resumeLine(teamID, engineRaw, kind, session string) (engine, int, string) {
	eng, _ := parseEngine(engineRaw)
	pct := launchCompactPct(thresholdKey(kind, engineRaw), engineRaw)
	return eng, pct, a.withCompactHint(eng, teamID).resumeCommand(a.piProvider, a.ccEnvFor(eng), pct, session)
}

// ---- 回到编组 ----
// rejoin 把一个在册成员接回新 pane。did 表示本次确实改写并恢复了该成员（已在线则为 false）。
func (a *app) rejoin(t *Team, key, newAnchor string, yes bool) (did bool, err error) {
	r := t.role(key)
	if p := t.Pending; p != nil && p.Step == reopenStep && p.Role == key {
		cleared, err := a.settleReopen(t, key, yes)
		if !cleared {
			return err == nil, err
		}
	}
	if p := t.Pending; p != nil && p.Delivery != "SENT" {
		if p.Step == reopenStep {
			return false, a.fail(L("成员 %s 的 reopen 尚未确认；先运行 %s reopen %s --member %s。"), p.Role, a.cliPrefix(), t.TeamID, p.Role)
		}
		return false, a.fail(L("编组 %s 有未确认的副作用（role=%s step=%s）：先用 status 核对处理，再 reopen。"), t.TeamID, p.Role, p.Step)
	}
	if r.Rest != nil && (r.Pane == "" || a.paneState(t, string(r.Pane), recordedTerminal(r)) != paneClosed) {
		return false, a.fail(L("%s 已收起，pane %s 还在：运行 %s wake --team %s --member %s。"), key, r.Pane, a.cliPrefix(), t.TeamID, key)
	}
	if label, _ := a.rebindRoleBinding(r); label == "bound" {
		// 身份一致不能证明期间没发生过别的事：stale 只在观测到一次真正的续接后清除（RB-10）。
		if r.Stale {
			return false, a.fail(L("%s：在线但已标记 stale，不能接收消息；关闭 pane %s 后重跑 reopen。"), key, r.Pane)
		}
		a.outf(L("%s 已在线（pane %s），未重新启动。\n"), key, r.Pane)
		return false, nil
	}
	if msg := rejoinBlocker(t, key); msg != "" {
		return false, a.fail("%s", msg)
	}
	reason, warn := a.sessionBlocker(t, r.Engine, *r.Identity)
	if reason != "" {
		return false, a.fail(L("%s：%s"), key, reason)
	}
	switch a.paneState(t, string(r.Pane), r.Identity.TerminalID) {
	case paneUnreadable:
		return false, a.fail(L("%s：宿主读不到 pane %s，不能当作已关闭。"), key, r.Pane)
	case paneOpen:
		// 会话在别处运行时不给手工命令：照着跑就是第二个写者。
		if l := probeSession(r.Identity.Kind, r.Identity.Session); l.state == sessionLive {
			return false, a.fail(L("%s：会话仍在运行（pid %d）"), key, l.pid)
		}
		_, _, cmd := a.resumeLine(t.TeamID, r.Engine, kindOf(key), r.Identity.Session)
		return false, a.fail(L("%s 的 pane %s 仍存在：先运行 %s rebind --team %s --preflight 核对。若其中已没有会话，可在该 pane 手工运行：%s"), key, r.Pane, a.cliPrefix(), t.TeamID, cmd)
	}
	if msg := liveBlocker(*r.Identity, yes); msg != "" {
		return false, a.fail(L("%s：%s"), key, msg)
	}
	if warn != "" {
		a.warnf("%s", warn)
	}
	base, anchor, msg := a.reopenBase(t, key, newAnchor)
	if msg != "" {
		return false, a.fail("%s", msg)
	}
	if a.interrupted() {
		return false, errExit
	}

	t.setPending(key, reopenStep, "UNKNOWN")
	if err := a.save(t); err != nil {
		return false, err
	}
	dir := "down"
	if kindOf(key) == "owner" {
		dir = "right"
	}
	np, ok := a.rt.Split(base, dir, t.CWD)
	if !ok || np.PaneID == "" {
		return false, a.fail(L("%s：split 失败；重跑 reopen 会重新开始。"), key)
	}
	p, ok := a.rt.Pane(np.PaneID)
	probe := *t
	if anchor != nil {
		probe.Anchor = *anchor
	}
	if !ok || p.TerminalID == "" {
		return false, a.fail(L("split 后无法读取 pane %s 的 terminal_id"), np.PaneID)
	}
	if msg := tabMismatch(&probe, p); msg != "" {
		return false, a.fail("%s", msg)
	}

	// 启动前就把 pane 与身份一次写入（状态校验要求二者同 pane）；pending 保留到观测到冻结会话为止。
	old := *r.Identity
	id := Ident{TerminalID: p.TerminalID, PaneID: np.PaneID, Kind: old.Kind, Session: old.Session}
	identity, launch := id, id
	r.Pane, r.PaneTerminal, r.Identity, r.LaunchIdentity, r.NativeCompactPct = NullStr(np.PaneID), p.TerminalID, &identity, &launch, 0
	r.Rest = nil
	record := RebindRecord{OpID: t.Pending.OpID, At: time.Now().UTC().Format(time.RFC3339), Result: "committed",
		Steps: []RebindStep{{Role: key, Pane: np.PaneID, Name: r.Name, Old: old, New: id, Result: "done"}}}
	if anchor != nil {
		record.AnchorOld, record.AnchorNew = t.Anchor.TerminalID, anchor.TerminalID
		t.Anchor = *anchor
	}
	t.Rebinds = append(t.Rebinds, record)
	t.markUpdate()
	if err := a.save(t); err != nil {
		return false, err
	}
	if !a.rt.Label(np.PaneID, key) {
		a.warnf(L("无法把 pane %s 的标签设为 %s（只影响显示）。"), np.PaneID, key)
	}

	// split 期间会话可能已在别处打开：紧挨 Run 再探一次。
	if msg := liveBlocker(identity, yes); msg != "" {
		return false, a.fail(L("%s：%s"), key, msg)
	}
	if a.interrupted() {
		return false, errExit
	}
	eng, pct, cmd := a.resumeLine(t.TeamID, r.Engine, kindOf(key), identity.Session)
	a.outf(L("  %s：在 pane %s 续接会话 %s\n"), key, np.PaneID, identity.Session)
	if !a.rt.Run(np.PaneID, a.hostedLine(t.TeamID, key, np.PaneID, r.Engine, cmd)) {
		return false, a.fail(L("无法在 pane %s 运行 %s 的恢复命令；未确认，不重发。到该 pane 查看后重跑 reopen。"), np.PaneID, key)
	}
	err = a.finishReopen(t, key, eng.injectedPct(pct))
	return err == nil, err
}

// noSession：成员未完成初始化或没有记录会话，只能 swap/drop（Owner 则重建编组）。
func noSession(r *Role) bool { return !r.Inited || r.Identity == nil || r.Identity.Session == "" }

// rejoinBlocker 是编组与成员记录层面的前提（不看宿主）。
func rejoinBlocker(t *Team, key string) string {
	if msg := teamRejoinBlocker(t); msg != "" {
		return msg
	}
	if noSession(t.role(key)) {
		return fmt.Sprintf(L("%s：未完成初始化或没有记录会话，无法续接。"), key)
	}
	return ""
}

// teamRejoinBlocker 是其中对全组一致的部分。
func teamRejoinBlocker(t *Team) string {
	switch {
	case t.Phase != "initialized" && t.Phase != "launched":
		return fmt.Sprintf(L("编组 phase=%s：只有 initialized 或 launched 的编组能接回成员。"), t.Phase)
	case t.RebindPending != nil:
		return fmt.Sprintf(L("编组 %s 有未完成的 rebind 计划；先完成或放弃后再 reopen。"), t.TeamID)
	}
	return ""
}

// reopenBase 选 split 起点：记录 tab 内的锚点，否则同一 tab 内的其他在册成员。
// 起点必须仍是记录的那个 pane：复用了记录 ID 的别家 pane 即使 tab 编号相同也不能用。
// 只有两者全部关闭时，才把锚点改到调用者 pane（anchor 非 nil）。
func (a *app) reopenBase(t *Team, key, newAnchor string) (base string, anchor *Anchor, msg string) {
	inTab := func(pane, terminal string) bool {
		p, ok := a.rt.Pane(pane)
		return ok && tabMismatch(t, p) == "" && a.paneState(t, pane, terminal) == paneOpen
	}
	if inTab(t.Anchor.PaneID, t.Anchor.TerminalID) {
		return t.Anchor.PaneID, nil, ""
	}
	for _, k := range t.members() {
		r := t.role(k)
		if p := string(r.Pane); k != key && p != "" && inTab(p, recordedTerminal(r)) {
			return p, nil, ""
		}
	}
	if !a.allClosed(t) {
		return "", nil, L("锚点与其他成员的 pane 都不在记录的 workspace/tab 内，且并非全部确证关闭；不猜测新位置。")
	}
	if newAnchor == "" {
		return "", nil, fmt.Sprintf(L("编组的 pane 已全部关闭：请在 %s 宿主中新开一个不属于任何编组、cwd 为 %s 的 pane，在里面运行 reopen。"), a.runtimeName(), t.CWD)
	}
	p, ok := a.rt.Pane(newAnchor)
	switch {
	case !ok || p.TerminalID == "" || p.WorkspaceID == "" || p.TabID == "":
		return "", nil, fmt.Sprintf(L("无法读取锚点 pane（%s）。拒绝继续。"), newAnchor)
	// 本组的 pane 已确证全部关闭，宿主可能把旧编号分给新 pane；别的编组记着这个编号仍然拒绝。
	case slices.ContainsFunc(a.st.findByPane(newAnchor), func(id string) bool { return id != t.TeamID }):
		return "", nil, fmt.Sprintf(L("当前 pane %s 已属于某个编组；请换一个空闲 pane 运行 reopen。"), newAnchor)
	case realPath(p.CWD) != t.CWD:
		return "", nil, fmt.Sprintf(L("当前 pane 的 cwd（%s）与编组工作目录（%s）不一致。"), p.CWD, t.CWD)
	}
	next := Anchor{PaneID: newAnchor, WorkspaceID: p.WorkspaceID, TabID: p.TabID, CWD: realPath(p.CWD), TerminalID: p.TerminalID}
	if o, ok := a.rt.Agent(newAnchor); ok && identOf(o).complete() {
		id := identOf(o)
		next.Identity = &id
	}
	return newAnchor, &next, ""
}

// settleReopen 处理上次未确认的 reopen，绝不再次输入命令。cleared=true 表示新 pane 已关闭、pending 已清，可从头开始。
func (a *app) settleReopen(t *Team, key string, yes bool) (cleared bool, err error) {
	r := t.role(key)
	if r.Identity == nil || r.Identity.Session == "" {
		return false, a.fail(L("%s：未完成初始化或没有记录会话，无法续接。"), key)
	}
	pane := string(r.Pane)
	switch a.paneState(t, pane, r.Identity.TerminalID) {
	case paneUnreadable:
		return false, a.fail(L("%s：宿主读不到 pane %s，不能当作已关闭。"), key, pane)
	case paneClosed:
		if msg := liveBlocker(*r.Identity, yes); msg != "" {
			return false, a.fail(L("%s：%s"), key, msg)
		}
		t.Pending = nil
		return true, a.save(t)
	}
	eng, pct, cmd := a.resumeLine(t.TeamID, r.Engine, kindOf(key), r.Identity.Session)
	if o, ok := a.observeAgent(pane); ok {
		id := identOf(o)
		if sameIdent(id, *r.Identity) {
			return false, a.finishReopen(t, key, eng.injectedPct(pct))
		}
		if id.Session == "" && id.TerminalID == r.Identity.TerminalID && id.Kind == r.Identity.Kind {
			return false, a.fail(L("%s：pane %s 尚未上报会话。在该 pane 发一条消息后重跑 reopen；仍未确认，不写入状态。"), key, pane)
		}
	}
	if l := probeSession(r.Identity.Kind, r.Identity.Session); l.state == sessionLive {
		return false, a.fail(L("%s：会话仍在运行（pid %d）"), key, l.pid)
	}
	return false, a.fail(L("%s 的恢复未确认，不重发。在 pane %s 里手工运行下面的命令后重跑 reopen，或关闭该 pane 后重跑：%s"), key, pane, cmd)
}

// awaitSession 观测手动启动的 agent 到就绪，并有界等待会话上报（首条 prompt 后才上报的引擎不等）。
func (a *app) awaitSession(rn, pane string, eng engine) (runtime.Agent, bool) {
	o, ok := a.awaitAgent(rn, pane)
	for tries := 1; ok && o.Session == "" && !eng.sessionAfterPrompt() && tries < pollTries(); tries++ {
		sleepFor(a.poll)
		if next, got := a.rt.Agent(pane); got {
			o = next
		}
	}
	return o, ok
}

// finishReopen 只在观测到完整冻结身份后清 pending 与 stale；Herdr 再恢复角色名。可重复执行。
func (a *app) finishReopen(t *Team, key string, pct int) error {
	r := t.role(key)
	pane, want := string(r.Pane), *r.Identity
	eng, _ := parseEngine(r.Engine)
	o, ok := a.awaitSession(key, pane, eng)
	if !ok {
		return a.fail(L("%s：pane %s 上未观测到 agent；恢复未确认，不重发。到该 pane 查看后重跑 reopen。"), key, pane)
	}
	id := identOf(o)
	if id.Session == "" && id.TerminalID == want.TerminalID && id.PaneID == want.PaneID && id.Kind == want.Kind {
		return a.fail(L("%s：pane %s 尚未上报会话。在该 pane 发一条消息后重跑 reopen；仍未确认，不写入状态。"), key, pane)
	}
	if !sameIdent(id, want) {
		return a.fail(L("%s：pane %s 观测到的身份与记录不一致（%s）；不记为已恢复。关闭该 pane 后重跑 reopen。"), key, pane, identDiff(want, id))
	}
	if dialog, read := a.startupDialog(pane); !read || dialog {
		return a.fail(L("%s：pane %s 仍停在启动对话框或屏幕读不到；处理后重跑 reopen。"), key, pane)
	}
	if a.named() && o.Name != r.Name {
		if o.Name != "" && o.Name != bridgeAutoName(t.CWD, id.TerminalID) {
			return a.fail(L("角色 %s pane %s 实例已有其他名字（%s）；拒绝，停止（UNKNOWN）。"), key, pane, o.Name)
		}
		if owner, state := a.rt.NameOwner(r.Name); state != "free" && !(state == "taken" && owner == pane) {
			return a.fail(L("%s：角色名 %s 被占用或无法确认归属；处理后重跑 reopen。"), key, r.Name)
		}
		if a.interrupted() {
			return errExit
		}
		renamed := a.rt.Rename(pane, r.Name)
		if o, ok = a.observeAgent(pane); !renamed || !ok || o.Name != r.Name || !sameIdent(identOf(o), want) {
			return a.fail(L("%s：恢复角色名 %s 未确认；重跑 reopen。"), key, r.Name)
		}
	}
	t.Pending = nil
	r.Stale, r.NativeCompactPct = false, pct
	if err := a.save(t); err != nil {
		return err
	}
	a.outf(L("%s 已回到编组：pane %s，可在编组内收发消息。\n"), key, pane)
	return nil
}

// ---- 只打开历史对话 ----
// memberSession 是历史成员记录的会话。已停用成员没有冻结身份：先取台账里同成员键、pane 与种类都相符的最近一行；
// 没有（重开后还没收发过消息就被换下）再取 rebinds 审计行里写到该 pane 的身份。
func (a *app) memberSession(t *Team, m reopenMember) Ident {
	if m.retired == nil {
		if r := t.role(m.key); r.Identity != nil {
			return *r.Identity
		}
		return Ident{}
	}
	eng, ok := parseEngine(m.engine)
	if !ok {
		return Ident{}
	}
	var found Ident
	latest := ""
	for _, task := range a.listTasks(t) {
		for _, row := range readLedger(filepath.Join(t.TaskDir, task.name)) {
			for _, c := range []struct {
				key string
				id  *Ident
			}{{row.From, row.Sender}, {row.To, row.Target}} {
				if c.key == m.key && c.id != nil && c.id.PaneID == m.retired.Pane && c.id.Kind == eng.kind() && c.id.Session != "" && row.At >= latest {
					found, latest = *c.id, row.At
				}
			}
		}
	}
	if found.Session != "" {
		return found
	}
	for i := len(t.Rebinds) - 1; i >= 0; i-- {
		if t.Rebinds[i].Result != "committed" {
			continue
		}
		for _, step := range t.Rebinds[i].Steps {
			if id := step.New; step.Role == m.key && id.PaneID == m.retired.Pane && id.Kind == eng.kind() && id.Session != "" {
				return id
			}
		}
	}
	return found
}

// recordedPaneLive：pi 没有可查的进程证据，但 down 和 swap 不关 pane，编组宿主仍能指出记录的 pane 里是否还是这段会话。
// 须在 a.rt 为编组宿主时调用；读不到按没有证据处理。
func (a *app) recordedPaneLive(id Ident) string {
	if id.Kind != "pi" || id.PaneID == "" || id.Session == "" {
		return ""
	}
	if o, ok := a.rt.Agent(id.PaneID); ok && o.Kind == id.Kind && o.Session == id.Session {
		return fmt.Sprintf(L("会话仍在记录的 pane %s 中运行"), id.PaneID)
	}
	return ""
}

// openHistory 在调用者旁边开一个窗口续接历史会话：不写编组状态、不占角色名。调用方持有 team 锁直到本次观测结束，
// 使同一归档的第二次 reopen 不能趁会话尚未上报时再开一个写者。
func (a *app) openHistory(t *Team, m reopenMember, yes bool) error {
	id := a.memberSession(t, m)
	reason, warn := a.sessionBlocker(t, m.engine, id)
	if reason == "" {
		reason = a.recordedPaneLive(id)
	}
	if reason == "" {
		reason = liveBlocker(id, yes)
	}
	if reason != "" {
		return a.fail(L("%s：%s"), m.key, reason)
	}
	if warn != "" {
		a.warnf("%s", warn)
	}
	eng, _, cmd := a.resumeLine(t.TeamID, m.engine, kindOf(m.key), id.Session)
	host, pane, rt := a.callerHost()
	if pane == "" || rt == "orca" {
		a.outf(L("%s：定位不到当前 pane，请自行在终端里运行（只打开历史对话，不属于编组，不能收发消息）：\n  cd %s && %s\n"), m.key, posixQuote(t.CWD), cmd)
		return nil
	}
	current := a.rt
	a.rt = host
	defer func() { a.rt = current }()
	if a.interrupted() {
		return errExit
	}
	np, ok := a.rt.Split(pane, "right", t.CWD)
	if !ok || np.PaneID == "" {
		return a.fail(L("%s：split 失败；未运行任何命令。"), m.key)
	}
	if msg := liveBlocker(id, yes); msg != "" {
		return a.fail(L("%s：%s"), m.key, msg)
	}
	if !a.rt.Run(np.PaneID, cmd) {
		return a.fail(L("无法在 pane %s 运行 %s 的恢复命令；未确认，不重发。到该 pane 查看。"), np.PaneID, m.key)
	}
	o, ok := a.awaitSession(m.key, np.PaneID, eng)
	if !ok || o.Kind != id.Kind || o.Session != "" && o.Session != id.Session {
		return a.fail(L("%s：恢复命令已运行，但 pane %s 上未确认到原会话；不重发，请到该 pane 查看。"), m.key, np.PaneID)
	}
	if o.Session == "" {
		a.warnf(L("%s：pane %s 尚未上报会话，发出第一条消息前无法核对。"), m.key, np.PaneID)
	}
	a.outf(L("%s 仅打开了历史对话（pane %s）：该窗口不属于编组，不能在其中收发消息。\n"), m.key, np.PaneID)
	return nil
}

// ---- 只读列表 ----
func (a *app) listReopen(t *Team, archived bool, only string) {
	kind := L("在册")
	if archived {
		kind = L("已归档")
	}
	a.outf(L("编组 %s（%s，runtime=%s）\n"), t.TeamID, kind, a.runtimeName())
	for _, m := range reopenMembers(t) {
		if only != "" && m.key != only {
			continue
		}
		state, cmd := a.reopenState(t, m, archived)
		note := ""
		if m.retired != nil {
			note = L("（已停用）")
		}
		a.outf("  %s%s engine=%s cwd=%s\n      %s\n", m.key, note, m.engine, t.CWD, state)
		if cmd != "" {
			a.outf("      %s\n", cmd)
		}
	}
}

// reopenState 返回给人看的状态与应运行的命令；只读。
func (a *app) reopenState(t *Team, m reopenMember, archived bool) (state, cmd string) {
	id := a.memberSession(t, m)
	self := fmt.Sprintf("%s reopen %s --member %s", a.cliPrefix(), t.TeamID, m.key)
	if id.Kind == "pi" {
		self += " --yes"
	}
	cannot := func(reason string) (string, string) { return fmt.Sprintf(L("无法续接：%s"), reason), "" }
	history := archived || m.retired != nil
	if !history {
		r := t.role(m.key)
		if r.Rest != nil && (r.Pane == "" || a.paneState(t, string(r.Pane), id.TerminalID) != paneClosed) {
			return L("已收起"), fmt.Sprintf("%s wake --team %s --member %s", a.cliPrefix(), t.TeamID, m.key)
		}
		if label, _ := a.rebindRoleBinding(r); label == "bound" {
			if r.Stale {
				return L("在线但 stale，不能接收消息：关闭该 pane 后重跑"), self
			}
			return L("在线"), ""
		}
		if p := t.Pending; p != nil && p.Step == reopenStep && p.Role == m.key {
			return L("上次 reopen 未确认：重跑对账，不重发命令"), self
		}
		if r.Identity == nil {
			return cannot(L("没有记录会话"))
		}
		if r.Pane != "" {
			switch a.paneState(t, string(r.Pane), id.TerminalID) {
			case paneUnreadable:
				return cannot(L("宿主读不到该 pane"))
			case paneOpen:
				return L("pane 仍在：用 rebind 处理"), fmt.Sprintf("%s rebind --team %s --preflight", a.cliPrefix(), t.TeamID)
			}
		}
		if msg := rejoinBlocker(t, m.key); msg != "" {
			return cannot(msg)
		}
	}
	reason, warn := a.sessionBlocker(t, m.engine, id)
	if reason == "" && history {
		reason = a.recordedPaneLive(id)
	}
	if reason == "" {
		// pi 恒为 unknown，列表里照常给出带 --yes 的命令。
		reason = liveBlocker(id, id.Kind == "pi")
	}
	if reason != "" {
		return cannot(reason)
	}
	state = L("已关闭，可回到编组")
	if history {
		state = L("仅可打开历史对话（不能在组内收发消息）")
	}
	if id.Kind == "pi" {
		state += L("；pi 无法确认会话是否仍在运行，需 --yes")
	}
	if warn != "" {
		state += L("；") + warn
	}
	return state, self
}
