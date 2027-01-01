package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// voidedCross 把一条已发出的跨编组消息改成“两侧都停在在途、请求随后被取消”。
func voidedCross(t *testing.T, a, b string) {
	t.Helper()
	sent := *lastRow(filepath.Join(mustLoad(t, a).TaskDir, "op"), "op/O1-000")
	sent.Delivery, sent.Note = "UNKNOWN", "in-flight"
	writeLedgerRowTo(t, filepath.Join(mustLoad(t, a).TaskDir, "op"), sent)
	in := readLedger(filepath.Join(mustLoad(t, b).TaskDir, inboxDirName))
	row := in[len(in)-1]
	row.Delivery, row.Note = "UNKNOWN", "in-flight"
	writeLedgerRowTo(t, filepath.Join(mustLoad(t, b).TaskDir, inboxDirName), row)
	writeLedgerRowTo(t, filepath.Join(mustLoad(t, a).TaskDir, "op"), message{Req: "op/O1-001", From: "O1", To: b + ":O1", Title: "取消", At: stallAt(0),
		Delivery: "SENT", Fields: map[string]string{"cancels": "op/O1-000"}})
}

// crossEnds 返回发件台账与收件箱里这条消息的末行结果，以及收件箱行数。
func crossEnds(t *testing.T, a, b string) (sender, inbox string, rows int) {
	t.Helper()
	m := lastRow(filepath.Join(mustLoad(t, a).TaskDir, "op"), "op/O1-000")
	in := readLedger(filepath.Join(mustLoad(t, b).TaskDir, inboxDirName))
	last := inboxFind(in, crossKey(a, "O1"), "op/O1-000")
	return m.Delivery + " " + m.Note, last.Delivery + " " + last.Note, len(in)
}

