//go:build darwin

package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/forsakesoul/nakama/internal/runtime"
)

// panelHelper 是 pty 里的子进程：跑面板，结束后报告终端模式是否恢复。
func panelHelper(mode string) {
	cooked := func() string {
		var s syscall.Termios
		if termios(0, syscall.TIOCGETA, &s) != nil {
			return "unknown"
		}
		if s.Lflag&(syscall.ICANON|syscall.ECHO|syscall.ISIG) == syscall.ICANON|syscall.ECHO|syscall.ISIG {
			return "cooked"
		}
		return "raw"
	}
	// 实时查询永远不返回。
	panelHost = func(string, io.Writer) runtime.Host { return stuckHost{} }
	a := &app{stdout: os.Stdout, stderr: os.Stderr, st: newStore()}
	// 代替现有菜单：读一行并回显。
	panelPick = func(c *app, _ []string) error {
		fmt.Println("menu-open")
		line, err := c.readLine()
		fmt.Printf("menu-got=%q cancelled=%t\n", line, err != nil)
		return nil
	}
	os.Setenv("NAKAMA_ANCHOR_PANE", "w0:p1")
	p := newPanel(a)
	p.term = &panelTerm{in: os.Stdin, out: os.Stdout}
	p.reload()
	p.startLoaders()
	p.queue(p.sortedKeys()...)
	if mode == "panic" {
		p.results <- func(*panel) { panic("boom") }
	}
	var err error
	func() {
		defer func() {
			if e := recover(); e != nil {
				fmt.Println("panic:", e)
			}
		}()
		err = p.loop()
	}()
	fmt.Printf("done termios=%s err=%v\n", cooked(), err != nil)
}

type ptySession struct {
	t      *testing.T
	master *os.File
	cmd    *exec.Cmd
	out    syncBuf
}

func (s *ptySession) resize(cols, rows int) {
	ws := struct{ row, col, x, y uint16 }{uint16(rows), uint16(cols), 0, 0}
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, s.master.Fd(), syscall.TIOCSWINSZ, uintptr(unsafe.Pointer(&ws))); e != 0 {
		s.t.Fatal(e)
	}
}

// wait 等输出里出现 sub。
func (s *ptySession) wait(sub string) {
	s.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(s.out.String(), sub); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			s.t.Fatalf("没有等到 %q：\n%q", sub, s.out.String())
		}
	}
}

func (s *ptySession) send(b string) { _, _ = s.master.WriteString(b) }

func openPTY(t *testing.T) (master, slave *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skip("无法打开 pty：", err)
	}
	var name [128]byte
	// 缓冲区地址在系统调用里才转成 uintptr：提前存下来，栈一搬移内核就写到旧地址。
	for _, req := range []struct {
		req uintptr
		arg unsafe.Pointer
	}{{syscall.TIOCPTYGRANT, nil}, {syscall.TIOCPTYUNLK, nil}, {syscall.TIOCPTYGNAME, unsafe.Pointer(&name[0])}} {
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), req.req, uintptr(req.arg)); e != 0 {
			t.Skip("无法配置 pty：", e)
		}
	}
	path, _, _ := strings.Cut(string(name[:]), "\x00")
	slave, err = os.OpenFile(path, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	return master, slave
}

func startPTY(t *testing.T, mode string, argv ...string) *ptySession {
	t.Helper()
	master, slave := openPTY(t)
	defer slave.Close()
	s := &ptySession{t: t, master: master}
	s.resize(80, 20)
	s.cmd = exec.Command(argv[0], argv[1:]...)
	s.cmd.Env = append(os.Environ(), "NAKAMA_PANEL_HELPER="+mode, "NAKAMA_FAKE_HERDR_LOG=")
	s.cmd.Stdin, s.cmd.Stdout, s.cmd.Stderr = slave, slave, slave
	s.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(&s.out, master) }()
	t.Cleanup(func() {
		_ = s.cmd.Process.Kill()
		_ = s.cmd.Wait()
		master.Close()
	})
	return s
}

