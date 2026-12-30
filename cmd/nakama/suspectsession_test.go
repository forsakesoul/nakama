package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

// sessionRecord 写一份 Codex 原生记录；dir 相对 CODEX_HOME（缺省 $HOME/.codex）。
func sessionRecord(e *tenv, dir, session, suffix string) string {
	e.t.Helper()
	full := filepath.Join(e.root, ".codex", dir)
	if err := os.MkdirAll(full, 0o700); err != nil {
		e.t.Fatal(err)
	}
	path := filepath.Join(full, "rollout-test-"+session+suffix)
	writeFile(e.t, path, []byte("record\n"))
	return path
}

const recordDay = "sessions/2026/01/02"

type driftEnv struct {
	*tenv
	id, body, sub            string
	name, pane, term, frozen string
}

// newDriftEnv：O1 与 W1 都是 codex，会话已回填，O1 的冻结会话有原生记录，当前在 O1 的 pane。
func newDriftEnv(t *testing.T) *driftEnv {
	t.Helper()
	e := newEnv(t)
	e.config("codex")
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	for _, rn := range []string{"O1", "W1"} {
		e.rowSet(e.str("roles", rn, "name"), e.str("roles", rn, "pane"), e.str("roles", rn, "identity", "terminal_id"), "codex", "sess-"+rn)
	}
	e.mustRun("init", "--team", id)
	x := &driftEnv{tenv: e, id: id, body: filepath.Join(e.root, "draft.md"), sub: filepath.Join(e.str("task_dir"), "op"),
		name: e.str("roles", "O1", "name"), pane: e.str("roles", "O1", "pane"), term: e.str("roles", "O1", "identity", "terminal_id"), frozen: "sess-O1"}
	writeFile(t, x.body, []byte("正文\n"))
	sessionRecord(e, recordDay, x.frozen, ".jsonl")
	t.Setenv("HERDR_PANE_ID", x.pane)
	return x
}

// report 让 pane 上报 session。
func (x *driftEnv) report(session string) { x.rowSet(x.name, x.pane, x.term, "codex", session) }

func (x *driftEnv) send(extra ...string) []string {
	return append([]string{"send", "--team", x.id, "--task", "op", "--to", "W1", "--title", "x", "--file", x.body}, extra...)
}

func (x *driftEnv) resend(req string, extra ...string) []string {
	return append([]string{"send", "--team", x.id, "--resend", req}, extra...)
}

func (x *driftEnv) noted(args ...string) (bool, string, []string) {
	x.t.Helper()
	var buf syncBuf
	var notes []string
	a := &app{stdout: &buf, stderr: &buf, root: x.repoRoot, st: newStore()}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	a.notify = func(title, body string) { notes = append(notes, title+" | "+body) }
	defer a.unlockAll()
	err := a.dispatch(args)
	return err == nil, buf.String(), notes
}

func TestMisreportedSessionSends(t *testing.T) {
	x := newDriftEnv(t)
	x.report("sess-internal")
	t.Setenv("CODEX_THREAD_ID", x.frozen)

	out := x.mustRun(x.send()...)
	has(t, out, "delivery=SENT", "误报会话号不挡发送")
	has(t, out, "疑为误报", "提示上报值可疑")
	rows := readLedger(x.sub)
	last := rows[len(rows)-1]
	eq(t, last.Sender.Session, x.frozen, "按冻结身份落账")
	eq(t, last.Note, "", "不带漂移 note")
	eq(t, x.str("roles", "O1", "identity", "session"), x.frozen, "不改名册")
	x.mustRun(x.send("--no-deliver")...)
	has(t, x.mustRun("rules", "--team", x.id), "Owner", "rules 可读")

	// --resend 与 --wait-idle 同一入口：收件人先漂移留下 NOT_SENT。
	w1, wp, wt := x.str("roles", "W1", "name"), x.str("roles", "W1", "pane"), x.str("roles", "W1", "identity", "terminal_id")
	x.rowSet(w1, wp, wt, "codex", "other-recipient")
	sessionRecord(x.tenv, recordDay, "other-recipient", ".jsonl")
	out = x.mustFail(x.send()...)
	has(t, out, "收件人", "收件人漂移照旧不投")
	req := readLedger(x.sub)[len(readLedger(x.sub))-1].Req
	x.rowSet(w1, wp, wt, "codex", "sess-W1")
	has(t, x.mustRun(x.resend(req)...), "delivery=SENT", "显式补投")
	has(t, x.mustRun(x.resend(req, "--wait-idle", "1s")...), "已送达", "后台补投子进程同一校验")
}

