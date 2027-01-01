package rex

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	changed = `{"type":"session_event","payload":{"session_id":"s","event":{"type":"block_event","payload":{"block_id":"block:a","name":"program_status_changed","payload":{"id":"","record":{"state":"working","app":"claude-code","owner":{"pid":7}}}}}}}`
	removed = `{"type":"session_event","payload":{"session_id":"s","event":{"type":"block_event","payload":{"block_id":"block:a","name":"program_status_removed","payload":{"id":"x"}}}}}`
	closed  = `{"type":"session_event","payload":{"session_id":"s","event":{"type":"block_closed","payload":{"block_id":"block:a"}}}}`
)

func TestFeedParses(t *testing.T) {
	f := NewFeed()
	f.SetUp(true)
	f.Watch([]string{"block:a"})
	seq := f.Seq()
	for _, line := range []string{changed, removed, closed,
		`{"type":"client_joined","payload":{}}`,
		strings.Replace(changed, "block:a", "block:other", 1),
		`{"type":"session_event","payload":{"session_id":"s","event":{"type":"block_event","payload":{"block_id":"block:a","name":"size_changed","payload":{"title":"program_status_changed"}}}}}`,
	} {
		f.Push([]byte(line))
	}
	if !f.TouchedSince("block:a", seq) || f.TouchedSince("block:other", seq) {
		t.Fatal("只记被关注的 block")
	}
	b := f.Drain()
	if b.Reconcile || !b.Relist || len(b.Layout) != 1 || len(b.Changes) != 2 {
		t.Fatalf("%+v", b)
	}
	if c := b.Changes[0]; c.Record != (Record{State: "working", App: "claude-code", PID: 7}) || c.Removed {
		t.Fatalf("%+v", c)
	}
	if c := b.Changes[1]; !c.Removed || c.Record.ID != "x" {
		t.Fatalf("%+v", c)
	}
	if b := f.Drain(); len(b.Changes) != 0 || b.Relist {
		t.Fatalf("取过就清空：%+v", b)
	}
}

// 解不开、超长、积压过多都要求核对，读取不停。
func TestFeedLoses(t *testing.T) {
	for name, input := range map[string]string{
		"坏行":   `{"program_status_changed"` + "\n",
		"认不出":  `{"type":"session_event","payload":{"event":{"payload":{"block_id":"block:a","name":"program_status_changed","payload":{}}}}}` + "\n",
		"超长":   strings.Repeat("a", feedLineMax+10) + "\n",
		"积压太多": overflow(),
	} {
		f := NewFeed()
		f.Watch([]string{"block:a"})
		f.read(strings.NewReader(input+changed+"\n"), f.begin())
		if b := f.Drain(); !b.Reconcile || len(b.Changes) == 0 {
			t.Fatalf("%s：%v %d", name, b.Reconcile, len(b.Changes))
		}
	}
}

func overflow() string {
	var b strings.Builder
	for i := range feedPerBlock + 1 {
		b.WriteString(strings.Replace(changed, `"id":""`, `"id":"`+strconv.Itoa(i)+`"`, 1) + "\n")
	}
	return b.String()
}

