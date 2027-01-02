package main

import (
	"fmt"
	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

const pluginID = "forsakesoul.nakama"

// 测试可替换；生产见 tty_darwin.go。
var stdinIsTTY = realStdinIsTTY

// open-picker：在按键所在 pane 的 context 上取锚点并核验，打开管理浮层；--panel 改为切到常驻面板。
// 浮层和面板进程都拿不到按键时的焦点，所以锚点随入口记下。
// 浮层不传 target/workspace/direction：overlay 会被宿主拒绝。
func (a *app) cmdOpenPicker(args []string) error {
	panel := len(args) == 1 && args[0] == "--panel"
	if len(args) > 0 && !panel {
		return a.fail(L("未知参数：%s"), args[0])
	}
	if err := a.normalizeAnchor("", ""); err != nil {
		return err
	}
	if !panel {
		r := a.plugin().Exec("plugin", "pane", "open", "--plugin", pluginID, "--entrypoint", "picker", "--placement", "overlay",
			"--env", "NAKAMA_ANCHOR_PANE="+a.anchor.PaneID, "--env", "NAKAMA_ANCHOR_CWD="+a.anchor.CWD)
		if !r.OK() {
			a.stderr.Write(r.Stderr)
			a.stderr.Write(r.Stdout)
			return a.fail(L("打开管理浮窗失败。"))
		}
		a.outf(L("已打开管理浮窗（锚点 pane %s）。\n"), a.anchor.PaneID)
		return nil
	}
	os.Setenv("NAKAMA_ANCHOR_PANE", a.anchor.PaneID)
	os.Setenv("NAKAMA_RUNTIME", "herdr")
	if handled, err := a.openResident(nil); !handled || err != nil {
		if err != nil {
			return err
		}
		return a.fail(L("打开编组面板失败。"))
	}
	a.outf(L("已打开编组面板（锚点 pane %s）。\n"), a.anchor.PaneID)
	return nil
}

func (a *app) readLine() (string, error) {
	// 信号处理只置 stop，阻塞中的读不会返回，所以在此轮询；已置位就不再起新的读，避免并发访问 a.in。
	if a.stop.Load() {
		return "", errExit
	}
	type line struct {
		s   string
		err error
	}
	ch := make(chan line, 1)
	go func() {
		s, err := a.in.ReadString('\n')
		ch <- line{s, err}
	}()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case l := <-ch:
			if a.stop.Load() {
				return "", errExit
			}
			if l.err != nil {
				// EOF 前没读完一整行（哪怕非空）也算输入中断，不能把半截 "y" 当确认。
				return "", l.err
			}
			return strings.TrimSpace(l.s), nil
		case <-tick.C:
			if a.stop.Load() {
				return "", errExit
			}
		}
	}
}

// confirm：[y/N] 询问；空回车即否，其他无法识别的输入重问，读入错误原样返回。
func (a *app) confirm(prompt string) (bool, error) {
	a.outf("%s", prompt)
	for {
		ans, err := a.readLine()
		if err != nil {
			return false, err
		}
		switch strings.ToLower(ans) {
		case "y", "yes":
			return true, nil
		case "", "n", "no":
			return false, nil
		}
		a.outf("%s", L("请输入 y 或 n [y/N] "))
	}
}

func (a *app) waitEnter() {
	a.issueHint()
	if panelReturn {
		panelWaited = true
		a.outf("%s", L("按回车返回面板…"))
	} else {
		a.outf("%s", L("按回车关闭…"))
	}
	_, _ = a.readLine()
	a.outf("\n")
}

func (a *app) pickReject(format string, v ...any) error {
	a.errf(format, v...)
	a.waitEnter()
	return errExit
}

// 角色视角下的简写展开，稳定排序；只含引擎串，不碰 provider / env 文件等私有字段。
func aliasLines(cfg *config, role string) []string {
	m := asMap(asMap(cfg.root["default_profile"])["engine_map"])
	keys := make([]string, 0, len(m))
	for k := range m {
		if cfg.resolveEngine(k, role) != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = fmt.Sprintf("  %s → %s", k, cfg.resolveEngine(k, role))
	}
	return out
}

