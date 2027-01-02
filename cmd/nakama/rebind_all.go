package main

// rebind --all：Rex 重启后逐组接回。每组仍走单组流程与单组事务；这里只决定哪些组可以不经额外确认地处理，
// 并保证执行时看到的状态与列给用户的一致。

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// batchTeam 是一个有恢复需求的编组的只读快照。reason 非空表示不批量处理。
type batchTeam struct {
	id, cwd, reason string
	anchor          string // 锚点 block
	res             rebindResult
	mark            string // 编组记录与本次观测的整体指纹
	team            *Team  // 列清单时读到的记录
}

// teamPanes 记录每个 pane 被哪些编组引用，用于发现归属冲突。
func teamPanes(teams []*Team) map[string][]string {
	out := map[string][]string{}
	for _, t := range teams {
		seen := map[string]bool{}
		add := func(p string) {
			if p != "" && !seen[p] {
				seen[p] = true
				out[p] = append(out[p], t.TeamID)
			}
		}
		add(t.Anchor.PaneID)
		for _, k := range t.members() {
			add(string(t.role(k).Pane))
		}
	}
	return out
}

// membersAllClosed：成员全部关闭。与定时检查同一口径：这样的编组是旧账，该 reopen 或解散，不是待接回。
func (a *app) membersAllClosed(t *Team) bool {
	members := t.members()
	for _, k := range members {
		r := t.role(k)
		label, _ := a.rebindRoleBinding(r)
		if closed := a.paneClosedMark(t, r, label); closed == nil || !*closed {
			return false
		}
	}
	return len(members) > 0
}

// rexRecoveryNeeded：有成员停在重启后的状态，或锚点如此且成员未全部关闭。只读。
func (a *app) rexRecoveryNeeded(t *Team) bool {
	for _, k := range t.members() {
		if t.resting(k) != nil {
			continue
		}
		if label, _ := a.rebindRoleBinding(t.role(k)); label == "candidate" || label == "resumable" {
			return true
		}
	}
	anchor := a.rebindAnchorBinding(t)
	return (anchor == "candidate" || anchor == "unverified" && a.anchorDirDrifted(t)) && t.anchorRebindable(a.membersAllClosed(t))
}

// anchorDirDrifted：锚点已换 terminal 但当前目录与记录不同。这类编组接不回，仍要列出来并说明原因。
func (a *app) anchorDirDrifted(t *Team) bool {
	p, msg := a.anchorPaneCtx(t)
	return msg != "" && p.PaneID == t.Anchor.PaneID && p.TerminalID != "" && p.TerminalID != t.Anchor.TerminalID &&
		p.WorkspaceID == t.Anchor.WorkspaceID && p.TabID == t.Anchor.TabID && realPath(p.CWD) != t.Anchor.CWD
}

// batchScan 只读判断一个编组；need=false 表示没有恢复需求。
func (a *app) batchScan(t *Team, panes map[string][]string) (b batchTeam, need bool) {
	b = batchTeam{id: t.TeamID, cwd: t.CWD, anchor: t.Anchor.PaneID, team: t}
	unfinished := t.RebindPending != nil || t.Pending != nil && t.Pending.Step == "rex_resume"
	if !unfinished && !a.rexRecoveryNeeded(t) {
		return b, false
	}
	b.reason = a.batchReason(t, panes, &b)
	return b, true
}

