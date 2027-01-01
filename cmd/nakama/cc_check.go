package main

// cc、ccenv 在成员 pane 的交互 shell 里执行名为 cc 的命令；没配别名的机器上那是系统 C 编译器。

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

var (
	ccCheckOn      = true // 测试默认关闭：不跑运行测试者的 shell
	ccProbeTimeout = 5 * time.Second
)

// 结果写进 $NAKAMA_CC_PROBE 指的文件：rc 往 stdout 打什么都不影响。不用继承的描述符，
// macOS 的 bash 3.2 在登录交互模式下启动时会把它们关掉。
const (
	ccProbePOSIX = `if p=$(command -v cc 2>/dev/null); then printf 'FOUND:%s\n' "$p" >>"$NAKAMA_CC_PROBE"; else printf 'MISSING\n' >>"$NAKAMA_CC_PROBE"; fi`
	// fish 的别名是函数，而它的 command -v 只找外部程序，要先问函数。
	ccProbeFish = `if functions -q cc; printf 'FOUND:cc\n' >>$NAKAMA_CC_PROBE; else; set -l p (command -v cc 2>/dev/null); if test -n "$p"; printf 'FOUND:%s\n' $p[1] >>$NAKAMA_CC_PROBE; else; printf 'MISSING\n' >>$NAKAMA_CC_PROBE; end; end`
)

type ccProbe struct {
	known bool
	path  string // 空表示没有 cc；别名、函数时不是绝对路径
}

// blocked 表示查清了，且成员用这个 cc 起不来。
func (p ccProbe) blocked() bool { return p.known && (p.path == "" || isSystemCompiler(p.path)) }

// checkCC 在建组、加人、换人创建任何东西之前拦下指向系统编译器的 cc。查不清时放行。
// 查的是 $SHELL 且没有终端，可能与成员窗口不一致，所以留 NAKAMA_CC_CHECK=off 放行。
// 只有 ccenv 时只提示：它启动前先读 env 文件（含密钥，这里不读），PATH 可能在里面改过。
func (a *app) checkCC(engines ...string) error {
	uses := func(launcher string) bool {
		return slices.ContainsFunc(engines, func(raw string) bool {
			g, ok := parseEngine(raw)
			return ok && g.launcher == launcher
		})
	}
	if !ccCheckOn || os.Getenv("NAKAMA_CC_CHECK") == "off" || !uses("cc") && !uses("ccenv") {
		return nil
	}
	shell := os.Getenv("SHELL")
	if a.cc == nil {
		p := probeCC(shell)
		a.cc = &p
		if !p.known {
			a.warnf("%s", L("没能确认你的 shell 里 cc 指向什么，照常继续；成员起不来时先看 cc 是否指向 Claude Code。"))
		}
	}
	p := *a.cc
	switch {
	case !p.blocked():
		return nil
	case !uses("cc"):
		a.warnf(L("你的 shell 里名为 cc 的命令是系统编译器或不存在。ccenv 的 env 文件可能改过 PATH，照常继续；成员起不来时在 %s 里加一行 alias cc=claude。"), ccRCFile(shell))
		return nil
	case p.path == "":
		return a.fail(L("成员要用名为 cc 的命令启动，你的 shell 里没有它（未创建任何 pane）。在 %s 里加一行 alias cc=claude，保存后重新运行。确认成员窗口里 cc 能启动 Claude Code 时，在终端里加 NAKAMA_CC_CHECK=off 运行 nakama up（加人、换人用 add、swap）。"), ccRCFile(shell))
	}
	return a.fail(L("成员要用名为 cc 的命令启动，你的 shell 里它是系统编译器 %s（未创建任何 pane）。在 %s 里加一行 alias cc=claude，保存后重新运行。确认成员窗口里 cc 能启动 Claude Code 时，在终端里加 NAKAMA_CC_CHECK=off 运行 nakama up（加人、换人用 add、swap）。"), p.path, ccRCFile(shell))
}

func ccRCFile(shell string) string {
	switch filepath.Base(shell) {
	case "zsh":
		if d := os.Getenv("ZDOTDIR"); d != "" {
			return filepath.Join(d, ".zshrc")
		}
		return "~/.zshrc"
	case "fish":
		return "~/.config/fish/config.fish"
	}
	return L("~/.bashrc（登录 shell 不读它时改加到 ~/.bash_profile）")
}

// probeCC 查用户 shell 里的 cc，只查路径、不执行它：没装命令行工具的 Mac 一执行就弹窗。
// 成员 pane 可能是登录 shell，也可能不是（Herdr 的 shell_mode），两种都起不来才算数；两次共用一个时限。
func probeCC(shell string) ccProbe {
	deadline := time.Now().Add(ccProbeTimeout)
	p := probeShell(shell, deadline, "-l", "-i")
	if !p.blocked() {
		return p
	}
	if q := probeShell(shell, deadline, "-i"); !q.blocked() {
		return q
	}
	return p
}

func probeShell(shell string, deadline time.Time, flags ...string) ccProbe {
	script := ccProbePOSIX
	switch filepath.Base(shell) {
	case "zsh", "bash":
	case "fish":
		script = ccProbeFish
	default:
		return ccProbe{}
	}
	result, err := os.CreateTemp("", "nakama-cc-*")
	if err != nil {
		return ccProbe{}
	}
	result.Close()
	defer os.Remove(result.Name())
	cmd := exec.Command(shell, append(flags, "-c", script)...)
	cmd.Env = append(os.Environ(), "TERM=dumb", "NAKAMA_CC_PROBE="+result.Name())
	// 新会话：交互 shell 碰不到当前终端的前台进程组，也能按组整个结束。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return ccProbe{}
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	timedOut := false
	select {
	case <-done:
	case <-time.After(time.Until(deadline)):
		timedOut = true
	}
	// rc 留下的后台进程也一并结束。
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	<-done
	if timedOut {
		return ccProbe{}
	}
	f, err := os.Open(result.Name())
	if err != nil {
		return ccProbe{}
	}
	defer f.Close()
	out, _ := io.ReadAll(io.LimitReader(f, 64<<10))
	for _, line := range strings.Split(string(out), "\n") {
		if line == "MISSING" {
			return ccProbe{known: true}
		}
		if p, ok := strings.CutPrefix(line, "FOUND:"); ok && p != "" {
			return ccProbe{known: true, path: p}
		}
	}
	return ccProbe{}
}

// Linux 的 cc 经 /etc/alternatives 最终链到带目标三元组或版本号的编译器。
var linuxCompilerRe = regexp.MustCompile(`^([a-z0-9_]+-[a-z0-9_-]+-)?(gcc|clang)(-[0-9]+(\.[0-9]+)*)?$`)

func isSystemCompiler(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	candidates := []string{filepath.Clean(path)}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		candidates = append(candidates, real)
	}
	return slices.ContainsFunc(candidates, func(p string) bool {
		base := filepath.Base(p)
		plain := base == "cc" || base == "clang" || base == "gcc"
		switch {
		case p == "/bin/cc" || plain && filepath.Dir(p) == "/usr/bin":
			return true
		case strings.HasPrefix(p, "/Library/Developer/CommandLineTools/"),
			strings.HasPrefix(p, "/Applications/Xcode") && strings.Contains(p, ".app/"):
			return plain
		}
		return (strings.HasPrefix(p, "/usr/bin/") || strings.HasPrefix(p, "/usr/lib/")) && linuxCompilerRe.MatchString(base)
	})
}
