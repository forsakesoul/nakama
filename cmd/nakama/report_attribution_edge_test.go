package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func (e *attEnv) identify(sessions map[string]string) {
	e.stateSet(func(m map[string]any) {
		for key, session := range sessions {
			rexRole(m, key)["identity"].(map[string]any)["session"] = session
		}
	})
}

// 进行中的任务，其他成员算到下一个任务开始；前一任务在同一秒或隔一秒结束、清理与否都一样。
func TestUsageRunningTaskBoundaries(t *testing.T) {
	for _, end := range []int{99, 100} {
		e := newAttEnv(t)
		e.send("p", 0, 1, "W1", att1)
		e.done("p", end, 1, "W1", att1)
		e.send("a", 100, 2, "W1", att1)
		e.used(attO, 110, 1, 2000, 2)
		eq(t, e.tokens("O1", "a"), "a=3", "前一任务只在交界处重叠")
		e.clean("p")
		eq(t, e.tokens("O1", "a"), "a=3", "清理前一任务后")
	}
}

// 中途派一个小任务：停在它的起点，本任务有了新记录就接着涨。
func TestUsageRunningTaskSideTask(t *testing.T) {
	e := newAttEnv(t)
	e.send("a", 0, 1, "W1", att1)
	e.used(attO, 10, 1, 3005, 2, 3050, 4)
	eq(t, e.tokens("O1", "a"), "a=7", "单独进行")
	e.send("b", 3000, 2, "W2", att2)
	e.done("b", 3010, 2, "W2", att2)
	eq(t, e.tokens("O1", "a", "b"), "a=1 b=2", "停在小任务起点")
	e.send("a", 3040, 3, "W1", att1)
	eq(t, e.tokens("O1", "a", "b"), "a=5 b=2", "有新派单后接着算，小任务的不重复")
}

// 进行中的任务延出去的时间，不从台账覆盖它的已结清任务里拿。
func TestUsageExtensionYieldsToOverlappingLedger(t *testing.T) {
	e := newAttEnv(t)
	e.send("a", 0, 1, "W1", att1)
	e.send("b", 10, 2, "W2", att2)
	e.send("a", 20, 3, "W2", att2)
	e.done("a", 30, 3, "W2", att2)
	e.done("b", 100, 2, "W2", att2)
	e.used(attO, 50, 1, 200, 2)
	eq(t, e.tokens("O1", "a", "b"), "a=2 b=1", "b 的时段内归 b，之后归进行中的 a")
}

func TestUsageRunningTasksInterleaved(t *testing.T) {
	e := newAttEnv(t)
	e.send("a", 0, 1, "W1", att1)
	e.send("b", 100, 2, "W2", att2)
	e.send("c", 200, 3, "W1", att1)
	e.done("b", 300, 2, "W2", att2)
	e.used(attO, 50, 1, 150, 2, 250, 4, 350, 8, 450, 16)
	check := func() {
		t.Helper()
		sum := int64(0)
		for _, task := range []string{"a", "b", "c"} {
			if m := e.summary(task).member(t, "O1"); m.Tokens != nil {
				sum += m.Tokens.Input
			}
		}
		eq(t, sum, int64(31), "每一笔进且只进一个任务")
	}
	check()
	e.done("a", 400, 1, "W1", att1)
	check()
}

func TestUsageBrokenLedgerDoesNotExtend(t *testing.T) {
	for _, bad := range []string{"a", "b"} {
		e := takenOver(t)
		e.write(bad, "{")
		eq(t, e.tokens("O1", "a", "b"), "a=1 b=4", "任一方有坏行："+bad)
		m := e.summary("a").member(t, "O1")
		if !m.LowerBound || m.TokensReason == nil || *m.TokensReason != "bad_ledger_line" {
			t.Fatalf("应标下限：%+v", m)
		}
	}
}

