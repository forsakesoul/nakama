package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// panelFake 在假 rex 之上补客户端、焦点与 session 调用；其余照旧转给假 rex 脚本。
type panelFake struct {
	mu       sync.Mutex // 面板的后台协程与并发的打开会同时读写下面这些字段
	sessions []string   // 额外列出的 session 名
	failList bool
	e        *tenv
	clients  []map[string]any
	calls    []string // client.perform / focus_block / new / kill，按顺序
	refuse   string   // client.perform 返回的错误
	noFocus  bool
	hook     func(line string, args []string) ([]byte, int, bool)
	created  []string // new 建出的 block
}

func appClient(id, platform, transport string) map[string]any {
	principal := map[string]any{"transport": transport}
	if transport == "unix" {
		principal["uid"], principal["pid"] = os.Getuid(), 4321
	}
	return map[string]any{"client_id": id, "connection_state": "connected",
		"info": map[string]any{"kind": "app", "platform": platform, "label": id}, "principal": principal}
}

func (f *panelFake) exec(stdin []byte, args ...string) ([]byte, int) {
	line := strings.Join(args[1:], " ")
	f.mu.Lock()
	hook := f.hook
	f.mu.Unlock()
	if hook != nil {
		if out, code, handled := hook(line, args); handled {
			return out, code
		}
	}
	// 假 rex 在锁外调用：它可能走子进程并挂住。
	if out, code, handled := f.answer(line, args); handled {
		return out, code
	}
	out, code := f.e.rex.call(stdin, args...)
	// 列得出 S9 时，面板自己新建的 block 在那个 session；假 rex 只认识默认 session。
	if code == 0 && strings.HasPrefix(line, "api call target.resolve ") {
		f.set(func() {
			if f.sessions == nil {
				return
			}
			for _, id := range f.created {
				out = bytes.ReplaceAll(out,
					[]byte(`"block_id":"`+id+`","kind":"block","label":"","session_id":"`+fakeRexSession+`"`),
					[]byte(`"block_id":"`+id+`","kind":"block","label":"","session_id":"S9"`))
			}
		})
	}
	return out, code
}

// answer 应答假 rex 脚本没有的调用。
func (f *panelFake) answer(line string, args []string) ([]byte, int, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(v any) ([]byte, int, bool) { b, _ := json.Marshal(v); return b, 0, true }
	switch {
	case f.failList && (line == "api call session.list" || os.Getenv("NAKAMA_FAKE_REX_NO_RESOLVE") == "" && strings.HasPrefix(line, "api call target.resolve ")):
		return nil, 1, true
	case line == "api call session.list" && f.sessions != nil:
		rows := []map[string]string{{"session_id": fakeRexSession}}
		for _, label := range f.sessions {
			rows = append(rows, map[string]string{"session_id": "S9", "label": label})
		}
		return reply(map[string]any{"sessions": rows})
	case line == "api call client.list":
		return reply(map[string]any{"clients": f.clients})
	case strings.HasPrefix(line, "api call client.perform "):
		f.calls = append(f.calls, "perform "+args[len(args)-1])
		if f.refuse != "" {
			return []byte(f.refuse), 1, true
		}
		return reply(map[string]any{"performed_by": "x"})
	case strings.Contains(line, "session.focus_block"):
		f.calls = append(f.calls, "focus "+args[len(args)-1])
		if f.noFocus {
			return nil, 1, true
		}
		return reply(map[string]any{"revision": 1})
	case strings.HasPrefix(line, "new "):
		f.calls = append(f.calls, line)
		id := fmt.Sprintf("B%d", 90+len(f.created))
		f.created = append(f.created, id)
		f.blocks(func(st *fakeRexState) {
			st.Blocks = append(st.Blocks, &fakeRexBlock{ID: id, CWD: f.e.proj, Pid: 9000, Fg: "-zsh"})
		})
		return reply(map[string]any{"session_id": "S9"})
	case strings.Contains(line, "-s S9 session.list_blocks") && len(f.created) > 0:
		return reply(map[string]any{"blocks": []map[string]string{{"block_id": f.created[len(f.created)-1]}}})
	case strings.HasPrefix(line, "kill "):
		f.calls = append(f.calls, line)
		return nil, 0, true
	}
	return nil, 0, false
}

