package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func numbersFile() string { return filepath.Join(newStore().base().dir, numbersName) }

func numbersOf(t *testing.T) map[string]int {
	t.Helper()
	tb, err := newStore().loadNumbers()
	if err != nil {
		t.Fatal(err)
	}
	return tb.Teams
}

// herdrNumber 是 Herdr 编组当前的短编号。
func herdrNumber(t *testing.T, id string) string {
	t.Helper()
	n := numbersOf(t)["herdr/"+id]
	if n == 0 {
		t.Fatalf("%s 没有编号：%v", id, numbersOf(t))
	}
	return fmt.Sprint(n)
}

func TestTeamNumberTable(t *testing.T) {
	st := store{dir: t.TempDir()}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// 每个进程都带上一个公共组：它只能拿到一个号。
			if err := st.addNumbers([]numberedTeam{{"herdr", "shared"}, {"rex", fmt.Sprintf("t%d", i)}}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	path := filepath.Join(st.dir, numbersName)
	// 写到一半退出只留下临时文件，表照常读。
	os.WriteFile(path+".tmp.1", []byte(`{"schema":1,`), 0o600)
	tb, err := st.loadNumbers()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int]bool{}
	for _, n := range tb.Teams {
		seen[n] = true
	}
	if len(tb.Teams) != 21 || len(seen) != 21 || tb.Next != 22 {
		t.Fatalf("并发分配重号或丢号：next=%d %v", tb.Next, tb.Teams)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("权限 %v", fi.Mode())
	}

	// 除了排版，各例都按落盘写法给出，免得只因排版被拒。
	canon := func(body string) string {
		var tb numberTable
		if json.Unmarshal([]byte(body), &tb) != nil {
			return body
		}
		b, _ := encodeNumbers(&tb)
		return string(b)
	}
	good := canon(`{"schema":1,"next":2,"teams":{"herdr/a":1}}`)
	os.WriteFile(path, []byte(good), 0o600)
	if _, err := st.loadNumbers(); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"截断":      `{"schema":1,`,
		"版本不认识":   canon(`{"schema":2,"next":2,"teams":{"herdr/a":1}}`),
		"缺 teams": canon(`{"schema":1,"next":1}`),
		"空 teams": "{\n  \"schema\": 1,\n  \"next\": 1,\n  \"teams\": {}\n}\n",
		"重号":      canon(`{"schema":1,"next":3,"teams":{"herdr/a":1,"rex/b":1}}`),
		"重复键":     "{\n  \"schema\": 1,\n  \"next\": 3,\n  \"teams\": {\n    \"herdr/a\": 1,\n    \"herdr/a\": 2,\n    \"rex/b\": 1\n  }\n}\n",
		"手工改过排版":  `{"schema":1,"next":2,"teams":{"herdr/a":1}}`,
		"next 过小": canon(`{"schema":1,"next":2,"teams":{"herdr/a":2}}`),
		"非正数":     canon(`{"schema":1,"next":2,"teams":{"herdr/a":0}}`),
		"键不合法":    canon(`{"schema":1,"next":2,"teams":{"tmux/a":1}}`),
	} {
		os.WriteFile(path, []byte(body), 0o600)
		if _, err := st.loadNumbers(); err == nil {
			t.Errorf("%s：应拒绝", name)
		}
		err := st.addNumbers([]numberedTeam{{"herdr", "z"}})
		if got, _ := os.ReadFile(path); err == nil || string(got) != body {
			t.Errorf("%s：不应重建：%v %s", name, err, got)
		}
	}

	// 路径上有东西但不是普通文件：不当空表，也不卡在管道上。锁文件同样。
	kinds := map[string]func(string) error{
		"悬空链接":    func(p string) error { return os.Symlink(filepath.Join(st.dir, "nowhere"), p) },
		"指向文件的链接": func(p string) error { return os.Symlink(path+".tmp.1", p) },
		"管道":      func(p string) error { return syscall.Mkfifo(p, 0o600) },
		"目录":      func(p string) error { return os.Mkdir(p, 0o700) },
	}
	lock := filepath.Join(st.dir, numbersLockName)
	for name, make := range kinds {
		os.RemoveAll(path)
		os.RemoveAll(lock)
		if err := make(path); err != nil {
			t.Fatal(err)
		}
		if _, err := st.loadNumbers(); err == nil {
			t.Errorf("表是%s：应拒绝", name)
		}
		os.RemoveAll(path)
		if err := make(lock); err != nil {
			t.Fatal(err)
		}
		if err := st.addNumbers([]numberedTeam{{"herdr", "z"}}); err == nil {
			t.Errorf("锁是%s：应拒绝", name)
		}
	}
}

