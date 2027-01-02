package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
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
	// 本组这一条的旧进程迟迟不退：重派进程有界等待后退出，记录留着。
	rel, ok := queuedState(t).tryWaiter(recoverWaiterKey(id, queuedReq, first.Generation))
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
	eq(t, sent, before+1, "送进 W1 恰好一次："+out)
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
	eq(t, hasRecord(t, id), false, "列一次后删")
	eq(t, queuedRow(t, id).Delivery, "NOT_SENT", "台账仍是未送达")
	_, out = e.runWith(&spawns, "rebind", "--team", id)
	hasNot(t, out, "超过 24 小时", "不再列")
}

// 自动补投放弃时给得出可照做的命令：消息用 --resend，[TEAM_UPDATE] 用 init。
func TestQueuedGiveUpNamesCommand(t *testing.T) {
	for name, up := range map[string]func(t *testing.T) (*tenv, string, string){
		"消息": func(t *testing.T) (*tenv, string, string) {
			e, id, _, _ := queuedUp(t)
			return e, id, "send --team " + id + " --resend " + queuedReq
		},
		"TEAM_UPDATE": func(t *testing.T) (*tenv, string, string) {
			e, id, _, _ := teamUpdateUp(t)
			return e, id, "init --team " + id
		},
	} {
		for path, late := range map[string]time.Duration{"接回时启动失败": 0, "接回时超过 24 小时": 25 * time.Hour, "首次派生启动失败": 0} {
			t.Run(name+"/"+path, func(t *testing.T) {
				e, id, command := up(t)
				swap(t, &waitNow, func() time.Time { return time.Now().Add(late) })
				var buf syncBuf
				a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore()}
				a.useRuntime("rex")
				a.spawn = func(string, []string) error { return errors.New("no fork") }
				why := "启动失败"
				if late > 0 {
					why = "超过 24 小时"
				}
				if path != "首次派生启动失败" {
					a.redispatchQueued(id)
				} else if team, err := a.st.load(id); err != nil {
					t.Fatal(err)
				} else if name == "TEAM_UPDATE" {
					a.spawnTeamUpdateRetry(team)
				} else {
					m := queuedRow(t, id)
					m.waitable = true
					a.spawnResend(team, "O1", &m, false, func() {})
				}
				has(t, buf.String(), why, "说清原因")
				has(t, buf.String(), command, "给出命令")
			})
		}
	}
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
	// 手传的普通 --background 不取得接续资格，也不动记录。
	ok, out = e.runWith(&none, "send", "--team", id, "--resend", queuedReq, "--wait-idle", "1s", "--from", "O1", "--background")
	eq(t, ok, false, out)
	eq(t, hasRecord(t, id), true, "不读记录")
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
	frozen := Ident{TerminalID: "1", PaneID: "b", Kind: "claude", Session: "s"}
	r := queuedRecord{TeamID: "task_a", TeamRev: 3, Members: map[string]*Ident{"W1": &frozen}}
	r.stamp()
	eq(t, a.saveQueued(&r), nil, "写")
	older := r
	eq(t, a.saveQueued(&r), nil, "换代")
	a.dropQueued(older)
	_, ok := a.readQueued("task_a", "")
	eq(t, ok, true, "旧代次清不掉新记录")

	team := &Team{TeamRev: 3, Roles: map[string]*Role{"O1": {Inited: true}, "W1": {Inited: true, TeamUpdate: true, Identity: identCopy(&frozen)}}}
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

// teamUpdateUp 让一次 TEAM_UPDATE 后台投递跨过一次重启，返回接回后重派的参数。
func teamUpdateUp(t *testing.T) (e *tenv, id, w1 string, again []string) {
	t.Helper()
	old := recoverWait
	recoverWait = 100 * time.Millisecond
	t.Cleanup(func() { recoverWait = old })
	e, id = rexUpInit(t)
	t.Setenv("REX_BLOCK", "")
	w1 = rexPane(e, id, "W1")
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
	lockHeldAtRegister(t, a, "team-update-"+id)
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
	redo := e.rebindAfterRestart(id)
	if len(redo) != 1 || redo[0][0] != "init" || !slices.Equal(redo[0], waiter) {
		t.Fatalf("应按原参数重派 init：%v %v", waiter, redo)
	}
	return e, id, w1, redo[0]
}

// 等待超时时最后看一眼：收件人空出来了、只换了终端或接回做到一半，记录留给下次接回；仍在忙或换了会话就清掉。
// 补投与 [TEAM_UPDATE] 两条等待都接上。
func TestQueuedTimeoutLastLook(t *testing.T) {
	for _, update := range []bool{false, true} {
		for now, keep := range map[string]bool{"仍在忙": false, "刚空出来": true, "只换了终端": true, "会话换了": false, "接回做到一半": true,
			"都换了终端且一方缺会话号": true, "收件人换会话而发件人只换终端": false} {
			// 后一种要两个成员参与，[TEAM_UPDATE] 这里只有 W1 待投。
			if update && now == "收件人换会话而发件人只换终端" {
				continue
			}
			t.Run(fmt.Sprintf("TEAM_UPDATE=%v/%s", update, now), func(t *testing.T) {
				var e *tenv
				var id, w1, req string
				var waiter []string
				if update {
					e, id, w1, waiter = teamUpdateUp(t)
				} else {
					e, id, w1, waiter = queuedUp(t)
					req = queuedReq
				}
				e.rexDraft(w1)
				// 派出的参数是 --wait-idle 30m：用假时钟走完。
				var skipped time.Duration
				swap(t, &waitNow, func() time.Time { return time.Now().Add(skipped) })
				swap(t, &waitSleep, func(time.Duration) { skipped += 10 * time.Minute })
				looked := 0
				swap(t, &restHook, func(stage string) {
					if stage != "last-look" {
						return
					}
					looked++
					switch now {
					case "刚空出来":
						e.rexDraft("")
					case "只换了终端":
						e.rexRestartPids()
					case "会话换了":
						e.rexRestartPids()
						e.rexSetAgent(w1, "other-session")
					case "都换了终端且一方缺会话号":
						e.rexRestartPids()
						// [TEAM_UPDATE] 只有收件人参与，缺号落在它身上。
						member := "O1"
						if update {
							member = "W1"
						}
						e.rexSetAgent(rexPane(e, id, member), "")
					case "收件人换会话而发件人只换终端":
						e.rexRestartPid(rexPane(e, id, "O1"))
						e.rexSetAgent(w1, "other-session")
					case "接回做到一半":
						a := queuedState(t)
						team, err := a.st.load(id)
						eq(t, err, nil, "读编组")
						team.setPending("W1", "rex_resume", "UNKNOWN")
						eq(t, a.save(team), nil, "存")
					}
				})
				before := e.rexCount("paste-block " + w1)
				var none [][]string
				_, out := e.runWith(&none, waiter...)
				eq(t, looked, 1, "看一眼："+out)
				eq(t, e.rexCount("paste-block "+w1), before, "不在这里投："+out)
				_, kept := queuedState(t).readQueued(id, req)
				eq(t, kept, keep, "记录去留："+out)
			})
		}
	}
}

// switchBack 记下“换会话又换回”两步已提交的重绑。
func (e *tenv) switchBack(id, member string) {
	e.rexTeamEdit(id, func(m map[string]any) {
		w := m["roles"].(map[string]any)[member].(map[string]any)
		ident := w["identity"].(map[string]any)
		other := maps.Clone(ident)
		other["session"] = "other-" + member
		rec := func(old, next any) map[string]any {
			return map[string]any{"op_id": "1", "at": nowStamp(), "result": "committed", "steps": []any{
				map[string]any{"role": member, "pane": w["pane"], "name": w["name"], "rename": false, "old": old, "new": next}}}
		}
		records, _ := m["rebinds"].([]any)
		m["rebinds"] = append(records, rec(ident, other), rec(other, ident))
	})
}

// TEAM_UPDATE 只接续原来那一批；排队时、等待中变了都不投。
func TestQueuedTeamUpdateRedispatch(t *testing.T) {
	newBatch := func(e *tenv, id string) {
		e.rexTeamEdit(id, func(m map[string]any) { m["team_rev"] = m["team_rev"].(float64) + 1 })
	}
	added := func(e *tenv, id string) {
		e.rexTeamEdit(id, func(m map[string]any) {
			m["roles"].(map[string]any)["O1"].(map[string]any)["team_update_pending"] = true
		})
	}
	switched := func(e *tenv, id string) { e.switchBack(id, "W1") }
	uninited := func(e *tenv, id string) {
		e.rexTeamEdit(id, func(m map[string]any) {
			m["roles"].(map[string]any)["W1"].(map[string]any)["inited"] = false
		})
	}
	newRecord := func(e *tenv, id string) {
		r, _ := queuedState(e.t).readQueued(id, "")
		queuedState(e.t).saveQueued(&r)
	}
	for name, c := range map[string]struct {
		before, during, atGate func(e *tenv, id string)
		delivered              bool
	}{
		"原样":        {delivered: true},
		"换过成员":      {before: newBatch},
		"加了人":       {before: added},
		"换会话又换回":    {before: switched},
		"等待中换批":     {during: newBatch},
		"等待中加人":     {during: added},
		"等待中换会话":    {during: switched},
		"等待中要重新初始化": {during: uninited},
		"输入前记录换代":   {atGate: newRecord},
		"状态读不出": {before: func(e *tenv, id string) {
			os.WriteFile(queuedState(e.t).st.file(id), []byte("{"), 0o600)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			e, id, w1, again := teamUpdateUp(t)
			if c.before != nil {
				c.before(e, id)
			}
			old := restHook
			restHook = func(stage string) {
				if stage == "update-waited" && c.during != nil {
					c.during(e, id)
				}
				if stage == "update-gate" && c.atGate != nil {
					c.atGate(e, id)
				}
			}
			t.Cleanup(func() { restHook = old })
			before := e.rexCount("paste-block " + w1)
			var none [][]string
			ok, out := e.runWith(&none, again...)
			want := before
			if c.delivered {
				want++
			}
			eq(t, e.rexCount("paste-block "+w1), want, out)
			if c.delivered {
				eq(t, ok, true, out)
				_, kept := queuedState(t).readQueued(id, "")
				eq(t, kept, false, "投完清记录")
			}
		})
	}
}