func (f *panelFake) blocks(edit func(*fakeRexState)) {
	defer lockFakeRex(f.e.root)()
	path := filepath.Join(f.e.root, "rex.json")
	var st fakeRexState
	b, _ := os.ReadFile(path)
	json.Unmarshal(b, &st)
	edit(&st)
	b, _ = json.Marshal(st)
	os.WriteFile(path, b, 0o644)
}

func (f *panelFake) close(ids ...string) {
	f.blocks(func(st *fakeRexState) {
		st.Blocks = slices.DeleteFunc(st.Blocks, func(b *fakeRexBlock) bool { return slices.Contains(ids, b.ID) })
	})
}

// panelRexEnv 建一个已初始化的 Rex 编组，返回停在它上面的面板。
func panelRexEnv(t *testing.T) (*tenv, *panelFake, *panel, *syncBuf) {
	t.Helper()
	e := newEnv(t)
	e.fakeRexFixture()
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc", "advisor": "none" }, "projects": {} }`)
	e.mustRun("up")
	id, _ := e.rexTeam(t)
	e.mustRun("init", "--team", id)
	t.Setenv("NAKAMA_RUNTIME", "")
	t.Setenv("NAKAMA_CLIENT", "")
	t.Setenv("NAKAMA_ANCHOR_PANE", "")
	f := &panelFake{e: e, clients: []map[string]any{appClient("client:local", "macos", "unix")}}
	swapPanelHost(t, func(name string, _ io.Writer) runtime.Host {
		if name == "rex" {
			return rex.Runtime{Exec: f.exec, PasteDelay: time.Nanosecond}
		}
		return herdr.Runtime{Stdout: io.Discard, Stderr: io.Discard}
	})
	swap(t, &panelActivate, func(pid int) error {
		f.set(func() { f.calls = append(f.calls, "activate "+strconv.Itoa(pid)) })
		return nil
	})
	var out syncBuf
	p := newPanel(&app{stdout: &out, stderr: &out, root: e.repoRoot, st: newStore()})
	p.reload()
	p.sel = panelSel{key: panelKey{"rex", id}}
	p.load()
	// 先于各项替换复原执行：等后台协程收尾。
	p.drainOnCleanup(t)
	return e, f, p, &out
}

// 面板的用量、宿主协程可能活过用例，所以 panelHost 只在 TestMain 装一次分发函数，用例切换原子指针。
var curPanelHost atomic.Pointer[func(string, io.Writer) runtime.Host]

func installPanelHost() {
	base := panelHost
	panelHost = func(name string, out io.Writer) runtime.Host {
		if h := curPanelHost.Load(); h != nil {
			return (*h)(name, out)
		}
		return base(name, out)
	}
}

func swapPanelHost(t *testing.T, host func(string, io.Writer) runtime.Host) {
	old := curPanelHost.Swap(&host)
	t.Cleanup(func() { curPanelHost.Store(old) })
}

func swap[T any](t *testing.T, v *T, with T) {
	t.Helper()
	old := *v
	*v = with
	// 清理按登记的反序执行：复原之前先收掉这条用例里面板的后台任务。
	t.Cleanup(func() {
		if drains, ok := panelDrains.Load(t); ok {
			for _, p := range *drains.(*[]*panel) {
				p.drainBackground()
			}
		}
		*v = old
	})
}

// panelDrains：*testing.T → 它建的面板。
var panelDrains sync.Map

// load 同步补齐全部实时状态。
func (p *panel) load() {
	for k, r := range p.rows {
		r.live = p.collect(k, nil)
	}
}

// drainBackground 在用例结束时收掉还在跑的后台任务，免得它们读到复原中的替换项。
func (p *panel) drainBackground() {
	for deadline := time.After(10 * time.Second); ; {
		busy := p.usageBusy || p.hostBusy || p.reconciling || p.lockBusy || p.numbers.busy || p.viewed.pending > 0
		inflight := -len(p.jobs) // 还排在队里的没有协程在跑
		for _, r := range p.rows {
			busy = busy || r.lightBusy || len(r.checking) > 0 || r.localBusy
			if r.inflight {
				inflight++
			}
		}
		busy = busy || inflight > 0
		if !busy {
			return
		}
		select {
		case msg := <-p.results:
			msg(p)
		case <-deadline:
			return
		}
	}
}

