package main

// 编组面板：列出本机所有编组，选中后跳到对应终端。
// 先只读状态文件与台账画出列表，再在后台补实时状态；光标与动作按编组 ID 走，不按行号。

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"github.com/forsakesoul/nakama/internal/runtime/orca"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// 测试可替换。
var (
	stdoutIsTTY = realStdoutIsTTY
	panelHost   = func(name string, out io.Writer) runtime.Host {
		switch name {
		case "orca":
			return orca.New(out, out)
		case "rex":
			return rex.New()
		}
		return herdr.Runtime{Stdout: out, Stderr: out}
	}
)

// 同时补实时状态的编组数；单组到点放弃，查询卡住的组不拖住其他组。
const panelLoaders = 2

var panelDeadline = 15 * time.Second

// 测试可替换。
var panelNow = time.Now

// 光标自动换行后这么久内忽略对行的操作。
const panelSettle = 700 * time.Millisecond

type panelKey struct{ runtime, id string }

type panelDisk struct {
	team           *Team
	project, title string
	rest           map[string]*Rest
	mod            time.Time
	err            string
	// task 是当前任务的编号；标题、返工与用量都属于它。
	task string
	// 取自当前任务的台账：最后一行的时间、最后一个回报为 DONE 时的时间、返工次数。
	at, done time.Time
	rework   int
}

type panelLive struct {
	view      *teamView
	attention []attentionItem
	notSent   []notSent
	err       string
}

// notSent 是一条尚未送达的消息；held 表示后台补投进程正持着它的等待锁。
type notSent struct {
	to, path string
	held     bool
}

// notSentIn 只读台账视图与锁文件，不起子进程。
func (a *app) notSentIn(v *teamView) (out []notSent, held map[string]bool) {
	held = map[string]bool{}
	for _, task := range v.Tasks {
		for _, it := range task.Items {
			if it.State != "NOT_SENT" {
				continue
			}
			path := a.waiterLockPath("resend-" + it.Req)
			x := notSent{to: it.To, path: path, held: flockHeld(path)}
			if x.held {
				held[it.Req] = true
			}
			out = append(out, x)
		}
	}
	return out, held
}

type panelRow struct {
	key      panelKey
	disk     panelDisk
	live     *panelLive
	gen      int // live 作废的次数；作废前排队的采集结果丢弃
	expanded bool
	accept   *panelAccept

	outdated bool // live 是动作之前读到的：仍显示，但不能拿来比对
	// 一个编组同时只有一次完整采集；期间又有变化记在 again 里。
	inflight, again, lightBusy bool
	overdue                    bool // 超过期限仍没返回
	failing                    bool // 上一次采集读不到
	retries                    int  // 读不到之后连续失败的次数，决定下次完整采集的间隔
	fullAt, lightAt, askedAt   time.Time
	sig                        string
	marks                      map[string]string // 成员 → 记录文件的 mtime 与大小
	states                     map[string]string // 成员 → 上次问到的状态
	touched                    map[string]bool   // 记录文件动过、还没问状态的成员
	want                       bool              // 需要完整采集
	confirmed                  bool              // 缓存的已关闭结果经宿主列表核过
	usage                      *TeamUsage
	cached                     *panelCached // 上次打开时的显示结果，实时结果到达后不再用
}

type panelAccept struct {
	loading, indexed    bool
	ok, missing, review int
}

type panelSel struct {
	key    panelKey
	member string
	more   bool // 折叠起来的已关闭编组那一行
}

type panelMode int

const (
	modeList panelMode = iota
	modeSearch
	modeHelp
	modeConfirm
	modeClient
	modeRename
)

// panelMsg 是后台任务交回主循环的结果。
type panelMsg func(p *panel)

type panel struct {
	a       *app
	term    *panelTerm // nil：测试里直接驱动
	results chan panelMsg
	jobs    chan panelJob

	rows map[panelKey]*panelRow
	sel  panelSel
	mode panelMode

	search  string
	offset  int
	notice  []string
	busy    bool // 有一个动作正在后台进行
	quit    bool
	dirty   bool
	overlay bool // 从 Rex 浮层打开
	noColor bool
	dumb    bool // 不画 emoji

	// 按过移动键之前光标停在第一行；jumped 是它最近一次自动换行的时间。
	moved      bool
	held       bool // 动作还在路上时拒绝过一次确认
	jumped     time.Time
	showClosed bool

	// 确认归档或新建工作区时冻结的动作、目标与画面。
	confirm   panelSel
	confirmOp string
	seen      string
	confirmAt time.Time

	rename panelRename

	clients []rex.Client // modeClient 的候选
	narrow  bool         // 上一次绘制只剩一行提示
	jump    panelSel

	dir      residentDir // 常驻面板的记录目录；在当前终端里跑时为空
	own      string      // 面板自己的 pane，不能当建组锚点
	hostKind string
	auto     bool // 主循环在自动刷新

	seq      int // 采集代号
	globs    *globCache
	snap     runtime.Host // 共用的 Rex 列举，最多用一分钟
	snapAt   time.Time
	keyAt    time.Time // 上次按键
	updated  time.Time // 上次从宿主拿到结果
	clientAt time.Time
	poke     chan struct{}
	escape   panelEsc
	skipped  bool // 冻结期间跳过过定期刷新
	deferred []panelLater
	filled   bool // 首批结果已到齐，之后光标不再跟着第一行走

	lost           bool
	seenAt, hostAt time.Time
	relistAt       time.Time // 上次因查状态失败补列宿主的时间
	usageHeld      bool      // 打开时先出第一屏、采完首批，再算用量
	hostBusy       bool
	hostPanes      map[string]map[string]bool
	sessions       map[string]string
	client         string
	clientName     string
	sourceAt       int64
	savedAt        time.Time
	saved          string
	usage          *usageReader
	usageBusy      bool
	cost           costSampler
	usageStale     bool
	usageAt        time.Time
	usageFails     int    // 连续算失败次数
	target         string // 当前这次跳转的目标客户端
	today          UsageAmount
	lastFrame      string
	jumps          int // 成功跳转次数

	sig     chan os.Signal
	unsig   func()
	reading bool
	readReq chan bool // true：有半个按键序列，读要带超时
	input   chan panelInput
	pending []byte
}