// 等待期间任何一项变了，都在尝试锁内、输入之前拦下。
func TestQueuedRefusedBeforeInput(t *testing.T) {
	for name, c := range map[string]struct {
		change func(t *testing.T, e *tenv, id string)
		why    string
		kept   bool
		record func(r *queuedRecord) // 派出前改记录
	}{
		// 补投者不是作者时（Owner 代补），单看作者与收件人拦不住。
		"补投者换人": {func(*testing.T, *tenv, string) {}, "queued_identity_changed", false,
			func(r *queuedRecord) { r.ViaIdent.Session = "gone" }},
		"换会话又换回": {func(t *testing.T, e *tenv, id string) { e.switchBack(id, "W1") }, "queued_identity_changed", false, nil},
		"补投者换了会话": {func(t *testing.T, e *tenv, id string) {
			e.rexTeamEdit(id, func(m map[string]any) {
				m["roles"].(map[string]any)["O1"].(map[string]any)["identity"].(map[string]any)["session"] = "other-o1"
			})
		}, "queued_identity_changed", false, nil},
		"正文换了": {func(t *testing.T, e *tenv, id string) {
			os.WriteFile(queuedRow(t, id).File, []byte("另一条\n"), 0o600)
		}, "queued_message_changed", false, nil},
		"记录换代": {func(t *testing.T, e *tenv, id string) {
			r, _ := queuedState(t).readQueued(id, queuedReq)
			queuedState(t).saveQueued(&r)
		}, "queued_superseded", true, nil},
		"过了截止": {func(t *testing.T, e *tenv, id string) {
			old := waitNow
			// 重派时还在期限内；输入前只剩不到 30 秒就当过期。
			waitNow = func() time.Time { return old().Add(45 * time.Second) }
			t.Cleanup(func() { waitNow = old })
		}, "queued_expired", true, nil},
		"接回做到一半": {func(t *testing.T, e *tenv, id string) {
			a := queuedState(t)
			team, err := a.st.load(id)
			if err != nil {
				t.Fatal(err)
			}
			team.setPending("W1", "rex_resume", "UNKNOWN")
			if err := a.st.save(team); err != nil {
				t.Fatal(err)
			}
		}, "rebind_pending", true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			e, id, w1, waiter := queuedUp(t)
			e.serverStops(id, waiter)
			spawns := e.rebindAfterRestart(id)
			r, _ := queuedState(t).readQueued(id, queuedReq)
			r.Until = waitNow().Add(time.Minute).UTC().Format(time.RFC3339)
			if c.record != nil {
				c.record(&r)
			}
			eq(t, queuedState(t).saveQueued(&r), nil, "临近截止")
			spawns[0][len(spawns[0])-1] = r.Generation
			old := restHook
			restHook = func(stage string) {
				if stage == "redeliver-gate" {
					c.change(t, e, id)
				}
			}
			t.Cleanup(func() { restHook = old })
			before := e.rexCount("paste-block " + w1)
			var none [][]string
			ok, out := e.runWith(&none, spawns[0]...)
			eq(t, ok, false, out)
			has(t, out, c.why, "原因")
			eq(t, e.rexCount("paste-block "+w1), before, "零输入")
			eq(t, queuedRow(t, id).Delivery, "NOT_SENT", "仍未投递")
			eq(t, hasRecord(t, id), c.kept, "记录去留："+out)
		})
	}
}

// 请求号重新分到、任务清掉、编组解散，旧记录都作废。
func TestQueuedRecordVoided(t *testing.T) {
	for name, act := range map[string]func(t *testing.T, e *tenv, id, sub string){
		"同号重用": func(t *testing.T, e *tenv, id, sub string) {
			eq(t, os.RemoveAll(sub), nil, "清掉任务目录")
			body := filepath.Join(e.root, "draft.md")
			ok, out := e.run("send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "另一条", "--file", body, "--reply", "async")
			eq(t, ok, true, out)
		},
		"down": func(t *testing.T, e *tenv, id, sub string) { e.run("down", "--team", id, "--yes") },
	} {
		t.Run(name, func(t *testing.T) {
			e, id, _, _ := queuedUp(t)
			team, err := queuedState(t).st.load(id)
			if err != nil {
				t.Fatal(err)
			}
			act(t, e, id, filepath.Join(team.TaskDir, "op_x"))
			eq(t, hasRecord(t, id), false, "旧记录作废")
		})
	}
}

// 同号的另一组占着等待锁时照样登记并派进程；已有记录不换代。
func TestQueuedRecordedWhileWaiterLockHeld(t *testing.T) {
	e, id := rexUpInit(t)
	t.Setenv("REX_BLOCK", "")
	rel, ok := queuedState(t).tryWaiter("resend-" + queuedReq)
	eq(t, ok, true, "占锁")
	defer rel()
	body := filepath.Join(e.root, "draft.md")
	os.WriteFile(body, []byte("正文\n"), 0o644)
	e.rexDraft(rexPane(e, id, "W1"))
	var spawns [][]string
	e.runWith(&spawns, "send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单：x", "--file", body, "--reply", "async")
	eq(t, len(spawns), 1, "占着锁照样派生，让它自己等")
	first, ok := queuedState(t).readQueued(id, queuedReq)
	eq(t, ok, true, "记录在")
	again := first
	eq(t, queuedState(t).register(&again, true), nil, "再登记")
	eq(t, again.Generation, first.Generation, "占锁时不换代")
}

// 等待锁里记着持有者的编组号：续送进程持锁时写本组的，取到和放开时都清掉。
// 锁被别组占着时，本组排队记录加这一代的续送锁也能作证。
func TestResendWaiterOwner(t *testing.T) {
	e, id, _, waiter := queuedUp(t)
	a := queuedState(t)
	path := a.waiterLockPath("resend-" + queuedReq)
	content := func() string {
		b, _ := os.ReadFile(path)
		return string(b)
	}
	q, ok := a.readQueued(id, queuedReq)
	eq(t, ok, true, "记录在")

	other := holdResend(t, a, queuedReq, "task_other")
	eq(t, a.resendHeld(id, queuedReq), false, "别组占锁")
	own, ok := a.tryWaiter(recoverWaiterKey(id, queuedReq, q.Generation))
	eq(t, ok, true, "取续送锁")
	eq(t, a.resendHeld(id, queuedReq), true, "自己的进程排在别组后面")
	own()
	other()

	rel, ok := a.tryWaiter("resend-" + queuedReq)
	eq(t, ok, true, "取锁")
	eq(t, content(), "", "取到时清掉上一个持有者留下的")
	a.markWaiter(queuedReq, id)
	rel()
	eq(t, content(), "", "放开时清掉")

	owner := ""
	swap(t, &restHook, func(stage string) {
		if stage == "auto-resend-read" {
			owner = content()
		}
	})
	var none [][]string
	ok, out := e.runWith(&none, waiter...)
	eq(t, ok, true, out)
	eq(t, owner, id, "续送进程写下本组编组号")
}

// 写与删在同一把短锁里：锁被占着时删不动。
func TestQueuedDropWaitsForLock(t *testing.T) {
	a := &app{st: store{dir: t.TempDir()}}
	r := queuedRecord{TeamID: "task_a", Members: map[string]*Ident{"W1": {PaneID: "b", TerminalID: "1", Kind: "claude"}}}
	r.stamp()
	eq(t, a.saveQueued(&r), nil, "写")
	unlock, err := a.lockQueued("task_a")
	eq(t, err, nil, "取锁")
	// 等删除方确实撞上了锁，再在锁内换代。
	contended := make(chan struct{}, 1)
	swap(t, &restHook, func(stage string) {
		if stage == "queued-busy" {
			contended <- struct{}{}
		}
	})
	done := make(chan struct{})
	go func(old queuedRecord) { a.dropQueued(old); close(done) }(r)
	select {
	case <-done:
		t.Fatal("锁内不应删除")
	case <-contended:
	}
	newer := r
	eq(t, a.saveQueued(&newer), nil, "锁内换代")
	unlock()
	<-done
	_, ok := a.readQueued("task_a", "")
	eq(t, ok, true, "新登记留着")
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

// 批量接回在确认之前不重派已经接回的编组：取消与拒绝时零派生、记录原样。
func TestRebindAllRedispatchesSettledOnlyAfterConsent(t *testing.T) {
	e, id, _, waiter := queuedUp(t)
	other := rexSecondTeam(t, e, id)
	e.serverStops(id, waiter)
	e.rexRestartPids()
	var spawns [][]string
	run := func(in string, args ...string) {
		t.Helper()
		a := e.spawnApp(&spawns)
		a.useRuntime("rex")
		a.in = bufio.NewReader(strings.NewReader(in))
		a.dispatch(append([]string{"rebind", "--all"}, args...))
	}
	run("", "--yes") // 两组都接回；派生被打桩，记录留着
	e.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == rexPane(e, other, "W1") {
				b.Pid += 1000
			}
		}
	})
	record, ok := queuedState(t).readQueued(id, queuedReq)
	eq(t, ok, true, "接回后记录还在")
	spawns = nil
	withTTY(t, false)
	run("y\n")
	eq(t, len(spawns), 0, "非交互拒绝")
	withTTY(t, true)
	run("n\n")
	run("")
	run("", "--preflight")
	eq(t, len(spawns), 0, "取消、输入结束、预检")
	kept, found := queuedState(t).readQueued(id, queuedReq)
	eq(t, found, true, "记录还在")
	eq(t, fmt.Sprintf("%+v", kept), fmt.Sprintf("%+v", record), "记录原样")
	run("y\n")
	eq(t, len(spawns), 1, "确认后派一次")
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
	// 原来那个迟迟才启动的进程和重派进程走同一条路。
	eq(t, slices.Equal(waiter, spawns[0]), true, "同一组参数")
	ok, out = e.runWith(&none, waiter...)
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
	lockHeldAtRegister(t, a, "resend-"+queuedReq)
	a.spawn = func(string, []string) error {
		eq(t, hasRecord(t, id), true, "派生之前已登记")
		return errors.New("no fork")
	}
	team, err := a.st.load(id)
	if err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(team.TaskDir, "op_x")
	os.MkdirAll(sub, 0o700)
	m := &message{Req: queuedReq, From: "O1", To: "W1", File: filepath.Join(sub, "O1-000.md"), Delivery: "NOT_SENT", waitable: true, Target: identCopy(team.role("W1").Identity)}
	os.WriteFile(m.File, []byte("x"), 0o600)
	if err := a.appendLedger(sub, *m); err != nil {
		t.Fatal(err)
	}
	eq(t, a.spawnResend(team, "O1", m, false, func() {}), false, "算没派成")
	eq(t, hasRecord(t, id), false, "删掉记录")
	has(t, buf.String(), "no fork", "提示原因")

	// 锁被别的进程占着时登记的记录可能正被它用着：派生失败不删。
	swap(t, &restHook, func(string) {})
	rel, ok := queuedState(t).tryWaiter("resend-" + queuedReq)
	eq(t, ok, true, "别的进程占锁")
	defer rel()
	a.spawn = func(string, []string) error { return errors.New("no fork") }
	eq(t, a.spawnResend(team, "O1", m, false, func() {}), false, "算没派成")
	eq(t, hasRecord(t, id), true, "记录保留")
}