// settle 执行后台结果直到没有进行中的动作。
func (p *panel) settle(t *testing.T) {
	t.Helper()
	for p.busy {
		select {
		case msg := <-p.results:
			p.apply(msg)
		case <-time.After(30 * time.Second):
			t.Fatal("后台动作没有结束")
		}
	}
}

func (p *panel) press(t *testing.T, keys ...string) {
	t.Helper()
	for _, k := range keys {
		p.confirmAt = time.Time{} // 用例里的 y 是看到确认框之后按的
		p.key(k)
		p.settle(t)
	}
}

func (p *panel) noticeText() string { return strings.Join(p.notice, "\n") }

func (p *panel) screen(cols int) string {
	p.noColor = true
	return strings.Join(p.render(cols, 30), "\n")
}

func memberPane(t *testing.T, p *panel, key string) string {
	t.Helper()
	return string(p.rows[p.sel.key].disk.team.role(key).Pane)
}

func (f *panelFake) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *panelFake) setHook(hook func(string, []string) ([]byte, int, bool)) {
	f.set(func() { f.hook = hook })
}

func (f *panelFake) logged() (calls []string) {
	f.set(func() { calls = slices.Clone(f.calls) })
	return calls
}

func (f *panelFake) reset() { f.set(func() { f.calls = nil }) }

func (f *panelFake) log() (all string) {
	f.set(func() { all = strings.Join(f.calls, "\n") })
	return all
}

func TestPanelJump(t *testing.T) {
	_, f, p, _ := panelRexEnv(t)
	pane := memberPane(t, p, "O1")
	p.press(t, "enter")
	if p.jumps == 0 {
		t.Fatalf("跳转成功应退出面板：%s", p.noticeText())
	}
	if calls := f.logged(); len(calls) != 3 || !strings.Contains(calls[0], `"client_id":"client:local"`) || !strings.Contains(calls[0], `"window_id":"W1"`) ||
		!strings.Contains(calls[1], `"block_id":"`+pane+`"`) || calls[2] != "activate 4321" {
		t.Fatalf("顺序应为切会话、移焦点、激活：\n%s", f.log())
	}
}

func TestPanelClientChoice(t *testing.T) {
	local, remote := appClient("client:local", "macos", "unix"), appClient("client:remote", "macos", "tailscale")
	phone := appClient("client:phone", "ios", "tailscale")
	cli := map[string]any{"client_id": "client:cli", "connection_state": "connected", "principal": map[string]any{"transport": "unix"}}
	lost := appClient("client:lost", "macos", "unix")
	lost["connection_state"] = "lost"
	for _, c := range []struct {
		name, owner string
		clients     []map[string]any
		keys        []string
		target      string // 期望被请求切换的客户端；空为一个请求也不发
		activate    bool
		notice      string
	}{
		{"操作的那台", "client:remote", []map[string]any{local, remote}, nil, "client:remote", false, ""},
		{"owner 已断开，只剩一台", "client:lost", []map[string]any{local, lost}, nil, "client:local", true, ""},
		{"owner 不是应用，多台时选", "client:cli", []map[string]any{local, remote, cli}, []string{"2"}, "client:remote", false, ""},
		{"多个应用先选", "", []map[string]any{local, remote, cli}, []string{"2"}, "client:remote", false, ""},
		{"多个应用取消", "", []map[string]any{local, remote}, []string{"esc"}, "", false, "已取消"},
		{"只有一个远端直接用", "", []map[string]any{remote}, nil, "client:remote", false, ""},
		{"只有一个本机直接用", "", []map[string]any{local, cli}, nil, "client:local", true, ""},
		{"iOS 不激活", "client:phone", []map[string]any{local, phone}, nil, "client:phone", false, ""},
		{"没有应用", "", []map[string]any{cli}, nil, "", false, "没有已连接"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, f, p, _ := panelRexEnv(t)
			ownPanel(f, p, c.owner)
			f.set(func() { f.clients = c.clients })
			p.press(t, append([]string{"enter"}, c.keys...)...)
			for _, call := range f.logged() {
				if strings.HasPrefix(call, "perform ") && !strings.Contains(call, `"client_id":"`+c.target+`"`) {
					t.Fatalf("向别的客户端发了请求：%s", call)
				}
			}
			eq(t, strings.Contains(f.log(), "perform "), c.target != "", "是否请求切换："+f.log())
			eq(t, strings.Contains(f.log(), "focus "), c.target != "", "是否移焦点："+f.log())
			eq(t, strings.Contains(f.log(), "activate "), c.activate, "是否激活："+f.log())
			if c.notice != "" {
				has(t, p.noticeText(), c.notice, "提示")
			}
		})
	}
}

