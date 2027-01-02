package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 合法快照对象（形状与 nakama snapshot 输出一致），用于手写证据块。
const testSnapJSON = `{"repo":"/r","base":"b","head":"h","paths":"*","patch_sha256":"p","untracked":[]}`

func noErrs(t *testing.T, errs []string, msg string) {
	t.Helper()
	if len(errs) != 0 {
		t.Fatalf("%s：%v", msg, errs)
	}
}

// evidence 块中一行的合规判定：parseEvidenceBlock + decodeSnapshot 与 send 同一套规则。
func evidenceLineErrs(t *testing.T, line string) []string {
	t.Helper()
	b := fencedBlock{kind: "evidence", start: 1, lines: []acceptLine{{no: 1, text: line}}, closed: true}
	return checkEvidenceBlock(b, "t.md")
}

func TestSendRejectsMalformedBlocksBeforeLedger(t *testing.T) {
	e, id, _ := sendSetup(t, true)
	root := filepath.Join(realPath(e.proj), ".nakama", id)
	fence := func(kind, body string) string { return "```" + kind + "\n" + body + "\n```\n" }
	ev := func(line string) string { return fence("nakama-evidence", line) }
	idx := func(ids ...string) string {
		var lines []string
		for _, id := range ids {
			lines = append(lines, `{"id":"`+id+`","required":true,"via":"local","scope":{"repo":"/r","base":"b","paths":"*"}}`)
		}
		return fence("nakama-acceptance", strings.Join(lines, "\n"))
	}
	cases := []struct {
		name  string
		body  string
		extra []string // 追加到 send 的参数
		want  string   // 输出中须包含的说明
	}{
		{"证据缺 id", ev(`{"result":"pass","check":"c","env":"local","snapshot":` + testSnapJSON + `}`), nil, "证据行缺少 id"},
		{"env 非法", ev(`{"id":"BG1","result":"pass","check":"c","env":"remote","snapshot":` + testSnapJSON + `}`), nil, "证据行 env 取值非法"},
		{"snapshot 为字符串", ev(`{"id":"BG1","result":"pass","check":"c","env":"local","snapshot":"nakama snapshot --repo r --all"}`), nil, "快照不是 JSON 对象"},
		{"快照残缺", ev(`{"id":"BG1","result":"pass","check":"c","env":"local","snapshot":{"repo":"/r"}}`), nil, "快照缺少 base"},
		{"local 缺 snapshot", ev(`{"id":"BG1","result":"pass","check":"c","env":"local"}`), nil, "local/review 证据行必须带 snapshot 对象"},
		{"snapshot 为显式 null", ev(`{"id":"CI1","result":"pass","check":"c","env":"ci:run-1","snapshot":null}`), nil, "snapshot 不得为 null"},
		{"pass 缺 check", ev(`{"id":"BG1","result":"pass","check":"","env":"ci:run-1"}`), nil, "result=pass 的证据行必须有非空 check"},
		{"索引重复 id", idx("A") + idx("A"), []string{"--set", "handoff=op_bad_h1", "--reply", "async"}, "索引行 id 重复"},
		{"控制消息带索引块", idx("A"), []string{"--set", "resumes=op_bad/O1-000"}, "控制消息不得携带索引块"},
		{"声明位置无效", fence("nakama-declaration", `{"kind":"change","handoff":"op_bad/O1-000","id":"A","reason":"r","auth":"a","target":"op_bad/W1-000"}`), []string{"--reply", "async"}, "声明位置无效"},
		{"内联声明 target 非法", fence("nakama-declaration", `{"kind":"change","handoff":"op_bad/O1-000","id":"A","reason":"r","auth":"a","target":"not-a-req"}`), []string{"--set", "handoff=op_bad_h1", "--reply", "async"}, "声明 target 须为完整请求号"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			task := "op_bad"
			body := filepath.Join(e.root, "bad-"+strings.ReplaceAll(c.name, " ", "-")+".md")
			os.WriteFile(body, []byte("正文\n\n"+c.body), 0o644)
			args := append([]string{"send", "--team", id, "--from", "O1", "--task", task, "--to", "W1", "--title", "派单：坏块", "--file", body}, c.extra...)
			out := e.mustFail(args...)
			has(t, out, c.want, "逐条说明原因")
			has(t, out, "未投递、未写台账", "说明未投递")
			_, err := os.Stat(filepath.Join(root, task))
			eq(t, os.IsNotExist(err), true, "拒绝时不建任务目录、不写台账")
		})
	}

	// 误放的证据行与索引块方向：除了该有的说明，还要确认没有叠加误导性报错。
	misplaced := []struct {
		name  string
		body  string
		extra []string
		from  string // 非空时由该成员发给 O1
		want  string
		also  string // 同时须包含的另一条
		not   []string
	}{
		{"索引围栏里的证据行", fence("nakama-acceptance", `{"id":"CI1","result":"pass","check":"c","env":"ci:run-1"}`+"\n"+`{"id":"CI1","result":"pass","check":"c","env":"ci:run-1"}`), []string{"--set", "resumes=op_bad/O1-000"}, "", "这是证据行", "", []string{"缺少 required", "控制消息"}},
		{"补了 required 的证据行", fence("nakama-acceptance", `{"id":"CI1","required":true,"result":"pass","check":"c","env":"ci:run-1"}`), []string{"--set", "resumes=op_bad/O1-000"}, "", "这是证据行", "", []string{"缺少 required", "via 取值非法", "控制消息"}},
		{"Worker 发索引块", idx("A"), nil, "W1", "索引块只由 Owner 写在发给 Worker 的交接里", "", []string{"控制消息"}},
		{"证据行混索引行", fence("nakama-acceptance", `{"id":"CI1","result":"pass","check":"c","env":"ci:run-1"}`+"\n"+`{"id":"A","required":true,"via":"local","scope":{"repo":"/r","base":"b","paths":"*"}}`), []string{"--set", "resumes=op_bad/O1-000"}, "", "这是证据行", "控制消息不得携带索引块", nil},
	}
	for _, c := range misplaced {
		t.Run(c.name, func(t *testing.T) {
			task := "op_bad"
			body := filepath.Join(e.root, "bad-"+strings.ReplaceAll(c.name, " ", "-")+".md")
			os.WriteFile(body, []byte("正文\n\n"+c.body), 0o644)
			from, to := "O1", "W1"
			if c.from != "" {
				from, to = c.from, "O1"
			}
			args := append([]string{"send", "--team", id, "--from", from, "--task", task, "--to", to, "--title", "派单：坏块", "--file", body}, c.extra...)
			out := e.mustFail(args...)
			has(t, out, c.want, "逐条说明原因")
			has(t, out, c.also, "块级错误照报")
			for _, n := range c.not {
				hasNot(t, out, n, "不叠加误导性报错")
			}
			eq(t, strings.Count(out, "这是证据行") <= 1, true, "每块只报一条")
			has(t, out, "未投递、未写台账", "说明未投递")
			_, err := os.Stat(filepath.Join(root, task))
			eq(t, os.IsNotExist(err), true, "拒绝时不建任务目录、不写台账")
		})
	}
}

