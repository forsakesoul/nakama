package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	attO  = "33333333-aaaa-bbbb-cccc-000000000001"
	att1  = "33333333-aaaa-bbbb-cccc-000000000002"
	att1b = "33333333-aaaa-bbbb-cccc-000000000003"
	att2  = "33333333-aaaa-bbbb-cccc-000000000004"
)

type attEnv struct {
	*reportEnv
	rows map[string][]string
}

func newAttEnv(t *testing.T) *attEnv {
	t.Helper()
	r := newReportEnv(t)
	withTTY(t, false)
	os.Remove(r.sub)
	r.stateSet(func(m map[string]any) {
		for _, k := range []string{"O1", "W1"} {
			rexRole(m, k)["identity"].(map[string]any)["session"] = ""
		}
	})
	return &attEnv{r, map[string][]string{}}
}

func (e *attEnv) dir(task string) string { return filepath.Join(e.str("task_dir"), task) }

func (e *attEnv) put(task string, m message) {
	e.t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		e.t.Fatal(err)
	}
	e.rows[task] = append(e.rows[task], string(b))
	e.write(task)
}

func (e *attEnv) write(task string, extra ...string) {
	e.t.Helper()
	writeLines(e.t, filepath.Join(e.dir(task), ledgerName), append(append([]string{}, e.rows[task]...), extra...)...)
}

func attTime(sec int) string {
	return reportBase.Add(time.Duration(sec) * time.Second).Format(time.RFC3339)
}

// send 是 O1 发给 worker 的执行交接，session 为该 worker 当时的会话。
func (e *attEnv) send(task string, sec, n int, to, session string) {
	e.put(task, message{At: attTime(sec), Req: fmt.Sprintf("%s/O1-%03d", task, n), From: "O1", To: to, Title: "交接", Delivery: "SENT",
		Fields: map[string]string{"reply": "async", "handoff": fmt.Sprintf("h%d", n)}, Sender: ident("claude", attO), Target: ident("claude", session)})
}

func (e *attEnv) done(task string, sec, n int, from, session string) {
	e.put(task, message{At: attTime(sec), Req: fmt.Sprintf("%s/%s-%03d", task, from, n), From: from, To: "O1", Title: "完成", Delivery: "SENT",
		Fields: map[string]string{"status": "DONE", "responds_to": fmt.Sprintf("%s/O1-%03d", task, n), "handoff": fmt.Sprintf("h%d", n)},
		Sender: ident("claude", session), Target: ident("claude", attO)})
}

// used 给会话写用量：每条的输入 token 各不相同，合计能看出算了哪几条。
func (e *attEnv) used(session string, secIn ...int) {
	var lines []string
	for i := 0; i < len(secIn); i += 2 {
		lines = append(lines, claudeRow(secIn[i], fmt.Sprintf("%s-%d", session[len(session)-1:], i), "claude-opus-5-6", secIn[i+1], 0, 0, 0, ""))
	}
	e.claude(session, lines...)
}

func (e *attEnv) summary(task string) taskSummary {
	e.t.Helper()
	var v taskSummary
	decodeJSON(e.t, e.mustRun("report", "--team", e.id, "--task", task, "--json"), &v)
	return v
}

// tokens 是各任务里成员的输入 token。
func (e *attEnv) tokens(key string, tasks ...string) string {
	e.t.Helper()
	var out []string
	for _, task := range tasks {
		m := e.summary(task).member(e.t, key)
		if m.Tokens == nil {
			out = append(out, task+"=null")
			continue
		}
		out = append(out, fmt.Sprintf("%s=%d", task, m.Tokens.Input))
	}
	return strings.Join(out, " ")
}

func (e *attEnv) clean(task string) {
	e.t.Helper()
	e.mustRun("clean", "--team", e.id, "--task", task, "--yes", "--force")
}

func historyInput(t *testing.T, key string) string {
	t.Helper()
	entries, _ := history(t)
	var out []string
	for _, h := range entries {
		for _, m := range h.Members {
			if m.Key == key && m.Tokens != nil {
				out = append(out, fmt.Sprintf("%s=%d", h.Task, m.Tokens.Input))
			}
		}
	}
	return strings.Join(out, " ")
}

// sequential：W1 先做 a，中途收到 b，之后回 a，再回 b。两任务时段重叠。
func sequential(t *testing.T) *attEnv {
	e := newAttEnv(t)
	e.send("a", 0, 1, "W1", att1)
	e.send("b", 100, 1, "W1", att1)
	e.done("a", 300, 1, "W1", att1)
	e.done("b", 400, 1, "W1", att1)
	e.used(att1, 50, 1, 150, 2, 300, 4, 350, 8, 400, 16)
	e.used(attO, 50, 100, 150, 200, 300, 400, 350, 800, 400, 1600)
	return e
}

