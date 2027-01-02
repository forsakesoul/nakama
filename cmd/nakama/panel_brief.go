package main

// 面板摘要：后台采集时从台账和实时状态算好，挂在 panelLive 上。装上后只读，画面只取它，不再读盘。

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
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
	waitComposer                    // 报受阻但屏幕已回到输入框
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
	// 受阻的执行交接在非当前任务里也算。不占状态、不算待办、
	// 不进 doing、held、responsible、“需要你”和回车目标；详情列“另有 N 条旧的未结”，状态照实写。键是请求号。
	old map[string]briefHeld

	// current 是归旧之后挑出的当前任务；磁盘标题、时间和用量跟它走。没有时画面沿用磁盘那一份。
	current panelDisk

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

	// inHand 同 doing，但只取还没回过的。
	inHand map[string]briefDoing

	// spent：收件成员之后已写过最终回报（不论送达）的 WAITING 请求。成员没在工作时不算他手上的活，
	// 也不算进 responsible；台账状态、pending 和“做完了”不受影响。
	spent map[string]bool

	// responsible：带已送达 WAITING 请求的成员。是否整组停住由 stalled() 按成员当前状态算。
	responsible []string

	// waiting：成员 → 全部已送达、仍 WAITING 的业务请求，归旧折叠之前的集合；Owner 含收到的跨组请求。
	waiting map[string][]briefHeld

	// rounds：当前任务里需要改显示的轮次，键是该轮请求号。没有条目的按 usage 原样显示。
	rounds map[string]briefRound
}

// askedReq 是一条已送达给本组成员的请求。
type askedReq struct {
	member string
	pos    ledgerPos // 生效位置：首次送达；恢复过的按恢复控制的送达
	done   bool      // 本轮有有效的最终回报，不论送达
	// arrived 是本轮最终回报送到本组 Owner 的位置；没送到、或回给别人的为零值。
	arrived ledgerPos
	// pending 是本轮有效、还没送到的最终回报的请求号。
	pending []string
}

// answers 判断成员回过哪些请求；面板、停滞判断和旧回报归旧都从这里取。
type answers struct{ asked map[string]*askedReq }

// read 读一个任务的台账。归属按收发双方、版本和恢复链判（见 inRound），没送到的回报同样算。
// 作废的不算；没送到的还要像补投那样核对所回的请求，已被取消、替代的回报不会再送，也就不算。
// 早先真正送达过的，请求后来作废也照算。
func (x *answers) read(task string, rows []message, last map[string]ledgerMessage, order []string, delivered []ledgerMessage) {
	at := rowTimes(rows)
	dead, voided := deadRequests(rows), voidedRequests(rows)
	resumed := slices.ContainsFunc(rows, func(m message) bool { return m.Fields["resumes"] != "" })
	reports := map[string][]ledgerMessage{}
	for _, req := range order {
		m := last[req]
		live := !voided[req]
		if m.deliveredFrom == 0 {
			live = !dead[req] && relatedRequestsLive(voided, m.message)
		}
		if finalReport(m.message) && live {
			reports[m.Fields["responds_to"]] = append(reports[m.Fields["responds_to"]], m)
		}
	}
	if x.asked == nil {
		x.asked = map[string]*askedReq{}
	}
	for _, req := range order {
		m := last[req]
		if m.deliveredFrom == 0 || isCross(m.To) || m.Fields["reply"] == "" || m.Fields["status"] != "" || m.Fields["resumes"] != "" {
			continue
		}
		var resume ledgerMessage
		if resumed {
			_, resume = replyStateResume(req, last, delivered, "WAITING")
		}
		row := m.deliveredFrom
		if resume.Req != "" {
			row = resume.deliveredFrom
		}
		q := &askedReq{member: m.To, pos: ledgerPos{at[row], task, row}}
		for _, r := range reports[req] {
			if r.From != m.To || r.To != m.From || !versionAnswers(m.message, r.message, resume.Req == "") || !r.inRound(m, resume) {
				continue
			}
			q.done = true
			switch {
			case r.deliveredFrom == 0:
				q.pending = append(q.pending, r.Req)
			case r.To == ownerKey:
				// 取最晚送达的一份：先登记的可能后送到。零值要单独判，after 遇零值返回 false。
				if pos := (ledgerPos{at[r.deliveredFrom], task, r.deliveredFrom}); q.arrived.at.IsZero() || pos.after(q.arrived) {
					q.arrived = pos
				}
			}
		}
		x.asked[req] = q
	}
}

