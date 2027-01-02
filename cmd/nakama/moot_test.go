package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestMootRows(t *testing.T) {
	m := func(req, from, to, delivery string, kv ...string) message {
		f := map[string]string{}
		for i := 0; i < len(kv); i += 2 {
			f[kv[i]] = kv[i+1]
		}
		return message{Req: req, From: from, To: to, Delivery: delivery, Fields: f}
	}
	orig := m("o", "O1", "W1", "SENT", "reply", "async")
	done := m("d", "W1", "O1", "SENT", "status", "DONE", "responds_to", "o")
	blocked := m("b", "W1", "O1", "SENT", "status", "BLOCKED", "responds_to", "o")
	remind := m("r", "O1", "W1", "NOT_SENT", "execution_request", "o")
	resume := m("r", "O1", "W1", "NOT_SENT", "resumes", "b")
	for _, c := range []struct {
		name string
		rows []message
		moot bool
	}{
		{"原请求未结清", []message{orig, remind}, false},
		{"原请求已回报", []message{orig, remind, done}, true},
		{"停点恢复未送达", []message{orig, blocked, resume}, false},
		{"停点恢复后结清", []message{orig, blocked, resume, m("c", "O1", "W1", "SENT", "cancels", "o"),
			m("a", "W1", "O1", "SENT", "status", "DONE", "responds_to", "c")}, true},
		{"原请求被取消", []message{orig, m("c", "O1", "W1", "SENT", "cancels", "o"), remind}, true},
		{"原请求被替换", []message{orig, m("n", "O1", "W1", "SENT", "reply", "async", "replaces", "o"), remind}, true},
		{"取消消息本身不因取消失效", []message{orig, m("r", "O1", "W1", "NOT_SENT", "cancels", "o", "execution_request", "o")}, false},
		{"停点不存在", []message{orig, done, resume}, false},
		{"停点与执行请求对不上", []message{orig, blocked, m("r", "O1", "W1", "NOT_SENT", "resumes", "b", "execution_request", "x"), done}, false},
		{"收件人对不上", []message{orig, m("r", "O1", "W2", "NOT_SENT", "execution_request", "o"), done}, false},
		{"结果不明不算", []message{orig, m("r", "O1", "W1", "UNKNOWN", "execution_request", "o"), done}, false},
		{"普通新请求不算", []message{orig, m("r", "O1", "W1", "NOT_SENT", "reply", "async"), done}, false},
	} {
		eq(t, mootRows(c.rows)["r"], c.moot, c.name)
	}
}

// 续做消息没送到、原请求随后结清：status 注明，attention、面板和收起检查都不再算它。
func TestMootNotSentHidden(t *testing.T) {
	e, id, _ := sendSetup(t, true)
	async := map[string]string{"reply": "async", "handoff": "h1"}
	row := func(m message) { writeLedgerRow(t, e, id, "op", m) }
	row(message{Req: "op/O1-000", From: "O1", To: "W1", Title: "x", Delivery: "SENT", Fields: async})
	row(message{Req: "op/O1-001", From: "O1", To: "W1", Title: "续做", Delivery: "NOT_SENT", Note: "compacting",
		Fields: map[string]string{"execution_request": "op/O1-000", "handoff": "h1"}})
	eq(t, strings.Join(attentionKinds(e.attention(t)), " "), "undelivered@W1", "未结清仍列出")
	has(t, e.mustRun("status", "--team", id), "task op: messages=2 open=2", "未结清计数")
	row(message{Req: "op/W1-000", From: "W1", To: "O1", Title: "x", Delivery: "SENT",
		Fields: map[string]string{"status": "DONE", "responds_to": "op/O1-000", "handoff": "h1"}})
	eq(t, len(e.attention(t).Items), 0, "结清后不列")
	out := e.mustRun("status", "--team", id)
	has(t, out, "task op: messages=3 open=0", "不计未结")
	has(t, out, "原请求已结清，无需补投", "注明")
	has(t, e.mustRun("status", "--team", id, "--json"), `"settled":true`, "JSON 增字段")
	_, strict := e.run("accept", "--team", id, "--task", "op", "--strict")
	hasNot(t, strict, "op/O1-001", "strict 不提这条")
}