func TestPanelRemoteControlOff(t *testing.T) {
	_, f, p, _ := panelRexEnv(t)
	f.refuse = "Rex.app is not accepting actions. Turn on Remote Control in its Settings under General. (status=403 code=refused)"
	p.press(t, "enter")
	has(t, p.noticeText(), "打开 Remote Control，然后再按一次回车", "给出能照做的提示")
	hasNot(t, p.noticeText(), "status=403", "不显示原始报错")
	eq(t, len(f.calls), 1, "焦点未动、只调用一次："+f.log())
}

func TestPanelSelectRefused(t *testing.T) {
	for _, reason := range []string{"remote control is off", "context deadline exceeded"} {
		_, f, p, _ := panelRexEnv(t)
		f.set(func() { f.refuse = reason })
		p.press(t, "enter")
		has(t, p.noticeText(), reason, "给出 rex 的原因")
		eq(t, p.quit, false, "留在面板")
		eq(t, len(f.logged()), 1, "不移焦点、不激活、不重试："+f.log())
	}
}

func TestPanelJumpTargetStates(t *testing.T) {
	t.Run("部分成员关闭而目标在线", func(t *testing.T) {
		_, f, p, _ := panelRexEnv(t)
		f.close(memberPane(t, p, "W1"))
		p.load()
		p.press(t, "enter")
		eq(t, p.jumps > 0, true, "只跳转："+p.noticeText())
	})
	t.Run("目标已关闭", func(t *testing.T) {
		_, f, p, _ := panelRexEnv(t)
		f.close(memberPane(t, p, "W1"))
		p.load()
		p.press(t, "right", "down", "down")
		eq(t, p.sel.member, "W1", "选中成员")
		p.press(t, "enter")
		has(t, p.noticeText(), "reopen", "给出命令")
		eq(t, len(f.logged()), 0, "不跳转也不建会话："+f.log())
	})
	t.Run("身份不符", func(t *testing.T) {
		_, f, p, _ := panelRexEnv(t)
		pane := memberPane(t, p, "O1")
		f.blocks(func(st *fakeRexState) {
			for _, b := range st.Blocks {
				if b.ID == pane {
					b.Prog, b.Fg = nil, "vim"
				}
			}
		})
		p.load()
		p.press(t, "enter")
		has(t, p.noticeText(), "rebind", "给出命令")
		eq(t, len(f.logged()), 0, "不跳转："+f.log())
	})
	t.Run("有未确认操作", func(t *testing.T) {
		e, f, p, _ := panelRexEnv(t)
		setTeam(t, e, p.sel.key, func(m map[string]any) {
			m["pending"] = map[string]any{"op_id": "1", "step": "handoff", "role": "O1", "delivery": "UNKNOWN"}
		})
		p.reload()
		p.load()
		p.press(t, "enter")
		has(t, p.noticeText(), "未确认", "说明原因")
		eq(t, len(f.logged()), 0, "不跳转："+f.log())
	})
}

func setTeam(t *testing.T, e *tenv, k panelKey, edit func(map[string]any)) {
	t.Helper()
	path := newStore().sub(k.runtime).file(k.id)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	json.Unmarshal(b, &m)
	edit(m)
	b, _ = json.Marshal(m)
	os.WriteFile(path, b, 0o600)
}

