package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

// runSplit 分开收集 stdout 与 stderr。
func (e *tenv) runSplit(args ...string) (bool, string, string) {
	var out, errb syncBuf
	a := &app{stdout: &out, stderr: &errb, root: e.repoRoot, st: newStore()}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	defer a.unlockAll()
	err := a.dispatch(args)
	return err == nil, out.String(), errb.String()
}

// runNotify 装上通知记录器与派生记录器。
func (e *tenv) runNotify(notes *[]string, spawns *[][]string, args ...string) (bool, string) {
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore()}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	a.notify = func(title, body string) { *notes = append(*notes, title+" | "+body) }
	if spawns != nil {
		a.spawn = func(args []string) error { *spawns = append(*spawns, args); return nil }
	}
	defer a.unlockAll()
	err := a.dispatch(args)
	return err == nil, buf.String()
}

type statusDoc struct {
	Schema int              `json:"schema"`
	Teams  []map[string]any `json:"teams"`
	Items  []attentionItem  `json:"items"`
	Errors []jsonError      `json:"errors"`
}

func parseDoc(t *testing.T, out string) statusDoc {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(out))
	var d statusDoc
	if err := dec.Decode(&d); err != nil || dec.More() || d.Schema != 1 || d.Errors == nil {
		t.Fatalf("stdout 须恰好一个 JSON 对象：%v\n%s", err, out)
	}
	return d
}

func errorCodes(d statusDoc) string {
	var c []string
	for _, x := range d.Errors {
		c = append(c, x.Code)
	}
	return strings.Join(c, ",")
}

func TestStatusJSONNoTeamAndErrors(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	ok, out, _ := e.runSplit("status", "--json")
	d := parseDoc(t, out)
	eq(t, ok, true, "没有编组")
	eq(t, len(d.Teams)+len(d.Errors), 0, "空")
	has(t, out, `"teams":[]`, "空数组而非 null")

	for _, c := range []struct {
		args []string
		code string
		ok   bool
	}{
		{[]string{"status", "--json", "--bogus"}, "bad_argument", false},
		{[]string{"status", "--json", "--team"}, "bad_argument", false},
		{[]string{"status", "--json", "--team", "nope"}, "team_not_found", true},
	} {
		ok, out, stderr := e.runSplit(c.args...)
		d := parseDoc(t, out)
		eq(t, ok, c.ok, strings.Join(c.args, " "))
		eq(t, errorCodes(d), c.code, strings.Join(c.args, " "))
		has(t, stderr, "ERROR:", "错误仍写 stderr")
	}

	t.Setenv("NAKAMA_RUNTIME", "bogus")
	for _, args := range [][]string{{"status", "--json"}, {"status", "--json", "--team", "x"}} {
		ok, out, _ := e.runSplit(args...)
		eq(t, ok, false, "非法运行时")
		eq(t, errorCodes(parseDoc(t, out)), "bad_runtime", "非法运行时")
	}
	t.Setenv("NAKAMA_RUNTIME", "")

	t.Chdir(t.TempDir())
	ok, out, _ = e.runSplit("status", "--json", "--repo")
	eq(t, ok, false, "git 外")
	eq(t, errorCodes(parseDoc(t, out)), "repo_base", "git 外")
}

