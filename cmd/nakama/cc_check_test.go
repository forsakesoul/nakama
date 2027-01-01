package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const sysPath = "PATH=/usr/bin:/bin\n"

// ccShellRC 让 cc 检查用真实的 shell 读临时目录里的 rc。
func ccShellRC(t *testing.T, shell, rc string) {
	t.Helper()
	if _, err := os.Stat(shell); err != nil {
		t.Skip(shell + " 未安装")
	}
	home := t.TempDir()
	name := ".bash_profile"
	if filepath.Base(shell) == "zsh" {
		name = ".zshrc"
	}
	if err := os.WriteFile(filepath.Join(home, name), []byte(rc), 0o644); err != nil {
		t.Fatal(err)
	}
	if name == ".bash_profile" { // 非登录 shell 读它：默认两种看到的一样
		if err := os.WriteFile(filepath.Join(home, ".bashrc"), []byte(rc), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)
	t.Setenv("SHELL", shell)
	ccEnable(t)
}

// ccEnable 打开检查；跑测试的人自己导出的放行开关不能带进来。
func ccEnable(t *testing.T) {
	t.Helper()
	t.Setenv("NAKAMA_CC_CHECK", "")
	swap(t, &ccCheckOn, true)
}

// countingShell 冒充 bash，只记下被启动的次数。
func countingShell(t *testing.T) (runs func() int) {
	t.Helper()
	dir := t.TempDir()
	shell, log := filepath.Join(dir, "bash"), filepath.Join(dir, "log")
	script := "#!/bin/sh\necho run >> " + posixQuote(log) + "\necho MISSING >>\"$NAKAMA_CC_PROBE\"\n"
	if err := os.WriteFile(shell, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", shell)
	ccEnable(t)
	return func() int { b, _ := os.ReadFile(log); return strings.Count(string(b), "run") }
}

func ccCheck(engines ...string) (bool, string) {
	var buf bytes.Buffer
	a := &app{stdout: &buf, stderr: &buf}
	err := a.checkCC(engines...)
	return err == nil, buf.String()
}

func TestCheckCCShells(t *testing.T) {
	if _, err := os.Stat("/usr/bin/cc"); err != nil {
		t.Skip("没有系统编译器")
	}
	bin := t.TempDir()
	wrapper, linked := filepath.Join(bin, "wrapper"), filepath.Join(bin, "linked")
	for _, d := range []string{wrapper, linked} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(wrapper, "cc"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/usr/bin/cc", filepath.Join(linked, "cc")); err != nil {
		t.Fatal(err)
	}
	const blocked, unsure = "未创建任何 pane", "没能确认"
	for _, c := range []struct {
		name, rc string
		ok       bool
		want     string
	}{
		{"系统编译器", sysPath, false, "系统编译器 /usr/bin/cc"},
		{"没有 cc", "PATH=/nonexistent\n", false, "没有它"},
		{"别名", sysPath + "alias cc=claude\n", true, ""},
		{"函数", sysPath + "cc() { :; }\n", true, ""},
		{"包装脚本", "PATH=" + posixQuote(wrapper) + ":/usr/bin:/bin\n", true, ""},
		{"软链到编译器", "PATH=" + posixQuote(linked) + ":/usr/bin:/bin\n", false, filepath.Join(linked, "cc")},
		{"rc 往 stdout 打印", sysPath + "echo MISSING\necho FOUND:/usr/bin/cc\nalias cc=claude\n", true, ""},
		{"rc 提前退出", "exit 0\n", true, unsure},
		{"noclobber", sysPath + "set -o noclobber\nalias cc=claude\n", true, ""},
		{"rc 留下后台进程", sysPath + "alias cc=claude\nsleep 30 &\n", true, ""},
	} {
		for _, shell := range []string{"/bin/zsh", "/bin/bash"} {
			t.Run(filepath.Base(shell)+"/"+c.name, func(t *testing.T) {
				ccShellRC(t, shell, c.rc)
				start := time.Now()
				ok, out := ccCheck("cc/haiku:low")
				eq(t, ok, c.ok, out)
				switch {
				case c.want == "":
					eq(t, out, "", "放行时不输出")
				case !c.ok:
					has(t, out, blocked, "拦下")
					has(t, out, c.want, "原因")
					has(t, out, "alias cc=claude", "做法")
				default:
					has(t, out, c.want, "只提示")
				}
				if d := time.Since(start); d >= ccProbeTimeout {
					t.Fatalf("检查用了 %v", d)
				}
			})
		}
	}
}

func TestCheckCCTimeoutLeavesNoProcess(t *testing.T) {
	for _, shell := range []string{"/bin/zsh", "/bin/bash"} {
		t.Run(filepath.Base(shell), func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "pid")
			ccShellRC(t, shell, "/bin/sleep 30 &\necho $! > "+posixQuote(pidFile)+"\n/bin/sleep 30\n")
			swap(t, &ccProbeTimeout, time.Second)
			start := time.Now()
			ok, out := ccCheck("ccenv/model-x")
			eq(t, ok, true, out)
			has(t, out, "没能确认", "超时放行并提示")
			if d := time.Since(start); d > 4*time.Second {
				t.Fatalf("超时后还等了 %v", d)
			}
			b, err := os.ReadFile(pidFile)
			if err != nil {
				t.Fatal(err)
			}
			pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
			for deadline := time.Now().Add(3 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("rc 起的进程 %d 还在", pid)
				}
			}
		})
	}
}