func startPanelPTY(t *testing.T, mode string) *ptySession {
	t.Helper()
	s := startPTY(t, mode, os.Args[0], "-test.run=^TestPanelPTY$")
	s.wait("\x1b[?1049h")
	return s
}

func TestPanelPTY(t *testing.T) {
	if mode := os.Getenv("NAKAMA_PANEL_HELPER"); mode != "" {
		panelHelper(mode)
		return
	}
	panelTeams(t, 3)
	restored := func(s *ptySession, err bool) {
		s.t.Helper()
		s.wait(fmt.Sprintf("done termios=cooked err=%t", err))
		out := s.out.String()
		if strings.LastIndex(out, "\x1b[?1049l") < strings.LastIndex(out, "\x1b[?1049h") ||
			strings.LastIndex(out, "\x1b[?25h") < strings.LastIndex(out, "\x1b[?25l") {
			s.t.Fatalf("备用屏或光标未恢复：%q", out)
		}
	}
	for _, key := range []string{"q", "\x03"} {
		s := startPanelPTY(t, "run")
		s.wait("读取中")
		// 实时查询卡住时仍能移动、搜索、退出。
		s.send("\x1b[B")
		s.send("/")
		s.wait("_")
		s.send("\r")
		s.send(key)
		restored(s, false)
	}
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		s := startPanelPTY(t, "run")
		s.wait("读取中")
		if err := s.cmd.Process.Signal(sig); err != nil {
			t.Fatal(err)
		}
		restored(s, true)
	}
	s := startPanelPTY(t, "panic")
	s.wait("panic: boom")
	restored(s, false)

	s = startPanelPTY(t, "run")
	s.wait("退出")
	mark := len(s.out.String())
	s.resize(60, 12)
	_ = s.cmd.Process.Signal(syscall.SIGWINCH)
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(s.out.String()[mark:], "\x1b[J"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("尺寸变化后没有重画")
		}
	}
	frame := s.out.String()[mark:]
	frame = frame[:strings.Index(frame, "\x1b[J")]
	lines := strings.Split(frame, "\r\n")
	if len(lines) > 12 {
		t.Fatalf("超出 12 行：%d", len(lines))
	}
	for _, line := range lines {
		if w := textWidth(panelEscapes.ReplaceAllString(strings.TrimRight(line, "\r"), "")); w > 59 {
			t.Fatalf("超出 60 列（%d）：%q", w, line)
		}
	}
	// 让出终端给现有菜单：整行输入可用，回车后回到面板。
	s = startPanelPTY(t, "run")
	s.wait("读取中")
	s.send("m")
	s.wait("menu-open")
	s.send("hello\r")
	s.wait(`menu-got="hello" cancelled=false`)
	s.wait("按回车返回面板")
	mark = len(s.out.String())
	s.send("\r")
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(s.out.String()[mark:], "\x1b[?1049h"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("没有回到面板：%q", s.out.String()[mark:])
		}
	}
	s.repainted(mark, "菜单返回")
	// Ctrl-C 只取消菜单；回到面板后第一个按键不被遗留的读吞掉。
	s.send("m")
	for deadline := time.Now().Add(10 * time.Second); strings.Count(s.out.String(), "menu-open") < 2; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("菜单没有再次打开")
		}
	}
	mark = len(s.out.String())
	s.send("\x03")
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(s.out.String()[mark:], "\x1b[?1049h"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("Ctrl-C 后没有回到面板：%q", s.out.String()[mark:])
		}
	}
	has(t, s.out.String()[mark:], "cancelled=true", "菜单被取消")
	s.send("q")
	restored(s, false)

	s = startPanelPTY(t, "run")
	s.wait("退出")
	mark = len(s.out.String())

	// 尺寸没变的信号也要整屏重画：宿主可能已经清过屏。
	_ = s.cmd.Process.Signal(syscall.SIGWINCH)
	s.repainted(mark, "同尺寸的信号")
	// Ctrl-Z：子进程是会话首进程，进程组是孤儿组，SIGTSTP 不会停住它；面板应照常回到画面并能退出。
	mark = len(s.out.String())
	s.send("\x1a")
	s.repainted(mark, "没停住的 Ctrl-Z")
	s.send("q")
	restored(s, false)
}

