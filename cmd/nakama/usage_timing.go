package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// 用时与每轮数据（#275）。report 与面板用量共用同一份结构；字段只增不改。

// TaskTiming 是一个任务的用时、轮次与消息数。编组累计没有它。
type TaskTiming struct {
	// StartedAt 是任务第一条台账记录（RFC3339）。
	StartedAt string `json:"started_at"`
	// Total 是总耗时：第一条记录到最后一条；任务还在进行时算到 AsOf。nil：时间读不出，显示 —。
	Total *int64 `json:"total_seconds"`
	// Busy 是至少一个 Worker 或 Advisor 在处理请求的时间，同时做的只算一次。
	Busy *int64 `json:"busy_seconds"`
	// AsOf 是进行中数值的计算时刻（RFC3339）；Running、Working 时面板在其上加上流逝的时间。
	AsOf    string `json:"as_of"`
	Running bool   `json:"running"` // 任务有未结请求，Total 还在走
	Working bool   `json:"working"` // 此刻有请求在处理，Busy 还在走

	Design       *RoundStat  `json:"design"`       // 设计与讨论，N 为 0
	Rounds       []RoundStat `json:"rounds"`       // 与交接顺序一致，N 从 1 起
	Unattributed *RoundStat  `json:"unattributed"` // 归不到某一轮的部分，N 为 -1；没有则 nil

	// You、Team 是整个任务的条数，等于设计、各轮与无法归属之和。
	You  UsageCount `json:"you"`
	Team UsageCount `json:"team"`

	reviews []timeRange // Advisor 处理请求的时段，只用于时间图
}

// RoundStat 是一行：某一轮、设计与讨论，或无法归属。
type RoundStat struct {
	N       int    `json:"n"`
	Req     string `json:"req,omitempty"`
	Title   string `json:"title,omitempty"`
	To      string `json:"to,omitempty"` // 执行者的成员键
	Running bool   `json:"running"`
	// Seconds 是从交接送达到回报结清；进行中的算到 AsOf。设计与讨论是任务开始到第一轮送达。
	// nil：没有送达记录或时间读不出；无法归属没有用时。
	Seconds    *int64      `json:"seconds"`
	You        UsageCount  `json:"you"`  // 用户亲自发的消息
	Team       UsageCount  `json:"team"` // 成员之间实际送达的消息
	Tokens     *tokenUsage `json:"tokens"`
	CostUSD    *float64    `json:"cost_usd"`
	LowerBound bool        `json:"lower_bound"` // token 与金额是下限
	// StartedAt 是本轮送达时间（RFC3339）；没有送达记录时省略。
	StartedAt string `json:"started_at,omitempty"`
}

// talk 是一条真人消息：归给第一个记录里有它的成员。
type talk struct {
	key string
	at  time.Time
}

// parsedOf 解析一个会话记录文件，含真人对话；usage 与 report 换成增量缓存。
func (a *app) parsedOf(kind, path string) (*parsedTranscript, error) {
	if a.parsed != nil {
		return a.parsed(kind, path)
	}
	return newUsageCache().load(context.Background(), kind, path)
}

// countTalks 数 w 内各成员的真人对话；同一条在几份记录里只算一次。
func (a *app) countTalks(sources map[string]*memberSource, w timeRange) (UsageCount, map[string]UsageCount, []talk) {
	team, all, read := UsageCount{}, map[string]bool{}, false
	var talks []talk
	byMember := map[string]UsageCount{}
	for _, key := range slices.Sorted(maps.Keys(sources)) {
		s := sources[key]
		mine := map[string]bool{}
		gap, ok := s.gap, 0
		for _, path := range slices.Sorted(maps.Keys(s.files)) {
			// 真人对话只认 claude、codex 的记录，别的引擎数不出来，不能当 0。
			kind := s.files[path]
			if kind != "claude" && kind != "codex" {
				gap = "unsupported_engine"
				continue
			}
			p, err := a.parsedOf(kind, path)
			if err != nil {
				gap = "transcript_unreadable"
				continue
			}
			ok++
			if p.badTalks > 0 {
				gap = "transcript_bad_lines"
			}
			for _, x := range p.said(w) {
				mine[x.id] = true
				if !all[x.id] {
					all[x.id] = true
					talks = append(talks, talk{key, x.at})
				}
			}
		}
		c := UsageCount{Reason: gap, LowerBound: gap != ""}
		if ok > 0 {
			n := len(mine)
			c.N, read = &n, true
		}
		byMember[key] = c
		if gap != "" {
			team.LowerBound = true
			if team.Reason == "" {
				team.Reason = gap
			}
		}
	}
	if read {
		n := len(all)
		team.N = &n
	}
	return team, byMember, talks
}

