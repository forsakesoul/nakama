package main

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

func pbVarint(num, v uint64) []byte {
	return binary.AppendUvarint(binary.AppendUvarint(nil, num<<3), v)
}

func pbBytes(num uint64, parts ...[]byte) []byte {
	var body []byte
	for _, p := range parts {
		body = append(body, p...)
	}
	return append(binary.AppendUvarint(binary.AppendUvarint(nil, num<<3|2), uint64(len(body))), body...)
}

// agyStep 是一个步骤的 metadata：时间在字段 8，用量在字段 9（新输入 2、输出 3、缓存读 5）。
func agyStep(sec int, input, read, output uint64) []byte {
	at := pbBytes(8, pbVarint(1, uint64(reportBase.Add(time.Duration(sec)*time.Second).Unix())), pbVarint(2, 5))
	usage := pbBytes(9, pbVarint(2, input), pbVarint(3, output), pbVarint(5, read))
	// 字段 28.2 是同一份用量的副本，不能再计。
	return append(append(at, usage...), pbBytes(28, usage)...)
}

func sqlExec(t *testing.T, db string, sql ...string) {
	t.Helper()
	if out, err := exec.Command(sqliteBin, "-init", os.DevNull, "-batch", "-bail", db, strings.Join(sql, ";")).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
}

func agyRow(idx, status int, meta []byte) string {
	return fmt.Sprintf("INSERT INTO steps VALUES(%d, %d, X'%s')", idx, status, hex.EncodeToString(meta))
}

func agyFixture(t *testing.T) string {
	t.Helper()
	if _, err := os.Stat(sqliteBin); err != nil {
		t.Skip("没有 sqlite3")
	}
	db := filepath.Join(t.TempDir(), "c.db")
	gen := append(pbBytes(1, pbBytes(19, []byte("gemini-4-neon-h"))), pbBytes(2, binary.AppendUvarint(nil, 1))...)
	sqlExec(t, db, "PRAGMA journal_mode=WAL", "CREATE TABLE steps(idx INTEGER, status INTEGER, metadata BLOB)",
		"CREATE TABLE gen_metadata(idx INTEGER, data BLOB)",
		agyRow(0, 3, pbBytes(8, pbVarint(1, 1))), // 没有用量
		agyRow(1, 3, agyStep(1, 10, 100, 5)),
		agyRow(2, 3, agyStep(2, 20, 0, 7)),
		agyRow(3, 2, agyStep(3, 1000, 1000, 1000)),                                       // 未完成
		agyRow(4, 3, pbBytes(9, pbVarint(2, 9999))),                                      // 没有时间
		agyRow(5, 3, append(pbBytes(8, pbVarint(1, 1)), pbBytes(9, pbVarint(99, 1))...)), // 认不出
		fmt.Sprintf("INSERT INTO gen_metadata VALUES(0, X'%s')", hex.EncodeToString(gen)))
	return db
}

func agyTotals(p *parsedTranscript) string {
	r := p.usage(timeRange{reportBase, farFuture})
	var u tokenUsage
	for _, x := range r.usage.records {
		u.add(x.u)
	}
	return fmt.Sprintf("%d/%d/%d n=%d bad=%d", u.Input, u.CacheRead, u.Output, len(r.usage.records), r.bad)
}

