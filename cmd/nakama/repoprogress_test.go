package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// repoEnv：同仓两个编组。a 带 Advisor，是查询方；b 是被查方，任务台账由用例直接写。
type repoEnv struct {
	*tenv
	t    *testing.T
	a, b string
	now  time.Time
}

func newRepoEnv(t *testing.T) *repoEnv {
	t.Helper()
	t.Setenv("NAKAMA_LANG", "zh")
	e, a, _ := sendSetup(t, true)
	t.Setenv("FAKE_ANCHOR_PANE", "w0:p99")
	e.mustRun("up")
	b := newStore().findByAnchor("w0:p99")
	e.mustRun("init", "--team", b)
	t.Setenv("HERDR_PANE_ID", string(mustLoad(t, a).role("O1").Pane))
	return &repoEnv{tenv: e, t: t, a: a, b: b, now: time.Now().UTC()}
}

func (x *repoEnv) dir(team, task string) string {
	return filepath.Join(mustLoad(x.t, team).TaskDir, task)
}

// at 给台账行标“几分钟前”。
func (x *repoEnv) at(m message, minutes int) message {
	m.At = x.now.Add(-time.Duration(minutes) * time.Minute).Format(time.RFC3339)
	return m
}

func (x *repoEnv) put(team, task string, rows ...message) {
	x.t.Helper()
	sub := x.dir(team, task)
	if err := os.MkdirAll(sub, 0o700); err != nil {
		x.t.Fatal(err)
	}
	var b strings.Builder
	for _, m := range rows {
		line, _ := json.Marshal(m)
		b.Write(line)
		b.WriteByte('\n')
		_, inst, _ := strings.Cut(m.Req, "/")
		body := filepath.Join(sub, inst+".md")
		if _, err := os.Stat(body); err != nil {
			os.WriteFile(body, []byte("[header]\n正文机密\n"), 0o600)
		}
	}
	if err := os.WriteFile(filepath.Join(sub, ledgerName), []byte(b.String()), 0o600); err != nil {
		x.t.Fatal(err)
	}
}

func (x *repoEnv) body(team, task, inst, text string) {
	x.t.Helper()
	sub := x.dir(team, task)
	os.MkdirAll(sub, 0o700)
	os.WriteFile(filepath.Join(sub, inst+".md"), []byte("[header]\n"+text), 0o600)
}

func row(req, from, to, title string, fields map[string]string) message {
	return message{Req: req, From: from, To: to, Title: title, Delivery: "SENT", File: req, Fields: fields}
}

func handoff(req, to, v string, extra ...string) message {
	f := map[string]string{"handoff": v, "reply": "async"}
	for i := 0; i < len(extra); i += 2 {
		f[extra[i]] = extra[i+1]
	}
	return row(req, "O1", to, "派单", f)
}

func report(req, from, responds, status, title string) message {
	return row(req, from, "O1", title, map[string]string{"status": status, "responds_to": responds, "handoff": "h1"})
}

// reviewed 写一个“交接、完成、送审、结论”的任务。
func (x *repoEnv) reviewed(team, task, result string, minutes int) []message {
	x.t.Helper()
	p := task + "/"
	x.body(team, task, "A1-001", "```nakama-evidence\n{\"id\":\"rv\",\"result\":\""+result+"\",\"check\":\"c\",\"env\":\"review\"}\n```\n")
	rows := []message{
		x.at(handoff(p+"O1-001", "W1", "h1"), minutes+30),
		x.at(report(p+"W1-001", "W1", p+"O1-001", "DONE", "完成："+task), minutes+20),
		x.at(row(p+"O1-002", "O1", "A1", "送审", map[string]string{"reviews": p + "O1-001", "reply": "async"}), minutes+10),
		x.at(row(p+"A1-001", "A1", "O1", "审查："+task, map[string]string{"status": "DONE", "responds_to": p + "O1-002"}), minutes),
	}
	x.put(team, task, rows...)
	return rows
}

