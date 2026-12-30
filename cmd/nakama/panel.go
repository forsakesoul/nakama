package main

// 编组面板：列出本机所有编组，选中后跳到对应终端。
// 先只读状态文件与台账画出列表，再在后台补实时状态；光标与动作按编组 ID 走，不按行号。

import (
	"bufio"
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
const panelLoaders = 4

var panelDeadline = 15 * time.Second

type panelKey struct{ runtime, id string }

type panelDisk struct {
	team           *Team
	project, title string
	rest           map[string]*Rest
	mod            time.Time
	err            string
}

type panelLive struct {
	view      *teamView
	attention []attentionItem
	err       string
}

type panelRow struct {
	key      panelKey
	disk     panelDisk
	live     *panelLive
	gen      int // live 作废的次数；作废前排队的采集结果丢弃
	expanded bool
	accept   *panelAccept
}

type panelAccept struct {
	loading, indexed    bool
	ok, missing, review int
}

type panelSel struct {
	key    panelKey
	member string
}

type panelMode int

const (
	modeList panelMode = iota
	modeSearch
	modeHelp
	modeConfirm
	modeClient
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

	// 确认归档时冻结的目标与画面。
	confirm panelSel
	seen    string

	clients []rex.Client // modeClient 的候选
	narrow  bool         // 上一次绘制只剩一行提示
	jump    panelSel

	sig     chan os.Signal
	unsig   func()
	reading bool
	readReq chan struct{}
	input   chan panelInput
	pending []byte
}

type panelJob struct {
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
	d.title = panelTitle(t)
	return d
}

// panelTitle 是最近任务里最后一个由 Owner 发出、要求答复的标题。
func panelTitle(t *Team) string {
	if !taskDirUsable(t) {
		return ""
	}
	ents, _ := readDir(t.TaskDir)
	latest, at := "", time.Time{}
	for _, e := range ents {
		if !e.IsDir() || !taskNameRe.MatchString(e.Name()) {
			continue
		}
		if fi, err := os.Stat(filepath.Join(t.TaskDir, e.Name(), ledgerName)); err == nil && fi.ModTime().After(at) {
			latest, at = e.Name(), fi.ModTime()
		}
	}
	if latest == "" {
		return ""
	}
	title, any := "", ""
	for _, m := range readLedger(filepath.Join(t.TaskDir, latest)) {
		if m.Title == "" {
			continue
		}
		any = m.Title
		if m.From == ownerKey && m.Fields["reply"] != "" {
			title = m.Title
		}
	}
	if title == "" {
		return any
	}
	return title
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
				r = &panelRow{key: k}
			}
			r.disk = loadPanelDisk(s, id)
			rows[k] = r
		}
	}
	p.rows, p.dirty = rows, true
	for k := range rows {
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

// defaultSelection 把光标放到当前 pane 所在的编组。
func (p *panel) defaultSelection() {
	pane := os.Getenv("NAKAMA_ANCHOR_PANE")
	for _, env := range []string{"REX_BLOCK", "HERDR_PANE_ID", "ORCA_TERMINAL_HANDLE"} {
		if pane == "" {
			pane = os.Getenv(env)
		}
	}
	if pane == "" {
		return
	}
	for _, k := range p.sortedKeys() {
		t := p.rows[k].disk.team
		if t == nil {
			continue
		}
		hit := t.Anchor.PaneID == pane
		for _, m := range t.members() {
			hit = hit || string(t.role(m).Pane) == pane
		}
		if hit {
			p.sel = panelSel{key: k}
			return
		}
	}
}

// ---- 实时状态 ----

// collect 只读采集一个编组；host 为 nil 时新建（动作前的复核用逐次查询）。
func (p *panel) collect(k panelKey, host runtime.Host) (live *panelLive) {
	defer func() {
		if e := recover(); e != nil {
			live = &panelLive{err: fmt.Sprint(e)}
		}
	}()
	c := p.child(k.runtime, io.Discard)
	if host != nil {
		c.rt = host
	}
	t, err := c.st.load(k.id)
	if err != nil {
		return &panelLive{err: err.Error()}
	}
	failed := func() bool { return false }
	if rx, ok := c.rt.(rex.Runtime); ok {
		if fi, err := os.Stat(c.st.file(k.id)); err == nil {
			rx.ExpireListing(fi.ModTime())
		}
		rx = rx.WithDeadline(time.Now().Add(panelDeadline))
		rx, failed = rx.TrackListing()
		c.rt = rx
	}
	v := c.collectTeam(t, statusOpts{screens: true})
	live = &panelLive{view: v, attention: c.attentionFor(v)}
	if rx, ok := c.rt.(rex.Runtime); failed() || ok && rx.Expired() {
		live.err = L("读不到 Rex 的状态")
	}
	return live
}

// collectBounded 给没有超时的宿主查询也设上限；放弃的查询留在后台，结果丢弃。
func (p *panel) collectBounded(k panelKey, host runtime.Host) *panelLive {
	done := make(chan *panelLive, 1)
	go func() { done <- p.collect(k, host) }()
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
			for j := range p.jobs {
				p.results <- p.runJob(j)
			}
		}()
	}
}

