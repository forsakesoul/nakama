package main

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	a.in = bufio.NewReader(strings.NewReader("z\n"))
	result, note := a.panelRebind(id, func() {})
	eq(t, result+" "+note, "skipped "+settledText(), buf.String())
	has(t, buf.String(), settledText(), "写明")
	rest, _ := io.ReadAll(a.in)
	eq(t, string(rest), "z\n", "按键没被读走")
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
	next := *role.Identity
	next.TerminalID = "pid:9"
	settled := a.watchRebind(listed, rebindResult{resumes: []rexResumeNote{{Role: "W1"}, {Role: "A1"}}})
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
	eq(t, a.watchRebind(listed, rebindResult{resumes: []rexResumeNote{{Role: "W1"}}})(), true, "清单上的都接回了")
	eq(t, a.watchRebind(listed, rebindResult{anchorConfirm: "pid:1", resumes: []rexResumeNote{{Role: "W1"}}})(), false, "锚点对不上")
}

// 另一处正在接回时等它做完；遗留锁照旧立即失败。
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

	dir := filepath.Join(a.st.locksDir(), "team-y.lock")
	os.MkdirAll(dir, 0o700)
	for name, owner := range map[string]string{"进程已不在": "99999999 rebind\n", "别的操作": "1 up\n"} {
		os.WriteFile(filepath.Join(dir, "owner"), []byte(owner), 0o600)
		eq(t, rebindHolder(dir), false, name)
	}
}
