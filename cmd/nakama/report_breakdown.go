package main

// 总耗时拆分（#282）：每一刻归一类，各类相加等于总时长。只在 report 与写历史时计算，不进面板共用的路径。

import (
	"bytes"
	"cmp"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// timeBreakdown 的单位是秒。前六类互斥且相加等于 Total；其余是从属数字，不参与相加。
type timeBreakdown struct {
	Total         int64 `json:"total_seconds"`
	Execution     int64 `json:"execution_seconds"`
	Repair        int64 `json:"repair_seconds"`
	Review        int64 `json:"review_seconds"`
	WaitingUser   int64 `json:"waiting_user_seconds"`
	WaitingMember int64 `json:"waiting_member_seconds"`
	Other         int64 `json:"other_seconds"`
	// 执行、修复期间同时有审查在做的部分。
	ExecutionWithReview int64 `json:"execution_with_review_seconds"`
	RepairWithReview    int64 `json:"repair_with_review_seconds"`
	// 同时有别人在修复的执行时间：这一刻只记进执行。
	ExecutionWithRepair int64 `json:"execution_with_repair_seconds"`
	// OwnerHandling 是“其他”里能证明 Owner 正在处理的部分。
	OwnerHandling int64 `json:"other_owner_seconds"`
	// Estimated 是读不到轮次、按请求在途估算的成员；Unreadable 是记录缺失或有坏行的成员。
	Estimated  []string `json:"estimated_members,omitempty"`
	Unreadable []string `json:"unreadable_members,omitempty"`
}

// spanSet 是归一过的时段：整秒、不重叠、按起点排序。
type spanSet []timeRange

// spans 归一任意时段；倒置与空时段（时钟回拨、同一秒）丢掉。
func spans(in ...timeRange) spanSet {
	list := make([]timeRange, 0, len(in))
	for _, s := range in {
		s.from, s.to = s.from.Truncate(time.Second), s.to.Truncate(time.Second)
		if !s.from.IsZero() && s.to.After(s.from) {
			list = append(list, s)
		}
	}
	slices.SortFunc(list, func(a, b timeRange) int { return a.from.Compare(b.from) })
	var out spanSet
	for _, s := range list {
		if n := len(out); n > 0 && !s.from.After(out[n-1].to) {
			if s.to.After(out[n-1].to) {
				out[n-1].to = s.to
			}
			continue
		}
		out = append(out, s)
	}
	return out
}

func (a spanSet) union(b spanSet) spanSet { return spans(append(slices.Clone(a), b...)...) }

func (a spanSet) intersect(b spanSet) spanSet {
	var out []timeRange
	for i, j := 0, 0; i < len(a) && j < len(b); {
		from, to := a[i].from, a[i].to
		if b[j].from.After(from) {
			from = b[j].from
		}
		if b[j].to.Before(to) {
			to = b[j].to
		}
		out = append(out, timeRange{from, to})
		if a[i].to.Before(b[j].to) {
			i++
		} else {
			j++
		}
	}
	return spans(out...)
}

func (a spanSet) minus(b spanSet) spanSet {
	var out []timeRange
	j := 0
	for _, s := range a {
		for j < len(b) && !b[j].to.After(s.from) {
			j++
		}
		for k := j; k < len(b) && b[k].from.Before(s.to); k++ {
			out = append(out, timeRange{s.from, b[k].from})
			s.from = b[k].to
		}
		out = append(out, timeRange{s.from, s.to})
	}
	return spans(out...)
}

func (a spanSet) has(t time.Time) bool {
	i := sort.Search(len(a), func(i int) bool { return a[i].to.After(t) })
	return i < len(a) && !a[i].from.After(t)
}

// turn 是会话里的一轮；normal 表示正常结束。
type turn struct {
	timeRange
	normal bool
	last   time.Time // 没结束的一轮：它最后一条记录的时刻；其余为零值
}

// activity 是从会话记录里读出的活动时段。
type activity struct {
	turns []turn
	// asks 是向用户提问到答复；done 是有结束记录的后台任务；open 是没有的。
	asks, done, open []timeRange
	talks            []talkEvent
	bad              bool
}

func (x *activity) add(y activity) {
	x.turns = append(x.turns, y.turns...)
	x.asks, x.done = append(x.asks, y.asks...), append(x.done, y.done...)
	x.open = append(x.open, y.open...)
	x.talks, x.bad = append(x.talks, y.talks...), x.bad || y.bad
}

func (x *activity) turnSpans() spanSet {
	out := make([]timeRange, len(x.turns))
	for i, t := range x.turns {
		out[i] = t.timeRange
	}
	return spans(out...)
}

// turnScan 累积一个会话文件的轮次。
type turnScan struct {
	out                    activity
	running                bool
	start, pending, lastAt time.Time
	asks                   map[string]time.Time
}

func (s *turnScan) begin(at time.Time) {
	if s.running {
		return
	}
	s.running, s.start = true, at
	if !s.pending.IsZero() {
		s.start = s.pending
	}
	s.pending = time.Time{}
}

func (s *turnScan) end(at time.Time, normal bool) {
	if !s.running {
		return
	}
	s.running = false
	s.out.turns = append(s.out.turns, turn{timeRange: timeRange{s.start, at}, normal: normal})
	// 一轮停下，里面没等到答复的提问也到此为止。
	for id, from := range s.asks {
		s.out.asks = append(s.out.asks, timeRange{from, at})
		delete(s.asks, id)
	}
}

type scanRow struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	Timestamp string `json:"timestamp"`
	Sidechain bool   `json:"isSidechain"`
	Meta      bool   `json:"isMeta"`
	Compact   bool   `json:"isCompactSummary"`
	Hidden    bool   `json:"isVisibleInTranscriptOnly"`
	APIError  bool   `json:"isApiErrorMessage"`
	Message   struct {
		Stop    string          `json:"stop_reason"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Payload struct {
		Type string `json:"type"`
	} `json:"payload"`
}

type turnBlock struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	ID    string `json:"id"`
	UseID string `json:"tool_use_id"`
	Text  string `json:"text"`
}

// asksUser：这些工具发出后在等用户答复。
func asksUser(name string) bool { return name == "AskUserQuestion" || name == "ExitPlanMode" }

func (s *turnScan) claude(r *scanRow, at time.Time) {
	var blocks []turnBlock
	text := ""
	if json.Unmarshal(r.Message.Content, &blocks) != nil {
		_ = json.Unmarshal(r.Message.Content, &text)
	}
	switch {
	case r.Sidechain:
	case r.Type == "assistant":
		s.begin(at)
		s.lastAt = at
		for _, b := range blocks {
			if b.Type == "tool_use" && asksUser(b.Name) {
				s.asks[b.ID] = at
			}
		}
		switch r.Message.Stop {
		case "end_turn":
			s.end(at, !r.APIError)
		case "stop_sequence":
			s.end(at, false)
		}
	case r.Type == "system" && r.Subtype == "turn_duration":
		s.end(at, true)
	case r.Type == "user":
		result := false
		for _, b := range blocks {
			if b.Type == "tool_result" {
				result = true
				if from, ok := s.asks[b.UseID]; ok {
					s.out.asks = append(s.out.asks, timeRange{from, at})
					delete(s.asks, b.UseID)
				}
			}
			if b.Type == "text" && text == "" {
				text = b.Text
			}
		}
		switch {
		case result:
			s.lastAt = at
		case strings.HasPrefix(text, "[Request interrupted"):
			s.end(at, false)
			s.pending = time.Time{}
		case r.Meta || r.Compact || r.Hidden:
			if !s.running && !r.Compact {
				s.pending = at
			}
		default:
			// 一轮还没结束就来了新的提示：上一轮在最后一条记录处断掉（进程退出等）。
			s.end(s.lastAt, false)
			s.pending = at
		}
	}
}

func (s *turnScan) codex(r *scanRow, at time.Time) {
	if r.Type == "event_msg" {
		switch r.Payload.Type {
		case "task_started":
			s.begin(at)
		case "task_complete":
			s.end(at, true)
		case "turn_aborted":
			s.end(at, false)
		}
	}
	s.lastAt = at
}

// scanActivity 读一个 claude 或 codex 会话文件。w 是任务时段，时段外的异常与本任务无关；ongoing 时没结束的轮次算到时段末尾。
// talks 只在需要认真人发言（Owner）时读。
func scanActivity(kind, path string, w timeRange, ongoing, talks bool) (activity, error) {
	s := &turnScan{asks: map[string]time.Time{}}
	said := &parsedTranscript{kind: kind, path: path, wantTalks: true}
	bg := &bgScan{names: map[string]bgBlock{}, tasks: map[string]string{}, crons: map[string]time.Time{}}
	started := map[string]time.Time{}
	var seen time.Time // 最近一条带时间的记录，给解析不出的行定位
	bad := func(at time.Time) {
		if at.IsZero() || !at.Before(w.from) && !at.After(w.to) {
			s.out.bad = true
		}
	}
	err := eachLine(path, func(line []byte) {
		said.lines++
		if isRequestBlob(line) || len(bytes.TrimSpace(line)) == 0 {
			return
		}
		var r scanRow
		if json.Unmarshal(line, &r) != nil {
			// 没有换行的尾行是还没写完的，不算坏行。
			if bytes.HasSuffix(line, []byte("\n")) {
				bad(seen)
			}
			return
		}
		at, err := time.Parse(time.RFC3339Nano, r.Timestamp)
		if err == nil {
			seen = at
		}
		if talks {
			n := said.badTalks
			if kind == "codex" {
				said.codexTalk(line)
			} else {
				said.claudeTalk(line)
			}
			if said.badTalks > n {
				bad(seen)
			}
		}
		if err != nil {
			return
		}
		if kind == "codex" {
			s.codex(&r, at)
			return
		}
		s.claude(&r, at)
		if r.Sidechain || !bytes.Contains(line, []byte(`"tool_use`)) && !bytes.Contains(line, []byte(`"toolUseResult"`)) &&
			!bytes.Contains(line, []byte(`task-notification`)) {
			return
		}
		// 后台任务的识别和收起判定用同一套。
		if bg.line(line, time.Time{}) != nil {
			bad(at)
		}
		for id := range bg.tasks {
			if _, ok := started[id]; !ok {
				started[id] = at
			}
		}
		for id, from := range started {
			if _, ok := bg.tasks[id]; !ok {
				s.out.done = append(s.out.done, timeRange{from, at})
				delete(started, id)
			}
		}
	})
	if s.running {
		last := s.lastAt
		if ongoing {
			last = w.to
		}
		s.end(last, false)
		s.out.turns[len(s.out.turns)-1].last = s.lastAt
	}
	for _, from := range started {
		s.out.open = append(s.out.open, timeRange{from, w.to})
	}
	s.out.talks = said.said(timeRange{to: w.to.Add(time.Hour)})
	return s.out, err
}

