package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

// fakeHerdrHost 只覆盖面板用到的宿主方法，pane 与 agent 放在内存里。
type fakeHerdrHost struct {
	herdr.Runtime
	cwd            string
	panes          map[string]runtime.Pane
	agents         map[string]runtime.Agent // 按 pane
	calls          []string
	focusErr       error
	afterFocus     func()
	newErr         error
	foreground     []herdr.Proc
	tab            string
	tabLabel       string
	renameErr      error
	unreadable     string // 查得到存在、读不出内容的 pane
	listUnreadable bool
	namedSession   string // 按名字查到的会话与按 pane 查到的不同
	noTerminal     bool   // 新建 pane 读不到 terminal_id
	onRun          func()
}

func (f *fakeHerdrHost) Pane(id string) (runtime.Pane, bool) {
	p, ok := f.panes[id]
	return p, ok && id != f.unreadable
}
func (f *fakeHerdrHost) PaneGone(id string) bool { _, ok := f.panes[id]; return !ok }
func (f *fakeHerdrHost) Agent(target string) (runtime.Agent, bool) {
	for pane, a := range f.agents {
		if pane == target || a.Name == target {
			if pane != target && f.namedSession != "" {
				a.Session = f.namedSession
			}
			return a, true
		}
	}
	return runtime.Agent{}, false
}
func (f *fakeHerdrHost) Occupancy(pane string) (string, string) {
	if _, ok := f.agents[pane]; ok {
		return "occupied", ""
	}
	return "idle", "agent_not_found"
}
func (f *fakeHerdrHost) Screen(string, bool) (string, bool) { return "", true }
func (f *fakeHerdrHost) FocusAgent(name string) error {
	f.calls = append(f.calls, "focus "+name)
	if f.afterFocus != nil {
		f.afterFocus()
	}
	return f.focusErr
}
func (f *fakeHerdrHost) NewWorkspace(label, cwd string) (string, string, error) {
	f.calls = append(f.calls, "new "+label)
	terminal := "term9"
	if f.noTerminal {
		terminal = ""
	}
	f.panes["w9:p1"] = runtime.Pane{PaneID: "w9:p1", CWD: cwd, WorkspaceID: "w9", TabID: "w9:t1", TerminalID: terminal}
	return "w9", "w9:p1", f.newErr
}
func (f *fakeHerdrHost) WorkspacePanes(ws string) (out []string, ok bool) {
	for id, p := range f.panes {
		if p.WorkspaceID == ws {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out, !f.listUnreadable
}
func (f *fakeHerdrHost) CloseWorkspace(ws string) error {
	f.calls = append(f.calls, "close "+ws)
	return nil
}
func (f *fakeHerdrHost) Foreground(string) ([]herdr.Proc, bool) {
	return f.foreground, f.foreground != nil
}
func (f *fakeHerdrHost) TabOf(string) (string, string, string, error) {
	return "", f.tab, f.tabLabel, nil
}
func (f *fakeHerdrHost) RenameTab(_, id, label string) error {
	f.calls = append(f.calls, "rename "+id+" "+label)
	return f.renameErr
}
func (f *fakeHerdrHost) log() string { return strings.Join(f.calls, "\n") }

// elsewhere 模拟编组开在另一个 Herdr 会话：当前会话里一个记录的 pane 都没有。
func (f *fakeHerdrHost) elsewhere() {
	f.panes, f.agents = map[string]runtime.Pane{}, map[string]runtime.Agent{}
}

// closeMembers 只关成员的 pane，锚点还在。
func (f *fakeHerdrHost) closeMembers(t *Team) {
	for _, k := range t.members() {
		p := string(t.role(k).Pane)
		delete(f.panes, p)
		delete(f.agents, p)
	}
}

func panelHerdrEnv(t *testing.T) (*tenv, *fakeHerdrHost, *panel, *Team) {
	t.Helper()
	e := newEnv(t)
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc", "advisor": "none" }, "projects": {} }`)
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	t.Setenv("NAKAMA_ANCHOR_PANE", "")
	team, err := newStore().load(id)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeHerdrHost{cwd: team.CWD, panes: map[string]runtime.Pane{}, agents: map[string]runtime.Agent{}, tab: "w1:t1", tabLabel: "old"}
	pane := func(id, terminal string) {
		f.panes[id] = runtime.Pane{PaneID: id, CWD: team.CWD, WorkspaceID: team.Anchor.WorkspaceID, TabID: team.Anchor.TabID, TerminalID: terminal}
	}
	pane(team.Anchor.PaneID, team.Anchor.TerminalID)
	if i := team.Anchor.Identity; i != nil {
		f.agents[team.Anchor.PaneID] = runtime.Agent{PaneID: i.PaneID, TerminalID: i.TerminalID, Kind: i.Kind, Session: i.Session, Status: "idle"}
	}
	for _, k := range team.members() {
		r := team.role(k)
		i := r.Identity
		pane(string(r.Pane), i.TerminalID)
		f.agents[string(r.Pane)] = runtime.Agent{Name: r.Name, PaneID: i.PaneID, TerminalID: i.TerminalID, Kind: i.Kind, Session: i.Session, Status: "idle"}
	}
	swap(t, &panelHost, func(string, io.Writer) runtime.Host { return f })
	var out syncBuf
	p := newPanel(&app{stdout: &out, stderr: &out, root: e.repoRoot, st: newStore()})
	p.reload()
	p.sel = panelSel{key: panelKey{"herdr", id}}
	p.load()
	return e, f, p, team
}

func TestPanelHerdrJump(t *testing.T) {
	_, f, p, team := panelHerdrEnv(t)
	p.press(t, "enter")
	eq(t, f.log(), "focus "+team.role("O1").Name, "按角色名切焦点："+p.noticeText())
	eq(t, p.jumps > 0, true, "成功后退出："+p.noticeText())
}

func TestPanelHerdrJumpUncertain(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(f *fakeHerdrHost, pane string)
		want string
	}{
		"命令失败":   {func(f *fakeHerdrHost, _ string) { f.focusErr = errors.New("timeout") }, "不重试"},
		"事后核对不上": {func(f *fakeHerdrHost, pane string) { f.afterFocus = func() { delete(f.agents, pane) } }, "之后核对不到"},
	} {
		t.Run(name, func(t *testing.T) {
			_, f, p, team := panelHerdrEnv(t)
			c.set(f, string(team.role("O1").Pane))
			p.press(t, "enter")
			has(t, p.noticeText(), c.want, "说明")
			eq(t, p.quit, false, "留在面板")
			eq(t, strings.Count(f.log(), "focus "), 1, "不重试")
		})
	}
}

func TestPanelHerdrJumpChecksName(t *testing.T) {
	_, f, p, team := panelHerdrEnv(t)
	pane := string(team.role("O1").Pane)
	a := f.agents[pane]
	a.Name = "someone-else"
	f.agents[pane] = a
	p.load()
	p.press(t, "enter")
	eq(t, f.log(), "", "名字对不上不切焦点："+p.noticeText())
	eq(t, p.quit, false, "留在面板")
}

func TestPanelHerdrNotFound(t *testing.T) {
	_, f, p, _ := panelHerdrEnv(t)
	f.elsewhere()
	p.load()
	p.press(t, "right")
	screen := p.screen(100)
	has(t, screen, "已关闭或找不到 1", "和已关闭的归一组，标题不断言")
	has(t, screen, "当前会话中找不到", "列表措辞")
	has(t, screen, "找不到  ", "成员行")
	has(t, screen, "W1?", "记号仍是未知")
	rest := strings.ReplaceAll(screen, "已关闭或找不到", "")
	eq(t, strings.Contains(rest, "已关闭") || strings.Contains(rest, " 关"), false, "不断言已关闭："+screen)

	var anchors []string
	swap(t, &panelReopenAll, func(_ *app, _, pane string) (bool, error) { anchors = append(anchors, pane); return true, nil })
	p.press(t, "enter")
	has(t, p.noticeText(), "当前 Herdr 会话里找不到编组 "+p.rows[p.sel.key].disk.project+"（"+p.sel.key.id+"）；若它在别的会话，请到那边打开", "先提示，写明编组")
	eq(t, f.log()+strconv.Itoa(len(anchors)), "0", "没确认不建")
	p.press(t, "n")
	eq(t, f.log()+strconv.Itoa(len(anchors)), "0", "拒绝确认不建")

	p.press(t, "enter", "y")
	eq(t, f.log(), "new "+filepath.Base(f.cwd), "确认后建工作区："+p.noticeText())
	eq(t, strings.Join(anchors, ","), "w9:p1", "新 pane 作锚点")
}

func TestPanelHerdrConfirmRechecksAnchor(t *testing.T) {
	_, f, p, team := panelHerdrEnv(t)
	panes := f.panes
	f.elsewhere()
	p.load()
	p.press(t, "enter")
	f.panes = map[string]runtime.Pane{team.Anchor.PaneID: panes[team.Anchor.PaneID]}
	p.press(t, "y")
	eq(t, f.log(), "", "锚点又能查到时不建："+p.noticeText())
}

func TestPanelHerdrKeptAnchor(t *testing.T) {
	_, f, p, team := panelHerdrEnv(t)
	f.closeMembers(team)
	p.load()
	has(t, p.screen(100), "已关闭 1", "锚点还在就是同一个会话")
	got := []string{}
	swap(t, &panelReopenAll, func(a *app, _, pane string) (bool, error) { got = append(got, "["+pane+"]"); return false, nil })
	p.press(t, "enter", "y")
	eq(t, strings.Join(got, ""), "[]", "沿用原锚点："+p.noticeText())
	eq(t, f.log(), "", "不新建工作区")
}

func TestPanelHerdrReusedAnchorID(t *testing.T) {
	_, f, p, team := panelHerdrEnv(t)
	f.closeMembers(team)
	x := f.panes[team.Anchor.PaneID]
	x.TerminalID = "term-other"
	f.panes[team.Anchor.PaneID] = x
	delete(f.agents, team.Anchor.PaneID)
	p.load()
	called := false
	swap(t, &panelReopenAll, func(*app, string, string) (bool, error) { called = true; return false, nil })
	p.press(t, "enter")
	eq(t, called || f.log() != "", false, "candidate 不接回")
	has(t, p.noticeText(), "重启后待接回", "说明原因")
}

func TestPanelHerdrLiveSessionRefused(t *testing.T) {
	e, f, p, _ := panelHerdrEnv(t)
	const session = "sess-live"
	setTeam(t, e, p.sel.key, func(m map[string]any) {
		for _, k := range []string{"identity", "launch_identity"} {
			if id, ok := rexRole(m, "O1")[k].(map[string]any); ok {
				id["session"] = session
			}
		}
	})
	p.reload()
	f.elsewhere()
	p.load()
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	dir := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "sessions")
	os.MkdirAll(dir, 0o755)
	writeFile(t, filepath.Join(dir, "live.json"), []byte(fmt.Sprintf(`{"pid":%d,"sessionId":%q}`, os.Getpid(), session)))
	p.press(t, "enter", "y")
	eq(t, f.log(), "", "会话还活着不建："+p.noticeText())
	has(t, p.a.stdout.(*syncBuf).String(), "会话仍在运行", "原因")
}