func setRest(t *testing.T, e *tenv, k panelKey, phase string, members ...string) {
	setTeam(t, e, k, func(m map[string]any) {
		defer func() {
			m["schema_version"] = schemaVersionV7
			for _, r := range m["roles"].(map[string]any) {
				if r.(map[string]any)["rest"] != nil {
					m["schema_version"] = schemaVersionV8
				}
			}
		}()
		for _, key := range members {
			role := rexRole(m, key)
			if phase == "" {
				delete(role, "rest")
			} else {
				role["rest"] = map[string]string{"at": "2026-01-01T00:00:00Z", "phase": phase, "op_id": "1"}
			}
		}
	})
}

func TestPanelEnterWakes(t *testing.T) {
	for _, fail := range []bool{false, true} {
		e, f, p, _ := panelRexEnv(t)
		setRest(t, e, p.sel.key, "rested", "O1", "W1")
		p.reload()
		p.load()
		has(t, p.screen(100), "已收起 1", "分组")
		var got []string
		swap(t, &panelWake, func(a *app, args []string) error {
			got = args
			if fail {
				return a.fail("boom")
			}
			setRest(t, e, p.sel.key, "", "O1", "W1")
			return nil
		})
		p.press(t, "enter")
		eq(t, strings.Join(got, " "), "--team "+p.sel.key.id+" --member O1", "只恢复 Owner")
		eq(t, p.jumps > 0, !fail, "成功后跳转："+p.noticeText())
		eq(t, strings.Contains(f.log(), "focus "), !fail, "失败不跳转")
	}
}

func TestPanelEnterReopensClosedTeam(t *testing.T) {
	for _, c := range []struct {
		name          string
		adopted, fail bool
		busy, killed  bool
		unreadable    bool // 接回后状态文件读不回
	}{
		{"成功", true, false, false, false, false},
		{"失败且未接管", false, true, false, true, false},
		{"失败但已接管", true, true, false, false, false},
		{"失败且会话已被占用", false, true, true, false, false},
		{"失败且读不回", false, true, false, false, true},
		{"成功但读不回", false, false, false, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, f, p, _ := panelRexEnv(t)
			f.close("B0", memberPane(t, p, "O1"), memberPane(t, p, "W1"))
			p.load()
			has(t, p.screen(100), "已关闭 1", "分组")
			var anchor string
			swap(t, &panelReopenAll, func(a *app, id, pane string) (bool, error) {
				anchor = pane
				if c.busy {
					f.blocks(func(st *fakeRexState) { st.Blocks[len(st.Blocks)-1].Fg = "vim" })
				}
				if c.adopted {
					setTeam(t, e, p.sel.key, func(m map[string]any) { m["anchor"].(map[string]any)["pane_id"] = pane })
				}
				if c.unreadable {
					writeFile(t, a.st.file(id), []byte("{"))
				}
				if c.fail {
					return c.adopted, a.fail("boom")
				}
				return true, nil
			})
			p.press(t, "enter", "y")
			eq(t, anchor, "B90", "新建会话的 block 作锚点："+f.log()+p.noticeText())
			has(t, f.log(), "new proj -c ", "会话名用项目名")
			eq(t, strings.Contains(f.log(), "kill S9"), c.killed, "只关本次建出且仍空闲的会话："+f.log())
			eq(t, strings.Contains(f.log(), "perform "), false, "恢复后成员未绑定不跳转")
			mark, err := newPanelReopenIntent(p.a.st.sub("rex").dir, p.sel.key.id).pending()
			if err != nil {
				t.Fatal(err)
			}
			// 只有读到锚点已落盘或本次建的会话已关掉才清记录；被占用的保留会话也保留记录。
			eq(t, mark.label != "", !c.adopted && !c.killed, "接回记录")
		})
	}
}

