package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

type watchRun struct {
	e     *tenv
	t     *testing.T
	now   time.Time
	notes []string
	fail  bool
}

func newWatchRun(t *testing.T, e *tenv) *watchRun {
	w := &watchRun{e: e, t: t, now: time.Now()}
	oldNow, oldOS := watchNow, watchGOOS
	watchNow, watchGOOS = func() time.Time { return w.now }, "darwin"
	t.Cleanup(func() { watchNow, watchGOOS = oldNow, oldOS })
	return w
}

// check 在时钟前进 d 后跑一次 attention --notify，返回是否成功与全部输出。
func (w *watchRun) check(d time.Duration) (bool, string) {
	w.now = w.now.Add(d)
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: w.e.repoRoot, st: newStore()}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	a.osNotify = func(title, body string) error {
		if w.fail {
			return errors.New("notifier failed")
		}
		w.notes = append(w.notes, title+"|"+body)
		return nil
	}
	err := a.dispatch([]string{"attention", "--notify"})
	return err == nil, buf.String()
}

func (w *watchRun) quiet(d time.Duration, notes int) {
	w.t.Helper()
	ok, out := w.check(d)
	if !ok || out != "" {
		w.t.Fatalf("check: ok=%v out=%q", ok, out)
	}
	if len(w.notes) != notes {
		w.t.Fatalf("notes = %d, want %d: %q", len(w.notes), notes, w.notes)
	}
}

func seenPath() string { return filepath.Join(newStore().base().dir, seenName) }

// askDialog 让这些成员停在对话框前：只有等授权的事项会通知。
func askDialog(t *testing.T, e *tenv, keys ...string) {
	t.Helper()
	panes := make([]string, len(keys))
	for i, k := range keys {
		panes[i] = e.str("roles", k, "pane")
	}
	t.Setenv("FAKE_COMPOSER", claudeAsk)
	t.Setenv("FAKE_BLOCKED_PANES", strings.Join(panes, ","))
}

func stuckSetup(t *testing.T) (*watchRun, string) {
	e := newEnv(t)
	e.rawConfig(`{ "default_profile": { "owner": "codex/gpt-6.2-sol:high", "worker": "codex/gpt-6.2-sol:high", "advisor": "none" }, "projects": {} }`)
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	askDialog(t, e, "W1")
	// 另有一条被 hook 拦下的消息：只在清单里，从不通知。
	writeLedgerRow(t, e, id, "op", message{Req: "op/O1-000", From: "O1", To: "W1", Title: "机密标题", Delivery: "NOT_SENT", Note: noteHookBlocked, At: stallAt(0)})
	return newWatchRun(t, e), id
}

func TestWatchNotifyOnceThenOneReminder(t *testing.T) {
	w, id := stuckSetup(t)
	plain := w.e.mustRun("attention")
	if _, err := os.Stat(seenPath()); err == nil {
		t.Fatal("plain attention wrote check state")
	}
	w.quiet(0, 0)
	w.quiet(time.Minute, 0)
	w.quiet(5*time.Minute, 1)
	if want := "Nakama|编组 " + id + "：等待答复 1（W1）"; w.notes[0] != want {
		t.Fatalf("note = %q, want %q", w.notes[0], want)
	}
	w.quiet(10*time.Minute, 1)
	w.quiet(24*time.Hour, 2)
	w.quiet(48*time.Hour, 2)
	eq(t, w.e.mustRun("attention"), plain, "普通 attention 输出不变")
	if fi, err := os.Stat(seenPath()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("state mode: %v %v", fi, err)
	}
	ok, out := w.e.run("attention", "--notify", "--json")
	if ok {
		t.Fatalf("--notify --json accepted: %s", out)
	}
}

func TestWatchRetriesAndStateFaults(t *testing.T) {
	w, _ := stuckSetup(t)
	w.quiet(0, 0)
	w.fail = true
	if ok, out := w.check(6 * time.Minute); ok || !strings.Contains(out, "通知发送失败") {
		t.Fatalf("failed notification: ok=%v %s", ok, out)
	}
	w.fail = false
	w.quiet(time.Minute, 1) // 上次没发成，这次重试

	// 状态写不进时不通知。
	askDialog(t, w.e, "O1", "W1")
	w.quiet(time.Minute, 1)
	dir := newStore().base().dir
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	ok, out := w.check(6 * time.Minute)
	os.Chmod(dir, 0o755)
	if ok || len(w.notes) != 1 || !strings.Contains(out, "检查状态写入失败") {
		t.Fatalf("unwritable state: ok=%v notes=%d %s", ok, len(w.notes), out)
	}
	w.quiet(time.Minute, 2)

	os.WriteFile(seenPath(), []byte("{bad"), 0o600)
	w.quiet(time.Minute, 2)
	if s := loadSeen(seenPath()); len(s.Items) != 2 {
		t.Fatalf("corrupt state not rebuilt: %+v", s)
	}
}

func TestWatchDisabledWritesNothing(t *testing.T) {
	w, _ := stuckSetup(t)
	w.e.rawConfig(`{ "default_profile": { "notify": false } }`)
	w.quiet(0, 0)
	w.quiet(time.Hour, 0)
	if _, err := os.Stat(seenPath()); err == nil {
		t.Fatal("notify=false wrote state")
	}
}