func TestAttributionSplitsSharedMember(t *testing.T) {
	e := sequential(t)
	eq(t, e.tokens("W1", "a", "b"), "a=5 b=26", "按最近一次收发切分")
	eq(t, e.tokens("O1", "a", "b"), "a=500 b=2600", "Owner 同样按最近收发")
	v := e.summary("b")
	eq(t, fmt.Sprint(v.Attribution.SplitWith, v.Attribution.UnsplitWith), "[a] []", "JSON 注明")
	eq(t, fmt.Sprint(v.Handoffs.Items[0].Usage.Tokens.Input+v.Handoffs.Design.Tokens.Input), "2626", "每轮与合计同一套")
	text := e.mustRun("report", "--team", e.id, "--task", "b")
	has(t, text, "同编组任务 a 与本任务时段重叠", "文字注明")
	has(t, text, "按最近一次收发估算", "估算")
	has(t, text, "同一会话里与编组任务无关的工作仍计入", "范围说明")
	hasNot(t, text, "同一会话在此时段内的其他工作也计入", "切分后不再这样说")
}

func TestAttributionSurvivesCleaningInTurn(t *testing.T) {
	e := sequential(t)
	e.clean("a")
	eq(t, e.tokens("W1", "b"), "b=26", "先清 a，b 不把 a 的部分再算一遍")
	// a 清理后 b 继续写台账：已分给 a 的时间段不变。
	e.send("b", 500, 2, "W1", att1)
	e.used(att1, 50, 1, 150, 2, 300, 4, 350, 8, 400, 16, 500, 32)
	e.clean("b")
	eq(t, historyInput(t, "W1"), "a=5 b=58", "两行相加等于实际")
	eq(t, historyInput(t, "O1"), "a=500 b=2600", "Owner")
	out := e.mustRun("report", "--history")
	hasNot(t, out, "重叠", "两行都拆过，不再标重复")
	hasNot(t, e.mustRun("report", "--history", "--json"), "ownership", "归属标记不进输出")
	raw, _ := os.ReadFile(historyPath())
	has(t, string(raw), `"segments":{`, "记下实际计入的时间段")
	for _, secret := range []string{"交接", attO, att1, e.root, e.proj, "term_"} {
		hasNot(t, string(raw), secret, "只存成员键、任务名与时间")
	}
}

func TestAttributionSummaryWinsOverDirectory(t *testing.T) {
	e := sequential(t)
	e.clean("a")
	// 删到一半失败：小结写了，目录还在。
	e.write("a")
	eq(t, e.tokens("W1", "a", "b"), "a=5 b=26", "算自己时排除自己那一行，算别人时以小结为准")
	// 残留目录之后又多了记录，别的任务仍按小结算。
	e.send("a", 340, 2, "W1", att1)
	eq(t, e.tokens("W1", "b"), "b=26", "残留台账不再参与归属")
}

func TestAttributionOpenRequestKeepsMember(t *testing.T) {
	e := newAttEnv(t)
	e.send("b", 0, 1, "W1", att1)
	e.done("b", 5, 1, "W1", att1)
	e.send("a", 10, 1, "W1", att1) // a 之后没有新台账行，W1 还在干
	e.send("b", 100, 2, "W2", att2)
	e.used(att1, 2, 1, 50, 2)
	eq(t, e.tokens("W1", "a", "b"), "a=2 b=1", "未结请求的收件人：a 算到现在，不算给 b")
	e.done("a", 200, 1, "W1", att1)
	eq(t, e.tokens("W1", "a", "b"), "a=2 b=1", "结清后数字不变")
}

func TestAttributionMemberOfOtherTaskOnly(t *testing.T) {
	e := newAttEnv(t)
	e.send("a", 0, 1, "W1", att1)
	e.done("a", 20, 1, "W1", att1)
	e.send("b", 10, 1, "W2", att2)
	e.done("b", 100, 1, "W2", att2)
	e.used(att1, 5, 1, 50, 2)
	e.used(att2, 15, 4, 50, 8)
	eq(t, e.tokens("W1", "a", "b"), "a=1 b=0", "a 结束后 W1 的收尾不算给 b")
	eq(t, e.tokens("W2", "b"), "b=12", "b 自己的成员")
	e.clean("a")
	eq(t, e.tokens("W1", "b"), "b=null", "a 清理后 b 仍不算它（b 里没有它的会话）")
	e.clean("b")
	eq(t, historyInput(t, "W1"), "a=1", "两行里只有 a 有它")
}

