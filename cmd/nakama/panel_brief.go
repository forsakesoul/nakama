package main

// 面板摘要：后台采集时从台账和实时状态算好，挂在 panelLive 上。装上后只读，画面只取它，不再读盘。

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// “做完了”的时间窗：结清后先等一分钟，避免回报之间的空档误报；一天后当作普通空闲。
const (
	panelDoneSettle = time.Minute
	panelDoneTTL    = 24 * time.Hour
)

// waitReason 挂在 memberView 上（成员状态会被订阅事件单独改写，不进摘要），是成员停在什么样的对话框上。只认有真实画面样本的；认不出是 waitUnknown。
type waitReason int

const (
	waitUnknown   waitReason = iota // 通用提示
	waitAuthorize                   // 等授权
	waitAnswer                      // 等回答
)

// panelBrief 只描述事实；分组、多久前、看没看过由画面按当时的时间判断。
// live 为 nil、live.brief 为 nil（缓存行、首屏、读不到）时，画面不得显示“做完了”“停住”。
type panelBrief struct {
	// complete：全部任务台账读得全，且成员状态全部确知。为 false 时不推断“做完了”“停住”。
	complete bool

	// doing：成员 → 已送达、仍 WAITING 的执行请求里最近首次送达的一条。
	// 没有条目而成员在工作时，Owner 显示“统筹”，其他显示“工作中”。
	doing map[string]briefDoing
	// held：暂停或受阻的执行请求，按送达先后，另列。
	held []briefHeld
	// old：旧的未结。同一成员之后又收到送达的执行交接时，它更早的未结执行请求（任何状态）都算；
	// 受阻的请求另外在非当前任务、或受阻之后成员又收到执行交接时也算。不占状态、不算待办、
	// 不进 doing、held、responsible、“需要你”和回车目标；详情列“另有 N 条旧的未结”，状态照实写。键是请求号。
	old map[string]briefHeld

	// goal 是当前任务第一条已送达执行交接的标题，progress 是最近一条的；两者相同时 progress 为空。
	// 没有带 handoff 的派单时两者都空，画面用原来的任务标题。已去动作前缀，跨仓已脱敏。
	goal, progress string

	// completed 是最近一次完成事件（有效业务请求由未结转为已回复且回报送达）；没有则为 nil。
	// 空闲与做完了的“多久前”和排序都用它的 at。
	completed *briefDone
	// pending：某个任务还有待办（未结请求、未送达、跨组未结），old 里的不算。
	pending bool
	// lastRow 是全部任务台账最后一行的时间，没有完成事件时排序用。
	lastRow time.Time

	// responsible：带已送达 WAITING 请求的成员。是否整组停住由 stalled() 按成员当前状态算。
	responsible []string

	// rounds：当前任务里需要改显示的轮次，键是该轮请求号。没有条目的按 usage 原样显示。
	rounds map[string]briefRound
}

// briefDoing 的 title 已去动作前缀；since 是首次送达那一行的时间。
type briefDoing struct {
	req, title string
	since      time.Time
}

// briefHeld 是一条暂停或受阻的请求。state 照台账写：BLOCKED | PAUSED。
type briefHeld struct {
	task, req, member, title, state string
}

// briefDone 的 key 区分完成事件：编组 ID、任务、同一秒结清的请求号。seen.json 记的就是它。
type briefDone struct {
	key string
	at  time.Time
}

// briefRound：同一 Worker 后面已有送达的轮次，而这一轮没结。不走秒、不打勾、不写完成。
// replaced 表示台账有 replaces 明确指向它（写“已由后一轮接替”），否则写“未结”。
// until 是下一轮送达时刻，用时算到这里。
type briefRound struct {
	replaced bool
	until    time.Time
}

// businessRequest 是要成员干活的请求：催办、恢复控制和取消请求不算。
func businessRequest(m message) bool {
	return isRequest(m) && m.Fields["execution_request"] == "" && m.Fields["resumes"] == "" && m.Fields["cancels"] == ""
}