func TestAgyUsage(t *testing.T) {
	db := agyFixture(t)
	c := newUsageCache()
	load := func() string {
		t.Helper()
		p, err := c.load(context.Background(), "agy", db)
		if err != nil {
			t.Fatal(err)
		}
		return agyTotals(p)
	}
	eq(t, load(), "30/100/12 n=2 bad=2", "只计已完成步骤的字段 9，缺时间与认不出的算缺口")
	p, _ := c.load(context.Background(), "agy", db)
	eq(t, p.claude[0].model, "gemini-4-neon-h", "模型名来自 gen_metadata")
	// 未完成的步骤完成后增量可见。
	sqlExec(t, db, "UPDATE steps SET status = 3 WHERE idx = 3")
	eq(t, load(), "1030/1100/1012 n=3 bad=2", "库变化后重读")

	busy := exec.Command(sqliteBin, "-init", os.DevNull, db)
	in, _ := busy.StdinPipe()
	out, _ := busy.StdoutPipe()
	if err := busy.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { in.Close(); busy.Wait() }()
	fmt.Fprintln(in, "PRAGMA locking_mode=EXCLUSIVE; BEGIN EXCLUSIVE; DELETE FROM steps WHERE idx = 1; SELECT 'held';")
	for buf := make([]byte, 64); ; {
		n, err := out.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(buf[:n]), "held") {
			break
		}
	}
	_, err := readAgy(context.Background(), db)
	eq(t, usageWhy(err), "db_busy", "锁忙时整批丢弃并给原因")
}

func TestAgyUsageFailures(t *testing.T) {
	db := agyFixture(t)
	_, err := parseAgyDump(db, []byte("s|1|00\n"))
	eq(t, usageWhy(err), "db_truncated", "没有末行哨兵")
	old := sqliteBin
	defer func() { sqliteBin = old }()
	sqliteBin = filepath.Join(t.TempDir(), "none")
	_, err = readAgy(context.Background(), db)
	eq(t, usageWhy(err), "no_sqlite", "没有 sqlite3")
}

func TestPiUsage(t *testing.T) {
	line := func(v map[string]any, sec int) string {
		v["timestamp"] = stamp(sec)
		b, _ := json.Marshal(v)
		return string(b)
	}
	usage := func(n int) map[string]any {
		return map[string]any{"input": n, "output": 2 * n, "reasoning": n, "cacheRead": 3 * n, "cacheWrite": 4 * n, "totalTokens": 999999}
	}
	assistant := line(map[string]any{"type": "message", "id": "a1", "message": map[string]any{"role": "assistant", "model": "claude-opus-5-6", "responseId": "resp-1", "usage": usage(1)}}, 1)
	rows := []string{
		assistant,
		line(map[string]any{"type": "usage", "id": "u1", "kind": "cache_warm", "model": "gpt-6-sol", "usage": usage(10)}, 2),
		line(map[string]any{"type": "message", "id": "t1", "message": map[string]any{"role": "toolResult", "usage": usage(100)}}, 3),
		line(map[string]any{"type": "compaction", "id": "c1", "tokensBefore": 5000, "usage": usage(1000)}, 4),
		line(map[string]any{"type": "branch_summary", "id": "b1", "fromHook": true, "usage": usage(10000)}, 5),
		line(map[string]any{"type": "message", "id": "x", "message": map[string]any{"role": "user"}}, 6),
	}
	dir := t.TempDir()
	// 分叉会话复制旧记录。
	writeLines(t, filepath.Join(dir, "a.jsonl"), rows...)
	writeLines(t, filepath.Join(dir, "fork.jsonl"), rows...)
	var used usageSet
	for _, f := range []string{"a.jsonl", "fork.jsonl"} {
		for _, r := range readUsage("pi", filepath.Join(dir, f), timeRange{reportBase, farFuture}).usage.records {
			used.add(*r)
		}
	}
	var u tokenUsage
	var models []string
	for _, r := range used.records {
		u.add(r.u)
		models = append(models, r.model)
	}
	eq(t, fmt.Sprintf("%d/%d/%d/%d", u.Input, u.CacheRead, u.CacheWrite, u.Output), "11111/33333/44444/22222", "五种来源各计一次")
	eq(t, strings.Join(models, ","), "claude-opus-5-6,gpt-6-sol,unknown,claude-opus-5-6,unknown", "模型")
}