// unionSeconds 是若干时段并集的秒数。
func unionSeconds(spans []timeRange) (total int64) {
	slices.SortFunc(spans, func(a, b timeRange) int { return a.from.Compare(b.from) })
	var end time.Time
	for _, s := range spans {
		if s.from.Before(end) {
			s.from = end
		}
		if s.to.After(s.from) {
			total += seconds(s.from, s.to)
			end = s.to
		}
	}
	return total
}

// pendingRequest：请求还没结清，且可能已经在做（送到过，或送达结果未知）。
// 面板停表、当前任务与用量统计共用这一个判断。
func pendingRequest(m ledgerMessage, state string) bool {
	return unfinished(state) && (m.deliveredFrom > 0 || m.Delivery != "NOT_SENT")
}

func unfinished(state string) bool {
	return state == "WAITING" || state == "BLOCKED" || state == "PAUSED"
}

// taskTiming 算用时与各轮的条数、用量；轮次划分与 splitRounds 同一份 plan。台账没有时间记录时返回 nil。
func (a *app) taskTiming(t *Team, task string, rows []message, reqs []reportRequest, plan roundPlan, r *taskSummary, now time.Time, badLedger bool) *TaskTiming {
	at := rowTimes(rows)
	span := ledgerSpan(at)
	if span.from.IsZero() {
		return nil
	}
	first, last := span.from, span.to.Add(-time.Second)
	asOf := now.Truncate(time.Second)
	if asOf.Before(last) {
		asOf = last
	}
	out := &TaskTiming{StartedAt: first.UTC().Format(time.RFC3339), AsOf: asOf.UTC().Format(time.RFC3339), Rounds: []RoundStat{}}

	var busy []timeRange
	own, working := map[string][]timeRange{}, map[string]bool{}
	byReq := map[string]reportRequest{}
	for _, q := range reqs {
		byReq[q.m.Req] = q
		if pendingRequest(q.m, q.state) {
			out.Running = true
		}
		if k := kindOf(q.m.To); isCross(q.m.To) || k != "worker" && k != "advisor" {
			continue
		}
		for _, s := range q.spans {
			if s.from.IsZero() {
				continue
			}
			if s.to.IsZero() {
				s.to, working[q.m.To], out.Working = asOf, true, true
			}
			busy = append(busy, s)
			if kindOf(q.m.To) == "advisor" {
				out.reviews = append(out.reviews, s)
			}
			own[q.m.To] = append(own[q.m.To], s)
		}
	}
	end := last
	if out.Running {
		end = asOf
	}
	total, spent := seconds(first, end), unionSeconds(busy)
	out.Total, out.Busy = &total, &spent
	for i := range r.Members {
		if m := &r.Members[i]; len(own[m.Key]) > 0 {
			v := unionSeconds(own[m.Key])
			m.Busy, m.working = &v, working[m.Key]
		}
	}

	// 条数按与用量相同的分段归属。
	you, inside := map[int]int{}, map[int]int{}
	tasks := teamTasks(a, t)
	tasks[task] = rows
	w, exact := talkWindow(a, t, task, tasks, now)
	said, _, talks := a.countTalks(teamSources(a, t, tasks), w)
	if !exact {
		said.LowerBound, said.Reason = true, "no_period"
	}
	for _, x := range talks {
		you[plan.bucket(x.key, x.at)]++
	}
	latest, order, _ := indexLedger(rows)
	answered := map[string]bool{}
	for _, m := range rows {
		if req := m.Fields["responds_to"]; req != "" && m.From == latest[req].To {
			answered[req] = true
		}
	}
	sent := 0
	for _, req := range order {
		m := latest[req]
		if isCross(m.From) || isCross(m.To) {
			continue
		}
		var when time.Time
		switch {
		case m.deliveredFrom > 0:
			when = at[m.deliveredFrom]
		case answered[req]:
			when = at[m.registered]
		default:
			continue
		}
		key := m.From
		if kindOf(m.To) == "worker" {
			key = m.To
		}
		inside[plan.bucket(key, when)]++
		sent++
	}
	internal := func(n int) UsageCount {
		c := UsageCount{N: &n}
		if badLedger {
			c.LowerBound, c.Reason = true, "bad_ledger_line"
		}
		return c
	}
	human := func(n int) UsageCount {
		c := UsageCount{LowerBound: said.LowerBound, Reason: said.Reason}
		if said.N != nil {
			c.N = &n
		}
		return c
	}
	out.Team, out.You = internal(sent), human(len(talks))

	stat := func(n, bucket int, u *reportUsage) RoundStat {
		x := RoundStat{N: n, You: human(you[bucket]), Team: internal(inside[bucket])}
		if u != nil {
			x.Tokens, x.CostUSD, x.LowerBound = u.Tokens, u.CostUSD, u.CostLowerBound || u.tokensLower
		}
		return x
	}
	design := stat(0, bucketDesign, r.Handoffs.Design)
	until := end
	if len(plan.bounds) > 0 {
		until = plan.bounds[0].start
	}
	before := seconds(first, until)
	design.Seconds, design.Running = &before, out.Running && len(plan.bounds) == 0
	out.Design = &design
	for i, h := range r.Handoffs.Items {
		x := stat(i+1, i, h.Usage)
		x.Req, x.Title, x.To = h.Req, h.Title, h.To
		if q := byReq[h.Req]; q.m.deliveredFrom > 0 && !at[q.m.deliveredFrom].IsZero() {
			start := at[q.m.deliveredFrom]
			x.StartedAt = start.UTC().Format(time.RFC3339)
			switch {
			case !q.ended.IsZero():
				v := seconds(start, q.ended)
				x.Seconds = &v
			case unfinished(q.state):
				v := seconds(start, asOf)
				x.Seconds, x.Running = &v, true
			}
		}
		out.Rounds = append(out.Rounds, x)
	}
	rest := stat(-1, bucketUnattributed, r.Handoffs.Unattributed)
	if you[bucketUnattributed] > 0 || inside[bucketUnattributed] > 0 || rest.Tokens != nil && *rest.Tokens != (tokenUsage{}) {
		out.Unattributed = &rest
	}
	return out
}

