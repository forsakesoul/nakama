package main

// 收起（rest）：手动让空闲成员的引擎进程退出，pane 与对话保留；回车、wake 或给它发消息时在原 pane 恢复同一段对话。
// 只支持 Rex 上的 Claude（cc、ccenv）。
// 不变量：一段会话任何时候最多一个写者；恢复命令对一个 op_id 最多运行一次；结果不明只观察、不再输入；
// 读不到绝不当作已收起、已关闭或已恢复。编组锁（anchor → team）只在改状态时持有，等待都在锁外。

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

const (
	restStopping = "stopping" // 已决定收起
	restRested   = "rested"   // 旧进程确证退出，且 rest-wait 已在前台等待
	restWaking   = "waking"   // 已放行恢复，尚未观测到原会话
)

// Rest 是成员的收起状态，nil 表示没有收起。
type Rest struct {
	At      string `json:"at"`    // 收起完成（未完成时为开始）时间，RFC3339 UTC；恢复期间不改，用来算离开时长
	Phase   string `json:"phase"` // stopping | rested | waking
	OpID    string `json:"op_id"`
	Head    string `json:"head,omitempty"`     // 收起时仓库 HEAD，读不到为空
	PhaseAt string `json:"phase_at,omitempty"` // 当前阶段起点
	// 本次收起的恢复命令统一注入的原生压缩比例，先写先得；收起期间改的配置下次启动才生效。
	ResumePct *int `json:"resume_pct,omitempty"`
}

// restHook 只供测试在并发窗口里插入另一方的动作。
var restHook = func(stage string) {}

func (r *Rest) enter(phase string) { r.Phase, r.PhaseAt = phase, nowStamp() }

func validRest(v any) bool {
	m, ok := v.(map[string]any)
	if !ok || !nonEmptyStr(m["at"]) || !nonEmptyStr(m["op_id"]) {
		return false
	}
	switch m["phase"] {
	case restStopping, restRested, restWaking:
	default:
		return false
	}
	for _, k := range []string{"head", "phase_at"} {
		if v, has := m[k]; has {
			if _, isStr := v.(string); !isStr {
				return false
			}
		}
	}
	if v, has := m["resume_pct"]; has {
		if _, isNum := v.(float64); !isNum {
			return false
		}
	}
	return true
}

func (t *Team) hasRest() bool {
	for _, r := range t.Roles {
		if r.Rest != nil {
			return true
		}
	}
	return false
}

// resting 按成员键取收起状态；成员不存在或没有收起时为 nil。
func (t *Team) resting(key string) *Rest {
	if r := t.role(key); r != nil {
		return r.Rest
	}
	return nil
}

func nowStamp() string { return time.Now().UTC().Format(time.RFC3339) }

// restAge 是收起了多久；phaseAge 是停在当前阶段多久。
func restAge(r *Rest) time.Duration { return sinceStamp(r.At) }

func phaseAge(r *Rest) time.Duration { return sinceStamp(cmp.Or(r.PhaseAt, r.At)) }

func sinceStamp(stamp string) time.Duration {
	at, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		return 0
	}
	return time.Since(at)
}

// anchorAmong：锚点 pane 就是 keys 里某个成员的 pane。
func (t *Team) anchorAmong(keys []string) bool {
	return slices.ContainsFunc(keys, func(k string) bool { return string(t.role(k).Pane) == t.Anchor.PaneID })
}

// restingAnchor：锚点在收起成员的 pane 上，那里没有引擎可观测，锚点记录保持不变。本次停用的成员不算。
func (t *Team) restingAnchor(retired map[string]bool) bool {
	return t.anchorAmong(slices.DeleteFunc(t.members(), func(k string) bool { return retired[k] || t.resting(k) == nil }))
}

// anchorRebindable：锚点变成 candidate 时是否提示重绑，attention、status、菜单与 rebind --all 共用。
// 整组已关闭是旧账；整组收起、锚点在收起成员的 pane 上由 wake 处理。有未完成的计划时照常提示。
func (t *Team) anchorRebindable(allClosed bool) bool {
	return t.RebindPending != nil || !allClosed && !t.allResting() && !t.restingAnchor(nil)
}

