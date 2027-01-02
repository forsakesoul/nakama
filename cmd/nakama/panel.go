package main

// 编组面板：列出本机所有编组，选中后跳到对应终端。
// 先只读状态文件与台账画出列表，再在后台补实时状态；光标与动作按编组 ID 走，不按行号。

import (
	"bufio"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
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
			return newRex()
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
	open     bool // 当前任务还有未结请求；没有时详情里的用时停表
}

type panelLive struct {
	view      *teamView
	attention []attentionItem
	notSent   []notSent
	err       string
	brief     *panelBrief

	// 订阅事件时的基线：各成员的状态记录，以及读它们时的订阅代次。
	records map[string][]rex.Record
	feedGen int
}

// notSent 是一条尚未送达的消息；held 表示后台补投进程正持着它的等待锁。
type notSent struct {
	req, to string
	waiting bool // 本组有后台补投在等（resendHeld）
	held    bool // waiting 且没有被拦着等用户
}

// notSentIn 只读台账视图与锁文件，不起子进程。
// waited 记下有后台等待者的消息，并从待办里去掉它们：等待者会自行补投。
// 要用户处理的（被 hook 拦下过）不算，也不说“自动送达”。
func (a *app) waited(v *teamView, live *panelLive) {
	user := map[string]bool{}
	for _, it := range live.attention {
		if it.approve || it.pressed || it.unsure || it.gone {
			user[deref(it.Req)] = true
		}
	}
	var held map[string]bool
	live.notSent, held = a.notSentIn(v, user)
	live.attention = slices.DeleteFunc(live.attention, func(it attentionItem) bool { return it.Kind == "undelivered" && held[deref(it.Req)] })
}

func (a *app) notSentIn(v *teamView, user map[string]bool) (out []notSent, held map[string]bool) {
	held = map[string]bool{}
	for _, task := range v.Tasks {
		for _, it := range task.Items {
			if it.State != "NOT_SENT" || it.Settled {
				continue
			}
			x := notSent{req: it.Req, to: it.To, waiting: a.resendHeld(v.team.TeamID, it.Req)}
			x.held = x.waiting && !user[it.Req]
			if x.held {
				held[it.Req] = true
			}
			out = append(out, x)
		}
	}
	return out, held
}

type panelRow struct {
	usageTask string // 上次算用量时给的任务
	key       panelKey
	disk      panelDisk
	live      *panelLive
	gen       int // live 作废的次数；作废前排队的采集结果丢弃
	expanded  bool
	accept    *panelAccept
	idle      map[string]time.Time // 成员 → 面板第一次看到它空闲的时间
	// ver 每个成员一个版本：来过事件、换了 pane 或会话就加一；发起时的版本对不上的结果不用。
	ver      map[string]uint64
	loaded   map[string]uint64 // 成员已装入的那次宿主读取的序号
	overflow map[string]bool   // 状态记录超过上限、不再缓存的成员
	recheck  map[string]bool   // 限频中待发起的单成员复查
	retried  map[string]uint64 // 已补查过的那次失败读取的序号
	observed uint64            // 成员状态换过几次：整组采集或事件改写；本地重算不算
	// 本地重算：localDirty 待做，localBusy 进行中。
	localDirty, localBusy bool
	localAt               time.Time
	// 订阅基线：baseline 待重建，baselining 进行中。
	baseline, baselining bool
	baselineAt           time.Time
	reconciledAt         time.Time // 上次对账；各组错开

	outdated bool // live 是动作之前读到的：仍显示，但不能拿来比对
	// 一个编组同时只有一次完整采集；期间又有变化记在 again 里。
	inflight, again, lightBusy bool
	relocal                    bool   // 只有台账变了，待本地重算
	why                        string // 下次整组采集的原因，只用于计数
	overdue                    bool   // 超过期限仍没返回
	failing                    bool   // 上一次采集读不到
	retries                    int    // 读不到之后连续失败的次数，决定下次完整采集的间隔
	fullAt, lightAt, askedAt   time.Time
	sig                        string
	marks                      map[string]string // 成员 → 记录文件的 mtime 与大小
	states                     map[string]string // 成员 → 上次问到的状态
	touched                    map[string]bool   // 记录文件动过、还没问状态的成员
	want                       bool              // 需要完整采集
	derivedAt                  time.Time         // 上次因记录文件变化重读
	checking, checkAgain       map[string]bool   // 正在单独复查的成员；期间又有事件
	checkedAt                  map[string]time.Time
	confirmed                  bool // 缓存的已关闭结果经宿主列表核过
	usage                      *TeamUsage
	seen                       *panelSeen
	cached                     *panelCached // 上次打开时的显示结果，实时结果到达后不再用
}

type panelAccept struct {
	loading, indexed    bool
	ok, missing, review int
	at                  time.Time // 算出的时刻
	busy, stale         bool      // 正在重算；编组有变化、还没重算
}