func TestAttributionSameSecond(t *testing.T) {
	e := newAttEnv(t)
	e.send("a", 0, 1, "W2", att2)
	e.send("b", 5, 1, "W2", att2)
	e.send("a", 10, 2, "W1", att1)
	e.send("b", 10, 2, "W1", att1)
	e.done("a", 30, 2, "W1", att1)
	e.done("b", 30, 2, "W1", att1)
	e.used(att1, 15, 1)
	eq(t, e.tokens("W1", "a", "b"), "a=0 b=1", "同一秒取开始较晚的任务，两份不重不漏")
}

// 同一条消息的多行跨过任务起点、会话只记在另一任务里：各报告看到的一致。
func TestAttributionReadsUnion(t *testing.T) {
	e := newAttEnv(t)
	e.send("a", 0, 1, "W1", att1)
	e.send("b", 10, 1, "W1", att1b)
	e.done("a", 20, 1, "W1", att1)
	e.done("b", 40, 1, "W1", att1b)
	e.claude(att1, claudeRow(5, "m", "claude-opus-5-6", 1, 0, 0, 0, ""), claudeRow(15, "m", "claude-opus-5-6", 1, 0, 0, 0, ""))
	e.used(att1b, 20, 2)
	eq(t, e.tokens("W1", "a", "b"), "a=3 b=0", "跨起点的消息只算一次；旧会话与新会话都读到")
}

func TestAttributionUnsplit(t *testing.T) {
	for name, broke := range map[string]func(*attEnv){
		"对方台账有坏行":  func(e *attEnv) { e.write("a", "not json") },
		"本任务台账有坏行": func(e *attEnv) { e.write("b", "not json") },
		"对方台账读不出": func(e *attEnv) {
			p := filepath.Join(e.dir("a"), ledgerName)
			os.Remove(p)
			os.Mkdir(p, 0o700)
		},
		"只有旧版小结": func(e *attEnv) {
			e.clean("a")
			entries, _ := history(e.t)
			entries[0].Ownership = nil
			line, _ := jsonLine(entries[0])
			os.WriteFile(historyPath(), []byte(line), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := sequential(t)
			broke(e)
			v := e.summary("b")
			eq(t, fmt.Sprint(v.Attribution.SplitWith, v.Attribution.UnsplitWith), "[] [a]", "注明无法拆分")
			eq(t, v.member(t, "W1").Tokens.Input, int64(30), "照整个时段算")
			text := e.mustRun("report", "--team", e.id, "--task", "b")
			has(t, text, "无法与同编组任务 a 拆分", "文字")
			has(t, text, "同一会话在此时段内的其他工作也计入", "原说明保留")
			e.clean("b")
			if exists(e.dir("b")) {
				t.Fatal("清理应照常完成")
			}
			if name == "只有旧版小结" {
				has(t, e.mustRun("report", "--history"), "2 个任务与同编组其他任务时段重叠", "新行与旧行重叠仍有标记")
			}
		})
	}
}

func TestAttributionHistoryUnreadable(t *testing.T) {
	e := sequential(t)
	os.MkdirAll(historyPath(), 0o700)
	v := e.summary("b")
	eq(t, fmt.Sprint(v.Attribution.HistoryUnreadable, v.Attribution.SplitWith), "true [a]", "仍按现有任务拆分并注明")
	has(t, e.mustRun("report", "--team", e.id, "--task", "b"), "历史小结读取失败", "文字")
}

// 已清理任务的小结行坏了：扣不掉它计过的部分，要说出来。
func TestAttributionBadHistoryLine(t *testing.T) {
	e := sequential(t)
	e.clean("a")
	raw, err := os.ReadFile(historyPath())
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(historyPath(), raw[:len(raw)/2], 0o600)
	eq(t, e.summary("b").Attribution.HistoryUnreadable, true, "注明")
	has(t, e.mustRun("report", "--team", e.id, "--task", "b"), "有无法解析的行", "文字")
}

// 清理时既没有可拆分的任务、又读不到某成员的用量：不能替它占下时间段。
func TestAttributionUnreadMemberClaimsNothing(t *testing.T) {
	e := sequential(t)
	e.write("b", "not json")
	transcript := filepath.Join(e.claudeDir, "projects", "p", att1+".jsonl")
	if err := os.Rename(transcript, transcript+".away"); err != nil {
		t.Fatal(err)
	}
	e.clean("a")
	if err := os.Rename(transcript+".away", transcript); err != nil {
		t.Fatal(err)
	}
	e.write("b")
	eq(t, e.tokens("W1", "b"), "b=30", "W1 在 b 时段的用量都还在")
}

