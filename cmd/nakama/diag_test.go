package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

// diagEnv 打开落盘，指向一个空状态根。
func diagEnv(t *testing.T) (store, string) {
	t.Helper()
	diagOff = false
	t.Cleanup(func() { diagOff = true })
	dir := t.TempDir()
	t.Setenv("HERDR_PLUGIN_STATE_DIR", dir)
	return store{dir: dir}, dir
}

func logText(t *testing.T, st store) string {
	t.Helper()
	var b strings.Builder
	for _, s := range shards(logDir(st)) {
		x, err := os.ReadFile(filepath.Join(logDir(st), s.name))
		if err != nil {
			t.Fatal(err)
		}
		b.Write(x)
	}
	return b.String()
}

const (
	secretTitle = "修复私密客户的标题"
	secretBody  = "这是正文：请勿外传"
	secretToken = "ghp_AbCd1234EfGh5678IjKl9012MnOp"
)

// 各类错误参数里的私人内容都不进日志，模板、数字和编号保留。
func TestDiagKeepsPrivateTextOut(t *testing.T) {
	st, _ := diagEnv(t)
	home, _ := os.UserHomeDir()
	a := &app{stderr: io.Discard, st: st, diag: &diagRec{}, root: t.TempDir()}
	a.diag.tasks = []string{"v0231"}
	for _, x := range []any{secretTitle, secretBody, secretToken, "Authorization: Bearer abc.def.ghi", home + "/work/private-repo",
		errors.New(secretBody + secretToken), fmt.Errorf("x %s", secretTitle), []string{secretTitle}, struct{ A string }{secretBody}} {
		a.errf("%v", x)
		a.warnf(L("编组 %s 没有成员 %s。"), x, x)
		a.errf(secretTitle+"%s", x)
	}
	_ = a.fail(L("编组 %s 没有成员 %s。"), "task_0123456789ab", "W1")
	a.errf("%s %d %v %s", "v0231/O1-001", 42, time.Second, "v0231")
	a.errf("%v", &fs.PathError{Op: "open", Path: home + "/x/y", Err: syscall.ENOENT})
	a.errf("%v", exec.Command("false").Run())
	a.logCommand([]string{"send", "--team", "task_0123456789ab", "--title=" + secretTitle, "--file", home + "/f", secretToken, "--" + secretToken}, time.Now(), 1, false)
	got := logText(t, st)
	for _, s := range []string{secretTitle, secretBody, secretToken, "Bearer", "private-repo", "私密", "正文", home} {
		hasNot(t, got, s, "不落盘")
	}
	for _, s := range []string{`"cmd":"send"`, `"flags":["--team","--title","--file","--?"]`, `"exit":1`} {
		has(t, got, s, "记下形状")
	}
	d := strings.Join(a.diag.diags, "\n")
	for _, s := range []string{"task_0123456789ab", "W1", "⟦r:v0231/O1-001⟧ 42 1s ⟦t:v0231⟧", "<open ⟦p:~/x/y⟧: not exist>", "<exit 1>", "<string>"} {
		has(t, d, s, "保留安全参数")
	}
}

func TestDiagCommandShape(t *testing.T) {
	for _, c := range []struct {
		args []string
		cmd  string
		want string
	}{
		{[]string{"send", "--task", "v1", "--title", "--team", "--set=k=v", "--no-deliver"}, "send", "--task --title --set --no-deliver"},
		{[]string{"version", "--check", "x"}, "version", "--check"},
		{[]string{"evidence", "--check", "--all"}, "evidence", "--check"},
		{[]string{"project", "init", "/p/q"}, "project init", ""},
		{[]string{"reopen", "名字", "--all", "--", "--x"}, "reopen", "--all --"},
		{[]string{"秘密命令", "--team", "t"}, "?", ""},
	} {
		cmd, flags, _ := commandShape(c.args)
		eq(t, cmd+"|"+strings.Join(flags, " "), c.cmd+"|"+c.want, strings.Join(c.args, " "))
	}
}

// 成功的只读命令不记；失败、写入和没列进表的命令记。
func TestDiagQuietCommands(t *testing.T) {
	st, _ := diagEnv(t)
	a := &app{st: st, diag: &diagRec{}, root: t.TempDir()}
	for _, args := range [][]string{{"status"}, {"report", "--json"}, {"attention"}, {"rebind", "--preflight"}, {"bug"}} {
		a.logCommand(args, time.Now(), 0, false)
	}
	a.logCommand([]string{"bug"}, time.Now(), 1, false)
	eq(t, logText(t, st), "", "只读成功与 bug 自身不记")
	a.logCommand([]string{"status"}, time.Now(), 1, false)
	a.logCommand([]string{"attention", "--notify"}, time.Now(), 0, false)
	a.logCommand([]string{"send"}, time.Now(), 0, false)
	eq(t, strings.Count(logText(t, st), "\n"), 3, "其余都记")
}