// 已有记录读不动时两个派生入口都不派：不带记录派出去会绕开代次与截止。
func TestQueuedRegisterUnreadableSpawnsNothing(t *testing.T) {
	for _, c := range []struct {
		name           string
		update, ledger bool
	}{{name: "消息记录"}, {name: "通知记录", update: true}, {name: "消息台账读不全", ledger: true}} {
		t.Run(c.name, func(t *testing.T) {
			update := c.update
			var e *tenv
			var id, lock string
			if update {
				e, id, _, _ = teamUpdateUp(t)
				lock = "team-update-" + id
			} else {
				e, id, _, _ = queuedUp(t)
				lock = "resend-" + queuedReq
			}
			var buf syncBuf
			a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore()}
			a.useRuntime("rex")
			spawned := 0
			a.spawn = func(string, []string) error { spawned++; return nil }
			team, err := a.st.load(id)
			eq(t, err, nil, "读编组")
			path := a.queuedPath(id, map[bool]string{false: queuedReq}[update])
			before, err := os.ReadFile(path)
			eq(t, err, nil, "已有记录")
			if c.ledger {
				swap(t, &readLedgerBytes, func(r io.Reader) ([]byte, error) {
					b, _ := io.ReadAll(r)
					return b, syscall.EIO
				})
			} else {
				swap(t, &readRecord, func(string) ([]byte, error) { return nil, syscall.EIO })
			}
			var sent bool
			if update {
				sent = a.spawnTeamUpdateRetry(team)
			} else {
				m := queuedRow(t, id)
				m.waitable = true
				sent = a.spawnResend(team, "O1", &m, false, func() {})
			}
			eq(t, sent, false, buf.String())
			eq(t, spawned, 0, "没有派生")
			has(t, buf.String(), "读不出", "提示原因")
			after, _ := os.ReadFile(path)
			eq(t, string(after), string(before), "记录不动")
			rel, ok := a.tryWaiter(lock)
			eq(t, ok, true, "等待锁已放开")
			if ok {
				rel()
			}
		})
	}
}

// 缺任一必需字段就按残缺处理。
func TestQueuedDamagedRecord(t *testing.T) {
	ident := &Ident{PaneID: "p", TerminalID: "t", Kind: "claude"}
	message := queuedRecord{Generation: "g", TeamID: "task_x", Req: queuedReq, Via: "O1", From: "O1", To: "W1",
		Origin: messageOrigin{At: "a", From: "O1", To: "W1", Body: "b"}, Target: ident, ViaIdent: ident, Until: "2030-01-01T00:00:00Z"}
	update := queuedRecord{Generation: "g", TeamID: "task_x", Members: map[string]*Ident{"W1": ident}, Until: "2030-01-01T00:00:00Z"}
	eq(t, message.whole() && update.whole(), true, "完整记录")
	for name, cut := range map[string]func(*queuedRecord){
		"代次": func(r *queuedRecord) { r.Generation = "" }, "编组": func(r *queuedRecord) { r.TeamID = "" },
		"请求号": func(r *queuedRecord) { r.Req = "" }, "截止": func(r *queuedRecord) { r.Until = "x" },
		"补投者": func(r *queuedRecord) { r.Via = "" }, "来源": func(r *queuedRecord) { r.Origin.Body = "" },
		"收件人身份": func(r *queuedRecord) { r.Target = nil }, "补投者身份": func(r *queuedRecord) { r.ViaIdent = &Ident{} },
	} {
		r := message
		cut(&r)
		eq(t, r.whole(), false, name)
	}
	update.Members = nil
	eq(t, update.whole(), false, "通知缺成员")
	path := filepath.Join(t.TempDir(), "r.json")
	os.WriteFile(path, []byte(`{"generation":"g","team_id":"task_x","req":"op_x/O1-000"}`), 0o600)
	_, err := readQueuedFile(path)
	eq(t, err, errQueuedDamaged, "读出来就是残缺")
}

// 作者、代投者真正停用（rebind --retire）后都不再送。
func TestQueuedRetiredMember(t *testing.T) {
	for name, c := range map[string]struct{ from, via string }{
		"作者退役":  {"A1", "O1"},
		"代投者退役": {"O1", "A1"},
	} {
		t.Run(name, func(t *testing.T) {
			e, id := rexUpInit(t)
			old := recoverWait
			recoverWait = 100 * time.Millisecond
			t.Cleanup(func() { recoverWait = old })
			t.Setenv("REX_BLOCK", "")
			w1 := rexPane(e, id, "W1")
			body := filepath.Join(e.root, "draft.md")
			os.WriteFile(body, []byte("正文\n"), 0o644)
			e.rexDraft(w1)
			var waiters, none [][]string
			e.runWith(&waiters, "send", "--team", id, "--from", c.from, "--task", "op_x", "--to", "W1", "--title", "x", "--file", body, "--reply", "async")
			e.rexDraft("")
			req := "op_x/" + c.from + "-000"
			a := queuedState(t)
			r, ok := a.readQueued(id, req)
			eq(t, ok && len(waiters) == 1, true, "登记")
			team, err := a.st.load(id)
			if err != nil {
				t.Fatal(err)
			}
			r.Via, r.ViaIdent = c.via, identCopy(team.role(c.via).Identity)
			eq(t, a.saveQueued(&r), nil, "改补投者")
			waiters[0][len(waiters[0])-1] = r.Generation
			e.memberExits(id)
			e.rexRestart()
			e.rexRestartPids()
			var redo [][]string
			ok, out := e.runWith(&redo, "rebind", "--team", id, "--confirm-anchor", "pid:5001100", "--retire", "A1")
			eq(t, ok, true, out)
			before := e.rexCount("paste-block " + w1)
			_, out = e.runWith(&none, waiters[0]...)
			eq(t, e.rexCount("paste-block "+w1), before, out)
			_, kept := a.readQueued(id, req)
			eq(t, kept, false, "记录清掉："+out)
		})
	}
}

// 停止信号之后零派生：核对记录期间收到的也不派。
func TestQueuedRedispatchStops(t *testing.T) {
	e, id, w1, waiter := queuedUp(t)
	e.rexDraft(w1)
	var second [][]string
	e.runWith(&second, "send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单：y", "--file", filepath.Join(e.root, "draft.md"), "--reply", "async")
	e.rexDraft("")
	eq(t, len(second), 1, "第二条也排队")
	e.serverStops(id, waiter)
	e.rebindAfterRestart(id)
	var spawns [][]string
	a := e.spawnApp(&spawns)
	a.useRuntime("rex")
	// 停止信号在核对记录期间到达（读时钟判截止时）。
	now := waitNow
	waitNow = func() time.Time { a.stop.Store(true); return now() }
	t.Cleanup(func() { waitNow = now })
	a.redispatchQueued(id)
	eq(t, len(spawns), 0, "核对期间停止，零派生")
	a.redispatchQueued(id)
	eq(t, len(spawns), 0, "已停止时入口即返回")
}

