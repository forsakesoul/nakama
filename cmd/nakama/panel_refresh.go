package main

// 自动刷新：每 5 秒 stat 一次本地文件，有变化才问宿主；没有事情发生时不起子进程。
// 刷新只读，不触发任何写操作。确认框、输入框、菜单或动作进行中时只收数据，结束后再应用。

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

const (
	panelTick        = 5 * time.Second
	panelAskGap      = 15 * time.Second // 同一组两次询问的最短间隔
	panelBusyEvery   = 30 * time.Second // 正在工作或等你的成员
	panelOtherEvery  = 60 * time.Second // 记录文件看不出动静的引擎
	panelFullEvery   = 15 * time.Minute
	panelHostEvery   = 5 * time.Minute
	panelSnapReuse   = time.Minute // 共用的 Rex 列举用多久
	panelRelistGap   = time.Minute // 查状态失败后两次补列宿主的最短间隔
	panelClientEvery = 5 * time.Minute
	panelSaveEvery   = 30 * time.Second
	panelReturned    = 15 * time.Second // 这么久没动，算用户刚回来
)

// ---- 变化探测 ----

// signature 只做 stat：状态文件和任务台账。
func (p *panel) signature(r *panelRow) string {
	var b strings.Builder
	statMark(&b, p.a.st.sub(r.key.runtime).file(r.key.id))
	if t := r.disk.team; t != nil && taskDirUsable(t) {
		ents, _ := readDir(t.TaskDir)
		for _, e := range ents {
			if e.IsDir() && taskNameRe.MatchString(e.Name()) {
				statMark(&b, filepath.Join(t.TaskDir, e.Name(), ledgerName))
			}
		}
	}
	return b.String()
}

func statMark(b *strings.Builder, path string) {
	if fi, err := os.Stat(path); err == nil {
		fmt.Fprintf(b, "%d.%d;", fi.ModTime().UnixNano(), fi.Size())
	} else {
		b.WriteString("-;")
	}
}

// marks 是 Claude、Codex 成员记录文件的 mtime 与大小。
func (p *panel) marks(r *panelRow) map[string]string {
	t := r.disk.team
	if t == nil {
		return nil
	}
	out := map[string]string{}
	for _, k := range r.liveMembers() {
		id := t.role(k).Identity
		if id == nil || !writesRecord(id.Kind) || id.Session == "" {
			continue
		}
		path := ""
		if m := r.member(k); m != nil {
			// 上次采集实际读的那个文件（会话可能已转入后台作业）。
			path = m.reading.path
		}
		if path == "" {
			path, _, _ = sessionTranscriptIn(p.globs, id.Kind, id.Session)
		}
		if path != "" {
			b := strings.Builder{}
			statMark(&b, path)
			out[k] = path + " " + b.String()
		}
	}
	return out
}

func writesRecord(kind string) bool { return kind == "claude" || kind == "codex" }

func (r *panelRow) member(key string) *memberView {
	if r.live == nil || r.live.view == nil {
		return nil
	}
	for i := range r.live.view.Members {
		if r.live.view.Members[i].Key == key {
			return &r.live.view.Members[i]
		}
	}
	return nil
}

// probe 发现新增、删除和内容变化的编组；只读本地文件，记下要问什么。
func (p *panel) probe() {
	known := 0
	added := false
	for _, name := range runtimeNames {
		for _, id := range p.a.st.sub(name).list() {
			known++
			added = added || p.rows[panelKey{name, id}] == nil
		}
	}
	if added || known != len(p.rows) {
		p.reload()
		p.usageStale = true
	}
	for k, r := range p.rows {
		if sig := p.signature(r); sig != r.sig {
			if r.sig != "" {
				r.disk = loadPanelDisk(p.a.st.sub(k.runtime), k.id)
				p.recount(k)
				p.usageStale, r.want = true, true
			}
			r.sig = sig
		}
		if g, _ := r.classify(); g == groupClosed {
			continue
		}
		marks := p.marks(r)
		for key, mark := range marks {
			if last, ok := r.marks[key]; ok && last != mark {
				if r.touched == nil {
					r.touched = map[string]bool{}
				}
				r.touched[key], p.usageStale = true, true
			}
		}
		r.marks = marks
	}
}

