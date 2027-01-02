package main

import (
	"bufio"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// 排队消息在 Rex 重启后接着送（#302）。

const queuedReq = "op_x/O1-000"

func queuedState(t *testing.T) *app {
	t.Helper()
	return &app{st: newStore().sub("rex")}
}

// rexDraft 让该 block 的输入框里有草稿（忙态）；空串恢复空输入框。首发立即返回，不必等一整轮结束。
func (e *tenv) rexDraft(block string) {
	rule := strings.Repeat("─", 40)
	e.t.Setenv("NAKAMA_FAKE_REX_SCREEN", block)
	e.t.Setenv("NAKAMA_FAKE_REX_SCREEN_TEXT", rule+"\n❯ draft\n"+rule+"\n")
}

// queuedUp 让 W1 忙着时收到一条消息：NOT_SENT、派出后台补投并登记。
func queuedUp(t *testing.T) (e *tenv, id, w1 string, waiter []string) {
	t.Helper()
	old := recoverWait
	recoverWait = 100 * time.Millisecond
	t.Cleanup(func() { recoverWait = old })
	e, id = rexUpInit(t)
	t.Setenv("REX_BLOCK", "")
	w1 = rexPane(e, id, "W1")
	body := filepath.Join(e.root, "draft.md")
	os.WriteFile(body, []byte("正文\n"), 0o644)
	e.rexDraft(w1)
	var spawns [][]string
	ok, out := e.runWith(&spawns, "send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单：x", "--file", body, "--reply", "async")
	eq(t, ok, false, "忙碌时投递失败")
	e.rexDraft("")
	if len(spawns) != 1 {
		t.Fatalf("应派生一个后台补投：%v\n%s", spawns, out)
	}
	return e, id, w1, spawns[0]
}

func queuedRow(t *testing.T, id string) message {
	t.Helper()
	team, err := queuedState(t).st.load(id)
	if err != nil {
		t.Fatal(err)
	}
	m := lastRow(filepath.Join(team.TaskDir, "op_x"), queuedReq)
	if m == nil {
		t.Fatal("台账里没有这条消息")
	}
	return *m
}

func hasRecord(t *testing.T, id string) bool {
	t.Helper()
	_, ok := queuedState(t).readQueued(id, queuedReq)
	return ok
}

// memberExits 让 W1 的 block 只剩 shell：旧进程已在等待中时，收件人先从宿主里消失。
func (e *tenv) memberExits(id string) {
	w1 := rexPane(e, id, "W1")
	e.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == w1 {
				b.Prog, b.Fg, b.Typed, b.Input = nil, "-zsh", "", ""
			}
		}
	})
}

// serverStops 让旧等待进程在“宿主连不上”时退出，随后全组只剩 shell。
func (e *tenv) serverStops(id string, waiter []string) {
	e.t.Helper()
	e.memberExits(id)
	e.t.Setenv("NAKAMA_FAKE_REX_INSTANCE", "-")
	var spawns [][]string
	ok, out := e.runWith(&spawns, waiter...)
	eq(e.t, ok, false, "宿主停了，旧等待进程放弃："+out)
	e.t.Setenv("NAKAMA_FAKE_REX_INSTANCE", "")
	e.rexRestart()
}

// rebindAfterRestart 模拟接回：换 terminal 后 rebind，返回它派出的进程参数。
func (e *tenv) rebindAfterRestart(id string) [][]string {
	e.t.Helper()
	e.rexRestartPids()
	var spawns [][]string
	ok, out := e.runWith(&spawns, "rebind", "--team", id, "--confirm-anchor", "pid:5001100")
	if !ok {
		e.t.Fatalf("rebind 应成功：\n%s", out)
	}
	return spawns
}

