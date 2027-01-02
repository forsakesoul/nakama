package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
)

func findingSnap(patch, untracked string) string {
	u := "[]"
	if untracked != "" {
		u = `[{"path":"` + untracked + `","sha256":"x"}]`
	}
	return `{"repo":"/r","base":"b","head":"h","paths":"*","patch_sha256":"` + patch + `","untracked":` + u + `}`
}

func findingLine(id, result, snap string) string {
	return `{"id":"` + id + `","result":"` + result + `","check":"c-` + id + `","env":"local","snapshot":` + snap + `}`
}

func (r *reportEnv) reply(sec int, req, responds, status string, lines ...string) {
	r.add(r.row(sec, req, "O1", "SENT", "status="+status, "responds_to=~"+responds, "handoff=h"+responds))
	_, inst, _ := strings.Cut("op/"+req, "/")
	body := "正文\n"
	if len(lines) > 0 {
		body += "```nakama-evidence\n" + strings.Join(lines, "\n") + "\n```\n"
	}
	r.body(inst, body)
}

func (r *reportEnv) handoff(sec int, req, to, delivery string, fields ...string) {
	r.add(r.row(sec, req, to, delivery, append([]string{"handoff=h" + req, "reply=async"}, fields...)...))
}

func (r *reportEnv) findings() (taskFindings, string) {
	r.t.Helper()
	var f taskFindings
	decodeJSON(r.t, r.mustRun("report", "--team", r.id, "--task", "op", "--findings", "--json"), &f)
	return f, r.mustRun("report", "--team", r.id, "--task", "op", "--findings")
}

func TestReportFindings(t *testing.T) {
	r := newReportEnv(t)
	a, b := findingSnap("p1", ""), findingSnap("p1", "draft.md")

	r.handoff(0, "O1-001", "W1", "SENT")
	r.reply(1, "W1-001", "O1-001", "DONE", findingLine("live", "pass", a))
	r.add(r.row(2, "O1-002", "A1", "SENT", "reply=async", "reviews=~O1-001"))
	r.reply(3, "A1-001", "O1-002", "DONE")
	// Worker 报的 fail 也列；与通过时只差 untracked；同一请求第二次回报。
	r.reply(4, "W1-002", "O1-001", "DONE", findingLine("live", "fail", b))
	r.handoff(5, "O1-003", "W1", "SENT")
	// 只差 untracked 不算同一快照；同一快照上再通过才算。
	r.reply(6, "W1-003", "O1-003", "DONE", findingLine("live", "pass", a))
	r.reply(7, "W1-004", "O1-003", "DONE", findingLine("live", "pass", b))
	r.handoff(8, "O1-004", "W1", "SENT")
	r.reply(9, "W1-005", "O1-004", "BLOCKED")
	r.handoff(10, "O1-005", "W1", "SENT")
	// 之前没有信号：只计数。已取消与从未送达的不算。
	r.handoff(11, "O1-006", "W1", "SENT")
	r.handoff(12, "O1-007", "W1", "NOT_SENT")
	r.handoff(13, "O1-008", "W1", "SENT")
	r.add(r.row(14, "O1-009", "W1", "SENT", "reply=async", "cancels=~O1-008", "handoff=hO1-008"))
	r.add(r.row(14, "W1-006", "O1", "SENT", "status=DONE", "responds_to=~O1-009", "handoff=hO1-008"))
	r.body("W1-006", "已取消\n")
	// 另一个 Worker 的首个交接不算后续。
	r.handoff(15, "O1-010", "W2", "SENT")
	r.reply(16, "W2-001", "O1-010", "CONTEXT_READY")

	f, text := r.findings()
	var got []string
	for _, x := range f.Unpassed {
		prev := "-"
		if p := x.Previous; p != nil {
			prev = fmt.Sprint(p.Req, *p.SameSnapshot)
		}
		got = append(got, fmt.Sprintf("%s %s %s %s", x.Req, x.From, x.Result, prev))
	}
	eq(t, strings.Join(got, ";"), "op/W1-002 W1 fail op/W1-001false", "未通过与此前通过")
	eq(t, fmt.Sprint(f.Unrecorded), "[{op/O1-002 op/A1-001}]", "审查没附证据")
	got = nil
	for _, x := range f.Blocked {
		got = append(got, x.Req+" "+x.Status)
	}
	eq(t, strings.Join(got, ";"), "op/W1-005 BLOCKED;op/W2-001 CONTEXT_READY", "受阻")
	eq(t, fmt.Sprint(f.Followups), "[{op/O1-003 W1 op/W1-002} {op/O1-005 W1 op/W1-005}]", "有信号的后续交接")
	eq(t, f.Unsignaled, 2, "O1-004 与 O1-006 只计数")
	eq(t, fmt.Sprint(f.Repeated), "[{op/O1-001 [op/W1-001 op/W1-002]} {op/O1-003 [op/W1-003 op/W1-004]}]", "多次回报")
	eq(t, fmt.Sprint(f.Retries), "[{live op/W1-002 op/W1-004}]", "同快照 fail 后 pass")
	eq(t, f.Incomplete, true, "有未结请求")
	for _, want := range []string{"清单不完整", "op/W1-002 W1 live=fail  c-live（同项此前最近一次通过：op/W1-001，快照不同）", "之前最近一次：op/W1-005", "另有 2 个后续执行交接"} {
		has(t, text, want, "文本")
	}
	hasNot(t, text, "漏审", "不下结论")
	hasNot(t, text, "任务小结", "只输出清单")
}