// 经真实入口：失败、成功白名单、信号、panic 各一条。
func TestDiagThroughRun(t *testing.T) {
	st, dir := diagEnv(t)
	quiet(t, func() {
		run([]string{"no-such-command"})
		run([]string{"help"})
	})
	got := logText(t, st)
	eq(t, strings.Count(got, "\n"), 1, "只有失败那条")
	has(t, got, `"cmd":"?"`, "未知命令不记原文")
	has(t, got, "ERROR: ", "带错误模板")

	bin, _ := os.Executable()
	c := exec.Command(bin, "--hr-run-main", "up", "--pane", "w1:p1")
	c.Env = append(os.Environ(), "HERDR_PLUGIN_STATE_DIR="+dir, "HERDR_BIN_PATH=/bin/false")
	_ = c.Run()
	has(t, logText(t, st), `"cmd":"up","flags":["--pane"]`, "子进程入口")
}

func quiet(t *testing.T, f func()) {
	t.Helper()
	null, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	defer null.Close()
	o, e := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = null, null
	defer func() { os.Stdout, os.Stderr = o, e }()
	f()
}

func TestDiagPanic(t *testing.T) {
	st, _ := diagEnv(t)
	a := &app{st: st, diag: &diagRec{}, root: t.TempDir()}
	func() {
		defer func() { eq(t, recover(), any(secretToken), "原样抛出") }()
		returned := false
		defer func() { a.logCommand([]string{"init"}, time.Now(), 0, !returned) }()
		panic(secretToken)
	}()
	func() {
		defer func() { eq(t, recover(), any(secretTitle), "goroutine 里也原样抛出") }()
		defer a.recordPanic("loader")
		panic(secretTitle)
	}()
	got := logText(t, st)
	eq(t, strings.Count(got, `"event":"panic"`), 2, "两条")
	has(t, got, `"exit":2`, "退出码")
	has(t, got, "diag_test.go:", "栈里有文件基名和行号")
	for _, s := range []string{secretToken, secretTitle, string(filepath.Separator) + "cmd" + string(filepath.Separator)} {
		hasNot(t, got, s, "不带 panic 值和绝对路径")
	}
}

func TestDiagRotation(t *testing.T) {
	st, _ := diagEnv(t)
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	dir := logDir(st)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(name string, size int) {
		os.WriteFile(filepath.Join(dir, name), []byte(strings.Repeat("x", size-1)+"\n"), 0o600)
	}
	names := func() (out []string) {
		for _, s := range shards(dir) {
			out = append(out, s.name)
		}
		return out
	}
	put("20300103-0000.jsonl", 10)
	put("20300104-0000.jsonl", 10)
	put("20300110-0000.jsonl", diagShardMax-10)
	appendLog(st, logEntry{Time: "t"}, now)
	eq(t, strings.Join(names(), " "), "20300104-0000.jsonl 20300110-0000.jsonl 20300110-0001.jsonl", "过期删除、按大小分片")
	fi, _ := os.Stat(dir)
	eq(t, fi.Mode().Perm(), os.FileMode(0o700), "目录权限收紧")

	for i := range 10 {
		put(fmt.Sprintf("20300109-%04d.jsonl", i), diagShardMax)
	}
	appendLog(st, logEntry{Time: "t"}, now)
	var total int64
	for _, s := range shards(dir) {
		total += s.size
	}
	eq(t, total <= diagTotalMax, true, "总量不超")
	hasNot(t, strings.Join(names(), " "), "20300104", "删最旧的")
}

func TestDiagWriteFailures(t *testing.T) {
	now := time.Now()
	t.Run("目录不可写", func(t *testing.T) {
		st, dir := diagEnv(t)
		os.Chmod(dir, 0o500)
		defer os.Chmod(dir, 0o700)
		appendLog(st, logEntry{Time: "t"}, now)
		eq(t, len(shards(logDir(st))), 0, "放弃")
	})
	t.Run("目录是符号链接", func(t *testing.T) {
		st, _ := diagEnv(t)
		target := t.TempDir()
		os.Symlink(target, logDir(st))
		appendLog(st, logEntry{Time: "t"}, now)
		ents, _ := os.ReadDir(target)
		eq(t, len(ents), 0, "不跟随")
	})
	t.Run("片是符号链接或 FIFO", func(t *testing.T) {
		st, _ := diagEnv(t)
		os.MkdirAll(logDir(st), 0o700)
		victim := filepath.Join(t.TempDir(), "victim")
		os.WriteFile(victim, []byte("keep"), 0o600)
		name := filepath.Join(logDir(st), now.UTC().Format("20060102")+"-0000.jsonl")
		os.Symlink(victim, name)
		appendLog(st, logEntry{Time: "t"}, now)
		b, _ := os.ReadFile(victim)
		eq(t, string(b), "keep", "不写到链接目标")
		os.Remove(name)
		syscall.Mkfifo(name, 0o600)
		appendLog(st, logEntry{Time: "t"}, now)
	})
	t.Run("写失败回退与残缺行", func(t *testing.T) {
		st, _ := diagEnv(t)
		appendLog(st, logEntry{Time: "a"}, now)
		before := logText(t, st)
		diagWrite = func(f *os.File, b []byte) (int, error) { f.Write(b[:5]); return 5, syscall.ENOSPC }
		defer func() { diagWrite = func(f *os.File, b []byte) (int, error) { return f.Write(b) } }()
		appendLog(st, logEntry{Time: "b"}, now)
		eq(t, logText(t, st), before, "短写回退")
		diagWrite = func(f *os.File, b []byte) (int, error) { return f.Write(b) }
		path := filepath.Join(logDir(st), shards(logDir(st))[0].name)
		f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		f.WriteString(`{"t":"半`)
		f.Close()
		appendLog(st, logEntry{Time: "c"}, now)
		var times []string
		for _, e := range readLog(st, 1<<20, now) {
			times = append(times, e.Time)
		}
		eq(t, strings.Join(times, ","), "a,c", "坏行跳过，之后的照常")
	})
	t.Run("锁被占着就放弃", func(t *testing.T) {
		st, _ := diagEnv(t)
		unlock, ok := lockLogs(logDir(st), true)
		eq(t, ok, true, "拿到")
		defer unlock()
		start := time.Now()
		appendLog(st, logEntry{Time: "t"}, now)
		eq(t, time.Since(start) < 500*time.Millisecond, true, "限时")
		eq(t, len(shards(logDir(st))), 0, "不写")
	})
}

