package main

import (
	"github.com/forsakesoul/nakama/internal/runtime/rex"

	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// restEnv 建一个已 init 的 Rex 编组，给每个成员写一份可读的会话记录，并把各等待时间改短。
func restEnv(t *testing.T) (*tenv, string) {
	t.Helper()
	e, id := rexUpInit(t)
	restReady(e, id, "O1", "W1", "A1")
	return e, id
}

// restReady 让成员可收起：没有后台进程、各有一份可读的会话记录，等待时间改短。
func restReady(e *tenv, id string, keys ...string) {
	t := e.t
	t.Helper()
	oldProcs, exit, waiter, lock := listProcesses, restExitWait, restWaiterWait, restLockWait
	listProcesses = func() ([]procRow, error) { return nil, nil }
	restExitWait, restWaiterWait, restLockWait = 2*time.Second, 5*time.Second, time.Second
	t.Cleanup(func() { listProcesses, restExitWait, restWaiterWait, restLockWait = oldProcs, exit, waiter, lock })
	t.Setenv("NAKAMA_START_WAIT_SECONDS", "5")
	t.Setenv("OCS_HOME", t.TempDir())
	command, env := procCommand, procEnv
	procCommand = func(pid int) []string { return fakeArgv(pid) }
	procEnv = func(pid int) string { return fakeEnv(pid) }
	t.Cleanup(func() { procCommand, procEnv = command, env })
	for _, key := range keys {
		e.writeRestTranscript(restSession(e, id, key), "")
	}
}

func restRole(e *tenv, id, key string) map[string]any {
	e.t.Helper()
	return rexRole(e.rexTeamMap(e.t, id), key)
}

func restSession(e *tenv, id, key string) string {
	e.t.Helper()
	return fmt.Sprint(restRole(e, id, key)["identity"].(map[string]any)["session"])
}

func restPhase(e *tenv, id, key string) string {
	e.t.Helper()
	rest, _ := restRole(e, id, key)["rest"].(map[string]any)
	if rest == nil {
		return ""
	}
	return fmt.Sprint(rest["phase"])
}

func schemaOf(e *tenv, id string) float64 {
	e.t.Helper()
	v, _ := e.rexTeamMap(e.t, id)["schema_version"].(float64)
	return v
}

// writeRestTranscript 写会话记录；extra 是附加的整行。
func (e *tenv) writeRestTranscript(session, extra string) {
	e.t.Helper()
	dir := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "p")
	os.MkdirAll(dir, 0o755)
	body := `{"type":"user","timestamp":"2026-01-01T00:00:00Z","message":{"content":"hi"}}` + "\n" + extra
	if err := os.WriteFile(filepath.Join(dir, session+".jsonl"), []byte(body), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

// inputs 统计发往某个 block 的文本输入里含 sub 的次数。
func restInputs(e *tenv, pane, sub string) int {
	n := 0
	for _, l := range e.rexCalls() {
		if strings.Contains(l, "send -s "+fakeRexSession+" -b "+pane+" ") && strings.Contains(l, sub) {
			n++
		}
	}
	return n
}

// restResumes 是会话被恢复的总次数：shell 在等待进程退出 0 后运行，或直接输入恢复命令。
func restResumes(e *tenv, pane string) int {
	n := 0
	for _, l := range e.rexCalls() {
		direct := strings.Contains(l, "send -s "+fakeRexSession+" -b "+pane+" ") && strings.Contains(l, "--resume") && !strings.Contains(l, " rest-wait ")
		if direct || strings.HasPrefix(l, "shell-resume "+pane+" ") {
			n++
		}
	}
	return n
}

func TestRestAndWake(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	before := rexTeamBytes(t, id)
	e.mustRun("rest", "--team", id, "--member", "W1")
	eq(t, restPhase(e, id, "W1"), "rested", "收起完成")
	eq(t, schemaOf(e, id), 8.0, "有收起成员写 schema 8")
	eq(t, restInputs(e, pane, "/exit"), 1, "/exit 一次")
	eq(t, restInputs(e, pane, " rest-wait "), 1, "等待命令一次")
	eq(t, restInputs(e, pane, "&& { "), 1, "恢复命令接在等待命令后")

	out := e.mustRun("status", "--team", id)
	has(t, out, "已收起", "状态显示收起")
	has(t, out, "status=unknown binding=unverified", "收起成员的状态")
	hasNot(t, out, "resumable", "不报可接回")
	has(t, e.mustRun("status", "--team", id, "--json"), `"phase":"rested"`, "json 带 rest")
	hasNot(t, e.mustRun("attention"), "W1", "rested 不列入 attention")
	e.mustRun("rest", "--team", id, "--member", "W1")
	eq(t, restInputs(e, pane, "/exit"), 1, "重复 rest 不再输入")
	out = e.mustFail("reopen", id, "--member", "W1")
	has(t, out, "wake", "pane 还在时提示 wake")

	e.mustRun("wake", "--team", id, "--member", "W1")
	eq(t, restPhase(e, id, "W1"), "", "恢复后清除")
	eq(t, schemaOf(e, id), 7.0, "写回 schema 7")
	eq(t, restResumes(e, pane), 1, "恢复一次")
	var was, now map[string]any
	json.Unmarshal(before, &was)
	now = e.rexTeamMap(t, id)
	eq(t, fmt.Sprint(rexRole(now, "W1")), fmt.Sprint(rexRole(was, "W1")), "成员记录与收起前一致")
	eq(t, string(rexTeamBytes(t, id)), string(before), "全部恢复后落盘字节与收起前一致")
}

func TestRestAllMembersOwnerLast(t *testing.T) {
	e, id := restEnv(t)
	out := e.mustRun("rest", "--team", id)
	if strings.Index(out, "O1") < strings.Index(out, "W1") || strings.Index(out, "O1") < strings.Index(out, "A1") {
		t.Fatalf("Owner 应最后处理：\n%s", out)
	}
	for _, k := range []string{"O1", "W1", "A1"} {
		eq(t, restPhase(e, id, k), "rested", k)
	}
	hasNot(t, e.mustRun("attention"), "closed", "整组收起不列 closed")
	e.mustRun("wake", "--team", id)
	eq(t, schemaOf(e, id), 7.0, "全部恢复后写回 7")
}

func TestRestEnterWakes(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	e.mustRun("rest", "--team", id, "--member", "W1")
	os.WriteFile(filepath.Join(e.root, "enter-"+pane), nil, 0o644)
	waitFor(t, func() bool { return restResumes(e, pane) == 1 })
	spawned, _ := os.ReadFile(filepath.Join(e.root, "spawned"))
	eq(t, string(spawned), "wake --team "+id+" --member W1", "派生 wake 收尾")
	e.mustRun("wake", "--team", id, "--member", "W1")
	eq(t, restPhase(e, id, "W1"), "", "确认后清除")
	eq(t, restResumes(e, pane), 1, "只恢复一次")
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("等待超时")
		}
	}
}