func TestReportFindingsEmptyAndTruncated(t *testing.T) {
	r := newReportEnv(t)
	f, text := r.findings()
	eq(t, f.count(), 0, "空任务")
	has(t, text, "没有可汇总的问题", "空任务")
	hasNot(t, text, "清单不完整", "无请求")
	has(t, r.mustFail("report", "--history", "--findings"), "--findings", "参数冲突")

	r.handoff(0, "O1-001", "W1", "SENT")
	for i := 1; i <= 12; i++ {
		r.reply(i, fmt.Sprintf("W1-%03d", i), "O1-001", "BLOCKED")
	}
	// 不读会话记录：会话目录不可读时输出一致。
	_, before := r.findings()
	os.MkdirAll(r.claudeDir, 0o700)
	os.Chmod(r.claudeDir, 0)
	t.Cleanup(func() { os.Chmod(r.claudeDir, 0o700) })
	f, text = r.findings()
	eq(t, text, before, "不依赖会话记录")
	eq(t, len(f.Blocked), 12, "JSON 给全量")
	has(t, text, "另有 2 条，用 --json 查看", "文本截断")
	hasNot(t, text, "op/W1-011", "超出部分不列")
}

// 跨编组请求不计；审查补交的证据算数；路径只差顺序是同一快照。
func TestReportFindingsCrossReviewAndPaths(t *testing.T) {
	r := newReportEnv(t)
	r.add(r.row(0, "O1-001", "other:O1", "SENT", "reply=async", "to_team=other"))
	f, _ := r.findings()
	eq(t, fmt.Sprint(f.Incomplete, len(f.Errors)), "false 0", "跨编组行排除，且不是坏行")

	r.add(r.row(1, "O1-002", "A1", "SENT", "reply=async", "reviews=~O1-001"))
	r.reply(2, "A1-001", "O1-002", "DONE")
	r.reply(3, "A1-002", "O1-002", "DONE", findingLine("review", "pass", findingSnap("p", "")))
	paths := func(list string) string {
		return strings.Replace(findingSnap("p", ""), `"*"`, list, 1)
	}
	r.handoff(4, "O1-003", "W1", "SENT")
	r.reply(5, "W1-001", "O1-003", "DONE", findingLine("live", "fail", paths(`["a","b"]`)))
	r.reply(6, "W1-002", "O1-003", "DONE", findingLine("live", "pass", paths(`["b","a"]`)))
	f, _ = r.findings()
	eq(t, len(f.Unrecorded), 0, "后补了证据")
	eq(t, fmt.Sprint(f.Retries), "[{live op/W1-001 op/W1-002}]", "路径顺序")
	eq(t, f.Incomplete, false, "无未结请求")
}

