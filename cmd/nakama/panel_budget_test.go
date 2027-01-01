package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 面板的定期采集用查找缓存；投递与登记不带缓存，每次完整查找。
func TestPaneDeliveryGlobCacheOnlyForPanel(t *testing.T) {
	u := unsureSetup(t)
	team := mustLoad(t, u.id)
	rows := readLedger(filepath.Join(team.TaskDir, "op"))
	plain, cached := u.spawnApp(&[][]string{}), u.spawnApp(&[][]string{})
	cached.globs = newGlobCache()
	first := cached.paneDelivery(team, rows, "op/O1-000")
	eq(t, plain.paneDelivery(team, rows, "op/O1-000"), first, "只有一份记录时两边一样")
	looks := cached.globs.looks
	eq(t, looks > 0, true, "经过缓存")
	cached.paneDelivery(team, rows, "op/O1-000")
	eq(t, cached.globs.looks, looks, "第二次不再查找")

	// 同一会话又出现一份记录：完整查找认不出唯一一份。
	copyDir := filepath.Join(filepath.Dir(filepath.Dir(u.record)), "another")
	if err := os.MkdirAll(copyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(copyDir, filepath.Base(u.record)), []byte("{}\n"))
	eq(t, plain.paneDelivery(team, rows, "op/O1-000"), submitUnsure, "动作路径完整查找")
	eq(t, plain.globs == nil, true, "动作路径不带缓存")
	eq(t, cached.paneDelivery(team, rows, "op/O1-000"), first, "一分钟内沿用查到的结果")
	real := panelNow
	swap(t, &panelNow, func() time.Time { return real().Add(globRetry + time.Second) })
	eq(t, cached.paneDelivery(team, rows, "op/O1-000"), submitUnsure, "过了一分钟面板也认出第二份")
}

// 用量索引与面板台账缓存不各存一份解析结果。
func TestUsageLedgerSharesPanelCache(t *testing.T) {
	sub := filepath.Join(t.TempDir(), "op")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(sub, ledgerName)
	good := `{"req":"op/O1-000","from":"O1","to":"W1"}` + "\n"
	same := func(x *sessionIndex, why string) {
		t.Helper()
		rows, diags, bad := x.ledger(path, "op")
		wantRows, wantDiags, wantBad := readOwnedLedger(path, "op")
		eq(t, len(rows), len(wantRows), why+"：行数")
		eq(t, len(diags), len(wantDiags), why+"：提示")
		eq(t, bad, wantBad, why)
	}
	c := useLedgerCache(t)
	x := newSessionIndex()
	writeFile(t, path, []byte(good))
	same(x, "缓存里还没有")
	eq(t, len(c.m), 0, "不往缓存里装")
	eq(t, len(x.ledgers), 1, "自己存")
	cached, _ := c.read(path)
	shared, _, _ := x.ledger(path, "op")
	eq(t, &shared[0] == &cached[0], true, "同一份")
	eq(t, len(x.ledgers), 0, "自己那份丢掉")
	for why, extra := range map[string]string{"坏行": "{\n", "别的任务的行": `{"req":"other/O1-000","from":"O1"}` + "\n"} {
		writeFile(t, path, []byte(good+extra))
		same(x, why)
		eq(t, len(x.ledgers), 1, why+"：照原样解析")
	}
}

