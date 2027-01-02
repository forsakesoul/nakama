package main

// 列表下方的详情：光标所在编组的合计、每一轮和成员。只读内存里的数据。

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// 详情的高度只取决于窗口，换编组和数据刷新时列表不跳。
const (
	panelDetailRows = 6 // 轮次最多 4 行，加“更早的”和无法归属各一行
	panelDetailFull = panelDetailRows + 6
	panelDetailMin  = 8  // 再矮放不下标题、两行合计、表头和内容
	panelDetailList = 13 // 列表放不全又留不下这么多行时，详情收成一行
	panelMemberSide = 36 // 带引擎列
	panelMemberSlim = 30 // 36 格会把轮次表挤到窄版时不带引擎列
	panelMemberWide = 51 // 单独成表的宽度上限，够这么宽才带引擎列
	panelWrapWidth  = 80 // 窄于此合计要折行
)

const (
	styleYou     = "38;5;211"
	styleInside  = "38;5;73"
	styleRunning = "38;5;114"
)

// detailHeight 是列表下方详情占的行数；room 是顶部与底部之外的行数，list 是整个列表的行数。
// 窄屏的合计折成两行，多占一行，免得挤掉最后一行轮次。
func detailHeight(w, room, list int) int {
	full := panelDetailFull
	if w < panelWrapWidth {
		full++
	}
	switch {
	case room >= full+min(list, panelDetailList):
		return full
	case room >= 4:
		return 2
	}
	return 0
}

const underMinute = "<1m"

// durText 是用时的紧凑写法。
func durText(sec int64) string {
	m := sec / 60
	switch {
	case m >= 48*60:
		return fmt.Sprintf("%dd%02dh", m/1440, m%1440/60)
	case m >= 60:
		return fmt.Sprintf("%dh%02dm", m/60, m%60)
	case m == 0:
		return underMinute
	}
	return fmt.Sprintf("%dm", m)
}

func (r *panelRow) timing() *TaskTiming {
	if u := r.teamUsage(); u != nil {
		return u.Timing
	}
	return nil
}

// ticked 把进行中的用时加上计算之后流逝的时间；本地台账里没有未结请求就停表。
func (r *panelRow) ticked(sec *int64, running bool) string {
	if sec == nil {
		return unknownValue
	}
	v := *sec
	if running {
		v += r.elapsed()
	}
	return durText(v)
}

// elapsed 是进行中的数值在计算之后又走过的秒数。
func (r *panelRow) elapsed() int64 {
	t := r.timing()
	if t == nil {
		return 0
	}
	// 结清后停在台账最后一行的时刻，不退回上次计算时。
	until := panelNow()
	if !r.cur().open {
		until = r.cur().at
	}
	at, err := time.Parse(time.RFC3339, t.AsOf)
	if err != nil {
		return 0
	}
	return max(0, int64(until.Sub(at)/time.Second))
}

// totalTime 是列表的用时列：没有任务留空，读不出写 —。
func (r *panelRow) totalTime() string {
	if t := r.timing(); t != nil {
		return r.ticked(t.Total, t.Running)
	}
	if r.cur().task == "" && r.disk.err == "" {
		return ""
	}
	return unknownValue
}

// broken 是光标所在、状态文件读不出的编组。
func (p *panel) broken() *panelRow {
	if r := p.rows[p.sel.key]; !p.sel.more && r != nil && r.disk.err != "" && p.matches(r) {
		return r
	}
	return nil
}

// noRounds 说明为什么没有每轮数据。
func (p *panel) noRounds(r *panelRow) string {
	u := r.teamUsage()
	switch {
	case r.cur().task == "":
		return L("还没有任务")
	case u == nil && p.usageFails > 0, u != nil && u.Reason != "" && u.Tokens == nil && u.Timing == nil:
		return L("读不到用量")
	case u == nil:
		return L("读取中…")
	}
	return L("还没有每轮数据")
}

// selected 是详情要显示的编组。
func (p *panel) selected() *panelRow {
	if p.sel.more {
		return nil
	}
	r := p.rows[p.sel.key]
	if r == nil || r.disk.team == nil || !p.matches(r) {
		return nil
	}
	return r
}

func (p *panel) separator(w int) string { return p.style(strings.Repeat("─", w), styleDim) }

