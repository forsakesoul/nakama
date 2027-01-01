package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func usd(t *testing.T, got *float64, want float64, msg string) {
	t.Helper()
	if got == nil || math.Abs(*got-want) > 1e-6 {
		s := "null"
		if got != nil {
			s = fmt.Sprint(*got)
		}
		t.Fatalf("%s：got=%s want=%v", msg, s, want)
	}
}

// usageRow 带缓存写分项与费率字段；extra 为追加到 usage 里的 JSON 片段。
func usageRow(sec int, id, model string, in, read, w5, w1, out int, extra string) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":"%s","message":{"id":"%s","model":"%s","usage":{"input_tokens":%d,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d,"cache_creation":{"ephemeral_5m_input_tokens":%d,"ephemeral_1h_input_tokens":%d},"output_tokens":%d%s}}}`,
		stamp(sec), id, model, in, read, w5+w1, w5, w1, out, extra)
}

func (r *reportEnv) claudeMember(key, session string, lines ...string) {
	r.reqTo(0, "O1-"+fmt.Sprintf("%03d", len(r.rows)+1), key, "claude", session)
	r.claude(session, lines...)
}

func costSession(n int) string { return fmt.Sprintf("22222222-aaaa-bbbb-cccc-%012d", n) }

func TestReportClaudeCost(t *testing.T) {
	r := newReportEnv(t)
	// 五项分别计价；同一消息多行各项取最大；日期与 [1m] 后缀可匹配。
	r.claudeMember("A1", costSession(1),
		usageRow(0, "a", "claude-opus-5-6-20260101[1m]", 1000, 2000, 300, 400, 1, ""),
		usageRow(0, "a", "claude-opus-5-6-20260101[1m]", 1000, 2000, 300, 400, 500, ""))
	// 分界是“大于”；逐请求选档：两个 60000 各走低档。
	r.claudeMember("A2", costSession(2), usageRow(0, "b", "claude-haiku-5-5", 40000, 30000, 30000, 0, 1000, ""))
	r.claudeMember("A3", costSession(3), usageRow(0, "c", "claude-haiku-5-5", 40001, 30000, 30000, 0, 1000, ""))
	r.claudeMember("A4", costSession(4),
		usageRow(0, "d", "claude-haiku-5-5", 60000, 0, 0, 0, 0, ""), usageRow(0, "e", "claude-haiku-5-5", 60000, 0, 0, 0, 0, ""))
	// 没收录的型号不按前缀套价；分项和小于总数时差额按 5m。
	r.claudeMember("A5", costSession(5),
		usageRow(0, "f", "claude-opus-5-7", 10, 0, 0, 0, 10, ""),
		`{"type":"assistant","timestamp":"`+stamp(0)+`","message":{"id":"g","model":"claude-sonnet-5-6","usage":{"cache_creation_input_tokens":1000,"cache_creation":{"ephemeral_5m_input_tokens":100,"ephemeral_1h_input_tokens":200},"output_tokens":0,"speed":"fast"}}}`)
	r.claudeMember("W1", costSession(6), usageRow(0, "h", "gpt-6-luna-healthcare", 10, 0, 0, 0, 10, ""))

	v, _ := r.report()
	a1 := v.member(t, "A1")
	usd(t, a1.CostUSD, (1000*4+2000*0.2+300*5+400*8+500*20)/1e6, "五项分别计价")
	eq(t, fmt.Sprintln(a1.CostLowerBound, len(a1.CostReasons), len(a1.UnpricedModels), a1.Models[0].Requests, a1.Models[0].Write1h), "false 0 0 1 400\n", "A1")
	usd(t, v.member(t, "A2").CostUSD, (40000*0.1+30000*0.01+30000*0.125+1000*0.5)/1e6, "100000 走低档")
	usd(t, v.member(t, "A3").CostUSD, (40001*0.5+30000*0.05+30000*0.625+1000*2.5)/1e6, "100001 走高档")
	usd(t, v.member(t, "A4").CostUSD, 120000*0.1/1e6, "逐请求选档")
	a5 := v.member(t, "A5")
	usd(t, a5.CostUSD, (800*2.5+200*4)/1e6, "分项差额按 5m")
	eq(t, fmt.Sprintln(a5.CostLowerBound, a5.CostReasons, a5.UnpricedModels), "true [no_price nonstandard_rate] [claude-opus-5-7]\n", "无单价与非标准费率")
	w1 := v.member(t, "W1")
	eq(t, fmt.Sprintln(w1.CostUSD == nil, w1.CostReasons, w1.UnpricedModels), "true [no_price] [gpt-6-luna-healthcare]\n", "不猜单价")
	eq(t, fmt.Sprintln(v.CostLowerBound, v.PricesAsOf, v.CustomPrices), "true 2026-12-26 false\n", "任务")
	sum := 0.0
	for _, m := range v.Members {
		if m.CostUSD != nil {
			sum += *m.CostUSD
		}
	}
	usd(t, v.CostUSD, sum, "合计")
	text := r.mustRun("report", "--team", r.id, "--task", "op")
	for _, want := range []string{"无单价：claude-opus-5-7", "估算不准", "金额合计 ≥$", "不是账单"} {
		has(t, text, want, "文本")
	}
}