// 带未结请求强制清理后，并行任务不接收收件人之后的用量。
func TestUsageForcedCleanHoldsRecipient(t *testing.T) {
	e := takenOver(t)
	e.identify(map[string]string{"W1": att1})
	eq(t, e.tokens("W1", "b"), "b=0", "清理前")
	e.clean("a")
	eq(t, e.tokens("W1", "b"), "b=0", "清理后")
	eq(t, e.tokens("O1", "b"), "b=4", "其他成员不受影响")
}

// 换下的成员在任务清理后只剩本机会话清单可查；清单丢了要标下限。
func TestUsageSwappedMemberKeepsSessions(t *testing.T) {
	// 权限断言不依赖运行环境的 umask。
	defer syscall.Umask(syscall.Umask(0o022))
	e := newAttEnv(t)
	e.identify(map[string]string{"O1": attO, "W1": att1b})
	e.send("a", 0, 1, "W1", att1)
	e.done("a", 100, 1, "W1", att1)
	e.used(attO, 50, 1)
	e.used(att1, 50, 2, 200, 4)
	e.used(att1b, 300, 8)
	eq(t, e.totalOf("W1"), "W1=14", "清理前")
	e.mustRun("swap", "--team", e.id, "--role", "worker", "--instance", "1")
	e.clean("a")
	eq(t, e.totalOf("W1"), "W1=14", "换人并清理后")
	// swap 与 clean 先后记同一会话，只写一行。
	list := recordedList(t)
	for _, line := range strings.Fields(list) {
		eq(t, strings.Count(list, line), 1, "不重复写："+line)
	}

	info, err := os.Stat(listPath())
	if err != nil {
		t.Fatal(err)
	}
	eq(t, info.Mode().Perm(), os.FileMode(0o600), "权限")
	for _, args := range [][]string{{"usage", "--json"}} {
		if out := e.mustRun(args...); strings.Contains(out, att1) || strings.Contains(out, att1b) {
			t.Fatalf("会话号不进输出：%s", out)
		}
	}
	os.Remove(listPath())
	for _, m := range e.total().Members {
		if m.Key == "W1" && (!m.LowerBound || m.Reason != "no_session") {
			t.Fatalf("丢了会话号要标下限：%+v", m)
		}
	}
}

// 记不下会话号就不删任务目录；换人只告警。
func TestUsageMemberSessionsUnwritable(t *testing.T) {
	e := takenOver(t)
	list := filepath.Join(filepath.Dir(historyPath()), memberSessionsName)
	if err := os.MkdirAll(list, 0o700); err != nil {
		t.Fatal(err)
	}
	_, _ = e.run("clean", "--team", e.id, "--task", "a", "--yes", "--force")
	if _, err := os.Stat(e.dir("a")); err != nil {
		t.Fatal("任务目录应保留")
	}
	has(t, e.mustRun("swap", "--team", e.id, "--role", "worker", "--instance", "1"), "记录 W1 的会话号失败", "告警")
}

// oldSummaries 清理 a、b 后把小结改成旧版本的样子。
func oldSummaries(t *testing.T, e *attEnv, edit func(*historyEntry)) {
	t.Helper()
	e.clean("a")
	e.clean("b")
	entries, _ := history(t)
	var lines []string
	for _, h := range entries {
		edit(&h)
		line, err := jsonLine(h)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, strings.TrimSpace(line))
	}
	writeFile(t, historyPath(), []byte(strings.Join(lines, "\n")+"\n"))
}

func TestUsageTotalOldSummaries(t *testing.T) {
	e := sequential(t)
	e.identify(map[string]string{"O1": attO, "W1": att1})
	oldSummaries(t, e, func(h *historyEntry) { h.Ownership = nil })
	eq(t, e.totalOf("O1", "W1"), "O1=3100 W1=31", "重叠的旧小结从记录算")
	for _, m := range e.total().Members {
		eq(t, m.Reason, "", "读全时不注明")
	}
	// 记录读不到才用小结并注明。
	os.RemoveAll(claudeProjects())
	team := e.total()
	eq(t, team.Reason, "summary_overlap", "注明可能重复")
}

