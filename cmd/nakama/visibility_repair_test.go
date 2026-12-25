package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func (e *tenv) attention(t *testing.T) statusDoc {
	t.Helper()
	ok, out, stderr := e.runSplit("attention", "--json")
	if !ok {
		t.Fatalf("attention: %s", stderr)
	}
	return parseDoc(t, out)
}

// 视图采集之后、锁探测之前状态已经变化：不能按旧数据列出。
func TestAttentionRereadsAfterProbe(t *testing.T) {
	e, id, _ := sendSetup(t, false)
	a := e.spawnApp(&[][]string{})
	collect := func() *teamView { return a.collectTeam(mustLoad(t, id), statusOpts{}) }
	listed := func(v *teamView) string {
		return strings.Join(attentionKinds(statusDoc{Items: a.attentionFor(v)}), " ")
	}
	row := func(req, delivery string) {
		writeLedgerRow(t, e, id, "op", message{Req: req, From: "O1", To: "W1", Title: "x", Delivery: delivery, At: stallAt(0)})
	}
	row("op/O1-000", "NOT_SENT")
	row("op/O1-001", "UNKNOWN")
	v := collect()
	eq(t, listed(v), "undelivered@W1 unknown_delivery@W1", "仍成立")
	row("op/O1-000", "SENT")
	row("op/O1-001", "SENT")
	eq(t, listed(v), "", "探测前已送达")

	pending := func(op string) {
		e.stateSet(func(m map[string]any) {
			m["pending"] = map[string]any{"op_id": op, "role": "W1", "step": "prompt", "delivery": "UNKNOWN"}
		})
	}
	pending("1")
	v = collect()
	eq(t, listed(v), "pending_side_effect@W1", "仍成立")
	pending("2")
	eq(t, listed(v), "", "已是另一个操作")
	e.stateSet(func(m map[string]any) { m["pending"] = nil })
	eq(t, listed(v), "", "探测前已结清")

	tm := mustLoad(t, id)
	r := tm.role("W1")
	tm.RebindPending = &RebindPlan{OpID: "1", At: stallAt(0), Steps: []RebindStep{{Role: "W1", Pane: string(r.Pane), Name: r.Name, Old: *r.Identity, New: *r.Identity}}}
	if err := newStore().save(tm); err != nil {
		t.Fatal(err)
	}
	v = collect()
	has(t, listed(v), "rebind_needed:plan_unfinished", "仍成立")
	if err := a.lock("team-"+id, "rebind"); err != nil {
		t.Fatal(err)
	}
	hasNot(t, listed(v), "plan_unfinished", "rebind 运行中")
	a.unlockAll()
	tm.RebindPending = nil
	if err := newStore().save(tm); err != nil {
		t.Fatal(err)
	}
	hasNot(t, listed(v), "plan_unfinished", "探测前已完成")
}

func TestManualWaiterIsTheWaiter(t *testing.T) {
	e, id, body := sendSetup(t, true)
	screen := filepath.Join(e.root, "composer.txt")
	os.WriteFile(screen, []byte(claudeAsk), 0o644)
	t.Setenv("FAKE_COMPOSER_FILE", screen)
	t.Setenv("FAKE_STATUS", "done")
	var sent, manual, spawned []string
	var spawns [][]string
	e.runNotify(&sent, &spawns, "send", "--team", id, "--from", "O1", "--task", "op", "--to", "A1", "--title", "审查", "--file", body)
	eq(t, len(spawns), 1, "派生")
	a := e.spawnApp(&[][]string{})
	path := a.waiterLockPath("resend-op/O1-000")
	done := make(chan string)
	go func() {
		ok, out := e.runNotify(&manual, nil, "send", "--team", id, "--from", "O1", "--resend", "op/O1-000", "--wait-idle", "20s")
		if !ok {
			t.Error(out)
		}
		done <- out
	}()
	for deadline := time.Now().Add(10 * time.Second); !flockHeld(path); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("手动等待者未持锁")
		}
	}
	hasNot(t, strings.Join(attentionKinds(e.attention(t)), " "), "undelivered", "有手动等待者的 NOT_SENT 不列出")
	ok, out := e.runNotify(&spawned, nil, spawns[0]...)
	eq(t, ok, true, out)
	hasNot(t, out, "delivery=", "派生的等待者静默退出")
	os.WriteFile(screen, nil, 0o644)
	has(t, <-done, "delivery=SENT", "照常投递")
	eq(t, len(sent)+len(manual)+len(spawned), 1, strings.Join(append(manual, spawned...), "\n"))

	// 另一进程持有等待者锁：照常等待与放弃通知，只是不发“等待答复”。
	old := awaitingUserCap
	awaitingUserCap = 200 * time.Millisecond
	t.Cleanup(func() { awaitingUserCap = old })
	os.WriteFile(screen, []byte(claudeAsk), 0o644)
	e.runNotify(&sent, &[][]string{}, "send", "--team", id, "--from", "O1", "--task", "op", "--to", "A1", "--title", "二", "--file", body)
	release := holdFlock(t, a.waiterLockPath("resend-op/O1-001"), syscall.LOCK_EX)
	defer release()
	var notes []string
	e.runNotify(&notes, nil, "send", "--team", id, "--from", "O1", "--resend", "op/O1-001", "--wait-idle", "1s")
	eq(t, len(notes), 1, strings.Join(notes, "\n"))
	has(t, notes[0], "后台补投已放弃", "只有放弃通知")
}