// ---- 询问宿主 ----

// liveMembers 是没有收起的成员。
func (r *panelRow) liveMembers() (keys []string) {
	if r.disk.team == nil {
		return nil
	}
	for _, k := range r.disk.team.members() {
		if r.disk.rest[k] == nil {
			keys = append(keys, k)
		}
	}
	return keys
}

// silent：有成员的动静在记录文件里看不到，只能定期问状态。
func (r *panelRow) silent() bool {
	for _, k := range r.liveMembers() {
		id := r.disk.team.role(k).Identity
		if id == nil || !writesRecord(id.Kind) {
			return true
		}
	}
	return false
}

func (r *panelRow) waiting(key string) bool {
	m := r.member(key)
	return m != nil && (m.Status == "working" || m.Status == "blocked" || m.awaiting)
}

// inquire 按每组的情况决定现在问什么。back 表示用户刚回来：不受最短间隔限制，过期的组也查。
func (p *panel) inquire(now time.Time, back bool) {
	var full []panelKey
	relist := false
	for _, k := range p.sortedKeys() {
		r := p.rows[k]
		// 正在读取的组也要清零：这次再失败时应当从 1 分钟算起。
		if back {
			r.retries = 0
		}
		if r.inflight || r.lightBusy || !back && now.Sub(r.askedAt) < panelAskGap {
			continue
		}
		// 后台补投开始或结束不写记录文件：锁的状态与上次采集不同就重新采一次。
		if r.live != nil && slices.ContainsFunc(r.live.notSent, func(x notSent) bool { return flockHeld(x.path) != x.held }) {
			r.want = true
		}
		// 从没采过、也没有缓存结果的行同样要采。
		if r.want || r.live == nil && r.cached == nil && r.fullAt.IsZero() {
			full = append(full, k)
			continue
		}
		// 读不到的组没有成员可问，按退避重做完整采集；宿主断开时等它回来。
		if r.live != nil && r.live.err != "" {
			if p.lost && k.runtime == p.hostKind {
				relist = true
			} else if back && now.Sub(r.fullAt) >= panelReturned || now.Sub(r.fullAt) >= retryAfter(r.retries) {
				full = append(full, k)
			}
			continue
		}
		g, _ := r.classify()
		if g == groupClosed || r.live == nil && r.cached == nil || k.runtime == "orca" {
			continue
		}
		since := r.fullAt
		if r.lightAt.After(since) {
			since = r.lightAt
		}
		quiet := now.Sub(since)
		silent := r.silent()
		var members []string
		for _, key := range r.liveMembers() {
			if r.touched[key] || r.waiting(key) && quiet >= panelBusyEvery || silent && quiet >= panelOtherEvery || back && quiet >= panelReturned {
				members = append(members, key)
			}
		}
		switch {
		case len(members) > 0:
			p.check(r, members, now)
		case !silent && now.Sub(r.fullAt) >= panelFullEvery:
			full = append(full, k)
		}
	}
	p.queue(full...)
	// 全是读不到的行时没有成员可问，断开期间照样隔一阵补列一次宿主。
	if relist {
		p.relist(now)
	}
}

// relist 补列一次宿主，两次至少隔 panelRelistGap。
func (p *panel) relist(now time.Time) {
	if now.Sub(p.relistAt) >= panelRelistGap {
		p.relistAt = now
		p.checkHosts(now, 0)
	}
}