// 验收项计数要读台账、跑 git；这段时间内反复进出成员不重算。
const panelAcceptKeep = time.Minute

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
	stats map[string]int // 各类宿主查询次数

	sourceCWD map[int64]string // 来源版本 → 事后补到的目录
	pin       *jumpPin         // 等选客户端时固定的跳转目标

	a       *app
	term    *panelTerm // nil：测试里直接驱动
	results chan panelMsg
	jobs    chan panelJob

	rows map[panelKey]*panelRow
	sel  panelSel
	mode panelMode

	search   string
	numbers  panelNumbers
	viewed   panelSeen
	settings panelSettings
	// filtered 时只列 filter 这一类，和搜索取交集。
	filtered bool
	filter   panelGroup
	// groups 是上一次排版时各组的分类，用来发现刚做完的；party 是正在为哪一组放彩带。
	groups     map[panelKey]panelGroup
	party      panelKey
	anims      []boardAnim
	autoRestOn bool // 自动收起是否打开，随 reload 读
	iconsMoved bool
	// opening 是发起打开时画面上那一组的完成事件；跳转确认成功后才记为看过。
	opening panelOpening
	offset  int
	// allRounds：详情占满画面看全部轮次；roundScroll 是滚动到的行。
	allRounds   bool
	roundScroll int
	notice      []string
	busy        bool // 有一个动作正在后台进行
	quit        bool
	dirty       bool
	autorest    panelAutoRest
	// urgent：按键或终端信号引起的重画不等合并。drawDue 是合并中的重画最早何时能做。
	urgent           bool
	drawnAt, drawDue time.Time
	overlay          bool // 从 Rex 浮层打开
	noColor          bool
	dumb             bool // 不画 emoji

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
	gen      string      // 常驻面板本代的启动代号
	hostKind string
	auto     bool // 主循环在自动刷新

	seq      int // 采集代号
	globs    *globCache
	snap     runtime.Host // 共用的 Rex 列举，最多用一分钟
	snapAt   time.Time
	keyAt    time.Time // 上次按键
	updated  time.Time // 上次从宿主拿到结果
	poke     chan struct{}
	escape   panelEsc
	skipped  bool // 冻结期间跳过过定期刷新
	deferred []panelLater
	filled   bool // 首批结果已到齐，之后光标不再跟着第一行走

	lost         bool
	seenAt       time.Time
	hostAt       map[string]time.Time // 各运行时上次列宿主
	layout       *rexLayout           // Rex 的 session 与 block，随事件增量更新
	layoutDirty  map[string]bool      // 布局变过、还没重列的 session
	namesDirty   bool                 // session 有增减
	layoutAll    bool                 // 缓存整份作废
	feedTried    bool
	reads        uint64 // 宿主读取的序号
	feedSince    time.Time
	relistAt     time.Time // 上次因查状态失败补列宿主的时间
	usageHeld    bool      // 打开时先出第一屏、采完首批，再算用量
	feed         *rex.Feed // Rex 事件订阅；nil 时只按定时查询
	feedUp       bool
	feedGen      int
	reconciling  bool
	needBaseline bool      // 订阅重连或丢过事件，还没安排重建基线
	relistWant   bool      // 布局变过，还没列到宿主
	lockBusy     bool      // 后台在看锁
	localDue     time.Time // 限频中的本地重算最早何时能做
	hostBusy     bool
	hostPanes    map[string]map[string]bool
	sessions     map[string]string
	sourceAt     int64
	savedAt      time.Time
	saved        string
	usage        *usageReader
	usageBusy    bool
	cost         costSampler
	usageStale   bool
	usageAt      time.Time
	usageFails   int // 连续算失败次数
	today        UsageAmount
	painted      panelScreen
	scene        panelScene
	jumps        int // 成功跳转次数

	mouse   panelMouse
	discard mouseDiscard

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
	at  readMark
}

type panelInput struct {
	b   []byte
	err error
}

func newPanel(a *app) *panel {
	p := &panel{
		a: a, results: make(chan panelMsg, 64), jobs: make(chan panelJob, 1024),
		settings: panelSettings{icons: iconsVoyage, motion: true},
		rows:     map[panelKey]*panelRow{}, dirty: true,
		overlay: os.Getenv("NAKAMA_ANCHOR_PANE") != "",
		noColor: os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb",
		dumb:    os.Getenv("TERM") == "dumb",
		globs:   newGlobCache(), poke: make(chan struct{}, 1), hostPanes: map[string]map[string]bool{},
		sourceAt: time.Now().UnixNano(), hostKind: panelHostKind(),
	}
	p.scene = newPanelScene(p.noColor, p.dumb)
	return p
}

// child 复制出一个指向指定运行时的 app：后台采集与动作各用各的，互不改写运行时与缓存。
// host 是面板查询用的宿主：Rex 上成功的命令同时是订阅的心跳。
func (p *panel) host(name string, out io.Writer) runtime.Host {
	h := panelHost(name, out)
	if rx, ok := h.(rex.Runtime); ok {
		rx.Feed = p.feed
		return rx
	}
	return h
}

func (p *panel) child(name string, out io.Writer) *app {
	c := &app{stdout: out, stderr: out, root: p.a.root, st: p.a.st, poll: p.a.poll, in: p.a.in, spawn: p.a.spawn, notify: p.a.notify, osNotify: p.a.osNotify, desktop: p.a.desktop, args: p.a.args}
	c.st = c.st.sub(name)
	c.rt = p.host(name, out)
	return c
}

// ---- 只读状态文件与台账 ----

func loadPanelDisk(s store, id string, scan ...*ownerScan) panelDisk {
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
	// 跨组请求要看授权是否失效。这里在面板主线程，仓库在慢盘上起 git 会卡住按键：grantHeld 加空的
	// gitFacts 让 projectFacts 一律当作读不到，只看授权记录。撤销照样看得出；仓库身份变了还没人撤销的，
	// 这里按还在等显示，由后台重算和命令行判断。
	a := &app{stdout: io.Discard, stderr: io.Discard, st: s, grantHeld: true, gitFacts: map[string]gitFact{}}
	if len(scan) > 0 {
		a.scan = scan[0]
	}
	d.readTask(a, t)
	return d
}

// readTask 读最近任务的台账。挑任务和取标题用同一次读到的内容。
func (d *panelDisk) readTask(a *app, t *Team) {
	if !taskDirUsable(t) {
		return
	}
	defer a.once()()
	var pick taskPick
	ents, _ := readDir(t.TaskDir)
	for _, e := range ents {
		if e.IsDir() && taskNameRe.MatchString(e.Name()) {
			sub := filepath.Join(t.TaskDir, e.Name())
			a.pickShown(&pick, t, sub, e.Name(), a.reads.rows(sub))
		}
	}
	if pick.name == "" {
		return
	}
	d.task = pick.name
	d.fill(a, t, a.visibleRows(t, a.reads.rows(filepath.Join(t.TaskDir, pick.name))))
}

// fill 按当前任务里看得到的行填时间、标题和返工次数。标题取最后一个由 Owner 发出、要求答复的那条。
func (d *panelDisk) fill(a *app, t *Team, rows []message) {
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
	d.title, d.rework, d.open = title, reworkRound(rows), a.awaitsReply(t, rows)
}