// detail 返回恰好 height 行；放不下时为 nil。
func (p *panel) detail(w, height int) []string {
	// 连分隔线带一行合计都放不下时不画。
	if height < 2 {
		return nil
	}
	out := []string{p.separator(w)}
	if r := p.broken(); r != nil {
		out = append(out, p.line(w, span{clean(r.disk.project) + " · " + L("状态文件读不出"), styleBold}),
			p.line(w, span{clean(r.disk.err), styleDim}))
	}
	if r := p.selected(); r != nil {
		var body []string
		if height >= panelDetailFull || p.allRounds && height >= panelDetailMin {
			body = p.detailBody(r, w, height-1)
		}
		switch {
		case body != nil:
			out = append(out, body...)
		case p.sel.member != "":
			out = append(out, p.memberLine(r, p.sel.member, w))
		default:
			out = append(out, p.shortTotals(r, w))
		}
	}
	for len(out) < height {
		out = append(out, "")
	}
	return out[:height]
}

// idLine 是进到成员后详情末尾的一行。
func (r *panelRow) idLine() string {
	return clean(r.key.id) + "  " + r.key.runtime + " · " + r.accept.line()
}

func (p *panel) detailBody(r *panelRow, w, height int) []string {
	title := clean(r.disk.project)
	if n := p.teamNumber(r.key); n > 0 {
		title = numberText(n) + " · " + title
	}
	if task, tail, _ := p.taskText(r); task != "" {
		title += " · " + task + tail
		if b := r.brief(); b != nil && b.progress != "" {
			title += " · " + b.progress
		}
	}
	out := append([]string{p.line(w, span{title, styleBold}), p.line(w, r.needLine())}, p.totals(r, w, true)...)
	// 进到成员后在最后一行给出编组 ID 与验收项。
	var foot []string
	if p.sel.member != "" {
		text := r.idLine()
		if why := p.aliasNote(r, p.sel.member); why != "" && textWidth(text+" · "+why) <= w {
			text += " · " + why
		}
		foot = []string{p.line(w, span{text, styleDim})}
	}
	brief := p.briefLines(r, w)
	for _, line := range brief {
		if len(out) < height-3 { // 至少给下面的表留一行
			out = append(out, line)
		}
	}
	// 旧的未结那一行放不下时，条数并到开头那句后面。
	if b := r.brief(); b != nil && len(b.old) > 0 && !slices.Contains(out, brief[len(brief)-1]) {
		out[1] = boardNeed(p, w, r.needLine(), len(b.old))
	}
	// 表头之外留给内容的行数；收放成员不改变它。一行内容都放不下时不画。
	body := height - len(out) - 2
	if body < 1 {
		return nil
	}

	side, engine := 0, false
	if w >= panelFullWidth {
		side, engine = panelMemberSide, w-panelMemberSide-3 >= panelMidWidth
		if !engine {
			side = panelMemberSlim
		}
	}
	var table, members []string
	switch {
	case side > 0:
		left := w - side - 3
		table = p.roundTable(r, left, body)
		members = p.memberTable(r, side, body, engine)
		for i := range max(len(table), len(members)) {
			line, used := "", 0
			if i < len(table) {
				line, used = table[i], textWidth(panelEscapes.ReplaceAllString(table[i], ""))
			}
			if i < len(members) {
				line += strings.Repeat(" ", max(0, left+3-used)) + members[i]
			}
			out = append(out, line)
		}
	case p.sel.member != "":
		out = append(out, p.memberTable(r, min(w, panelMemberWide), body, w >= panelMemberWide)...)
	default:
		out = append(out, p.roundTable(r, w, body)...)
	}
	for len(out) < height-1 {
		out = append(out, "")
	}
	return append(out[:height-1], foot...)
}