func TestResendGiveUpReasons(t *testing.T) {
	e, id, body := ccWorkerSetup(t)
	send := []string{"send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "x", "--file", body}
	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	e.runWith(&[][]string{}, send...)
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	var notes []string
	t.Setenv("FAKE_PROMPT_ERROR", "boom")
	_, out := e.runNotify(&notes, nil, "send", "--team", id, "--from", "O1", "--resend", "op/O1-000", "--wait-idle", "2s")
	has(t, out, "delivery=UNKNOWN", "前提")
	eq(t, len(notes), 1, strings.Join(notes, "\n"))
	has(t, notes[0], "结果不明", "不能说成未送达")
	hasNot(t, notes[0], "未送达", "不能说成未送达")
	t.Setenv("FAKE_PROMPT_ERROR", "")
	e.run(append(send, "--no-deliver")...)
	notes = nil
	_, out = e.runNotify(&notes, nil, "send", "--team", id, "--from", "O1", "--resend", "op/O1-001", "--wait-idle", "1s")
	has(t, out, "SYNC", "前提")
	eq(t, len(notes), 0, "SYNC 不通知")
}

func TestStatusJSONCompactionCounts(t *testing.T) {
	e := newEnv(t)
	e.config("codex")
	t.Setenv("CODEX_HOME", e.root)
	t.Setenv("NAKAMA_FAKE_SESSION_ON_PROMPT", "1")
	e.mustRun("up", "--advisor", "cc")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	e.mustRun("send", "--team", id, "--from", "O1", "--to", "W1", "--task", "op", "--file", e.ctx, "--title", "t")
	writeFile(t, filepath.Join(e.root, "sessions/2026/12/02", "rollout-test-"+e.ident("W1").Session+".jsonl"),
		lines(codexCompacted, codexCompacted))
	goldenSession(t, e, "A1", "sess-a1")
	writeFile(t, filepath.Join(e.root, ".claude/projects/-proj/sess-a1.jsonl"), lines(claudeUsage, claudeBoundary, claudeUsage))
	_, out, _ := e.runSplit("status", "--json")
	got := map[string]any{}
	for _, raw := range parseDoc(t, out).Teams[0]["members"].([]any) {
		m := raw.(map[string]any)
		got[m["key"].(string)] = m["native_compactions_seen"]
		if m["key"] == "A1" && m["context"].(map[string]any)["used"] == nil {
			t.Fatalf("前提：claude 记录须读到：%v", m["context"])
		}
		if m["key"] == "W1" {
			eq(t, m["context"].(map[string]any)["used"], nil, "前提：压缩后尚无读数")
		}
	}
	eq(t, got["W1"], any(float64(2)), "codex 保留计数")
	eq(t, got["A1"], nil, "claude 不计数")
}

func TestAttentionUnreadableStateDir(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root 不受目录权限限制")
	}
	for _, rt := range []string{"herdr", "rex"} {
		t.Run(rt, func(t *testing.T) {
			e := newEnv(t)
			e.config("normal")
			dir := newStore().sub(rt).teamsDir()
			os.MkdirAll(dir, 0o700)
			if err := os.Chmod(dir, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(dir, 0o700) })
			eq(t, errorCodes(e.attention(t)), "runtime_list", "attention")
			_, out, _ := e.runSplit("status", "--json")
			eq(t, errorCodes(parseDoc(t, out)), "runtime_list", "status --json")
			_, text, stderr := e.runSplit("attention")
			has(t, stderr, "ERROR", "文本模式报错")
			has(t, text, "另有编组读取失败", "不能说没有事项")
		})
	}
}