func TestGeminiTierSuffixPrice(t *testing.T) {
	rate := 1.0
	book := priceBook{cache: &priceCache{Models: map[string]fetchedModel{"google/gemini-4-neon": {fetchedRate: fetchedRate{Input: &rate, Output: &rate}}}}}
	for _, name := range []string{"gemini-4-neon-h", "gemini-4-neon-medium", "gemini-4-neon"} {
		if got, _ := book.candidates(name); len(got) != 1 {
			t.Fatalf("%s 应按不带档位的型号取价：%v", name, got)
		}
	}
	if got, _ := book.candidates("gemini-4-neon-lite"); len(got) != 0 {
		t.Fatalf("别的型号不能套价：%v", got)
	}
}

func TestPanelUsageStaleForUsageOnlyFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	const uuid = "44444444-aaaa-bbbb-cccc-000000000001"
	db := filepath.Join(home, ".gemini", "antigravity-cli", "conversations", uuid+".db")
	p := &panel{globs: newGlobCache()}
	id := &Ident{Kind: "agy", Session: uuid}
	none := p.usageMark(id, "")
	writeFile(t, db, []byte("a"))
	first := p.usageMark(id, "")
	writeFile(t, db+"-wal", []byte("b"))
	if none == first || first == p.usageMark(id, "") {
		t.Fatal("新出现的库与 -wal 都应让指纹变化")
	}
	main := filepath.Join(home, "s.jsonl")
	writeFile(t, main, []byte("a"))
	claude := &Ident{Kind: "claude", Session: "s"}
	before := p.usageMark(claude, main)
	writeFile(t, filepath.Join(home, "s", "subagents", "agent.jsonl"), []byte("x"))
	if before == p.usageMark(claude, main) {
		t.Fatal("新增子代理记录应让指纹变化")
	}
}

func (e *attEnv) total() TeamUsage {
	e.t.Helper()
	a := usageApp()
	rt := ""
	for _, name := range runtimeNames {
		if a.st.sub(name).exists(e.id) {
			rt = name
		}
	}
	reader := newUsageReader(a)
	var got [2]TeamUsage
	for i := range got {
		s, err := reader.Snapshot(context.Background(), []UsageInput{{Runtime: rt, TeamID: e.id}}, reportBase.Add(time.Hour))
		if err != nil {
			e.t.Fatal(err)
		}
		got[i] = s.Teams[0]
	}
	eq(e.t, fmt.Sprint(got[1].Tokens, deref2(got[1].CostUSD)), fmt.Sprint(got[0].Tokens, deref2(got[0].CostUSD)), "缓存结果一致")
	return got[0]
}

func (e *attEnv) totalOf(keys ...string) string {
	e.t.Helper()
	team := e.total()
	var out []string
	for _, k := range keys {
		for _, m := range team.Members {
			if m.Key != k {
				continue
			}
			s := k + "=null"
			if m.Tokens != nil {
				s = fmt.Sprintf("%s=%d", k, m.Tokens.Input)
			}
			out = append(out, s)
		}
	}
	return strings.Join(out, " ")
}

func TestUsageTeamTotalSurvivesCleaning(t *testing.T) {
	e := sequential(t)
	e.stateSet(func(m map[string]any) {
		rexRole(m, "O1")["identity"].(map[string]any)["session"] = attO
		rexRole(m, "W1")["identity"].(map[string]any)["session"] = att1
	})
	// 任务结束之后的用量也算进累计。
	e.used(att1, 50, 1, 150, 2, 300, 4, 350, 8, 400, 16, 500, 32)
	check := func(rounds int) {
		t.Helper()
		eq(t, e.totalOf("O1", "W1"), "O1=3100 W1=63", "累计")
		eq(t, *e.total().Handoffs.N, rounds, "交接")
	}
	check(2)
	e.clean("a")
	check(2)
	e.clean("b")
	check(2)
}

