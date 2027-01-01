package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func inboxRow(t *testing.T, team, from, req string) *message {
	t.Helper()
	dir, err := inboxDir(mustLoad(t, team), false)
	if err != nil {
		t.Fatal(err)
	}
	return inboxFind(readLedger(dir), crossKey(from, "O1"), req)
}

func senderRow(t *testing.T, team, req string) *message {
	t.Helper()
	return lastRow(filepath.Join(mustLoad(t, team).TaskDir, "op"), req)
}

func delivered(m *message) string {
	if m == nil {
		return "<nil>"
	}
	return m.Delivery + " " + m.Note
}

// 跨编组补记送达：收件箱在途行、发件终态、收件箱终态任一处写失败，都不再提交，且能补齐。
func TestCrossPaneRegistrationMirrorFailures(t *testing.T) {
	const req = "op/O1-000"
	for _, path := range []string{"report", "resend", "wait-idle", "during-wait-gate", "during-wait-outer"} {
		for _, fault := range []string{"inflight", "sender", "terminal"} {
			t.Run(path+"/"+fault, func(t *testing.T) {
				h, dst, owner, record := hookCrossBlocked(t)
				p := h.prompts(owner.Name)
				if where, ok := strings.CutPrefix(path, "during-wait-"); ok {
					h.busyAfterSubmit(t, where, owner.Name, record, p[len(p)-1], req)
				} else {
					appendRecord(record, "accepted", p[len(p)-1])
				}
				ledger := filepath.Join(mustLoad(t, h.id).TaskDir, "op", ledgerName)
				healthy := func() {
					inboxWriteHook = func(message) error { return nil }
					_ = os.Chmod(ledger, 0o600)
				}
				t.Cleanup(healthy)
				inboxWriteHook = func(m message) error {
					switch {
					case m.Fields["status"] != "": // 回报本身的镜像不注入
					case fault == "inflight" && m.Delivery == "UNKNOWN", fault == "terminal" && m.Delivery == "SENT":
						return errors.New("注入的收件箱故障")
					case fault == "sender" && m.Delivery == "UNKNOWN":
						_ = os.Chmod(ledger, 0o400)
					}
					return nil
				}
				resend := []string{"send", "--team", h.id, "--resend", req}
				args := resend
				switch path {
				case "report":
					t.Setenv("HERDR_PANE_ID", ownerPane(t, dst))
					args = []string{"send", "--team", dst, "--task", "op", "--to-team", h.id, "--responds-to", req, "--status", "DONE", "--title", "答复", "--file", h.body}
				case "wait-idle":
					args = append(args[:len(args):len(args)], "--wait-idle", "1s")
				}
				ok, out := h.run(args...)
				eq(t, ok, fault == "terminal", out)
				switch fault {
				case "inflight":
					eq(t, delivered(senderRow(t, h.id, req)), "NOT_SENT "+noteHookBlocked, "发件台账不变")
				case "sender":
					eq(t, delivered(senderRow(t, h.id, req)), "NOT_SENT "+noteHookBlocked, "发件台账不变")
					eq(t, delivered(inboxRow(t, dst, h.id, req)), "UNKNOWN in-flight", "收件箱停在在途")
				case "terminal":
					has(t, out, "UNRECONCILED", "提示")
					has(t, out, "只会补写记录，不会重复投递", "再跑 --resend 的含义")
					eq(t, delivered(senderRow(t, h.id, req)), "SENT "+notePaneSubmitted, "发件已记送达")
					eq(t, delivered(inboxRow(t, dst, h.id, req)), "UNKNOWN in-flight", "收件箱停在在途")
					t.Setenv("HERDR_PANE_ID", ownerPane(t, h.id))
					ok, out = h.run(resend...)
					eq(t, ok, false, out)
					has(t, out, "收件箱记录未能同步", "补写失败非零")
				}
				eq(t, len(h.prompts(owner.Name))-len(p), 0, "没有再提交")

				healthy()
				t.Setenv("HERDR_PANE_ID", ownerPane(t, h.id))
				t.Setenv("FAKE_WORKING_SUFFIX", "")
				t.Setenv("NAKAMA_FAKE_BUSY_LOCK", "")
				if fault == "sender" {
					// 证明不了用户提交过、收件箱又停在在途：不能投。
					proof, err := os.ReadFile(record)
					if err != nil {
						t.Fatal(err)
					}
					os.WriteFile(record, []byte("{}\n"), 0o644)
					ok, out = h.run(resend...)
					eq(t, ok, false, out)
					has(t, out, "停在在途", "拒绝原因")
					has(t, out, "人工核对", "下一步")
					eq(t, len(h.prompts(owner.Name))-len(p), 0, "没有提交")
					eq(t, delivered(senderRow(t, h.id, req)), "NOT_SENT "+noteHookBlocked, "发件台账不变")
					eq(t, delivered(inboxRow(t, dst, h.id, req)), "UNKNOWN in-flight", "收件箱不变")
					// 收件箱里另有坏行时，读得出的在途行照样拦住。
					inbox := filepath.Join(mustLoad(t, dst).TaskDir, inboxDirName, ledgerName)
					whole, err := os.ReadFile(inbox)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(inbox, append([]byte("{bad\n"), whole...), 0o600); err != nil {
						t.Fatal(err)
					}
					has(t, h.mustFail(resend...), "停在在途", "有坏行也拒绝")
					eq(t, len(h.prompts(owner.Name))-len(p), 0, "有坏行也没有提交")
					if err := os.WriteFile(inbox, whole, 0o600); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(record, proof, 0o644); err != nil {
						t.Fatal(err)
					}
				}
				out = h.mustRun(resend...)
				if fault == "terminal" {
					has(t, out, "收件箱记录已同步，没有重复投递", "只补写")
				}
				eq(t, len(h.prompts(owner.Name))-len(p), 0, "恢复时没有再提交")
				eq(t, delivered(senderRow(t, h.id, req)), "SENT "+notePaneSubmitted, "发件台账")
				eq(t, delivered(inboxRow(t, dst, h.id, req)), "SENT "+notePaneSubmitted, "收件箱")
				// 已同步的请求，显式重投照旧是一次补报。
				h.mustRun(resend...)
				eq(t, len(h.prompts(owner.Name))-len(p), 1, "正常重投不变")
			})
		}
	}
}