// 逐角色询问：回车取默认，简写与完整写法都行；解析校验复用 pickEngine/parseEngine。
// 返回传给 cmdUp 的完整引擎串（advisor 为 none 时返回 "none"）。
// def 非空时覆盖 profile 默认（替换角色时默认沿用原引擎）。
func (a *app) askEngine(cfg *config, role, label string, allowNone bool, def string) (string, error) {
	if raw := cfg.profileStr(role); def == "" && raw != "" {
		if d := cfg.resolveEngine(raw, role); allowNone || d != "none" {
			def = d
		}
	}
	a.outf(L("\n%s 可用简写：\n"), label)
	for _, l := range aliasLines(cfg, role) {
		a.outf("%s\n", l)
	}
	for {
		if def != "" {
			a.outf(L("%s 引擎 [默认 %s]: "), label, def)
		} else {
			a.outf(L("%s 引擎: "), label)
		}
		in, err := a.readLine()
		if err != nil {
			return "", a.fail(L("输入结束，已取消（未创建任何内容）。"))
		}
		if in == "" && def == "" {
			a.outf("%s", L("没有默认值，请输入。\n"))
			continue
		}
		// 回车取 def：def 已是解析后的引擎，不经 pickEngine 再解析（engine_map 不保证幂等）；
		// 但之后的 none / 无法识别 / 嵌套检查对回车与手输一视同仁。
		eng := def
		if in != "" {
			if eng, err = cfg.pickEngine(role, in); err != nil {
				a.outf("%v\n", err)
				continue
			}
		}
		if eng == "none" || in == "none" {
			if allowNone {
				return "none", nil
			}
			a.outf(L("%s 不能是 none。\n"), label)
			continue
		}
		if _, ok := parseEngine(eng); !ok {
			a.outf(L("无法识别的引擎：%s（写法 <launcher>/<model>[:effort]，或上方简写）。\n"), eng)
			continue
		}
		// cmdUp 会再解析一次传入值；嵌套别名会解出不同结果，摘要就不再可信。
		if cfg.resolveEngine(eng, role) != eng {
			a.outf(L("简写不支持嵌套：%s。\n"), eng)
			continue
		}
		return eng, nil
	}
}

// pickRebind：Rex 上 `pick --rebind`，从编组任一 block（成员或锚点）直接进入重绑。只查找，不新建、不 down、不代为确认。
func (a *app) pickRebind() error {
	pane := a.anchor.PaneID
	ids := a.st.findByPane(pane) // 锚点与任一成员 pane 都计入：同一 block 属于多个编组时拒绝，不短路
	switch {
	case len(ids) == 0:
		return a.pickReject(L("当前 block 不属于任何编组；请在编组的成员或锚点 block 中运行。"))
	case len(ids) > 1:
		return a.pickReject(L("当前 pane 同时属于多个编组（%s），无法确定重绑哪一个；请用 nakama rebind --team <id> 指定。"), strings.Join(ids, ", "))
	}
	t, err := a.st.load(ids[0])
	if err != nil {
		return a.pickReject("%v", err)
	}
	return a.menuRebind(ids[0], t)
}

// menuRebind：管理菜单 b 与 pick --rebind 共用。先只读预检并显示差异，确认后交给 rebind 执行（已恢复的会话不重发）。
func (a *app) menuRebind(id string, t *Team) error {
	args, res, err := a.menuRebindArgs(t)
	if err != nil {
		return err
	}
	yes, settled, err := a.confirmUnless(fmt.Sprintf(L("\n将变更编组 %s：%s\n确认？[y/N] "), id, L("按以上观测值重绑")), a.watchRebind(t, res))
	if settled {
		a.outf("%s\n", settledText())
		a.redispatchQueued(id)
		return nil
	}
	if err != nil {
		return a.fail(L("输入结束，已取消（未创建任何内容）。"))
	}
	if !yes {
		a.outf("%s", L("已取消。\n"))
		return nil
	}
	return a.guarded(func() error { return a.cmdRebind(args) }, L("\n编组变更已执行。\n"), L("\n编组变更未完成，见上方信息。\n"))
}

