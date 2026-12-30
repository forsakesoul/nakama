package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const reviewsWarnHead = "归不上审查证据的编号"

func TestSendWarnsUnattributableReviews(t *testing.T) {
	x := newFixEnv(t, 1)
	block := func() string { return "```nakama-acceptance\n" + x.item("rv", "review", "") + "\n```\n" }
	review := func(reviews string, extra ...string) (string, string) {
		t.Helper()
		req, stderr, ok := x.sendSplit("O1", "A1", "正文\n", append([]string{"--reply", "async", "--set", "reviews=" + reviews}, extra...)...)
		eq(t, ok && req != "", true, "照常投递："+stderr)
		return req, stderr
	}
	silent := func(name, reviews string) {
		t.Helper()
		_, stderr := review(reviews)
		hasNot(t, stderr, reviewsWarnHead, name)
	}
	warned := func(name, reviews string, want ...string) {
		t.Helper()
		req, stderr := review(reviews)
		eq(t, strings.Count(stderr, reviewsWarnHead), 1, name+"："+stderr)
		eq(t, strings.Count(strings.TrimSpace(stderr), "\n"), 0, name+"：只有一行")
		has(t, stderr, "审查请求 "+req+" ", name+"：带请求号")
		for _, w := range want {
			has(t, stderr, w, name)
		}
		row := lastRow(filepath.Join(mustLoad(t, x.id).TaskDir, x.task), req)
		eq(t, row != nil && row.Delivery == "SENT", true, name+"：台账 SENT")
	}

	// 无索引的任务不提醒。
	plain := x.exec("W2", "正文\n")
	silent("无索引任务", plain+",k/W9-000")

	h1 := x.exec("W1", block())
	done := x.report("W1", h1, "DONE", "正文\n")
	warned("回报号", done, done+" 是回报，应填它答复的执行请求 "+h1)
	warned("执行号混填回报号", h1+","+done, done+" 是回报，"+h1+" 已在 reviews 里，删掉它即可")
	warned("不存在", h1+",k/O1-099", "k/O1-099 不在本任务台账，要填完整请求号")
	short := strings.TrimPrefix(done, "k/")
	warned("短回报号", short, short+" 不在本任务台账", "应填它答复的执行请求 "+h1)
	warned("短执行号", strings.TrimPrefix(h1, "k/"), "要填完整请求号 "+h1)
	silent("正确填写", h1)

	answered := x.review("A1", h1)
	reply := x.must("A1", "O1", "正文\n", "--status", "DONE", "--responds-to", answered)
	warned("Advisor 答复号", reply, reply+" 不是带可用验收索引的执行交接")
	preread := x.must("O1", "W1", "正文\n", "--reply", "async")
	warned("预读请求", preread, preread+" 不是带可用验收索引的执行交接")
	silent("有可用编号时不提其他号", h1+","+preread)

	h2 := x.exec("W1", "正文\n")
	silent("无块交接沿用索引", h2)
	h3 := x.exec("W1", block())
	warned("续派后的旧交接", h1, h1+" 的索引已被取代，请核对该 Worker 当前的交接")
	silent("旧交接混填当前交接", h1+","+h3)
	other := x.exec("W2", block())
	silent("旧交接加另一 Worker 的当前交接", h1+","+other)
	stale := done + " 是回报，它答复的 " + h1 + " 的索引已被取代，请核对该 Worker 当前的交接"
	warned("旧索引的回报", done, stale)
	warned("旧索引的执行号已列出", h1+","+done, stale)
	warned("旧索引的短执行号", strings.TrimPrefix(h1, "k/"), h1+" 的索引已被取代")

	// 回报答复的不是执行交接。
	prereadDone := x.report("W1", preread, "DONE", "正文\n")
	warned("预读的回报", prereadDone, prereadDone+" 是回报，它答复的 "+preread+" 不是执行交接，请填带索引的执行交接")

	// 首条无块，之后补录：填回报号时不叫人填无块的那条。
	bare := x.exec("W3", "正文\n")
	bareDone := x.report("W3", bare, "DONE", "正文\n")
	fill := x.exec("W3", block(), "backfills="+bare)
	warned("无块交接的回报", bareDone, "改填给它答复的 "+bare+" 补录索引或接手它的那次交接")
	silent("补录后填新交接", fill)
	silent("续派后的新交接", h3)

	// 未送达的带块交接可用；无块且该 Worker 没有索引的不可用。
	t.Setenv("FAKE_PROMPT_ERROR", "server_error")
	_, out := x.send("O1", "W2", block(), "--reply", "async", "--set", "handoff=u1")
	rows := readLedger(filepath.Join(mustLoad(t, x.id).TaskDir, x.task))
	pending := rows[len(rows)-1]
	eq(t, pending.Delivery, "UNKNOWN", "前提："+out)
	t.Setenv("FAKE_PROMPT_ERROR", "")
	silent("未送达的带块交接", pending.Req)
	x.version[pending.Req] = "u1"
	pendingDone := x.report("W2", pending.Req, "DONE", "正文\n")
	warned("未记为送达的回报", pendingDone, pendingDone+" 是回报，它答复的 "+pending.Req+" 还没有记为送达")

	// 接手：另一个任务里 W1 与 W3 都没有索引。
	x.task = "t2"
	q := x.exec("W1", "正文\n")
	qDone := x.report("W1", q, "DONE", "正文\n")
	n := x.exec("W2", block(), "replaces="+q, "backfills="+q)
	silent("跨 Worker 接手后填新交接", n)
	warned("被接手交接的回报", qDone, "改填给它答复的 "+q+" 补录索引或接手它的那次交接")
	t.Setenv("FAKE_PROMPT_ERROR", "server_error")
	x.send("O1", "W3", "正文\n", "--reply", "async", "--set", "handoff=u2")
	rows = readLedger(filepath.Join(mustLoad(t, x.id).TaskDir, x.task))
	bareU := rows[len(rows)-1]
	eq(t, bareU.To+" "+bareU.Delivery, "W3 UNKNOWN", "前提")
	t.Setenv("FAKE_PROMPT_ERROR", "")
	warned("未送达无块且没有组", bareU.Req, bareU.Req+" 不是带可用验收索引的执行交接")
	x.task = "k"

	// --resend 不提醒；回报号仍照常投递。
	t.Setenv("FAKE_PROMPT_ERROR", "server_error")
	x.send("O1", "A1", "正文\n", "--reply", "async", "--set", "reviews="+done)
	rows = readLedger(filepath.Join(mustLoad(t, x.id).TaskDir, x.task))
	again := rows[len(rows)-1].Req
	t.Setenv("FAKE_PROMPT_ERROR", "")
	_, stderr, ok := x.e.sendSplit("send", "--team", x.id, "--from", "O1", "--resend", again)
	eq(t, ok, true, stderr)
	hasNot(t, stderr, reviewsWarnHead, "--resend")

	// 台账有坏行不提醒。
	f, err := os.OpenFile(filepath.Join(mustLoad(t, x.id).TaskDir, x.task, ledgerName), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("{broken\n")
	f.Close()
	silent("坏行", done)
	noRejections(t)
}
