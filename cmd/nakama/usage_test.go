package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readText(p transcriptRead) string {
	var b strings.Builder
	fmt.Fprintf(&b, "events=%d bad=%d est=%v\n", p.events, p.bad, p.estimated)
	for _, r := range p.usage.records {
		fmt.Fprintf(&b, "%+v\n", *r)
	}
	return b.String()
}

// 一段段追加（切在半行中间）、原地改写、截短、换文件之后，缓存读法都与整读一致。
func TestUsageCacheMatchesFullRead(t *testing.T) {
	record := func(sec int, id string, total int) string {
		return fmt.Sprintf(`{"type":"token_usage_record","timestamp":"%s","payload":{"response_id":"%s","turn_id":"t1","usage":{"input_tokens":%d,"cached_input_tokens":1,"output_tokens":2}}}`, stamp(sec), id, total)
	}
	bodies := map[string][]string{
		"claude": {
			claudeRow(1, "m1", "m", 1, 10, 100, 5, ""),
			claudeRow(1, "m1", "m", 2, 10, 100, 9, ""),
			`{"type":"assistant","message":{"usage":`,
			claudeRow(2, "", "m", 3, 30, 300, 1, ""),
			claudeRow(3, "m2", "m", 4, 40, 400, 2, strings.Repeat("x", 1<<17)),
		},
		"codex": {
			codexRow(1, [3]int{500, 100, 10}, [3]int{100, 10, 1}), // 继承来的累计值
			codexRow(2, [3]int{700, 200, 30}, [3]int{200, 100, 20}),
			codexRow(3, [3]int{100, 10, 1}, [3]int{100, 10, 1}), // 回退
			// 首次出现逐请求记录，模型在之后的 turn_context 才给出。
			record(4, "r1", 50),
			codexRow(5, [3]int{150, 11, 3}, [3]int{50, 1, 2}),
			`{"type":"turn_context","timestamp":"` + stamp(6) + `","payload":{"turn_id":"t1","model":"gpt-x"}}`,
			`{"type":"event_msg","timestamp":"` + stamp(7) + `","payload":{"type":"thread_settings_applied","thread_settings":{"service_tier":"priority"}}}`,
			record(8, "r2", 60),
		},
	}
	w := timeRange{reportBase, reportBase.Add(time.Hour)}
	for kind, lines := range bodies {
		t.Run(kind, func(t *testing.T) {
			c := newUsageCache()
			path := filepath.Join(t.TempDir(), "s.jsonl")
			check := func(step string) {
				t.Helper()
				p, err := c.load(context.Background(), kind, path)
				if err != nil {
					t.Fatal(err)
				}
				eq(t, readText(p.usage(w)), readText(readUsage(kind, path, w)), step)
			}
			full := strings.Join(lines, "\n") + "\n"
			os.WriteFile(path, nil, 0o600)
			for n := 0; n < len(full); {
				next := min(n+len(full)/23+1, len(full))
				f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
				f.WriteString(full[n:next])
				f.Close()
				n = next
				check(fmt.Sprintf("追加到 %d", n))
				check("未变时重读")
			}
			os.WriteFile(path, []byte(strings.Join(lines[2:], "\n")+"\n"), 0o600)
			check("原地改写")
			os.Truncate(path, int64(len(lines[2])+1))
			check("截短")
			os.WriteFile(path+".new", []byte(full+full), 0o600)
			os.Rename(path+".new", path)
			check("换文件")
			// 边界缓冲不能跟着最长的行长大（面板常驻，逐文件累积起来上百 MB）。
			os.WriteFile(path, []byte(`{"pad":"`+strings.Repeat("x", 1<<20)+`"}`+"\n"), 0o600)
			check("超长行")
			if n := cap(c.entry(path).edge); n > 4*usageBoundary {
				t.Fatalf("边界缓冲占 %d 字节", n)
			}
			// 末行没有换行时本次计入、下次不重复。
			os.WriteFile(path, []byte(strings.TrimSuffix(full, "\n")), 0o600)
			check("末行无换行")
			os.WriteFile(path, []byte(full+lines[0]+"\n"), 0o600)
			check("补上换行再追加")
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err := c.load(ctx, kind, path); err == nil {
				t.Fatal("取消后应返回错误")
			}
		})
	}
}