func TestWatchUnreadableHostKeepsEntries(t *testing.T) {
	w, _ := stuckSetup(t)
	w.quiet(0, 0)
	w.quiet(6*time.Minute, 1)
	bin := os.Getenv("HERDR_BIN_PATH")
	t.Setenv("HERDR_BIN_PATH", filepath.Join(w.e.root, "no-herdr"))
	askDialog(t, w.e, "O1", "W1")
	for range 3 {
		w.check(time.Hour)
	}
	if s := loadSeen(seenPath()); len(w.notes) != 1 || len(s.Items) != 1 {
		t.Fatalf("unreadable host: notes=%q items=%+v", w.notes, s.Items)
	}
	t.Setenv("HERDR_BIN_PATH", bin)
	w.quiet(time.Minute, 1) // 原事项不重复通知，期间出现的新事项从现在起算
	w.quiet(6*time.Minute, 2)
}

func TestWatchClosedTeamStaysQuiet(t *testing.T) {
	e := herdrReopenEnv(t)
	id := e.teamID()
	writeLedgerRow(t, e, id, "op", message{Req: "op/O1-000", From: "O1", To: "W1", Title: "x", Delivery: "NOT_SENT", Note: noteHookBlocked, At: stallAt(0)})
	o1, w1 := e.str("roles", "O1", "pane"), e.str("roles", "W1", "pane")
	e.herdrClose(t, w1)
	e.herdrClose(t, o1)
	t.Setenv("FAKE_CLOSED_PANES", o1+","+w1)
	w := newWatchRun(t, e)
	w.check(0)
	w.check(time.Hour)
	if len(w.notes) != 0 {
		t.Fatalf("closed team notified: %q", w.notes)
	}
}

func scanOf(items ...attentionItem) watchScan {
	return watchScan{items: items, teams: map[string]watchTeam{"rex t1": {unreadable: map[string]bool{}}}, failed: map[string]bool{}}
}

func TestWatchSeenState(t *testing.T) {
	member := "W1"
	item := attentionItem{Runtime: "rex", TeamID: "t1", Kind: "awaiting_user", Member: &member}
	at := time.Unix(0, 0)
	s := loadSeen(filepath.Join(t.TempDir(), "none"))
	step := func(d time.Duration, scan watchScan) []string {
		at = at.Add(d)
		due := s.advance(scan, at)
		for _, key := range due {
			s.Items[key].Count, s.Items[key].Notified = s.Items[key].Count+1, at
		}
		return due
	}
	step(0, scanOf(item))
	eq(t, len(step(10*time.Minute, scanOf(item))), 1, "第二次通知")
	step(10*time.Minute, scanOf()) // 记录 mtime 被改写时停滞会短暂消失
	eq(t, len(step(10*time.Minute, scanOf(item))), 0, "短暂缺席不算复发")

	for name, scan := range map[string]watchScan{
		"读取报错":     {failed: map[string]bool{"t1": true}},
		"归不到编组的错误": {blind: true},
		"整组读不到":    {teams: map[string]watchTeam{"rex t1": {dark: true}}},
		"成员读不到":    {teams: map[string]watchTeam{"rex t1": {unreadable: map[string]bool{"W1": true}}}},
	} {
		step(10*time.Minute, scanOf())
		step(time.Hour, scan)
		if len(s.Items) != 1 {
			t.Fatalf("%s: entry dropped", name)
		}
		step(time.Minute, scanOf(item))
	}

	step(10*time.Minute, scanOf())
	step(29*time.Minute, scanOf())
	eq(t, len(s.Items), 1, "不足 30 分钟保留")
	step(time.Minute, scanOf())
	eq(t, len(s.Items), 0, "连续缺席满 30 分钟删除")
	step(time.Minute, scanOf(item))
	eq(t, len(step(5*time.Minute, scanOf(item))), 1, "复发按新事项通知")
}

func TestWatchMessageGroupsByTeam(t *testing.T) {
	var keys []string
	for i := range 5 {
		keys = append(keys, seenKey("rex", fmt.Sprintf("t%d", i), "stalled", "W1", ""))
	}
	keys = append(keys, seenKey("rex", "t0", "undelivered", "O1", "op/W1-000"), seenKey("rex", "t0", "undelivered", "O1", "op/A1-000"),
		seenKey("rex", "t0", "stalled", "A1", ""))
	slices.Sort(keys)
	eq(t, watchMessage(keys).body, "编组 t0：停滞 2（A1、W1）；未送达 2（O1）\n编组 t1：停滞 1（W1）\n编组 t2：停滞 1（W1）\n另有 2 个编组", "归并")
	t.Setenv("NAKAMA_LANG", "en")
	eq(t, watchMessage(keys).body, "team t0: stalled 2 (A1, W1); undelivered 2 (O1)\nteam t1: stalled 1 (W1)\nteam t2: stalled 1 (W1)\n2 more teams", "en")
}

// Rex 编组在遍历结束后发通知，也走 osascript。
// rexAwaitingEnv 建一个 W1 停在授权对话框的 Rex 编组；通知程序换成记参数的脚本。
func rexAwaitingEnv(t *testing.T) (e *tenv, pane, script, argv string) {
	t.Helper()
	e = newEnv(t)
	e.fakeRexFixture()
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc", "advisor": "none" }, "projects": {} }`)
	e.mustRun("up")
	id, _ := e.rexTeam(t)
	e.mustRun("init", "--team", id)
	m := e.rexTeamMap(t, id)
	sub := filepath.Join(m["task_dir"].(string), "op")
	os.MkdirAll(sub, 0o755)
	os.WriteFile(filepath.Join(sub, ledgerName), []byte(`{"req":"op/O1-000","from":"O1","to":"W1","title":"x","delivery":"NOT_SENT","note":"`+noteHookBlocked+`","at":"`+stallAt(0)+`"}`+"\n"), 0o600)

	argv = filepath.Join(e.root, "osascript.args")
	script = filepath.Join(e.root, "osascript")
	os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >> '"+argv+"'\ntest ! -e '"+script+".fail'\n"), 0o755)
	old := osascriptPath
	osascriptPath = script
	t.Cleanup(func() { osascriptPath = old })
	team, err := newStore().sub("rex").load(id)
	if err != nil {
		t.Fatal(err)
	}
	writeClaudeRecord(t, team.role("W1"))
	pane = string(team.role("W1").Pane)
	t.Setenv("NAKAMA_FAKE_REX_SCREEN", pane)
	t.Setenv("NAKAMA_FAKE_REX_SCREEN_TEXT", claudeAsk)
	e.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == pane {
				b.Prog.State = "blocked"
			}
		}
	})
	return e, pane, script, argv
}