func TestMisreportedSessionCrossTeam(t *testing.T) {
	e, a, b, body := crossSetup(t)
	for _, id := range []string{a, b} {
		tm := mustLoad(t, id)
		r := tm.role("O1")
		e.rowSet(r.Name, string(r.Pane), r.Identity.TerminalID, "codex", "sess-"+id)
		e.mustRun("init", "--team", id)
		sessionRecord(e, recordDay, "sess-"+id, ".jsonl")
	}
	r := mustLoad(t, a).role("O1")
	e.rowSet(r.Name, string(r.Pane), r.Identity.TerminalID, "codex", "sess-internal")
	t.Setenv("HERDR_PANE_ID", string(r.Pane))
	send := []string{"send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步", "--file", body}
	t.Setenv("CODEX_THREAD_ID", "sess-else")
	_, out := e.run(send...)
	has(t, out, "消息已登记为 NOT_SENT", "缺少佐证照旧登记漂移")
	t.Setenv("CODEX_THREAD_ID", "sess-"+a)
	has(t, e.mustRun(send...), "delivery=SENT to="+b+":O1", "跨编组发送")
	// 首条漂移消息由原作者在跨编组重投守卫下补投。
	has(t, e.mustRun("send", "--team", a, "--resend", "op/O1-000"), "delivery=SENT", "跨编组人工补投")
}

// 逐项拿掉一个条件都不放行。
func TestMisreportedSessionRequiresEveryCondition(t *testing.T) {
	day := func(x *driftEnv) string { return filepath.Join(x.root, ".codex", "sessions") }
	for name, breakIt := range map[string]func(x *driftEnv){
		"变量缺失":   func(x *driftEnv) { x.t.Setenv("CODEX_THREAD_ID", "") },
		"变量不同":   func(x *driftEnv) { x.t.Setenv("CODEX_THREAD_ID", "sess-internal") },
		"只有from": func(x *driftEnv) { x.t.Setenv("HERDR_PANE_ID", "") },
		"候选有记录":  func(x *driftEnv) { sessionRecord(x.tenv, recordDay, "sess-internal", ".jsonl") },
		"候选已压缩":  func(x *driftEnv) { sessionRecord(x.tenv, "sessions/2025/12/31", "sess-internal", ".jsonl.zst") },
		"候选已归档":  func(x *driftEnv) { sessionRecord(x.tenv, "archived_sessions", "sess-internal", ".jsonl") },
		"目录不可读": func(x *driftEnv) {
			dir := filepath.Join(day(x), "2025")
			if err := os.Mkdir(dir, 0o000); err != nil {
				x.t.Fatal(err)
			}
			x.t.Cleanup(func() { os.Chmod(dir, 0o700) })
			if _, err := os.ReadDir(dir); err == nil {
				x.t.Skip("当前用户可读任意目录")
			}
		},
		"目录是坏链接": func(x *driftEnv) {
			if err := os.Symlink(filepath.Join(x.root, "gone"), filepath.Join(day(x), "2025")); err != nil {
				x.t.Fatal(err)
			}
		},
		"归档根是坏链接": func(x *driftEnv) {
			if err := os.Symlink(filepath.Join(x.root, "gone"), filepath.Join(x.root, ".codex", "archived_sessions")); err != nil {
				x.t.Fatal(err)
			}
		},
		"归档里的坏链接": func(x *driftEnv) {
			dir := filepath.Join(x.root, ".codex", "archived_sessions")
			os.MkdirAll(dir, 0o700)
			if err := os.Symlink(filepath.Join(x.root, "gone"), filepath.Join(dir, "rollout-test-sess-internal.jsonl")); err != nil {
				x.t.Fatal(err)
			}
		},
		// 失效链接排在冻结记录与候选记录之间：遍历在此中断时不能当作候选没有记录。
		"坏链接挡住候选记录": func(x *driftEnv) {
			sessionRecord(x.tenv, "sessions/2027/01/01", "sess-internal", ".jsonl")
			if err := os.Symlink(filepath.Join(x.root, "gone"), filepath.Join(day(x), "2026x")); err != nil {
				x.t.Fatal(err)
			}
		},
		"冻结记录缺失":     func(x *driftEnv) { os.RemoveAll(day(x)) },
		"冻结记录多份":     func(x *driftEnv) { sessionRecord(x.tenv, "sessions/2025/12/31", x.frozen, ".jsonl") },
		"terminal变化": func(x *driftEnv) { x.rowSet(x.name, x.pane, "term_other", "codex", "sess-internal") },
		"名称变化": func(x *driftEnv) {
			x.rowDel(x.name)
			x.rowSet(x.name+"_x", x.pane, x.term, "codex", "sess-internal")
		},
		"引擎是claude": func(x *driftEnv) {
			x.stateSet(func(m map[string]any) {
				r := dig(m, "roles", "O1").(map[string]any)
				r["engine"] = "cc"
				r["identity"].(map[string]any)["kind"] = "claude"
			})
			x.rowSet(x.name, x.pane, x.term, "claude", "sess-internal")
		},
	} {
		t.Run(name, func(t *testing.T) {
			x := newDriftEnv(t)
			x.report("sess-internal")
			t.Setenv("CODEX_THREAD_ID", x.frozen)
			breakIt(x)
			prompts := x.count("agent", "prompt")
			args := x.send()
			if name == "只有from" {
				args = x.send("--from", "O1")
			}
			out := x.mustFail(args...)
			hasNot(t, out, "疑为误报", "不放行")
			eq(t, x.count("agent", "prompt"), prompts, "不投递")
		})
	}
}