// 面板对没变的会话登记不再读；改写过的下一次重读；不带缓存的动作路径每次读盘。
func TestSessionRecordCacheOnlyForPanel(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	if err := os.MkdirAll(filepath.Join(dir, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(dir, "sessions", "2.json")
	job := func(session string) {
		writeFile(t, record, []byte(`{"pid":2,"sessionId":"`+session+`","kind":"bg","jobId":"j"}`))
	}
	writeFile(t, filepath.Join(dir, "sessions", "1.json"), []byte(`{"pid":1,"sessionId":"s","kind":"interactive","parkedJobId":"j"}`))
	job("bg-a")
	at := time.Unix(1_700_000_000, 0)
	touch := func(at time.Time) {
		if err := os.Chtimes(record, at, at); err != nil {
			t.Fatal(err)
		}
	}
	touch(at)
	panel := newGlobCache()
	look := func(c *globCache) string {
		bg, _ := c.bgSession("s")
		return bg
	}
	eq(t, look(panel), "bg-a", "首次读盘")
	eq(t, look(nil), "bg-a", "动作路径首次读盘")
	job("bg-b") // 大小、时间、文件都和刚才一样
	touch(at)
	eq(t, look(panel), "bg-a", "面板不重读没变的登记")
	eq(t, look(nil), "bg-b", "动作路径读到新值")
	touch(at.Add(time.Second))
	eq(t, look(panel), "bg-b", "改过时间后重读")
	writeFile(t, record, []byte("{"))
	eq(t, look(panel), "", "读不出时整体回退")
	job("bg-c")
	eq(t, look(panel), "bg-c", "恢复后重读")
}

// 缓冲复用后，先解析出的结果不受后一份记录影响；筛掉的行不改变读数。
func TestTailParsingReusesBuffer(t *testing.T) {
	dir := t.TempDir()
	record := func(name, model, req string, used int) string {
		path := filepath.Join(dir, name)
		writeFile(t, path, []byte(strings.Join([]string{
			`{"type":"user","message":{"role":"user","content":"无关内容"}}`,
			fmt.Sprintf(`{"type":"user","timestamp":"2026-01-02T03:04:05Z","message":{"role":"user","content":"[O1-000｜x]\ntask=t v req=%s from=O1 to=W1\nfile=/tmp/%s.md"}}`, req, name),
			fmt.Sprintf(`{"type":"assistant","message":{"model":"%s","usage":{"input_tokens":%d}}}`, model, used),
			`{"type":"assistant","message":{"model":"m","content":"没有用量"}}`,
		}, "\n")+"\n"))
		return path
	}
	one, two := record("one", "model-one", "t/O1-111", 111), record("two", "model-two", "t/O1-222", 222)
	read := func(path string) (ctxReading, []promptEvent) {
		c, _, err := (&tailCache[ctxReading]{}).get(path, path, parseClaudeCtx)
		if err != nil {
			t.Fatal(err)
		}
		recordParsed = &tailCache[[]promptEvent]{}
		return c, recordEvents(path)
	}
	t.Cleanup(func() { recordParsed = &tailCache[[]promptEvent]{} })
	c, events := read(one)
	read(two)
	eq(t, c.used, 111, "前一份读数")
	eq(t, c.model, "model-one", "前一份型号")
	eq(t, len(events), 1, "认出提交事件")
	eq(t, events[0].head.req+" "+events[0].head.file, "t/O1-111 /tmp/one.md", "前一份事件")
}

func TestPanelCostShowsBusyTime(t *testing.T) {
	p := &panel{}
	p.spent("local", 1500*time.Microsecond)
	p.spent("local", 2*time.Millisecond)
	p.spent("full", time.Second)
	has(t, p.takeStats(), "busy_ms=local:3,usage:0,full:1000,probe:0", "各类耗时")
	has(t, p.takeStats(), "busy_ms=local:0,usage:0,full:0,probe:0", "写出后清零")
	timed("usage", time.Now().Add(-time.Second), func(*panel) {})(p)
	eq(t, p.stats["busy_usage"] >= 1_000_000, true, "后台耗时随结果带回")
}

// 带转义的合法记录不能被按字面筛掉：旧读数后的压缩、拒绝后的接收。
func TestTailParsingKeepsEscapedLines(t *testing.T) {
	for name, c := range map[string]struct {
		parse func([]byte) ctxReading
		lines []string
	}{
		"claude 压缩类型带转义": {parseClaudeCtx, []string{
			`{"type":"assistant","message":{"model":"m","usage":{"input_tokens":5}}}`,
			`{"type":"system","subtype":"compact_bound\u0061ry"}`}},
		"claude 行类型带转义": {parseClaudeCtx, []string{
			`{"type":"assistant","message":{"model":"m","usage":{"input_tokens":5}}}`,
			`{"type":"syst\u0065m","subtype":"compact_boundary"}`}},
		"codex": {parseCodexCtx, []string{
			`{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":5}}}}`,
			`{"type":"compac\u0074ed"}`}},
	} {
		got := c.parse([]byte(strings.Join(c.lines, "\n")))
		eq(t, got.why, "after_compaction", name)
	}
	// 旧结构体按大小写不敏感解出用量。
	eq(t, parseClaudeCtx([]byte(`{"type":"assistant","message":{"Usage":{"input_tokens":7}}}`)).used, 7, "用量键大小写")

	prompt := func(typ, body, key string) string {
		head := "[O1-000｜x]\\ntask=t v " + key + "t/O1-000 from=O1 to=W1\\nfile=/tmp/a.md"
		if typ == "blocked" {
			return `{"type":"system","subtype":"informational","timestamp":"2026-01-02T03:04:05Z","content":"Original prompt: ` + head + `","promptSubmitEnding":{"ending":{"kind":"blocked_by_hook"},"promptKept":false}}` + body
		}
		return `{"type":"user","timestamp":"2026-01-02T03:05:05Z","message":{"role":"user","content":"` + head + `"}}` + body
	}
	path := filepath.Join(t.TempDir(), "r.jsonl")
	writeFile(t, path, []byte(prompt("blocked", "", "req=")+"\n"+prompt("user", "", `req\u003d`)+"\n"))
	events := recordEvents(path)
	eq(t, len(events), 2, "拒绝与接收都认得出")
	eq(t, events[0].blocked && !events[1].blocked, true, "顺序不变")
}