func (a *app) cmdPick(args []string) error {
	rebind := false
	switch {
	case len(args) == 1 && args[0] == "--rebind":
		rebind = true
	case len(args) > 0:
		return a.fail(L("未知参数：%s"), args[0])
	}
	if !stdinIsTTY() {
		return a.fail(L("pick 需要交互终端（stdin 不是 TTY），拒绝执行。"))
	}
	// 锚点只信 open-picker（Rex 为 nakama_pick action）传入的 env；绝不回落 HERDR_PANE_ID（那是 overlay 自身）。
	pane, cwd := os.Getenv("NAKAMA_ANCHOR_PANE"), os.Getenv("NAKAMA_ANCHOR_CWD")
	if pane == "" || cwd == "" {
		return a.pickReject(L("缺少锚点信息（NAKAMA_ANCHOR_PANE / NAKAMA_ANCHOR_CWD）；请经 pick action 打开。"))
	}
	// Herdr overlay 里保持 Herdr（核验其上下文会读 overlay 自身）；其他宿主的浮层（Rex）按上下文规则选运行时，锚点随后在所选宿主中核验。
	if os.Getenv("HERDR_PANE_ID") == "" && os.Getenv("HERDR_PLUGIN_CONTEXT_JSON") == "" {
		if err := a.selectHost(); err != nil {
			a.waitEnter()
			return err
		}
	}
	if err := a.normalizeAnchor(pane, cwd); err != nil {
		a.waitEnter()
		return err
	}
	if rebind {
		if !a.isRex() {
			return a.pickReject(L("未知参数：%s"), "--rebind")
		}
		return a.pickRebind()
	}
	a.rebindHint()
	cfg, err := loadConfig()
	if err != nil {
		return a.pickReject("%v", err)
	}
	// 锚点或任一角色 pane 已属于某个编组：进入管理菜单，不新建。
	id := a.st.findByAnchor(a.anchor.PaneID)
	if id == "" {
		switch ids := a.st.findByPane(a.anchor.PaneID); {
		case len(ids) == 1:
			id = ids[0]
		case len(ids) > 1:
			return a.pickReject(L("当前 pane 同时属于多个编组（%s），请用 --team 指定。"), strings.Join(ids, ", "))
		}
	}
	if id != "" {
		if t, err := a.st.load(id); err == nil && a.leftoverAt(t, a.anchor.PaneID) {
			a.outf(L("pane %s 记录在编组 %s 中，但已换了 terminal，且未找到该编组的原成员：疑似旧 workspace 关闭后被复用的 pane ID。\n"), a.anchor.PaneID, id)
			yes, err := a.confirm(fmt.Sprintf(L("解散旧编组 %s（状态归档，不关闭 pane）并在此新建？[y/N] "), id))
			if err != nil {
				return a.fail(L("输入结束，已取消（未创建任何内容）。"))
			}
			if !yes {
				a.outf("%s", L("已取消。\n"))
				return nil
			}
			downErr, sigErr := a.underSignals(func() error { return a.cmdDown([]string{"--team", id, "--yes"}) })
			if sigErr != nil {
				return sigErr
			}
			if downErr != nil {
				a.waitEnter()
				return downErr
			}
			return a.cmdPick(args) // 重新查找：同一 pane 可能还留在别的旧编组里
		}
		return a.teamMenu(cfg, id)
	}
	// 标题按分支打印：已有编组进的是管理菜单，不能看起来像在新建（#88）。
	a.outf("%s", L("nakama：选择引擎并建组（Ctrl-C 取消）\n"))
	a.outf(L("锚点 pane %s\n"), a.anchor.PaneID)

	scope, err := lookupProject(a.anchor.CWD)
	if err != nil {
		return a.pickReject("%v", err)
	}
	a.outf("%s", scope.hint())
	related := false
	if peers := scope.peers; len(peers) > 0 {
		a.outf("%s", L("已登记的关联仓库：\n"))
		for _, peer := range peers {
			a.outf("  %s\n", peer.root)
		}
		related, err = a.confirm(L("本次加载以上关联仓库的上下文？[y/N] "))
		if err != nil {
			return a.fail(L("输入结束，已取消（未创建任何内容）。"))
		}
	}
	custom, err := cfg.customPresets()
	if err != nil {
		return a.pickReject("%v", err)
	}
	var preset, owner, worker, advisor string
	nWorkers, nAdvisors := 0, 0
	if len(custom) > 0 {
		var p presetPlan
		if preset, p, err = a.askPreset(cfg, custom); err != nil {
			return err
		}
		owner, worker, advisor = p.ownerEngine, p.workerEngine, p.advisorEngine
		nWorkers, nAdvisors = p.workers, p.advisors
	}
	if preset == "" {
		owner, err = a.askEngine(cfg, "owner", "Owner", false, "")
		if err != nil {
			return err
		}
		worker, err = a.askEngine(cfg, "worker", "Worker", false, "")
		if err != nil {
			return err
		}
		nWorkers, err = a.askCount("Worker")
		if err != nil {
			return err
		}
		advisor, err = a.askEngine(cfg, "advisor", "Advisor", true, "")
		if err != nil {
			return err
		}
		if advisor != "none" {
			if nAdvisors, err = a.askCount("Advisor"); err != nil {
				return err
			}
		}
	}
	if scope.key != "" {
		a.outf("%s", L("本次建组使用的仓库：\n"))
		a.outf("  %s\n", scope.root)
		if related {
			for _, peer := range scope.peers {
				a.outf("  %s\n", peer.root)
			}
		}
	}
	yes, err := a.confirm(fmt.Sprintf(L("\n将以 pane %s（cwd %s）为锚点建组：\n  Owner   %s\n  Worker  %s\n  Advisor %s\n确认建组？[y/N] "),
		a.anchor.PaneID, a.anchor.CWD, owner, scaledEngine(worker, nWorkers), scaledEngine(advisor, nAdvisors)))
	if err != nil {
		return a.fail(L("输入结束，已取消（未创建任何内容）。"))
	}
	if !yes {
		a.outf("%s", L("已取消。\n"))
		return nil
	}

	upArgs := []string{"--owner", owner, "--worker", worker, "--workers", strconv.Itoa(nWorkers), "--advisor", advisor, "--pane", a.anchor.PaneID, "--cwd", a.anchor.CWD}
	if advisor != "none" {
		upArgs = append(upArgs, "--advisors", strconv.Itoa(nAdvisors))
	}
	if preset != "" {
		upArgs = []string{"--preset", preset, "--pane", a.anchor.PaneID, "--cwd", a.anchor.CWD}
	}
	if related {
		upArgs = append(upArgs, "--related")
	}
	return a.guarded(func() error {
		return a.cmdUp(upArgs, &scope)
	}, L("\n建组完成。\n"), L("\n建组失败，见上方信息。\n"))
}