// 排序变化期间按键，动作仍作用在选中的编组；状态变了不执行。
func TestPanelSelectionFollowsTeam(t *testing.T) {
	e, _, p, _ := panelRexEnv(t)
	first := p.sel.key
	other := panelKey{"rex", "zz_other"}
	copyTeam(t, first, other.id)
	p.reload()
	p.load()
	p.sel, p.moved = panelSel{key: other}, true
	p.load()
	var calls []string
	record := func(name string) func(*app, []string) error {
		return func(_ *app, args []string) error { calls = append(calls, name+" "+strings.Join(args, " ")); return nil }
	}
	swap(t, &panelRest, record("rest"))
	swap(t, &panelWake, record("wake"))
	swap(t, &panelDown, record("down"))
	before := p.selectable()
	// 另一组进入“已收起”，排到后面。
	setRest(t, e, first, "rested", "O1", "W1")
	p.reload()
	p.load()
	if slices.Equal(before, p.selectable()) {
		p.rows[first].disk.mod = time.Now().Add(time.Hour)
	}
	eq(t, p.sel.key, other, "光标跟着编组")
	p.press(t, "s")
	p.press(t, "r")
	p.press(t, "a", "y")
	eq(t, strings.Join(calls, ";"), "rest --team zz_other;wake --team zz_other;down --team zz_other --yes", "作用在选中的组："+p.noticeText())

	calls = nil
	setRest(t, e, other, "rested", "O1", "W1")
	p.reload()
	p.load()
	setRest(t, e, first, "", "O1", "W1") // 回车前另一组又变了顺序
	p.reload()
	p.press(t, "enter")
	eq(t, strings.Join(calls, ";"), "wake --team zz_other --member O1", "回车作用在选中的组："+p.noticeText())

	calls = nil
	setRest(t, e, other, "stopping", "W1") // 画面之后状态文件变了
	p.press(t, "s")
	eq(t, len(calls), 0, "状态变了不执行")
	has(t, p.noticeText(), "状态已变化", "提示")
}

// 一个编组的查询卡住只影响它自己。
func TestPanelStuckTeamTimesOut(t *testing.T) {
	panelTeams(t, 6)
	swap(t, &panelDeadline, 50*time.Millisecond)
	release := make(chan struct{})
	swapPanelHost(t, func(string, io.Writer) runtime.Host { return stuckHost{release: release} })
	var out syncBuf
	p := newPanel(&app{stdout: &out, stderr: &out, st: newStore()})
	releaseOnCleanup(t, p, release)
	p.reload()
	p.startLoaders()
	p.queue(p.sortedKeys()...)
	for range 6 {
		select {
		case msg := <-p.results:
			msg(p)
		case <-time.After(10 * time.Second):
			t.Fatal("卡住的编组拖住了其余编组")
		}
	}
	has(t, p.screen(80), "未知 6", "超时归未知，不归已关闭")
}

// 归档要先确认。
func TestPanelArchiveNeedsConfirm(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	called := false
	swap(t, &panelDown, func(*app, []string) error { called = true; return nil })
	p.press(t, "a", "n")
	eq(t, called, false, "非 y 不归档")
}

// 归档走现有的 down。
func TestPanelArchiveRunsDown(t *testing.T) {
	_, _, p, out := panelRexEnv(t)
	id := p.sel.key.id
	p.press(t, "a", "y")
	eq(t, newStore().sub("rex").exists(id), false, "状态已归档："+out.String())
	eq(t, len(p.rows), 0, "列表刷新")
	eq(t, os.Getenv("NAKAMA_RUNTIME"), "", "运行时限定已还原")
}

// panelTeams 直接写 n 个 Herdr 编组状态。
func panelTeams(t *testing.T, n int) {
	t.Helper()
	s := newStore()
	if err := os.MkdirAll(s.teamsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up")
	id := e.teamID()
	for i := 1; i < n; i++ {
		copyTeam(t, panelKey{"herdr", id}, fmt.Sprintf("%s%02d", id, i))
	}
}

// copyTeam 以另一个 id 复制一份编组状态；成员名等处都带编组 id，整体替换。
func copyTeam(t *testing.T, from panelKey, id string) {
	t.Helper()
	s := newStore().sub(from.runtime)
	b, err := os.ReadFile(s.file(from.id))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.file(id), bytes.ReplaceAll(b, []byte(from.id), []byte(id)), 0o600); err != nil {
		t.Fatal(err)
	}
}

// stuckHost 的查询在 release 关闭前不返回；release 为 nil 时永远不返回。
type stuckHost struct {
	runtime.Host
	release <-chan struct{}
}