// buildBrief 在后台采集里调用：每本台账读一次。v 是同一次采集的结果。
func (a *app) buildBrief(t *Team, v *teamView) *panelBrief {
	b := &panelBrief{complete: len(v.UnreadTasks) == 0}
	// 放在最后算：哪些请求是旧的要读完全部台账才知道。
	defer func() {
		for _, task := range v.Tasks {
			b.pending = b.pending || slices.ContainsFunc(task.Items, func(it reportItem) bool {
				_, old := b.old[it.Req]
				return !it.Settled && !old
			})
		}
	}()
	if !taskDirUsable(t) {
		b.complete = b.complete && t.TaskDir == ""
		return b
	}
	type handoff struct {
		task, req, to, title, state string
		at                          time.Time
		row                         int
		replaces                    []string
	}
	type unsettled struct {
		briefHeld
		execution, cross bool
		sent, blocked    time.Time // 首次送达、受阻回报
	}
	var (
		current     taskPick
		handoffs    []handoff
		open        []unsettled
		latest      = map[string]time.Time{} // 成员 → 最新一条执行交接的送达时间
		doneAt      time.Time
		doneReqs    []string
		responsible = map[string]bool{}
	)
	b.doing = map[string]briefDoing{}
	for _, name := range a.taskNames(t) {
		raw := readLedger(filepath.Join(t.TaskDir, name))
		a.pickTask(&current, t, filepath.Join(t.TaskDir, name), name, raw)
		rows := a.shownRows(t, a.visibleRows(t, raw))
		at := rowTimes(rows)
		for _, when := range at {
			if when.After(b.lastRow) {
				b.lastRow = when
			}
		}
		last, order, delivered := indexLedger(rows)
		for _, q := range a.requestStates(t, rows, last, order, delivered) {
			m := q.m
			sent := at[m.deliveredFrom]
			execution := isExecutionHandoff(m.message)
			if execution && m.deliveredFrom > 0 {
				handoffs = append(handoffs, handoff{name, m.Req, m.To, taskName(m.Title), q.state, sent, m.deliveredFrom, splitReqs(m.Fields["replaces"])})
				if sent.After(latest[m.To]) {
					latest[m.To] = sent
				}
			}
			if !businessRequest(m.message) {
				continue
			}
			switch {
			case unfinished(q.state):
				x := unsettled{briefHeld: briefHeld{name, m.Req, m.To, taskName(m.Title), q.state}, execution: execution, cross: isCross(m.To), sent: sent}
				if n := len(q.spans); q.state == "BLOCKED" && n > 0 {
					x.blocked = q.spans[n-1].to
				}
				open = append(open, x)
			case !isCross(m.To) && q.state == "REPLIED" && q.settled > 0 && !at[q.settled].IsZero():
				switch when := at[q.settled]; {
				case when.After(doneAt):
					doneAt, doneReqs = when, []string{m.Req}
				case when.Equal(doneAt):
					doneReqs = append(doneReqs, m.Req)
				}
			}
		}
	}
	// 旧的要等全部任务读完才能判断。时间读不出就不降级。
	for _, x := range open {
		after := func(when time.Time) bool { return !when.IsZero() && latest[x.member].After(when) }
		if x.execution && after(x.sent) || x.state == "BLOCKED" && (x.task != current.name || after(x.blocked)) {
			if b.old == nil {
				b.old = map[string]briefHeld{}
			}
			b.old[x.req] = x.briefHeld
			continue
		}
		switch {
		case x.state != "WAITING":
			b.held = append(b.held, x.briefHeld)
		case !x.cross && !x.sent.IsZero():
			responsible[x.member] = true
			if x.member != ownerKey && !x.sent.Before(b.doing[x.member].since) {
				b.doing[x.member] = briefDoing{x.req, x.title, x.sent}
			}
		}
	}
	for k := range responsible {
		b.responsible = append(b.responsible, k)
	}
	slices.Sort(b.responsible)
	if !doneAt.IsZero() {
		slices.Sort(doneReqs)
		b.completed = &briefDone{key: t.TeamID + "/" + strings.Join(doneReqs, ","), at: doneAt}
	}
	mine := slices.DeleteFunc(handoffs, func(x handoff) bool { return x.task != current.name })
	slices.SortStableFunc(mine, func(x, y handoff) int { return cmp.Compare(x.row, y.row) })
	if len(mine) > 0 {
		b.goal = mine[0].title
		if last := mine[len(mine)-1].title; last != b.goal {
			b.progress = last
		}
	}
	for i, h := range mine {
		var next, replacement *handoff
		for j := i + 1; j < len(mine); j++ {
			if next == nil && mine[j].to == h.to {
				next = &mine[j]
			}
			if slices.Contains(mine[j].replaces, h.req) {
				replacement = &mine[j]
			}
		}
		switch {
		case h.state == "SUPERSEDED" && replacement != nil:
			b.round(h.req, briefRound{replaced: true, until: replacement.at})
		case next != nil && unfinished(h.state):
			b.round(h.req, briefRound{until: next.at})
		}
	}
	return b
}