// 从有作业控制的交互式 shell 里启动：Ctrl-Z 停住面板并还原终端，fg 回到面板。
func TestPanelPTYSuspendInShell(t *testing.T) {
	var shell []string
	for _, c := range [][]string{{"zsh", "-f", "-i"}, {"bash", "--norc", "--noprofile", "-i"}} {
		if path, err := exec.LookPath(c[0]); err == nil {
			shell = append([]string{path}, c[1:]...)
			break
		}
	}
	if shell == nil {
		t.Skip("没有 zsh 或 bash")
	}
	newEnv(t)
	s := startPTY(t, "run", shell...)
	s.send(posixQuote(os.Args[0]) + " '-test.run=^TestPanelPTY$'; echo PANEL=$?\n")
	s.wait("退出")
	mark := len(s.out.String())
	after := func(sub string) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); !strings.Contains(s.out.String()[mark:], sub); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("没有等到 %q：%q", sub, s.out.String()[mark:])
			}
		}
	}
	s.send("\x1a")
	after("\x1b[?1049l")
	s.send("stty -a | grep -q -- '-icanon' || echo CANON$((40+2))\n")
	after("CANON42")
	mark = len(s.out.String())
	s.send("fg\n")
	after("\x1b[?1049h")
	s.repainted(mark, "fg 之后")
	s.send("q")
	after("done termios=cooked")
	s.send("exit\n")
}

// 取消之后到达的输入留给面板，不被还在等的旧读取走。
func TestCancelledLineReaderLeavesInput(t *testing.T) {
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	defer wr.Close()
	fd := int(rd.Fd())
	for range 5 {
		done, got := make(chan struct{}), make(chan int)
		go func() {
			n, _ := (&cancelReader{fd, done}).Read(make([]byte, 8))
			got <- n
		}()
		time.Sleep(30 * time.Millisecond)
		close(done)
		_, _ = wr.WriteString("q")
		eq(t, <-got, 0, "取消后不读")
		b := make([]byte, 8)
		n, _ := syscall.Read(fd, b)
		eq(t, string(b[:max(n, 0)]), "q", "输入还在")
	}
}

func TestPanelEnterRestoresTerminalOnWriteError(t *testing.T) {
	master, slave := openPTY(t)
	defer master.Close()
	defer slave.Close()
	out, err := os.Open(os.DevNull) // 只读打开，写入必然失败
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	var before, after syscall.Termios
	if err := termios(slave.Fd(), syscall.TIOCGETA, &before); err != nil {
		t.Fatal(err)
	}
	term := &panelTerm{in: slave, out: out}
	eq(t, term.enter() != nil, true, "返回写入错误")
	if err := termios(slave.Fd(), syscall.TIOCGETA, &after); err != nil {
		t.Fatal(err)
	}
	eq(t, after.Lflag, before.Lflag, "终端设置已还原")
	eq(t, after.Iflag, before.Iflag, "终端设置已还原")
}

// select 被信号打断时 fd 集合原样返回，不能当成可读。
func TestCancelledLineReaderInterruptedSelect(t *testing.T) {
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	defer wr.Close()
	done, got := make(chan struct{}), make(chan int, 1)
	calls := 0
	swap(t, &selectRead, func(n int, r, w, e *syscall.FdSet, tv *syscall.Timeval) error {
		switch calls++; calls {
		case 1:
			return syscall.EINTR // 此时还没取消，set 原样
		case 2:
			close(done)
		}
		return syscall.Select(n, r, w, e, tv)
	})
	go func() {
		n, _ := (&cancelReader{int(rd.Fd()), done}).Read(make([]byte, 8))
		got <- n
	}()
	select {
	case n := <-got:
		eq(t, n, 0, "取消后返回")
	case <-time.After(2 * time.Second):
		t.Error("阻塞在读上")
		_, _ = wr.WriteString("q")
		<-got
	}
}