func TestUsageTeamTotalUnused(t *testing.T) {
	e := newAttEnv(t)
	team := e.total()
	eq(t, team.Scope, "team", "标明累计")
	eq(t, *team.Handoffs.N, 0, "没交接过")
	if team.Tokens == nil || *team.Tokens != (tokenUsage{}) || team.LowerBound {
		t.Fatalf("没用过应显示 0：%+v", team)
	}
}

// 两位 Worker 并行、一轮进行中：忙碌时间取并集，各段条数与用量相加等于合计。
func TestTaskTiming(t *testing.T) {
	e := newAttEnv(t)
	e.send("a", 100, 1, "W1", att1)
	e.send("a", 200, 2, "W2", att2)
	e.done("a", 400, 2, "W2", att2)
	e.done("a", 500, 1, "W1", att1)
	e.send("a", 600, 3, "W1", att1)
	// 一次也没送到的交接：不算一轮，也不算组内消息。
	e.put("a", message{At: attTime(650), Req: "a/O1-004", From: "O1", To: "W2", Title: "交接", Delivery: "NOT_SENT",
		Fields: map[string]string{"reply": "async", "handoff": "h4"}, Sender: ident("claude", attO), Target: ident("claude", att2)})
	e.used(attO, 50, 1, 150, 2, 300, 4, 450, 8, 700, 16)
	e.used(att1, 150, 32, 450, 64, 700, 128)
	e.used(att2, 250, 256)
	v := e.summary("a")
	x := v.Timing
	if x == nil {
		t.Fatal("没有 timing")
	}
	eq(t, x.Running && x.Working, true, "第三轮进行中")
	asOf, _ := time.Parse(time.RFC3339, x.AsOf)
	open := seconds(reportBase.Add(600*time.Second), asOf)
	eq(t, *x.Total, seconds(reportBase.Add(100*time.Second), asOf), "进行中算到现在")
	eq(t, *x.Busy, 400+open, "并行的时间只算一次，空档不算")
	eq(t, len(x.Rounds), v.Handoffs.Rounds, "每次派活一轮")
	eq(t, fmt.Sprint(*x.Rounds[0].Seconds, *x.Rounds[1].Seconds, *x.Rounds[2].Seconds == open, x.Rounds[2].Running), "400 200 true true", "各轮用时")
	eq(t, len(x.Rounds), 3, "没送达的交接不算一轮")
	eq(t, *x.Design.Seconds, int64(0), "第一条记录就是交接")

	var in, team int64
	var tokens tokenUsage
	rows := append([]RoundStat{*x.Design}, x.Rounds...)
	if x.Unattributed != nil {
		rows = append(rows, *x.Unattributed)
	}
	for _, r := range rows {
		team += int64(*r.Team.N)
		if r.Tokens != nil {
			tokens.add(*r.Tokens)
		}
	}
	for _, m := range v.Members {
		if m.Tokens != nil {
			in += m.Tokens.Input
		}
	}
	eq(t, team, int64(*x.Team.N), "组内条数相加等于合计")
	eq(t, *x.Team.N, 5, "三次交接两次回报")
	eq(t, tokens.Input, in, "各段 token 相加等于合计")
	m := v.member(t, "W2")
	eq(t, *m.Busy, int64(200), "成员用时")

	// 用户发一条只加“你”，成员送达一条只加“组内”。
	counts := func() (int, int) {
		x := e.summary("a").Timing
		return *x.You.N, *x.Team.N
	}
	you, inside := counts()
	e.claude(att2, claudeRow(250, "2-0", "claude-opus-5-6", 256, 0, 0, 0, ""), said(260, "u1"))
	y, i := counts()
	eq(t, fmt.Sprint(y-you, i-inside), "1 0", "用户发一条")
	e.done("a", 700, 3, "W1", att1)
	y2, i2 := counts()
	eq(t, fmt.Sprint(y2-y, i2-i), "0 1", "成员送达一条")
}