type panelJob struct {
	row *panelRow
	key panelKey
	rt  runtime.Host
	gen int
}

type panelInput struct {
	b   []byte
	err error
}

func newPanel(a *app) *panel {
	p := &panel{
		a: a, results: make(chan panelMsg, 64), jobs: make(chan panelJob, 1024),
		rows: map[panelKey]*panelRow{}, dirty: true,
		overlay: os.Getenv("NAKAMA_ANCHOR_PANE") != "",
		noColor: os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb",
		dumb:    os.Getenv("TERM") == "dumb",
		globs:   newGlobCache(), poke: make(chan struct{}, 1), hostPanes: map[string]map[string]bool{},
		client: os.Getenv("NAKAMA_CLIENT"), sourceAt: time.Now().UnixNano(), hostKind: panelHostKind(),
	}
	return p
}

// child 复制出一个指向指定运行时的 app：后台采集与动作各用各的，互不改写运行时与缓存。
func (p *panel) child(name string, out io.Writer) *app {
	c := &app{stdout: out, stderr: out, root: p.a.root, st: p.a.st, poll: p.a.poll, in: p.a.in, spawn: p.a.spawn, notify: p.a.notify, osNotify: p.a.osNotify, args: p.a.args}
	c.st = c.st.sub(name)
	c.rt = panelHost(name, out)
	return c
}

// ---- 只读状态文件与台账 ----

func loadPanelDisk(s store, id string) panelDisk {
	d := panelDisk{rest: map[string]*Rest{}}
	if fi, err := os.Stat(s.file(id)); err == nil {
		d.mod = fi.ModTime()
	}
	t, err := s.load(id)
	if err != nil {
		d.err, d.project = err.Error(), id
		return d
	}
	d.team, d.project = t, filepath.Base(t.CWD)
	for _, k := range t.members() {
		if r := restOf(s, t, k); r != nil {
			d.rest[k] = r
		}
	}
	d.readTask(t)
	return d
}

// readTask 读最近任务的台账。标题取最后一个由 Owner 发出、要求答复的那条。
func (d *panelDisk) readTask(t *Team) {
	if !taskDirUsable(t) {
		return
	}
	latest := currentTask(t)
	if latest == "" {
		return
	}
	d.task = latest
	rows := readLedger(filepath.Join(t.TaskDir, latest))
	title, any := "", ""
	for _, m := range rows {
		when, _ := time.Parse(time.RFC3339, m.At)
		if when.After(d.at) {
			d.at = when
		}
		switch m.Fields["status"] {
		case "":
		case "DONE":
			d.done = when
		default:
			d.done = time.Time{}
		}
		if m.Title == "" {
			continue
		}
		any = m.Title
		if m.From == ownerKey && m.Fields["reply"] != "" {
			title = m.Title
		}
	}
	if title == "" {
		title = any
	}
	d.title, d.rework = title, reworkRound(rows)
}

// currentTask 是编组当下在做的任务：有未答复请求的优先；同类里取最近一次发出新请求的。
// 请求按台账里该 req 第一行的时间算，补投、回报与状态更新不算，旧任务补投不会把当前任务切走。没有任务时为空。
func currentTask(t *Team) string {
	if !taskDirUsable(t) {
		return ""
	}
	ents, _ := readDir(t.TaskDir)
	latest, at, open := "", time.Time{}, false
	for _, e := range ents {
		if !e.IsDir() || !taskNameRe.MatchString(e.Name()) {
			continue
		}
		sub := filepath.Join(t.TaskDir, e.Name())
		rows := readLedger(sub)
		asked := lastAsked(rows)
		if asked.IsZero() {
			asked = ledgerStart(filepath.Join(sub, ledgerName))
		}
		if asked.IsZero() {
			continue
		}
		waiting := awaitsReply(rows)
		if latest == "" || waiting && !open || waiting == open && asked.After(at) {
			latest, at, open = e.Name(), asked, waiting
		}
	}
	return latest
}

// lastAsked 是台账里最晚的一个新请求的发出时间；没有请求时为零值。
func lastAsked(rows []message) (at time.Time) {
	last, order, _ := indexLedger(rows)
	times := rowTimes(rows)
	for _, req := range order {
		// 不看投递结果：收件人忙时第一行常是 NOT_SENT。
		n := last[req].registered
		if m := last[req].message; m.Fields["reply"] != "" && !(m.Fields["status"] == "" && m.Fields["resumes"] != "") && times[n].After(at) {
			at = times[n]
		}
	}
	return at
}

// awaitsReply 报告台账里还有没有已送达、等回报的请求（含停点和阻塞）。
func awaitsReply(rows []message) bool {
	last, order, delivered := indexLedger(rows)
	for _, req := range order {
		m := last[req]
		if m.Fields["reply"] == "" || m.Delivery == "NOT_SENT" || m.Delivery == "UNKNOWN" {
			continue
		}
		switch replyState(req, last, delivered, "WAITING") {
		case "WAITING", "PAUSED", "BLOCKED":
			return true
		}
	}
	return false
}

