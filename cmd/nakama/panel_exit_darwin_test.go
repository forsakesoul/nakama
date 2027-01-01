package main

import (
	"io"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

// 主循环一开始收尾就记标记，此时终端还没恢复、进程还没退。
func TestPanelLoopMarksExitingFirst(t *testing.T) {
	p, _, _ := detailPanel(t)
	p.results = make(chan panelMsg, 16)
	p.a = &app{stdout: &syncBuf{}, stderr: &syncBuf{}, st: newStore()}
	p.dir = residentDir(t.TempDir())
	p.gen = "g7"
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
	first, drained := make(chan struct{}), make(chan struct{})
	go func() {
		out.Read(make([]byte, 1<<16))
		close(first)
	}()
	done := make(chan error, 1)
	go func() { done <- p.loop() }()
	quit := make(chan struct{})
	var mark residentRecord
	p.results <- func(p *panel) {
		p.drainRead()
		<-first
		if p.dir.read("exit.json", &mark) == nil {
			t.Error("运行中不应有退出标记")
		}
		fill(t, w)
		p.quit = true
		close(quit)
	}
	<-quit
	for deadline := time.Now().Add(2 * time.Second); mark.Gen == "" && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		_ = p.dir.read("exit.json", &mark)
	}
	blocked := true
	select {
	case <-done:
		blocked = false
	default:
	}
	go func() {
		io.Copy(io.Discard, out)
		close(drained)
	}()
	if blocked {
		<-done
	}
	w.Close()
	<-drained
	eq(t, blocked, true, "输出堵着主循环还没返回")
	eq(t, mark.Gen, "g7", "标记带本代代号")
}

// 入口查“退完没有”时短暂持着 start.lock，退出的面板仍要能关掉自己的 session。
func TestPanelLeaveSessionWaitsOutProbe(t *testing.T) {
	d := residentDir(t.TempDir())
	d.write("record.json", residentRecord{Gen: "g", Container: "S1"})
	unlock, ok, err := d.lock("start.lock", 0)
	if !ok || err != nil {
		t.Fatal(err)
	}
	go func() { time.Sleep(100 * time.Millisecond); unlock() }()
	h := &emptyHost{own: "S1", blocks: map[string][]string{"S1": {"B1"}}}
	leaveSession(d, h, "g", "B1", func() {})
	eq(t, len(h.killed), 1, "探测过后照常清理")
}

// 写退出标记时磁盘很慢，后台的自动收起检查也已经先被取消。
func TestPanelCancelsAutoRestBeforeSlowMark(t *testing.T) {
	p, _, _ := detailPanel(t)
	p.results = make(chan panelMsg, 16)
	p.a = &app{stdout: &syncBuf{}, stderr: &syncBuf{}, st: newStore()}
	p.dir, p.gen = residentDir(t.TempDir()), "g1"
	master, slave := openPTY(t)
	defer master.Close()
	defer slave.Close()
	go io.Copy(io.Discard, master)
	p.term = &panelTerm{in: slave, out: slave}
	p.mode = modeConfirm
	closed := make(chan struct{})
	close(closed)
	cancel := &app{}
	p.autorest = panelAutoRest{busy: true, cancel: cancel, done: closed}
	var stopped atomic.Bool
	swap(t, &exitMarkHook, func() { stopped.Store(cancel.stop.Load()) })
	done := make(chan error, 1)
	go func() { done <- p.loop() }()
	p.results <- func(p *panel) { p.quit = true }
	select {
	case err := <-done:
		eq(t, err, nil, "主循环退出")
	case <-time.After(5 * time.Second):
		t.Fatal("主循环没有退出")
	}
	p.drainRead()
	eq(t, stopped.Load(), true, "写标记之前已经取消")
}
