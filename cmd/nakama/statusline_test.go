package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const statusHead = "回复用户时第一行照抄下面这行"

// statusOf 返回文本里状态行的可变部分（返工、未过次数、审查状态）；没有状态行时返回 "-"。
func statusOf(t *testing.T, text string) string {
	t.Helper()
	i := strings.Index(text, statusHead)
	if i < 0 {
		hasNot(t, text, "｜审查：累计", "没有说明行时也不应有状态行")
		return "-"
	}
	lines := strings.Split(text[i:], "\n")
	f := strings.Split(lines[1], "｜")
	eq(t, len(f), 5, "状态行五格："+lines[1])
	eq(t, strings.Join(f[2:], "｜"), "本轮：…｜下一步：…｜需要你：…", "后三格原样")
	var n int
	var state string
	fmt.Sscanf(strings.Replace(f[1], "次，当前", " ", 1), "审查：累计未过 %d %s", &n, &state)
	return fmt.Sprintf("%s/%d/%s", f[0], n, state)
}

type lineEnv struct{ *fixEnv }

func newLineEnv(t *testing.T) lineEnv { return lineEnv{newFixEnv(t, 2)} }

// sent 返回新发消息后 stdout 里的状态。
func (x lineEnv) sent(from, to, text string, args ...string) (string, string) {
	x.t.Helper()
	req, out := x.send(from, to, text, args...)
	if req == "" {
		x.t.Fatalf("send %s→%s %v: %s", from, to, args, out)
	}
	has(x.t, "\n"+out, "\nreq="+req+" delivery=SENT", "回执行不变")
	return req, statusOf(x.t, out)
}

func (x lineEnv) work(to string, kv ...string) (string, string) {
	x.t.Helper()
	x.n++
	v := fmt.Sprintf("h%d", x.n)
	req, status := x.sent("O1", to, "正文\n", append([]string{"--reply", "async", "--set", "handoff=" + v}, setArgs(kv)...)...)
	x.version[req] = v
	return req, status
}

func (x lineEnv) ask(to, reviews string) (string, string) {
	x.t.Helper()
	return x.sent("O1", to, "正文\n", "--reply", "async", "--set", "reviews="+reviews)
}

// answer 发回报，返回投给 Owner 的 prompt 里的状态。
func (x lineEnv) answer(from, req, status, text string) string {
	x.t.Helper()
	if text == "" {
		text = "正文\n"
	}
	sent := x.report(from, req, status, text)
	prompt := x.e.lastPrompt(x.id + "_design")
	has(x.t, prompt, "req="+sent+" ", "是这条回报的投递")
	path := filepath.Join(mustLoad(x.t, x.id).TaskDir, x.task)
	for _, name := range []string{strings.TrimPrefix(sent, x.task+"/") + ".md", ledgerName} {
		b, err := os.ReadFile(filepath.Join(path, name))
		if err != nil {
			x.t.Fatal(err)
		}
		hasNot(x.t, string(b), statusHead, "状态行不落盘："+name)
	}
	return statusOf(x.t, prompt)
}

func (x lineEnv) verdict(from, req, result string) string {
	x.t.Helper()
	return x.answer(from, req, "DONE", evidenceOf(x.ev("rv", result, "review")))
}

func (x lineEnv) rejected(to, value, want string, extra ...string) {
	x.t.Helper()
	args := append([]string{"--set", "rework=" + value}, extra...)
	req, out := x.send("O1", to, "正文\n", args...)
	eq(x.t, req, "", "rework="+value+" 应拒绝")
	has(x.t, out, want, "rework="+value)
}

func TestStatusLineRounds(t *testing.T) {
	x := newLineEnv(t)
	exec := []string{"--reply", "async", "--set", "handoff=hx"}
	x.rejected("W1", "2", "返工次数是 0", exec...)
	x.rejected("W1", "0", "返工次数是 0", exec...)
	x.rejected("W1", "1", "只能写在发给 Worker 的执行交接上", "--reply", "async")
	x.rejected("A1", "1", "只能写在发给 Worker 的执行交接上", "--reply", "async", "--set", "reviews=k/O1-000")

	h1, s := x.work("W1")
	eq(t, s, "首次实施/0/未开始", "首派")
	eq(t, x.answer("W1", h1, "DONE", ""), "首次实施/0/未开始", "回报通知")
	r1, s := x.ask("A1", h1)
	eq(t, s, "首次实施/0/待审", "送审")
	// 语言跟随编组规则，不随发回报一方的环境。
	t.Setenv("NAKAMA_LANG", "en")
	got := x.verdict("A1", r1, "fail")
	t.Setenv("NAKAMA_LANG", "zh")
	eq(t, got, "首次实施/1/未过", "未过")

	h2, s := x.work("W1", "rework=1")
	eq(t, s, "第 1 次返工/1/未过", "修复发出后仍写未过")
	_, s = x.work("W2", "rework=1")
	eq(t, s, "第 1 次返工/1/未过", "同批多 Worker 同一个数")
	x.rejected("W1", "3", "返工次数是 1", exec...)
	x.rejected("W1", "01", "返工次数是 1", exec...)

	eq(t, x.answer("W1", h2, "DONE", ""), "第 1 次返工/1/未过", "修复回报")
	r2, s := x.ask("A1", h2)
	eq(t, s, "第 1 次返工/1/待审", "复审")
	eq(t, x.verdict("A1", r2, "pass"), "第 1 次返工/1/通过", "通过后累计保留")
	_, s = x.work("W1", "rework=2")
	eq(t, s, "第 2 次返工/1/待审", "通过后又有新交接")
}