// lockHeldAtRegister：写记录那一刻等待锁须仍被本进程持着，旧一代进程插不进来。
func lockHeldAtRegister(t *testing.T, a *app, key string) {
	t.Helper()
	swap(t, &restHook, func(stage string) {
		if stage != "queued-register" {
			return
		}
		if rel, ok := a.tryWaiterFor(key, 0); ok {
			rel()
			t.Error("登记时等待锁已放开：" + key)
		}
	})
}

// 正在投的（尝试锁还持着）不删记录也不另派；没人持锁的遗留在途照旧清掉转人工。
func TestQueuedInFlightKept(t *testing.T) {
	e, id, _, waiter := queuedUp(t)
	e.serverStops(id, waiter)
	e.rebindAfterRestart(id)
	a := queuedState(t)
	team, err := a.st.load(id)
	if err != nil {
		t.Fatal(err)
	}
	m := queuedRow(t, id)
	m.Delivery, m.Note = "UNKNOWN", "in-flight"
	eq(t, (&app{}).appendLedger(filepath.Join(team.TaskDir, "op_x"), m), nil, "在途")
	release, ok := a.lockAttempt(team, queuedReq, 0)
	eq(t, ok, true, "占尝试锁")
	var spawns [][]string
	e.runWith(&spawns, "rebind", "--team", id)
	eq(t, len(spawns), 0, "正在投不另派")
	eq(t, hasRecord(t, id), true, "记录留着")
	release()
	e.runWith(&spawns, "rebind", "--team", id)
	eq(t, len(spawns), 0, "遗留在途不派")
	eq(t, hasRecord(t, id), false, "清记录")
}

// 别的编组的同号请求占着等待锁时接着等，放锁后送达且只送一次；本组这条已有进程、记录换代、停止或过期则退出。
func TestQueuedSameNumberWaits(t *testing.T) {
	for name, c := range map[string]struct {
		ownBusy   bool
		whileBusy func(t *testing.T, e *tenv, id string, release func())
		delivered bool
	}{
		"别组放锁后送达": {whileBusy: func(_ *testing.T, _ *tenv, _ string, release func()) { release() }, delivered: true},
		"本组已有进程":  {ownBusy: true},
		"等待中记录换代": {whileBusy: func(t *testing.T, e *tenv, id string, _ func()) {
			r, _ := queuedState(t).readQueued(id, queuedReq)
			queuedState(t).saveQueued(&r)
		}},
		"等满本次期限": {whileBusy: func(t *testing.T, _ *tenv, _ string, _ func()) {
			old := waitNow
			swap(t, &waitNow, func() time.Time { return old().Add(31 * time.Minute) })
		}},
		"等待中过了截止": {whileBusy: func(t *testing.T, e *tenv, id string, _ func()) {
			old := waitNow
			swap(t, &waitNow, func() time.Time { return old().Add(25 * time.Hour) })
		}},
	} {
		t.Run(name, func(t *testing.T) {
			e, id, w1, waiter := queuedUp(t)
			swap(t, &waiterPoll, time.Millisecond)
			other, ok := queuedState(t).tryWaiter("resend-" + queuedReq)
			eq(t, ok, true, "别组占锁")
			held := true
			release := func() {
				if held {
					held = false
					other()
				}
			}
			defer release()
			if c.ownBusy {
				r, _ := queuedState(t).readQueued(id, queuedReq)
				own, ok := queuedState(t).tryWaiter(recoverWaiterKey(id, queuedReq, r.Generation))
				eq(t, ok, true, "本组占锁")
				defer own()
			}
			polls := 0
			swap(t, &restHook, func(stage string) {
				if stage != "waiter-busy" {
					return
				}
				if polls++; polls == 3 {
					c.whileBusy(t, e, id, release)
				}
				if polls > 200 {
					release() // 改坏时别一直等下去
				}
			})
			before := e.rexCount("paste-block " + w1)
			var none [][]string
			_, out := e.runWith(&none, waiter...)
			want := before
			if c.delivered {
				want++
			}
			eq(t, e.rexCount("paste-block "+w1), want, out)
			eq(t, held, !c.delivered, "没等到放锁就退出的，别组仍持锁")
			eq(t, hasRecord(t, id), !c.delivered, "送达才清记录")
			if c.ownBusy {
				eq(t, polls, 0, "本组重复不进轮询")
			}
		})
	}
}

// 停止信号让等锁的进程退出。
func TestQueuedAwaitWaiterStops(t *testing.T) {
	a := &app{st: store{dir: t.TempDir()}}
	rel, ok := a.tryWaiter("k")
	eq(t, ok, true, "占锁")
	defer rel()
	swap(t, &waiterPoll, time.Millisecond)
	n := 0
	swap(t, &restHook, func(string) {
		if n++; n == 2 {
			a.stop.Store(true)
		}
	})
	_, ok = a.awaitWaiter("k", waitNow().Add(time.Second), func() bool { return true })
	eq(t, ok, false, "没取到")
	eq(t, n, 2, "收到信号即退出")
}

// 放锁和停止、到期、换代同时发生：取到了也要放掉。
func TestQueuedAwaitWaiterRechecksAfterLock(t *testing.T) {
	for _, name := range []string{"收到停止", "过了期限", "记录失效"} {
		t.Run(name, func(t *testing.T) {
			a := &app{st: store{dir: t.TempDir()}}
			other, ok := a.tryWaiter("k")
			eq(t, ok, true, "占锁")
			swap(t, &waiterPoll, time.Millisecond)
			calls := 0
			_, ok = a.awaitWaiter("k", waitNow().Add(time.Minute), func() bool {
				if calls++; calls > 1 {
					return name != "记录失效"
				}
				// 本轮照常放行，下一轮就能取到锁。
				other()
				switch name {
				case "收到停止":
					a.stop.Store(true)
				case "过了期限":
					old := waitNow
					swap(t, &waitNow, func() time.Time { return old().Add(time.Hour) })
				}
				return true
			})
			eq(t, ok, false, "取到后复核")
			rel, ok := a.tryWaiter("k")
			eq(t, ok, true, "锁已放掉")
			rel()
		})
	}
}

// 旧代还持着共享锁和它自己那把时换代：新代照样排队，放锁后送达且只送一次。
func TestQueuedNewGenerationOutlivesOld(t *testing.T) {
	e, id, w1, waiter := queuedUp(t)
	swap(t, &waiterPoll, time.Millisecond)
	swap(t, &recoverWait, 10*time.Millisecond)
	a := queuedState(t)
	r, ok := a.readQueued(id, queuedReq)
	eq(t, ok, true, "旧代记录")
	oldOwn, ok := a.tryWaiter(recoverWaiterKey(id, queuedReq, r.Generation))
	eq(t, ok, true, "旧代本组锁")
	oldShared, ok := a.tryWaiter("resend-" + queuedReq)
	eq(t, ok, true, "旧代共享锁")
	eq(t, a.saveQueued(&r), nil, "换代")
	waiter = append(slices.Clone(waiter[:len(waiter)-1]), r.Generation)
	polls := 0
	swap(t, &restHook, func(stage string) {
		if stage == "waiter-busy" {
			if polls++; polls == 3 {
				oldShared()
				oldOwn()
			}
		}
	})
	before := e.rexCount("paste-block " + w1)
	var none [][]string
	ok, out := e.runWith(&none, waiter...)
	eq(t, ok, true, out)
	eq(t, e.rexCount("paste-block "+w1), before+1, out)
}

// 拿到锁、还没开始等收件人就到时：不投，记录留给下次接回。
func TestQueuedNoTimeLeftKeepsRecord(t *testing.T) {
	e, id, w1, waiter := queuedUp(t)
	swap(t, &restHook, func(stage string) {
		if stage == "recover-ready" {
			old := waitNow
			swap(t, &waitNow, func() time.Time { return old().Add(31 * time.Minute) })
		}
	})
	before := e.rexCount("paste-block " + w1)
	var none [][]string
	ok, out := e.runWith(&none, waiter...)
	eq(t, ok, true, out)
	eq(t, e.rexCount("paste-block "+w1), before, "零输入")
	eq(t, hasRecord(t, id), true, "记录留着")
}

// 还没开始等收件人就到时或被停：记录留下，收起的成员也不唤醒；开始等过再到时的照旧删。
func TestQueuedDeadlineBeforeRecipient(t *testing.T) {
	for name, c := range map[string]struct {
		rest, stop, late, waited bool
	}{
		"读台账时到时":   {late: true},
		"收起成员时到时":  {rest: true, late: true},
		"收起成员时被停":  {rest: true, stop: true},
		"等过收件人后超时": {waited: true},
	} {
		t.Run(name, func(t *testing.T) {
			e, id, w1, waiter := queuedUp(t)
			if c.rest {
				st := queuedState(t).st
				team, err := st.load(id)
				eq(t, err, nil, "读编组")
				team.role("W1").Rest = &Rest{Phase: restRested, OpID: "op-rest", At: waitNow().UTC().Format(time.RFC3339)}
				eq(t, st.save(team), nil, "标成收起")
			}
			if c.waited {
				e.rexDraft(w1)
				waiter = slices.Clone(waiter)
				waiter[slices.Index(waiter, "--wait-idle")+1] = "1s"
			}
			var buf syncBuf
			a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore()}
			a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
			defer a.unlockAll()
			swap(t, &restHook, func(stage string) {
				if stage != "auto-resend-read" {
					return
				}
				if c.stop {
					a.stop.Store(true)
				}
				if c.late {
					old := waitNow
					swap(t, &waitNow, func() time.Time { return old().Add(31 * time.Minute) })
				}
			})
			before := e.rexCount("paste-block " + w1)
			a.dispatch(waiter)
			out := buf.String()
			eq(t, e.rexCount("paste-block "+w1), before, "零输入")
			if c.rest {
				eq(t, strings.Contains(out, "未能恢复"), false, "没有尝试唤醒："+out)
				team, err := queuedState(t).st.load(id)
				eq(t, err, nil, "读编组")
				eq(t, team.role("W1").Rest != nil && team.role("W1").Rest.Phase == restRested, true, "没有唤醒："+out)
			}
			eq(t, hasRecord(t, id), !c.waited, out)
		})
	}
}

