package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var reportBase = time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

type reportEnv struct {
	*tenv
	t         *testing.T
	id, sub   string
	rows      []string
	claudeDir string
	codexDir  string
}

func newReportEnv(t *testing.T) *reportEnv {
	t.Helper()
	e := newEnv(t)
	r := &reportEnv{tenv: e, t: t, claudeDir: filepath.Join(e.root, "claude"), codexDir: filepath.Join(e.root, "codex")}
	t.Setenv("CLAUDE_CONFIG_DIR", r.claudeDir)
	t.Setenv("CODEX_HOME", r.codexDir)
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc", "advisor": "none" }, "projects": {} }`)
	e.mustRun("up")
	r.id = e.teamID()
	e.mustRun("init", "--team", r.id)
	r.sub = filepath.Join(e.str("task_dir"), "op")
	os.MkdirAll(r.sub, 0o700)
	return r
}

// row 追加一行台账；req 形如 "O1-001"，fields 为 "k=v" 列表，值里的 ~ 代表本任务前缀。
func (r *reportEnv) row(sec int, req, to, delivery string, fields ...string) *message {
	from, _, _ := strings.Cut(req, "-")
	m := &message{At: reportBase.Add(time.Duration(sec) * time.Second).Format(time.RFC3339), Req: "op/" + req, From: from, To: to,
		Title: "标题 " + req, Fields: map[string]string{}, Delivery: delivery}
	if delivery == "UNKNOWN" {
		m.Note = "in-flight"
	}
	for _, f := range fields {
		k, v, _ := strings.Cut(f, "=")
		m.Fields[k] = strings.ReplaceAll(v, "~", "op/")
	}
	return m
}

func (r *reportEnv) add(ms ...*message) {
	for _, m := range ms {
		b, _ := json.Marshal(m)
		r.rows = append(r.rows, string(b))
	}
	os.WriteFile(filepath.Join(r.sub, ledgerName), []byte(strings.Join(r.rows, "\n")+"\n"), 0o600)
}

func (r *reportEnv) body(req, text string) {
	os.WriteFile(filepath.Join(r.sub, req+".md"), []byte(text), 0o600)
}

func (r *reportEnv) report() (taskSummary, string) {
	r.t.Helper()
	out := r.mustRun("report", "--team", r.id, "--task", "op", "--json")
	var v taskSummary
	if err := json.Unmarshal([]byte(out[strings.Index(out, "{"):]), &v); err != nil {
		r.t.Fatalf("%v\n%s", err, out)
	}
	return v, out
}

func (v taskSummary) member(t *testing.T, key string) reportMember {
	t.Helper()
	for _, m := range v.Members {
		if m.Key == key {
			return m
		}
	}
	t.Fatalf("没有成员 %s", key)
	return reportMember{}
}

func num(p *int64) string {
	if p == nil {
		return "null"
	}
	return fmt.Sprint(*p)
}

