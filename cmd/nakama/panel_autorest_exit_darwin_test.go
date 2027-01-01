//go:build darwin

package main

import (
	"fmt"
	"io"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// 取消落在核对进程或等编组锁期间：信号不发，stopping 撤回或根本不写。
func TestPanelAutoRestCancelledLate(t *testing.T) {
	for _, when := range []string{"核对进程期间", "等编组锁期间"} {
		t.Run(when, func(t *testing.T) {
			f := newAutoFixture(t)
			pct := int(restRole(f.e, f.id, "W1")["native_compact_pct"].(float64))
			killed := f.host(t, fmt.Sprintf(`,"model":"m","effort":"low","pct":"%d"`, pct))
			now := time.Now()
			p, r := autoPanel(t, f.app(), f.id, &now)
			p.sees(r, "W1", "idle")
			now = now.Add(2 * time.Hour)
			cancel := func() { p.autorest.cancel.stop.Store(true) }
			wrote, armed, fired := false, false, false
			info := procInfo
			procInfo = func(pid int) (int, string, bool) {
				if armed {
					fired = true
					cancel()
				}
				return info(pid)
			}
			restSetHook(t, "exit-typing", func() { wrote, armed = true, when == "核对进程期间" })
			if when == "等编组锁期间" {
				swap(t, &restHook, func(point string) {
					switch point {
					case "publish":
						fired = true
						cancel()
					case "exit-typing":
						wrote = true
					}
				})
			}
			autoRound(t, p)
			eq(t, fired, true, "取消发生过")
			eq(t, wrote, when == "核对进程期间", "是否写过 stopping")
			eq(t, len(*killed), 0, "没发信号")
			eq(t, restPhase(f.e, f.id, "W1"), "", "没有留下 stopping")
		})
	}
}

// fill 把管道写满，之后的写会阻塞到有人读。
func fill(t *testing.T, w *os.File) {
	t.Helper()
	fd := int(w.Fd())
	if err := syscall.SetNonblock(fd, true); err != nil {
		t.Fatal(err)
	}
	for _, size := range []int{4096, 1} {
		for {
			if _, err := syscall.Write(fd, make([]byte, size)); err != nil {
				break
			}
		}
	}
	if err := syscall.SetNonblock(fd, false); err != nil {
		t.Fatal(err)
	}
}

// 恢复终端卡在写上时，后台收起已经取消。
func TestPanelCancelsAutoRestBeforeLeave(t *testing.T) {
	p, _, _ := detailPanel(t)
	p.results = make(chan panelMsg, 16)
	p.a = &app{stdout: &syncBuf{}, stderr: &syncBuf{}, st: newStore()}
	master, slave := openPTY(t)
	defer master.Close()
	defer slave.Close()
	out, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	p.term = &panelTerm{in: slave, out: w}
	p.mode = modeConfirm
	closed := make(chan struct{})
	close(closed)
	cancel := &app{}
	p.autorest = panelAutoRest{busy: true, cancel: cancel, done: closed}
	first, drained := make(chan struct{}), make(chan struct{})
	go func() {
		buf := make([]byte, 1<<16)
		out.Read(buf) // 进入备用屏和首帧
		close(first)
	}()
	done := make(chan error, 1)
	go func() { done <- p.loop() }()
	// 主循环转起来之后才堵住输出。
	sync := make(chan struct{})
	p.results <- func(*panel) { close(sync) }
	<-sync
	again := make(chan struct{})
	p.results <- func(p *panel) {
		p.drainRead() // 读键协程不再碰终端，之后才能关
		<-first
		fill(t, w)
		p.quit = true
		close(again)
	}
	<-again
	deadline := time.Now().Add(2 * time.Second)
	for !cancel.stop.Load() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	stopped := cancel.stop.Load()
	select {
	case <-done:
		t.Error("输出堵着主循环不该已经返回")
	default:
	}
	go func() {
		io.Copy(io.Discard, out)
		close(drained)
	}()
	<-done
	w.Close()
	<-drained
	eq(t, stopped, true, "恢复终端之前就取消")
}

// 提示的保护期从整帧写完起算；写不出去时按键不生效。
func TestPanelPromptTimedAfterWrite(t *testing.T) {
	f := newAutoFixture(t)
	a := f.app()
	eq(t, a.writeRestAuto(restAuto{Version: 1, Owner: restOwner24h}), nil, "关闭")
	now := time.Now()
	p, _ := autoPanel(t, a, f.id, &now)
	// 写帧期间另一个协程拨时钟。
	var passed atomic.Int64
	swap(t, &panelNow, func() time.Time { return now.Add(time.Duration(passed.Load())) })
	advance := func(d time.Duration) { passed.Add(int64(d)) }
	p.autorest.prompt = true
	press := func(what string) {
		t.Helper()
		p.key("z")
		eq(t, p.busy, false, what)
	}
	redraw := func() {
		p.dirty, p.urgent = true, true
		p.draw()
	}
	out, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	p.term = &panelTerm{in: w, out: w}
	fill(t, w)
	drained := make(chan struct{})
	go func() {
		time.Sleep(100 * time.Millisecond)
		advance(1200 * time.Millisecond) // 写这一帧花了 1.2 秒
		io.Copy(io.Discard, out)
		close(drained)
	}()
	redraw()
	press("刚写完")
	advance(panelSettle)
	shown := p.autorest.shownAt
	redraw()
	eq(t, p.autorest.shownAt, shown, "帧没变保持原计时")

	w.Close() // 之后写都失败
	<-drained
	p.painted.lines = nil
	redraw()
	eq(t, p.autorest.shownAt.IsZero() && p.painted.lines == nil && p.dirty, true, "写失败解除并等重画")
	advance(panelSettle)
	press("写失败")
}