func (b *panelBrief) round(req string, x briefRound) {
	if b.rounds == nil {
		b.rounds = map[string]briefRound{}
	}
	b.rounds[req] = x
}

// brief 只在实时结果读全时可用；缓存行、首屏和读不到都是 nil。
func (r *panelRow) brief() *panelBrief {
	if r.live == nil || r.live.err != "" || r.live.view == nil {
		return nil
	}
	return r.live.brief
}

// presentMembers 是仍在运行的成员（收起的没有进程）。known 为 false 表示有人状态不明或 pane 已关。
func (r *panelRow) presentMembers() (out []memberView, known bool) {
	known = true
	for _, m := range r.live.view.Members {
		if r.disk.rest[m.Key] != nil {
			continue
		}
		if m.gone() || m.unproven || m.Binding == "unverified" || m.Status == "unknown" || m.Status == "" {
			known = false
		}
		out = append(out, m)
	}
	return out, known
}

// isOld 表示这条请求归在“旧的未结”里。
func (r *panelRow) isOld(req string) bool {
	b := r.brief()
	if b == nil {
		return false
	}
	_, old := b.old[req]
	return old
}

// stalled 返回整组停住时停滞的成员：带着请求的人全部停滞，且没有人在干活。有未知就不推断。
func (r *panelRow) stalled() []string {
	b := r.brief()
	if b == nil || !b.complete || len(b.responsible) == 0 {
		return nil
	}
	members, known := r.presentMembers()
	if !known || slices.ContainsFunc(members, func(m memberView) bool { return m.Status == "working" }) {
		return nil
	}
	for _, key := range b.responsible {
		if !slices.ContainsFunc(members, func(m memberView) bool {
			if m.Key != key || m.Stalled == nil {
				return false
			}
			// 停滞提示按最早的未结请求起算；它是旧的时，改看在做的这条送达了多久。
			return !r.isOld(m.Stalled.Req) || panelNow().Sub(b.doing[key].since) >= stallThreshold
		}) {
			return nil
		}
	}
	return b.responsible
}

// done 表示这一组有一件还没看过的完成：全部任务无待办、全员确证空闲、结清满一分钟且不到一天。
func (r *panelRow) done() bool {
	b := r.brief()
	if b == nil || !b.complete || b.pending || b.completed == nil {
		return false
	}
	members, known := r.presentMembers()
	if !known || len(members) == 0 || slices.ContainsFunc(members, func(m memberView) bool { return m.Status != "idle" && m.Status != "done" }) {
		return false
	}
	age := panelNow().Sub(b.completed.at)
	return age >= panelDoneSettle && age < panelDoneTTL && !r.seen.has(r.key, *b.completed)
}

// effective 是空闲、做完了两组排序和“多久前”共用的时间；completed 表示它是完成时间。
func (r *panelRow) effective() (at time.Time, completed bool) {
	if b := r.brief(); b != nil {
		switch {
		case b.completed != nil && !b.pending:
			return b.completed.at, true
		case !b.lastRow.IsZero():
			return b.lastRow, false
		}
		return r.disk.mod, false
	}
	switch {
	case !r.disk.done.IsZero():
		return r.disk.done, true
	case !r.disk.at.IsZero():
		return r.disk.at, false
	}
	return r.disk.mod, false
}

// taskGoal 是任务列显示的标题。
func (r *panelRow) taskGoal() string {
	if b := r.brief(); b != nil && b.goal != "" {
		return b.goal
	}
	return taskName(r.disk.title)
}

// waitText 按认出的对话框说明在等什么；认不出用通用提示。
func (r *panelRow) waitText(member string) string {
	if m := r.member(member); m != nil {
		switch m.wait {
		case waitAuthorize:
			return fmt.Sprintf(L("到 %s 的窗口授权"), member)
		case waitAnswer:
			return fmt.Sprintf(L("到 %s 的窗口回答问题"), member)
		}
	}
	return ""
}

// dialogReason 只在 awaitingUser 认出对话框后调用，按采过样的脚注区分两种。
func dialogReason(screen string) waitReason {
	plain := strings.TrimRight(composerSGR.ReplaceAllString(strings.ReplaceAll(screen, "\r\n", "\n"), ""), " \n")
	footer := strings.TrimSpace(plain[strings.LastIndexByte(plain, '\n')+1:])
	switch {
	case strings.HasPrefix(footer, "Enter to select"):
		return waitAnswer
	case strings.HasPrefix(footer, "Esc to cancel") && strings.Contains(plain, "Do you want to "):
		return waitAuthorize
	}
	return waitUnknown
}
