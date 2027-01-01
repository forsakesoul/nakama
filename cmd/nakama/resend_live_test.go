package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// #296：异步请求的回报带 --no-deliver 只会落盘，请求方永远收不到。
func TestSendRefusesNoDeliverReplyToAsync(t *testing.T) {
	e, id, body := sendSetup(t, false)
	e.mustRun("send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "异步", "--file", body, "--reply", "async")
	e.mustRun("send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "同步", "--file", body, "--reply", "sync", "--no-deliver")
	e.mustRun("send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "通知", "--file", body)
	sub := filepath.Join(realPath(e.proj), ".nakama", id, "op")
	reply := func(req string, extra ...string) []string {
		return append([]string{"send", "--team", id, "--from", "W1", "--task", "op", "--to", "O1", "--title", "回报", "--file", body, "--responds-to", req, "--no-deliver"}, extra...)
	}
	snapshot := func() string {
		rows, _ := os.ReadFile(filepath.Join(sub, ledgerName))
		files, _ := filepath.Glob(filepath.Join(sub, "*"))
		return string(rows) + strings.Join(files, " ")
	}
	before := snapshot()
	for _, extra := range [][]string{{"--status", "BLOCKED"}, {"--status", "DONE"}, nil} {
		has(t, e.mustFail(reply("op/O1-000", extra...)...), "去掉 --no-deliver", "拒绝并给出做法")
	}
	eq(t, snapshot(), before, "不写台账、不分配请求号")
	for name, req := range map[string]string{"同步请求": "op/O1-001", "没写 reply": "op/O1-002", "查不到原请求": "op/O1-009"} {
		has(t, e.mustRun(reply(req, "--status", "DONE")...), "delivery=SYNC", name)
	}
}

// 填成恢复控制号的回报先改关联到原请求，再按原请求判断。
func TestSendRefusesNoDeliverReplyThroughResumeControl(t *testing.T) {
	e, id, body := sendSetup(t, false)
	e.mustRun("send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "异步", "--file", body, "--reply", "async")
	e.mustRun("send", "--team", id, "--from", "W1", "--task", "op", "--to", "O1", "--title", "停", "--file", body, "--responds-to", "op/O1-000", "--status", "BLOCKED")
	e.mustRun("send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "续", "--file", body, "--set", "resumes=op/W1-000")
	out := e.mustFail("send", "--team", id, "--from", "W1", "--task", "op", "--to", "O1", "--title", "回报", "--file", body, "--responds-to", "op/O1-001", "--status", "DONE", "--no-deliver")
	has(t, out, "去掉 --no-deliver", "按原请求判断")
	has(t, out, "op/O1-000", "指出原请求")
}

// #297：替代、取消与补投。手动、后台、status 用同一个判断。
func TestResendFollowsRequestLiveness(t *testing.T) {
	type row struct {
		req, delivery string
		fields        map[string]string
	}
	old := func(delivery string) row { return row{"op/O1-000", delivery, map[string]string{"reply": "async"}} }
	replace := func(delivery string) row {
		return row{"op/O1-001", delivery, map[string]string{"reply": "async", "replaces": "op/O1-000"}}
	}
	cancel := row{"op/O1-001", "NOT_SENT", map[string]string{"cancels": "op/O1-000", "execution_request": "op/O1-000"}}
	add := row{"op/O1-002", "NOT_SENT", map[string]string{"execution_request": "op/O1-000"}}
	next := func(delivery string) row {
		return row{"op/O1-003", delivery, map[string]string{"reply": "async", "replaces": "op/O1-001"}}
	}
	loop := row{"op/O1-001", "SENT", map[string]string{"replaces": "op/O1-000,op/O1-003"}}
	self := row{"op/O1-001", "NOT_SENT", map[string]string{"reply": "async", "replaces": "op/O1-000", "execution_request": "op/O1-000"}}
	drop := row{"op/O1-002", "NOT_SENT", map[string]string{"cancels": "op/O1-000"}}
	for name, c := range map[string]struct {
		rows   []row
		resend string
		live   bool
	}{
		"替代没送达时原交接的补充照投": {[]row{old("SENT"), replace("NOT_SENT"), add}, "op/O1-002", true},
		"替代送达后补充不投":      {[]row{old("SENT"), replace("SENT"), add}, "op/O1-002", false},
		"替代结果不明时补充不投":    {[]row{old("SENT"), replace("UNKNOWN"), add}, "op/O1-002", false},
		"原交接没送出过时补充不投":   {[]row{old("NOT_SENT"), replace("NOT_SENT"), add}, "op/O1-002", false},
		"新交接送达前旧交接不投":    {[]row{old("NOT_SENT"), replace("NOT_SENT")}, "op/O1-000", false},
		"新交接送达后旧交接不投":    {[]row{old("NOT_SENT"), replace("SENT")}, "op/O1-000", false},
		"取消没送达时补充不投":     {[]row{old("SENT"), cancel, add}, "op/O1-002", false},
		"取消没送达时原请求不投":    {[]row{old("NOT_SENT"), cancel}, "op/O1-000", false},
		"取消消息自己照投":       {[]row{old("SENT"), cancel}, "op/O1-001", true},
		"替代成链末端送达后补充不投":  {[]row{old("SENT"), replace("NOT_SENT"), next("SENT"), add}, "op/O1-002", false},
		"替代成链末端没送达时补充照投": {[]row{old("SENT"), replace("NOT_SENT"), next("NOT_SENT"), add}, "op/O1-002", true},
		"替代成环不死循环":       {[]row{old("SENT"), loop, next("SENT"), add}, "op/O1-002", false},
		"结果不明的作废请求不投":    {[]row{old("UNKNOWN"), replace("SENT")}, "op/O1-000", false},
		"自带原请求的替代交接照投":   {[]row{old("NOT_SENT"), self}, "op/O1-001", true},
		"原请求另被取消时替代交接不投": {[]row{old("SENT"), self, drop}, "op/O1-001", false},
	} {
		for _, mode := range []string{"手动", "后台"} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				e, id, _ := ccWorkerSetup(t)
				sub := filepath.Join(realPath(e.proj), ".nakama", id, "op")
				for _, r := range c.rows {
					file := filepath.Join(sub, strings.TrimPrefix(r.req, "op/")+".md")
					writeLedgerRow(t, e, id, "op", message{Req: r.req, From: "O1", To: "W1", Title: "x", At: stallAt(0), File: file,
						Delivery: r.delivery, Note: map[string]string{"NOT_SENT": "compacting"}[r.delivery], Fields: r.fields, Target: mustLoad(t, id).role("W1").Identity})
					if err := os.WriteFile(file, []byte("x\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				status := e.mustRun("status", "--team", id)
				hint := "--resend " + posixQuote(c.resend)
				// 结果不明的作废请求给的是登记命令。
				register := c.rows[0].delivery == "UNKNOWN" && !c.live
				eq(t, strings.Contains(status, hint), c.live || register, "status 是否提示补投："+status)
				eq(t, strings.Contains(status, "登记，不会投递"), register, status)
				args := []string{"send", "--team", id, "--from", "O1", "--resend", c.resend}
				if mode == "后台" {
					args = append(args, "--wait-idle", "5s")
				}
				ok, out := e.run(args...)
				eq(t, ok && strings.Contains(out, "delivery=SENT"), c.live, out)
			})
		}
	}
}

// 在收件人 pane 里已经提交过的旧请求，即使之后被替代，status 也照实说明。
func TestStatusKeepsSubmittedHintForReplacedRequest(t *testing.T) {
	h := hookSetup(t)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.send()
	p := h.prompts(h.worker)
	writeLedgerRow(t, h.tenv, h.id, "op", message{Req: "op/O1-001", From: "O1", To: "W1", Title: "新交接", At: stallAt(0),
		Delivery: "NOT_SENT", Fields: map[string]string{"replaces": "op/O1-000"}})
	has(t, h.mustRun("status", "--team", h.id), "不再补投", "没提交过")
	appendRecord(h.record, "accepted", p[len(p)-1])
	has(t, h.mustRun("status", "--team", h.id), "已在收件人 pane 中送达", "提交过")
}

// 补投进了输入门之后、输入之前登记的取消，也要挡住。
func TestResendRechecksLivenessBeforeTyping(t *testing.T) {
	for _, mode := range []string{"手动", "后台"} {
		t.Run(mode, func(t *testing.T) {
			e, id, _ := ccWorkerSetup(t)
			file := filepath.Join(realPath(e.proj), ".nakama", id, "op", "O1-000.md")
			writeLedgerRow(t, e, id, "op", message{Req: "op/O1-000", From: "O1", To: "W1", Title: "x", At: stallAt(0), File: file,
				Delivery: "NOT_SENT", Note: "compacting", Target: mustLoad(t, id).role("W1").Identity})
			os.WriteFile(file, []byte("x\n"), 0o600)
			old := restHook
			t.Cleanup(func() { restHook = old })
			hit := false
			restHook = func(stage string) {
				if stage == "redeliver-gate" && !hit {
					hit = true
					writeLedgerRow(t, e, id, "op", message{Req: "op/O1-001", From: "O1", To: "W1", Title: "取消", At: stallAt(0),
						Delivery: "NOT_SENT", Fields: map[string]string{"cancels": "op/O1-000"}})
				}
			}
			args := []string{"send", "--team", id, "--from", "O1", "--resend", "op/O1-000"}
			if mode == "后台" {
				args = append(args, "--wait-idle", "5s")
			}
			_, out := e.run(args...)
			if !hit {
				t.Fatalf("没走到输入门：%s", out)
			}
			has(t, out, "不再补投", "输入前作废")
			for _, r := range readLedger(filepath.Dir(file)) {
				if r.Req == "op/O1-000" && r.Delivery != "NOT_SENT" {
					t.Fatalf("不应输入：%+v", r)
				}
			}
		})
	}
}

// 作废检查只拦补投：取消之后的迟到回报，首次发送照常送达。
func TestLateReportStillDeliversAfterCancel(t *testing.T) {
	e, id, body := ccWorkerSetup(t)
	e.mustRun("send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "派单", "--file", body, "--reply", "async")
	e.mustRun("send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "取消", "--file", body, "--set", "cancels=op/O1-000", "--set", "execution_request=op/O1-000")
	has(t, e.mustRun("send", "--team", id, "--from", "W1", "--task", "op", "--to", "O1", "--title", "迟到回报", "--file", body, "--responds-to", "op/O1-000", "--status", "DONE"), "delivery=SENT", "首次发送不拦")
}

// 结果不明的作废请求：人工补投只登记为未送达，之后不再占着“需要你”和自动收起。
func TestResendRecordsVoidedUnknownAsNotSent(t *testing.T) {
	e, id, _ := ccWorkerSetup(t)
	sub := filepath.Join(realPath(e.proj), ".nakama", id, "op")
	file := filepath.Join(sub, "O1-000.md")
	writeLedgerRow(t, e, id, "op", message{Req: "op/O1-000", From: "O1", To: "W1", Title: "旧交接", At: stallAt(0), File: file,
		Delivery: "UNKNOWN", Fields: map[string]string{"reply": "async"}, Target: mustLoad(t, id).role("W1").Identity})
	writeLedgerRow(t, e, id, "op", message{Req: "op/O1-001", From: "O1", To: "W1", Title: "取消", At: stallAt(0),
		Delivery: "SENT", Fields: map[string]string{"cancels": "op/O1-000"}})
	os.WriteFile(file, []byte("x\n"), 0o600)
	has(t, e.mustRun("attention"), "op/O1-000", "登记前在列")
	prompts := len(e.prompts(mustLoad(t, id).role("W1").Name))
	has(t, e.mustFail("send", "--team", id, "--from", "O1", "--resend", "op/O1-000"), "不再补投", "拒绝")
	last := lastRow(sub, "op/O1-000")
	eq(t, last.Delivery+" "+last.Note, "NOT_SENT "+noteRequestVoided, "登记")
	eq(t, len(e.prompts(mustLoad(t, id).role("W1").Name)), prompts, "没有投递")
	if out := e.mustRun("attention"); strings.Contains(out, "op/O1-000") {
		t.Fatalf("登记后仍在列：%s", out)
	}
}

// 收件人已停用时同样能登记，否则这条会一直占着“需要你”。
func TestResendRecordsVoidedUnknownToRetiredMember(t *testing.T) {
	e, id, _ := ccWorkerSetup(t)
	sub := filepath.Join(realPath(e.proj), ".nakama", id, "op")
	file := filepath.Join(sub, "O1-000.md")
	writeLedgerRow(t, e, id, "op", message{Req: "op/O1-000", From: "O1", To: "W9", Title: "旧交接", At: stallAt(0), File: file,
		Delivery: "UNKNOWN", Fields: map[string]string{"reply": "async"}})
	writeLedgerRow(t, e, id, "op", message{Req: "op/O1-001", From: "O1", To: "W9", Title: "取消", At: stallAt(0),
		Delivery: "SENT", Fields: map[string]string{"cancels": "op/O1-000"}})
	os.WriteFile(file, []byte("x\n"), 0o600)
	has(t, e.mustRun("attention"), "op/O1-000", "登记前在列")
	has(t, e.mustFail("send", "--team", id, "--from", "O1", "--resend", "op/O1-000"), "不再补投", "拒绝")
	last := lastRow(sub, "op/O1-000")
	eq(t, last.Delivery+" "+last.Note, "NOT_SENT "+noteRequestVoided, "登记")
	hasNot(t, e.mustRun("attention"), "op/O1-000", "不再列入")
}