// totals 是合计行：任务的轮次、用时和条数；没有任务时是建组以来的累计。
// tokens 为假时不写 token 那一段。
func (p *panel) totals(r *panelRow, w int, tokens bool) []string {
	u := r.teamUsage()
	if u == nil {
		return []string{p.line(w, span{unknownValue, styleDim})}
	}
	var out []string
	var spans []span
	used := 0
	g, _ := r.classify()
	live := g == groupBusy
	// 打开鼠标时把数值单独成段：标签灰、数值按是否进行中着色，变了的闪一下。
	add := func(id, format, value, code string) {
		text := fmt.Sprintf(format, value)
		if len(spans) > 0 && used+3+textWidth(text) > w {
			out, spans, used = append(out, p.line(w, spans...)), nil, 0
		}
		if len(spans) > 0 {
			spans, used = append(spans, span{" · ", styleDim}), used+3
		}
		used += textWidth(text)
		before, after, ok := strings.Cut(format, "%s")
		if !p.mouse.on || !ok {
			spans = append(spans, span{text, code})
			return
		}
		label, tone := code, code
		if code == "" {
			label, tone = styleGray, p.tone(live, "")
		}
		spans = append(spans, span{before, label}, p.number(live && id != "", r.flashID()+"total|"+id, value, tone), span{after, label})
	}
	t := u.Timing
	switch {
	case u.Scope == usageScopeTeam:
		add("", L("建组以来")+"%s", "", styleDim)
		add("rounds", roundsFormat(u.Handoffs), countText(u.Handoffs), "")
		add("you", L("你 %s 条"), countText(u.Talks), styleYou)
	case t == nil:
		add("rounds", roundsFormat(u.Handoffs), countText(u.Handoffs), "")
		add("you", L("你 %s 条"), countText(u.Talks), styleYou)
	default:
		add("rounds", roundsFormat(u.Handoffs), countText(u.Handoffs), "")
		add("", L("用时 %s"), r.ticked(t.Total, t.Running), "")
		add("you", L("你 %s 条"), countText(t.You), styleYou)
		add("team", L("组内 %s 条"), countText(t.Team), styleInside)
	}
	if tokens {
		add("token", "%s token", tokensText(u.UsageAmount), styleDim)
	}
	add("cost", "%s", costText(u.UsageAmount), styleDim)
	return append(out, p.line(w, spans...))
}

// roundsFormat 让确切的 1 轮用单数。
func roundsFormat(c UsageCount) string {
	if c.N != nil && *c.N == 1 && !c.LowerBound {
		return strings.Replace(L("1 轮"), "1", "%s", 1)
	}
	return L("%s 轮")
}

// shortTotals 是矮窗口里的一行合计；放不下时只留用时、条数和费用。
func (p *panel) shortTotals(r *panelRow, w int) string {
	all := p.totals(r, w, true)
	u := r.teamUsage()
	b := r.brief()
	old := b != nil && len(b.old) > 0
	if len(all) == 1 && !old || u == nil {
		return all[0]
	}
	text, t := countText(u.Talks), u.Timing
	if t != nil {
		text = r.ticked(t.Total, t.Running) + " · " + countText(t.You) + "/" + countText(t.Team)
	}
	text += " · " + costText(u.UsageAmount)
	if old {
		text += " · " + fmt.Sprintf(L("旧未结 %d"), len(b.old))
	}
	return p.line(w, span{text, ""})
}

// roundLine 是轮次表的一行。
type roundLine struct {
	label, title, to, time string
	you, team              UsageCount
	amount                 UsageAmount
	running                bool
}

// briefLines 是详情里合计下面的两行：谁在做什么、降级的旧未结。
func (p *panel) briefLines(r *panelRow, w int) (out []string) {
	b := r.brief()
	if b == nil {
		return nil
	}
	var doing []string
	for _, m := range r.live.view.Members {
		d, asked := b.doing[m.Key]
		switch {
		case r.disk.rest[m.Key] != nil || m.gone() || m.Status != "working" && !asked:
		case r.unsettled(&m): // 和成员表同一句，不写在做什么
			doing = append(doing, m.Key+" "+r.memberState(m.Key))
		case asked:
			doing = append(doing, fmt.Sprintf("%s %s %s", m.Key, d.title, ago(d.since)))
		case m.Key == ownerKey:
			doing = append(doing, m.Key+" "+L("统筹"))
		default:
			doing = append(doing, m.Key+" "+L("工作中"))
		}
	}
	for _, h := range b.held {
		doing = append(doing, fmt.Sprintf("%s %s %s", h.member, h.state, h.title))
	}
	if len(doing) > 0 {
		out = append(out, p.line(w, span{strings.Join(doing, " · "), ""}))
	}
	if len(b.old) > 0 {
		out = append(out, p.line(w, span{fmt.Sprintf(L("另有 %d 条旧的未结"), len(b.old)), styleDim}))
	}
	return out
}

