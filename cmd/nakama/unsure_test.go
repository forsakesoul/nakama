package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// unsureSetup：消息被 hook 拦下后，在记录读不到时补投了一次，台账末行是“结果不明（判断不了）”。
type unsureEnv struct {
	*hookEnv
	prompt string
	resend []string
}

func unsureSetup(t *testing.T) *unsureEnv {
	t.Helper()
	return unsureSetupOn(t, hookSetup(t))
}

// advisedSetup 同 hookSetup，另有一个有真实身份的 Claude 审查者 A1。
func advisedSetup(t *testing.T) *hookEnv {
	t.Helper()
	return hookSetupWith(t, func(e *tenv) {
		e.rawConfig(`{ "default_profile": { "owner": "codex/gpt-6.2-sol:high", "worker": "cc/haiku:low", "advisor": "cc/haiku:low" }, "projects": {} }`)
	})
}

func unsureSetupOn(t *testing.T, h *hookEnv) *unsureEnv {
	t.Helper()
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.send()
	ps := h.prompts(h.worker)
	u := &unsureEnv{hookEnv: h, prompt: ps[len(ps)-1], resend: []string{"send", "--team", h.id, "--from", "O1", "--resend", "op/O1-000"}}
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "accepted")
	u.unreadable(t, h.record, func() {
		if ok, out := h.run(u.resend...); ok {
			t.Fatal(out)
		}
	})
	return u
}

func (u *unsureEnv) unreadable(t *testing.T, record string, f func()) {
	t.Helper()
	if err := os.Chmod(record, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(record, 0o644)
	f()
}

// report 是 W1 对原请求的完成回报。
func (u *unsureEnv) report() []string {
	return []string{"send", "--team", u.id, "--from", "W1", "--task", "op", "--to", "O1", "--title", "完成", "--file", u.body, "--status", "DONE", "--responds-to", "op/O1-000"}
}

func (u *unsureEnv) ownerName() string { return mustLoad(u.t, u.id).role("O1").Name }

func (u *unsureEnv) submits() int { return len(u.prompts(u.worker)) }

func (u *unsureEnv) last() message {
	return *lastRow(filepath.Join(mustLoad(u.t, u.id).TaskDir, "op"), "op/O1-000")
}

// draft 让收件人输入框里有没提交的文字；返回清掉它的函数。
func (u *unsureEnv) draft(t *testing.T) (clear func()) {
	t.Helper()
	screen := filepath.Join(u.root, "composer.txt")
	writeFile(t, screen, []byte("────────\r\n❯\u00a0被退回的原文\r\n────────\r\n"))
	t.Setenv("FAKE_COMPOSER_FILE", screen)
	return func() { writeFile(t, screen, nil) }
}

// 记录恢复可读后照记录判断：已按过回车的只登记。
func TestUnsureThenReadableRegisters(t *testing.T) {
	u := unsureSetup(t)
	n := u.submits()
	appendRecord(u.record, "accepted", u.prompt)
	u.mustRun(u.resend...)
	eq(t, u.submits(), n, "不重复投递")
	eq(t, u.last().Note, notePaneSubmitted, "只登记")
}

// 记录恢复可读、原文还在输入框里：照被拦处理，用户按回车后后台补投只登记。
func TestUnsureKeepsHookRejection(t *testing.T) {
	u := unsureSetup(t)
	n := u.submits()
	clearDraft := u.draft(t)
	has(t, u.mustRun("attention"), "按回车即可送达", "记录读得到：照被拦提示")
	u.run(u.resend...)
	eq(t, u.submits(), n, "有草稿不投")
	appendRecord(u.record, "accepted", u.prompt)
	clearDraft()
	u.run(append(u.resend, "--wait-idle", "5s", "--background")...)
	eq(t, u.submits(), n, "后台补投不重复投递")
	eq(t, u.last().Note, notePaneSubmitted, "只登记")
}

// “已核对”只用一次：那次没投成，下次仍要先核对；后台补投从不算核对过。
func TestUnsureVerifiedOnlyOnce(t *testing.T) {
	u := unsureSetup(t)
	n := u.submits()
	u.unreadable(t, u.record, func() {
		u.run(append(u.resend, "--wait-idle", "1s", "--background")...)
		eq(t, u.submits(), n, "后台不投")
		clearDraft := u.draft(t)
		u.run(u.resend...)
		eq(t, u.submits(), n, "核对后那次遇到草稿")
		eq(t, u.last().Delivery, "NOT_SENT", "没投成")
		clearDraft()
		ok, out := u.run(u.resend...)
		eq(t, ok, false, out)
		eq(t, u.submits(), n, "重新核对")
		u.mustRun(u.resend...)
		eq(t, u.submits(), n+1, "再核对后投一次")
	})
}

// 收件人按回车后直接回报：照常补记送达并结清。
func TestUnsureThenReportRegisters(t *testing.T) {
	u := unsureSetup(t)
	n, owner := u.submits(), len(u.prompts(u.ownerName()))
	appendRecord(u.record, "accepted", u.prompt)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "")
	u.mustRun(u.report()...)
	eq(t, u.last().Delivery+" "+u.last().Note, "SENT "+notePaneSubmitted, "补记送达")
	has(t, u.mustRun("status", "--team", u.id), "open=0", "结清")
	eq(t, u.submits(), n, "没有再投给 W1")
	eq(t, len(u.prompts(u.ownerName())), owner+1, "回报投给 O1 一次")
}