func TestReportLedgerArithmetic(t *testing.T) {
	r := newReportEnv(t)
	h := func(v string) []string { return []string{"reply=async", "handoff=" + v} }
	// 第一轮：送达等待 5s，BLOCKED 后恢复。
	r.add(r.row(0, "O1-001", "W1", "NOT_SENT", h("h1")...), r.row(5, "O1-001", "W1", "UNKNOWN", h("h1")...), r.row(6, "O1-001", "W1", "SENT", h("h1")...))
	blocked := []string{"responds_to=~O1-001", "status=BLOCKED", "handoff=h1"}
	r.add(r.row(100, "W1-001", "O1", "NOT_SENT", blocked...), r.row(160, "W1-001", "O1", "UNKNOWN", blocked...), r.row(161, "W1-001", "O1", "SENT", blocked...))
	resume := []string{"reply=async", "handoff=h1", "resumes=~W1-001", "execution_request=~O1-001"}
	r.add(r.row(200, "O1-002", "W1", "NOT_SENT", resume...), r.row(230, "O1-002", "W1", "UNKNOWN", resume...), r.row(231, "O1-002", "W1", "SENT", resume...))
	r.add(r.row(290, "W1-002", "O1", "SENT", "responds_to=~O1-001", "status=DONE", "handoff=h1", "resume_req=~O1-002", "resumes=~W1-001"))
	// 第二轮：CONTEXT_READY 后恢复。
	r.add(r.row(300, "O1-003", "W1", "SENT", h("h2")...))
	r.add(r.row(360, "W1-003", "O1", "SENT", "responds_to=~O1-003", "status=CONTEXT_READY", "handoff=h2"))
	r.add(r.row(420, "O1-004", "W1", "SENT", "reply=async", "handoff=h2", "resumes=~W1-003", "execution_request=~O1-003"))
	done := []string{"responds_to=~O1-003", "status=DONE", "handoff=h2", "resume_req=~O1-004", "resumes=~W1-003"}
	r.add(r.row(500, "W1-004", "O1", "SENT", done...))
	// 同步请求：SENT 行在答复之后才写。
	r.add(r.row(600, "O1-005", "A1", "NOT_SENT", "reply=sync"), r.row(602, "O1-005", "A1", "UNKNOWN", "reply=sync"))
	r.add(r.row(610, "A1-001", "O1", "SYNC", "responds_to=~O1-005", "status=DONE"), r.row(611, "O1-005", "A1", "SENT", "reply=sync"))
	// 改投：原收件人没送到，改给 A2。
	rev := []string{"reply=async", "reviews=~O1-001,~O1-003"}
	r.add(r.row(620, "O1-006", "A1", "NOT_SENT", rev...), r.row(700, "O1-006", "A2", "UNKNOWN", rev...), r.row(701, "O1-006", "A2", "SENT", rev...))
	r.add(r.row(760, "A2-001", "O1", "SENT", "responds_to=~O1-006", "status=DONE"))
	r.body("A2-001", "```nakama-evidence\n"+`{"id":"a","result":"pass","env":"review"}`+"\n"+`{"id":"b","result":"fail","env":"review"}`+"\n```\n")
	// 替代，再取消。
	r.add(r.row(770, "O1-007", "W1", "SENT", h("h3")...))
	r.add(r.row(780, "O1-008", "W1", "SENT", append(h("h4"), "replaces=~O1-007")...))
	r.add(r.row(790, "O1-009", "W1", "SENT", "reply=async", "cancels=~O1-008"))
	r.add(r.row(800, "W1-005", "O1", "SENT", "responds_to=~O1-009", "status=DONE"))
	r.add(r.row(810, "O1-010", "W1", "SENT", "reply=async"))
	r.add(r.row(820, "O1-011", "A1", "NOT_SENT", "reply=async"))
	// 回报重投：不移动任何时间。
	r.add(r.row(900, "W1-004", "O1", "SENT", done...))

	v, _ := r.report()
	eq(t, num(v.Period.Seconds), "900", "时段")
	eq(t, v.Period.Open, true, "有未结请求")
	eq(t, v.Handoffs.Rounds, 4, "轮次")
	var hs []string
	for _, x := range v.Handoffs.Items {
		hs = append(hs, x.Handoff+" "+x.State+" "+num(x.Active))
	}
	eq(t, strings.Join(hs, ";"), "h1 REPLIED 155;h2 REPLIED 140;h3 SUPERSEDED null;h4 CANCELLED null", "各轮")
	eq(t, v.Requests.Total, 8, "请求数")
	eq(t, fmt.Sprint(v.Requests.States), "map[BLOCKED:0 CANCELLED:1 PAUSED:0 REPLIED:5 SUPERSEDED:1 WAITING:1]", "终态")
	eq(t, v.Requests.BlockedStops, 1, "BLOCKED 次数")
	w := v.member(t, "W1")
	eq(t, fmt.Sprintln(w.Requests, num(w.Active), num(w.Paused), w.OpenSegments), "6 305 190 1\n", "W1")
	eq(t, w.Delivery, reportDelivery{Count: 8, Total: 35, Max: 30}, "W1 投递")
	a1, a2 := v.member(t, "A1"), v.member(t, "A2")
	eq(t, fmt.Sprintln(a1.Requests, num(a1.Active), num(a1.Paused)), "1 8 null\n", "A1")
	eq(t, a1.Delivery, reportDelivery{Count: 1, Total: 2, Max: 2, NeverDelivered: 1}, "A1 投递")
	eq(t, fmt.Sprintln(a2.Requests, num(a2.Active)), "1 60\n", "A2")
	eq(t, a2.Delivery, reportDelivery{Count: 1, Total: 80, Max: 80}, "改投等待从首次登记起")
	eq(t, v.member(t, "O1").Delivery, reportDelivery{Count: 6, Total: 60, Max: 60}, "O1 投递不含同步答复")
	eq(t, v.Reviews.Rounds, 1, "无 reviews 的请求不算审查")
	eq(t, v.Reviews.Fail, 1, "两条证据取最差")
	eq(t, len(v.Reviews.Items[0].Evidence), 2, "证据")

	text := r.mustRun("report", "--team", r.id, "--task", "op")
	has(t, text, "交接 4 轮", "文本")
	has(t, text, "执行 5m05s", "时长格式")
}

