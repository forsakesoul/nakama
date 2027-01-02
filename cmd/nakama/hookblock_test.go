package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func recordLine(v map[string]any) []byte {
	b, _ := json.Marshal(v)
	return append(b, '\n')
}

func recordStamp() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

func userRecord(prompt string) []byte {
	return recordLine(map[string]any{"type": "user", "timestamp": recordStamp(), "message": map[string]any{"role": "user",
		"content": "\n\n<pasted_content id=\"ab12\">\n" + prompt + "\n</pasted_content id=\"ab12\">\n"}})
}

func blockedRecord(prompt string, ending map[string]any) []byte {
	return recordLine(map[string]any{"type": "system", "subtype": "informational", "timestamp": recordStamp(), "isMeta": false,
		"content":            "UserPromptSubmit operation blocked by hook:\n[hook.sh]: 私有原因 SECRET-REASON\n\n\nOriginal prompt: " + prompt,
		"promptSubmitEnding": ending})
}

func blockedEnding() map[string]any {
	return map[string]any{"ending": map[string]any{"kind": "blocked_by_hook", "reason": "SECRET-REASON"}, "promptKept": false}
}

// appendRecord 由假 herdr 在收到 prompt 时调用，按 mode 写出收件人的记录。
func appendRecord(path, mode, prompt string) {
	var b []byte
	switch mode {
	case "blocked":
		b = blockedRecord(prompt, blockedEnding())
	case "accepted":
		b = userRecord(prompt)
	case "partial": // 末行没写完
		b = []byte(`{"type":"us`)
	case "nokept": // 缺 promptKept 不能当 false
		b = blockedRecord(prompt, map[string]any{"ending": map[string]any{"kind": "blocked_by_hook"}})
	case "quote": // 工具结果、子代理、正文中段引用，以及另一编组的同号消息
		b = recordLine(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "content": string(blockedRecord(prompt, blockedEnding()))}}}})
		b = append(b, userRecord("看看这段：\n"+prompt)...)
		b = append(b, blockedRecord("引用\n"+prompt, blockedEnding())...)
		b = append(b, blockedRecord(strings.Replace(prompt, "\nfile=", "\nfile=/other", 1), blockedEnding())...)
	default:
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	f.Write(b)
}

type hookEnv struct {
	*tenv
	id, body, record, worker string
}

// assignSession 让假宿主与编组状态都记下成员的会话号。
func assignSession(e *tenv, team, key, sess string) {
	e.t.Helper()
	tm := mustLoad(e.t, team)
	r := tm.role(key)
	r.Identity.Session = sess
	id := *r.Identity
	if err := newStore().save(tm); err != nil {
		e.t.Fatal(err)
	}
	// 同一 pane 上改名前的无名行会让按 pane 查询读不到任务名。
	rows := []nameRow{}
	for _, row := range readRows(e.names()) {
		if row.pane == id.PaneID {
			if strings.HasPrefix(row.key, "@") && r.Name != "" && key != "O1" {
				continue
			}
			row.sess = sess
		}
		rows = append(rows, row)
	}
	writeRows(e.names(), rows)
}

// hookSetup 建一个 Worker 为 cc、带会话记录的编组。
func hookSetup(t *testing.T) *hookEnv {
	t.Helper()
	return hookSetupWith(t, func(e *tenv) { e.config("ccworker") })
}

func hookSetupWith(t *testing.T, config func(*tenv)) *hookEnv {
	t.Helper()
	e := newEnv(t)
	config(e)
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	worker := mustLoad(t, id).role("W1").Name
	sess := "sess-worker"
	assignSession(e, id, "W1", sess)
	has(t, e.mustRun("status", "--team", id), "status=idle binding=bound", "前置")
	h := &hookEnv{tenv: e, id: id, worker: worker, body: filepath.Join(e.root, "draft.md"),
		record: filepath.Join(e.root, ".claude", "projects", "p", sess+".jsonl")}
	os.WriteFile(h.body, []byte("正文\n"), 0o644)
	os.MkdirAll(filepath.Dir(h.record), 0o755)
	os.WriteFile(h.record, []byte("{}\n"), 0o644)
	t.Setenv("NAKAMA_FAKE_RECORD", h.record)
	return h
}

func (h *hookEnv) send(extra ...string) (bool, string) {
	return h.run(append([]string{"send", "--team", h.id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "派单", "--file", h.body, "--reply", "async"}, extra...)...)
}

func (h *hookEnv) rows() []message {
	tm := mustLoad(h.t, h.id)
	return readLedger(filepath.Join(tm.TaskDir, "op"))
}

