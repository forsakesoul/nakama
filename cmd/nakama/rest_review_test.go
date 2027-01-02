package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	restSetHook(t, "exit-typing", func() {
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

func TestRestSendSeesFreshRest(t *testing.T) {
	e, id := restEnv(t)
	e.rexCaller(rexPane(e, id, "O1"))
	// 任务里先有一行台账：只有正文、没有台账行的窗口里收起会按记录丢失拦下。
	sub := filepath.Join(mustLoadRex(t, id).TaskDir, "t1")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(sub, ledgerName), []byte(`{"req":"t1/O1-000","from":"O1","to":"W1","delivery":"SYNC"}`+"\n"))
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

const restChangedPct = `{ "default_profile": { "owner": "cc", "worker": "cc/haiku", "advisor": "none", "compact_pct": {"worker": 33} }, "projects": {} }`

func restPct(e *tenv, id, key string) string {
	rest, _ := restRole(e, id, key)["rest"].(map[string]any)
	return fmt.Sprint(rest["resume_pct"])
}

// manualLine 取拒绝原因里提示用户手工执行的那一行。
func manualLine(t *testing.T, out, marker string) string {
	t.Helper()
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, marker) && strings.Contains(l, "--resume") {
			return strings.TrimSuffix(l, "）")
		}
	}
	t.Fatalf("没有手工命令：\n%s", out)
	return ""
}

func restBeforePct(t *testing.T, e *tenv, id string) string {
	before := fmt.Sprint(restRole(e, id, "W1")["native_compact_pct"])
	if before == "33" || before == "<nil>" {
		t.Fatalf("夹具比例 %s 不能区分新旧", before)
	}
	return before
}

func TestRestPinnedPctConcurrent(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	before := restBeforePct(t, e, id)
	restSetHook(t, "wait-typing", func() {
		e.rawConfig(restChangedPct)
		t.Setenv("NAKAMA_FAKE_REX_ENTER_FAIL", pane)
		e.run("rest", "--team", id, "--member", "W1")
		t.Setenv("NAKAMA_FAKE_REX_ENTER_FAIL", "")
	})
	e.mustRun("rest", "--team", id, "--member", "W1")
	typed := []string{}
	for _, l := range e.rexCalls() {
		if strings.Contains(l, "send -s "+fakeRexSession+" -b "+pane+" ") && strings.Contains(l, " rest-wait ") {
			typed = append(typed, l)
		}
	}
	if len(typed) != 1 || !strings.Contains(typed[0], "_PCT_OVERRIDE="+before) {
		t.Fatalf("输入的命令应只有一条且带 %s：%v", before, typed)
	}
	eq(t, restPct(e, id, "W1"), before, "记录")
}

// 恢复没起来时提示的命令沿用记录的比例；没有比例的旧记录按当时配置补上。
func TestRestPinnedPctWakeAndLegacy(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		e, id := restEnv(t)
		before := restBeforePct(t, e, id)
		e.mustRun("rest", "--team", id, "--member", "W1")
		e.restKillWaiter(id, "W1")
		e.rexTeamEdit(id, func(m map[string]any) {
			rest := rexRole(m, "W1")["rest"].(map[string]any)
			rest["phase"] = restWaking
			if legacy {
				delete(rest, "resume_pct")
			}
		})
		e.rawConfig(restChangedPct)
		t.Setenv("NAKAMA_START_WAIT_SECONDS", "1")
		want := before
		if legacy {
			want = "33"
		}
		line := manualLine(t, e.mustFail("wake", "--team", id, "--member", "W1"), "cc ")
		has(t, line, "_PCT_OVERRIDE="+want, fmt.Sprintf("legacy=%v 手工命令", legacy))
		eq(t, restPct(e, id, "W1"), want, fmt.Sprintf("legacy=%v 记录", legacy))
	}
}