func (a *app) batchReason(t *Team, panes map[string][]string, b *batchTeam) string {
	if t.RebindPending != nil {
		return L("有未完成的重绑计划")
	}
	if p := t.Pending; p != nil && p.Step == "rex_resume" {
		if msg := a.codexHeld(t, p.Role); msg != "" {
			return msg
		}
	}
	if msg := a.rebindApplicable(t, nil); msg != "" {
		return msg
	}
	used := []string{t.Anchor.PaneID}
	for _, k := range t.members() {
		r := t.role(k)
		if r.Identity.Session == "" {
			return fmt.Sprintf(L("角色 %s 缺少冻结会话"), k)
		}
		used = append(used, string(r.Pane))
	}
	if id := t.Anchor.Identity; id != nil && id.Session == "" {
		return fmt.Sprintf(L("角色 %s 缺少冻结会话"), "anchor")
	}
	for _, p := range used {
		if ids := panes[p]; len(ids) > 1 {
			return fmt.Sprintf(L("归属冲突：block %s 同时记录在编组 %s"), p, strings.Join(ids, ", "))
		}
	}
	out := a.stdout
	a.stdout = io.Discard
	res := a.observeRebind(t, rebindOpts{confirm: map[string]string{}, preflight: true})
	a.stdout = out
	b.res = res
	if len(res.problems) > 0 {
		return strings.Join(res.problems, L("；"))
	}
	// 只接受清单里明示的锚点 terminal 变化；其余确认一律留给单组处理。
	allowed := 0
	if res.anchorConfirm != "" {
		allowed = 1
	}
	if len(res.needArgs) > allowed {
		return L("需要单组确认：") + strings.Join(res.needNotes, L("；"))
	}
	host, ok := a.rt.(rex.Runtime)
	for _, r := range res.resumes {
		trusted, read := false, false
		if ok {
			trusted, read = host.TrustedResume(r.Pane)
		}
		switch {
		case !read:
			return fmt.Sprintf(L("无法读取 block %s 的恢复记录"), r.Pane)
		case trusted:
			return fmt.Sprintf(L("block %s 有 Rex 会自动执行的恢复记录但仍是空闲 shell（可能正在恢复）"), r.Pane)
		}
	}
	// 待接回成员的清单里只有 block 与会话；terminal 另记进指纹，列出后又重启过同样整组跳过。
	var shells []string
	for _, r := range res.resumes {
		p, _ := a.rt.Pane(r.Pane)
		shells = append(shells, p.TerminalID)
	}
	mark, err := json.Marshal(struct {
		Team                 *Team
		Steps                []RebindStep
		Resumes              []rexResumeNote
		AnchorOld, AnchorNew string
		AnchorIdent          *Ident
		AnchorClosed         bool
		Shells               []string
	}{t, res.steps, res.resumes, res.anchorOld, res.anchorNew, res.anchorIdent, res.anchorClosed, shells})
	if err != nil {
		return err.Error()
	}
	b.mark = string(mark)
	return ""
}

// rexTeams 加载当前 Rex 状态目录里的全部编组；读不出的编组记入 broken。
func (a *app) rexTeams() (teams []*Team, broken map[string]error, err error) {
	ids, err := a.st.listChecked()
	if err != nil {
		return nil, nil, err
	}
	broken = map[string]error{}
	for _, id := range ids {
		t, err := a.st.load(id)
		if err != nil {
			broken[id] = err
			continue
		}
		teams = append(teams, t)
	}
	return teams, broken, nil
}

// teamCLI 是针对某个编组的命令前缀；编组 ID 在别的运行时重名时带上 NAKAMA_RUNTIME。
func (a *app) teamCLI(id string) string {
	if a.idInOtherRuntime(id) {
		old := a.cliRuntime
		a.cliRuntime = a.runtimeName()
		defer func() { a.cliRuntime = old }()
	}
	return a.cliPrefix()
}

func (a *app) outBatchTeam(p batchTeam) {
	a.outf(L("编组 %s（cwd %s）\n"), p.id, p.cwd)
	for _, r := range p.res.resumes {
		a.outf(L("  %-7s block=%s 接回会话 %s\n"), r.Role, r.Pane, r.Session)
	}
	for _, s := range p.res.steps {
		if !sameIdent(s.New, s.Old) {
			a.outf("  %-7s block=%s terminal %s → %s\n", s.Role, s.Pane, s.Old.TerminalID, s.New.TerminalID)
		}
	}
	switch {
	case p.res.anchorClosed:
		a.outf(L("  anchor  block=%s 已关闭，记录保持不变\n"), p.anchor)
	case p.res.anchorChanged:
		a.outf("  anchor  block=%s terminal %s → %s\n", p.anchor, p.res.anchorOld, p.res.anchorNew)
	}
}

func (a *app) rebindAll(o rebindOpts) error {
	if v := os.Getenv("NAKAMA_RUNTIME"); v != "" && v != "rex" {
		return a.fail(L("rebind --all 只支持 Rex（当前 NAKAMA_RUNTIME=%s）。"), v)
	}
	a.useRuntime("rex")
	return a.rebindAllOn(o)
}