// check 只问几个成员的状态；与上次不同才做完整采集。
func (p *panel) check(r *panelRow, keys []string, now time.Time) {
	if r.disk.team == nil {
		return
	}
	var host runtime.Host
	if r.key.runtime == "rex" {
		host = p.snapshot()
	} else {
		host = panelHost(r.key.runtime, io.Discard)
	}
	address := map[string]string{}
	seen := map[string]string{}
	for _, key := range keys {
		role := r.disk.team.role(key)
		if r.key.runtime == "rex" {
			address[key] = string(role.Pane)
		} else {
			address[key] = role.Name
		}
		if last, ok := r.states[key]; ok {
			seen[key] = last
		} else if m := r.member(key); m != nil && m.Binding == "bound" {
			seen[key] = m.Status
		}
	}
	r.lightAt, r.askedAt, r.lightBusy, r.touched = now, now, true, nil
	live := r.live
	a := p.a
	go func() {
		defer a.recordPanic("states")
		states := readStates(a, host, address)
		p.results <- func(p *panel) {
			r.lightBusy = false
			if p.rows[r.key] != r {
				return
			}
			// 有成员问不到：宿主可能断了或 pane 没了，马上列一次；断开期间不反复列。
			if len(states) < len(address) && !p.frozen() {
				p.relist(panelNow())
			}
			// 期间画面换过一份实时结果：这次问到的可能比它旧，记下会让之后的变化比不出来。
			if r.live != live {
				return
			}
			changed := false
			if r.states == nil {
				r.states = map[string]string{}
			}
			for key, state := range states {
				if last, ok := seen[key]; ok && last != state {
					changed = true
				}
				r.states[key] = state
			}
			if len(states) > 0 {
				p.updated = panelNow()
			}
			switch {
			case !changed:
			case p.frozen():
				r.want, p.skipped = true, true
			default:
				p.queue(r.key)
			}
		}
	}()
}

// readStates 读不到的成员不放进结果。
func readStates(a *app, host runtime.Host, address map[string]string) (out map[string]string) {
	out = map[string]string{}
	defer func() {
		if recover() != nil {
			a.logPanic("states")
		}
	}()
	deadline := time.Now().Add(panelDeadline)
	switch h := host.(type) {
	case rex.Runtime:
		h = h.WithDeadline(deadline)
		for key, pane := range address {
			if state, ok := h.ProgramState(pane); ok {
				out[key] = state
			}
		}
	default:
		if h, ok := host.(herdr.Runtime); ok {
			host = h.WithDeadline(deadline)
		}
		for key, name := range address {
			if o, ok := host.Agent(name); ok {
				out[key] = o.Status
			}
		}
	}
	return out
}

// ---- 宿主列表 ----

type panelHostView struct {
	ok         bool
	panes      map[string]bool
	labels     map[string]string // block → Rex session 名
	clients    bool              // 这次查到了客户端列表
	client     string            // 发起查询时的目标客户端
	clientName string
}

// checkHosts 列一次宿主：判断是否断开、发现 pane 增减、取会话名与跳转目标名。Rex 上与同时段的采集共用这次列举。
func (p *panel) checkHosts(now time.Time, every time.Duration) {
	if p.hostBusy || now.Sub(p.hostAt) < every {
		return
	}
	kinds := map[string]bool{}
	for k := range p.rows {
		if k.runtime != "orca" {
			kinds[k.runtime] = true
		}
	}
	if len(kinds) == 0 {
		return
	}
	p.hostAt, p.hostBusy = now, true
	hosts := map[string]runtime.Host{}
	for kind := range kinds {
		if kind == "rex" {
			p.snap = nil
			hosts[kind] = p.snapshot()
		} else {
			hosts[kind] = panelHost(kind, io.Discard)
		}
	}
	client := p.client
	wantClient := p.clientName == "" || now.Sub(p.clientAt) >= panelClientEvery
	if wantClient {
		p.clientAt = now
	}
	a := p.a
	go func() {
		defer a.recordPanic("hosts")
		views := map[string]panelHostView{}
		for kind, host := range hosts {
			views[kind] = readHostView(a, host, client, wantClient)
		}
		p.results <- func(p *panel) {
			p.hostBusy = false
			p.refreshed("hosts", func(p *panel) { p.applyHosts(views, now) })
		}
	}()
}