// 改过配置后，普通唤醒和重启续接都沿用收起时的比例。
func TestWakeRecordsInjectedPct(t *testing.T) {
	for _, relaunch := range []bool{false, true} {
		e, id := restEnv(t)
		pane := rexPane(e, id, "W1")
		before := restBeforePct(t, e, id)
		e.mustRun("rest", "--team", id, "--member", "W1")
		e.rawConfig(restChangedPct)
		if relaunch {
			e.restKillWaiter(id, "W1")
		}
		e.mustRun("wake", "--team", id, "--member", "W1")
		eq(t, fmt.Sprint(restRole(e, id, "W1")["native_compact_pct"]), before, fmt.Sprintf("relaunch=%v", relaunch))
		if relaunch {
			calls := e.rexCalls()
			i := slices.IndexFunc(calls, func(l string) bool {
				return strings.Contains(l, "send -s "+fakeRexSession+" -b "+pane+" ") && strings.Contains(l, "--resume") && !strings.Contains(l, " rest-wait ")
			})
			if i < 0 || !strings.Contains(calls[i], "_PCT_OVERRIDE="+before) {
				t.Fatalf("现场恢复命令应带 %s", before)
			}
		}
	}
}

// 唤醒期间发件人或收件人被停用：不投递、不崩溃，消息保持 NOT_SENT。
func TestRestSendRetiredDuringWake(t *testing.T) {
	for _, c := range []struct {
		name, from, to string
		resend         bool
	}{{"发件人-首发", "A1", "W1", false}, {"发件人-补投", "A1", "W1", true}, {"收件人-首发", "W1", "A1", false}, {"收件人-补投", "W1", "A1", true}} {
		t.Run(c.name, func(t *testing.T) {
			e, id := restEnv(t)
			from, to, owner := rexPane(e, id, c.from), rexPane(e, id, c.to), rexPane(e, id, "O1")
			e.mustRun("rest", "--team", id, "--member", c.to)
			body := filepath.Join(e.root, "b.md")
			os.WriteFile(body, []byte("正文"), 0o644)
			req := "t1/" + c.from + "-000"
			send := []string{"send", "--team", id, "--task", "t1", "--from", c.from, "--to", c.to, "--title", "hi", "--file", body}
			if c.resend {
				e.restKillWaiter(id, c.to)
				e.restBlock(to, func(b *fakeRexBlock) { b.Fg = "vim" })
				e.rexCaller(from)
				e.mustFail(send...)
				e.restBlock(to, func(b *fakeRexBlock) { b.Fg = "-zsh" })
				send = []string{"send", "--team", id, "--from", c.from, "--resend", req, "--wait-idle", "3s"}
			}
			dropped := ""
			restSetHook(t, "confirm", func() {
				e.rexCaller(owner)
				dropped = e.mustRun("drop", "--team", id, "--role", "advisor")
				e.rexCaller(from)
			})
			e.rexCaller(from)
			_, out := e.run(send...)
			if dropped == "" {
				t.Fatalf("没有走到唤醒窗口\n%s", out)
			}
			team, err := newStore().sub("rex").load(id)
			if err != nil {
				t.Fatal(err)
			}
			eq(t, lastRow(filepath.Join(team.TaskDir, "t1"), req).Delivery, "NOT_SENT", out)
		})
	}
}

func TestWakeReobservesUnderLock(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	e.mustRun("rest", "--team", id, "--member", "W1")
	t.Setenv("NAKAMA_START_WAIT_SECONDS", "1")
	restSetHook(t, "confirm", func() { e.rexSetAgent(pane, "sess-other") })
	e.mustFail("wake", "--team", id, "--member", "W1")
	eq(t, restPhase(e, id, "W1"), "waking", "保留收起状态")
}

// restAnchorOn 把锚点放到一个成员的 pane 上。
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

// 收起的锚点重启后被停用：没有记录身份时也不能把计划落盘。
func TestRestRetireRestingAnchor(t *testing.T) {
	e, id := restEnv(t)
	restAnchorOn(e, id, "A1", false)
	e.mustRun("rest", "--team", id, "--member", "A1")
	e.restRestart(id, "A1")
	out := e.mustFail("rebind", "--team", id, "--retire", "A1")
	eq(t, e.rexTeamMap(t, id)["rebind_pending"] == nil, true, "不落盘计划\n"+out)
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
			if m.Key != "W1" {
				continue
			}
			if m.PaneClosed == nil {
				return "null"
			}
			return fmt.Sprint(*m.PaneClosed)
		}
		t.Fatalf("status --json 里没有 W1：\n%s", out)
		return ""
	}
	eq(t, closed(), "false", "能列举时为 false")
	t.Setenv("NAKAMA_FAKE_REX_LIST_FAIL", "blocks")
	eq(t, closed(), "null", "读不到时不写成 false")
}