func TestCheckCCFish(t *testing.T) {
	fish, err := exec.LookPath("fish")
	if err != nil {
		t.Skip("fish 未安装")
	}
	for _, c := range []struct {
		name, rc string
		ok       bool
	}{{"别名", "alias cc=claude\n", true}, {"系统编译器", "set -x PATH /usr/bin /bin\n", false}} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			os.MkdirAll(filepath.Join(dir, "fish"), 0o755)
			os.WriteFile(filepath.Join(dir, "fish", "config.fish"), []byte(c.rc), 0o644)
			t.Setenv("HOME", dir)
			t.Setenv("XDG_CONFIG_HOME", dir)
			t.Setenv("SHELL", fish)
			ccEnable(t)
			ok, out := ccCheck("cc")
			eq(t, ok, c.ok, out)
		})
	}
}

func TestCheckCCWhenShellRuns(t *testing.T) {
	runs := countingShell(t)
	ok, out := ccCheck("codex/gpt-6.2-sol:high", "pi/model-x:low", "")
	eq(t, ok, true, out)
	eq(t, runs(), 0, "没有 cc 引擎时不启动 shell")

	var buf bytes.Buffer
	a := &app{stdout: &buf, stderr: &buf}
	a.checkCC("cc")
	a.checkCC("cc")
	eq(t, runs(), 2, "同一条命令只查一轮：登录与非登录各一次")

	for _, shell := range []string{"/bin/sh", ""} {
		t.Setenv("SHELL", shell)
		ok, out = ccCheck("cc")
		eq(t, ok, true, out)
		has(t, out, "没能确认", "不支持的 shell 放行："+shell)
	}
}

// 登录 shell 查出要拦时再问非登录的：Herdr 的 pane 可能是非登录 shell。
func TestCheckCCNonLoginShell(t *testing.T) {
	if _, err := os.Stat("/usr/bin/cc"); err != nil {
		t.Skip("没有系统编译器")
	}
	for _, c := range []struct{ name, login, bashrc, want string }{
		{"别名只在 bashrc", "", sysPath + "alias cc=claude\n", ""},
		{"非登录查不清", "", "exit 0\n", "没能确认"},
		// 登录那次先用掉 1.5 秒：非登录只剩 0.5 秒；各给 2 秒则合计 3.5 秒。
		{"非登录卡住", "/bin/sleep 1.5\n", "/bin/sleep 30\n", "没能确认"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ccShellRC(t, "/bin/bash", sysPath+c.login)
			if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".bashrc"), []byte(c.bashrc), 0o644); err != nil {
				t.Fatal(err)
			}
			swap(t, &ccProbeTimeout, 2*time.Second)
			start := time.Now()
			ok, out := ccCheck("cc")
			eq(t, ok, true, out)
			if c.want == "" {
				eq(t, out, "", "放行时不输出")
			} else {
				has(t, out, c.want, "只提示")
			}
			if d := time.Since(start); d > 3*time.Second { // 时限 2 秒，留 1 秒给进程启动
				t.Fatalf("两次共用一个时限，用了 %v", d)
			}
		})
	}
}

func TestCheckCCEnvOnlyWarns(t *testing.T) {
	countingShell(t)
	ok, out := ccCheck("ccenv/model-x", "codex/gpt-6.2-sol:high")
	eq(t, ok, true, out)
	has(t, out, "env 文件可能改过 PATH", "只提示")
	ok, out = ccCheck("ccenv/model-x", "cc")
	eq(t, ok, false, out)
}

// 检查看的是 $SHELL，可能与成员窗口不一致：拦截文案给出放行办法，放行后连查都不查。
func TestCheckCCOff(t *testing.T) {
	runs := countingShell(t)
	ok, out := ccCheck("cc")
	eq(t, ok, false, out)
	has(t, out, "NAKAMA_CC_CHECK=off", "放行办法")
	t.Setenv("NAKAMA_CC_CHECK", "off")
	before := runs()
	ok, out = ccCheck("cc", "ccenv/model-x")
	eq(t, ok, true, out)
	eq(t, runs(), before, "不启动 shell")
}