func TestPanelHerdrNewWorkspaceCleanup(t *testing.T) {
	shell := []herdr.Proc{{Argv: []string{"-zsh"}, Pid: 1}}
	for name, c := range map[string]struct {
		set    func(t *testing.T, e *tenv, f *fakeHerdrHost, p *panel)
		closed bool
	}{
		"空工作区": {func(*testing.T, *tenv, *fakeHerdrHost, *panel) {}, true},
		"多了一个": {func(_ *testing.T, _ *tenv, f *fakeHerdrHost, _ *panel) {
			f.panes["w9:p2"] = runtime.Pane{PaneID: "w9:p2", WorkspaceID: "w9"}
		}, false},
		"有别的命令": {func(_ *testing.T, _ *tenv, f *fakeHerdrHost, _ *panel) {
			f.foreground = []herdr.Proc{{Argv: []string{"vim"}}}
		}, false},
		"脚本在跑": {func(_ *testing.T, _ *tenv, f *fakeHerdrHost, _ *panel) {
			f.foreground = []herdr.Proc{{Argv: []string{"bash", "-c", "sleep 9"}}}
		}, false},
		"有 agent": {func(_ *testing.T, _ *tenv, f *fakeHerdrHost, _ *panel) {
			f.agents["w9:p1"] = runtime.Agent{PaneID: "w9:p1"}
		}, false},
		"读不到前台": {func(_ *testing.T, _ *tenv, f *fakeHerdrHost, _ *panel) { f.foreground = nil }, false},
		"已被接管": {func(t *testing.T, e *tenv, _ *fakeHerdrHost, p *panel) {
			setTeam(t, e, p.sel.key, func(m map[string]any) {
				a := m["anchor"].(map[string]any)
				a["pane_id"], a["workspace_id"], a["terminal_id"] = "w9:p1", "w9", "term9"
			})
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			e, f, p, _ := panelHerdrEnv(t)
			f.elsewhere()
			f.foreground = shell
			p.load()
			swap(t, &panelReopenAll, func(a *app, _, _ string) (bool, error) {
				c.set(t, e, f, p)
				return false, a.fail("boom")
			})
			p.press(t, "enter", "y")
			eq(t, strings.Contains(f.log(), "close w9"), c.closed, "清理："+f.log())
		})
	}
}