// 数量输入：回车取默认 1；非法输入重问；EOF 取消。
func (a *app) askCount(label string) (int, error) {
	for {
		a.outf(L("%s 数量 [默认 1]: "), label)
		in, err := a.readLine()
		if err != nil {
			return 0, a.fail(L("输入结束，已取消（未创建任何内容）。"))
		}
		if in == "" {
			return 1, nil
		}
		if n, err := strconv.Atoi(in); err == nil && n >= 1 && n <= maxPerRole {
			return n, nil
		}
		a.outf(L("数量须为 1-%d 的整数。\n"), maxPerRole)
	}
}

func scaledEngine(eng string, n int) string {
	if n == 0 {
		return eng
	}
	return fmt.Sprintf("%s ×%d", eng, n)
}

// overlay 内执行有副作用的命令：执行期间才启用 stop-flag 语义；输入阶段让默认信号处理直接终止进程。
// watcher 要覆盖到锁释放之后，否则信号落在两者之间会绕过 defer 遗留锁。
func (a *app) guarded(run func() error, okMsg, failMsg string) error {
	runErr, sigErr := a.underSignals(run)
	if sigErr != nil {
		return sigErr
	}
	if runErr == nil {
		a.outf("%s", okMsg)
	} else {
		a.outf("%s", failMsg)
	}
	a.waitEnter()
	return runErr
}

// underSignals：执行期间接管信号，先放锁再恢复默认处理；返回后才可以等用户输入。sigErr 非 nil 表示被信号中断。
func (a *app) underSignals(run func() error) (runErr, sigErr error) {
	stop := a.watchSignals()
	runErr = run()
	if a.beforeUnlock != nil {
		a.beforeUnlock()
	}
	// 结果页要等回车，先放锁：状态此时已落盘，不能让一个等待中的 overlay 卡住后续 up/init。
	a.unlockAll()
	a.finishPriceRefresh(runErr != nil)
	stop()
	if a.stop.Load() {
		sigErr = a.fail(L("被信号中断：已完成的结果已落盘。"))
	}
	return runErr, sigErr
}