func (x *repoEnv) repo(args ...string) string {
	x.t.Helper()
	return x.mustRun(append([]string{"status", "--repo"}, args...)...)
}

type repoDoc struct {
	Teams []struct {
		TeamID    string            `json:"team_id"`
		Closed    *bool             `json:"closed"`
		Attention []json.RawMessage `json:"attention"`
		Tasks     []struct {
			Name     string        `json:"task_id"`
			Messages int           `json:"messages"`
			Open     int           `json:"open"`
			Progress *taskProgress `json:"progress"`
		} `json:"tasks"`
	} `json:"teams"`
	Errors []jsonError `json:"errors"`
}

func (x *repoEnv) doc(args ...string) (repoDoc, string) {
	x.t.Helper()
	ok, out, stderr := x.runSplit(append([]string{"status", "--repo", "--json"}, args...)...)
	if !ok {
		x.t.Fatal(stderr)
	}
	var d repoDoc
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		x.t.Fatal(err)
	}
	return d, out
}

func (d repoDoc) team(id string) (i int) {
	for i = range d.Teams {
		if d.Teams[i].TeamID == id {
			return i
		}
	}
	return -1
}

func (d repoDoc) progress(team, task string) *taskProgress {
	i := d.team(team)
	if i < 0 {
		return nil
	}
	for _, k := range d.Teams[i].Tasks {
		if k.Name == task {
			return k.Progress
		}
	}
	return nil
}

// block 取文本里某编组的那一段。
func block(t *testing.T, out, team string) string {
	t.Helper()
	_, rest, ok := strings.Cut(out, "repo team="+team+" ")
	if !ok {
		t.Fatalf("没有编组 %s：\n%s", team, out)
	}
	rest, _, _ = strings.Cut(rest, "repo team=")
	return rest
}

func TestRepoProgressTasks(t *testing.T) {
	x := newRepoEnv(t)
	failed := x.reviewed(x.b, "fix", "fail", 40)
	x.put(x.b, "fix", append(failed, x.at(handoff("fix/O1-003", "W1", "h2", "rework", "1"), 12))...)
	x.reviewed(x.b, "ship", "pass", 1) // 最新，但已通过无未结请求，排末尾
	x.put(x.b, "talk", x.at(row("talk/O1-001", "O1", "A1", "咨询", map[string]string{"reply": "async"}), 5))

	out := block(t, x.repo(), x.b)
	has(t, out, "  任务 fix：第 1 次返工；审查累计未过 1 次，当前未过\n    fix/O1-003：等 W1 回报，已 12 分钟\n    最近回报：A1「审查：fix」", "返工任务")
	has(t, out, "  任务 talk：轮次与审查未知\n    talk/O1-001：等 A1 回报，已 5 分钟\n", "没有执行交接")
	has(t, out, "  任务 ship：首次实施；审查累计未过 0 次，当前通过；审查已通过，无未结请求\n", "通过")
	if strings.Index(out, "任务 ship") < strings.Index(out, "任务 fix") || strings.Index(out, "任务 ship") < strings.Index(out, "任务 talk") {
		t.Fatal("已通过无未结的应排末尾：\n" + out)
	}
	hasNot(t, out, "正文机密", "不带正文")

	d, raw := x.doc()
	p := d.progress(x.b, "fix")
	eq(t, *p.Rework, 1, "rework")
	eq(t, *p.ReviewsFailed, 1, "failed")
	eq(t, *p.Review, "failed", "review")
	eq(t, len(p.Open), 1, "open")
	eq(t, p.Open[0].Req+" "+p.Open[0].Member+" "+p.Open[0].State, "fix/O1-003 W1 WAITING", "open 项")
	eq(t, *p.Open[0].Since, x.now.Add(-12*time.Minute).Format(time.RFC3339), "since")
	eq(t, p.LastReport.Req+" "+p.LastReport.From+" "+p.LastReport.Title, "fix/A1-001 A1 审查：fix", "last_report")
	q := d.progress(x.b, "talk")
	if q.Rework != nil || q.ReviewsFailed != nil || q.Review != nil || q.LastReport != nil {
		t.Fatalf("未知应为 null：%+v", q)
	}
	eq(t, *d.Teams[d.team(x.b)].Closed, false, "closed")
	for _, secret := range []string{"正文机密", `"command"`, "nakama send", "pane read", "agent read"} {
		hasNot(t, raw, secret, "JSON 不含正文与命令")
	}
}

