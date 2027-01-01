package rex

// 事件订阅：一个 `rex events` 子进程替代面板的定时状态查询。
// 读取协程只解析、合并、记账，从不等使用方；丢过任何内容都置 Reconcile，由使用方重新核对。

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"sync"
	"time"
)

// Record 是一条 program_status 记录里判定状态与身份要用的字段。
type Record struct {
	ID, State, App, UpdatedAt string
	PID                       int
}

func (x statusRecord) record() Record {
	return Record{ID: x.ID, State: x.State, App: x.App, UpdatedAt: x.UpdatedAt, PID: x.Owner.PID}
}

func (x Record) raw() statusRecord {
	s := statusRecord{ID: x.ID, State: x.State, App: x.App, UpdatedAt: x.UpdatedAt}
	s.Owner.PID = x.PID
	return s
}

// Effective 按 Agent 的规则取生效记录：忽略空 app；任一 blocked 优先（启动授权是子记录）；否则根记录，再首条。
func Effective(records []Record) (Record, bool) {
	var found *Record
	for i := range records {
		switch x := &records[i]; {
		case x.App == "":
		case x.State == "blocked":
			return *x, true
		case x.ID == "" || found == nil:
			found = x
		}
	}
	if found == nil {
		return Record{}, false
	}
	return *found, true
}

// Kind 是 app 名对应的 agent 种类；不认识的为空。
func (x Record) Kind() string { return appKind[x.App] }

// Status 是这条记录对应的状态词。
func (x Record) Status() string { return agentStatus(x.State) }

// Change 是一个 block 上一条记录的最新变化。
type Change struct {
	Block   string
	Record  Record
	Removed bool // Record 只有 ID
}

// Batch 是自上次取走以来合并出的变化。
type Batch struct {
	Up        bool // 订阅当前有效
	Gen       int  // 订阅代次：变了说明中间断过
	Changes   []Change
	Layout    []string // 发生增删移动的被关注 block
	Relist    bool     // 有增删移动
	Reconcile bool     // 丢过事件

	// 增删只影响 Sessions 里的 session；Structure 表示 session 本身有增减；Relayout 表示说不清影响哪些，要整份重列。
	Sessions  []string
	Structure bool
	Relayout  bool
	Tried     bool // 有过一次已经结束的订阅尝试
	Stale     bool // 查询过后没有事件，订阅被丢掉了
}

const (
	feedLineMax    = 1 << 20
	feedPerBlock   = 64 // 一个 block 积压超过这么多条记录就放弃增量
	feedBackoffMax = time.Minute
)

// 订阅进程起来后过 feedProbeDelay 发查询，再过 feedLiveWithin 仍没有事件就放弃这次订阅。
var feedProbeDelay, feedLiveWithin = 500 * time.Millisecond, 3 * time.Second

// subscription 是一次订阅自己的状态；旧订阅的余行和心跳回调都认它，Feed.cur 不是它就作废。
type subscription struct{ lines uint64 }

// Feed 合并订阅到的事件。
type Feed struct {
	mu      sync.Mutex
	watched map[string]bool
	batch   Batch
	at      map[[2]string]int // (block, 记录 id) → batch.Changes 下标
	seq     uint64
	touched map[string]uint64 // block → 最近一次事件的序号
	wake    chan struct{}
	stop    chan struct{}
	done    chan struct{}
	cur     *subscription // 当前订阅；作废后为 nil
	once    sync.Once
	reset   chan struct{} // 要求丢掉当前订阅重连
	// After 定心跳的时限，空时用 time.AfterFunc。
	After func(time.Duration, func())
}

func NewFeed() *Feed {
	return &Feed{watched: map[string]bool{}, at: map[[2]string]int{}, touched: map[string]uint64{},
		wake: make(chan struct{}, 1), stop: make(chan struct{}),
		reset: make(chan struct{}, 1)}
}

// Wake 在有东西可取时可读。
func (f *Feed) Wake() <-chan struct{} { return f.wake }