func TestStatusJSONTeamsCorruptAndLanguageNeutral(t *testing.T) {
	e, id, body := sendSetup(t, true)
	e.mustRun("send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "派单：x", "--file", body, "--reply", "async")

	ok, out, _ := e.runSplit("status", "--json")
	eq(t, ok, true, "健康")
	d := parseDoc(t, out)
	eq(t, len(d.Teams), 1, "一个编组")
	team := d.Teams[0]
	eq(t, team["team_id"], any(id), "team_id")
	eq(t, team["runtime"], any("herdr"), "runtime")
	eq(t, team["pending"], nil, "无 pending")
	members := team["members"].([]any)
	eq(t, len(members), 3, "成员")
	o1 := members[0].(map[string]any)
	ctx := o1["context"].(map[string]any)
	eq(t, ctx["used"], nil, "未知读数为 null")
	eq(t, ctx["percent"], nil, "未知读数为 null")
	eq(t, o1["idle_minutes"], nil, "未知闲置为 null")
	eq(t, o1["stalled"], nil, "未停滞")
	for _, secret := range []string{e.ident("O1").TerminalID, `"session":`, "正文第一行"} {
		hasNot(t, out, secret, "不输出身份与正文")
	}
	item := team["tasks"].([]any)[0].(map[string]any)["items"].([]any)[0].(map[string]any)
	eq(t, item["state"], any("WAITING"), "状态枚举")

	t.Setenv("NAKAMA_LANG", "en")
	_, en, _ := e.runSplit("status", "--json")
	t.Setenv("NAKAMA_LANG", "zh")
	eq(t, en, out, "枚举不随语言变化")

	_, repo, _ := e.runSplit("status", "--json", "--repo", "--team", id)
	eq(t, len(parseDoc(t, repo).Teams), 1, "--repo 返回同样的对象")

	writeFile(t, newStore().file("zzz-broken"), []byte("{broken"))
	ok, out, _ = e.runSplit("status", "--json")
	d = parseDoc(t, out)
	eq(t, ok, true, "单个损坏不影响整体")
	eq(t, len(d.Teams), 1, "其余照常列出")
	eq(t, errorCodes(d), "team_invalid", "损坏项")
	eq(t, d.Errors[0].TeamID, "zzz-broken", "损坏项")
	ok, out, _ = e.runSplit("status", "--json", "--team", "zzz-broken")
	eq(t, ok, false, "指定损坏编组失败")
	eq(t, errorCodes(parseDoc(t, out)), "team_invalid", "指定损坏编组")

	// 两个运行时里同名编组：都列出；--team 要求消歧。
	raw, _ := os.ReadFile(newStore().file(id))
	var m map[string]any
	json.Unmarshal(raw, &m)
	m["schema_version"], m["runtime"], m["spec_version"] = 7, "rex", "1"
	delete(m, "task_dir")
	b, _ := json.Marshal(m)
	writeFile(t, newStore().sub("rex").file(id), b)
	_, out, _ = e.runSplit("status", "--json")
	d = parseDoc(t, out)
	eq(t, len(d.Teams), 2, "两个运行时")
	eq(t, d.Teams[1]["runtime"], any("rex"), "runtime")
	ok, out, _ = e.runSplit("status", "--json", "--team", id)
	eq(t, ok, false, "同名需消歧")
	eq(t, errorCodes(parseDoc(t, out)), "team_ambiguous", "同名需消歧")
}

func holdFlock(t *testing.T, path string, how int) func() {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o700)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		t.Fatal(err)
	}
	return func() { f.Close() }
}

// 探测持有共享锁的瞬间，后台补投仍能取得等待者锁。
func TestWaiterSurvivesProbe(t *testing.T) {
	e := newEnv(t)
	a := e.spawnApp(&[][]string{})
	path := a.waiterLockPath("resend-op/O1-000")
	eq(t, flockHeld(path), false, "无文件即无人")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("探测不得建文件")
	}
	release := holdFlock(t, path, syscall.LOCK_SH)
	go func() { time.Sleep(80 * time.Millisecond); release() }()
	rel, ok := a.tryWaiter("resend-op/O1-000")
	eq(t, ok, true, "短暂持有的探测锁不导致丢补投")
	eq(t, flockHeld(path), true, "持有中可探测")
	rel()
	eq(t, flockHeld(path), false, "释放后")
}