func TestRepoProgressEnglishAndOldRules(t *testing.T) {
	x := newRepoEnv(t)
	x.reviewed(x.b, "ship", "pass", 3)
	t.Setenv("NAKAMA_LANG", "en")
	has(t, x.repo(), "  task ship: First implementation; review failed 0 time(s) so far, now passed; review passed, no open requests\n", "英文")

	// 规则里没有 rework 的旧编组不会标返工，次数算不准。
	team := mustLoad(t, x.b)
	files, err := newStore().readRules(team)
	if err != nil || !strings.Contains(files["protocol"], "--set rework=") {
		t.Fatal("当前规则应启用返工标记", err)
	}
	files["protocol"] = strings.ReplaceAll(files["protocol"], "--set rework=", "--set x=")
	if err := newStore().saveRules(x.b, files); err != nil {
		t.Fatal(err)
	}
	setTeamField(t, x.b, "protocol_version", files.protocolSHA())
	setTeamField(t, x.b, "rules_sha256", files.digest())
	has(t, x.repo(), "task ship: round and review unknown; no open requests", "旧规则")
}

func TestRepoProgressRequestStates(t *testing.T) {
	x := newRepoEnv(t)
	other := x.a + ":O1"
	paused := []message{
		x.at(handoff("p/O1-001", "W1", "h1"), 90),
		x.at(report("p/W1-001", "W1", "p/O1-001", "CONTEXT_READY", "停下"), 50),
	}
	x.put(x.b, "paused", strip(paused, "p/", "paused/")...)
	resumed := strip(paused, "p/", "resumed/")
	resumed = append(resumed, x.at(row("resumed/O1-002", "O1", "W1", "恢复", map[string]string{"resumes": "resumed/W1-001", "handoff": "h1", "execution_request": "resumed/O1-001"}), 7))
	x.put(x.b, "resumed", resumed...)
	x.put(x.b, "blocked",
		x.at(handoff("blocked/O1-001", "W1", "h1"), 60),
		x.at(report("blocked/W1-001", "W1", "blocked/O1-001", "BLOCKED", "受阻"), 25))
	x.put(x.b, "gone",
		x.at(handoff("gone/O1-001", "W1", "h1"), 60),
		x.at(row("gone/O1-002", "O1", "W1", "取消", map[string]string{"cancels": "gone/O1-001", "reply": "async", "handoff": "h1"}), 50),
		x.at(report("gone/W1-001", "W1", "gone/O1-002", "DONE", "已停"), 40),
		x.at(handoff("gone/O1-003", "W1", "h2"), 30),
		x.at(handoff("gone/O1-004", "W1", "h3", "replaces", "gone/O1-003"), 20))
	unknown, unsent := handoff("unsure/O1-001", "W1", "h1"), handoff("unsure/O1-002", "W1", "h2")
	unknown.Delivery, unsent.Delivery = "UNKNOWN", "NOT_SENT"
	x.put(x.b, "unsure", x.at(unknown, 9), x.at(unsent, 8))
	cross := func(req string) message {
		return x.at(row(req, "O1", other, "问", map[string]string{"reply": "async", "to_team": x.a}), 15)
	}
	x.put(x.b, "cross", cross("cross/O1-001"), cross("cross/O1-002"))
	x.body(x.b, inboxDirName, "seed", "x")
	line, _ := json.Marshal(x.at(message{Req: "c/O1-009", From: other, To: "O1", Title: "受阻", Delivery: "SENT", File: "x",
		Fields: map[string]string{"status": "BLOCKED", "responds_to": "cross/O1-002"}}, 4))
	os.WriteFile(filepath.Join(x.dir(x.b, inboxDirName), ledgerName), append(line, '\n'), 0o600)

	out := block(t, x.repo(), x.b)
	for _, want := range []string{
		"paused/O1-001：W1 暂停，等 O1 处理，已 50 分钟",
		"resumed/O1-001：等 W1 回报，已 7 分钟",
		"blocked/O1-001：W1 受阻，等 O1 处理，已 25 分钟",
		"gone/O1-004：等 W1 回报，已 20 分钟",
		"unsure/O1-001：发给 W1 的投递结果待核对，已 9 分钟",
		"unsure/O1-002：发给 W1 的请求待补投，已 8 分钟",
		"cross/O1-001：等编组 " + x.a + " 的 O1 回复，已 15 分钟",
		"cross/O1-002：编组 " + x.a + " 的 O1 受阻，等 O1 处理，已 4 分钟",
	} {
		has(t, out, "    "+want+"\n", "状态")
	}
	for _, gone := range []string{"gone/O1-001：", "gone/O1-002：", "gone/O1-003："} {
		hasNot(t, out, gone, "已取消、已替代、已答复不列")
	}
	eq(t, strings.Count(out, "unsure/O1-001："), 1, "不重复列")

	has(t, out, "  需关注：blocked W1 blocked/O1-001，已 25 分钟\n", "沿用 attention")
	d, raw := x.doc()
	hasNot(t, raw, `"command"`, "投影不含命令")
	hasNot(t, raw, "W1-001.md", "投影不含路径")
	if len(d.Teams[d.team(x.b)].Attention) == 0 {
		t.Fatal("JSON 应带 attention")
	}
	states := []string{}
	for _, task := range []string{"paused", "resumed", "blocked", "unsure"} {
		for _, o := range d.progress(x.b, task).Open {
			states = append(states, o.State)
		}
	}
	eq(t, strings.Join(states, " "), "PAUSED WAITING BLOCKED UNKNOWN NOT_SENT", "JSON 状态")
}

