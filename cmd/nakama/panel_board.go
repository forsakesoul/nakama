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
	if b := r.brief(); b != nil && b.progress != "" && r.disk.title != "" {
		text += string(rune(0xff5c)) + b.progress
	}
	return text, tail, code
}

// needLine 是详情开头的一句：现在要不要用户管。
func (r *panelRow) needLine() span {
	g, text := r.classify()
	text = clean(text)
	switch {
	case g == groupNeedYou:
		return span{fmt.Sprintf(L("要你处理：%s"), text), styleNeed}
	case g == groupStalled:
		return span{fmt.Sprintf(L("停住：%s"), text), "38;5;179"}
	case g == groupDone:
		return span{L("做完了，打开看一眼"), ""}
	case g == groupClosed || g == groupUnknown || g == groupLoading:
		_, text = r.describe()
		return span{clean(text), styleDim}
	case len(r.needs()) > 0 || r.restBroken():
		return span{fmt.Sprintf(L("留意：%s"), text), ""}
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
		asked, working = b.doing[key]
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
		case key == ownerKey:
			out.what = L("统筹")
		default:
			out.what = L("工作中")
		}
	}
	mark, _ := r.mark(key)
	m := r.member(key)
	switch {
	case m == nil:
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
	case m.Binding != "bound" || m.Status == "unknown" || m.unproven:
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
		case r.disk.rework > 0 && key[0] == 'W':
			out.icon = iconFix
		default:
			out.icon = iconRun
		}
		does()
		if m.Background {
			out.what = backgroundText()
		}
	case m.Status == "blocked":
		set(stateBlocked)
		does()
	default:
		set(stateIdle)
		var others []string
		if key == ownerKey && b != nil {
			for _, k := range r.disk.team.members() {
				if _, ok := b.doing[k]; ok && k != key {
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

// boardDoings 是列表第二行：要用户管的排前面，只写手上有事的成员。
func (p *panel) boardDoings(r *panelRow) (out []boardDoing) {
	if r.disk.team == nil || r.live == nil || r.live.view == nil || r.live.err != "" {
		return nil
	}
	b := r.brief()
	for _, key := range r.disk.team.members() {
		m := p.boardMember(r, key)
		busy := m.state == stateYou || m.state == stateBusy || m.state == stateStalled || m.state == stateBlocked
		if b != nil && m.state == stateIdle {
			_, asked := b.doing[key]
			busy = asked || slices.ContainsFunc(b.held, func(h briefHeld) bool { return h.member == key })
		}
		if !busy {
			continue
		}
		d := boardDoing{key: key, text: m.what, age: m.age, need: m.need}
		d.tag = p.target(hitTarget{kind: hitMember, sel: panelSel{key: r.key, member: key}})
		out = append(out, d)
	}
	slices.SortStableFunc(out, func(a, b boardDoing) int {
		switch {
		case a.need == b.need:
			return 0
		case a.need:
			return -1
		}
		return 1
	})
	return out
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
		row := &boardRow{group: g, status: span{clean(status), statusCode}, name: span{task + tail, taskCode}}
		if n := p.teamNumber(e.sel.key); n > 0 {
			row.number = strconv.Itoa(n)
		}
		row.project = span{clean(r.disk.project), tagged(nameCode, p.target(hitTarget{kind: hitTeam, sel: e.sel}))}
		cost := unknownValue
		if u := r.teamUsage(); u != nil {
			cost = costText(u.UsageAmount)
		}
		row.time = span{r.totalTime(), styleDim}
		row.cost = p.number(g == groupBusy, r.flashID()+"cost", cost, styleGray)
		if g == groupNeedYou || g == groupStalled || g == groupBusy {
			row.doing = p.boardDoings(r)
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
	d.rounds = func(w, body int) []string { return p.roundTable(r, w, body) }
	d.totals = func(w int) []string { return p.totals(r, w) }
	if b := r.brief(); b != nil {
		d.old = oldRequests(b)
	}
	return d
}

func oldRequests(b *panelBrief) (out []string) {
	for req, h := range b.old {
		out = append(out, req+" "+h.state)
	}
	slices.Sort(out)
	return out
}

func (p *panel) look() boardLook {
	if p.dumb {
		return boardLook{icons: iconsNone}
	}
	return boardLook{icons: p.settings.icons}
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

// boardWide 是两栏时顶部与底部之间的 room 行。
func (p *panel) boardWide(w, room int) []string {
	left, right := boardSplit(w)
	list := p.boardList(left, room)
	p.offset = list.scroll(p.offset, room)
	var side []string
	switch r := p.selected(); {
	case p.broken() != nil:
		b := p.broken()
		side = []string{p.line(right, span{clean(b.disk.project) + " · " + L("状态文件读不出"), styleBold}), p.line(right, span{clean(b.disk.err), styleDim})}
	case r != nil:
		side, _ = boardSide(p, right, room, p.look(), p.boardDetail(r))
	}
	return boardJoin(p, list.lines[p.offset:], side, left, room)
}

// boardTop 是结论行的内容；数的是搜索范围内、筛选之前的编组。
func (p *panel) boardTop(w int) boardTop {
	top := boardTop{title: span{p.emoji("🤝") + "Nakama", styleBold}}
	n := map[panelGroup]int{}
	for _, r := range p.rows {
		if p.matches(r) {
			g, _ := r.classify()
			n[g]++
		}
	}
	for _, g := range []panelGroup{groupNeedYou, groupDone, groupBusy, groupStalled, groupIdle, groupClosed} {
		top.counts = append(top.counts, boardCount{group: g, n: n[g]})
	}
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