func TestReportReviewsAndBadLines(t *testing.T) {
	r := newReportEnv(t)
	for i, c := range []struct{ req, result string }{{"001", "pass"}, {"002", "fail"}, {"003", "blocked"}, {"004", "not_run"}, {"005", "missing"}} {
		r.add(r.row(i*10, "O1-"+c.req, "A1", "SENT", "reply=async", "reviews=~O1-000"))
		r.add(r.row(i*10+5, "A1-"+c.req, "O1", "SENT", "responds_to=~O1-"+c.req, "status=DONE"))
		if c.result != "missing" {
			r.body("A1-"+c.req, "```nakama-evidence\n"+`{"id":"x","result":"`+c.result+`","env":"review"}`+"\n```\n")
		}
	}
	r.rows = append(r.rows, "not json")
	b, _ := json.Marshal(message{Req: "other/O1-001", From: "O1", To: "W1"})
	r.rows = append(r.rows, string(b))
	r.add(r.row(60, "O1-006", "peer:O1", "SENT", "reply=async", "to_team=peer"))

	v, out := r.report()
	eq(t, fmt.Sprintln(v.Reviews.Rounds, v.Reviews.Pass, v.Reviews.Fail, v.Reviews.Blocked, v.Reviews.Unrecorded), "5 1 1 1 2\n", "审查结论")
	var bad []string
	codes := map[string]int{}
	for _, e := range v.Errors {
		codes[e.Code]++
		if e.Code == "bad_ledger_line" {
			bad = append(bad, strings.Fields(e.Detail)[0])
		}
	}
	eq(t, strings.Join(bad, ","), "ledger.jsonl:11,ledger.jsonl:12", "坏行与外任务行按行号列出，跨编组行不算")
	eq(t, codes["body_unreadable"], 1, "正文读不到")
	eq(t, v.Requests.CrossTeam.Count, 1, "跨编组请求计数")
	eq(t, v.Requests.Total, 6, "其余照常")
	hasNot(t, out, r.sub, "不输出任务目录路径")
}

func TestReportStrictMatchesAccept(t *testing.T) {
	r := newReportEnv(t)
	r.add(r.row(0, "O1-001", "W1", "SENT", "reply=async", "handoff=h1"))
	r.body("O1-001", "```nakama-acceptance\n"+`{"id":"g","required":true,"via":"local","scope":{"repo":"`+r.proj+`","base":"HEAD","paths":"*"},"ref":"x"}`+"\n```\n")
	_, out := r.run("accept", "--team", r.id, "--task", "op", "--strict")
	n := regexp.MustCompile(`严格检查：未满足（(\d+) 项）`).FindStringSubmatch(out)
	if n == nil {
		t.Fatalf("accept 应报缺口：\n%s", out)
	}
	v, _ := r.report()
	total := 0
	for _, c := range v.Strict.Codes {
		total += c
	}
	eq(t, fmt.Sprintln(v.Strict.Gaps, total, v.Strict.Satisfied), n[1]+" "+n[1]+" false\n", "与 accept --strict 一致")
}

// ---- token ----
const (
	sessA = "11111111-aaaa-bbbb-cccc-000000000001"
	sessB = "11111111-aaaa-bbbb-cccc-000000000002"
	sessX = "11111111-aaaa-bbbb-cccc-00000000000f"
)

func writeLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func stamp(sec int) string {
	return reportBase.Add(time.Duration(sec) * time.Second).Format("2006-01-02T15:04:05.000Z")
}

func claudeRow(sec int, id, model string, in, read, write, out int, pad string) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":"%s","pad":"%s","message":{"id":"%s","model":"%s","usage":{"input_tokens":%d,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d,"output_tokens":%d}}}`,
		stamp(sec), pad, id, model, in, read, write, out)
}