func TestUsageHumanMessages(t *testing.T) {
	head := "[O1-000｜请求] task=op\nreq=op/O1-000 from=O1 to=W1\nfile=/x/O1-000.md"
	claude := func(extra string, content any) string {
		b, _ := json.Marshal(content)
		return fmt.Sprintf(`{"type":"user","uuid":"u","timestamp":"%s"%s,"message":{"role":"user","content":%s}}`, stamp(1), extra, b)
	}
	blocks := func(kinds ...string) []map[string]string {
		var out []map[string]string
		for _, k := range kinds {
			out = append(out, map[string]string{"type": k, "text": "看一下"})
		}
		return out
	}
	paste := func(s string) string { return "\n<pasted_content id=\"1\">\n" + s }
	for name, c := range map[string]struct {
		line string
		want int
	}{
		"纯文本":            {claude("", "看一下"), 1},
		"带图":             {claude("", blocks("image", "text")), 1},
		"只有图":            {claude("", blocks("image")), 1},
		"正文里提到标记":        {claude("", "别用 <command-name> 和 [TEAM_UPDATE] toolUseResult"), 1},
		"人贴的长文":          {claude("", paste("看看这段日志")), 1},
		"origin 为人":      {claude(`,"origin":{"kind":"human"},"promptSource":"typed"`, "看一下"), 1},
		"任务通知 origin":    {claude(`,"origin":{"kind":"task-notification"}`, "done"), 0},
		"系统来源":           {claude(`,"promptSource":"system"`, "done"), 0},
		"工具结果":           {claude("", blocks("tool_result")), 0},
		"工具结果带顶层字段":      {claude(`,"toolUseResult":{}`, "x"), 0},
		"子代理":            {claude(`,"isSidechain":true`, "x"), 0},
		"元信息":            {claude(`,"isMeta":true`, "x"), 0},
		"压缩摘要":           {claude(`,"isCompactSummary":true`, "x"), 0},
		"仅记录可见":          {claude(`,"isVisibleInTranscriptOnly":true`, "x"), 0},
		"斜杠命令":           {claude("", "<command-name>/clear</command-name>"), 0},
		"本地命令输出":         {claude("", "<local-command-stdout>x</local-command-stdout>"), 0},
		"任务通知正文":         {claude("", "<task-notification>\n</task-notification>"), 0},
		"中断标记":           {claude("", "[Request interrupted by user]"), 0},
		"投递":             {claude(`,"origin":{"kind":"human"}`, head), 0},
		"带粘贴包装的投递":       {claude("", paste(head)), 0},
		"TEAM_UPDATE":    {claude("", "[TEAM_UPDATE] team_rev=2\n编组=x"), 0},
		"HANDOFF":        {claude("", "[HANDOFF] 这是用户经 nakama up 交来的任务"), 0},
		"恢复提示":           {claude("", "[LONG_TASK_RESTORE id=1] 完成"), 0},
		"中文初始化":          {claude("", "编组=task_1；Owner=a，pane=p，cc；"), 0},
		"英文初始化":          {claude("", "Team=task_1; Owner=a, pane=p, cc; "), 0},
		"人只提到编组":         {claude("", "编组=这个词什么意思"), 1},
		"不是主记录的 user 字样": {`{"type":"assistant","message":{"role":"assistant","content":"user"}}`, 0},
	} {
		p := &parsedTranscript{kind: "claude", wantTalks: true}
		p.feed([]byte(c.line + "\n"))
		eq(t, len(p.said(timeRange{reportBase, farFuture})), c.want, "claude "+name)
	}

	queued := func(mode, origin, source string, prompt any) string {
		b, _ := json.Marshal(map[string]any{"type": "attachment", "uuid": "row", "isSidechain": false, "timestamp": stamp(1), "attachment": map[string]any{
			"type": "queued_command", "commandMode": mode, "origin": map[string]any{"kind": origin}, "source_uuid": source, "prompt": prompt, "timestamp": stamp(1)}})
		return string(b)
	}
	for name, c := range map[string]struct {
		lines []string
		want  int
	}{
		"插入消息":     {[]string{queued("prompt", "human", "q1", "看一下")}, 1},
		"内容块":      {[]string{queued("prompt", "human", "q1", blocks("image", "text"))}, 1},
		"任务通知":     {[]string{queued("task-notification", "task-notification", "q1", "done")}, 0},
		"队友":       {[]string{queued("prompt", "peer", "q1", "看")}, 0},
		"插入路径上的投递": {[]string{queued("prompt", "human", "q1", head)}, 0},
		"队列操作行":    {[]string{`{"type":"queue-operation","operation":"enqueue","content":"看","timestamp":"` + stamp(1) + `"}`}, 0},
	} {
		p := &parsedTranscript{kind: "claude", wantTalks: true}
		for _, line := range c.lines {
			p.feed([]byte(line + "\n"))
		}
		eq(t, len(p.said(timeRange{reportBase, farFuture})), c.want, "claude "+name)
	}
	// 同一条后来又写成 user 行：同一个 id。
	p := &parsedTranscript{kind: "claude", wantTalks: true}
	p.feed([]byte(queued("prompt", "human", "u", "看一下") + "\n"))
	p.feed([]byte(claude("", "看一下") + "\n"))
	var ids []string
	for _, x := range p.said(timeRange{reportBase, farFuture}) {
		ids = append(ids, x.id)
	}
	eq(t, fmt.Sprint(ids), "[u u]", "插入消息与 user 行同 id")

	item := func(id, text string, kinds ...string) string {
		var content []map[string]string
		for range kinds {
			content = append(content, map[string]string{"type": "input_text", "text": text})
		}
		b, _ := json.Marshal(map[string]any{"type": "response_item", "timestamp": stamp(1), "payload": map[string]any{
			"type": "message", "role": "user", "id": id, "content": content,
			"internal_chat_message_metadata_passthrough": map[string]any{"content_item_kinds": kinds}}})
		return string(b)
	}
	legacy := func(text string) string {
		b, _ := json.Marshal(map[string]any{"type": "event_msg", "timestamp": stamp(1), "payload": map[string]any{"type": "user_message", "message": text}})
		return string(b)
	}
	for name, c := range map[string]struct {
		lines []string
		want  int
	}{
		"主记录":        {[]string{item("a", "看一下", "user.text")}, 1},
		"多块算一次":      {[]string{item("a", "看一下", "user.text", "images.wrapper", "user.image", "user.text")}, 1},
		"只有图":        {[]string{item("a", "", "user.image")}, 1},
		"环境与 AGENTS": {[]string{item("a", "x", "environments.environment_context"), item("b", "x", "agents_md.instructions")}, 0},
		"技能与心跳":      {[]string{item("a", "x", "skills.selected_skill_instructions"), item("b", "x", "user.heartbeat")}, 0},
		"投递":         {[]string{item("a", head, "user.text")}, 0},
		"同一 id":      {[]string{item("a", "看", "user.text"), item("a", "看", "user.text")}, 2}, // 合并时按 id 去重
		"主记录与事件不相加":  {[]string{item("a", "看", "user.text"), legacy("看")}, 1},
		"旧格式":        {[]string{legacy("看"), legacy(head)}, 1},
	} {
		p := &parsedTranscript{kind: "codex", wantTalks: true}
		for _, line := range c.lines {
			p.feed([]byte(line + "\n"))
		}
		eq(t, len(p.said(timeRange{reportBase, farFuture})), c.want, "codex "+name)
	}
}