func TestHookBlockedSettlesOnceAsNotSent(t *testing.T) {
	h := hookSetup(t)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	ok, out := h.send()
	if ok {
		t.Fatalf("应非零：%s", out)
	}
	has(t, out, "delivery=NOT_SENT", "拒绝即未送达")
	has(t, out, "UserPromptSubmit hook", "说明原因类别")
	has(t, out, "--resend op/O1-000", "给出补投")
	hasNot(t, out, "SECRET-REASON", "不带 hook 原因")
	for _, r := range h.rows() {
		if r.Delivery == "SENT" {
			t.Fatalf("不得先记 SENT：%+v", h.rows())
		}
	}
	if last := h.rows()[len(h.rows())-1]; last.Delivery != "NOT_SENT" || last.Note != noteHookBlocked {
		t.Fatalf("末行 %+v", last)
	}
	b, _ := json.Marshal(h.rows())
	hasNot(t, string(b), "SECRET-REASON", "台账不带原因")
	st := h.mustRun("status", "--team", h.id)
	has(t, st, "被收件人的 UserPromptSubmit hook 拦下", "status 提示")
	hasNot(t, st, "SECRET-REASON", "status 不带原因")
	has(t, h.mustRun("attention"), "undelivered reason=hook_blocked", "attention 原因码")

	before := len(h.prompts(h.worker))
	out = h.mustFail("send", "--team", h.id, "--from", "O1", "--resend", "op/O1-000", "--wait-idle", "1s")
	has(t, out, "不自动补投", "后台补投拒绝")
	eq(t, len(h.prompts(h.worker)), before, "没有再次提交")

	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "accepted")
	has(t, h.mustRun("send", "--team", h.id, "--from", "O1", "--resend", "op/O1-000"), "delivery=SENT", "人工补投")
	hasNot(t, h.mustRun("status", "--team", h.id), "hook 拦下", "补投成功后不再提示")
	_, _, delivered := indexLedger(h.rows())
	if len(delivered) != 1 || delivered[0].deliveredFrom != len(h.rows()) && delivered[0].deliveredFrom != len(h.rows())-1 {
		t.Fatalf("生效起点应是成功那次：%+v", delivered)
	}
}

// 有结论就立即结算；证据不足维持 SENT。
func TestHookProbeConclusions(t *testing.T) {
	old := hookProbeWait
	t.Cleanup(func() { hookProbeWait = old })
	for _, c := range []struct {
		mode  string
		waits bool
	}{{"accepted", false}, {"nokept", true}, {"quote", true}, {"silent", true}} {
		t.Run(c.mode, func(t *testing.T) {
			h := hookSetup(t)
			hookProbeWait = 20 * time.Second
			if c.waits {
				hookProbeWait = 300 * time.Millisecond
			}
			t.Setenv("NAKAMA_FAKE_RECORD_MODE", c.mode)
			start := time.Now()
			ok, out := h.send()
			if !ok || !strings.Contains(out, "delivery=SENT") {
				t.Fatalf("应维持 SENT：%s", out)
			}
			if took := time.Since(start); took > 10*time.Second || c.waits && took < 300*time.Millisecond {
				t.Fatalf("用时 %v", took)
			}
		})
	}
	t.Run("no-record", func(t *testing.T) {
		h := hookSetup(t)
		hookProbeWait = 20 * time.Second
		os.Remove(h.record)
		start := time.Now()
		has(t, h.mustRun("send", "--team", h.id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "x", "--file", h.body), "delivery=SENT", "读不到记录")
		if time.Since(start) > 10*time.Second {
			t.Fatal("没有基准时不应等")
		}
	})
}

// hook 慢但最终放行、慢但最终拒绝。
func TestHookProbeWaitsForSlowHook(t *testing.T) {
	old := hookProbeWait
	t.Cleanup(func() { hookProbeWait = old })
	for _, mode := range []string{"accepted", "blocked"} {
		h := hookSetup(t)
		hookProbeWait = 20 * time.Second
		before := len(h.prompts(h.worker))
		done := make(chan struct{})
		go func() {
			defer close(done)
			for i := 0; i < 1000 && len(h.prompts(h.worker)) == before; i++ {
				time.Sleep(10 * time.Millisecond)
			}
			time.Sleep(300 * time.Millisecond)
			p := h.prompts(h.worker)
			appendRecord(h.record, mode, p[len(p)-1])
		}()
		_, out := h.send()
		<-done
		want := map[string]string{"accepted": "delivery=SENT", "blocked": "delivery=NOT_SENT"}[mode]
		has(t, out, want, mode)
	}
}

func TestHookBlockedSyncRequest(t *testing.T) {
	h := hookSetup(t)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	reads := h.count("agent", "read")
	ok, out := h.run("send", "--team", h.id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "确认", "--file", h.body, "--reply", "sync")
	if ok || !strings.Contains(out, "delivery=NOT_SENT") {
		t.Fatalf("%v %s", ok, out)
	}
	eq(t, h.count("agent", "read"), reads, "没送达就不回读")
}