// ledgerStart 是台账第一行的时间；读不出时间就用文件修改时间。
func ledgerStart(path string) time.Time {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}
	}
	defer f.Close()
	var m message
	line, _ := bufio.NewReader(f).ReadBytes('\n')
	if json.Unmarshal(line, &m) == nil {
		if at, err := time.Parse(time.RFC3339, m.At); err == nil {
			return at
		}
	}
	if fi, err := f.Stat(); err == nil {
		return fi.ModTime()
	}
	return time.Time{}
}

// reload 重读全部状态文件；已有的实时状态与展开状态保留到新结果到达。
func (p *panel) reload() {
	rows := map[panelKey]*panelRow{}
	for _, name := range runtimeNames {
		s := p.a.st
		if name != "herdr" {
			s = s.sub(name)
		}
		for _, id := range s.list() {
			k := panelKey{name, id}
			r := p.rows[k]
			if r == nil {
				r = &panelRow{key: k, gen: p.nextGen()}
			}
			r.disk = loadPanelDisk(s, id)
			rows[k] = r
		}
	}
	p.rows, p.dirty = rows, true
	for k, r := range rows {
		// 重读时发现变过的行记下来，下次询问时补采。
		if sig := p.signature(r); sig != r.sig {
			r.want, r.sig = r.want || r.sig != "", sig
		}
		p.recount(k)
	}
}

// recount 丢掉刷新前的验收计数，展开着的行重新计算。
func (p *panel) recount(k panelKey) {
	if r := p.rows[k]; r != nil {
		r.accept = nil
		if r.expanded {
			p.expand(k)
		}
	}
}

// ---- 实时状态 ----

// collect 只读采集一个编组；host 为 nil 时新建（动作前的复核用逐次查询）。
func (p *panel) collect(k panelKey, host runtime.Host) *panelLive {
	return p.collectWith(k, host, nil)
}

// refresh 是定期采集：记录文件走索引，调用者身份不再每次问宿主。
func (p *panel) refresh(k panelKey, host runtime.Host) *panelLive {
	return p.collectWith(k, host, func(c *app) { c.globs, c.callerH, c.callerDone = p.globs, p.own, true })
}

func (p *panel) collectWith(k panelKey, host runtime.Host, setup func(*app)) (live *panelLive) {
	defer func() {
		if e := recover(); e != nil {
			p.a.logPanic("collect")
			live = &panelLive{err: fmt.Sprint(e)}
		}
	}()
	c := p.child(k.runtime, io.Discard)
	if host != nil {
		c.rt = host
	}
	if setup != nil {
		setup(c)
	}
	t, err := c.st.load(k.id)
	if err != nil {
		return &panelLive{err: err.Error()}
	}
	failed := func() bool { return false }
	// 只给这次只读采集限时；动作里的写操作不带截止时间。
	deadline := time.Now().Add(panelDeadline)
	switch h := c.rt.(type) {
	case rex.Runtime:
		if fi, err := os.Stat(c.st.file(k.id)); err == nil {
			h.ExpireListing(fi.ModTime())
		}
		h, failed = h.WithDeadline(deadline).Memoized().TrackListing()
		c.rt = h
	case herdr.Runtime:
		c.rt = h.WithDeadline(deadline)
	case orca.Runtime:
		c.rt = h.WithDeadline(deadline)
	}
	v := c.collectTeam(t, statusOpts{screens: true})
	live = &panelLive{view: v, attention: c.attentionFor(v)}
	// 放在 attentionFor 之后：两次探测之间补投进程才拿到锁时，以后一次为准。
	var held map[string]bool
	live.notSent, held = c.notSentIn(v)
	live.attention = slices.DeleteFunc(live.attention, func(it attentionItem) bool { return it.Kind == "undelivered" && held[deref(it.Req)] })
	if rx, ok := c.rt.(rex.Runtime); failed() || ok && rx.Expired() {
		live.err = L("读不到 Rex 的状态")
	} else if !time.Now().Before(deadline) {
		live.err = L("读取实时状态超时")
	}
	return live
}

// collectBounded 给没有超时的宿主查询也设上限；放弃的查询留在后台，结果丢弃。
func (p *panel) collectBounded(k panelKey, host runtime.Host) *panelLive {
	done := make(chan *panelLive, 1)
	go func() {
		defer p.a.recordPanic("collect")
		done <- p.collect(k, host)
	}()
	select {
	case live := <-done:
		return live
	case <-time.After(panelDeadline):
		return &panelLive{err: L("读取实时状态超时")}
	}
}

// startLoaders 起固定数量的采集协程。
func (p *panel) startLoaders() {
	for range panelLoaders {
		go func() {
			defer p.a.recordPanic("loader")
			for j := range p.jobs {
				p.results <- p.runJob(j)
			}
		}()
	}
}

func (p *panel) nextGen() int {
	p.seq++
	return p.seq
}

func (p *panel) runJob(j panelJob) panelMsg {
	done := make(chan *panelLive, 1)
	go func() {
		defer p.a.recordPanic("refresh")
		done <- p.refresh(j.key, j.rt)
	}()
	select {
	case live := <-done:
		return p.collected(j, live, true)
	case <-time.After(panelDeadline):
		// 放弃等待，但这一组在查询真正返回前不再发起下一次。
		go func() {
			defer p.a.recordPanic("overdue")
			<-done
			p.results <- p.collected(j, nil, true)
		}()
		return p.collected(j, &panelLive{err: L("读取实时状态超时")}, false)
	}
}

