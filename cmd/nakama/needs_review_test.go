package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// 拦下看整本台账：之后一次没提交成仍算拦下，列在状态里但不进“需要你”；用户在收件人窗口提交后改写。
func TestNeedsYouHookHeld(t *testing.T) {
	h := hookSetup(t)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.send()
	classify := func() (panelGroup, string, bool) {
		p := newPanel(&app{stdout: &syncBuf{}, stderr: &syncBuf{}, root: h.repoRoot, st: newStore()})
		p.reload()
		p.sel = panelSel{key: panelKey{"herdr", h.id}}
		p.load()
		r := p.rows[p.sel.key]
		g, text := r.classify()
		notify := false
		for _, it := range r.live.attention {
			notify = notify || needsApproval(it)
		}
		return g, text, notify
	}
	held := func(name string) {
		t.Helper()
		g, text, notify := classify()
		eq(t, g != groupNeedYou, true, name)
		eq(t, text, "发给 W1 的消息被对方的 hook 拦下，到它的窗口处理", name)
		eq(t, notify, false, name+"：不通知")
	}
	held("拦下")
	ps := h.prompts(h.worker)
	appendNotSent(t, h, "op/O1-000", "input_draft_or_unknown")
	held("拦下后又一次没提交成")
	// 后台等待锁还在也一样：被拦的消息它不会补投。
	release := holdFlock(t, (&app{st: newStore()}).waiterLockPath("resend-op/O1-000"), syscall.LOCK_EX)
	held("有后台等待锁")
	has(t, h.mustRun("attention"), "被收件人的 UserPromptSubmit hook 拦下", "attention 一致")
	release()
	appendRecord(h.record, "accepted", ps[len(ps)-1])
	g, text, notify := classify()
	eq(t, g != groupNeedYou, true, "提交后离开："+text)
	eq(t, text, "已在 W1 窗口送达，等 O1 登记", "状态")
	eq(t, notify, false, "提交后不通知")
}

// 记录里的时间不保证递增：一块的第一条早于截止点，后面的不一定。
func TestScanPaneOutOfOrder(t *testing.T) {
	prompt := "[派单]\nreq=op/O1-000 from=O1 to=W1\nfile=/x.md\n"
	head, ok := parsePromptHead(prompt)
	eq(t, ok, true, "前置")
	now := time.Now().UTC().Truncate(time.Second)
	at := func(b []byte, when time.Time) []byte {
		var v map[string]any
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		v["timestamp"] = when.Format(time.RFC3339)
		return recordLine(v)
	}
	old := recordLine(map[string]any{"type": "assistant", "timestamp": now.Add(-time.Hour).Format(time.RFC3339), "x": strings.Repeat("a", 200)})
	fresh := recordLine(map[string]any{"type": "assistant", "timestamp": now.Format(time.RFC3339)})
	oldChunk := recordChunkSize
	recordChunkSize = int64(len(old) + len(fresh) + 1)
	t.Cleanup(func() { recordChunkSize = oldChunk })
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeFile(t, path, bytes.Join([][]byte{old, at(blockedRecord(prompt, blockedEnding()), now), at(userRecord(prompt), now), old, fresh}, nil))
	eq(t, scanPane(path, head, now), submitDone, "乱序不提前停")
}

// localRefresh 走正式的本地重算入口，等结果装回。
func localRefresh(t *testing.T, p *panel, r *panelRow) {
	t.Helper()
	r.localAt = time.Time{}
	eq(t, p.requestLocal(r), true, "本地重算")
	for r.localBusy {
		(<-p.results)(p)
	}
}

// 迟到拦截和停滞由台账与记录算出：本地重算一并重算，不沿用旧值。
func TestLocalRefreshRecomputesDerived(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	r := p.rows[p.sel.key]
	m := r.member("W1")
	m.Stalled, m.blocked = &stalledView{Req: "op/O1-000", Minutes: 30, since: time.Now()}, []lateBlock{{Req: "op/O1-000"}}
	localRefresh(t, p, r)
	m = r.member("W1")
	eq(t, m.Stalled == nil && m.blocked == nil, true, "按台账与记录重算")
}