func TestAttentionCrossTeamBlocked(t *testing.T) {
	e, a, b, body := crossSetup(t)
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	e.mustRun("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步", "--file", body, "--reply", "async")
	t.Setenv("HERDR_PANE_ID", ownerPane(t, b))
	e.mustRun("send", "--team", b, "--task", "tb", "--to-team", a, "--responds-to", "op/O1-000", "--status", "BLOCKED", "--title", "受阻", "--file", body)
	found := false
	for _, x := range e.attention(t).Items {
		if x.TeamID == a && x.Kind == "blocked" {
			found = true
			in := readLedger(filepath.Join(mustLoad(t, a).TaskDir, inboxDirName))
			last := in[len(in)-1]
			eq(t, x.Command, last.File, "指向回报正文")
			eq(t, *x.Since, last.At, "回报时间")
		}
	}
	eq(t, found, true, "列出")
}

func TestNotifyDialogRefusalNonClaude(t *testing.T) {
	e := newEnv(t)
	e.config("codex")
	t.Setenv("CODEX_HOME", e.root)
	t.Setenv("NAKAMA_FAKE_SESSION_ON_PROMPT", "1")
	e.mustRun("up", "--advisor", "cc")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	writeFile(t, filepath.Join(e.root, "sessions/2026/12/02", "rollout-test-"+e.ident("W1").Session+".jsonl"), nil)
	t.Setenv("FAKE_PROMPT_ERROR", "agent_blocked")
	for _, c := range []struct {
		to   string
		want int
	}{{"W1", 1}, {"A1", 0}} {
		var notes []string
		var spawns [][]string
		_, out := e.runNotify(&notes, &spawns, "send", "--team", id, "--from", "O1", "--task", "op", "--to", c.to, "--title", "x", "--file", e.ctx)
		eq(t, len(spawns), 1, c.to+" 派生 "+out)
		eq(t, len(notes), c.want, c.to+" "+out)
	}
}

func TestNotifyUpdateGiveUpOnlyWhenWaiting(t *testing.T) {
	e, id, _ := ccWorkerSetup(t)
	a := e.spawnApp(&[][]string{})
	a.notify = func(string, string) {}
	queued := func(team string) int {
		a.notes = nil
		a.notifyUpdateGiveUp(team)
		return len(a.notes)
	}
	eq(t, queued(id), 0, "无人待收")
	eq(t, queued("gone"), 0, "编组已不存在")
	writeFile(t, newStore().file("broken"), []byte("{broken"))
	eq(t, queued("broken"), 1, "读不出状态")
}

func TestAttentionDuplicateTeamID(t *testing.T) {
	e, id, _ := sendSetup(t, false)
	writeLedgerRow(t, e, id, "op", message{Req: "op/O1-000", From: "O1", To: "W1", Title: "x", Delivery: "UNKNOWN", At: stallAt(0)})
	for _, x := range e.attention(t).Items {
		hasNot(t, x.Command, "NAKAMA_RUNTIME=", "不重名不加")
	}
	raw, _ := os.ReadFile(newStore().file(id))
	var m map[string]any
	json.Unmarshal(raw, &m)
	m["schema_version"], m["runtime"], m["spec_version"] = 7, "rex", "1"
	delete(m, "task_dir")
	b, _ := json.Marshal(m)
	writeFile(t, newStore().sub("rex").file(id), b)
	seen := 0
	for _, x := range e.attention(t).Items {
		if x.Runtime == "herdr" && x.Kind == "unknown_delivery" {
			seen++
			has(t, x.Command, "NAKAMA_RUNTIME=herdr ", "重名须指定运行时")
		}
	}
	eq(t, seen, 1, "herdr 事项")
}