func codexRow(sec int, total, last [3]int) string {
	u := func(v [3]int) string {
		return fmt.Sprintf(`{"input_tokens":%d,"cached_input_tokens":%d,"cache_write_input_tokens":0,"output_tokens":%d}`, v[0], v[1], v[2])
	}
	return fmt.Sprintf(`{"type":"event_msg","timestamp":"%s","payload":{"type":"token_count","info":{"total_token_usage":%s,"last_token_usage":%s}}}`, stamp(sec), u(total), u(last))
}

func ident(kind, session string) *Ident {
	return &Ident{TerminalID: "term_secret", PaneID: "p", Kind: kind, Session: session}
}

// reqTo 发一个请求给 to，并带上收件人身份。
func (r *reportEnv) reqTo(sec int, req, to, kind, session string) {
	m := r.row(sec, req, to, "SENT", "reply=async")
	m.Target = ident(kind, session)
	r.add(m)
}

// settle 让请求在 sec 时刻结清：进行中的任务用量算到现在，只测时段过滤的用例要先结清。
func (r *reportEnv) settle(sec int, reqs ...string) {
	for _, req := range reqs {
		var to string
		for _, line := range r.rows {
			var m message
			if json.Unmarshal([]byte(line), &m) == nil && m.Req == "op/"+req {
				to = m.To
			}
		}
		from, n, _ := strings.Cut(req, "-")
		r.add(r.row(sec, to+"-9"+n, from, "SENT", "responds_to=~"+req, "status=DONE"))
	}
}

func usageOf(m reportMember) string {
	s := "null"
	if u := m.Tokens; u != nil {
		s = fmt.Sprintf("%d/%d/%d/%d", u.Input, u.CacheRead, u.CacheWrite, u.Output)
	}
	if m.TokensReason != nil {
		s += " " + *m.TokensReason
	}
	if m.LowerBound {
		s += " >="
	}
	return s
}

func (r *reportEnv) claude(session string, lines ...string) {
	writeLines(r.t, filepath.Join(r.claudeDir, "projects", "p", session+".jsonl"), lines...)
}

func (r *reportEnv) codex(session string, lines ...string) {
	writeLines(r.t, filepath.Join(r.codexDir, "sessions", "2026", "12", "25", "rollout-x-"+session+".jsonl"), lines...)
}

func TestReportClaudeTokens(t *testing.T) {
	r := newReportEnv(t)
	r.stateSet(func(m map[string]any) { rexRole(m, "W1")["identity"].(map[string]any)["session"] = "" })
	r.reqTo(0, "O1-001", "A1", "claude", sessA)
	r.reqTo(100, "O1-002", "A1", "claude", sessB)
	big := strings.Repeat("x", 3<<20)
	r.claude(sessA,
		claudeRow(-10, "before", "m", 1000, 1000, 1000, 1000, ""),
		claudeRow(1, "m1", "m", 1, 10, 100, 5, ""),
		claudeRow(1, "m1", "m", 1, 10, 100, 5, ""),
		claudeRow(2, "m2", "m", 2, 20, 200, 7, big),
		claudeRow(3, "s", "<synthetic>", 500, 500, 500, 500, ""),
		claudeRow(101, "after", "m", 1000, 1000, 1000, 1000, ""),
		`{"type":"assistant","message":{"usage":`)
	writeLines(t, filepath.Join(r.claudeDir, "projects", "p", sessA, "subagents", "wf", "agent.jsonl"),
		claudeRow(4, "m1", "m", 1, 10, 100, 5, ""), claudeRow(5, "sub", "m", 4, 40, 400, 9, ""))
	r.claude(sessB, claudeRow(100, "m2", "m", 2, 20, 200, 7, ""), claudeRow(100, "m3", "m", 8, 80, 800, 1, ""))
	r.settle(100, "O1-001", "O1-002")

	v, out := r.report()
	// m1+m2+sub+m3；时段末秒内的行计入。
	eq(t, usageOf(v.member(t, "A1")), "15/150/1500/22", "claude 去重、子代理、长行、时段")
	has(t, out, "transcript_bad_lines", "坏行计数")
	for _, secret := range []string{sessA, sessB, "term_secret", r.claudeDir, ".jsonl\""} {
		hasNot(t, out, secret, "不输出会话、终端与记录路径")
	}
	eq(t, usageOf(v.member(t, "W1")), "null no_session", "没有会话")
}