func TestResendClosesRecipientInboxForVoidedCrossMessage(t *testing.T) {
	const voided = "NOT_SENT " + noteRequestVoided
	setup := func(t *testing.T) (*tenv, string, string) {
		e, a, b, body := crossSetup(t)
		t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
		e.mustRun("send", "--team", a, "--task", "op", "--to-team", b, "--title", "通知", "--file", body)
		voidedCross(t, a, b)
		return e, a, b
	}
	resend := []string{"send", "--resend", "op/O1-000", "--team"}
	blocker := func(e *tenv, b string) error {
		var spawns [][]string
		return e.spawnApp(&spawns).restTeamBlocker(mustLoad(t, b))
	}

	t.Run("两侧收尾且不重复写", func(t *testing.T) {
		e, a, b := setup(t)
		bOwner := mustLoad(t, b).role("O1").Name
		prompts := len(e.prompts(bOwner))
		has(t, blocker(e, b).Error(), "未结", "前置：收件组收起被挡")
		has(t, e.mustFail(append(resend, a)...), "不再补投", "拒绝")
		sender, inbox, rows := crossEnds(t, a, b)
		eq(t, sender, voided, "发件台账")
		eq(t, inbox, voided, "收件箱")
		eq(t, blocker(e, b), nil, "收件组不再被挡")
		e.mustFail(append(resend, a)...)
		_, _, again := crossEnds(t, a, b)
		eq(t, again, rows, "重复运行不多写")
		eq(t, len(e.prompts(bOwner)), prompts, "没有投递")
	})

	t.Run("收件箱已记送达", func(t *testing.T) {
		e, a, b := setup(t)
		in := readLedger(filepath.Join(mustLoad(t, b).TaskDir, inboxDirName))
		row := in[len(in)-1]
		row.Delivery, row.Note = "SENT", ""
		writeLedgerRowTo(t, filepath.Join(mustLoad(t, b).TaskDir, inboxDirName), row)
		bOwner := mustLoad(t, b).role("O1").Name
		prompts := len(e.prompts(bOwner))
		held := func() error {
			var spawns [][]string
			return e.spawnApp(&spawns).restTeamBlocker(mustLoad(t, a))
		}
		has(t, held().Error(), "op/O1-000", "前置：发件组收起被挡")
		has(t, e.mustRun(append(resend, a)...), "只补了发件侧记录", "补记")
		sender, inbox, rows := crossEnds(t, a, b)
		eq(t, sender, "SENT "+noteInboxConfirmed, "发件台账")
		eq(t, inbox, "SENT ", "收件箱不动")
		// 记成送达后它就是一条普通的等回复请求：收件方回复了即放行。
		has(t, held().Error(), "WAITING", "不再按结果不明挡住")
		hasNot(t, e.mustRun("attention"), "op/O1-000", "不再列入")
		aRows := len(readLedger(filepath.Join(mustLoad(t, a).TaskDir, "op")))
		has(t, e.mustRun(append(resend, a)...), "只补了发件侧记录", "再跑只报告")
		_, _, again := crossEnds(t, a, b)
		eq(t, again, rows, "收件箱不多写")
		eq(t, len(readLedger(filepath.Join(mustLoad(t, a).TaskDir, "op"))), aRows, "发件台账不多写")
		eq(t, len(e.prompts(bOwner)), prompts, "没有投递")
		t.Setenv("HERDR_PANE_ID", ownerPane(t, b))
		e.mustRun("send", "--team", b, "--task", "tb", "--to-team", a, "--responds-to", "op/O1-000", "--status", "DONE", "--title", "完成", "--file", filepath.Join(e.root, "draft.md"))
		eq(t, held(), nil, "发件组不再被挡")
	})

	t.Run("被 hook 拦过的 NOT_SENT 不据收件箱改记", func(t *testing.T) {
		e, a, b := setup(t)
		sub := filepath.Join(mustLoad(t, a).TaskDir, "op")
		m := *lastRow(sub, "op/O1-000")
		m.Delivery, m.Note = "NOT_SENT", noteHookBlocked
		writeLedgerRowTo(t, sub, m)
		box := filepath.Join(mustLoad(t, b).TaskDir, inboxDirName)
		in := readLedger(box)
		row := in[len(in)-1]
		row.Delivery, row.Note = "SENT", ""
		writeLedgerRowTo(t, box, row)
		e.mustFail(append(resend, a)...)
		sender, inbox, _ := crossEnds(t, a, b)
		eq(t, sender+"|"+inbox, "NOT_SENT "+noteHookBlocked+"|SENT ", "两侧不改")
	})

	t.Run("收件箱写失败后重试补完", func(t *testing.T) {
		e, a, b := setup(t)
		old := inboxWriteHook
		t.Cleanup(func() { inboxWriteHook = old })
		inboxWriteHook = func(message) error { return errors.New("disk full") }
		has(t, e.mustFail(append(resend, a)...), "没能收尾", "报出来")
		sender, inbox, _ := crossEnds(t, a, b)
		eq(t, sender, voided, "发件台账已记")
		eq(t, inbox, "UNKNOWN in-flight", "收件箱还没记")
		inboxWriteHook = old
		e.mustFail(append(resend, a)...)
		_, inbox, _ = crossEnds(t, a, b)
		eq(t, inbox, voided, "补完")
	})

	t.Run("收件箱有坏行时两侧都不改", func(t *testing.T) {
		e, a, b := setup(t)
		inbox := filepath.Join(mustLoad(t, b).TaskDir, inboxDirName, ledgerName)
		whole, err := os.ReadFile(inbox)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(inbox, append([]byte("{bad\n"), whole...), 0o600); err != nil {
			t.Fatal(err)
		}
		has(t, e.mustFail(append(resend, a)...), "先按收件编组 status 的提示处理坏行", "拒绝并给下一步")
		sender, end, _ := crossEnds(t, a, b)
		eq(t, sender+"|"+end, "UNKNOWN in-flight|UNKNOWN in-flight", "两侧不改")
	})

	t.Run("收件编组已解散", func(t *testing.T) {
		e, a, b := setup(t)
		e.mustRun("down", "--team", b, "--yes")
		t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
		has(t, e.mustFail(append(resend, a)...), "不再补投", "发件侧仍能登记")
		m := lastRow(filepath.Join(mustLoad(t, a).TaskDir, "op"), "op/O1-000")
		eq(t, m.Delivery+" "+m.Note, voided, "发件台账")
	})
}