// allResting：在册成员全部收起。
func (t *Team) allResting() bool {
	keys := t.members()
	return len(keys) > 0 && !slices.ContainsFunc(keys, func(k string) bool { return t.resting(k) == nil })
}

// 各等待上限；测试改小。
var (
	restExitWait      = 15 * time.Second
	restWaiterWait    = 10 * time.Second
	restWithdrawAfter = 60 * time.Second
	restLockWait      = 10 * time.Second
)

// restRefusal 是带原因码的拒绝。
type restRefusal struct{ code, msg string }

func (r *restRefusal) Error() string { return fmt.Sprintf(L("%s：%s"), r.code, r.msg) }

func refuse(code, format string, v ...any) error {
	return &restRefusal{code, fmt.Sprintf(format, v...)}
}

// restLocks 按顺序有界重试取 mkdir 锁；release 只删本次建出的目录，不碰别人持有的锁。
func (a *app) restLocks(op string, keys ...string) (release func(), err error) {
	if err := mkdirSecure(a.st.locksDir()); err != nil {
		return nil, fmt.Errorf(L("无法创建锁目录 %s：%v"), a.st.locksDir(), err)
	}
	var held []string
	release = func() {
		for i := len(held) - 1; i >= 0; i-- {
			os.RemoveAll(held[i])
		}
		held = nil
	}
	deadline := time.Now().Add(restLockWait)
	for _, key := range keys {
		d := filepath.Join(a.st.locksDir(), safeName(key)+".lock")
		for {
			err := os.Mkdir(d, 0o700)
			if err == nil {
				break
			}
			if !errors.Is(err, fs.ErrExist) || time.Now().After(deadline) {
				release()
				return nil, refuse("lock_busy", L("无法获取锁 %s：另一进程可能正在操作，或存在遗留锁（不自动接管）。请人工核对后删除该目录。"), d)
			}
			time.Sleep(50 * time.Millisecond)
		}
		held = append(held, d)
		_ = os.WriteFile(filepath.Join(d, "owner"), []byte(fmt.Sprintf("%d %s\n", os.Getpid(), op)), 0o600)
	}
	return release, nil
}

// withRestTeam 在编组锁内重读状态并执行 fn；fn 自行保存。
func (a *app) withRestTeam(teamID, op string, fn func(t *Team) error) error {
	t, err := a.st.load(teamID)
	if err != nil {
		return err
	}
	release, err := a.restLocks(op, "anchor-"+t.Anchor.PaneID, "team-"+teamID)
	if err != nil {
		return err
	}
	defer release()
	cur, err := a.st.load(teamID)
	if err != nil {
		return err
	}
	if cur.Anchor.PaneID != t.Anchor.PaneID {
		return refuse("state_changed", "%s", L("编组状态在取锁期间变化；请重试。"))
	}
	return fn(cur)
}

// updateRest 仅当成员仍处于 op 这次收起时改写它的状态。
func (a *app) updateRest(teamID, key, op string, fn func(t *Team, r *Role) error) error {
	return a.withRestTeam(teamID, "rest", func(t *Team) error {
		r := t.role(key)
		if r == nil || r.Rest == nil || r.Rest.OpID != op {
			return refuse("state_changed", "%s", L("编组状态在取锁期间变化；请重试。"))
		}
		if err := fn(t, r); err != nil {
			return err
		}
		return a.save(t)
	})
}

// loadLaunchConfig 准备拼恢复命令需要的本地配置。
func (a *app) loadLaunchConfig() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	a.piProvider, a.ccEnvFile, a.ccEnvFiles = cfg.piProvider(), cfg.ccEnvFile(), cfg.ccEnvFiles()
	return nil
}

func restEngine(raw string) bool {
	g, ok := parseEngine(raw)
	return ok && (g.launcher == "cc" || g.launcher == "ccenv")
}