// askInstance：同类只有一个成员时直接返回；多个时让用户输入成员键（如 W2）。
func (a *app) askInstance(t *Team, kind string) (string, error) {
	keys := t.membersOf(kind)
	if len(keys) == 1 {
		return keys[0], nil
	}
	a.outf(L("选择实例（%s）: "), strings.Join(keys, " / "))
	for {
		in, err := a.readLine()
		if err != nil {
			return "", a.fail(L("输入结束，已取消（未创建任何内容）。"))
		}
		if key := strings.ToUpper(in); t.role(key) != nil && kindOf(key) == kind {
			return key, nil
		}
		a.outf(L("无效输入，请选择实例（%s）: "), strings.Join(keys, " / "))
	}
}

// 复用 pane ID 的判定必须正向证明：换了 terminal 不足以说明旧组已失效（重启也会换 terminal），
// 所以只有编组记录的每个其余 pane 都能被确认“已不在”才返回 true。任一证据不足都进管理菜单，宁多进菜单也不误导归档。
func (a *app) leftoverAt(t *Team, pane string) bool {
	p, ok := a.rt.Pane(pane)
	if !ok || p.PaneID != pane || p.TerminalID == "" {
		return false
	}
	recorded := map[string]string{t.Anchor.PaneID: t.Anchor.TerminalID}
	for _, key := range t.members() {
		r := t.role(key)
		term := r.PaneTerminal
		if term == "" && r.Identity != nil {
			term = r.Identity.TerminalID
		}
		recorded[string(r.Pane)] = term
	}
	if want := recorded[pane]; want == "" || want == p.TerminalID {
		return false
	}
	// 成员入口：当前成员若仍有 agent 就是活成员，不能判遗留。锚点上的新 agent 不影响判定（保持 #107 行为）。
	if pane != t.Anchor.PaneID {
		if state, _ := a.rt.Occupancy(pane); state != "idle" {
			return false
		}
	}
	overlay := os.Getenv("HERDR_PANE_ID") // 仅 pick 路径：覆盖层自身可能复用了旧成员的 pane ID
	for other, term := range recorded {
		if other == "" || other == pane || a.rt.PaneGone(other) {
			continue
		}
		if other == overlay {
			// 覆盖层不是成员，但它占用的 ID 仍须证明换到了别的 terminal，否则可能正是原成员。
			if _, ok := a.movedPane(other, term); !ok {
				return false
			}
			continue
		}
		if !a.reusedElsewhere(t, other, term) {
			return false
		}
	}
	return true
}

// movedPane 对 pane 只读取一次：ID 一致，且记录与实测 terminal 都非空且不同，才返回这次读取的结果。
func (a *app) movedPane(pane, recordedTerm string) (runtime.Pane, bool) {
	op, ok := a.rt.Pane(pane)
	if !ok || op.PaneID != pane || recordedTerm == "" || op.TerminalID == "" || op.TerminalID == recordedTerm {
		return runtime.Pane{}, false
	}
	return op, true
}

// reusedElsewhere：记录的 pane 现在是另一个 terminal 上的空闲新 shell，且目录与旧锚点不同。
func (a *app) reusedElsewhere(t *Team, pane, recordedTerm string) bool {
	op, ok := a.movedPane(pane, recordedTerm)
	if !ok {
		return false
	}
	if state, _ := a.rt.Occupancy(pane); state != "idle" {
		return false
	}
	if op.CWD == "" || t.Anchor.CWD == "" {
		return false
	}
	return realPath(op.CWD) != realPath(t.Anchor.CWD)
}

// 重启后的候选（锚点或任一成员仅 terminal / 任务名变化），或有未完成的重绑计划：菜单才显示重绑。
func (a *app) rebindSuggested(t *Team) bool {
	if t.RebindPending != nil || a.rebindAnchorBinding(t) == "candidate" && t.anchorRebindable(a.membersAllClosed(t)) {
		return true
	}
	for _, key := range t.members() {
		if t.resting(key) != nil {
			continue
		}
		if label, _ := a.rebindRoleBinding(t.role(key)); label == "candidate" || label == "resumable" {
			return true
		}
	}
	return false
}