// 换批时旧一代的等待者还持着锁：新一代照样派出，放锁后送达且只送一次；占锁时派生失败不删记录。
func TestQueuedNewBatchOutlivesOldUpdate(t *testing.T) {
	e, id, w1, _ := teamUpdateUp(t)
	swap(t, &recoverWait, 10*time.Millisecond)
	swap(t, &waiterPoll, time.Millisecond)
	a := queuedState(t)
	old, ok := a.readQueued(id, "")
	eq(t, ok, true, "上一批记录")
	oldOwn, ok := a.tryWaiter(recoverWaiterKey(id, "team-update", old.Generation))
	eq(t, ok, true, "旧代本组锁")
	oldShared, ok := a.tryWaiter("team-update-" + id)
	eq(t, ok, true, "旧代编组锁")
	e.rexTeamEdit(id, func(m map[string]any) { m["team_rev"] = m["team_rev"].(float64) + 1 })
	var spawns [][]string
	sender := e.spawnApp(&spawns)
	sender.useRuntime("rex")
	team, err := sender.st.load(id)
	eq(t, err, nil, "读编组")
	eq(t, sender.spawnTeamUpdateRetry(team), true, "占着锁照样派")
	eq(t, len(spawns), 1, "派一个")
	fresh, _ := a.readQueued(id, "")
	eq(t, fresh.Generation != old.Generation, true, "换代")

	sender.spawn = func(string, []string) error { return errors.New("no fork") }
	eq(t, sender.spawnTeamUpdateRetry(team), false, "没派成")
	kept, ok := a.readQueued(id, "")
	eq(t, ok && kept.Generation == fresh.Generation, true, "占锁时记录保留")

	polls := 0
	swap(t, &restHook, func(stage string) {
		if stage == "waiter-busy" {
			if polls++; polls == 3 {
				oldShared()
				oldOwn()
			}
		}
	})
	before := e.rexCount("paste-block " + w1)
	var none [][]string
	ran, out := e.runWith(&none, spawns[0]...)
	eq(t, ran, true, out)
	eq(t, e.rexCount("paste-block "+w1), before+1, out)
}

// TEAM_UPDATE 同一判断：没开始等收件人就到时或被停的保留记录，开始等过再到时的删。
func TestQueuedUpdateDeadlineBeforeRecipient(t *testing.T) {
	for name, c := range map[string]struct {
		hook             string
		held, stop, busy bool
	}{
		"一直取不到编组锁": {hook: "waiter-busy", held: true},
		"读编组时到时":   {hook: "update-read"},
		"读编组时被停":   {hook: "update-read", stop: true},
		"等过收件人后超时": {busy: true},
	} {
		t.Run(name, func(t *testing.T) {
			e, id, w1, again := teamUpdateUp(t)
			swap(t, &waiterPoll, time.Millisecond)
			if c.held {
				rel, ok := queuedState(t).tryWaiter("team-update-" + id)
				eq(t, ok, true, "占锁")
				defer rel()
			}
			if c.busy {
				e.rexDraft(w1)
				again = slices.Clone(again)
				again[slices.Index(again, "--wait-idle")+1] = "1s"
			}
			var buf syncBuf
			a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore()}
			a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
			defer a.unlockAll()
			swap(t, &restHook, func(stage string) {
				switch {
				case stage != c.hook:
				case c.stop:
					a.stop.Store(true)
				default:
					old := waitNow
					swap(t, &waitNow, func() time.Time { return old().Add(31 * time.Minute) })
				}
			})
			before := e.rexCount("paste-block " + w1)
			a.dispatch(again)
			eq(t, e.rexCount("paste-block "+w1), before, "零输入")
			_, kept := queuedState(t).readQueued(id, "")
			eq(t, kept, !c.busy, buf.String())
		})
	}
}

// 成员空闲了但编组锁被别的操作占着、或输入门内收到停止信号：零输入，记录与待投标记都留着。
func TestQueuedUpdateKeptWhenNotSubmitted(t *testing.T) {
	for name, c := range map[string]struct{ stop, foreground bool }{
		"取不到编组锁":     {},
		"提交前被停":      {stop: true},
		"前台 init 被停": {stop: true, foreground: true},
	} {
		t.Run(name, func(t *testing.T) {
			e, id, w1, again := teamUpdateUp(t)
			if c.foreground {
				again = []string{"init", "--team", id}
			}
			var spawns [][]string
			a := e.spawnApp(&spawns)
			defer a.unlockAll()
			holder := e.spawnApp(&spawns)
			holder.useRuntime("rex")
			defer holder.unlockAll()
			swap(t, &restHook, func(stage string) {
				switch {
				case c.stop && stage == "update-gate":
					a.stop.Store(true)
				case !c.stop && stage == "update-waited":
					eq(t, holder.lock("team-"+id, "other"), nil, "别的操作占锁")
				}
			})
			before := e.rexCount("paste-block " + w1)
			a.dispatch(again)
			eq(t, e.rexCount("paste-block "+w1), before, "零输入")
			_, kept := queuedState(t).readQueued(id, "")
			eq(t, kept, true, "记录保留")
			team, err := queuedState(t).st.load(id)
			eq(t, err, nil, "读编组")
			eq(t, team.role("W1").TeamUpdate, true, "待投标记保留")
			eq(t, team.Pending == nil, true, "没有遗留 pending")
			eq(t, len(spawns), 0, "停止后不另派")
		})
	}
}

// 旧一代在等收件人时换代：定期核对后让出编组等待锁，不动新记录。
func TestQueuedUpdateYieldsToNewGeneration(t *testing.T) {
	e, id, w1, again := teamUpdateUp(t)
	e.rexDraft(w1)
	var fresh string
	swap(t, &restHook, func(stage string) {
		if stage != "update-read" {
			return
		}
		r, _ := queuedState(t).readQueued(id, "")
		queuedState(t).saveQueued(&r)
		fresh = r.Generation
		// 每读一次时钟走 10 秒：很快到定期核对的点，改坏时也很快到期。
		now := waitNow()
		swap(t, &waitNow, func() time.Time { now = now.Add(10 * time.Second); return now })
	})
	var none [][]string
	_, out := e.runWith(&none, again...)
	has(t, out, "queued_superseded", "让出")
	cur, ok := queuedState(t).readQueued(id, "")
	eq(t, ok && cur.Generation == fresh, true, "新记录保留")
}

// 同一批在只换终端的重绑之后重跑 init：沿用首次排队的截止；换批才重新计时。
func TestQueuedUpdateKeepsDeadlineAcrossRebind(t *testing.T) {
	for name, c := range map[string]struct{ held, newBatch, late bool }{
		"占锁同批":   {held: true},
		"锁空闲同批":  {},
		"换批重新计时": {held: true, newBatch: true},
		"原截止已过":  {late: true},
	} {
		t.Run(name, func(t *testing.T) {
			e, id, w1, _ := teamUpdateUp(t)
			first, ok := queuedState(t).readQueued(id, "")
			eq(t, ok, true, "首次记录")
			now := first.deadline().Add(-time.Hour)
			if c.late {
				now = first.deadline().Add(time.Hour)
			}
			swap(t, &waitNow, func() time.Time { return now })
			if c.held {
				rel, ok := queuedState(t).tryWaiter("team-update-" + id)
				eq(t, ok, true, "占锁")
				defer rel()
			}
			if c.newBatch {
				e.rexTeamEdit(id, func(m map[string]any) { m["team_rev"] = m["team_rev"].(float64) + 1 })
			}
			e.rexDraft(w1)
			var spawns [][]string
			_, out := e.runWith(&spawns, "init", "--team", id)
			cur, ok := queuedState(t).readQueued(id, "")
			eq(t, ok, true, out)
			eq(t, len(spawns) == 0, c.late, "过了截止不派："+out)
			if c.newBatch {
				eq(t, cur.deadline().After(first.deadline()), true, "新批另计")
				return
			}
			eq(t, cur.Until, first.Until, "沿用首次截止")
			eq(t, cur.QueuedAt, first.QueuedAt, "沿用首次时间")
			eq(t, cur.Generation == first.Generation, c.held, "只有占锁时沿用原代")
		})
	}
}