func sqlOpen(t *testing.T, db string) (run func(string), stop func()) {
	t.Helper()
	cmd := exec.Command(sqliteBin, "-init", os.DevNull, db)
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	run = func(sql string) {
		t.Helper()
		fmt.Fprintln(in, sql+"; SELECT 'done';")
		var seen string
		for buf := make([]byte, 256); !strings.Contains(seen, "done"); {
			n, err := out.Read(buf)
			if err != nil {
				t.Fatal(err)
			}
			seen += string(buf[:n])
		}
	}
	return run, func() { in.Close(); cmd.Wait() }
}

func dirNames(t *testing.T, dir string) string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return strings.Join(out, " ")
}

// agy 退出后 -wal、-shm 都没了：仍要读得到，且目录里不多文件。
func TestAgyUsageExitedSession(t *testing.T) {
	src := agyFixture(t)
	dir := filepath.Join(t.TempDir(), "a b?c#d%20e")
	os.MkdirAll(dir, 0o700)
	db := filepath.Join(dir, "c.db")
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, db, b)
	sqlExec(t, db, "PRAGMA wal_checkpoint(TRUNCATE)")
	os.Remove(db + "-wal")
	os.Remove(db + "-shm")
	p, err := readAgy(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, agyTotals(p), "30/100/12 n=2 bad=2", "退出的会话")
	eq(t, dirNames(t, dir), "c.db", "不在 agy 目录里建文件")

	// 读的过程中库被重新打开并写入：整批丢弃，保留上次读到的数。
	c := newUsageCache()
	if _, err := c.load(context.Background(), "agy", db); err != nil {
		t.Fatal(err)
	}
	sqlExec(t, db, "UPDATE steps SET status = 3 WHERE idx = 3")
	os.Remove(db + "-wal")
	os.Remove(db + "-shm")
	old := agyRan
	defer func() { agyRan = old }()
	agyRan = func(path string) { sqlExec(t, path, agyRow(7, 3, agyStep(7, 1, 1, 1))) }
	p, err = c.load(context.Background(), "agy", db)
	eq(t, usageWhy(err), "db_changing", "读时被改写")
	eq(t, agyTotals(p), "30/100/12 n=2 bad=2", "沿用上次的数")
}

func TestAgyUsageWalOnlyAndOpen(t *testing.T) {
	db := agyFixture(t)
	run, stop := sqlOpen(t, db)
	defer stop()
	run(agyRow(8, 3, agyStep(8, 1, 1, 1)))
	p, err := readAgy(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, agyTotals(p), "31/101/13 n=3 bad=2", "库开着时读得到 -wal 里的新数据")
	// 只剩 -wal：不能走 immutable，否则漏掉没并入库的部分。
	copyDir := t.TempDir()
	left := filepath.Join(copyDir, "c.db")
	for _, suffix := range []string{"", "-wal"} {
		b, err := os.ReadFile(db + suffix)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, left+suffix, b)
	}
	eq(t, agyIdle(left), false, "只剩 -wal 不算空闲")
	p, err = readAgy(context.Background(), left)
	if err == nil {
		eq(t, agyTotals(p), "31/101/13 n=3 bad=2", "读到的必须含 -wal")
	} else {
		eq(t, usageWhy(err), "db_wal_only", "读不了要写原因")
	}
	t.Log("只剩 -wal：", err, "目录", dirNames(t, copyDir))
}