func TestStatusLineBlockedAndCancelled(t *testing.T) {
	x := newLineEnv(t)
	h1, _ := x.work("W1")
	eq(t, x.answer("W1", h1, "BLOCKED", ""), "首次实施/0/未开始", "Worker 受阻不算审查受阻")
	r1, _ := x.ask("A1", h1)
	eq(t, x.answer("A1", r1, "BLOCKED", ""), "首次实施/0/受阻", "审查受阻")

	y := newLineEnv(t)
	h1, _ = y.work("W1")
	r1, _ = y.ask("A1", h1)
	eq(t, y.verdict("A1", r1, "blocked"), "首次实施/0/受阻", "证据受阻，未过次数不加")

	z := newLineEnv(t)
	h1, _ = z.work("W1")
	r1, _ = z.ask("A1", h1)
	_, s := z.sent("O1", "A1", "正文\n", "--reply", "async", "--set", "cancels="+r1)
	eq(t, s, "-", "取消请求不附状态行")
	cancel := z.task + "/O1-002"
	eq(t, z.answer("A1", cancel, "DONE", ""), "-", "取消确认的回报不附")
	_, s = z.work("W1")
	eq(t, s, "首次实施/0/未开始", "已取消的审查不算")
	h2, _ := z.work("W1")
	_, s = z.sent("O1", "W1", "正文\n", "--reply", "async", "--set", "handoff=hc", "--set", "cancels="+h2)
	eq(t, s, "-", "带 handoff 的取消请求也不是执行交接")
}

func TestStatusLineReassignAndBackfill(t *testing.T) {
	x := newLineEnv(t)
	h1, _ := x.work("W1")
	_, s := x.work("W2", "replaces="+h1)
	eq(t, s, "首次实施/0/未开始", "改派不算返工")
	_, s = x.sent("O1", "W1", blockOf(x.item("g", "local", "")), "--reply", "async", "--set", "handoff=hb", "--set", "backfills="+h1)
	eq(t, s, "首次实施/0/未开始", "补录不算返工")

	r1, _ := x.ask("A1", h1)
	x.verdict("A1", r1, "fail")
	h2, _ := x.work("W1", "rework=1")
	_, s = x.work("W2", "replaces="+h2, "rework=1")
	eq(t, s, "第 1 次返工/1/未过", "返工中的改派沿用同一个数")
}