// 其他 Worker 自己的回报不算本 Worker 后续交接之前的信号；Advisor 的算。
func TestReportFindingsOtherWorkerSignals(t *testing.T) {
	r := newReportEnv(t)
	r.handoff(0, "O1-001", "W1", "SENT")
	r.handoff(1, "O1-002", "W2", "SENT")
	r.reply(2, "W2-001", "O1-002", "BLOCKED")
	r.handoff(3, "O1-003", "W1", "SENT")
	r.add(r.row(4, "O1-004", "A1", "SENT", "reply=async", "reviews=~O1-003"))
	r.reply(5, "A1-001", "O1-004", "DONE", findingLine("review", "fail", findingSnap("p", "")))
	r.handoff(6, "O1-005", "W1", "SENT")
	f, _ := r.findings()
	eq(t, fmt.Sprint(f.Followups, f.Unsignaled), "[{op/O1-005 W1 op/A1-001}] 1", "只认本 Worker、Advisor、Owner")
}

// 读不到记录时不说“没有问题”；自由文字压成一行。
func TestReportFindingsUnreadableAndControlChars(t *testing.T) {
	r := newReportEnv(t)
	r.handoff(0, "O1-001", "W1", "SENT")
	m := r.row(1, "W1-001", "O1", "SENT", "status=DONE", "responds_to=~O1-001", "handoff=hO1-001")
	r.add(m)
	_, text := r.findings()
	has(t, text, "清单不完整", "正文缺失")
	hasNot(t, text, "没有可汇总的问题", "正文缺失")

	line := strings.Replace(findingLine("live", "fail", findingSnap("p", "")), "c-live", `一\n二\u001b[31m三`, 1)
	r.body("W1-001", "```nakama-evidence\n"+line+"\n```\n")
	b := r.row(2, "W1-002", "O1", "SENT", "status=BLOCKED", "responds_to=~O1-001", "handoff=hO1-001")
	b.Title = "甲\r\n乙"
	r.add(b)
	r.body("W1-002", "正文\n")
	f, text := r.findings()
	eq(t, f.Unpassed[0].Check, "一\n二\x1b[31m三", "JSON 不动")
	has(t, text, "live=fail  一 二 [31m三", "check 压成一行")
	has(t, text, "BLOCKED  甲  乙", "标题压成一行")
	hasNot(t, text, "\x1b", "控制符")

	// 拒绝记录读不到：清单注明，历史行写 null。
	os.Mkdir(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), rejectionsName), 0o700)
	got, err := (&app{st: newStore()}).findings(mustLoad(t, r.id), r.sub, "op")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(historyEntry{Rejections: got.rejected})
	has(t, string(raw), `"send_rejections":null`, "读不到写 null")
}