func strip(rows []message, from, to string) []message {
	out := []message{}
	for _, m := range rows {
		m.Req = strings.Replace(m.Req, from, to, 1)
		f := map[string]string{}
		for k, v := range m.Fields {
			f[k] = strings.Replace(v, from, to, 1)
		}
		m.Fields = f
		out = append(out, m)
	}
	return out
}

func TestRepoProgressVisibility(t *testing.T) {
	x := newRepoEnv(t)
	x.reviewed(x.b, "ship", "pass", 3)
	a, b := mustLoad(t, x.a), mustLoad(t, x.b)
	for name, pane := range map[string]string{"Owner": string(a.role("O1").Pane), "用户终端": "", "别处的 pane": "w9:p9"} {
		t.Setenv("HERDR_PANE_ID", pane)
		has(t, x.repo("--team", x.b), "任务 ship：", name+"可见")
	}
	for name, pane := range map[string]string{"Worker": string(a.role("W1").Pane), "Advisor": string(a.role("A1").Pane), "别组 Worker": string(b.role("W1").Pane)} {
		t.Setenv("HERDR_PANE_ID", pane)
		for _, args := range [][]string{nil, {"--team", x.b}} {
			ok, out, stderr := x.runSplit(append([]string{"status", "--repo"}, args...)...)
			eq(t, ok, true, name)
			has(t, stderr, "进度只给 Owner 看", name)
			for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
				if !strings.HasPrefix(line, "repo team=") {
					t.Fatalf("%s 只应看到编组行：\n%s", name, out)
				}
			}
			d, _ := x.doc(args...)
			for _, team := range d.Teams {
				if team.Closed != nil || team.Attention != nil {
					t.Fatalf("%s：编组新字段应为 null", name)
				}
				for _, k := range team.Tasks {
					if k.Progress != nil {
						t.Fatalf("%s：progress 应为 null", name)
					}
				}
			}
		}
	}
	// --team 指到别的运行时的编组，仍按调用者自己的宿主判断。
	other := asOrca(herdrTeamMap(t, x.a), "orcateam", filepath.Join(x.proj, ".nakama-orca", "orcateam"))
	writeTeamMap(t, newStore().sub("orca"), other)
	t.Setenv("HERDR_PANE_ID", string(a.role("W1").Pane))
	t.Chdir(x.proj)
	_, _, stderr := x.runSplit("status", "--repo", "--team", "orcateam")
	has(t, stderr, "进度只给 Owner 看", "别的运行时")

	// pane 上换了别的终端就确认不了是成员，照常显示。
	w := a.role("W1")
	x.rowDel("@" + string(w.Pane))
	x.rowSet(w.Name, string(w.Pane), "term_other", "pi", "s")
	t.Setenv("HERDR_PANE_ID", string(w.Pane))
	has(t, x.repo(), "任务 ship：", "确认不了时照常显示")
}