func TestAgyUsagePanelThrottle(t *testing.T) {
	db := agyFixture(t)
	_, stop := sqlOpen(t, db)
	stopped := false
	defer func() {
		if !stopped {
			stop()
		}
	}()
	runs := 0
	old, oldNow := agyRan, panelNow
	defer func() { agyRan, panelNow = old, oldNow }()
	agyRan = func(string) { runs++ }
	now := time.Now()
	panelNow = func() time.Time { return now }
	c := newUsageCache()
	c.agyEvery = agyPanelEvery
	load := func() {
		t.Helper()
		if _, err := c.load(context.Background(), "agy", db); err != nil {
			t.Fatal(err)
		}
	}
	load()
	load()
	eq(t, runs, 1, "没变不重读")
	sqlExec(t, db, "UPDATE steps SET status = 3 WHERE idx = 3")
	now = now.Add(time.Minute)
	load()
	eq(t, fmt.Sprint(runs, " ", c.deferred.Load()), "1 true", "5 分钟内推迟")
	now = now.Add(agyPanelEvery)
	load()
	eq(t, runs, 2, "到时重读")
	sqlExec(t, db, "UPDATE steps SET status = 3 WHERE idx = 2")
	stop()
	stopped = true
	// agy 退出时删掉 -wal、-shm；macOS 的 sqlite3 命令行会留着，这里手动删。
	sqlExec(t, db, "PRAGMA wal_checkpoint(TRUNCATE)")
	os.Remove(db + "-wal")
	os.Remove(db + "-shm")
	load()
	eq(t, runs, 3, "会话退出后马上补读")
}

// 超过读缓冲的行分块扫描：跳过与整行读入的结果一致，标记跨块也认得。
func TestUsageLongLinesMatchFullRead(t *testing.T) {
	pad := func(n int) string { return strings.Repeat("x", n) }
	var lines []string
	// 让标记落在 64KB 分块边界附近的各个位置。
	for i, shift := range []int{-12, -6, -3, 0, 3} {
		row := claudeRow(i+1, fmt.Sprintf("m%d", i), "claude-opus-5-6", 1<<i, 0, 0, 0, "")
		lines = append(lines, `{"pad":"`+pad(1<<16+shift-30)+`",`+strings.TrimPrefix(row, "{"))
	}
	lines = append(lines,
		`{"type":"user","toolUseResult":{"x":"`+pad(200_000)+`"}}`,
		`{"type":"api-request-blob","x":"`+pad(200_000)+`"}`,
		`{"type":"api-request-blob","x":"`+pad(200_000),
		// 长的用户消息与排队消息要解析。
		`{"type":"user","uuid":"u1","timestamp":"`+stamp(6)+`","message":{"role":"user","content":"`+pad(100_000)+`"}}`,
		`{"type":"attachment","uuid":"u2","timestamp":"`+stamp(7)+`","attachment":{"type":"queued_command","commandMode":"prompt","prompt":"`+pad(100_000)+`","origin":{"kind":"human"}}}`,
		// 写到一半的请求存档后面接着下一行：带用量标记的照常解析，记坏行。长短两种。
		`{"type":"api-request-blob","x":"`+pad(200_000)+claudeRow(8, "lost", "claude-opus-5-6", 1000, 0, 0, 0, ""),
		`{"type":"api-request-blob","x":"y`+claudeRow(8, "lost2", "claude-opus-5-6", 1000, 0, 0, 0, ""),
		claudeRow(9, "last", "claude-opus-5-6", 100, 0, 0, 0, ""))
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeLines(t, path, lines...)
	all := timeRange{reportBase, farFuture}
	total := func(p *parsedTranscript) string {
		r := p.usage(all)
		var u tokenUsage
		for _, x := range r.usage.records {
			u.add(x.u)
		}
		return fmt.Sprintf("input=%d n=%d bad=%d talks=%d badTalks=%d", u.Input, len(r.usage.records), r.bad, len(p.said(all)), p.badTalks)
	}
	cache := newUsageCache()
	check := func(want string) {
		t.Helper()
		whole := &parsedTranscript{kind: "claude", path: path, wantTalks: true}
		if err := eachLine(path, whole.feed); err != nil {
			t.Fatal(err)
		}
		p, err := cache.load(context.Background(), "claude", path)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, total(p), total(whole), "与整行读入一致")
		eq(t, total(p), want, "用量、坏行与对话")
	}
	check("input=131 n=6 bad=2 talks=2 badTalks=0")
	// 跳过长行后续读位置要准：再追加一个长的跳过行和一条记录。
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(f, `{"type":"user","toolUseResult":{"x":"`+pad(100_000)+`"}}`)
	check("input=131 n=6 bad=2 talks=2 badTalks=0")
	fmt.Fprintln(f, claudeRow(10, "more", "claude-opus-5-6", 200, 0, 0, 0, ""))
	f.Close()
	check("input=331 n=7 bad=2 talks=2 badTalks=0")
}