func TestDriftMessageManualResend(t *testing.T) {
	x := newDriftEnv(t)
	x.report("sess-internal")
	x.mustFail(x.send()...) // 没有 CODEX_THREAD_ID：按漂移登记
	const req = "op/O1-000"
	eq(t, readLedger(x.sub)[0].Note, "sender_identity_drift", "前提")
	x.report(x.frozen) // 会话号纠正

	status := x.mustRun("status", "--team", x.id)
	has(t, status, "仍为 NOT_SENT 时核对正文", "先确认原 send 已结束，再核对正文")
	has(t, status, "先确认原 send 已结束并重跑 status", "避免与在途补投双投")
	hasNot(t, status, "任何人都不能补投", "不再说谁都不能补投")

	n := len(readLedger(x.sub))
	refused := func(why string, args ...string) {
		t.Helper()
		has(t, x.mustFail(args...), "人工补投", why)
		eq(t, len(readLedger(x.sub)), n, why+"：不写台账")
	}
	refused("改投", x.resend(req, "--to", "W1")...)
	refused("自动补投", x.resend(req, "--wait-idle", "1s")...)
	t.Setenv("HERDR_PANE_ID", x.str("roles", "W1", "pane"))
	refused("转交", x.resend(req)...)
	t.Setenv("HERDR_PANE_ID", "")
	refused("只有 --from", x.resend(req, "--from", "O1")...)
	t.Setenv("HERDR_PANE_ID", x.pane)

	record := sessionRecord(x.tenv, recordDay, "sess-internal", ".jsonl")
	has(t, x.mustFail(x.resend(req)...), "rebind --team", "假会话有记录时须重绑")
	has(t, x.mustRun("status", "--team", x.id), "任何人都不能补投", "status 同步")
	eq(t, len(readLedger(x.sub)), n, "拒绝不写台账")
	os.Remove(record)

	// 收件人忙：不派生后台，明说稍后人工补投。
	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	var spawns [][]string
	ok, out := x.runWith(&spawns, x.resend(req)...)
	eq(t, ok, false, "忙时未送达")
	has(t, out, "只能人工补投", "告知稍后人工补投")
	hasNot(t, out, "--wait-idle", "不建议自动补投")
	eq(t, len(spawns), 0, "不派生后台")
	t.Setenv("FAKE_WORKING_SUFFIX", "")

	head := readLedger(x.sub)[0]
	out = x.mustRun(x.resend(req)...)
	has(t, out, "req="+req+" delivery=SENT", "原请求号补投成功")
	has(t, out, "请核对正文", "补投时提醒核对")
	eq(t, readLedger(x.sub)[0].Sender.Session, head.Sender.Session, "旧行不改")
}