func TestSendAcceptsWellFormedBlocks(t *testing.T) {
	e, id, _ := sendSetup(t, true)
	dir, base := snapRepo(t)
	line := strings.TrimSpace(e.mustRun("evidence", "--id", "BG1", "--result", "pass", "--check", "go test", "--env", "local", "--repo", dir, "--base", base, "--all"))
	body := filepath.Join(e.root, "good.md")
	decl := "```nakama-declaration\n" + `{"kind":"change","handoff":"op_good/O1-000","id":"A","reason":"r","auth":"a","target":"op_good/O1-000"}` + "\n```\n"
	os.WriteFile(body, []byte("结论\n```nakama-evidence\n"+line+"\n```\n"+decl), 0o644)
	out := e.mustRun("send", "--team", id, "--from", "O1", "--task", "op_good", "--to", "W1", "--title", "派单：合规块", "--file", body, "--reply", "async", "--set", "handoff=op_good_h1")
	has(t, out, "delivery=SENT", "合规块照常投递")

	os.WriteFile(body, []byte("```nakama-evidence\n"+`{"id":"CI1","result":"pass","check":"c","env":"ci:run-1"}`+"\n```\n"), 0o644)
	out = e.mustRun("send", "--team", id, "--from", "O1", "--task", "op_good2", "--to", "W1", "--title", "恢复：证据", "--file", body, "--set", "resumes=op_good2/O1-000")
	has(t, out, "delivery=SENT", "证据行换成 evidence 围栏即可投递")
}