// 超过等待上限才出现的拒绝只提示，不改台账；同一条后来被接收则提示消失。
func TestLateHookRejectionIsReportedOnly(t *testing.T) {
	h := hookSetup(t)
	ok, out := h.send()
	if !ok {
		t.Fatal(out)
	}
	p := h.prompts(h.worker)
	prompt := p[len(p)-1]
	n := len(h.rows())
	appendRecord(h.record, "blocked", prompt)

	st := h.mustRun("status", "--team", h.id)
	has(t, st, "op/O1-000 投递后被 UserPromptSubmit hook 拦下", "迟到拒绝提示")
	has(t, st, "--resend 'op/O1-000'", "给出补投")
	has(t, st, "发件人 O1 的 pane", "写明在哪运行")
	hasNot(t, st, "SECRET-REASON", "不带原因")
	has(t, h.mustRun("attention"), "undelivered reason=hook_blocked member=W1 req=op/O1-000", "attention")
	eq(t, len(h.rows()), n, "不改台账")
	release, locked := (&app{st: newStore()}).lockAttempt(mustLoad(t, h.id), "op/O1-000", 0)
	eq(t, locked, true, "前置")
	hasNot(t, h.mustRun("status", "--team", h.id), "hook 拦下", "正在补投时不列")
	hasNot(t, h.mustRun("attention"), "hook_blocked", "attention 同样")
	release()
	old := stallThreshold
	t.Cleanup(func() { stallThreshold = old })
	stallThreshold = 0
	has(t, h.mustRun("status", "--team", h.id), "这条投递后被 UserPromptSubmit hook 拦下，成员没有收到", "停滞给出原因")

	appendRecord(h.record, "accepted", prompt)
	hasNot(t, h.mustRun("status", "--team", h.id), "hook 拦下", "后来收到则消失")

	// 更新的投递也让旧拒绝失效。
	os.WriteFile(h.record, blockedRecord(prompt, blockedEnding()), 0o644)
	has(t, h.mustRun("status", "--team", h.id), "hook 拦下", "前置")
	time.Sleep(1100 * time.Millisecond)
	h.mustRun("send", "--team", h.id, "--from", "O1", "--resend", "op/O1-000")
	hasNot(t, h.mustRun("status", "--team", h.id), "hook 拦下", "更新的投递之后不再提示")
}

// RESULT_REPLAY 与 SYNC 答复照旧。
func TestHookProbeLeavesReplayAndSync(t *testing.T) {
	h := hookSetup(t)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "accepted")
	h.send()
	has(t, h.mustRun("send", "--team", h.id, "--from", "O1", "--resend", "op/O1-000"), "delivery=SENT", "补报")
	// 异步请求不能只落盘回复；这里回复一条没写 reply 的消息。
	h.mustRun("send", "--team", h.id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "通知", "--file", h.body)
	has(t, h.mustRun("send", "--team", h.id, "--from", "W1", "--task", "op", "--to", "O1", "--title", "完成", "--file", h.body, "--status", "DONE", "--responds-to", "op/O1-001", "--no-deliver"), "delivery=SYNC", "同步答复")
}

// 跨编组：发件台账先落账，再镜像到收件箱；迟到拒绝在收件编组提示，补投命令指向发件编组。
func TestHookBlockedCrossTeam(t *testing.T) {
	h := hookSetup(t)
	h.rawConfig(`{ "default_profile": { "owner": "cc/haiku:low", "worker": "codex/gpt-6.2-sol:medium", "advisor": "none" }, "projects": {} }`)
	t.Setenv("FAKE_ANCHOR_PANE", "w0:p99")
	h.mustRun("up")
	dst := newStore().findByAnchor("w0:p99")
	h.mustRun("init", "--team", dst)
	assignSession(h.tenv, dst, "O1", "sess-dst-owner")
	owner := mustLoad(t, dst).role("O1")
	t.Setenv("HERDR_PANE_ID", ownerPane(t, h.id))
	record := filepath.Join(h.root, ".claude", "projects", "p", owner.Identity.Session+".jsonl")
	os.WriteFile(record, []byte("{}\n"), 0o644)
	t.Setenv("NAKAMA_FAKE_RECORD", record)
	send := func(title string) (bool, string) {
		return h.run("send", "--team", h.id, "--task", "op", "--to-team", dst, "--title", title, "--file", h.body)
	}
	inbox := func() []message {
		dir, err := inboxDir(mustLoad(t, dst), false)
		if err != nil {
			t.Fatal(err)
		}
		return inboxLatest(readLedger(dir))
	}
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	if ok, out := send("被拒"); ok || !strings.Contains(out, "delivery=NOT_SENT") {
		t.Fatalf("%v %s", ok, out)
	}
	if r := inbox(); len(r) != 1 || r[0].Delivery != "NOT_SENT" || r[0].Note != noteHookBlocked {
		t.Fatalf("收件箱应镜像 NOT_SENT：%+v", r)
	}

	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "silent")
	if ok, out := send("迟到"); !ok {
		t.Fatal(out)
	}
	p := h.prompts(owner.Name)
	appendRecord(record, "blocked", p[len(p)-1])
	st := h.mustRun("status", "--team", dst)
	has(t, st, "op/O1-001 投递后被 UserPromptSubmit hook 拦下", "收件编组提示")
	has(t, st, "send --team "+h.id+" --resend", "命令指向发件编组")
	release, locked := (&app{st: newStore()}).lockAttempt(mustLoad(t, h.id), "op/O1-001", 0)
	eq(t, locked, true, "前置")
	hasNot(t, h.mustRun("status", "--team", dst), "hook 拦下", "发件编组正在补投时不列")
	release()

	// 发件台账读不出：仍提示被拦下，不给补投命令。
	ledger := filepath.Join(mustLoad(t, h.id).TaskDir, "op", ledgerName)
	saved, _ := os.ReadFile(ledger)
	os.WriteFile(ledger, append([]byte("坏行\n"), saved...), 0o600)
	st = h.mustRun("status", "--team", dst)
	has(t, st, "台账读不到，不给补投命令", "读不到")
	hasNot(t, st, "--resend", "不给命令")
	os.WriteFile(ledger, saved, 0o600)

	// 发件方替代了它：不再提示。
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "")
	writeLedgerRow(t, h.tenv, h.id, "op", message{Req: "op/O1-009", From: "O1", To: "W1", Title: "x", Delivery: "SENT", Fields: map[string]string{"cancels": "op/O1-001"}})
	hasNot(t, h.mustRun("status", "--team", dst), "hook 拦下", "已取消")
}