func (p *panel) collected(j panelJob, live *panelLive, finished bool) panelMsg {
	return func(p *panel) {
		r := p.rows[j.key]
		// 删掉又重建的同名编组是另一行。
		if r == nil || j.row != nil && r != j.row {
			return
		}
		r.overdue = !finished
		if finished {
			r.inflight = false
			if r.again && p.frozen() {
				p.skipped = true
			} else if r.again {
				r.again = false
				p.queue(j.key)
			}
		}
		if live == nil || r.gen != j.gen {
			return
		}
		// 同一组持续读不到只记开始那次。
		if live.err != "" && !r.failing {
			p.a.logFail("collect", "%s %s", j.key.id, live.err)
		}
		r.failing = live.err != ""
		if r.failing {
			r.retries++
		} else {
			r.retries = 0
		}
		p.refreshed(j.key.runtime+"/"+j.key.id, func(p *panel) {
			// 宿主断开时保留上次读到的内容。
			if r.gen != j.gen || live.err != "" && p.lost && r.live != nil && r.live.err == "" {
				return
			}
			r.live, r.cached, r.outdated, r.states = live, nil, false, nil
			if live.err == "" {
				p.updated = panelNow()
			} else {
				p.snap = nil
			}
		})
	}
}

// invalidate 让动作之前发起的采集作废，已显示的内容保留到新结果到达；k 为零值表示全部编组。
func (p *panel) invalidate(k panelKey) {
	p.snap = nil
	for key, r := range p.rows {
		if k == (panelKey{}) || key == k {
			r.gen, r.outdated = p.nextGen(), r.live != nil
		}
	}
}

// queue 把编组排进后台采集；Rex 上共用同一份列举。
func (p *panel) queue(keys ...panelKey) {
	for _, k := range keys {
		r := p.rows[k]
		if r == nil {
			continue
		}
		if r.inflight {
			r.again = true
			continue
		}
		var host runtime.Host
		if k.runtime == "rex" {
			host = p.snapshot()
		}
		select {
		case p.jobs <- panelJob{row: r, key: k, rt: host, gen: r.gen}:
			r.inflight, r.fullAt, r.askedAt, r.want, r.touched = true, panelNow(), panelNow(), false, nil
		default: // 队列满时放弃本次刷新，行保持原样
		}
	}
}

// snapshot 返回共用的 Rex 列举。列举本身在第一次查找时才做。
func (p *panel) snapshot() runtime.Host {
	if p.snap == nil || panelNow().Sub(p.snapAt) >= panelSnapReuse {
		p.snap, p.snapAt = panelHost("rex", io.Discard), panelNow()
		if rx, ok := p.snap.(rex.Runtime); ok {
			p.snap = rx.ReadOnlySnapshot()
		}
	}
	return p.snap
}

// ---- 分组 ----

type panelGroup int

const (
	groupNeedYou panelGroup = iota
	groupBusy
	groupIdle
	groupRested
	groupClosed
	groupUnknown
	groupLoading
)

func groupName(g panelGroup) string {
	switch g {
	case groupNeedYou:
		return L("需要你")
	case groupBusy:
		return L("进行中")
	case groupIdle:
		return L("空闲")
	case groupRested:
		return L("已收起")
	case groupClosed:
		return L("已关闭")
	case groupUnknown:
		return L("未知")
	}
	return L("读取中")
}

// headerName 是分组标题：已关闭那组里混着找不到的编组时，标题不能断言它们都关了。
func (p *panel) headerName(g panelGroup) string {
	if g == groupClosed {
		for _, r := range p.rows {
			if r.notFound() && p.matches(r) {
				return L("已关闭或找不到")
			}
		}
	}
	return groupName(g)
}

func (r *panelRow) allRested() bool {
	t := r.disk.team
	if t == nil || len(t.members()) == 0 {
		return false
	}
	for _, k := range t.members() {
		if x := r.disk.rest[k]; x == nil || x.Phase != "rested" {
			return false
		}
	}
	return true
}

// needs 是要人处理的事项：收起的成员没有进程，由此产生的重绑、停滞提示不算。
func (r *panelRow) needs() []attentionItem {
	if r.live == nil {
		return nil
	}
	var out []attentionItem
	for _, it := range r.live.attention {
		if m := deref(it.Member); r.disk.rest[m] != nil && (it.Kind == "rebind_needed" || it.Kind == "stalled" || it.Kind == "closed") {
			continue
		}
		out = append(out, it)
	}
	return out
}

func (r *panelRow) restBroken() bool {
	for _, x := range r.disk.rest {
		if x.Phase != "rested" {
			return true
		}
	}
	return false
}

// allGone：全部在册成员的 pane 都确证不在当前宿主里。
func (r *panelRow) allGone() bool {
	if r.live == nil || r.live.view == nil || r.live.err != "" || len(r.live.view.Members) == 0 {
		return false
	}
	return !slices.ContainsFunc(r.live.view.Members, func(m memberView) bool { return !m.gone() })
}

// notFound：Herdr 编组不记录所在的会话，锚点也对不上时可能开在别的会话里，不能说它已关闭。
func (r *panelRow) notFound() bool {
	return r.key.runtime == "herdr" && r.allGone() && r.live.view.Anchor.Binding != "bound"
}