func TestPresetAndRuntimeErrors(t *testing.T) {
	e := newEnv(t)
	e.rawConfig(`{"default_profile":{"owner":"cc","worker":"cc","advisor":"none","engine_map":{"cc":"cc"}}}`)
	has(t, e.mustFail("up", "--preset", "review"), "default_profile.advisor", "指明配置项")
	t.Setenv("NAKAMA_RUNTIME", "bogus")
	_, out, _ := e.runSplit("status", "--json", "--repo")
	eq(t, errorCodes(parseDoc(t, out)), "bad_runtime", "--repo")
}

func TestAttentionHostBlocked(t *testing.T) {
	e, _, _ := ccWorkerSetup(t)
	goldenSession(t, e, "W1", "sess-w1")
	t.Setenv("FAKE_STATUS", "blocked")
	var reasons []string
	for _, x := range e.attention(t).Items {
		if x.Kind == "awaiting_user" {
			reasons = append(reasons, *x.Member+":"+*x.Reason)
		}
	}
	has(t, strings.Join(reasons, " "), "W1:host_blocked", "按宿主状态列出")
}

// 只读采集每次运行只列举一次 block；发送仍逐次查询。
func TestRexCollectorListsOnce(t *testing.T) {
	e, id := rexUpInit(t)
	copyRexTeam(t, id, "a-second")
	ageTeams(t, id, "a-second")
	_, listedTeams, _ := e.runSplit("status", "--json")
	eq(t, len(parseDoc(t, listedTeams).Teams), 2, "两个编组都读得出")
	for _, args := range [][]string{{"attention", "--json"}, {"status"}, {"status", "--json"}} {
		before := e.rexCount("session.list_blocks")
		e.runSplit(args...)
		eq(t, e.rexCount("session.list_blocks")-before, 1, strings.Join(args, " "))
	}
	body := filepath.Join(e.root, "draft.md")
	writeFile(t, body, []byte("x\n"))
	before := e.rexCount("session.list_blocks")
	e.rexCaller(rexPane(e, id, "O1"))
	_, sent := e.run("send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "x", "--file", body)
	t.Log(sent)
	if n := e.rexCount("session.list_blocks") - before; n < 2 {
		t.Fatalf("send 须逐次查询：%d", n)
	}
}

// 重绑与任务目录提示同样依赖锁：命令运行中或已提交时不按旧观测列出。
func TestAttentionRebindAndTaskDirFollowLock(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	a := e.spawnApp(&[][]string{})
	a.useRuntime("rex")
	load := func() *Team {
		tm, err := a.st.load(id)
		if err != nil {
			t.Fatal(err)
		}
		return tm
	}
	if err := os.RemoveAll(load().TaskDir); err != nil {
		t.Fatal(err)
	}
	v := a.collectTeam(load(), statusOpts{})
	listed := func() string { return strings.Join(attentionKinds(statusDoc{Items: a.attentionFor(v)}), " ") }
	has(t, listed(), "rebind_needed:resumable@W1", "仍成立")
	has(t, listed(), "task_dir_missing", "仍成立")
	if err := a.lock("team-"+id, "rebind"); err != nil {
		t.Fatal(err)
	}
	eq(t, listed(), "", "命令运行中")
	a.unlockAll()
	tm := load()
	tm.TeamRev++
	if err := a.st.save(tm); err != nil {
		t.Fatal(err)
	}
	if err := a.createTaskDir(tm); err != nil {
		t.Fatal(err)
	}
	eq(t, listed(), "", "提交后 team_rev 已变、目录已重建")
}

// 认不出身份的 pane 里未必还是该成员：不按它列“等待答复”。
func TestAttentionSkipsUnverifiedAwaiting(t *testing.T) {
	e, id, _ := sendSetup(t, false)
	a := e.spawnApp(&[][]string{})
	v := a.collectTeam(mustLoad(t, id), statusOpts{})
	for i := range v.Members {
		v.Members[i].Status, v.Members[i].awaiting = "blocked", i == 0
		v.Members[i].Binding = "unverified"
	}
	eq(t, strings.Join(attentionKinds(statusDoc{Items: a.attentionFor(v)}), " "), "", "unverified 不列")
	for i := range v.Members {
		v.Members[i].Binding = "candidate"
	}
	has(t, strings.Join(attentionKinds(statusDoc{Items: a.attentionFor(v)}), " "), "awaiting_user@O1", "candidate 照列")
	has(t, strings.Join(attentionKinds(statusDoc{Items: a.attentionFor(v)}), " "), "awaiting_user@W1", "candidate 的 host_blocked 照列")
}