func TestReportCodexTokens(t *testing.T) {
	r := newReportEnv(t)
	r.reqTo(0, "O1-001", "A1", "codex", sessA) // 时段前已有累计值
	r.reqTo(0, "O1-002", "A2", "codex", sessB) // 分叉会话：首个事件自带继承的累计值
	r.reqTo(0, "O1-003", "A3", "codex", sessX) // 没有用量事件
	r.add(r.row(100, "O1-004", "W1", "SENT", "reply=async"))
	r.settle(100, "O1-001", "O1-002", "O1-003", "O1-004")
	r.codex(sessA,
		codexRow(-5, [3]int{100, 60, 10}, [3]int{100, 60, 10}),
		codexRow(1, [3]int{150, 90, 15}, [3]int{50, 30, 5}),
		codexRow(2, [3]int{150, 90, 15}, [3]int{50, 30, 5}), // 重复累计值
		codexRow(3, [3]int{40, 30, 4}, [3]int{40, 30, 4}),   // 计数重置
		codexRow(200, [3]int{900, 900, 900}, [3]int{900, 900, 900}))
	r.codex(sessB, codexRow(1, [3]int{5000, 4000, 500}, [3]int{20, 5, 3}), codexRow(2, [3]int{5030, 4005, 504}, [3]int{30, 5, 4}))
	r.codex(sessX, `{"type":"event_msg","payload":{"type":"other"}}`)

	v, _ := r.report()
	eq(t, usageOf(v.member(t, "A1")), "30/60/0/9", "基线、重复与回退")
	eq(t, usageOf(v.member(t, "A2")), "40/10/0/7", "分叉会话用 last")
	eq(t, usageOf(v.member(t, "A3")), "null no_token_events", "无用量事件")
}

func TestReportUsageGapsRetiredAndSessions(t *testing.T) {
	r := newReportEnv(t)
	r.stateSet(func(m map[string]any) {
		m["retired"] = []any{map[string]any{"role": "worker", "name": "x", "pane": "p9", "engine": "cc", "instance": 2.0}}
	})
	// 停用成员有两个会话，其中一个缺记录；发件人身份也算。
	r.reqTo(0, "O1-001", "W2", "claude", sessA)
	m := r.row(5, "W2-001", "O1", "SENT", "responds_to=~O1-001", "status=DONE")
	m.Sender = ident("claude", sessB)
	r.add(m)
	r.reqTo(6, "O1-002", "A1", "qoder", "s")
	r.reqTo(7, "O1-003", "A2", "claude", sessX)
	r.claude(sessA, claudeRow(1, "a", "m", 1, 2, 3, 4, ""))

	v, _ := r.report()
	w2 := v.member(t, "W2")
	eq(t, w2.Retired, true, "停用成员")
	eq(t, usageOf(w2), "1/2/3/4 transcript_missing >=", "部分缺失给下限")
	eq(t, usageOf(v.member(t, "A1")), "null unsupported_engine", "不支持的引擎")
	eq(t, usageOf(v.member(t, "A2")), "null transcript_missing", "记录缺失")

	r.claude(sessB, claudeRow(2, "b", "m", 10, 20, 30, 40, ""))
	v, _ = r.report()
	eq(t, usageOf(v.member(t, "W2")), "11/22/33/44", "两个会话合计")
}