// 多个写者并发、跨分片：每行都完整，没有丢。
func TestDiagConcurrentWriters(t *testing.T) {
	st, _ := diagEnv(t)
	now := time.Now()
	os.MkdirAll(logDir(st), 0o700)
	os.WriteFile(filepath.Join(logDir(st), now.UTC().Format("20060102")+"-0000.jsonl"), []byte(strings.Repeat("x", diagShardMax-2000)+"\n"), 0o600)
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				appendLog(st, logEntry{Time: "t", PID: i + 1, Cmd: "send"}, now)
			}
		}()
	}
	wg.Wait()
	n := 0
	for _, line := range strings.Split(logText(t, st), "\n") {
		if strings.HasPrefix(line, "{") {
			var e logEntry
			if err := json.Unmarshal([]byte(line), &e); err != nil {
				t.Fatal(err)
			}
			n++
		}
	}
	eq(t, len(shards(logDir(st))) >= 2, true, "跨片")
	eq(t, n > 150, true, "并发写基本都落盘（锁超时允许放弃）")
}

func TestDiagConcurrentProcesses(t *testing.T) {
	st, dir := diagEnv(t)
	bin, _ := os.Executable()
	var cmds []*exec.Cmd
	for range 6 {
		c := exec.Command(bin, "--hr-run-main", "up", "--pane", "w1:p1")
		c.Env = append(os.Environ(), "HERDR_PLUGIN_STATE_DIR="+dir, "HERDR_BIN_PATH=/bin/false")
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, c)
	}
	for _, c := range cmds {
		_ = c.Wait()
	}
	pids := map[int]bool{}
	for _, line := range strings.Split(strings.TrimSuffix(logText(t, st), "\n"), "\n") {
		var e logEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err, line)
		}
		pids[e.PID] = true
	}
	eq(t, len(pids) >= 2, true, "多个进程各写整行（锁超时允许放弃）")
}

func TestDiagLineLimit(t *testing.T) {
	long := strings.Repeat("长", 2000)
	b, ok := encodeEntry(logEntry{Time: "t", Diags: []string{long, long}, Stack: []string{long}})
	eq(t, ok && len(b) < diagLineMax, true, "单行有上限")
}

func TestCostSampler(t *testing.T) {
	st, _ := diagEnv(t)
	a := &app{st: st, root: t.TempDir()}
	old := residentKB
	residentKB = func() (int64, bool) { return 1234, true }
	t.Cleanup(func() { residentKB = old })
	var s costSampler
	now := time.Now()
	s.tick(a, now, func() string { return "" })
	s.tick(a, now.Add(time.Minute), func() string { return "" })
	s.tick(a, now.Add(costSampleEvery), func() string { return "" })
	for s.busy.Load() {
		time.Sleep(time.Millisecond)
	}
	got := logText(t, st)
	eq(t, strings.Count(got, `"event":"cost"`), 1, "十分钟一条")
	has(t, got, "rss_kb=1234", "常驻内存")
	has(t, got, "host_calls=", "宿主调用数")
}

func TestDiagLogEventAndPanic(t *testing.T) {
	st, _ := diagEnv(t)
	a := &app{st: st, root: t.TempDir()}
	a.logEvent("host_lost", "%s %d", secretTitle, 3)
	func() {
		defer func() {
			if recover() != nil {
				a.logPanic("tick")
			}
		}()
		panic(secretToken)
	}()
	got := logText(t, st)
	has(t, got, `"event":"host_lost"`, "事件")
	has(t, got, `string\u003e 3`, "参数脱敏")
	has(t, got, "diag_test.go:", "已 recover 处仍有栈")
	hasNot(t, got, secretTitle, "不落标题")
	hasNot(t, got, secretToken, "不落 panic 值")
}

func TestDiagHostCalls(t *testing.T) {
	t.Setenv("HERDR_BIN_PATH", "/usr/bin/false")
	before := hostCalls()
	herdr.Runtime{}.Exec("status")
	eq(t, hostCalls()-before, int64(1), "实际执行计一次")
}