type memberScan struct {
	act activity
	// estimated：有读不到轮次的引擎；missing：记录缺失、读不了或有坏行。
	estimated, missing bool
}

// memberActivities 读各成员用过的全部会话：文件并发读，上限同用量读取；结果按成员与文件顺序合并。只有 Owner 认真人发言。
func (a *app) memberActivities(t *Team, rows []message, keys []string, w timeRange, ongoing bool) map[string]*memberScan {
	type job struct {
		key, kind, path, session string
		act                      activity
		err                      error
	}
	var jobs []*job
	out := map[string]*memberScan{}
	for _, key := range keys {
		m := &memberScan{}
		out[key] = m
		ids := a.memberSessions(t, rows, key)
		for _, id := range ids {
			if id.Kind != "claude" && id.Kind != "codex" {
				m.estimated = true
				continue
			}
			files, main := a.filesOf(id)
			m.missing = m.missing || !main
			for _, path := range files {
				// 子代理的记录全是旁路行，主会话的一轮已经盖住它们。
				if !strings.Contains(path, "/subagents/") {
					jobs = append(jobs, &job{key: key, kind: id.Kind, path: path, session: id.Session})
				}
			}
		}
		if len(ids) > 0 {
			continue
		}
		engine := ""
		if r := t.role(key); r != nil {
			engine = r.Engine
		}
		for _, x := range t.Retired {
			if memberKey(x.Role, x.Instance) == key {
				engine = x.Engine
			}
		}
		if g, ok := parseEngine(engine); ok && (g.launcher == "pi" || g.launcher == "agy" || g.launcher == "qoder") {
			m.estimated = true
		} else {
			m.missing = true
		}
	}
	limit := make(chan struct{}, transcriptReaders)
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		limit <- struct{}{}
		go func() {
			defer func() { <-limit; wg.Done() }()
			j.act, j.err = scanActivity(j.kind, j.path, w, ongoing, j.key == "O1")
		}()
	}
	wg.Wait()
	copies := map[[2]string][]*activity{}
	for _, j := range jobs {
		k := [2]string{j.key, j.session}
		copies[k] = append(copies[k], &j.act)
	}
	for _, c := range copies {
		if len(c) > 1 {
			dropStale(c)
		}
	}
	for _, j := range jobs {
		m := out[j.key]
		m.missing = m.missing || j.err != nil
		m.act.add(j.act)
	}
	for _, m := range out {
		m.missing = m.missing || m.act.bad
		// 换了会话：旧会话里没结束的一轮已随进程停在它最后一条记录。
		for i, x := range m.act.turns {
			if !x.last.IsZero() && slices.ContainsFunc(m.act.turns, func(y turn) bool { return y.from.After(x.last) }) {
				m.act.turns[i].to = x.last
				for j, q := range m.act.asks {
					if !q.from.Before(x.from) && !q.from.After(x.last) && q.to.After(x.last) {
						m.act.asks[j].to = x.last
					}
				}
			}
		}
	}
	return out
}

