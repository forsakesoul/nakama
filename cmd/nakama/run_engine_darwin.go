//go:build darwin

package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"os"
	"os/exec"
	"os/signal"
	"runtime/debug"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const hostingSupported = true

// 引擎退出后终端可能停在备用屏、括号粘贴、鼠标上报或扩展键盘模式里。
const resetModes = "\x1b[?1049l\x1b[?2004l\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1006l\x1b[?1004l\x1b[<u\x1b[?25h\x1b[0m\r\n"

func runEngine(args []string) int {
	run, ok := parseEngineRun(args, os.Environ())
	path, supported := "", false
	if ok {
		path, supported = run.hostable()
	}
	var orig syscall.Termios
	supported = supported && termios(0, syscall.TIOCGETA, &orig) == nil && os.Getenv("REX_BLOCK") != ""
	a := &app{stdout: os.Stdout, stderr: os.Stderr, root: pluginRoot(), poll: time.Second, diag: &diagRec{}}
	if !supported {
		a.warnf("%s", L("这条启动命令展开后不是 claude，按原方式启动：不支持自动收起。"))
		return runUnsupported
	}
	// 父进程自己派生的 wake 等命令要找到同一份状态；引擎的环境已在上面取走，不受影响。
	os.Setenv("HERDR_PLUGIN_STATE_DIR", run.state)
	os.Setenv("NAKAMA_RUNTIME", "rex")
	a.st = store{dir: run.state}.sub("rex")
	if os.Getenv("NAKAMA_NO_AUTO_RESEND") != "1" {
		a.spawn = spawnDetached
	}
	h := &engineHost{a: a, run: run, path: path, orig: orig, pane: os.Getenv("REX_BLOCK")}
	return h.loop()
}

type engineHost struct {
	a          *app
	run        engineRun
	path, pane string
	orig       syscall.Termios
}

func (h *engineHost) loop() int {
	lock := h.a.engineFile(h.pane, ".lock")
	if mkdirSecure(h.a.engineFile("", "")) != nil {
		return runUnsupported
	}
	f, err := os.OpenFile(lock, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil || !flockWithin(f, waiterGrace) {
		h.a.warnf("%s", L("这个 pane 已有父进程在托管引擎。"))
		return runUnsupported
	}
	defer f.Close()
	// 终端信号只发给前台的引擎组；这里接住而不是忽略，子进程启动时才能恢复默认。
	sig := make(chan os.Signal, 16)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM, syscall.SIGHUP)
	for {
		status := h.runChild(sig)
		os.Remove(h.a.engineFile(h.pane, ".json"))
		if status < 0 {
			return h.leave(2)
		}
		// 抢不回前台就读不到、清不掉输入，hold 不成功不往下走。
		if !h.hold() {
			return status
		}
		op, resting := h.a.restingExit(h.run)
		if !resting || !h.wait(op, sig) {
			return h.leave(status)
		}
	}
}

// leave 是引擎启动过之后交还 shell 的唯一出口。
func (h *engineHost) leave(status int) int {
	if h.hold() {
		os.Stdout.WriteString(resetModes)
	}
	// 引擎自己的退出码不能让 shell 再启动一次。
	if status == runUnsupported {
		return 1
	}
	return status
}