// 进了输入门或还在等输入锁时被停：紧挨着提交再查，零粘贴、NOT_SENT、记录留着。
func TestQueuedStopBeforeSubmit(t *testing.T) {
	for name, locked := range map[string]bool{"进门后": false, "等输入锁时": true} {
		t.Run(name, func(t *testing.T) {
			e, id, w1, waiter := queuedUp(t)
			var buf syncBuf
			a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore()}
			a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
			defer a.unlockAll()
			if locked {
				team, err := queuedState(t).st.load(id)
				eq(t, err, nil, "读编组")
				holder := queuedState(t)
				holder.useRuntime("rex")
				taken, release := make(chan struct{}), make(chan struct{})
				// 等输入锁的一方撞上占用时才停并放锁，不靠固定时长猜。
				busy := sync.OnceFunc(func() { a.stop.Store(true); close(release) })
				swap(t, &restHook, func(stage string) {
					if stage == "input-busy" {
						busy()
					}
				})
				done := make(chan string, 1)
				go func() {
					done <- holder.withInputGate(*team.role("W1").Identity, func() { close(taken); <-release })
				}()
				<-taken
				defer func() {
					busy() // 没走到取锁也要放开
					eq(t, <-done, "", "占住输入锁")
				}()
			} else {
				swap(t, &restHook, func(stage string) {
					if stage == "redeliver-gate" {
						a.stop.Store(true)
					}
				})
			}
			before := e.rexCount("paste-block " + w1)
			a.dispatch(waiter)
			eq(t, a.stop.Load(), true, "已停止")
			eq(t, e.rexCount("paste-block "+w1), before, "零输入："+buf.String())
			eq(t, queuedRow(t, id).Delivery, "NOT_SENT", buf.String())
			eq(t, hasRecord(t, id), true, "记录留着")
		})
	}
}

// paneBlind 让宿主读不到 pane；gone 表示宿主是否确认它已经不在。
type paneBlind struct {
	runtime.Host
	gone bool
}

func (h paneBlind) Pane(string) (runtime.Pane, bool) { return runtime.Pane{}, false }
func (h paneBlind) PaneGone(string) bool             { return h.gone }

// agentBlind：pane 读得到，成员前 left 次观测不到。
type agentBlind struct {
	runtime.Host
	left *int
}

func (h agentBlind) Agent(target string) (runtime.Agent, bool) {
	if *h.left > 0 {
		*h.left--
		return runtime.Agent{}, false
	}
	return h.Host.Agent(target)
}

// 只有宿主确认 pane 不在才删记录，暂时读不到就留着。
func TestQueuedUnreadablePaneKeepsRecord(t *testing.T) {
	for name, gone := range map[string]bool{"确认不在": true, "暂时读不到": false} {
		t.Run(name, func(t *testing.T) {
			_, id, _, _ := queuedUp(t)
			a := queuedState(t)
			a.useRuntime("rex")
			a.rt = paneBlind{a.rt, gone}
			team, err := a.st.load(id)
			eq(t, err, nil, "读编组")
			q, ok := a.readQueued(id, queuedReq)
			eq(t, ok, true, "记录")
			a.settleResend(team, filepath.Join(team.TaskDir, "op_x"), q, waitNow().Add(time.Hour), true)
			eq(t, hasRecord(t, id), !gone, "记录去留")
		})
	}
}

// flakyRecipient：进入等待后收件人的第一次观测换成 bad 的结果。
func flakyRecipient(t *testing.T, a *app, team *Team, bad func(runtime.Agent, bool) (runtime.Agent, bool)) {
	host := a.rt
	addr := a.addr(team.role("W1"))
	armed := false
	swap(t, &restHook, func(stage string) {
		if stage == "recover-ready" {
			armed = true
		}
	})
	a.rt = flakyAgent{host, addr, &armed, bad}
}

type flakyAgent struct {
	runtime.Host
	target string
	armed  *bool
	bad    func(runtime.Agent, bool) (runtime.Agent, bool)
}

func (h flakyAgent) Agent(target string) (runtime.Agent, bool) {
	o, ok := h.Host.Agent(target)
	if *h.armed && target == h.target {
		*h.armed = false
		return h.bad(o, ok)
	}
	return o, ok
}

// 还有成员没初始化或 stale 时什么都不派：普通 init 会顺带初始化别人。用户重跑 init 时通知一起送。
func TestTeamUpdateRetryWithUnreadyMember(t *testing.T) {
	for name, field := range map[string]string{"未初始化": "inited", "stale": "stale"} {
		t.Run(name, func(t *testing.T) {
			e, id := rexUpInit(t)
			t.Setenv("REX_BLOCK", "")
			w1 := rexPane(e, id, "W1")
			e.rexTeamEdit(id, func(m map[string]any) {
				roles := m["roles"].(map[string]any)
				roles["W1"].(map[string]any)["team_update_pending"] = true
				roles["A1"].(map[string]any)[field] = field == "stale"
			})
			var buf syncBuf
			a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore()}
			a.useRuntime("rex")
			spawned := 0
			a.spawn = func(string, []string) error { spawned++; return nil }
			team, err := a.st.load(id)
			eq(t, err, nil, "读编组")
			before := e.rexCount("paste-block " + w1)
			inited := team.role("A1").Inited
			eq(t, a.spawnTeamUpdateRetry(team), false, "没有派")
			eq(t, spawned, 0, "零派生")
			eq(t, e.rexCount("paste-block "+w1), before, "零输入")
			has(t, buf.String(), "init --team "+id, "提示命令")
			_, recorded := a.readQueued(id, "")
			eq(t, recorded, false, "不登记")
			after, err := a.st.load(id)
			eq(t, err, nil, "读编组")
			eq(t, after.role("A1").Inited, inited, "另一成员不动")
			eq(t, after.role("W1").TeamUpdate, true, "待投标记还在")
			var none [][]string
			_, out := e.runWith(&none, "init", "--team", id)
			eq(t, e.rexCount("paste-block "+w1)-before, 1, "重跑 init 投一次："+out)
		})
	}
}

// 没有记录的自动补投只认派出时那一代：启动前或等待中编组换过，就不跑普通 init。
func TestTeamUpdateRetryChecksBatch(t *testing.T) {
	for _, rt := range []string{"herdr", "rex"} {
		for _, when := range []string{"没换代", "启动前加成员", "等待中加成员", "等待中只升代"} {
			t.Run(rt+"/"+when, func(t *testing.T) {
				var e *tenv
				var id string
				var busy, free func()
				var w1Inputs func() int
				a := &app{}
				if rt == "rex" {
					e, id = rexUpInit(t)
					t.Setenv("REX_BLOCK", "")
					w1 := rexPane(e, id, "W1")
					busy, free = func() { e.rexDraft(w1) }, func() { e.rexDraft("") }
					w1Inputs = func() int { return e.rexCount("paste-block " + w1) }
					e.rexTeamEdit(id, func(m map[string]any) {
						m["roles"].(map[string]any)["W1"].(map[string]any)["team_update_pending"] = true
					})
					a.st = newStore() // 状态目录由环境决定，要在建组之后取
					a.useRuntime("rex")
				} else {
					e, id, _ = ccWorkerSetup(t)
					busy, free = func() { t.Setenv("FAKE_WORKING_SUFFIX", "_execute") }, func() { t.Setenv("FAKE_WORKING_SUFFIX", "") }
					tm := mustLoad(t, id)
					name := tm.role("W1").Name
					w1Inputs = func() int { return len(e.prompts(name)) }
					tm.role("W1").TeamUpdate = true
					a.st = newStore()
					a.rt = herdr.Runtime{}
					eq(t, a.save(tm), nil, "待投")
				}
				var buf syncBuf
				var spawns [][]string
				a.stdout, a.stderr, a.root = &buf, &buf, e.repoRoot
				a.spawn = func(_ string, args []string) error { spawns = append(spawns, args); return nil }
				if rt == "rex" { // 登记写不下时走的也是这条无记录路径
					eq(t, os.MkdirAll(a.st.dir, 0o700), nil, "状态目录")
					eq(t, os.WriteFile(filepath.Join(a.st.dir, "queued"), nil, 0o600), nil, "占掉记录目录")
				}
				team, err := a.st.load(id)
				eq(t, err, nil, "读编组")
				eq(t, a.spawnTeamUpdateRetry(team), true, "派生："+buf.String())
				eq(t, slices.Contains(spawns[0], "--recover"), false, "无记录")

				var none [][]string
				add := func() {
					ok, out := e.runWith(&none, "add", "--team", id, "--engine", "cc")
					eq(t, ok, true, out)
				}
				bump := func() {
					team, err := a.st.load(id)
					eq(t, err, nil, "读编组")
					team.TeamRev++
					eq(t, a.save(team), nil, "升代")
				}
				busy()
				if when == "启动前加成员" {
					add()
				}
				before, done := w1Inputs(), false
				// 假时钟走过两分钟算“等待中”：Herdr 在 Wait 里等，不经 waitSleep。
				now, elapsed := waitNow(), time.Duration(0)
				advance := func(d time.Duration) {
					if elapsed += d; done || elapsed < 2*time.Minute {
						return
					}
					done = true
					switch when {
					case "等待中加成员":
						add()
					case "等待中只升代":
						bump()
					}
					before = w1Inputs() // add 本身的投递不算子进程的
					free()
				}
				swap(t, &waitNow, func() time.Time { advance(2 * time.Second); return now.Add(elapsed) })
				swap(t, &waitSleep, func(d time.Duration) { advance(max(d, 2*time.Second)) })
				_, out := e.runWith(&none, spawns[0]...)
				after, err := a.st.load(id)
				eq(t, err, nil, "读编组")
				if when == "没换代" {
					eq(t, w1Inputs()-before, 1, "照常送一次："+out)
					eq(t, after.role("W1").TeamUpdate, false, out)
					return
				}
				eq(t, w1Inputs()-before, 0, "零输入："+out)
				eq(t, after.role("W1").TeamUpdate, true, "待投仍在")
				has(t, out, "team_changed", "提示原因")
				has(t, out, "重跑 init", "提示怎么办")
				hasNot(t, out, "READY", "不走初始化")
				if a2 := after.role("A2"); a2 != nil {
					eq(t, a2.Inited, false, "新成员不动")
				}
			})
		}
	}
}