// 状态列写的操作要和回车实际做的一致。
func TestStatusTextMatchesEnter(t *testing.T) {
	for _, c := range []struct {
		name, kind, reason, member, sel string
		prep                            func(t *testing.T, e *tenv, f *panelFake, p *panel)
		text, notice                    string
		pressed, unsure                 bool
	}{
		{name: "锚点 candidate", kind: "rebind_needed", reason: "candidate", member: "anchor", text: "按 r 重绑"},
		{name: "重绑计划未完成", kind: "rebind_needed", reason: "plan_unfinished", text: "按 r 重绑", notice: "rebind --team",
			prep: func(t *testing.T, e *tenv, f *panelFake, p *panel) {
				p.rows[p.sel.key].disk.team.RebindPending = &RebindPlan{}
			}},
		{name: "成员 stale", kind: "rebind_needed", reason: "stale", member: "W1", text: "关闭 W1 的 pane 后运行 reopen"},
		{name: "成员已关闭", kind: "closed", member: "W1", sel: "W1", text: "按回车查看找回命令", notice: "reopen",
			prep: func(t *testing.T, e *tenv, f *panelFake, p *panel) {
				f.close(memberPane(t, p, "W1"))
				p.load()
			}},
		{name: "跨编组被拦", kind: "undelivered", reason: noteHookBlocked, member: "task_b:O1", text: "发给编组 task_b 的 O1 的消息被对方的 hook 拦下", notice: "发给编组 task_b 的 O1"},
		{name: "跨编组判断不了", kind: "undelivered", reason: noteHookBlocked, member: "task_b:O1", unsure: true, text: "到编组 task_b 的 O1 窗口核对是否收到消息", notice: "到编组 task_b 的 O1 窗口"},
		{name: "跨编组已提交", kind: "undelivered", reason: noteHookBlocked, member: "task_b:O1", pressed: true, text: "已在编组 task_b 的 O1 窗口送达", notice: "已在编组 task_b 的 O1 窗口"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, f, p, _ := panelRexEnv(t)
			if c.prep != nil {
				c.prep(t, e, f, p)
			}
			r := p.rows[p.sel.key]
			r.live.attention = []attentionItem{{Runtime: "rex", Kind: c.kind, Reason: strPtr(c.reason), Member: strPtr(c.member), approve: c.reason == noteHookBlocked && !c.pressed && !c.unsure, pressed: c.pressed, unsure: c.unsure}}
			_, text := r.classify()
			has(t, text, c.text, "状态列")
			if strings.Contains(c.member, ":") {
				hasNot(t, text, c.member, "不露出内部键")
			}
			if c.sel != "" {
				r.expanded, p.sel.member = true, c.sel
			}
			f.calls = nil
			if c.notice == "" {
				return
			}
			if r.disk.team.RebindPending != nil {
				// 这里只改了内存里的编组记录：按键会先因画面过期而只刷新，直接走回车的处理。
				p.open(p.sel, true)
				p.settle(t)
			} else {
				p.press(t, "enter")
			}
			has(t, p.noticeText(), c.notice, "回车给出的话")
			eq(t, p.jumps, 0, "不跳转："+f.log())
		})
	}
}

// 放行后记录继续长，仍认得已送达：--resend 只登记，不再投一次。
func TestPressedSurvivesRecordGrowth(t *testing.T) {
	h := hookSetup(t)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.send()
	ps := h.prompts(h.worker)
	appendRecord(h.record, "accepted", ps[len(ps)-1])
	later := recordLine(map[string]any{"type": "assistant", "timestamp": time.Now().UTC().Format(time.RFC3339), "x": strings.Repeat("a", 1000)})
	appendBytes(t, h.record, bytes.Repeat(later, 2200))
	n := len(h.prompts(h.worker))
	h.mustRun("send", "--team", h.id, "--from", "O1", "--resend", "op/O1-000")
	eq(t, len(h.prompts(h.worker)), n, "不重复投递")
	rows := h.rows()
	eq(t, rows[len(rows)-1].Note, notePaneSubmitted, "只登记")
}

// 判断不了时不直接投：先记成结果不明让人核对，面板不算“需要你”。
func TestUnreadableRecordIsUnsure(t *testing.T) {
	h := hookSetup(t)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.send()
	n := len(h.prompts(h.worker))
	if err := os.Chmod(h.record, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(h.record, 0o644) })
	p := newPanel(&app{stdout: &syncBuf{}, stderr: &syncBuf{}, root: h.repoRoot, st: newStore()})
	p.reload()
	p.sel = panelSel{key: panelKey{"herdr", h.id}}
	p.load()
	r := p.rows[p.sel.key]
	g, text := r.classify()
	eq(t, g != groupNeedYou, true, "不算需要你："+text)
	eq(t, text, "到 W1 的窗口核对是否收到消息", "状态")
	for _, it := range r.live.attention {
		eq(t, needsApproval(it), false, "不通知")
	}
	_, out := h.run("send", "--team", h.id, "--from", "O1", "--resend", "op/O1-000", "--wait-idle", "1s")
	has(t, out, "判断不了", "后台补投停下并写明原因")
	ok, out := h.run("send", "--team", h.id, "--from", "O1", "--resend", "op/O1-000")
	eq(t, ok, false, out)
	has(t, out, "判断不了", "先核对")
	eq(t, len(h.prompts(h.worker)), n, "没有投递")
	rows := h.rows()
	eq(t, rows[len(rows)-1].Delivery, "UNKNOWN", "转成结果不明")
	os.Chmod(h.record, 0o644)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "accepted")
	h.mustRun("send", "--team", h.id, "--from", "O1", "--resend", "op/O1-000")
	eq(t, len(h.prompts(h.worker)), n+1, "核对后再执行一次才投递")
}