// 被拒后用户在收件人 pane 按回车：只登记不重投；期间的草稿拒绝不影响认定。
func TestHookBlockedThenSubmittedInPane(t *testing.T) {
	for _, via := range []string{"resend", "report", "wait-idle"} {
		t.Run(via, func(t *testing.T) {
			h := hookSetup(t)
			t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
			_, out := h.send()
			has(t, out, "按回车即可送达", "即时提示")
			has(t, out, "发件人 O1", "写明在哪运行")
			has(t, h.mustRun("status", "--team", h.id), "Ctrl-U", "status 提示")
			p := h.prompts(h.worker)
			// 一次没提交的补投失败会把末行改成别的原因。
			appendNotSent(t, h, "op/O1-000", "input_draft_or_unknown")
			t.Setenv("NAKAMA_FAKE_RECORD_MODE", "")
			before := len(p)
			appendRecord(h.record, "accepted", p[len(p)-1])
			st := h.mustRun("status", "--team", h.id)
			has(t, st, "已在收件人 pane 中送达", "status 认出")
			n := len(h.rows())
			has(t, h.mustRun("attention"), "登记，不会重复投递", "attention 认出")
			eq(t, len(h.rows()), n, "只读命令不写台账")
			switch via {
			case "resend":
				has(t, h.mustRun("send", "--team", h.id, "--from", "O1", "--resend", "op/O1-000"), "只做登记", "不重投")
			case "wait-idle":
				has(t, h.mustRun("send", "--team", h.id, "--from", "O1", "--resend", "op/O1-000", "--wait-idle", "1s"), "delivery=SENT", "不重投")
			case "report":
				h.mustRun("send", "--team", h.id, "--from", "W1", "--task", "op", "--to", "O1", "--title", "完成", "--file", h.body, "--status", "DONE", "--responds-to", "op/O1-000")
				has(t, h.mustRun("status", "--team", h.id), "messages=2 open=0", "回报结清请求")
			}
			eq(t, len(h.prompts(h.worker)), before, "没有重复投递")
			var sent []message
			for _, r := range h.rows() {
				if r.Req == "op/O1-000" && r.Delivery == "SENT" {
					sent = append(sent, r)
				}
			}
			if len(sent) != 1 || sent[0].Note != notePaneSubmitted {
				t.Fatalf("应恰好补记一条 SENT：%+v", h.rows())
			}
		})
	}
}

func appendNotSent(t *testing.T, h *hookEnv, req, note string) {
	t.Helper()
	sub := filepath.Join(mustLoad(t, h.id).TaskDir, "op")
	m := *lastRow(sub, req)
	m.Delivery, m.Note = "NOT_SENT", note
	writeLedgerRow(t, h.tenv, h.id, "op", m)
}

// 没按回车：补投照常提交。
func TestHookBlockedNotSubmittedStillResends(t *testing.T) {
	h := hookSetup(t)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.send()
	before := len(h.prompts(h.worker))
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "accepted")
	has(t, h.mustRun("send", "--team", h.id, "--from", "O1", "--resend", "op/O1-000"), "delivery=SENT", "补投")
	eq(t, len(h.prompts(h.worker)), before+1, "提交了一次")
}