func TestQueuedSendSurvivesRexRestart(t *testing.T) {
	e, id, w1, waiter := queuedUp(t)
	first, ok := queuedState(t).readQueued(id, queuedReq)
	eq(t, ok, true, "派生时登记")
	st, err := os.Stat(queuedState(t).queuedPath(id, queuedReq))
	eq(t, err == nil && st.Mode().Perm() == 0o600, true, "记录 0600")

	e.serverStops(id, waiter)
	eq(t, hasRecord(t, id), true, "宿主连不上时保留记录")

	spawns := e.rebindAfterRestart(id)
	if len(spawns) != 1 || !slices.Contains(spawns[0], "--recover") || slices.Contains(spawns[0], "--from") {
		t.Fatalf("接回后应重派一次，且不带 --from：%v", spawns)
	}
	// 旧进程迟迟不退：重派进程有界等待后退出，记录留着。
	rel, ok := queuedState(t).tryWaiter("resend-" + queuedReq)
	eq(t, ok, true, "占住等待锁")
	var none [][]string
	_, out := e.runWith(&none, spawns[0]...)
	eq(t, queuedRow(t, id).Delivery, "NOT_SENT", "拿不到锁不投递："+out)
	eq(t, hasRecord(t, id), true, "拿不到锁不清记录")
	rel()

	before := e.rexCount("paste-block " + w1)
	ok, out = e.runWith(&none, spawns[0]...)
	if !ok {
		t.Fatalf("重派进程应送达：\n%s", out)
	}
	row := queuedRow(t, id)
	eq(t, row.Delivery, "SENT", "接回后送达")
	sent := e.rexCount("paste-block " + w1)
	if sent <= before {
		t.Fatalf("应送进 W1：\n%s\n%s", out, strings.Join(e.rexCalls(), "\n"))
	}
	eq(t, hasRecord(t, id), false, "送达后清记录")

	// 同一批参数再跑一次，以及“先落 SENT 后崩溃、记录还在”：都不重送。
	e.runWith(&none, spawns[0]...)
	stale := first
	eq(t, queuedState(t).saveQueued(&stale), nil, "造一份残留记录")
	var again [][]string
	e.runWith(&again, "rebind", "--team", id)
	eq(t, len(again), 0, "已送达不再重派")
	eq(t, hasRecord(t, id), false, "残留记录按台账清掉")
	eq(t, e.rexCount("paste-block "+w1), sent, "只送一次")
}

// 已经接回、无需恢复时再运行也会补扫；预检不写不派。
func TestQueuedRedispatchEntryPoints(t *testing.T) {
	e, id, _, waiter := queuedUp(t)
	e.serverStops(id, waiter)
	e.rebindAfterRestart(id)
	for _, c := range []struct {
		args  []string
		spawn int
	}{
		{[]string{"rebind", "--team", id, "--preflight"}, 0},
		{[]string{"rebind", "--all", "--preflight"}, 0},
		{[]string{"rebind", "--team", id}, 1},
		{[]string{"rebind", "--all"}, 1},
	} {
		var spawns [][]string
		_, out := e.runWith(&spawns, c.args...)
		if len(spawns) != c.spawn {
			t.Fatalf("%v 应派 %d 个：%v\n%s", c.args, c.spawn, spawns, out)
		}
	}
	var spawns [][]string
	a := e.spawnApp(&spawns)
	result, note := a.panelRebind(id, func() {})
	eq(t, result, "none", "面板单组：无需恢复 "+note)
	eq(t, len(spawns), 1, "面板也补扫")
}

// 累计超过 24 小时只列出来。
func TestQueuedExpired(t *testing.T) {
	e, id, _, waiter := queuedUp(t)
	e.serverStops(id, waiter)
	old := waitNow
	waitNow = func() time.Time { return time.Now().Add(25 * time.Hour) }
	t.Cleanup(func() { waitNow = old })
	e.rexRestartPids()
	var spawns [][]string
	ok, out := e.runWith(&spawns, "rebind", "--team", id, "--confirm-anchor", "pid:5001100")
	eq(t, ok, true, "接回成功 "+out)
	eq(t, len(spawns), 0, "超时不派")
	has(t, out, "超过 24 小时", "列出来")
	eq(t, hasRecord(t, id), true, "记录留着下次仍能列")
}