// 从管理菜单返回后重读列表，光标换了行：紧接着的回车不作数。
func TestPanelReturnFromMenuGuardsEnter(t *testing.T) {
	_, f, p, team := panelHerdrEnv(t)
	st := newStore()
	raw, err := os.ReadFile(st.file(team.TeamID))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, st.file("task_ffffffffffff"), []byte(strings.ReplaceAll(string(raw), team.TeamID, "task_ffffffffffff")))
	p.reload()
	p.load()
	p.sel, p.moved = panelSel{key: panelKey{"herdr", team.TeamID}}, true
	now := time.Now()
	swap(t, &panelNow, func() time.Time { return now })
	swap(t, &panelPick, func(*app, []string) error { return os.Remove(st.file(team.TeamID)) })
	t.Setenv("NAKAMA_ANCHOR_PANE", team.Anchor.PaneID)
	p.press(t, "m")
	eq(t, p.sel.key.id, "task_ffffffffffff", "光标换到了另一个编组")
	p.load()
	p.press(t, "enter")
	eq(t, f.log()+p.noticeText(), "", "保护期内不动作")
	now = now.Add(panelSettle)
	p.press(t, "enter")
	eq(t, f.log()+p.noticeText() != "", true, "过了保护期回车才生效")
}

// 上次建的工作区读不到不等于没了：保留记录并停下；确认为空或不存在才重建。
func TestPanelHerdrUnreadableWorkspaceKeepsMark(t *testing.T) {
	_, f, p, _ := panelHerdrEnv(t)
	intent := newPanelReopenIntent(newStore().dir, p.sel.key.id)
	old := panelReopenMark{label: "old", pane: "w8:p1", workspace: "w8"}
	if err := os.MkdirAll(filepath.Dir(intent.path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := intent.record(old); err != nil {
		t.Fatal(err)
	}
	f.elsewhere()
	f.listUnreadable = true
	p.load()
	swap(t, &panelReopenAll, func(*app, string, string) (bool, error) { return true, nil })
	p.press(t, "enter", "y")
	eq(t, f.log(), "", "读不到时不重建")
	has(t, p.a.stdout.(*syncBuf).String(), "删除 "+intent.path, "给出记录文件")
	mark, err := intent.pending()
	if err != nil {
		t.Fatal(err)
	}
	eq(t, mark, old, "记录保留")
	f.listUnreadable = false
	p.load()
	p.press(t, "enter", "y")
	eq(t, f.log(), "new "+filepath.Base(f.cwd), "确认不存在后重建："+p.noticeText())
}

// 读不到新 pane 的 terminal_id 就认不出锚点是否落盘：不接回，工作区和记录都留着。
func TestPanelHerdrNewWorkspaceWithoutTerminal(t *testing.T) {
	_, f, p, team := panelHerdrEnv(t)
	f.elsewhere()
	f.noTerminal = true
	f.foreground = []herdr.Proc{{Argv: []string{"-zsh"}, Pid: 1}}
	p.load()
	called := false
	swap(t, &panelReopenAll, func(*app, string, string) (bool, error) { called = true; return true, nil })
	p.press(t, "enter", "y")
	eq(t, called, false, "不接回")
	eq(t, f.log(), "new "+filepath.Base(f.cwd), "不关")
	has(t, p.a.stdout.(*syncBuf).String(), "认不全，保留它", "说明")
	mark, err := newPanelReopenIntent(newStore().dir, team.TeamID).pending()
	if err != nil {
		t.Fatal(err)
	}
	eq(t, mark.workspace+" "+mark.pane, "w9 w9:p1", "记录保留")
}

// 接回后状态读不回：工作区与记录都保留。
func TestPanelHerdrUnreadableStateKeepsWorkspace(t *testing.T) {
	for name, fail := range map[string]bool{"命令失败": true, "命令成功": false} {
		t.Run(name, func(t *testing.T) {
			_, f, p, team := panelHerdrEnv(t)
			f.elsewhere()
			f.foreground = []herdr.Proc{{Argv: []string{"-zsh"}, Pid: 1}}
			p.load()
			swap(t, &panelReopenAll, func(a *app, _, _ string) (bool, error) {
				writeFile(t, a.st.file(team.TeamID), []byte("{"))
				if fail {
					return false, a.fail("boom")
				}
				return true, nil
			})
			p.press(t, "enter", "y")
			eq(t, strings.Contains(f.log(), "close "), false, "不关："+f.log())
			mark, err := newPanelReopenIntent(newStore().dir, team.TeamID).pending()
			if err != nil {
				t.Fatal(err)
			}
			eq(t, mark.workspace, "w9", "记录保留")
		})
	}
}

// 复核期间用户进入了别的模式：旧结果不改模式，动作不执行。
func TestPanelResultDoesNotPreemptMode(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(f *fakeHerdrHost, t *Team)
		keys  []string // 发起动作的按键，最后一个之后结果还没回来
		then  string
		mode  panelMode
	}{
		{"接回确认", func(f *fakeHerdrHost, _ *Team) { f.elsewhere() }, []string{"enter"}, "/", modeSearch},
		{"跳转", func(*fakeHerdrHost, *Team) {}, []string{"enter"}, "?", modeHelp},
		{"沿用原锚点接回", func(f *fakeHerdrHost, team *Team) { f.closeMembers(team) }, []string{"enter"}, "/", modeSearch},
		{"跳转时归档确认", func(*fakeHerdrHost, *Team) {}, []string{"enter"}, "a", modeConfirm},
		{"归档", func(*fakeHerdrHost, *Team) {}, []string{"a", "y"}, "/", modeSearch},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, f, p, team := panelHerdrEnv(t)
			c.setup(f, team)
			p.load()
			acted := 0
			swap(t, &panelReopenAll, func(*app, string, string) (bool, error) { acted++; return true, nil })
			swap(t, &panelDown, func(*app, []string) error { acted++; return nil })
			for _, k := range c.keys {
				p.confirmAt = time.Time{}
				p.key(k)
			}
			eq(t, p.busy, true, "前置：结果还没回来")
			p.key(c.then)
			p.settle(t)
			eq(t, p.mode, c.mode, "模式保持")
			eq(t, f.log()+strconv.Itoa(acted), "0", "动作未执行")
			eq(t, p.quit, false, "面板还在")
			has(t, p.noticeText(), "未执行", "说明")
			if c.mode == modeConfirm {
				has(t, p.noticeText(), "归档编组", "确认提示还在")
			}
		})
	}
}