// 补投等收件人空闲期间，用户在收件人 pane 里提交了：提交前再查一次，只登记。
func (h *hookEnv) submitDuringWait(t *testing.T, recipient, record, prompt, req string) {
	t.Helper()
	path := filepath.Join(h.root, "busy-prompt")
	writeFile(t, path, []byte(prompt))
	task, inst, _ := strings.Cut(req, "/")
	t.Setenv("NAKAMA_FAKE_BUSY_PROMPT", path)
	t.Setenv("NAKAMA_FAKE_BUSY_NAME", recipient)
	t.Setenv("NAKAMA_FAKE_BUSY_LOCK", filepath.Join(newStore().dir, "attempts", h.id, task, inst+".lock"))
	t.Setenv("NAKAMA_FAKE_RECORD", record)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "")
}

func TestHookBlockedSubmittedWhileResendWaits(t *testing.T) {
	for _, c := range []struct{ name, reply string }{{"resend", "async"}, {"resend-sync", "sync"}} {
		t.Run(c.name, func(t *testing.T) {
			h := hookSetup(t)
			t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
			h.send("--reply", c.reply)
			p := h.prompts(h.worker)
			h.submitDuringWait(t, h.worker, h.record, p[len(p)-1], "op/O1-000")
			args := []string{"send", "--team", h.id, "--from", "O1", "--resend", "op/O1-000"}
			has(t, h.mustRun(args...), "没有重复投递", "只登记")
			eq(t, len(h.prompts(h.worker)), len(p), "收件人只收到一次")
			rows := h.rows()
			if m := rows[len(rows)-1]; m.Delivery != "SENT" || m.Note != notePaneSubmitted {
				t.Fatalf("台账：%+v", rows)
			}
		})
	}
}

func TestHookBlockedCrossTeamSubmittedWhileResendWaits(t *testing.T) {
	for _, mode := range []string{"resend"} {
		t.Run(mode, func(t *testing.T) {
			h := hookSetup(t)
			h.rawConfig(`{ "default_profile": { "owner": "cc/haiku:low", "worker": "codex/gpt-6.2-sol:medium", "advisor": "none" }, "projects": {} }`)
			t.Setenv("FAKE_ANCHOR_PANE", "w0:p99")
			h.mustRun("up")
			dst := newStore().findByAnchor("w0:p99")
			h.mustRun("init", "--team", dst)
			assignSession(h.tenv, dst, "O1", "sess-dst-owner")
			owner := mustLoad(t, dst).role("O1")
			t.Setenv("HERDR_PANE_ID", ownerPane(t, h.id))
			record := filepath.Join(h.root, ".claude", "projects", "p", "sess-dst-owner.jsonl")
			os.WriteFile(record, []byte("{}\n"), 0o644)
			t.Setenv("NAKAMA_FAKE_RECORD", record)
			t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
			h.run("send", "--team", h.id, "--task", "op", "--to-team", dst, "--title", "请求", "--file", h.body, "--reply", "async")
			p := h.prompts(owner.Name)
			h.submitDuringWait(t, owner.Name, record, p[len(p)-1], "op/O1-000")
			args := []string{"send", "--team", h.id, "--resend", "op/O1-000"}
			has(t, h.mustRun(args...), "没有重复投递", "只登记")
			eq(t, len(h.prompts(owner.Name)), len(p), "收件人只收到一次")
			if m := lastRow(filepath.Join(mustLoad(t, h.id).TaskDir, "op"), "op/O1-000"); m.Delivery != "SENT" || m.Note != notePaneSubmitted {
				t.Fatalf("发件台账：%+v", m)
			}
			dir, _ := inboxDir(mustLoad(t, dst), false)
			if r := inboxFind(readLedger(dir), h.id+":O1", "op/O1-000"); r == nil || r.Delivery != "SENT" {
				t.Fatalf("收件箱镜像：%+v", r)
			}
		})
	}
}

// 另一处正持尝试锁补投时，回报不能落账；请求已结清则照常。
func TestHookBlockedReportWaitsForResend(t *testing.T) {
	swap(t, &inputLockWait, 100*time.Millisecond)
	h := hookSetup(t)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.send()
	p := h.prompts(h.worker)
	appendRecord(h.record, "accepted", p[len(p)-1])
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "")
	report := func() (bool, string) {
		return h.run("send", "--team", h.id, "--from", "W1", "--task", "op", "--to", "O1", "--title", "完成", "--file", h.body, "--status", "DONE", "--responds-to", "op/O1-000")
	}
	a := &app{st: newStore()}
	release, locked := a.lockAttempt(mustLoad(t, h.id), "op/O1-000", 0)
	eq(t, locked, true, "前置")
	n := len(h.rows())
	ok, out := report()
	eq(t, ok, false, out)
	has(t, out, "这条回报没有投递；稍后重试", "说明")
	eq(t, len(h.rows()), n, "什么都不写")
	m := *lastRow(filepath.Join(mustLoad(t, h.id).TaskDir, "op"), "op/O1-000")
	m.Delivery, m.Note = "SENT", notePaneSubmitted
	writeLedgerRow(t, h.tenv, h.id, "op", m)
	ok, out = report()
	eq(t, ok, true, out)
	release()
}