// 台账已有结论（结果不明、作废）时清记录、不派。
func TestQueuedTerminalStatesNotRedispatched(t *testing.T) {
	for name, finish := range map[string]func(t *testing.T, e *tenv, id, sub string){
		"unknown": func(t *testing.T, e *tenv, id, sub string) {
			m := queuedRow(t, id)
			m.Delivery = "UNKNOWN"
			if err := (&app{}).appendLedger(sub, m); err != nil {
				t.Fatal(err)
			}
		},
		"cancelled": func(t *testing.T, e *tenv, id, sub string) {
			cancel := message{Req: "op_x/O1-001", From: "O1", To: "W1", Delivery: "SENT", Fields: map[string]string{"cancels": queuedReq}}
			if err := (&app{}).appendLedger(sub, cancel); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, id, w1, waiter := queuedUp(t)
			e.serverStops(id, waiter)
			team, err := queuedState(t).st.load(id)
			if err != nil {
				t.Fatal(err)
			}
			finish(t, e, id, filepath.Join(team.TaskDir, "op_x"))
			before := e.rexCount("paste-block " + w1)
			for _, args := range e.rebindAfterRestart(id) {
				if slices.Contains(args, queuedReq) {
					t.Fatalf("不应重派：%v", args)
				}
			}
			eq(t, hasRecord(t, id), false, "清记录")
			eq(t, e.rexCount("paste-block "+w1), before, "不投递")
		})
	}
}

// 换了会话（人工确认后重绑）不接续身份，消息留给人工。
func TestQueuedSessionChangeIsManual(t *testing.T) {
	e, id, w1, waiter := queuedUp(t)
	e.serverStops(id, waiter)
	e.rexSetAgent(w1, "other-w1")
	var spawns [][]string
	ok, out := e.runWith(&spawns, "rebind", "--team", id, "--confirm-session", "W1=other-w1")
	if !ok || len(spawns) != 1 {
		t.Fatalf("rebind：%v\n%s", spawns, out)
	}
	before := e.rexCount("paste-block " + w1)
	var none [][]string
	ok, out = e.runWith(&none, spawns[0]...)
	eq(t, ok, false, "换会话不投递："+out)
	eq(t, queuedRow(t, id).Delivery, "NOT_SENT", "仍未投递")
	eq(t, e.rexCount("paste-block "+w1), before, "零输入")
	eq(t, hasRecord(t, id), false, "清记录")
}

// 宿主连得上、终端没换而成员没了：不是重启，不留记录。
func TestQueuedDroppedWhenNotARestart(t *testing.T) {
	e, id, _, waiter := queuedUp(t)
	e.memberExits(id)
	var spawns [][]string
	ok, out := e.runWith(&spawns, waiter...)
	eq(t, ok, false, out)
	if hasRecord(t, id) {
		t.Fatalf("应清记录：\n%s", out)
	}
}

// 宿主已经回来、成员还没接回（terminal 已换）：保留。
func TestQueuedKeptWhenTerminalChanged(t *testing.T) {
	e, id, _, waiter := queuedUp(t)
	e.memberExits(id)
	e.rexRestartPids()
	var spawns [][]string
	ok, out := e.runWith(&spawns, waiter...)
	eq(t, ok, false, out)
	eq(t, hasRecord(t, id), true, "留给接回后重派")
}