// hold 拿回前台、清掉输入、还原终端模式，三样都做到才返回 true；做不到就停在这里重试，
// 期间持续清输入。终端没了，或启动本进程的 shell 没了（终端归外层 shell，不能抢），返回 false。
func (h *engineHost) hold() bool {
	for warned := false; os.Getppid() != 1 && termios(0, syscall.TIOCGETA, &syscall.Termios{}) == nil; warned = true {
		signal.Ignore(syscall.SIGTTOU, syscall.SIGTTIN)
		flushed := flushInput()
		if grabTerminal() && flushed && flushInput() && termios(0, syscall.TIOCSETA, &h.orig) == nil {
			return true
		}
		if !warned {
			h.a.warnf("%s", L("暂时取不回终端，停在这里重试；期间的输入会被丢弃。"))
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false
}

func ioctlInt(req uintptr, v int32) bool {
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, 0, req, uintptr(unsafe.Pointer(&v)))
	return e == 0
}

func flushInput() bool { return ioctlInt(syscall.TIOCFLUSH, 1) } // 1 是 FREAD

// runChild 启动引擎并等它退出，返回 shell 习惯的退出码；启动失败返回 -1。
func (h *engineHost) runChild(sig chan os.Signal) int {
	cmd := exec.Command(h.path, h.run.argv[1:]...)
	cmd.Args[0] = h.run.argv[0]
	cmd.Env = h.run.env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Foreground: true, Ctty: 0}
	signal.Notify(make(chan os.Signal, 1), syscall.SIGTTOU, syscall.SIGTTIN) // 忽略会被子进程继承，单用 Reset 撤不掉
	signal.Reset(syscall.SIGTTOU, syscall.SIGTTIN)
	if err := cmd.Start(); err != nil {
		h.a.warnf("%v", err)
		return -1
	}
	pid := cmd.Process.Pid
	defer cmd.Process.Release()
	h.register(pid)
	// pane 关闭或父进程被要求结束：引擎一起结束，不留孤儿。
	defer forward(sig, func(s os.Signal) {
		if s == syscall.SIGTERM || s == syscall.SIGHUP {
			_ = syscall.Kill(-pid, s.(syscall.Signal))
		}
	})()
	debug.FreeOSMemory() // 本进程跨收起周期常驻：还掉启动引擎用过的堆
	var ws syscall.WaitStatus
	for {
		if _, err := syscall.Wait4(pid, &ws, syscall.WUNTRACED, nil); err == syscall.EINTR {
			continue
		} else if err != nil {
			h.a.warnf("%v", err)
			_ = syscall.Kill(-pid, syscall.SIGHUP)
			return -1
		}
		// shell 没了还被停住（后台读终端）：反复唤醒只会空转。退出后引擎组成为孤儿组，读终端只报错、不再停住。
		if !ws.Stopped() || os.Getppid() == 1 {
			break
		}
		h.suspend(pid)
	}
	if ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ws.ExitStatus()
}

// forward 把收到的信号交给 fn；返回的停止函数等协程退出，旧协程不会吃掉下一阶段的信号。
func forward(sig chan os.Signal, fn func(os.Signal)) (stop func()) {
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-done:
				return
			case s := <-sig:
				fn(s)
			}
		}
	}()
	return func() { close(done); <-stopped }
}

// register 写登记；读不到启动时间就不写，这次按没有托管处理。
func (h *engineHost) register(engine int) {
	rec := engineRecord{Version: engineRecordV, PID: os.Getpid(), Team: h.run.team, Member: h.run.member, EnginePID: engine}
	if model, effort, ok := launchArgs(h.run.argv); ok {
		rec.Model, rec.Effort, rec.Pct = model, effort, cmp.Or(h.run.getenv("CLAUDE_AUTOCOMPACT_PCT_OVERRIDE"), "0")
	}
	var ok, eok bool
	_, rec.Start, ok = procInfo(rec.PID)
	_, rec.EngineStart, eok = procInfo(engine)
	b, _ := json.Marshal(rec) // 只有字符串与整数，不会失败
	if !ok || !eok || writeAtomic(h.a.engineFile(h.pane, ".json"), append(b, '\n')) != nil {
		h.a.warnf("%s", L("无法登记托管信息，这次不会被自动收起。"))
	}
}

// suspend 处理引擎被 ctrl+z 停住：把终端交还 shell 并停下自己，fg 之后再交给引擎。
func (h *engineHost) suspend(engine int) {
	var mode syscall.Termios
	saved := termios(0, syscall.TIOCGETA, &mode) == nil
	h.leave(0)
	// bg 让本进程在后台继续时不能抢终端，停回去等 fg；shell 或终端没了就别停，停了再没有 SIGCONT。
	for os.Getppid() != 1 && termios(0, syscall.TIOCGETA, &syscall.Termios{}) == nil {
		restHook("before-stop")
		// 用 SIGTSTP：shell 恰好在检查之后退出时，内核不会让孤儿进程组停住。本进程从不接住或忽略它。
		_ = syscall.Kill(os.Getpid(), syscall.SIGTSTP)
		time.Sleep(50 * time.Millisecond)
		if fdForeground(0) {
			break
		}
	}
	signal.Ignore(syscall.SIGTTOU, syscall.SIGTTIN)
	if os.Getppid() == 1 || !saved || termios(0, syscall.TIOCSETA, &mode) != nil || !setForeground(engine) {
		_ = syscall.Kill(-engine, syscall.SIGHUP)
	}
	signal.Reset(syscall.SIGTTOU, syscall.SIGTTIN)
	_ = syscall.Kill(-engine, syscall.SIGCONT)
}

func setForeground(pgrp int) bool { return ioctlInt(syscall.TIOCSPGRP, int32(pgrp)) }

// grabTerminal 让本进程组回到前台。后台进程组改前台会收到 SIGTTOU，调用方须先忽略；
// 用 signal.Notify 接住的话 tcsetpgrp 会一直返回 EINTR。测试可替换。
var grabTerminal = func() bool {
	return setForeground(syscall.Getpgrp()) && fdForeground(0)
}