// roundShown 是面板上这一轮实际显示的用时与走秒；note 非空表示这一轮没结而同一人已经接着做别的。
func (r *panelRow) roundShown(x RoundStat) (seconds *int64, running bool, note string) {
	b := r.brief()
	if b == nil || x.Req == "" {
		return x.Seconds, x.Running, ""
	}
	y, ok := b.rounds[x.Req]
	if !ok {
		return x.Seconds, x.Running, ""
	}
	note = L("未结")
	if y.replaced {
		note = L("已由后一轮接替")
	}
	if start, err := time.Parse(time.RFC3339, x.StartedAt); err == nil && !y.until.Before(start) {
		v := int64(y.until.Sub(start) / time.Second)
		return &v, false, note
	}
	return x.Seconds, false, note
}

func (r *panelRow) roundLineOf(x RoundStat) roundLine {
	secs, running, note := r.roundShown(x)
	l := roundLine{title: clean(x.Title), to: clean(x.To), time: r.ticked(secs, running), you: x.You, team: x.Team,
		amount: UsageAmount{Tokens: x.Tokens, CostUSD: x.CostUSD, LowerBound: x.LowerBound}, running: running}
	if note != "" {
		l.title = "[" + note + "] " + l.title
	}
	switch {
	case x.N == 0:
		l.title, l.to = L("设计与讨论"), ownerKey
	case x.N < 0:
		l.title, l.time = L("归不到某一轮"), ""
	default:
		l.label = fmt.Sprintf(L("第%d轮"), x.N)
	}
	return l
}

// sumCounts 相加；有读不到的项时是下限，全读不到为 nil。
func sumCounts(xs []UsageCount) UsageCount {
	var out UsageCount
	n, known := 0, false
	for _, x := range xs {
		out.LowerBound = out.LowerBound || x.LowerBound || x.N == nil
		if x.N != nil {
			n, known = n+*x.N, true
		}
	}
	if known {
		out.N = &n
	}
	return out
}

// olderLine 把更早的几项合成一行。
func (r *panelRow) olderLine(older []RoundStat) roundLine {
	var l roundLine
	var you, team []UsageCount
	var tok tokenUsage
	var cost float64
	var secs int64
	var haveTok, haveCost, haveSecs, lostSecs bool
	rounds, unsettled, replaced := 0, 0, 0
	for _, x := range older {
		switch _, _, note := r.roundShown(x); note {
		case "":
		case L("已由后一轮接替"):
			replaced++
		default:
			unsettled++
		}
		if x.N > 0 {
			rounds++
		}
		you, team = append(you, x.You), append(team, x.Team)
		l.amount.LowerBound = l.amount.LowerBound || x.LowerBound || x.Tokens == nil || x.CostUSD == nil
		if x.Tokens != nil {
			tok.Input, tok.CacheRead = tok.Input+x.Tokens.Input, tok.CacheRead+x.Tokens.CacheRead
			tok.CacheWrite, tok.Output = tok.CacheWrite+x.Tokens.CacheWrite, tok.Output+x.Tokens.Output
			haveTok = true
		}
		if x.CostUSD != nil {
			cost, haveCost = cost+*x.CostUSD, true
		}
		took, running, _ := r.roundShown(x)
		l.running = l.running || running
		if took != nil {
			secs, haveSecs = secs+*took, true
			if running {
				secs += r.elapsed()
			}
		} else {
			lostSecs = true
		}
	}
	l.title = fmt.Sprintf(L("更早的 %d 轮和讨论"), rounds)
	var notes []string
	if unsettled > 0 {
		notes = append(notes, fmt.Sprintf(L("%d 轮未结"), unsettled))
	}
	if replaced > 0 {
		notes = append(notes, fmt.Sprintf(L("%d 轮已被接替"), replaced))
	}
	if len(notes) > 0 {
		l.title += fmt.Sprintf(L("（%s）"), strings.Join(notes, " · "))
	}
	l.you, l.team = sumCounts(you), sumCounts(team)
	if haveTok {
		l.amount.Tokens = &tok
	}
	if haveCost {
		l.amount.CostUSD = &cost
	}
	l.time = unknownValue
	if haveSecs {
		took := durText(secs)
		if lostSecs && secs < 60 {
			took = fmt.Sprintf("%ds", secs) // 下限写 ≥<1m 读不通
		}
		l.time = lowerBound(took, lostSecs, secs == 0)
	}
	return l
}