func TestReportOrcaAndFailures(t *testing.T) {
	r := newReportEnv(t)
	r.reqTo(0, "O1-001", "W1", "claude", sessA)
	var m map[string]any
	b, _ := os.ReadFile(r.stateFile())
	json.Unmarshal(b, &m)
	m["runtime"], m["spec_version"], m["schema_version"] = "orca", "1", 7
	sub := filepath.Join(r.str("cwd"), ".nakama-orca", r.id, "op")
	m["task_dir"] = filepath.Dir(sub)
	os.MkdirAll(sub, 0o700)
	os.WriteFile(filepath.Join(sub, ledgerName), []byte(r.rows[0]+"\n"), 0o600)
	b, _ = json.Marshal(m)
	dir := filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "runtimes", "orca", "teams")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, r.id+".json"), b, 0o600)
	t.Setenv("NAKAMA_RUNTIME", "orca")
	v, _ := r.report()
	eq(t, usageOf(v.member(t, "W1")), "null orca_unsupported", "Orca")
	t.Setenv("NAKAMA_RUNTIME", "")

	for _, c := range []struct {
		args []string
		code string
	}{
		{[]string{"report", "--json"}, "bad_argument"},
		{[]string{"report", "--json", "--bogus"}, "bad_argument"},
		{[]string{"report", "--team", "nope", "--task", "op", "--json"}, "team_not_found"},
		{[]string{"report", "--team", r.id, "--task", "none", "--json"}, "task"},
	} {
		t.Setenv("NAKAMA_RUNTIME", "herdr")
		out := r.mustFail(c.args...)
		var got struct {
			Schema int
			Errors []reportError
		}
		line := out[strings.LastIndex(strings.TrimSpace(out), "\n")+1:]
		if err := json.Unmarshal([]byte(line), &got); err != nil || got.Schema != 1 || len(got.Errors) != 1 || got.Errors[0].Code != c.code || got.Errors[0].Message == "" || got.Errors[0].Detail != "" {
			t.Fatalf("%v: %v\n%s", c.args, err, out)
		}
	}
}

// 语言只影响文字：JSON 的键与枚举不变；两种语言下任务目录与状态目录都逐字节不变。
func TestReportReadOnlyAndLanguageStable(t *testing.T) {
	r := newReportEnv(t)
	r.reqTo(0, "O1-001", "W1", "claude", sessA)
	r.claude(sessA, claudeRow(0, "a", "m", 1, 2, 3, 4, ""))
	r.settle(10, "O1-001") // 进行中的任务总耗时和忙时算到现在
	snapshotDirs := func() string {
		var b strings.Builder
		for _, root := range []string{os.Getenv("HERDR_PLUGIN_STATE_DIR"), r.str("task_dir"), r.claudeDir} {
			filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					t.Fatal(err)
				}
				info, _ := d.Info()
				fmt.Fprint(&b, p, info.Mode(), info.ModTime().UnixNano())
				if !d.IsDir() {
					data, _ := os.ReadFile(p)
					b.Write(data)
				}
				return nil
			})
		}
		return b.String()
	}
	before := snapshotDirs()
	_, zh := r.report()
	r.mustRun("report", "--team", r.id, "--task", "op")
	t.Setenv("NAKAMA_LANG", "en")
	_, en := r.report()
	has(t, r.mustRun("report", "--team", r.id, "--task", "op"), "handoff rounds", "英文")
	// timing.as_of 是出报告的时刻，两次之间跨秒就不同；请求已结清，其余用时只由台账决定。
	asOf := regexp.MustCompile(`"as_of": *"[^"]*"`)
	eq(t, asOf.ReplaceAllString(en, ""), asOf.ReplaceAllString(zh, ""), "JSON 与语言无关")
	eq(t, snapshotDirs() == before, true, "只读")
}

// ---- 审查后的小修 ----

func TestReportReviewsWithoutResult(t *testing.T) {
	r := newReportEnv(t)
	ask := func(sec int, req string, extra ...string) {
		r.add(r.row(sec, req, "A1", "SENT", append([]string{"reply=async", "reviews=~O1-000"}, extra...)...))
	}
	ask(0, "O1-001") // 等待
	ask(10, "O1-002")
	r.add(r.row(15, "A1-002", "O1", "SENT", "responds_to=~O1-002", "status=BLOCKED"))
	ask(20, "O1-003")
	ask(30, "O1-004", "replaces=~O1-003") // 003 被替代，004 随后被取消
	r.add(r.row(40, "O1-005", "A1", "SENT", "reply=async", "cancels=~O1-004"))
	r.add(r.row(45, "A1-005", "O1", "SENT", "responds_to=~O1-005", "status=DONE"))
	ask(50, "O1-006")
	r.add(r.row(55, "A1-006", "O1", "SENT", "responds_to=~O1-006", "status=DONE"))
	r.body("A1-006", "没有证据块\n")

	v, _ := r.report()
	got := map[string]string{}
	for _, x := range v.Reviews.Items {
		got[x.Req] = x.Result
	}
	eq(t, fmt.Sprint(got), "map[op/O1-001:pending op/O1-002:pending op/O1-003:withdrawn op/O1-004:withdrawn op/O1-006:unrecorded]", "无结论的审查")
	eq(t, fmt.Sprintln(v.Reviews.Rounds, v.Reviews.Pending, v.Reviews.Withdrawn, v.Reviews.Unrecorded), "5 2 2 1\n", "计数")
	has(t, r.mustRun("report", "--team", r.id, "--task", "op"), "未出结论 2，已撤回 2", "文本")
}