func usageApp() *app {
	return &app{stdout: io.Discard, stderr: io.Discard, st: newStore()}
}

func count(c UsageCount) string {
	s := "null"
	if c.N != nil {
		s = fmt.Sprint(*c.N)
	}
	if c.LowerBound {
		s += " >="
	}
	if c.Reason != "" {
		s += " " + c.Reason
	}
	return s
}

func said(sec int, uuid string) string {
	return fmt.Sprintf(`{"type":"user","uuid":"%s","timestamp":"%s","message":{"role":"user","content":"看一下"}}`, uuid, stamp(sec))
}

func TestUsageMatchesReport(t *testing.T) {
	r := newReportEnv(t)
	for i, k := range []string{"O1", "W1"} {
		session := []string{sessA, sessB}[i]
		r.stateSet(func(m map[string]any) { rexRole(m, k)["identity"].(map[string]any)["session"] = session })
	}
	// 上一个任务：它末行之前的话不算本任务的。
	prev := filepath.Join(filepath.Dir(r.sub), "earlier")
	os.MkdirAll(prev, 0o700)
	b, _ := json.Marshal(message{At: reportBase.Add(10 * time.Second).Format(time.RFC3339), Req: "earlier/O1-000", From: "O1", To: "W1", Delivery: "SENT", Target: ident("claude", sessB)})
	os.WriteFile(filepath.Join(prev, ledgerName), append(b, '\n'), 0o600)
	m := r.row(100, "O1-001", "W1", "SENT", "reply=async", "handoff=h1")
	m.Target, m.Sender = ident("claude", sessB), ident("claude", sessA)
	r.add(m, r.row(200, "W1-001", "O1", "SENT", "responds_to=~O1-001", "status=DONE"))
	r.claude(sessA, said(5, "old"), said(50, "need"), said(150, "more"), said(900, "after"),
		claudeRow(120, "o1", "claude-sonnet-5", 10, 100, 1000, 7, ""))
	writeLines(t, filepath.Join(r.claudeDir, "projects", "p", sessA, "subagents", "agent.jsonl"),
		claudeRow(120, "o1", "claude-sonnet-5", 10, 100, 1000, 7, ""))
	// 同一条消息在续接出来的记录里又出现一次。
	r.claude(sessB, said(150, "more"), claudeRow(130, "w1", "claude-sonnet-5", 20, 200, 2000, 9, ""), claudeRow(131, "w2", "unpriced-x", 1, 1, 1, 1, ""))

	v, _ := r.report()
	a := usageApp()
	rt := ""
	for _, name := range runtimeNames {
		if a.st.sub(name).exists(r.id) {
			rt = name
		}
	}
	in := UsageInput{Runtime: rt, TeamID: r.id, TaskID: "op"}
	now := reportBase.Add(time.Hour)
	reader := newUsageReader(a)
	var got UsageSnapshot
	for range 2 {
		var err error
		if got, err = reader.Snapshot(context.Background(), []UsageInput{in, {Runtime: rt, TeamID: r.id}}, now); err != nil {
			t.Fatal(err)
		}
		team := got.Teams[0]
		eq(t, *team.Handoffs.N, v.Handoffs.Rounds, "交接")
		eq(t, *team.CostUSD, *v.CostUSD, "费用")
		eq(t, team.LowerBound, v.CostLowerBound, "下限")
		eq(t, team.Reason, "no_price", "原因")
		var sum tokenUsage
		for i, x := range v.Members {
			eq(t, team.Members[i].Key, x.Key, "成员")
			eq(t, fmt.Sprint(team.Members[i].Tokens), fmt.Sprint(x.Tokens), "成员 token "+x.Key)
			eq(t, fmt.Sprint(deref2(team.Members[i].CostUSD)), fmt.Sprint(deref2(x.CostUSD)), "成员费用 "+x.Key)
			sum.add(*x.Tokens)
		}
		eq(t, *team.Tokens, sum, "任务 token")
		eq(t, count(team.Talks), "3", "对话：need、more、after；两个记录里的同一条算一次")
		eq(t, count(team.Members[0].Talks), "3", "O1")
		eq(t, count(team.Members[1].Talks), "1", "W1")
		eq(t, got.Teams[1].Scope+" "+team.Scope, "team task", "没有任务的给编组累计")
		eq(t, *got.Teams[1].Handoffs.N, v.Handoffs.Rounds, "累计交接")
		eq(t, *got.Today.Tokens, sum, "今天合计按文件与消息去重")
		eq(t, *got.Today.CostUSD, *v.CostUSD, "今天费用")
		eq(t, got.Today.LowerBound, true, "今天有未计价模型")
	}
	// 并行任务晚开始、不截断本任务；本任务结束后才开始的任务接手之后的话。
	later := filepath.Join(filepath.Dir(r.sub), "later")
	os.MkdirAll(later, 0o700)
	for _, c := range []struct {
		at   int
		want string
	}{{150, "3"}, {300, "2"}} {
		b, _ := json.Marshal(message{At: reportBase.Add(time.Duration(c.at) * time.Second).Format(time.RFC3339), Req: "later/O1-000", From: "O1", To: "W1", Delivery: "SENT"})
		os.WriteFile(filepath.Join(later, ledgerName), append(b, '\n'), 0o600)
		out, err := reader.Snapshot(context.Background(), []UsageInput{in}, now)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, count(out.Teams[0].Talks), c.want, fmt.Sprintf("后来的任务始于 %d", c.at))
	}
	os.RemoveAll(later)

	// 规则快照被重写、晚于本任务首行：没有上一任务时从首行起算并标下限。
	snap := a.st.sub(rt).ruleFile(r.id)
	when := func(at time.Time) UsageCount {
		os.Chtimes(snap, at, at)
		os.Rename(filepath.Join(prev, ledgerName), filepath.Join(prev, "off"))
		defer os.Rename(filepath.Join(prev, "off"), filepath.Join(prev, ledgerName))
		out, err := reader.Snapshot(context.Background(), []UsageInput{in}, now)
		if err != nil {
			t.Fatal(err)
		}
		return out.Teams[0].Talks
	}
	eq(t, count(when(reportBase)), "4", "建组时快照：任务前的话都算")
	eq(t, count(when(reportBase.Add(500*time.Second))), "2 >= no_period", "重写后的快照不能当起点")

	// 第二天：同样的记录不算今天。
	next, err := reader.Snapshot(context.Background(), []UsageInput{in}, now.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, *next.Today.Tokens, tokenUsage{}, "跨午夜重算")

	out := r.mustRun("usage", "--json")
	var doc struct {
		Schema int `json:"schema"`
		UsageSnapshot
	}
	if err := json.Unmarshal([]byte(out[strings.Index(out, "{"):]), &doc); err != nil {
		t.Fatal(err)
	}
	eq(t, doc.Schema, 1, "schema")
	eq(t, doc.Teams[0].Input, in, "最近任务")
	eq(t, *doc.Teams[0].CostUSD, *v.CostUSD, "命令行费用")
	for _, secret := range []string{sessA, "看一下", "term_secret", r.claudeDir} {
		hasNot(t, out, secret, "不带正文、会话与路径")
	}
	text := r.mustRun("usage")
	has(t, text, r.id, "表格")
	has(t, text, "对话 3", "表格")
}