// roundLines 新的在前；all 为假时只列最近 4 项，其余合成一行。
func (r *panelRow) roundLines(all bool) (out []roundLine) {
	t := r.timing()
	if t == nil {
		return nil
	}
	var items []RoundStat
	if t.Design != nil {
		items = append(items, *t.Design)
	}
	items = append(items, t.Rounds...)
	slices.Reverse(items)
	cut := len(items)
	if !all && len(items) > 5 {
		cut = 4
	}
	for _, x := range items[:cut] {
		out = append(out, r.roundLineOf(x))
	}
	if cut < len(items) {
		out = append(out, r.olderLine(items[cut:]))
	}
	if t.Unattributed != nil {
		out = append(out, r.roundLineOf(*t.Unattributed))
	}
	return out
}

// ratioBar 按条数画两段；不支持颜色时两段用不同字符。
func (p *panel) ratioBar(you, team UsageCount, most, width int) []span {
	n := func(c UsageCount) int {
		if c.N == nil {
			return 0
		}
		return *c.N
	}
	cells := func(v int) int {
		if v <= 0 {
			return 0
		}
		return max(1, v*(width-1)/max(most, 1))
	}
	a, b := cells(n(you)), cells(n(team))
	first, second := "█", "█"
	if p.noColor {
		first, second = "▓", "░"
	}
	gap := 0
	if a > 0 && b > 0 {
		gap = 1
	}
	return []span{{strings.Repeat(first, a), styleYou}, {strings.Repeat(" ", gap), ""}, {strings.Repeat(second, b), styleInside},
		{strings.Repeat(" ", max(0, width-a-b-gap)), ""}}
}

// roundTable 返回表头和最多 body 行内容。
func (p *panel) roundTable(r *panelRow, w, body int) []string {
	if u := r.teamUsage(); u != nil && u.Scope == usageScopeTeam {
		return []string{p.line(w, span{L("还没有任务，这里是建组以来的累计。"), styleDim})}
	}
	lines := r.roundLines(p.allRounds)
	if len(lines) == 0 {
		return []string{p.line(w, span{p.noRounds(r), styleDim})}
	}
	most := 1
	for _, l := range lines {
		n := 0
		for _, c := range []UsageCount{l.you, l.team} {
			if c.N != nil {
				n += *c.N
			}
		}
		most = max(most, n)
	}
	narrow, wide := w < panelMidWidth, w >= 80
	label, to, dur, bar, count, token := 0, max(3, textWidth(L("执行"))), 6, 0, 4, 0
	for _, l := range lines {
		label = max(label, textWidth(l.label))
		dur = max(dur, textWidth(l.time))
		count = max(count, textWidth(countText(l.you)), textWidth(countText(l.team)))
	}
	cost := 7
	for _, l := range lines {
		cost = max(cost, textWidth(costText(l.amount)))
	}
	label = max(label, textWidth(L("内容"))) + 2 // 前两列留给进行中记号
	ratio := 0
	switch {
	case narrow:
		to, dur, ratio = 0, 0, 2*count+1
	default:
		bar = 8
		if wide {
			bar, token = 10, 6
		}
		ratio = 2*count + bar + 2
	}
	title := w - label - 1 - cost - 1
	for _, x := range []int{to, dur, ratio, token} {
		if x > 0 {
			title -= x + 1
		}
	}
	title = max(title, 4)

	right := func(text string, width int, code string) []span {
		text = fit(text, width)
		return []span{{strings.Repeat(" ", max(0, width-textWidth(text))), ""}, {text, code}}
	}
	build := func(id string, running bool, head span, name span, who span, took string, mid []span, tok, money string, code string) string {
		value := func(field, text string, width int) []span {
			out := right(text, width, code)
			if id != "" && field != "" {
				out[1] = p.number(running, id+field, out[1].text, code)
			}
			return out
		}
		spans := []span{head, {" ", ""}, {pad(name.text, title), name.code}}
		if rest, ok := strings.CutPrefix(head.text, "● "); ok {
			spans = append([]span{{"● ", styleRunning}, {rest, head.code}}, spans[1:]...)
		}
		if to > 0 {
			spans = append(spans, span{" ", ""}, span{pad(who.text, to), who.code})
		}
		if dur > 0 {
			spans = append(spans, span{" ", ""})
			spans = append(spans, value("", took, dur)...) // 用时不闪
		}
		spans = append(append(spans, span{" ", ""}), mid...)
		if token > 0 {
			spans = append(spans, span{" ", ""})
			spans = append(spans, value("token", tok, token)...)
		}
		spans = append(spans, span{" ", ""})
		return p.line(w, append(spans, value("cost", money, cost)...)...)
	}

	var head []span
	if narrow {
		head = right(L("你/组内"), ratio, styleDim)
	} else {
		head = append(right(L("你"), count, styleYou), span{strings.Repeat(" ", bar+2), ""})
		head = append(head, span{pad(L("组内"), count), styleInside})
	}
	out := []string{build("", false, span{pad("  "+L("内容"), label), styleDim}, span{"", ""}, span{L("执行"), styleDim}, L("用时"), head, "token", L("费用"), styleDim)}

	// 全部轮次时上下键滚动。
	start := 0
	if p.allRounds {
		p.roundScroll = max(0, min(p.roundScroll, len(lines)-body))
		start = p.roundScroll
	}
	for _, l := range lines[start:min(len(lines), start+body)] {
		mark, code := "  ", p.tone(false, "")
		if l.running {
			mark, code = "● ", styleBold
		}
		you, inside, who := styleYou, styleInside, roleStyle[keyKind(l.to)]
		if p.mouse.on && !l.running {
			you, inside, who = styleGray, styleGray, styleGray
		}
		id := r.flashID() + "round|" + l.label + "|" + l.to + "|"
		var mid []span
		if narrow {
			mid = right(countText(l.you)+"/"+countText(l.team), ratio, p.tone(l.running, ""))
			mid[1] = p.number(l.running, id+"talks", mid[1].text, mid[1].code)
		} else {
			mid = right(countText(l.you), count, you)
			mid[1] = p.number(l.running, id+"you", mid[1].text, you)
			mid = append(mid, span{" ", ""})
			mid = append(mid, p.ratioBar(l.you, l.team, most, bar)...)
			team := p.number(l.running, id+"team", countText(l.team), inside)
			mid = append(mid, span{" ", ""}, team, span{strings.Repeat(" ", max(0, count-textWidth(team.text))), ""})
		}
		name := span{l.title, code}
		lead := span{pad(mark+l.label, label), code}
		// 合并行和说明行没有轮号，标题从轮号列开始。
		out = append(out, build(id, l.running, lead, name, span{l.to, who}, l.time, mid, tokensText(l.amount), costText(l.amount), code))
	}
	return out
}

