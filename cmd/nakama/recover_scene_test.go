package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

// 接回过程（#302）：被打断的请求、锚点换过目录、确认清单过时。

func (e *tenv) rexSend(t *testing.T, id, from, to, title string) {
	t.Helper()
	body := filepath.Join(e.root, "draft.md")
	os.WriteFile(body, []byte("正文\n"), 0o644)
	var spawns [][]string
	ok, out := e.runWith(&spawns, "send", "--team", id, "--from", from, "--task", "op_x", "--to", to, "--title", title, "--file", body, "--reply", "async")
	if !ok {
		t.Fatalf("send %s→%s：\n%s", from, to, out)
	}
}

func TestRecoverListsInterruptedRequests(t *testing.T) {
	e, id := rexUpInit(t)
	t.Setenv("REX_BLOCK", "")
	e.rexSend(t, id, "O1", "W1", "派单：甲")
	e.rexSend(t, id, "O1", "W1", "派单：乙")
	e.rexSend(t, id, "W1", "O1", "请求：丙")
	e.rexRestart()
	e.rexRestartPids()
	var spawns [][]string
	ok, out := e.runWith(&spawns, "rebind", "--team", id, "--confirm-anchor", "pid:5001100")
	eq(t, ok, true, out)
	has(t, out, "还没回报的请求", "列出")
	for _, want := range []string{"W1  op_x/O1-000  甲", "W1  op_x/O1-001  乙", "O1  op_x/W1-000  丙"} {
		has(t, out, want, "全部列出，Owner 也列")
	}
	hasNot(t, out, "台账没有读全", "读全时不提示")

	// 什么都没接回的再次运行不列。
	ok, out = e.runWith(&spawns, "rebind", "--team", id)
	eq(t, ok, true, out)
	hasNot(t, out, "还没回报的请求", "没有本次接回的成员")

	team, err := queuedState(t).st.load(id)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(team.TaskDir, "op_x", ledgerName), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("{坏行\n")
	f.Close()
	e.rexRestart()
	e.rexRestartPids()
	_, out = e.runWith(&spawns, "rebind", "--team", id, "--confirm-anchor", "pid:5002100")
	has(t, out, "台账没有读全", "读不全时写明："+out)
}

// rexBlock 改一个 block。
func (e *tenv) rexBlock(id string, f func(b *fakeRexBlock)) {
	e.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == id {
				f(b)
			}
		}
	})
}

func TestRecoverShellAnchorMovedDir(t *testing.T) {
	e, id := rexUpInit(t)
	t.Setenv("REX_BLOCK", "")
	e.rexRestart()
	e.rexRestartPids()
	elsewhere := t.TempDir()
	e.rexBlock("B0", func(b *fakeRexBlock) { b.CWD = elsewhere })
	preflight := []string{"rebind", "--team", id, "--preflight", "--confirm-anchor", "pid:5001100"}
	recorded := func() string {
		team, err := queuedState(t).st.load(id)
		if err != nil {
			t.Fatal(err)
		}
		return team.Anchor.CWD
	}
	cwd := recorded()

	// 别的程序占着：照旧拒绝并提示 cd。
	e.rexBlock("B0", func(b *fakeRexBlock) { b.Fg = "vim" })
	out := e.mustFail(preflight...)
	has(t, out, "的当前目录是", out)
	has(t, out, "cd ", "提示 cd")

	// 前台是本次调用自己：按进程号认，名字像不算。
	e.rexBlock("B0", func(b *fakeRexBlock) { b.Fg = "nakama" })
	e.mustFail(preflight...)
	var pid int
	e.rexBlock("B0", func(b *fakeRexBlock) { pid, b.Pid = b.Pid, os.Getpid()-1 })
	out = e.mustFail("rebind", "--team", id, "--preflight")
	hasNot(t, out, "的当前目录是", "自己占着时放行目录")
	has(t, out, "--confirm-anchor", "terminal 变化仍要确认")
	e.rexBlock("B0", func(b *fakeRexBlock) { b.Pid, b.Fg = pid, "-zsh" })

	_, out = e.run("status", "--team", id)
	has(t, out, "binding=resumable", out)
	hasNot(t, out, "的当前目录是", "status 同一判断")
	var spawns [][]string
	ok, out := e.runWith(&spawns, "rebind", "--team", id, "--confirm-anchor", "pid:5001100")
	eq(t, ok, true, "空闲 shell 放行："+out)
	eq(t, recorded(), cwd, "记录里的目录不改")
}