// 菜单里的重绑：先只读预检并显示差异，把预检要求显式确认的观测值作为参数交给 rebind。
// rebind 执行时会重新观测，确认值与那次观测不一致即拒绝，所以这里不会接纳用户没看到的值。
func (a *app) menuRebindArgs(t *Team) ([]string, rebindResult, error) {
	args := []string{"--team", t.TeamID}
	if t.RebindPending != nil {
		a.outf(L("存在未完成的重绑计划 %s：先整组复核，已完成的改名不重发。\n"), t.RebindPending.OpID)
		return args, rebindResult{}, nil
	}
	if msg := a.rebindApplicable(t, nil); msg != "" {
		return nil, rebindResult{}, a.pickReject("%s", msg)
	}
	res := a.observeRebind(t, rebindOpts{confirm: map[string]string{}, preflight: true})
	a.outRebindDiff(res)
	if len(res.problems) > 0 {
		for _, p := range res.problems {
			a.errf("%s", p)
		}
		a.retireHint(res)
		return nil, rebindResult{}, a.pickReject(L("拒绝重绑：预检不满足，零 rename、零状态写入。"))
	}
	for _, n := range res.needNotes {
		a.outf("  - %s\n", n)
	}
	for _, s := range res.needArgs {
		args = append(args, strings.SplitN(s, " ", 2)...)
	}
	return args, res, nil
}

// 管理菜单续建未完成的组：直接 upExisting，锚点取编组记录（从成员 pane 打开时 a.anchor 不是锚点）。
// 不经 cmdUp：cmdUp 会在 Herdr overlay 里重新选择宿主，并按当前 --pane/--cwd 核对锚点，锚点关闭或已 cd 时会误拒绝。
func (a *app) menuContinue(cfg *config, t *Team, id string) error {
	a.piProvider, a.ccEnvFile, a.ccEnvFiles = cfg.piProvider(), cfg.ccEnvFile(), cfg.ccEnvFiles()
	a.anchor = Anchor{PaneID: t.Anchor.PaneID, WorkspaceID: t.Anchor.WorkspaceID, TabID: t.Anchor.TabID, CWD: t.CWD}
	return a.upExisting(id)
}