// dropStale 处理同一会话在几个项目目录下的记录：旧副本可能缺结束记录。别的副本读到了结束的轮次，
// 这份里没结束的那份连同其中的提问和后台任务一起丢掉；别处记下结束的后台任务也不再算没结束。
func dropStale(copies []*activity) {
	ended, done := map[int64]bool{}, map[int64]bool{}
	for _, c := range copies {
		for _, x := range c.turns {
			if x.last.IsZero() {
				ended[x.from.UnixNano()] = true
			}
		}
		for _, x := range c.done {
			done[x.from.UnixNano()] = true
		}
	}
	for _, c := range copies {
		var from time.Time
		c.turns = slices.DeleteFunc(c.turns, func(x turn) bool {
			stale := !x.last.IsZero() && ended[x.from.UnixNano()]
			if stale {
				from = x.from
			}
			return stale
		})
		inDropped := func(x timeRange) bool { return !from.IsZero() && !x.from.Before(from) }
		c.asks = slices.DeleteFunc(c.asks, inDropped)
		c.open = slices.DeleteFunc(c.open, func(x timeRange) bool { return inDropped(x) || done[x.from.UnixNano()] })
	}
}

// memoSessions 让一次汇总里同一会话的记录文件只查一次；返回撤销函数。
func (a *app) memoSessions() func() {
	if a.sessions != nil {
		return func() {}
	}
	type found struct {
		files []string
		main  bool
	}
	seen := map[[2]string]found{}
	a.sessions = func(id Ident) ([]string, bool) {
		k := [2]string{id.Kind, id.Session}
		f, ok := seen[k]
		if !ok {
			f.files, f.main = sessionFiles(id)
			seen[k] = f
		}
		return slices.Clone(f.files), f.main
	}
	return func() { a.sessions = nil }
}