func attentionKinds(d statusDoc) []string {
	var out []string
	for _, x := range d.Items {
		s := x.Kind
		if x.Reason != nil && x.Kind == "rebind_needed" {
			s += ":" + *x.Reason
		}
		if x.Member != nil {
			s += "@" + *x.Member
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

func TestAttention(t *testing.T) {
	e, id, _ := sendSetup(t, true)
	attention := func() statusDoc {
		ok, out, stderr := e.runSplit("attention", "--json")
		if !ok {
			t.Fatalf("attention: %s", stderr)
		}
		return parseDoc(t, out)
	}
	eq(t, len(attention().Items), 0, "健康编组无事项")
	has(t, e.mustRun("attention"), "没有需要处理的事项。", "文本明确说明")

	ident := e.ident("A1")
	e.rowDel("@" + ident.PaneID)
	e.rowSet(e.str("roles", "A1", "name"), ident.PaneID, ident.TerminalID, ident.Kind, "s-a1")
	e.stateSet(func(m map[string]any) {
		m["roles"].(map[string]any)["A1"].(map[string]any)["identity"].(map[string]any)["session"] = "s-a1"
	})
	old := stallThreshold
	stallThreshold = 0
	t.Cleanup(func() { stallThreshold = old })
	at := stallAt(time.Minute)
	async := map[string]string{"reply": "async", "handoff": "h1"}
	row := func(m message) { m.At = at; writeLedgerRow(t, e, id, "op", m) }
	row(message{Req: "op/O1-000", From: "O1", To: "A1", Title: "秘密标题", Delivery: "SENT", Fields: async})
	row(message{Req: "op/O1-001", From: "O1", To: "W1", Title: "x", Delivery: "SENT", Fields: async})
	row(message{Req: "op/W1-000", From: "W1", To: "O1", Title: "x", Delivery: "SENT",
		Fields: map[string]string{"status": "BLOCKED", "responds_to": "op/O1-001", "handoff": "h1"}})
	row(message{Req: "op/O1-002", From: "O1", To: "W1", Title: "x", Delivery: "NOT_SENT", Note: "compacting", Fields: async})
	row(message{Req: "op/O1-003", From: "O1", To: "W1", Title: "x", Delivery: "UNKNOWN", Note: "in-flight"})
	d := attention()
	eq(t, strings.Join(attentionKinds(d), " "), "blocked@W1 stalled@A1 undelivered@W1 unknown_delivery@W1", "台账事项")
	for _, x := range d.Items {
		if x.Command == "" || x.TeamID != id || x.Runtime != "herdr" {
			t.Fatalf("事项缺字段：%+v", x)
		}
	}
	_, out, _ := e.runSplit("attention")
	hasNot(t, out, "秘密标题", "不含消息标题")

	// 有后台等待者的 NOT_SENT、发送中的消息不列出。
	a := e.spawnApp(&[][]string{})
	r1 := holdFlock(t, a.waiterLockPath("resend-op/O1-002"), syscall.LOCK_EX)
	r2 := holdFlock(t, a.attemptLockPath(id, "op/O1-003"), syscall.LOCK_EX)
	eq(t, strings.Join(attentionKinds(attention()), " "), "blocked@W1 stalled@A1", "进行中的不列出")
	r1()
	r2()
	stallThreshold = time.Hour

	// pending：命令仍持编组锁时不列出；进程已退出的遗留锁照常列出。
	e.stateSet(func(m map[string]any) {
		m["pending"] = map[string]any{"op_id": "1", "role": "W1", "step": "prompt", "delivery": "UNKNOWN"}
	})
	if err := a.lock("team-"+id, "init"); err != nil {
		t.Fatal(err)
	}
	hasNot(t, strings.Join(attentionKinds(attention()), " "), "pending_side_effect", "命令进行中")
	a.unlockAll()
	has(t, strings.Join(attentionKinds(attention()), " "), "pending_side_effect@W1", "未确认副作用")
	e.stateSet(func(m map[string]any) { m["pending"] = nil })

	t.Setenv("FAKE_COMPOSER", claudeAsk)
	has(t, strings.Join(attentionKinds(attention()), " "), "awaiting_user@A1", "读屏识别等待答复")
	t.Setenv("FAKE_COMPOSER", "")

	w1 := e.ident("W1")
	e.rowDel("@" + w1.PaneID)
	e.rowSet(e.str("roles", "W1", "name"), w1.PaneID, "term_other", w1.Kind, "s2")
	has(t, strings.Join(attentionKinds(attention()), " "), "rebind_needed:candidate@W1", "身份候选")
	e.stateSet(func(m map[string]any) { m["roles"].(map[string]any)["A1"].(map[string]any)["stale"] = true })
	has(t, strings.Join(attentionKinds(attention()), " "), "rebind_needed:stale@A1", "stale")

	tm := mustLoad(t, id)
	os.RemoveAll(tm.TaskDir)
	has(t, strings.Join(attentionKinds(attention()), " "), "task_dir_missing", "任务目录丢失")

	writeFile(t, newStore().file("zzz-broken"), []byte("{broken"))
	d = attention()
	eq(t, errorCodes(d), "team_invalid", "损坏编组进 errors")
	if len(d.Items) == 0 {
		t.Fatal("其余编组照常列出")
	}
	ok, out, _ := e.runSplit("attention", "--json", "--bogus")
	eq(t, ok, false, "参数错误")
	eq(t, errorCodes(parseDoc(t, out)), "bad_argument", "参数错误")
}

func TestNotifyBlockedReport(t *testing.T) {
	e, id, body := ccWorkerSetup(t)
	e.mustRun("send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "派单", "--file", body, "--reply", "async")
	var notes []string
	report := []string{"send", "--team", id, "--from", "W1", "--task", "op", "--to", "O1", "--title", "秘密标题", "--file", body, "--status", "BLOCKED", "--responds-to", "op/O1-000"}
	e.runNotify(&notes, nil, append(report, "--no-deliver")...)
	eq(t, len(notes), 0, "--no-deliver 不通知")
	ok, out := e.runNotify(&notes, nil, report...)
	eq(t, ok, true, out)
	eq(t, len(notes), 1, "直接送达通知一次")
	has(t, notes[0], id, "编组")
	has(t, notes[0], "W1 · op/W1-001", "成员与请求号")
	hasNot(t, notes[0], "秘密标题", "不含标题")
	e.runNotify(&notes, nil, "send", "--team", id, "--from", "W1", "--resend", "op/W1-001")
	eq(t, len(notes), 1, "重放已送达的回报不通知")

	// 后台补投送达。
	notes = nil
	t.Setenv("FAKE_WORKING_SUFFIX", "_design")
	e.runNotify(&notes, nil, report...)
	eq(t, len(notes), 0, "未送达不通知")
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	e.runNotify(&notes, nil, "send", "--team", id, "--from", "W1", "--resend", "op/W1-002", "--wait-idle", "5s", "--background")
	eq(t, len(notes), 1, "补投送达通知一次")

	// 配置关闭。
	notes = nil
	e.rawConfig(`{"default_profile":{"notify":false,"owner":"codex/gpt-6.2-sol:high","worker":"cc/haiku:low"}}`)
	e.runNotify(&notes, nil, report...)
	eq(t, len(notes), 0, "notify=false")
}

func TestNotifyCrossTeamBlocked(t *testing.T) {
	e, a, b, body := crossSetup(t)
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	e.mustRun("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步", "--file", body)
	t.Setenv("HERDR_PANE_ID", ownerPane(t, b))
	var notes []string
	ok, out := e.runNotify(&notes, nil, "send", "--team", b, "--task", "tb", "--to-team", a, "--responds-to", "op/O1-000", "--status", "BLOCKED", "--title", "受阻", "--file", body)
	eq(t, ok, true, out)
	eq(t, len(notes), 1, "跨编组回报")
}

func TestNotifyAwaitingUserAndGiveUp(t *testing.T) {
	e, id, body := sendSetup(t, true)
	screen := filepath.Join(e.root, "composer.txt")
	os.WriteFile(screen, []byte(claudeAsk), 0o644)
	t.Setenv("FAKE_COMPOSER_FILE", screen)
	t.Setenv("FAKE_STATUS", "done")
	send := []string{"send", "--team", id, "--from", "O1", "--task", "op", "--to", "A1", "--title", "审查", "--file", body}
	var notes []string
	var spawns [][]string

	// 派生了后台等待者：父进程不通知，子进程进入等待时通知一次，随后送达。
	e.runNotify(&notes, &spawns, send...)
	eq(t, len(spawns), 1, "派生")
	eq(t, len(notes), 0, "由等待者通知")
	go func() { time.Sleep(700 * time.Millisecond); os.WriteFile(screen, nil, 0o644) }()
	ok, out := e.runNotify(&notes, nil, spawns[0]...)
	eq(t, ok, true, out)
	eq(t, len(notes), 1, "一共一次")

	// 没有等待者：通知一次；同一请求手动重投不再通知。
	os.WriteFile(screen, []byte(claudeAsk), 0o644)
	notes = nil
	e.runNotify(&notes, nil, send...)
	eq(t, len(notes), 1, "无等待者")
	e.runNotify(&notes, nil, "send", "--team", id, "--from", "O1", "--resend", "op/O1-001")
	eq(t, len(notes), 1, "重投不重复")

	// 有等待者存活时手动重投不通知。
	e.runNotify(&notes, &spawns, send...)
	a := e.spawnApp(&[][]string{})
	release := holdFlock(t, a.waiterLockPath("resend-op/O1-002"), syscall.LOCK_EX)
	notes = nil
	e.runNotify(&notes, nil, "send", "--team", id, "--from", "O1", "--resend", "op/O1-002")
	eq(t, len(notes), 0, "等待者存活")
	release()

	// 放弃：进入等待通知一次，放弃再通知一次。
	old := awaitingUserCap
	awaitingUserCap = 200 * time.Millisecond
	t.Cleanup(func() { awaitingUserCap = old })
	notes = nil
	e.runNotify(&notes, nil, "send", "--team", id, "--from", "O1", "--resend", "op/O1-002", "--wait-idle", "1s")
	eq(t, len(notes), 2, strings.Join(notes, "\n"))
	has(t, notes[1], "后台补投已放弃", "放弃")

	// 已取消的请求放弃时不通知。
	os.WriteFile(screen, nil, 0o644)
	e.mustRun("send", "--team", id, "--from", "O1", "--task", "op", "--to", "A1", "--title", "取消", "--file", body, "--set", "cancels=op/O1-002")
	notes = nil
	e.runNotify(&notes, nil, "send", "--team", id, "--from", "O1", "--resend", "op/O1-002", "--wait-idle", "1s")
	eq(t, len(notes), 0, "已取消")
	// 参数错误不通知。
	e.runNotify(&notes, nil, "send", "--team", id, "--from", "O1", "--resend", "op/O1-099", "--wait-idle", "1s")
	eq(t, len(notes), 0, "没有这条消息")
}

func TestNotifyTeamUpdateGiveUp(t *testing.T) {
	e, id, _ := ccWorkerSetup(t)
	e.stateSet(func(m map[string]any) {
		m["roles"].(map[string]any)["W1"].(map[string]any)["team_update_pending"] = true
	})
	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	var notes []string
	ok, _ := e.runNotify(&notes, nil, "init", "--team", id, "--wait-idle", "1s")
	eq(t, ok, false, "超时")
	eq(t, len(notes), 1, strings.Join(notes, "\n"))
	has(t, notes[0], "W1", "待投成员")
	notes = nil
	e.runNotify(&notes, nil, "init", "--team", id, "--wait-idle", "nonsense")
	eq(t, len(notes), 0, "参数错误")

	// 等到空闲后、投递前成员又忙了：init 退出 0，但仍通知一次。
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	os.Remove(e.log + ".statusget")
	t.Setenv("NAKAMA_FAKE_STATUS_SEQ", "idle,idle,idle,working")
	ok, out := e.runNotify(&notes, nil, "init", "--team", id, "--wait-idle", "1s")
	eq(t, ok, true, out)
	has(t, out, "[TEAM_UPDATE] 未投递", "前提：投递时又忙")
	eq(t, len(notes), 1, strings.Join(notes, "\n"))
}

func TestAttentionRebindReasons(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	_, out, _ := e.runSplit("attention", "--json")
	has(t, strings.Join(attentionKinds(parseDoc(t, out)), " "), "rebind_needed:resumable@W1", "Rex 重启后可接回")

	tm, err := newStore().sub("rex").load(id)
	if err != nil {
		t.Fatal(err)
	}
	r := tm.role("W1")
	tm.RebindPending = &RebindPlan{OpID: "1", At: stallAt(0), Steps: []RebindStep{{Role: "W1", Pane: string(r.Pane), Name: r.Name, Old: *r.Identity, New: *r.Identity}}}
	if err := newStore().sub("rex").save(tm); err != nil {
		t.Fatal(err)
	}
	_, out, _ = e.runSplit("attention", "--json")
	has(t, strings.Join(attentionKinds(parseDoc(t, out)), " "), "rebind_needed:plan_unfinished", "未完成的重绑计划")
}

// 通知慢或失败不改变退出码与台账；发送时不持有任何锁。
func TestNotifierCannotAffectDelivery(t *testing.T) {
	e, id, body := ccWorkerSetup(t)
	e.mustRun("send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "派单", "--file", body, "--reply", "async")
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore()}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	old := notifyTimeout
	notifyTimeout = 100 * time.Millisecond
	t.Cleanup(func() { notifyTimeout = old })
	called := false
	a.notify = func(string, string) {
		called = true
		eq(t, flockHeld(a.attemptLockPath(id, "op/W1-000")), false, "尝试锁已释放")
		eq(t, len(a.locks.dirs), 0, "编组锁已释放")
		start := time.Now()
		runNotifier([]string{"/bin/sh", "-c", "sleep 10"})
		runNotifier([]string{"/nonexistent-notifier"})
		if time.Since(start) > 5*time.Second {
			t.Fatal("通知须有时限")
		}
	}
	err := a.dispatch([]string{"send", "--team", id, "--from", "W1", "--task", "op", "--to", "O1", "--title", "受阻", "--file", body, "--status", "BLOCKED", "--responds-to", "op/O1-000"})
	eq(t, err, nil, "退出码不变")
	eq(t, called, true, "已通知")
	sub := filepath.Join(mustLoad(t, id).TaskDir, "op")
	eq(t, lastRow(sub, "op/W1-000").Delivery, "SENT", "台账不变")
}

// 真实入口：Herdr 编组经 herdr notification show；NAKAMA_NO_NOTIFY=1 时不发。
func TestNotifyRealEntry(t *testing.T) {
	e, id, body := ccWorkerSetup(t)
	e.mustRun("send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "派单", "--file", body, "--reply", "async")
	for i, env := range []string{"1", ""} {
		t.Setenv("NAKAMA_NO_NOTIFY", env)
		c, out := e.proc("send", "--team", id, "--from", "W1", "--task", "op", "--to", "O1", "--title", "受阻", "--file", body, "--status", "BLOCKED", "--responds-to", "op/O1-000")
		if err := c.Wait(); err != nil {
			t.Fatalf("%v %s", err, out.String())
		}
		eq(t, e.count("notification", "show"), i, "NAKAMA_NO_NOTIFY="+env)
	}
}

func TestNotifyArgv(t *testing.T) {
	title, body := `a "quoted" \ title`, "line1\nline2 \"x\" \\n"
	got := notifyArgv(false, "darwin", title, body)
	eq(t, got[0], "osascript", "命令")
	eq(t, got[len(got)-2], title, "标题逐字经 argv")
	eq(t, got[len(got)-1], body, "正文逐字经 argv")
	for _, x := range got[:len(got)-2] {
		hasNot(t, x, "quoted", "不拼进脚本")
	}
	eq(t, strings.Join(notifyArgv(true, "darwin", "T", "B")[1:], " "), "notification show T --body B --sound request", "herdr")
	eq(t, len(notifyArgv(false, "linux", "T", "B")), 0, "其他平台不发")
}

func TestUpPreset(t *testing.T) {
	roles := func(e *tenv) string {
		var keys []string
		for k := range mustLoad(t, e.teamID()).Roles {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		return strings.Join(keys, " ")
	}
	cfg := `{"default_profile":{"owner":"codex/gpt-6.2-sol:high","worker":"cc/haiku:low","advisor":"none",
	 "engine_map":{"cc":"cc"},"presets":{"solo":{"roles":"oww","worker":"cc"},"pair":{"roles":"oaw","advisor":"cc"},"bare":{"roles":"oaw"},
	 "badkey":{"roles":"ow","x":"y"},"badval":{"roles":1},"noa":{"roles":"ow","advisor":"cc"},"badroles":{"roles":"w"},"badeng":{"roles":"ow","owner":"???"}}}}`
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"内置 review 需要 advisor 引擎", []string{"--preset", "review"}, "预设 review"},
		{"内置 review", []string{"--preset", "review", "--advisor", "cc"}, ""},
		{"内置 team", []string{"--preset", "team", "--advisor", "cc"}, ""},
		{"覆盖内置", []string{"--preset", "solo"}, ""},
		{"自定义", []string{"--preset", "pair"}, ""},
		{"缺引擎", []string{"--preset", "bare"}, "预设 bare"},
		{"不存在", []string{"--preset", "nope"}, "可用：bare, badeng"},
		{"未知键", []string{"--preset", "badkey"}, "badkey"},
		{"非字符串", []string{"--preset", "badval"}, "badval"},
		{"缺席角色的引擎", []string{"--preset", "noa"}, "不含 a"},
		{"roles 错误", []string{"--preset", "badroles"}, "预设 badroles"},
		{"引擎无法识别", []string{"--preset", "badeng"}, "badeng"},
		{"与 --roles 同用", []string{"--preset", "solo", "--roles", "ow"}, "不能与"},
		{"与 --workers 同用", []string{"--preset", "solo", "--workers", "2"}, "不能与"},
		{"--advisor none", []string{"--preset", "pair", "--advisor", "none"}, "--advisor none"},
		{"--advisor X", []string{"--preset", "solo", "--advisor", "cc"}, "不能指定 --advisor"},
		{"重复", []string{"--preset", "solo", "--preset", "solo"}, "只能给一次"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			// 预设名按字典序列出，断言用固定前缀。
			e.rawConfig(cfg)
			ok, out := e.run(append([]string{"up"}, c.args...)...)
			if c.want == "" {
				eq(t, ok, true, out)
				return
			}
			eq(t, ok, false, out)
			if c.name == "不存在" {
				has(t, out, "可用：badeng, badkey, badroles, badval, bare, noa, pair, review, solo, team", out)
			} else {
				has(t, out, c.want, c.name)
			}
			e.noSideEffects(t)
			if m, _ := filepath.Glob(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "locks", "*")); len(m) != 0 {
				t.Fatalf("不应取锁：%v", m)
			}
		})
	}
	t.Run("人数与引擎优先级", func(t *testing.T) {
		e := newEnv(t)
		e.rawConfig(cfg)
		e.mustRun("up", "--preset", "solo", "--owner", "cc")
		eq(t, roles(e), "O1 W1 W2", "覆盖内置的人数")
		eq(t, e.str("roles", "O1", "engine"), "cc", "命令行优先")
		eq(t, e.str("roles", "W1", "engine"), "cc", "模板优先于默认")
		has(t, e.mustFail("up", "--preset", "pair"), "--preset 不接收新任务", "已有编组拒绝")
	})
}

func TestPickPreset(t *testing.T) {
	e := newEnv(t)
	withTTY(t, true)
	t.Setenv("NAKAMA_ANCHOR_PANE", "w0:p1")
	t.Setenv("NAKAMA_ANCHOR_CWD", e.proj)
	e.rawConfig(`{"default_profile":{"owner":"codex/gpt-6.2-sol:high","worker":"cc/haiku:low","advisor":"none","presets":{"pair":{"roles":"oww"}}}}`)
	ok, out := e.pick("nope\npair\ny\n\n")
	eq(t, ok, true, out)
	has(t, out, "预设名称", "先列模板")
	has(t, out, "没有名为 nope 的预设", "重问")
	eq(t, len(mustLoad(t, e.teamID()).Roles), 3, "按模板建组")

	// 回车走原来的逐项选择。
	e2 := newEnv(t)
	t.Setenv("NAKAMA_ANCHOR_CWD", e2.proj)
	e2.rawConfig(`{"default_profile":{"owner":"codex/gpt-6.2-sol:high","worker":"cc/haiku:low","advisor":"none","presets":{"pair":{"roles":"oww"}}}}`)
	ok, out = e2.pick("\n\n\n\n\ny\n\n")
	eq(t, ok, true, out)
	has(t, out, "Owner 引擎", "逐项选择")
	eq(t, len(mustLoad(t, e2.teamID()).Roles), 2, "默认人数")
}