func TestWatchRexTeamUsesOsascript(t *testing.T) {
	e, _, script, argv := rexAwaitingEnv(t)
	w := newWatchRun(t, e)
	check := func(d time.Duration) (bool, string) {
		w.now = w.now.Add(d)
		var buf syncBuf
		a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore(), osNotify: sendOSNotification}
		a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
		err := a.dispatch([]string{"attention", "--notify"})
		return err == nil, buf.String()
	}
	check(0)
	os.WriteFile(script+".fail", nil, 0o600)
	if ok, out := check(6 * time.Minute); ok {
		t.Fatalf("failure reported as success: %s", out)
	}
	os.Remove(script + ".fail")
	if ok, out := check(time.Minute); !ok {
		t.Fatalf("retry: %s", out)
	}
	b, _ := os.ReadFile(argv)
	eq(t, strings.Count(string(b), "等待答复 1（W1）"), 2, string(b))
	has(t, string(b), "display notification", "osascript")
}

func TestWatchTimeoutKillsHostCommands(t *testing.T) {
	e, id, _ := sendSetup(t, false)
	writeLedgerRow(t, e, id, "op", message{Req: "op/O1-000", From: "O1", To: "W1", Title: "x", Delivery: "NOT_SENT", Note: noteHookBlocked, At: stallAt(0)})
	pids := filepath.Join(e.root, "pids")
	hang := filepath.Join(e.root, "herdr-hang")
	os.WriteFile(hang, []byte("#!/bin/sh\n[ \"$1\" = --warmup ] && exit 0\nsleep 60 &\necho $! $$ >> '"+pids+"'\nwait\n"), 0o755)
	// 新写的脚本首次执行可能被系统扫描拖慢数秒，会吃掉下面的 2 秒超时：先空跑一次。
	if err := exec.Command(hang, "--warmup").Run(); err != nil {
		t.Fatalf("warmup: %v", err)
	}
	t.Setenv("HERDR_BIN_PATH", hang)
	exe, _ := os.Executable()
	cmd := exec.Command(exe, "--hr-run-main", "attention", "--notify")
	cmd.Env = append(os.Environ(), "NAKAMA_TEST_WATCH_TIMEOUT=2s", "NAKAMA_NO_NOTIFY=", "NAKAMA_FAKE_HERDR_LOG=")
	var out syncBuf
	cmd.Stdout, cmd.Stderr = &out, &out
	start := time.Now()
	err := cmd.Run()
	if err == nil || time.Since(start) > 30*time.Second || !strings.Contains(out.String(), "仍未完成") {
		t.Fatalf("timeout: %v after %s: %s", err, time.Since(start), out.String())
	}
	if _, err := os.Stat(seenPath()); err == nil {
		t.Fatal("timed out check wrote state")
	}
	b, _ := os.ReadFile(pids)
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		t.Fatal("host command never ran")
	}
	for _, f := range fields {
		pid, _ := strconv.Atoi(f)
		for deadline := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				syscall.Kill(pid, syscall.SIGKILL)
				t.Fatalf("process %d left behind", pid)
			}
		}
	}
}

type fakeLaunchd struct {
	calls                      []string
	loaded, noGUI              bool
	failBootstrap, failBootout bool
}

func (f *fakeLaunchd) run(args ...string) error {
	f.calls = append(f.calls, strings.Join(args, " "))
	fail := errors.New("exit status 5")
	switch args[0] {
	case "print":
		if f.noGUI || args[1] == watchTarget() && !f.loaded {
			return fail
		}
	case "bootstrap":
		if f.failBootstrap {
			f.failBootstrap = false
			return fail
		}
		f.loaded = true
	case "bootout":
		if f.failBootout {
			return fail
		}
		f.loaded = false
	}
	return nil
}

func (f *fakeLaunchd) verbs() string {
	var out []string
	for _, c := range f.calls {
		if v, _, _ := strings.Cut(c, " "); v != "print" {
			out = append(out, v)
		}
	}
	f.calls = nil
	return strings.Join(out, " ")
}

func watchEnvSetup(t *testing.T) (*tenv, *fakeLaunchd, string) {
	e := newEnv(t)
	f := &fakeLaunchd{}
	oldWait := watchUnloadWait
	watchUnloadWait = 50 * time.Millisecond
	t.Cleanup(func() { watchUnloadWait = oldWait })
	oldRun, oldExe, oldOS := launchctlRun, watchExecutable, watchGOOS
	launchctlRun, watchGOOS = f.run, "darwin"
	t.Setenv("NAKAMA_NO_NOTIFY", "")
	watchExecutable = func() (string, error) { return "/opt/my tools & co/nakama", nil }
	t.Cleanup(func() { launchctlRun, watchExecutable, watchGOOS = oldRun, oldExe, oldOS })
	return e, f, filepath.Join(e.root, "Library", "LaunchAgents", watchLabel+".plist")
}