// taskWindow 是总耗时的时段，与 timing.total_seconds 同一口径：第一条记录到最后一条；还有未结请求时算到 now。
func taskWindow(at []time.Time, reqs []reportRequest, now time.Time) (w timeRange, ongoing bool) {
	span := ledgerSpan(at)
	if span.from.IsZero() {
		return timeRange{}, false
	}
	w = timeRange{span.from, span.to.Add(-time.Second)}
	if slices.ContainsFunc(reqs, func(q reportRequest) bool { return pendingRequest(q.m, q.state) }) {
		if end := now.Truncate(time.Second); end.After(w.to) {
			w.to, ongoing = end, true
		}
	}
	return w, ongoing
}

// handoffOf 把每个发给 Worker 的请求归到它所属的执行交接：交接归自己，补充与续办归登记时该 Worker 最近一份。
func handoffOf(reqs []reportRequest) map[string]string {
	out, current := map[string]string{}, map[string]string{}
	for _, q := range reqs {
		m := q.m
		if isCross(m.To) || kindOf(m.To) != "worker" {
			continue
		}
		if isExecutionHandoff(m.message) && (m.deliveredFrom > 0 || m.Delivery == "UNKNOWN") {
			current[m.To] = m.Req
		}
		out[m.Req] = cmp.Or(current[m.To], m.Req)
	}
	return out
}