// waiting 读这次收起现在的状态。读不出、或成员的 pane、会话、托管标记和进入等待时不一样，都返回 false。
func (h *engineHost) waiting(op, session string) (*Team, *Rest, bool) {
	t, err := h.a.st.load(h.run.team)
	if err != nil {
		return nil, nil, false
	}
	r, rest := t.role(h.run.member), t.resting(h.run.member)
	ok := r != nil && rest != nil && rest.OpID == op && rest.Hosted && r.Identity != nil &&
		string(r.Pane) == h.pane && r.Identity.PaneID == h.pane && (session == "" || r.Identity.Session == session)
	return t, rest, ok
}

// wait 在前台等这次收起结束：返回 true 表示已放行恢复，并已把启动参数换成接回原会话。
func (h *engineHost) wait(op string, sig chan os.Signal) (resumed bool) {
	a, id, key := h.a, h.run.team, h.run.member
	// 与 rest-wait 同一把锁：send、wake、面板看到有人在等，只改状态，不往 pane 里输入。
	release, ok := a.tryWaiter(restWaiterKey(op))
	if !ok {
		return false
	}
	defer release()
	t, _, ok := h.waiting(op, "")
	if !ok {
		return false
	}
	session := t.role(key).Identity.Session
	raw := h.orig
	raw.Lflag &^= syscall.ICANON | syscall.ECHO | syscall.ISIG | syscall.IEXTEN
	raw.Iflag &^= syscall.ICRNL | syscall.IXON
	raw.Cc[syscall.VMIN], raw.Cc[syscall.VTIME] = 0, 1
	if termios(0, syscall.TIOCSETA, &raw) != nil {
		return false
	}
	flushInput()
	os.Stdout.WriteString(resetModes + "\x1b[?2004h")
	a.outf(L("[Nakama] %s 已收起，对话保留。按回车恢复；也可以用面板或 wake。Ctrl-C 退出等待。\r\n"), key)

	events, err := newWaitEvents(a.st.teamsDir(), raw)
	if err != nil {
		h.a.warnf("%v", err)
		return false
	}
	defer events.close()
	// 结束信号只唤醒主循环，从同一个出口走。
	var quit atomic.Bool
	defer forward(sig, func(os.Signal) {
		quit.Store(true)
		events.wakeUp()
	})()
	var paste pasteState
	var fed time.Time
	take := func(d time.Duration) ([]byte, error) {
		input, err := events.input(d)
		if input != nil {
			fed = time.Now()
		}
		return input, err
	}
	// settle 读掉缓冲里的输入；粘贴只到一半时等到结束标记，或安静满 pasteWait。最晚到 until。
	settle := func(until time.Time) {
		for time.Now().Before(until) {
			d := waitQuiet
			if paste.open || len(paste.held) > 0 {
				d = time.Until(fed.Add(pasteWait))
			}
			if d <= 0 {
				return
			}
			input, err := take(min(d, time.Until(until)))
			if err != nil || input == nil && !paste.open && len(paste.held) == 0 {
				return
			}
			paste.feed(input)
		}
	}
	// 粘贴只到一半就交还 shell，后半截会被执行。
	defer func() {
		if !resumed {
			settle(time.Now().Add(24 * time.Hour))
		}
	}()
	for !quit.Load() {
		_, rest, ok := h.waiting(op, session)
		if !ok {
			return false
		}
		if rest.Phase == restWaking {
			// 别的途径唤醒时粘贴可能还没完，最多等 pasteWait。
			settle(time.Now().Add(pasteWait))
			if t, rest, ok = h.waiting(op, session); !ok || quit.Load() {
				return false
			}
			return h.resume(t, key, rest)
		}
		limit := time.Duration(-1)
		if paste.open {
			limit = max(time.Until(fed.Add(pasteWait)), 0)
		}
		input, err := take(limit)
		if err != nil {
			return false
		}
		if input == nil {
			if paste.open && time.Since(fed) >= pasteWait {
				paste = pasteState{} // 结束标记丢了
			}
			continue
		}
		outsidePaste := !paste.open && len(paste.held) == 0
		outside := paste.feed(input)
		if !paste.open && string(paste.held) == "\x1b" {
			paste.held = nil // 单独按下的 Esc
		}
		switch {
		case len(outside) > 0 && len(bytes.Trim(outside, "\x03")) == 0:
			return false
		case outsidePaste && aloneEnter(input):
			// 写下 waking 之前再核对一次身份。
			if _, _, ok := h.waiting(op, session); !ok {
				return false
			}
			a.wakeByEnter(id, key, op)
		}
	}
	return false
}