func TestWatchInstallUninstall(t *testing.T) {
	e, f, plist := watchEnvSetup(t)
	read := func() string { b, _ := os.ReadFile(plist); return string(b) }
	has(t, e.mustFail("watch", "install"), "--yes", "非交互须确认")
	eq(t, read(), "", "未写")

	t.Setenv("FAKE_TOKEN", "secret-token-value")
	t.Setenv("CODEX_HOME", "relative/codex")
	out := e.mustRun("watch", "install", "--yes")
	has(t, out, "每 10 分钟", "说明")
	has(t, out, plist, "写哪个文件")
	eq(t, f.verbs(), "enable bootstrap", "首次安装")
	body := read()
	for _, want := range []string{"<string>/opt/my tools &amp; co/nakama</string>", "<string>attention</string>", "<string>--notify</string>",
		"<integer>600</integer>", "<string>Background</string>", "<key>NAKAMA_LANG</key>\n<string>zh</string>",
		"<key>HERDR_PLUGIN_STATE_DIR</key>", "<key>CODEX_HOME</key>\n<string>/"} {
		has(t, body, want, "plist")
	}
	for _, bad := range []string{"secret-token-value", "FAKE_TOKEN", "RunAtLoad", "KeepAlive", "XDG_STATE_HOME", "<key>HOME</key>"} {
		hasNot(t, body, bad, "plist")
	}
	if fi, err := os.Stat(plist); err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v %v", fi, err)
	}
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("plutil", "-lint", plist).CombinedOutput(); err != nil {
			t.Fatalf("plutil: %s", out)
		}
	}

	e.mustRun("watch", "install", "--yes")
	eq(t, f.verbs(), "bootout enable bootstrap", "重复安装")

	// 更新安装失败：恢复旧 plist 并重新加载。
	watchExecutable = func() (string, error) { return "/opt/new/nakama", nil }
	f.failBootstrap = true
	has(t, e.mustFail("watch", "install", "--yes"), "安装失败", "报错")
	eq(t, read(), body, "旧 plist 恢复")
	eq(t, f.verbs(), "bootout enable bootstrap bootstrap", "重新加载")
	eq(t, f.loaded, true, "仍加载")

	has(t, e.mustRun("watch", "status"), "定时检查：已加载", "status")
	has(t, e.mustRun("watch", "status"), "超过 30 分钟", "从未成功")
	os.MkdirAll(filepath.Dir(seenPath()), 0o700)
	saveSeen(seenPath(), seenState{Schema: seenSchema, Checked: time.Now()})
	hasNot(t, e.mustRun("watch", "status"), "超过 30 分钟", "刚成功过")

	f.failBootout = true
	has(t, e.mustFail("watch", "uninstall"), "卸下任务失败", "bootout 失败")
	eq(t, read(), body, "plist 保留")
	f.failBootout, f.noGUI = false, true
	has(t, e.mustFail("watch", "uninstall"), "没有图形会话", "无法确认")
	eq(t, read(), body, "plist 保留")
	f.noGUI = false
	has(t, e.mustRun("watch", "uninstall"), "已卸载", "卸载")
	for _, path := range []string{plist, seenPath()} {
		if _, err := os.Stat(path); err == nil {
			t.Fatalf("%s left", path)
		}
	}
	has(t, e.mustRun("watch", "uninstall"), "未安装", "未安装时卸载不算错误")
	has(t, e.mustRun("watch", "status"), "定时检查：未加载", "status")
}

func TestWatchInstallRefusals(t *testing.T) {
	e, f, plist := watchEnvSetup(t)
	f.failBootstrap = true
	has(t, e.mustFail("watch", "install", "--yes"), "安装失败", "首次失败")
	if _, err := os.Stat(plist); err == nil {
		t.Fatal("failed first install left the plist")
	}
	f.noGUI = true
	has(t, e.mustFail("watch", "install", "--yes"), "没有图形会话", "纯 SSH")
	f.noGUI = false

	foreign := "<plist><dict><key>Label</key><string>" + watchLabel + "</string><key>ProgramArguments</key><array><string>/bin/sh</string></array></dict></plist>"
	os.MkdirAll(filepath.Dir(plist), 0o755)
	os.WriteFile(plist, []byte(foreign), 0o644)
	f.calls = nil
	has(t, e.mustFail("watch", "install", "--yes"), "不是本工具写的", "不覆盖")
	has(t, e.mustFail("watch", "uninstall"), "不是本工具写的", "不删除")
	b, _ := os.ReadFile(plist)
	eq(t, string(b), foreign, "原样")
	eq(t, f.verbs(), "", "未改动 launchd")
	os.Remove(plist)

	for _, exe := range []string{filepath.Join(os.TempDir(), "nakama"), "/private/var/folders/x/go-build1/b001/exe/nakama", "/Users/x/Library/Caches/go-build/ab/nakama"} {
		watchExecutable = func() (string, error) { return exe, nil }
		has(t, e.mustFail("watch", "install", "--yes"), "临时目录", exe)
	}
	watchGOOS = "linux"
	has(t, e.mustFail("watch", "status"), "只支持 macOS", "linux")
	has(t, e.mustFail("watch", "bogus"), "未知参数", "参数")
}