// 审查结论要能归到被审交接的 review 项上。
func TestStatusLineReviewAttribution(t *testing.T) {
	for _, c := range []struct {
		name string
		want string
		evs  func(x lineEnv) []string
	}{
		{"全部通过", "首次实施/0/通过", func(x lineEnv) []string { return []string{x.ev("rv", "pass", "review"), x.ev("rv2", "pass", "review")} }},
		{"一项未过", "首次实施/1/未过", func(x lineEnv) []string { return []string{x.ev("rv", "pass", "review"), x.ev("rv2", "fail", "review")} }},
		{"只答一部分", "-", func(x lineEnv) []string { return []string{x.ev("rv", "pass", "review")} }},
		{"无关 id", "-", func(x lineEnv) []string {
			return []string{x.ev("rv", "pass", "review"), x.ev("rv2", "pass", "review"), x.ev("zzz", "pass", "review")}
		}},
		{"本地项的 id", "-", func(x lineEnv) []string {
			return []string{x.ev("rv", "pass", "review"), x.ev("rv2", "pass", "review"), x.ev("g", "pass", "review")}
		}},
		{"env=local 的 pass", "-", func(x lineEnv) []string { return []string{x.ev("rv", "pass", "local"), x.ev("rv2", "pass", "local")} }},
		{"env=local 的 fail", "-", func(x lineEnv) []string {
			return []string{x.ev("rv", "pass", "review"), x.ev("rv2", "pass", "review"), x.ev("g", "fail", "local")}
		}},
	} {
		x := newLineEnv(t)
		h1, _ := x.sent("O1", "W1", blockOf(x.item("g", "local", ""), x.item("rv", "review", ""), x.item("rv2", "review", ""),
			x.item("own", "review", `,"reviewer":"owner"`), x.item("w", "review", `,"waiver":"A","waiver_reason":"r"`)), "--reply", "async", "--set", "handoff=h1")
		x.version[h1] = "h1"
		r1, _ := x.ask("A1", h1)
		eq(t, x.answer("A1", r1, "DONE", evidenceOf(c.evs(x)...)), c.want, c.name)
	}

	// 没有索引时只认审查证据；有索引与无索引的交接混在一个审查里归不清。
	x := newLineEnv(t)
	h1, _ := x.work("W1")
	r1, _ := x.ask("A1", h1)
	eq(t, x.answer("A1", r1, "DONE", evidenceOf(x.ev("any", "pass", "local"))), "-", "无索引的 local 证据")
	x = newLineEnv(t)
	h1, _ = x.work("W1")
	h2, _ := x.sent("O1", "W2", blockOf(x.item("rv", "review", "")), "--reply", "async", "--set", "handoff=h2")
	r1, _ = x.ask("A1", h1+","+h2)
	eq(t, x.answer("A1", r1, "DONE", evidenceOf(x.ev("rv", "pass", "review"))), "-", "混合")
}

// reviews=, 解析后没有任何请求，与没写 reviews 一样。
func TestStatusLineEmptyReviews(t *testing.T) {
	for _, result := range []string{"pass", "fail", ""} {
		x := newLineEnv(t)
		h1, _ := x.work("W1")
		q, s := x.sent("O1", "A1", "正文\n", "--reply", "async", "--set", "reviews=,")
		eq(t, s, "-", "不算审查请求")
		if result == "" {
			_, s = x.work("W1")
			eq(t, s, "首次实施/0/未开始", "未答复")
			continue
		}
		eq(t, x.verdict("A1", q, result), "-", result)
		eq(t, x.answer("W1", h1, "DONE", ""), "-", result+" 之后")
	}
	eq(t, answersReview(nil, nil, nil, []evidence{{ID: "rv", Via: "review", Result: "pass"}}), false, "没有被审交接")
}