func TestSendRejectionsLogged(t *testing.T) {
	e, id, _ := sendSetup(t, false)
	body := filepath.Join(e.root, "secret-body.md")
	item := `{"id":"g","required":true,"via":"local","scope":{"repo":"` + e.proj + `","base":"b","paths":"*"}}`
	args := func(text string, extra ...string) []string {
		os.WriteFile(body, []byte(text), 0o644)
		return append([]string{"send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "机密标题", "--file", body,
			"--reply", "async", "--set", "handoff=op_h1"}, extra...)
	}
	log := filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), rejectionsName)
	e.mustRun(args("无块交接\n")...)
	if exists(log) {
		t.Fatal("成功路径不得写拒绝记录")
	}
	sub := filepath.Join(mustLoad(t, id).TaskDir, "op")
	state := func() string {
		ents, _ := os.ReadDir(sub)
		var names []string
		for _, x := range ents {
			names = append(names, x.Name())
		}
		sort.Strings(names)
		ledger, _ := os.ReadFile(filepath.Join(sub, ledgerName))
		return strings.Join(names, ",") + "\n" + string(ledger)
	}
	before := state()
	bad := "```nakama-evidence\nnot json\nnot json\n```\n"
	want := e.mustFail(args(bad)...)
	e.mustFail(args(bad)...)
	e.mustFail(args(blockOf())...)
	e.mustFail(args("```nakama-declaration\nnot json\n```\n")...)
	e.mustFail(args(blockOf(item), "--set", "backfills=op/O1-099")...)
	e.mustFail(args(blockOf(item) + declOf(`{"kind":"change","handoff":"op/O1-000","id":"g","reason":"r","auth":"user","target":"op/O1-099"}`))...)
	eq(t, state(), before, "目录与台账不变")

	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, strings.Count(string(raw), "\n"), 6, "一次拒绝一行")
	for _, secret := range []string{"机密标题", "secret-body", e.proj, "not json"} {
		hasNot(t, string(raw), secret, "不含标题、正文、路径")
	}
	if st, _ := os.Stat(log); st.Mode().Perm() != 0o600 {
		t.Fatalf("权限 %v", st.Mode())
	}
	var f taskFindings
	decodeJSON(t, e.mustRun("report", "--team", id, "--task", "op", "--findings", "--json"), &f)
	eq(t, fmt.Sprint(f.Rejections), "[{O1 evidence 2}]", "达到两次才列")
	found, err := (&app{st: newStore()}).findings(mustLoad(t, id), sub, "op")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, fmt.Sprint(found.rejected), "map[acceptance:1 backfills:1 declaration:1 evidence:2 self_ref:1]", "种类")

	// 记录写不进时 send 的输出与结果逐字不变。
	for name, block := range map[string]func() error{
		"目录": func() error { return os.Mkdir(log, 0o700) },
		"管道": func() error { return syscall.Mkfifo(log, 0o600) },
		"只读": func() error { return os.WriteFile(log, nil, 0o400) },
	} {
		os.Remove(log)
		if err := block(); err != nil {
			t.Fatal(err)
		}
		eq(t, e.mustFail(args(bad)...), want, name)
	}
}

// 仓库标识同一仓库的各 worktree 一致；不在 Git 仓库时为 null 且不报错。
func TestHistoryFollowupsAndRepo(t *testing.T) {
	e, id, dir := histEnv(t, "pass")
	repo, _ := snapRepo(t)
	wt := filepath.Join(t.TempDir(), "wt")
	if out, err := exec.Command("git", "-C", repo, "worktree", "add", "-q", "--detach", wt).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	key, _, err := gitProject(repo)
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	app := &app{st: newStore(), root: e.repoRoot}
	for cwd, want := range map[string]string{repo: projectID(key), wt: projectID(key), outside: "null"} {
		team := *mustLoad(t, id)
		team.CWD = cwd
		line, err := app.historyLine(&team, dir, "op", nil, false, false, false)
		if err != nil {
			t.Fatalf("%s：%v", cwd, err)
		}
		var h historyEntry
		decodeJSON(t, string(line), &h)
		got := "null"
		if h.Repo != nil {
			got = *h.Repo
		}
		eq(t, got, want, "仓库标识")
		eq(t, fmt.Sprint(h.Followups, h.AfterFailure, h.Repeated, h.Retries, len(h.Rejections), h.Rejections == nil), "0 0 0 0 0 false", "新字段")
		for _, secret := range []string{cwd, "交接", "完成"} {
			hasNot(t, string(line), secret, "不含标题、正文、路径")
		}
	}
}

func declLine(kind, handoff, id, result, snap string) string {
	return "```nakama-declaration\n" + `{"kind":"` + kind + `","handoff":"` + handoff + `","id":"` + id + `","result":"` + result + `","reason":"自审","snapshot":` + snap + "}\n```\n"
}