func readHostView(a *app, host runtime.Host, client string, wantClient bool) (v panelHostView) {
	defer func() {
		if recover() != nil {
			a.logPanic("hosts")
			v = panelHostView{}
		}
	}()
	deadline := time.Now().Add(panelDeadline)
	switch h := host.(type) {
	case rex.Runtime:
		h = h.WithDeadline(deadline)
		blocks, ok := h.Blocks()
		if !ok {
			return v
		}
		v.ok, v.labels, v.panes = true, map[string]string{}, map[string]bool{}
		for id, b := range blocks {
			v.panes[id] = true
			v.labels[id] = b.SessionLabel
		}
		if !wantClient {
			return v
		}
		all, ok := h.Clients()
		v.clients, v.client = ok, client
		apps := slices.DeleteFunc(all, func(c rex.Client) bool { return c.Kind != "app" || !c.Connected })
		for _, c := range apps {
			if c.ID == client || client == "" && len(apps) == 1 && c.Transport == "unix" {
				v.clientName = clientName(c)
			}
		}
	case interface{ Panes() ([]string, bool) }:
		if hr, ok := h.(herdr.Runtime); ok {
			h = hr.WithDeadline(deadline)
		}
		ids, ok := h.Panes()
		v.ok, v.panes = ok, map[string]bool{}
		for _, id := range ids {
			v.panes[id] = true
		}
	}
	return v
}

func clientName(c rex.Client) string {
	if s := clean(c.Label); s != "" {
		return s
	}
	return c.ID
}

func (p *panel) applyHosts(views map[string]panelHostView, at time.Time) {
	for kind, v := range views {
		if !v.ok {
			if kind == p.hostKind {
				if !p.lost {
					p.a.logFail("host_lost", "")
				}
				p.lost = true
			}
			if kind == "rex" {
				p.snap = nil
			}
			continue
		}
		back := false
		if kind == p.hostKind {
			back, p.lost, p.seenAt = p.lost, false, at
			if back {
				p.a.logEvent("host_back", "")
			}
		}
		p.updated = at
		if kind == "rex" {
			p.sessions = v.labels
			// 查询在途时用户可能换了目标，旧结果里的名称不再算数。
			if v.clients && v.client == p.client {
				p.clientName = v.clientName
			}
		}
		last := p.hostPanes[kind]
		for k, r := range p.rows {
			if k.runtime != kind || r.disk.team == nil {
				continue
			}
			changed, present := false, false
			for _, key := range r.disk.team.members() {
				pane := string(r.disk.team.role(key).Pane)
				present = present || v.panes[pane]
				changed = changed || last != nil && last[pane] != v.panes[pane]
			}
			g, _ := r.classify()
			switch {
			case changed || back && g != groupClosed:
				r.want = true
			case r.live == nil && r.cached != nil && g == groupClosed:
				// 缓存里已关闭的组只看宿主列表：pane 又在了才去采。
				r.want, r.confirmed = present, !present
			}
		}
		p.hostPanes[kind] = v.panes
	}
}

// ---- 节拍 ----

// frozen：这时行的顺序、可见范围和内容都不能变。
func (p *panel) frozen() bool { return p.busy || p.mode != modeList && p.mode != modeHelp }

// panelLater 是冻结期间存下的一条结果；同一来源只留最新的。
type panelLater struct {
	from string
	msg  panelMsg
}

// refreshed 应用一条刷新结果，冻结期间先存着。
func (p *panel) refreshed(from string, msg panelMsg) {
	if !p.frozen() {
		msg(p)
		return
	}
	for i := range p.deferred {
		if p.deferred[i].from == from {
			p.deferred[i].msg = msg
			return
		}
	}
	p.deferred = append(p.deferred, panelLater{from, msg})
}

// flush 在解除冻结后应用存下的结果，并补上跳过的那次刷新。
func (p *panel) flush() {
	if p.frozen() {
		return
	}
	if pending := p.deferred; len(pending) > 0 {
		p.deferred = nil
		for _, x := range pending {
			x.msg(p)
		}
		p.ensureSelection()
		p.dirty = true
	}
	if p.skipped {
		p.skipped = false
		p.tick(panelNow())
		for k, r := range p.rows {
			if r.again && !r.inflight {
				r.again = false
				p.queue(k)
			}
		}
	}
}

func (p *panel) tick(now time.Time) {
	p.cost.tick(p.a, now)
	p.followSource()
	p.dirty = true
	// 确认框可能开一整晚：冻结时不发起新的采集、宿主检查和用量计算。
	if p.frozen() {
		p.skipped = true
		return
	}
	p.probe()
	// 宿主列表先发起，同一节拍的采集共用它。
	p.checkHosts(now, panelHostEvery)
	p.inquire(now, false)
	p.requestUsage(now, panelUsageEvery)
	if now.Sub(p.savedAt) >= panelSaveEvery {
		p.saveCache()
		p.savedAt = now
	}
}