// 授权撤销后投不了，两侧记录照样能收尾。
func TestResendClosesInboxAfterGrantRevoked(t *testing.T) {
	g := grantSetup(t)
	g.grant(g.a, g.b)
	ok, out := g.send(g.a, g.b, "op")
	eq(t, ok, true, out)
	voidedCross(t, g.a, g.b)
	g.revoke(g.a, g.b)
	g.as(g.a)
	has(t, g.mustFail("send", "--team", g.a, "--resend", "op/O1-000"), "不再补投", "拒绝")
	sender, inbox, _ := crossEnds(t, g.a, g.b)
	eq(t, sender, "NOT_SENT "+noteRequestVoided, "发件台账")
	eq(t, inbox, "NOT_SENT "+noteRequestVoided, "收件箱")
}

// 授权撤销后只收作废的：仍有效的、被 hook 拦过的两侧都不改。
func TestResendKeepsRecordsAfterGrantRevoked(t *testing.T) {
	for name, hooked := range map[string]bool{"仍有效": false, "被 hook 拦过": true} {
		t.Run(name, func(t *testing.T) {
			g := grantSetup(t)
			g.grant(g.a, g.b)
			ok, out := g.send(g.a, g.b, "op")
			eq(t, ok, true, out)
			sub := filepath.Join(mustLoad(t, g.a).TaskDir, "op")
			if hooked {
				voidedCross(t, g.a, g.b)
			}
			m := *lastRow(sub, "op/O1-000")
			m.Delivery, m.Note = "UNKNOWN", "in-flight"
			if hooked {
				m.Delivery, m.Note = "NOT_SENT", noteHookBlocked
			}
			writeLedgerRowTo(t, sub, m)
			box := filepath.Join(mustLoad(t, g.b).TaskDir, inboxDirName)
			in := readLedger(box)
			row := in[len(in)-1]
			row.Delivery, row.Note = "UNKNOWN", "in-flight"
			writeLedgerRowTo(t, box, row)
			g.revoke(g.a, g.b)
			g.as(g.a)
			sender, inbox, _ := crossEnds(t, g.a, g.b)
			g.mustFail("send", "--team", g.a, "--resend", "op/O1-000")
			s, end, _ := crossEnds(t, g.a, g.b)
			eq(t, s+"|"+end, sender+"|"+inbox, "两侧不改")
		})
	}
}