// markSent 模拟这一条已经在途并送达。
func markSent(t *testing.T, a *app, sub string, q queuedRecord) {
	t.Helper()
	m := queuedRow(t, q.TeamID)
	m.Delivery, m.Note = "UNKNOWN", "in-flight"
	eq(t, a.appendLedger(sub, m), nil, "在途")
	m.Delivery, m.Note = "SENT", ""
	eq(t, a.appendLedger(sub, m), nil, "送达")
}

// halfRead：已经送达、记录还没清时台账只读得出前半截；恢复后按 SENT 清掉。
func halfRead(t *testing.T, a *app, sub string, q queuedRecord, fault error) {
	t.Helper()
	markSent(t, a, sub, q)
	read := readLedgerBytes
	readLedgerBytes = func(r io.Reader) ([]byte, error) {
		b, _ := read(r)
		return b[:bytes.LastIndexByte(b[:len(b)-1], '\n')+1], fault
	}
	a.resendRecovered(q.TeamID, q.Req, q.Generation, time.Hour)
	readLedgerBytes = read
	eq(t, hasRecord(t, q.TeamID), true, "读不全时记录保留")
	a.resendRecovered(q.TeamID, q.Req, q.Generation, time.Hour) // 恢复后按 SENT 清掉
}

// 缓存的读取同样认得出追加在后面的坏行。
func TestLedgerForWithCache(t *testing.T) {
	ledgerCache.Store(newLedgerCache())
	t.Cleanup(func() { ledgerCache.Store(nil) })
	sub := t.TempDir()
	path := filepath.Join(sub, ledgerName)
	row := `{"req":"op_x/O1-000","delivery":"NOT_SENT"}` + "\n"
	for _, c := range []struct {
		text string
		sure bool
	}{{"{坏\n" + row, true}, {"{坏\n" + row + "{坏\n", false}} {
		eq(t, os.WriteFile(path, []byte(c.text), 0o600), nil, "写")
		for range 2 { // 第二次走缓存
			_, sure := ledgerFor(sub, queuedReq)
			eq(t, sure, c.sure, c.text)
		}
	}
	_, sure := ledgerFor(sub, "op_x/O1-001")
	eq(t, sure, false, "没找到这条又有坏行")
	eq(t, os.WriteFile(path, []byte(row), 0o600), nil, "写")
	swap(t, &readLedgerBytes, func(io.Reader) ([]byte, error) {
		return nil, &os.PathError{Op: "read", Path: path, Err: syscall.ENOENT}
	})
	_, sure = ledgerFor(sub, queuedReq)
	eq(t, sure, false, "打开之后报不存在也是读不出")
}

// 读不出不等于变了：记录留着。确认删掉的对照组照删。
func TestQueuedUnreadableSourcesKeepRecord(t *testing.T) {
	deny := func(t *testing.T, path string) func() {
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		restore := func() { os.Chmod(path, 0o600) }
		t.Cleanup(restore)
		return restore
	}
	for name, c := range map[string]struct {
		kept bool
		run  func(t *testing.T, a *app, team *Team, sub string, q queuedRecord)
		sent int // 期间应有的输入次数
	}{
		"正文读不出": {true, func(t *testing.T, a *app, team *Team, sub string, q queuedRecord) {
			deny(t, queuedRow(t, q.TeamID).File)
			a.resendRecovered(q.TeamID, q.Req, q.Generation, time.Hour)
		}, 0},
		"正文确认删了": {false, func(t *testing.T, a *app, team *Team, sub string, q queuedRecord) {
			os.Remove(queuedRow(t, q.TeamID).File)
			a.resendRecovered(q.TeamID, q.Req, q.Generation, time.Hour)
		}, 0},
		"台账读不出": {true, func(t *testing.T, a *app, team *Team, sub string, q queuedRecord) {
			deny(t, filepath.Join(sub, ledgerName))
			a.resendRecovered(q.TeamID, q.Req, q.Generation, time.Hour)
		}, 0},
		"发件人一轮观测不到": {true, func(t *testing.T, a *app, team *Team, sub string, q queuedRecord) {
			left := pollTries() // 只够核对发件人那一轮，收尾时已经恢复
			a.rt = agentBlind{a.rt, &left}
			a.resendRecovered(q.TeamID, q.Req, q.Generation, time.Hour)
		}, 0},
		"退出时成员观测不到": {true, func(t *testing.T, a *app, team *Team, sub string, q queuedRecord) {
			left := 100
			a.rt = agentBlind{a.rt, &left}
			a.settleResend(team, sub, q, waitNow().Add(time.Hour), true)
		}, 0},
		"开投后正文读不出": {true, func(t *testing.T, a *app, team *Team, sub string, q queuedRecord) {
			file := queuedRow(t, q.TeamID).File
			swap(t, &restHook, func(stage string) {
				if stage == "recover-ready" {
					deny(t, file)
				}
			})
			a.resendRecovered(q.TeamID, q.Req, q.Generation, time.Hour)
		}, 0},
		"等待时收件人一次观测不到": {true, func(t *testing.T, a *app, team *Team, sub string, q queuedRecord) {
			flakyRecipient(t, a, team, func(runtime.Agent, bool) (runtime.Agent, bool) { return runtime.Agent{}, false })
			a.resendRecovered(q.TeamID, q.Req, q.Generation, time.Hour)
		}, 0},
		"等待时收件人会话号读不到": {true, func(t *testing.T, a *app, team *Team, sub string, q queuedRecord) {
			flakyRecipient(t, a, team, func(o runtime.Agent, ok bool) (runtime.Agent, bool) { o.Session = ""; return o, ok })
			a.resendRecovered(q.TeamID, q.Req, q.Generation, time.Hour)
		}, 0},
		"等待时压缩状态读不出": {true, func(t *testing.T, a *app, team *Team, sub string, q queuedRecord) {
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			eq(t, os.MkdirAll(ltRoot(), 0o700), nil, "建目录")
			eq(t, os.WriteFile(filepath.Join(ltRoot(), "locks"), nil, 0o600), nil, "locks 占成文件")
			a.resendRecovered(q.TeamID, q.Req, q.Generation, time.Hour)
		}, 0},
		// 下面两行读失败只是一瞬：恢复可读后再收尾，记录仍在。
		"核对时台账读不出": {true, func(t *testing.T, a *app, team *Team, sub string, q queuedRecord) {
			m := queuedRow(t, q.TeamID)
			restore := deny(t, filepath.Join(sub, ledgerName))
			why, drop := a.queuedRefusal(sub, q, &m, false)
			restore()
			eq(t, why+fmt.Sprint(drop), "queued_unreadablefalse", "核对结果")
			a.settleResend(team, sub, q, waitNow().Add(time.Hour), true)
		}, 0},
		"核对时编组状态读不出": {true, func(t *testing.T, a *app, team *Team, sub string, q queuedRecord) {
			m := queuedRow(t, q.TeamID)
			restore := deny(t, a.st.file(q.TeamID))
			why, drop := a.queuedRefusal(sub, q, &m, false)
			restore()
			eq(t, why+fmt.Sprint(drop), "queued_unreadablefalse", "核对结果")
			a.settleResend(team, sub, q, waitNow().Add(time.Hour), true)
		}, 0},
		// 已经送达、记录还没清就崩了：看不到末行时不能按旧的 NOT_SENT 再送。
		"台账读到一半出错": {false, func(t *testing.T, a *app, team *Team, sub string, q queuedRecord) {
			halfRead(t, a, sub, q, syscall.EIO)
		}, 0},
		// 打开之后读出的 ENOENT 不是“台账还没建”。
		"读到一半报不存在": {false, func(t *testing.T, a *app, team *Team, sub string, q queuedRecord) {
			halfRead(t, a, sub, q, &os.PathError{Op: "read", Path: sub, Err: syscall.ENOENT})
		}, 0},
		"台账末两行损坏": {false, func(t *testing.T, a *app, team *Team, sub string, q queuedRecord) {
			markSent(t, a, sub, q)
			path := filepath.Join(sub, ledgerName)
			good, err := os.ReadFile(path)
			eq(t, err, nil, "读台账")
			lines := strings.SplitAfter(strings.TrimSuffix(string(good), "\n"), "\n")
			bad := strings.Join(lines[:len(lines)-2], "") + "{坏\n{坏\n"
			eq(t, os.WriteFile(path, []byte(bad), 0o600), nil, "写坏")
			a.resendRecovered(q.TeamID, q.Req, q.Generation, time.Hour)
			spawned := 0
			a.spawn = func(string, []string) error { spawned++; return nil }
			a.redispatchQueued(q.TeamID)
			eq(t, spawned, 0, "接回也不派")
			eq(t, hasRecord(t, q.TeamID), true, "读不全时记录保留")
			eq(t, os.WriteFile(path, good, 0o600), nil, "修好")
			a.resendRecovered(q.TeamID, q.Req, q.Generation, time.Hour)
		}, 0},
		"更早的坏行不挡补投": {false, func(t *testing.T, a *app, team *Team, sub string, q queuedRecord) {
			path := filepath.Join(sub, ledgerName)
			good, err := os.ReadFile(path)
			eq(t, err, nil, "读台账")
			eq(t, os.WriteFile(path, append([]byte("{坏\n"), good...), 0o600), nil, "前面放坏行")
			a.resendRecovered(q.TeamID, q.Req, q.Generation, time.Hour)
		}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			e, id, w1, _ := queuedUp(t)
			a := queuedState(t)
			a.useRuntime("rex")
			var buf syncBuf
			a.stdout, a.stderr, a.root, a.poll = &buf, &buf, e.repoRoot, time.Millisecond
			team, err := a.st.load(id)
			eq(t, err, nil, "读编组")
			q, ok := a.readQueued(id, queuedReq)
			eq(t, ok, true, "记录")
			before := e.rexCount("paste-block " + w1)
			c.run(t, a, team, filepath.Join(team.TaskDir, "op_x"), q)
			eq(t, e.rexCount("paste-block "+w1)-before, c.sent, "输入次数："+buf.String())
			eq(t, hasRecord(t, id), c.kept, "记录去留")
		})
	}
}