const chartCells = 40

// printRoundStat 在用量行下面写本段的用时与条数；x 为 nil 时不写。
func (a *app) printRoundStat(x *RoundStat, timed bool) {
	if x == nil {
		return
	}
	count := func(c UsageCount) string {
		switch {
		case c.N == nil:
			return "—"
		case c.LowerBound:
			return "≥" + strconv.Itoa(*c.N)
		}
		return strconv.Itoa(*c.N)
	}
	line := fmt.Sprintf(L("你 %s，组内 %s"), count(x.You), count(x.Team))
	if timed {
		line = fmt.Sprintf(L("用时 %s，"), spent(x.Seconds)) + line
	}
	a.outf("     %s\n", line)
}

func spent(n *int64) string {
	if n == nil {
		return L("不可用")
	}
	return humanDuration(n)
}

// printTimeline 画时间图：每轮一行，看得出哪几轮同时进行、中间哪里空着。
func (a *app) printTimeline(x *TaskTiming) {
	start, err := time.Parse(time.RFC3339, x.StartedAt)
	if err != nil || x.Total == nil || *x.Total <= 0 || len(x.Rounds) == 0 {
		return
	}
	total := time.Duration(*x.Total) * time.Second
	bar := func(spans []timeRange) string {
		var b strings.Builder
		for i := range chartCells {
			from, to := start.Add(total*time.Duration(i)/chartCells), start.Add(total*time.Duration(i+1)/chartCells)
			cell := "·"
			if slices.ContainsFunc(spans, func(s timeRange) bool { return s.from.Before(to) && s.to.After(from) }) {
				cell = "█"
			}
			b.WriteString(cell)
		}
		return b.String()
	}
	type line struct{ label, bar, spent string }
	var lines []line
	for _, r := range x.Rounds {
		at, err := time.Parse(time.RFC3339, r.StartedAt)
		if err != nil || r.Seconds == nil {
			continue
		}
		// 不到一秒也占一格。
		end := at.Add(max(time.Duration(*r.Seconds)*time.Second, time.Second))
		lines = append(lines, line{fmt.Sprintf(L("第 %d 轮 %s"), r.N, r.To), bar([]timeRange{{at, end}}), spent(r.Seconds)})
	}
	if len(x.reviews) > 0 {
		v := unionSeconds(slices.Clone(x.reviews))
		lines = append(lines, line{L("审查"), bar(x.reviews), humanDuration(&v)})
	}
	width := 0
	for _, l := range lines {
		width = max(width, textWidth(l.label))
	}
	a.outf("%s\n", L("时间图"))
	for _, l := range lines {
		a.outf("  %s%s %s %s\n", l.label, strings.Repeat(" ", width-textWidth(l.label)), l.bar, l.spent)
	}
	end := humanDuration(x.Total)
	a.outf("  %s 0%s%s\n", strings.Repeat(" ", width), strings.Repeat(" ", max(chartCells-1-len(end), 1)), end)
}