func (f *Feed) signal() {
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// Watch 换掉关注的 block；别的 block 的事件直接丢弃。
func (f *Feed) Watch(blocks []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.watched = map[string]bool{}
	for _, b := range blocks {
		f.watched[b] = true
	}
	for b := range f.touched {
		if !f.watched[b] {
			delete(f.touched, b)
		}
	}
}

func (f *Feed) Drain() Batch {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.batch
	f.batch = Batch{Up: out.Up, Gen: out.Gen, Tried: out.Tried}
	f.at = map[[2]string]int{}
	return out
}

func (f *Feed) Gen() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.batch.Gen
}

// 读快照之前记下序号。
func (f *Feed) Seq() uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seq
}

// TouchedSince 报告 seq 之后 block 上又有过事件：那之前开始读的快照可能是旧的。
func (f *Feed) TouchedSince(block string, seq uint64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.touched[block] > seq
}

func (f *Feed) tried() {
	f.mu.Lock()
	f.batch.Tried = true
	f.mu.Unlock()
	f.signal()
}

// SetUp 直接置订阅生效或断开，不经订阅进程；断开即作废当前订阅。
func (f *Feed) SetUp(up bool) {
	f.mu.Lock()
	if !up {
		f.cur = nil
	} else if f.cur == nil {
		f.cur = &subscription{}
	}
	changed := f.batch.Up != up
	f.batch.Up = up
	if changed && up {
		f.batch.Gen++
	}
	f.mu.Unlock()
	if changed {
		f.signal()
	}
}

// begin 开始一次订阅；收到它的第一条事件之前不算生效。
func (f *Feed) begin() *subscription {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cur = &subscription{}
	return f.cur
}

// drop 丢掉没在送事件的订阅：判断与作废在同一次加锁内，之后通知重连。
func (f *Feed) drop(s *subscription, lines uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cur != s || s.lines != lines {
		return
	}
	f.cur, f.batch.Up, f.batch.Stale = nil, false, true
	select {
	case f.reset <- struct{}{}:
	default:
	}
	f.signal()
}

// 本进程的查询会让订阅收到事件；查询成功后过这么久仍一行没有，订阅就是没在送。
const feedBeatWait = 3 * time.Second

// beat 在一条查询发出前记下当前订阅和行数，返回的函数在查询成功后调用。事件通常先到，那时不起定时器。
func (f *Feed) beat() (answered func()) {
	if f == nil {
		return func() {}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.cur
	if s == nil || !f.batch.Up { // 还没生效的订阅由 Run 的时限管
		return func() {}
	}
	lines := s.lines
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.cur != s || s.lines > lines {
			return
		}
		after := f.After
		if after == nil {
			after = func(d time.Duration, fn func()) { time.AfterFunc(d, fn) }
		}
		after(feedBeatWait, func() { f.drop(s, lines) })
	}
}

func (f *Feed) lost(s *subscription) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cur == s {
		f.batch.Reconcile = true
		f.signal()
	}
}

var (
	feedStatusMarks = [][]byte{[]byte(`"program_status_changed"`), []byte(`"program_status_removed"`)}
	feedLayoutMarks = [][]byte{
		[]byte(`"session_created"`), []byte(`"session_destroyed"`), []byte(`"session_moved"`), []byte(`"window_created"`),
		[]byte(`"window_closed"`), []byte(`"block_created"`), []byte(`"block_closed"`), []byte(`"block_moved"`),
	}
)

type feedEvent struct {
	Type    string `json:"type"`
	Payload struct {
		Block   string `json:"block_id"`
		Session string `json:"session_id"`
		Event   struct {
			Payload struct {
				Block   string `json:"block_id"`
				Name    string `json:"name"`
				Payload struct {
					ID     string        `json:"id"`
					Record *statusRecord `json:"record"`
				} `json:"payload"`
			} `json:"payload"`
		} `json:"event"`
	} `json:"payload"`
}

// Push 把一行事件交给当前订阅。
func (f *Feed) Push(line []byte) {
	f.mu.Lock()
	s := f.cur
	f.mu.Unlock()
	f.push(s, line)
}

// 别的命令连上、断开时发的事件，量最大，与面板无关。只认这几种完整写法，其余照常解析。
func feedNoise(line []byte) bool {
	line = bytes.TrimRight(line, "\r\n")
	has := func(mark string) bool { return bytes.Contains(line, []byte(mark)) }
	starts := func(mark string) bool { return bytes.HasPrefix(line, []byte(mark)) }
	return bytes.HasSuffix(line, []byte("}")) && (starts(`{"type":"client_joined",`) || starts(`{"type":"client_left",`) ||
		starts(`{"type":"session_event",`) && (has(`"event":{"type":"client_connected",`) || has(`"event":{"type":"client_disconnected",`))) &&
		json.Valid(line) // 缺了外层括号的残行也以 } 结尾
}