func (h stuckHost) Pane(string) (runtime.Pane, bool)   { <-h.release; return runtime.Pane{}, false }
func (h stuckHost) Agent(string) (runtime.Agent, bool) { <-h.release; return runtime.Agent{}, false }
func (h stuckHost) PaneGone(string) bool               { <-h.release; return false }

// releaseOnCleanup 在用例结束时先放行卡住的查询，再收掉 p 的后台任务，之后替换项才还原。
func releaseOnCleanup(t *testing.T, p *panel, release chan struct{}) {
	p.drainOnCleanup(t)
	t.Cleanup(func() { close(release) })
}

func (p *panel) drainOnCleanup(t *testing.T) {
	drains, _ := panelDrains.LoadOrStore(t, new([]*panel))
	*drains.(*[]*panel) = append(*drains.(*[]*panel), p)
	t.Cleanup(p.drainBackground)
}

func TestPanelFirstPaintNeedsNoHost(t *testing.T) {
	panelTeams(t, 42)
	swapPanelHost(t, func(string, io.Writer) runtime.Host { t.Error("首屏发起了宿主查询"); return stuckHost{} })
	var out syncBuf
	p := newPanel(&app{stdout: &out, stderr: &out, st: newStore()})
	start := time.Now()
	p.reload()
	screen := p.screen(120)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("首屏 %v", d)
	}
	has(t, screen, "42 个编组", "列出全部")
	for _, r := range p.rows {
		if r.disk.err != "" {
			t.Fatal(r.disk.err)
		}
	}
	has(t, screen, "读取中 42", "实时状态未到")
}

func TestPanelRenderWidthAndControls(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	r := p.rows[p.sel.key]
	r.disk.project, r.disk.title = "很长的中文项目名称很长的中文项目名称", "标题\x1b[31m红\x1b]0;x\x07\u202e尾\nX"
	p.press(t, "right")
	for _, cols := range []int{60, 80, 120} {
		for _, line := range strings.Split(p.screen(cols), "\n") {
			if textWidth(line) > cols-1 {
				t.Fatalf("%d 列超宽（%d）：%q", cols, textWidth(line), line)
			}
			if strings.ContainsAny(line, "\x1b\x07\n\u202e") {
				t.Fatalf("控制字符未去掉：%q", line)
			}
		}
	}
	has(t, p.screen(120), "标题红尾 X", "正文保留")
	has(t, p.screen(60), "› ", "无颜色时仍能认出选中行")
}

func TestPanelKeys(t *testing.T) {
	keys, rest := splitKeys([]byte("\x1b[A\x1b[Bq中\r\x03\x1a\x7f\x1b["), false)
	eq(t, strings.Join(keys, " "), "up down q 中 enter ctrl-c ctrl-z backspace", "按键")
	eq(t, string(rest), "\x1b[", "半截序列留到下次")
	keys, rest = splitKeys([]byte("中")[:2], false)
	eq(t, len(keys)+len(rest), 2, "半个汉字留到下次")
	keys, _ = splitKeys([]byte{0x1b}, true)
	eq(t, strings.Join(keys, " "), "esc", "超时后单独的 Esc")
}

// 非 TTY 下无参数调用仍打印用法并返回 0。
func TestPanelNoArgsWithoutTTY(t *testing.T) {
	newEnv(t)
	for _, tty := range [][2]bool{{false, false}, {true, false}, {false, true}} {
		swap(t, &stdinIsTTY, func() bool { return tty[0] })
		swap(t, &stdoutIsTTY, func() bool { return tty[1] })
		r, w, _ := os.Pipe()
		swap(t, &os.Stdout, w)
		code := run(nil)
		w.Close()
		out, _ := io.ReadAll(r)
		eq(t, code, 0, "退出码")
		eq(t, string(out), usageText, "用法原样")
	}
}