// 跨编组回复的镜像失败后，请求方看不到结清；原发件人 --resend 只补写即可。
func TestCrossReplyMirrorRecovered(t *testing.T) {
	h, dst, _, record := hookCrossBlocked(t)
	dstOwner := mustLoad(t, dst).role("O1")
	t.Setenv("HERDR_PANE_ID", ownerPane(t, dst))
	h.mustRun("send", "--team", dst, "--task", "op", "--to-team", h.id, "--title", "问", "--file", h.body, "--reply", "async")
	q := "op/O1-000"
	t.Setenv("HERDR_PANE_ID", ownerPane(t, h.id))
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.run("send", "--team", h.id, "--task", "op", "--to-team", dst, "--responds-to", q, "--status", "DONE", "--title", "答", "--file", h.body)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "")
	const reply = "op/O1-001"
	eq(t, delivered(senderRow(t, h.id, reply)), "NOT_SENT "+noteHookBlocked, "前置")
	p := h.prompts(dstOwner.Name)
	appendRecord(record, "accepted", p[len(p)-1])
	inboxWriteHook = func(m message) error {
		if m.Delivery == "SENT" {
			return errors.New("注入的收件箱故障")
		}
		return nil
	}
	t.Cleanup(func() { inboxWriteHook = func(message) error { return nil } })
	h.mustRun("send", "--team", h.id, "--resend", reply)
	eq(t, crossReplyState(mustLoad(t, dst), q, crossKey(h.id, "O1")), "WAITING", "镜像失败时未结清")
	inboxWriteHook = func(message) error { return nil }
	has(t, h.mustRun("send", "--team", h.id, "--resend", reply), "收件箱记录已同步", "补写")
	eq(t, crossReplyState(mustLoad(t, dst), q, crossKey(h.id, "O1")), "REPLIED", "结清")
	eq(t, len(h.prompts(dstOwner.Name)), len(p), "没有再提交")
}