// later 是同一成员是否有一条严格更晚送达、且满足 ok 的请求；分不清先后的不算。
func (x *answers) later(q *askedReq, ok func(*askedReq) bool) bool {
	for _, next := range x.asked {
		if next.member == q.member && next.pos.after(q.pos) && ok(next) {
			return true
		}
	}
	return false
}

// spent：这条已回过，或者成员回过严格更晚送达给他的请求。
func (x *answers) spent() map[string]bool {
	out := map[string]bool{}
	for req, q := range x.asked {
		if q.done || x.later(q, func(next *askedReq) bool { return next.done }) {
			out[req] = true
		}
	}
	return out
}

func finalReport(m message) bool {
	return (m.Fields["status"] == "DONE" || m.Fields["status"] == "BLOCKED") && m.Fields["responds_to"] != ""
}

// briefOwed 是发给本组 Owner、没送到的最终回报。
type briefOwed struct {
	briefUnsent
	from, answers string
}

// doing 是成员手上的活：在工作时以最新一条为准，没在工作时取还没回过的里面最新的。
func (r *panelRow) doing(key string) (briefDoing, bool) {
	b := r.brief()
	if b == nil {
		return briefDoing{}, false
	}
	if m := r.member(key); m != nil && m.Status == "working" {
		d, ok := b.doing[key]
		return d, ok
	}
	d, ok := b.inHand[key]
	return d, ok
}