func TestReportUnknownDelivery(t *testing.T) {
	r := newReportEnv(t)
	r.add(r.row(0, "O1-001", "W1", "UNKNOWN", "reply=async"))
	r.add(r.row(10, "O1-002", "W1", "NOT_SENT", "reply=async"))
	v, _ := r.report()
	eq(t, v.member(t, "W1").Delivery, reportDelivery{NeverDelivered: 1, Unknown: 1}, "结果不明单列")
	has(t, r.mustRun("report", "--team", r.id, "--task", "op"), "结果不明 1", "文本")
}

func TestReportCancelIsNotAHandoffRound(t *testing.T) {
	r := newReportEnv(t)
	r.add(r.row(0, "O1-001", "W1", "SENT", "reply=async", "handoff=h1"))
	r.add(r.row(10, "O1-002", "W1", "SENT", "reply=async", "handoff=h1", "cancels=~O1-001"))
	v, _ := r.report()
	eq(t, v.Handoffs.Rounds, 1, "取消请求不算一轮")
	eq(t, v.Requests.Total, 2, "仍是一个请求")
}

func TestReportClaudeSessionInTwoProjects(t *testing.T) {
	r := newReportEnv(t)
	r.reqTo(0, "O1-001", "A1", "claude", sessA)
	r.add(r.row(100, "O1-002", "W1", "SENT", "reply=async"))
	r.claude(sessA, claudeRow(1, "m1", "m", 1, 10, 100, 5, ""))
	writeLines(t, filepath.Join(r.claudeDir, "projects", "q", sessA+".jsonl"),
		claudeRow(1, "m1", "m", 1, 10, 100, 5, ""), claudeRow(2, "m2", "m", 2, 20, 200, 7, ""))
	v, _ := r.report()
	eq(t, usageOf(v.member(t, "A1")), "3/30/300/12", "全部读取并按消息去重")
}

// oldReportFields 是 report --json 去掉本次新增字段后的样子，编组 id 换成 TEAM。
func oldReportFields(t *testing.T) string {
	t.Helper()
	r := newReportEnv(t)
	r.stateSet(func(m map[string]any) {
		for _, k := range []string{"O1", "W1"} {
			if id, ok := rexRole(m, k)["identity"].(map[string]any); ok {
				id["session"] = ""
			}
		}
	})
	r.reqTo(0, "O1-001", "W1", "claude", sessA)
	r.reqTo(1, "O1-002", "A1", "codex", sessB)
	r.reqTo(2, "O1-003", "A2", "codex", sessX)
	r.add(r.row(9, "W1-001", "O1", "SENT", "responds_to=~O1-001", "status=DONE"))
	r.claude(sessA, claudeRow(1, "a", "claude-opus-5-6", 1, 2, 3, 4, ""))
	r.codex(sessB,
		`{"type":"token_usage_record","timestamp":"`+stamp(3)+`","payload":{"model":"gpt-6-sol","response_id":"r","turn_id":"t","usage":{"input_tokens":100,"cached_input_tokens":60,"cache_write_input_tokens":0,"output_tokens":9}}}`,
		codexRow(3, [3]int{100, 60, 9}, [3]int{100, 60, 9}))
	r.codex(sessX, codexRow(3, [3]int{50, 10, 7}, [3]int{50, 10, 7}))

	out := r.mustRun("report", "--team", r.id, "--task", "op", "--json")
	var v map[string]any
	if err := json.Unmarshal([]byte(out[strings.Index(out, "{"):]), &v); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, k := range []string{"cost_usd", "cost_lower_bound", "prices_as_of", "custom_prices"} {
		delete(v, k)
	}
	delete(v["strict"].(map[string]any), "snapshot_gaps_only")
	delete(v, "usage_until")
	delete(v, "timing")
	delete(v, "time_breakdown")
	delete(v["handoffs"].(map[string]any), "design")
	delete(v["handoffs"].(map[string]any), "unattributed")
	for _, m := range v["members"].([]any) {
		for _, k := range []string{"cost_usd", "cost_reasons", "cost_lower_bound", "models", "unpriced_models", "busy_seconds"} {
			delete(m.(map[string]any), k)
		}
	}
	b, _ := json.Marshal(v)
	return strings.ReplaceAll(string(b), r.id, "TEAM")
}