// Owner 自审的结果写在声明行里，同样计入未通过、此前通过与重跑。
func TestReportFindingsSelfReview(t *testing.T) {
	r := newReportEnv(t)
	snap := findingSnap(strings.Repeat("a", 64), "")
	r.handoff(0, "O1-001", "W1", "SENT")
	r.reply(1, "W1-001", "O1-001", "DONE", findingLine("g", "pass", snap))
	r.add(r.row(2, "O1-002", "W1", "SENT"))
	r.body("O1-002", declLine("self_review", "op/O1-001", "g", "fail", snap))
	r.add(r.row(3, "O1-003", "W1", "SENT"))
	r.body("O1-003", declLine("self_review", "op/O1-001", "g", "pass", snap))
	f, _ := r.findings()
	eq(t, len(f.Unpassed), 1, "自审失败")
	x := f.Unpassed[0]
	eq(t, fmt.Sprint(x.Req, x.From, x.ID, x.Result, x.Previous.Req), "op/O1-002O1gfailop/W1-001", "此前通过")
	eq(t, fmt.Sprint(f.Retries), "[{g op/O1-002 op/O1-003}]", "重跑")
}

// 裁决列有效和历史的声明，且不截断；没有裁决时不出这一类。
func TestReportFindingsRulings(t *testing.T) {
	r := newReportEnv(t)
	index := blockOf(`{"id":"g","required":true,"via":"local","scope":{"repo":"/r","base":"b","paths":"*"},"ref":"x"}`)
	declare := func(sec int, inst, handoff, reason string, fields ...string) {
		r.add(r.row(sec, inst, "W1", "SENT", fields...))
		acceptBody(t, r.sub, "op/"+inst, declOf(`{"kind":"ruling","handoff":"`+handoff+`","id":"g","reason":"`+reason+`"}`))
	}
	r.handoff(0, "O1-001", "W1", "SENT")
	acceptBody(t, r.sub, "op/O1-001", index)
	_, before := r.findings()
	hasNot(t, before, "裁决", "没有 ruling")
	has(t, r.mustRun("report", "--team", r.id, "--task", "op", "--findings", "--json"), `"rulings":[]`, "空值")

	for i := 2; i <= 13; i++ {
		declare(i, fmt.Sprintf("O1-%03d", i), "op/O1-001", fmt.Sprintf("理由%d", i))
	}
	r.add(r.row(14, "O1-014", "W1", "SENT", "cancels=op/O1-002"))
	r.add(r.row(15, "O1-015", "W1", "SENT", "replaces=op/O1-003"))
	declare(16, "O1-016", "op/O1-999", "指向不存在的交接")
	f, text := r.findings()
	eq(t, len(f.Rulings), 10, "取消、被替代、无效的不列")
	eq(t, fmt.Sprint(f.Rulings[0]), "{op/O1-004 g 理由4}", "请求号、验收项、理由")
	has(t, text, "op/O1-013 g  理由13", "文本")
	declare(17, "O1-017", "op/O1-001", "理由17")
	declare(18, "O1-018", "op/O1-001", "理由18")
	_, text = r.findings()
	has(t, text, "op/O1-018 g  理由18", "超过 10 条照列")
	hasNot(t, text, "另有", "不截断")
	declare(19, "O1-019", "op/O1-001", "理由18") // 同一声明重发
	r.handoff(20, "O1-020", "W1", "SENT")
	acceptBody(t, r.sub, "op/O1-020", index)
	f, _ = r.findings()
	eq(t, len(f.Rulings), 12, "换了新执行交接后旧 ruling 仍列出，重发的不重复")
	// 引用不同证据的两条裁决不合并。
	for i, from := range []string{"W1-001", "W1-002"} {
		r.reply(21+i, from, "O1-001", "DONE")
		inst := fmt.Sprintf("O1-%03d", 23+i)
		r.add(r.row(23+i, inst, "W1", "SENT"))
		acceptBody(t, r.sub, "op/"+inst, declOf(`{"kind":"ruling","handoff":"op/O1-001","id":"g","reason":"同一理由","evidence":"op/`+from+`"}`))
	}
	f, _ = r.findings()
	eq(t, len(f.Rulings), 14, "证据引用不同的都列")
}