func TestPanelNeedsOnlyUserActions(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	k := p.sel.key
	sub := filepath.Join(p.rows[k].disk.team.TaskDir, "op")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	row := func(m message) {
		b, _ := json.Marshal(m)
		f, err := os.OpenFile(filepath.Join(sub, ledgerName), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		f.Write(append(b, '\n'))
	}
	classify := func() (panelGroup, string) {
		p.load()
		return p.rows[k].classify()
	}
	row(message{Req: "op/O1-000", From: "O1", To: "W1", Title: "x", Delivery: "SENT", Fields: map[string]string{"reply": "async"}})
	remind := message{Req: "op/O1-001", From: "O1", To: "W1", Title: "续做", Delivery: "NOT_SENT", Note: "compacting",
		Fields: map[string]string{"execution_request": "op/O1-000"}}
	row(remind)
	g, text := classify()
	eq(t, g, groupIdle, "补投者自己能办、没人在干活："+text)
	eq(t, text, "有消息没送到，到 O1 处理", "文字")
	eq(t, slices.ContainsFunc(p.rows[k].live.attention, needsApproval), false, "不发通知")

	writeClaudeRecord(t, p.rows[k].disk.team.role("W1"))
	remind.Note, remind.At = noteHookBlocked, stallAt(0)
	row(remind)
	g, text = classify()
	eq(t, g != groupNeedYou, true, "拦下不进“需要你”："+text)
	eq(t, text, "发给 W1 的消息被对方的 hook 拦下，到它的窗口处理", "说明情况")
	eq(t, slices.ContainsFunc(p.rows[k].live.attention, needsApproval), false, "不发通知")
	eq(t, p.rows[k].target(""), "W1", "回车跳到该成员")

	row(message{Req: "op/W1-000", From: "W1", To: "O1", Title: "x", Delivery: "SENT",
		Fields: map[string]string{"status": "DONE", "responds_to": "op/O1-000"}})
	g, text = classify()
	eq(t, g != groupNeedYou && !strings.Contains(text, "hook"), true, "结清后不提醒："+text)
}

func TestNeedTextNamesActionAndPlace(t *testing.T) {
	member, reason := "W2", "awaiting_user"
	it := attentionItem{Kind: "undelivered", Member: &member, Reason: &reason, from: "O1"}
	eq(t, needText(it), "发给 W2 的消息未送达，到 O1 的窗口处理", "补投者处理")
	eq(t, actionMember(it), "O1", "跳转")
	it = attentionItem{Kind: "unknown_delivery", Member: &member}
	eq(t, needText(it), "到 W2 的窗口核对是否收到消息", "核对")
	it = attentionItem{Kind: "blocked", Member: &member}
	eq(t, actionMember(it), "O1", "受阻由 Owner 处理")
	t.Setenv("NAKAMA_LANG", "en")
	eq(t, needText(attentionItem{Kind: "awaiting_user", Member: &member}), "answer the dialog in W2's window", "en")
}

// 只有等审批的两种原因进“需要你”并通知；其余只在状态列写明，审批消除后离开该组。
func TestNeedsYouOnlyForApprovals(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	k := p.sel.key
	member := "W1"
	item := func(kind, reason string) attentionItem {
		return attentionItem{Runtime: "rex", Kind: kind, Reason: strPtr(reason), Member: &member, approve: reason == noteHookBlocked}
	}
	classify := func(items ...attentionItem) (panelGroup, string) {
		// 等授权来自成员的屏幕结论，其余来自采集时列出的事项。
		members := p.rows[k].live.view.Members
		for i := range members {
			m := &members[i]
			m.awaiting, m.maybe, m.Stalled = false, false, nil
			for _, it := range items {
				if it.Kind == "awaiting_user" && m.Key == member {
					m.Binding, m.awaiting, m.maybe = "bound", !it.maybe, it.maybe
				}
				// 停滞提示按成员此刻的状态复核。
				if it.Kind == "stalled" && m.Key == member {
					m.Binding, m.Status, m.Stalled = "bound", "idle", &stalledView{Req: deref(it.Req)}
				}
			}
		}
		p.rows[k].live.attention = items
		return p.rows[k].classify()
	}
	plain, _ := classify()
	eq(t, plain != groupNeedYou, true, "前置：没有事项时不在“需要你”")
	approvals := []attentionItem{item("awaiting_user", ""), item("awaiting_user", "host_blocked")}
	approvals[1].maybe = true // 认不出对话框的引擎
	others := []attentionItem{item("undelivered", noteHookBlocked), item("undelivered", ""), item("unknown_delivery", ""), item("blocked", ""), item("stalled", "20m"),
		item("pending_side_effect", "launch"), item("rebind_needed", "candidate"), item("rebind_needed", "resumable"),
		item("rebind_needed", "stale"), item("task_dir_missing", ""), item("rest_unfinished", "waking"), item("closed", "")}
	for _, it := range approvals {
		name := it.Kind + " " + deref(it.Reason)
		g, text := classify(it)
		eq(t, g, groupNeedYou, name)
		eq(t, text, needText(it), name)
		eq(t, needsApproval(it), true, name)
		g, _ = classify()
		eq(t, g, plain, name+"：消除后离开")
	}
	for _, it := range others {
		name := it.Kind + " " + deref(it.Reason)
		g, text := classify(it)
		eq(t, g, plain, name)
		eq(t, text, p.rows[k].itemText(it), name+"：状态列写明")
		eq(t, needsApproval(it), false, name+"：不通知")
	}
	g, text := classify(others[0], approvals[0])
	eq(t, g, groupNeedYou, "混合时仍要审批")
	eq(t, text, needText(approvals[0])+" +1", "先写要审批的那项")
}

// 没送达的进度消息在请求有终态回报后按结清处理；没送达的终态回报仍要列出来补投。两种都不进“需要你”。
func TestUndeliveredReplySettledByFinal(t *testing.T) {
	for name, c := range map[string]struct {
		rows   []message
		listed []string
	}{
		"进度被 DONE 覆盖": {rows: []message{
			{Req: "op/W1-000", Fields: map[string]string{"responds_to": "op/O1-000"}, Delivery: "NOT_SENT", Note: noteHookBlocked},
			{Req: "op/W1-001", Fields: map[string]string{"responds_to": "op/O1-000", "status": "DONE"}, Delivery: "SENT"},
		}},
		"进度且请求未结": {rows: []message{
			{Req: "op/W1-000", Fields: map[string]string{"responds_to": "op/O1-000"}, Delivery: "NOT_SENT", Note: noteHookBlocked},
		}, listed: []string{"op/W1-000"}},
		"进度且请求 BLOCKED": {rows: []message{
			{Req: "op/W1-000", Fields: map[string]string{"responds_to": "op/O1-000"}, Delivery: "NOT_SENT", Note: noteHookBlocked},
			{Req: "op/W1-001", Fields: map[string]string{"responds_to": "op/O1-000", "status": "BLOCKED"}, Delivery: "SENT"},
		}, listed: []string{"op/W1-000"}},
		"BLOCKED 恢复后": {rows: []message{
			{Req: "op/W1-000", Fields: map[string]string{"responds_to": "op/O1-000"}, Delivery: "NOT_SENT", Note: noteHookBlocked},
			{Req: "op/W1-001", Fields: map[string]string{"responds_to": "op/O1-000", "status": "BLOCKED"}, Delivery: "SENT"},
			{Req: "op/O1-001", From: "O1", To: "W1", Fields: map[string]string{"resumes": "op/W1-001", "execution_request": "op/O1-000"}, Delivery: "SENT"},
		}, listed: []string{"op/W1-000"}},
		"BLOCKED 恢复并 DONE 后": {rows: []message{
			{Req: "op/W1-000", Fields: map[string]string{"responds_to": "op/O1-000"}, Delivery: "NOT_SENT", Note: noteHookBlocked},
			{Req: "op/W1-001", Fields: map[string]string{"responds_to": "op/O1-000", "status": "BLOCKED"}, Delivery: "SENT"},
			{Req: "op/O1-001", From: "O1", To: "W1", Fields: map[string]string{"resumes": "op/W1-001", "execution_request": "op/O1-000"}, Delivery: "SENT"},
			{Req: "op/W1-002", Fields: map[string]string{"responds_to": "op/O1-000", "status": "DONE", "resume_req": "op/O1-001", "resumes": "op/W1-001"}, Delivery: "SENT"},
		}},
		"DONE 之后的更正": {rows: []message{
			{Req: "op/W1-000", Fields: map[string]string{"responds_to": "op/O1-000", "status": "DONE"}, Delivery: "SENT"},
			{Req: "op/W1-001", Fields: map[string]string{"responds_to": "op/O1-000"}, Delivery: "NOT_SENT", Note: "compacting"},
		}, listed: []string{"op/W1-001"}},
		"DONE 自己被拦": {rows: []message{
			{Req: "op/W1-000", Fields: map[string]string{"responds_to": "op/O1-000", "status": "DONE"}, Delivery: "NOT_SENT", Note: noteHookBlocked},
		}, listed: []string{"op/W1-000"}},
		"DONE 被拦后另一份送到": {rows: []message{
			{Req: "op/W1-000", Fields: map[string]string{"responds_to": "op/O1-000", "status": "DONE"}, Delivery: "NOT_SENT", Note: noteHookBlocked},
			{Req: "op/W1-001", Fields: map[string]string{"responds_to": "op/O1-000", "status": "DONE"}, Delivery: "SENT"},
		}, listed: []string{"op/W1-000"}},
	} {
		t.Run(name, func(t *testing.T) {
			e, id, _ := sendSetup(t, false)
			writeLedgerRow(t, e, id, "op", message{Req: "op/O1-000", From: "O1", To: "W1", Title: "x", Delivery: "SENT", Fields: map[string]string{"reply": "async"}})
			for _, m := range c.rows {
				if m.From == "" {
					m.From, m.To = "W1", "O1"
				}
				m.Title, m.At = "回报", stallAt(0)
				writeLedgerRow(t, e, id, "op", m)
			}
			out := e.mustRun("attention")
			for _, req := range []string{"op/W1-000", "op/W1-001"} {
				eq(t, strings.Contains(out, "req="+req), slices.Contains(c.listed, req), out)
			}
		})
	}
}

// BLOCKED 能恢复：早先没送达的进度仍由后台补投送达，DONE 之后才算用不上。
func TestProgressResendAfterBlocked(t *testing.T) {
	for name, c := range map[string]struct {
		resumed, done bool
	}{"请求 BLOCKED": {}, "恢复执行": {resumed: true}, "DONE 之后": {resumed: true, done: true}} {
		t.Run(name, func(t *testing.T) {
			e, id, _ := sendSetup(t, false)
			file := filepath.Join(realPath(e.proj), ".nakama", id, "op", "W1-000.md")
			row := func(m message) {
				m.Title, m.At = "回报", stallAt(0)
				writeLedgerRow(t, e, id, "op", m)
			}
			report := func(status string) map[string]string {
				f := map[string]string{"responds_to": "op/O1-000"}
				if status != "" {
					f["status"] = status
				}
				return f
			}
			row(message{Req: "op/O1-000", From: "O1", To: "W1", Delivery: "SENT", Fields: map[string]string{"reply": "async"}})
			row(message{Req: "op/W1-000", From: "W1", To: "O1", Delivery: "NOT_SENT", Note: "compacting", File: file, Target: mustLoad(t, id).role("O1").Identity, Fields: report("")})
			row(message{Req: "op/W1-001", From: "W1", To: "O1", Delivery: "SENT", Fields: report("BLOCKED")})
			if c.resumed {
				row(message{Req: "op/O1-001", From: "O1", To: "W1", Delivery: "SENT", Fields: map[string]string{"resumes": "op/W1-001", "execution_request": "op/O1-000"}})
			}
			if c.done {
				done := report("DONE")
				done["resume_req"], done["resumes"] = "op/O1-001", "op/W1-001"
				row(message{Req: "op/W1-002", From: "W1", To: "O1", Delivery: "SENT", Fields: done})
			}
			if err := os.WriteFile(file, []byte("进度\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			out := e.mustRun("send", "--team", id, "--from", "W1", "--resend", "op/W1-000", "--wait-idle", "5s")
			if c.done {
				has(t, out, "原请求已结清，无需补投", "结清")
				hasNot(t, out, "delivery=SENT", "不再投递")
				return
			}
			has(t, out, "req=op/W1-000 delivery=SENT", "补投送达")
		})
	}
}