// 接回或唤醒已经做完：取消的只是跳转。失败时保留失败说明。
func TestPanelRestoredThenPreempted(t *testing.T) {
	for _, c := range []struct {
		name string
		fail bool
		want string
	}{{"接回", false, "已接回，但"}, {"接回失败", true, "恢复未完成"}} {
		t.Run(c.name, func(t *testing.T) {
			_, f, p, team := panelHerdrEnv(t)
			f.closeMembers(team)
			p.load()
			swap(t, &panelReopenAll, func(a *app, _, _ string) (bool, error) {
				if c.fail {
					return false, a.fail("boom")
				}
				return true, nil
			})
			p.press(t, "enter")
			p.confirmAt = time.Time{}
			p.key("y")
			p.apply(<-p.results) // 复核完成，接回已执行，接回后的复核还在路上
			if !c.fail {
				p.key("/")
			}
			p.settle(t)
			has(t, p.noticeText(), c.want, "说明")
			eq(t, strings.Contains(p.noticeText(), "动作未执行"), false, "做完的不能说未执行")
		})
	}
}

// 收起与恢复只在 Rex 上。
func TestPanelWokenThenPreempted(t *testing.T) {
	e, f, p, _ := panelRexEnv(t)
	setRest(t, e, p.sel.key, "rested", "O1", "W1")
	p.reload()
	p.load()
	woke := false
	swap(t, &panelWake, func(*app, []string) error {
		woke = true
		setRest(t, e, p.sel.key, "", "O1", "W1")
		return nil
	})
	p.key("enter")
	p.apply(<-p.results)
	eq(t, woke, true, "前置：已唤醒："+p.noticeText())
	p.key("?")
	p.settle(t)
	has(t, p.noticeText(), "已恢复，但", "说明")
	eq(t, strings.Contains(f.log(), "focus "), false, "没有跳转")
}