// 收件人停在对话框时等待期限一直顺延：排队记录换代或到期，旧进程照样要让出等待锁。
func TestQueuedYieldsDuringDialog(t *testing.T) {
	for name, c := range map[string]struct {
		update, expire bool
		unread         int // 对话框里读记录失败的次数；只失败一次，免得收尾的读也失败而盖住漏跳过
	}{
		"消息换代": {}, "消息到期": {expire: true},
		"通知换代": {update: true}, "通知到期": {update: true, expire: true},
		// 失败后立刻恢复可读：同一代记录要还在。
		"消息读不出": {unread: 1}, "通知读不出": {update: true, unread: 1},
	} {
		t.Run(name, func(t *testing.T) {
			setup, req, lock := queuedUp, queuedReq, "resend-"+queuedReq
			if c.update {
				setup, req = teamUpdateUp, ""
			}
			e, id, w1, waiter := setup(t)
			if c.update {
				lock = "team-update-" + id
			}
			st := queuedState(t)
			first, ok := st.readQueued(id, req)
			eq(t, ok, true, "有记录")
			if c.expire { // 一分钟后到期，代次不变
				first.Until = time.Now().Add(queuedMargin + time.Minute).UTC().Format(time.RFC3339)
				b, err := json.Marshal(first)
				eq(t, err, nil, "编码")
				eq(t, writeAtomic(st.queuedPath(id, req), b), nil, "改截止")
			}
			t.Setenv("NAKAMA_FAKE_REX_SCREEN", w1)
			t.Setenv("NAKAMA_FAKE_REX_SCREEN_TEXT", claudeAsk)
			var buf syncBuf
			a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore()}
			a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
			a.poll = time.Second // 对话框里每步走得大些；睡眠走假时钟
			defer a.unlockAll()
			// 假时钟：睡多久走多久。
			var slept time.Duration
			stuck, latest, now := false, first, waitNow
			faults, injected, read := 0, false, readRecord
			swap(t, &readRecord, func(path string) ([]byte, error) {
				if faults > 0 {
					faults--
					return nil, syscall.EIO
				}
				return read(path)
			})
			swap(t, &waitNow, func() time.Time { return now().Add(slept) })
			swap(t, &waitSleep, func(d time.Duration) {
				slept += max(d, 0)
				if c.unread > 0 && !injected && slept >= 5*time.Second {
					faults, injected = c.unread, true
				}
				if !c.expire && c.unread == 0 && latest.Generation == first.Generation && slept >= 5*time.Second {
					eq(t, st.saveQueued(&latest), nil, "换代")
				}
				if slept > 10*time.Minute {
					stuck = true
					a.stop.Store(true)
				}
			})
			before := e.rexCount("paste-block " + w1)
			a.dispatch(waiter)
			out := buf.String()
			faults = 0
			eq(t, stuck, false, "没有让出："+out)
			eq(t, strings.Contains(out, "queued_unreadable"), c.unread > 0, out)
			eq(t, strings.Contains(out, "timeout"), false, "不是等满期限退出的："+out)
			eq(t, slept >= 5*time.Second, true, "确实在对话框上等过："+out)
			eq(t, e.rexCount("paste-block "+w1), before, "零输入")
			rel, ok := st.tryWaiter(lock)
			eq(t, ok, true, "等待锁已放")
			rel()
			kept, ok := st.readQueued(id, req)
			eq(t, ok, true, "记录还在："+out)
			eq(t, kept.Generation, latest.Generation, "不动新一代；到期和读不出的留给下次接回")
			if c.unread > 0 { // 登记时读不动：不覆盖原记录
				swap(t, &restHook, func(string) {}) // 等待锁这时本来就放开了
				faults = 1
				again := kept
				eq(t, st.register(&again, false) != nil, true, "报错")
				after, _ := st.readQueued(id, req)
				eq(t, after.Generation, kept.Generation, "原记录不动")
			}
		})
	}
}

// 等满时长后的三态判断：缺号不算换号，换没换终端都要核已知字段。
func TestMemberChangeStates(t *testing.T) {
	for name, c := range map[string]struct {
		change func(e *tenv, id, w1 string, frozen *Ident)
		want   memberChange
	}{
		"一致":         {func(*tenv, string, string, *Ident) {}, memberSame},
		"只换终端":       {func(e *tenv, _, w1 string, _ *Ident) { e.rexRestartPid(w1) }, memberRestarted},
		"原终端换会话":     {func(e *tenv, _, w1 string, _ *Ident) { e.rexSetAgent(w1, "other") }, memberReplaced},
		"换终端又换会话":    {func(e *tenv, _, w1 string, _ *Ident) { e.rexRestartPid(w1); e.rexSetAgent(w1, "other") }, memberReplaced},
		"原终端缺会话号":    {func(e *tenv, _, w1 string, _ *Ident) { e.rexSetAgent(w1, "") }, memberRestarted},
		"换终端缺会话号":    {func(e *tenv, _, w1 string, _ *Ident) { e.rexRestartPid(w1); e.rexSetAgent(w1, "") }, memberRestarted},
		"冻结的会话不是在册的": {func(_ *tenv, _, _ string, f *Ident) { f.Session = "old" }, memberReplaced},
		"冻结的终端不是在册的": {func(_ *tenv, _, _ string, f *Ident) { f.TerminalID = "pid:1" }, memberRestarted},
		"冻结时还没有会话号":  {func(_ *tenv, _, _ string, f *Ident) { f.Session, f.TerminalID = "", "pid:1" }, memberRestarted},
		"退出且终端没换":    {func(e *tenv, id, _ string, _ *Ident) { e.memberExits(id) }, memberSame},
		"pane 不在": {func(e *tenv, _, w1 string, _ *Ident) {
			e.rexEditState(func(st *fakeRexState) {
				st.Blocks = slices.DeleteFunc(st.Blocks, func(b *fakeRexBlock) bool { return b.ID == w1 })
			})
		}, memberReplaced},
	} {
		t.Run(name, func(t *testing.T) {
			e, id := rexUpInit(t)
			w1 := rexPane(e, id, "W1")
			var spawns [][]string
			a := e.spawnApp(&spawns)
			defer a.unlockAll()
			a.useRuntime("rex")
			team, err := a.st.load(id)
			eq(t, err, nil, "读编组")
			frozen := *team.role("W1").Identity
			c.change(e, id, w1, &frozen)
			eq(t, a.restarted(team, "W1", &frozen), c.want, name)
		})
	}
}

// [TEAM_UPDATE] 后台补投等到收件人空闲后、投递前对方又忙了：放开编组锁接着等，不退出丢记录。
func TestQueuedTeamUpdateBusyAgainBeforeDelivery(t *testing.T) {
	newBatch := func(e *tenv, id string) {
		e.rexTeamEdit(id, func(m map[string]any) { m["team_rev"] = m["team_rev"].(float64) + 1 })
	}
	for name, c := range map[string]struct {
		freed, stop, batch bool
		delivered, kept    bool
	}{
		"忙一阵后空下来": {freed: true, delivered: true},
		"一直忙到期":   {},
		"等待中被停":   {stop: true, kept: true},
		"等待中换批":   {batch: true},
	} {
		t.Run(name, func(t *testing.T) {
			e, id, w1, waiter := teamUpdateUp(t)
			var spawns [][]string
			a := e.spawnApp(&spawns)
			defer a.unlockAll()
			var skipped time.Duration
			swap(t, &waitNow, func() time.Time { return time.Now().Add(skipped) })
			again := false
			swap(t, &waitSleep, func(d time.Duration) {
				skipped += max(d, time.Minute)
				if !again {
					return
				}
				again = false
				switch {
				case c.freed:
					e.rexDraft("")
				case c.stop:
					a.stop.Store(true)
				case c.batch:
					// 换批前让出编组锁才改得动。
					holder := e.spawnApp(&spawns)
					holder.useRuntime("rex")
					eq(t, holder.lock("team-"+id, "other"), nil, "回去等时不占编组锁")
					holder.unlockAll()
					newBatch(e, id)
					e.rexDraft("")
				}
			})
			waited := 0
			swap(t, &restHook, func(stage string) {
				if stage == "update-waited" {
					if waited++; waited == 1 {
						again = true
						e.rexDraft(w1)
					}
				}
			})
			before := e.rexCount("paste-block " + w1)
			a.dispatch(waiter)
			want := before
			if c.delivered {
				want++
			}
			eq(t, e.rexCount("paste-block "+w1), want, name)
			_, kept := queuedState(t).readQueued(id, "")
			eq(t, kept, c.kept, "记录去留")
			eq(t, len(spawns), 0, "不另派进程")
		})
	}
}