func TestRebindChain(t *testing.T) {
	id := func(term, sess string) Ident {
		return Ident{TerminalID: term, PaneID: "b", Kind: "claude", Session: sess}
	}
	step := func(old, next Ident) RebindRecord {
		return RebindRecord{Result: "committed", Steps: []RebindStep{{Role: "W1", Old: old, New: next}}}
	}
	for name, c := range map[string]struct {
		records []RebindRecord
		ok      bool
	}{
		"两次只换 terminal": {[]RebindRecord{step(id("1", "s"), id("2", "s")), step(id("2", "s"), id("3", "s"))}, true},
		"换了又换回":         {[]RebindRecord{step(id("1", "s"), id("1", "x")), step(id("1", "x"), id("1", "s"))}, false},
		"断链":            {[]RebindRecord{step(id("9", "s"), id("10", "s"))}, false},
		"停用":            {[]RebindRecord{{Result: "committed", Retire: []string{"W1"}}}, false},
		"放弃的计划不算":       {[]RebindRecord{{Result: "discarded", Retire: []string{"W1"}}}, true},
	} {
		_, ok := rebindChain(&Team{Rebinds: c.records}, "W1", id("1", "s"), 0)
		eq(t, ok, c.ok, name)
	}
	_, ok := rebindChain(&Team{Rebinds: []RebindRecord{step(id("1", ""), id("2", ""))}}, "W1", id("1", ""), 0)
	eq(t, ok, false, "空会话不接续")
}

func TestQueuedPathsAndSameUpdate(t *testing.T) {
	a := &app{st: store{dir: t.TempDir()}}
	eq(t, a.queuedPath("task_a", queuedReq) != a.queuedPath("task_b", queuedReq), true, "两个编组同号不覆盖")
	r := queuedRecord{TeamID: "task_a", TeamRev: 3, QueuedAt: nowStamp()}
	eq(t, a.saveQueued(&r), nil, "写")
	older := r
	eq(t, a.saveQueued(&r), nil, "换代")
	a.dropQueued(older)
	_, ok := a.readQueued("task_a", "")
	eq(t, ok, true, "旧代次清不掉新记录")

	team := &Team{TeamRev: 3, Roles: map[string]*Role{"O1": {}, "W1": {TeamUpdate: true}}}
	eq(t, sameUpdate(team, r), true, "原样")
	team.TeamRev, team.Rebinds = 4, []RebindRecord{{Result: "committed"}}
	eq(t, sameUpdate(team, r), true, "只重绑过")
	team.Rebinds[0].Retire = []string{"A1"}
	eq(t, sameUpdate(team, r), false, "换过成员")
	team.TeamRev, team.Rebinds = 4, nil
	eq(t, sameUpdate(team, r), false, "另一次变更")
}

func TestRecoverCommandDropsPaneEnv(t *testing.T) {
	t.Setenv("REX_BLOCK", "B1")
	t.Setenv("HERDR_PANE_ID", "p1")
	t.Setenv("REX_SERVER", "unix:///x")
	env := func(args ...string) string { return strings.Join(backgroundCommand("x", "rex", args).Env, "\n") }
	out := env("send", "--recover", "g")
	hasNot(t, out, "REX_BLOCK=", "去掉 REX_BLOCK")
	hasNot(t, out, "HERDR_PANE_ID=", "去掉 HERDR_PANE_ID")
	has(t, out, "REX_SERVER=unix:///x", "保留连接地址")
	has(t, env("send"), "REX_BLOCK=B1", "原有派生不变")
}

// TEAM_UPDATE 接续同一次排队的投递。
func TestQueuedTeamUpdateRedispatch(t *testing.T) {
	e, id := rexUpInit(t)
	t.Setenv("REX_BLOCK", "")
	w1 := rexPane(e, id, "W1")
	e.rexTeamEdit(id, func(m map[string]any) {
		m["roles"].(map[string]any)["W1"].(map[string]any)["team_update_pending"] = true
	})
	var spawns [][]string
	a := e.spawnApp(&spawns)
	a.useRuntime("rex")
	team, err := a.st.load(id)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, a.spawnTeamUpdateRetry(team), true, "派生")
	waiter := spawns[0]
	e.memberExits(id)
	e.t.Setenv("NAKAMA_FAKE_REX_INSTANCE", "-")
	var none [][]string
	ok, out := e.runWith(&none, waiter...)
	eq(t, ok, false, out)
	e.t.Setenv("NAKAMA_FAKE_REX_INSTANCE", "")
	_, kept := queuedState(t).readQueued(id, "")
	eq(t, kept, true, "保留："+out)
	e.rexRestart()
	again := e.rebindAfterRestart(id)
	if len(again) != 1 || again[0][0] != "init" {
		t.Fatalf("应重派 init：%v", again)
	}
	before := e.rexCount("paste-block " + w1)
	ok, out = e.runWith(&none, again[0]...)
	eq(t, ok, true, out)
	eq(t, e.rexCount("paste-block "+w1) > before, true, "投给 W1")
	_, kept = queuedState(t).readQueued(id, "")
	eq(t, kept, false, "投完清记录")
}

