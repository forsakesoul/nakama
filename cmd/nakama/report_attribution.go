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
	Segments      map[string][][2]string `json:"segments,omitempty"`
	Unsplit       []string               `json:"unsplit,omitempty"`
	HistoryUnread bool                   `json:"history_unreadable,omitempty"`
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
}

func (x *attributionTask) contains(key string, t time.Time) bool {
	return !t.Before(x.span.from) && (t.Before(x.span.to) || x.open[key])
}

func (x *attributionTask) overlaps(w timeRange) bool {
	return x.span.from.Before(w.to) && (x.span.to.After(w.from) || len(x.open) > 0)
}

// cleanedTask 是已清理任务留下的归属记录。
type cleanedTask struct {
	name     string
	span     timeRange
	involved []string
	segments map[string][][2]string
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
	mineBad       bool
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

func attributionLedger(t *Team, name string, rows []message) *attributionTask {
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
	for _, q := range requestStates(t, rows, last, order, delivered) {
		if !isCross(q.m.To) && q.m.deliveredFrom > 0 && (q.state == "WAITING" || q.state == "BLOCKED" || q.state == "PAUSED") {
			x.open[q.m.To] = true
		}
	}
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
func (a *app) attribute(t *Team, task string, rows []message, mineBad bool) *attribution {
	x := &attribution{me: attributionLedger(t, task, rows), mineBad: mineBad}
	w := x.me.span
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
		if e.Task == task && from.Equal(w.from) {
			continue
		}
		c := &cleanedTask{name: e.Task, span: timeRange{from, to.Add(time.Second)}}
		if !c.span.from.Before(w.to) || !c.span.to.After(w.from) {
			continue
		}
		if e.Ownership == nil {
			unsplit(e.Task)
			continue
		}
		c.involved, c.segments = e.Ownership.Involved, e.Ownership.Segments
		x.cleaned = append(x.cleaned, c)
	}
	if !taskDirUsable(t) {
		return x
	}
	dirs, _ := readDir(t.TaskDir)
	for _, d := range dirs {
		if !d.IsDir() || d.Name() == task || !taskNameRe.MatchString(d.Name()) {
			continue
		}
		other, diags, ledgerErr := a.ledgerOf(filepath.Join(t.TaskDir, d.Name(), ledgerName), d.Name())
		o := attributionLedger(t, d.Name(), other)
		if !o.span.from.IsZero() && summarized[[2]string{o.name, o.span.from.UTC().Format(time.RFC3339)}] {
			continue
		}
		broken := ledgerErr != "" || len(diags) > 0
		switch {
		case o.span.from.IsZero():
			// 一行都读不出时无从知道是否重叠。
			if broken {
				unsplit(o.name)
			}
		case !o.overlaps(w):
		case broken || mineBad:
			unsplit(o.name)
		default:
			x.others = append(x.others, o)
		}
	}
	slices.Sort(x.unsplit)
	return x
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
	w := x.me.span
	widen := func(v timeRange) {
		if v.from.Before(w.from) {
			w.from = v.from
		}
		if v.to.After(w.to) {
			w.to = v.to
		}
	}
	for _, o := range x.others {
		widen(o.span)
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
	for _, c := range x.cleaned {
		if c.claims(key, t) {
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
	first := x.me
	for _, o := range x.others {
		if o.contains(key, t) && cmp.Or(o.span.from.Compare(first.span.from), strings.Compare(o.name, first.name)) < 0 {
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
	bestPast := false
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
		better := best == nil || past && !bestPast
		if !better && past == bestPast {
			order := at.Compare(bestAt)
			if !past {
				order = -order
			}
			better = cmp.Or(order, o.span.from.Compare(best.span.from), strings.Compare(best.name, o.name)) > 0
		}
		if better {
			best, bestAt, bestPast = o, at, past
		}
	}
	return best
}

// owned 是成员在本任务时段内归本任务的时间段。归属只在任务起止与收发事件处变化。
func (x *attribution) owned(key string) []timeRange {
	w := x.me.span
	if !x.active() {
		return []timeRange{w}
	}
	points := []time.Time{w.from, w.to}
	for _, o := range append([]*attributionTask{x.me}, x.others...) {
		points = append(points, o.span.from, o.span.to)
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