// 在基线 64abfd7 上跑 oldReportFields 得到。
const oldReportGolden = `{"errors":[],"handoffs":{"items":[],"rounds":0},"members":[{"active_seconds":null,"delivery":{"count":1,"max_seconds":0,"never_delivered":0,"total_seconds":0,"unknown":0},"engine":"cc","key":"O1","open_segments":0,"paused_seconds":null,"requests":0,"retired":false,"role":"owner","tokens":null,"tokens_lower_bound":false,"tokens_reason":"no_session"},{"active_seconds":9,"delivery":{"count":1,"max_seconds":0,"never_delivered":0,"total_seconds":0,"unknown":0},"engine":"cc","key":"W1","open_segments":0,"paused_seconds":null,"requests":1,"retired":false,"role":"worker","tokens":{"cache_read":2,"cache_write":3,"input":1,"output":4},"tokens_lower_bound":false,"tokens_reason":null},{"active_seconds":null,"delivery":{"count":1,"max_seconds":0,"never_delivered":0,"total_seconds":0,"unknown":0},"engine":null,"key":"A1","open_segments":1,"paused_seconds":null,"requests":1,"retired":false,"role":"advisor","tokens":{"cache_read":60,"cache_write":0,"input":40,"output":9},"tokens_lower_bound":false,"tokens_reason":null},{"active_seconds":null,"delivery":{"count":1,"max_seconds":0,"never_delivered":0,"total_seconds":0,"unknown":0},"engine":null,"key":"A2","open_segments":1,"paused_seconds":null,"requests":1,"retired":false,"role":"advisor","tokens":{"cache_read":10,"cache_write":0,"input":40,"output":7},"tokens_lower_bound":false,"tokens_reason":null}],"period":{"end":"2026-12-25T10:00:09Z","open":true,"seconds":9,"start":"2026-12-25T10:00:00Z"},"requests":{"blocked_stops":0,"cross_team":null,"states":{"BLOCKED":0,"CANCELLED":0,"PAUSED":0,"REPLIED":1,"SUPERSEDED":0,"WAITING":2},"total":3},"reviews":{"blocked":0,"fail":0,"items":[],"pass":0,"pending":0,"rounds":0,"unrecorded":0,"withdrawn":0},"schema":1,"strict":{"codes":{"record_errors":1},"gaps":1,"satisfied":false},"task":"op","team":"TEAM"}`

func TestReportOldFieldsUnchanged(t *testing.T) {
	eq(t, oldReportFields(t), oldReportGolden, "旧字段与基线逐个一致")
}

func TestReportSnapshotGapsOnly(t *testing.T) {
	r := newReportEnv(t)
	repo, base := snapRepo(t)
	r.add(r.row(0, "O1-001", "W1", "SENT", "reply=async", "handoff=h1"),
		r.row(1, "W1-001", "O1", "SENT", "responds_to=~O1-001", "status=DONE", "handoff=h1"))
	r.body("O1-001", "```nakama-acceptance\n"+indexLine("g", "local", repo, base)+"\n```\n")
	r.body("W1-001", "```nakama-evidence\n"+evLine(t, "g", "pass", "local", gateSnapJSON(t, repo, base, nil), nil)+"\n```\n")
	const line = "这不代表审查未通过"
	v, _ := r.report()
	if v.Strict.SnapshotGapsOnly == nil || *v.Strict.SnapshotGapsOnly {
		t.Fatalf("无缺口应为 false：%+v", v.Strict)
	}
	hasNot(t, r.mustRun("report", "--team", r.id, "--task", "op"), line, "无缺口不显示")
	writeRepoFile(t, repo, "later.txt", "x\n")
	v, _ = r.report()
	if v.Strict.SnapshotGapsOnly == nil || !*v.Strict.SnapshotGapsOnly {
		t.Fatalf("代码已变应为 true：%+v", v.Strict)
	}
	eq(t, v.Strict.Codes["no_valid_pass"], 1, "缺口代码不变")
	has(t, r.mustRun("report", "--team", r.id, "--task", "op"), line, "缺口行后说明")
}