func TestRepoProgressBrokenLedgers(t *testing.T) {
	x := newRepoEnv(t)
	x.reviewed(x.b, "good", "pass", 3)
	ledger := func(task string) string { return filepath.Join(x.dir(x.b, task), ledgerName) }
	add := func(task, text string) {
		f, err := os.OpenFile(ledger(task), os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(text + "\n")
		f.Close()
	}
	x.put(x.b, "partial", x.at(handoff("partial/O1-001", "W1", "h1"), 3))
	add("partial", "{坏行机密")
	x.put(x.b, "foreign", x.at(handoff("elsewhere/O1-001", "W1", "h1"), 3))
	x.body(x.b, "allbad", "O1-001", "x")
	os.WriteFile(ledger("allbad"), []byte("坏行机密\n"), 0o600)
	x.body(x.b, "none", "O1-001", "x")

	ok, text, stderr := x.runSplit("status", "--repo")
	eq(t, ok, true, "退出码不变")
	out := block(t, text, x.b)
	for _, want := range []string{
		"任务 partial：台账有 1 行无法使用（首个在第 2 行：无法解析的台账行）；轮次与审查未知\n    partial/O1-001：等 W1 回报",
		"任务 foreign：台账有 1 行无法使用（首个在第 1 行：req 不属于本任务）；轮次与审查未知",
		"任务 allbad：台账有 1 行无法使用（首个在第 1 行：无法解析的台账行）；轮次与审查未知",
		"任务 none：台账缺失；轮次与审查未知",
		"任务 good：首次实施",
	} {
		has(t, out, want, "坏台账")
	}
	hasNot(t, text+stderr, "坏行机密", "不输出坏行原文")

	d, raw := x.doc()
	got := map[string]bool{}
	for _, e := range d.Errors {
		eq(t, e.Code+" "+e.Runtime+" "+e.TeamID, "task_ledger herdr "+x.b, "错误")
		got[e.Message] = true
	}
	for _, task := range []string{"partial", "foreign", "allbad", "none"} {
		eq(t, got[task], true, "errors 含 "+task)
		if p := d.progress(x.b, task); p == nil || p.Review != nil || p.Rework != nil {
			t.Fatalf("%s 应在 tasks[] 且审查未知：%+v", task, p)
		}
	}
	eq(t, len(d.Errors), 4, "好任务不报")
	hasNot(t, raw, "坏行机密", "JSON 不含坏行")
}

// 坏行之外的请求都已答复：坏行可能正是未结请求，不能说没有。
func TestRepoProgressBrokenNeverSettled(t *testing.T) {
	x := newRepoEnv(t)
	x.reviewed(x.b, "part", "pass", 3)
	f, err := os.OpenFile(filepath.Join(x.dir(x.b, "part"), ledgerName), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("{坏行\n")
	f.Close()
	out := block(t, x.repo(), x.b)
	has(t, out, "任务 part：台账有 1 行无法使用", "列出")
	for _, claim := range []string{"无未结请求", "已通过", "当前通过"} {
		hasNot(t, out, claim, "不给肯定结论")
	}
	d, raw := x.doc()
	p := d.progress(x.b, "part")
	if p == nil || p.Open != nil || p.Review != nil {
		t.Fatalf("open 与 review 应为 null：%+v", p)
	}
	has(t, raw, `"open":null`, "JSON")
}

func TestRepoProgressLatestReportStaysInTeam(t *testing.T) {
	x := newRepoEnv(t)
	x.put(x.b, "op",
		x.at(handoff("op/O1-001", "W1", "h1"), 30),
		x.at(report("op/W1-001", "W1", "op/O1-001", "BLOCKED", "受阻：环境"), 20),
		x.at(row("op/O1-002", "O1", x.a+":O1", "跨组答复", map[string]string{"status": "DONE", "responds_to": "z/O1-001", "to_team": x.a}), 10))
	out := block(t, x.repo(), x.b)
	has(t, out, "最近回报：W1「受阻：环境」", "组内回报")
	hasNot(t, out, "跨组答复", "跨组答复不算")
}

func TestRepoProgressSending(t *testing.T) {
	x := newRepoEnv(t)
	app := x.spawnApp(&[][]string{})
	lock := app.attemptLockPath(x.b, "op/O1-001")
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		t.Fatal(err)
	}
	for delivery, idle := range map[string]string{"UNKNOWN": "发给 W1 的投递结果待核对", "NOT_SENT": "发给 W1 的请求待补投"} {
		m := handoff("op/O1-001", "W1", "h1")
		m.Delivery = delivery
		x.put(x.b, "op", x.at(m, 1))
		state := func() string {
			d, _ := x.doc()
			return d.progress(x.b, "op").Open[0].State
		}
		release := holdFlock(t, lock, syscall.LOCK_EX)
		has(t, x.repo(), "op/O1-001：正在发给 W1，", delivery+" 持锁")
		eq(t, state(), "SENDING", delivery+" 持锁")
		release()
		has(t, x.repo(), "op/O1-001："+idle+"，", delivery+" 锁已释放")
		eq(t, state(), delivery, delivery+" 锁已释放")
	}
}

// 锁探测与台账重读之间状态变了：轮次、未结请求、最近回报、坏行都取重读的那一份。
func TestRepoProgressRereadAfterProbe(t *testing.T) {
	x := newRepoEnv(t)
	app := x.spawnApp(&[][]string{})
	lock := app.attemptLockPath(x.b, "op/O1-001")
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		t.Fatal(err)
	}
	row := func(to, delivery string) message {
		m := handoff("op/O1-001", to, "h1")
		m.Delivery = delivery
		return x.at(m, 1)
	}
	// look 从 first 这份台账开始查询，between 在探测之后、重读之前执行。
	look := func(first message, between func()) (taskReport, map[string]string) {
		t.Helper()
		x.put(x.b, "op", first)
		app.hookAfterProbe = between
		view := app.collectTeam(mustLoad(t, x.b), statusOpts{})
		problems, _, _ := app.repoProgress(view)
		return view.Tasks[0], problems
	}
	open := func(r taskReport) string {
		out := []string{}
		for _, o := range r.Progress.Open {
			out = append(out, o.Member+" "+o.State)
		}
		return strings.Join(out, ",")
	}

	done := x.at(report("op/W1-001", "W1", "op/O1-001", "DONE", "完成：快"), 0)
	r, _ := look(row("W1", "UNKNOWN"), func() { x.put(x.b, "op", row("W1", "SENT"), done) })
	eq(t, open(r), "", "送达并已回报")
	eq(t, r.Progress.LastReport.Title, "完成：快", "最近回报")
	eq(t, *r.Progress.Review, "not_started", "轮次与审查")

	r, _ = look(row("W1", "NOT_SENT"), func() { x.put(x.b, "op", row("W1", "NOT_SENT"), row("W2", "SENT")) })
	eq(t, open(r), "W2 WAITING", "改投已送达")

	var release func()
	r, _ = look(row("W1", "NOT_SENT"), func() {
		release = holdFlock(t, lock, syscall.LOCK_EX)
		x.put(x.b, "op", row("W1", "NOT_SENT"), row("W2", "UNKNOWN"))
	})
	eq(t, open(r), "W2 SENDING", "探测之后才开始的改投")
	release()

	release = holdFlock(t, lock, syscall.LOCK_EX)
	r, _ = look(row("W1", "NOT_SENT"), func() { release() })
	eq(t, open(r), "W1 SENDING", "探测时仍在发送")

	_, problems := look(row("W1", "UNKNOWN"), func() {
		os.WriteFile(filepath.Join(x.dir(x.b, "op"), ledgerName), []byte("坏行\n"), 0o600)
	})
	if problems["op"] == "" {
		t.Fatal("坏行诊断应取重读的台账")
	}
}