// 前一个跳转还没结束时确认归档：说明未归档，面板不随跳转退出。
func TestPanelConfirmWhileBusyIsNotDropped(t *testing.T) {
	_, f, p, _ := panelHerdrEnv(t)
	called := false
	swap(t, &panelDown, func(*app, []string) error { called = true; return nil })
	p.key("enter")
	p.apply(<-p.results) // 复核完成，跳转在路上
	eq(t, p.busy, true, "前置")
	p.key("a")
	p.confirmAt = time.Time{}
	p.key("y")
	p.settle(t)
	eq(t, called, false, "没有归档")
	has(t, p.noticeText(), "未归档", "说明")
	eq(t, p.quit, false, "面板还在："+f.log())
	p.press(t, "a", "y")
	eq(t, called, true, "之后照常归档："+p.noticeText())
}

func TestPanelRenameWhileBusy(t *testing.T) {
	_, f, p, _ := panelHerdrEnv(t)
	p.press(t, "n", "x")
	p.busy = true
	p.key("enter")
	has(t, p.noticeText(), "未改名", "说明")
	eq(t, p.mode, modeRename, "输入保留")
	eq(t, f.log(), "", "没写")
}

// 按名字查到的会话换了：不改名。
func TestPanelRenameSessionChanged(t *testing.T) {
	_, f, p, _ := panelHerdrEnv(t)
	f.namedSession = "sess-other"
	p.press(t, "n")
	eq(t, p.mode, modeList, "不进输入框")
	has(t, p.noticeText(), "核对不到 Owner", "原因")
	f.namedSession = ""
	p.press(t, "n", "x")
	f.namedSession = "sess-other"
	p.press(t, "enter")
	eq(t, f.log(), "", "确认时再核对一次")
}