// breakdown 把总时长分到六类。repairs、patched 是算作修复的执行交接与时段（findings 按证据判定）。
// now 为零值时只算台账时段（写历史用）。没有时间记录时返回 nil。
func (a *app) breakdown(t *Team, rows []message, repairs map[string]bool, patched map[string][]timeRange, now time.Time) *timeBreakdown {
	at := rowTimes(rows)
	last, order, delivered := indexLedger(rows)
	reqs := a.requestStates(t, rows, last, order, delivered)
	w, ongoing := taskWindow(at, reqs, now)
	if w.from.IsZero() {
		return nil
	}
	out := &timeBreakdown{Total: seconds(w.from, w.to)}
	clip := func(list []timeRange) spanSet {
		for i := range list {
			if list[i].to.IsZero() {
				list[i].to = w.to
			}
		}
		return spans(list...).intersect(spans(w))
	}

	inflight := map[string]spanSet{}
	for _, q := range reqs {
		if k := kindOf(q.m.To); !isCross(q.m.To) && (k == "worker" || k == "advisor") {
			inflight[q.m.To] = inflight[q.m.To].union(clip(slices.Clone(q.spans)))
		}
	}
	var execution, repair, review, unknown, asking spanSet
	var keys []string
	for key, mine := range inflight {
		if len(mine) > 0 {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	scans := a.memberActivities(t, rows, append(slices.Clone(keys), "O1"), w, ongoing)
	work := map[string]spanSet{}
	for _, key := range keys {
		mine, x := inflight[key], scans[key]
		switch {
		case x.missing:
			// 读出来的那部分轮次也不可信，整份不用。
			unknown = unknown.union(mine)
			out.Unreadable = append(out.Unreadable, key)
		case x.estimated:
			work[key] = mine
			out.Estimated = append(out.Estimated, key)
		default:
			asks := clip(x.act.asks)
			work[key] = x.act.turnSpans().minus(asks).union(clip(x.act.done))
			asking = asking.union(asks.intersect(mine))
			// 没有结束记录的后台任务：不能当成已停，也不能当成在干。
			unknown = unknown.union(clip(x.act.open).intersect(mine))
		}
	}
	handoffs := handoffOf(reqs)
	for _, q := range reqs {
		to := q.m.To
		if isCross(to) || work[to] == nil {
			continue
		}
		busy := clip(slices.Clone(q.spans)).intersect(work[to])
		switch {
		case kindOf(to) == "advisor":
			review = review.union(busy)
		case repairs[handoffs[q.m.Req]]:
			repair = repair.union(busy)
		default:
			fix := clip(slices.Clone(patched[handoffs[q.m.Req]]))
			repair = repair.union(busy.intersect(fix))
			execution = execution.union(busy.minus(fix))
		}
	}

	// Owner：读得出轮次且记录完整时，才能证明“停下后等用户”。
	var ownerBusy, userWait spanSet
	owner, estimated, missing := scans["O1"].act, scans["O1"].estimated, scans["O1"].missing
	if !estimated && !missing {
		asks := clip(owner.asks)
		ownerBusy = owner.turnSpans().minus(asks).intersect(spans(w))
		asking = asking.union(asks)
	}
	switch {
	case missing:
		out.Unreadable = append(out.Unreadable, "O1")
	case estimated:
		out.Estimated = append(out.Estimated, "O1")
	default:
		turns := slices.Clone(owner.turns)
		slices.SortStableFunc(turns, func(a, b turn) int { return a.from.Compare(b.from) })
		var gaps []timeRange
		for i := 1; i < len(turns); i++ {
			next := turns[i].from
			human := slices.ContainsFunc(owner.talks, func(x talkEvent) bool { return x.at.Sub(next).Abs() <= 2*time.Second })
			if turns[i-1].normal && human {
				gaps = append(gaps, timeRange{turns[i-1].to, next})
			}
		}
		pending := clip(slices.Concat(owner.done, owner.open))
		userWait = clip(gaps).minus(pending)
	}
	userWait = userWait.union(asking)

	var waiting []timeRange
	for _, q := range reqs {
		waiting = append(waiting, q.held...)
	}
	for _, req := range order {
		m := last[req]
		if !isCross(m.To) && m.Delivery != "SYNC" && m.deliveredFrom > m.registered {
			waiting = append(waiting, timeRange{at[m.registered], at[m.deliveredFrom]})
		}
	}
	memberWait := clip(waiting)

	points := []time.Time{w.from, w.to}
	for _, set := range []spanSet{execution, repair, review, unknown, userWait, memberWait, ownerBusy} {
		for _, s := range set {
			points = append(points, s.from, s.to)
		}
	}
	slices.SortFunc(points, time.Time.Compare)
	for i := 1; i < len(points); i++ {
		from := points[i-1]
		d := seconds(from, points[i])
		if d == 0 {
			continue
		}
		reviewing := review.has(from)
		switch {
		case execution.has(from):
			out.Execution += d
			if reviewing {
				out.ExecutionWithReview += d
			}
			if repair.has(from) {
				out.ExecutionWithRepair += d
			}
		case repair.has(from):
			out.Repair += d
			if reviewing {
				out.RepairWithReview += d
			}
		case reviewing:
			out.Review += d
		case !unknown.has(from) && userWait.has(from):
			out.WaitingUser += d
		case !unknown.has(from) && memberWait.has(from):
			out.WaitingMember += d
		default:
			out.Other += d
			if ownerBusy.has(from) {
				out.OwnerHandling += d
			}
		}
	}
	slices.Sort(out.Estimated)
	slices.Sort(out.Unreadable)
	return out
}

func (a *app) printBreakdown(b *timeBreakdown) {
	if b == nil {
		return
	}
	d := func(n int64) string { return humanDuration(&n) }
	a.outf(L("耗时拆分（合计 %s）：执行 %s，修复（估计）%s，审查 %s，Owner 停下后等到用户发言 %s，等其他成员 %s，其他 %s\n"),
		d(b.Total), d(b.Execution), d(b.Repair), d(b.Review), d(b.WaitingUser), d(b.WaitingMember), d(b.Other))
	a.outf(L("  执行与审查同时 %s，修复与审查同时 %s，执行与修复同时 %s；其他里 Owner 在处理 %s\n"),
		d(b.ExecutionWithReview), d(b.RepairWithReview), d(b.ExecutionWithRepair), d(b.OwnerHandling))
	if len(b.Estimated) > 0 {
		a.outf(L("  读不到轮次、按请求在途估算：%s\n"), strings.Join(b.Estimated, ", "))
	}
	if len(b.Unreadable) > 0 {
		a.outf(L("  会话记录缺失或有坏行：%s\n"), strings.Join(b.Unreadable, ", "))
	}
}