// 锚点放宽只看锚点：有 agent 身份、或锚点就是成员 pane 时不放宽。
func TestAnchorRelaxationScope(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	e.rexBlock("B0", func(b *fakeRexBlock) { b.CWD = t.TempDir() })
	var spawns [][]string
	a := e.spawnApp(&spawns)
	a.useRuntime("rex")
	team, err := a.st.load(id)
	if err != nil {
		t.Fatal(err)
	}
	_, msg := a.anchorPaneCtx(team)
	eq(t, msg, "", "单独的空闲 shell 锚点放行")
	identified := *team
	identified.Anchor.Identity = &Ident{PaneID: "B0"}
	_, msg = a.anchorPaneCtx(&identified)
	eq(t, msg != "", true, "有 agent 身份的锚点不放行")
	for name, change := range map[string]func(*Anchor){
		"换了窗口":  func(an *Anchor) { an.TabID = "other" },
		"换了会话":  func(an *Anchor) { an.WorkspaceID = "other" },
		"没记录目录": func(an *Anchor) { an.CWD = "" },
	} {
		moved := *team
		change(&moved.Anchor)
		_, msg = a.anchorPaneCtx(&moved)
		eq(t, msg != "", true, name)
	}
	member := *team
	member.Roles = map[string]*Role{"W1": {Pane: NullStr("B0")}}
	_, msg = a.anchorPaneCtx(&member)
	eq(t, msg != "", true, "成员 pane 不放行")

	// 锚点同时是别组成员，或别的记录读不出查不清：维持拒绝。
	dir := filepath.Join(a.st.dir, "teams")
	src, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other.json")
	copied := strings.ReplaceAll(string(src), id, "other")
	os.WriteFile(other, []byte(copied), 0o600)
	_, msg = a.anchorPaneCtx(team)
	eq(t, msg, "", "别组不占这个 pane")
	pane := string(team.role("W1").Pane)
	os.WriteFile(other, []byte(strings.ReplaceAll(copied, `"`+pane+`"`, `"B0"`)), 0o600)
	_, msg = a.anchorPaneCtx(team)
	eq(t, msg != "", true, "别组成员占着")
	os.WriteFile(other, []byte("{坏"), 0o600)
	_, msg = a.anchorPaneCtx(team)
	eq(t, msg != "", true, "查不清不放行")
}

// 等确认时别处接回了：提前结束，之后敲的键一个不吞。
func TestRecoverConfirmEndsWhenSettledElsewhere(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	e.rexRestartPids()
	withTTY(t, true)
	swap(t, &rebindPoll, 10*time.Millisecond)
	calls := 0
	swap(t, &inputReady, func(time.Duration) bool {
		if calls++; calls > 500 {
			return true // 没提前结束时让用例失败而不是一直等
		}
		if calls == 1 {
			var spawns [][]string
			t.Setenv("REX_BLOCK", "")
			if ok, out := e.runWith(&spawns, "rebind", "--team", id, "--confirm-anchor", "pid:5001100"); !ok {
				t.Error(out)
			}
		}
		time.Sleep(time.Millisecond)
		return false
	})
	var spawns [][]string
	a := e.spawnApp(&spawns)
	var buf syncBuf
	a.stdout, a.stderr = &buf, &buf
	a.in = bufio.NewReader(strings.NewReader("z\nq\n"))
	result, note := a.panelRebind(id, func() {})
	eq(t, result+" "+note, "skipped "+settledText(), buf.String())
	has(t, buf.String(), settledText(), "写明")
	rest, _ := io.ReadAll(a.in)
	eq(t, string(rest), "q\n", "只收走一行，当作返回")
}