func keyKind(s string) byte {
	if s == "" {
		return 0
	}
	return s[0]
}

func (r *panelRow) memberUsage(key string) (u MemberUsage) {
	if t := r.teamUsage(); t != nil {
		if i := slices.IndexFunc(t.Members, func(m MemberUsage) bool { return m.Key == key }); i >= 0 {
			u = t.Members[i]
		}
	}
	return u
}

var engineNames = map[string]string{"claude": "Claude", "codex": "Codex", "agy": "agy", "pi": "Pi", "qodercli": "Qoder"}

// engineName 在认不出引擎写法时为空：kind() 会把它当成 pi。
func engineName(spec string) string {
	g, ok := parseEngine(spec)
	if !ok {
		return ""
	}
	return engineNames[g.kind()]
}

// memberWidths 是成员表里条数、费用两列的宽度和要不要引擎列。
// 工作中成员的状态连绿点放不下时，先把这两列收到实际内容的宽度，还不够再省引擎列。
func (p *panel) memberWidths(r *panelRow, w int, engine bool) (count, cost int, withEngine bool) {
	count, cost, withEngine = 6, 8, engine
	if !p.mouse.on {
		return
	}
	need, talks, money := 0, 2, textWidth(L("费用"))
	for _, key := range r.disk.team.members() {
		u := r.memberUsage(key)
		talks, money = max(talks, textWidth(countText(u.Talks))), max(money, textWidth(costText(u.UsageAmount)))
		// 后台那句太长，哪种排法都放不下，不为它改列宽。
		if mark, _ := r.mark(key); mark == "*" && r.memberState(key) != backgroundText() {
			need = max(need, textWidth("● "+r.memberState(key)))
		}
	}
	state := func() int {
		width := w - 2 - 4 - 1 - count - 1 - cost
		if withEngine {
			width -= 7
		}
		return width
	}
	if state() < need {
		count, cost = talks, money
	}
	if state() < need {
		withEngine = false
	}
	return
}

