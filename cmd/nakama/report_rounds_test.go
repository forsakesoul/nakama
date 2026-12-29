package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func sec(n int) time.Time { return reportBase.Add(time.Duration(n) * time.Second) }

// ask 形如 "W1@10"；结果段用交接下标、"d"（设计）或 "u"（无法归属）。
func bucketsOf(p roundPlan, asks string) string {
	var out []string
	for _, a := range strings.Fields(asks) {
		key, at, _ := strings.Cut(a, "@")
		var n int
		fmt.Sscan(at, &n)
		switch b := p.bucket(key, sec(n)); b {
		case bucketDesign:
			out = append(out, "d")
		case bucketUnattributed:
			out = append(out, "u")
		default:
			out = append(out, fmt.Sprint(b))
		}
	}
	return strings.Join(out, " ")
}

func TestPlanRounds(t *testing.T) {
	const broken = -1
	for _, c := range []struct {
		name  string
		rows  []int // 各行的秒数，行号从 1 起
		marks []roundMark
		asks  string
		want  string
	}{
		{"只有一轮", []int{10}, []roundMark{{"W1", 1, 0}}, "O1@9 O1@10 W1@999", "d 0 0"},
		{"多次返工", []int{10, 20, 30, 40, 50}, []roundMark{{"W1", 1, 2}, {"W1", 3, 4}, {"W1", 5, 0}}, "O1@29 O1@30 A1@49 A1@50", "0 1 1 2"},
		{"同一 Worker 未结的返工不算重叠", []int{10, 20}, []roundMark{{"W1", 1, 0}, {"W1", 2, 0}}, "O1@25 W1@25", "1 1"},
		{"两个 Worker 重叠", []int{10, 20}, []roundMark{{"W1", 1, 0}, {"W2", 2, 0}}, "O1@15 W1@25 W2@25 O1@25 A1@25 W3@25", "0 0 1 u u u"},
		{"两个 Worker 先后", []int{10, 15, 20}, []roundMark{{"W1", 1, 2}, {"W2", 3, 0}}, "O1@25 W1@25", "1 1"},
		{"同一行替代掉旧交接", []int{10, 20}, []roundMark{{"W1", 1, 2}, {"W2", 2, 0}}, "O1@25 W1@25", "1 1"},
		{"取消在新轮之前确认", []int{10, 15, 20}, []roundMark{{"W1", 1, 2}, {"W2", 3, 0}}, "O1@25", "1"},
		{"取消在新轮之后确认", []int{10, 20, 30}, []roundMark{{"W1", 1, 3}, {"W2", 2, 0}}, "O1@35 W1@35", "u 0"},
		{"每个 Worker 只取最近一条", []int{10, 20, 30}, []roundMark{{"W1", 1, 0}, {"W1", 2, 0}, {"W2", 3, 0}}, "W1@35 W2@35", "1 2"},
		{"下一轮重新判断", []int{10, 20, 30, 35, 40}, []roundMark{{"W1", 1, 3}, {"W2", 2, 4}, {"W1", 5, 0}}, "O1@25 O1@45", "u 2"},
		{"同一秒两次送达取最后", []int{10, 10}, []roundMark{{"W1", 1, 2}, {"W1", 2, 0}}, "O1@9 O1@10", "d 1"},
		{"时间倒退不早于前一起点", []int{30, 20}, []roundMark{{"W1", 1, 2}, {"W1", 2, 0}}, "O1@25 O1@30", "d 1"},
		{"按送达顺序而非登记顺序", []int{10, 20}, []roundMark{{"W1", 2, 0}, {"W1", 1, 2}}, "O1@15 O1@25", "1 0"},
		{"中间一轮时间读不出", []int{10, broken, 30}, []roundMark{{"W1", 1, 2}, {"W1", 2, 3}, {"W1", 3, 0}}, "O1@5 O1@10 O1@29 O1@30", "d u u 2"},
		{"第一轮时间读不出", []int{broken, 30}, []roundMark{{"W1", 1, 2}, {"W1", 2, 0}}, "O1@5 O1@29 O1@30", "u u 1"},
		{"最后一轮时间读不出", []int{10, broken}, []roundMark{{"W1", 1, 2}, {"W1", 2, 0}}, "O1@5 O1@10 O1@999", "d u u"},
		{"重叠组里有读不出起点的交接", []int{broken, 20}, []roundMark{{"W1", 1, 0}, {"W2", 2, 0}}, "W1@25 W2@25", "u 1"},
		{"没有送达", nil, []roundMark{{"W1", 0, 0}}, "O1@5", "d"},
	} {
		at := []time.Time{{}}
		for _, n := range c.rows {
			if n == broken {
				at = append(at, time.Time{})
			} else {
				at = append(at, sec(n))
			}
		}
		p := planRounds(at, c.marks)
		eq(t, bucketsOf(p, c.asks), c.want, c.name)
		for i, m := range c.marks {
			eq(t, p.unknown[i], m.delivered == 0 || at[m.delivered].IsZero(), c.name+" 有无起点")
		}
	}
}