// classify 返回分组与一句状态。
func (r *panelRow) classify() (panelGroup, string) {
	switch {
	case r.disk.err != "":
		return groupUnknown, L("状态文件读不出")
	case r.live == nil && r.cached != nil:
		return r.cached.Group, r.cached.Text
	case r.live == nil:
		return groupLoading, L("读取中…")
	case r.live.view == nil:
		return groupUnknown, r.live.err
	case r.live.err != "":
		// 读不全时“全部关闭”也不可信。
		return groupUnknown, r.live.err
	}
	v := r.live.view
	if r.notFound() {
		// 和已关闭的排在一起折叠，但文字与记号不断言它已关闭。
		return groupClosed, L("当前会话中找不到")
	}
	if r.allGone() {
		return groupClosed, L("pane 已全部关闭")
	}
	if n := r.needs(); len(n) > 0 {
		text := needText(n[0])
		if len(n) > 1 {
			text += " +" + strconv.Itoa(len(n)-1)
		}
		return groupNeedYou, text
	}
	if r.restBroken() {
		return groupNeedYou, L("收起或恢复未完成")
	}
	if r.allRested() {
		var unread []string
		for _, m := range v.Members {
			if m.PaneClosed == nil {
				unread = append(unread, m.Key)
			}
		}
		if len(unread) > 0 {
			return groupUnknown, fmt.Sprintf(L("读不到 %s 的状态"), strings.Join(unread, " "))
		}
		return groupRested, L("已收起")
	}
	var later []string
	for _, x := range r.live.notSent {
		if x.held && !slices.Contains(later, x.to) {
			later = append(later, x.to)
		}
	}
	if len(later) > 0 {
		return groupBusy, fmt.Sprintf(L("等 %s 空下来后自动送达"), strings.Join(later, " "))
	}
	var working, unknown []string
	for _, m := range v.Members {
		switch {
		case m.gone() || r.disk.rest[m.Key] != nil:
		case m.Status == "working":
			working = append(working, m.Key)
		case m.Status == "unknown":
			unknown = append(unknown, m.Key)
		}
	}
	if len(working) > 0 {
		return groupBusy, fmt.Sprintf(L("%s 工作中"), strings.Join(working, " "))
	}
	for _, task := range v.Tasks {
		for _, it := range task.Items {
			if it.State == "WAITING" {
				return groupBusy, fmt.Sprintf(L("等 %s 回报"), it.To)
			}
		}
	}
	if len(unknown) > 0 {
		return groupUnknown, fmt.Sprintf(L("读不到 %s 的状态"), strings.Join(unknown, " "))
	}
	return groupIdle, L("空闲")
}

func needText(it attentionItem) string {
	m := deref(it.Member)
	switch it.Kind {
	case "awaiting_user":
		return fmt.Sprintf(L("%s 等你答复"), m)
	case "blocked":
		return fmt.Sprintf(L("%s 受阻"), m)
	case "undelivered":
		return fmt.Sprintf(L("发给 %s 的消息未送达"), m)
	case "unknown_delivery":
		return fmt.Sprintf(L("发给 %s 的投递待核对"), m)
	case "pending_side_effect":
		return L("有未确认的操作")
	case "rebind_needed":
		return L("需要重绑")
	case "stalled":
		return fmt.Sprintf(L("%s 停滞"), m)
	case "task_dir_missing":
		return L("任务目录缺失")
	case "closed":
		return fmt.Sprintf(L("%s 已关闭"), m)
	}
	return it.Kind
}

// sortedKeys：按分组，组内最近写过状态的在前；已关闭的按最后一次活动。
func (p *panel) sortedKeys() []panelKey {
	keys := make([]panelKey, 0, len(p.rows))
	group, at := map[panelKey]panelGroup{}, map[panelKey]time.Time{}
	for k, r := range p.rows {
		g, _ := r.classify()
		group[k], at[k] = g, r.disk.mod
		if g == groupClosed {
			at[k] = r.lastActive()
		}
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if group[a] != group[b] {
			return group[a] < group[b]
		}
		if x, y := at[a], at[b]; !x.Equal(y) {
			return x.After(y)
		}
		if a.id != b.id {
			return a.id < b.id
		}
		return a.runtime < b.runtime
	})
	return keys
}

// lastActive 是状态文件与台账里较晚的时间。
func (r *panelRow) lastActive() time.Time {
	if r.disk.at.After(r.disk.mod) {
		return r.disk.at
	}
	return r.disk.mod
}

func (p *panel) matches(r *panelRow) bool {
	if p.search == "" {
		return true
	}
	return strings.Contains(strings.ToLower(r.disk.project+"\n"+r.disk.title+"\n"+r.key.id), strings.ToLower(p.search))
}

// 已关闭的编组默认只列这么多个。
const panelClosedShown = 3

// panelEntry 是列表里的一项：分组标题、编组（展开后含成员）或“还有 N 个”。
type panelEntry struct {
	group  panelGroup
	header int // 非零时是分组标题，值为该组编组数
	hidden int // 非零时是“还有 N 个”
	sel    panelSel
}

// entries 按显示顺序排出列表；画面与光标都以它为准。
func (p *panel) entries() []panelEntry {
	var groups []panelGroup
	keys := map[panelGroup][]panelKey{}
	for _, k := range p.sortedKeys() {
		if r := p.rows[k]; p.matches(r) {
			g, _ := r.classify()
			if len(keys[g]) == 0 {
				groups = append(groups, g)
			}
			keys[g] = append(keys[g], k)
		}
	}
	var out []panelEntry
	for _, g := range groups {
		out = append(out, panelEntry{group: g, header: len(keys[g])})
		fold := g == groupClosed && !p.showClosed && p.search == ""
		hidden := 0
		for i, k := range keys[g] {
			// 用户选中过的编组不因折叠而消失。
			if fold && i >= panelClosedShown && p.sel.key != k {
				hidden++
				continue
			}
			out = append(out, panelEntry{group: g, sel: panelSel{key: k}})
			if r := p.rows[k]; r.expanded && r.disk.team != nil {
				for _, m := range r.disk.team.members() {
					out = append(out, panelEntry{group: g, sel: panelSel{key: k, member: m}})
				}
			}
		}
		if hidden > 0 {
			out = append(out, panelEntry{group: g, hidden: hidden, sel: panelSel{more: true}})
		}
	}
	return out
}