// 面板单组与批量执行接回后，放锁再重派。
func TestQueuedRedispatchAfterBatchRebind(t *testing.T) {
	e, id, _, waiter := queuedUp(t)
	e.serverStops(id, waiter)
	e.rexRestartPids()
	withTTY(t, true)
	var spawns [][]string
	a := e.spawnApp(&spawns)
	a.in = bufio.NewReader(strings.NewReader("y\n"))
	spawn := a.spawn
	a.spawn = func(rt string, args []string) error {
		if _, err := os.Stat(filepath.Join(a.st.locksDir(), safeName("team-"+id)+".lock")); err == nil {
			t.Error("重派时编组锁应已放开")
		}
		return spawn(rt, args)
	}
	result, note := a.panelRebind(id, func() {})
	eq(t, result, "done", "接回成功 "+note)
	if len(spawns) != 1 || !slices.Contains(spawns[0], "--recover") {
		t.Fatalf("应重派一次：%v", spawns)
	}
}

// 会话换过又换回、现值与冻结值完全相同，重派进程照样不送。
func TestQueuedSessionSwitchedBackIsManual(t *testing.T) {
	e, id, w1, waiter := queuedUp(t)
	e.serverStops(id, waiter)
	var spawns [][]string
	ok, out := e.runWith(&spawns, "rebind", "--team", id)
	if !ok || len(spawns) != 1 {
		t.Fatalf("rebind：%v\n%s", spawns, out)
	}
	e.rexTeamEdit(id, func(m map[string]any) {
		ident := m["roles"].(map[string]any)["W1"].(map[string]any)["identity"].(map[string]any)
		other := maps.Clone(ident)
		other["session"] = "other-w1"
		rec := func(old, next any) map[string]any {
			w := m["roles"].(map[string]any)["W1"].(map[string]any)
			return map[string]any{"op_id": "1", "at": nowStamp(), "result": "committed", "steps": []any{
				map[string]any{"role": "W1", "pane": w["pane"], "name": w["name"], "rename": false, "old": old, "new": next}}}
		}
		records, _ := m["rebinds"].([]any)
		m["rebinds"] = append(records, rec(ident, other), rec(other, ident))
	})
	before := e.rexCount("paste-block " + w1)
	var none [][]string
	ok, out = e.runWith(&none, spawns[0]...)
	eq(t, ok, false, out)
	eq(t, e.rexCount("paste-block "+w1), before, "不投递")
	eq(t, hasRecord(t, id), false, "清记录："+out)
}

// 后台进程起不来：删掉记录并提示。
func TestQueuedSpawnFailureDropsRecord(t *testing.T) {
	e, id := rexUpInit(t)
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore()}
	a.useRuntime("rex")
	a.spawn = func(string, []string) error {
		eq(t, hasRecord(t, id), true, "派生之前已登记")
		return errors.New("no fork")
	}
	team, err := a.st.load(id)
	if err != nil {
		t.Fatal(err)
	}
	m := &message{Req: queuedReq, From: "O1", To: "W1", Delivery: "NOT_SENT", waitable: true, Target: identCopy(team.role("W1").Identity)}
	eq(t, a.spawnResend(team, "O1", m, false, func() {}), false, "算没派成")
	eq(t, hasRecord(t, id), false, "删掉记录")
	has(t, buf.String(), "no fork", "提示原因")
}
