package main

// Rex 上状态由事件推送（rex.Feed）：同一身份的普通变化直接改显示，其余只复查那一个成员。
// 订阅断开时退回定时查询；每 15 分钟对账一次身份与绑定。

import (
	"io"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

const (
	panelFeedDown   = time.Minute      // 订阅断开时同一组两次询问的最短间隔
	panelFeedWait   = 5 * time.Second  // 订阅最多等这么久，再按没有订阅处理
	panelRecordsMax = 64               // 一个成员最多留这么多条状态记录
	panelRecheckGap = 5 * time.Second  // 限频复查同一成员的最短间隔
	panelDeriveGap  = 30 * time.Second // 记录文件一直在写时，多久重读一次
	panelAwaitEvery = 2 * time.Minute  // 等授权的成员复读屏幕
	panelBaselines  = 2                // 同时重建基线的组数
	panelLocalGap   = time.Second      // 同一组两次本地重算的最短间隔
	panelLocalAge   = time.Minute      // 停滞可能到点的组多久重算一次
	panelLocalSlow  = 5 * time.Minute  // 其余组的兜底重算
)

// watchFeed 把在册成员与锚点的 pane 交给订阅；别的 block 的事件直接丢。
func (p *panel) watchFeed() {
	if p.feed == nil {
		return
	}
	var panes []string
	for k, r := range p.rows {
		if k.runtime == "rex" && r.disk.team != nil {
			panes = append(panes, recordedPanes(r.disk.team)...)
		}
	}
	p.feed.Watch(panes)
}

// eachMember 找出记录着这个 pane 的 Rex 成员；key 为空表示它是锚点。
func (p *panel) eachMember(block string, f func(r *panelRow, key string)) {
	for k, r := range p.rows {
		if k.runtime != "rex" || r.disk.team == nil {
			continue
		}
		found := false
		for _, key := range r.disk.team.members() {
			if string(r.disk.team.role(key).Pane) == block {
				found = true
				f(r, key)
			}
		}
		if !found && r.disk.team.Anchor.PaneID == block {
			f(r, "")
		}
	}
}

// drainFeed 应用积压的事件。冻结时不取：它们留在订阅里继续合并。
func (p *panel) drainFeed() {
	if p.feed == nil || p.frozen() {
		return
	}
	b := p.feed.Drain()
	if b.Stale {
		p.a.logEvent("feed_stale", "")
	}
	p.feedUp, p.feedTried = b.Up, b.Tried
	for _, c := range b.Changes {
		p.eachMember(c.Block, func(r *panelRow, key string) { p.applyChange(r, key, c) })
	}
	for _, block := range b.Layout {
		p.eachMember(block, func(r *panelRow, key string) {
			if key == "" {
				r.wantFull("layout")
			} else {
				p.recheckMember(r, key)
			}
		})
	}
	for _, session := range b.Sessions {
		if p.layoutDirty == nil {
			p.layoutDirty = map[string]bool{}
		}
		p.layoutDirty[session] = true
	}
	p.namesDirty = p.namesDirty || b.Structure
	p.layoutAll = p.layoutAll || b.Relayout
	p.relistWant = p.relistWant || b.Relist
	// 订阅生效、重连或丢过事件：中间发生的事只能整份重读，在途的成员读取一并作废。
	if b.Reconcile {
		p.needBaseline = true
	}
	rebuild := b.Up && (p.needBaseline || b.Gen != p.feedGen)
	gen := b.Gen
	if rebuild {
		if p.needBaseline {
			gen = 0 // 丢过事件时本代次读到的也不可信
		}
		p.feedGen, p.needBaseline = b.Gen, false
		for k, r := range p.rows {
			if k.runtime == "rex" {
				r.bumpRow(r.disk.team)
			}
		}
		p.layoutAll, p.relistWant = true, true
	}
	// 增删移动只能从宿主列表看出标签和 pane 有无；正在查或限频时留着标记。
	if p.relistWant {
		p.checkHosts(panelNow(), panelTick, "rex")
	}
	if rebuild {
		p.markBaseline(gen)
		var waiting []panelKey
		for _, k := range p.sortedKeys() {
			if r := p.rows[k]; k.runtime == "rex" && r.want {
				waiting = append(waiting, k)
			}
		}
		p.queue(waiting...)
		p.baselines()
	}
}

// feedPending 报告订阅还在建立：没生效，也没有失败过。
func (p *panel) feedPending() bool {
	if p.feed == nil || p.feedUp || p.feedTried {
		return false
	}
	if p.feedSince.IsZero() {
		p.feedSince = panelNow()
	}
	return panelNow().Sub(p.feedSince) < panelFeedWait
}

// markBaseline 记下要重建基线的组；本代次订阅下读到的不用重读。
func (p *panel) markBaseline(gen int) {
	for k, r := range p.rows {
		if k.runtime != "rex" || r.disk.team == nil {
			continue
		}
		if g, _ := r.classify(); g == groupClosed {
			continue
		}
		if gen > 0 && !r.inflight && r.live != nil && r.live.feedGen == gen {
			continue
		}
		r.baseline, r.baselineAt = true, time.Time{}
	}
}

// baselines 逐组整份重读记录、绑定与屏幕，同时最多 panelBaselines 组。
func (p *panel) baselines() {
	if p.feed == nil || !p.feedUp || p.frozen() {
		return
	}
	busy := 0
	for _, r := range p.rows {
		if r.baselining {
			busy++
		}
	}
	for _, k := range p.sortedKeys() {
		r := p.rows[k]
		if busy >= panelBaselines {
			return
		}
		if !r.baseline || r.baselining || r.inflight || panelNow().Before(r.baselineAt) {
			continue
		}
		r.why, r.want = "baseline", true
		p.queue(k)
		if r.inflight {
			r.baseline, r.baselining = false, true
			busy++
		}
	}
}

func (r *panelRow) bump(key string) {
	if r.ver == nil {
		r.ver = map[string]uint64{}
	}
	r.ver[key]++
}

// readMark 是发起一次读取之前记下的成员版本与订阅位置。
type readMark struct {
	ver map[string]uint64
	gen int
	seq uint64
	// read 是宿主读取的序号，本地重算为 0；failed 的读取不挡更早发起、后返回的成功结果。
	read   uint64
	failed bool
}

func (p *panel) markRead(r *panelRow) readMark {
	at := p.markLocal(r)
	p.reads++
	at.read = p.reads
	return at
}

// markLocal 是本地重算的记号：它不问宿主，不占读取序号。
func (p *panel) markLocal(r *panelRow) readMark {
	at := readMark{ver: maps.Clone(r.ver)}
	if p.feed != nil {
		at.gen, at.seq = p.feed.Gen(), p.feed.Seq()
	}
	return at
}

// current 报告按 at 读到的成员现在还能不能装：离册、版本变了、订阅换代或读取期间来过事件都不能。
func (p *panel) current(r *panelRow, key string, at readMark) bool {
	if r.disk.team == nil {
		return false
	}
	role := r.disk.team.role(key)
	if role == nil || r.ver[key] != at.ver[key] {
		return false
	}
	return p.feed == nil || r.key.runtime != "rex" || p.feed.Gen() == at.gen && !p.feed.TouchedSince(string(role.Pane), at.seq)
}

// install 是读到的成员装入画面的唯一入口：整组采集、单成员复查和本地重算都经它。live 是要装上的结果，
// 其中的成员按名册重排：got 里仍然有效、且不早于已装入那次读取的用新值，其余沿用现有的；返回需要重读的
// 成员。被更新的读取挡下的不用重读。
func (p *panel) install(r *panelRow, at readMark, live *panelLive, got []memberView, records map[string][]rex.Record) (stale []string) {
	if r.disk.team == nil || live.view == nil {
		return nil
	}
	members, recs := []memberView{}, maps.Clone(records)
	for _, key := range r.disk.team.members() {
		i := slices.IndexFunc(got, func(m memberView) bool { return m.Key == key })
		old := r.member(key)
		if i >= 0 {
			switch {
			case !p.current(r, key, at):
				stale = append(stale, key)
			case at.read != 0 && at.read < r.loaded[key]:
				r.localDirty = true
			default:
				if at.read != 0 {
					if !at.failed {
						if at.read > r.retried[key] {
							delete(r.retried, key)
						}
						r.markLoaded(key, at.read)
					}
					if _, has := recs[key]; has && !r.capRecords(recs, key) {
						delete(r.overflow, key)
					}
				}
				members = append(members, got[i])
				continue
			}
		}
		switch {
		case old != nil && r.live.err == "" && deref(old.Pane) == string(r.disk.team.role(key).Pane):
			members = append(members, *old)
			if recs != nil {
				recs[key] = r.live.records[key]
			}
		case i >= 0:
			m := got[i]
			m.unproven, m.awaiting, m.maybe = true, false, false
			members = append(members, m)
			delete(recs, key)
		}
	}
	view := *live.view
	view.Members = members
	live.view, live.records = &view, recs
	return stale
}

// markLoaded 记下装入了哪一次读取。
func (r *panelRow) markLoaded(key string, read uint64) {
	if r.loaded == nil {
		r.loaded = map[string]uint64{}
	}
	r.loaded[key] = read
}

// capRecords 是记录进缓存前的唯一上限判断：超过的成员不缓存记录，之后它的事件转成单成员复查。
func (r *panelRow) capRecords(records map[string][]rex.Record, key string) bool {
	if len(records[key]) <= panelRecordsMax {
		return false
	}
	delete(records, key)
	if r.overflow == nil {
		r.overflow = map[string]bool{}
	}
	r.overflow[key] = true
	return true
}

// recheckLater 把单成员复查记下，等它离上一次够久再发起。
func (p *panel) recheckLater(r *panelRow, key string) {
	r.recheck[key] = true
	p.wakeAt(r.checkedAt[key].Add(panelRecheckGap))
}

func (p *panel) wakeAt(due time.Time) {
	if p.localDue.IsZero() || due.Before(p.localDue) {
		p.localDue = due
	}
}

// rechecksDue 发起到期的复查，同一成员两次至少隔 panelRecheckGap。
func (p *panel) rechecksDue(now time.Time) {
	for _, r := range p.rows {
		for key := range r.recheck {
			if r.checking[key] {
				continue
			}
			if due := r.checkedAt[key].Add(panelRecheckGap); now.Before(due) {
				p.wakeAt(due)
				continue
			}
			delete(r.recheck, key)
			p.recheckMember(r, key)
		}
	}
}

// bumpRow 让这一组在途的成员读取全部作废。
func (r *panelRow) bumpRow(team *Team) {
	if team != nil {
		for _, key := range team.members() {
			r.bump(key)
		}
	}
}

// applyChange 按一条记录的变化更新一个成员。
func (p *panel) applyChange(r *panelRow, key string, c rex.Change) {
	r.bump(key)
	m := r.member(key)
	if m == nil || r.live.records == nil {
		// 还没有基线：在读的采集会发现读取期间来过事件。
		if !r.inflight {
			r.wantFull("event")
		}
		return
	}
	// 记录超限的成员没有可增量更新的缓存：旧的审批结论先清，合并复查。
	overflowed := func() {
		if m.awaiting || m.maybe {
			p.setMember(r, key, func(m *memberView) { m.awaiting, m.maybe = false, false })
		}
		p.recheckMember(r, key)
	}
	if r.overflow[key] {
		overflowed()
		return
	}
	old := r.live.records[key]
	next := slices.DeleteFunc(slices.Clone(old), func(x rex.Record) bool { return x.ID == c.Record.ID })
	if !c.Removed {
		next = append(next, c.Record)
	}
	before, had := rex.Effective(old)
	after, has := rex.Effective(next)
	records := maps.Clone(r.live.records)
	records[key] = next
	if r.capRecords(records, key) {
		live := *r.live
		live.records = records
		r.live = &live
		overflowed()
		return
	}
	live := *r.live
	live.records = records
	r.live = &live
	if m.Rest != nil || m.gone() {
		return
	}
	// 记录没了不等于空闲，也不等于 pane 关了；pid 或 app 变了可能换了会话。都要复查这一个成员。
	if !has || m.Binding != "bound" || m.Stale || !had || after.PID == 0 || after.PID != before.PID || after.App != before.App || after.Kind() != m.observed.Kind {
		if m.Binding == "bound" {
			p.setMember(r, key, func(m *memberView) { m.unproven, m.awaiting, m.maybe = true, false, false })
		}
		p.recheckMember(r, key)
		return
	}
	status := after.Status()
	if status == m.Status {
		// blocked 期间审批记录变了：合并复读，读失败再清标记。
		if status == "blocked" && !slices.Equal(old, next) {
			p.recheckMember(r, key)
		}
		return
	}
	// blocked 不等于在等授权：进出都要读一次屏，确认之前不沿用旧结论。
	confirm := status == "blocked" || m.Status == "blocked" || m.awaiting || m.maybe
	// 状态变了，上次算的停滞结论随之作废。
	p.setMember(r, key, func(m *memberView) {
		m.Status, m.awaiting, m.maybe, m.wait, m.Stalled = status, false, false, waitUnknown, nil
	})
	if confirm {
		p.recheckMember(r, key)
	}
}

// setMember 改一个成员，待办随后在后台重算。
func (p *panel) setMember(r *panelRow, key string, change func(*memberView)) {
	if p.mutate(r, key, change) {
		p.updated = panelNow()
		p.requestLocal(r)
	}
}

func (p *panel) mutate(r *panelRow, key string, change func(*memberView)) bool {
	if r.live == nil || r.live.view == nil {
		return false
	}
	view := *r.live.view
	view.Members = slices.Clone(view.Members)
	for i := range view.Members {
		if view.Members[i].Key == key {
			change(&view.Members[i])
		}
	}
	live := *r.live
	live.view = &view
	r.live, p.dirty = &live, true
	r.observed++
	return true
}

// recheckMember 只复查一个成员：绑定、状态记录和屏幕。同一成员同时只有一次，期间又来事件就再查一次。
func (p *panel) recheckMember(r *panelRow, key string) {
	if r.live == nil || r.live.view == nil || r.disk.team == nil || r.disk.team.role(key) == nil {
		return
	}
	if r.checking[key] {
		r.checkAgain[key] = true
		return
	}
	if r.checking == nil {
		r.checking, r.checkAgain, r.checkedAt = map[string]bool{}, map[string]bool{}, map[string]time.Time{}
		r.recheck, r.retried = map[string]bool{}, map[string]uint64{}
	}
	// 记录超限的成员每条事件都要复查：在这个唯一入口限频。
	if r.overflow[key] && panelNow().Before(r.checkedAt[key].Add(panelRecheckGap)) {
		p.recheckLater(r, key)
		return
	}
	r.checking[key], r.checkedAt[key] = true, panelNow()
	delete(r.recheck, key)
	p.count("member")
	c := p.child("rex", io.Discard)
	c.globs, c.callerH, c.callerDone = p.globs.at(panelNow()), p.own, true
	gen, a, id, pane := r.gen, p.a, r.key.id, string(r.disk.team.role(key).Pane)
	at := p.markRead(r)
	go func() {
		defer a.recordPanic("member")
		var mv memberView
		var recs []rex.Record
		ok := false
		if rx, isRex := c.rt.(rex.Runtime); isRex {
			rx = rx.WithDeadline(time.Now().Add(panelDeadline)).Memoized()
			rx.Prime([]string{pane})
			c.rt = rx
			if t, err := c.st.load(id); err == nil && t.role(key) != nil {
				mv = c.collectMember(t, key, statusOpts{screens: true})
				recs, ok = rx.ProgramRecords(pane)
				ok = (ok || mv.gone()) && !rx.Expired()
			}
		}
		p.results <- func(p *panel) {
			if p.rows[r.key] != r {
				return
			}
			asked := r.checkAgain[key]
			delete(r.checking, key)
			delete(r.checkAgain, key)
			p.refreshed("member/"+id+"/"+key, func(p *panel) {
				if r.gen != gen || r.live == nil {
					return
				}
				// 装入的这一刻再比：冻结期间存下的结果可能已经过时。
				old := r.member(key)
				if asked || !p.current(r, key, at) {
					p.recheckMember(r, key)
					return
				}
				if old == nil {
					return
				}
				live, got := *r.live, *old
				if ok {
					mv.longTask, mv.AutoCompact = got.longTask, got.AutoCompact
					got = mv
					if live.records != nil {
						live.records = maps.Clone(live.records)
						live.records[key] = recs
					}
				} else { // 读不到：不沿用旧结论
					got.Status, got.awaiting, got.maybe, got.unproven = "unknown", false, false, false
					at.failed = true
					if r.retried[key] == 0 { // 连续失败只补查一次，之后等下一个事件或定时核对
						r.retried[key] = at.read
						p.recheckLater(r, key)
					}
				}
				p.install(r, at, &live, []memberView{got}, live.records)
				r.live, p.dirty, p.updated = &live, true, panelNow()
				r.observed++
				p.requestLocal(r)
			})
		}
	}()
}

// reconcileDue 每次对一个到期的组。首次按序号错开，免得各组挤在同一分钟问宿主。
func (p *panel) reconcileDue(now time.Time) {
	if p.reconciling {
		return
	}
	var rows []*panelRow
	for _, k := range p.sortedKeys() {
		if r := p.rows[k]; k.runtime == "rex" && r.live != nil && r.live.view != nil && r.disk.team != nil {
			rows = append(rows, r)
		}
	}
	for i, r := range rows {
		if r.reconciledAt.IsZero() {
			r.reconciledAt = now.Add(-panelFullEvery * time.Duration(i) / time.Duration(len(rows)))
		}
	}
	for _, r := range rows {
		if now.Sub(r.reconciledAt) >= panelFullEvery {
			p.reconcile(r, now)
			if p.reconciling {
				return
			}
		}
	}
}

// reconcile 批量定位后逐个问在场成员，与已核实的身份不一致的单独复查。同一进程里静默换会话只能靠它发现。
func (p *panel) reconcile(r *panelRow, now time.Time) {
	r.reconciledAt = now
	type target struct {
		r         *panelRow
		live      *panelLive
		key, pane string
		capped    bool
	}
	var targets []target
	var panes []string
	for _, key := range r.liveMembers() {
		if m := r.member(key); m != nil && !m.gone() {
			pane := string(r.disk.team.role(key).Pane)
			targets, panes = append(targets, target{r: r, live: r.live, key: key, pane: pane, capped: r.overflow[key]}), append(panes, pane)
		}
	}
	p.pruneCaches()
	if len(targets) == 0 {
		return
	}
	p.reconciling = true
	p.count("reconcile")
	host, a := p.host("rex", io.Discard), p.a
	go func() {
		defer a.recordPanic("reconcile")
		changed := []target{}
		if rx, ok := host.(rex.Runtime); ok {
			rx = rx.WithDeadline(time.Now().Add(panelDeadline)).Memoized()
			rx.Prime(panes)
			for _, t := range targets {
				m := t.r.memberIn(t.live, t.key)
				got, found := rx.Agent(t.pane)
				seen := m.observed
				recs, ok := rx.ProgramRecords(t.pane)
				if found != (seen.PaneID != "") || found && (got.TerminalID != seen.TerminalID || got.Kind != seen.Kind ||
					got.Session != seen.Session || got.Status != m.Status || got.Status == "blocked") ||
					ok && !t.capped && t.live.records != nil && !sameRecords(recs, t.live.records[t.key]) {
					changed = append(changed, t)
				}
			}
		}
		p.results <- func(p *panel) {
			p.reconciling = false
			for _, t := range changed {
				if p.rows[t.r.key] != t.r {
					continue
				}
				p.recheckMember(t.r, t.key)
			}
		}
	}()
}

// sameRecords 比较两份记录里判定状态与身份的字段，不看更新时间和顺序。
func sameRecords(a, b []rex.Record) bool {
	keys := func(in []rex.Record) []string {
		out := make([]string, len(in))
		for i, x := range in {
			out[i] = x.ID + "\x00" + x.State + "\x00" + x.App + "\x00" + strconv.Itoa(x.PID)
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(keys(a), keys(b))
}

// pruneCaches 只留在册成员还在读的记录文件。
func (p *panel) pruneCaches() {
	paths := map[string]bool{}
	for _, r := range p.rows {
		if r.live != nil && r.live.view != nil {
			for _, m := range r.live.view.Members {
				paths[m.reading.path] = true
				for _, old := range pastRecords(r.live.view.team, m.Key, p.globs) {
					paths[old] = true
				}
			}
		}
	}
	ctxParsed.retain(paths)
	recordParsed.retain(paths)
}

// memberIn 在某一份采集结果里找成员；只读，可在后台调用。
func (r *panelRow) memberIn(live *panelLive, key string) memberView {
	for _, m := range live.view.Members {
		if m.Key == key {
			return m
		}
	}
	return memberView{}
}