// selectable 是当前画面里可停光标的位置。
func (p *panel) selectable() []panelSel {
	var out []panelSel
	for _, e := range p.entries() {
		if e.header == 0 {
			out = append(out, e.sel)
		}
	}
	return out
}

// visible：编组当前是否在画面里（没被搜索过滤掉、也没消失）。
func (p *panel) visible(k panelKey) bool {
	return slices.ContainsFunc(p.selectable(), func(s panelSel) bool { return s.key == k })
}

// ensureSelection：光标按编组与成员固定，自动刷新不移动它；首批结果到齐前停在第一行。
func (p *panel) ensureSelection() {
	all := p.selectable()
	switch {
	case len(all) == 0:
		p.sel = panelSel{}
	case !p.filled && !p.moved || !slices.Contains(all, p.sel):
		p.sel = all[0]
	}
	if !p.filled && len(p.rows) > 0 {
		p.filled = true
		for _, r := range p.rows {
			p.filled = p.filled && (r.live != nil || r.cached != nil || r.disk.err != "")
		}
	}
}

// apply 执行后台结果；光标因此换了行时记下时间，紧接着的按键不作数。
func (p *panel) apply(msg panelMsg) {
	before := p.sel
	msg(p)
	p.flush()
	p.ensureSelection()
	if before != (panelSel{}) && p.sel != before {
		p.jumped = panelNow()
	}
	p.dirty = true
	p.releaseUsage()
}

func (p *panel) move(d int) {
	p.ensureSelection()
	all := p.selectable()
	if i := slices.Index(all, p.sel); i >= 0 {
		next := all[max(0, min(len(all)-1, i+d))]
		// 用户自己换了行，看到的就是要操作的那行；到顶到底没换行则保护照旧。
		if next != p.sel {
			p.jumped = time.Time{}
		}
		p.sel, p.moved = next, true
	}
}

// unfold 展开已关闭的编组，光标落在原来“还有 N 个”的位置。
func (p *panel) unfold() {
	i := slices.Index(p.selectable(), p.sel)
	p.showClosed, p.moved = true, true
	if all := p.selectable(); i >= 0 && i < len(all) {
		p.sel = all[i]
	}
}

// fold 把已关闭的编组收回去，光标移到“还有 N 个”。
func (p *panel) fold() {
	p.showClosed = false
	p.sel, p.moved = panelSel{}, true
	for _, s := range p.selectable() {
		if s.more {
			p.sel = s
		}
	}
}

// ---- 验收项计数 ----

func panelAcceptCount(t *Team) *panelAccept {
	out := &panelAccept{}
	if !taskDirUsable(t) {
		return out
	}
	ents, _ := readDir(t.TaskDir)
	type task struct {
		name string
		at   time.Time
	}
	var tasks []task
	for _, e := range ents {
		if !e.IsDir() || !taskNameRe.MatchString(e.Name()) {
			continue
		}
		if fi, err := os.Stat(filepath.Join(t.TaskDir, e.Name(), ledgerName)); err == nil {
			tasks = append(tasks, task{e.Name(), fi.ModTime()})
		}
	}
	sort.Slice(tasks, func(i, j int) bool { return tasks[i].at.After(tasks[j].at) })
	for _, k := range tasks {
		v := evalAccept(filepath.Join(t.TaskDir, k.name), k.name, takeSnapshot, false)
		if !v.indexed {
			continue
		}
		out.indexed = true
		for _, g := range v.groups {
			if !g.displayable() {
				continue
			}
			for _, row := range g.rows {
				switch {
				case row.cur == nil:
					if row.item.Required {
						out.missing++
					}
				case row.cur.ev.Result == "pass" && (row.validity == "match" || row.validity == "external"):
					out.ok++
				default:
					out.review++
				}
			}
		}
		break
	}
	return out
}

func (p *panel) expand(k panelKey) {
	r := p.rows[k]
	if r == nil || r.disk.team == nil {
		return
	}
	r.expanded = true
	if r.accept != nil {
		return
	}
	pending := &panelAccept{loading: true}
	r.accept = pending
	t := r.disk.team
	a := p.a
	go func() {
		defer a.recordPanic("accept")
		n := &panelAccept{}
		func() {
			defer func() {
				if recover() != nil {
					a.logPanic("accept")
				}
			}()
			n = panelAcceptCount(t)
		}()
		p.results <- func(p *panel) {
			// 期间刷新过就丢弃：那是按旧状态算的。
			if r := p.rows[k]; r != nil && r.accept == pending {
				r.accept = n
			}
		}
	}()
}

// ---- 按键 ----