// 补投进了输入门才登记的取消：收件箱里上一次留下的在途行也要收尾。
func TestResendVoidedAtGateClosesRecipientInbox(t *testing.T) {
	const voided = "NOT_SENT " + noteRequestVoided
	for name, c := range map[string]struct {
		sender, inbox string
		extra         []string
		want          string
	}{
		"结果不明":        {"UNKNOWN", "UNKNOWN", nil, voided + "|" + voided},
		"未送达":         {"NOT_SENT", "UNKNOWN", nil, voided + "|" + voided},
		"后台":          {"NOT_SENT", "UNKNOWN", []string{"--wait-idle", "5s"}, voided + "|" + voided},
		"结果不明但收件箱已送达": {"UNKNOWN", "SENT", nil, "SENT " + noteInboxConfirmed + "|SENT "},
	} {
		t.Run(name, func(t *testing.T) {
			e, a, b, body := crossSetup(t)
			t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
			e.mustRun("send", "--team", a, "--task", "op", "--to-team", b, "--title", "通知", "--file", body)
			sub := filepath.Join(mustLoad(t, a).TaskDir, "op")
			m := *lastRow(sub, "op/O1-000")
			m.Delivery, m.Note = c.sender, "compacting"
			writeLedgerRowTo(t, sub, m)
			box := filepath.Join(mustLoad(t, b).TaskDir, inboxDirName)
			in := readLedger(box)
			row := in[len(in)-1]
			row.Delivery, row.Note = c.inbox, ""
			if c.inbox == "UNKNOWN" {
				row.Note = "in-flight"
			}
			bOwner := mustLoad(t, b).role("O1").Name
			prompts := len(e.prompts(bOwner))
			old, hit := restHook, false
			t.Cleanup(func() { restHook = old })
			// 收件箱的终态行须在尝试锁内写。
			oldWrite := inboxWriteHook
			t.Cleanup(func() { inboxWriteHook = oldWrite })
			unlocked := 0
			inboxWriteHook = func(w message) error {
				if w.Delivery != "UNKNOWN" && !flockHeld((&app{st: newStore()}).attemptLockPath(a, "op/O1-000")) {
					unlocked++
				}
				return nil
			}
			restHook = func(stage string) {
				if stage == "redeliver-gate" && !hit {
					hit = true
					// 进门后收件箱才变成这个样子，躲开进门前的检查。
					writeLedgerRowTo(t, box, row)
					writeLedgerRowTo(t, sub, message{Req: "op/O1-001", From: "O1", To: b + ":O1", Title: "取消", At: stallAt(0),
						Delivery: "NOT_SENT", Fields: map[string]string{"cancels": "op/O1-000"}})
				}
			}
			ok, out := e.run(append([]string{"send", "--team", a, "--resend", "op/O1-000"}, c.extra...)...)
			eq(t, ok, c.inbox == "SENT", out) // 已送达的只是补记，其余是拒绝
			eq(t, hit, true, "走到输入门")
			eq(t, unlocked, 0, "尝试锁内收尾")
			sender, inbox, _ := crossEnds(t, a, b)
			eq(t, sender+"|"+inbox, c.want, "两侧")
			eq(t, len(e.prompts(bOwner)), prompts, "没有提交")
			var spawns [][]string
			held := e.spawnApp(&spawns).restTeamBlocker(mustLoad(t, b))
			if c.inbox == "SENT" {
				has(t, held.Error(), "未结", "真送到的请求仍等回复")
				return
			}
			eq(t, held, nil, "收件组能收起")
		})
	}
}

// 后台补投在循环开头发现作废时没持尝试锁：只报告，两侧都不写。
func TestAutoResendOnlyReportsVoidedBeforeLocking(t *testing.T) {
	for name, late := range map[string]bool{"开始前已取消": false, "读完后另一个补投写了在途": true} {
		t.Run(name, func(t *testing.T) {
			e, a, b, body := crossSetup(t)
			t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
			e.mustRun("send", "--team", a, "--task", "op", "--to-team", b, "--title", "通知", "--file", body)
			sub := filepath.Join(mustLoad(t, a).TaskDir, "op")
			box := filepath.Join(mustLoad(t, b).TaskDir, inboxDirName)
			sent := *lastRow(sub, "op/O1-000")
			sent.Delivery, sent.Note = "NOT_SENT", "compacting"
			writeLedgerRowTo(t, sub, sent)
			in := readLedger(box)
			row := in[len(in)-1]
			row.Delivery, row.Note = "UNKNOWN", "in-flight"
			cancel := func() {
				writeLedgerRowTo(t, sub, message{Req: "op/O1-001", From: "O1", To: b + ":O1", Title: "取消", At: stallAt(0),
					Delivery: "NOT_SENT", Fields: map[string]string{"cancels": "op/O1-000"}})
			}
			var before string
			snap := func() string { s, i, n := crossEnds(t, a, b); return fmt.Sprint(s, "|", i, "|", n) }
			old, hit := restHook, false
			t.Cleanup(func() { restHook = old })
			restHook = func(stage string) {
				if stage == "auto-resend-read" && late && !hit {
					hit = true
					inflight := sent
					inflight.Delivery, inflight.Note = "UNKNOWN", "in-flight"
					writeLedgerRowTo(t, sub, inflight)
					writeLedgerRowTo(t, box, row)
					cancel()
					before = snap()
				}
			}
			if !late {
				writeLedgerRowTo(t, box, row)
				cancel()
				before = snap()
			}
			has(t, e.mustFail("send", "--team", a, "--resend", "op/O1-000", "--wait-idle", "5s"), "不再补投", "只报告")
			eq(t, hit, late, "停在读完之后")
			eq(t, snap(), before, "两侧都不写")
		})
	}
}