func TestStatusLineSilentWhenUnsure(t *testing.T) {
	// 同一批交接之后有两个审查请求。
	x := newLineEnv(t)
	h1, _ := x.work("W1")
	x.ask("A1", h1)
	_, s := x.ask("A1", h1)
	eq(t, s, "-", "并行审查")

	// 审查 DONE 却没有证据。
	x = newLineEnv(t)
	h1, _ = x.work("W1")
	r1, _ := x.ask("A1", h1)
	eq(t, x.answer("A1", r1, "DONE", ""), "-", "没有证据")
	_, s = x.work("W1")
	eq(t, s, "-", "之后也不给")

	// 请求没写 reviews，回报带了审查证据。
	x = newLineEnv(t)
	h1, _ = x.work("W1")
	q, s := x.sent("O1", "A1", "正文\n", "--reply", "async")
	eq(t, s, "-", "普通请求不附")
	eq(t, x.answer("A1", q, "DONE", evidenceOf(x.ev("rv", "pass", "review"))), "-", "设计核对回报不附")
	_, s = x.work("W1")
	eq(t, s, "-", "漏写 reviews")

	// 自审声明。
	x = newLineEnv(t)
	h1, _ = x.work("W1", "rework=1")
	_, s = x.sent("O1", "W1", declOf(x.declaration("self_review", h1, "g", "")))
	eq(t, s, "-", "声明本身不附")
	_, s = x.work("W1")
	eq(t, s, "-", "有 self_review")

	// 未过之后的交接没写 rework。
	x = newLineEnv(t)
	h1, _ = x.work("W1")
	r1, _ = x.ask("A1", h1)
	x.verdict("A1", r1, "fail")
	h2, s := x.work("W1")
	eq(t, s, "-", "分不清是不是修复")
	eq(t, x.answer("W1", h2, "DONE", ""), "-", "回报通知同样不给")

	// 台账有坏行：照常投递。
	x = newLineEnv(t)
	h1, _ = x.work("W1")
	ledger := filepath.Join(mustLoad(t, x.id).TaskDir, x.task, ledgerName)
	f, err := os.OpenFile(ledger, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("{broken\n")
	f.Close()
	eq(t, x.answer("W1", h1, "DONE", ""), "-", "台账坏行")
}

func TestStatusLineResendAndBusy(t *testing.T) {
	x := newLineEnv(t)
	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	_, out := x.send("O1", "W1", "正文\n", "--reply", "async", "--set", "handoff=h1")
	has(t, out, "delivery=NOT_SENT", "忙")
	eq(t, statusOf(t, out), "-", "未送达不附")
	h1 := x.task + "/O1-000"
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	out = x.e.mustRun("send", "--team", x.id, "--from", "O1", "--resend", h1)
	eq(t, statusOf(t, out), "-", "补投不附")
	x.version[h1] = "h1"

	// 回报经补投送到 Owner 时仍带状态行，发补投命令一方的输出里没有。
	t.Setenv("FAKE_WORKING_SUFFIX", "_design")
	_, out = x.send("W1", "O1", "正文\n", "--responds-to", h1, "--status", "DONE", "--set", "handoff=h1")
	has(t, out, "delivery=NOT_SENT", "Owner 忙")
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	out = x.e.mustRun("send", "--team", x.id, "--from", "W1", "--resend", x.task+"/W1-000")
	eq(t, statusOf(t, out), "-", "补投命令的输出不附")
	eq(t, statusOf(t, x.e.lastPrompt(x.id+"_design")), "首次实施/0/未开始", "投给 Owner 的 prompt 带状态行")
}

func TestStatusLineOldRules(t *testing.T) {
	e := newEnv(t)
	// 用不含 rework 的旧规则建组。
	root := t.TempDir()
	if err := os.CopyFS(filepath.Join(root, "prompts"), os.DirFS(filepath.Join(e.repoRoot, "prompts"))); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"zh", "en"} {
		p := filepath.Join(root, "prompts", lang, "protocol.md")
		b, _ := os.ReadFile(p)
		has(t, string(b), "--set rework=", "当前规则启用状态行")
		os.WriteFile(p, []byte(strings.ReplaceAll(string(b), "--set rework=", "--set x=")), 0o644)
	}
	e.repoRoot = root
	e.config("normal")
	t.Setenv("NAKAMA_LANG", "zh")
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	body := filepath.Join(e.root, "b.md")
	os.WriteFile(body, []byte("正文\n"), 0o644)
	out := e.mustRun("send", "--team", id, "--from", "O1", "--task", "k", "--to", "W1", "--title", "x", "--file", body, "--reply", "async", "--set", "handoff=h1")
	eq(t, statusOf(t, out), "-", "旧编组不给状态行")
}

func TestStatusLineEnglish(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	t.Setenv("NAKAMA_LANG", "en")
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	t.Setenv("NAKAMA_LANG", "zh")
	body := filepath.Join(e.root, "b.md")
	os.WriteFile(body, []byte("body\n"), 0o644)
	out := e.mustRun("send", "--team", id, "--from", "O1", "--task", "k", "--to", "W1", "--title", "x", "--file", body, "--reply", "async", "--set", "handoff=h1")
	has(t, out, "Start your reply to the user with this line, replacing only each \"…\":\nFirst implementation｜Review: 0 failed in total, not started｜This round: …｜Next: …｜Needed from you: …\n", "英文规则给英文")
}

// 审查请求与回报的顺序按实际送达计。
func TestLedgerFactsDeliveryOrder(t *testing.T) {
	r := newReportEnv(t)
	r.add(r.row(0, "O1-000", "W1", "NOT_SENT", "reply=async", "handoff=h1"),
		r.row(1, "O1-001", "A1", "SENT", "reply=async", "reviews=~O1-000"),
		r.row(2, "O1-000", "W1", "SENT", "reply=async", "handoff=h1"),
		r.row(3, "A1-000", "O1", "SENT", "responds_to=~O1-001", "status=DONE"))
	for _, req := range []string{"O1-000", "O1-001"} {
		r.body(req, "x\n")
	}
	r.body("A1-000", "```nakama-evidence\n{\"id\":\"rv\",\"result\":\"pass\",\"check\":\"c\",\"env\":\"review\"}\n```\n")
	rows, _, _ := readOwnedLedger(filepath.Join(r.sub, ledgerName), "op")
	f, ok := ledgerFacts(r.sub, rows)
	eq(t, fmt.Sprint(f.review == reviewPending, ok), "true true", "交接在审查请求之后才送达：这次通过不覆盖它")

	rows = append(rows, *r.row(4, "O1-002", "W1", "UNKNOWN", "reply=async", "handoff=h2"))
	r.body("O1-002", "x\n")
	_, ok = ledgerFacts(r.sub, rows)
	eq(t, ok, false, "交接投递结果不明")

	// 正文读不到。
	os.Remove(filepath.Join(r.sub, "A1-000.md"))
	_, ok = ledgerFacts(r.sub, rows[:4])
	eq(t, ok, false, "正文缺失")
}