func (e *tenv) restSend(id, to, title string) (bool, string) {
	body := filepath.Join(e.root, title+".md")
	os.WriteFile(body, []byte("内容 "+title), 0o644)
	return e.run("send", "--team", id, "--task", "t1", "--from", "O1", "--to", to, "--title", title, "--file", body)
}

func TestRestSendWakesRecipient(t *testing.T) {
	e, id := restEnv(t)
	e.rexSubprocess()
	pane := rexPane(e, id, "W1")
	e.rexCaller(rexPane(e, id, "O1"))
	e.mustRun("rest", "--team", id, "--member", "W1")
	ok, out := e.restSend(id, "W1", "hello")
	if !ok {
		t.Fatal(out)
	}
	has(t, out, "delivery=SENT", "送达")
	eq(t, restPhase(e, id, "W1"), "", "恢复")
	eq(t, restResumes(e, pane), 1, "恢复一次")
	eq(t, e.rexCount("paste-block "+pane), 2, "init 一次、本条一次")
}

// 两条并发消息发给收起的成员：恢复一次，各送达一次。
func TestRestConcurrentSendsWakeOnce(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	e.rexCaller(rexPane(e, id, "O1"))
	e.mustRun("rest", "--team", id, "--member", "W1")
	var wg sync.WaitGroup
	outs := make([]string, 2)
	for i, title := range []string{"one", "two"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, outs[i] = e.restSend(id, "W1", title)
		}()
	}
	wg.Wait()
	eq(t, restResumes(e, pane), 1, "恢复一次")
	eq(t, restPhase(e, id, "W1"), "", "恢复完成"+"："+strings.Join(outs, "\n----\n"))
	for _, out := range outs {
		has(t, out, "delivery=SENT", "各自送达")
	}
	eq(t, e.rexCount("paste-block "+pane), 3, "init 一次、两条各一次")
}

func TestRestWakeFailureKeepsNotSent(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	e.rexCaller(rexPane(e, id, "O1"))
	e.mustRun("rest", "--team", id, "--member", "W1")
	e.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == pane {
				b.CWD = e.root
				b.Fg = "vim"
			}
		}
	})
	e.restKillWaiter(id, "W1")
	e.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == pane {
				b.Fg = "vim"
			}
		}
	})
	ok, out := e.restSend(id, "W1", "hello")
	eq(t, ok, false, "未送达非零")
	has(t, out, "delivery=NOT_SENT", "保持 NOT_SENT")
	has(t, out, "wake_failed", "原因码")
	eq(t, restPhase(e, id, "W1"), "rested", "仍收起")
	eq(t, restResumes(e, pane), 0, "零输入")
}

// Rex 重启：等待进程不在、terminal 已变；发消息能恢复并送达，留下可追溯记录。
func TestRestAfterRexRestart(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	e.rexCaller(rexPane(e, id, "O1"))
	e.mustRun("rest", "--team", id, "--member", "W1")
	old := fmt.Sprint(restRole(e, id, "W1")["identity"].(map[string]any)["terminal_id"])
	e.restKillWaiter(id, "W1")
	// 只让 W1 的 block 换 pid：其余成员保持原身份，发件人仍可核验。
	e.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == pane {
				b.Pid += 1000
				b.Prog, b.Fg, b.Typed, b.Input = nil, "-zsh", "", ""
			}
		}
	})
	out := e.mustRun("rebind", "--all", "--preflight")
	hasNot(t, out, "将接回会话", "rebind 不接回收起成员")

	ok, sent := e.restSend(id, "W1", "hello")
	if !ok {
		t.Fatal(sent)
	}
	eq(t, restResumes(e, pane), 1, "直接运行一次恢复命令")
	eq(t, e.rexCount("send-key -s "+fakeRexSession+" -b "+pane+" ctrl+e ctrl+u"), 2, "收起与重跑恢复命令前各清一次输入行")
	now := fmt.Sprint(restRole(e, id, "W1")["identity"].(map[string]any)["terminal_id"])
	if now == old {
		t.Fatal("应采用新的 terminal")
	}
	eq(t, restRole(e, id, "W1")["team_update_pending"] == nil, true, "无需 TEAM_UPDATE")
	records, _ := e.rexTeamMap(t, id)["rebinds"].([]any)
	has(t, fmt.Sprint(records), "confirm:[wake]", "有 wake 记录")
}

