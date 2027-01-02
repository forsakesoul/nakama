package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// checkpoint 让同一检查点里的多次查找共用一次 session 与 block 列举（真实 Rex 上每次查找都要列全部 session）；
// 状态、进程与屏幕仍逐次实时读。返回值换回逐次查询，输入与写入之前必须调用。
func (a *app) checkpoint() (end func()) {
	host, ok := a.rt.(rex.Runtime)
	if !ok {
		return func() {}
	}
	old := a.rt
	a.rt = host.ReadOnlySnapshot()
	return func() { a.rt = old }
}

// rexResume：Rex server 重启后 session、block ID 与 label 都保留，block 里的引擎换成了 shell。
// 对仍空着（只有空闲 shell）的成员 block，用该引擎的恢复命令接回冻结的会话；之后的预检、确认与提交沿用通用 rebind
// （pane 不变、terminal 变化、session 不变）。已有引擎在跑的 block（含 Rex 按自身规则自动恢复的）只核验、不重复启动。
// 不是空闲 shell 的 block 一律不输入：重复运行本步骤是安全的。本次 --retire 停用的成员不查询、不接回。
// 运行恢复命令前先持久化 pending（rex_resume，UNKNOWN）：只有观测到冻结会话才清除；否则保留，重跑只对账、绝不再次运行。
func (a *app) rexResume(t *Team, retire []string, confirmed map[string]bool) error {
	cfg, err := loadConfig()
	if err != nil {
		return a.fail("%v", err)
	}
	a.piProvider, a.ccEnvFile, a.ccEnvFiles = cfg.piProvider(), cfg.ccEnvFile(), cfg.ccEnvFiles()
	retired := retireSet(retire)
	// 已对账的角色本轮不再运行：对账成功后 agent 若随即退出，block 回到空闲 shell，也不能被当作候选再次输入。
	reconciled := ""
	if p := t.Pending; p != nil && p.Step == "rex_resume" {
		if retired[p.Role] {
			return a.fail(L("角色 %s 的 Rex 恢复尚未确认，不能用 --retire 跳过；先到该 block 核对。"), p.Role)
		}
		if msg := a.reconcileRexResume(t, p.Role, confirmed); msg != "" {
			return a.fail("%s", msg)
		}
		reconciled = p.Role
	}
	type candidate struct {
		rn, pane string
		r        *Role
		eng      engine
	}
	var cands []candidate
	end := a.checkpoint()
	defer func() { end() }()
	for _, rn := range t.members() {
		r := t.role(rn)
		if retired[rn] || rn == reconciled || r.Rest != nil {
			continue
		}
		if !a.rexHasFrozenSession(r) {
			continue // 未初始化或没有会话可接回：留给通用预检报告
		}
		pane := string(r.Pane)
		if _, ok := a.rt.Agent(pane); ok {
			continue // block 上已有 agent（含 Rex 自行恢复的）：只核验，不重复启动
		}
		if ok, state, code := a.rexIdleShellSession(r); !ok {
			a.warnf(L("%s 的 block %s 不是空闲 shell（%s %s），不接回会话。"), rn, pane, state, code)
			continue
		}
		eng, ok := parseEngine(r.Engine)
		if !ok || !a.requireEngine(r.Engine) {
			return a.fail(L("角色 %s 引擎种类未知：%s"), rn, r.Engine)
		}
		cands = append(cands, candidate{rn, pane, r, eng})
	}
	if len(cands) == 0 {
		return nil
	}
	// 任何输入之前，先核对锚点与全部将接回的 block 的 workspace/tab/cwd；任一不一致即零输入。
	if _, msg := a.anchorPaneCtx(t); msg != "" {
		return a.fail("%s", msg)
	}
	for _, c := range cands {
		if _, msg := a.rebindPaneCtx(t, c.pane); msg != "" {
			return a.fail("%s", msg)
		}
	}
	end()
	for _, c := range cands {
		if a.interrupted() {
			return errExit
		}
		end = a.checkpoint()
		// 紧挨 Run 前复核本 block：上下文不变，且仍是空闲 shell（批量收集时的证据可能已过期）。
		if _, msg := a.rebindPaneCtx(t, c.pane); msg != "" {
			return a.fail("%s", msg)
		}
		_, running := a.rt.Agent(c.pane)
		idle := !running && a.idleShell(c.pane)
		end()
		if !idle {
			a.warnf(L("%s 的 block %s 在核验后已不是空闲 shell，不接回会话。"), c.rn, c.pane)
			continue
		}
		// 父进程被强杀后引擎可能成了孤儿：会话还活着就不再起第二个写者。
		if msg := a.orphanBlocker(c.r); msg != "" {
			a.warnf(L("%s：%s"), c.rn, msg)
			continue
		}
		a.outf(L("  %s：在 block %s 接回会话 %s\n"), c.rn, c.pane, c.r.Identity.Session)
		pct := launchCompactPct(thresholdKey(kindOf(c.rn), c.r.Engine), c.r.Engine)
		t.setPending(c.rn, "rex_resume", "UNKNOWN")
		if a.save(t) != nil {
			return errExit
		}
		line := a.withCompactHint(c.eng, t.TeamID).resumeCommand(a.piProvider, a.ccEnvFor(c.eng), pct, c.r.Identity.Session)
		if !a.rt.Run(c.pane, a.hostedLine(t.TeamID, c.rn, c.pane, c.r.Engine, line)) {
			return a.fail(L("无法在 block %s 运行 %s 的恢复命令；未确认，rex_resume 保留，核对该 block 后重跑 rebind。"), c.pane, c.rn)
		}
		if !a.awaitLaunch(c.rn, c.pane, c.r.Identity) {
			if msg := a.codexHeld(t, c.rn); msg != "" {
				return a.fail("%s", msg)
			}
			return a.fail(L("%s 的恢复命令已运行，但 block %s 上未观测到冻结会话；rex_resume 保留，不会重发。到该 block 查看后重跑 rebind。"), c.rn, c.pane)
		}
		confirmed[c.rn] = true
		if msg := a.clearRexResume(t); msg != "" {
			return a.fail("%s", msg)
		}
		if a.resumedPct == nil {
			a.resumedPct = map[string]int{}
		}
		a.resumedPct[c.rn] = c.eng.injectedPct(pct)
	}
	return nil
}