func TestFeedReconnects(t *testing.T) {
	f := NewFeed()
	opens := make(chan struct{}, 8)
	f.Run(func() (io.Reader, func(), error) {
		opens <- struct{}{}
		return strings.NewReader(changed + "\n"), func() {}, nil
	}, func() {})
	defer f.Close()
	for range 2 {
		select {
		case <-opens:
		case <-time.After(5 * time.Second):
			t.Fatal("断开后没有重连")
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for f.Gen() < 2 {
		if time.Now().After(deadline) {
			t.Fatal("代次没有增加")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// fakeEvents 造一个记下自己 pid、然后一直不出声的 rex。
func fakeEvents(t *testing.T) (pidFile string) {
	t.Helper()
	dir := t.TempDir()
	pidFile = filepath.Join(dir, "pid")
	script := filepath.Join(dir, "rex")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho $$ > '"+pidFile+"'\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NAKAMA_REX_BIN", script)
	return pidFile
}

func readPID(t *testing.T, path string) int {
	t.Helper()
	for range 500 {
		b, _ := os.ReadFile(path)
		if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
			return n
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("订阅进程没起来")
	return 0
}

func waitGone(t *testing.T, pid int) {
	t.Helper()
	for range 500 {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("进程 %d 残留", pid)
}

func TestEventStreamCloses(t *testing.T) {
	pidFile := fakeEvents(t)
	f := NewFeed()
	f.Run(Runtime{}.EventStream, func() {})
	pid := readPID(t, pidFile)
	f.Close()
	waitGone(t, pid)
}

// 持有订阅的进程被强杀、又一直没有事件时，订阅进程也要结束。
func TestEventStreamDiesWithOwner(t *testing.T) {
	if os.Getenv("NAKAMA_EVENT_OWNER") == "1" {
		if _, _, err := (Runtime{}).EventStream(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		return
	}
	pidFile := fakeEvents(t)
	owner := exec.Command(os.Args[0], "-test.run=^TestEventStreamDiesWithOwner$")
	owner.Env = append(os.Environ(), "NAKAMA_EVENT_OWNER=1")
	if err := owner.Start(); err != nil {
		t.Fatal(err)
	}
	pid := readPID(t, pidFile)
	owner.Process.Kill()
	owner.Wait()
	waitGone(t, pid)
}

// 订阅进程不理 TERM 时，关闭和持有者被强杀两种情形都要 KILL 掉。
func TestEventStreamKillsStubborn(t *testing.T) {
	pidFile := fakeEvents(t)
	script := os.Getenv("NAKAMA_REX_BIN")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntrap '' TERM\necho $$ > '"+pidFile+"'\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, stop, err := (Runtime{}).EventStream()
	if err != nil {
		t.Fatal(err)
	}
	pid := readPID(t, pidFile)
	stop()
	waitGone(t, pid)
}

// 增删只指到受影响的 session；移动和说不清归属的要整份重列。
func TestFeedLayoutScope(t *testing.T) {
	line := func(session, name string) []byte {
		return []byte(`{"type":"session_event","payload":{"session_id":"` + session + `","event":{"type":"block_event","payload":{"block_id":"block:a","name":"` + name + `","payload":{}}}}}`)
	}
	f := NewFeed()
	f.SetUp(true)
	for _, name := range []string{"block_created", "block_closed"} {
		f.Push(line("s1", name))
	}
	if b := f.Drain(); !b.Relist || b.Relayout || b.Structure || !slices.Equal(b.Sessions, []string{"s1"}) {
		t.Fatalf("%+v", b)
	}
	f.Push(line("s2", "session_created"))
	if b := f.Drain(); !b.Structure || !slices.Equal(b.Sessions, []string{"s2"}) {
		t.Fatalf("%+v", b)
	}
	for _, x := range [][]byte{line("s1", "block_moved"), line("", "block_created")} {
		f.Push(x)
		if b := f.Drain(); !b.Relayout {
			t.Fatalf("%+v", b)
		}
	}
}

// 生效只凭收到的事件：没有首行的订阅结束重连；查询引出事件后生效；作废订阅的余行不算。
func TestFeedLiveness(t *testing.T) {
	probeDelay, within := feedProbeDelay, feedLiveWithin
	feedProbeDelay, feedLiveWithin = 10*time.Millisecond, 200*time.Millisecond
	f := NewFeed()
	opens := make(chan *io.PipeWriter, 8)
	probes := make(chan struct{}, 8)
	probed := func() {
		t.Helper()
		select {
		case <-probes:
		case <-time.After(2 * time.Second):
			t.Fatal("没有发自查询")
		}
	}
	f.Run(func() (io.Reader, func(), error) {
		r, w := io.Pipe()
		opens <- w
		return r, func() { w.Close() }, nil
	}, func() { probes <- struct{}{} })
	defer func() {
		f.Close()
		feedProbeDelay, feedLiveWithin = probeDelay, within
	}()
	next := func() *io.PipeWriter {
		t.Helper()
		select {
		case w := <-opens:
			return w
		case <-time.After(10 * time.Second):
			t.Fatal("没有订阅")
			return nil
		}
	}
	join := func(w *io.PipeWriter) {
		t.Helper()
		if _, err := io.WriteString(w, `{"type":"client_joined","payload":{}}`+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	until := func(up bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); f.Drain().Up != up; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("Up 应为 %v", up)
			}
		}
	}
	next()
	probed()
	if f.Drain().Up {
		t.Fatal("没有首行不算生效")
	}
	w := next() // 一直没有事件：放弃这次订阅
	probed()
	join(w)
	until(true)
	gen := f.Gen()
	time.Sleep(2 * feedLiveWithin)
	if !f.Drain().Up || f.Gen() != gen {
		t.Fatal("有事件的订阅不因安静被丢掉")
	}
	f.mu.Lock()
	cur, lines := f.cur, f.cur.lines
	f.mu.Unlock()
	f.drop(cur, lines)
	if f.Drain().Up {
		t.Fatal("失效后应按断开处理")
	}
	join(next())
	until(true)
	if f.Gen() != gen+1 {
		t.Fatalf("gen=%d", f.Gen())
	}
}

// timedFeed 是已生效的订阅，心跳时限由 fire 触发。
func timedFeed() (f *Feed, armed func() int, fire func() (stale bool)) {
	f = NewFeed()
	var pending []func()
	f.After = func(_ time.Duration, fn func()) { pending = append(pending, fn) }
	f.SetUp(true)
	return f, func() int { return len(pending) }, func() bool {
		for _, fn := range pending {
			fn()
		}
		pending = nil
		return f.Drain().Stale
	}
}

const joined = `{"type":"client_joined","payload":{}}`

// 成功的命令之后一行事件都没有才丢订阅；失败的命令、事件先到、换过订阅都不算，也不起定时器。
func TestFeedCommandHeartbeat(t *testing.T) {
	f, armed, fire := timedFeed()
	code, during := 1, ""
	rx := Runtime{Feed: f, Exec: func([]byte, ...string) ([]byte, int) {
		if during != "" {
			f.Push([]byte(during))
		}
		return []byte("{}"), code
	}}
	query := func() { rx.run(nil, "api", "call", "session.list") }
	query()
	code, during = 0, joined
	query()
	if armed() != 0 {
		t.Fatal("失败的命令和事件先到都不起定时器", armed())
	}
	during = `{"type":null}`
	query()
	f.Push([]byte(joined))
	if armed() != 1 || fire() {
		t.Fatal("时限内来了事件")
	}
	// 上一订阅还挂着检查时换代：新订阅的查询照样要查，旧回调不动新订阅。
	query()
	f.SetUp(false)
	f.SetUp(true)
	if fire() {
		t.Fatal("换过订阅不判")
	}
	query()
	f.SetUp(false)
	f.SetUp(true)
	f.Push([]byte(joined))
	during = ""
	query()
	if armed() != 2 || !fire() || f.Drain().Up {
		t.Fatal("没有事件应丢掉订阅")
	}
}

func TestFeedDroppedStreamIsIgnored(t *testing.T) {
	f := NewFeed()
	f.Watch([]string{"block:a"})
	s := f.begin()
	f.push(s, []byte(joined))
	f.drop(s, 1)
	gen := f.Drain().Gen
	f.push(s, []byte(changed))
	f.lost(s)
	if b := f.Drain(); b.Up || b.Gen != gen || len(b.Changes) != 0 || b.Reconcile {
		t.Fatalf("作废订阅的余行不入批也不改状态：%+v", b)
	}
}

// 定位走 action：真实子进程和注入一样，成功登记一次，失败不登记并保留 stderr。
func TestFeedHeartbeatFromRealCommand(t *testing.T) {
	script := filepath.Join(t.TempDir(), "rex")
	t.Setenv("NAKAMA_REX_BIN", script)
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(script, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, exec := range map[string]func([]byte, ...string) ([]byte, int){
		"子进程": nil,
		"注入":  func([]byte, ...string) ([]byte, int) { return []byte(`{"results":[]}`), 0 },
	} {
		write(`echo '{"results":[]}'`)
		f, armed, _ := timedFeed()
		if _, supported := (Runtime{Feed: f, Exec: exec}).resolve([]string{"block:a"}); !supported || armed() != 1 {
			t.Fatalf("%s：登记 %d 次", name, armed())
		}
	}
	write("echo method_not_found >&2; exit 2")
	f, armed, _ := timedFeed()
	if _, supported := (Runtime{Feed: f}).resolve([]string{"block:a"}); supported || armed() != 0 {
		t.Fatalf("supported=%t 登记 %d 次", supported, armed())
	}
}

// 别的命令连进连出的事件刷屏时，夹在中间的有关事件不漏、不乱序，每一行仍算订阅有响应。
func TestFeedNoiseKeepsRelevantEvents(t *testing.T) {
	f := NewFeed()
	f.Watch([]string{"block:a"})
	s := f.begin()
	noise := strings.Repeat(joined+"\n", 2000)
	f.read(strings.NewReader(noise+changed+"\n"+noise+removed+"\n"+noise+closed+"\n"), s)
	b := f.Drain()
	if !b.Up || b.Reconcile || !b.Relist || len(b.Changes) != 2 || b.Changes[0].Removed || !b.Changes[1].Removed {
		t.Fatalf("%+v", b)
	}
	if s.lines != 6003 {
		t.Fatalf("每一行都要计数：%d", s.lines)
	}
}

// 已经可用的订阅做过一次心跳后，只来空类型和残缺行，仍按没响应丢掉；噪声事件才算响应。
func TestFeedHeartbeatIgnoresBrokenLines(t *testing.T) {
	for name, c := range map[string]struct {
		line string
		kept bool
	}{
		"空类型":    {`{"type":""}`, false},
		"残缺行":    {`{"type":"client_joined","payload":{"cli`, false},
		"没有完整类型": {`{"type":"client_`, false},
		"缺外层括号":  {`{"type":"client_joined","payload":{}`, false},
		"连上":     {joined, true},
		"命令连进来":  {`{"type":"client_joined","payload":{"client":{}}}`, true},
		"会话里的断开": {`{"type":"session_event","payload":{"session_id":"s","event":{"type":"client_disconnected","payload":{}}}}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			f, armed, fire := timedFeed()
			f.SetUp(false)
			f.SetUp(true)
			f.Push([]byte(joined + "\n"))
			f.beat()()
			f.Push([]byte(c.line + "\n"))
			if armed() != 1 {
				t.Fatal("应起了心跳定时器", armed())
			}
			fire()
			if up := f.Drain().Up; up != c.kept {
				t.Fatal("订阅是否保留：", up)
			}
		})
	}
}

// 连续立即读到的行直接读完；真正空闲后零散到达的才攒批，停止时不再等。
func TestFeedGathersOnlyAfterIdle(t *testing.T) {
	read := func(in *chunks, stopped bool) (time.Duration, Batch) {
		f := NewFeed()
		f.Watch([]string{"block:a"})
		if stopped {
			close(f.stop)
		}
		start := time.Now()
		f.read(in, f.begin())
		return time.Since(start), f.Drain()
	}
	backlog := append(slices.Repeat([]string{joined + "\n"}, 40), changed+"\n")
	if took, b := read(&chunks{parts: backlog}, false); took >= feedGather || len(b.Changes) != 1 {
		t.Fatal("积压不该逐条等", took, b.Changes)
	}
	sparse := []string{joined + "\n", joined + "\n", changed + "\n"}
	if took, b := read(&chunks{parts: sparse, idle: 5 * time.Millisecond}, false); took < 2*feedGather || len(b.Changes) != 1 {
		t.Fatal("零散到达应攒批", took, b.Changes)
	}
	if took, _ := read(&chunks{parts: sparse, idle: 5 * time.Millisecond}, true); took >= feedGather {
		t.Fatal("停止后不该再等", took)
	}
}

type chunks struct {
	parts []string
	idle  time.Duration // 每次给数据前等多久
}

func (c *chunks) Read(p []byte) (int, error) {
	if len(c.parts) == 0 {
		return 0, io.EOF
	}
	time.Sleep(c.idle)
	n := copy(p, c.parts[0])
	c.parts = c.parts[1:]
	return n, nil
}