// 更新安装的三条失败路径：结束时旧任务仍加载、旧 plist 不变。
func TestWatchInstallUpdateFailureKeepsOldJob(t *testing.T) {
	e, f, plist := watchEnvSetup(t)
	e.mustRun("watch", "install", "--yes")
	body, _ := os.ReadFile(plist)
	check := func(name, out string) {
		t.Helper()
		b, _ := os.ReadFile(plist)
		if !f.loaded || string(b) != string(body) {
			t.Fatalf("%s: loaded=%v plist=%s\n%s", name, f.loaded, b, out)
		}
		hasNot(t, out, "未做改动：卸", name)
		if m, _ := filepath.Glob(plist + ".tmp.*"); len(m) != 0 {
			t.Fatalf("%s: temp left %v", name, m)
		}
	}
	watchExecutable = func() (string, error) { return "/opt/new/nakama", nil }
	f.calls = nil

	dir := filepath.Dir(plist)
	os.Chmod(dir, 0o500)
	out := e.mustFail("watch", "install", "--yes")
	os.Chmod(dir, 0o755)
	check("写不进", out)
	has(t, out, "未做改动", "确实没动过")
	eq(t, f.verbs(), "", "写不进时不 bootout")

	// 等待超时之后任务才消失。
	printsLeft := -1
	launchctlRun = func(args ...string) error {
		if args[0] == "bootout" {
			f.calls, printsLeft = append(f.calls, "bootout"), 1
			return nil
		}
		if args[0] == "print" && args[1] == watchTarget() && printsLeft >= 0 {
			if printsLeft == 0 {
				f.loaded = false
			}
			printsLeft--
		}
		return f.run(args...)
	}
	old := watchUnloadWait
	watchUnloadWait = 0
	out = e.mustFail("watch", "install", "--yes")
	check("消失得慢", out)
	has(t, out, "旧任务已重新加载", "重新加载")
	eq(t, f.verbs(), "bootout bootstrap", "消失得慢")
	failedFirst := func(out, after string) {
		t.Helper()
		if i := strings.Index(out, "安装失败"); i < 0 || i > strings.Index(out, after) {
			t.Fatalf("安装失败 should come before %q: %s", after, out)
		}
	}
	failedFirst(out, "旧任务已重新加载")

	// 新配置加载失败，而 print 仍报告已加载：同样给出查看提示。
	launchctlRun = func(args ...string) error {
		if args[0] == "bootstrap" {
			f.loaded = true
			return errors.New("exit status 5")
		}
		return f.run(args...)
	}
	out = e.mustFail("watch", "install", "--yes")
	check("加载失败但仍在", out)
	failedFirst(out, "旧任务目前仍在加载")

	// 超时后仍在：不能说未做改动。
	launchctlRun = func(args ...string) error {
		if args[0] == "bootout" {
			return nil
		}
		return f.run(args...)
	}
	out = e.mustFail("watch", "install", "--yes")
	check("一直在", out)
	has(t, out, "旧任务目前仍在加载", "提示")
	hasNot(t, out, "未做改动", "一直在")
	watchUnloadWait = old

	// bootout 返回非零但任务随后消失，新任务又加载失败。
	launchctlRun = func(args ...string) error {
		if args[0] == "bootout" {
			f.loaded = false
			return errors.New("exit status 36")
		}
		return f.run(args...)
	}
	f.failBootstrap = true
	out = e.mustFail("watch", "install", "--yes")
	check("非零退出码", out)
	has(t, out, "旧任务已重新加载", "重新加载")

	// 重新加载也失败。
	launchctlRun = func(args ...string) error {
		if args[0] == "bootstrap" {
			return errors.New("exit status 5")
		}
		return f.run(args...)
	}
	out = e.mustFail("watch", "install", "--yes")
	has(t, out, "旧任务已停", "重新加载失败")
	failedFirst(out, "旧任务已停")
	hasNot(t, out, "未做改动", "重新加载失败")
	b, _ := os.ReadFile(plist)
	eq(t, string(b), string(body), "旧 plist 仍在")

	// bootout 返回非零但任务随后消失，其余成功：照常安装。
	f.loaded = true
	launchctlRun = func(args ...string) error {
		if args[0] == "bootout" {
			f.loaded = false
			return errors.New("exit status 36")
		}
		return f.run(args...)
	}
	e.mustRun("watch", "install", "--yes")
	b, _ = os.ReadFile(plist)
	has(t, string(b), "/opt/new/nakama", "新 plist")
	eq(t, f.loaded, true, "已加载")
}

func TestWatchSignalStopsCheck(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(sig.String(), func(t *testing.T) {
			e, id, _ := sendSetup(t, false)
			writeLedgerRow(t, e, id, "op", message{Req: "op/O1-000", From: "O1", To: "W1", Title: "x", Delivery: "NOT_SENT", Note: noteHookBlocked, At: stallAt(0)})
			pids := filepath.Join(e.root, "pids")
			hang := filepath.Join(e.root, "herdr-hang")
			os.WriteFile(hang, []byte("#!/bin/sh\nsleep 60 &\necho $! $$ >> '"+pids+"'\nwait\n"), 0o755)
			t.Setenv("HERDR_BIN_PATH", hang)
			os.MkdirAll(filepath.Dir(seenPath()), 0o700)
			state := []byte(`{"schema":1,"items":{}}`)
			os.WriteFile(seenPath(), state, 0o600)
			exe, _ := os.Executable()
			cmd := exec.Command(exe, "--hr-run-main", "attention", "--notify")
			cmd.Env = append(os.Environ(), "NAKAMA_TEST_WATCH_TIMEOUT=60s", "NAKAMA_NO_NOTIFY=", "NAKAMA_FAKE_HERDR_LOG=")
			var out syncBuf
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer cmd.Process.Kill()
			for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				if b, _ := os.ReadFile(pids); len(b) > 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("host command never ran: %s", out.String())
				}
			}
			start := time.Now()
			cmd.Process.Signal(sig)
			err := cmd.Wait()
			if err == nil || time.Since(start) > 10*time.Second || !strings.Contains(out.String(), "被信号中断") {
				t.Fatalf("signal: %v after %s: %s", err, time.Since(start), out.String())
			}
			b, _ := os.ReadFile(seenPath())
			eq(t, string(b), string(state), "状态文件不变")
			waitGone(t, pids)
		})
	}
}