func TestUsageTotalOldUnsupported(t *testing.T) {
	e := sequential(t)
	e.identify(map[string]string{"O1": attO, "W1": att1})
	oldSummaries(t, e, func(h *historyEntry) {
		for i := range h.Members {
			if m := &h.Members[i]; m.Key == "W1" {
				m.Tokens, m.CostUSD, m.CostReasons = nil, nil, []string{"unsupported_engine"}
				h.Ownership.Segments = map[string][][2]string{"W1": {}}
			}
		}
	})
	team := e.total()
	eq(t, e.totalOf("W1"), "W1=31", "从记录算")
	eq(t, team.LowerBound, false, "不再沿用过时的原因："+team.Reason)
}

// 清理删到一半（目录还在、小结已写）时交接次数不重复；算过一次后记录变长，数字跟着变。
func TestUsageTotalResidualDirAndGrowth(t *testing.T) {
	e := sequential(t)
	e.identify(map[string]string{"O1": attO, "W1": att1})
	rows := append([]string{}, e.rows["a"]...)
	e.clean("a")
	writeLines(t, filepath.Join(e.dir("a"), ledgerName), rows...)
	eq(t, *e.total().Handoffs.N, 2, "交接次数")

	a := usageApp()
	reader := newUsageReader(a)
	input := func() int64 {
		t.Helper()
		s, err := reader.Snapshot(context.Background(), []UsageInput{{Runtime: a.runtimeName(), TeamID: e.id}}, reportBase.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return s.Teams[0].Tokens.Input
	}
	before := input()
	e.used(att1, 50, 1, 150, 2, 300, 4, 350, 8, 400, 16, 500, 32)
	eq(t, input()-before, int64(32), "记录变长")
}

func TestAgyWalChangeRereads(t *testing.T) {
	db := agyFixture(t)
	run, stop := sqlOpen(t, db)
	defer stop()
	c := newUsageCache()
	load := func() string {
		t.Helper()
		p, err := c.load(context.Background(), "agy", db)
		if err != nil {
			t.Fatal(err)
		}
		return agyTotals(p)
	}
	eq(t, load(), "30/100/12 n=2 bad=2", "首次")
	before, _ := os.Stat(db)
	run(agyRow(8, 3, agyStep(8, 1, 1, 1)))
	after, _ := os.Stat(db)
	eq(t, after.ModTime(), before.ModTime(), "只有 -wal 在变")
	eq(t, load(), "31/101/13 n=3 bad=2", "重读")
}

func TestPiForkDedupAndAgyModel(t *testing.T) {
	dir := t.TempDir()
	mc := func(id, m string, s int) string {
		return `{"type":"model_change","id":"` + id + `","timestamp":"` + stamp(s) + `","modelId":"` + m + `"}`
	}
	comp := `{"type":"compaction","id":"c1","timestamp":"` + stamp(5) + `","usage":{"input":100,"output":1}}`
	writeLines(t, filepath.Join(dir, "a.jsonl"), mc("1", "claude-opus-5-6", 1), mc("2", "gpt-6-sol", 2), comp)
	writeLines(t, filepath.Join(dir, "f.jsonl"), mc("1", "claude-opus-5-6", 1), comp)
	var used usageSet
	for _, f := range []string{"a.jsonl", "f.jsonl"} {
		for _, r := range readUsage("pi", filepath.Join(dir, f), timeRange{reportBase, farFuture}).usage.records {
			used.add(*r)
		}
	}
	eq(t, len(used.records), 1, "分叉复制的小结只计一次")

	// 第二次生成的首个步骤没有完成，后面的步骤仍属于它。
	gen := func(model string, first byte) string {
		return "g|" + string('0'+first) + "|" + hex.EncodeToString(append(pbBytes(1, pbBytes(19, []byte(model))), pbBytes(2, []byte{first})...))
	}
	dump := strings.Join([]string{"s|1|" + hex.EncodeToString(agyStep(1, 1, 0, 1)), "s|4|" + hex.EncodeToString(agyStep(4, 1, 0, 1)),
		gen("gemini-a", 0), gen("gemini-b", 3), "end", ""}, "\n")
	p, err := parseAgyDump("x.db", []byte(dump))
	if err != nil {
		t.Fatal(err)
	}
	var models []string
	for _, x := range p.claude {
		models = append(models, x.model)
	}
	eq(t, strings.Join(models, " "), "gemini-a gemini-b", "模型名")
}

func listPath() string { return filepath.Join(filepath.Dir(historyPath()), memberSessionsName) }

func recordedList(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(listPath())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// 两个任务都在进行：另一个任务来了回报、台账盖住了延出去的时间，仍按最近一次收发判定。
func TestUsageRunningTasksDoNotFlip(t *testing.T) {
	e := newAttEnv(t)
	e.send("a", 0, 1, "W1", att1)
	e.send("b", 10, 2, "W2", att2)
	e.send("a", 20, 3, "W1", att1)
	e.used(attO, 50, 1)
	eq(t, e.tokens("O1", "a", "b"), "a=1 b=0", "回报前")
	e.put("b", message{At: attTime(100), Req: "b/W2-001", From: "W2", To: "O1", Title: "进度", Delivery: "SENT",
		Sender: ident("claude", att2), Target: ident("claude", attO)})
	eq(t, e.tokens("O1", "a", "b"), "a=1 b=0", "回报后不倒退")
}

// 强制清理时欠回报的成员，之后的用量不归并行任务，直到那边又派给它。
func TestUsageForcedCleanHoldsUntilRedispatched(t *testing.T) {
	e := newAttEnv(t)
	e.identify(map[string]string{"W1": att1})
	e.send("b", 10, 1, "W1", att1)
	e.done("b", 20, 1, "W1", att1)
	e.send("a", 30, 1, "W1", att1)
	e.send("b", 60, 2, "W2", att2)
	e.done("b", 200, 2, "W2", att2)
	e.used(att1, 15, 1, 40, 2, 80, 4, 120, 8)
	eq(t, e.tokens("W1", "b"), "b=1", "清理前归未结的 a")
	e.clean("a")
	eq(t, e.tokens("W1", "b"), "b=1", "清理后仍不归 b")
	e.send("b", 100, 3, "W1", att1)
	e.done("b", 201, 3, "W1", att1)
	eq(t, e.tokens("W1", "b"), "b=9", "b 再派给它之后的用量归 b")
}

// 清理之后才开始的任务不受清理前未结收件人的影响。
func TestUsageForcedCleanLaterTaskUnaffected(t *testing.T) {
	e := newAttEnv(t)
	e.identify(map[string]string{"W1": att1})
	e.send("a", 0, 1, "W1", att1)
	e.clean("a")
	entries, _ := history(t)
	entries[0].CleanedAt = attTime(50)
	line, err := jsonLine(entries[0])
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, historyPath(), []byte(line))
	e.send("b", 100, 1, "W2", att2)
	e.used(att1, 150, 2)
	eq(t, e.tokens("W1", "b"), "b=2", "清理后开始的任务照常")
}

// 清单是符号链接时拒绝写入。
func TestUsageMemberSessionsSymlink(t *testing.T) {
	e := takenOver(t)
	target := filepath.Join(t.TempDir(), "elsewhere")
	writeFile(t, target, []byte("keep"))
	if err := os.Symlink(target, listPath()); err != nil {
		t.Skip("不能建符号链接")
	}
	_, _ = e.run("clean", "--team", e.id, "--task", "a", "--yes", "--force")
	if _, err := os.Stat(e.dir("a")); err != nil {
		t.Fatal("任务目录应保留")
	}
	b, _ := os.ReadFile(target)
	eq(t, string(b), "keep", "不写到链接指向的文件")
}

// 换过会话、清单里缺了旧会话：小结时段里读不到记录，标下限；清单补上后累计跟着变。
func TestUsageTotalPartialSessionList(t *testing.T) {
	e := newAttEnv(t)
	e.identify(map[string]string{"O1": attO, "W1": att1b})
	e.send("a", 0, 1, "W1", att1)
	e.done("a", 100, 1, "W1", att1)
	e.used(attO, 50, 1)
	e.used(att1, 50, 2, 200, 4)
	e.used(att1b, 300, 8)
	e.clean("a")
	full := recordedList(t)
	a := usageApp()
	reader := newUsageReader(a)
	w1 := func() string {
		t.Helper()
		s, err := reader.Snapshot(context.Background(), []UsageInput{{Runtime: a.runtimeName(), TeamID: e.id}}, reportBase.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range s.Teams[0].Members {
			if m.Key == "W1" {
				return fmt.Sprintf("%d %v %s", m.Tokens.Input, m.LowerBound, m.Reason)
			}
		}
		return ""
	}
	eq(t, w1(), "14 false ", "清单齐全")
	var kept []string
	for _, line := range strings.Split(full, "\n") {
		if !strings.Contains(line, att1) {
			kept = append(kept, line)
		}
	}
	writeFile(t, listPath(), []byte(strings.Join(kept, "\n")))
	eq(t, w1(), "10 true no_session", "缺旧会话")
	writeFile(t, listPath(), []byte(full))
	eq(t, w1(), "14 false ", "清单变化后重算")
}

// 一条旧小结与一条新小结重叠，同样从记录算。
func TestUsageTotalOldAndNewSummaries(t *testing.T) {
	e := sequential(t)
	e.identify(map[string]string{"O1": attO, "W1": att1})
	oldSummaries(t, e, func(h *historyEntry) {
		if h.Task == "a" {
			h.Ownership = nil
		}
	})
	eq(t, e.totalOf("O1", "W1"), "O1=3100 W1=31", "不重复计")
}

// 快照恰在台账末行那一秒与过一秒，进行中任务的归属一样。
func TestUsageRunningAtLastLedgerSecond(t *testing.T) {
	e := newAttEnv(t)
	e.send("b", 10, 1, "W2", att2)
	e.send("a", 20, 1, "W1", att1)
	e.put("b", message{At: attTime(100), Req: "b/W2-001", From: "W2", To: "O1", Title: "进度", Delivery: "SENT",
		Sender: ident("claude", att2), Target: ident("claude", attO)})
	a := usageApp()
	team, err := a.st.load(e.id)
	if err != nil {
		t.Fatal(err)
	}
	for _, sec := range []int{100, 101} {
		var got []bool
		for _, task := range []string{"a", "b"} {
			x := a.attribute(team, task, readLedger(e.dir(task)), false, reportBase.Add(time.Duration(sec)*time.Second))
			got = append(got, x.mine("O1", reportBase.Add(50*time.Second)))
		}
		eq(t, fmt.Sprint(got), "[true false]", fmt.Sprintf("第 %d 秒", sec))
	}
}

// 两份重叠的旧小结在各自时段里都读不到记录：两份照样相加，可能重复，不能标下限。
func TestUsageTotalOverlappingSummariesWithoutRecords(t *testing.T) {
	e := sequential(t)
	e.identify(map[string]string{"O1": attO, "W1": att1})
	oldSummaries(t, e, func(h *historyEntry) {
		h.Ownership = nil
		for i, m := range h.Members {
			if m.Key == "W1" {
				h.Members[i].Tokens.Input = map[string]int64{"a": 7, "b": 30}[h.Task]
			}
		}
	})
	e.used(att1, 500, 32)
	team := e.total()
	for _, m := range team.Members {
		if m.Key == "W1" {
			eq(t, fmt.Sprint(m.Tokens.Input, m.LowerBound, m.Reason, m.MissingRecords), "69 falsesummary_overlaptrue", "成员")
		}
	}
	eq(t, fmt.Sprint(team.LowerBound, team.Reason, team.MissingRecords), "falsesummary_overlaptrue", "合计")
}
