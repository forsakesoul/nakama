package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func restSetHook(t *testing.T, stage string, fn func()) {
	old, done := restHook, false
	t.Cleanup(func() { restHook = old })
	restHook = func(s string) {
		if s == stage && !done {
			done = true
			fn()
		}
	}
}

func restExitInputs(e *tenv, pane string) int {
	return e.rexCount("send -s " + fakeRexSession + " -b " + pane + " /exit")
}

// 第一个进程停在输入门内时，第二个进程不得撤回：否则撤回之后 /exit 仍会输入。
func TestRestWithdrawWaitsForTyper(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	after, wait := restWithdrawAfter, inputLockWait
	restWithdrawAfter, inputLockWait = 0, 100*time.Millisecond
	t.Cleanup(func() { restWithdrawAfter, inputLockWait = after, wait })
	second := ""
	restSetHook(t, "exit-typing", func() { _, second = e.run("rest", "--team", id, "--member", "W1") })
	e.mustRun("rest", "--team", id, "--member", "W1")
	has(t, second, "仍在收起中", "第二个进程")
	eq(t, restPhase(e, id, "W1"), "rested", "第一个进程照常完成")
	eq(t, restExitInputs(e, pane), 1, "/exit 只输入一次")
}

// 撤回方落下标记之后，原进程即使进了输入门也不再输入。
func TestRestExitRefusedAfterWithdraw(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	restSetHook(t, "exit-gate", func() {
		op := fmt.Sprint(restRole(e, id, "W1")["rest"].(map[string]any)["op_id"])
		a := &app{st: newStore().sub("rex")}
		if !a.claimRest(op + ".exit") {
			t.Error("标记应可取得")
		}
	})
	has(t, e.mustFail("rest", "--team", id, "--member", "W1"), "state_changed", "拒绝原因")
	eq(t, restExitInputs(e, pane), 0, "零输入")
	eq(t, restPhase(e, id, "W1"), "", "撤销收起")
}

// 观测之后、取锁之前 pane 换了会话：不得清除收起状态。
func TestWakeReobservesUnderLock(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	e.mustRun("rest", "--team", id, "--member", "W1")
	t.Setenv("NAKAMA_START_WAIT_SECONDS", "1")
	restSetHook(t, "confirm", func() { e.rexSetAgent(pane, "sess-other") })
	e.mustFail("wake", "--team", id, "--member", "W1")
	eq(t, restPhase(e, id, "W1"), "waking", "保留收起状态")
}

// 收起期间改了压缩比例：记下的是实际执行的那条恢复命令带的值。
func TestWakeRecordsInjectedPct(t *testing.T) {
	const changed = `{ "default_profile": { "owner": "cc", "worker": "cc/haiku", "advisor": "none", "compact_pct": {"worker": 33} }, "projects": {} }`
	for _, relaunch := range []bool{false, true} {
		e, id := restEnv(t)
		before := fmt.Sprint(restRole(e, id, "W1")["native_compact_pct"])
		if before == "33" || before == "<nil>" {
			t.Fatalf("夹具比例 %s 不能区分新旧", before)
		}
		e.mustRun("rest", "--team", id, "--member", "W1")
		e.rawConfig(changed)
		want := before
		if relaunch {
			e.restKillWaiter(id, "W1")
			want = "33"
		}
		e.mustRun("wake", "--team", id, "--member", "W1")
		eq(t, fmt.Sprint(restRole(e, id, "W1")["native_compact_pct"]), want, fmt.Sprintf("relaunch=%v", relaunch))
	}
}

// 发送方读过编组之后收件人才收起：按刚读到的状态唤醒并送达。
func TestRestSendSeesFreshRest(t *testing.T) {
	e, id := restEnv(t)
	e.rexCaller(rexPane(e, id, "O1"))
	restSetHook(t, "send", func() { e.mustRun("rest", "--team", id, "--member", "W1") })
	ok, out := e.restSend(id, "W1", "hello")
	if !ok {
		t.Fatal(out)
	}
	has(t, out, "delivery=SENT", "送达")
}