func (r *panelRow) spent(req string) bool {
	b := r.brief()
	return b != nil && b.spent[req]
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

// ledgerPos 是请求生效的位置：首次送达；合法恢复过的按恢复控制的送达。同任务同一秒按台账行序。
type ledgerPos struct {
	at   time.Time
	task string
	row  int
}

// after 在分不清先后时返回 false。
func (x ledgerPos) after(y ledgerPos) bool {
	if x.at.IsZero() || y.at.IsZero() {
		return false
	}
	return x.at.After(y.at) || x.at.Equal(y.at) && x.task == y.task && x.row > y.row
}

type briefHandoff struct {
	task, req, to, title, state string
	row                         int // 首次送达行：目标与进展按原派单顺序
	pos                         ledgerPos
	replaces                    []string
	hidden                      bool
}

type briefOpen struct {
	briefHeld
	// execution：执行交接或它的补充；cross：发给别组的。
	execution, handoff, cross, hidden bool
	pos                               ledgerPos
}

// briefUnsent 是一条没送达、对方又不是 Owner 的消息：对方之后收到新的执行交接就算过时。
type briefUnsent struct {
	briefHeld
	sub    string
	pos    ledgerPos
	hidden bool
}

// stillMoving 表示这条没送达的消息还有后续：正在发、后台等着补投，或被 hook 拦下等用户放行、核对。
func (a *app) stillMoving(t *Team, u briefUnsent) bool {
	rows := a.reads.rows(u.sub)
	if hookRejection(rows, u.req) != nil {
		return a.paneDelivery(t, rows, u.req) != submitDone
	}
	return flockHeld(a.attemptLockPath(t.TeamID, u.req)) ||
		u.state == "NOT_SENT" && flockHeld(a.waiterLockPath("resend-"+u.req))
}

// buildBrief 在后台采集里调用：每本台账和收件箱只读一次。
// 拿不准就不下结论：任何一处读不全，complete 为 false。
func (a *app) buildBrief(t *Team) *panelBrief {
	b := &panelBrief{complete: true}
	if !taskDirUsable(t) {
		b.complete = t.TaskDir == ""
		return b
	}
	defer a.once()()
	ents, err := readDir(t.TaskDir)
	if err != nil {
		b.complete = false
	}
	type taskRows struct {
		name, sub string
		rows      []message // 看得到的行
	}
	var (
		tasks       []taskRows
		current     taskPick
		handoffs    []briefHandoff
		open        []briefOpen
		unsent      []briefUnsent
		doneAt      time.Time
		doneReqs    []string
		responsible = map[string]bool{}
		replied     = map[string]bool{}
		said        answers
		owed        []briefOwed
	)
	b.doing, b.inHand = map[string]briefDoing{}, map[string]briefDoing{}
	// 看不到跨组行的观看者：全量行只用来算还有没有待办、读全没有；时间、当前任务、标题只用可见行。
	for _, e := range ents {
		name := e.Name()
		if !e.IsDir() || !taskNameRe.MatchString(name) {
			continue
		}
		sub := filepath.Join(t.TaskDir, name)
		raw, problem := a.reads.checked(sub)
		if problem != (ledgerProblem{}) || lostRows(sub, raw, problem, 0) {
			b.complete = false
		}
		rows := a.shownRows(t, raw)
		at := rowTimes(rows)
		visible := a.visibleRows(t, rows)
		tasks = append(tasks, taskRows{name, sub, visible})
		shown := map[string]bool{}
		for _, m := range visible {
			shown[m.Req] = true
		}
		for _, when := range rowTimes(visible) {
			if when.After(b.lastRow) {
				b.lastRow = when
			}
		}
		last, order, delivered := indexLedger(rows)
		moot := mootRows(rows)
		// 没送到的消息算待办，口径同任务清单。
		for _, req := range order {
			m := last[req].message
			if m.Delivery == "SENT" && m.Fields["responds_to"] != "" {
				replied[m.To+"\x00"+m.Fields["responds_to"]] = true
			}
			if m.Delivery != "NOT_SENT" && m.Delivery != "UNKNOWN" || moot[req] {
				continue
			}
			if peer, _ := splitCross(m.To); isCross(m.To) && a.grantMoot(t, peer, m.Grant) {
				continue
			}
			if kindOf(m.To) == "owner" && !isCross(m.To) && m.Delivery == "NOT_SENT" && finalReport(m) && !isCross(m.From) {
				n := last[req].registered
				owed = append(owed, briefOwed{briefUnsent{briefHeld{name, req, m.To, taskName(m.Title), m.Delivery}, sub, ledgerPos{at[n], name, n}, !shown[req]}, m.From, m.Fields["responds_to"]})
				continue
			}
			if isCross(m.To) || kindOf(m.To) == "owner" {
				b.pending = true
				continue
			}
			n := last[req].registered
			unsent = append(unsent, briefUnsent{briefHeld{name, req, m.To, taskName(m.Title), m.Delivery}, sub, ledgerPos{at[n], name, n}, !shown[req]})
		}
		said.read(name, rows, last, order, delivered)
		for _, q := range a.requestStates(t, rows, last, order, delivered) {
			m := q.m
			handoff := isExecutionHandoff(m.message)
			pos := ledgerPos{at[m.deliveredFrom], name, m.deliveredFrom}
			if !isCross(m.To) {
				if _, resume := replyStateResume(m.Req, last, delivered, "WAITING"); resume.Req != "" {
					pos = ledgerPos{at[resume.deliveredFrom], name, resume.deliveredFrom}
				}
			}
			if handoff && m.deliveredFrom > 0 {
				handoffs = append(handoffs, briefHandoff{name, m.Req, m.To, taskName(m.Title), q.state, m.deliveredFrom, pos, splitReqs(m.Fields["replaces"]), !shown[m.Req]})
			}
			if q.state == "WAITING" && m.deliveredFrom > 0 && !isCross(m.To) && shown[m.Req] && businessRequest(m.message) {
				b.wait(m.To, briefHeld{name, m.Req, m.To, taskName(m.Title), q.state})
			}
			switch {
			case unfinished(q.state):
				x := briefOpen{briefHeld: briefHeld{name, m.Req, m.To, taskName(m.Title), q.state}, handoff: handoff, cross: isCross(m.To), hidden: !shown[m.Req], pos: pos,
					execution: handoff || m.Fields["execution_request"] != "" && kindOf(m.From) == "owner" && !isCross(m.To) && kindOf(m.To) == "worker"}
				open = append(open, x)
			// 跨组请求没有 settled，不会成为完成事件。
			case shown[m.Req] && businessRequest(m.message) && q.state == "REPLIED" && q.settled > 0 && !at[q.settled].IsZero():
				switch when := at[q.settled]; {
				case when.After(doneAt):
					doneAt, doneReqs = when, []string{m.Req}
				case when.Equal(doneAt):
					doneReqs = append(doneReqs, m.Req)
				}
			}
		}
	}
	a.briefInbox(t, b, replied)
	// 旧的要等全部任务读完才能判断；读不全时一条都不降级。
	demote := func(h briefHeld, hidden bool) {
		if hidden {
			return
		}
		if b.old == nil {
			b.old = map[string]briefHeld{}
		}
		b.old[h.req] = h
	}
	// 先归旧，再挑当前任务：归旧的请求不让它所在的任务抢占。
	superseded := func(member, req string, pos ledgerPos) bool {
		return slices.ContainsFunc(handoffs, func(h briefHandoff) bool { return h.to == member && h.req != req && h.pos.after(pos) })
	}
	stale, moving := map[string]bool{}, map[string]bool{}
	for _, u := range unsent {
		if b.complete && superseded(u.member, u.req, u.pos) {
			if !a.stillMoving(t, u) {
				stale[u.req] = true
				demote(u.briefHeld, u.hidden)
				continue
			}
			moving[u.req] = true
		}
		b.pending = true
	}
	// 没送到的回报：同一成员对更晚请求的回报已经送到过 Owner，这条归旧，它回的请求也不再等。
	// 被 hook 拦下或还在补投的不归。
	answered := map[string]bool{}
	for _, u := range owed {
		q, ok := said.asked[u.answers]
		later := ok && q.member == u.from && said.later(q, func(next *askedReq) bool { return next.arrived.after(u.pos) })
		if b.complete && later && !a.stillMoving(t, u.briefUnsent) {
			demote(u.briefHeld, u.hidden)
			answered[u.answers] = true
			continue
		}
		b.pending = true
	}
	gone := maps.Clone(stale)
	maps.Copy(gone, answered)
	for _, x := range open {
		if b.complete && x.execution && !moving[x.req] && superseded(x.member, x.req, x.pos) {
			gone[x.req] = true
		}
	}
	live := func(rows []message) []message {
		// 归旧请求迟到的回报、进度一起去掉，否则它们的时间会让旧任务胜出。
		return slices.DeleteFunc(slices.Clone(rows), func(m message) bool { return gone[m.Req] || gone[m.Fields["responds_to"]] })
	}
	for _, k := range tasks {
		a.pickShown(&current, t, k.sub, k.name, live(k.rows))
	}
	for _, k := range tasks {
		if k.name == current.name {
			b.current = panelDisk{task: k.name}
			b.current.fill(a, t, live(k.rows))
		}
	}
	b.spent = said.spent()
	// 请求里只有执行交接及其补充会归旧。
	for _, x := range open {
		if stale[x.req] {
			continue
		}
		if answered[x.req] {
			demote(x.briefHeld, x.hidden)
			continue
		}
		if b.complete && x.execution && !moving[x.req] && (gone[x.req] || x.handoff && x.state == "BLOCKED" && x.task != current.name) {
			demote(x.briefHeld, x.hidden)
			continue
		}
		b.pending = true
		// 补充和催办不单独列成在做的事。
		if x.execution && !x.handoff || x.hidden {
			continue
		}
		switch {
		case x.state != "WAITING":
			b.held = append(b.held, x.briefHeld)
		case !x.cross && !x.pos.at.IsZero():
			if !b.spent[x.req] {
				responsible[x.member] = true
			}
			if x.member != ownerKey {
				d := briefDoing{x.req, x.title, x.pos.at}
				if !x.pos.at.Before(b.doing[x.member].since) {
					b.doing[x.member] = d
				}
				if !b.spent[x.req] && !x.pos.at.Before(b.inHand[x.member].since) {
					b.inHand[x.member] = d
				}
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
	mine := slices.DeleteFunc(slices.Clone(handoffs), func(x briefHandoff) bool { return x.task != current.name || x.hidden })
	slices.SortStableFunc(mine, func(x, y briefHandoff) int { return cmp.Compare(x.row, y.row) })
	if len(mine) > 0 {
		b.goal = mine[0].title
		if last := mine[len(mine)-1].title; last != b.goal {
			b.progress = last
		}
	}
	for _, h := range mine {
		var next, replacement *briefHandoff
		for j := range mine {
			x := &mine[j]
			if x.to == h.to && x.pos.after(h.pos) && (next == nil || next.pos.after(x.pos)) {
				next = x
			}
			if slices.Contains(x.replaces, h.req) {
				replacement = x
			}
		}
		switch {
		case h.state == "SUPERSEDED" && replacement != nil:
			b.round(h.req, briefRound{replaced: true, until: replacement.pos.at})
		case next != nil && unfinished(h.state):
			b.round(h.req, briefRound{until: next.pos.at})
		}
	}
	return b
}

// briefInbox 看本组收到的跨组请求：没回、没对账算待办，收件箱读不全就不下结论。只带出布尔值。
func (a *app) briefInbox(t *Team, b *panelBrief, replied map[string]bool) {
	dir := filepath.Join(t.TaskDir, inboxDirName)
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return
	} else if err != nil || !realDir(dir) {
		b.complete = false
		return
	}
	rows, problem := a.reads.checked(dir)
	v := a.inboxOf(t, rows, problem, func(_ *Team, rows []message) []message { return rows }, replied)
	// 有正文副本却读不出一行，是丢了记录。
	bodies, err := readDir(dir)
	if v.problem != (ledgerProblem{}) || err != nil || len(rows) == 0 && slices.ContainsFunc(bodies, func(f os.DirEntry) bool { return strings.HasSuffix(f.Name(), ".md") }) {
		b.complete = false
	}
	b.pending = b.pending || len(v.open) > 0 || len(v.unreconciled) > 0
	// 别组 pane 看不到的跨组请求不列；pending 仍按全量算。
	for _, m := range a.visibleRows(t, v.open) {
		// 请求号在各编组里各自编号，跨组的带上来源才分得清。
		title := taskName(m.Title)
		if isCross(m.From) {
			title += fmt.Sprintf(L("（来自 %s）"), m.From)
		}
		b.wait(ownerKey, briefHeld{inboxDirName, m.Req, ownerKey, title, "WAITING"})
	}
}

func (b *panelBrief) wait(member string, h briefHeld) {
	if b.waiting == nil {
		b.waiting = map[string][]briefHeld{}
	}
	b.waiting[member] = append(b.waiting[member], h)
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

// unsettled：这个成员的现状还没确认，面板不能据此说它在干活、停着、做完了或不用管。
func (r *panelRow) unsettled(m *memberView) bool {
	return m.unproven || m.Binding != "bound" || m.Status == "unknown" || m.Status == "" || m.hostBlocked() && r.checking[m.Key]
}

// uncollected 是名册里有、快照里还没有的成员（刚加进来还没采到）；收起的不算。
func (r *panelRow) uncollected() (keys []string) {
	if r.disk.team == nil || r.live == nil || r.live.view == nil {
		return nil
	}
	for _, k := range r.disk.team.members() {
		if r.disk.rest[k] == nil && !slices.ContainsFunc(r.live.view.Members, func(m memberView) bool { return m.Key == k }) {
			keys = append(keys, k)
		}
	}
	return keys
}

// presentMembers 是仍在运行的成员（收起的没有进程）。known 为 false 表示有人状态不明、身份未确证或 pane 已关。
func (r *panelRow) presentMembers() (out []memberView, known bool) {
	known = len(r.uncollected()) == 0
	for _, m := range r.live.view.Members {
		if r.disk.rest[m.Key] != nil {
			// 有收起记录而 pane 没读到的，还不算确认收起。
			known = known && m.PaneClosed != nil
			continue
		}
		if m.gone() || r.unsettled(&m) {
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
			// 停滞结论可能是早先算的：此刻仍要停着，在做的这条也要生效够久（恢复过的从恢复起算）。
			return m.Key == key && m.Stalled != nil && (m.Status == "idle" || m.Status == "done") && panelNow().Sub(b.inHand[key].since) >= stallThreshold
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
		case !b.complete && !b.lastRow.IsZero():
			return b.lastRow, false
		case !b.complete:
			return r.disk.mod, false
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

// cur 是画面上当前任务的那一份：有摘要时跟摘要走，否则用首屏读的磁盘内容。
func (r *panelRow) cur() panelDisk {
	if b := r.brief(); b != nil && b.current.task != "" {
		return b.current
	}
	return r.disk
}

// taskGoal 是任务列显示的标题。
func (r *panelRow) taskGoal() string {
	if b := r.brief(); b != nil && b.goal != "" {
		return b.goal
	}
	return taskName(r.cur().title)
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