func TestWatchRebind(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	e.rexRestartPids()
	var spawns [][]string
	a := e.spawnApp(&spawns)
	var buf syncBuf
	a.stdout = &buf
	a.useRuntime("rex")
	listed, err := a.st.load(id)
	if err != nil {
		t.Fatal(err)
	}
	role := listed.role("W1")
	note := func(key string) rexResumeNote {
		r := listed.role(key)
		return rexResumeNote{Role: key, Pane: string(r.Pane), Session: r.Identity.Session}
	}
	p, _ := a.rt.Pane(string(role.Pane))
	next := *role.Identity
	next.TerminalID = p.TerminalID
	settled := a.watchRebind(listed, rebindResult{resumes: []rexResumeNote{note("W1"), note("A1")}})
	eq(t, settled(), false, "没变化")
	eq(t, buf.String(), "", "不提示")
	e.rexTeamEdit(id, func(m map[string]any) {
		m["rebinds"] = []any{map[string]any{"op_id": "1", "at": nowStamp(), "result": "committed", "steps": []any{
			map[string]any{"role": "W1", "pane": role.Pane, "name": role.Name, "rename": false, "old": role.Identity, "new": next}}}}
		m["roles"].(map[string]any)["W1"].(map[string]any)["identity"] = next
	})
	eq(t, settled(), false, "只接回一部分")
	eq(t, settled(), false, "仍是一部分")
	eq(t, strings.Count(buf.String(), "编组记录有变化"), 1, "只提示一次")
	one := note("W1")
	eq(t, a.watchRebind(listed, rebindResult{resumes: []rexResumeNote{one}})(), true, "清单上的都接回了")
	eq(t, a.watchRebind(listed, rebindResult{anchorConfirm: "pid:1", resumes: []rexResumeNote{one}})(), false, "锚点对不上")
	for name, change := range map[string]func(*rexResumeNote){
		"会话对不上":         func(n *rexResumeNote) { n.Session = "other" },
		"pane 对不上":      func(n *rexResumeNote) { n.Pane = "B9" },
		"观测不到 terminal": func(n *rexResumeNote) { n.Pane = "gone" },
	} {
		n := one
		change(&n)
		eq(t, a.watchRebind(listed, rebindResult{resumes: []rexResumeNote{n}})(), false, name)
	}
	step := RebindStep{Role: "W1", Pane: string(role.Pane), New: next}
	eq(t, a.watchRebind(listed, rebindResult{steps: []RebindStep{step}})(), true, "步骤清单")
	moved := step
	moved.Pane = "B9"
	eq(t, a.watchRebind(listed, rebindResult{steps: []RebindStep{moved}})(), false, "成员不在清单上的 pane")
	step.New.TerminalID = "pid:9"
	eq(t, a.watchRebind(listed, rebindResult{steps: []RebindStep{step}})(), false, "terminal 与清单观测不同")
	// 已有计划：只认同一个 OpID、同样的目标。
	planned := func(op string, target Ident) bool {
		x := *listed
		x.RebindPending = &RebindPlan{OpID: op, Steps: []RebindStep{{Role: "W1", Pane: string(role.Pane), New: target}}}
		return a.watchRebind(&x, rebindResult{})()
	}
	eq(t, planned("1", next), true, "原计划已提交")
	eq(t, planned("2", next), false, "原计划丢弃、提交的是别的计划")
	other := next
	other.TerminalID = "pid:9"
	eq(t, planned("1", other), false, "目标不同")
}