// restTargets 解析 --team 与 --member；省略成员时按 init 顺序（Owner 最后）返回全部在册成员。
func (a *app) restTargets(args []string, usage string) (t *Team, keys []string, all, help bool, err error) {
	v, help, err := a.parseArgs(args, usage, []string{"--team", "--member"}, nil)
	if help || err != nil {
		return nil, nil, false, help, err
	}
	id, err := a.resolveTeam(first(v["--team"]), "", "")
	if err != nil {
		return nil, nil, false, false, err
	}
	if t, err = a.st.load(id); err != nil {
		return nil, nil, false, false, a.fail("%v", err)
	}
	if !a.isRex() {
		return nil, nil, false, false, a.fail("%s", L("收起与恢复只支持 Rex 上的编组。"))
	}
	if err := a.loadLaunchConfig(); err != nil {
		return nil, nil, false, false, a.fail("%v", err)
	}
	var want []string
	for _, ref := range v["--member"] {
		key, err := a.memberRef(t, ref)
		if err != nil {
			return nil, nil, false, false, err
		}
		want = append(want, key)
	}
	for _, key := range t.initOrder() {
		if len(want) == 0 || slices.Contains(want, key) {
			keys = append(keys, key)
		}
	}
	return t, keys, len(want) == 0, false, nil
}

func (a *app) cmdRest(args []string) error {
	t, keys, all, help, err := a.restTargets(args, L("用法：nakama rest --team <id> [--member <成员键>]...\n"))
	if help || err != nil {
		return err
	}
	failed := false
	for _, key := range keys {
		if all && !restEngine(t.role(key).Engine) {
			a.outf(L("  %s：引擎 %s 不支持收起，跳过。\n"), key, t.role(key).Engine)
			continue
		}
		if a.interrupted() {
			return errExit
		}
		if err := a.restMember(t.TeamID, key); err != nil {
			failed = true
			a.outf(L("  %s：未收起（%s）\n"), key, err)
			continue
		}
		a.outf(L("  %s：已收起。在它的 pane 按回车、运行 %s wake --team %s --member %s，或给它发消息即可恢复。\n"), key, a.cliPrefix(), t.TeamID, key)
	}
	if failed {
		return errExit
	}
	return nil
}

func (a *app) restMember(teamID, key string) error {
	t, err := a.st.load(teamID)
	if err != nil {
		return err
	}
	if t.role(key) == nil {
		return refuse("not_member", L("编组 %s 没有在册成员 %s（已停用的实例不再收发消息）。"), teamID, key)
	}
	if rest := t.resting(key); rest != nil {
		switch rest.Phase {
		case restRested:
			return nil
		case restWaking:
			return refuse("waking", L("正在恢复；运行 %s wake --team %s --member %s 查看结果。"), a.cliPrefix(), teamID, key)
		}
		return a.reconcileStopping(t, key)
	}
	if err := a.restBlocker(t, key); err != nil {
		return err
	}
	ident := *t.role(key).Identity
	op := strconv.FormatInt(time.Now().UnixNano(), 10)
	head := gitHead(t.CWD)
	if err := a.withRestTeam(teamID, "rest", func(cur *Team) error {
		r := cur.role(key)
		if r == nil || r.Rest != nil || !r.deliverable() || !sameIdent(*r.Identity, ident) || r.TeamUpdate || cur.Pending != nil || cur.RebindPending != nil {
			return refuse("state_changed", "%s", L("编组状态在取锁期间变化；请重试。"))
		}
		now := nowStamp()
		r.Rest = &Rest{At: now, Phase: restStopping, OpID: op, Head: head, PhaseAt: now}
		return a.save(cur)
	}); err != nil {
		return err
	}
	// 输入门内只读核对，不取编组锁。
	var vetoed error
	sent, ran := false, false
	restHook("exit-gate")
	gate := a.withInputGate(ident, func() {
		cur, err := a.st.load(teamID)
		if err != nil {
			vetoed = err
			return
		}
		if rest := cur.resting(key); rest == nil || rest.OpID != op || rest.Phase != restStopping {
			vetoed = refuse("state_changed", "%s", L("编组状态在取锁期间变化；请重试。"))
			return
		}
		if vetoed = a.restBlocker(cur, key); vetoed != nil {
			return
		}
		if a.interrupted() {
			vetoed = errExit
			return
		}
		restHook("exit-typing")
		// 撤回方拿到过输入门就会落下同一个标记：之后不再输入。
		if !a.claimRest(op + ".exit") {
			vetoed = refuse("state_changed", "%s", L("编组状态在取锁期间变化；请重试。"))
			return
		}
		ran, sent = true, a.rt.Run(ident.PaneID, "/exit")
	})
	if gate != "" {
		vetoed = refuse(gate, "%s", L("输入锁不可用或正在压缩。"))
	}
	if !ran {
		if err := a.updateRest(teamID, key, op, func(_ *Team, r *Role) error { r.Rest = nil; return nil }); err != nil {
			return err
		}
		return vetoed
	}
	if !sent {
		return refuse("exit_unconfirmed", L("无法确认 /exit 是否已输入 pane %s；保持 stopping，重跑 rest 对账。"), ident.PaneID)
	}
	return a.finishStopping(teamID, key, op)
}

