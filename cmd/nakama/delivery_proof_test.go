package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// 成员换过两次会话，提交发生在中间那个会话里；旧会话的记录删掉、或换会话没有记录时判断不了。
func TestSubmittedAcrossSessions(t *testing.T) {
	setup := func(t *testing.T) (*unsureEnv, func(recorded bool, session string) string) {
		u := unsureSetup(t)
		return u, func(recorded bool, session string) string {
			team := mustLoad(t, u.id)
			id := team.role("W1").Identity
			old := *id
			id.Session = session
			if recorded {
				team.Rebinds = append(team.Rebinds, RebindRecord{OpID: "op-" + session, At: time.Now().Format(time.RFC3339), Result: "committed",
					Steps: []RebindStep{{Role: "W1", Pane: old.PaneID, Old: old, New: *id}}})
			}
			if err := newStore().save(team); err != nil {
				t.Fatal(err)
			}
			record := filepath.Join(filepath.Dir(u.record), session+".jsonl")
			writeFile(t, record, []byte("{}\n"))
			return record
		}
	}
	state := func(u *unsureEnv) submitState {
		team := mustLoad(u.t, u.id)
		a := u.spawnApp(&[][]string{})
		return a.paneDelivery(team, readLedger(filepath.Join(team.TaskDir, "op")), "op/O1-000")
	}
	t.Run("中间会话提交", func(t *testing.T) {
		u, move := setup(t)
		appendRecord(move(true, "sess-b"), "accepted", u.prompt)
		move(true, "sess-c")
		eq(t, state(u), submitDone, "三份记录都看")
	})
	t.Run("最早会话提交", func(t *testing.T) {
		u, move := setup(t)
		appendRecord(u.record, "accepted", u.prompt)
		move(true, "sess-b")
		move(true, "sess-c")
		eq(t, state(u), submitDone, "不只看最后一份旧记录")
	})
	t.Run("一次重绑没提交过", func(t *testing.T) {
		u, move := setup(t)
		move(true, "sess-b")
		eq(t, state(u), submitNone, "确定没提交")
	})
	t.Run("旧记录删了", func(t *testing.T) {
		u, move := setup(t)
		move(true, "sess-b")
		if err := os.Remove(u.record); err != nil {
			t.Fatal(err)
		}
		eq(t, state(u), submitUnsure, "判断不了")
	})
	t.Run("没记录的换会话之后又重绑", func(t *testing.T) {
		u, move := setup(t)
		move(false, "sess-b")
		move(true, "sess-c")
		eq(t, state(u), submitUnsure, "判断不了")
	})
	t.Run("先重绑后被拦", func(t *testing.T) {
		u, _ := setup(t)
		team := mustLoad(t, u.id)
		r := team.role("W1")
		before := *r.Identity
		before.Session = "sess-before"
		team.Rebinds = []RebindRecord{{OpID: "op-early", At: time.Now().Add(-time.Hour).Format(time.RFC3339), Result: "committed",
			Steps: []RebindStep{{Role: "W1", Old: before, New: *r.Identity}}}}
		rows := readLedger(filepath.Join(team.TaskDir, "op"))
		hit := *hookRejection(rows, "op/O1-000")
		hit.Target = &before
		eq(t, submittedSince(team, "W1", r, &hit, deliveredFile(team, team, hit), time.Now().Add(-time.Minute), nil), submitNone, "重绑记录说得清")
	})
}

// 版本对不上的回报证明不了请求已送达。
func TestReportWithOtherVersionDoesNotProve(t *testing.T) {
	h := hookSetup(t)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.send("--set", "handoff=h1")
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "")
	u := &unsureEnv{hookEnv: h}
	u.unreadable(t, h.record, func() { h.run(append(u.report(), "--set", "handoff=h2")...) })
	eq(t, u.last().Delivery+" "+u.last().Note, "NOT_SENT "+noteHookBlocked, "不补记")
}

// 转交别人的回报不算证明。
func TestForwardedReportDoesNotProve(t *testing.T) {
	u := unsureSetup(t)
	u.drifted(t, func() { u.mustFail(u.report()...) })
	team := mustLoad(t, u.id)
	sub := filepath.Join(team.TaskDir, "op")
	a := u.spawnApp(&[][]string{})
	row := *lastRow(sub, "op/W1-000")
	u.unreadable(t, u.record, func() {
		if _, err := a.proveByStoredReport(team, sub, "A1", row); err != nil {
			t.Fatal(err)
		}
	})
	eq(t, u.last().Delivery, "UNKNOWN", "不补记")
}