// 确认清单过时后仍等这一行：读到什么都当返回；此前已敲回车的照常处理。
func TestConfirmUnlessStale(t *testing.T) {
	withTTY(t, true)
	swap(t, &rebindPoll, time.Nanosecond)
	for name, c := range map[string]struct {
		input string
		// ready 依次回答每次可读探测；用完按可读。
		ready     []bool
		settled   bool
		yes, done bool
		// stopAt 是第几次可读探测时收到停止信号。
		stopAt int
	}{
		// 敲了 y 没回车：行模式下不可读；提示后用户补回车。
		"半行":          {input: "y\n", ready: []bool{false, false}, settled: true, done: true},
		"读记录时刚按回车":    {input: "y\n", ready: []bool{false, true}, settled: true, yes: true},
		"重问后才接回":      {input: "z\ny\n", ready: []bool{true, false, false}, settled: true, done: true},
		"没接回时照常回答":    {input: "y\n", ready: []bool{false, true}, yes: true},
		"读记录时先到 n":    {input: "n\n", ready: []bool{false, true}, settled: true},
		"过时后输入结束也返回":  {input: "", ready: []bool{false, false}, settled: true, done: true},
		"过时后按 Ctrl-C": {input: "\n", ready: []bool{false, false}, settled: true, stopAt: 2},
	} {
		t.Run(name, func(t *testing.T) {
			i := 0
			var buf syncBuf
			// 每次只给一行，免得缓冲让第二轮不再轮询。
			a := &app{stdout: &buf, stderr: &buf, in: bufio.NewReader(&lineByLine{s: c.input})}
			swap(t, &inputReady, func(time.Duration) bool {
				if i++; i == c.stopAt {
					a.stop.Store(true)
				}
				if i <= len(c.ready) {
					time.Sleep(time.Microsecond)
					return c.ready[i-1]
				}
				return true
			})
			swap(t, &panelReturn, true)
			swap(t, &panelWaited, false)
			yes, done, err := a.confirmUnless("? ", func() bool { return c.settled })
			eq(t, fmt.Sprint(yes, done), fmt.Sprint(c.yes, c.done), buf.String())
			eq(t, errors.Is(err, errExit), c.stopAt > 0, "停止按中断返回")
			eq(t, strings.Contains(buf.String(), "按回车返回"), c.done || c.stopAt > 0, buf.String())
			eq(t, panelWaited, c.done, "已等过回车的，面板不再等")
		})
	}
}

type lineByLine struct{ s string }

func (r *lineByLine) Read(p []byte) (int, error) {
	if r.s == "" {
		return 0, io.EOF
	}
	n := strings.IndexByte(r.s, '\n') + 1
	n = copy(p, r.s[:n])
	r.s = r.s[n:]
	return n, nil
}

// 恢复命令已确认接回、随后落盘失败：仍列出被打断的请求。
func TestRecoverListsWhenSaveFailsAfterLaunch(t *testing.T) {
	e, id := rexUpInit(t)
	t.Setenv("REX_BLOCK", "")
	e.rexSend(t, id, "W1", "O1", "请求：丙")
	e.rexRestart()
	e.rexRestartPids()
	record := filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "runtimes", "rex", "teams", id+".json")
	t.Setenv("NAKAMA_FAKE_REX_BREAK_ON_RUN", record)
	var spawns [][]string
	ok, out := e.runWith(&spawns, "rebind", "--team", id, "--confirm-anchor", "pid:5001100")
	eq(t, ok, false, "落盘失败："+out)
	has(t, out, "O1  op_x/W1-000  丙", "接回了就要列")
	hasNot(t, out, "W1：在 block", "落盘失败后停下")
}

// 对账确认上次的恢复：没有 terminal 变化，也算本次接回。
func TestRecoverListsAfterReconcile(t *testing.T) {
	e, id := rexUpInit(t)
	t.Setenv("REX_BLOCK", "")
	e.rexSend(t, id, "O1", "W1", "派单：甲")
	e.rexTeamEdit(id, func(m map[string]any) {
		m["pending"] = map[string]any{"role": "W1", "step": "rex_resume", "delivery": "UNKNOWN"}
	})
	var spawns [][]string
	_, out := e.runWith(&spawns, "rebind", "--team", id)
	has(t, out, "W1  op_x/O1-000  甲", "对账确认的成员也列")
}