func TestTeamNumberCommands(t *testing.T) {
	e, a, b, body := crossSetup(t)
	an, bn := herdrNumber(t, a), herdrNumber(t, b)
	eq(t, an+bn, "12", "按建组顺序从 1 起")

	label := func(id, n string) string { return id + " " + n + " 号" }
	has(t, e.mustRun("status", "--team", an), "== 编组 "+label(a, an), "status 按编号")
	has(t, e.mustRun("status", "--team", an, "--json"), `"team_id":"`+a+`","number":1,`, "JSON 只多一个字段")
	has(t, e.mustRun("status", "--repo", "--team", an), "repo team="+label(b, bn)+" ", "--repo 带编号")

	t.Setenv("HERDR_PANE_ID", ownerPane(t, b))
	e.mustRun("send", "--team", bn, "--task", "btask", "--to", "W1", "--title", "派单", "--file", body, "--reply", "async")
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	// --title 取走形似选项的值，不当成指明编组。
	out := e.mustRun("send", "--team", an, "--task", "op", "--to-team", bn, "--title", "--team 99", "--file", body)
	has(t, out, "delivery=SENT to="+b+":O1", "台账与输出仍用长编号")
	has(t, out, "\n"+bn+" 号 · proj · btask\n", "回显编号、项目、当前任务")
	dir := filepath.Join(mustLoad(t, a).TaskDir, "op")
	if last := lastRow(dir, "op/O1-000"); last == nil || last.To != b+":O1" {
		t.Fatalf("台账不得写短编号：%+v", last)
	}
	t.Setenv("HERDR_PANE_ID", ownerPane(t, b))
	out = e.mustRun("send", "--team", bn, "--task", "tb", "--to-team", an, "--responds-to", "op/O1-000", "--status", "DONE", "--title", "完成", "--file", body)
	has(t, out, "delivery=SENT to="+a+":O1", "按编号回复")
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))

	// 另一个运行时的编号：不存在、别的运行时、同名组都停下，不落到本地的组。
	if err := newStore().addNumbers([]numberedTeam{{"rex", "elsewhere"}, {"rex", a}}); err != nil {
		t.Fatal(err)
	}
	other, same := fmt.Sprint(numbersOf(t)["rex/elsewhere"]), fmt.Sprint(numbersOf(t)["rex/"+a])
	rows := len(readLedger(dir))
	// 重复 --team：命令用第一个，运行时也只按第一个定；同名组两种顺序都落到第一项。
	second := func(args ...string) string {
		_, out := e.run(append(append([]string{"resolve"}, args...), "--delivered")...)
		return out
	}
	hasNot(t, second("--team", an, "--team", same), "编组不存在", "第一项是 herdr 的组")
	hasNot(t, second("--team", a, "--team", same), "编组不存在", "长编号不被第二项消歧")
	has(t, second("--team", same, "--team", an), "runtimes/rex", "第一项是 rex 的组")
	for _, to := range []string{"99", other, same, "99999999999999999999"} {
		out := e.mustFail("send", "--team", a, "--task", "op", "--to-team", to, "--title", "x", "--file", body)
		has(t, out, crossDenied(to), "同一句拒绝 "+to)
		hasNot(t, out, "elsewhere", "不带出长编号")
	}
	eq(t, len(readLedger(dir)), rows, "拒绝不写台账")
	has(t, e.mustFail("status", "--team", "99"), "没有 99 号编组", "未知编号")
	has(t, e.mustFail("status", "--team", "99", "--json"), `"bad_argument"`, "与 report --json 同一代码")
	has(t, e.mustRun("status", "--team", a), a, "长编号不受影响")
	// status 查不到组时照旧只报错、不改退出码。
	out = e.mustRun("status", "--team", same)
	has(t, out, "编组不存在", "rex 的同名组不能落到 herdr 的组")
	hasNot(t, out, "== 编组 ", "没有列出本地同名组")
	has(t, e.mustFail("init", "--team", "99"), "没有 99 号编组", "init 手写解析")
	has(t, e.mustFail("rebind", "--team", "99", "--preflight"), "没有 99 号编组", "rebind 手写解析")
	t.Setenv("NAKAMA_RUNTIME", "herdr")
	has(t, e.mustFail("status", "--team", other, "--json"), "与 NAKAMA_RUNTIME=herdr 不符", "显式冲突拒绝")
	t.Setenv("NAKAMA_RUNTIME", "")

	// 解散后：号不给别人用，reopen 仍能按号找到归档。
	e.mustRun("down", "--team", bn, "--yes")
	has(t, e.mustRun("status", "--team", bn), "编组不存在", "已解散")
	has(t, e.mustRun("reopen", bn), b, "归档按号 reopen")
	has(t, e.mustFail("send", "--team", a, "--task", "op", "--to-team", bn, "--title", "x", "--file", body), crossDenied(bn), "已解散的目标只回显编号")

	// 坏表：用编号的停下，长编号照常，建组只告警且不重建。
	os.WriteFile(numbersFile(), []byte("{broken"), 0o600)
	has(t, e.mustFail("status", "--team", an), "编号表读不出", "坏表")
	has(t, e.mustFail("send", "--team", a, "--task", "op", "--to-team", an, "--title", "x", "--file", body), "编号表读不出", "坏表时跨组按号")
	hasNot(t, e.mustRun("status", "--team", a), " 号", "读不出就不显示")
	t.Setenv("FAKE_ANCHOR_PANE", "w0:p98")
	t.Setenv("HERDR_PANE_ID", "")
	has(t, e.mustRun("up"), "没能分配编组短编号", "建组不受影响")
	got, _ := os.ReadFile(numbersFile())
	eq(t, string(got), "{broken", "不重建")
}