func TestRestRefusals(t *testing.T) {
	e, id := restEnv(t)
	w1 := rexPane(e, id, "W1")
	sess := restSession(e, id, "W1")
	cases := []struct {
		code  string
		setup func() func()
	}{
		{"team_not_initialized", func() func() {
			e.rexTeamEdit(id, func(m map[string]any) { m["phase"] = "launched" })
			return func() { e.rexTeamEdit(id, func(m map[string]any) { m["phase"] = "initialized" }) }
		}},
		{"pending", func() func() {
			e.rexTeamEdit(id, func(m map[string]any) {
				m["pending"] = map[string]any{"op_id": "1", "role": "W1", "step": "prompt", "delivery": "UNKNOWN"}
			})
			return func() { e.rexTeamEdit(id, func(m map[string]any) { m["pending"] = nil }) }
		}},
		{"team_update_pending", func() func() {
			e.rexTeamEdit(id, func(m map[string]any) { rexRole(m, "W1")["team_update_pending"] = true })
			return func() { e.rexTeamEdit(id, func(m map[string]any) { delete(rexRole(m, "W1"), "team_update_pending") }) }
		}},
		{"stale", func() func() {
			e.rexTeamEdit(id, func(m map[string]any) { rexRole(m, "W1")["stale"] = true })
			return func() { e.rexTeamEdit(id, func(m map[string]any) { delete(rexRole(m, "W1"), "stale") }) }
		}},
		{"busy", func() func() {
			e.restBlock(w1, func(b *fakeRexBlock) { b.Prog.State = "working" })
			return func() { e.restBlock(w1, func(b *fakeRexBlock) { b.Prog.State = "idle" }) }
		}},
		{"not_bound", func() func() {
			e.restBlock(w1, func(b *fakeRexBlock) { b.Pid += 7 })
			return func() { e.restBlock(w1, func(b *fakeRexBlock) { b.Pid -= 7 }) }
		}},
		{"background_work", func() func() {
			e.writeRestTranscript(sess, `{"type":"assistant","timestamp":"2026-01-01T00:00:01Z","message":{"content":[{"type":"tool_use","id":"u1","name":"Bash","input":{}}]}}`+"\n"+
				`{"type":"user","timestamp":"2026-01-01T00:00:02Z","message":{"content":[{"type":"tool_result","tool_use_id":"u1"}]},"toolUseResult":{"backgroundTaskId":"b1"}}`+"\n")
			return func() { e.writeRestTranscript(sess, "") }
		}},
		{"background_work", func() func() {
			listProcesses = func() ([]procRow, error) {
				var rows []procRow
				for pid := fakeRexPidBase + 100; pid < fakeRexPidBase+1000; pid += 100 {
					rows = append(rows, procRow{9000 + pid, pid + 2, "zsh -c source /x/shell-snapshots/s.sh"})
				}
				return rows, nil
			}
			return func() { listProcesses = func() ([]procRow, error) { return nil, nil } }
		}},
		{"background_unknown", func() func() {
			e.writeRestTranscript(sess, "{broken\n")
			return func() { e.writeRestTranscript(sess, "") }
		}},
		{"open_request", func() func() {
			dir := filepath.Join(fmt.Sprint(e.rexTeamMap(t, id)["task_dir"]), "t9")
			os.MkdirAll(dir, 0o700)
			os.WriteFile(filepath.Join(dir, ledgerName), []byte(`{"req":"t9/O1-001","from":"O1","to":"A1","title":"x","delivery":"UNKNOWN","at":"2026-01-01T00:00:00Z"}`+"\n"), 0o600)
			return func() { os.RemoveAll(dir) }
		}},
		{"ledger_unreadable", func() func() {
			dir := filepath.Join(fmt.Sprint(e.rexTeamMap(t, id)["task_dir"]), "t9")
			os.MkdirAll(dir, 0o700)
			os.WriteFile(filepath.Join(dir, ledgerName), []byte("not json\n"), 0o600)
			return func() { os.RemoveAll(dir) }
		}},
		{"lock_busy", func() func() {
			d := filepath.Join(newStore().sub("rex").locksDir(), safeName("team-"+id)+".lock")
			os.MkdirAll(d, 0o700)
			return func() {
				if _, err := os.Stat(d); err != nil {
					t.Fatal("不得删别人的锁")
				}
				os.Remove(d)
			}
		}},
		{"engine_unsupported", func() func() {
			var old any
			e.rexTeamEdit(id, func(m map[string]any) { old, rexRole(m, "W1")["engine"] = rexRole(m, "W1")["engine"], "codex" })
			return func() { e.rexTeamEdit(id, func(m map[string]any) { rexRole(m, "W1")["engine"] = old }) }
		}},
		{"rebind_pending", func() func() {
			e.rexTeamEdit(id, func(m map[string]any) {
				w := rexRole(m, "W1")
				m["rebind_pending"] = map[string]any{"op_id": "1", "at": "2026-01-01T00:00:00Z", "steps": []any{map[string]any{
					"role": "W1", "pane": w["pane"], "name": w["name"], "rename": false, "old": w["identity"], "new": w["identity"]}}}
			})
			return func() { e.rexTeamEdit(id, func(m map[string]any) { m["rebind_pending"] = nil }) }
		}},
		{"not_initialized", func() func() {
			e.rexTeamEdit(id, func(m map[string]any) { rexRole(m, "W1")["inited"] = false })
			return func() { e.rexTeamEdit(id, func(m map[string]any) { rexRole(m, "W1")["inited"] = true }) }
		}},
		{"compacting", func() func() {
			b, _ := json.Marshal(restRole(e, id, "W1")["identity"])
			var ident Ident
			json.Unmarshal(b, &ident)
			key, err := (&app{st: newStore().sub("rex")}).lockKey(ident)
			eq(t, err, nil, "lockKey")
			d := filepath.Join(ltRoot(), "locks", key)
			os.MkdirAll(d, 0o700)
			return func() { os.Remove(d) }
		}},
		// 停在对话框（输入框有内容走同一判定）。
		{"停在对话框", func() func() {
			t.Setenv("NAKAMA_FAKE_REX_DIALOG", w1)
			return func() { t.Setenv("NAKAMA_FAKE_REX_DIALOG", "") }
		}},
		{"跨编组收件箱还有 1 条未结", func() func() {
			dir := filepath.Join(fmt.Sprint(e.rexTeamMap(t, id)["task_dir"]), inboxDirName)
			os.MkdirAll(dir, 0o700)
			row, _ := json.Marshal(message{Req: "op/O1-000", From: "other:O1", To: "O1", Title: "x", Delivery: "SENT", Fields: map[string]string{"reply": "async"}})
			os.WriteFile(filepath.Join(dir, ledgerName), append(row, '\n'), 0o600)
			return func() { os.RemoveAll(dir) }
		}},
	}
	before := rexSendCount(e)
	for _, c := range cases {
		undo := c.setup()
		out := e.mustFail("rest", "--team", id, "--member", "W1")
		undo()
		has(t, out, c.code, c.code)
		eq(t, rexSendCount(e), before, c.code+" 零输入")
		eq(t, restPhase(e, id, "W1"), "", c.code+" 不留状态")
	}
	e.mustRun("rest", "--team", id, "--member", "W1")
}