func TestReportCustomPrices(t *testing.T) {
	r := newReportEnv(t)
	r.claudeMember("A1", costSession(1), usageRow(0, "a", "claude-opus-5-7", 1000, 1000, 1000, 1000, 1000, ""))
	profile := func(prices string) {
		r.rawConfig(`{"default_profile":{"token_prices":` + prices + `}}`)
	}
	profile(`{"claude-":{"input":100,"cache_read":100,"cache_write_5m":100,"cache_write_1h":100,"output":100},
		"claude-opus":{"input":1,"cache_read":2,"cache_write_5m":3,"cache_write_1h":4,"output":5}}`)
	v, _ := r.report()
	usd(t, v.member(t, "A1").CostUSD, 15000/1e6, "最长前缀")
	eq(t, v.CustomPrices, true, "注明自定义单价")
	has(t, r.mustRun("report", "--team", r.id, "--task", "op"), "（自定义单价）", "文本")
	for _, bad := range []string{`[]`, `{"m":{"input":1,"cache_read":1,"cache_write_5m":1,"cache_write_1h":1}}`,
		`{"m":{"input":-1,"cache_read":1,"cache_write_5m":1,"cache_write_1h":1,"output":1}}`,
		`{"":{"input":1,"cache_read":1,"cache_write_5m":1,"cache_write_1h":1,"output":1}}`,
		`{"m":{"input":1,"cache_read":1,"cache_write_5m":1,"cache_write_1h":1,"output":1,"extra":1}}`} {
		profile(bad)
		has(t, r.mustFail("report", "--team", r.id, "--task", "op"), "token_prices", bad)
	}
}

func recordRow(sec int, id, turn, model string, in, cached, write, out int) string {
	m := ""
	if model != "" {
		m = `"model":"` + model + `",`
	}
	return fmt.Sprintf(`{"type":"token_usage_record","timestamp":"%s","payload":{%s"response_id":"%s","turn_id":"%s","usage":{"input_tokens":%d,"cached_input_tokens":%d,"cache_write_input_tokens":%d,"output_tokens":%d}}}`,
		stamp(sec), m, id, turn, in, cached, write, out)
}

func turnRow(turn, model string) string {
	return `{"type":"turn_context","payload":{"turn_id":"` + turn + `","model":"` + model + `"}}`
}

func TestReportCodexCost(t *testing.T) {
	r := newReportEnv(t)
	member := func(key string, n int, lines ...string) {
		r.reqTo(0, fmt.Sprintf("O1-%03d", n), key, "codex", costSession(n))
		r.codex(costSession(n), lines...)
	}
	member("A1", 1, recordRow(0, "r1", "t1", "gpt-6-sol", 272000, 0, 0, 1000))
	member("A2", 2, recordRow(0, "r1", "t1", "gpt-6-sol", 272001, 0, 0, 1000))
	// 缓存写不重复计；重复行按 response_id 去重；与记录一致的累计事件不重复计。
	member("A3", 3, turnRow("t1", "gpt-6-sol"),
		recordRow(0, "r1", "t1", "gpt-6-sol", 1000, 400, 100, 100), recordRow(0, "r1", "t1", "gpt-6-sol", 1000, 400, 100, 100),
		codexRow(0, [3]int{1000, 400, 100}, [3]int{1000, 400, 100}))
	// 切换模型后首个用量早于该轮的 turn_context。
	member("A4", 4, turnRow("t1", "gpt-6-sol"), recordRow(0, "r2", "t2", "", 1000, 0, 0, 0), turnRow("t2", "gpt-6.3-astra"))
	member("W1", 5,
		`{"type":"event_msg","payload":{"type":"thread_settings_applied","thread_settings":{"service_tier":"priority"}}}`,
		recordRow(0, "r1", "t1", "gpt-6-luna", 1000, 0, 0, 0))
	// 只有累计事件：只在金额一侧标下限。模型名找不到时单列。
	member("A5", 6, turnRow("t1", "gpt-6-sol"), codexRow(0, [3]int{1000, 0, 100}, [3]int{1000, 0, 100}))
	member("A6", 7, recordRow(0, "r1", "tx", "", 10, 0, 0, 0))

	v, _ := r.report()
	a5 := v.member(t, "A5")
	eq(t, fmt.Sprintln(usageOf(a5), a5.LowerBound, a5.CostReasons, a5.CostLowerBound), "1000/0/0/100 false [no_request_records] true\n", "推算只标金额")
	text := r.mustRun("report", "--team", r.id, "--task", "op")
	has(t, text, "无单价：未知型号", "未知型号")
	has(t, text, ">$0.00（下限：Codex 记录没有逐请求用量，按累计事件推算）", "金额行给出原因")
	usd(t, v.member(t, "A1").CostUSD, (272000*2+1000*10)/1e6, "272000 走低档")
	usd(t, v.member(t, "A2").CostUSD, (272001*4+1000*15)/1e6, "272001 走高档")
	a3 := v.member(t, "A3")
	eq(t, usageOf(a3), "500/400/100/100", "未缓存输入扣掉缓存写")
	usd(t, a3.CostUSD, (500*2+400*0.2+100*2.5+100*10)/1e6, "缓存写")
	a4 := v.member(t, "A4")
	eq(t, a4.Models[0].Model, "gpt-6.3-astra", "按 turn_id 归属")
	usd(t, a4.CostUSD, 1000*8/1e6, "归属单价")
	w1 := v.member(t, "W1")
	eq(t, fmt.Sprint(w1.CostReasons, w1.CostLowerBound), "[nonstandard_rate] false", "priority")
	usd(t, w1.CostUSD, 1000*0.1/1e6, "仍按标准价")
}