// currentTask 是编组当下在做的任务：有未答复请求的优先；同类里取最近一次发出新请求的。
// 请求按台账里该 req 第一行的时间算，补投、回报与状态更新不算，旧任务补投不会把当前任务切走。没有任务时为空。
func (a *app) currentTask(t *Team) string { return a.currentTaskOf(t, nil) }

// currentTaskOf 的 visible 把某个任务的台账裁到调用者看得到的行；skip 表示整个任务对它不存在。
func (a *app) currentTaskOf(t *Team, visible func([]message) (rows []message, skip bool)) string {
	if !taskDirUsable(t) {
		return ""
	}
	ents, _ := readDir(t.TaskDir)
	var pick taskPick
	for _, e := range ents {
		if !e.IsDir() || !taskNameRe.MatchString(e.Name()) {
			continue
		}
		sub := filepath.Join(t.TaskDir, e.Name())
		rows := readLedger(sub)
		if visible != nil {
			var skip bool
			if rows, skip = visible(rows); skip {
				continue
			}
		}
		a.pickTask(&pick, t, sub, e.Name(), rows)
	}
	return pick.name
}

type taskPick struct {
	name string
	at   time.Time
	open bool
}

// pickTask 按任务名顺序逐个喂入台账。
func (a *app) pickTask(pick *taskPick, t *Team, sub, name string, rows []message) {
	asked := lastAsked(rows)
	if asked.IsZero() {
		asked = ledgerStart(filepath.Join(sub, ledgerName))
	}
	a.pickAsked(pick, t, name, asked, rows)
}

// pickShown 只按观看者看得到的行挑任务：时间取第一个请求，没有请求取第一个有效时间；看不到任何行就不选。
func (a *app) pickShown(pick *taskPick, t *Team, sub, name string, raw []message) {
	rows := a.visibleRows(t, raw)
	asked := lastAsked(rows)
	for _, at := range rowTimes(rows) {
		if !asked.IsZero() {
			break
		}
		asked = at
	}
	a.pickAsked(pick, t, name, asked, rows)
}