// 面板接真实实现：s 收起、r 恢复、回车只恢复目标成员并跳转。
func TestPanelRestWakeReal(t *testing.T) {
	e, f, p, out := panelRexEnv(t)
	id := p.sel.key.id
	restReady(e, id, "O1", "W1")
	reload := func() { p.jumps = 0; p.reload(); p.load() }

	p.press(t, "s")
	eq(t, restPhase(e, id, "O1")+","+restPhase(e, id, "W1"), "rested,rested", "s 整组收起："+out.String())
	reload()
	has(t, p.screen(100), "已收起 1", "分组")
	p.press(t, "r")
	eq(t, restPhase(e, id, "O1")+restPhase(e, id, "W1"), "", "r 整组恢复："+out.String())

	reload()
	p.press(t, "s")
	reload()
	f.reset()
	pane := memberPane(t, p, "O1")
	p.press(t, "enter")
	eq(t, restPhase(e, id, "O1"), "", "回车恢复 Owner："+out.String())
	eq(t, restPhase(e, id, "W1"), "rested", "其他成员仍收起")
	eq(t, p.jumps > 0, true, "恢复后跳转："+p.noticeText())
	has(t, f.log(), `"block_id":"`+pane+`"`, "焦点给 Owner")
	eq(t, restResumes(e, rexPane(e, id, "W1")), 1, "W1 只有前一次 r 的恢复")
}

// 整组收起后 pane 全部关闭：回车经 reopenAllAt 接回并清除收起状态。
func TestPanelReopensRestedClosedTeamReal(t *testing.T) {
	e, f, p, out := panelRexEnv(t)
	id := p.sel.key.id
	restReady(e, id, "O1", "W1")
	p.press(t, "s")
	eq(t, restPhase(e, id, "O1")+","+restPhase(e, id, "W1"), "rested,rested", "收起："+out.String())
	o1, w1 := rexPane(e, id, "O1"), rexPane(e, id, "W1")
	f.close("B0", o1, w1)
	p.jumps = 0
	p.reload()
	p.load()
	has(t, p.screen(100), "已关闭 1", "分组")
	f.reset()
	p.press(t, "enter", "y")
	eq(t, restPhase(e, id, "O1")+restPhase(e, id, "W1"), "", "接回后清除："+out.String()+p.noticeText())
	eq(t, schemaOf(e, id), 7.0, "写回 7")
	for _, key := range []string{"O1", "W1"} {
		if pane := rexPane(e, id, key); pane == o1 || pane == w1 {
			t.Fatalf("%s 应在新 pane：%s", key, pane)
		}
	}
}

// 动作结束后、实时状态还没采回来就按回车：按新状态执行；动作前排队的旧观测不再写回；别处改了状态文件仍拒绝。
func TestPanelActsRightAfterRest(t *testing.T) {
	e, _, p, out := panelRexEnv(t)
	id := p.sel.key.id
	restReady(e, id, "O1", "W1")
	p.queue(p.sel.key)
	old := p.runJob(<-p.jobs)

	p.press(t, "s")
	eq(t, restPhase(e, id, "O1"), "rested", "收起："+out.String())
	seen := p.rows[p.sel.key].live
	old(p)
	eq(t, p.rows[p.sel.key].live == seen, true, "旧观测丢弃")
	p.press(t, "enter")
	eq(t, restPhase(e, id, "O1"), "", "回车恢复目标："+p.noticeText()+out.String())
	eq(t, p.jumps > 0, true, "恢复后跳转："+p.noticeText())

	p.jumps = 0
	p.reload()
	p.load()
	p.press(t, "s")
	setRest(t, e, p.sel.key, "waking", "W1")
	p.press(t, "enter")
	has(t, p.noticeText(), "状态已变化", "外部改动仍拒绝")
}

// 多个客户端时的选择框也不抢画面。
func TestPanelClientChoiceDoesNotPreemptMode(t *testing.T) {
	_, f, p, _ := panelRexEnv(t)
	f.set(func() {
		f.clients = []map[string]any{appClient("client:local", "macos", "unix"), appClient("client:remote", "macos", "tailscale")}
	})
	// 停在查客户端列表这一步时切走。
	p.key("enter")
	eq(t, p.busy, true, "前置：客户端列表还没回来")
	p.key("?")
	p.settle(t)
	eq(t, p.mode, modeHelp, "模式保持")
	has(t, p.noticeText(), "未跳转", "说明")
	eq(t, strings.Contains(f.log(), "perform "), false, "没有切换："+f.log())
}

func (f *panelFake) setSessions(labels ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions = append([]string{}, labels...)
}