// waitGone 等记录在文件里的假宿主进程全部结束。
func waitGone(t *testing.T, pids string) {
	t.Helper()
	b, _ := os.ReadFile(pids)
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		t.Fatal("host command never ran")
	}
	for _, f := range fields {
		pid, _ := strconv.Atoi(f)
		for deadline := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				syscall.Kill(pid, syscall.SIGKILL)
				t.Fatalf("process %d left behind", pid)
			}
		}
	}
}

// 每天开 1 小时、关一夜：同一件事只通知首次与一次提醒。
func TestWatchClosedTeamKeepsEntry(t *testing.T) {
	member := "O1"
	item := attentionItem{Runtime: "rex", TeamID: "t1", Kind: "awaiting_user", Member: &member, Req: strPtr("op/W1-000")}
	s := loadSeen(filepath.Join(t.TempDir(), "none"))
	at, notes := time.Unix(1e9, 0), 0
	step := func(closed bool) {
		at = at.Add(10 * time.Minute)
		scan := scanOf(item)
		scan.teams["rex t1"] = watchTeam{closed: closed, unreadable: map[string]bool{}}
		for _, key := range s.advance(scan, at) {
			s.Items[key].Count, s.Items[key].Notified = s.Items[key].Count+1, at
			notes++
		}
	}
	for range 5 {
		for range 6 {
			step(false)
		}
		for range 6 {
			step(true)
		}
		at = at.Add(22 * time.Hour)
	}
	eq(t, notes, 2, "同一事项")
}

func TestWatchUnreadableLedgerKeepsEntries(t *testing.T) {
	for _, what := range []string{"ledger", "task", "dir"} {
		t.Run(what, func(t *testing.T) {
			w, id := stuckSetup(t)
			w.quiet(0, 0)
			w.quiet(6*time.Minute, 1)
			team, err := newStore().load(id)
			if err != nil {
				t.Fatal(err)
			}
			path, mode := filepath.Join(team.TaskDir, "op", ledgerName), os.FileMode(0o600)
			switch what {
			case "task":
				path, mode = filepath.Dir(path), 0o700
			case "dir":
				path, mode = team.TaskDir, 0o700
			}
			checked := loadSeen(seenPath()).Checked
			os.Chmod(path, 0)
			defer os.Chmod(path, mode)
			for range 5 {
				w.check(10 * time.Minute)
			}
			s := loadSeen(seenPath())
			// 只有任务目录列不出来时整组不检查；单个任务读不到时其余照常，检查算成功。
			if len(s.Items) != 1 || s.Checked.Equal(checked) != (what == "dir") {
				t.Fatalf("unreadable: items=%d checked=%v was %v", len(s.Items), s.Checked, checked)
			}
			want := id + "/op"
			if what == "dir" {
				want = id
			}
			eq(t, strings.Join(s.Unreadable, ","), want, "读不到清单")
			os.Chmod(path, mode)
			w.quiet(10*time.Minute, 1)
		})
	}
}

func TestWatchDarkHostKeepsLastCheck(t *testing.T) {
	w, _ := stuckSetup(t)
	w.quiet(0, 0)
	checked := loadSeen(seenPath()).Checked
	t.Setenv("HERDR_BIN_PATH", filepath.Join(w.e.root, "no-herdr"))
	w.check(time.Hour)
	if got := loadSeen(seenPath()).Checked; !got.Equal(checked) {
		t.Fatalf("checked moved: %v -> %v", checked, got)
	}
	old := launchctlRun
	launchctlRun = func(...string) error { return nil }
	t.Cleanup(func() { launchctlRun = old })
	has(t, w.e.mustRun("watch", "status"), "或宿主没有运行", "status")

	for name, c := range map[string]struct {
		scan watchScan
		want bool
	}{
		"没有编组":    {watchScan{}, true},
		"归不到编组":   {watchScan{blind: true}, false},
		"只有读错的编组": {watchScan{failed: map[string]bool{"t1": true}}, false},
		"整组读不到":   {watchScan{teams: map[string]watchTeam{"rex t1": {dark: true}}}, false},
		"至少一个读得到": {watchScan{teams: map[string]watchTeam{"rex t1": {dark: true}, "rex t2": {}}}, true},
	} {
		eq(t, c.scan.readable(), c.want, name)
	}
}

func TestWatchClockSetBack(t *testing.T) {
	w, _ := stuckSetup(t)
	real := w.now
	w.now = real.Add(365 * 24 * time.Hour)
	w.check(0)
	w.now = real
	w.quiet(time.Minute, 0)
	if s := loadSeen(seenPath()); s.Checked.After(w.now) {
		t.Fatalf("checked in the future: %v", s.Checked)
	}
	w.quiet(6*time.Minute, 1)
	w.now = real.Add(-24 * time.Hour) // 通知时间落在未来
	w.quiet(0, 1)
	w.quiet(24*time.Hour, 2)
}