// 新建的 pane 撞上别的编组记录过的编号：拒绝接回，编组状态不变，关掉本次建出且仍空的工作区。
func TestPanelHerdrPaneIDTakenByOtherTeam(t *testing.T) {
	e, f, p, team := panelHerdrEnv(t)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	setTeam(t, e, p.sel.key, func(m map[string]any) {
		for _, key := range team.members() {
			for _, k := range []string{"identity", "launch_identity"} {
				if id, ok := rexRole(m, key)[k].(map[string]any); ok {
					id["session"] = "sess-" + key
				}
			}
		}
	})
	p.reload()
	for _, key := range team.members() {
		writeTranscript(t, "sess-"+key)
	}
	st := newStore()
	raw, err := os.ReadFile(st.file(team.TeamID))
	if err != nil {
		t.Fatal(err)
	}
	other := strings.ReplaceAll(string(raw), team.TeamID, "task_ffffffffffff")
	other = strings.ReplaceAll(other, `"`+team.Anchor.PaneID+`"`, `"w9:p1"`)
	writeFile(t, st.file("task_ffffffffffff"), []byte(other))
	f.elsewhere()
	f.foreground = []herdr.Proc{{Argv: []string{"-zsh"}, Pid: 1}}
	p.load()
	p.press(t, "enter", "y")
	has(t, p.a.stdout.(*syncBuf).String(), "已属于某个编组", "原因")
	eq(t, f.log(), "new "+filepath.Base(f.cwd)+"\nclose w9", "关掉本次建出的工作区")
	after, _ := os.ReadFile(st.file(team.TeamID))
	eq(t, string(after), string(raw), "编组状态不变")
}