const waitQuiet = 150 * time.Millisecond

var pasteWait = 5 * time.Second

// waitEvents 用一个 kqueue 同时等终端输入和状态目录变化：空闲时不醒。
type waitEvents struct {
	kq, dir int
	wake    [2]int
	raw     syscall.Termios
}

func (w waitEvents) wakeUp() { _, _ = syscall.Write(w.wake[1], []byte{0}) }

// newWaitEvents 返回前两个事件都已登记，之后的改动不会漏掉。
func newWaitEvents(dir string, raw syscall.Termios) (w waitEvents, err error) {
	w = waitEvents{raw: raw, kq: -1, dir: -1, wake: [2]int{-1, -1}}
	defer func() {
		if err != nil {
			w.close()
		}
	}()
	if w.dir, err = syscall.Open(dir, syscall.O_EVTONLY|syscall.O_CLOEXEC, 0); err != nil {
		return w, err
	}
	if w.kq, err = syscall.Kqueue(); err != nil {
		return w, err
	}
	if err = syscall.Pipe(w.wake[:]); err != nil {
		return w, err
	}
	syscall.CloseOnExec(w.wake[0])
	syscall.CloseOnExec(w.wake[1])
	changes := make([]syscall.Kevent_t, 3)
	syscall.SetKevent(&changes[2], w.wake[0], syscall.EVFILT_READ, syscall.EV_ADD|syscall.EV_CLEAR)
	syscall.SetKevent(&changes[0], 0, syscall.EVFILT_READ, syscall.EV_ADD)
	syscall.SetKevent(&changes[1], w.dir, syscall.EVFILT_VNODE, syscall.EV_ADD|syscall.EV_CLEAR)
	changes[1].Fflags = syscall.NOTE_WRITE
	_, err = syscall.Kevent(w.kq, changes, nil, nil)
	return w, err
}

func (w waitEvents) close() {
	for _, fd := range []int{w.kq, w.dir, w.wake[0], w.wake[1]} {
		syscall.Close(fd)
	}
}

// poll 等下一批事件；d 小于 0 时一直等。readable 表示终端有输入。
func (w waitEvents) poll(d time.Duration) (readable bool, err error) {
	var timeout *syscall.Timespec
	if d >= 0 {
		ts := syscall.NsecToTimespec(int64(d))
		timeout = &ts
	}
	got := make([]syscall.Kevent_t, 3)
	for {
		n, err := syscall.Kevent(w.kq, nil, got, timeout)
		if err == syscall.EINTR {
			continue
		}
		for _, e := range got[:max(n, 0)] {
			readable = readable || e.Ident == 0
		}
		return readable, err
	}
}

// input 最多等 d（小于 0 一直等）：终端有输入时读到终端安静 waitQuiet 为止，状态目录的事件不算安静；
// 只有状态变化或超时返回 nil。
func (w waitEvents) input(d time.Duration) ([]byte, error) {
	readable, err := w.poll(d)
	if err != nil || !readable {
		return nil, err
	}
	var input []byte
	buf := make([]byte, 4096)
	for readable {
		// 被外部停住再 fg 后 shell 会把终端改回普通模式，那时读会一直堵住，收不到结束信号。
		_ = termios(0, syscall.TIOCSETA, &w.raw)
		n, err := syscall.Read(0, buf)
		if err != nil && err != syscall.EINTR && err != syscall.EAGAIN {
			return nil, err
		}
		if n <= 0 && len(input) == 0 {
			return nil, termios(0, syscall.TIOCGETA, &syscall.Termios{}) // 终端没了才报错
		}
		input = append(input, buf[:max(n, 0)]...)
		readable = false
		for until := time.Now().Add(waitQuiet); !readable && time.Now().Before(until); {
			if readable, err = w.poll(max(time.Until(until), 0)); err != nil {
				return nil, err
			}
		}
	}
	return input, nil
}

// resume 还原终端并把参数换成接回原会话。
func (h *engineHost) resume(t *Team, key string, rest *Rest) bool {
	h.run.argv = resumed(h.run.argv, t.role(key).Identity.Session)
	if p := rest.ResumePct; p != nil {
		h.run.unsetEnv("CLAUDE_AUTOCOMPACT_PCT_OVERRIDE")
		if *p > 0 {
			h.run.setEnv("CLAUDE_AUTOCOMPACT_PCT_OVERRIDE", strconv.Itoa(*p))
		}
	}
	flushInput()
	_ = termios(0, syscall.TIOCSETA, &h.orig)
	os.Stdout.WriteString("\x1b[?2004l")
	return true
}