// 主循环每个节拍重算到期的验收计数；退出时取消后台收起。
func TestPanelLoopRecountsDueAcceptance(t *testing.T) {
	p, r, _ := detailPanel(t)
	p.results = make(chan panelMsg, 16)
	p.a = &app{stdout: &syncBuf{}, stderr: &syncBuf{}, st: store{dir: t.TempDir()}}
	master, slave := openPTY(t)
	defer master.Close()
	defer slave.Close()
	go io.Copy(io.Discard, master)
	p.term = &panelTerm{in: slave, out: slave}
	// 确认框开着时节拍不做任何查询，只剩到期重算。
	p.mode = modeConfirm
	r.expanded = true
	old := &panelAccept{at: panelNow().Add(-time.Hour), indexed: true, stale: true}
	r.accept = old
	closed := make(chan struct{})
	close(closed)
	cancel := &app{}
	p.autorest = panelAutoRest{busy: true, cancel: cancel, done: closed}
	done := make(chan error, 1)
	go func() { done <- p.loop() }()
	recounted := false
	for deadline := time.Now().Add(3 * panelTick); !recounted && time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		seen := make(chan bool, 1)
		p.results <- func(*panel) { seen <- !old.stale }
		recounted = <-seen
	}
	p.results <- func(p *panel) { p.quit = true }
	eq(t, <-done, nil, "主循环退出")
	// 读键协程还停在 pty 上：收掉它，清理时才能关。
	p.drainRead()
	eq(t, recounted, true, "节拍上重算")
	eq(t, cancel.stop.Load(), true, "退出时取消")
}

// 真实终端里走一遍：开 1000、1006、1004，不开拖动与移动上报；点“q 退出”关面板，退出时逐项关掉。
func TestPanelClickPTY(t *testing.T) {
	panelTeams(t, 1)
	s := startPanelPTY(t, "run")
	s.wait("退出")
	time.Sleep(panelClickGuard + 200*time.Millisecond)
	out := s.out.String()
	for _, mode := range []string{"\x1b[?1000h", "\x1b[?1006h", "\x1b[?1004h"} {
		has(t, out, mode, "开启")
	}
	// 最后一帧里找按钮的位置。
	frame := out[strings.LastIndex(out, "\x1b[H")+len("\x1b[H"):]
	x, y := 0, 0
	for i, line := range strings.Split(frame, "\r\n") {
		if before, _, ok := strings.Cut(panelEscapes.ReplaceAllString(line, ""), "q 退出"); ok {
			x, y = textWidth(before)+1, i+1
		}
	}
	if x == 0 {
		t.Fatalf("没找到退出按钮：%q", frame)
	}
	s.send(fmt.Sprintf("\x1b[<0;%d;%dM\x1b[<0;%d;%dm", x, y, x, y))
	s.wait("done termios=cooked err=false")
	out = s.out.String()
	for _, mode := range []string{"1000", "1006", "1004"} {
		if strings.LastIndex(out, "\x1b[?"+mode+"l") < strings.LastIndex(out, "\x1b[?"+mode+"h") {
			t.Fatalf("%s 没有关掉：%q", mode, out)
		}
	}
	eq(t, strings.Contains(out, "\x1b[?1002h") || strings.Contains(out, "\x1b[?1003h"), false, "不开拖动与移动")
}

// repainted 等到 mark 之后（进过备用屏就从进入之后算）整屏画过一遍。
func (s *ptySession) repainted(mark int, what string) {
	s.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		out := s.out.String()[mark:]
		if _, frame, ok := strings.Cut(out[max(0, strings.LastIndex(out, "\x1b[?1049h")):], "\x1b[H"); ok && strings.Contains(frame, "\x1b[J") {
			return
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("%s没有整屏重画：%q", what, out)
		}
	}
}