// 汇总期间调低 GOGC，结束后还原。
func TestUsageSnapshotRestoresGC(t *testing.T) {
	e := sequential(t)
	old := debug.SetGCPercent(137)
	defer debug.SetGCPercent(old)
	e.total()
	eq(t, debug.SetGCPercent(137), 137, "GOGC 还原")
}

// 小结没有时间数据时，总耗时与每轮用时仍要写出“不可用”。
func TestReportWithoutTiming(t *testing.T) {
	var out strings.Builder
	a := &app{stdout: &out, stderr: &out, st: newStore()}
	a.printReport(&taskSummary{Handoffs: reportHandoffs{Rounds: 1, Items: []reportHandoff{{Req: "a/O1-001", To: "W1"}}}})
	has(t, out.String(), fmt.Sprintf(L("总耗时 %s，其中有成员在做的时间 %s"), L("不可用"), L("不可用")), "总耗时行")
	has(t, out.String(), fmt.Sprintf(L("用时 %s，"), L("不可用")), "本轮用时")
}

// 目录索引找 Pi 会话与整库查找结果一致，新建的文件下一次就能看到。
func TestUsagePiSessionIndex(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", root)
	x := newSessionIndex()
	id := Ident{Kind: "pi", Session: "abc"}
	check := func() {
		t.Helper()
		x.next()
		got, ok := x.files(id)
		want, wok := sessionFiles(id)
		eq(t, fmt.Sprint(got, ok), fmt.Sprint(want, wok), "与直接查找一致")
	}
	check()
	for i, dir := range []string{"p1", "p2"} {
		os.MkdirAll(filepath.Join(root, "sessions", dir), 0o700)
		writeFile(t, filepath.Join(root, "sessions", dir, "1_other.jsonl"), []byte("{}"))
		if i == 0 {
			writeFile(t, filepath.Join(root, "sessions", dir, "1_abc.jsonl"), []byte("{}"))
		}
		check()
	}
	writeFile(t, filepath.Join(root, "sessions", "p2", "2_abc.jsonl"), []byte("{}"))
	check()
}

// 末次 Stat 出错不能当作没变短。
func TestShrunkStatError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	writeFile(t, path, []byte("{}\n"))
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := f.Stat()
	eq(t, shrunk(f, info), nil, "没变")
	os.Truncate(path, 0)
	eq(t, shrunk(f, info), errRewritten, "变短")
	f.Close()
	eq(t, shrunk(f, info) != nil, true, "读不到大小")
}