// ---- 历史小结 ----

// histEnv 建一个严格验收通过、W1 有一段 claude 用量的任务。
func histEnv(t *testing.T, result string) (*tenv, string, string) {
	t.Helper()
	claude := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	e, id := cleanEnv(t)
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	dir := cleanExecTask(t, e, "op", result)
	e.stateSet(func(m map[string]any) {
		ident := rexRole(m, "W1")["identity"].(map[string]any)
		ident["kind"], ident["session"] = "claude", sessA
	})
	writeLines(t, filepath.Join(claude, "projects", "p", sessA+".jsonl"),
		`{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","message":{"id":"m","model":"claude-opus-5-6","usage":{"input_tokens":1000,"output_tokens":100}}}`)
	return e, id, dir
}

func historyPath() string { return filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), historyName) }

func history(t *testing.T) ([]historyEntry, int) {
	t.Helper()
	entries, bad, err := readHistory(historyPath())
	if err != nil {
		t.Fatal(err)
	}
	return entries, bad
}

func TestCleanWritesHistory(t *testing.T) {
	e, id, dir := histEnv(t, "pass")
	has(t, e.mustRun("report", "--history"), "还没有历史小结", "尚无文件")
	has(t, e.mustFail("report", "--history", "--task", "op"), "不能与 --task", "参数冲突")
	var before taskSummary
	out := e.mustRun("report", "--team", id, "--task", "op", "--json")
	decodeJSON(t, out, &before)
	// 上次写到一半的末行不牵连新行。
	os.WriteFile(historyPath(), []byte(`{"schema":1,"tea`), 0o600)

	e.mustRun("clean", "--team", id, "--task", "op", "--yes")
	if exists(dir) {
		t.Fatal("应已删除")
	}
	entries, bad := history(t)
	eq(t, fmt.Sprint(len(entries), bad), "1 1", "一条小结、一个坏行")
	h := entries[0]
	usd(t, h.CostUSD, (1000*4+100*20)/1e6, "金额")
	usd(t, h.CostUSD, *before.CostUSD, "与清理前一致")
	for _, m := range h.Members {
		old := before.member(t, m.Key)
		if fmt.Sprint(m.Tokens) != fmt.Sprint(old.Tokens) || fmt.Sprint(m.CostReasons) != fmt.Sprint(old.CostReasons) {
			t.Fatalf("%s 与清理前不一致", m.Key)
		}
	}
	eq(t, fmt.Sprintln(h.Runtime, h.Task, h.Messages, h.Rounds, h.Followups, h.Strict.Satisfied, h.LegacyExempt, h.Forced, h.status()), "herdr op 2 1 0 true false false passed\n", "字段")
	eq(t, fmt.Sprint(h.Requests.Types, h.Evidence["pass"]), "map[execution:1 other:0 review:0] 1", "类型与证据")
	raw, _ := os.ReadFile(historyPath())
	hasNot(t, string(raw), "snapshot_gaps_only", "无缺口不记这一项")
	for _, secret := range []string{"交接", "完成", sessA, e.root, e.proj, "gate", "term_", ".jsonl", `"h1"`, "标题"} {
		hasNot(t, string(raw), secret, "只存数字与代码")
	}
	if st, _ := os.Stat(historyPath()); st.Mode().Perm() != 0o600 {
		t.Fatalf("权限 %v", st.Mode())
	}
	text := e.mustRun("report", "--history", "--team", id)
	has(t, text, "任务 1，通过 1，总金额 >$0.00，总金额 ÷ 通过数 >$0.00", "汇总")
	has(t, e.mustRun("report", "--history", "--team", "nope"), "还没有历史小结", "按编组过滤")
	has(t, e.mustRun("report", "--history", "--json"), `"cost_per_passed_usd":0.006`, "JSON")
}

func TestCleanKeepsTaskWhenHistoryFails(t *testing.T) {
	e, id, dir := histEnv(t, "pass")
	os.MkdirAll(historyPath(), 0o700) // 非普通文件
	has(t, e.mustFail("clean", "--team", id, "--task", "op", "--yes"), "历史小结写入失败", "追加失败")
	if !exists(dir) {
		t.Fatal("写入失败不得删除")
	}
	e.rawConfig(`{"default_profile":{"token_prices":1}}`)
	has(t, e.mustFail("clean", "--team", id, "--task", "op", "--yes"), "历史小结生成失败", "生成失败")
	if !exists(dir) {
		t.Fatal("生成失败不得删除")
	}
	has(t, e.mustRun("clean", "--team", id, "--task", "op", "--yes", "--force"), "按 --force 继续删除", "--force 告警后照删")
	if exists(dir) {
		t.Fatal("--force 应删除")
	}
}

