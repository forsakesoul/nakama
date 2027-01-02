package main

// 把面板内存里的数据整理成排版用的内容。只读内存。

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// taskLabel 是“目标｜进展”。
func (p *panel) taskLabel(r *panelRow) (text, tail, code string) {
	text, tail, code = p.taskText(r)
	if b := r.brief(); b != nil && b.progress != "" && r.cur().title != "" {
		text += string(rune(0xff5c)) + b.progress
	}
	return text, tail, code
}

// hostBlocked 是宿主报受阻且屏幕没回到输入框。
func (m *memberView) hostBlocked() bool { return m.Status == "blocked" && m.wait != waitComposer }

// blockedMembers 是列表和详情要提示“受阻”的成员：认不出它在等什么，不进“需要你”。复查中的先不提示。
func (r *panelRow) blockedMembers() (keys []string) {
	if r.live == nil || r.live.view == nil || r.live.err != "" {
		return nil
	}
	for _, m := range r.live.view.Members {
		if m.hostBlocked() && !m.awaiting && !m.maybe && !m.gone() && !r.unsettled(&m) && r.disk.rest[m.Key] == nil {
			keys = append(keys, m.Key)
		}
	}
	return keys
}

// blockedText 是列表里的短提示。
func blockedText(who []string) string {
	if len(who) > 1 {
		return fmt.Sprintf(L("%s 等 %d 人受阻"), who[0], len(who))
	}
	return fmt.Sprintf(L("%s 受阻"), who[0])
}

// longBlockedText 是详情里的受阻提示。
func longBlockedText(who []string) string {
	return fmt.Sprintf(L("%s 受阻，到它的窗口看看"), strings.Join(who, " "))
}

// addBlocked 在别的提示后面接受阻提示，免得它被盖掉；放不下时先截掉的是它。已经写到的成员不再写。
func (r *panelRow) addBlocked(text string, hint func([]string) string) string {
	who := slices.DeleteFunc(r.blockedMembers(), func(k string) bool {
		return strings.Contains(text, fmt.Sprintf(L("%s 受阻"), k))
	})
	if len(who) == 0 {
		return text
	}
	return text + " · " + hint(who)
}

// needLine 是详情开头的一句：现在要不要用户管。确实读清楚、没人卡住时才写不用管。
func (r *panelRow) needLine() span {
	g, text := r.classify()
	text = clean(text)
	with := func(s string) string { return r.addBlocked(s, longBlockedText) }
	switch {
	case g == groupNeedYou:
		return span{with(fmt.Sprintf(L("要你处理：%s"), text)), styleNeed}
	case g == groupStalled:
		return span{with(fmt.Sprintf(L("停住：%s"), text)), "38;5;179"}
	case g == groupDone:
		return span{with(L("做完了，打开看一眼")), ""}
	case g == groupClosed || g == groupUnknown || g == groupLoading:
		_, text = r.describe()
		return span{clean(text), styleDim}
	case len(r.needs()) > 0 || r.restBroken():
		return span{with(fmt.Sprintf(L("留意：%s"), text)), ""}
	}
	// 有消息没送到要去某个成员那里处理时，不写“不用你管”。
	if who, unsent := r.resenders(); unsent > 0 {
		if g != groupIdle {
			text = unsentText(who, unsent)
		}
		return span{with(fmt.Sprintf(L("留意：%s"), text)), ""}
	}
	blocked := r.blockedMembers()
	var unread []string
	if r.live != nil && r.live.view != nil {
		for _, m := range r.live.view.Members {
			mark, _ := r.mark(m.Key)
			switch {
			case mark == "z" || m.gone():
			case mark == "?" || r.unsettled(&m):
				unread = append(unread, m.Key)
			}
		}
		unread = append(unread, r.uncollected()...)
	}
	b := r.brief()
	switch {
	case len(blocked) > 0:
		return span{fmt.Sprintf(L("留意：%s"), longBlockedText(blocked)), ""}
	case len(unread) > 0:
		return span{fmt.Sprintf(L("读不到 %s 的状态"), strings.Join(unread, " ")), ""}
	case b == nil || !b.complete:
		return span{L("记录没读全，暂时说不准"), styleDim}
	}
	return span{L("现在不用你管"), styleDim}
}