// 一次读不成的结果不缓存：同一个读取器下次能读回正常数字。
func TestUsageRecoversAfterReadFailure(t *testing.T) {
	e := newAttEnv(t)
	e.send("a", 100, 1, "W1", att1)
	e.used(att1, 150, 32)
	e.done("a", 500, 1, "W1", att1)
	a := usageApp()
	rt := ""
	for _, name := range runtimeNames {
		if a.st.sub(name).exists(e.id) {
			rt = name
		}
	}
	files, _ := sessionFiles(Ident{Kind: "claude", Session: att1})
	eq(t, len(files), 1, "记录文件")
	for _, task := range []string{"a", ""} {
		reader := newUsageReader(a)
		read := func() string {
			t.Helper()
			s, err := reader.Snapshot(context.Background(), []UsageInput{{Runtime: rt, TeamID: e.id, TaskID: task}}, reportBase.Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			if s.Teams[0].Tokens == nil {
				return "—"
			}
			return fmt.Sprint(s.Teams[0].Tokens.Input, " ", s.Teams[0].LowerBound)
		}
		want := newUsageReader(a)
		os.Chmod(files[0], 0)
		failed := read()
		os.Chmod(files[0], 0o600)
		again := read()
		reader = want
		clean := read()
		eq(t, failed != clean, true, "任务 "+task+" 失败时："+failed)
		eq(t, again, clean, "任务 "+task+" 恢复")
		has(t, clean, "32 ", "数字")
	}
}

// 读不成时请面板稍后再算，内容没变最多 5 次；内容变了重新计数。
func TestUsageReadFailureRetries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	writeFile(t, path, []byte("{}\n"))
	c := newUsageCache()
	read := func() string {
		c.begin()
		_, err := c.load(context.Background(), "claude", path)
		return fmt.Sprint(err != nil, c.deferred.Load())
	}
	os.Chmod(path, 0)
	var got []string
	for range 7 {
		got = append(got, read())
	}
	eq(t, strings.Join(got, ","), "true true,true true,true true,true true,true false,true false,true false", "连续失败")
	os.Chmod(path, 0o600)
	os.WriteFile(path, []byte("{}\n{}\n"), 0o600)
	os.Chmod(path, 0)
	eq(t, read(), "true true", "内容变了重新计数")
	os.Chmod(path, 0o600)
	eq(t, read(), "false false", "恢复")
}

// 一次汇总会读同一个记录好几遍：真实 Snapshot 下仍按汇总次数计重试。
func TestUsageRetriesCountPerSnapshot(t *testing.T) {
	e := newAttEnv(t)
	e.send("a", 100, 1, "W1", att1)
	e.used(att1, 150, 32)
	a := usageApp()
	rt := ""
	for _, name := range runtimeNames {
		if a.st.sub(name).exists(e.id) {
			rt = name
		}
	}
	files, _ := sessionFiles(Ident{Kind: "claude", Session: att1})
	eq(t, len(files), 1, "记录文件")
	os.Chmod(files[0], 0)
	defer os.Chmod(files[0], 0o600)
	reader := newUsageReader(a)
	var got []string
	for range 6 {
		inputs := []UsageInput{{Runtime: rt, TeamID: e.id, TaskID: "a"}, {Runtime: rt, TeamID: e.id}}
		if _, err := reader.Snapshot(context.Background(), inputs, reportBase.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprint(reader.cache.deferred.Load()))
	}
	eq(t, strings.Join(got, ","), "true,true,true,true,false,false", "按汇总次数")
}

// agy 读失败走同一个重试；库或 -wal 变了、读成功过，都从头计。
func TestAgyReadFailureRetries(t *testing.T) {
	db := agyFixture(t)
	run, stop := sqlOpen(t, db)
	defer stop()
	bin := sqliteBin
	defer func() { sqliteBin = bin }()
	broken := filepath.Join(t.TempDir(), "none")
	c := newUsageCache()
	read := func() string {
		c.begin()
		c.load(context.Background(), "agy", db)
		c.load(context.Background(), "agy", db)
		return fmt.Sprint(c.deferred.Load())
	}
	sqliteBin = broken
	var got []string
	for range 6 {
		got = append(got, read())
	}
	eq(t, strings.Join(got, ","), "true,true,true,true,false,false", "连续失败")
	run(agyRow(7, 3, agyStep(7, 1, 1, 1)))
	eq(t, read(), "true", "只有 -wal 变了也重新计数")
	sqliteBin = bin
	run(agyRow(8, 3, agyStep(8, 1, 1, 1)))
	eq(t, read(), "false", "恢复")
	sqliteBin = broken
	run(agyRow(9, 3, agyStep(9, 1, 1, 1)))
	eq(t, read(), "true", "读成功后从头计")
}