func (e *tenv) restBlock(pane string, f func(*fakeRexBlock)) {
	e.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == pane {
				f(b)
			}
		}
	})
}

// /exit 没生效：保持 stopping 且不重发；重跑只对账。
func TestRestExitIgnoredStaysStopping(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	restExitWait = 100 * time.Millisecond
	t.Setenv("NAKAMA_FAKE_REX_EXIT_IGNORE", pane)
	out := e.mustFail("rest", "--team", id, "--member", "W1")
	has(t, out, "exit_timeout", "超时原因")
	eq(t, restPhase(e, id, "W1"), "stopping", "保持 stopping")
	out = e.mustFail("rest", "--team", id, "--member", "W1")
	has(t, out, "stopping", "不足 60 秒不撤回")
	eq(t, restInputs(e, pane, "/exit"), 1, "不重发 /exit")
	old := restWithdrawAfter
	restWithdrawAfter = 0
	defer func() { restWithdrawAfter = old }()
	time.Sleep(1100 * time.Millisecond)
	out = e.mustFail("rest", "--team", id, "--member", "W1")
	has(t, out, "withdrawn", "撤回")
	eq(t, restPhase(e, id, "W1"), "", "撤回后清除")
	eq(t, restInputs(e, pane, "/exit"), 1, "撤回不输入")
}

// 引擎迟到退出：重跑 rest 从等待命令继续。
func TestRestReconcileAfterLateExit(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	restExitWait = 100 * time.Millisecond
	t.Setenv("NAKAMA_FAKE_REX_EXIT_IGNORE", pane)
	e.mustFail("rest", "--team", id, "--member", "W1")
	e.restBlock(pane, func(b *fakeRexBlock) {
		os.Remove(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "sessions", fmt.Sprintf("%d.json", b.Prog.OwnerPID)))
		b.Prog, b.Fg = nil, "-zsh"
	})
	restExitWait = 2 * time.Second
	e.mustRun("rest", "--team", id, "--member", "W1")
	eq(t, restPhase(e, id, "W1"), "rested", "继续完成")
	eq(t, restInputs(e, pane, "/exit"), 1, "不重发 /exit")
	eq(t, restInputs(e, pane, " rest-wait "), 1, "等待命令一次")
}

// 等待命令是否运行无法确认：不再输入，给出可粘贴的命令。
func TestRestWaitLineNeverRetyped(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	restWaiterWait = 100 * time.Millisecond
	t.Setenv("NAKAMA_FAKE_REX_NO_WAITER", pane)
	out := e.mustFail("rest", "--team", id, "--member", "W1")
	has(t, out, "wait_unconfirmed", "原因")
	has(t, out, "rest-wait --team "+id, "给出可粘贴命令")
	out = e.mustFail("rest", "--team", id, "--member", "W1")
	has(t, out, "wait_unconfirmed", "重跑仍不输入")
	eq(t, restInputs(e, pane, " rest-wait "), 1, "只输入一次")
	eq(t, restPhase(e, id, "W1"), "stopping", "保持 stopping")
}

// 写下 waking 之后进程被杀：再次 wake 只观测，不输入。
func TestRestWakingOnlyObserves(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	e.mustRun("rest", "--team", id, "--member", "W1")
	e.restKillWaiter(id, "W1")
	e.rexTeamEdit(id, func(m map[string]any) { rexRole(m, "W1")["rest"].(map[string]any)["phase"] = "waking" })
	before := rexSendCount(e)
	t.Setenv("NAKAMA_START_WAIT_SECONDS", "1")
	out := e.mustFail("wake", "--team", id, "--member", "W1")
	has(t, out, "resume_unconfirmed", "给出出口")
	has(t, out, "--resume", "可粘贴的恢复命令")
	eq(t, rexSendCount(e), before, "零输入")
	e.rexSetAgent(pane, restSession(e, id, "W1"))
	e.mustRun("wake", "--team", id, "--member", "W1")
	eq(t, restPhase(e, id, "W1"), "", "观测到原会话后清除")
}