// memberCells 是一个成员的引擎（engine 为真时）、状态、用户发给它的条数和费用。
func (p *panel) memberCells(r *panelRow, key string, w int, engine bool) []span {
	u := r.memberUsage(key)
	state := r.memberState(key)
	code := styleDim
	if mark, _ := r.mark(key); mark == "!" {
		code = styleNeed
	}
	count, cost, engine := p.memberWidths(r, w, engine)
	stateWidth := max(6, w-2-3-count-cost-3)
	talks, money := countText(u.Talks), costText(u.UsageAmount)
	working, _ := r.mark(key)
	live := working == "*"
	link := p.target(hitTarget{kind: hitMember, sel: panelSel{key: r.key, member: key}})
	out := []span{{pad(key, 3), tagged(roleStyle[key[0]], link)}, {" ", ""}}
	if engine {
		name := ""
		if m := r.disk.team.role(key); m != nil {
			name = engineName(m.Engine)
		}
		const nameWidth = 6
		out, stateWidth = append(out, span{pad(name, nameWidth), styleDim}, span{" ", ""}), stateWidth-nameWidth-1
	}
	// 后台命令还在跑时盖住了手上的事，放得下就一起写。按扣过引擎列的实际宽度只截一次。
	if b := r.brief(); b != nil && state == backgroundText() {
		if d, ok := b.doing[key]; ok && stateWidth-textWidth(" · "+state) >= 8 {
			state = noted(clean(d.title), state, stateWidth)
		}
	}
	// 绿点放不下时只提亮，不为它截掉状态。
	if p.mouse.on && live {
		code = styleLive
		if textWidth(state)+2 <= stateWidth {
			state = "● " + state
		}
	}
	return dotted(append(out, span{pad(state, stateWidth), code}, span{" ", ""},
		span{strings.Repeat(" ", max(0, count-textWidth(talks))), ""}, p.number(live, r.flashID()+"member|"+key+"|talks", talks, p.tone(live, "")), span{" ", ""},
		span{strings.Repeat(" ", max(0, cost-textWidth(money))), ""}, p.number(live, r.flashID()+"member|"+key+"|cost", money, p.tone(live, ""))))
}

func (p *panel) memberRowLine(r *panelRow, key string, w int, engine bool) string {
	spans := p.memberCells(r, key, w, engine)
	if p.sel.member != key {
		return p.line(w, append([]span{{"  ", ""}}, spans...)...)
	}
	if p.mouse.on {
		return p.selectedRow(w, spans, "")
	}
	text := "› "
	for _, s := range spans {
		text += s.text
	}
	return p.style(pad(text, w), styleSelected)
}

// memberLine 是矮窗口里选中的那个成员。
func (p *panel) memberLine(r *panelRow, key string, w int) string {
	row := min(w, panelMemberWide)
	line := p.memberRowLine(r, key, row, w >= panelMemberWide)
	if why := p.aliasNote(r, key); why != "" && row+2+textWidth(why) <= w {
		line += "  " + p.style(why, styleDim)
	}
	return line
}

// aliasNote 与 status 同口径：自动收起打开时，模型写别名的成员注明原因。放不下就不写。
func (p *panel) aliasNote(r *panelRow, key string) string {
	m := r.disk.team.role(key)
	if m == nil || r.key.runtime != "rex" {
		return ""
	}
	why := aliasReason(m.Engine)
	if why == "" || !p.autoRestOn {
		return ""
	}
	return why
}

// memberTable 返回表头和最多 body 个成员；放不下时选中的那个保持可见。
func (p *panel) memberTable(r *panelRow, w, body int, engine bool) []string {
	keys := r.disk.team.members()
	start := max(0, min(slices.Index(keys, p.sel.member)-body+1, len(keys)-body))
	head := L("成员")
	if len(keys) > body {
		head += " " + strconv.Itoa(start+body) + "/" + strconv.Itoa(len(keys))
	}
	count, cost, _ := p.memberWidths(r, w, engine)
	you := L("你发给它")
	count = max(count, textWidth(you))
	left := max(6, w-count-cost-2)
	out := []string{p.line(w, span{pad("  "+head, left), styleDim}, span{" ", ""}, span{pad(you, count), styleDim}, span{" ", ""},
		span{strings.Repeat(" ", max(0, cost-textWidth(L("费用")))) + L("费用"), styleDim})}
	for _, key := range keys[start:min(len(keys), start+body)] {
		out = append(out, p.memberRowLine(r, key, w, engine))
	}
	return out
}