func TestCleanForcedAndExemptHistory(t *testing.T) {
	e, id, _ := histEnv(t, "fail")
	e.mustRun("clean", "--team", id, "--task", "op", "--yes", "--force")
	// 旧编组无索引任务：判定被豁免，小结仍记真实结果。
	os.Remove(newStore().ruleFile(id))
	e.stateSet(func(m map[string]any) { delete(m, "rules_sha256") })
	old := filepath.Join(e.str("task_dir"), "old")
	os.MkdirAll(old, 0o700)
	acceptBody(t, old, "old/O1-001", "无索引\n")
	acceptRowsFile(t, old, handoffRow("old/O1-001", "W1", "h1"))
	e.mustRun("clean", "--team", id, "--task", "old", "--yes")
	// 台账为空或缺失：不写小结，照常删除。
	for _, task := range []string{"none", "empty"} {
		p := filepath.Join(e.str("task_dir"), task)
		os.MkdirAll(p, 0o700)
		if task == "empty" {
			os.WriteFile(filepath.Join(p, ledgerName), nil, 0o600)
		}
		e.mustRun("clean", "--team", id, "--task", task, "--yes", "--force")
		if exists(p) {
			t.Fatal("应删除 " + task)
		}
	}
	entries, _ := history(t)
	eq(t, len(entries), 2, "只有两条")
	eq(t, fmt.Sprintln(entries[0].Forced, entries[0].Strict.Satisfied, entries[0].status()), "true false forced\n", "强制")
	eq(t, fmt.Sprintln(entries[1].LegacyExempt, entries[1].Strict.Satisfied, entries[1].status()), "true false exempt\n", "豁免存真实判定")
	eq(t, entries[1].Strict.Codes["no_index"] > 0, true, "缺口代码")
	has(t, e.mustRun("report", "--history"), "任务 2，通过 0，总金额 >$0.00，总金额 ÷ 通过数 -", "通过数为 0")
}

func TestCleanNoHistoryWhenLedgerChanges(t *testing.T) {
	e, id, dir := histEnv(t, "pass")
	prev := cleanSnap
	t.Cleanup(func() { cleanSnap = prev })
	cleanSnap = func(repo, base string, paths []string) (snapshot, error) {
		if f, err := os.OpenFile(filepath.Join(dir, ledgerName), os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			f.WriteString("\n")
			f.Close()
		}
		return takeSnapshot(repo, base, paths)
	}
	has(t, e.mustFail("clean", "--team", id, "--task", "op", "--yes"), "检查期间台账变化", "末次比较")
	if exists(historyPath()) {
		t.Fatal("末次比较不过时不得留下历史行")
	}
}

func TestHistoryDedupeAndTotals(t *testing.T) {
	str := func(s string) *string { return &s }
	cost := func(v float64) *float64 { return &v }
	entry := func(task, from, to string, messages int, c *float64, f func(*historyEntry)) historyEntry {
		e := historyEntry{Schema: 1, Runtime: "herdr", Team: "t", Task: task, Messages: messages, Rounds: 1,
			Start: str("2026-12-25T" + from + "Z"), End: str("2026-12-25T" + to + "Z"), Strict: reportStrict{Satisfied: true}, CostUSD: c}
		if f != nil {
			f(&e)
		}
		return e
	}
	env := newEnv(t)
	path := historyPath()
	os.MkdirAll(filepath.Dir(path), 0o700)
	var b strings.Builder
	for _, e := range []historyEntry{
		entry("a", "10:00:00", "11:00:00", 4, cost(1), nil),
		entry("a", "10:00:00", "11:00:00", 4, cost(100), nil), // 重跑：消息数相同取首行
		entry("b", "11:00:00", "12:00:00", 2, cost(50), nil),
		entry("b", "11:00:00", "12:00:00", 6, cost(2), func(e *historyEntry) { e.Strict.Satisfied = false }),
		entry("c", "13:00:00", "14:00:00", 2, nil, func(e *historyEntry) { e.Rounds = 0 }),
		entry("d", "15:00:00", "16:00:00", 2, cost(3), func(e *historyEntry) { e.CostLowerBound = true }),
		entry("e", "15:00:00", "16:00:00", 2, cost(4), func(e *historyEntry) { e.Runtime, e.Forced, e.Strict.Satisfied = "rex", true, false }),
	} {
		line, _ := jsonLine(e)
		b.WriteString(line)
	}
	os.WriteFile(path, []byte(b.String()+"\nnot json\n"), 0o600)
	entries, bad, err := readHistory(path)
	if err != nil {
		t.Fatal(err)
	}
	tasks, s := summarizeHistory(entries)
	var got []string
	for _, x := range tasks {
		if x.Overlap {
			got = append(got, x.Task)
		}
	}
	slices.Sort(got)
	eq(t, strings.Join(got, ""), "ab", "只标同一运行时与编组内的重叠")
	eq(t, fmt.Sprintln(bad, s.Tasks, s.Passed, s.CostUSD, *s.CostPerPassed, s.Overlapping, s.CostMissing, s.CostLowerBound), "1 5 2 10 5 2 1 1\n", "汇总")
	eq(t, fmt.Sprint(s.ByStatus["failed"].Cost, s.ByStatus["forced"].Cost, s.ByStatus["no_handoff"].Tasks), "2 4 1", "单列")
	text := env.mustRun("report", "--history")
	for _, want := range []string{"总金额 ≥$10.00，总金额 ÷ 通过数 ≥$5.00", "其中未通过 1 个，金额 $2.00", "其中无执行交接 1 个，金额 ≥$0.00"} {
		has(t, text, want, "缺金额时标下限")
	}
}