// 一个成员已关、其余都读不到：按整组读不到，已关成员的旧账不通知。
func TestWatchPartlyClosedDarkTeam(t *testing.T) {
	e := herdrReopenEnv(t)
	id := e.teamID()
	writeLedgerRow(t, e, id, "op", message{Req: "op/W1-000", From: "W1", To: "O1", Title: "x", Delivery: "NOT_SENT", Note: noteHookBlocked, At: stallAt(0)})
	o1 := e.str("roles", "O1", "pane")
	e.herdrClose(t, o1)
	t.Setenv("FAKE_CLOSED_PANES", o1)
	newWatchRun(t, e)
	a := &app{stdout: &syncBuf{}, stderr: &syncBuf{}, root: e.repoRoot, st: newStore()}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	bin := filepath.Join(e.root, "herdr-closed-only")
	os.WriteFile(bin, []byte("#!/bin/sh\ncase \"$*\" in *"+o1+"*) exec '"+os.Getenv("HERDR_BIN_PATH")+"' \"$@\";; esac\nexit 1\n"), 0o755)
	t.Setenv("HERDR_BIN_PATH", bin)
	scan, err := a.scanAttention()
	if err != nil {
		t.Fatal(err)
	}
	for key, team := range scan.teams {
		if !team.dark || team.closed || len(team.unreadable) == 0 {
			t.Fatalf("%s: %+v", key, team)
		}
	}
	eq(t, len(scan.teams), 1, "编组")
}

func TestWatchTemporaryProgramFollowsLink(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	tmp, stable := filepath.Join(dir, "tmp"), filepath.Join(dir, "stable")
	os.MkdirAll(tmp, 0o700)
	os.MkdirAll(stable, 0o700)
	old := temporaryRoots
	temporaryRoots = []string{tmp}
	t.Cleanup(func() { temporaryRoots = old })
	os.WriteFile(filepath.Join(tmp, "nakama"), nil, 0o755)
	os.WriteFile(filepath.Join(stable, "real"), nil, 0o755)
	os.Symlink(filepath.Join(tmp, "nakama"), filepath.Join(stable, "link"))
	eq(t, temporaryProgram(filepath.Join(stable, "link")), true, "链接指向临时目录")
	eq(t, temporaryProgram(filepath.Join(stable, "real")), false, "稳定路径")
}

func TestWatchEnvHostVariables(t *testing.T) {
	for _, k := range []string{"NAKAMA_ORCA_BIN", "ORCA_CLI_BIN_DIR", "REX_BIN_DIR"} {
		t.Setenv(k, "/opt/x")
		if !slices.Contains(watchEnv(), [2]string{k, "/opt/x"}) {
			t.Fatalf("%s missing", k)
		}
	}
}

// 读取失败的编组本轮不通知，其他编组照常；编组全部关闭时消失的旧条目保留。
func TestWatchFailedAndClosedTeams(t *testing.T) {
	member := "W1"
	it := func(team string) attentionItem {
		return attentionItem{Runtime: "rex", TeamID: team, Kind: "awaiting_user", Member: &member}
	}
	at := time.Unix(1e9, 0)
	s := loadSeen(filepath.Join(t.TempDir(), "none"))
	scan := func(items []attentionItem, failed, closed bool) watchScan {
		out := watchScan{items: items, failed: map[string]bool{}, teams: map[string]watchTeam{
			"rex t1": {closed: closed, unreadable: map[string]bool{}}, "rex t2": {unreadable: map[string]bool{}}}}
		if failed {
			out.failed["t1"] = true
		}
		return out
	}
	step := func(d time.Duration, sc watchScan) []string {
		at = at.Add(d)
		return s.advance(sc, at)
	}
	both := []attentionItem{it("t1"), it("t2")}
	step(0, scan(both, false, false))
	due := step(10*time.Minute, scan(both, true, false))
	eq(t, fmt.Sprint(due), fmt.Sprint([]string{seenKey("rex", "t2", "awaiting_user", "W1", "")}), "读取失败的编组不通知")
	eq(t, len(s.Items), 2, "条目保留")
	for range 6 {
		step(10*time.Minute, scan(nil, false, true))
	}
	if s.Items[seenKey("rex", "t1", "awaiting_user", "W1", "")] == nil {
		t.Fatal("关闭编组的旧条目被删")
	}
	if s.Items[seenKey("rex", "t2", "awaiting_user", "W1", "")] != nil {
		t.Fatal("在开编组消失的条目应删除")
	}
	for range 6 {
		step(10*time.Minute, watchScan{}) // 解散后照常删除
	}
	eq(t, len(s.Items), 0, "解散后删除")
}

func TestWatchEnvRelativeValues(t *testing.T) {
	for _, k := range []string{"HERDR_PLUGIN_STATE_DIR", "HERDR_PLUGIN_CONFIG_DIR", "CODEX_HOME", "REX_BIN_DIR"} {
		t.Setenv(k, "state")
	}
	t.Setenv("NAKAMA_REX_BIN", "rex-dev")
	t.Setenv("NAKAMA_ORCA_BIN", "bin/orca")
	wd, _ := os.Getwd()
	env := watchEnv()
	for k, want := range map[string]string{"HERDR_PLUGIN_STATE_DIR": filepath.Join(wd, "state"), "HERDR_PLUGIN_CONFIG_DIR": filepath.Join(wd, "state"),
		"CODEX_HOME": filepath.Join(wd, "state"), "REX_BIN_DIR": filepath.Join(wd, "state"), "NAKAMA_REX_BIN": "rex-dev", "NAKAMA_ORCA_BIN": filepath.Join(wd, "bin/orca")} {
		if !slices.Contains(env, [2]string{k, want}) {
			t.Errorf("%s: want %s in %v", k, want, env)
		}
	}
}