// 已有的组第一次补号：在册的按状态文件从新到旧（新建的也一样），同时间按长编号；归档的在后。不问宿主。
func TestTeamNumberBackfill(t *testing.T) {
	e, a, b, _ := crossSetup(t)
	up := func(pane string) string {
		t.Setenv("FAKE_ANCHOR_PANE", pane)
		e.mustRun("up")
		return newStore().findByAnchor(pane)
	}
	c, d := up("w0:p98"), up("w0:p97")
	e.mustRun("down", "--team", b, "--yes")
	os.Remove(numbersFile())
	old := time.Now().Add(-time.Hour)
	for id, at := range map[string]time.Time{a: old.Add(time.Minute), c: old, d: old} {
		if err := os.Chtimes(newStore().file(id), at, at); err != nil {
			t.Fatal(err)
		}
	}
	last := up("w0:p96")

	tie := []string{c, d}
	slices.Sort(tie)
	got := numbersOf(t)
	for i, id := range []string{last, a, tie[0], tie[1], b} {
		eq(t, got["herdr/"+id], i+1, fmt.Sprintf("第 %d 个：%v", i+1, got))
	}
}

// 漂移的发件人按编号发：查表之前就拒绝，号在不在、指向哪个组结果都一样。
func TestTeamNumberDriftedSender(t *testing.T) {
	g := grantSetup(t)
	an, bn, dn := herdrNumber(t, g.a), herdrNumber(t, g.b), herdrNumber(t, g.d)
	g.grant(an, bn)
	o := mustLoad(t, g.a).role("O1")
	g.rowSet(o.Name, string(o.Pane), o.Identity.TerminalID, o.Identity.Kind, "sess-other")
	t.Setenv("HERDR_PANE_ID", string(o.Pane))
	send := func(to string) (bool, string, string) {
		return g.runSplit("send", "--team", g.a, "--task", "drift", "--to-team", to, "--title", "x", "--file", g.body)
	}
	ok, out, errs := send("99")
	eq(t, ok, false, errs)
	has(t, errs, "会话绑定失配", "拒绝原因")
	for _, to := range []string{bn, dn} {
		ok2, out2, errs2 := send(to)
		eq(t, fmt.Sprint(ok2, out2, errs2), fmt.Sprint(ok, out, errs), "与未知号一致 "+to)
	}
	eq(t, len(readLedger(filepath.Join(mustLoad(t, g.a).TaskDir, "drift"))), 0, "按编号不落台账")
	// 长编号照旧：同仓的登记为 NOT_SENT。
	_, _, errs = send(g.d)
	has(t, errs, "消息已登记为 NOT_SENT", "长编号保持原行为")
}