func TestRestWakeRefusals(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	e.mustRun("rest", "--team", id, "--member", "W1")
	// 会话在别处运行。
	other := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "sessions", fmt.Sprintf("%d.json", os.Getpid()))
	os.WriteFile(other, []byte(fmt.Sprintf(`{"pid":%d,"sessionId":%q}`, os.Getpid(), restSession(e, id, "W1"))), 0o644)
	out := e.mustFail("wake", "--team", id, "--member", "W1")
	has(t, out, "session_live", "会话在别处")
	eq(t, restPhase(e, id, "W1"), "rested", "不改状态")
	os.Remove(other)
	// pane 已关闭。
	e.rexEditState(func(st *fakeRexState) {
		for i, b := range st.Blocks {
			if b.ID == pane {
				st.Blocks = append(st.Blocks[:i], st.Blocks[i+1:]...)
				break
			}
		}
	})
	out = e.mustFail("wake", "--team", id, "--member", "W1")
	has(t, out, "reopen", "提示 reopen")
	e.mustRun("reopen", id, "--member", "W1", "--yes")
	eq(t, restPhase(e, id, "W1"), "", "rejoin 后清除")
	eq(t, schemaOf(e, id), 7.0, "写回 7")
}

func TestRestSchemaValidation(t *testing.T) {
	e, id := restEnv(t)
	e.mustRun("rest", "--team", id, "--member", "W1")
	good := rexTeamBytes(t, id)
	eq(t, validateTeam(good), nil, "v8 合法")
	mutate := func(f func(m map[string]any)) error {
		var m map[string]any
		json.Unmarshal(good, &m)
		f(m)
		b, _ := json.Marshal(m)
		return validateTeam(b)
	}
	for name, f := range map[string]func(m map[string]any){
		"7 带 rest":  func(m map[string]any) { m["schema_version"] = 7 },
		"8 没有 rest": func(m map[string]any) { delete(rexRole(m, "W1"), "rest") },
		"8 非 Rex":   func(m map[string]any) { m["runtime"] = "orca" },
		"阶段非法":      func(m map[string]any) { rexRole(m, "W1")["rest"].(map[string]any)["phase"] = "x" },
		"缺 op_id":   func(m map[string]any) { delete(rexRole(m, "W1")["rest"].(map[string]any), "op_id") },
		"head 类型错误": func(m map[string]any) { rexRole(m, "W1")["rest"].(map[string]any)["head"] = 1 },
	} {
		if mutate(f) == nil {
			t.Fatalf("%s 应判损坏", name)
		}
	}
	e.mustRun("down", "--team", id, "--yes")
}

func TestRestCompactHint(t *testing.T) {
	e, id := restEnv(t)
	e.mustRun("rest", "--team", id, "--member", "O1")
	hint := func(source string) string {
		ok, out := e.runIn(`{"source":"`+source+`"}`, "compact-hint", "--team", id)
		eq(t, ok, true, "hint 总是成功")
		return out
	}
	e.rexCaller(rexPane(e, id, "O1"))
	out := hint("resume")
	has(t, out, "离开时长", "给事实")
	has(t, out, "rules --team "+id, "规则命令")
	e.rexCaller(rexPane(e, id, "W1"))
	eq(t, hint("resume"), "", "非收起成员的 resume 不输出")
}

// 停掉等待进程，像 Rex 重启或按过 Ctrl-C 那样。
func (e *tenv) restKillWaiter(id, key string) {
	e.t.Helper()
	op := fmt.Sprint(restRole(e, id, key)["rest"].(map[string]any)["op_id"])
	interrupt := filepath.Join(e.root, "ctrlc-"+rexPane(e, id, key))
	if err := os.WriteFile(interrupt, nil, 0o644); err != nil {
		e.t.Fatal(err)
	}
	a := &app{st: newStore().sub("rex")}
	waitFor(e.t, func() bool {
		_, err := os.Stat(interrupt)
		return os.IsNotExist(err) && !a.restWaiting(op)
	})
}

// 唤醒失败留下的 NOT_SENT，在 Rex 重启后用 --resend 补投一次。
func TestRestResendAfterRexRestart(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	e.rexCaller(rexPane(e, id, "O1"))
	e.mustRun("rest", "--team", id, "--member", "W1")
	e.restKillWaiter(id, "W1")
	e.restBlock(pane, func(b *fakeRexBlock) { b.Pid += 1000; b.Fg = "vim" })
	ok, out := e.restSend(id, "W1", "hello")
	eq(t, ok, false, "首发未送达")
	has(t, out, "delivery=NOT_SENT", "保持 NOT_SENT")
	e.restBlock(pane, func(b *fakeRexBlock) { b.Fg = "-zsh" })
	out = e.mustRun("send", "--team", id, "--resend", "t1/O1-000")
	has(t, out, "delivery=SENT", "补投送达")
	eq(t, restResumes(e, pane), 1, "恢复一次")
	eq(t, e.rexCount("paste-block "+pane), 2, "init 一次、补投一次")
}

// 跨编组消息发给收起的 Owner：Rex 重启后照样恢复并送达。
func TestRestCrossTeamSendAfterRexRestart(t *testing.T) {
	e, a := restEnv(t)
	e.rexEditState(func(st *fakeRexState) {
		st.Blocks = append(st.Blocks, &fakeRexBlock{ID: "B90", CWD: e.proj, Pid: 9000, Fg: "-zsh"})
	})
	e.rexCaller("B90")
	e.mustRun("up")
	other := newStore().sub("rex").findByAnchor("B90")
	e.mustRun("init", "--team", other)
	e.writeRestTranscript(restSession(e, other, "O1"), "")
	pane := rexPane(e, other, "O1")
	e.mustRun("rest", "--team", other, "--member", "O1")
	e.restKillWaiter(other, "O1")
	e.restBlock(pane, func(b *fakeRexBlock) { b.Pid += 1000 })

	body := filepath.Join(e.root, "x.md")
	os.WriteFile(body, []byte("跨组"), 0o644)
	e.rexCaller(rexPane(e, a, "O1"))
	out := e.mustRun("send", "--team", a, "--task", "op", "--to-team", other, "--title", "同步", "--file", body)
	has(t, out, "delivery=SENT", "跨编组送达")
	eq(t, restPhase(e, other, "O1"), "", "收件方恢复")
	eq(t, restResumes(e, pane), 1, "恢复一次")
	eq(t, e.rexCount("paste-block "+pane), 2, "init 一次、本条一次")
}