func TestEvidenceCommandOutputIsDeliverable(t *testing.T) {
	e, _, _ := sendSetup(t, false)
	dir, base := snapRepo(t)

	out := e.mustRun("evidence", "--id", "BG1", "--result", "pass", "--check", "go test", "--env", "local", "--repo", dir, "--base", base, "--all")
	line := strings.TrimSpace(out)
	noErrs(t, evidenceLineErrs(t, line), "local 输出通过投递校验")
	var row struct {
		Snapshot json.RawMessage `json:"snapshot"`
	}
	if err := json.Unmarshal([]byte(line), &row); err != nil {
		t.Fatal(err)
	}
	got, why := decodeSnapshot(row.Snapshot)
	eq(t, why, "", "快照可解码")
	want, _, err := runSnap(t, "--repo", dir, "--base", base, "--all")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, snapKey(got), snapKey(want), "快照与 nakama snapshot 一致")

	out = e.mustRun("evidence", "--id", "CI1", "--result", "pass", "--check", "ci 通过", "--env", "ci:run-42")
	noErrs(t, evidenceLineErrs(t, strings.TrimSpace(out)), "ci 省略 repo 可用")
	hasNot(t, out, "snapshot", "无 repo 时不带快照")

	art := filepath.Join(e.root, "report.txt")
	os.WriteFile(art, []byte("hello"), 0o644)
	sum := sha256.Sum256([]byte("hello"))
	out = e.mustRun("evidence", "--id", "M1", "--result", "pass", "--check", "人工核对", "--env", "manual", "--artifact", art)
	has(t, out, `"artifact_sha256":"`+hex.EncodeToString(sum[:])+`"`, "--artifact 计算 sha256")
	noErrs(t, evidenceLineErrs(t, strings.TrimSpace(out)), "带产物的输出通过投递校验")
}

func TestEvidenceCommandRejectsBadArguments(t *testing.T) {
	e, _, _ := sendSetup(t, false)
	dir, base := snapRepo(t)
	has(t, e.mustFail("evidence", "--id", "X", "--result", "maybe", "--check", "c", "--env", "ci:r"), "--result 只能是", "非法 result")
	has(t, e.mustFail("evidence", "--id", "X", "--result", "pass", "--check", "c", "--env", "ci"), "--env 取值非法", "ci 必须写明 run")
	has(t, e.mustFail("evidence", "--id", "X", "--result", "pass", "--check", "c", "--env", "local"), "必须同时提供 --repo 与 --base", "local 缺 repo")
	has(t, e.mustFail("evidence", "--id", "X", "--result", "pass", "--check", "c", "--env", "local", "--repo", dir, "--base", base), "必须二选一", "缺范围")
	has(t, e.mustFail("evidence", "--id", "X", "--result", "pass", "--check", "c", "--env", "local", "--repo", dir, "--base", base, "--paths", "a.txt", "--all"), "必须二选一", "范围互斥")
	has(t, e.mustFail("evidence", "--id", "X", "--result", "pass", "--check", "", "--env", "ci:r"), "必须有非空 check", "pass 缺 check 自检拦截")
}