func TestOwnerReportHintIgnoresCrossAndOthers(t *testing.T) {
	a := &app{st: newStore()}
	for _, m := range []message{
		{From: "O1", To: "other:O1", Fields: map[string]string{"status": "DONE", "responds_to": "k/O1-000"}},
		{From: "W1", To: "A1", Fields: map[string]string{"status": "DONE", "responds_to": "k/O1-000"}},
		{From: "W1", To: "O1", Fields: map[string]string{"status": "CONTEXT_READY", "responds_to": "k/O1-000"}},
		{From: "W1", To: "O1", Fields: map[string]string{}},
	} {
		eq(t, a.ownerReportHint(nil, "", m), "", m.To)
	}
}

// openFds 数本进程里指向同一个文件的描述符。
func openFds(want syscall.Stat_t) (n int) {
	for fd := range 4096 {
		var st syscall.Stat_t
		if syscall.Fstat(fd, &st) == nil && st.Dev == want.Dev && st.Ino == want.Ino {
			n++
		}
	}
	return n
}

// 等输入门期间别的回报落账，状态行要按落账后的台账算。
func TestStatusLineComputedInsideInputGate(t *testing.T) {
	x := newLineEnv(t)
	h1, _ := x.work("W1")
	r1, _ := x.ask("A1", h1)
	tm := mustLoad(t, x.id)
	a := &app{st: newStore(), root: x.e.repoRoot, stdout: io.Discard, stderr: io.Discard}
	key, err := a.lockKey(*tm.role(ownerKey).Identity)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(ltRoot(), "input")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(dir, key+".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		x.report("W1", h1, "DONE", "正文\n")
	}()
	// 发送打开了输入门的锁文件，说明门前的步骤都已做完、正在等锁。
	var held syscall.Stat_t
	if err := syscall.Fstat(int(lock.Fd()), &held); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(2 * time.Minute); openFds(held) < 2; time.Sleep(10 * time.Millisecond) {
		select {
		case <-done:
			t.Fatal("发送没有在输入门上等待")
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("等不到发送进门")
		}
	}
	sub := filepath.Join(tm.TaskDir, x.task)
	rows, _, _ := readOwnedLedger(filepath.Join(sub, ledgerName), x.task)
	i := slices.IndexFunc(rows, func(m message) bool { return m.Req == r1 })
	answer := rows[i]
	answer.Req, answer.From, answer.To = x.task+"/A1-000", answer.To, answer.From
	answer.Fields = map[string]string{"status": "DONE", "responds_to": r1}
	answer.Delivery = "SENT"
	if err := os.WriteFile(filepath.Join(sub, "A1-000.md"), []byte(evidenceOf(x.ev("rv", "fail", "review"))), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.appendLedger(sub, answer); err != nil {
		t.Fatal(err)
	}
	syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	<-done
	eq(t, statusOf(t, x.e.lastPrompt(x.id+"_design")), "首次实施/1/未过", "门内现算")
}

func TestStatusLineUnknownReviewAnswer(t *testing.T) {
	x := newLineEnv(t)
	h1, _ := x.work("W1")
	r1, _ := x.ask("A1", h1)
	t.Setenv("FAKE_PROMPT_ERROR", "boom")
	_, out := x.send("A1", "O1", evidenceOf(x.ev("rv", "fail", "review")), "--responds-to", r1, "--status", "DONE")
	has(t, out, "delivery=UNKNOWN", "回报结果不明")
	t.Setenv("FAKE_PROMPT_ERROR", "")
	eq(t, x.answer("W1", h1, "DONE", ""), "-", "审查回报可能已经到了")
	x.e.mustRun("send", "--team", x.id, "--from", "A1", "--resend", x.task+"/A1-000")
	eq(t, statusOf(t, x.e.lastPrompt(x.id+"_design")), "首次实施/1/未过", "补投这条时不把自己先前的 UNKNOWN 行算进去")
}

// 较早的审查还没结束而较新的已有结论时不给状态行。
func TestStatusLineOlderReviewOpen(t *testing.T) {
	for _, c := range []struct {
		name, older, link, want string
	}{
		{"没有回报", "", "", "-"},
		{"受阻", "BLOCKED", "", "-"},
		{"受阻后被替代", "BLOCKED", "replaces", "首次实施/0/通过"},
		{"没有回报但被替代", "", "replaces", "首次实施/0/通过"},
		{"较早的已有结论", "DONE", "", "首次实施/0/通过"},
	} {
		x := newLineEnv(t)
		h1, _ := x.work("W1")
		r1, _ := x.ask("A1", h1)
		switch c.older {
		case "BLOCKED":
			x.answer("A1", r1, "BLOCKED", "")
		case "DONE":
			x.verdict("A1", r1, "pass")
		}
		h2, _ := x.work("W1")
		args := []string{"--reply", "async", "--set", "reviews=" + h2}
		if c.link != "" {
			args = append(args, "--set", c.link+"="+r1)
		}
		r2, _ := x.sent("O1", "A1", "正文\n", args...)
		eq(t, x.verdict("A1", r2, "pass"), c.want, c.name)
	}
}

// fixed 走到“W1 未过、返工、复审通过”，返回返工交接号。
func (x lineEnv) fixed() string {
	x.t.Helper()
	h1, _ := x.work("W1")
	r1, _ := x.ask("A1", h1)
	x.verdict("A1", r1, "fail")
	h2, _ := x.work("W1", "rework=1")
	r2, _ := x.ask("A1", h2)
	eq(x.t, x.verdict("A1", r2, "pass"), "第 1 次返工/1/通过", "复审通过")
	return h2
}

func TestStatusLineAppendAfterFixed(t *testing.T) {
	const want = "第 1 次返工/1/待审"
	x := newLineEnv(t)
	x.fixed()
	h3, s := x.work("W1")
	eq(t, s, want, "send 输出")
	eq(t, x.answer("W1", h3, "DONE", ""), want, "回报提示")
	t.Setenv("HERDR_PANE_ID", string(mustLoad(t, x.id).role("O1").Pane))
	has(t, x.e.mustRun("status", "--repo"), "任务 "+x.task+"：第 1 次返工；审查累计未过 1 次，当前待审", "status --repo")

	// 两轮未过：第二次复审只审返工 2。
	x = newLineEnv(t)
	h1, _ := x.work("W1")
	r1, _ := x.ask("A1", h1)
	x.verdict("A1", r1, "fail")
	h2, _ := x.work("W1", "rework=1")
	r2, _ := x.ask("A1", h2)
	x.verdict("A1", r2, "fail")
	h3, _ = x.work("W1", "rework=2")
	r3, _ := x.ask("A1", h3)
	eq(t, x.verdict("A1", r3, "pass"), "第 2 次返工/2/通过", "两轮复审")
	_, s = x.work("W1")
	eq(t, s, "第 2 次返工/2/待审", "两轮都处理完")
}

func TestStatusLineAppendStaysAmbiguous(t *testing.T) {
	// failed 返回一个 W1 已被判未过的环境。
	failed := func() (lineEnv, string) {
		x := newLineEnv(t)
		h1, _ := x.work("W1")
		r1, _ := x.ask("A1", h1)
		x.verdict("A1", r1, "fail")
		return x, h1
	}
	appended := func(x lineEnv, why string) {
		t.Helper()
		_, s := x.work("W1")
		eq(t, s, "-", why)
	}

	x, h1 := failed()
	r, _ := x.ask("A1", h1)
	eq(t, x.verdict("A1", r, "pass"), "-", "同一交接之后两个审查，原有门禁不给")
	appended(x, "未标记修复直接重审通过")

	x, _ = failed()
	x.work("W1", "rework=1")
	h3, _ := x.work("W2", "rework=1")
	r, _ = x.ask("A1", h3)
	x.verdict("A1", r, "pass")
	appended(x, "只审了别的切片")

	x, _ = failed()
	h2, _ := x.work("W2", "rework=1")
	r, _ = x.ask("A1", h2)
	x.verdict("A1", r, "pass")
	appended(x, "返工没发给被审的 Worker")

	x, _ = failed()
	h2, _ = x.work("W1", "rework=1")
	x.work("W2", "rework=1")
	r, _ = x.ask("A1", h2)
	x.verdict("A1", r, "pass")
	appended(x, "同批返工有一个没审")

	x, _ = failed()
	h2, _ = x.work("W1", "rework=1")
	r, _ = x.ask("A1", h2)
	eq(t, x.answer("A1", r, "BLOCKED", ""), "第 1 次返工/1/受阻", "复审受阻")
	appended(x, "复审 BLOCKED")

	x, _ = failed()
	h2, _ = x.work("W1", "rework=1")
	r, _ = x.ask("A1", h2)
	eq(t, x.verdict("A1", r, "blocked"), "第 1 次返工/1/受阻", "证据受阻")
	appended(x, "证据 blocked")

	x, _ = failed()
	h2, _ = x.work("W1", "rework=1")
	r, _ = x.ask("A1", h2)
	h3, s := x.work("W1")
	eq(t, s, "-", "复审还没结论")
	x.verdict("A1", r, "pass")
	eq(t, x.answer("W1", h3, "DONE", ""), "-", "通过晚于追加的交接，不追认")

	x, h1 = failed()
	r, _ = x.ask("A1", h1)
	x.work("W1", "rework=1")
	eq(t, x.verdict("A1", r, "pass"), "第 1 次返工/1/待审", "旧审查迟到")
	appended(x, "返工之前发起的审查不算复审")

	// refailed 返回返工 1 复审又未过的环境。
	refailed := func() lineEnv {
		x, _ := failed()
		h2, _ := x.work("W1", "rework=1")
		r, _ := x.ask("A1", h2)
		x.verdict("A1", r, "fail")
		return x
	}
	appended(refailed(), "复审未过后没有下一次返工")

	x = refailed()
	h3, _ = x.work("W1", "rework=2")
	x.ask("A1", h3)
	appended(x, "返工 2 还没审完")
}

// 送达前就发起的审查请求不算复审；没过的审查项只认结论之后发起、追加之前出结论的通过。
func TestReworkReviewedOrdering(t *testing.T) {
	last := map[string]ledgerMessage{"k/O1-000": {message: message{To: "W1"}}}
	fix := ledgerMessage{message: message{Req: "k/O1-002", To: "W1", Fields: map[string]string{"rework": "1"}}, deliveredFrom: 20}
	failed := reviewVerdict{sent: 5, answered: 10, failed: true, reviews: []string{"k/O1-000"}, items: map[reviewItem]bool{{id: "rv"}: false}}
	run := func(verdicts ...reviewVerdict) bool {
		return reworkReviewed(failed, 40, []ledgerMessage{fix}, verdicts, last)
	}
	again := func(sent, answered int, id string) reviewVerdict {
		return reviewVerdict{sent: sent, answered: answered, reviews: []string{fix.Req}, items: map[reviewItem]bool{{id: id}: true}}
	}
	eq(t, run(again(25, 30, "rv")), true, "复审通过")
	eq(t, run(again(15, 30, "rv")), false, "复审发起早于返工送达")
	other := again(25, 30, "other")
	eq(t, run(other), false, "没过的项没有通过记录")
	eq(t, run(other, again(8, 30, "rv")), false, "通过记录来自结论之前发起的审查")
	eq(t, run(other, again(25, 45, "rv")), false, "通过晚于追加交接")
	eq(t, run(other, again(12, 18, "rv")), true, "另一次审查里通过")
}

// indexed 发带审查项索引的交接；items 形如 "rv@仓库"。
func (x lineEnv) indexed(to string, repos []string, kv ...string) (string, string) {
	x.t.Helper()
	x.n++
	v := fmt.Sprintf("h%d", x.n)
	var lines []string
	for _, repo := range repos {
		lines = append(lines, fmt.Sprintf(`{"id":"rv","required":true,"via":"review","scope":{"repo":%q,"base":%q,"paths":"*"}}`, repo, x.base))
	}
	req, status := x.sent("O1", to, "```nakama-acceptance\n"+strings.Join(lines, "\n")+"\n```\n",
		append([]string{"--reply", "async", "--set", "handoff=" + v}, setArgs(kv)...)...)
	x.version[req] = v
	return req, status
}

func TestStatusLineItemsMatchByRepo(t *testing.T) {
	const given = "第 1 次返工/1/待审"
	// run 走到“按 first 的索引审查未过 → 按 second 的索引返工并复审通过 → 未标交接”。
	run := func(first, second func(lineEnv) []string) string {
		x := newLineEnv(t)
		h1, _ := x.indexed("W1", first(x))
		r1, _ := x.ask("A1", h1)
		x.judge(r1, "rv:fail")
		h2, _ := x.indexed("W1", second(x), "rework=1")
		r2, _ := x.ask("A1", h2)
		x.judge(r2, "rv:pass")
		_, s := x.work("W1")
		return s
	}
	r1 := func(x lineEnv) []string { return []string{x.repo} }
	r2 := func(x lineEnv) []string { return []string{x.repo2} }
	eq(t, run(r1, r2), "-", "通过的是另一个仓库的同名项")
	eq(t, run(r1, r1), given, "同一仓库的同一项通过")

	// 一次审查覆盖两个仓库的同名项。
	both := func() (lineEnv, string) {
		x := newLineEnv(t)
		h1, _ := x.indexed("W1", []string{x.repo})
		h2, _ := x.indexed("W2", []string{x.repo2})
		r, _ := x.ask("A1", h1+","+h2)
		x.judge(r, "rv:fail")
		return x, h1
	}
	again := func(x lineEnv, to, repo string) {
		h, _ := x.indexed(to, []string{repo}, "rework=1")
		r, _ := x.ask("A1", h)
		x.judge(r, "rv:pass")
	}
	x, _ := both()
	again(x, "W1", x.repo)
	_, s := x.work("W1")
	eq(t, s, "-", "只有一个仓库通过")
	x, _ = both()
	again(x, "W1", x.repo)
	again(x, "W2", x.repo2)
	_, s = x.work("W1")
	eq(t, s, given, "两个仓库都通过")

	// 一次审查同时覆盖两个仓库的通过，分不清通过的是哪个。
	x = newLineEnv(t)
	h1, _ := x.indexed("W1", []string{x.repo})
	r, _ := x.ask("A1", h1)
	x.judge(r, "rv:fail")
	h2, _ := x.indexed("W1", []string{x.repo}, "rework=1")
	h3, _ := x.indexed("W2", []string{x.repo2}, "rework=1")
	r, _ = x.ask("A1", h2+","+h3)
	x.judge(r, "rv:pass")
	_, s = x.work("W1")
	eq(t, s, "-", "仓库不明的通过不解除旧的未过")

	// 同仓同 id 由多个 Worker 共用。
	x = newLineEnv(t)
	h1, _ = x.indexed("W1", []string{x.repo})
	h2, _ = x.indexed("W2", []string{x.repo})
	r, _ = x.ask("A1", h1+","+h2)
	x.judge(r, "rv:fail")
	again(x, "W1", x.repo)
	_, s = x.work("W2")
	eq(t, s, given, "同仓同项")
}

// judge 发一份逐项结论的审查回报；items 形如 "rv1:fail"。
func (x lineEnv) judge(req string, items ...string) string {
	x.t.Helper()
	var lines []string
	for _, item := range items {
		id, result, _ := strings.Cut(item, ":")
		lines = append(lines, x.ev(id, result, "review"))
	}
	return x.answer("A1", req, "DONE", evidenceOf(lines...))
}

func TestStatusLineFailedItemsMustPass(t *testing.T) {
	// joint 是 W1、W2 联合审查的环境：返回两个交接号和审查请求号。
	joint := func() (lineEnv, string) {
		x := newLineEnv(t)
		h1, _ := x.work("W1")
		h2, _ := x.work("W2")
		r, _ := x.ask("A1", h1+","+h2)
		return x, r
	}
	// fix 给 worker 发返工交接并按 items 复审。
	fix := func(x lineEnv, worker string, items ...string) {
		h, _ := x.work(worker, "rework=1")
		r, _ := x.ask("A1", h)
		x.judge(r, items...)
	}
	appended := func(x lineEnv, to, want, why string) {
		t.Helper()
		_, s := x.work(to)
		eq(t, s, want, why)
	}
	const given = "第 1 次返工/1/待审"

	x, r := joint()
	x.judge(r, "rv1:fail", "rv2:pass")
	fix(x, "W2", "rv2:pass")
	appended(x, "W1", "-", "没过的是 W1 的项，只返工了 W2")

	x, r = joint()
	x.judge(r, "rv1:fail", "rv2:pass")
	fix(x, "W1", "rv1:pass")
	appended(x, "W1", given, "没过的项返工后通过")

	x, r = joint()
	x.judge(r, "final-review:fail")
	fix(x, "W1", "final-review:pass")
	appended(x, "W2", given, "共用一个审查项")

	// 同一 Worker 的两个交接各自未过。
	twice := func() (lineEnv, string) {
		x := newLineEnv(t)
		a, _ := x.work("W1")
		b, _ := x.work("W1")
		ra, _ := x.ask("A1", a)
		x.judge(ra, "a:fail")
		rb, _ := x.ask("A1", b)
		x.judge(rb, "b:fail")
		h, _ := x.work("W1", "rework=1")
		r, _ := x.ask("A1", h)
		return x, r
	}
	x, r = twice()
	x.judge(r, "b:pass")
	_, s := x.work("W1")
	eq(t, s, "-", "第一次没过的项没有通过记录")
	x, r = twice()
	x.judge(r, "a:pass", "b:pass")
	_, s = x.work("W1")
	eq(t, s, "第 1 次返工/2/待审", "两个项都通过")
}