func (x *repoEnv) closePane(team, key string) {
	x.rowDel("@" + string(mustLoad(x.t, team).role(key).Pane))
	x.rowDel(mustLoad(x.t, team).role(key).Name)
}

func TestRepoProgressClosedTeams(t *testing.T) {
	x := newRepoEnv(t)
	x.reviewed(x.b, "ship", "pass", 3)
	x.body(x.b, "lost", "O1-001", "x")
	gone := []string{}
	for _, key := range mustLoad(t, x.b).members() {
		gone = append(gone, string(mustLoad(t, x.b).role(key).Pane))
	}
	t.Setenv("FAKE_CLOSED_PANES", strings.Join(gone, ","))
	x.closePane(x.b, "W1")
	d, _ := x.doc()
	if c := d.Teams[d.team(x.b)].Closed; c != nil && *c {
		t.Fatal("Owner 还在，不算全关")
	}
	has(t, x.repo(), "repo team="+x.b+" ", "部分关闭照列")

	x.closePane(x.b, "O1")
	// 读不到不能当作已关闭。
	t.Setenv("FAKE_CLOSED_PANES", "")
	t.Setenv("FAKE_PANE_QUERY_FAIL", strings.Join(gone, "=1;")+"=1")
	d, _ = x.doc()
	if c := d.Teams[d.team(x.b)].Closed; c != nil {
		t.Fatalf("读不到应为 null：%v", *c)
	}
	has(t, x.repo(), "repo team="+x.b+" ", "读不到照列")
	t.Setenv("FAKE_PANE_QUERY_FAIL", "")
	t.Setenv("FAKE_CLOSED_PANES", strings.Join(gone, ","))

	d, _ = x.doc()
	c := d.Teams[d.team(x.b)].Closed
	if c == nil || !*c {
		t.Fatalf("全关应为 true：%v", c)
	}
	out := x.repo()
	hasNot(t, out, "repo team="+x.b+" ", "全关不逐个列")
	has(t, out, "另有 1 个编组的成员 pane 已全部关闭，未列出。", "数量")
	has(t, out, "已关闭编组 "+x.b+" 任务 lost：台账缺失", "错误仍写出")
	has(t, out, "repo team="+x.a+" ", "其他照常")
}