func spentText(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return durText(int64(max(0, panelNow().Sub(t)) / time.Second))
}

func heldText(state string) string {
	if state == "PAUSED" {
		return L("暂停")
	}
	return L("受阻")
}

// boardMember 是一个成员此刻的色块、在做什么和做了多久。
func (p *panel) boardMember(r *panelRow, key string) boardMember {
	out := boardMember{key: key, state: stateLoading, icon: iconLoading}
	set := func(s boardState) { out.state, out.icon = s, boardIcon(s) }
	if r.live == nil || r.live.view == nil || r.live.err != "" {
		if r.live != nil {
			set(stateUnknown)
		}
		out.what = r.memberState(key)
		return out
	}
	b := r.brief()
	var asked briefDoing
	var held []briefHeld
	working := false
	if b != nil {
		asked, working = r.doing(key)
		for _, h := range b.held {
			if h.member == key {
				held = append(held, h)
			}
		}
	}
	does := func() {
		switch {
		case working:
			out.what, out.age = clean(asked.title), spentText(asked.since)
		case len(held) > 0:
			out.what = heldText(held[0].state) + " · " + clean(held[0].title)
		case r.member(key).hostBlocked():
			out.what = L("受阻")
		case key == ownerKey:
			out.what = L("统筹")
		default:
			out.what = L("工作中")
		}
	}
	// 状态只按 mark/memberState 判一次：身份没核实、收起没做完的，不再往下看它在做什么。
	mark, _ := r.mark(key)
	m := r.member(key)
	x := r.disk.rest[key]
	switch {
	case m == nil:
		set(stateUnknown)
		out.what = r.memberState(key)
	case x != nil && x.Phase != "rested" && !m.gone():
		set(stateUnknown)
		out.what = r.memberState(key)
	case mark == "z":
		set(stateRested)
		out.what = r.memberState(key)
	case m.gone():
		set(stateClosed)
		if r.notFound() {
			set(stateUnknown)
		}
		out.what = r.memberState(key)
	case mark == "?" || m.Binding == "unverified" || m.unproven:
		set(stateUnknown)
		out.what = r.memberState(key)
	case m.awaiting || m.maybe:
		set(stateYou)
		out.need = true
		switch {
		case m.maybe && !m.awaiting:
			out.what = L("可能在等你授权")
		case m.wait == waitAuthorize:
			out.what = L("授权对话框开着")
		case m.wait == waitAnswer:
			out.what = L("在问你问题")
		default:
			out.what = L("对话框等你答复")
		}
	case m.Binding != "bound" || m.Status == "unknown": // 会话变过、又没有对话框：等接回
		set(stateUnknown)
		out.what = r.memberState(key)
	case slices.Contains(r.stalled(), key):
		set(stateStalled)
		out.stalled = true
		does()
	case m.Status == "working":
		set(stateBusy)
		switch {
		case key[0] == 'A':
			out.icon = iconReview
		case r.cur().rework > 0 && key[0] == 'W':
			out.icon = iconFix
		default:
			out.icon = iconRun
		}
		does()
		if m.Background {
			// 手上的事知道就写它，后面注明；不知道的只注明。
			if working || len(held) > 0 {
				out.after = backgroundText()
			} else {
				out.what = backgroundText()
			}
		}
	case m.hostBlocked():
		set(stateBlocked)
		does()
	default:
		set(stateIdle)
		var others []string
		if key == ownerKey && b != nil {
			for _, k := range r.disk.team.members() {
				if _, ok := r.doing(k); ok && k != key {
					others = append(others, k)
				}
			}
		}
		switch {
		case working || len(held) > 0:
			does()
		case len(others) > 0:
			out.icon = iconWait
			out.what = fmt.Sprintf(L("在等 %s"), strings.Join(others, " "))
		default:
			out.what = L("没有手上的活")
		}
	}
	return out
}