func TestScanPane(t *testing.T) {
	oldMax, oldChunk := recordLineMax, recordChunkSize
	recordLineMax, recordChunkSize = 4<<10, 512
	t.Cleanup(func() { recordLineMax, recordChunkSize = oldMax, oldChunk })
	prompt := "[派单]\nreq=op/O1-000 from=O1 to=W1\nfile=/x.md\n"
	head, ok := parsePromptHead(prompt)
	eq(t, ok, true, "前置")
	now := time.Now().UTC().Truncate(time.Second)
	line := func(at time.Time, blocked bool) []byte {
		var b []byte
		if blocked {
			b = blockedRecord(prompt, blockedEnding())
		} else {
			b = userRecord(prompt)
		}
		var v map[string]any
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		v["timestamp"] = at.Format(time.RFC3339)
		return recordLine(v)
	}
	filler := func(at time.Time) []byte {
		return bytes.Repeat(recordLine(map[string]any{"type": "assistant", "timestamp": at.Format(time.RFC3339), "x": strings.Repeat("a", 200)}), 40)
	}
	record := func(parts ...[]byte) string {
		path := filepath.Join(t.TempDir(), "s.jsonl")
		writeFile(t, path, bytes.Join(parts, nil))
		return path
	}
	want := func(path string, s submitState, name string) {
		t.Helper()
		eq(t, scanPane(path, head, now), s, name)
	}
	// 落账前就按了回车：两条都早于落账时间，不能停在落账时间上。
	want(record(filler(now.Add(-time.Hour)), line(now.Add(-30*time.Second), true), line(now.Add(-20*time.Second), false), []byte("{}\n"), filler(now)), submitDone, "落账前按了回车")
	path := record(filler(now.Add(-time.Hour)), line(now, true))
	want(path, submitNone, "被拦")
	appendBytes(t, path, line(now, false))
	want(path, submitDone, "只读新增部分")
	appendBytes(t, path, line(now, true))
	want(path, submitNone, "放行后又被拦")
	writeFile(t, path, line(now, false))
	want(path, submitDone, "文件变小就重读")
	want(record(line(now, true), []byte(`{"type":"user"`)), submitUnsure, "末行没写完")
	want(record(line(now, true), []byte(strings.Repeat("a", 8<<10)+"\n")), submitUnsure, "超长行")
	want(filepath.Join(t.TempDir(), "none"), submitUnsure, "打不开")
}

func appendBytes(t *testing.T, path string, b []byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(b); err != nil {
		t.Fatal(err)
	}
}

// writeClaudeRecord 给 claude 成员造一份空的会话记录：读得全、没有提交过。
func writeClaudeRecord(t *testing.T, r *Role) {
	t.Helper()
	if r.Identity.Session == "" {
		t.Fatal("前置：成员没有会话号")
	}
	path := filepath.Join(os.Getenv("HOME"), ".claude", "projects", "p", r.Identity.Session+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, []byte("{}\n"))
}

// 台账打不开的任务没有条目，状态列不能因此写“空闲”。
func TestUnreadableLedgerNotIdle(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	team := mustLoadRex(t, p.sel.key.id)
	ledger := filepath.Join(team.TaskDir, "op", ledgerName)
	writeFile(t, ledger, nil)
	p.load()
	r := p.rows[p.sel.key]
	_, text := r.classify()
	eq(t, text == "台账读不出", false, "好台账")
	for _, broken := range []bool{true, false} {
		if err := os.Remove(ledger); err != nil {
			t.Fatal(err)
		}
		if broken {
			if err := os.Mkdir(ledger, 0o700); err != nil {
				t.Fatal(err)
			}
		} else {
			writeFile(t, ledger, nil)
		}
		localRefresh(t, p, r)
		_, text = r.classify()
		eq(t, text == "台账读不出", broken, "本地重算跟着台账变："+text)
	}
}