func TestIsSystemCompiler(t *testing.T) {
	for path, want := range map[string]bool{
		"/usr/bin/cc": true, "/usr/bin/clang": true, "/usr/bin/gcc": true, "/bin/cc": true,
		"/Library/Developer/CommandLineTools/usr/bin/clang":                                   true,
		"/Applications/Xcode-beta.app/Contents/Developer/Toolchains/X.xctoolchain/usr/bin/cc": true,
		"/usr/bin/x86_64-linux-gnu-gcc-13":                                                    true, "/usr/lib/llvm-15/bin/clang": true, "/usr/bin/gcc-14": true,
		"/usr/local/bin/cc": false, "/opt/homebrew/bin/cc": false, "/opt/homebrew/Cellar/gcc/14/bin/gcc-14": false,
		"/usr/bin/ccache": false, "/usr/lib/node_modules/claude/cc": false, "cc": false, "alias cc=claude": false,
	} {
		eq(t, isSystemCompiler(path), want, path)
	}
}

// 新建、加人、换人在创建 pane 和写状态之前停下。
func TestCheckCCBlocksUpAddSwap(t *testing.T) {
	if _, err := os.Stat("/usr/bin/cc"); err != nil {
		t.Skip("没有系统编译器")
	}
	e := newEnv(t)
	e.config("ccworker")
	ccShellRC(t, "/bin/bash", sysPath)
	home := os.Getenv("HOME")
	t.Setenv("HOME", e.root)
	for _, name := range []string{".bash_profile", ".bashrc"} {
		rc, err := os.ReadFile(filepath.Join(home, name))
		if err != nil || os.WriteFile(filepath.Join(e.root, name), rc, 0o644) != nil {
			t.Fatal("写 rc 失败", err)
		}
	}

	out := e.mustFail("up")
	has(t, out, "系统编译器", "up 被拦")
	eq(t, e.count("pane", "split"), 0, "没有建 pane")
	left, _ := filepath.Glob(filepath.Join(e.root, "state", "teams", "*"))
	eq(t, len(left), 0, "没有写状态")

	ccCheckOn = false
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	ccCheckOn = true
	before, _ := os.ReadFile(e.stateFile())
	splits := e.count("pane", "split")
	for _, args := range [][]string{
		{"add", "--team", id, "--role", "worker", "--engine", "cc/haiku:low"},
		{"swap", "--team", id, "--role", "worker", "--engine", "cc/haiku:low"},
	} {
		has(t, e.mustFail(args...), "系统编译器", args[0]+" 被拦")
		after, _ := os.ReadFile(e.stateFile())
		eq(t, string(after), string(before), args[0]+" 没有写状态")
		eq(t, e.count("pane", "split"), splits, args[0]+" 没有建 pane")
	}
}

// 接回已有会话（wake、rebind、reopen）不做这项检查。
func TestCheckCCNotOnRecovery(t *testing.T) {
	t.Run("wake 与 rebind", func(t *testing.T) {
		e, id := restEnv(t)
		e.mustRun("rest", "--team", id, "--member", "W1")
		runs := countingShell(t)
		// 等待进程随重启没了：rebind 接回在线成员，wake 要自己输入恢复命令。
		e.restRestart(id, "W1")
		sends := rexSendCount(e)
		e.mustRun("rebind", "--team", id, "--confirm-anchor", "pid:5001100")
		resumed := rexSendCount(e)
		e.mustRun("wake", "--team", id, "--member", "W1")
		if resumed == sends || rexSendCount(e) == resumed {
			t.Fatal("rebind 与 wake 都应输入恢复命令", sends, resumed, rexSendCount(e))
		}
		eq(t, runs(), 0, "不启动 shell")
	})
	t.Run("reopen", func(t *testing.T) {
		r := newRexReopen(t)
		r.close(r.pane("W1"))
		runs := countingShell(t)
		has(t, r.mustRun("reopen", r.id, "--member", "W1"), "已回到编组", "reopen")
		eq(t, runs(), 0, "不启动 shell")
	})
}

// 探测用的 shell 在自己的会话里、没有控制终端，改不到当前终端的前台进程组。
func TestCheckCCNoControllingTerminal(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "ps")
	ccShellRC(t, "/bin/bash", "/bin/ps -o pid=,pgid=,tty= -p $$ > "+posixQuote(seen)+"\n")
	ccCheck("cc")
	b, err := os.ReadFile(seen)
	f := strings.Fields(string(b))
	if err != nil || len(f) != 3 {
		t.Fatal(err, string(b))
	}
	eq(t, f[1], f[0], "自成进程组")
	if !strings.HasPrefix(f[2], "?") {
		t.Fatal("带着控制终端：" + f[2])
	}
}