// 已有编组的管理菜单：增减与替换 Worker / Advisor、清理任务目录、重绑与解散。引擎仍在创建时冻结，换模型即替换实例。
func (a *app) teamMenu(cfg *config, id string) error {
	t, err := a.st.load(id)
	if err != nil {
		return a.pickReject("%v", err)
	}
	// 管理菜单有自己的标题：这里不新建任何东西（#88）。
	a.outf(L("nakama：管理编组 %s（Ctrl-C 取消）\n"), id)
	a.outf(L("\n编组 %s（phase=%s，锚点 pane %s）：\n"), id, t.Phase, t.Anchor.PaneID)
	for _, key := range t.members() {
		r := t.role(key)
		pane := string(r.Pane)
		if pane == "" {
			pane = "?"
		}
		a.outf("  %-4s %-7s %s pane=%s\n", key, kindOf(key), r.Engine, pane)
	}
	if a.rebindAnchorBinding(t) == "closed" {
		a.outf(L("\n锚点 pane %s 已关闭：成员身份均与记录一致时仍可增删、替换成员；有成员变化时先重绑，否则只能解散。\n"), t.Anchor.PaneID)
	}
	a.outf("\n")
	// 添加 / 替换 / 移除按显式选项区分；数量上限与最少人数在这里即判定可用性。
	nW, nA := len(t.membersOf("worker")), len(t.membersOf("advisor"))
	// 未建完的组（starting/panes_ready/changing/launched）只能续建或 init；已初始化但有 TEAM_UPDATE 待投时可补投。
	pendingUpdate := false
	for _, key := range t.members() {
		pendingUpdate = pendingUpdate || t.role(key).TeamUpdate
	}
	initText, initOK := "", false
	switch {
	case t.Phase != "initialized":
		initText, initOK = L("  i  继续建组 / 初始化\n"), true
	case pendingUpdate:
		initText, initOK = L("  i  补投 [TEAM_UPDATE]（init）\n"), true
	}
	menu := []struct {
		key, text string
		ok        bool
	}{
		{"i", initText, initOK},
		{"a", L("  a  添加 Advisor\n"), nA < maxPerRole},
		{"n", L("  n  添加 Worker\n"), nW < maxPerRole},
		{"x", L("  x  移除 Advisor\n"), nA >= 1},
		{"r", L("  r  移除 Worker\n"), nW > 1},
		{"v", L("  v  替换 Advisor\n"), nA >= 1},
		{"w", L("  w  替换 Worker（旧 pane 保留，请先确认它已停止写入）\n"), nW >= 1},
		{"c", L("  c  清理任务目录\n"), true},
		{"b", L("  b  重绑（电脑或 Herdr 重启后恢复本编组）\n"), a.rebindSuggested(t)},
		{"d", L("  d  解散编组（状态归档，不关闭 pane）\n"), true},
	}
	enabled := map[string]bool{}
	for _, m := range menu {
		if m.ok {
			enabled[m.key] = true
			a.outf("%s", m.text)
		}
	}
	a.outf("%s", L("按字母选择上面的操作（Ctrl-C 取消）。\n"))
	a.outf("%s", L("选择 [回车关闭]: "))
	var choice string
	for {
		in, err := a.readLine()
		if err != nil {
			return a.fail(L("输入结束，已取消（未创建任何内容）。"))
		}
		if choice = strings.ToLower(in); choice == "" {
			return nil
		}
		if enabled[choice] {
			break
		}
		a.outf(L("未知选项：%s，请重新输入: "), in)
	}
	if choice == "c" {
		return a.guarded(func() error { return a.cmdClean([]string{"--team", id}) }, "", "")
	}
	if choice == "b" {
		return a.menuRebind(id, t)
	}
	kind, label := "advisor", "Advisor"
	if choice == "n" || choice == "r" || choice == "w" {
		kind, label = "worker", "Worker"
	}
	var run func() error
	var summary string
	switch choice {
	case "i":
		if t.Phase == "starting" || t.Phase == "panes_ready" || t.Phase == "changing" {
			summary = L("继续建组")
			run = func() error { return a.menuContinue(cfg, t, id) }
		} else {
			summary = L("初始化编组")
			run = func() error { return a.cmdInit([]string{"--team", id}) }
		}
	case "d":
		summary = L("解散编组")
		run = func() error { return a.cmdDown([]string{"--team", id, "--yes"}) }
	case "a", "n":
		eng, err := a.askEngine(cfg, kind, label, false, "")
		if err != nil {
			return err
		}
		summary = label + " → " + eng
		run = func() error { return a.cmdAdd([]string{"--team", id, "--role", kind, "--engine", eng}) }
	case "x", "r":
		key, err := a.askInstance(t, kind)
		if err != nil {
			return err
		}
		summary = L("移除 ") + key
		run = func() error {
			return a.cmdDrop([]string{"--team", id, "--role", kind, "--instance", strconv.Itoa(keyInstance(key))})
		}
	case "v", "w":
		key, err := a.askInstance(t, kind)
		if err != nil {
			return err
		}
		eng, err := a.askEngine(cfg, kind, label, false, t.role(key).Engine)
		if err != nil {
			return err
		}
		summary = L("替换 ") + key + " → " + eng
		run = func() error {
			return a.cmdSwap([]string{"--team", id, "--role", kind, "--instance", strconv.Itoa(keyInstance(key)), "--engine", eng})
		}
	}
	yes, err := a.confirm(fmt.Sprintf(L("\n将变更编组 %s：%s\n确认？[y/N] "), id, summary))
	if err != nil {
		return a.fail(L("输入结束，已取消（未创建任何内容）。"))
	}
	if !yes {
		a.outf("%s", L("已取消。\n"))
		return nil
	}
	return a.guarded(run, L("\n编组变更已执行。\n"), L("\n编组变更未完成，见上方信息。\n"))
}

// plugin 子命令是 Herdr 插件宿主专属，不属于 runtime.Host。
func (a *app) plugin() herdr.Runtime { return herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr} }