// refreshNow 在用户回来时立刻探测并补查过期的内容；不动光标。
func (p *panel) refreshNow() {
	if p.frozen() {
		p.skipped = true
		return
	}
	now := panelNow()
	p.probe()
	p.checkHosts(now, panelReturned)
	p.inquire(now, true)
	p.usageFails = 0
	if now.Sub(p.usageAt) >= panelReturned {
		p.usageStale = true
	}
	p.requestUsage(now, panelReturned)
	p.dirty = true
}

// followSource：最近一次经入口进来的客户端与按 c 选的，以后发生的为准。
func (p *panel) followSource() {
	if p.dir == "" {
		return
	}
	var s residentSource
	if p.dir.read("source.json", &s) != nil || s.At <= p.sourceAt {
		return
	}
	p.sourceAt = s.At
	if s.Client != "" && s.Client != p.client {
		p.client, p.clientName, p.hostAt = s.Client, "", time.Time{}
	}
	p.refreshNow()
}

// start 是打开面板时的首批采集：先查上次在工作或等你的，再查其他存活的；上次已关闭的只看宿主列表。
func (p *panel) start() {
	var first, rest []panelKey
	for _, k := range p.sortedKeys() {
		r := p.rows[k]
		r.sig = p.signature(r)
		g := groupLoading
		if r.cached != nil {
			g = r.cached.Group
		}
		switch {
		case g == groupBusy || g == groupNeedYou:
			first = append(first, k)
		case g != groupClosed || k.runtime == "orca":
			rest = append(rest, k)
		}
	}
	p.checkHosts(panelNow(), 0)
	p.queue(append(first, rest...)...)
	p.usageHeld = true
}

// ---- 上次结果的缓存 ----

const panelCacheVersion = 1

type panelCached struct {
	Group   panelGroup `json:"group"`
	Text    string     `json:"text"`
	Running int        `json:"running"`
	Chips   []struct {
		Key  string `json:"key"`
		Mark string `json:"mark"`
		Code string `json:"code"`
	} `json:"chips"`
}

type panelCache struct {
	Version int                     `json:"version"`
	Lang    string                  `json:"lang"`
	Rows    map[string]*panelCached `json:"rows"`
}

func (p *panel) cachePath() string { return filepath.Join(p.a.st.base().dir, "panel", "cache.json") }

// loadCache 只用于显示；动作仍先实时复核。损坏或版本不符就当没有。
func (p *panel) loadCache() {
	b, err := os.ReadFile(p.cachePath())
	if err != nil {
		return
	}
	var c panelCache
	if json.Unmarshal(b, &c) != nil || c.Version != panelCacheVersion || c.Lang != lang() {
		return
	}
	for k, r := range p.rows {
		if x := c.Rows[k.runtime+"/"+k.id]; x != nil && x.Group >= groupNeedYou && x.Group < groupLoading {
			r.cached = x
		}
	}
}

func (p *panel) saveCache() {
	c := panelCache{Version: panelCacheVersion, Lang: lang(), Rows: map[string]*panelCached{}}
	for k, r := range p.rows {
		x := r.cached
		if r.live != nil {
			g, text := r.classify()
			x = &panelCached{Group: g, Text: text, Running: r.running()}
			for _, chip := range r.chips() {
				x.Chips = append(x.Chips, struct {
					Key  string `json:"key"`
					Mark string `json:"mark"`
					Code string `json:"code"`
				}{chip.key, chip.mark, chip.code})
			}
		}
		if x != nil {
			c.Rows[k.runtime+"/"+k.id] = x
		}
	}
	b, err := json.Marshal(c)
	if err != nil || string(b) == p.saved || mkdirSecure(filepath.Dir(p.cachePath())) != nil {
		return
	}
	if writeAtomic(p.cachePath(), b) == nil {
		p.saved = string(b)
	}
}

// showingCache 报告画面上是否还有没核过的缓存行。
func (p *panel) showingCache() bool {
	for _, r := range p.rows {
		if r.live == nil && r.cached != nil && !r.confirmed {
			return true
		}
	}
	return false
}