func TestReportFindingsLedgerMissing(t *testing.T) {
	r := newReportEnv(t)
	r.handoff(0, "O1-001", "W1", "SENT")
	r.body("O1-001", "正文\n")
	os.Remove(filepath.Join(r.sub, ledgerName))
	f, text := r.findings()
	eq(t, len(f.Errors), 1, "台账丢失")
	eq(t, f.Errors[0].Code, "ledger_missing", "代码")
	has(t, text, "清单不完整", "文本")
	hasNot(t, text, "没有可汇总的问题", "文本")
}

// 不同组的同名项互不相干；Advisor 的结论按 reviews 归组。
func TestReportSameIDAcrossGroups(t *testing.T) {
	r := newReportEnv(t)
	snap := findingSnap(strings.Repeat("a", 64), "")
	block := "```nakama-acceptance\n" + `{"id":"gate","required":true}` + "\n```\n"
	r.handoff(0, "O1-001", "W1", "SENT")
	r.body("O1-001", block)
	r.handoff(1, "O1-002", "W2", "SENT")
	r.body("O1-002", block)
	r.reply(2, "W1-001", "O1-001", "DONE", findingLine("gate", "pass", snap))
	r.reply(3, "W2-001", "O1-002", "DONE", findingLine("gate", "fail", snap))
	r.add(r.row(4, "O1-003", "A1", "SENT", "reply=async", "reviews=~O1-001"))
	r.reply(5, "A1-001", "O1-003", "DONE", findingLine("gate", "pass", snap))
	r.add(r.row(6, "O1-004", "A1", "SENT", "reply=async", "reviews=~O1-002"))
	r.reply(7, "A1-002", "O1-004", "DONE", findingLine("gate", "fail", snap))
	f, _ := r.findings()
	eq(t, len(f.Unpassed), 2, "两条失败")
	for _, x := range f.Unpassed {
		if x.Previous != nil {
			t.Fatalf("别组的通过被算进来：%+v", x.Previous)
		}
	}
	eq(t, len(f.Retries), 0, "没有重跑")
	line, err := (&app{st: newStore(), root: r.repoRoot}).historyLine(mustLoad(t, r.id), r.sub, "op", nil, false, false, false)
	if err != nil {
		t.Fatal(err)
	}
	var h historyEntry
	decodeJSON(t, string(line), &h)
	eq(t, h.Reviews.Regressed, 0, "两个独立项不算退化")

	r.add(r.row(8, "O1-005", "A1", "SENT", "reply=async", "reviews=~O1-001"))
	r.reply(9, "A1-003", "O1-005", "DONE", findingLine("gate", "fail", snap))
	line, _ = (&app{st: newStore(), root: r.repoRoot}).historyLine(mustLoad(t, r.id), r.sub, "op", nil, false, false, false)
	decodeJSON(t, string(line), &h)
	eq(t, h.Reviews.Regressed, 1, "同组同项先过后败")
}