// 按键后会重读编组，合成的待办留不住：这两项用真实状态按。
func TestStatusTextKeysOnRealState(t *testing.T) {
	t.Run("成员 stale 回车只跳转", func(t *testing.T) {
		e, _, p, _ := panelRexEnv(t)
		e.rexTeamEdit(p.sel.key.id, func(m map[string]any) { rexRole(m, "W1")["stale"] = true })
		p.reload()
		p.load()
		_, text := p.rows[p.sel.key].classify()
		eq(t, text, "关闭 W1 的 pane 后运行 reopen", "状态列")
		p.press(t, "enter")
		eq(t, p.jumps, 1, "跳过去处理："+p.noticeText())
	})
	t.Run("锚点 candidate 按 r 进重绑确认", func(t *testing.T) {
		_, f, p, out := rebindEnv(t)
		_, text := p.rows[p.sel.key].classify()
		has(t, text, "按 r 重绑", "状态列")
		answer(p, "n\n")
		mark := len(out.String())
		p.press(t, "r")
		has(t, out.String()[mark:], "[y/N]", "进了重绑确认")
		eq(t, p.jumps, 0, "不跳转："+f.log())
	})
}

// 台账丢了、任务目录读不了，status、attention、面板说法一致。
func TestUnreadableLedgerEverywhere(t *testing.T) {
	e, _, p, _ := panelRexEnv(t)
	team := mustLoadRex(t, p.sel.key.id)
	sub := filepath.Join(team.TaskDir, "lost")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	body := filepath.Join(sub, "O1-000.md")
	writeFile(t, body, []byte("派单\n"))
	p.load()
	eq(t, len(p.rows[p.sel.key].live.view.UnreadTasks), 0, "刚写下的新任务不算")
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(body, old, old); err != nil {
		t.Fatal(err)
	}
	p.load()
	_, text := p.rows[p.sel.key].classify()
	eq(t, text, "台账读不出", "面板")
	has(t, e.mustRun("status", "--team", team.TeamID), "task lost: 台账读不出", "status")
	has(t, e.mustRun("status", "--team", team.TeamID, "--json"), `"unread_tasks":["lost"]`, "json")
	out := e.mustRun("attention")
	has(t, out, "task lost: 台账读不出", "attention")
	hasNot(t, out, "没有需要处理的事项", "读不出时不说没事")
	_, out = e.run("attention", "--json")
	has(t, out, `"code":"task_ledger"`, "attention --json 记错误")
	if err := os.Chmod(team.TaskDir, 0); err != nil {
		t.Fatal(err)
	}
	_, out = e.run("attention", "--json")
	has(t, out, `"code":"task_dir"`, "任务目录读不了")
	has(t, e.mustRun("status", "--team", team.TeamID), "任务目录读不出", "status")
	if err := os.Chmod(team.TaskDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// 台账是指向好文件的符号链接时读得到，不说读不出。
	real := filepath.Join(e.root, "ledger-copy")
	writeFile(t, real, []byte(`{"req":"lost/O1-000","delivery":"SYNC"}`+"\n"))
	if err := os.Symlink(real, filepath.Join(sub, ledgerName)); err != nil {
		t.Fatal(err)
	}
	p.load()
	eq(t, len(p.rows[p.sel.key].live.view.UnreadTasks), 0, "链接可读")
}

// 分块边界正好落在行首时，这一行也要看到。
func TestRecordStartChunkBoundary(t *testing.T) {
	swap(t, &recordChunkSize, int64(256))
	head := strings.Repeat("x", 299) + "\n"
	line := `{"timestamp":"2026-01-01T00:00:00Z","pad":"`
	line += strings.Repeat("y", int(recordChunkSize)-len(line)-len("\"}\n")) + "\"}\n"
	path := filepath.Join(t.TempDir(), "r.jsonl")
	writeFile(t, path, []byte(head+line))
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got, err := recordStart(f, int64(len(head)+len(line)), time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, got, int64(len(head)), "从这一行起读")
}

func TestTailCacheBounded(t *testing.T) {
	c := &tailCache[int]{}
	path := filepath.Join(t.TempDir(), "r")
	writeFile(t, path, []byte("x"))
	for i := range tailCacheMax + 20 {
		if _, _, err := c.get(strconv.Itoa(i), path, func([]byte) int { return i }); err != nil {
			t.Fatal(err)
		}
	}
	eq(t, len(c.entries), tailCacheMax, "条数上限")
	c.retain(nil)
	eq(t, len(c.entries), 0, "不在册的清掉")
}