// 带 handoff 但不要求回报的通知不是执行交接：它送达了也不算交接送达过。
func TestHistoryNoticeIsNotDeliveredHandoff(t *testing.T) {
	e, id := cleanEnv(t)
	dir := filepath.Join(e.str("task_dir"), "op")
	os.MkdirAll(dir, 0o700)
	row := handoffRow("op/O1-001", "W1", "h1")
	row.Delivery = "UNKNOWN"
	notice := handoffRow("op/O1-002", "W1", "h1")
	delete(notice.Fields, "reply")
	acceptBody(t, dir, "op/O1-001", "交接\n")
	acceptBody(t, dir, "op/O1-002", "知会\n")
	acceptRowsFile(t, dir, row, notice)
	e.mustRun("clean", "--team", id, "--task", "op", "--yes", "--force")
	entries, _ := history(t)
	eq(t, fmt.Sprintln(entries[0].Rounds, entries[0].NoDelivery, entries[0].status()), "1 true no_handoff\n", "归类")
}

// 没有重叠的任务：文字与 JSON 同只有一个任务时逐字节一致。
func TestAttributionNoOverlapUnchanged(t *testing.T) {
	e := newAttEnv(t)
	e.send("b", 100, 1, "W1", att1)
	e.done("b", 200, 1, "W1", att1)
	e.used(att1, 50, 1, 150, 2)
	// timing 里的真人对话窗口从上一任务末尾算起，有没有前一个任务本来就不同。
	run := func() string {
		var v map[string]any
		decodeJSON(t, e.mustRun("report", "--team", e.id, "--task", "b", "--json"), &v)
		delete(v, "timing")
		b, _ := json.Marshal(v)
		return e.mustRun("report", "--team", e.id, "--task", "b") + string(b)
	}
	alone := run()
	e.send("a", 0, 1, "W1", att1)
	e.done("a", 99, 1, "W1", att1)
	eq(t, run(), alone, "时段不相交")
	hasNot(t, alone, "attribution", "不带新字段")
}

func TestMoneyBelowOneCent(t *testing.T) {
	for _, c := range []struct {
		v     float64
		lower bool
		want  string
	}{
		{0, false, "$0.00"}, {0, true, "≥$0.00"},
		{0.000001, false, "<$0.01"}, {0.009999, false, "<$0.01"}, {0.009999, true, ">$0.00"},
		{0.01, false, "$0.01"}, {0.01, true, "≥$0.01"},
	} {
		eq(t, money(&c.v, c.lower), c.want, fmt.Sprint(c.v, c.lower))
	}
}

// 唯一的执行交接没送达：严格检查没有缺口，但不能算通过。
func TestHistoryUndeliveredHandoffNotPassed(t *testing.T) {
	e, id := cleanEnv(t)
	dir := filepath.Join(e.str("task_dir"), "op")
	os.MkdirAll(dir, 0o700)
	row := handoffRow("op/O1-001", "W1", "h1")
	row.Delivery = "UNKNOWN"
	acceptBody(t, dir, "op/O1-001", "交接\n")
	acceptRowsFile(t, dir, row)
	e.mustRun("clean", "--team", id, "--task", "op", "--yes")
	entries, _ := history(t)
	eq(t, fmt.Sprintln(entries[0].Strict.Satisfied, entries[0].Rounds, entries[0].status()), "true 1 no_handoff\n", "不算通过")
}

// takenOver：a 只剩 W1 未结，O1 与 W2 已接手 b。
func takenOver(t *testing.T) *attEnv {
	e := newAttEnv(t)
	e.send("a", 0, 1, "W1", att1)
	e.send("a", 10, 2, "W2", att2)
	e.done("a", 20, 2, "W2", att2)
	e.send("b", 100, 3, "W2", att2)
	e.done("b", 200, 3, "W2", att2)
	e.used(attO, 5, 1, 60, 2, 150, 4, 300, 8)
	e.used(att1, 5, 1, 150, 2, 300, 4)
	e.used(att2, 15, 1, 60, 2, 150, 4, 300, 8)
	return e
}