func TestRestConcurrentWakes(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	e.mustRun("rest", "--team", id, "--member", "W1")
	var wg sync.WaitGroup
	outs := make([]string, 2)
	for i := range outs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, outs[i] = e.run("wake", "--team", id, "--member", "W1")
		}()
	}
	wg.Wait()
	eq(t, restPhase(e, id, "W1"), "", "恢复完成："+strings.Join(outs, "\n"))
	eq(t, restResumes(e, pane), 1, "恢复一次")
}

func TestRestSendRacesEnter(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	e.rexCaller(rexPane(e, id, "O1"))
	e.mustRun("rest", "--team", id, "--member", "W1")
	os.WriteFile(filepath.Join(e.root, "enter-"+pane), nil, 0o644)
	ok, out := e.restSend(id, "W1", "hello")
	if !ok {
		t.Fatal(out)
	}
	has(t, out, "delivery=SENT", "送达")
	eq(t, restPhase(e, id, "W1"), "", "恢复完成")
	eq(t, restResumes(e, pane), 1, "恢复一次")
	eq(t, e.rexCount("paste-block "+pane), 2, "init 一次、本条一次")
}

// 发送与收起并发：不论谁先，消息只送一次，成员最终醒着，恢复次数等于退出次数。
func TestRestSendRacesRest(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	e.rexCaller(rexPane(e, id, "O1"))
	var wg sync.WaitGroup
	var sent string
	wg.Add(2)
	go func() {
		defer wg.Done()
		e.run("rest", "--team", id, "--member", "W1")
	}()
	go func() {
		defer wg.Done()
		_, sent = e.restSend(id, "W1", "hello")
	}()
	wg.Wait()
	if restPhase(e, id, "W1") != "" {
		e.mustRun("wake", "--team", id, "--member", "W1")
	}
	has(t, sent, "delivery=SENT", "送达")
	eq(t, e.rexCount("paste-block "+pane), 2, "init 一次、本条一次")
	eq(t, restResumes(e, pane), restInputs(e, pane, "/exit"), "恢复次数等于退出次数")
}

// 恢复后停在启动对话框：不清除收起状态，不代为选择。
func TestRestWakeStartupDialog(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	e.mustRun("rest", "--team", id, "--member", "W1")
	t.Setenv("NAKAMA_FAKE_REX_DIALOG", pane)
	t.Setenv("NAKAMA_START_WAIT_SECONDS", "1")
	out := e.mustFail("wake", "--team", id, "--member", "W1")
	has(t, out, "startup_dialog", "原因码")
	eq(t, restPhase(e, id, "W1"), "waking", "保持 waking")
	t.Setenv("NAKAMA_FAKE_REX_DIALOG", "")
	before := rexSendCount(e)
	e.mustRun("wake", "--team", id, "--member", "W1")
	eq(t, rexSendCount(e), before, "处理后只观测")
	eq(t, restPhase(e, id, "W1"), "", "清除")
}

// 离开时长从收起完成算起：恢复期间的阶段切换不重置它，卡住判断则按阶段起点。
func TestRestAwayDurationSurvivesWaking(t *testing.T) {
	for _, path := range []string{"wake", "relaunch", "enter"} {
		t.Run(path, func(t *testing.T) {
			e, id := restEnv(t)
			pane := rexPane(e, id, "O1")
			e.mustRun("rest", "--team", id, "--member", "O1")
			if path == "relaunch" {
				e.restKillWaiter(id, "O1")
			}
			old := time.Now().Add(-3*time.Hour - time.Minute).UTC().Format(time.RFC3339)
			e.rexTeamEdit(id, func(m map[string]any) {
				rest := rexRole(m, "O1")["rest"].(map[string]any)
				rest["at"], rest["phase_at"] = old, old
			})
			t.Setenv("NAKAMA_FAKE_REX_DIALOG", pane)
			t.Setenv("NAKAMA_START_WAIT_SECONDS", "1")
			if path == "enter" {
				os.WriteFile(filepath.Join(e.root, "enter-"+pane), nil, 0o644)
				waitFor(t, func() bool { return restPhase(e, id, "O1") == "waking" })
			} else {
				e.mustFail("wake", "--team", id, "--member", "O1")
			}
			rest := restRole(e, id, "O1")["rest"].(map[string]any)
			eq(t, rest["at"], any(old), "at 不变")
			eq(t, rest["phase_at"] != old, true, "phase_at 更新")
			hasNot(t, e.mustRun("attention"), "rest_unfinished", "刚进入 waking 不算卡住")
			e.rexCaller(pane)
			_, out := e.runIn(`{"source":"resume"}`, "compact-hint", "--team", id)
			has(t, out, "离开时长：3h", "离开时长")
			e.rexTeamEdit(id, func(m map[string]any) { rexRole(m, "O1")["rest"].(map[string]any)["phase_at"] = old })
			has(t, e.mustRun("attention"), "rest_unfinished", "停在 waking 太久")
		})
	}
}

// 整组收起后 Rex 重启：不提示重绑；只要有一个成员没收起，照常提示。
func TestRestAllRestedNeedsNoRebind(t *testing.T) {
	for _, keys := range [][]string{{"O1", "W1", "A1"}, {"O1", "W1"}} {
		e, id := restEnv(t)
		for _, k := range keys {
			e.mustRun("rest", "--team", id, "--member", k)
			e.restKillWaiter(id, k)
		}
		e.rexEditState(func(st *fakeRexState) {
			for _, b := range st.Blocks {
				b.Pid += 1000
			}
		})
		out := e.mustRun("attention")
		if len(keys) == 3 {
			hasNot(t, out, "rebind_needed", "整组收起")
		} else {
			has(t, out, "rebind_needed", "有未收起成员")
		}
	}
}