// 迟到拒绝提示在读取与判断期间持共享锁，整次补投插不进来；不创建锁文件。
func TestLateHintHoldsSharedLock(t *testing.T) {
	const req = "op/O1-000"
	for _, cross := range []bool{false, true} {
		t.Run(map[bool]string{false: "本组", true: "跨编组"}[cross], func(t *testing.T) {
			var h *hookEnv
			view, sender, recipient := []string{}, "", ""
			var p []string
			if cross {
				c, dst, owner, record := hookCrossBlocked(t)
				c.mustRun("send", "--team", c.id, "--resend", req)
				h, sender, recipient, view = c, c.id, owner.Name, []string{"status", "--team", dst}
				p = h.prompts(recipient)
				appendRecord(record, "blocked", p[len(p)-1])
			} else {
				h = hookSetup(t)
				h.send()
				sender, recipient, view = h.id, h.worker, []string{"status", "--team", h.id}
				p = h.prompts(recipient)
				appendRecord(h.record, "blocked", p[len(p)-1])
			}
			a := &app{st: newStore()}
			path := a.attemptLockPath(sender, req)
			seen := 0
			sentToHook = func() {
				seen++
				if release, ok := a.lockAttempt(mustLoad(t, sender), req, 0); ok {
					release()
					t.Error("判断期间能取到投递锁")
				}
			}
			t.Cleanup(func() { sentToHook = func() {} })
			has(t, h.mustRun(view...), "hook 拦下", "提示")
			if seen == 0 {
				t.Fatal("没有走到判断")
			}
			sentToHook = func() {}
			release, ok := a.lockAttempt(mustLoad(t, sender), req, 0)
			eq(t, ok, true, "判断结束后锁已释放")
			hasNot(t, h.mustRun(view...), "hook 拦下", "投递进行中不提示")
			release()
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			has(t, h.mustRun(view...), "hook 拦下", "没有锁文件时照旧读取")
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("只读命令不应创建锁文件：%v", err)
			}
		})
	}
}