func TestUsageRunningTaskTakenOver(t *testing.T) {
	e := takenOver(t)
	check := func() {
		t.Helper()
		eq(t, e.tokens("W1", "a", "b"), "a=7 b=0", "未结收件人算到现在，接手的任务不再算")
		eq(t, e.tokens("O1", "a", "b"), "a=3 b=4", "其他成员算到下一个任务开始")
		eq(t, e.tokens("W2", "a", "b"), "a=3 b=4", "已回报的成员同样")
	}
	check()
	v := e.summary("a")
	eq(t, fmt.Sprint(*v.Period.End, " ", v.Period.Open, " ", v.UsageUntil != nil), attTime(20)+" true true", "时段不变，另写用量截止")
	if v := e.summary("b"); v.UsageUntil != nil {
		t.Fatalf("已结清任务不写用量截止：%s", *v.UsageUntil)
	}
	// b 先清理，a 后结清。
	e.clean("b")
	eq(t, historyInput(t, "O1")+" "+historyInput(t, "W2"), "b=4 b=4", "历史里的 b")
	eq(t, e.tokens("W1", "a")+" "+e.tokens("O1", "a")+" "+e.tokens("W2", "a"), "a=7 a=3 a=3", "清理 b 不改 a")
	e.done("a", 400, 1, "W1", att1)
	eq(t, e.tokens("W1", "a")+" "+e.tokens("O1", "a")+" "+e.tokens("W2", "a"), "a=7 a=11 a=11", "a 结清后加 b 等于总量")
}

func TestUsageRunningTaskCleanedFirst(t *testing.T) {
	e := takenOver(t)
	// 带未结请求强制清理：只写已结清时段，与声明的时段一致。
	e.clean("a")
	eq(t, historyInput(t, "O1")+" "+historyInput(t, "W1")+" "+historyInput(t, "W2"), "a=1 a=1 a=1", "只写到末行")
	eq(t, e.tokens("O1", "b")+" "+e.tokens("W2", "b"), "b=4 b=4", "b 不因 a 清理而改变")
}

func TestUsageRunningTaskAlone(t *testing.T) {
	e := newAttEnv(t)
	e.send("a", 0, 1, "W1", att1)
	e.send("a", 10, 2, "W2", att2)
	e.done("a", 20, 2, "W2", att2)
	e.used(attO, 5, 1, 300, 2)
	e.used(att1, 5, 1, 300, 2)
	e.used(att2, 15, 1, 300, 2)
	eq(t, e.tokens("O1", "a")+" "+e.tokens("W1", "a")+" "+e.tokens("W2", "a"), "a=3 a=3 a=3", "没有别的任务：全组算到现在")
	has(t, e.mustRun("report", "--team", e.id, "--task", "a"), "任务仍在进行，用量算到", "文字说明截止")
	e.clean("a")
	eq(t, historyInput(t, "O1")+" "+historyInput(t, "W1"), "a=1 a=1", "历史只到末行")
}

func TestUsageNotSentDoesNotExtend(t *testing.T) {
	e := newAttEnv(t)
	e.send("a", 0, 1, "W1", att1)
	e.done("a", 20, 1, "W1", att1)
	e.put("a", message{At: attTime(30), Req: "a/O1-002", From: "O1", To: "W1", Title: "交接", Delivery: "NOT_SENT",
		Fields: map[string]string{"reply": "async"}, Sender: ident("claude", attO), Target: ident("claude", att1)})
	e.used(attO, 5, 1, 300, 2)
	eq(t, e.tokens("O1", "a"), "a=1", "一次也没送到的请求不让任务算到现在")
	if v := e.summary("a"); v.UsageUntil != nil {
		t.Fatalf("NOT_SENT 不写用量截止：%s", *v.UsageUntil)
	}
}

// 同一秒回报上一任务并接手下一任务：这一秒归开始较晚的任务，未结的收件人仍归原任务。
func TestUsageRunningTaskSameSecond(t *testing.T) {
	e := newAttEnv(t)
	e.send("a", 0, 1, "W1", att1)
	e.send("a", 10, 2, "W2", att2)
	e.done("a", 20, 2, "W2", att2)
	e.send("b", 20, 3, "W2", att2)
	e.done("b", 40, 3, "W2", att2)
	e.used(attO, 20, 1)
	e.used(att1, 20, 2)
	e.used(att2, 20, 4)
	eq(t, e.tokens("O1", "a", "b"), "a=0 b=1", "Owner")
	eq(t, e.tokens("W1", "a", "b"), "a=2 b=0", "未结收件人")
	eq(t, e.tokens("W2", "a", "b"), "a=0 b=4", "接手的成员")
}