// 控制单独确认送达后，缺恢复字段的旧回报不能投；重新登记结清后，旧回报可以补投收尾。
func TestOldReportAfterResumeDelivered(t *testing.T) {
	h := hookSetup(t)
	h.send()
	u := &unsureEnv{hookEnv: h}
	blocked := u.report()
	blocked[len(blocked)-3] = "BLOCKED"
	h.mustRun(blocked...)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.send("--set", "resumes=op/W1-000", "--set", "execution_request=op/O1-000")
	ps := h.prompts(h.worker)
	defer os.Chmod(h.record, 0o644)
	os.Chmod(h.record, 0)
	record := u.drifted(t, func() { u.mustFail(u.report()...) })
	os.Chmod(h.record, 0o644)
	appendRecord(h.record, "accepted", ps[len(ps)-1])
	t.Setenv("HERDR_PANE_ID", ownerPane(t, u.id))
	u.mustRun("send", "--team", u.id, "--from", "O1", "--resend", "op/O1-001")
	t.Setenv("HERDR_PANE_ID", string(mustLoad(t, u.id).role("W1").Pane))
	for _, extra := range [][]string{nil, {"--wait-idle", "5s"}} {
		out := u.mustFail(append([]string{"send", "--team", u.id, "--resend", "op/W1-001"}, extra...)...)
		has(t, out, "缺少恢复字段", "拒绝补投")
	}
	t.Setenv("NAKAMA_FAKE_RECORD", record)
	t.Setenv("HERDR_PANE_ID", string(mustLoad(t, u.id).role("W1").Pane))
	u.mustRun(u.report()...)
	has(t, u.mustRun("status", "--team", u.id), "open=1", "只剩旧回报")
	u.mustRun("send", "--team", u.id, "--resend", "op/W1-001")
	out := u.mustRun("status", "--team", u.id)
	has(t, out, "open=0", "原请求结清")
	hasNot(t, out, "NOT_SENT op/W1-001", "不再列未送达")
}

// 回报登记之后才发出的控制，不妨碍补投它。
func TestOldReportWithLaterControl(t *testing.T) {
	h := hookSetup(t)
	h.send()
	u := &unsureEnv{hookEnv: h}
	blocked := u.report()
	blocked[len(blocked)-3] = "BLOCKED"
	h.mustRun(blocked...)
	record := u.drifted(t, func() { u.mustFail(u.report()...) })
	t.Setenv("HERDR_PANE_ID", ownerPane(t, u.id))
	t.Setenv("NAKAMA_FAKE_RECORD", record)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.send("--set", "resumes=op/W1-000", "--set", "execution_request=op/O1-000")
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "")
	t.Setenv("HERDR_PANE_ID", string(mustLoad(t, u.id).role("W1").Pane))
	eq(t, lastRow(filepath.Join(mustLoad(t, u.id).TaskDir, "op"), "op/O1-001").Note, noteHookBlocked, "前置：控制被拦")
	_, out := u.run("send", "--team", u.id, "--resend", "op/W1-001")
	hasNot(t, out, "缺少恢复字段", "照常补投")
}

// 跨编组补投资格不符（带 --from）时，拒绝之前不补记对方的请求。
func TestCrossResendRefusedBeforeProof(t *testing.T) {
	h, dst, owner, record := hookCrossBlocked(t)
	ps := h.prompts(owner.Name)
	t.Setenv("HERDR_PANE_ID", ownerPane(t, dst))
	(&unsureEnv{hookEnv: h}).unreadable(t, record, func() {
		h.run("send", "--team", dst, "--task", "op", "--to-team", h.id, "--responds-to", "op/O1-000", "--status", "DONE", "--title", "答复", "--file", h.body)
	})
	// 答复登记时已经补记；删掉那一行，当作它没补上。
	ledger := filepath.Join(mustLoad(t, h.id).TaskDir, "op", ledgerName)
	data, err := os.ReadFile(ledger)
	if err != nil {
		t.Fatal(err)
	}
	lines := slices.DeleteFunc(strings.SplitAfter(string(data), "\n"), func(l string) bool { return strings.Contains(l, noteReplyConfirmed) })
	writeFile(t, ledger, []byte(strings.Join(lines, "")))
	appendRecord(record, "accepted", ps[len(ps)-1])
	rows := func() int { return len(readLedger(filepath.Join(mustLoad(t, h.id).TaskDir, "op"))) }
	before := rows()
	out := h.mustFail("send", "--team", dst, "--from", "O1", "--resend", "op/O1-000")
	has(t, out, "不接受 --from", "拒绝原因")
	eq(t, rows(), before, "对方台账没有补记")
}