func TestDownHintsUncleanedTasks(t *testing.T) {
	e, id := cleanEnv(t)
	cleanExecTask(t, e, "op", "pass")
	has(t, e.mustRun("down", "--team", id, "--yes"), "才会保留历史小结", "提示")
}

func decodeJSON(t *testing.T, out string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(out[strings.Index(out, "{"):]), v); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func jsonLine(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b) + "\n", err
}

// 只有本任务里出现过的成员决定任务金额是不是下限。
func TestReportLowerBoundIgnoresAbsentMembers(t *testing.T) {
	r := newReportEnv(t)
	r.stateSet(func(m map[string]any) {
		for _, k := range []string{"O1", "W1"} {
			if id, ok := rexRole(m, k)["identity"].(map[string]any); ok {
				id["session"] = ""
			}
		}
		m["retired"] = []any{map[string]any{"role": "worker", "name": "x", "pane": "p9", "engine": "cc", "instance": 2.0}}
	})
	m := r.row(0, "O1-001", "W1", "SENT", "reply=async")
	m.Sender, m.Target = ident("claude", costSession(1)), ident("claude", costSession(2))
	r.add(m)
	r.claude(costSession(1), usageRow(0, "a", "claude-opus-5-6", 10, 0, 0, 0, 10, ""))
	r.claude(costSession(2), usageRow(0, "b", "claude-opus-5-6", 10, 0, 0, 0, 10, ""))

	v, _ := r.report()
	eq(t, fmt.Sprintln(usageOf(v.member(t, "W2")), v.CostLowerBound), "null no_session false\n", "换人后的新任务不标下限")
	r.reqTo(1, "O1-002", "W2", "claude", "")
	v, _ = r.report()
	eq(t, v.CostLowerBound, true, "参加过本任务却读不到用量")
}

// 只有送达的回报计入证据计数。
func TestHistoryCountsDeliveredEvidence(t *testing.T) {
	e, id, dir := histEnv(t, "pass")
	body, err := os.ReadFile(filepath.Join(dir, "W1-000.md"))
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := os.OpenFile(filepath.Join(dir, ledgerName), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	for inst, delivery := range map[string]string{"W1-001": "NOT_SENT", "W1-002": "UNKNOWN"} {
		os.WriteFile(filepath.Join(dir, inst+".md"), body, 0o600)
		m := replyRow("op/"+inst, "W1", "op/O1-001", "h1")
		m.At, m.Delivery = "2026-01-01T00:00:00Z", delivery
		line, _ := jsonLine(m)
		ledger.WriteString(line)
	}
	ledger.Close()
	e.mustRun("clean", "--team", id, "--task", "op", "--yes", "--force")
	entries, _ := history(t)
	eq(t, entries[0].Evidence["pass"], 1, "未送达与结果不明不计")
}

func TestBrokenConfigKeepsTask(t *testing.T) {
	e, id, dir := histEnv(t, "pass")
	e.rawConfig(`{`)
	has(t, e.mustFail("report", "--team", id, "--task", "op"), "不是合法 JSON", "report 指出配置")
	has(t, e.mustFail("clean", "--team", id, "--task", "op", "--yes"), "不是合法 JSON", "clean 指出配置")
	if !exists(dir) {
		t.Fatal("应保留目录")
	}
}

// 删到一半失败后再清理一次：写了两行，汇总只算一次。
func TestCleanRerunAfterPartialDelete(t *testing.T) {
	e, id, dir := histEnv(t, "pass")
	locked := filepath.Join(dir, "locked")
	writeLines(t, filepath.Join(locked, "f"), "x")
	os.Chmod(locked, 0o500)
	t.Cleanup(func() { os.Chmod(locked, 0o700) })
	ledger, err := os.ReadFile(filepath.Join(dir, ledgerName))
	if err != nil {
		t.Fatal(err)
	}
	has(t, e.mustFail("clean", "--team", id, "--task", "op", "--yes"), "删除失败", "第一次")
	// 删除顺序不保证：按台账幸存、正文已删的情形重跑。
	os.Chmod(locked, 0o700)
	for _, name := range []string{"O1-001.md", "W1-000.md"} {
		os.Remove(filepath.Join(dir, name))
	}
	os.WriteFile(filepath.Join(dir, ledgerName), ledger, 0o600)
	e.mustRun("clean", "--team", id, "--task", "op", "--yes", "--force")
	raw, _ := os.ReadFile(historyPath())
	eq(t, len(strings.Fields(strings.ReplaceAll(string(raw), " ", "_"))), 2, "两次各一行")
	var got struct {
		Tasks  []historyTask `json:"tasks"`
		Totals historyTotals `json:"totals"`
	}
	decodeJSON(t, e.mustRun("report", "--history", "--json"), &got)
	eq(t, fmt.Sprint(got.Totals.Tasks, got.Totals.Passed, got.Tasks[0].Forced), "1 1 false", "只算首次")
	usd(t, &got.Totals.CostUSD, (1000*4+100*20)/1e6, "金额一次")
}

// 其他运行时与 Herdr 写同一个状态根下的 history.jsonl。
func TestHistorySharedAcrossRuntimes(t *testing.T) {
	e, id := rexUpInit(t)
	withTTY(t, false)
	execTaskAt(t, filepath.Join(asStr(e.rexTeamMap(t, id)["task_dir"]), "op"), "op", "pass")
	os.WriteFile(historyPath(), []byte(`{"schema":1,"runtime":"herdr","team":"t","task":"a"}`+"\n"), 0o600)
	e.mustRun("clean", "--team", id, "--task", "op", "--yes")
	entries, bad := history(t)
	eq(t, fmt.Sprint(len(entries), bad), "2 0", "同一文件")
	eq(t, entries[1].Runtime, "rex", "运行时")
	if exists(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "runtimes", "rex", historyName)) {
		t.Fatal("不应写在运行时子目录")
	}
}