// restBlocker 是收起的准入条件（不含成员自己的收起状态）；读不准一律拒绝。
func (a *app) restBlocker(t *Team, key string) error {
	r := t.role(key)
	switch {
	case !restEngine(r.Engine):
		return refuse("engine_unsupported", L("引擎 %s 不支持收起（只支持 cc、ccenv）。"), r.Engine)
	case t.Phase != "initialized":
		return refuse("team_not_initialized", L("编组 phase=%s，只有 initialized 的编组能收起成员。"), t.Phase)
	case t.Pending != nil:
		return refuse("pending", "%s", L("编组有未确认的副作用，先核对处理。"))
	case t.RebindPending != nil:
		return refuse("rebind_pending", "%s", L("编组有未完成的重绑计划。"))
	case r.TeamUpdate:
		return refuse("team_update_pending", "%s", L("该成员还有待投递的 [TEAM_UPDATE]。"))
	case r.Stale:
		return refuse("stale", "%s", L("该成员已标记 stale。"))
	case !r.deliverable() || r.Identity.Session == "":
		return refuse("not_initialized", "%s", L("该成员未完成初始化或没有记录会话。"))
	}
	label, o := a.rebindRoleBinding(r)
	if label != "bound" {
		return refuse("not_bound", L("pane %s 上的身份与记录不一致或读不到（binding=%s）。"), r.Pane, label)
	}
	if o.Status != "idle" && o.Status != "done" {
		return refuse("busy", L("当前状态为 %s。"), o.Status)
	}
	if drift := launchDriftCodes(r, kindOf(key), a.observeProcess(r)); len(drift) > 0 {
		return refuse("launch_drift", L("进程启动参数与记录不一致（%s）。"), strings.Join(drift, ", "))
	}
	if mark := a.compactionMark(r); mark != "none" {
		return refuse("compacting", "%s", L("处于压缩窗口，或压缩状态读不出。"))
	}
	if why := a.composerVeto(*r.Identity); why != "" {
		return refuse(why, L("pane %s 停在对话框、输入框有内容或读不到。"), r.Pane)
	}
	if err := a.restTeamBlocker(t); err != nil {
		return err
	}
	return a.backgroundBlocker(r)
}

// restTeamBlocker：编组里还有未结请求或没送到的消息时不收起任何成员；台账读不全同样拒绝。
func (a *app) restTeamBlocker(t *Team) error {
	unreadable := func() error {
		return refuse("ledger_unreadable", "%s", L("任务目录或台账读不全，无法确认没有未结请求。"))
	}
	if t.TaskDir == "" {
		return nil
	}
	if taskDirState(t) != "" {
		return unreadable()
	}
	tasks, err := a.listTasksChecked(t)
	if err != nil {
		return unreadable()
	}
	dead := map[string]map[string]bool{}
	for _, k := range tasks {
		rows, problem := readLedgerChecked(filepath.Join(t.TaskDir, k.name))
		if problem != (ledgerProblem{}) {
			return unreadable()
		}
		dead[k.name] = deadRequests(rows)
	}
	for _, report := range a.taskReports(t) {
		for _, it := range report.Items {
			// 已被取消或替代、从未送出的消息不会再投递。
			if it.State == "NOT_SENT" && !requestLiveWith(dead[report.Name], it.msg) {
				continue
			}
			return refuse("open_request", L("请求 %s 仍为 %s。"), it.Req, it.State)
		}
	}
	inbox := filepath.Join(t.TaskDir, inboxDirName)
	if _, err := os.Lstat(inbox); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return unreadable()
	}
	view, ok := a.inboxSummary(t)
	if !ok || view.problem != (ledgerProblem{}) {
		return unreadable()
	}
	if n := len(view.open) + len(view.unreconciled); n > 0 {
		return refuse("open_request", L("跨编组收件箱还有 %d 条未结。"), n)
	}
	return nil
}

