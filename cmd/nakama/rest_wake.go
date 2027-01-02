package main

// 恢复（wake）：ensureAwake 是 wake、rest-wait 与投递共用的唯一入口，并发调用只恢复一次，后来者等到结果。
// 能输入命令的只有把 rested 改成 waking 的那一个进程；等待进程还在时只改状态，不往 pane 里输入。

import (
	"fmt"
	"slices"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// wakeConfirm 标记恢复时换了 terminal（Rex 重启后）写下的 RebindRecord；投递靠它把冻结身份接到新身份上。
const wakeConfirm = "wake"

func (a *app) cmdWake(args []string) error {
	t, keys, all, help, err := a.restTargets(args, L("用法：nakama wake --team <id> [--member <成员键>]...\n"))
	if help || err != nil {
		return err
	}
	failed, found := false, false
	for _, key := range keys {
		if t.resting(key) == nil {
			if !all {
				a.outf(L("  %s：没有收起。\n"), key)
			}
			continue
		}
		found = true
		if a.interrupted() {
			return errExit
		}
		if err := a.ensureAwake(t.TeamID, key, nil); err != nil {
			failed = true
			a.outf(L("  %s：未恢复（%s）\n"), key, err)
			continue
		}
		a.outf(L("  %s：已恢复。\n"), key)
	}
	if all && !found {
		a.outf("%s", L("没有收起的成员。\n"))
	}
	if failed {
		return errExit
	}
	return nil
}

// ensureAwake 返回 nil 表示成员没有收起状态（已观测到原会话，或收起被撤回）。
// admit 非 nil 时，写下 waking 之前核对一次，返回非空即不唤醒；写下之后的撤销不再拦这次唤醒。
func (a *app) ensureAwake(teamID, key string, admit func() string) error {
	if err := a.loadLaunchConfig(); err != nil {
		return err
	}
	// 正在收起时给那个命令留出写完 rested 或撤回的时间。
	stopping := time.Now().Add(restExitWait + restWaiterWait)
	for {
		t, err := a.st.load(teamID)
		if err != nil {
			return err
		}
		r := t.role(key)
		if r == nil {
			return refuse("not_member", L("编组 %s 没有在册成员 %s（已停用的实例不再收发消息）。"), teamID, key)
		}
		if r.Rest == nil {
			return nil
		}
		if !a.isRex() {
			return refuse("unsupported", "%s", L("收起与恢复只支持 Rex 上的编组。"))
		}
		if a.paneState(t, string(r.Pane), r.Identity.TerminalID) == paneClosed {
			return a.paneGoneError(t, key)
		}
		op, waiting := r.Rest.OpID, a.restWaiting(r.Rest.OpID)
		switch {
		case r.Rest.Phase == restWaking:
			return a.awaitWake(teamID, key, op)
		case waiting:
			// 等待进程看到 waking 后退出，shell 接着运行恢复命令。
			err = a.releaseWaiter(teamID, key, op, admit)
		case r.Rest.Phase == restRested:
			err = a.relaunch(t, key, op, admit)
		case time.Now().After(stopping) || a.interrupted():
			return refuse("stopping", L("pane %s 仍在收起中（引擎未确证退出）：到该 pane 手工 /exit 后运行 %s rest --team %s --member %s。"), r.Pane, a.cliPrefix(), teamID, key)
		default:
			sleepFor(a.poll)
		}
		if err != nil {
			// 别的进程抢先改了状态：重读后按新状态处理。
			if cur, lerr := a.st.load(teamID); lerr == nil {
				if rest := cur.resting(key); rest == nil || rest.OpID == op && rest.Phase == restWaking {
					continue
				}
			}
			return err
		}
	}
}

// wakeHold 在编组锁内进入授权临界区并核对唤醒准入。release 须在 waking 落盘后调用。
func (a *app) wakeHold(admit func() string) (release func(), err error) {
	if admit == nil {
		return func() {}, nil
	}
	release, err = a.grantSection("wake", func() { admit() })
	if err != nil {
		return nil, err
	}
	if why := admit(); why != "" {
		release()
		return nil, refuse("grant_revoked", "%s", why)
	}
	return release, nil
}

func (a *app) paneGoneError(t *Team, key string) error {
	return refuse("pane_closed", L("pane %s 已关闭；运行 %s reopen %s --member %s。"), t.role(key).Pane, a.cliPrefix(), t.TeamID, key)
}

// releaseWaiter 把有等待进程的成员改为 waking。
func (a *app) releaseWaiter(teamID, key, op string, admit func() string) error {
	if admit != nil {
		restHook("admit")
	}
	unhold := func() {}
	defer func() { unhold() }()
	err := a.updateRest(teamID, key, op, func(_ *Team, r *Role) error {
		if r.Rest.Phase == restWaking {
			return nil
		}
		if msg := liveBlocker(*r.Identity, false); msg != "" {
			return refuse("session_live", "%s", msg)
		}
		if _, err := shikigami(r.Identity.Session, r.Identity.PaneID); err != nil {
			return err
		}
		release, err := a.wakeHold(admit)
		if err != nil {
			return err
		}
		unhold = release
		r.Rest.enter(restWaking)
		return nil
	})
	if err == nil && admit != nil {
		unhold()
		unhold = func() {}
		restHook("waking")
	}
	return err
}

// relaunch：等待进程不在（Rex 重启、按过 Ctrl-C），在原 pane 的空闲 shell 里直接运行一次恢复命令。
func (a *app) relaunch(t *Team, key, op string, admit func() string) error {
	r := t.role(key)
	pane := string(r.Pane)
	if _, msg := a.rebindPaneCtx(t, pane); msg != "" {
		return refuse("pane_context", "%s", msg)
	}
	if reason, _ := a.sessionBlocker(t, r.Engine, *r.Identity); reason != "" {
		return refuse("session_unavailable", "%s", reason)
	}
	if msg := liveBlocker(*r.Identity, false); msg != "" {
		return refuse("session_live", "%s", msg)
	}
	if _, err := shikigami(r.Identity.Session, r.Identity.PaneID); err != nil {
		return err
	}
	if !a.idleShell(pane) {
		return refuse("pane_busy", L("pane %s 前台不是空闲 shell，不输入任何内容。"), pane)
	}
	if a.interrupted() {
		return errExit
	}
	pct, mine := 0, false
	if admit != nil {
		restHook("admit")
	}
	unhold := func() {}
	err := a.updateRest(t.TeamID, key, op, func(_ *Team, r *Role) error {
		if r.Rest.Phase != restRested {
			return nil
		}
		pct = a.pinResumePct(t.TeamID, key, r)
		release, err := a.wakeHold(admit)
		if err != nil {
			return err
		}
		unhold = release
		r.Rest.enter(restWaking)
		mine = true
		return nil
	})
	unhold()
	if err != nil || !mine {
		return err
	}
	if admit != nil {
		restHook("waking")
	}
	host, ok := a.rt.(rex.Runtime)
	if !ok || !host.ClearLine(pane) || !a.idleShell(pane) || !a.rt.Run(pane, a.hostedLine(t.TeamID, key, pane, r.Engine, a.restResumeCmd(t.TeamID, r, pct))) {
		return refuse("resume_unconfirmed", L("无法确认恢复命令是否已在 pane %s 运行，不重发；到该 pane 查看后运行 %s wake --team %s --member %s。"), pane, a.cliPrefix(), t.TeamID, key)
	}
	return nil
}

// awaitWake 只观测，不输入：原 pane 上出现同 kind、同 session 的就绪引擎才清除收起状态。
func (a *app) awaitWake(teamID, key, op string) error {
	deadline, dialog := time.Now().Add(startWait()), false
	for {
		t, err := a.st.load(teamID)
		if err != nil {
			return err
		}
		r := t.role(key)
		if r == nil || r.Rest == nil {
			if r == nil {
				return refuse("not_member", L("编组 %s 没有在册成员 %s（已停用的实例不再收发消息）。"), teamID, key)
			}
			return nil
		}
		if r.Rest.OpID != op {
			return refuse("state_changed", "%s", L("编组状态在取锁期间变化；请重试。"))
		}
		pane := string(r.Pane)
		if a.paneState(t, pane, r.Identity.TerminalID) == paneClosed {
			return a.paneGoneError(t, key)
		}
		if o, ok := a.rt.Agent(pane); ok && o.Status != "blocked" && sameButTerminal(*r.Identity, identOf(o)) {
			shown, read := a.startupDialog(pane)
			if dialog = shown; read && !shown {
				restHook("confirm")
				return a.confirmAwake(teamID, key, op)
			}
		}
		if time.Now().After(deadline) || a.interrupted() {
			switch {
			case dialog:
				return refuse("startup_dialog", L("pane %s 停在启动对话框；处理后运行 %s wake --team %s --member %s。"), pane, a.cliPrefix(), teamID, key)
			case probeSession(r.Identity.Kind, r.Identity.Session).state == sessionDead && a.idleShell(pane):
				pct, err := a.lockedResumePct(teamID, key, op)
				if err != nil {
					return err
				}
				cmd := a.restResumeCmd(teamID, r, pct)
				return refuse("resume_unconfirmed", L("pane %s 空闲但会话没有恢复。可在该 pane 手工运行下面的命令后运行 %s wake；或关闭该 pane 后运行 %s reopen %s --member %s。\n%s"), pane, a.cliPrefix(), a.cliPrefix(), teamID, key, cmd)
			}
			return refuse("resume_unconfirmed", L("pane %s 上还没有观测到原会话；稍后运行 %s wake --team %s --member %s。"), pane, a.cliPrefix(), teamID, key)
		}
		sleepFor(a.poll)
	}
}

// sameButTerminal：除 terminal（Rex 重启后会换）之外身份一致。
func sameButTerminal(recorded, observed Ident) bool {
	recorded.TerminalID = observed.TerminalID
	return sameIdent(recorded, observed)
}

// confirmAwake 清除收起状态；terminal 变了（Rex 重启）时核对上下文后采用新值并留下可追溯记录，成员无需重绑。
func (a *app) confirmAwake(teamID, key, op string) error {
	return a.withRestTeam(teamID, "wake", func(t *Team) error {
		r := t.role(key)
		if r == nil || r.Rest == nil {
			return nil
		}
		// 取锁前的观测可能已过期，持锁后重新看一次。
		o, ok := a.rt.Agent(string(r.Pane))
		old, now := *r.Identity, identOf(o)
		if r.Rest.OpID != op || !ok || o.Status == "blocked" || !sameButTerminal(old, now) || now.TerminalID == "" {
			return refuse("state_changed", "%s", L("编组状态在取锁期间变化；请重试。"))
		}
		pane := string(r.Pane)
		if now.TerminalID != old.TerminalID {
			p, msg := a.rebindPaneCtx(t, pane)
			if msg != "" || p.TerminalID != now.TerminalID {
				return refuse("pane_context", L("pane %s 的上下文核对未通过：%s"), pane, msg)
			}
			record := RebindRecord{OpID: op, At: nowStamp(), Result: "committed", Confirm: []string{wakeConfirm},
				Steps: []RebindStep{{Role: key, Pane: pane, Name: r.Name, Old: old, New: now, Result: "done"}}}
			// 有未完成的重绑计划时锚点记录归那份计划管，这里不动。
			switch {
			case t.RebindPending != nil:
			case t.Anchor.PaneID == pane && t.Anchor.TerminalID == old.TerminalID:
				record.AnchorOld, record.AnchorNew = old.TerminalID, now.TerminalID
				t.Anchor.TerminalID = now.TerminalID
				if id := t.Anchor.Identity; id != nil && sameIdent(*id, old) {
					t.Anchor.Identity = identCopy(&now)
				}
			case t.Anchor.PaneID != pane && t.Anchor.Identity == nil:
				// 单独的 shell 锚点在同一次 Rex 重启里换了终端：核对通过就一起采用，否则整组会一直提示重绑。
				if ap, msg := a.rebindPaneCtx(t, t.Anchor.PaneID); msg == "" && ap.TerminalID != t.Anchor.TerminalID {
					record.AnchorOld, record.AnchorNew = t.Anchor.TerminalID, ap.TerminalID
					t.Anchor.TerminalID = ap.TerminalID
				}
			}
			t.Rebinds = append(t.Rebinds, record)
			r.Identity, r.LaunchIdentity, r.PaneTerminal = identCopy(&now), identCopy(&now), now.TerminalID
		}
		r.NativeCompactPct = a.pinResumePct(teamID, key, r)
		r.Rest = nil
		return a.save(t)
	})
}

// wakeRetarget 沿 wake 记录把冻结身份接到当前身份上：同成员、同 pane、同 kind、同 session，只换 terminal。
// 接不上时返回原值与 false；比较规则仍是 sameTarget，不放宽。
func wakeRetarget(t *Team, key string, frozen Ident) (Ident, bool) {
	cur, moved := frozen, false
	for _, record := range t.Rebinds {
		if record.Result != "committed" || !slices.Contains(record.Confirm, wakeConfirm) {
			continue
		}
		for _, s := range record.Steps {
			if s.Role == key && rosterMatches(cur, s.Old) && sameButTerminal(s.Old, s.New) {
				cur, moved = s.New, true
			}
		}
	}
	return cur, moved
}

// retarget 把台账里冻结的收件人与发件人身份更新到恢复后的身份，并在台账留一行。
func (a *app) retarget(t, tt *Team, key, sub string, m *message) {
	changed := false
	move := func(team *Team, member string, frozen **Ident) {
		r := team.role(member)
		if *frozen == nil || r == nil || r.Identity == nil || rosterMatches(**frozen, *r.Identity) {
			return
		}
		if next, ok := wakeRetarget(team, member, **frozen); ok && rosterMatches(next, *r.Identity) {
			*frozen, changed = &next, true
		}
	}
	move(tt, key, &m.Target)
	move(t, m.From, &m.Sender)
	if changed && m.Delivery == "NOT_SENT" {
		row := *m
		row.Note = fmt.Sprintf("retargeted_after_wake %s", row.Note)
		if err := a.appendLedger(sub, row); err != nil {
			a.warnf("%v", err)
		}
	}
}

// reopenAllAt 接回全部在册成员。anchorPane 非空时要求整组确证关闭，并以它为新锚点；
// 为空时沿用原锚点，要求成员全部确证关闭且原锚点仍是记录的那个。adopted 表示 anchorPane 已记为锚点。
func (a *app) reopenAllAt(teamID, anchorPane string) (adopted bool, err error) {
	if err := a.loadLaunchConfig(); err != nil {
		return false, a.fail("%v", err)
	}
	t, err := a.st.load(teamID)
	if err != nil {
		return false, a.fail("%v", err)
	}
	keys := []string{"anchor-" + t.Anchor.PaneID}
	if anchorPane != "" && anchorPane != t.Anchor.PaneID {
		keys = append(keys, "anchor-"+anchorPane)
	}
	release, err := a.restLocks(reopenStep, append(keys, "team-"+teamID)...)
	if err != nil {
		return false, a.fail("%v", err)
	}
	defer release()
	if t, err = a.st.load(teamID); err != nil {
		return false, a.fail("%v", err)
	}
	switch {
	case t.RebindPending != nil:
		return false, a.fail(L("编组有未完成的重绑计划，不恢复也不跳转；先运行 %s rebind --team %s。"), a.cliPrefix(), teamID)
	case t.Pending != nil:
		return false, a.fail(L("编组有未确认的操作（%s），不恢复也不跳转；先运行 %s status --team %s 核对。"), t.Pending.Step, a.cliPrefix(), teamID)
	case anchorPane != "" && !a.allClosed(t):
		return false, a.fail("%s", L("编组并非全部确证关闭，不改锚点。"))
	case anchorPane == "":
		if msg := a.keptAnchorBlocker(t); msg != "" {
			return false, a.fail("%s", msg)
		}
	}
	rejoined := false
	for _, key := range t.members() {
		did, err := a.rejoin(t, key, anchorPane, false)
		rejoined = rejoined || did
		if err != nil {
			a.reopenFooter(t, rejoined)
			return t.Anchor.PaneID == anchorPane, err
		}
	}
	a.reopenFooter(t, rejoined)
	return t.Anchor.PaneID == anchorPane, nil
}

// keptAnchorBlocker 是沿用原锚点接回的前提。
func (a *app) keptAnchorBlocker(t *Team) string {
	for _, k := range t.members() {
		if r := t.role(k); r.Pane != "" && a.paneState(t, string(r.Pane), recordedTerminal(r)) != paneClosed {
			return fmt.Sprintf(L("%s 的 pane %s 没有确证关闭，未接回。"), k, r.Pane)
		}
	}
	// 接回不放宽锚点目录：用成员同样的严格核对。
	p, msg := a.rebindPaneCtx(t, t.Anchor.PaneID)
	if binding := a.anchorBinding(t, p, msg); binding != "bound" {
		return fmt.Sprintf(L("锚点 pane 与记录不符（%s），未接回。"), binding)
	}
	if want := t.Anchor.Identity; want != nil {
		if o, ok := a.rt.Agent(t.Anchor.PaneID); !ok || !sameIdent(identOf(o), *want) {
			return L("锚点 pane 里的 agent 与记录不符或读不到，未接回。")
		}
	}
	return ""
}