// 刚派发的新请求不误报：即使成员早已空闲、台账的读数时间很旧，起点取请求送达时间。
func TestStallHintSkipsFreshRequest(t *testing.T) {
	e, id, _ := sendSetup(t, true)
	writeLedgerRow(t, e, id, "op_n", message{At: stallAt(time.Minute), Req: "op_n/O1-000", From: "O1", To: "A1", Title: "派单：新", Delivery: "SENT",
		Fields: map[string]string{"reply": "async", "handoff": "op_n_h1"}})
	out := e.mustRun("status", "--team", id)
	has(t, out, "op_n/O1-000", "新请求在列")
	hasNot(t, out, "stalled=", "刚送达的新请求不标停滞")
}

func stallAt(d time.Duration) string { return time.Now().Add(-d).UTC().Format(time.RFC3339) }

func writeLedgerRow(t *testing.T, e *tenv, id, task string, m message) {
	t.Helper()
	sub := filepath.Join(realPath(e.proj), ".nakama", id, task)
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(m)
	f, err := os.OpenFile(filepath.Join(sub, ledgerName), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.Write(append(b, '\n'))
	f.Close()
}

// 已有回报的请求、以及 idle 不可靠的引擎（fixture 中的 Pi Worker）都不报停滞。
func TestStallHintIgnoresAnsweredAndUnreliableIdle(t *testing.T) {
	e, id, _ := sendSetup(t, true)
	old := stallAt(30 * time.Minute)
	writeLedgerRow(t, e, id, "op_a", message{At: old, Req: "op_a/O1-000", From: "O1", To: "A1", Title: "派单：已答", Delivery: "SENT",
		Fields: map[string]string{"reply": "async", "handoff": "op_a_h1"}})
	writeLedgerRow(t, e, id, "op_a", message{At: stallAt(20 * time.Minute), Req: "op_a/A1-000", From: "A1", To: "O1", Title: "完成：已答", Delivery: "SENT",
		Fields: map[string]string{"status": "DONE", "responds_to": "op_a/O1-000"}})
	writeLedgerRow(t, e, id, "op_p", message{At: old, Req: "op_p/O1-000", From: "O1", To: "W1", Title: "派单：Pi", Delivery: "SENT",
		Fields: map[string]string{"reply": "async", "handoff": "op_p_h1"}})
	out := e.mustRun("status", "--team", id)
	hasNot(t, out, "stalled=", "已答复且 idle 不可靠的成员都不标停滞")
}

// 停滞资格：只有 bound 身份、空闲可靠、Worker/Advisor、idle/done、不在压缩窗口内才检查。
func TestStallEligibility(t *testing.T) {
	cases := []struct {
		name, kind, st, label, mark string
		idle, want                  bool
	}{
		{"可报", "worker", "idle", "bound", "", true, true},
		{"Advisor done 可报", "advisor", "done", "bound", "", true, true},
		{"身份漂移不报", "worker", "idle", "candidate", "", true, false},
		{"身份未验证不报", "advisor", "idle", "unverified", "", true, false},
		{"压缩窗口内不报", "worker", "idle", "bound", " compacting", true, false},
		{"引擎 idle 不可靠不报", "worker", "idle", "bound", "", false, false},
		{"工作中不报", "worker", "working", "bound", "", true, false},
		{"Owner 不报", "owner", "idle", "bound", "", true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			eq(t, stallEligible(c.kind, c.st, c.label, c.mark, c.idle), c.want, "资格判定")
		})
	}
}