// splitKeys 把读到的字节切成按键；末尾不完整的序列留到下一次。flush 表示这次读超时，残留按原样处理。
func splitKeys(b []byte, flush bool) (keys []string, rest []byte) {
	for len(b) > 0 {
		switch c := b[0]; {
		case c == 0x1b:
			if len(b) >= 3 && (b[1] == '[' || b[1] == 'O') {
				end := 2
				for end < len(b) && (b[end] < 0x40 || b[end] > 0x7e) {
					end++
				}
				if end == len(b) {
					if !flush {
						return keys, b
					}
					return append(keys, "esc"), nil
				}
				if name := map[byte]string{'A': "up", 'B': "down", 'C': "right", 'D': "left"}[b[end]]; name != "" {
					keys = append(keys, name)
				}
				b = b[end+1:]
				continue
			}
			if len(b) < 3 && !flush && (len(b) == 1 || b[1] == '[' || b[1] == 'O') {
				return keys, b
			}
			keys, b = append(keys, "esc"), b[1:]
		case c == '\r' || c == '\n':
			keys, b = append(keys, "enter"), b[1:]
		case c == 0x03:
			keys, b = append(keys, "ctrl-c"), b[1:]
		case c == 0x1a:
			keys, b = append(keys, "ctrl-z"), b[1:]
		case c == 0x15:
			keys, b = append(keys, "ctrl-u"), b[1:]
		case c == 0x17:
			keys, b = append(keys, "ctrl-w"), b[1:]
		case c == 0x7f || c == 0x08:
			keys, b = append(keys, "backspace"), b[1:]
		case c < 0x20:
			b = b[1:]
		default:
			if !utf8FullRune(b) && !flush {
				return keys, b
			}
			r, n := utf8DecodeRune(b)
			keys, b = append(keys, string(r)), b[n:]
		}
	}
	return keys, nil
}

func (p *panel) readSelected() {
	if r := p.rows[p.sel.key]; p.auto && r != nil && r.live == nil && r.cached != nil && !r.inflight {
		p.queue(r.key)
	}
}

func (p *panel) key(k string) {
	p.filled = true
	defer p.flush()
	p.dirty = true
	// 隔了一阵回来按键：先看一眼有没有新情况。
	if last := p.keyAt; p.auto && !last.IsZero() && panelNow().Sub(last) > panelReturned {
		defer p.refreshNow()
	}
	p.keyAt = panelNow()
	// 只有缓存结果的行（上次已关闭）光标停上去时补采，动作前看到的才是实时的。
	defer p.readSelected()
	if k == "ctrl-c" {
		p.quit = true
		return
	}
	if k == "ctrl-z" {
		if p.sig != nil {
			p.term.suspend()
		}
		return
	}
	if k != "esc" {
		p.disarmEsc()
		p.escape.held = false
	}
	// 画面只剩一行提示时，看不见的选中项和确认框都不能动。
	if p.narrow {
		if k == "esc" && (p.mode == modeList || p.mode == modeHelp || p.mode == modeSearch) {
			p.esc(func() bool { return false })
		}
		p.quit = p.quit || k == "q"
		return
	}
	// 清空与删词只在改名框和搜索框（仅清空）里有意义，别处不能被当成“任意键”。
	if k == "ctrl-u" && p.mode != modeRename && p.mode != modeSearch || k == "ctrl-w" && p.mode != modeRename {
		return
	}
	// 在确认框、改名和选客户端里关框的那一下也记时间，按住时的连发不会接着算数。
	if k == "esc" && (p.mode == modeConfirm || p.mode == modeRename || p.mode == modeClient) {
		p.disarmEsc()
		p.escape.last = panelNow()
	}
	switch p.mode {
	case modeHelp:
		if k == "esc" {
			p.esc(func() bool { p.mode = modeList; return true })
		} else {
			p.mode = modeList
		}
		return
	case modeSearch:
		switch k {
		case "esc":
			p.esc(func() bool { p.mode, p.search = modeList, ""; return true })
		case "enter":
			p.mode = modeList
		case "backspace":
			if r := []rune(p.search); len(r) > 0 {
				p.search = string(r[:len(r)-1])
			}
		case "ctrl-u":
			p.search = ""
		case "up":
			p.move(-1)
		case "down":
			p.move(1)
		case "left", "right":
		default:
			p.search += k
		}
		p.ensureSelection()
		return
	case modeConfirm:
		// 读状态要几秒，结果可能和按键同时到：框刚画出时的 y 是在看到问题之前按的。
		if (k == "y" || k == "Y") && panelNow().Sub(p.confirmAt) < panelSettle {
			return
		}
		p.mode, p.notice = modeList, nil
		if (k == "y" || k == "Y") && p.busy {
			// 不能静默丢掉；held 让还在路上的那个结果不再退出面板或冲掉这句话。
			p.held = true
			if p.confirmOp == "a" {
				p.say("%s", L("上一个动作还没结束，未归档；稍后再按一次。"))
			} else {
				p.say("%s", L("上一个动作还没结束，未接回；稍后再按一次。"))
			}
		} else if (k == "y" || k == "Y") && p.visible(p.confirm.key) {
			p.act(p.confirmOp, p.confirm, p.seen)
		} else {
			p.notice = []string{L("已取消。")}
		}
		return
	case modeClient:
		p.pickClient(k)
		return
	case modeRename:
		p.renameKey(k)
		return
	}
	p.ensureSelection()
	r := p.rows[p.sel.key]
	switch k {
	case "enter", "s", "r", "R", "a", "n", "b":
		if panelNow().Sub(p.jumped) < panelSettle {
			return
		}
	}
	switch k {
	case "q":
		p.quit = true
	case "esc":
		p.esc(func() bool {
			switch {
			case p.search != "":
				p.search = ""
				p.ensureSelection()
			case r != nil && r.expanded:
				r.expanded, r.accept, p.sel.member = false, nil, ""
			case len(p.notice) > 0 && !p.escPrompted():
				p.notice = nil
			default:
				return false
			}
			return true
		})
	case "c":
		if p.hasRex() && !p.busy {
			p.chooseClient(panelSel{})
		}
	case "up":
		p.move(-1)
	case "down":
		p.move(1)
	case "right":
		if p.sel.more {
			p.unfold()
			return
		}
		p.expand(p.sel.key)
	case "left":
		if r == nil {
			return
		}
		if g, _ := r.classify(); !r.expanded && g == groupClosed && p.showClosed {
			p.fold()
			return
		}
		r.expanded, r.accept = false, nil
		p.sel.member = ""
	case "/":
		p.mode, p.notice = modeSearch, nil
	case "?":
		p.mode = modeHelp
	case "m":
		p.manage()
	case "R":
		p.rebindAll()
	case "b":
		p.reportBug()
	case "n":
		p.startRename()
	case "enter", "s", "r":
		if k == "enter" && p.sel.more {
			p.unfold()
		} else if r != nil {
			p.act(k, p.sel, r.fingerprint())
		}
	case "a":
		if r != nil {
			p.ask("a", p.sel, r, p.emoji("📦")+fmt.Sprintf(L("归档编组 %s（%s）？状态归档，不关闭 pane [y/N]"), r.disk.project, r.key.id))
		}
	}
}