// rebindAllOn 是选定运行时之后的部分；面板里的一次接回用同一份扫描、清单与执行。
func (a *app) rebindAllOn(o rebindOpts) error {
	host, ok := a.rt.(rex.Runtime)
	if ok {
		_, _, ok = host.Instance()
	}
	if !ok {
		return a.fail(L("无法连接当前的 Rex server。"))
	}
	teams, broken, err := a.rexTeams()
	if err != nil {
		return a.fail("%v", err)
	}
	panes := teamPanes(teams)
	var ready, manual []batchTeam
	var settled []string
	// 列清单只读，每次查 block 都重新列举太慢；据此输入的锁内复核与执行换回逐次查询。
	tracked, listFailed := host.TrackListing()
	a.rt = tracked.ReadOnlySnapshot()
	defer func() { a.rt = host }()
	for _, t := range teams {
		p, need := a.batchScan(t, panes)
		switch {
		case !need:
			settled = append(settled, t.TeamID)
		case p.reason == "":
			ready = append(ready, p)
		default:
			manual = append(manual, p)
		}
	}
	a.rt = host
	// 列不出 block 时每个成员都像不需要恢复，不能据此说“没有需要恢复”。
	if listFailed() {
		return a.fail(L("列举 Rex 的 session 或 block 失败；未执行。"))
	}
	// 已经接回的编组也补扫一次排队记录：要问的先等确认，取消和拒绝时不派；预检不写不派。
	sweep := func() {
		for _, id := range settled {
			a.redispatchQueued(id)
		}
	}
	for _, id := range sortedKeys(broken) {
		manual = append(manual, batchTeam{id: id, reason: broken[id].Error()})
	}
	if len(ready) == 0 && len(manual) == 0 {
		a.outf("%s", L("没有需要恢复的编组。\n"))
		if !o.preflight {
			sweep()
		}
		return nil
	}
	if len(ready) > 0 {
		a.outf(L("== 可批量接回：%d 组 ==\n"), len(ready))
		for _, p := range ready {
			a.outBatchTeam(p)
		}
	}
	if len(manual) > 0 {
		a.outf(L("== 不批量处理：%d 组 ==\n"), len(manual))
		for _, p := range manual {
			a.outf(L("编组 %s（cwd %s）\n"), p.id, p.cwd)
			a.outf(L("  原因：%s\n  单组处理：%s rebind --team %s --preflight\n"), p.reason, a.teamCLI(p.id), p.id)
		}
	}
	if a.hookBatchListed != nil {
		a.hookBatchListed()
	}
	record := func(result string, ids ...string) {
		if o.onResult != nil {
			for _, id := range ids {
				o.onResult(id, result)
			}
		}
	}
	for _, p := range manual {
		record("manual", p.id)
	}
	if o.preflight || len(ready) == 0 {
		if !o.preflight {
			sweep() // 没有可接回的编组，不用问
		}
		return nil
	}
	if !o.yes {
		switch {
		case o.beforeAsk != nil:
			o.beforeAsk()
		case !stdinIsTTY():
			return a.fail(L("非交互环境需要 --yes 确认；未执行。"))
		}
		var watches []func() bool
		for _, p := range ready {
			watches = append(watches, a.watchRebind(p.team, p.res))
		}
		// 全部接回才提前结束。
		yes, rejoined, err := a.confirmUnless(fmt.Sprintf(L("接回以上 %d 组？[y/N] "), len(ready)), func() bool {
			all := true
			for _, w := range watches {
				all = w() && all
			}
			return all
		})
		if rejoined {
			sweep()
			for _, p := range ready {
				record("skipped", p.id)
				a.redispatchQueued(p.id)
			}
			return nil
		}
		if err != nil || !yes || a.stop.Load() {
			a.outf("%s", L("已取消。\n"))
			return nil
		}
	}
	sweep()

	var done, unknown, skipped, notRun []string
	why := map[string]string{}
	for i, p := range ready {
		if a.stop.Load() {
			a.warnf(L("编组 %s 未执行：%s"), p.id, L("收到停止信号"))
			notRun, why[p.id] = append(notRun, p.id), L("收到停止信号")
			continue
		}
		a.outf(L("\n== 第 %d/%d 组：接回编组 %s ==\n"), i+1, len(ready), p.id)
		result, note := a.batchRun(p)
		why[p.id] = note
		switch result {
		case "done":
			done = append(done, p.id)
		case "unknown":
			unknown = append(unknown, p.id)
		case "skipped":
			a.warnf(L("编组 %s 已跳过：%s"), p.id, note)
			skipped = append(skipped, p.id)
		default:
			if note != "" {
				a.warnf(L("编组 %s 未执行：%s"), p.id, note)
			}
			notRun = append(notRun, p.id)
		}
	}
	record("done", done...)
	record("unknown", unknown...)
	record("skipped", skipped...)
	record("failed", notRun...)
	list := func(ids []string) string {
		if len(ids) == 0 {
			return "-"
		}
		return strings.Join(ids, " ")
	}
	a.outf(L("\n已恢复：%s\n未确认：%s\n已跳过：%s\n未执行：%s\n"), list(done), list(unknown), list(skipped), list(notRun))
	// 没接回的逐组写原因与下一步；执行过程的输出此时多半已经滚出屏幕。
	report := func(id, result, reason, next string) {
		a.outf(L("编组 %s：%s\n  原因：%s\n  下一步：%s\n"), id, result, cmp.Or(reason, L("没有拿到原因；见上面的输出")), next)
	}
	preflight := func(id string) string {
		return fmt.Sprintf(L("%s rebind --team %s --preflight"), a.teamCLI(id), id)
	}
	for _, id := range unknown {
		report(id, L("未确认"), why[id], fmt.Sprintf(L("到对应 block 核对后运行 %s rebind --team %s"), a.teamCLI(id), id))
	}
	for _, id := range skipped {
		report(id, L("已跳过"), why[id], preflight(id))
	}
	for _, id := range notRun {
		report(id, L("未执行"), why[id], preflight(id))
	}
	for _, p := range manual {
		report(p.id, L("不批量处理"), p.reason, preflight(p.id))
	}
	if len(unknown) > 0 {
		a.outf("%s", L("未确认的编组不会自动重发：到对应 block 核对后，按单组运行 rebind。\n"))
	}
	if len(unknown) > 0 || len(notRun) > 0 {
		return errExit
	}
	return nil
}

