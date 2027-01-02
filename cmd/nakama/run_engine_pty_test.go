//go:build darwin

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// 前 n 次抢不回终端。
func breakTerminalGrab() {
	n, _ := strconv.Atoi(os.Getenv("NAKAMA_TEST_NO_TTY_GRAB"))
	real := grabTerminal
	grabTerminal = func() bool {
		if n > 0 {
			n--
			return false
		}
		return real()
	}
}

// fakeEngine 像引擎那样占着终端：关掉行缓冲和回显，记下启动参数与收到的输入。
func fakeEngine() {
	log, _ := os.OpenFile(os.Getenv("NAKAMA_FAKE_ENGINE_LOG"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	var saved syscall.Termios
	_ = termios(0, syscall.TIOCGETA, &saved)
	raw := saved
	raw.Lflag &^= syscall.ICANON | syscall.ECHO
	_ = termios(0, syscall.TIOCSETA, &raw)
	if os.Getenv("NAKAMA_FAKE_ENGINE_IGNORE_HUP") != "" {
		signal.Ignore(syscall.SIGHUP)
	}
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	var leaving atomic.Bool
	go func() {
		<-term
		leaving.Store(true)
		time.Sleep(200 * time.Millisecond) // 退出中：此时到达的输入没人读
		_ = termios(0, syscall.TIOCSETA, &saved)
		os.Exit(143)
	}()
	fmt.Fprintf(log, "start %s\n", strings.Join(os.Args[1:], " "))
	if signal.Ignored(syscall.SIGTTOU) || signal.Ignored(syscall.SIGTTIN) {
		fmt.Fprintln(log, "inherited-ignore")
	}
	fmt.Println("engine-up")
	buf := make([]byte, 4096)
	line := ""
	for {
		for leaving.Load() {
			time.Sleep(time.Millisecond)
		}
		n, err := syscall.Read(0, buf)
		if err == syscall.EINTR {
			continue
		}
		if n <= 0 {
			os.Exit(1)
		}
		line += strings.ReplaceAll(string(buf[:n]), "\r", "\n")
		for {
			head, tail, ok := strings.Cut(line, "\n")
			if !ok {
				break
			}
			line = tail
			fmt.Fprintf(log, "in %s\n", head)
			fmt.Printf("got:%s\n", head)
			if head == "quit87" {
				_ = termios(0, syscall.TIOCSETA, &saved)
				os.Exit(runUnsupported)
			}
			if head == "exit" {
				_ = termios(0, syscall.TIOCSETA, &saved)
				os.Exit(0)
			}
		}
	}
}

// hostedPTY 是一个跑着交互 zsh 的伪终端，里面可以启动父进程与假引擎。
type hostedPTY struct {
	*ptySession
	e                      *tenv
	id, pane, engine, logf string
	line                   string
}

// 托管用例里的子进程就是本测试二进制：用例经环境变量缩短它等粘贴结束的时长。
func init() {
	if d, err := time.ParseDuration(os.Getenv("NAKAMA_TEST_PASTE_WAIT")); err == nil {
		pasteWait = d
	}
}

func newHostedPTY(t *testing.T, env ...string) *hostedPTY {
	t.Helper()
	e, id := restEnv(t)
	h := &hostedPTY{e: e, id: id, pane: rexPane(e, id, "W1"), engine: filepath.Join(e.root, "hosted", "claude"), logf: filepath.Join(e.root, "engine.log")}
	exe, _ := os.Executable()
	if err := os.MkdirAll(filepath.Dir(h.engine), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, h.engine); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NAKAMA_FAKE_ENGINE_LOG", h.logf)
	t.Setenv("NAKAMA_NO_AUTO_RESEND", "1")
	t.Setenv("REX_BLOCK", h.pane)
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	h.line = fmt.Sprintf("%s --hr-run-main run-engine --state %s --team %s --member W1 -- %s --model haiku",
		posixQuote(exe), posixQuote(os.Getenv("HERDR_PLUGIN_STATE_DIR")), id, posixQuote(h.engine))
	if os.Getenv("NAKAMA_TEST_SHELL") == "bash" {
		h.ptySession = startPTY(t, "", "/bin/bash", "--noprofile", "--norc", "-i")
	} else {
		h.ptySession = startPTY(t, "", "/bin/zsh", "-f", "-i")
	}
	return h
}

func (h *hostedPTY) app() *app {
	return &app{st: newStore().sub("rex"), stderr: &syncBuf{}, stdout: &syncBuf{}}
}

func (h *hostedPTY) until(what string, cond func() bool) {
	h.t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !cond(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			h.t.Fatalf("没有等到%s：\n%q", what, h.out.String())
		}
	}
}

func (h *hostedPTY) seen(sub string, n int) {
	h.t.Helper()
	h.until(fmt.Sprintf("%d 次 %q", n, sub), func() bool { return strings.Count(h.out.String(), sub) >= n })
}

func (h *hostedPTY) engineLog() string {
	b, _ := os.ReadFile(h.logf)
	return string(b)
}

// gone 等父进程退出；它交还终端时会清掉缓存的输入，之后打的字才算数。
func (h *hostedPTY) gone() {
	h.t.Helper()
	h.until("父进程退出", func() bool { return !flockHeld(h.app().engineFile(h.pane, ".lock")) })
}

func (h *hostedPTY) exit() {
	h.t.Helper()
	h.send("exit\r")
	h.gone()
}

// shellWorks：命令由 shell 执行，且终端模式已经还原。
func (h *hostedPTY) shellWorks(tag string) {
	h.t.Helper()
	mark := filepath.Join(h.e.root, "shell-"+tag)
	h.send("stty -a | tr ' ' '\\n' | grep -x -e icanon -e echo -e isig | wc -l > " + mark + "\r")
	h.until("shell 执行 "+tag, func() bool {
		b, _ := os.ReadFile(mark)
		return strings.TrimSpace(string(b)) == "3"
	})
}

func (h *hostedPTY) record() engineRecord {
	h.t.Helper()
	var rec engineRecord
	h.until("登记", func() bool {
		b, err := os.ReadFile(h.app().engineFile(h.pane, ".json"))
		return err == nil && json.Unmarshal(b, &rec) == nil && rec.EnginePID > 0
	})
	return rec
}

func (h *hostedPTY) edit(f func(r *Role)) {
	h.t.Helper()
	ap := h.app()
	t, err := ap.st.load(h.id)
	if err != nil {
		h.t.Fatal(err)
	}
	f(t.role("W1"))
	if err := ap.save(t); err != nil {
		h.t.Fatal(err)
	}
}

func (h *hostedPTY) setRest(phase, op string) {
	h.t.Helper()
	h.edit(func(r *Role) {
		r.Rest = &Rest{At: nowStamp(), PhaseAt: nowStamp(), Phase: phase, OpID: op, Hosted: true}
	})
}

const hostile = "touch LEAK\r" + "\x1b[200~touch LEAK\ntouch LEAK\n\x1b[201~"

// rest 照收起的顺序做：写 stopping、取得执行权、发 SIGTERM；期间不断往终端里送命令。
func (h *hostedPTY) rest(op string, rests int) {
	h.t.Helper()
	rec := h.record()
	h.setRest(restStopping, op)
	if !h.app().claimRest(op + ".exit") {
		h.t.Fatal("claim")
	}
	evil := strings.ReplaceAll(hostile, "LEAK", filepath.Join(h.e.root, "LEAK"))
	if err := syscall.Kill(rec.EnginePID, syscall.SIGTERM); err != nil {
		h.t.Fatal(err)
	}
	for _, delay := range []time.Duration{0, 50, 150, 300} {
		time.Sleep(delay * time.Millisecond)
		h.send(evil)
	}
	h.seen("已收起", rests)
	h.send(evil)
	time.Sleep(400 * time.Millisecond)
	h.send("\x1a") // 等待中的 ctrl+z 不挂起
	time.Sleep(400 * time.Millisecond)
}

func (h *hostedPTY) noLeak() {
	h.t.Helper()
	if _, err := os.Stat(filepath.Join(h.e.root, "LEAK")); err == nil {
		h.t.Fatalf("输入被 shell 执行了：\n%q", h.out.String())
	}
}

// 收起前后送命令与多行粘贴：shell 一次都不执行、引擎一个字都收不到；单独回车才恢复，且接回原会话。
func TestHostedEngineRestAndWake(t *testing.T) {
	h := newHostedPTY(t)
	h.send(h.line + "\r")
	h.seen("engine-up", 1)
	session := restSession(h.e, h.id, "W1")
	for round := 1; round <= 2; round++ {
		op := fmt.Sprintf("op%d", round)
		h.rest(op, round)
		h.noLeak()
		eq(t, h.app().restWaiting(op), true, "父进程持有等待锁")
		h.setRest(restRested, op)
		time.Sleep(400 * time.Millisecond)
		eq(t, strings.Count(h.engineLog(), "start "), round, "状态变化与粘贴都不唤醒")
		h.send("\r")
		h.seen("engine-up", round+1)
		has(t, h.engineLog(), "start --model haiku --resume "+session, "接回原会话")
		// 退出中的旧引擎读走什么不算；刚恢复起来的引擎一个字都不该收到。
		time.Sleep(400 * time.Millisecond)
		log := h.engineLog()
		hasNot(t, log[strings.LastIndex(log, "start "):], "LEAK", "缓存的输入流进了恢复后的引擎")
		h.edit(func(r *Role) { r.Rest = nil })
		h.noLeak()
	}
	h.send("hello\r")
	h.seen("got:hello", 1)
	h.exit()
	h.shellWorks("after-exit")
	eq(t, strings.Count(h.engineLog(), "start "), 3, "正常退出不再启动")
}

// 没有收起标记的退出（崩溃、被结束）交还 shell；等待中按 ctrl+c 也交还。
func TestHostedEngineHandsBack(t *testing.T) {
	h := newHostedPTY(t)
	for i, sig := range []syscall.Signal{syscall.SIGKILL, syscall.SIGTERM} {
		h.send(h.line + "\r")
		h.seen("engine-up", i+1)
		if err := syscall.Kill(h.record().EnginePID, sig); err != nil {
			t.Fatal(err)
		}
		h.gone()
		h.shellWorks(fmt.Sprintf("after-%d", i))
	}
	h.send(h.line + "\r")
	h.seen("engine-up", 3)
	h.rest("op-ctrlc", 1)
	h.send("\x03")
	h.gone()
	h.shellWorks("after-ctrlc")
	eq(t, h.app().restWaiting("op-ctrlc"), false, "不再等待")
	h.noLeak()
}

// ctrl+z 回到 shell，fg 之后引擎接着读输入。
func TestHostedEngineSuspend(t *testing.T) {
	h := newHostedPTY(t)
	h.send(h.line + "\r")
	h.seen("engine-up", 1)
	h.send("\x1a")
	h.seen("suspended", 1)
	h.shellWorks("suspended")
	h.send("fg\r")
	time.Sleep(500 * time.Millisecond)
	h.send("back\r")
	h.seen("got:back", 1)
	h.exit()
	h.shellWorks("after-fg")
}

// 抢不回终端时停在原地：这期间的输入一条也不执行，抢回之后才交还 shell。
func TestHostedEngineNoGrab(t *testing.T) {
	h := newHostedPTY(t, "NAKAMA_TEST_NO_TTY_GRAB=15")
	h.send(h.line + "\r")
	h.seen("engine-up", 1)
	if err := syscall.Kill(h.record().EnginePID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	h.seen("暂时取不回终端", 1)
	for range 4 {
		h.send("touch " + filepath.Join(h.e.root, "LEAK") + "\r")
		time.Sleep(200 * time.Millisecond)
		eq(t, flockHeld(h.app().engineFile(h.pane, ".lock")), true, "父进程不退出")
	}
	h.gone()
	h.shellWorks("after-nograb")
	h.noLeak()
}

func (h *hostedPTY) restToWaiting(op string) {
	h.t.Helper()
	rec := h.record()
	waited := strings.Count(h.out.String(), "已收起")
	h.setRest(restStopping, op)
	if !h.app().claimRest(op + ".exit") {
		h.t.Fatal("claim")
	}
	if err := syscall.Kill(rec.EnginePID, syscall.SIGTERM); err != nil {
		h.t.Fatal(err)
	}
	h.seen("已收起", waited+1)
	h.setRest(restRested, op)
}

func (h *hostedPTY) starts() int { return strings.Count(h.engineLog(), "start ") }

// 括号粘贴分几批到、标记被拆开、中间夹着单独的回车：都不唤醒，也不流进恢复后的引擎。
func TestHostedEnginePasteAcrossBatches(t *testing.T) {
	h := newHostedPTY(t)
	h.send(h.line + "\r")
	h.seen("engine-up", 1)
	h.restToWaiting("op-paste")
	for _, part := range []string{"\x1b[20", "0~first", "\r", "tail\x1b[2", "01~"} {
		h.send(part)
		time.Sleep(400 * time.Millisecond)
		eq(t, h.starts(), 1, part)
	}
	h.send("\x1b[200~first")
	time.Sleep(400 * time.Millisecond)
	h.setRest(restWaking, "op-paste") // 别的途径唤醒时粘贴还没完
	time.Sleep(700 * time.Millisecond)
	eq(t, h.starts(), 1, "等粘贴结束")
	h.send("\rtail-two\r\x1b[201~")
	h.seen("engine-up", 2)
	time.Sleep(400 * time.Millisecond)
	log := h.engineLog()
	hasNot(t, log[strings.LastIndex(log, "start "):], "tail", "尾段流进了恢复后的引擎")
}

// 等待期间会话换了：清掉输入交还 shell，不用旧参数启动。
func TestHostedEngineIdentityDrift(t *testing.T) {
	for _, drift := range []string{"waking", "enter", "pane"} {
		t.Run(drift, func(t *testing.T) {
			h := newHostedPTY(t)
			h.send(h.line + "\r")
			h.seen("engine-up", 1)
			h.restToWaiting("op-drift")
			h.edit(func(r *Role) {
				if drift == "pane" { // 成员挪到了别的 pane，会话没变
					other := string(r.Pane) + "9" // 仍是合法的 ID，状态能读
					r.Pane, r.Identity.PaneID = NullStr(other), other
					if r.LaunchIdentity != nil {
						r.LaunchIdentity.PaneID = other
					}
					return
				}
				r.Identity.Session = "other-session"
				if drift == "waking" {
					r.Rest.enter(restWaking)
				}
			})
			if drift == "enter" {
				time.Sleep(300 * time.Millisecond)
				h.send("\r")
			}
			h.gone()
			eq(t, h.starts(), 1, "不启动")
			h.shellWorks("after-drift")
		})
	}
}

// 启动行里的别名只展开一次，程序按展开出的 PATH 找；展开后不是 claude 时照原来那一行执行一次。
func TestHostedLineAlias(t *testing.T) {
	for _, shell := range [][]string{{"/bin/zsh", "-f", "-i"}, {"/bin/bash", "--norc", "--noprofile", "-i"}} {
		t.Run(filepath.Base(shell[0]), func(t *testing.T) {
			h := newHostedPTY(t, "CLAUDE_AUTOCOMPACT_PCT_OVERRIDE=")
			a := &app{rt: rex.New(), st: newStore().sub("rex"), stdout: &syncBuf{}, stderr: &syncBuf{}}
			eq(t, a.writeRestAuto(restAuto{Version: 1, Enabled: true, Owner: restOwner24h}), nil, "打开")
			h.e.rexEditState(func(st *fakeRexState) {
				for _, b := range st.Blocks {
					b.Fg = "zsh"
				}
			})
			count := filepath.Join(h.e.root, "expanded")
			line := a.hostedLine(h.id, "W1", h.pane, "cc/haiku:low", "cc --model haiku --effort low")
			has(t, line, "nk-run", "套上了父进程")
			h.ptySession = startPTY(t, "", shell...)
			h.send("alias cc='PATH=" + filepath.Dir(h.engine) + ":/usr/bin:/bin EMPTY= claude $(echo x >> " + count + ")'\r")
			h.send(line + "\r")
			h.seen("engine-up", 1)
			has(t, h.engineLog(), "start --model haiku --effort low", "参数")
			rec := h.record()
			eq(t, rec.Model+" "+rec.Effort+" "+rec.Pct, "haiku low 0", "登记解析后的三项")
			h.exit()
			b, _ := os.ReadFile(count)
			eq(t, string(b), "x\n", "别名里的命令替换只执行一次")

			mark := filepath.Join(h.e.root, "fallback")
			h.send("alias cc='echo plain >> " + mark + "'\r")
			h.send(line + "\r")
			h.until("按原方式执行", func() bool {
				b, _ := os.ReadFile(mark)
				return len(b) > 0
			})
			time.Sleep(300 * time.Millisecond)
			b, _ = os.ReadFile(mark)
			eq(t, strings.Count(string(b), "plain"), 1, "原来那一行只执行一次")
		})
	}
}

// running 启动父进程与引擎，返回父进程号。
func (h *hostedPTY) running() int {
	h.t.Helper()
	h.send(h.line + "\r")
	h.seen("engine-up", 1)
	return h.record().PID
}

// 粘贴进行中交还 shell：后到的带回车命令一条也不执行。
func TestHostedEnginePasteHandBack(t *testing.T) {
	for name, trigger := range map[string]func(h *hostedPTY, parent int){
		"状态被清":  func(h *hostedPTY, _ int) { h.edit(func(r *Role) { r.Rest = nil }) },
		"状态读不出": func(h *hostedPTY, _ int) { writeFile(h.t, h.app().st.file(h.id), []byte("{")) },
		"身份变化":  func(h *hostedPTY, _ int) { h.edit(func(r *Role) { r.Identity.Session = "other-session" }) },
		"pane 变化": func(h *hostedPTY, _ int) {
			h.edit(func(r *Role) {
				other := string(r.Pane) + "9" // 仍是合法的 ID，状态能读
				r.Pane, r.Identity.PaneID = NullStr(other), other
				if r.LaunchIdentity != nil {
					r.LaunchIdentity.PaneID = other
				}
			})
		},
		"SIGTERM": func(h *hostedPTY, parent int) { _ = syscall.Kill(parent, syscall.SIGTERM) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHostedPTY(t)
			parent := h.running()
			h.restToWaiting("op-hand")
			h.send("\x1b[200~first\r")
			time.Sleep(400 * time.Millisecond)
			trigger(h, parent)
			leak := "touch " + filepath.Join(h.e.root, "LEAK") + "\r"
			for range 3 {
				time.Sleep(400 * time.Millisecond)
				h.send(leak)
			}
			time.Sleep(400 * time.Millisecond)
			h.send("\x1b[201~")
			h.gone()
			h.shellWorks("after-hand")
			h.noLeak()
			eq(t, h.starts(), 1, "不启动")
		})
	}
}

// 结束标记丢了：安静够久就当粘贴结束。超过 1 MB 的粘贴照样认得结束标记。
func TestHostedEnginePasteLostOrHuge(t *testing.T) {
	const wait = 2 * time.Second // 产品默认 5 秒
	h := newHostedPTY(t, "NAKAMA_TEST_PASTE_WAIT="+wait.String())
	h.running()
	h.restToWaiting("op-lost")
	h.send("\x1b[200~lost")
	time.Sleep(wait + time.Second/2)
	h.send("\r")
	h.seen("engine-up", 2)
	h.edit(func(r *Role) { r.Rest = nil })
	h.restToWaiting("op-huge")
	h.send("\x1b[200~" + strings.Repeat("a line of pasted text\r", 65000) + "\x1b[201~")
	// 须明显短于 wait，否则漏认结束标记时超时会替它清掉粘贴状态，用例照样通过。
	time.Sleep(time.Second)
	eq(t, h.starts(), 2, "粘贴不唤醒")
	h.send("\r")
	h.seen("engine-up", 3)
	h.edit(func(r *Role) { r.Rest = nil })
	h.restToWaiting("op-ctrlc")
	h.send("\x1b[200~lost")
	time.Sleep(wait + time.Second/2)
	h.send("\x03")
	h.gone()
	h.shellWorks("after-ctrlc")
}

// 等待时连按 Ctrl-C、先按 Esc 再按 Ctrl-C、收到 SIGINT 都交还 shell。
func TestHostedEngineLeaveKeys(t *testing.T) {
	for name, leave := range map[string]func(h *hostedPTY, parent int){
		"连按": func(h *hostedPTY, _ int) { h.send("\x03\x03\x03") },
		"先按 Esc": func(h *hostedPTY, _ int) {
			h.send("\x1b")
			time.Sleep(400 * time.Millisecond)
			h.send("\x03")
		},
		"SIGINT": func(h *hostedPTY, parent int) { _ = syscall.Kill(parent, syscall.SIGINT) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHostedPTY(t)
			parent := h.running()
			h.restToWaiting("op-keys")
			time.Sleep(300 * time.Millisecond)
			leave(h, parent)
			h.gone()
			h.shellWorks("after-keys")
		})
	}
}