// 人工补投与普通显式 --resend 一样不看末态。
func TestDriftMessageResendAfterUnknownAndSent(t *testing.T) {
	x := newDriftEnv(t)
	x.report("sess-internal")
	x.mustFail(x.send()...)
	const req = "op/O1-000"
	x.report(x.frozen)

	t.Setenv("FAKE_PROMPT_ERROR", "server_error")
	x.mustFail(x.resend(req)...)
	rows := readLedger(x.sub)
	eq(t, rows[len(rows)-1].Delivery, "UNKNOWN", "前提")
	status := x.mustRun("status", "--team", x.id)
	has(t, status, "herdr agent read", "先读屏核对")
	has(t, status, "确认未送达再在 O1 的 pane", "核对后由原作者补投")
	hasNot(t, status, "任何人都不能补投", "不提重绑")
	hasNot(t, status, "rebind --team", "不提重绑")

	n := len(rows)
	refused := func(why, want string, args ...string) {
		t.Helper()
		has(t, x.mustFail(args...), want, why)
		eq(t, len(readLedger(x.sub)), n, why+"：不写台账")
	}
	refused("改投", "人工补投", x.resend(req, "--to", "W1")...)
	refused("自动补投", "不自动补投", x.resend(req, "--wait-idle", "1s")...)
	t.Setenv("HERDR_PANE_ID", x.str("roles", "W1", "pane"))
	refused("转交", "人工补投", x.resend(req)...)
	t.Setenv("HERDR_PANE_ID", x.pane)

	t.Setenv("FAKE_PROMPT_ERROR", "")
	has(t, x.mustRun(x.resend(req)...), "delivery=SENT", "UNKNOWN 后再次补投")
	has(t, x.mustRun(x.resend(req)...), "delivery=SENT", "SENT 后按 RESULT_REPLAY 补报")
}

func TestSenderDriftNotifies(t *testing.T) {
	x := newDriftEnv(t)
	x.report("sess-internal")
	writeFile(t, x.body, []byte("机密正文\n"))
	ok, out, notes := x.noted(x.send()...)
	eq(t, ok, false, out)
	eq(t, len(notes), 1, "编组内通知一次")
	has(t, notes[0], "Nakama "+x.id+" | O1 · op/O1-000 · ", "编组、发件人、请求号")
	hasNot(t, notes[0], "机密正文", "不含正文")

	x.rawConfig(`{"default_profile":{"notify":false}}`)
	_, _, notes = x.noted(x.send()...)
	eq(t, len(notes), 0, "关闭通知时不发")

	e, a, b, body := crossSetup(t)
	r := mustLoad(t, a).role("O1")
	e.rowSet(r.Name, string(r.Pane), r.Identity.TerminalID, "codex", "sess-a")
	e.mustRun("init", "--team", a)
	e.rowSet(r.Name, string(r.Pane), r.Identity.TerminalID, "codex", "sess-internal")
	t.Setenv("HERDR_PANE_ID", string(r.Pane))
	y := &driftEnv{tenv: e}
	writeFile(t, body, []byte("机密正文\n"))
	_, out, notes = y.noted("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步", "--file", body)
	has(t, out, "消息已登记为 NOT_SENT", "跨编组登记")
	eq(t, len(notes), 1, "跨编组通知一次")
	if strings.Contains(notes[0], "机密正文") {
		t.Fatal("通知不含正文")
	}
}