// 同一 pane ID 不算接管：磁盘上的 workspace 与 terminal 也要一致。
func TestPanelHerdrAdoptionNeedsTerminal(t *testing.T) {
	e, f, p, _ := panelHerdrEnv(t)
	f.elsewhere()
	f.foreground = []herdr.Proc{{Argv: []string{"zsh"}}}
	p.load()
	swap(t, &panelReopenAll, func(a *app, _, pane string) (bool, error) {
		setTeam(t, e, p.sel.key, func(m map[string]any) { m["anchor"].(map[string]any)["pane_id"] = pane })
		return true, a.fail("boom")
	})
	p.press(t, "enter", "y")
	has(t, f.log(), "close w9", "按磁盘回读判断接管")
}

func TestPanelHerdrMarker(t *testing.T) {
	for name, c := range map[string]struct {
		mark  panelReopenMark
		alive bool
		build bool
	}{
		"建到一半":  {panelReopenMark{label: "proj"}, false, false},
		"工作区还在": {panelReopenMark{label: "proj", workspace: "w7", pane: "w7:p1"}, true, false},
		"已经没了":  {panelReopenMark{label: "proj", workspace: "w7", pane: "w7:p1"}, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			_, f, p, _ := panelHerdrEnv(t)
			f.elsewhere()
			if c.alive {
				f.panes["w7:p1"] = runtime.Pane{PaneID: "w7:p1", WorkspaceID: "w7"}
			}
			p.load()
			i := newPanelReopenIntent(newStore().dir, p.sel.key.id)
			os.MkdirAll(filepath.Dir(i.path), 0o700)
			if err := i.record(c.mark); err != nil {
				t.Fatal(err)
			}
			swap(t, &panelReopenAll, func(*app, string, string) (bool, error) { return true, nil })
			p.press(t, "enter", "y")
			eq(t, strings.Contains(f.log(), "new "), c.build, "是否新建："+f.log())
		})
	}
}

func TestPanelHerdrQueriesHaveDeadline(t *testing.T) {
	_, _, p, _ := panelHerdrEnv(t)
	slow := filepath.Join(t.TempDir(), "herdr")
	writeFile(t, slow, []byte("#!/bin/sh\nexec sleep 30\n"))
	os.Chmod(slow, 0o755)
	t.Setenv("HERDR_BIN_PATH", slow)
	swap(t, &panelDeadline, 500*time.Millisecond)
	swap(t, &panelHost, func(string, io.Writer) runtime.Host { return herdr.Runtime{Stdout: io.Discard, Stderr: io.Discard} })
	began := time.Now()
	live := p.collect(p.sel.key, nil)
	if d := time.Since(began); d > 10*time.Second {
		t.Fatalf("到点应结束子进程，用了 %v", d)
	}
	has(t, live.err, "超时", "超时不当作结果")
}

func TestPanelOrcaExplains(t *testing.T) {
	_, _, p, _ := panelHerdrEnv(t)
	k := panelKey{"orca", p.sel.key.id}
	p.rows[k] = &panelRow{key: k, disk: p.rows[p.sel.key].disk}
	p.sel = panelSel{key: k}
	p.open(p.sel, true)
	has(t, p.noticeText(), "orca terminal switch", "手工命令")
}

func TestReopenAllRefusesUnreadable(t *testing.T) {
	for name, pane := range map[string]func(t *Team) string{
		"锚点读不到": func(t *Team) string { return t.Anchor.PaneID },
		"成员读不到": func(t *Team) string { return string(t.role("W1").Pane) },
	} {
		t.Run(name, func(t *testing.T) {
			_, f, p, team := panelHerdrEnv(t)
			f.closeMembers(team)
			id := pane(team)
			if _, ok := f.panes[id]; !ok {
				f.panes[id] = runtime.Pane{PaneID: id}
			}
			f.unreadable = id
			var out syncBuf
			c := p.child("herdr", &out)
			_, err := c.reopenAllAt(team.TeamID, "")
			eq(t, err != nil, true, "应拒绝："+out.String())
			reason := "没有确证关闭"
			if name == "锚点读不到" {
				reason = "（unverified）"
			}
			has(t, out.String(), reason, "拒绝原因")
			after, _ := newStore().load(team.TeamID)
			eq(t, after.Pending == nil && after.role("O1").Pane == team.role("O1").Pane, true, "状态不变")
		})
	}
}