// 逐请求记录在时段外或更晚时，只有累计事件的部分按推算计入，并标下限。
func TestReportCodexUncoveredEvents(t *testing.T) {
	r := newReportEnv(t)
	member := func(key string, n int, lines ...string) {
		r.reqTo(0, fmt.Sprintf("O1-%03d", n), key, "codex", costSession(n))
		r.codex(costSession(n), lines...)
	}
	later := recordRow(9000, "r9", "t1", "gpt-6-sol", 5000, 0, 0, 500)
	member("A1", 1, turnRow("t1", "gpt-6-sol"), codexRow(0, [3]int{1000, 0, 100}, [3]int{1000, 0, 100}), later,
		codexRow(9000, [3]int{6000, 0, 600}, [3]int{5000, 0, 500}))
	member("A2", 2, turnRow("t1", "gpt-6-sol"), codexRow(0, [3]int{1000, 0, 100}, [3]int{1000, 0, 100}),
		recordRow(0, "r2", "t1", "gpt-6-sol", 2000, 0, 0, 200), codexRow(0, [3]int{3000, 0, 300}, [3]int{2000, 0, 200}))
	r.settle(0, "O1-001", "O1-002")
	v, _ := r.report()
	a1 := v.member(t, "A1")
	eq(t, usageOf(a1), "1000/0/0/100", "时段外的记录不抹掉本时段用量")
	eq(t, fmt.Sprint(a1.CostReasons, a1.CostLowerBound), "[no_request_records] true", "下限")
	a2 := v.member(t, "A2")
	eq(t, usageOf(a2), "3000/0/0/300", "记录之前的部分补进来，之后的不重复")
	eq(t, fmt.Sprint(a2.CostReasons, a2.CostLowerBound), "[no_request_records] true", "下限")
}

func TestReportBadTranscriptLineIsLowerBound(t *testing.T) {
	r := newReportEnv(t)
	r.claudeMember("A1", costSession(1), usageRow(0, "a", "claude-opus-5-6", 10, 0, 0, 0, 10, ""), `{"type":"assistant","usage"`)
	// Owner 也参加了任务：它的用量读得全，任务合计才只受坏行影响。
	r.claudeMember("O1", costSession(2), usageRow(0, "b", "claude-opus-5-6", 0, 0, 0, 0, 0, ""))
	v, _ := r.report()
	a1 := v.member(t, "A1")
	eq(t, fmt.Sprint(a1.CostReasons, a1.CostLowerBound, v.CostLowerBound), "[transcript_bad_lines] true true", "下限")
	eq(t, a1.LowerBound, false, "tokens_lower_bound 含义不变")
	out := r.mustRun("report", "--team", r.id, "--task", "op")
	has(t, out, "输出 10（下限：会话记录有无法解析的行）", "成员 token")
	has(t, out, "token 合计 ≥20", "任务合计")
}

// 台账丢了而正文还在时，无法核对验收，没有 --force 不删。
func TestCleanKeepsTaskWithLostLedger(t *testing.T) {
	for name, lose := range map[string]func(string) error{
		"删掉":   os.Remove,
		"清空":   func(p string) error { return os.Truncate(p, 0) },
		"只剩空白": func(p string) error { return os.WriteFile(p, []byte(" \n\t\n"), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			e, id, dir := histEnv(t, "pass")
			if err := lose(filepath.Join(dir, ledgerName)); err != nil {
				t.Fatal(err)
			}
			out := e.mustFail("clean", "--team", id, "--task", "op", "--yes")
			has(t, out, "台账丢失", "原因")
			has(t, out, "--force", "出路")
			if !exists(dir) {
				t.Fatal("应保留")
			}
			has(t, e.mustRun("clean", "--team", id, "--task", "op", "--yes", "--force"), "台账丢失", "告警")
			if exists(dir) {
				t.Fatal("--force 应删除")
			}
		})
	}
	t.Run("空任务", func(t *testing.T) {
		e, id, dir := histEnv(t, "pass")
		os.RemoveAll(dir)
		os.MkdirAll(dir, 0o700)
		e.mustRun("clean", "--team", id, "--task", "op", "--yes")
		if exists(dir) {
			t.Fatal("没有正文的空任务照旧删除")
		}
	})
}

