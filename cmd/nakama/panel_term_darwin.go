//go:build darwin

package main

import (
	"errors"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
	"unsafe"
)

func realStdoutIsTTY() bool { return fdIsTTY(os.Stdout.Fd()) }

// panelTerm 是面板用的终端：raw 模式加备用屏。enter 与 leave 可重复调用，只在主循环里调用。
type panelTerm struct {
	in, out *os.File
	saved   syscall.Termios
	raw     bool
	// 唤醒阻塞中的读：让出终端前要结束手头这次读。
	wakeR, wakeW *os.File
}

func termios(fd, req uintptr, t *syscall.Termios) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(unsafe.Pointer(t))); e != 0 {
		return e
	}
	return nil
}

func (t *panelTerm) enter() error {
	if t.raw {
		return nil
	}
	if err := termios(t.in.Fd(), syscall.TIOCGETA, &t.saved); err != nil {
		return err
	}
	if t.wakeR == nil {
		r, w, err := os.Pipe()
		if err != nil {
			return err
		}
		t.wakeR, t.wakeW = r, w
	}
	raw := t.saved
	// ISIG 关掉后 Ctrl-C、Ctrl-Z 以字节送达，由主循环先恢复终端再处理。
	raw.Lflag &^= syscall.ECHO | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	raw.Iflag &^= syscall.IXON | syscall.ICRNL
	raw.Cc[syscall.VMIN], raw.Cc[syscall.VTIME] = 0, 1
	if err := termios(t.in.Fd(), syscall.TIOCSETA, &raw); err != nil {
		return err
	}
	t.raw = true
	// 1000、1006 只报按下与松开；1004 报焦点。不开移动上报。
	if _, err := t.out.WriteString("\x1b[?1049h\x1b[?25l\x1b[?1000h\x1b[?1006h\x1b[?1004h"); err != nil {
		t.leave()
		return err
	}
	return nil
}

func (t *panelTerm) leave() {
	if !t.raw {
		return
	}
	t.raw = false
	_, _ = t.out.WriteString("\x1b[?1004l\x1b[?1006l\x1b[?1000l\x1b[0m\x1b[?25h\x1b[?1049l")
	_ = termios(t.in.Fd(), syscall.TIOCSETA, &t.saved)
}

// flush 丢掉终端里还没读走的输入。
func (t *panelTerm) flush() {
	queue := int32(1) // FREAD
	_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, t.in.Fd(), syscall.TIOCFLUSH, uintptr(unsafe.Pointer(&queue)))
}

// read 等到有输入为止；partial 为真时最多等 100ms。超时或被 wake 叫醒返回 0, nil。
func (t *panelTerm) read(b []byte, partial bool) (int, error) {
	in, wake := int(t.in.Fd()), int(t.wakeR.Fd())
	for {
		var set syscall.FdSet
		set.Bits[in/32] |= 1 << (in % 32)
		set.Bits[wake/32] |= 1 << (wake % 32)
		var timeout *syscall.Timeval
		if partial {
			timeout = &syscall.Timeval{Usec: 100_000}
		}
		if err := syscall.Select(max(in, wake)+1, &set, nil, nil, timeout); err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			return 0, err
		}
		if set.Bits[wake/32]&(1<<(wake%32)) != 0 {
			var one [1]byte
			_, _ = syscall.Read(wake, one[:])
			return 0, nil
		}
		if set.Bits[in/32]&(1<<(in%32)) == 0 {
			return 0, nil
		}
		break
	}
	n, err := syscall.Read(in, b)
	switch {
	case errors.Is(err, syscall.EAGAIN), errors.Is(err, syscall.EINTR):
		return 0, nil
	case err != nil:
		return 0, err
	case n <= 0:
		// 可读却读不到：终端已经没了，再等只会空转。
		return 0, io.EOF
	}
	return n, nil
}

func (t *panelTerm) wake() { _, _ = t.wakeW.Write([]byte{0}) }

// lineReader 给面板里执行的现有命令读整行输入：done 关闭后返回 EOF，取消命令时不留下阻塞着抢输入的读。
func (t *panelTerm) lineReader(done <-chan struct{}) io.Reader {
	return &cancelReader{int(t.in.Fd()), done}
}

var selectRead = syscall.Select // 测试可替换

type cancelReader struct {
	fd   int
	done <-chan struct{}
}

func (r *cancelReader) Read(b []byte) (int, error) {
	for {
		select {
		case <-r.done:
			return 0, io.EOF
		default:
		}
		var set syscall.FdSet
		set.Bits[r.fd/32] |= 1 << (r.fd % 32)
		if err := selectRead(r.fd+1, &set, nil, nil, &syscall.Timeval{Usec: 100_000}); err != nil {
			// 出错时 set 保持原样：被信号打断后照着它去读，会阻塞住并读走取消之后的按键。
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			return 0, err
		}
		if set.Bits[r.fd/32]&(1<<(r.fd%32)) == 0 {
			continue
		}
		// 等输入期间可能已经取消：这时到达的字节属于面板，不能读走。
		select {
		case <-r.done:
			return 0, io.EOF
		default:
		}
		n, err := syscall.Read(r.fd, b)
		if n <= 0 && err == nil {
			err = io.EOF
		}
		return max(n, 0), err
	}
}

func (t *panelTerm) size() (cols, rows int) {
	var ws struct{ row, col, x, y uint16 }
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, t.out.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws)))
	if e != 0 || ws.col == 0 || ws.row == 0 {
		return 80, 24
	}
	return int(ws.col), int(ws.row)
}

// signals 订阅面板要处理的信号；stop 取消订阅。
func (t *panelTerm) signals() (ch chan os.Signal, stop func()) {
	ch = make(chan os.Signal, 8)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGCONT, syscall.SIGWINCH)
	return ch, func() { signal.Stop(ch) }
}

// handle 处理一个信号；quit 表示应退出面板。
func (t *panelTerm) handle(s os.Signal) (quit bool) {
	switch s {
	case syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP:
		return true
	case syscall.SIGCONT:
		// 被 SIGSTOP 停过再继续时 shell 可能改过终端设置，重新进入一次。
		t.leave()
		_ = t.enter()
	}
	return false
}

func continued(s os.Signal) bool { return s == syscall.SIGCONT }

// suspend 恢复终端后停住自己的进程组，继续后重新进入。
// 不能订阅 SIGTSTP：Go 一旦装上处理函数，Reset 也拆不掉，信号会被吞掉。不改用 SIGSTOP：没有作业控制时会永久停住。
func (t *panelTerm) suspend() {
	t.leave()
	_ = syscall.Kill(0, syscall.SIGTSTP)
	// 信号异步送达：留出停下的时间。
	time.Sleep(100 * time.Millisecond)
	_ = t.enter()
}
