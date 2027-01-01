package main

// Herdr 上的跳转与整组接回。编组状态不记录它开在哪个 Herdr 会话，面板只操作当前会话，查不到时不断言已关闭。

import (
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

// panelHerdrHost 是面板在 Herdr 上额外需要的操作。
type panelHerdrHost interface {
	runtime.Host
	FocusAgent(name string) error
	NewWorkspace(label, cwd string) (workspace, pane string, err error)
	WorkspacePanes(workspace string) ([]string, bool)
	CloseWorkspace(workspace string) error
	Foreground(pane string) ([]herdr.Proc, bool)
}

// jumpHerdr 按角色名与冻结身份核对后切焦点。Herdr 的焦点由同一会话的所有客户端共享。
func (p *panel) jumpHerdr(sel panelSel) {
	p.say("%s", L("正在跳转…"))
	p.background(func() panelMsg {
		c := p.child("herdr", io.Discard)
		target := func() (string, bool) {
			t, err := c.st.load(sel.key.id)
			if err != nil {
				return "", false
			}
			r := t.role(sel.member)
			if r == nil || r.Identity == nil {
				return "", false
			}
			o, ok := c.rt.Agent(r.Name)
			return r.Name, ok && o.Name == r.Name && o.PaneID == string(r.Pane) && sameIdent(identOf(o), *r.Identity)
		}
		jumped, note := false, ""
		h, supported := c.rt.(panelHerdrHost)
		name, ok := target()
		switch {
		case !supported || !ok:
			note = L("当前 Herdr 会话里核对不到该成员的 agent，未跳转。")
			p.a.logFail("jump", "%s", note)
		default:
			if err := h.FocusAgent(name); err != nil {
				note = L("切换结果不确定，不重试：") + clean(err.Error())
				p.a.logFail("jump", "%s %v", L("切换结果不确定，不重试："), err)
			} else if now, ok := target(); !ok || now != name {
				note = L("已发出切换，但之后核对不到该成员；请确认当前停在哪里。")
				p.a.logFail("jump", "%s", note)
			} else {
				jumped = true
			}
		}
		return func(p *panel) {
			if p.undisturbed() {
				p.notice = nil
			}
			if note != "" {
				p.report(note)
			}
			if jumped {
				p.jumps++
				p.acknowledge(sel.key)
			}
		}
	})
}

// confirmFresh：锚点也查不到时，由用户确认编组确实关了，才在当前会话新建 workspace。
func (p *panel) confirmFresh(sel panelSel, r *panelRow) {
	p.ask("fresh", panelSel{key: sel.key, member: sel.member}, r,
		fmt.Sprintf(L("当前 Herdr 会话里找不到编组 %s（%s）；若它在别的会话，请到那边打开。确认它已关闭、要在当前会话新建工作区接回吗？[y/N]"), r.disk.project, r.key.id))
}

// reopenInWorkspace 新建一个 Herdr workspace 作锚点。失败时只关掉能证明仍是空的那个。
func (a *app) reopenInWorkspace(t *Team, intent panelReopenIntent, last panelReopenMark) error {
	h, ok := a.rt.(panelHerdrHost)
	if !ok {
		return a.fail("%s", L("当前宿主不支持新建工作区。"))
	}
	for _, k := range t.members() {
		if id := t.role(k).Identity; id != nil && id.Session != "" {
			if msg := liveBlocker(*id, false); msg != "" {
				return a.fail(L("%s：%s"), k, msg)
			}
		}
	}
	if last.label != "" {
		if last.workspace == "" {
			return a.fail(L("上次接回在新建工作区时中断，不确定是否建成；在 Herdr 里核对名为 %s 的工作区并处理后，删除 %s 再重试。"), last.label, intent.path)
		}
		panes, ok := h.WorkspacePanes(last.workspace)
		if !ok || len(panes) > 0 || !h.PaneGone(last.pane) {
			return a.fail(L("上次接回没走完，工作区 %s 可能还在或读不到；在 Herdr 里核对并处理后，删除 %s 再重试。"), last.workspace, intent.path)
		}
		if err := intent.clear(); err != nil {
			return a.fail("%v", err)
		}
	}
	mark := panelReopenMark{label: strings.TrimSpace(clean(filepath.Base(t.CWD)))}
	if err := intent.record(mark); err != nil {
		return a.fail("%v", err)
	}
	workspace, pane, err := h.NewWorkspace(mark.label, t.CWD)
	mark.workspace, mark.pane = workspace, pane
	if x, ok := h.Pane(pane); ok && pane != "" {
		mark.terminal = x.TerminalID
	}
	if workspace != "" {
		if e := intent.record(mark); e != nil {
			a.warnf("%v", e)
		}
	}
	if err != nil {
		if workspace != "" {
			a.warnf(L("已建出工作区 %s，但认不全，保留它。"), workspace)
		}
		return a.fail(L("新建 Herdr 工作区失败：%v"), err)
	}
	// 没有 terminal_id 就认不出锚点是否已落盘，接下去可能把已登记的工作区当空的关掉。
	if mark.terminal == "" {
		a.warnf(L("已建出工作区 %s，但认不全，保留它。"), workspace)
		return a.fail(L("读不到新 pane %s 的终端标识，未接回。"), pane)
	}
	adopted, known, err := a.adoptAll(t.TeamID, mark)
	if err != nil {
		switch {
		case !known:
			a.warnf(L("读不回编组状态，不确定 %s 是否已记为锚点；保留它和接回记录。"), workspace)
		case adopted:
			a.settleReopenMark(intent)
			a.warnf(L("新工作区 %s 可能已记为编组锚点，保留。"), workspace)
		case emptyWorkspace(h, workspace, pane) && h.CloseWorkspace(workspace) == nil:
			a.settleReopenMark(intent)
			a.outf(L("已关闭本次新建的工作区 %s。\n"), workspace)
		default:
			a.warnf(L("无法确认新建的工作区 %s 仍是空的，保留它；确认无用后手工关闭。"), workspace)
		}
		return err
	}
	a.settleAdopted(intent, workspace, adopted)
	return nil
}

// emptyWorkspace：只有那一个 pane，里面没有 agent，前台只是在等输入的 shell。任何一项读不到都不算。
func emptyWorkspace(h panelHerdrHost, workspace, pane string) bool {
	panes, ok := h.WorkspacePanes(workspace)
	if !ok || !slices.Equal(panes, []string{pane}) {
		return false
	}
	if state, _ := h.Occupancy(pane); state != "idle" {
		return false
	}
	procs, ok := h.Foreground(pane)
	return ok && len(procs) == 1 && idleShell(procs[0].Argv)
}

func idleShell(argv []string) bool {
	if len(argv) == 0 || slices.ContainsFunc(argv[1:], func(a string) bool { return a != "-l" && a != "-i" }) {
		return false
	}
	return slices.Contains([]string{"sh", "bash", "zsh", "fish", "dash", "ksh"}, strings.TrimPrefix(filepath.Base(argv[0]), "-"))
}