// 回报时记录仍读不到：收件人自己的回报就是送达证据，之后记录恢复可读也不翻案。
func TestUnsureReportProvesDelivery(t *testing.T) {
	u := unsureSetup(t)
	n := u.submits()
	appendRecord(u.record, "accepted", u.prompt)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "")
	u.unreadable(t, u.record, func() { u.mustRun(u.report()...) })
	eq(t, u.last().Delivery+" "+u.last().Note, "SENT "+noteReplyConfirmed, "回报确认")
	has(t, u.mustRun("status", "--team", u.id), "open=0", "结清")
	eq(t, len(u.attention(t).Items), 0, "面板没有待办")
	eq(t, u.submits(), n, "没有再投给 W1")
}

// 记录读得全、确定没提交过：回报不能当证据。
func TestReportDoesNotProveUnsubmitted(t *testing.T) {
	u := unsureSetup(t)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "")
	u.run(u.report()...)
	eq(t, u.last().Delivery, "UNKNOWN", "不补记")

	// 同一状态下 status 只按未送达列一次。
	out := u.mustRun("status", "--team", u.id)
	has(t, out, "NOT_SENT op/O1-000", "按未送达列出")
	hasNot(t, out, "UNKNOWN op/O1-000", "不再列结果不明")
	hasNot(t, out, "WAITING op/O1-000", "不算等回报")
	eq(t, strings.Join(attentionKinds(u.attention(t)), " "), "undelivered@W1", "待办一致")
}

// 两次读之间记录恢复可读：门内只按一次判断走，已提交的只登记。
func TestUnsureGateRecordComesBack(t *testing.T) {
	u := unsureSetup(t)
	n := u.submits()
	appendRecord(u.record, "accepted", u.prompt)
	if err := os.Chmod(u.record, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(u.record, 0o644)
	swap(t, &rereadHook, func() { os.Chmod(u.record, 0o644) })
	a := u.spawnApp(&[][]string{})
	team := mustLoad(t, u.id)
	m := u.last()
	os.Setenv("HERDR_PANE_ID", ownerPane(t, u.id))
	delivery, note := a.deliver(team, filepath.Join(team.TaskDir, "op"), &m, false)
	a.unlockAll()
	eq(t, delivery+" "+note, "SENT "+notePaneSubmitted, "只登记")
	eq(t, u.submits(), n, "没有投递")
}

// “已核对”只管一次：认领后中断，下次记录仍读不到要重新核对。
func TestUnsureVerifiedClaimSurvivesInterrupt(t *testing.T) {
	u := unsureSetup(t)
	n := u.submits()
	sub := filepath.Join(mustLoad(t, u.id).TaskDir, "op")
	u.unreadable(t, u.record, func() {
		a := u.spawnApp(&[][]string{})
		a.rt = driftHost{Host: a.rt, passed: func() {
			if lastRow(sub, "op/O1-000").Note == noteHookVerified {
				panic("中断")
			}
		}}
		func() {
			defer func() { recover(); a.unlockAll() }()
			a.dispatch(u.resend)
		}()
		eq(t, lastRow(sub, "op/O1-000").Note, noteHookVerified, "核对已认领")
		if ok, out := u.run(u.resend...); ok {
			t.Fatal(out)
		}
		eq(t, lastRow(sub, "op/O1-000").Note, noteHookUnverified, "重新核对")
	})
	eq(t, u.submits(), n, "没有投递")
}

func TestUnsureCrossTeamReport(t *testing.T) {
	h, dst, owner, record := hookCrossBlocked(t)
	ps := h.prompts(owner.Name)
	resend := []string{"send", "--team", h.id, "--resend", "op/O1-000"}
	(&unsureEnv{hookEnv: h}).unreadable(t, record, func() {
		if ok, out := h.run(resend...); ok {
			t.Fatal(out)
		}
	})
	appendRecord(record, "accepted", ps[len(ps)-1])
	n := len(h.prompts(owner.Name))
	t.Setenv("HERDR_PANE_ID", ownerPane(t, dst))
	h.mustRun("send", "--team", dst, "--task", "op", "--to-team", h.id, "--responds-to", "op/O1-000", "--status", "DONE", "--title", "答复", "--file", h.body)
	dir, err := inboxDir(mustLoad(t, dst), false)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, inboxFind(readLedger(dir), h.id+":O1", "op/O1-000").Delivery, "SENT", "收件箱补登记")
	eq(t, len(h.prompts(owner.Name)), n, "没有再投给对方")
}