// 授权失效但写不回记录时，按编号发送的拒绝与未知号完全一样。
func TestTeamNumberRetireFailureIsSilent(t *testing.T) {
	g := grantSetup(t)
	an, bn := herdrNumber(t, g.a), herdrNumber(t, g.b)
	g.grant(an, bn)
	tm := mustLoad(t, g.b)
	tm.role("O1").Identity.Session = "sess-other"
	if err := newStore().save(tm); err != nil {
		t.Fatal(err)
	}
	old := writeRetired
	writeRetired = func(path string, _ *grantRecord) error { return fmt.Errorf("rename %s: no space left on device", path) }
	t.Cleanup(func() { writeRetired = old })
	g.as(g.a)
	send := func(to string) string {
		ok, out, errs := g.runSplit("send", "--team", g.a, "--task", "op", "--to-team", to, "--title", "x", "--file", g.body)
		return strings.ReplaceAll(fmt.Sprintf("%t|%s|%s", ok, out, errs), "编组 "+to+" ", "编组 N ")
	}
	eq(t, send(bn), send("99"), "完整输出与未知号一致")
	has(t, send(g.b), "WARN: ", "长编号照旧告警")
}

func TestTeamNumberCrossRepo(t *testing.T) {
	g := grantSetup(t)
	an, bn, dn := herdrNumber(t, g.a), herdrNumber(t, g.b), herdrNumber(t, g.d)

	// 未授权：按编号与按长编号同一句话，只回显输入。
	ok, out := g.send(g.a, bn, "op")
	eq(t, ok, false, out)
	has(t, out, crossDenied(bn), "泛化拒绝")
	hasNot(t, out, g.b, "不带出长编号")

	g.grant(an, bn)
	g.grant(g.d, g.b)
	// 跨仓回显不带对方任务：b 有自己的组内任务，d 只有发往第三方跨仓的任务。
	g.as(g.b).mustRun("send", "--team", g.b, "--task", "internal", "--to", "W1", "--title", "派单", "--file", g.body, "--reply", "async")
	ok, out = g.send(g.d, g.b, "secret")
	eq(t, ok, true, out)
	ok, out = g.send(g.a, bn, "op")
	eq(t, ok, true, out)
	has(t, out, "\n"+bn+" 号 · repo-b\n", "跨仓只到项目")
	// 同仓回显也不带出对方与第三方跨仓的任务。
	ok, out = g.send(g.a, dn, "op2")
	eq(t, ok, true, out)
	has(t, out, "\n"+dn+" 号 · proj\n", "只含跨仓行的任务不回显")

	has(t, g.as(g.a).mustRun("status", "--repo", "--peers", "--team", an), "peer team="+g.b+" "+bn+" 号 ", "对端带编号")
	// 解散一方后仍能按号撤销；另一个运行时的号碰不到这份授权。
	g.as(g.a).mustRun("down", "--team", g.b, "--yes")
	if err := newStore().addNumbers([]numberedTeam{{"rex", g.b}}); err != nil {
		t.Fatal(err)
	}
	okr, outr := g.runIn("y\n", "project", "revoke", "--team", g.a, "--to-team", fmt.Sprint(numbersOf(t)["rex/"+g.b]))
	eq(t, okr, true, outr)
	has(t, outr, "之间没有生效的授权", "别的运行时")
	okr, outr = g.runIn("y\n", "project", "revoke", "--team", an, "--to-team", bn)
	eq(t, okr, true, outr)
	has(t, outr, "已撤销 "+g.a+" ↔ "+g.b, "按号撤销已解散的组")
}

// 管道另一头即使会写入合法内容也不认：只打开普通文件。
func TestTeamNumberOpenPlainRejectsPipe(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if f, err := openPlain(path, os.O_RDONLY); err == nil {
		f.Close()
		t.Fatal("管道应被拒绝")
	}
}