// --resend 不经过正文预检：已落台账的不合规旧消息仍可补投。
func TestResendSkipsBodyPreflight(t *testing.T) {
	e, id, _ := sendSetup(t, false)
	sub := filepath.Join(realPath(e.proj), ".nakama", id, "op_r")
	os.MkdirAll(sub, 0o755)
	bad := "[O1-000｜派单：旧]\ntask=op_r req=op_r/O1-000 from=O1 to=W1 reply=async reply_to=O1 handoff=op_r_h1\n\n```nakama-evidence\n{\"result\":\"pass\"}\n```\n"
	os.WriteFile(filepath.Join(sub, "O1-000.md"), []byte(bad), 0o644)
	writeLedgerRow(t, e, id, "op_r", message{At: stallAt(time.Minute), Req: "op_r/O1-000", File: filepath.Join(sub, "O1-000.md"), From: "O1", To: "W1", Title: "派单：旧", Delivery: "NOT_SENT",
		Fields: map[string]string{"reply": "async", "handoff": "op_r_h1"}})
	out := e.mustRun("send", "--team", id, "--from", "O1", "--resend", "op_r/O1-000")
	has(t, out, "req=op_r/O1-000 delivery=SENT", "补投成功：不再做块预检")
}

// 停滞的时钟：起点取 max(mtime, 最早未结请求送达)；已答复或未送达的请求不计。
func TestStalledForUsesWaitingRequestClock(t *testing.T) {
	now := time.Now()
	old := now.Add(-30 * time.Minute).UTC().Format(time.RFC3339)
	fresh := now.Add(-time.Minute).UTC().Format(time.RFC3339)
	req := func(at string) message {
		return message{At: at, Req: "op_s/O1-000", From: "O1", To: "A1", Title: "派单", Delivery: "SENT",
			Fields: map[string]string{"reply": "async", "handoff": "op_s_h1"}}
	}
	done := message{At: fresh, Req: "op_s/A1-000", From: "A1", To: "O1", Title: "完成", Delivery: "SENT",
		Fields: map[string]string{"status": "DONE", "responds_to": "op_s/O1-000"}}
	with := func(m message, f func(*message)) message { f(&m); return m }
	cases := []struct {
		name  string
		rows  []message
		mtime time.Time
		want  bool
	}{
		{"旧请求无 mtime：停滞", []message{req(old)}, time.Time{}, true},
		{"新请求：不误报", []message{req(fresh)}, time.Time{}, false},
		{"旧请求但读数刚更新：不报", []message{req(old)}, now.Add(-time.Minute), false},
		{"旧请求已回报：不报", []message{req(old), done}, time.Time{}, false},
		{"回报写好没送到：不报", []message{req(old), with(done, func(m *message) { m.Delivery = "NOT_SENT" })}, time.Time{}, false},
		{"别人写的回报不算", []message{req(old), with(done, func(m *message) { m.Delivery, m.From = "NOT_SENT", "W1" })}, time.Time{}, true},
		{"进度回报不算", []message{req(old), with(done, func(m *message) { m.Delivery, m.Fields = "NOT_SENT", map[string]string{"responds_to": "op_s/O1-000"} })}, time.Time{}, true},
		{"作废的回报不算", []message{req(old), with(done, func(m *message) { m.Delivery = "NOT_SENT" }),
			{At: fresh, Req: "op_s/O1-001", From: "O1", To: "W1", Title: "作废", Delivery: "SENT", Fields: map[string]string{"invalidates": "op_s/A1-000"}}}, time.Time{}, true},
		{"恢复前写的回报不算", []message{req(stallAt(50 * time.Minute)),
			{At: stallAt(45 * time.Minute), Req: "op_s/A1-001", From: "A1", To: "O1", Title: "停点", Delivery: "SENT",
				Fields: map[string]string{"status": "CONTEXT_READY", "responds_to": "op_s/O1-000", "handoff": "op_s_h1"}},
			with(done, func(m *message) { m.At, m.Delivery = stallAt(44*time.Minute), "NOT_SENT" }),
			{At: old, Req: "op_s/O1-002", From: "O1", To: "A1", Title: "续", Delivery: "SENT", Fields: map[string]string{"resumes": "op_s/A1-001", "handoff": "op_s_h1"}}}, time.Time{}, true},
		{"未送达的旧请求：不报", []message{func() message { m := req(old); m.Delivery = "NOT_SENT"; return m }()}, time.Time{}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tm := &Team{TeamID: "team_t", CWD: realPath(t.TempDir())}
			tm.TaskDir = taskDirFor(tm)
			sub := filepath.Join(tm.TaskDir, "op_s")
			os.MkdirAll(sub, 0o755)
			for _, m := range c.rows {
				b, _ := json.Marshal(m)
				f, err := os.OpenFile(filepath.Join(sub, ledgerName), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
				if err != nil {
					t.Fatal(err)
				}
				f.Write(append(b, '\n'))
				f.Close()
			}
			a := &app{}
			req, d, ok := a.stalledFor(tm, "A1", c.mtime, now)
			eq(t, ok, c.want, "停滞判定")
			if c.want {
				eq(t, req, "op_s/O1-000", "报告最早未结请求")
				eq(t, d >= stallThreshold, true, "停滞时长不短于阈值")
			}
		})
	}
}