// 开头读得到、进了输入门才读不到：同样不提交。
func TestUnsureInsideGate(t *testing.T) {
	u := unsureSetup(t)
	n := u.submits()
	a := u.spawnApp(&[][]string{})
	team := mustLoad(t, u.id)
	sub := filepath.Join(team.TaskDir, "op")
	os.Setenv("HERDR_PANE_ID", ownerPane(t, u.id))
	m := u.last()
	u.unreadable(t, u.record, func() {
		delivery, note := a.deliver(team, sub, &m, false)
		a.unlockAll()
		eq(t, delivery, "NOT_SENT", "门内不提交："+note)
		eq(t, strings.HasPrefix(note, noteHookUnverified), true, note)
	})
	eq(t, u.submits(), n, "没有投递")
}

// 跨编组被拦：对方记录动了本组面板要看得见；对方编组记录没了就不再叫用户去那个窗口按回车。
func TestCrossRecipientRecordAndGone(t *testing.T) {
	h, dst, owner, record := hookCrossBlocked(t)
	ps := h.prompts(owner.Name)
	load := func() (*panel, *panelRow) {
		p := newPanel(&app{stdout: &syncBuf{}, stderr: &syncBuf{}, root: h.repoRoot, st: newStore()})
		p.reload()
		p.sel = panelSel{key: panelKey{"herdr", h.id}}
		p.load()
		return p, p.rows[p.sel.key]
	}
	p, r := load()
	before := p.marks(r)[dst+":O1"]
	eq(t, before != "", true, "对方记录纳入 marks")
	p.probe()
	appendRecord(record, "accepted", ps[len(ps)-1])
	// Herdr 没有事件流：记录动了就要重算本组。
	p.takeStats()
	p.probe()
	p.inquire(panelNow(), false)
	(&costEnv{p: p}).quiesce(t)
	eq(t, p.stats["local"] > 0, true, "真的刷新")
	eq(t, p.marks(r)[dst+":O1"] != before, true, "记录增长后 marks 变化")

	if err := os.Remove(newStore().file(dst)); err != nil {
		t.Fatal(err)
	}
	_, r = load()
	_, text := r.classify()
	has(t, text, "收件编组 "+dst+" 已不存在，不会再送达", "状态列")
	// 后台等待者还在也照样写明：它送不到。
	release := holdFlock(t, p.a.waiterLockPath("resend-op/O1-000"), syscall.LOCK_EX)
	_, r = load()
	_, text = r.classify()
	release()
	has(t, text, "不会再送达", "有等待者时")
	out := h.mustRun("status", "--team", h.id)
	has(t, out, "收件编组 "+dst+" 已不存在，不会再送达。", "status 提示")
	hasNot(t, out, "按回车即可送达", "不再叫用户去按回车")
	has(t, h.mustRun("attention"), "没有需要处理的事项", "送不到的不列")
}

// 回报进来之后、取锁之前原请求被改投给 A1 并又被拦下：W1 的回报证明不了 A1 收到。
func TestReportDoesNotProveRetargeted(t *testing.T) {
	h := advisedSetup(t)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.send()
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "")
	u := &unsureEnv{hookEnv: h}
	assignSession(h.tenv, h.id, "A1", "sess-advisor")
	record := filepath.Join(filepath.Dir(h.record), "sess-advisor.jsonl")
	writeFile(t, record, []byte("{}\n"))
	defer os.Chmod(record, 0o644)
	once := false
	swap(t, &restHook, func(point string) {
		if point != "report-lock" || once {
			return
		}
		once = true
		t.Setenv("NAKAMA_FAKE_RECORD", record)
		t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
		h.run("send", "--team", h.id, "--from", "O1", "--resend", "op/O1-000", "--to", "A1")
		eq(t, u.last().To+" "+u.last().Note, "A1 "+noteHookBlocked, "改投后又被拦")
		t.Setenv("NAKAMA_FAKE_RECORD_MODE", "")
		if err := os.Chmod(record, 0); err != nil {
			t.Fatal(err)
		}
	})
	h.run(u.report()...)
	eq(t, once, true, "交错发生")
	eq(t, u.last().To+" "+u.last().Delivery, "A1 NOT_SENT", "不补记")
}