func (a *app) pickAsked(pick *taskPick, t *Team, name string, asked time.Time, rows []message) {
	if asked.IsZero() {
		return
	}
	waiting := a.awaitsReply(t, rows)
	if pick.name == "" || waiting && !pick.open || waiting == pick.open && asked.After(pick.at) {
		*pick = taskPick{name, asked, waiting}
	}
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

// awaitsReply 报告台账里还有没有等回报的请求（含停点、阻塞和送达结果未知的）。
// 跨组请求的回报记在收件箱里，授权失效的不再等：与 status 同一标准。
func (a *app) awaitsReply(t *Team, rows []message) bool {
	last, order, delivered := indexLedger(rows)
	for _, req := range order {
		m := last[req]
		// 恢复指令不单独等回报：回报记在原请求上。
		resume := m.Fields["status"] == "" && m.Fields["resumes"] != ""
		if m.Fields["reply"] == "" || resume {
			continue
		}
		state := ""
		if isCross(m.To) {
			state = a.crossState(t, m.message)
		} else {
			state = replyState(req, last, delivered, "WAITING")
		}
		if pendingRequest(m, state) {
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
func (p *panel) reload(caches ...*sigCache) {
	rows := map[panelKey]*panelRow{}
	scan := &ownerScan{}
	p.autoRestOn = p.a.restAutoSettings().Enabled
	for _, name := range runtimeNames {
		s := p.a.st
		if name != "herdr" {
			s = s.sub(name)
		}
		for _, id := range s.list() {
			k := panelKey{name, id}
			r := p.rows[k]
			if r == nil {
				r = &panelRow{key: k, gen: p.nextGen(), seen: &p.viewed}
			}
			r.disk = loadPanelDisk(s, id, scan)
			rows[k] = r
		}
	}
	p.rows, p.dirty = rows, true
	p.readNumbers()
	if c := ledgerCache.Load(); c != nil {
		dirs := map[string]bool{}
		for _, r := range rows {
			if t := r.disk.team; t != nil && t.TaskDir != "" {
				dirs[filepath.Clean(t.TaskDir)] = true
			}
		}
		c.keep(dirs)
	}
	defer p.watchFeed()
	shared := &sigCache{}
	if len(caches) > 0 {
		shared = caches[0]
	}
	for k, r := range rows {
		// 重读时发现变过的行记下来，下次询问时补采。
		if sig := p.signatureWith(r, shared); sig != r.sig {
			r.noteSignature(sig)
		}
		p.recount(k)
	}
}

// recount 在编组有变化后记下验收计数待重算；旧数字先留着，成员视图开着且到期才算。
func (p *panel) recount(k panelKey) {
	if r := p.rows[k]; r != nil && r.accept != nil {
		r.accept.stale = true
		if r.expanded {
			p.expand(k)
		}
	}
}

// dueAccept 重算到期的验收计数。
func (p *panel) dueAccept() {
	for k, r := range p.rows {
		if r.expanded && r.accept != nil && r.accept.stale {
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
	return p.collectWith(k, host, func(c *app) { c.globs, c.callerH, c.callerDone, c.reads = p.globs, p.own, true, newLedgerReads() })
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
		// 成员和锚点一次定位完，不为几个 pane 列举全部 session；旧宿主仍走共用列举。
		h.Prime(recordedPanes(t))
		c.rt = h
	case herdr.Runtime:
		c.rt = h.WithDeadline(deadline)
	case orca.Runtime:
		c.rt = h.WithDeadline(deadline)
	}
	v := c.collectTeam(t, statusOpts{screens: true})
	live = &panelLive{view: v, attention: c.attentionFor(v)}
	if rx, ok := c.rt.(rex.Runtime); ok && p.feed != nil {
		live.records = map[string][]rex.Record{}
		for _, m := range v.Members {
			if recs, ok := rx.ProgramRecords(deref(m.Pane)); ok && m.Rest == nil {
				live.records[m.Key] = recs
			}
		}
	}
	// 放在 attentionFor 之后：两次探测之间补投进程才拿到锁时，以后一次为准。
	c.waited(v, live)
	live.brief = c.buildBrief(t)
	if rx, ok := c.rt.(rex.Runtime); failed() || ok && rx.Expired() {
		live.err = L("读不到 Rex 的状态")
	} else if !time.Now().Before(deadline) {
		live.err = L("读取实时状态超时")
	}
	return live
}

// recordedPanes 是编组记录的全部 pane：在册成员与锚点。
func recordedPanes(t *Team) (ids []string) {
	for _, k := range t.members() {
		if pane := string(t.role(k).Pane); pane != "" && !slices.Contains(ids, pane) {
			ids = append(ids, pane)
		}
	}
	if pane := t.Anchor.PaneID; pane != "" && !slices.Contains(ids, pane) {
		ids = append(ids, pane)
	}
	return ids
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
				start := time.Now()
				p.results <- timed("full", start, p.runJob(j))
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
		if finished && r.baselining {
			r.baselining = false
			// 读不成或期间订阅又换代：记下，隔一阵重来。
			if live == nil || live.err != "" || r.gen != j.gen {
				r.baseline, r.baselineAt = true, panelNow().Add(panelFeedDown)
			}
			defer p.baselines()
		}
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
			var recheck []string
			live.feedGen = j.at.gen
			if live.err == "" && live.view != nil {
				if recheck = p.install(r, j.at, live, live.view.Members, live.records); len(recheck) > 0 {
					r.localDirty = true
				}
			}
			r.live, r.cached, r.outdated, r.states = live, nil, false, nil
			r.observed++
			if live.err != "" {
				p.snap = nil
				return
			}
			p.updated, r.localAt = panelNow(), panelNow()
			for _, key := range recheck {
				p.recheckMember(r, key)
			}
			if p.feed != nil && r.key.runtime == "rex" && p.feedUp && j.at.gen != p.feed.Gen() {
				r.baseline = true
				p.baselines()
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
		// 订阅还没生效也没失败：等它，之后读到的才能当基线。
		if k.runtime == "rex" && p.feedPending() {
			r.want = true
			continue
		}
		var host runtime.Host
		if k.runtime == "rex" {
			host = p.snapshot()
		}
		at := p.markRead(r)
		select {
		case p.jobs <- panelJob{row: r, key: k, rt: host, gen: r.gen, at: at}:
			// 订阅生效后发出的采集就是这一组的基线。
			if k.runtime == "rex" && p.feedUp && r.baseline {
				r.baseline, r.baselining = false, true
			}
			r.inflight, r.fullAt, r.askedAt, r.want, r.touched = true, panelNow(), panelNow(), false, nil
			p.count("full_" + cmp.Or(r.why, "other"))
			r.why = ""
		default: // 队列满时放弃本次刷新，行保持原样
		}
	}
}

// snapshot 返回共用的 Rex 列举。列举本身在第一次查找时才做。
func (p *panel) snapshot() runtime.Host {
	if p.snap == nil || panelNow().Sub(p.snapAt) >= panelSnapReuse {
		p.snap, p.snapAt = p.host("rex", io.Discard), panelNow()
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
	groupDone
	groupStalled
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
	case groupDone:
		return L("做完了")
	case groupStalled:
		return L("停住")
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
			if r.notFound() && p.matchesSearch(r) {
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
	// 等授权只看成员现在的屏幕结论，不沿用采集时列出的事项。
	out := r.screenNeeds()
	for _, it := range r.live.attention {
		if it.selfResend || it.Kind == "awaiting_user" {
			continue
		}
		if it.Kind != "rebind_needed" && r.isOld(deref(it.Req)) {
			continue
		}
		if it.Kind == "stalled" && !r.stillStalled(it) {
			continue
		}
		if m := deref(it.Member); r.disk.rest[m] != nil && (it.Kind == "rebind_needed" || it.Kind == "stalled" || it.Kind == "closed") {
			continue
		}
		out = append(out, it)
	}
	// 等审批的排最前：组行的文字和回车目标都取第一项。已经送不到的排最后。
	slices.SortStableFunc(out, func(a, b attentionItem) int {
		if a.gone != b.gone {
			if a.gone {
				return 1
			}
			return -1
		}
		switch x, y := needsApproval(a), needsApproval(b); {
		case x == y:
			return 0
		case x:
			return -1
		}
		return 1
	})
	return out
}

// stillStalled 复核停滞提示：状态改了而重算还没完成时，旧提示不能再用。
func (r *panelRow) stillStalled(it attentionItem) bool {
	m := r.member(deref(it.Member))
	return m != nil && !r.unsettled(m) && !m.gone() && (m.Status == "idle" || m.Status == "done") && !r.spent(deref(it.Req)) &&
		m.Stalled != nil && m.Stalled.Req == deref(it.Req)
}

func (r *panelRow) screenNeeds() (out []attentionItem) {
	if r.live.view == nil {
		return nil
	}
	for _, m := range r.live.view.Members {
		if !m.awaiting && !m.maybe || m.Rest != nil || r.disk.rest[m.Key] != nil || m.Binding == "unverified" || m.unproven {
			continue
		}
		it := attentionItem{Runtime: r.live.view.Runtime, TeamID: r.live.view.TeamID, Kind: "awaiting_user", Member: strPtr(m.Key)}
		if !m.awaiting {
			it.Reason, it.maybe = strPtr("host_blocked"), true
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
	if r.live == nil || r.live.view == nil || r.live.err != "" || len(r.live.view.Members) == 0 || len(r.uncollected()) > 0 {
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
	if r.notFound() {
		// 和已关闭的排在一起折叠，但文字与记号不断言它已关闭。
		return groupClosed, L("当前会话中找不到")
	}
	if r.allGone() {
		return groupClosed, L("pane 已全部关闭")
	}
	n := r.needs()
	// 不用审批的事项不改分组，只在状态列写明是什么情况、到哪里处理。
	group, text := r.activity()
	switch {
	case len(n) > 0:
		text = r.itemText(n[0])
		// 送不到的不算待处理。
		if more := len(slices.DeleteFunc(slices.Clone(n[1:]), func(it attentionItem) bool { return it.gone })); more > 0 {
			text += " +" + strconv.Itoa(more)
		}
		if needsApproval(n[0]) {
			group = groupNeedYou
		}
	case r.restBroken():
		text = L("收起或恢复未完成")
	}
	if group == groupBusy || group == groupIdle {
		if who := r.stalled(); len(who) > 0 {
			group = groupStalled
			if len(n) == 0 {
				text = fmt.Sprintf(L("%s 停滞，到它的窗口查看"), strings.Join(who, " "))
			}
		} else if group == groupIdle && len(n) == 0 && !r.restBroken() && r.done() {
			group, text = groupDone, L("做完了")
		}
	}
	return group, text
}

// activity 是编组自己在做什么。
func (r *panelRow) activity() (panelGroup, string) {
	v := r.live.view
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
		if x.held && !r.isOld(x.req) && !slices.Contains(later, x.to) {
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
		// 待核对、会话没接上时，旧的 working 不作数。
		case m.Status == "unknown" || m.unproven || m.Status == "working" && r.unsettled(&m):
			unknown = append(unknown, m.Key)
		case m.Status == "working":
			working = append(working, m.Key)
		}
	}
	unknown = append(unknown, r.uncollected()...)
	resenders, unsent := r.resenders()
	if len(working) > 0 {
		if unsent > 0 {
			return groupBusy, fmt.Sprintf(L("等 %s 补投"), strings.Join(resenders, " "))
		}
		return groupBusy, fmt.Sprintf(L("%s 工作中"), strings.Join(working, " "))
	}
	// 有消息没送到而没人在干活时，挂着的等回报不算在推进。
	for _, task := range v.Tasks {
		for _, it := range task.Items {
			// 收件成员的 pane 已关，没人会回。
			if unsent == 0 && it.State == "WAITING" && !r.isOld(it.Req) && !r.spent(it.Req) && !slices.ContainsFunc(v.Members, func(m memberView) bool { return m.Key == it.To && m.gone() }) {
				return groupBusy, fmt.Sprintf(L("等 %s 回报"), it.To)
			}
		}
	}
	// 有没送到的消息时，现状没确认的成员也不能让这一组显得空闲；读不到的照样写出去哪里处理。
	hint := ""
	if unsent > 0 {
		hint = " · " + unsentText(resenders, unsent)
		for _, m := range v.Members {
			if !m.gone() && r.disk.rest[m.Key] == nil && r.unsettled(&m) && !slices.Contains(unknown, m.Key) {
				unknown = append(unknown, m.Key)
			}
		}
	}
	if len(unknown) > 0 {
		return groupUnknown, fmt.Sprintf(L("读不到 %s 的状态"), strings.Join(unknown, " ")) + hint
	}
	if len(v.UnreadTasks) > 0 {
		return groupUnknown, L("台账读不出") + hint
	}
	if unsent > 0 {
		return groupIdle, unsentText(resenders, unsent)
	}
	return groupIdle, L("空闲")
}

// handoffTo 是提示里“到 X 处理”的那个成员，也是回车默认去处；有更要紧的事时为空。
func (r *panelRow) handoffTo() string {
	if len(r.needs()) > 0 || r.restBroken() {
		return ""
	}
	if who, _ := r.resenders(); len(who) > 0 && r.disk.team.role(who[0]) != nil {
		return who[0]
	}
	return ""
}

// unsentText 写明有几条没送到、去谁那里处理。
func unsentText(who []string, n int) string {
	if n == 1 {
		return fmt.Sprintf(L("有消息没送到，到 %s 处理"), strings.Join(who, " "))
	}
	return fmt.Sprintf(L("%d 条没送到，到 %s 处理"), n, strings.Join(who, " "))
}

// resenders 是补投者自己重发就能解决的未送达消息：谁去补投、共几条。不算要用户处理的事项。
func (r *panelRow) resenders() (who []string, n int) {
	if r.live == nil {
		return nil, 0
	}
	for _, it := range r.live.attention {
		if !it.selfResend || r.isOld(deref(it.Req)) {
			continue
		}
		n++
		if !slices.Contains(who, it.from) {
			who = append(who, it.from)
		}
	}
	return who, n
}

// actionMember 是处理这件事要去的成员：回车跳到它，提示里写的也是它。
func actionMember(it attentionItem) string {
	switch {
	case it.Kind == "blocked":
		return ownerKey
	case (it.Kind == "undelivered" || it.gone) && !it.approve && !it.pressed && !it.unsure:
		return cmp.Or(it.from, ownerKey)
	}
	return cmp.Or(deref(it.Member), ownerKey)
}

// itemText 按这一行上回车和 r 实际能做的事改写 needText 的重绑提示。
func (r *panelRow) itemText(it attentionItem) string {
	t := r.disk.team
	if it.Kind == "awaiting_user" && !it.maybe {
		if text := r.waitText(deref(it.Member)); text != "" {
			return text
		}
	}
	if it.Kind != "rebind_needed" || deref(it.Reason) == "stale" || r.key.runtime != "rex" || t == nil || len(r.disk.rest) > 0 {
		return needText(it)
	}
	if t.RebindPending == nil && (t.Pending == nil || t.Pending.Step == "rex_resume") {
		if i := r.member(deref(it.Member)); i != nil && rebindable(i.Binding) && t.Pending == nil {
			return L("按回车重绑")
		}
	}
	return L("按 r 重绑")
}

// needText 写明要做什么、到哪个成员那里做。
func needText(it attentionItem) string {
	m, at := deref(it.Member), actionMember(it)
	if it.gone {
		team, _ := splitCross(m)
		return fmt.Sprintf(L("收件编组 %s 已不存在，不会再送达"), team)
	}
	switch it.Kind {
	case "awaiting_user":
		if it.maybe {
			return fmt.Sprintf(L("可能在等你授权，到 %s 的窗口看"), at)
		}
		return fmt.Sprintf(L("到 %s 的窗口答复对话框"), at)
	case "blocked":
		return fmt.Sprintf(L("%s 受阻，到 %s 的窗口处理"), m, at)
	case "undelivered":
		switch team, key := splitCross(at); {
		case it.unsure && isCross(at):
			return fmt.Sprintf(L("到编组 %s 的 %s 窗口核对是否收到消息"), team, key)
		case it.unsure:
			return fmt.Sprintf(L("到 %s 的窗口核对是否收到消息"), at)
		case it.pressed && isCross(at):
			return fmt.Sprintf(L("已在编组 %s 的 %s 窗口送达，等 %s 登记"), team, key, it.from)
		case it.pressed:
			return fmt.Sprintf(L("已在 %s 窗口送达，等 %s 登记"), at, it.from)
		case it.approve && isCross(at):
			return fmt.Sprintf(L("发给编组 %s 的 %s 的消息被对方的 hook 拦下，到它的窗口处理"), team, key)
		case it.approve:
			return fmt.Sprintf(L("发给 %s 的消息被对方的 hook 拦下，到它的窗口处理"), at)
		}
		return fmt.Sprintf(L("发给 %s 的消息未送达，到 %s 的窗口处理"), m, at)
	case "unknown_delivery":
		if team, key := splitCross(at); team != "" {
			return fmt.Sprintf(L("到编组 %s 的 %s 窗口核对是否收到消息"), team, key)
		}
		return fmt.Sprintf(L("到 %s 的窗口核对是否收到消息"), at)
	case "pending_side_effect":
		return L("运行 status 核对未确认的操作")
	case "rebind_needed":
		if deref(it.Reason) == "stale" {
			return fmt.Sprintf(L("关闭 %s 的 pane 后运行 reopen"), m)
		}
		return L("运行 rebind 重绑")
	case "stalled":
		return fmt.Sprintf(L("%s 停滞，到它的窗口查看"), m)
	case "task_dir_missing":
		return fmt.Sprintf(L("任务目录缺失，到 %s 的窗口处理"), at)
	case "rest_unfinished":
		return fmt.Sprintf(L("%s 的收起或恢复未完成"), m)
	case "closed":
		return fmt.Sprintf(L("%s 已关闭，选中它按回车查看找回命令"), m)
	}
	return it.Kind
}

// sortedKeys：按分组，组内最近写过状态的在前；已关闭的按最后一次活动。
func (p *panel) sortedKeys() []panelKey {
	keys := make([]panelKey, 0, len(p.rows))
	exact, found := p.searchedNumber()
	group, at := map[panelKey]panelGroup{}, map[panelKey]time.Time{}
	for k, r := range p.rows {
		g, _ := r.classify()
		group[k], at[k] = g, r.disk.mod
		switch g {
		case groupClosed:
			at[k] = r.lastActive()
		case groupIdle, groupDone:
			at[k], _ = r.effective()
		}
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if found && (a == exact) != (b == exact) {
			return a == exact
		}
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
	if r.cur().at.After(r.disk.mod) {
		return r.cur().at
	}
	return r.disk.mod
}

func (p *panel) matches(r *panelRow) bool {
	if p.filtered {
		if g, _ := r.classify(); g != p.filter {
			return false
		}
	}
	return p.matchesSearch(r)
}

func (p *panel) matchesSearch(r *panelRow) bool {
	if p.search == "" {
		return true
	}
	if n := p.searchNumber(); n > 0 && p.teamNumber(r.key) == n {
		return true
	}
	return strings.Contains(strings.ToLower(r.disk.project+"\n"+r.cur().title+"\n"+r.key.id), strings.ToLower(p.search))
}

// 已关闭的编组默认只列这么多个。
const panelClosedShown = 3

// panelEntry 是列表里的一项：分组标题、编组或“还有 N 个”。
type panelEntry struct {
	group  panelGroup
	header int // 非零时是分组标题，值为该组编组数
	hidden int // 非零时是“还有 N 个”
	sel    panelSel
}

// entries 按显示顺序排出列表；画面与光标都以它为准。成员在详情里，不占列表行。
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
	was := p.sel.key
	// 换了编组或没有编组可看时退出全部轮次，免得按键落到画面外。
	defer func() {
		if p.sel.key != was || p.selected() == nil {
			p.allRounds, p.roundScroll = false, 0
		}
	}()
	all := p.selectable()
	team := panelSel{key: p.sel.key, more: p.sel.more}
	switch {
	case len(all) == 0:
		p.sel = panelSel{}
	case !p.filled && !p.moved || !slices.Contains(all, team):
		p.sel = all[0]
	case p.sel.member != "":
		// 成员被移出编组时停在第一个成员上。
		if keys := p.members(); !slices.Contains(keys, p.sel.member) {
			p.sel.member = ""
			if len(keys) > 0 {
				p.sel.member = keys[0]
			}
		}
	}
	// 离开的编组退出成员视图。
	for k, r := range p.rows {
		if k != p.sel.key && r.expanded {
			r.expanded = false
		}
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
	p.noteIdle()
	p.ensureSelection()
	if before != (panelSel{}) && p.sel != before {
		p.jumped = panelNow()
	}
	p.dirty = true
	p.releaseUsage()
}

func (p *panel) move(d int) {
	p.ensureSelection()
	// 进到成员后上下键在成员间移动；看全部轮次时滚动表格。
	if p.sel.member != "" {
		keys := p.members()
		if i := slices.Index(keys, p.sel.member); i >= 0 {
			next := keys[max(0, min(len(keys)-1, i+d))]
			if next != p.sel.member {
				p.jumped = time.Time{}
			}
			p.sel.member = next
		}
		return
	}
	if p.allRounds {
		p.roundScroll += d
		return
	}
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

// leaveMembers 退出成员视图。
func (p *panel) leaveMembers() {
	if r := p.rows[p.sel.key]; r != nil {
		r.expanded = false
	}
	p.sel.member = ""
}

// members 是光标所在编组的成员。
func (p *panel) members() []string {
	if r := p.rows[p.sel.key]; r != nil && r.disk.team != nil {
		return r.disk.team.members()
	}
	return nil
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
	p.allRounds, p.roundScroll = false, 0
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
	pending := r.accept
	switch {
	case pending == nil:
		pending = &panelAccept{loading: true}
		r.accept = pending
	case pending.busy || panelNow().Sub(pending.at) < panelAcceptKeep:
		return
	}
	pending.busy, pending.stale = true, false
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
			if r := p.rows[k]; r != nil && r.accept == pending {
				// 计算期间又有变化的，下次到期再算。
				n.at, n.stale = panelNow(), pending.stale
				r.accept = n
			}
		}
	}()
}

// ---- 按键 ----

// splitKeys 把读到的字节切成按键；末尾不完整的序列留到下一次。flush 表示这次读超时，残留按原样处理。
func splitKeys(b []byte, flush bool) (keys []string, rest []byte) {
	return splitInput(b, flush, &mouseDiscard{})
}

// splitInput 同上，另认出鼠标与焦点事件；d 记着还要丢掉的鼠标残尾。
func splitInput(b []byte, flush bool, d *mouseDiscard) (keys []string, rest []byte) {
	b, ev, hold := d.matchLate(b, flush)
	if hold {
		return nil, b
	}
	if ev != "" {
		keys = append(keys, ev)
	}
	// eat 在等 < 时认出了它，也是一个坏掉的鼠标序列。
	eat := func(b []byte) []byte {
		angle := d.angle
		rest := d.eat(b)
		if angle && !d.angle && len(rest) < len(b) {
			keys = append(keys, evBad)
		}
		return rest
	}
	for b = eat(b); len(b) > 0; {
		switch c := b[0]; {
		case c == 0x1b:
			// 鼠标序列先认：超时或坏掉也不能退成 Esc 或文字。
			if len(b) >= 3 && b[1] == '[' && b[2] == '<' {
				ev, n := sgrMouse(b, flush, d)
				if n == 0 {
					return keys, b
				}
				keys = append(keys, ev)
				b = eat(b[n:])
				continue
			}
			// 超时停在 ESC [：可能是半个鼠标序列，两个字节一起丢掉。
			if flush && len(b) == 2 && b[1] == '[' {
				d.arm(true)
				keys, b = append(keys, evBad), b[2:]
				continue
			}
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
				if b[1] == '[' && end == 2 && b[end] == 'I' {
					keys = append(keys, evFocusIn)
				}
				if b[1] == '[' && end == 2 && b[end] == 'O' {
					keys = append(keys, evFocusOut)
				}
				b = b[end+1:]
				continue
			}
			if len(b) < 3 && !flush && (len(b) == 1 || b[1] == '[' || b[1] == 'O') {
				return keys, b
			}
			if flush && len(b) == 1 {
				d.afterEsc()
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
	p.mouse.press = nil
	p.filled = true
	defer p.flush()
	p.dirty = true
	// 隔了一阵回来按键：先看一眼有没有新情况。
	if last := p.keyAt; p.auto && !last.IsZero() && panelNow().Sub(last) > panelReturned {
		defer p.refreshNow()
	}
	p.keyAt = panelNow()
	p.scene.touched, p.scene.blurred = p.keyAt, false
	// 只有缓存结果的行（上次已关闭）光标停上去时补采，动作前看到的才是实时的。
	defer p.readSelected()
	if k == "ctrl-c" {
		p.quit = true
		return
	}
	if k == "ctrl-z" {
		if p.sig != nil {
			panelSuspend(p.term)
			p.painted.lines, p.mouse.zones = nil, nil
			// 挂起期间收不到焦点事件：重新确证在前台才动。
			p.scene.blurred = true
			p.shield()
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
		before := p.search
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
		// 只有搜索词变了才跳到编号匹配：方向键和回车保留用户选中的组。
		if p.search != before {
			p.selectNumber()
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
	case "z", "x":
		if p.autorest.prompt {
			p.answerAuto(k == "z")
		}
	case "esc":
		p.esc(func() bool {
			switch {
			case p.search != "":
				p.search = ""
				p.ensureSelection()
			case p.filtered:
				p.filtered = false
				p.ensureSelection()
			case p.allRounds:
				p.allRounds = false
			case r != nil && r.expanded:
				r.expanded, p.sel.member = false, ""
			case len(p.notice) > 0 && !p.escPrompted():
				p.notice = nil
			default:
				return false
			}
			return true
		})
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
		if keys := p.members(); r != nil && r.expanded && p.sel.member == "" && len(keys) > 0 {
			p.sel.member, p.moved, p.allRounds = keys[0], true, false
		}
	case "t":
		if p.allRounds || p.selected() != nil {
			p.allRounds, p.roundScroll = !p.allRounds, 0
			p.leaveMembers()
		}
	case "left":
		if r == nil {
			return
		}
		if g, _ := r.classify(); !r.expanded && g == groupClosed && p.showClosed {
			p.fold()
			return
		}
		r.expanded = false
		p.sel.member = ""
	case "/":
		// 搜索是在列表里找编组。
		p.mode, p.notice, p.allRounds = modeSearch, nil, false
		p.leaveMembers()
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
			p.act(k, p.sel, r.printFor(k, p.sel))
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

// panelSuspend 供用例替换：真的挂起会停住测试进程。
var panelSuspend = (*panelTerm).suspend

// panelDrawGap 是没有按键时两次重画的最短间隔。
const panelDrawGap = 500 * time.Millisecond

func (p *panel) draw() {
	p.drawDue = time.Time{}
	if at := p.mouse.flashDue; !at.IsZero() && !panelNow().Before(at) {
		p.mouse.flashDue, p.dirty = time.Time{}, true
	}
	if p.term == nil || !p.dirty {
		return
	}
	now := time.Now()
	if due := p.drawnAt.Add(panelDrawGap); !p.urgent && now.Before(due) {
		p.drawDue = due
		return
	}
	p.dirty, p.urgent, p.drawnAt = false, false, now
	cols, rows := p.term.size()
	p.mouse.targets, p.mouse.nums = p.mouse.targets[:0], p.mouse.nums[:0]
	p.scene.begin()
	p.iconsMoved = false
	lines, zones, seen := p.mouse.resolve(p.render(cols, rows))
	p.addIcons()
	// 只写变了的行。
	if out := p.painted.paint(lines, cols, rows); out != "" {
		if _, err := p.term.out.WriteString(out); err != nil {
			p.writeFailed()
			return
		}
	}
	p.painted = panelScreen{lines, cols, rows}
	p.mouse.commit(zones, seen)
	p.promptWritten()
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
	defer p.waitAutoRest()
	if err := p.term.enter(); err != nil {
		return p.a.fail(L("无法设置终端：%v"), err)
	}
	// panic 时也走这里，终端不会停在 raw 模式。
	defer p.term.leave()
	p.mouse.on = true
	p.shield()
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
	p.auto, p.scene.touched = true, panelNow()
	if p.dir != "" {
		defer watchDir(p.a, string(p.dir), p.poke)()
	}
	var events <-chan struct{}
	if p.feed != nil {
		events = p.feed.Wake()
	}
	// 循环从哪里出去（退出键、信号、终端没了、panic）都最先取消后台收起：恢复终端要写，可能卡住。
	// 取消在前：写标记要碰磁盘，慢的时候不能拖着检查继续发信号。标记让入口不再切到这个面板。
	defer func() {
		p.cancelAutoRest()
		p.markExiting()
	}()
	for !p.quit {
		p.flush()
		p.locals()
		p.ensureSelection()
		p.settleScene()
		p.settleIcons()
		p.draw()
		p.releaseUsage()
		p.requestRead()
		var escTimeout <-chan time.Time
		if at := p.escDeadline(); !at.IsZero() {
			escTimeout = time.After(at.Sub(panelNow()))
		}
		var localTimeout <-chan time.Time
		if !p.localDue.IsZero() {
			localTimeout = time.After(p.localDue.Sub(panelNow()))
		}
		var drawTimeout <-chan time.Time
		if !p.drawDue.IsZero() {
			drawTimeout = time.After(time.Until(p.drawDue))
		}
		// 闪色到期补画一次；画面静止时没有这个定时器。合并中的重画会顺带处理。
		var flashTimeout <-chan time.Time
		if !p.mouse.flashDue.IsZero() && p.drawDue.IsZero() {
			flashTimeout = time.After(p.mouse.flashDue.Sub(panelNow()))
		}
		var sceneTimeout <-chan time.Time
		if at := p.sceneDeadline(); !at.IsZero() {
			sceneTimeout = time.After(at.Sub(panelNow()))
		}
	wait:
		select {
		case <-sceneTimeout:
			p.animate()
			// 这一帧只动了画面时原地接着等，不走整轮；停表了要回到开头收尾。
			if at := p.sceneDeadline(); !p.dirty && !at.IsZero() {
				sceneTimeout = time.After(at.Sub(panelNow()))
				goto wait
			}
		case <-flashTimeout:
		case <-drawTimeout:
		case <-localTimeout:
		case <-escTimeout:
			p.expireEsc()
		case <-p.poke:
			p.followSource()
		case <-events:
			p.drainFeed()
			p.noteIdle()
		case in := <-p.input:
			p.reading = false
			if in.err != nil {
				return nil
			}
			var keys []string
			keys, p.pending = splitInput(append(p.pending, in.b...), len(in.b) == 0, &p.discard)
			p.mouse.fired = false
			for _, k := range keys {
				if strings.HasPrefix(k, "\x00") {
					// 鼠标和焦点事件只有真改了画面才不等合并。
					dirty := p.dirty
					p.dirty = false
					p.pointer(k)
					p.urgent = p.urgent || p.dirty
					p.dirty = p.dirty || dirty
				} else {
					p.urgent = true
					p.key(k)
				}
				if p.quit {
					break
				}
			}
		case msg := <-p.results:
			p.apply(msg)
		case <-ticker.C:
			p.tick(panelNow())
			p.dueAccept()
		case s := <-p.sig:
			if p.term.handle(s) {
				return errExit
			}
			p.dirty, p.urgent, p.painted.lines = true, true, nil
			p.mouse.zones, p.mouse.press = nil, nil
			if continued(s) {
				p.shield()
			}
		}
	}
	return nil
}

// exitMarkHook 供用例模拟写标记时磁盘很慢。
var exitMarkHook = func() {}

// markExiting 记下本代面板开始收尾；live.lock 到进程收完尾才放。
func (p *panel) markExiting() {
	if p.dir == "" || p.gen == "" {
		return
	}
	exitMarkHook()
	err := p.dir.write("exit.json", residentRecord{Gen: p.gen, Pane: p.own})
	if err == nil {
		return
	}
	// 没有标记，入口分不出面板在收尾：撤掉本代的就绪记录，让它不再算可用面板。
	var ready residentRecord
	if p.dir.read("ready.json", &ready) == nil && ready.Gen == p.gen {
		_ = os.Remove(p.dir.path("ready.json"))
	}
	p.a.logFail("panel-exit", "%v", err)
}

// cmdPanel 切到常驻面板；不在 Rex、Herdr 里时在当前终端里跑。
func (a *app) cmdPanel() error {
	if handled, err := a.openResident(nil); handled {
		return err
	}
	_, err := a.runPanel("", "", "")
	return err
}

// runPanel 的 quit 表示用户自己退出（q、Esc、Ctrl-C），不是收到信号或终端没了。
func (a *app) runPanel(dir residentDir, own, gen string) (quit bool, err error) {
	a.checkBinaryDrift()
	// 面板常驻：宁可多回收几次，也不让堆涨到活跃数据的两倍。
	debug.SetGCPercent(50)
	// 偶发的分配高峰回落太慢，软上限让回收提前；用户设了 GOMEMLIMIT 就按用户的。
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(80 << 20)
	}
	ledgerCache.Store(newLedgerCache())
	defer ledgerCache.Store(nil)
	p := newPanel(a)
	p.dir, p.own, p.gen = dir, own, gen
	p.term = &panelTerm{in: os.Stdin, out: os.Stdout}
	if a.in == nil {
		a.in = bufio.NewReader(os.Stdin)
	}
	p.reload()
	p.loadCache()
	p.loadSeen()
	p.loadSettings()
	p.startLoaders()
	if p.hostKind == "rex" || slices.ContainsFunc(p.sortedKeys(), func(k panelKey) bool { return k.runtime == "rex" }) {
		p.feed = rex.NewFeed()
		p.watchFeed()
		p.feed.Run(rex.Runtime{}.EventStream, func() {
			rex.Runtime{}.WithDeadline(time.Now().Add(panelDeadline)).Sessions()
		})
		defer p.feed.Close()
	}
	p.start()
	err = p.loop()
	p.flushSeen()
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