// boardNote 是两行一项的第二行。等你、停住、进行中有；别的分组只在没送到和受阻同时有时写，
// 状态列太窄，放不下两件事。
func (p *panel) boardNote(r *panelRow, g panelGroup, status string) (note boardNote) {
	_, unsent := r.resenders()
	both := unsent > 0 && len(r.blockedMembers()) > 0
	if g != groupNeedYou && g != groupStalled && g != groupBusy {
		if both {
			note.lead = span{clean(status), ""}
		}
		return note
	}
	// 读不全或还是上次的结果时，状态那句照样要看得到。
	fallback := boardNote{lead: span{clean(status), ""}}
	if r.disk.team == nil || r.live == nil || r.live.view == nil || r.live.err != "" {
		return fallback
	}
	type doing struct {
		boardDoing
		since time.Time
	}
	var all []doing
	b := r.brief()
	stalled := r.stalled()
	var blocked []string
	if g == groupBusy {
		blocked = r.blockedMembers()
	}
	for _, key := range r.disk.team.members() {
		if slices.Contains(blocked, key) {
			continue // 开头已经写了受阻，它手上那件不再像在干活一样列出
		}
		m := p.boardMember(r, key)
		d := doing{boardDoing: boardDoing{key: key, text: m.what, after: m.after, age: m.age, need: m.need}}
		if b != nil {
			asked, _ := r.doing(key)
			d.since = asked.since
		}
		switch g {
		case groupNeedYou:
			if !m.need {
				continue
			}
		case groupStalled:
			if !slices.Contains(stalled, key) {
				continue
			}
			at := d.since
			if x := r.member(key); x != nil && x.Stalled != nil && !x.Stalled.since.IsZero() {
				at = x.Stalled.since
			}
			note.tail, d.age = fmt.Sprintf(L("停了 %s，到它的窗口查看"), spentText(at)), ""
		default:
			busy := m.state == stateBusy || m.state == stateBlocked
			if b != nil && m.state == stateIdle {
				_, asked := r.doing(key)
				busy = asked || slices.ContainsFunc(b.held, func(h briefHeld) bool { return h.member == key })
			}
			if !busy {
				continue
			}
		}
		d.tag = p.target(hitTarget{kind: hitMember, sel: panelSel{key: r.key, member: key}})
		all = append(all, d)
	}
	// 最近开始的先写，放不下时留下的是它们。
	slices.SortStableFunc(all, func(a, b doing) int { return b.since.Compare(a.since) })
	for _, d := range all {
		note.pieces = append(note.pieces, d.boardDoing)
	}
	switch g {
	case groupNeedYou:
		if len(note.pieces) == 0 {
			return fallback
		}
		note.tail = L("到它的窗口处理")
	case groupStalled:
		if len(note.pieces) == 0 {
			return fallback
		}
	default:
		// 受阻这类要留意的提示排在最前。
		switch {
		case both || len(r.needs()) > 0 || r.restBroken():
			note.lead = fallback.lead
		case len(note.pieces) == 0 && len(blocked) == 0:
			return fallback
		case r.cur().rework > 0:
			note.lead = span{fmt.Sprintf(L("第 %d 次返工"), r.cur().rework), ""}
		}
		// 状态那句里已经带了受阻的，不再在前面写一遍。
		if len(blocked) > 0 && !strings.Contains(note.lead.text, blockedText(blocked)) {
			text := blockedText(blocked)
			if note.lead.text != "" {
				text += " · " + note.lead.text
			}
			note.lead = span{text, note.lead.code}
		}
	}
	return note
}