// ---- 主循环 ----

func (p *panel) requestRead() {
	if !p.reading {
		p.reading = true
		p.readReq <- len(p.pending) > 0
	}
}

// drainRead 等手头这次读结束：让出终端前调用，避免读键协程吃掉别人的输入。
func (p *panel) drainRead() {
	if p.reading {
		p.term.wake()
		<-p.input
		p.reading, p.pending = false, nil
	}
}

func (p *panel) draw() {
	if p.term == nil || !p.dirty {
		return
	}
	p.dirty = false
	cols, rows := p.term.size()
	var b strings.Builder
	b.WriteString("\x1b[H")
	for i, line := range p.render(cols, rows) {
		if i > 0 {
			b.WriteString("\r\n")
		}
		b.WriteString(line)
		b.WriteString("\x1b[K")
	}
	b.WriteString("\x1b[J")
	// 内容没变就不重画。
	if frame := b.String(); frame != p.lastFrame {
		p.lastFrame = frame
		_, _ = p.term.out.WriteString(frame)
	}
}

func (p *panel) startSignals() { p.sig, p.unsig = p.term.signals() }

func (p *panel) stopSignals() {
	if p.unsig != nil {
		p.unsig()
		p.unsig = nil
	}
}

func (p *panel) loop() error {
	p.startSignals()
	defer p.stopSignals()
	if err := p.term.enter(); err != nil {
		return p.a.fail(L("无法设置终端：%v"), err)
	}
	// panic 时也走这里，终端不会停在 raw 模式。
	defer p.term.leave()
	p.readReq, p.input = make(chan bool, 1), make(chan panelInput, 1)
	defer close(p.readReq)
	go func() {
		defer p.a.recordPanic("input")
		buf := make([]byte, 256)
		for partial := range p.readReq {
			n, err := p.term.read(buf, partial)
			p.input <- panelInput{slices.Clone(buf[:n]), err}
		}
	}()
	ticker := time.NewTicker(panelTick)
	defer ticker.Stop()
	p.auto = true
	if p.dir != "" {
		defer watchDir(p.a, string(p.dir), p.poke)()
	}
	for !p.quit {
		p.flush()
		p.ensureSelection()
		p.draw()
		p.releaseUsage()
		p.requestRead()
		var escTimeout <-chan time.Time
		if at := p.escDeadline(); !at.IsZero() {
			escTimeout = time.After(at.Sub(panelNow()))
		}
		select {
		case <-escTimeout:
			p.expireEsc()
		case <-p.poke:
			p.followSource()
		case in := <-p.input:
			p.reading = false
			if in.err != nil {
				return nil
			}
			var keys []string
			keys, p.pending = splitKeys(append(p.pending, in.b...), len(in.b) == 0)
			for _, k := range keys {
				if p.key(k); p.quit {
					break
				}
			}
		case msg := <-p.results:
			p.apply(msg)
		case <-ticker.C:
			p.tick(panelNow())
		case s := <-p.sig:
			if p.term.handle(s) {
				return errExit
			}
			p.dirty, p.lastFrame = true, ""
		}
	}
	return nil
}

// cmdPanel 切到常驻面板；不在 Rex、Herdr 里时在当前终端里跑。
func (a *app) cmdPanel() error {
	if handled, err := a.openResident(nil); handled {
		return err
	}
	_, err := a.runPanel("", "")
	return err
}

// runPanel 的 quit 表示用户自己退出（q、Esc、Ctrl-C），不是收到信号或终端没了。
func (a *app) runPanel(dir residentDir, own string) (quit bool, err error) {
	a.checkBinaryDrift()
	p := newPanel(a)
	p.dir, p.own = dir, own
	p.term = &panelTerm{in: os.Stdin, out: os.Stdout}
	if a.in == nil {
		a.in = bufio.NewReader(os.Stdin)
	}
	p.reload()
	p.loadCache()
	p.startLoaders()
	p.start()
	err = p.loop()
	p.saveCache()
	return p.quit, err
}

func restOf(_ store, t *Team, key string) *Rest {
	if r := t.role(key); r != nil {
		return r.Rest
	}
	return nil
}

// reportBug 让出终端走 nakama bug 的同一套流程。
func (p *panel) reportBug() {
	if p.busy {
		return
	}
	p.external("bug", panelKey{}, func(c *app) error { return c.cmdBug(nil) })
}