// part 构造一个成员：records 为 "秒:缓存读" 列表，单价按 model。
func part(key, model string, costTotal float64, records ...string) reportMember {
	m := reportMember{Key: key, Tokens: &tokenUsage{}, prices: map[string]modelPrice{}}
	if rate, ok := splitPrices[model]; ok {
		m.prices[model] = modelPrice{base: rate}
	}
	for _, s := range records {
		var at int
		var n int64
		fmt.Sscanf(s, "%d:%d", &at, &n)
		m.used = append(m.used, &usageRecord{model: model, at: sec(at), u: tokenUsage{CacheRead: n}})
		m.Tokens.CacheRead += n
		m.Models = []reportModel{{Model: model}}
	}
	if costTotal >= 0 {
		m.CostUSD = &costTotal
	}
	return m
}

func segment(u *reportUsage) string {
	if u == nil {
		return "null"
	}
	show := func(tokens *tokenUsage, cost *float64, lower bool) string {
		s := "-"
		if tokens != nil {
			s = fmt.Sprint(tokens.CacheRead)
		}
		c := "null"
		if cost != nil {
			c = fmt.Sprint(math.Round(*cost * 1e6))
		}
		if lower {
			c = ">=" + c
		}
		return s + "/" + c
	}
	out := []string{show(u.Tokens, u.CostUSD, u.CostLowerBound)}
	for _, p := range u.Members {
		s := p.Key + ":" + show(p.Tokens, p.CostUSD, p.CostLowerBound)
		if p.TokensReason != nil {
			s += ":" + *p.TokensReason
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

var splitPrices = map[string]tokenRate{"m": {CacheRead: 0.1}, "big": {CacheRead: 1}}

func TestSplitRoundsRounding(t *testing.T) {
	at := []time.Time{{}, sec(10), sec(20), sec(30), sec(40)}
	plan := planRounds(at, []roundMark{{"W1", 1, 2}, {"W1", 2, 3}, {"W1", 3, 4}, {"W1", 4, 0}})
	// 每段 2 个缓存读 token，单价合 0.2 微美元：逐段舍入会得到全 0，合计却是 1 微美元。
	m := part("O1", "m", 1e-6, "5:2", "15:2", "25:2", "35:2", "45:2")
	design, rounds, unattributed := splitRounds(plan, []reportMember{m}, nil)
	got := []string{segment(design)}
	sum := *design.CostUSD
	for _, u := range rounds {
		got = append(got, segment(u))
		sum += *u.CostUSD
	}
	eq(t, strings.Join(got, "|"), "2/0 O1:2/0|2/0 O1:2/0|2/1 O1:2/1|2/0 O1:2/0|2/0 O1:2/0", "累计舍入")
	eq(t, math.Round(sum*1e6), 1.0, "各段之和等于合计")
	eq(t, unattributed == nil, true, "没有无法归属")

	// 最后一个有价段对齐成员现有合计。
	_, rounds, _ = splitRounds(plan, []reportMember{part("O1", "big", 5e-6, "15:2", "45:2")}, nil)
	eq(t, segment(rounds[0])+"|"+segment(rounds[3]), "2/2 O1:2/2|2/3 O1:2/3", "尾差给最后有价段")
}

func TestSplitRoundsGaps(t *testing.T) {
	at := []time.Time{{}, sec(10), sec(20)}
	seq := planRounds(at, []roundMark{{"W1", 1, 2}, {"W1", 2, 0}})

	unpriced := part("W1", "none", -1, "15:7")
	idle := part("O1", "m", 0)
	design, rounds, _ := splitRounds(seq, []reportMember{idle, unpriced}, nil)
	eq(t, segment(rounds[0]), "7/>=null W1:7/>=null", "只有无单价用量时金额未知")
	eq(t, segment(design), "0/0", "读到了但为零")
	eq(t, segment(rounds[1]), "0/0", "无单价只影响有该用量的段")

	_, rounds, _ = splitRounds(seq, []reportMember{part("O1", "big", 3e-6, "15:3"), unpriced}, nil)
	eq(t, segment(rounds[0]), "10/>=3 O1:3/3 W1:7/>=null", "混合时报已知部分并标下限")

	reason := func(m reportMember, code string) reportMember {
		m.TokensReason = &code
		return m
	}
	gone := reason(reportMember{Key: "A1"}, "transcript_missing")
	stray := reason(reportMember{Key: "A2"}, "no_session")
	design, rounds, unattributed := splitRounds(seq, []reportMember{part("O1", "big", 3e-6, "15:3"), gone, stray}, map[string]bool{"A1": true})
	eq(t, segment(design), "0/>=0 A1:-/>=null:transcript_missing", "缺记录的成员每段列出；没参与的不列")
	eq(t, segment(rounds[0]), "3/>=3 O1:3/3 A1:-/>=null:transcript_missing", "缺记录使段金额为下限")
	has(t, usageLine(rounds[0]), "token ≥3，", "缺记录使段 token 为下限")
	has(t, usageLine(rounds[0]), "（O1 3 ", "读全的成员不带下限")
	eq(t, unattributed == nil, true, "没有分不清的时段就不列无法归属")

	bad := part("O1", "big", 3e-6, "15:3")
	bad.CostReasons = []string{"transcript_bad_lines"}
	design, rounds, _ = splitRounds(seq, []reportMember{bad}, map[string]bool{"O1": true})
	eq(t, segment(design), "0/>=0 O1:0/>=0", "坏行不知落在哪段")
	eq(t, segment(rounds[0]), "3/>=3 O1:3/>=3", "坏行使有用量的段为下限")
	has(t, usageLine(rounds[0]), "token ≥3，", "段的 token 合计带下限")
	has(t, usageLine(rounds[0]), "（O1 ≥3 ", "成员的 token 带下限")

	mixed := seq
	mixed.dirty = slices.Clone(seq.dirty)
	mixed.dirty[0] = true
	design, _, _ = splitRounds(mixed, []reportMember{part("O1", "big", 3e-6, "15:3")}, map[string]bool{"O1": true})
	has(t, usageLine(design), "token ≥", "分不清归属的段 token 为下限")

	none := reason(reportMember{Key: "O1"}, "no_session")
	design, rounds, _ = splitRounds(seq, []reportMember{none}, map[string]bool{"O1": true})
	eq(t, segment(design), "-/>=null O1:-/>=null:no_session", "没有数据不写成 0")
	design, rounds, _ = splitRounds(seq, []reportMember{stray}, nil)
	eq(t, segment(design)+segment(rounds[0]), "nullnull", "没有任何数据为 null")

	over := planRounds(at, []roundMark{{"W1", 1, 0}, {"W2", 2, 0}})
	_, _, unattributed = splitRounds(over, []reportMember{reason(reportMember{Key: "O1"}, "no_session"), part("W1", "big", 1e-6, "25:1")}, map[string]bool{"O1": true})
	eq(t, segment(unattributed), "0/>=0 O1:-/>=null:no_session", "重叠时段里缺数据的成员可能属于无法归属")
}

// 合计按记录顺序累加、分段按段累加，浮点结果可能跨过舍入边界：各段仍不得为负。
func TestSplitRoundsNeverNegative(t *testing.T) {
	custom := map[string]tokenRate{"m": {CacheRead: 0.1}}
	p := planRounds([]time.Time{{}, sec(10), sec(20)}, []roundMark{{"W1", 1, 2}, {"W1", 2, 0}})
	m := reportMember{Key: "O1"}
	var used usageSet
	for i, x := range []struct {
		at int
		u  tokenUsage
	}{{5, tokenUsage{CacheRead: 1}}, {15, tokenUsage{CacheRead: 3}}, {16, tokenUsage{CacheRead: 91}}, {25, tokenUsage{Input: 1}}} {
		used.add(usageRecord{id: fmt.Sprint(i), model: "m", at: sec(x.at), u: x.u})
	}
	m.used = used.records
	m.priceMember(used, priceBook{custom: custom})
	eq(t, math.Round(*m.CostUSD*1e6), 9.0, "按记录顺序的合计")

	design, rounds, _ := splitRounds(p, []reportMember{m}, nil)
	sum := 0.0
	for i, u := range []*reportUsage{design, rounds[0], rounds[1]} {
		for _, v := range []float64{*u.CostUSD, *u.Members[0].CostUSD} {
			if math.Signbit(v) {
				t.Fatalf("第 %d 段金额为负：%v", i, v)
			}
		}
		sum += *u.CostUSD
	}
	eq(t, *rounds[1].CostUSD, 0.0, "零价末轮")
	eq(t, math.Round(sum*1e6), 9.0, "各段之和等于合计")
}

func TestSplitRoundsUnreadableStart(t *testing.T) {
	m := part("O1", "big", 3e-6, "5:1", "25:2")
	// 第一轮起点读不出时设计段归无法归属；中间一轮读不出时它前面那轮归无法归属。
	p := planRounds([]time.Time{{}, {}, sec(20)}, []roundMark{{"W1", 1, 2}, {"W1", 2, 0}})
	design, rounds, unattributed := splitRounds(p, []reportMember{m}, nil)
	eq(t, segment(design)+"|"+segment(rounds[0])+"|"+segment(rounds[1])+"|"+segment(unattributed), "0/>=0|null|2/2 O1:2/2|1/1 O1:1/1", "设计段为下限")
	p = planRounds([]time.Time{{}, sec(10), {}}, []roundMark{{"W1", 1, 2}, {"W1", 2, 0}})
	design, rounds, _ = splitRounds(p, []reportMember{m}, nil)
	eq(t, segment(design)+"|"+segment(rounds[0]), "1/1 O1:1/1|0/>=0", "前一轮为下限")
}

// ---- 端到端 ----

const roundPricesConfig = `{ "default_profile": { "owner": "cc", "worker": "cc", "advisor": "none",
 "token_prices": { "m": { "input": 1, "cache_read": 0.1, "cache_write_5m": 1, "cache_write_1h": 1, "output": 2 } } }, "projects": {} }`

const sessO, sessW2, sessW1b = "22222222-aaaa-bbbb-cccc-000000000001", "22222222-aaaa-bbbb-cccc-000000000002", "22222222-aaaa-bbbb-cccc-000000000003"

func roundEnv(t *testing.T) *reportEnv {
	r := newReportEnv(t)
	r.rawConfig(roundPricesConfig)
	r.stateSet(func(m map[string]any) {
		for _, k := range []string{"O1", "W1"} {
			if id, ok := rexRole(m, k)["identity"].(map[string]any); ok {
				id["session"] = ""
			}
		}
	})
	return r
}

// send 发一条执行交接，带双方会话身份。
func (r *reportEnv) send(at int, req, to, session string, fields ...string) {
	m := r.row(at, req, to, "SENT", append([]string{"reply=async", "handoff=h-secret"}, fields...)...)
	m.Sender, m.Target = ident("claude", sessO), ident("claude", session)
	r.add(m)
}

// checkSums：各段相加等于成员合计与任务合计。
func checkSums(t *testing.T, v taskSummary) {
	t.Helper()
	segments := []*reportUsage{v.Handoffs.Design, v.Handoffs.Unattributed}
	for _, h := range v.Handoffs.Items {
		segments = append(segments, h.Usage)
	}
	tokens, cost, total := map[string]tokenUsage{}, map[string]float64{}, 0.0
	for _, u := range segments {
		if u == nil {
			continue
		}
		if u.CostUSD != nil {
			total += *u.CostUSD
		}
		for _, p := range u.Members {
			if p.Tokens != nil {
				x := tokens[p.Key]
				x.add(*p.Tokens)
				tokens[p.Key] = x
			}
			if p.CostUSD != nil {
				cost[p.Key] += *p.CostUSD
			}
		}
	}
	for _, m := range v.Members {
		if m.Tokens != nil {
			eq(t, tokens[m.Key], *m.Tokens, m.Key+" token 守恒")
		}
		if m.CostUSD != nil && math.Abs(cost[m.Key]-*m.CostUSD) > 1e-9 {
			t.Fatalf("%s 金额不守恒：%v != %v", m.Key, cost[m.Key], *m.CostUSD)
		}
	}
	if v.CostUSD != nil && math.Abs(total-*v.CostUSD) > 1e-9 {
		t.Fatalf("任务金额不守恒：%v != %v", total, *v.CostUSD)
	}
}

// inputs 是一段里各成员的输入 token。
func inputs(u *reportUsage) string {
	if u == nil {
		return "null"
	}
	var out []string
	for _, p := range u.Members {
		if p.Tokens != nil {
			out = append(out, fmt.Sprintf("%s:%d", p.Key, p.Tokens.Input))
		}
	}
	return strings.Join(out, " ")
}

func rowsByReq(v taskSummary) string {
	var out []string
	for _, h := range v.Handoffs.Items {
		out = append(out, strings.TrimPrefix(h.Req, "op/")+"["+inputs(h.Usage)+"]")
	}
	return strings.Join(out, " ")
}

func in(at int, id string, n int) string { return claudeRow(at, id, "m", n, 0, 0, 0, "") }

func TestReportRounds(t *testing.T) {
	r := roundEnv(t)
	// O1-001 重发后送达；BLOCKED 未恢复，之后发给 W2 的一轮重叠；O1-003 未确认送达；
	// O1-004 同一行替代掉 W2 的交接，但 W1 仍阻塞；取消并确认 W1 后，O1-006 不再重叠。
	r.add(r.row(5, "O1-001", "W1", "NOT_SENT", "reply=async", "handoff=h-secret"))
	r.send(10, "O1-001", "W1", sessA)
	r.add(r.row(20, "W1-001", "O1", "SENT", "responds_to=~O1-001", "status=BLOCKED", "handoff=h-secret"))
	r.send(30, "O1-002", "W2", sessW2)
	r.add(r.row(35, "O1-003", "W1", "UNKNOWN", "reply=async", "handoff=h-secret"))
	r.send(40, "O1-004", "W2", sessW2, "replaces=~O1-002")
	r.add(r.row(50, "O1-005", "W1", "SENT", "reply=async", "cancels=~O1-001"))
	r.add(r.row(55, "W1-002", "O1", "SENT", "responds_to=~O1-005", "status=DONE"))
	r.add(r.row(57, "W2-001", "O1", "SENT", "responds_to=~O1-004", "status=DONE", "handoff=h-secret"))
	r.send(60, "O1-006", "W1", sessW1b) // 换了会话
	r.add(r.row(70, "W1-003", "O1", "SENT", "responds_to=~O1-006", "status=DONE", "handoff=h-secret"))
	r.claude(sessO, in(6, "o0", 1), in(15, "o1", 2), in(32, "o2", 4), in(45, "o4", 8), in(65, "o6", 16),
		// 同一消息跨文件且跨边界：按最早时间归属，只算一次。
		in(61, "cross", 32))
	writeLines(t, r.claudeDir+"/projects/q/"+sessO+".jsonl", in(59, "cross", 32))
	r.claude(sessA, in(12, "a", 100), in(46, "a2", 200))
	r.claude(sessW2, in(31, "b", 1000), in(41, "b2", 2000))
	r.claude(sessW1b, in(62, "c", 10000))

	v, _ := r.report()
	eq(t, v.Handoffs.Rounds, 5, "现有条目与轮数不变")
	eq(t, inputs(v.Handoffs.Design), "O1:1", "设计")
	// 30 起与 W1 重叠：W1、W2 各归自己的交接，Owner 无法归属。
	eq(t, rowsByReq(v), "O1-001[O1:2 W1:300] O1-002[W2:1000] O1-003[null] O1-004[W2:2000] O1-006[O1:16 W1:10000]", "各轮")
	eq(t, inputs(v.Handoffs.Unattributed), "O1:44", "无法归属（含最早时间落在上一段的跨文件消息）")
	checkSums(t, v)

	text := r.mustRun("report", "--team", r.id, "--task", "op")
	for _, want := range []string{"  设计：token 1，", "本轮用量不可用", "  无法归属：token 44，", "分不清属于哪一轮", "W2 1K <$0.01"} {
		has(t, text, want, "文本")
	}
}

// W1 未结时改派给 W2，同一行替代旧交接：之后不是并行。
func TestReportRoundsReassigned(t *testing.T) {
	r := roundEnv(t)
	r.send(10, "O1-001", "W1", sessA)
	r.send(20, "O1-002", "W2", sessW2, "replaces=~O1-001")
	r.add(r.row(40, "W2-001", "O1", "SENT", "responds_to=~O1-002", "status=DONE", "handoff=h-secret"))
	r.claude(sessO, in(15, "o1", 1), in(30, "o2", 2))
	v, _ := r.report()
	eq(t, v.Handoffs.Items[0].State, "SUPERSEDED", "旧交接已被替代")
	eq(t, inputs(v.Handoffs.Items[1].Usage), "O1:2", "Owner 归改派后的这一轮")
	eq(t, v.Handoffs.Unattributed == nil, true, "无法归属")
	checkSums(t, v)
}

func TestReportRoundsNoHandoffAndCodex(t *testing.T) {
	r := roundEnv(t)
	r.reqTo(0, "O1-001", "A1", "claude", sessA)
	r.claude(sessA, in(0, "a", 5))
	v, _ := r.report()
	eq(t, inputs(v.Handoffs.Design), "A1:5", "没有执行交接时全在设计")
	eq(t, v.Handoffs.Unattributed == nil, true, "无法归属")
	checkSums(t, v)
	text := r.mustRun("report", "--team", r.id, "--task", "op")
	hasNot(t, text, "设计：", "0 轮不列设计行")

	// Codex 按累计事件推算：时间按事件归属，该成员在各段标下限。
	r = roundEnv(t)
	m := r.row(0, "O1-001", "W1", "SENT", "reply=async", "handoff=h1")
	m.Target = ident("codex", sessB)
	r.add(m)
	r.add(r.row(50, "O1-002", "W1", "SENT", "reply=async", "handoff=h2"))
	r.codex(sessB, codexRow(1, [3]int{10, 0, 1}, [3]int{10, 0, 1}), codexRow(50, [3]int{30, 0, 3}, [3]int{20, 0, 2}))
	v, _ = r.report()
	eq(t, rowsByReq(v), "O1-001[W1:10] O1-002[W1:20]", "推算记录带时间")
	eq(t, v.Handoffs.Items[0].Usage.CostLowerBound && v.Handoffs.Design.CostLowerBound, true, "推算使各段为下限")
	checkSums(t, v)
}

func TestReportRoundsCodexRequests(t *testing.T) {
	r := roundEnv(t)
	m := r.row(0, "O1-001", "W1", "SENT", "reply=async", "handoff=h1")
	m.Target = ident("codex", sessB)
	r.add(m)
	r.add(r.row(20, "O1-002", "W1", "SENT", "reply=async", "handoff=h2"))
	r.add(r.row(60, "W1-001", "O1", "SENT", "responds_to=~O1-002", "status=DONE", "handoff=h2"))
	request := func(at int, id string, n int) string {
		return fmt.Sprintf(`{"type":"token_usage_record","timestamp":"%s","payload":{"model":"m","response_id":"%s","turn_id":"t","usage":{"input_tokens":%d,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":0}}}`, stamp(at), id, n)
	}
	r.codex(sessB, request(1, "a", 3), request(30, "b", 4))
	v, _ := r.report()
	eq(t, rowsByReq(v), "O1-001[W1:3] O1-002[W1:4]", "逐请求记录带时间")
	eq(t, v.Handoffs.Unattributed == nil, true, "无法归属")
	checkSums(t, v)
}

func TestReportRoundsHistory(t *testing.T) {
	r := roundEnv(t)
	r.add(r.row(0, "O1-000", "A1", "SENT"))
	r.send(10, "O1-001", "W1", sessA)
	r.add(r.row(20, "W1-001", "O1", "SENT", "responds_to=~O1-001", "status=DONE", "handoff=h-secret"))
	r.claude(sessO, in(1, "o0", 1000000))
	r.claude(sessA, in(12, "a", 2000000))

	line, err := (&app{st: newStore(), root: r.repoRoot}).historyLine(mustLoad(t, r.id), r.sub, "op", nil, false, false, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"h-secret", "标题", sessO, sessA, r.sub, r.claudeDir, ".jsonl"} {
		hasNot(t, string(line), secret, "历史行不含标题、版本、路径与会话")
	}
	var e historyEntry
	if err := json.Unmarshal(line, &e); err != nil {
		t.Fatal(err)
	}
	h := e.HandoffUsage
	eq(t, fmt.Sprintf("%d %s %s %s %s", len(h.Rounds), h.Rounds[0].Req, h.Rounds[0].To, inputs(h.Rounds[0].Usage), inputs(h.Design)), "1 op/O1-001 W1 W1:2000000 O1:1000000", "历史每轮")

	if err := appendHistory(historyPath(), line); err != nil {
		t.Fatal(err)
	}
	text := r.mustRun("report", "--history")
	has(t, text, "    设计 ≥$1.00\n    op/O1-001 → W1 ≥$2.00\n", "历史逐轮")

	// 旧行没有该字段时输出不变。
	e.HandoffUsage = nil
	old, _ := json.Marshal(e)
	hasNot(t, string(old), "handoff_usage", "可省略")
	os.WriteFile(historyPath(), append(old, '\n'), 0o600)
	after := r.mustRun("report", "--history")
	rest := strings.Replace(text, "    设计 ≥$1.00\n    op/O1-001 → W1 ≥$2.00\n", "", 1)
	eq(t, after, rest, "旧行逐字不变")
}