// 清理标记只在目录删除成功后写：删除失败时本任务的拒绝仍计入，同名新任务不继承旧拒绝。
func TestReportFindingsRejectionsAfterClean(t *testing.T) {
	e, id, dir := histEnv(t, "pass")
	p := filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), rejectionsName)
	row := `{"at":"2026-01-01T00:00:00Z","runtime":"herdr","team":"` + id + `","task":"op","from":"O1","to":"W1","kinds":["evidence"]}` + "\n"
	rejected := func() string {
		var f taskFindings
		decodeJSON(t, e.mustRun("report", "--team", id, "--task", "op", "--findings", "--json"), &f)
		return fmt.Sprint(f.Rejections)
	}
	locked := filepath.Join(dir, "locked")
	writeLines(t, filepath.Join(locked, "f"), "x")
	os.Chmod(locked, 0o500)
	t.Cleanup(func() { os.Chmod(locked, 0o700) })
	os.WriteFile(p, []byte(row+row), 0o600)
	ledger, err := os.ReadFile(filepath.Join(dir, ledgerName))
	if err != nil {
		t.Fatal(err)
	}
	has(t, e.mustFail("clean", "--team", id, "--task", "op", "--yes"), "删除失败", "第一次")
	os.Chmod(locked, 0o700)
	os.WriteFile(filepath.Join(dir, ledgerName), ledger, 0o600)
	eq(t, rejected(), "[{O1 evidence 2}]", "删除失败后仍计入")

	e.mustRun("clean", "--team", id, "--task", "op", "--yes", "--force")
	cleanExecTask(t, e, "op", "pass")
	eq(t, rejected(), "[]", "同名新任务不继承")

	// 标记之后的照常计入；空台账经 --force 清理同样留下分界。
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(row + row)
	f.Close()
	eq(t, rejected(), "[{O1 evidence 2}]", "按文件顺序")
	os.Truncate(filepath.Join(dir, ledgerName), 0)
	e.mustRun("clean", "--team", id, "--task", "op", "--yes", "--force")
	cleanExecTask(t, e, "op", "pass")
	eq(t, rejected(), "[]", "空台账清理后")

	// 没写完的半行不能吞掉清理标记。
	os.WriteFile(p, []byte(row+row+`{"at":"20`), 0o600)
	e.mustRun("clean", "--team", id, "--task", "op", "--yes")
	cleanExecTask(t, e, "op", "pass")
	eq(t, rejected(), "[]", "半行之后的标记")

	os.Remove(p)
	e.mustRun("clean", "--team", id, "--task", "op", "--yes")
	if exists(p) {
		t.Fatal("没记过拒绝时不建文件")
	}
}

// Advisor 请求的 reviews 短号按本任务解析；没写 reviews 又没附证据的答复只列出、不算问题。
func TestReportFindingsAdvisorAnswers(t *testing.T) {
	r := newReportEnv(t)
	snap := findingSnap("p", "")
	r.handoff(0, "O1-001", "W1", "SENT")
	r.reply(1, "W1-001", "O1-001", "DONE", findingLine("live", "pass", snap))
	r.add(r.row(2, "O1-002", "A1", "SENT", "reply=async", "reviews=O1-001"))
	r.reply(3, "A1-001", "O1-002", "DONE", findingLine("live", "fail", snap))
	r.add(r.row(4, "O1-003", "A1", "SENT", "reply=async"))
	r.reply(5, "A1-002", "O1-003", "DONE")
	r.add(r.row(6, "O1-004", "A1", "SENT", "reply=async"))
	r.reply(7, "A1-003", "O1-004", "DONE", findingLine("design", "pass", snap))

	f, text := r.findings()
	eq(t, len(f.Unpassed), 1, "未通过")
	if len(f.Unpassed) == 1 && f.Unpassed[0].Previous == nil {
		t.Fatalf("短号没归到同一组：%+v", f.Unpassed[0])
	}
	eq(t, fmt.Sprint(f.Unreviewed), "[{op/O1-003 op/A1-002}]", "没写 reviews")
	eq(t, f.count(), 1, "不算进问题数")
	has(t, text, "设计核对属正常", "说明")
	has(t, text, "op/O1-003 → op/A1-002", "请求与答复号")
}

// 台账读不到不是请求号写错。
func TestInlineReqCheckUnreadableLedger(t *testing.T) {
	check := inlineReqCheck("正文\n", "x.md", "O1", "W1", map[string]string{"handoff": "h", "reply": "async"},
		func() (map[string]message, error) { return nil, os.ErrPermission })
	why, mismatch := check("op/O1-001")
	if why == "" || mismatch {
		t.Fatalf("why=%q mismatch=%v", why, mismatch)
	}
}

func TestAppendHistoryStartsOnNewLine(t *testing.T) {
	p := filepath.Join(t.TempDir(), historyName)
	row := []byte(`{"schema":1,"team":"t","task":"a"}` + "\n")
	if err := appendHistory(p, row); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	eq(t, string(b), "\n"+string(row), "总以换行开头")
	_, bad, err := readHistory(p)
	eq(t, fmt.Sprint(bad, err), "0 <nil>", "空行不算坏行")
}
