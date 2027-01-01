package main

// 同一编组并行做几个任务时，成员的一段用量只计入一个任务。

import (
	"cmp"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// reportAttribution 只在有别的任务与本任务时段重叠时出现。
type reportAttribution struct {
	SplitWith         []string `json:"split_with,omitempty"`
	UnsplitWith       []string `json:"unsplit_with,omitempty"`
	HistoryUnreadable bool     `json:"history_unreadable,omitempty"`
}

// historyOwnership 是小结行的归属标记；有它说明这一行是按归属规则算的。只含成员键、任务名与时间。
type historyOwnership struct {
	// Involved 是本任务里发过或收到过消息的成员。
	Involved []string `json:"involved"`
	// Segments 只列没有整段归本任务的成员：实际计入的 [起,止)。
	Segments map[string][][2]string `json:"segments,omitempty"`
	Unsplit  []string               `json:"unsplit,omitempty"`
	// Open 是清理时仍有已送达未结请求的收件成员，值为它在本任务里最后一次收发的时间。
	Open          map[string]string `json:"open,omitempty"`
	HistoryUnread bool              `json:"history_unreadable,omitempty"`
}

// splits：本行算用量时已经把任务 other 的部分分出去了。
func (o *historyOwnership) splits(other string) bool {
	return o != nil && !o.HistoryUnread && !slices.Contains(o.Unsplit, other)
}

type attributionTask struct {
	name   string
	span   timeRange
	rows   []message
	events map[string][]time.Time // 成员发出（首次登记）与收到（送达）的时间，升序
	open   map[string]bool        // 有已送达、未结清请求的成员：本任务对它的时段延到现在
	// limit 是其他成员的上限：台账末行之后最早开始的那个任务的起点，没有则同 until。
	limit time.Time
	// until 是用量读取的上限：任务有未结请求时为现在（含当秒），否则同 span.to。
	// span 仍只由台账决定，时段、对话窗口与历史指纹都用它。
	until time.Time
	// running：台账里有未结请求；写历史与坏行截断后也保留。
	running bool
}

// reach 是成员 key 在本任务里用量算到哪一刻。
func (x *attributionTask) reach(key string) time.Time {
	if x.open[key] {
		return x.until
	}
	return x.limit
}

// capAt 按同组全部任务的起点定其他成员的上限。起点不只取重叠的，从哪个任务看结论才一样。
func (x *attributionTask) capAt(starts []time.Time) {
	x.limit = x.until
	for _, s := range starts {
		if !s.Before(x.span.to) && s.Before(x.limit) {
			x.limit = s
		}
	}
}

// cut 让任务只算到台账末行。
func (x *attributionTask) cut() { x.until, x.limit = x.span.to, x.span.to }

// firm：t 在台账时段内，或成员还欠本任务回报。否则只是延出去的时间。
func (x *attributionTask) firm(key string, t time.Time) bool {
	return t.Before(x.span.to) || x.open[key]
}

// yields：有已结清任务的时段含 t 时，延出去的时间让给台账覆盖它的任务，已结清任务的数字才不变。
// 都在进行时只按最近一次收发判定，数字不会先退后涨。
func (x *attribution) yields(key string, t time.Time) bool {
	return slices.ContainsFunc(append([]*attributionTask{x.me}, x.others...), func(o *attributionTask) bool {
		return !o.running && o.contains(key, t)
	})
}

func (x *attributionTask) contains(key string, t time.Time) bool {
	return !t.Before(x.span.from) && t.Before(x.reach(key))
}

func (x *attributionTask) overlaps(w timeRange) bool {
	return x.span.from.Before(w.to) && x.until.After(w.from)
}

// cleanedTask 是已清理任务留下的归属记录。
type cleanedTask struct {
	name     string
	span     timeRange
	involved []string
	segments map[string][][2]string
	open     map[string]string
	cleaned  time.Time
}

// holds：任务带着未结请求被强制清理时，收件人之后的用量仍是它的（归任务之外），直到在别的任务里又有收发。
func (c *cleanedTask) holds(key string, t time.Time, live []*attributionTask) bool {
	last, err := time.Parse(time.RFC3339, c.open[key])
	if err != nil || t.Before(c.span.to) {
		return false
	}
	return !slices.ContainsFunc(live, func(o *attributionTask) bool {
		return slices.ContainsFunc(o.events[key], func(e time.Time) bool { return !e.Before(last) && !e.After(t) })
	})
}

func (c *cleanedTask) claims(key string, t time.Time) bool {
	list, listed := c.segments[key]
	if !listed {
		return !t.Before(c.span.from) && t.Before(c.span.to)
	}
	return slices.ContainsFunc(list, func(s [2]string) bool {
		from, e1 := time.Parse(time.RFC3339, s[0])
		to, e2 := time.Parse(time.RFC3339, s[1])
		return e1 == nil && e2 == nil && !t.Before(from) && t.Before(to)
	})
}

type attribution struct {
	me      *attributionTask
	others  []*attributionTask // 与本任务重叠、台账完整的任务
	cleaned []*cleanedTask
	// mineBad：本任务台账有坏行，自己的收发不全，只扣已清理任务计过的部分。
	mineBad bool
	// short：任务还在进行，但有台账坏行，只算到末行，用量是下限。
	short         bool
	unsplit       []string
	historyUnread bool
}

// ledgerSpan 是台账时间的 [最早, 最晚+1s)：台账时间截断到秒。
func ledgerSpan(at []time.Time) (w timeRange) {
	var end time.Time
	for _, ts := range at {
		if ts.IsZero() {
			continue
		}
		if w.from.IsZero() || ts.Before(w.from) {
			w.from = ts
		}
		if ts.After(end) {
			end = ts
		}
	}
	if !w.from.IsZero() {
		w.to = end.Add(time.Second)
	}
	return w
}

func (a *app) attributionLedger(t *Team, name string, rows []message, now time.Time) *attributionTask {
	at := rowTimes(rows)
	x := &attributionTask{name: name, rows: rows, span: ledgerSpan(at), events: map[string][]time.Time{}, open: map[string]bool{}}
	last, order, delivered := indexLedger(rows)
	event := func(key string, row int) {
		if row > 0 && !at[row].IsZero() {
			x.events[key] = append(x.events[key], at[row])
		}
	}
	for _, req := range order {
		m := last[req]
		event(m.From, m.registered)
		if !isCross(m.To) {
			event(m.To, m.deliveredFrom)
		}
	}
	for _, times := range x.events {
		slices.SortFunc(times, time.Time.Compare)
	}
	x.until = x.span.to
	for _, q := range a.requestStates(t, rows, last, order, delivered) {
		if q.state != "WAITING" && q.state != "BLOCKED" && q.state != "PAUSED" {
			continue
		}
		if !isCross(q.m.To) && q.m.deliveredFrom > 0 {
			x.open[q.m.To] = true
		}
		// 看有没有未结请求，不看时间延没延长：快照恰在台账末行那一秒时同样在进行。
		x.running = true
		if end := now.Truncate(time.Second).Add(time.Second); end.After(x.until) {
			x.until = end
		}
	}
	x.limit = x.until
	return x
}

func (a *app) history() ([]historyEntry, int, error) {
	if a.historyEntries != nil {
		return a.historyEntries()
	}
	return readHistory(a.historyFile())
}

func (a *app) ledgerOf(path, task string) ([]message, []string, string) {
	if a.ownedLedger != nil {
		return a.ownedLedger(path, task)
	}
	return readOwnedLedger(path, task)
}

// attribute 找出与本任务时段重叠的同编组任务。读别的任务或历史出错只降级并注明，不让出报告或清理失败。
// now 为零值时本任务只算台账时段（写历史用，与它声明的时段一致）；别的任务照常算到现在。
func (a *app) attribute(t *Team, task string, rows []message, mineBad bool, now time.Time) *attribution {
	settled := now.IsZero()
	if settled {
		now = time.Now()
	}
	x := &attribution{me: a.attributionLedger(t, task, rows, now), mineBad: mineBad}
	if settled {
		x.me.cut()
	}
	w := timeRange{x.me.span.from, x.me.until}
	if w.from.IsZero() {
		return x
	}
	unsplit := func(name string) {
		if !slices.Contains(x.unsplit, name) {
			x.unsplit = append(x.unsplit, name)
		}
	}
	entries, bad, err := a.history()
	// 坏行可能正是某个已清理任务的小结：好行照用，但要提示没扣全。
	x.historyUnread = bad > 0 || err != nil && !errors.Is(err, fs.ErrNotExist)
	// 小结与任务目录同时存在（清理删到一半）时以小结为准。
	summarized := map[[2]string]bool{}
	starts := []time.Time{x.me.span.from}
	broken := mineBad
	// finish 在收集完全部任务后定上限。任一方台账有坏行时收发不全，谁也不延长。
	finish := func() *attribution {
		all := append([]*attributionTask{x.me}, x.others...)
		for _, o := range all {
			o.capAt(starts)
		}
		if broken {
			x.short = x.me.until.After(x.me.span.to)
			for _, o := range all {
				o.cut()
			}
		}
		slices.Sort(x.unsplit)
		return x
	}
	for _, e := range entries {
		if e.Runtime != a.runtimeName() || e.Team != t.TeamID || e.Start == nil {
			continue
		}
		from, e1 := time.Parse(time.RFC3339, *e.Start)
		to, e2 := time.Parse(time.RFC3339, deref(e.End))
		if e1 != nil || e2 != nil {
			continue
		}
		summarized[[2]string{e.Task, *e.Start}] = true
		starts = append(starts, from)
		if e.Task == task && from.Equal(w.from) {
			continue
		}
		c := &cleanedTask{name: e.Task, span: timeRange{from, to.Add(time.Second)}}
		if o := e.Ownership; o != nil {
			c.involved, c.segments, c.open = o.Involved, o.Segments, o.Open
			c.cleaned, _ = time.Parse(time.RFC3339, e.CleanedAt)
		}
		// 带未结请求清理的任务，对清理前开始的任务仍算并行。
		parallel := c.span.to.After(w.from) || len(c.open) > 0 && w.from.Before(c.cleaned)
		if !c.span.from.Before(w.to) || !parallel {
			continue
		}
		if e.Ownership == nil {
			unsplit(e.Task)
			continue
		}
		x.cleaned = append(x.cleaned, c)
	}
	if !taskDirUsable(t) {
		return finish()
	}
	dirs, _ := readDir(t.TaskDir)
	for _, d := range dirs {
		if !d.IsDir() || d.Name() == task || !taskNameRe.MatchString(d.Name()) {
			continue
		}
		other, diags, ledgerErr := a.ledgerOf(filepath.Join(t.TaskDir, d.Name(), ledgerName), d.Name())
		o := a.attributionLedger(t, d.Name(), other, now)
		if !o.span.from.IsZero() && summarized[[2]string{o.name, o.span.from.UTC().Format(time.RFC3339)}] {
			continue
		}
		bad := ledgerErr != "" || len(diags) > 0
		if !o.span.from.IsZero() {
			starts = append(starts, o.span.from)
		}
		switch {
		case o.span.from.IsZero():
			// 一行都读不出时无从知道是否重叠。
			if bad {
				broken = true
				unsplit(o.name)
			}
		case !o.overlaps(w):
		case bad || mineBad:
			broken = true
			unsplit(o.name)
		default:
			x.others = append(x.others, o)
		}
	}
	return finish()
}

func (x *attribution) splitWith() []string {
	var names []string
	for _, o := range x.others {
		names = append(names, o.name)
	}
	for _, c := range x.cleaned {
		names = append(names, c.name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// active：有可以拆分的重叠任务；否则用量照整个时段算。
func (x *attribution) active() bool { return len(x.others)+len(x.cleaned) > 0 }

func (x *attribution) report() *reportAttribution {
	if !x.active() && len(x.unsplit) == 0 && !x.historyUnread {
		return nil
	}
	return &reportAttribution{SplitWith: x.splitWith(), UnsplitWith: x.unsplit, HistoryUnreadable: x.historyUnread}
}

// readWindow 是全部参与任务时段的并集：同一条消息的多行要先合并出最早时间，各任务的报告才一致。
func (x *attribution) readWindow() timeRange {
	w := timeRange{x.me.span.from, x.me.until}
	widen := func(v timeRange) {
		if v.from.Before(w.from) {
			w.from = v.from
		}
		if v.to.After(w.to) {
			w.to = v.to
		}
	}
	for _, o := range x.others {
		widen(timeRange{o.span.from, o.until})
	}
	for _, c := range x.cleaned {
		widen(c.span)
	}
	return w
}

// sessionRows 供查会话：成员中途换过会话、旧会话只记在别的任务里时也要读到。
func (x *attribution) sessionRows() []message {
	rows := slices.Clone(x.me.rows)
	for _, o := range x.others {
		rows = append(rows, o.rows...)
	}
	return rows
}

// mine 判定成员 key 在 t 时刻（本任务时段内）的用量归不归本任务。结论与“本任务是哪个”无关。
func (x *attribution) mine(key string, t time.Time) bool {
	live := append([]*attributionTask{x.me}, x.others...)
	for _, c := range x.cleaned {
		if c.claims(key, t) || c.holds(key, t, live) {
			return false
		}
	}
	if x.mineBad {
		return true
	}
	if len(x.me.events[key]) > 0 {
		return x.latest(key, t) == x.me
	}
	// 只在别的重叠任务里收发过的成员，用量不算本任务的。
	if slices.ContainsFunc(x.others, func(o *attributionTask) bool { return len(o.events[key]) > 0 }) ||
		slices.ContainsFunc(x.cleaned, func(c *cleanedTask) bool { return slices.Contains(c.involved, key) }) {
		return false
	}
	yields := x.yields(key, t)
	first := x.me
	for _, o := range x.others {
		if !o.contains(key, t) {
			continue
		}
		if a, b := o.firm(key, t), first.firm(key, t); yields && a != b {
			if a {
				first = o
			}
		} else if cmp.Or(o.span.from.Compare(first.span.from), strings.Compare(o.name, first.name)) < 0 {
			first = o
		}
	}
	return first == x.me
}

// latest 在时段含 t 且成员收发过的任务里，取最近一次不晚于 t 的事件所在任务；都没有更早的事件时取之后最先出现的。
// 同一秒取开始较晚的任务，再按任务名。
func (x *attribution) latest(key string, t time.Time) *attributionTask {
	var best *attributionTask
	var bestAt time.Time
	bestPast, bestFirm := false, false
	yields := x.yields(key, t)
	for _, o := range append([]*attributionTask{x.me}, x.others...) {
		times := o.events[key]
		if len(times) == 0 || !o.contains(key, t) {
			continue
		}
		n := 0
		for n < len(times) && !times[n].After(t) {
			n++
		}
		past, at := n > 0, times[0]
		if past {
			at = times[n-1]
		}
		firm := !yields || o.firm(key, t)
		better := best == nil || firm && !bestFirm || firm == bestFirm && past && !bestPast
		if !better && firm == bestFirm && past == bestPast {
			order := at.Compare(bestAt)
			if !past {
				order = -order
			}
			better = cmp.Or(order, o.span.from.Compare(best.span.from), strings.Compare(best.name, o.name)) > 0
		}
		if better {
			best, bestAt, bestPast, bestFirm = o, at, past, firm
		}
	}
	return best
}

// owned 是归本任务的用量时间段。归属只在任务起止与收发事件处变化。
func (x *attribution) owned(key string) []timeRange {
	w := timeRange{x.me.span.from, x.me.reach(key)}
	if !x.active() {
		return []timeRange{w}
	}
	points := []time.Time{w.from, w.to}
	for _, o := range append([]*attributionTask{x.me}, x.others...) {
		points = append(points, o.span.from, o.span.to, o.until, o.limit)
		points = append(points, o.events[key]...)
	}
	for _, c := range x.cleaned {
		points = append(points, c.span.from, c.span.to)
		for _, s := range c.segments[key] {
			for _, v := range s {
				if ts, err := time.Parse(time.RFC3339, v); err == nil {
					points = append(points, ts)
				}
			}
		}
	}
	points = slices.DeleteFunc(points, func(p time.Time) bool { return p.Before(w.from) || p.After(w.to) })
	slices.SortFunc(points, time.Time.Compare)
	points = slices.CompactFunc(points, time.Time.Equal)
	var out []timeRange
	for i := 0; i+1 < len(points); i++ {
		if !x.mine(key, points[i]) {
			continue
		}
		if n := len(out); n > 0 && out[n-1].to.Equal(points[i]) {
			out[n-1].to = points[i+1]
		} else {
			out = append(out, timeRange{points[i], points[i+1]})
		}
	}
	return out
}

// ownership 生成小结行的归属标记。
func (x *attribution) ownership(members []reportMember) *historyOwnership {
	o := &historyOwnership{Involved: []string{}, Unsplit: x.unsplit, HistoryUnread: x.historyUnread}
	for key := range x.me.open {
		if times := x.me.events[key]; len(times) > 0 {
			if o.Open == nil {
				o.Open = map[string]string{}
			}
			o.Open[key] = times[len(times)-1].UTC().Format(time.RFC3339)
		}
	}
	for _, m := range members {
		if len(x.me.events[m.Key]) > 0 {
			o.Involved = append(o.Involved, m.Key)
		}
		// 没读到用量的成员什么都没计入，不能挡住别的任务：此刻没有可拆分的任务也要记空区间。
		list := [][2]string{}
		if m.Tokens != nil {
			if !x.active() {
				continue
			}
			ranges := x.owned(m.Key)
			if len(ranges) == 1 && ranges[0].from.Equal(x.me.span.from) && ranges[0].to.Equal(x.me.span.to) {
				continue
			}
			for _, r := range ranges {
				list = append(list, [2]string{r.from.UTC().Format(time.RFC3339), r.to.UTC().Format(time.RFC3339)})
			}
		}
		if o.Segments == nil {
			o.Segments = map[string][][2]string{}
		}
		o.Segments[m.Key] = list
	}
	return o
}