// seen 给已经可用的订阅记一行；还没可用时不记，由调用方解析后判断。
func (f *Feed) seen(s *subscription) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s == nil || f.cur != s || !f.batch.Up {
		return false
	}
	s.lines++
	return true
}

// push 处理订阅 s 读到的一行：s 已作废则整行丢掉。本次订阅生效的唯一依据是收到带类型的事件。
func (f *Feed) push(s *subscription, line []byte) {
	has := func(marks [][]byte) bool {
		return slices.ContainsFunc(marks, func(m []byte) bool { return bytes.Contains(line, m) })
	}
	// 订阅已经确认可用后，噪声只计数，不解析。
	if !has(feedStatusMarks) && !has(feedLayoutMarks) && feedNoise(line) && f.seen(s) {
		return
	}
	var v feedEvent
	err := json.Unmarshal(line, &v)
	var shape *json.UnmarshalTypeError // 类型对不上时其余字段照常解出
	parsed := err == nil || errors.As(err, &shape)
	f.mu.Lock()
	defer f.mu.Unlock()
	if s == nil || f.cur != s {
		return
	}
	if parsed && v.Type != "" {
		s.lines++
		if !f.batch.Up {
			f.batch.Up = true
			f.batch.Gen++
			f.signal()
		}
	}
	status := has(feedStatusMarks)
	if !status && !has(feedLayoutMarks) {
		return
	}
	defer f.signal()
	if err != nil {
		f.batch.Reconcile = true
		return
	}
	e := v.Payload.Event.Payload
	block := e.Block
	if block == "" {
		block = v.Payload.Block
	}
	if status {
		x := e.Payload
		c := Change{Block: block}
		switch {
		case e.Name == "program_status_changed" && x.Record != nil:
			c.Record = x.Record.record()
			c.Record.ID = x.ID
		case e.Name == "program_status_removed":
			c.Record.ID, c.Removed = x.ID, true
		case e.Name == "program_status_changed":
			f.batch.Reconcile = true // 认不出的形状
			return
		default: // 别的事件正文里带着这个词
			return
		}
		if !f.watched[block] {
			return
		}
		f.seq++
		f.touched[block] = f.seq
		k := [2]string{block, c.Record.ID}
		if i, ok := f.at[k]; ok {
			f.batch.Changes[i] = c
			return
		}
		if len(f.batch.Changes) >= feedPerBlock*max(1, len(f.watched)) {
			f.batch.Changes, f.at, f.batch.Reconcile = nil, map[[2]string]int{}, true
			return
		}
		f.at[k] = len(f.batch.Changes)
		f.batch.Changes = append(f.batch.Changes, c)
		return
	}
	f.batch.Relist = true
	// 移动牵涉两处，事件里只认得出一处。
	switch session := v.Payload.Session; {
	case session == "" || has([][]byte{[]byte(`"block_moved"`), []byte(`"session_moved"`)}):
		f.batch.Relayout = true
	default:
		f.batch.Structure = f.batch.Structure || has([][]byte{[]byte(`"session_created"`), []byte(`"session_destroyed"`)})
		if !slices.Contains(f.batch.Sessions, session) {
			if len(f.batch.Sessions) >= feedPerBlock {
				f.batch.Sessions, f.batch.Relayout = nil, true
			} else {
				f.batch.Sessions = append(f.batch.Sessions, session)
			}
		}
	}
	if f.watched[block] {
		f.seq++
		f.touched[block] = f.seq
		if !slices.Contains(f.batch.Layout, block) {
			f.batch.Layout = append(f.batch.Layout, block)
		}
	}
}

// 事件零散到达时读空后等一会儿再读，攒成一批，少唤醒进程。只有上一次读确实等过数据才算零散：
// 立即读到说明还有积压，接着读。
const (
	feedGather = 250 * time.Millisecond // 面板显示最多晚这么久
	feedIdle   = time.Millisecond       // 读一次超过这么久，算等过数据
)

type lastRead struct {
	io.Reader
	waited bool
}