// lastError 原样转写，并记下最后一条 ERROR。
type lastError struct {
	w    io.Writer
	text string
}

func (l *lastError) Write(b []byte) (int, error) {
	if s, ok := strings.CutPrefix(string(b), "ERROR: "); ok {
		l.text = strings.TrimSpace(s)
	}
	return l.w.Write(b)
}

// batchRun 在锁内重新观测，与列出时一致才执行单组流程。返回 done、unknown、skipped（状态已变，不需要或不该执行）
// 或 failed（没能执行）。
func (a *app) batchRun(p batchTeam) (result, note string) {
	// 后进先出：先放锁，再重派排队的投递。
	recovered := false
	defer func() {
		if recovered {
			a.redispatchQueued(p.id)
		}
	}()
	defer a.unlockAll()
	// 单组流程的原因只写到标准错误；记下最后一条，结果里才说得出为什么没接回。
	old := a.stderr
	last := &lastError{w: old}
	a.stderr = last
	defer func() {
		a.stderr = old
		if note == "" && result != "done" {
			note = last.text
		}
	}()
	// 锁序 anchor → team，与单组一致。
	if a.lockRebind("anchor-"+p.anchor) != nil || a.lockRebind("team-"+p.id) != nil {
		return "failed", L("锁被占用")
	}
	teams, broken, err := a.rexTeams()
	if err != nil {
		return "failed", err.Error()
	}
	var t *Team
	for _, x := range teams {
		if x.TeamID == p.id {
			t = x
		}
	}
	if t == nil {
		if err := broken[p.id]; err != nil {
			return "failed", err.Error()
		}
		return "failed", L("编组记录已不可读")
	}
	host, ok := a.rt.(rex.Runtime)
	if !ok {
		return "failed", L("无法连接当前的 Rex server。")
	}
	tracked, listFailed := host.TrackListing()
	a.rt = tracked.ReadOnlySnapshot()
	cur, need := a.batchScan(t, teamPanes(teams))
	a.rt = host
	switch {
	case listFailed():
		return "failed", L("列举 Rex 的 session 或 block 失败")
	case !need:
		recovered = true
		return "skipped", settledText()
	case cur.reason != "":
		return "skipped", cur.reason
	case cur.mark != p.mark:
		return "skipped", L("列出之后状态有变化；重新运行 rebind --all 查看")
	}
	a.resumedPct = nil // 按成员键记录，不能带到下一组
	err = a.rebindLoaded(t, rebindOpts{team: p.id, confirm: map[string]string{}, confirmAnchor: cur.res.anchorConfirm})
	if err == nil {
		recovered = true
		return "done", ""
	}
	// 有过任何输入或落盘了待对账项，就不能说没执行。
	if now, loadErr := a.st.load(p.id); loadErr != nil || now.Pending != nil || now.RebindPending != nil || len(a.resumedPct) > 0 {
		return "unknown", ""
	}
	return "failed", ""
}