func deref2(p *float64) float64 {
	if p == nil {
		return -1
	}
	return *p
}

func TestUsageGaps(t *testing.T) {
	r := newReportEnv(t)
	r.stateSet(func(m map[string]any) {
		rexRole(m, "O1")["identity"].(map[string]any)["session"] = sessA
		rexRole(m, "W1")["engine"] = "qoder/x"
		rexRole(m, "W1")["identity"].(map[string]any)["kind"] = "qoder"
	})
	r.add(r.row(100, "O1-001", "W1", "SENT", "reply=async"))
	a := usageApp()
	rt := ""
	for _, name := range runtimeNames {
		if a.st.sub(name).exists(r.id) {
			rt = name
		}
	}
	in := []UsageInput{{Runtime: rt, TeamID: r.id, TaskID: "op"}, {Runtime: rt, TeamID: "none", TaskID: "op"}}
	got, err := newUsageReader(a).Snapshot(context.Background(), in, reportBase.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	team := got.Teams[0]
	for _, x := range team.Members {
		switch x.Key {
		case "O1":
			eq(t, x.Reason, "transcript_missing", "O1")
			eq(t, count(x.Talks), "null >= transcript_missing", "读不到不是 0")
		case "W1":
			eq(t, x.Reason, "unsupported_engine", "W1")
			eq(t, count(x.Talks), "null >= unsupported_engine", "不支持的引擎")
		}
	}
	eq(t, team.Talks.N == nil, true, "全员读不到")
	eq(t, team.Tokens == nil, true, "token 读不到")
	eq(t, got.Today.LowerBound, true, "今天")
	eq(t, got.Today.Tokens == nil, true, "今天读不到不是 0")
	eq(t, got.Teams[1].Reason, "team_invalid", "编组读不出")
}

// 索引查找与逐次匹配给出同样的文件。
func TestUsageSessionIndex(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
	for _, p := range []string{
		"claude/projects/a/s1.jsonl", "claude/projects/b/s1.jsonl", "claude/projects/a/s1/subagents/w/x.jsonl",
		"claude/projects/.hidden/s1/subagents/y.jsonl", "claude/projects/a/s2/subagents/only.jsonl",
		"codex/sessions/2026/12/25/rollout-t-c1.jsonl", "codex/sessions/2026/12/25/rollout-t-c2.jsonl", "codex/sessions/2026/12/26/rollout-u-c2.jsonl",
	} {
		writeLines(t, filepath.Join(root, p), "{}")
	}
	x := newSessionIndex()
	for _, id := range []Ident{{Kind: "claude", Session: "s1"}, {Kind: "claude", Session: "s2"}, {Kind: "claude", Session: "none"}, {Kind: "claude", Session: "a*"},
		{Kind: "codex", Session: "c1"}, {Kind: "codex", Session: "c2"}, {Kind: "codex", Session: "none"}, {Kind: "pi", Session: "p"}} {
		want, main := sessionFiles(id)
		got, gotMain := x.files(id)
		eq(t, fmt.Sprint(got, gotMain), fmt.Sprint(want, main), id.Kind+" "+id.Session)
	}
}

// 复用索引之后，新会话、新子代理文件、新项目目录、后台作业与改过的编组都读得到。
func TestUsageIndexSeesChanges(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
	writeLines(t, filepath.Join(root, "claude/projects/a/s1.jsonl"), "{}")
	writeLines(t, filepath.Join(root, "claude/projects/a/s1/subagents/w/x.jsonl"), "{}")
	writeLines(t, filepath.Join(root, "claude/sessions/1.json"), `{"pid":1,"sessionId":"s1","kind":"interactive"}`)
	// 修改时间放到过去，缓存才认为内容已经落定。
	settle := func() {
		old := time.Now().Add(-time.Hour)
		filepath.WalkDir(root, func(p string, _ fs.DirEntry, _ error) error { return os.Chtimes(p, old, old) })
	}
	settle()
	x := newSessionIndex()
	ids := []Ident{{Kind: "claude", Session: "s1"}, {Kind: "claude", Session: "s2"}, {Kind: "codex", Session: "c1"}}
	check := func(step string) {
		t.Helper()
		x.next()
		for _, id := range ids {
			want, main := sessionFiles(id)
			got, gotMain := x.files(id)
			eq(t, fmt.Sprint(got, gotMain), fmt.Sprint(want, main), step+" "+id.Session)
			bg, ok := claudeBgSession(id.Session)
			gotBg, gotOK := x.bgSession(id.Session)
			eq(t, fmt.Sprint(gotBg, gotOK), fmt.Sprint(bg, ok), step+" bg "+id.Session)
		}
	}
	check("首次")
	check("复用")
	for _, c := range []struct{ name, path, line string }{
		{"嵌套子代理文件", "claude/projects/a/s1/subagents/w/y.jsonl", "{}"},
		{"新会话", "claude/projects/a/s2.jsonl", "{}"},
		{"新项目目录", "claude/projects/b/s1.jsonl", "{}"},
		{"codex 新记录", "codex/sessions/2026/12/25/rollout-t-c1.jsonl", "{}"},
		{"停到后台", "claude/sessions/1.json", `{"pid":1,"sessionId":"s1","kind":"interactive","parkedJobId":"j"}`},
		{"后台作业出现", "claude/sessions/2.json", `{"pid":2,"sessionId":"s2","kind":"bg","jobId":"j"}`},
	} {
		writeLines(t, filepath.Join(root, c.path), c.line)
		check(c.name)
		settle()
		check(c.name + "（落定后）")
	}
	bg, ok := x.bgSession("s1")
	eq(t, fmt.Sprint(bg, ok), "s2true", "查到后台会话")

	s := store{dir: t.TempDir()}
	os.MkdirAll(s.teamsDir(), 0o700)
	path := s.file("t")
	for _, cwd := range []string{"/a", "/b"} {
		b, _ := json.Marshal(Team{SchemaVersion: 1, TeamID: "t", CWD: cwd})
		os.WriteFile(path, b, 0o600)
		want, werr := s.loadFrom(path, "t")
		got, gerr := x.team(s, path, "t")
		eq(t, fmt.Sprint(got, gerr), fmt.Sprint(want, werr), "编组状态 "+cwd)
		settle()
		os.Chtimes(path, time.Now().Add(-time.Hour), time.Now().Add(-time.Hour))
	}
}

// api-request-blob 行不解析；写坏的仍按坏行计数。
func TestUsageRequestBlobSkip(t *testing.T) {
	p := parsedTranscript{wantTalks: true}
	p.feed([]byte(`{"type":"api-request-blob","message":{"role":"user","content":"x"}}` + "\n"))
	eq(t, p.badTalks+len(p.talks), 0, "整行跳过")
	p.feed([]byte(`{"type":"api-request-blob","message":{"role":"user"` + "\n"))
	eq(t, p.badTalks > 0, true, "坏行照旧计数")
}