func (p *panel) runJob(j panelJob) panelMsg {
	live := p.collectBounded(j.key, j.rt)
	return func(p *panel) {
		if r := p.rows[j.key]; r != nil && r.gen == j.gen {
			r.live = live
		}
	}
}

// invalidate 丢掉动作之前的实时观测，回到“读取中”；k 为零值表示全部编组。
func (p *panel) invalidate(k panelKey) {
	for key, r := range p.rows {
		if k == (panelKey{}) || key == k {
			r.live, r.gen = nil, r.gen+1
		}
	}
}

// queue 把编组排进后台采集；同一批共用一次 Rex 列举。
func (p *panel) queue(keys ...panelKey) {
	var snapshot runtime.Host
	for _, k := range keys {
		var host runtime.Host
		if k.runtime == "rex" {
			if snapshot == nil {
				snapshot = panelHost("rex", io.Discard)
				if rx, ok := snapshot.(rex.Runtime); ok {
					snapshot = rx.ReadOnlySnapshot()
				}
			}
			host = snapshot
		}
		job := panelJob{key: k, rt: host}
		if r := p.rows[k]; r != nil {
			job.gen = r.gen
		}
		select {
		case p.jobs <- job:
		default: // 队列满时放弃本次刷新，行保持原样
		}
	}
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

// classify 返回分组与一句状态。
func (r *panelRow) classify() (panelGroup, string) {
	switch {
	case r.disk.err != "":
		return groupUnknown, L("状态文件读不出")
	case r.live == nil:
		if r.allRested() {
			return groupRested, L("已收起")
		}
		return groupLoading, L("读取中…")
	case r.live.view == nil:
		return groupUnknown, r.live.err
	case r.live.err != "":
		// 读不全时“全部关闭”也不可信。
		return groupUnknown, r.live.err
	}
	v := r.live.view
	if len(v.Members) > 0 && !slices.ContainsFunc(v.Members, func(m memberView) bool { return !m.gone() }) {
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
		return groupRested, L("已收起")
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
		return fmt.Sprintf(L("%s 在等你"), m)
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

// sortedKeys：按分组，组内最近写过状态的在前。
func (p *panel) sortedKeys() []panelKey {
	keys := make([]panelKey, 0, len(p.rows))
	group := map[panelKey]panelGroup{}
	for k, r := range p.rows {
		g, _ := r.classify()
		group[k] = g
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if group[a] != group[b] {
			return group[a] < group[b]
		}
		if x, y := p.rows[a].disk.mod, p.rows[b].disk.mod; !x.Equal(y) {
			return x.After(y)
		}
		if a.id != b.id {
			return a.id < b.id
		}
		return a.runtime < b.runtime
	})
	return keys
}

func (p *panel) matches(r *panelRow) bool {
	if p.search == "" {
		return true
	}
	return strings.Contains(strings.ToLower(r.disk.project+"\n"+r.disk.title+"\n"+r.key.id), strings.ToLower(p.search))
}

// selectable 是当前画面里可停光标的位置，按显示顺序。
func (p *panel) selectable() []panelSel {
	var out []panelSel
	for _, k := range p.sortedKeys() {
		r := p.rows[k]
		if !p.matches(r) {
			continue
		}
		out = append(out, panelSel{key: k})
		if r.expanded && r.disk.team != nil {
			for _, m := range r.disk.team.members() {
				out = append(out, panelSel{key: k, member: m})
			}
		}
	}
	return out
}

// visible：编组当前是否在画面里（没被搜索过滤掉、也没消失）。
func (p *panel) visible(k panelKey) bool {
	return slices.ContainsFunc(p.selectable(), func(s panelSel) bool { return s.key == k })
}

// ensureSelection 只在选中项已不在画面里时改选第一项；画面里没有编组就清掉选中项。
func (p *panel) ensureSelection() {
	all := p.selectable()
	switch {
	case len(all) == 0:
		p.sel = panelSel{}
	case !slices.Contains(all, p.sel):
		p.sel = all[0]
	}
}

func (p *panel) move(d int) {
	p.ensureSelection()
	all := p.selectable()
	if i := slices.Index(all, p.sel); i >= 0 {
		p.sel = all[max(0, min(len(all)-1, i+d))]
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
	go func() {
		n := &panelAccept{}
		func() {
			defer func() { _ = recover() }()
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

func (p *panel) key(k string) {
	p.dirty = true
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
	// 画面只剩一行提示时，看不见的选中项和确认框都不能动。
	if p.narrow {
		p.quit = k == "q" || k == "esc"
		return
	}
	switch p.mode {
	case modeHelp:
		p.mode = modeList
		return
	case modeSearch:
		switch k {
		case "esc":
			p.mode, p.search = modeList, ""
		case "enter":
			p.mode = modeList
		case "backspace":
			if r := []rune(p.search); len(r) > 0 {
				p.search = string(r[:len(r)-1])
			}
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
		p.mode, p.notice = modeList, nil
		if (k == "y" || k == "Y") && p.visible(p.confirm.key) {
			p.act("a", p.confirm, p.seen)
		} else {
			p.notice = []string{L("已取消。")}
		}
		return
	case modeClient:
		p.pickClient(k)
		return
	}
	p.ensureSelection()
	r := p.rows[p.sel.key]
	switch k {
	case "q", "esc":
		if k == "esc" && p.search != "" {
			p.search = ""
			p.ensureSelection()
			return
		}
		p.quit = true
	case "up":
		p.move(-1)
	case "down":
		p.move(1)
	case "right":
		p.expand(p.sel.key)
	case "left":
		if r != nil {
			r.expanded, r.accept = false, nil
			p.sel.member = ""
		}
	case "/":
		p.mode, p.notice = modeSearch, nil
	case "?":
		p.mode = modeHelp
	case "m":
		p.manage()
	case "enter", "s", "r":
		if r != nil {
			p.act(k, p.sel, r.fingerprint())
		}
	case "a":
		if r != nil {
			p.mode, p.confirm, p.seen = modeConfirm, p.sel, r.fingerprint()
			p.notice = []string{fmt.Sprintf(L("归档编组 %s（%s）？状态归档，不关闭 pane [y/N]"), r.disk.project, r.key.id)}
		}
	}
}

// ---- 主循环 ----

func (p *panel) requestRead() {
	if !p.reading {
		p.reading = true
		p.readReq <- struct{}{}
	}
}

// drainRead 等手头这次读结束：让出终端前调用，避免读键协程吃掉别人的输入。
func (p *panel) drainRead() {
	if p.reading {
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
	_, _ = p.term.out.WriteString(b.String())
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
	p.readReq, p.input = make(chan struct{}, 1), make(chan panelInput, 1)
	defer close(p.readReq)
	go func() {
		buf := make([]byte, 256)
		for range p.readReq {
			n, err := p.term.read(buf)
			p.input <- panelInput{slices.Clone(buf[:n]), err}
		}
	}()
	for !p.quit {
		p.ensureSelection()
		p.draw()
		p.requestRead()
		select {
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
			msg(p)
			p.dirty = true
		case s := <-p.sig:
			if p.term.handle(s) {
				return errExit
			}
			p.dirty = true
		}
	}
	return nil
}

func (a *app) cmdPanel() error {
	a.checkBinaryDrift()
	p := newPanel(a)
	p.term = &panelTerm{in: os.Stdin, out: os.Stdout}
	if a.in == nil {
		a.in = bufio.NewReader(os.Stdin)
	}
	p.reload()
	p.defaultSelection()
	p.startLoaders()
	p.queue(p.sortedKeys()...)
	return p.loop()
}

func restOf(_ store, t *Team, key string) *Rest {
	if r := t.role(key); r != nil {
		return r.Rest
	}
	return nil
}