// 端到端正向：已绑定的 Advisor 带一条已送达、仍 WAITING 的旧请求，status 行尾标 stalled，stderr 给出 WARN。
func TestStallHintStatusEndToEnd(t *testing.T) {
	e, id, _ := sendSetup(t, true)
	a := e.ident("A1")
	a.Session = "s-a1"
	e.rowDel("@" + a.PaneID)
	e.rowSet(e.str("roles", "A1", "name"), a.PaneID, a.TerminalID, a.Kind, a.Session)
	e.stateSet(func(m map[string]any) {
		m["roles"].(map[string]any)["A1"].(map[string]any)["identity"].(map[string]any)["session"] = a.Session
	})
	old := stallThreshold
	stallThreshold = time.Minute
	t.Cleanup(func() { stallThreshold = old })
	writeLedgerRow(t, e, id, "op_s", message{At: stallAt(30 * time.Minute), Req: "op_s/O1-000", From: "O1", To: "A1", Title: "派单：旧", Delivery: "SENT",
		Fields: map[string]string{"reply": "async", "handoff": "op_s_h1"}})
	out := e.mustRun("status", "--team", id)
	var row string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "  advisor A1") {
			row = l
		}
	}
	if row == "" {
		t.Fatalf("缺少 A1 状态行：\n%s", out)
	}
	has(t, row, "binding=bound", "前提：Advisor 已绑定")
	has(t, row, "stalled=", "行尾标停滞")
	has(t, out, "仍未回报请求 op_s/O1-000", "stderr 给出 WARN 并指出请求")

	// 回报写好了、Owner 正忙没收到：不算停工，说明谁的回报在等，而不是叫人续接。
	report := message{At: stallAt(20 * time.Minute), Req: "op_s/A1-000", From: "A1", To: "O1", Title: "完成", Delivery: "NOT_SENT",
		Note: "compacting", Fields: map[string]string{"status": "DONE", "responds_to": "op_s/O1-000"}}
	writeLedgerRow(t, e, id, "op_s", report)
	quiet := func(what string) string {
		t.Helper()
		out := e.mustRun("status", "--team", id)
		for _, bad := range []string{"stalled=", "仍未回报请求", "询问进度"} {
			hasNot(t, out, bad, what)
		}
		return out
	}
	// 别的编组的同号请求占着这把锁，或旧版本持有认不出是谁：不说会自动补投，手工命令照给。
	for _, owner := range []string{"task_other", ""} {
		release := holdResend(t, &app{st: newStore()}, "op_s/A1-000", owner)
		out = quiet("归属不明 " + owner)
		has(t, out, "认不出后台是不是在给本组补投", "不冒认")
		hasNot(t, out, "后台会自动补投", "不冒认")
		has(t, out, "--resend", "手工命令还在")
		has(t, e.mustRun("attention"), "op_s/A1-000", "仍要人处理")
		release()
	}
	release := holdResend(t, &app{st: newStore()}, "op_s/A1-000", id)
	out = quiet("后台补投中")
	has(t, out, "A1 对 op_s/O1-000 的回报还没送到 O1（", "谁的回报在等谁")
	has(t, out, "后台会自动补投", "下一步")
	hasNot(t, out, "--resend", "后台在补投时不给命令")
	attention := e.mustRun("attention")
	hasNot(t, attention, "stalled", "attention 同一口径")
	hasNot(t, attention, "op_s/A1-000", "后台在补投时不用人管")
	release()
	out = quiet("补投停了")
	has(t, out, "后台没有在补投；不要重新派活。", "不建议重派")
	has(t, out, "--resend", "给回报人补投命令")
	has(t, e.mustRun("attention"), "op_s/A1-000", "停了才需要人处理")
	// Owner 压缩中、压缩卡住：回报人照样不算停工，提示写对收件人情况，卡住标记保留。
	// 卡住时补投不会成功：不给 --resend，改给处理步骤；面板也不再当成补投者自己重发就行。
	const steps, stuckHint = "超时本身不是删锁的理由", "卡在收件人 O1 的压缩锁，补投不会成功"
	selfResend := func() bool {
		t.Helper()
		a := &app{st: newStore()}
		team, err := a.st.load(id)
		if err != nil {
			t.Fatal(err)
		}
		v := &teamView{team: team, Members: []memberView{{Key: "O1", Binding: "bound", Status: "idle"}}}
		return a.selfResendable(v, filepath.Join(team.TaskDir, "op_s"), report)
	}
	hasNot(t, out, steps, "没有锁时不给处理步骤")
	eq(t, selfResend(), true, "没有锁：补投者自己重发就行")
	lock := e.compactionLock(e.ident("O1"))
	if err := os.MkdirAll(lock, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		age         time.Duration
		mark, state string
	}{{0, " compacting", "压缩中"}, {compactionStuckAfter + time.Minute, " compaction-stuck", "压缩卡住"}} {
		when := time.Now().Add(-c.age)
		if err := os.Chtimes(lock, when, when); err != nil {
			t.Fatal(err)
		}
		for _, running := range []bool{true, false} {
			stop := func() {}
			if running {
				stop = holdResend(t, &app{st: newStore()}, "op_s/A1-000", id)
			}
			out = quiet(c.state)
			stop()
			owner := out[strings.Index(out, "  owner   O1 "):]
			owner, _, _ = strings.Cut(owner, "\n")
			has(t, owner, c.mark, "收件人的压缩标记保留")
			stuck := c.mark == " compaction-stuck"
			want := "的回报还没送到 O1（" + c.state + "）"
			if running && stuck {
				want = "的回报还没送到 O1，卡在收件人的压缩锁"
			}
			has(t, out, want, "收件人现在什么情况")
			eq(t, strings.Contains(out, "后台会自动补投"), running && !stuck, c.state+"：补投进程在不在")
			eq(t, strings.Contains(out, "放开后，后台会自动送达"), running && stuck, c.state+"：卡住时说清放开后才送得到")
			eq(t, strings.Contains(out, "send --team"), !running && !stuck, c.state+"：停了且没卡住才给命令")
			eq(t, strings.Contains(out, stuckHint), !running && stuck, c.state+"：卡住时改指引")
			eq(t, strings.Count(out, steps), map[bool]int{true: 1}[stuck], c.state+"：处理步骤只在卡住时出现一次")
			eq(t, strings.Contains(out, "rmdir '"+lock+"'"), stuck, c.state+"：给出确切锁路径")
			eq(t, strings.Contains(out, fmt.Sprintf("mtime=%d rmdir", when.Unix())), stuck, c.state+"：给出锁的时间")
			eq(t, strings.Contains(out, "取 created_at 最新的一份"), stuck, c.state+"：同一路径的旧请求不算数")
		}
		eq(t, selfResend(), c.mark != " compaction-stuck", c.state+"：卡住的不算自己重发就行")
	}
	if err := os.RemoveAll(lock); err != nil {
		t.Fatal(err)
	}
	// 上次投递时 Owner 停在对话框上：照台账里记的原因写。
	report.Note = "awaiting_user"
	writeLedgerRow(t, e, id, "op_s", report)
	has(t, quiet("上次在等答复"), "的回报还没送到 O1（上次投递时在等答复）", "投递原因")
	report.Note = "compacting"
	// 结果不明照原口径。
	report.Delivery = "UNKNOWN"
	writeLedgerRow(t, e, id, "op_s", report)
	out = quiet("结果不明")
	has(t, out, "仍为 UNKNOWN", "照原提示")
	hasNot(t, out, "自动补投", "不说成会自动补投")
	hasNot(t, out, "的回报还没送到", "不套待送达提示")
	// 卡锁下结果不明的仍先读屏核对；放开后提示恢复原样。
	if err := os.MkdirAll(lock, 0o700); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-compactionStuckAfter - time.Minute)
	if err := os.Chtimes(lock, past, past); err != nil {
		t.Fatal(err)
	}
	out = e.mustRun("status", "--team", id)
	has(t, out, "仍为 UNKNOWN", "UNKNOWN 提示不变")
	hasNot(t, out, stuckHint, "UNKNOWN 不改指引")
	has(t, out, steps, "成员卡住仍给步骤")
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	report.Delivery = "NOT_SENT"
	writeLedgerRow(t, e, id, "op_s", report)
	out = e.mustRun("status", "--team", id)
	has(t, out, "--resend", "放开后给回原来的补投命令")
	hasNot(t, out, stuckHint, "放开后不再提卡锁")
	hasNot(t, out, steps, "放开后步骤消失")
	report.Delivery, report.At = "SENT", stallAt(time.Minute)
	writeLedgerRow(t, e, id, "op_s", report)
	out = quiet("送达后")
	hasNot(t, out, "的回报还没送到", "提示消失")
	hasNot(t, out, "WAITING  op_s/O1-000", "请求结清")
	// 恢复前没送到的旧 DONE 不是这一轮的：照报停工，也不拿它说“不要重新派活”。
	for _, m := range []message{
		{At: stallAt(50 * time.Minute), Req: "op_r/O1-000", From: "O1", To: "A1", Title: "派单", Delivery: "SENT", Fields: map[string]string{"reply": "async", "handoff": "h"}},
		{At: stallAt(45 * time.Minute), Req: "op_r/A1-000", From: "A1", To: "O1", Title: "完成", Delivery: "NOT_SENT", Fields: map[string]string{"status": "DONE", "responds_to": "op_r/O1-000", "handoff": "h"}},
		{At: stallAt(40 * time.Minute), Req: "op_r/A1-001", From: "A1", To: "O1", Title: "受阻", Delivery: "SENT", Fields: map[string]string{"status": "BLOCKED", "responds_to": "op_r/O1-000", "handoff": "h"}},
		{At: stallAt(20 * time.Minute), Req: "op_r/O1-001", From: "O1", To: "A1", Title: "续", Delivery: "SENT", Fields: map[string]string{"resumes": "op_r/A1-001", "handoff": "h"}},
	} {
		writeLedgerRow(t, e, id, "op_r", m)
	}
	out = e.mustRun("status", "--team", id)
	has(t, out, "仍未回报请求 op_r/O1-000", "恢复后停着要报")
	hasNot(t, out, "的回报还没送到", "旧回报不提示在等")
	has(t, out, "这是恢复前的旧回报，不用补投", "说明为什么不管它")
	hasNot(t, out, "--resend", "不再叫人去送")
	hasNot(t, e.mustRun("attention"), "op_r/A1-000", "attention 同一判断")
	// 结果不明的可能已经送到了，照旧要人核对。
	writeLedgerRow(t, e, id, "op_r", message{At: stallAt(45 * time.Minute), Req: "op_r/A1-000", From: "A1", To: "O1", Title: "完成", Delivery: "UNKNOWN",
		Fields: map[string]string{"status": "DONE", "responds_to": "op_r/O1-000", "handoff": "h"}})
	has(t, e.mustRun("status", "--team", id), "仍为 UNKNOWN", "核对提示照旧")
	has(t, e.mustRun("attention"), "op_r/A1-000", "结果不明仍列出")
}