// drifted：收件人换了会话后回报，回报只登记；返回重绑后新会话的记录。
func (u *unsureEnv) drifted(t *testing.T, report func()) (record string) {
	t.Helper()
	assignSession(u.tenv, u.id, "O1", "sess-owner") // 重绑要求每个成员都上报会话号
	w := mustLoad(t, u.id).role("W1")
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "")
	t.Setenv("HERDR_PANE_ID", string(w.Pane))
	u.rowSet(w.Name, string(w.Pane), w.Identity.TerminalID, w.Identity.Kind, "sess-new")
	record = filepath.Join(filepath.Dir(u.record), "sess-new.jsonl")
	writeFile(t, record, []byte("{}\n"))
	report()
	u.mustRun("rebind", "--team", u.id, "--confirm-session", "W1=sess-new")
	return record
}

// 补投漂移时登记的回报：后台补投、写明原收件人的 --to，都照样先补记原请求。
func TestResentReportProvesDeliveryByAnyPath(t *testing.T) {
	for name, extra := range map[string][]string{"wait-idle": {"--wait-idle", "5s"}, "to": {"--to", "O1"}} {
		t.Run(name, func(t *testing.T) {
			u := unsureSetup(t)
			record := u.drifted(t, func() { u.mustFail(u.report()...) })
			defer os.Chmod(u.record, 0o644)
			os.Chmod(u.record, 0)
			u.unreadable(t, record, func() {
				u.mustRun(append([]string{"send", "--team", u.id, "--resend", "op/W1-000"}, extra...)...)
			})
			eq(t, u.last().Delivery+" "+u.last().Note, "SENT "+noteReplyConfirmed, "原请求补记")
			has(t, u.mustRun("status", "--team", u.id), "open=0", "结清")
		})
	}
}

// 回报改投给别人之后，再补投它也证明不了原请求。
func TestResentElsewhereDoesNotProve(t *testing.T) {
	u := unsureSetupOn(t, advisedSetup(t))
	assignSession(u.tenv, u.id, "A1", "sess-advisor")
	record := u.drifted(t, func() { u.mustFail(u.report()...) })
	defer os.Chmod(u.record, 0o644)
	os.Chmod(u.record, 0)
	u.unreadable(t, record, func() {
		u.mustRun("send", "--team", u.id, "--resend", "op/W1-000", "--to", "A1")
		eq(t, u.last().Delivery, "UNKNOWN", "改投时不补记")
		u.run("send", "--team", u.id, "--resend", "op/W1-000")
		u.run("send", "--team", u.id, "--resend", "op/W1-000", "--wait-idle", "1s")
	})
	eq(t, u.last().Delivery, "UNKNOWN", "原请求不补记")
}

// 在旧会话里按了回车，之后换会话并重绑：按当时会话的记录判断，不重复投递。
func TestSubmittedInReplacedSession(t *testing.T) {
	u := unsureSetup(t)
	n := u.submits()
	appendRecord(u.record, "accepted", u.prompt)
	u.drifted(t, func() {
		u.unreadable(t, u.record, func() { u.mustFail(u.report()...) })
	})
	t.Setenv("HERDR_PANE_ID", ownerPane(t, u.id))
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "accepted")
	u.mustRun(u.resend...)
	eq(t, u.submits(), n, "没有重复投递")
	eq(t, u.last().Note, notePaneSubmitted, "只登记")
}

// 换会话没有留下重绑记录：定位不到当时的会话，按判断不了处理。
func TestUnrecordedSessionChangeIsUnsure(t *testing.T) {
	u := unsureSetup(t)
	assignSession(u.tenv, u.id, "W1", "sess-other")
	writeFile(t, filepath.Join(filepath.Dir(u.record), "sess-other.jsonl"), []byte("{}\n"))
	team := mustLoad(t, u.id)
	a := u.spawnApp(&[][]string{})
	eq(t, a.paneDelivery(team, readLedger(filepath.Join(team.TaskDir, "op")), "op/O1-000"), submitUnsure, "判断不了")
}