// 只有动画到点时主循环原地接着等：照常走表；停表时回到整轮收尾，事件照样处理。
// 每段都赶在 5 秒节拍之前做完，节拍会掩盖原地空等或漏画。
func TestPanelLoopKeepsAnimatingBetweenEvents(t *testing.T) {
	var offset, clock atomic.Int64 // 时钟快进量、读钟次数
	start := func(t *testing.T, party int) (p *panel, master *os.File, screen *syncBuf, stop func()) {
		p, _, _ = detailPanel(t)
		offset.Store(0)
		swap(t, &panelNow, func() time.Time { // 定时器要走真钟
			clock.Add(1)
			return time.Now().Add(time.Duration(offset.Load()))
		})
		p.rows = map[panelKey]*panelRow{} // 节拍落进用例时也没有编组可读
		p.results = make(chan panelMsg, 16)
		p.a = &app{stdout: &syncBuf{}, stderr: &syncBuf{}, st: store{dir: t.TempDir()}}
		master, slave := openPTY(t)
		screen = &syncBuf{}
		go io.Copy(screen, master)
		p.term = &panelTerm{in: slave, out: slave}
		p.mode, p.scene, p.dirty, p.narrow = modeList, testScene(), false, false
		p.scene.party = party
		p.painted = panelScreen{sceneFrame(&p.scene, sceneOn, themeSea, []int{1}, nil), 80, 12}
		done := make(chan error, 1)
		go func() { done <- p.loop() }()
		return p, master, screen, func() {
			p.results <- func(p *panel) { p.quit = true }
			select {
			case err := <-done:
				eq(t, err, nil, "主循环退出")
				p.drainRead()
				master.Close()
				slave.Close()
			case <-time.After(sceneEvery / 2):
				t.Fatal("动画期间没有处理事件")
			}
		}
	}
	// 第 2 行是海面，每帧都写它。
	frames := func(t *testing.T, screen *syncBuf, n int) {
		t.Helper()
		for deadline := time.Now().Add(time.Duration(n)*sceneEvery + time.Second); strings.Count(screen.String(), "\x1b[2;") < n; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("没有连续出帧：%q", screen.String())
			}
		}
	}
	idle := func(t *testing.T) {
		t.Helper()
		before := clock.Load()
		time.Sleep(300 * time.Millisecond)
		if n := clock.Load() - before; n > 1000 { // 真空转是上百万次
			t.Fatalf("主循环空转：300ms 内读钟 %d 次", n)
		}
	}
	t.Run("连续出帧", func(t *testing.T) {
		_, _, screen, stop := start(t, 0)
		frames(t, screen, 2)
		stop()
	})
	t.Run("失焦后停帧", func(t *testing.T) {
		p, master, screen, stop := start(t, 0)
		frames(t, screen, 1)
		_, _ = master.WriteString("\x1b[O")
		time.Sleep(sceneEvery + sceneEvery/4)
		idle(t)
		stop()
		eq(t, p.scene.tick, 1, "失焦后不再出帧")
	})
	t.Run("久无操作停表", func(t *testing.T) {
		p, _, screen, stop := start(t, 0)
		frames(t, screen, 1)
		offset.Store(int64(sceneIdleFor))
		time.Sleep(sceneEvery + sceneEvery/8)
		idle(t)
		stop()
		eq(t, p.scene.tick, 1, "停表后不再出帧")
	})
	t.Run("彩带放完马上重画", func(t *testing.T) {
		_, _, screen, stop := start(t, 1)
		for deadline := time.Now().Add(sceneEvery + sceneEvery/2); !strings.Contains(screen.String(), "\x1b[H"); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("彩带放完一帧内没有重画：%q", screen.String())
			}
		}
		stop()
	})
}