func (r *lastRead) Read(p []byte) (int, error) {
	start := time.Now()
	n, err := r.Reader.Read(p)
	r.waited = time.Since(start) >= feedIdle
	return n, err
}

// read 读到流结束。超长行整行丢掉并要求核对。
func (f *Feed) read(in io.Reader, s *subscription) {
	last := &lastRead{Reader: in}
	r := bufio.NewReaderSize(last, 64<<10)
	var line []byte
	skip := false
	for {
		part, err := r.ReadSlice('\n')
		if !skip {
			if line = append(line, part...); len(line) > feedLineMax {
				line, skip = line[:0], true
				f.lost(s)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if !skip && err == nil {
			f.push(s, line)
		}
		line, skip = line[:0], false
		if err != nil {
			return
		}
		if r.Buffered() == 0 && last.waited {
			last.waited = false
			select {
			case <-time.After(feedGather):
			case <-f.stop:
			}
		}
	}
}

// Run 订阅并在断开后退避重连（1 秒到 60 秒），直到 Close。open 返回事件流与结束它的函数；
// probe 发一次便宜的宿主查询，订阅接上了就会收到它引出的事件。
func (f *Feed) Run(open func() (io.Reader, func(), error), probe func()) {
	f.done = make(chan struct{})
	go func() {
		defer close(f.done)
		defer func() { _ = recover() }() // 订阅出错只退回定时查询，不能带倒面板
		wait := time.Second
		for {
			select { // 上一次订阅留下的要求作废
			case <-f.reset:
			default:
			}
			start, s := time.Now(), f.begin()
			if out, kill, err := open(); err == nil {
				finished := make(chan struct{})
				go func() {
					defer close(finished)
					defer func() { _ = recover() }()
					f.read(out, s)
				}()
				ask := time.AfterFunc(feedProbeDelay, func() {
					defer func() { _ = recover() }()
					probe()
				})
				silent := time.NewTimer(feedProbeDelay + feedLiveWithin)
				stopped := false
			alive:
				for {
					select {
					case <-silent.C:
						f.mu.Lock()
						up := f.batch.Up
						f.mu.Unlock()
						if !up {
							break alive
						}
					case <-finished:
						break alive
					case <-f.reset:
						break alive
					case <-f.stop:
						stopped = true
						break alive
					}
				}
				ask.Stop()
				silent.Stop()
				kill()
				<-finished
				f.SetUp(false)
				if stopped {
					return
				}
			}
			f.tried()
			if time.Since(start) > feedBackoffMax {
				wait = time.Second
			}
			select {
			case <-f.stop:
				return
			case <-time.After(wait):
			}
			wait = min(2*wait, feedBackoffMax)
		}
	}()
}

// Close 结束订阅并等子进程退出。
func (f *Feed) Close() {
	f.once.Do(func() { close(f.stop) })
	if f.done != nil {
		<-f.done
	}
	f.SetUp(false) // 之后到点的心跳回调找不到自己的订阅
}

// eventScript：fd 3 是存活管道，写端只在面板手里。面板正常退出或被强杀时它都会关闭，随即结束订阅进程。
const eventScript = `"$@" 3<&- &
child=$!
{ cat <&3 >/dev/null; kill $child
  i=0; while [ $i -lt 20 ] && kill -0 $child; do sleep 0.1; i=$((i+1)); done
  kill -9 $child; } >/dev/null 2>&1 &
exec 3<&-
wait $child`

// EventStream 起一个订阅全部事件的子进程。
func (r Runtime) EventStream() (io.Reader, func(), error) {
	alive, hold, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	defer alive.Close()
	c := exec.Command("/bin/sh", "-c", eventScript, "sh", bin(os.Getenv), "--autostart=false", "events", "--all", "--json")
	c.ExtraFiles = []*os.File{alive}
	out, err := c.StdoutPipe()
	if err == nil {
		err = c.Start()
	}
	if err != nil {
		hold.Close()
		return nil, nil, err
	}
	return out, func() {
		hold.Close()
		// 脚本自己在 2 秒后 KILL 订阅进程；这里只兜脚本卡住。
		late := time.AfterFunc(3*time.Second, func() { c.Process.Kill(); out.Close() })
		defer late.Stop()
		c.Wait()
	}, nil
}