// 别组 pane 看不到的跨组请求不列，本组看得到。
func TestRecoverHidesCrossTeamRequests(t *testing.T) {
	g := grantSetup(t)
	g.grant(g.a, g.b)
	ok, out := g.send(g.a, g.b, "op")
	eq(t, ok, true, out)
	list := func(viewer string) string {
		t.Setenv("HERDR_PANE_ID", ownerPane(t, viewer))
		var buf syncBuf
		a := &app{stdout: &buf, stderr: &buf, root: g.repoRoot, st: newStore()}
		a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
		a.reportInterrupted(mustLoad(t, g.b), map[string]bool{ownerKey: true})
		return buf.String()
	}
	// 两个编组发来同号、同标题的请求，清单里要分得清。
	g.grant(g.c, g.b)
	ok, out = g.send(g.c, g.b, "op")
	eq(t, ok, true, out)
	both := list(g.b)
	has(t, both, "（来自 "+g.a+":O1）", both)
	has(t, both, "（来自 "+g.c+":O1）", both)
	has(t, list(g.b), "op/", "本组可见")
	hasNot(t, list(g.a), "op/", "别组看不到请求号")
	hasNot(t, list(g.a), "  x", "也看不到标题")
}

// 另一处正在接回时等它做完；遗留锁不接管。
func TestRebindLockWaits(t *testing.T) {
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, st: store{dir: t.TempDir()}}
	other := &app{stdout: io.Discard, stderr: io.Discard, st: a.st}
	if err := other.lock("team-x", "rebind"); err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	time.AfterFunc(100*time.Millisecond, func() { other.unlockAll(); close(released) })
	eq(t, a.lockRebind("team-x"), nil, "放锁后取到："+buf.String())
	<-released
	has(t, buf.String(), "等它做完", "说明在等")
	a.unlockAll()

	swap(t, &rebindLockWait, 20*time.Second)
	dir := filepath.Join(a.st.locksDir(), "team-y.lock")
	quick := func(name string) {
		t.Helper()
		start := time.Now()
		eq(t, a.lockRebind("team-y") != nil, true, name)
		eq(t, time.Since(start) < 10*time.Second, true, name+"：不久等")
	}
	os.MkdirAll(dir, 0o700)
	for name, owner := range map[string]string{"进程已不在": "99999999 rebind\n", "别的操作": fmt.Sprintf("%d up\n", os.Getpid())} {
		os.WriteFile(filepath.Join(dir, "owner"), []byte(owner), 0o600)
		quick(name)
	}
	os.Remove(filepath.Join(dir, "owner"))
	swap(t, &rebindOwnerGrace, 200*time.Millisecond)
	quick("一直没有 owner 的遗留锁")

	// 刚建出锁目录、owner 稍后才写：复核到活的 rebind 就继续等。
	swap(t, &rebindOwnerGrace, 5*time.Second)
	time.AfterFunc(100*time.Millisecond, func() {
		os.WriteFile(filepath.Join(dir, "owner"), []byte(fmt.Sprintf("%d rebind\n", os.Getpid())), 0o600)
		time.AfterFunc(200*time.Millisecond, func() { os.RemoveAll(dir) })
	})
	eq(t, a.lockRebind("team-y"), nil, "等到放锁："+buf.String())
	a.unlockAll()

	// owner 只写了一半：还在建立中，继续复核。
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "owner"), []byte(fmt.Sprintf("%d rebi", os.Getpid())), 0o600)
	time.AfterFunc(100*time.Millisecond, func() { os.RemoveAll(dir) })
	eq(t, a.lockRebind("team-y"), nil, "半截 owner："+buf.String())
	a.unlockAll()

	// 用户中断立刻返回。
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "owner"), []byte(fmt.Sprintf("%d rebind\n", os.Getpid())), 0o600)
	time.AfterFunc(100*time.Millisecond, func() { a.stop.Store(true) })
	quick("中断")
}