// reconcileRexResume 对账上次未确认的恢复：上下文核验通过且 block 上的 agent 与冻结身份一致才清除 pending；绝不再次运行。
func (a *app) reconcileRexResume(t *Team, rn string, confirmed map[string]bool) string {
	r := t.role(rn)
	if r == nil || r.Identity == nil || r.Identity.Session == "" {
		return fmt.Sprintf(L("角色 %s 缺少冻结会话，无法核对上次的 Rex 恢复；rex_resume 保留，不重发。"), rn)
	}
	pane := string(r.Pane)
	if _, msg := a.rebindPaneCtx(t, pane); msg != "" {
		return msg
	}
	if !a.awaitLaunch(rn, pane, r.Identity) {
		if msg := a.codexHeld(t, rn); msg != "" {
			return msg
		}
		return fmt.Sprintf(L("角色 %s 的 block %s 上未观测到冻结会话 %s，上次恢复未确认；rex_resume 保留，不重发。到该 block 核对，确认已恢复则重跑 rebind。"), rn, pane, r.Identity.Session)
	}
	confirmed[rn] = true
	return a.clearRexResume(t)
}

// codexHeld 读一次成员 block 当前可见的屏幕，认出 Codex“对话正被另一个应用打开”的提示页，返回该怎么做；认不出或读不到返回空。
// 屏幕内容只用于匹配，不输出、不记录；不代按键。
func (a *app) codexHeld(t *Team, rn string) string {
	r := t.role(rn)
	if !a.isRex() || r == nil || r.Identity == nil || r.Identity.Kind != "codex" {
		return ""
	}
	pane := string(r.Pane)
	screen, ok := a.rt.Screen(pane, false)
	if !ok {
		return ""
	}
	// 提示页随 block 宽度折行，空白与换行全部去掉后再匹配。
	text := strings.ToLower(strings.Join(strings.Fields(screen), ""))
	if !strings.Contains(text, "openinanotherapp") || !strings.Contains(text, "retry") {
		return ""
	}
	return fmt.Sprintf(L("角色 %s 的 Codex 对话正被另一个应用打开。在那个应用里关掉这个对话，回到 block %s 按 r，再重绑这一组：%s rebind --team %s"), rn, pane, a.cliPrefix(), t.TeamID)
}

func (a *app) clearRexResume(t *Team) string {
	t.Pending = nil
	if a.save(t) != nil {
		return L("Rex 恢复已确认，但状态保存失败；未继续。")
	}
	return ""
}

// rexLaunchMatches：agent 的 pane 与 kind 同冻结身份，且 session 非空并等于冻结会话（terminal 允许变化）。
func rexLaunchMatches(obj runtime.Agent, id *Ident) bool {
	return obj.PaneID == id.PaneID && obj.Kind == id.Kind && obj.Session != "" && obj.Session == id.Session
}

// awaitLaunch：观测到的就绪 agent 与 pane、kind、冻结会话都相符。
func (a *app) awaitLaunch(rn, pane string, id *Ident) bool {
	obj, ok := a.awaitAgent(rn, pane)
	return ok && rexLaunchMatches(obj, id)
}

// awaitAgent 与首次启动共用就绪判定：观测到 agent，经授权/启动等待到就绪。
func (a *app) awaitAgent(rn, pane string) (runtime.Agent, bool) {
	gate := &authGate{a: a, rn: rn, pane: pane, deadline: time.Now().Add(startWait())}
	obj, ok := a.observeLaunch(pane)
	if ok {
		obj, ok = gate.settle(obj)
	}
	return obj, ok
}

func (a *app) idleShell(pane string) bool {
	state, _ := a.rt.Occupancy(pane)
	return state == "idle"
}

// rexResumeNote 是预检只读放行的一个成员：block 为空闲 shell，将用冻结会话接回。
type rexResumeNote struct {
	Role, Pane, Session string
}

// rexHasFrozenSession：运行在 Rex 上且成员有冻结会话，是接回的前提（与 block 状态无关）。
func (a *app) rexHasFrozenSession(r *Role) bool {
	return a.isRex() && r != nil && r.Identity != nil && r.Identity.Session != ""
}

// rexIdleShellSession：在已知 block 上没有 agent 时，判定是否为可接回的空闲 shell（有冻结会话且 Occupancy 为 idle）。
// 不再观测 agent；state/code 为宿主给出的占用状态，供诊断。
func (a *app) rexIdleShellSession(r *Role) (ok bool, state, code string) {
	if !a.rexHasFrozenSession(r) {
		return false, "", ""
	}
	state, code = a.rt.Occupancy(string(r.Pane))
	return state == "idle", state, code
}

// rexResumable 是预检放行用的组合判定：有冻结会话、block 上没有 agent，且 block 是空闲 shell。
// cwd 等上下文仍由调用方核验。
func (a *app) rexResumable(r *Role) bool {
	if !a.rexHasFrozenSession(r) {
		return false
	}
	if _, ok := a.rt.Agent(string(r.Pane)); ok {
		return false
	}
	ok, _, _ := a.rexIdleShellSession(r)
	return ok
}