func TestRepoProgressOrder(t *testing.T) {
	x := newRepoEnv(t)
	x.reviewed(x.a, "old", "pass", 3)
	x.reviewed(x.b, "new", "pass", 3)
	later := time.Now().Add(time.Hour)
	filepath.WalkDir(x.dir(x.b, "new"), func(p string, _ fs.DirEntry, _ error) error { return os.Chtimes(p, later, later) })
	out := x.repo()
	if strings.Index(out, "repo team="+x.b) > strings.Index(out, "repo team="+x.a) {
		t.Fatal("最近活动的编组在前：\n" + out)
	}
	w := mustLoad(t, x.a).role("W1")
	x.rowDel("@" + string(w.Pane))
	x.rowSet(w.Name, string(w.Pane), w.Identity.TerminalID, "pi", "s-w")
	path := newStore().file(x.a)
	raw, _ := os.ReadFile(path)
	var m map[string]any
	json.Unmarshal(raw, &m)
	m["roles"].(map[string]any)["W1"].(map[string]any)["identity"].(map[string]any)["session"] = "s-w"
	raw, _ = json.Marshal(m)
	os.WriteFile(path, raw, 0o600)
	t.Setenv("FAKE_WORKING_SUFFIX", w.Name)
	out = x.repo()
	if strings.Index(out, "repo team="+x.a) > strings.Index(out, "repo team="+x.b) {
		t.Fatal("有成员在干活的编组在前：\n" + out)
	}
}