func TestHookBlockedCrossTeamReportWaitsForResend(t *testing.T) {
	swap(t, &inputLockWait, 100*time.Millisecond)
	h, dst, owner, record := hookCrossBlocked(t)
	p := h.prompts(owner.Name)
	appendRecord(record, "accepted", p[len(p)-1])
	t.Setenv("HERDR_PANE_ID", ownerPane(t, dst))
	release, locked := (&app{st: newStore()}).lockAttempt(mustLoad(t, h.id), "op/O1-000", 0)
	eq(t, locked, true, "前置")
	n := len(h.rows())
	args := []string{"send", "--team", dst, "--task", "op", "--to-team", h.id, "--responds-to", "op/O1-000", "--status", "DONE", "--title", "答复", "--file", h.body}
	ok, out := h.run(args...)
	eq(t, ok, false, out)
	has(t, out, "这条回报没有投递；稍后重试", "说明")
	eq(t, len(h.rows()), n, "发件台账不动")
	release()
	h.mustRun(args...)
}

// hookCrossBlocked：本组 Owner 发给另一编组 Owner 的请求被 hook 拦下。
func hookCrossBlocked(t *testing.T) (h *hookEnv, dst string, owner Role, record string) {
	t.Helper()
	h = hookSetup(t)
	h.rawConfig(`{ "default_profile": { "owner": "cc/haiku:low", "worker": "codex/gpt-6.2-sol:medium", "advisor": "none" }, "projects": {} }`)
	t.Setenv("FAKE_ANCHOR_PANE", "w0:p99")
	h.mustRun("up")
	dst = newStore().findByAnchor("w0:p99")
	h.mustRun("init", "--team", dst)
	assignSession(h.tenv, dst, "O1", "sess-dst-owner")
	owner = *mustLoad(t, dst).role("O1")
	t.Setenv("HERDR_PANE_ID", ownerPane(t, h.id))
	record = filepath.Join(h.root, ".claude", "projects", "p", "sess-dst-owner.jsonl")
	os.WriteFile(record, []byte("{}\n"), 0o644)
	t.Setenv("NAKAMA_FAKE_RECORD", record)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.run("send", "--team", h.id, "--task", "op", "--to-team", dst, "--title", "请求", "--file", h.body, "--reply", "async")
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "")
	return h, dst, owner, record
}