// 恢复控制被 hook 拦下、用户按回车送达后，填原请求号的回报要先补记那条控制。
func TestBlockedResumeRegisteredForOriginalNumber(t *testing.T) {
	const req, stop, c = "op/O1-000", "op/W1-000", "op/O1-001"
	type env struct {
		*hookEnv
		send   func(from, to string, flags ...string) (bool, string)
		must   func(from, to string, flags ...string) string
		block  func(stop string, extra ...string) string
		submit func(prompt string)
		ledger func() string
		done   func(flags ...string) (bool, string)
	}
	setup := func(t *testing.T) env {
		h := hookSetup(t)
		e := env{hookEnv: h}
		e.send = func(from, to string, flags ...string) (bool, string) {
			return h.run(append([]string{"send", "--team", h.id, "--from", from, "--to", to, "--task", "op", "--file", h.body, "--title", "t"}, flags...)...)
		}
		e.must = func(from, to string, flags ...string) string {
			t.Helper()
			ok, out := e.send(from, to, flags...)
			if !ok {
				t.Fatal(out)
			}
			return out
		}
		// block 发一条被拦下的恢复控制，返回它的 prompt。
		e.block = func(stop string, extra ...string) string {
			t.Helper()
			t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
			_, out := e.send("O1", "W1", append([]string{"--reply", "async", "--set", "execution_request=" + req, "--set", "resumes=" + stop}, extra...)...)
			has(t, out, "hook_blocked", "前置")
			t.Setenv("NAKAMA_FAKE_RECORD_MODE", "")
			p := h.prompts(h.worker)
			return p[len(p)-1]
		}
		e.submit = func(prompt string) { appendRecord(h.record, "accepted", prompt) }
		e.ledger = func() string { return taskBytes(t, filepath.Join(mustLoad(t, h.id).TaskDir, "op")) }
		e.done = func(flags ...string) (bool, string) {
			return e.send("W1", "O1", append([]string{"--status", "DONE", "--responds-to", req}, flags...)...)
		}
		e.must("O1", "W1", "--reply", "async")
		e.must("W1", "O1", "--status", "BLOCKED", "--responds-to", req)
		return e
	}
	settled := func(t *testing.T, e env, control, stopped, out string) {
		t.Helper()
		hasNot(t, out, "已改为原请求", "成员没有填错")
		hasNot(t, out, "WARN: 恢复控制", "无需提醒")
		eq(t, delivered(senderRow(t, e.id, control)), "SENT "+notePaneSubmitted, "控制补记送达")
		rows := e.rows()
		report := rows[len(rows)-1]
		eq(t, report.Fields["resume_req"]+" "+report.Fields["resumes"], control+" "+stopped, "补齐恢复字段")
		// 上一轮没补记的控制仍列为未送达，这里只看原请求。
		hasNot(t, e.mustRun("status", "--team", e.id), " "+req+" ", "原请求结清")
	}

	t.Run("首次停点", func(t *testing.T) {
		e := setup(t)
		e.submit(e.block(stop))
		ok, out := e.done()
		eq(t, ok, true, out)
		settled(t, e, c, stop, out)
	})
	t.Run("显式带恢复字段", func(t *testing.T) {
		e := setup(t)
		e.submit(e.block(stop))
		ok, out := e.done("--set", "resume_req="+c, "--set", "resumes="+stop)
		eq(t, ok, true, out)
		settled(t, e, c, stop, out)
	})
	t.Run("旧式控制", func(t *testing.T) {
		e := setup(t)
		t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
		e.send("O1", "W1", "--reply", "async", "--set", "resumes="+stop)
		t.Setenv("NAKAMA_FAKE_RECORD_MODE", "")
		p := e.prompts(e.worker)
		e.submit(p[len(p)-1])
		ok, out := e.done()
		eq(t, ok, true, out)
		settled(t, e, c, stop, out)
	})
	t.Run("二次停点只认本轮控制", func(t *testing.T) {
		e := setup(t)
		stale := e.block(stop)
		e.must("O1", "W1", "--reply", "async", "--set", "execution_request="+req, "--set", "resumes="+stop)
		e.must("W1", "O1", "--status", "BLOCKED", "--responds-to", req)
		const stop2, c2 = "op/W1-001", "op/O1-003"
		current := e.block(stop2)
		e.submit(stale)
		e.submit(current)
		ok, out := e.done()
		eq(t, ok, true, out)
		settled(t, e, c2, stop2, out)
	})
	t.Run("多条控制不猜", func(t *testing.T) {
		e := setup(t)
		first, second := e.block(stop), e.block(stop)
		e.submit(first)
		e.submit(second)
		ok, out := e.done()
		eq(t, ok, true, out)
		has(t, out, "恢复控制 op/O1-001,op/O1-002", "提醒")
		for _, control := range []string{c, "op/O1-002"} {
			eq(t, delivered(senderRow(t, e.id, control)), "NOT_SENT "+noteHookBlocked, "不补记")
		}
		has(t, e.mustRun("status", "--team", e.id), "BLOCKED  "+req, "维持现状")
	})
	t.Run("证据不足", func(t *testing.T) {
		e := setup(t)
		e.block(stop)
		ok, out := e.done()
		eq(t, ok, true, out)
		has(t, out, "这条回报可能不计入", "提醒")
		eq(t, delivered(senderRow(t, e.id, c)), "NOT_SENT "+noteHookBlocked, "不补记")
		has(t, e.mustRun("status", "--team", e.id), "BLOCKED  "+req, "照常登记")
	})
	t.Run("锁忙", func(t *testing.T) {
		swap(t, &inputLockWait, 100*time.Millisecond)
		e := setup(t)
		e.submit(e.block(stop))
		release, ok := (&app{st: newStore()}).lockAttempt(mustLoad(t, e.id), c, 0)
		eq(t, ok, true, "前置")
		defer release()
		before := e.ledger()
		ok, out := e.done()
		eq(t, ok, false, out)
		has(t, out, "稍后重发这条回报", "说明")
		eq(t, e.ledger(), before, "拒绝时不写")
	})
	t.Run("普通回报与取消确认", func(t *testing.T) {
		e := setup(t)
		e.block(stop)
		e.must("O1", "W1", "--reply", "async", "--set", "cancels="+req)
		out := e.must("W1", "O1", "--status", "DONE", "--responds-to", "op/O1-002")
		hasNot(t, out, "WARN: 恢复控制", "取消确认不受影响")
		e.must("O1", "W1", "--reply", "async")
		out = e.must("W1", "O1", "--status", "DONE", "--responds-to", "op/O1-003")
		hasNot(t, out, "WARN: 恢复控制", "普通回报不受影响")
	})
}