func gitHead(cwd string) string {
	out, err := exec.Command("git", "-C", cwd, "rev-parse", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// engineExited：会话进程已退出、block 上没有程序状态、前台是 shell，且 Rex 重启时不会再把它拉起来。
func (a *app) engineExited(r *Role) bool {
	pane := string(r.Pane)
	host, ok := a.rt.(rex.Runtime)
	if !ok || probeSession(r.Identity.Kind, r.Identity.Session).state != sessionDead {
		return false
	}
	if _, live := a.rt.Agent(pane); live || !a.idleShell(pane) {
		return false
	}
	n, read := host.ResumeRecords(pane)
	return read && n == 0
}

func (a *app) finishStopping(teamID, key, op string) error {
	t, err := a.st.load(teamID)
	if err != nil {
		return err
	}
	r := t.role(key)
	if r == nil {
		return refuse("state_changed", "%s", L("编组状态在取锁期间变化；请重试。"))
	}
	for deadline := time.Now().Add(restExitWait); !a.engineExited(r); sleepFor(a.poll) {
		if time.Now().After(deadline) || a.interrupted() {
			return refuse("exit_timeout", L("pane %s 的引擎还没有确证退出（可能停在对话框，请到该 pane 处理）；保持 stopping，之后重跑 rest 对账。"), r.Pane)
		}
	}
	return a.enterWait(t, key, op)
}

// pinResumePct 定下本次收起的恢复比例（须持编组锁）：已有就沿用，没有才取当前配置。
func (a *app) pinResumePct(teamID, key string, r *Role) int {
	if r.Rest.ResumePct == nil {
		eng, pct, _ := a.resumeLine(teamID, r.Engine, kindOf(key), r.Identity.Session)
		pct = eng.injectedPct(pct)
		r.Rest.ResumePct = &pct
	}
	return *r.Rest.ResumePct
}

// lockedResumePct 落盘并返回本次收起的恢复比例。
func (a *app) lockedResumePct(teamID, key, op string) (pct int, err error) {
	err = a.updateRest(teamID, key, op, func(_ *Team, r *Role) error {
		pct = a.pinResumePct(teamID, key, r)
		return nil
	})
	return pct, err
}

// restResumeCmd 按定下的比例拼恢复命令：输入的与提示给用户手工执行的都从这里出。
func (a *app) restResumeCmd(teamID string, r *Role, pct int) string {
	eng, _ := parseEngine(r.Engine)
	return a.withCompactHint(eng, teamID).resumeCommand(a.piProvider, a.ccEnvFor(eng), pct, r.Identity.Session)
}

func (a *app) restWaitLine(t *Team, key, op string, pct int) string {
	return fmt.Sprintf("%s rest-wait --team %s --member %s --op %s && { %s; }", a.cliPrefix(), t.TeamID, key, op, a.restResumeCmd(t.TeamID, t.role(key), pct))
}

func restWaiterKey(op string) string { return "rest-" + op }

func (a *app) restWaiting(op string) bool { return flockHeld(a.waiterLockPath(restWaiterKey(op))) }

func (a *app) restMarker(name string) string {
	return filepath.Join(a.st.dir, "rest", safeName(name))
}

// claimRest 落盘一个排他标记：每个名字只有一个进程能取得，取得后无论结果如何都不再重来。
func (a *app) claimRest(name string) bool {
	if mkdirSecure(filepath.Join(a.st.dir, "rest")) != nil {
		return false
	}
	f, err := os.OpenFile(a.restMarker(name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false
	}
	return f.Close() == nil
}

// enterWait 让空闲 shell 运行那一行等待命令，观测到等待进程后记为 rested。
func (a *app) enterWait(t *Team, key, op string) error {
	r := t.role(key)
	pane := string(r.Pane)
	pct, err := a.lockedResumePct(t.TeamID, key, op)
	if err != nil {
		return err
	}
	line := a.restWaitLine(t, key, op, pct)
	manual := func() error {
		return refuse("wait_unconfirmed", L("无法确认等待命令是否已在 pane %s 运行，不再输入。请到该 pane 手工运行下面的命令后运行 %s wake --team %s --member %s；或关闭该 pane 后 reopen。\n%s"),
			pane, a.cliPrefix(), t.TeamID, key, line)
	}
	if !a.restWaiting(op) {
		if _, msg := a.rebindPaneCtx(t, pane); msg != "" {
			return refuse("pane_context", "%s", msg)
		}
		if !a.engineExited(r) {
			return refuse("exit_timeout", L("pane %s 的引擎还没有确证退出（可能停在对话框，请到该 pane 处理）；保持 stopping，之后重跑 rest 对账。"), pane)
		}
		if a.interrupted() {
			return errExit
		}
		// 引擎退出后提示符上可能留着半行输入，先清掉再确认仍空闲。
		if host, ok := a.rt.(rex.Runtime); !ok || !host.ClearLine(pane) || !a.idleShell(pane) {
			return refuse("pane_busy", L("pane %s 前台不是空闲 shell，不输入任何内容。"), pane)
		}
		restHook("wait-typing")
		if !a.claimRest(op+".typed") || !a.rt.Run(pane, line) {
			return manual()
		}
		for deadline := time.Now().Add(restWaiterWait); !a.restWaiting(op); sleepFor(a.poll) {
			if time.Now().After(deadline) {
				return manual()
			}
		}
	}
	return a.updateRest(t.TeamID, key, op, func(_ *Team, r *Role) error {
		if r.Rest.Phase == restStopping {
			r.Rest.enter(restRested)
			r.Rest.At = r.Rest.PhaseAt
		}
		return nil
	})
}

// reconcileStopping 对账停在 stopping 的收起：不重发 /exit。
func (a *app) reconcileStopping(t *Team, key string) error {
	r := t.role(key)
	op, pane := r.Rest.OpID, string(r.Pane)
	if a.restWaiting(op) || a.engineExited(r) {
		return a.enterWait(t, key, op)
	}
	// /exit 可能迟到生效，所以“进程还在”本身不够：还要过了足够久，且连续两次都看到空闲的原会话与空输入框。
	idle := func() bool {
		label, o := a.rebindRoleBinding(r)
		return label == "bound" && (o.Status == "idle" || o.Status == "done") && a.composerVeto(*r.Identity) == ""
	}
	// 撤回要进输入门：门被占着说明原进程可能还要输入 /exit。门内落下标记，之后才进门的进程也不再输入。
	withdraw := false
	if phaseAge(r.Rest) > restWithdrawAfter {
		a.withInputGate(*r.Identity, func() {
			if !idle() {
				return
			}
			sleepFor(a.poll)
			if !idle() {
				return
			}
			a.claimRest(op + ".exit")
			_, err := os.Stat(a.restMarker(op + ".exit"))
			withdraw = err == nil
		})
	}
	if withdraw {
		restHook("withdraw")
		if err := a.updateRest(t.TeamID, key, op, func(_ *Team, r *Role) error { r.Rest = nil; return nil }); err != nil {
			return err
		}
		return refuse("withdrawn", L("pane %s 的引擎仍在运行，已撤回这次收起。"), pane)
	}
	return refuse("stopping", L("pane %s 仍在收起中（引擎未确证退出）：到该 pane 手工 /exit 后运行 %s rest --team %s --member %s。"), pane, a.cliPrefix(), t.TeamID, key)
}