// 改配置后重跑 rest：提示的手工命令、落盘记录、恢复后的记录是同一个比例。
func TestRestPinnedPctManualWaitLine(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	before := restBeforePct(t, e, id)
	restWaiterWait = 100 * time.Millisecond
	t.Setenv("NAKAMA_FAKE_REX_NO_WAITER", pane)
	e.mustFail("rest", "--team", id, "--member", "W1")
	e.rawConfig(restChangedPct)
	line := manualLine(t, e.mustFail("rest", "--team", id, "--member", "W1"), " rest-wait ")
	has(t, line, "_PCT_OVERRIDE="+before, "手工命令")
	eq(t, restPct(e, id, "W1"), before, "记录")
	t.Setenv("NAKAMA_FAKE_REX_NO_WAITER", "")
	restWaiterWait = 5 * time.Second
	a := &app{st: newStore()}
	a.useRuntime("rex")
	eq(t, a.rt.Run(pane, line), true, "手工执行")
	op := fmt.Sprint(restRole(e, id, "W1")["rest"].(map[string]any)["op_id"])
	waitFor(t, func() bool { return a.restWaiting(op) })
	e.mustRun("wake", "--team", id, "--member", "W1")
	eq(t, fmt.Sprint(restRole(e, id, "W1")["native_compact_pct"]), before, "恢复后")
}

// 整组关闭、整组收起、锚点在收起成员 pane 上：锚点 candidate 不提示重绑；部分收起仍提示。
func TestRestingAnchorHintEntries(t *testing.T) {
	for _, scene := range []string{"all-closed", "all-resting", "anchor-on-resting", "partial"} {
		t.Run(scene, func(t *testing.T) {
			e, id := restEnv(t)
			anchor := "B0"
			switch scene {
			case "all-closed":
				members := []string{rexPane(e, id, "O1"), rexPane(e, id, "W1"), rexPane(e, id, "A1")}
				e.rexEditState(func(st *fakeRexState) {
					st.Blocks = slices.DeleteFunc(st.Blocks, func(b *fakeRexBlock) bool { return slices.Contains(members, b.ID) })
				})
			case "all-resting":
				e.mustRun("rest", "--team", id)
			case "anchor-on-resting":
				restAnchorOn(e, id, "W1", false)
				anchor = rexPane(e, id, "W1")
				e.mustRun("rest", "--team", id, "--member", "W1")
			case "partial":
				e.mustRun("rest", "--team", id, "--member", "W1")
			}
			e.restBlock(anchor, func(b *fakeRexBlock) { b.Pid += 1000 })
			a := &app{st: newStore()}
			a.useRuntime("rex")
			team, err := a.st.load(id)
			if err != nil {
				t.Fatal(err)
			}
			eq(t, a.rebindAnchorBinding(team), "candidate", "锚点确为 candidate")
			want := scene == "partial"
			eq(t, strings.Contains(e.mustRun("attention"), "rebind_needed"), want, "attention")
			eq(t, strings.Contains(e.mustRun("status", "--team", id), "存在 candidate"), want, "status")
			eq(t, a.rebindSuggested(team), want, "菜单")
		})
	}
}

// 收起成员的等待进程没了、pane 只剩空 shell（看上去能接回）：它本来就收着，菜单不提重绑。
func TestRebindSuggestedSkipsRestingMember(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	e.mustRun("rest", "--team", id, "--member", "W1")
	e.restKillWaiter(id, "W1")
	e.restBlock(pane, func(b *fakeRexBlock) { b.Prog, b.Fg, b.Pid = nil, "-zsh", b.Pid+1000 })
	a := &app{st: newStore()}
	a.useRuntime("rex")
	team, err := a.st.load(id)
	if err != nil {
		t.Fatal(err)
	}
	label, _ := a.rebindRoleBinding(team.role("W1"))
	eq(t, label, "resumable", "前置：不看收起记录就像能接回")
	eq(t, a.rebindSuggested(team), false, "菜单")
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