// 收件人一直在忙：outer 是等满一分钟仍忙，gate 是等完空闲、门内又忙。都要认 pane 里已提交。
func (h *hookEnv) busyAfterSubmit(t *testing.T, where, recipient, record, prompt, req string) {
	t.Helper()
	h.submitDuringWait(t, recipient, record, prompt, req)
	if where == "outer" {
		t.Setenv("FAKE_WORKING_SUFFIX", recipient)
		return
	}
	tm, key := mustLoad(t, h.id), "W1"
	if recipient != h.worker { // 跨编组收件人是另一组的 Owner
		tm, key = mustLoad(t, newStore().findByAnchor("w0:p99")), "O1"
	}
	lock, err := (&app{st: newStore()}).lockKey(*tm.role(key).Identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("NAKAMA_FAKE_BUSY_LOCK", filepath.Join(ltRoot(), "input", lock+".lock"))
	t.Setenv("NAKAMA_FAKE_BUSY_ON_GET", "1")
}

func TestHookBlockedSubmittedRecipientStillBusy(t *testing.T) {
	for _, where := range []string{"outer", "gate"} {
		t.Run(where, func(t *testing.T) {
			h := hookSetup(t)
			t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
			h.send()
			p := h.prompts(h.worker)
			h.busyAfterSubmit(t, where, h.worker, h.record, p[len(p)-1], "op/O1-000")
			has(t, h.mustRun("send", "--team", h.id, "--from", "O1", "--resend", "op/O1-000"), "没有重复投递", "只登记")
			eq(t, len(h.prompts(h.worker)), len(p), "只收到一次")
			rows := h.rows()
			if m := rows[len(rows)-1]; m.Delivery != "SENT" || m.Note != notePaneSubmitted {
				t.Fatalf("台账：%+v", rows)
			}
		})
	}
}

func TestHookBlockedCrossTeamSubmittedRecipientStillBusy(t *testing.T) {
	for _, c := range []struct {
		where  string
		refuse bool
	}{{"outer", false}, {"gate", false}, {"outer", true}} {
		t.Run(fmt.Sprint(c.where, c.refuse), func(t *testing.T) {
			h, dst, owner, record := hookCrossBlocked(t)
			p := h.prompts(owner.Name)
			h.busyAfterSubmit(t, c.where, owner.Name, record, p[len(p)-1], "op/O1-000")
			if c.refuse { // 准入在等待期间失效：冻结目标对不上
				crossGateHook = func() {
					tm, _ := newStore().load(dst)
					tm.role("O1").Identity.TerminalID = "term-other"
					_ = newStore().save(tm)
				}
				t.Cleanup(func() { crossGateHook = func() {} })
			}
			ok, out := h.run("send", "--team", h.id, "--resend", "op/O1-000")
			eq(t, ok, !c.refuse, out)
			m := lastRow(filepath.Join(mustLoad(t, h.id).TaskDir, "op"), "op/O1-000")
			eq(t, m.Delivery == "SENT", !c.refuse, fmt.Sprintf("%+v", m))
			eq(t, len(h.prompts(owner.Name)), len(p), "没有再投")
			if !c.refuse {
				dir, _ := inboxDir(mustLoad(t, dst), false)
				if r := inboxFind(readLedger(dir), h.id+":O1", "op/O1-000"); r == nil || r.Delivery != "SENT" {
					t.Fatalf("收件箱镜像：%+v", r)
				}
			}
		})
	}
}

// 改投给别人不认旧收件人的证据。
func TestPaneSubmittedOnlyForSameRecipient(t *testing.T) {
	h := hookSetup(t)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.send()
	p := h.prompts(h.worker)
	appendRecord(h.record, "accepted", p[len(p)-1])
	tm := mustLoad(t, h.id)
	sub := filepath.Join(tm.TaskDir, "op")
	a := &app{st: newStore()}
	m := *lastRow(sub, "op/O1-000")
	eq(t, a.paneVerdict(tm, sub, &m, Ident{}, nil), submitDone, "同一收件人")
	m.To = "W2"
	eq(t, a.paneVerdict(tm, sub, &m, Ident{}, nil), submitNone, "改投")
}

// 被拦下过的请求人工补投又遇到对话框：不再建议后台补投。
func TestHookBlockedAwaitingUserHintsManualResend(t *testing.T) {
	h := hookSetup(t)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.send()
	tm := mustLoad(t, h.id)
	var out syncBuf
	a := &app{stdout: &out, stderr: &out, st: newStore()}
	m := *lastRow(filepath.Join(tm.TaskDir, "op"), "op/O1-000")
	m.Delivery, m.Note = "NOT_SENT", "awaiting_user"
	writeLedgerRow(t, h.tenv, h.id, "op", m)
	_ = a.reportSend(tm, &m, false)
	has(t, out.String(), "只能人工补投", "说明")
	hasNot(t, out.String(), "--wait-idle", "不建议后台补投")
}

// 被拦后又有一次没提交的失败：最后一次真正提交仍是 hook_blocked，后台补投照样拒绝。
func TestHookBlockedWaitIdleRefusedAfterOtherFailure(t *testing.T) {
	h := hookSetup(t)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.send()
	p := h.prompts(h.worker)
	appendNotSent(t, h, "op/O1-000", "input_draft_or_unknown")
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "")
	ok, out := h.run("send", "--team", h.id, "--from", "O1", "--resend", "op/O1-000", "--wait-idle", "1m")
	eq(t, ok, false, out)
	has(t, out, "hook 拦下", "拒绝原因")
	eq(t, len(h.prompts(h.worker)), len(p), "没有提交")
}

// 等待空闲期间另一次人工补投被拦下：锁内再查一次，不接着提交。
func TestHookBlockedDuringWaitIdle(t *testing.T) {
	h := hookSetup(t)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.send()
	p := h.prompts(h.worker)
	sub := filepath.Join(mustLoad(t, h.id).TaskDir, "op")
	ledger := filepath.Join(sub, ledgerName)
	b, err := os.ReadFile(ledger)
	if err != nil {
		t.Fatal(err)
	}
	// 起点是一次普通的忙态失败。
	writeFile(t, ledger, []byte(strings.ReplaceAll(string(b), noteHookBlocked, "input_draft_or_unknown")))
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "")
	status := filepath.Join(h.root, "status")
	writeFile(t, status, []byte("working"))
	t.Setenv("NAKAMA_FAKE_STATUS_FILE", status)
	barrier := t.TempDir()
	t.Setenv("NAKAMA_FAKE_WAIT_BARRIER", barrier)
	cmd, out := h.proc("send", "--team", h.id, "--from", "O1", "--resend", "op/O1-000", "--wait-idle", "30s")
	waitGlob(t, filepath.Join(barrier, "ready.*"))
	appendNotSent(t, h, "op/O1-000", noteHookBlocked)
	appendNotSent(t, h, "op/O1-000", "input_draft_or_unknown")
	writeFile(t, status, []byte("idle"))
	writeFile(t, filepath.Join(barrier, "release"), nil)
	cmd.Wait()
	has(t, out.String(), "hook 拦下", "拒绝")
	eq(t, len(h.prompts(h.worker)), len(p), "没有提交")
}