// treeState 记录目录树里每一项的类型、内容与修改时间。
func treeState(t *testing.T, roots ...string) string {
	t.Helper()
	var b strings.Builder
	for _, root := range roots {
		filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				t.Fatal(err)
			}
			fi, _ := d.Info()
			data := []byte{}
			if fi.Mode().IsRegular() {
				data, _ = os.ReadFile(p)
			}
			b.WriteString(p + " " + fi.Mode().String() + " " + fi.ModTime().Format(time.RFC3339Nano) + " " + string(data) + "\n")
			return nil
		})
	}
	return b.String()
}

func TestRepoProgressReadOnly(t *testing.T) {
	x := newRepoEnv(t)
	x.reviewed(x.b, "ship", "pass", 3)
	unsent := handoff("wait/O1-001", "W1", "h1")
	unsent.Delivery = "NOT_SENT"
	x.put(x.b, "wait", x.at(unsent, 3))
	roots := []string{os.Getenv("HERDR_PLUGIN_STATE_DIR"), mustLoad(t, x.a).TaskDir, mustLoad(t, x.b).TaskDir}
	before := treeState(t, roots...)
	inputs := len(x.argvs())
	x.repo()
	x.repo("--json")
	eq(t, treeState(t, roots...), before, "状态目录与任务目录不变")
	for _, v := range x.argvs()[inputs:] {
		switch strings.Join(v[:min(2, len(v))], " ") {
		case "agent prompt", "agent send", "pane send-text", "pane send-keys", "pane run":
			t.Fatalf("不应有输入：%v", v)
		}
	}
}

// 有待接回的 Rex 编组且输出是前台终端时，普通 status 会写提示标记；--repo 不能写。
func TestRepoProgressSkipsRebindHint(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRebooted()
	withHumanOutput(t, true)
	roots := []string{os.Getenv("HERDR_PLUGIN_STATE_DIR"), fmt.Sprint(e.rexTeamMap(t, id)["task_dir"])}
	before, inputs := treeState(t, roots...), rexSendCount(e)
	out := e.mustRun("status", "--repo", "--team", id)
	has(t, out, "repo team="+id+" ", "列出")
	hasNot(t, out, hintText, "不提示")
	e.mustRun("status", "--repo", "--team", id, "--json")
	eq(t, treeState(t, roots...), before, "状态目录与任务目录不变")
	eq(t, rexSendCount(e), inputs, "没有输入")
	has(t, e.mustRun("status", "--team", id), hintText, "对照：普通 status 照常提示")
	if _, err := os.Stat(rexHintMark()); err != nil {
		t.Fatal("对照：普通 status 写标记")
	}
}