// boardItems 把列表项整理成排版用的内容。
func (p *panel) boardItems() (out []boardItem) {
	for _, e := range p.entries() {
		if e.header > 0 {
			code := styleBold
			if e.group == groupNeedYou {
				code += ";" + styleNeed
			}
			out = append(out, boardItem{header: span{fmt.Sprintf("%s%s %d", p.emoji(groupEmoji(e.group)), p.headerName(e.group), e.header), code}})
			continue
		}
		it := boardItem{selected: p.sel.key == e.sel.key && p.sel.more == e.sel.more}
		it.tag = p.target(hitTarget{kind: hitRow, sel: e.sel})
		if e.hidden > 0 {
			it.more = fmt.Sprintf(L("还有 %d 个，按回车展开"), e.hidden)
			out = append(out, it)
			continue
		}
		r := p.rows[e.sel.key]
		g, status := r.describe()
		task, tail, taskCode := p.taskLabel(r)
		nameCode, statusCode := "", ""
		switch g {
		case groupNeedYou:
			statusCode = styleNeed
		case groupClosed:
			nameCode, taskCode, statusCode = styleGray, styleGray, styleGray
		}
		row := &boardRow{group: g, missing: g == groupClosed && r.notFound(), status: span{clean(status), statusCode}, name: span{task, taskCode}, tail: tail}
		if n := p.teamNumber(e.sel.key); n > 0 {
			row.number = strconv.Itoa(n)
		}
		row.project = span{clean(r.disk.project), tagged(nameCode, p.target(hitTarget{kind: hitTeam, sel: e.sel}))}
		cost := unknownValue
		if u := r.teamUsage(); u != nil {
			cost = costText(u.UsageAmount)
		}
		row.time = span{r.totalTime(), styleDim}
		row.cost = p.number(g == groupBusy, r.flashID()+"cost", cost, styleDim)
		row.note = p.boardNote(r, g, status)
		// 第一行写过的任务名，第二行不再写一遍。
		for i := range row.note.pieces {
			if d := &row.note.pieces[i]; d.text == task {
				d.text, d.after = d.after, ""
			}
		}
		it.row = row
		out = append(out, it)
	}
	return out
}

// boardDetail 是选中编组的右栏内容。
func (p *panel) boardDetail(r *panelRow) boardDetail {
	g, _ := r.classify()
	title := clean(r.disk.project)
	if n := p.teamNumber(r.key); n > 0 {
		title = numberText(n) + " · " + title
	}
	if task, tail, _ := p.taskLabel(r); task != "" {
		title += " · " + task + tail
	}
	d := boardDetail{state: groupState(g), title: title, need: r.needLine()}
	if g == groupClosed && r.notFound() {
		d.state = stateUnknown
	}
	for _, key := range r.disk.team.members() {
		m := p.boardMember(r, key)
		m.cost = span{costText(r.memberUsage(key).UsageAmount), styleGray}
		m.tag = p.target(hitTarget{kind: hitMember, sel: panelSel{key: r.key, member: key}})
		if m.selected = p.sel.member == key; m.selected {
			var more []string
			if role := r.disk.team.role(key); role != nil {
				if name := engineName(role.Engine); name != "" {
					more = append(more, name)
				}
			}
			more = append(more, fmt.Sprintf("%s %s", L("你发给它"), countText(r.memberUsage(key).Talks)))
			if why := p.aliasNote(r, key); why != "" {
				more = append(more, why)
			}
			m.more = strings.Join(more, " · ")
		}
		d.members = append(d.members, m)
	}
	if p.sel.member != "" {
		d.foot = r.idLine()
	}
	d.rounds = func(w, body int) []string { return p.roundTable(r, w, body) }
	// 右栏窄时不让费用单独掉到下一行：先去掉 token 那一段。
	d.totals = func(w int) []string {
		out := p.totals(r, w, true)
		if len(out) > 1 {
			out = p.totals(r, w, false)
		}
		return out
	}
	if b := r.brief(); b != nil {
		d.old = len(b.old)
	}
	return d
}

func (p *panel) look() boardLook {
	if p.dumb {
		return boardLook{icons: iconsNone}
	}
	look := boardLook{icons: p.settings.icons}
	if p.scene.motion && p.mouse.on && !p.noColor {
		look.move = p.moveIcon
	}
	return look
}