// 跨编组：回复被拒后按回车提交的请求时，先在发件台账与本组收件箱补记送达。
func TestHookBlockedCrossTeamReplyRegisters(t *testing.T) {
	h := hookSetup(t)
	h.rawConfig(`{ "default_profile": { "owner": "cc/haiku:low", "worker": "codex/gpt-6.2-sol:medium", "advisor": "none" }, "projects": {} }`)
	t.Setenv("FAKE_ANCHOR_PANE", "w0:p99")
	h.mustRun("up")
	dst := newStore().findByAnchor("w0:p99")
	h.mustRun("init", "--team", dst)
	assignSession(h.tenv, dst, "O1", "sess-dst-owner")
	owner := mustLoad(t, dst).role("O1")
	t.Setenv("HERDR_PANE_ID", ownerPane(t, h.id))
	record := filepath.Join(h.root, ".claude", "projects", "p", "sess-dst-owner.jsonl")
	os.WriteFile(record, []byte("{}\n"), 0o644)
	t.Setenv("NAKAMA_FAKE_RECORD", record)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.run("send", "--team", h.id, "--task", "op", "--to-team", dst, "--title", "请求", "--file", h.body, "--reply", "async")
	p := h.prompts(owner.Name)
	appendRecord(record, "accepted", p[len(p)-1])
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "")
	t.Setenv("HERDR_PANE_ID", ownerPane(t, dst))
	h.mustRun("send", "--team", dst, "--task", "op", "--to-team", h.id, "--responds-to", "op/O1-000", "--status", "DONE", "--title", "答复", "--file", h.body)
	if m := lastRow(filepath.Join(mustLoad(t, h.id).TaskDir, "op"), "op/O1-000"); m.Delivery != "SENT" || m.Note != notePaneSubmitted {
		t.Fatalf("发件台账：%+v", m)
	}
	dir, _ := inboxDir(mustLoad(t, dst), false)
	if r := inboxFind(readLedger(dir), h.id+":O1", "op/O1-000"); r == nil || r.Delivery != "SENT" {
		t.Fatalf("收件箱镜像：%+v", r)
	}
}

// 迟到拒绝的提示：请求已被替代、取消或回报过就不再给补投命令。
func TestLateRejectionIgnoresDeadRequests(t *testing.T) {
	for _, c := range []struct {
		name string
		row  message
	}{
		{"replaces", message{Req: "op/O1-001", From: "O1", To: "W1", Delivery: "SENT", Fields: map[string]string{"replaces": "op/O1-000"}}},
		{"cancels", message{Req: "op/O1-001", From: "O1", To: "W1", Delivery: "SENT", Fields: map[string]string{"cancels": "op/O1-000"}}},
		{"answered", message{Req: "op/W1-000", From: "W1", To: "O1", Delivery: "SENT", Fields: map[string]string{"status": "DONE", "responds_to": "op/O1-000"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := hookSetup(t)
			h.send()
			p := h.prompts(h.worker)
			appendRecord(h.record, "blocked", p[len(p)-1])
			old := stallThreshold
			t.Cleanup(func() { stallThreshold = old })
			stallThreshold = 0
			has(t, h.mustRun("status", "--team", h.id), "hook 拦下", "前置")
			c.row.Title = "x"
			writeLedgerRow(t, h.tenv, h.id, "op", c.row)
			hasNot(t, h.mustRun("status", "--team", h.id), "hook 拦下", "status 与停滞")
			hasNot(t, h.mustRun("attention"), "hook_blocked", "attention")
		})
	}
}

// 回报被拒之前，给改关联用到的恢复控制补记的送达保留；回报本身不留记录。
func TestNoDeliverReplyKeepsRegisteredControl(t *testing.T) {
	h := hookSetup(t)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "accepted")
	h.send()
	h.mustRun("send", "--team", h.id, "--from", "W1", "--task", "op", "--to", "O1", "--title", "停", "--file", h.body, "--responds-to", "op/O1-000", "--status", "BLOCKED")
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.run("send", "--team", h.id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "续", "--file", h.body, "--set", "resumes=op/W1-000")
	p := h.prompts(h.worker)
	appendRecord(h.record, "accepted", p[len(p)-1])
	sub := filepath.Join(mustLoad(t, h.id).TaskDir, "op")
	eq(t, lastRow(sub, "op/O1-001").Delivery, "NOT_SENT", "前置：控制记的是被拦")
	files, _ := filepath.Glob(filepath.Join(sub, "W1-*.md"))
	has(t, h.mustFail("send", "--team", h.id, "--from", "W1", "--task", "op", "--to", "O1", "--title", "回报", "--file", h.body, "--responds-to", "op/O1-001", "--status", "DONE", "--no-deliver"), "去掉 --no-deliver", "拒绝")
	eq(t, lastRow(sub, "op/O1-001").Delivery, "SENT", "控制补记保留")
	after, _ := filepath.Glob(filepath.Join(sub, "W1-*.md"))
	eq(t, len(after), len(files), "回报没有分配请求号")
	eq(t, lastRow(sub, "op/W1-001") == nil, true, "回报没有写台账")
}