// 让收起成员与其余成员都经历一次 Rex 重启：等待进程没了、引擎退出、终端换新。
func (e *tenv) restRestart(id string, rested ...string) {
	e.t.Helper()
	for _, k := range rested {
		e.restKillWaiter(id, k)
	}
	e.rexRestart()
	e.rexRestartPids()
}

// 有人收起时重绑要能做完；之后收起的成员照样能唤醒并收到消息。
func TestRestRebindCompletesWithRestingMember(t *testing.T) {
	for _, c := range []struct {
		name string
		args func(id string) []string
	}{
		{"单组", func(id string) []string { return []string{"rebind", "--team", id, "--confirm-anchor", "pid:5001100"} }},
		{"批量", func(string) []string { return []string{"rebind", "--all", "--yes"} }},
		{"停用另一成员", func(id string) []string {
			return []string{"rebind", "--team", id, "--confirm-anchor", "pid:5001100", "--retire", "A1"}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, id := restEnv(t)
			e.mustRun("rest", "--team", id, "--member", "W1")
			e.restRestart(id, "W1")
			out := e.mustRun(c.args(id)...)
			eq(t, e.rexTeamMap(t, id)["rebind_pending"] == nil, true, "计划已提交："+out)
			eq(t, restPhase(e, id, "W1"), "rested", "重绑不唤醒收起成员")
			e.rexCaller(rexPane(e, id, "O1"))
			ok, sent := e.restSend(id, "W1", "hello")
			if !ok {
				t.Fatal(sent)
			}
			has(t, sent, "delivery=SENT", "唤醒后送达")
		})
	}
}

// 计划落盘后、提交前收起成员被唤醒，同一份计划仍能完成；锚点记录不被 wake 改动。
func TestRestRebindSurvivesWakeWhilePending(t *testing.T) {
	e, id := restEnv(t)
	e.mustRun("rest", "--team", id, "--member", "W1")
	e.restRestart(id, "W1")
	var out syncBuf
	a := &app{stdout: &out, stderr: &out, root: e.repoRoot, st: newStore(), in: bufio.NewReader(strings.NewReader(""))}
	a.hookBeforeCommit = func() { a.stop.Store(true) }
	_ = a.dispatch([]string{"rebind", "--team", id, "--confirm-anchor", "pid:5001100"})
	a.unlockAll()
	plan, _ := e.rexTeamMap(t, id)["rebind_pending"].(map[string]any)
	eq(t, fmt.Sprint(plan["rested"]), "[W1]", "计划记下跳过的成员："+out.String())
	anchor := fmt.Sprint(e.rexTeamMap(t, id)["anchor"])
	e.mustRun("wake", "--team", id, "--member", "W1")
	eq(t, fmt.Sprint(e.rexTeamMap(t, id)["anchor"]), anchor, "有计划时不动锚点")
	e.mustRun("rebind", "--team", id)
	eq(t, e.rexTeamMap(t, id)["rebind_pending"] == nil, true, "计划已提交")
}

// 没有记进计划的缺失成员仍判损坏。
func TestRestRebindPlanStillRequiresOtherMembers(t *testing.T) {
	e, id := restEnv(t)
	team := mustLoadRex(t, id)
	p := &RebindPlan{OpID: "1", AnchorOld: team.Anchor.TerminalID, AnchorNew: team.Anchor.TerminalID, Steps: []RebindStep{}, Rested: []string{"W1"}}
	if err := validatePlanAgainstTeam(team, p); err == nil {
		t.Fatal("O1、A1 没有步骤应判损坏")
	}
	_ = e
}

func mustLoadRex(t *testing.T, id string) *Team {
	t.Helper()
	team, err := newStore().sub("rex").load(id)
	if err != nil {
		t.Fatal(err)
	}
	return team
}

// 锚点就是收起成员的 pane：计划不改锚点，也能做完。
func TestRestRebindWithRestingAnchorMember(t *testing.T) {
	e, id := restEnv(t)
	e.rexTeamEdit(id, func(m map[string]any) {
		w, an := rexRole(m, "W1"), m["anchor"].(map[string]any)
		an["pane_id"], an["terminal_id"] = w["pane"], w["identity"].(map[string]any)["terminal_id"]
	})
	e.mustRun("rest", "--team", id, "--member", "W1")
	e.restRestart(id, "W1")
	out := e.mustRun("rebind", "--team", id)
	eq(t, e.rexTeamMap(t, id)["rebind_pending"] == nil, true, "计划已提交："+out)
}

// 整组收起后 Rex 重启：恢复成员时单独的 shell 锚点一并采用新终端，之后不再提示重绑。
func TestRestWakeAdoptsStandaloneAnchor(t *testing.T) {
	e, _, p, _ := panelRexEnv(t)
	id := p.sel.key.id
	restReady(e, id, "O1", "W1")
	e.mustRun("rest", "--team", id)
	e.restRestart(id, "O1", "W1")
	e.mustRun("wake", "--team", id, "--member", "O1")
	e.rexCaller(rexPane(e, id, "O1"))
	ok, sent := e.restSend(id, "W1", "hello")
	if !ok {
		t.Fatal(sent)
	}
	anchor := e.rexTeamMap(t, id)["anchor"].(map[string]any)
	eq(t, anchor["terminal_id"], any("pid:5001100"), "锚点采用新终端")
	eq(t, strings.Contains(e.mustRun("attention"), "rebind_needed"), false, "不提示重绑")
	has(t, e.mustRun("status", "--team", id), "binding=bound", "状态")
	hasNot(t, e.mustRun("status", "--team", id), "binding=candidate", "锚点 bound")
	p.reload()
	p.load()
	hasNot(t, p.screen(100), "需要你", "面板不归到需要你")
}