func TestWatchInstallNeedsNotifications(t *testing.T) {
	e, f, plist := watchEnvSetup(t)
	t.Setenv("NAKAMA_NO_NOTIFY", "1")
	has(t, e.mustFail("watch", "install", "--yes"), "系统通知已关闭", "环境变量")
	t.Setenv("NAKAMA_NO_NOTIFY", "")
	e.rawConfig(`{ "default_profile": { "notify": false } }`)
	has(t, e.mustFail("watch", "install", "--yes"), "系统通知已关闭", "配置")
	eq(t, f.verbs(), "", "未动 launchd")
	if _, err := os.Stat(plist); err == nil {
		t.Fatal("plist written")
	}
}

func TestWatchUninstallKeepsLock(t *testing.T) {
	e, _, _ := watchEnvSetup(t)
	e.mustRun("watch", "install", "--yes")
	lock := filepath.Join(filepath.Dir(seenPath()), seenLockName)
	os.MkdirAll(filepath.Dir(lock), 0o700)
	os.WriteFile(lock, nil, 0o600)
	e.mustRun("watch", "uninstall")
	if _, err := os.Stat(lock); err != nil {
		t.Fatal("lock removed", err)
	}
}

func TestWatchUnreadableTaskDoesNotSilenceTeam(t *testing.T) {
	w, id := stuckSetup(t)
	writeLedgerRow(t, w.e, id, "bad", message{Req: "bad/O1-000", From: "O1", To: "W1", Title: "t", Delivery: "NOT_SENT", Note: noteHookBlocked, At: stallAt(0)})
	team, err := newStore().load(id)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(team.TaskDir, "bad", ledgerName)
	os.Chmod(path, 0)
	t.Cleanup(func() { os.Chmod(path, 0o600) })
	w.quiet(0, 0)
	w.quiet(6*time.Minute, 1)

	old := launchctlRun
	launchctlRun = (&fakeLaunchd{}).run
	t.Cleanup(func() { launchctlRun = old })
	has(t, w.e.mustRun("watch", "status"), "读不到、未检查："+id+"/bad", "status")

	os.Chmod(path, 0o600)
	w.quiet(time.Minute, 1)
	hasNot(t, w.e.mustRun("watch", "status"), "读不到", "恢复后")
}

// 读不到的任务：不登记新事项，已有条目不按缺席删除；不带请求号的照常。
func TestWatchSeenSkipsUnreadableTask(t *testing.T) {
	member, req, other := "W1", "op/O1-000", "op/O1-001"
	stuck := attentionItem{Runtime: "rex", TeamID: "t1", Kind: "awaiting_user", Member: &member, Req: &req}
	fresh := stuck
	fresh.Req = &other
	asking := attentionItem{Runtime: "rex", TeamID: "t1", Kind: "awaiting_user", Member: &member}
	s := &seenState{Items: map[string]*seenEntry{}}
	at := time.Unix(0, 0)
	s.advance(scanOf(stuck), at)
	for range 4 {
		at = at.Add(time.Hour)
		scan := scanOf(fresh, asking)
		scan.tasks = map[string]bool{"rex t1/op": true}
		s.advance(scan, at)
	}
	for key, want := range map[string]bool{
		seenKey("rex", "t1", "awaiting_user", member, req):   true,
		seenKey("rex", "t1", "awaiting_user", member, other): false,
		seenKey("rex", "t1", "awaiting_user", member, ""):    true,
	} {
		eq(t, s.Items[key] != nil, want, "保留旧条目、不登记读不到的、照常登记无请求号事项："+key)
	}
}

// 两个运行时的同名编组与任务：一边读不到不影响另一边，清单里只列一次。
func TestWatchUnreadableTaskPerRuntime(t *testing.T) {
	member, req := "W1", "op/O1-000"
	rex := attentionItem{Runtime: "rex", TeamID: "t1", Kind: "awaiting_user", Member: &member, Req: &req}
	other := rex
	other.Runtime = "herdr"
	s := &seenState{Items: map[string]*seenEntry{}}
	at := time.Unix(0, 0)
	s.advance(scanOf(rex, other), at)
	scan := scanOf()
	scan.teams["herdr t1"] = watchTeam{}
	scan.tasks = map[string]bool{"rex t1/op": true}
	for range 3 {
		at = at.Add(time.Hour)
		s.advance(scan, at)
	}
	eq(t, s.Items[seenKey("rex", "t1", "awaiting_user", member, req)] != nil, true, "读不到的一边保留")
	eq(t, s.Items[seenKey("herdr", "t1", "awaiting_user", member, req)] != nil, false, "读得到的一边照常清除")
	scan.tasks["herdr t1/op"] = true
	eq(t, strings.Join(scan.unreadable(), ","), "t1/op", "清单")
}

// 宿主状态全读不到的编组整组列出，另一个编组读得到时也一样。
func TestWatchStatusListsDarkTeam(t *testing.T) {
	w, id := stuckSetup(t)
	w.e.fakeRexFixture()
	w.e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc", "advisor": "none" }, "projects": {} }`)
	w.e.mustRun("up")
	rexID, _ := w.e.rexTeam(t)
	t.Setenv("NAKAMA_RUNTIME", "") // 夹具固定为 rex；定时检查要两个运行时都看
	t.Setenv("HERDR_BIN_PATH", filepath.Join(w.e.root, "no-herdr"))
	w.check(time.Hour)
	old := launchctlRun
	launchctlRun = (&fakeLaunchd{}).run
	t.Cleanup(func() { launchctlRun = old })
	out := w.e.mustRun("watch", "status")
	has(t, out, "读不到、未检查："+id, "dark 编组")
	hasNot(t, out, rexID, "读得到的不列")
}