// boardList 排出列表；放不下时先去掉空行。
func (p *panel) boardList(w, room int) boardList {
	items := p.boardItems()
	if len(items) == 0 {
		text := L("（没有匹配的编组）")
		if len(p.rows) == 0 {
			text = p.emoji("🌱") + L("（暂无编组）按 m 建组")
		}
		return boardList{lines: []boardLine{{text: fit(text, w)}}, from: -1}
	}
	open := ""
	if p.mouse.on {
		open = p.enterLabel()
	}
	list := boardRows(p, w, p.look(), items, true, open)
	if len(list.lines) > room {
		list = boardRows(p, w, p.look(), items, false, open)
	}
	return list
}

// boardWide 是两栏时顶部与底部之间的 room 行，从屏幕第 row 行起。
func (p *panel) boardWide(w, room, row int) []string {
	left, right := boardSplit(w)
	var lines []boardLine
	if p.sceneTheme() != themeNone && room >= panelSeaRoom {
		lines = []boardLine{{text: p.sea(row, left)}}
	}
	list := p.boardList(left, room-len(lines))
	p.offset = list.scroll(p.offset, room-len(lines))
	lines = append(lines, list.lines[p.offset:]...)
	var side []string
	switch r := p.selected(); {
	case p.broken() != nil:
		b := p.broken()
		side = []string{p.line(right, span{clean(b.disk.project) + " · " + L("状态文件读不出"), styleBold}), p.line(right, span{clean(b.disk.err), styleDim})}
	case r != nil:
		d := p.boardDetail(r)
		out, scene := boardSide(p, right, room, p.look(), d)
		side = out
		if scene > 0 {
			g, _ := r.classify()
			spec := sceneSpec{state: sceneOf(g), width: right, height: scene, theme: p.sceneTheme()}
			if view := p.scene.view(row+len(side)+1, left+panelColumnGap, spec); view != nil {
				side = append(append(side, ""), view...)
			}
		}
	}
	return boardJoin(p, lines, side, left, room)
}

func sceneOf(g panelGroup) sceneState {
	switch g {
	case groupNeedYou:
		return sceneYou
	case groupBusy:
		return sceneOn
	case groupStalled:
		return sceneStop
	case groupDone:
		return sceneNew
	case groupClosed:
		return sceneClosed
	}
	return sceneIdle
}

// boardTop 是结论行的内容；数的是搜索范围内、筛选之前的编组。
func (p *panel) boardTop(w int) boardTop {
	top := boardTop{title: span{p.emoji("🤝") + "Nakama", styleBold}}
	n := map[panelGroup]int{}
	for _, r := range p.rows {
		if p.matchesSearch(r) {
			g, _ := r.classify()
			n[g]++
		}
	}
	for _, g := range []panelGroup{groupNeedYou, groupDone, groupBusy, groupStalled, groupUnknown, groupIdle, groupClosed} {
		c := boardCount{group: g, n: n[g]}
		if g == groupClosed && p.headerName(g) != groupName(g) {
			c.name = p.headerName(g)
		}
		if n[g] > 0 || p.filtered && p.filter == g {
			c.tag = p.target(hitTarget{kind: hitFilter, group: g})
		}
		top.counts = append(top.counts, c)
	}
	top.filtered, top.filter = p.filtered, p.filter
	if w >= panelMidWidth {
		top.today = fmt.Sprintf(L("今天 %s · %s"), tokensText(p.today), costText(p.today))
	}
	right := "/ " + L("搜索")
	searching := p.mode == modeSearch || p.search != ""
	if searching {
		right = "/ " + clean(p.search)
		if p.mode == modeSearch {
			right += "_"
		}
		top.right = []span{{right, ""}}
	} else {
		top.right = []span{p.button(right, "/", styleDim)}
	}
	if state := p.liveness(); state.text != "" {
		top.right = append(top.right, span{"   ", ""}, state)
	}
	return top
}