// 锚点带 identity 且不是被唤醒的成员时，wake 不改它。
func TestRestWakeLeavesAnchorWithIdentity(t *testing.T) {
	e, id := restEnv(t)
	e.rexTeamEdit(id, func(m map[string]any) {
		an := m["anchor"].(map[string]any)
		an["identity"] = map[string]any{"pane_id": an["pane_id"], "terminal_id": an["terminal_id"], "kind": "claude", "session": "other"}
	})
	before := fmt.Sprint(e.rexTeamMap(t, id)["anchor"])
	e.mustRun("rest", "--team", id, "--member", "W1")
	e.restRestart(id, "W1")
	e.mustRun("wake", "--team", id, "--member", "W1")
	eq(t, fmt.Sprint(e.rexTeamMap(t, id)["anchor"]), before, "锚点不变")
}

// 引擎退出后提示符上可能有半行输入：等待命令之前先清行。
func TestRestClearsLineBeforeWaitLine(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	e.mustRun("rest", "--team", id, "--member", "W1")
	clear, wait := -1, -1
	for i, l := range e.rexCalls() {
		if strings.Contains(l, "send-key -s "+fakeRexSession+" -b "+pane+" ctrl+e ctrl+u") {
			clear = i
		}
		if strings.Contains(l, "send -s "+fakeRexSession+" -b "+pane+" ") && strings.Contains(l, " rest-wait ") {
			wait = i
		}
	}
	if clear < 0 || clear > wait {
		t.Fatalf("应先清行（%d）再输入等待命令（%d）", clear, wait)
	}
}

// 停在 stopping 时 Rex 重启并把原会话拉起来：rest 与 wake 都指向同一条出路，照做能完成。
func TestRestStoppingAfterRestartHasWayOut(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	restExitWait, restWaiterWait = 100*time.Millisecond, 100*time.Millisecond
	t.Setenv("NAKAMA_FAKE_REX_EXIT_IGNORE", pane)
	e.mustFail("rest", "--team", id, "--member", "W1")
	e.restBlock(pane, func(b *fakeRexBlock) { b.Pid += 1000 })
	e.rexSetAgent(pane, restSession(e, id, "W1"))
	for _, cmd := range []string{"rest", "wake"} {
		out := e.mustFail(cmd, "--team", id, "--member", "W1")
		has(t, out, "手工 /exit", cmd)
		has(t, out, "rest --team "+id+" --member W1", cmd)
	}
	e.restBlock(pane, func(b *fakeRexBlock) {
		os.Remove(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "sessions", fmt.Sprintf("%d.json", b.Prog.OwnerPID)))
		b.Prog, b.Fg = nil, "-zsh"
	})
	restExitWait, restWaiterWait = 2*time.Second, 5*time.Second
	e.mustRun("rest", "--team", id, "--member", "W1")
	eq(t, restPhase(e, id, "W1"), "rested", "收起完成")
}

// fakeRole 是假 Rex 里跑着该进程的成员，任一编组。
func fakeRole(pid int) (engine string, pct int) {
	st := newStore().sub("rex")
	files, _ := filepath.Glob(filepath.Join(st.teamsDir(), "*.json"))
	for _, f := range files {
		team, err := st.load(strings.TrimSuffix(filepath.Base(f), ".json"))
		if err != nil {
			continue
		}
		for key := range team.Roles {
			r := team.role(key)
			if got, ok := rex.New().AgentPID(string(r.Pane)); ok && got == pid {
				return r.Engine, r.NativeCompactPct
			}
		}
	}
	return "", 0
}

func fakeArgv(pid int) []string {
	argv := []string{"claude"}
	raw, _ := fakeRole(pid)
	if g, ok := parseEngine(raw); ok {
		if g.model != "" {
			argv = append(argv, "--model", g.model)
		}
		if g.effort != "" {
			argv = append(argv, "--effort", g.effort)
		}
	}
	return argv
}

func fakeEnv(pid int) string {
	if _, pct := fakeRole(pid); pct > 0 {
		return fmt.Sprintf("claude CLAUDE_AUTOCOMPACT_PCT_OVERRIDE=%d", pct)
	}
	return "claude CLAUDE_AUTOCOMPACT_PCT_OVERRIDE=40"
}

// 结果不明的作废请求挡着自动收起；人工核对后登记为未送达即放行。
func TestRestAllowsAfterVoidedUnknownIsRecorded(t *testing.T) {
	e, id := restEnv(t)
	dir := filepath.Join(fmt.Sprint(e.rexTeamMap(t, id)["task_dir"]), "t9")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "O1-000.md"), []byte("x\n"), 0o600)
	var ledger []byte
	for _, m := range []message{
		{Req: "t9/O1-000", From: "O1", To: "W1", Title: "x", At: "2026-01-01T00:00:00Z", File: filepath.Join(dir, "O1-000.md"), Delivery: "UNKNOWN", Fields: map[string]string{"reply": "async"}},
		{Req: "t9/O1-001", From: "O1", To: "W1", Title: "取消", At: "2026-01-01T00:00:00Z", Delivery: "SENT", Fields: map[string]string{"cancels": "t9/O1-000"}},
	} {
		row, _ := json.Marshal(m)
		ledger = append(append(ledger, row...), '\n')
	}
	os.WriteFile(filepath.Join(dir, ledgerName), ledger, 0o600)
	e.rexCaller(rexPane(e, id, "O1"))
	has(t, e.mustFail("rest", "--team", id, "--member", "W1"), "open_request", "登记前挡住")
	out := e.mustFail("send", "--team", id, "--from", "O1", "--resend", "t9/O1-000")
	has(t, out, "不再补投", "登记")
	e.mustRun("rest", "--team", id, "--member", "W1")
}