// 投递后才被拒的消息记在旧会话的记录里：换会话后仍要提示，面板也跟着那份记录。
func TestLateBlockInReplacedSession(t *testing.T) {
	h := hookSetup(t)
	h.send()
	ps := h.prompts(h.worker)
	u := &unsureEnv{hookEnv: h}
	u.drifted(t, func() {})
	appendRecord(h.record, "blocked", ps[len(ps)-1])
	team := mustLoad(t, h.id)
	a := u.spawnApp(&[][]string{})
	late := a.lateBlocks(team, "W1", "")
	eq(t, len(late), 1, "仍要提示")
	p := newPanel(&app{stdout: &syncBuf{}, stderr: &syncBuf{}, root: h.repoRoot, st: newStore()})
	p.reload()
	p.sel = panelSel{key: panelKey{"herdr", h.id}}
	p.load()
	r := p.rows[p.sel.key]
	before := p.marks(r)["W1"]
	appendRecord(h.record, "accepted", ps[len(ps)-1])
	eq(t, p.marks(r)["W1"] != before, true, "旧记录增长后 marks 变化")
	eq(t, len(a.lateBlocks(team, "W1", "")), 0, "在旧会话提交后撤下")
}

// 控制被拦、回报登记时判断不了：这条回报缺恢复字段，补投拒绝；重新登记一条才结清。
func TestResentReportWithoutResumeFields(t *testing.T) {
	h := hookSetup(t)
	h.send()
	u := &unsureEnv{hookEnv: h}
	blocked := u.report()
	blocked[len(blocked)-3] = "BLOCKED"
	h.mustRun(blocked...)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.send("--set", "resumes=op/W1-000", "--set", "execution_request=op/O1-000")
	defer os.Chmod(h.record, 0o644)
	os.Chmod(h.record, 0)
	record := u.drifted(t, func() { u.mustFail(u.report()...) })
	u.unreadable(t, record, func() {
		out := u.mustFail("send", "--team", u.id, "--resend", "op/W1-001")
		has(t, out, "缺少恢复字段", "拒绝补投")
	})
}

// 回报已登记、请求处于暂停：恢复控制在登记时就确认了，补投回报后结清。
func TestResentReportAfterBlockedResumeWhilePaused(t *testing.T) {
	h := hookSetup(t)
	h.send()
	u := &unsureEnv{hookEnv: h}
	paused := u.report()
	paused[len(paused)-3] = "CONTEXT_READY"
	h.mustRun(paused...)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.send("--set", "resumes=op/W1-000", "--set", "execution_request=op/O1-000")
	ps := h.prompts(h.worker)
	appendRecord(h.record, "accepted", ps[len(ps)-1])
	u.drifted(t, func() { u.mustFail(u.report()...) })
	u.mustRun("send", "--team", u.id, "--resend", "op/W1-001")
	has(t, u.mustRun("status", "--team", u.id), "open=0", "结清")
}

// 认领写不进：这次不投，并说明要再核对。
func TestUnsureClaimWriteFails(t *testing.T) {
	u := unsureSetup(t)
	n := u.submits()
	ledger := filepath.Join(mustLoad(t, u.id).TaskDir, "op", ledgerName)
	if err := os.Chmod(ledger, 0o400); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(ledger, 0o600)
	u.unreadable(t, u.record, func() {
		ok, out := u.run(u.resend...)
		eq(t, ok, false, out)
		has(t, out, "重试前请再核对一次", "提示")
	})
	eq(t, u.submits(), n, "没有投递")
}

// 会话漂移时回报没送出，重绑后原作者补投它：回报生效前照样先补记原请求。
func TestResentReportProvesDelivery(t *testing.T) {
	u := unsureSetup(t)
	assignSession(u.tenv, u.id, "O1", "sess-owner") // 重绑要求每个成员都上报会话号
	w := mustLoad(t, u.id).role("W1")
	pane := string(w.Pane)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "")
	t.Setenv("HERDR_PANE_ID", pane)
	u.rowSet(w.Name, pane, w.Identity.TerminalID, w.Identity.Kind, "sess-new")
	writeFile(t, filepath.Join(filepath.Dir(u.record), "sess-new.jsonl"), []byte("{}\n"))
	out := u.mustFail(u.report()...)
	has(t, out, "delivery=NOT_SENT", "漂移时回报只登记")
	eq(t, u.last().Delivery, "UNKNOWN", "原请求不补记")
	u.mustRun("rebind", "--team", u.id, "--confirm-session", "W1=sess-new")
	u.unreadable(t, filepath.Join(filepath.Dir(u.record), "sess-new.jsonl"), func() {
		u.mustRun("send", "--team", u.id, "--resend", "op/W1-000")
	})
	eq(t, u.last().Delivery+" "+u.last().Note, "SENT "+noteReplyConfirmed, "原请求补记")
	has(t, u.mustRun("status", "--team", u.id), "open=0", "结清")
}