// 后台补投在锁外等过唤醒或读过旧台账：别的补投写下 SENT 之后，不得再追加 NOT_SENT 行。
func TestRestResendKeepsConcurrentSent(t *testing.T) {
	for _, stage := range []string{"wake-failed", "retarget"} {
		e, id := restEnv(t)
		pane := rexPane(e, id, "W1")
		e.rexCaller(rexPane(e, id, "O1"))
		e.mustRun("rest", "--team", id, "--member", "W1")
		e.restKillWaiter(id, "W1")
		e.restBlock(pane, func(b *fakeRexBlock) { b.Pid += 1000; b.Fg = "vim" })
		ok, out := e.restSend(id, "W1", "hello")
		eq(t, ok, false, "首发未送达")
		if stage == "retarget" {
			e.restBlock(pane, func(b *fakeRexBlock) { b.Fg = "-zsh" })
			e.mustRun("wake", "--team", id, "--member", "W1")
		}
		a := &app{st: newStore().sub("rex")}
		team, err := a.st.load(id)
		if err != nil {
			t.Fatal(err)
		}
		sub := filepath.Join(team.TaskDir, "t1")
		old, hit := restHook, false
		restHook = func(s string) {
			if s != stage || hit {
				return
			}
			hit = true
			m := lastRow(sub, "t1/O1-000")
			m.Delivery, m.Note = "SENT", ""
			if err := a.appendLedger(sub, *m); err != nil {
				t.Error(err)
			}
		}
		_, out = e.run("send", "--team", id, "--resend", "t1/O1-000", "--wait-idle", "3s")
		restHook = old
		eq(t, hit, true, stage+"：走到并发窗口\n"+out)
		eq(t, lastRow(sub, "t1/O1-000").Delivery, "SENT", stage+"：台账仍以 SENT 结尾\n"+out)
	}
}

// 收起记录本身不是停止证据：等待进程没了、pane 里跑着别的程序时不许清理。
func TestRestTasksIdleNeedsEvidence(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	e.mustRun("rest", "--team", id, "--member", "W1")
	idle := func() bool {
		var buf bytes.Buffer
		a := &app{stdout: &buf, stderr: &buf, st: newStore()}
		a.useRuntime("rex")
		team, err := a.st.load(id)
		if err != nil {
			t.Fatal(err)
		}
		return a.tasksIdle(team)
	}
	eq(t, idle(), true, "等待进程还在")
	e.restKillWaiter(id, "W1")
	e.restBlock(pane, func(b *fakeRexBlock) { b.Fg = "vim" })
	eq(t, idle(), false, "pane 被占用")
	e.restBlock(pane, func(b *fakeRexBlock) { b.Fg = "-zsh" })
	eq(t, idle(), true, "空闲 shell")
}

// pane 列举不出来时不知道它关没关：pane_closed 保持 null。
func TestRestStatusKeepsUnknownPane(t *testing.T) {
	e, id := restEnv(t)
	e.mustRun("rest", "--team", id, "--member", "W1")
	closed := func() string {
		_, out := e.run("status", "--team", id, "--json")
		var v struct {
			Teams []struct {
				Members []struct {
					Key        string `json:"key"`
					PaneClosed *bool  `json:"pane_closed"`
				} `json:"members"`
			} `json:"teams"`
		}
		if err := json.Unmarshal([]byte(out), &v); err != nil || len(v.Teams) != 1 {
			t.Fatalf("status --json: %v\n%s", err, out)
		}
		for _, m := range v.Teams[0].Members {
			if m.Key == "W1" && m.PaneClosed != nil {
				return fmt.Sprint(*m.PaneClosed)
			}
		}
		return "null"
	}
	eq(t, closed(), "false", "能列举时为 false")
	t.Setenv("NAKAMA_FAKE_REX_LIST_FAIL", "blocks")
	eq(t, closed(), "null", "读不到时不写成 false")
}

func restAnchorOn(e *tenv, id, key string, identity bool) {
	e.rexTeamEdit(id, func(m map[string]any) {
		r, an := rexRole(m, key), m["anchor"].(map[string]any)
		an["pane_id"], an["terminal_id"] = r["pane"], r["identity"].(map[string]any)["terminal_id"]
		delete(an, "identity")
		if identity {
			an["identity"] = r["identity"]
		}
	})
}

// 锚点在收起成员的 pane 上：Rex 重启后不算待重绑。
func TestRestingAnchorNeedsNoRebind(t *testing.T) {
	e, id := restEnv(t)
	restAnchorOn(e, id, "W1", false)
	e.mustRun("rest", "--team", id, "--member", "W1")
	e.restRestart(id, "W1")
	e.mustRun("rebind", "--team", id)
	hasNot(t, e.mustRun("attention"), "rebind_needed", "attention")
	hasNot(t, e.mustRun("rebind", "--all", "--preflight"), id, "不列为需要恢复")
}

// 停用锚点所在的收起成员：预检就拒绝，不落盘做不完的计划。
func TestRestRetireRestingAnchor(t *testing.T) {
	for _, identity := range []bool{false, true} {
		e, id := restEnv(t)
		restAnchorOn(e, id, "A1", identity)
		e.mustRun("rest", "--team", id, "--member", "A1")
		e.restRestart(id, "A1")
		out := e.mustFail("rebind", "--team", id, "--retire", "A1")
		eq(t, e.rexTeamMap(t, id)["rebind_pending"] == nil, true, fmt.Sprintf("identity=%v 不落盘计划\n%s", identity, out))
	}
}