// 累计增量先抵扣逐请求记录，只补超出的部分。
func TestReportCodexPendingRecords(t *testing.T) {
	r := newReportEnv(t)
	member := func(key string, n int, lines ...string) {
		r.reqTo(0, fmt.Sprintf("O1-%03d", n), key, "codex", costSession(n))
		r.codex(costSession(n), lines...)
	}
	rec := func(sec int, id string, in int) string { return recordRow(sec, id, "t1", "gpt-6-sol", in, 0, 0, in/10) }
	ev := func(total, last int) string {
		return codexRow(0, [3]int{total, 0, total / 10}, [3]int{last, 0, last / 10})
	}
	turn := turnRow("t1", "gpt-6-sol")
	member("A1", 1, turn, ev(5000, 1000), rec(0, "a1", 2000), ev(7000, 2000))
	member("A2", 2, turn, rec(0, "b1", 1000), rec(0, "b2", 2000), ev(1000, 1000), ev(3000, 2000))
	member("A3", 3, turn, rec(0, "c1", 1000), ev(1000, 1000), rec(9000, "c2", 2000), ev(3000, 2000))

	r.settle(0, "O1-001", "O1-002", "O1-003")
	v, _ := r.report()
	for key, want := range map[string]string{"A1": "2000/0/0/200", "A2": "3000/0/0/300", "A3": "1000/0/0/100"} {
		m := v.member(t, key)
		eq(t, usageOf(m), want, key)
		eq(t, m.CostLowerBound, false, key+" 下限")
	}
}

// 同一 response_id 写两遍只抵扣一次，之后漏记的增量照常补上。
func TestReportCodexDuplicateRecord(t *testing.T) {
	r := newReportEnv(t)
	r.reqTo(0, "O1-001", "A1", "codex", costSession(1))
	rec := recordRow(0, "a", "t1", "gpt-6-sol", 1000, 0, 0, 100)
	r.codex(costSession(1), turnRow("t1", "gpt-6-sol"), rec, rec,
		codexRow(0, [3]int{1000, 0, 100}, [3]int{1000, 0, 100}),
		codexRow(0, [3]int{2000, 0, 200}, [3]int{1000, 0, 100}))
	v, _ := r.report()
	m := v.member(t, "A1")
	eq(t, usageOf(m), "2000/0/0/200", "漏记的补上")
	eq(t, m.CostLowerBound, true, "标推算")
}

// 同一 response_id 先小后大时，抵扣跟合并一样取逐项最大。
func TestReportCodexGrowingRecord(t *testing.T) {
	r := newReportEnv(t)
	r.reqTo(0, "O1-001", "A1", "codex", costSession(1))
	r.codex(costSession(1), turnRow("t1", "gpt-6-sol"),
		recordRow(0, "a", "t1", "gpt-6-sol", 500, 0, 0, 50), recordRow(0, "a", "t1", "gpt-6-sol", 1000, 0, 0, 100),
		codexRow(0, [3]int{1000, 0, 100}, [3]int{1000, 0, 100}))
	v, _ := r.report()
	m := v.member(t, "A1")
	eq(t, usageOf(m), "1000/0/0/100", "不重复计")
	eq(t, m.CostLowerBound, false, "不标推算")
}