func TestHostedEngineExits(t *testing.T) {
	t.Run("没有取得执行权不等待", func(t *testing.T) {
		h := newHostedPTY(t)
		h.running()
		h.setRest(restStopping, "op-noclaim")
		if err := syscall.Kill(h.record().EnginePID, syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		h.gone()
		hasNot(t, h.out.String(), "已收起", "不进入等待")
	})
	t.Run("引擎以 87 退出", func(t *testing.T) {
		h := newHostedPTY(t)
		mark := filepath.Join(h.e.root, "rc")
		h.send(h.line + "; echo $? > " + mark + "\r")
		h.seen("engine-up", 1)
		h.send("quit87\r")
		h.until("退出码", func() bool {
			b, _ := os.ReadFile(mark)
			return strings.TrimSpace(string(b)) == "1"
		})
	})
	t.Run("父进程收到 SIGTERM", func(t *testing.T) {
		h := newHostedPTY(t)
		parent := h.running()
		engine := h.record().EnginePID
		if err := syscall.Kill(parent, syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		h.gone()
		h.until("引擎结束", func() bool { return syscall.Kill(engine, 0) != nil })
	})
	// ctrl+z 停住之后关掉 pane（或 Rex 停了）：没有人能 fg 了，父进程和引擎都要退出，不能留成停住的孤儿。
	t.Run("停住时关掉终端", func(t *testing.T) {
		h := newHostedPTY(t)
		parent := h.running()
		engine := h.record().EnginePID
		h.send("\x1a")
		h.seen("suspended", 1)
		_ = h.cmd.Process.Kill() // shell 没了：终端随会话首进程一起收回
		h.until("父进程和引擎退出", func() bool { return syscall.Kill(parent, 0) != nil && syscall.Kill(engine, 0) != nil })
	})
	t.Run("bg 不抢终端", func(t *testing.T) {
		h := newHostedPTY(t)
		h.running()
		h.send("\x1a")
		time.Sleep(500 * time.Millisecond)
		h.send("bg\r")
		time.Sleep(500 * time.Millisecond)
		h.shellWorks("while-bg")
		h.send("fg\r")
		time.Sleep(500 * time.Millisecond)
		h.send("back\r")
		h.seen("got:back", 1)
		h.exit()
	})
}

// 等待中粘贴丢了结束标记、状态又被清掉：安静满 5 秒后自己交还，不必等任何按键。
func TestHostedEngineHandBackAfterQuiet(t *testing.T) {
	const wait = 2 * time.Second // 产品默认 5 秒
	h := newHostedPTY(t, "NAKAMA_TEST_PASTE_WAIT="+wait.String())
	h.running()
	h.restToWaiting("op-quiet")
	start := time.Now() // 从发送前计时：安静期从收到输入起算，下限是整个 wait
	h.send("\x1b[200~lost\r")
	time.Sleep(400 * time.Millisecond)
	h.edit(func(r *Role) { r.Rest = nil })
	h.gone()
	if d := time.Since(start); d < wait {
		t.Fatalf("没有等粘贴安静就交还：%v", d)
	}
	h.shellWorks("after-quiet")
	h.noLeak()
}

// 等待中父进程被外部停住再 fg：bash 不替任务恢复终端模式（zsh 会），三种结束方式仍要有效。
func TestHostedEngineStopContinue(t *testing.T) {
	for name, leave := range map[string]func(h *hostedPTY, parent int){
		"ctrl+c":  func(h *hostedPTY, _ int) { h.send("\x03") },
		"SIGINT":  func(_ *hostedPTY, parent int) { _ = syscall.Kill(parent, syscall.SIGINT) },
		"SIGTERM": func(_ *hostedPTY, parent int) { _ = syscall.Kill(parent, syscall.SIGTERM) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHostedPTY(t, "NAKAMA_TEST_SHELL=bash")
			parent := h.running()
			h.restToWaiting("op-stop")
			_ = syscall.Kill(parent, syscall.SIGSTOP)
			h.seen("Stopped", 1)
			h.send("fg\r")
			time.Sleep(700 * time.Millisecond)
			leave(h, parent)
			h.gone()
			h.shellWorks("after-stop")
			eq(t, h.starts(), 1, "不启动")
		})
	}
}

// 收起再恢复出来的引擎照常能 ctrl+z：等待阶段对信号做过的处理不能传给它。
func TestHostedEngineSuspendAfterResume(t *testing.T) {
	h := newHostedPTY(t)
	h.running()
	h.restToWaiting("op-z")
	h.send("\r")
	h.seen("engine-up", 2)
	time.Sleep(300 * time.Millisecond)
	h.send("\x1a")
	h.seen("suspended", 1)
	h.shellWorks("suspended-after-resume")
	h.send("fg\r")
	time.Sleep(500 * time.Millisecond)
	h.send("back\r")
	h.seen("got:back", 1)
	hasNot(t, h.engineLog(), "inherited-ignore", "引擎继承了忽略的终端信号")
	h.exit()
}

// 父进程查完终端、还没停住时 shell 没了：不能留下停住的父进程和引擎。
func TestHostedEngineShellGoneBeforeStop(t *testing.T) {
	h := newHostedPTY(t, "NAKAMA_TEST_STOP_DELAY=1")
	parent := h.running()
	engine := h.record().EnginePID
	h.send("\x1a")
	time.Sleep(500 * time.Millisecond)
	_ = h.cmd.Process.Kill()
	h.until("父进程和引擎退出", func() bool { return syscall.Kill(parent, 0) != nil && syscall.Kill(engine, 0) != nil })
}

// 在里层 shell 启动、停住后退出里层：终端归外层 shell，父进程不能抢走，也不能交给引擎。
// 引擎不理 SIGHUP 时一样要结束，父进程不能反复唤醒它空转。
func TestHostedEngineNestedShell(t *testing.T) {
	for name, env := range map[string][]string{"默认": nil, "引擎忽略 SIGHUP": {"NAKAMA_FAKE_ENGINE_IGNORE_HUP=1"}} {
		t.Run(name, func(t *testing.T) {
			h := newHostedPTY(t, env...)
			h.send("/bin/zsh -f -i\r")
			time.Sleep(500 * time.Millisecond)
			parent := h.running()
			engine := h.record().EnginePID
			h.send("\x1a")
			h.seen("suspended", 1)
			h.send("exit\r") // 第一次只提示还有挂起的任务
			time.Sleep(300 * time.Millisecond)
			h.send("exit\r")
			h.until("父进程和引擎退出", func() bool { return syscall.Kill(parent, 0) != nil && syscall.Kill(engine, 0) != nil })
			time.Sleep(500 * time.Millisecond)
			h.shellWorks("outer")
		})
	}
}