// 合并、变基或删工作树后清理只能 --force：各必需项最近证据都通过的小结，要和真没通过的区分开。
func TestHistoryPassedThenChanged(t *testing.T) {
	claude := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	e, id := cleanEnv(t)
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	// 金额非零，除数错了就对不上。
	e.stateSet(func(m map[string]any) {
		ident := rexRole(m, "W1")["identity"].(map[string]any)
		ident["kind"], ident["session"] = "claude", sessA
	})
	var usage []string
	for day := 1; day <= 8; day++ {
		usage = append(usage, fmt.Sprintf(`{"type":"assistant","timestamp":"2026-01-%02dT00:00:00Z","message":{"id":"m%d","model":"claude-opus-5-6","usage":{"input_tokens":1000,"output_tokens":100}}}`, day, day))
	}
	writeLines(t, filepath.Join(claude, "projects", "p", sessA+".jsonl"), usage...)
	// 每个任务占单独一天，各摊到一段同样的用量。
	day := 0
	ownDay := func(dir string) {
		t.Helper()
		day++
		path := filepath.Join(dir, ledgerName)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(path, []byte(strings.ReplaceAll(string(raw), "2026-01-01T", fmt.Sprintf("2026-01-%02dT", day))), 0o600)
	}
	task := func(name string, evidence string, after func(repo string)) {
		t.Helper()
		dir := filepath.Join(e.str("task_dir"), name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		repo, base := snapRepo(t)
		indexBody(t, dir, name+"/O1-001", indexLine("gate", "local", repo, base))
		if evidence == "" {
			acceptBody(t, dir, name+"/W1-000", "做完了\n")
		} else {
			evBody(t, dir, name+"/W1-000", evLine(t, "gate", evidence, "local", gateSnapJSON(t, repo, base, nil), nil))
		}
		acceptRowsFile(t, dir, handoffRow(name+"/O1-001", "W1", "h1"), replyRow(name+"/W1-000", "W1", name+"/O1-001", "h1"))
		after(repo)
		ownDay(dir)
		e.mustRun("clean", "--team", id, "--task", name, "--yes", "--force")
	}
	commit := func(repo, file string) {
		t.Helper()
		writeRepoFile(t, repo, file, "x\n")
		snapGit(t, repo, "add", file)
		snapGit(t, repo, "commit", "-qm", file)
	}
	merged := func(repo string) {
		snapGit(t, repo, "checkout", "-qb", "other")
		commit(repo, "other.txt")
		snapGit(t, repo, "checkout", "-q", "-")
		commit(repo, "mine.txt")
		snapGit(t, repo, "merge", "-q", "--no-edit", "other")
	}
	task("merged", "pass", merged)
	task("rebased", "pass", func(repo string) {
		snapGit(t, repo, "checkout", "-qb", "upstream")
		commit(repo, "upstream.txt")
		snapGit(t, repo, "checkout", "-q", "-")
		commit(repo, "mine.txt")
		snapGit(t, repo, "rebase", "-q", "upstream")
	})
	task("removed", "pass", func(repo string) {
		if err := os.RemoveAll(repo); err != nil {
			t.Fatal(err)
		}
	})
	task("failed", "fail", merged)
	task("blocked", "blocked", merged)
	task("noevidence", "", merged)
	ownDay(cleanExecTask(t, e, "passed", "pass"))
	e.mustRun("clean", "--team", id, "--task", "passed", "--yes")
	// gate 在代码 A 上通过，审查在改过的代码 B 上通过：从未针对同一份代码满足过验收，只能说最近证据都通过。
	split := filepath.Join(e.str("task_dir"), "split")
	if err := os.MkdirAll(split, 0o700); err != nil {
		t.Fatal(err)
	}
	repo, base := snapRepo(t)
	indexBody(t, split, "split/O1-001", indexLine("gate", "local", repo, base), indexLine("cr", "review", repo, base))
	evBody(t, split, "split/W1-000", evLine(t, "gate", "pass", "local", gateSnapJSON(t, repo, base, nil), nil))
	commit(repo, "after.txt")
	evBody(t, split, "split/A1-000", evLine(t, "cr", "pass", "review", gateSnapJSON(t, repo, base, nil), nil))
	review := handoffRow("split/O1-002", "A1", "h2")
	review.Fields["reviews"] = "split/O1-001"
	acceptRowsFile(t, split, handoffRow("split/O1-001", "W1", "h1"), replyRow("split/W1-000", "W1", "split/O1-001", "h1"),
		review, replyRow("split/A1-000", "A1", "split/O1-002", "h2"))
	ownDay(split)
	out := e.mustRun("clean", "--team", id, "--task", "split", "--yes", "--force")
	has(t, out, "验收缺口 1 项", "只有 gate 对不上")

	got := map[string]string{}
	entries, _ := history(t)
	for _, h := range entries {
		usd(t, h.CostUSD, (1000*4+100*20)/1e6, h.Task+" 金额")
		if h.Task == "passed" {
			eq(t, h.status(), "passed", "无缺口仍是通过")
			continue
		}
		if h.Strict.SnapshotGapsOnly == nil {
			t.Fatalf("%s 有缺口却没记：%+v", h.Task, h.Strict)
		}
		got[h.Task] = fmt.Sprint(*h.Strict.SnapshotGapsOnly, " ", h.status())
	}
	eq(t, fmt.Sprint(got), "map[blocked:false forced failed:false forced merged:true passed_then_changed noevidence:false forced rebased:true passed_then_changed removed:true passed_then_changed split:true passed_then_changed]", "分类")
	out = e.mustRun("report", "--history", "--json")
	has(t, out, `"passed":1,"passed_then_changed":4,`, "JSON 计数")
	var v struct{ Totals historyTotals }
	decodeJSON(t, out, &v)
	// 8 个任务各 0.006：除数是 1 个通过加 4 个另一类，不含强制清理的 3 个。
	usd(t, &v.Totals.CostUSD, 0.048, "总金额")
	usd(t, v.Totals.CostPerPassed, 0.0096, "除数")
	text := e.mustRun("report", "--history")
	has(t, text, "任务 8，通过 5（其中 4 个最近证据都通过，但与清理时的代码对不上或目录已不在）", "文字汇总")
	has(t, text, "  最近证据都通过，但与清理时的代码对不上或目录已不在  交接 ", "任务行")
	has(t, text, "其中强制清理 3 个", "其余仍单列")
}

func TestHistoryStatusNeedsRecordedReason(t *testing.T) {
	yes, no := true, false
	base := historyEntry{Forced: true, Rounds: 1, Strict: reportStrict{Gaps: 1, SnapshotGapsOnly: &yes}}
	for name, tc := range map[string]struct {
		change func(*historyEntry)
		want   string
	}{
		"记为只因代码变化": {func(*historyEntry) {}, "passed_then_changed"},
		"旧行没有这一项":  {func(e *historyEntry) { e.Strict.SnapshotGapsOnly = nil }, "forced"},
		"记为不是":     {func(e *historyEntry) { e.Strict.SnapshotGapsOnly = &no }, "forced"},
		"没有执行交接":   {func(e *historyEntry) { e.Rounds = 0 }, "forced"},
		"豁免":       {func(e *historyEntry) { e.LegacyExempt = true }, "forced"},
		"未强制":      {func(e *historyEntry) { e.Forced = false }, "failed"},
		"验收满足":     {func(e *historyEntry) { e.Strict.Satisfied = true }, "passed"},
		"满足但没送达过":  {func(e *historyEntry) { e.Strict.Satisfied, e.NoDelivery = true, true }, "no_handoff"},
		"满足但没有交接":  {func(e *historyEntry) { e.Strict.Satisfied, e.Rounds = true, 0 }, "no_handoff"},
		"满足但豁免":    {func(e *historyEntry) { e.Strict.Satisfied, e.LegacyExempt = true, true }, "forced"},
	} {
		e := base
		tc.change(&e)
		eq(t, e.status(), tc.want, name)
	}
}
