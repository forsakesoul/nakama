package main

// 面板的文字渲染：按显示宽度截断，去掉状态与标题里的控制字符。颜色只是辅助，记号本身要能区分。

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

func utf8FullRune(b []byte) bool          { return utf8.FullRune(b) }
func utf8DecodeRune(b []byte) (rune, int) { return utf8.DecodeRune(b) }

var panelEscapes = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)

// clean 去掉终端控制序列、控制字符与方向控制符。
func clean(s string) string {
	s = panelEscapes.ReplaceAllString(s, "")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			return ' '
		case unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r):
			return -1
		}
		return r
	}, s)
}

// runeWidth 按单个码位算列数：宽字符两列；组合记号、变体选择符、零宽连接符和韩文中声、终声零列。
// 终端对组合序列的画法不一：emoji 连接序列按各部分相加（宁可多算、提前截断），
// 带 FE0F 的 emoji 按基字符算（画成两列的终端上会少算一列）。
func runeWidth(r rune) int {
	switch {
	case unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf), r >= 0x1160 && r <= 0x11ff, r >= 0xd7b0 && r <= 0xd7ff:
		return 0
	case unicode.Is(panelWide, r):
		return 2
	}
	return 1
}

func textWidth(s string) int {
	n := 0
	for _, r := range s {
		n += runeWidth(r)
	}
	return n
}

// fit 把 s 截到不超过 w 列，截断时以 … 结尾。
func fit(s string, w int) string {
	if textWidth(s) <= w {
		return s
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n+runeWidth(r) > w-1 {
			break
		}
		n += runeWidth(r)
		b.WriteRune(r)
	}
	if w > 0 {
		b.WriteRune('…')
	}
	return b.String()
}

func pad(s string, w int) string {
	s = fit(s, w)
	return s + strings.Repeat(" ", max(0, w-textWidth(s)))
}

// 颜色以 16 色和 dim 为主，深浅背景都可读；橙色和选中行用 256 色。
const (
	styleBold     = "1"
	styleDim      = "2"
	styleGray     = "90"
	styleNeed     = "38;5;166"
	styleSelected = "48;5;25;38;5;231"
)

var roleStyle = map[byte]string{'O': "36", 'W': "33", 'A': "32"}

// span 是一行里同一样式的一段。
type span struct{ text, code string }

// line 把各段接成不超过 w 列的一行。
func (p *panel) line(w int, spans ...span) string {
	var b strings.Builder
	for _, s := range spans {
		if w <= 0 {
			break
		}
		// 无颜色时按键块还要画方括号。
		extra := 0
		if _, tag, ok := strings.Cut(s.code, "\x00"); ok && tag[0] == 'b' {
			extra = p.buttonExtra()
		}
		text := fit(s.text, w-extra)
		w -= textWidth(text) + extra
		b.WriteString(p.segment(text, s.code))
	}
	return b.String()
}

func (p *panel) style(text, code string) string {
	if p.noColor || code == "" || text == "" {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

func (p *panel) emoji(e string) string {
	if p.dumb {
		return ""
	}
	return e + " "
}

// ---- 成员 ----

type chip struct{ key, mark, code string }

func (c chip) text() string { return c.key + c.mark }

// mark 返回成员的记号与状态是否可知：空为在线，! 等你或受阻，* 工作中，z 已收起，- 已关闭，? 未知。
func (r *panelRow) mark(key string) (mark string, known bool) {
	if r.live == nil {
		return "", false
	}
	if r.live.view == nil || r.live.err != "" {
		return "?", false
	}
	i := slices.IndexFunc(r.live.view.Members, func(m memberView) bool { return m.Key == key })
	if i < 0 {
		return "?", false
	}
	m, rest := r.live.view.Members[i], r.disk.rest[key]
	switch {
	case m.gone() && r.notFound():
		return "?", false
	case m.gone():
		return "-", false
	case rest != nil && m.PaneClosed == nil:
		return "?", false
	case rest != nil && rest.Phase != "rested":
		return "!", true
	case rest != nil:
		return "z", false
	case m.awaiting || m.maybe || slices.ContainsFunc(r.needs(), func(it attentionItem) bool {
		return deref(it.Member) == key && (it.Kind == "awaiting_user" || it.Kind == "blocked")
	}):
		return "!", true
	case m.Status == "unknown" || m.unproven:
		return "?", false
	case m.Status == "working":
		return "*", true
	}
	return "", true
}

// chips 是逐个成员的记号；离线和未知的变灰。
func (r *panelRow) chips() []chip {
	if r.live == nil && r.cached != nil {
		var out []chip
		for _, c := range r.cached.Chips {
			out = append(out, chip{c.Key, c.Mark, c.Code})
		}
		return out
	}
	if r.disk.team == nil {
		return nil
	}
	var out []chip
	for _, key := range r.disk.team.members() {
		mark, known := r.mark(key)
		c := chip{key, mark, styleGray}
		if known {
			c.code = roleStyle[key[0]]
		}
		out = append(out, c)
	}
	return out
}

// ---- 文字 ----

// ago 是距今多久；没有时间就返回空串。
func ago(t time.Time) string {
	d := panelNow().Sub(t)
	switch {
	case t.IsZero():
		return ""
	case d < time.Minute:
		return L("刚刚")
	case d < time.Hour:
		return fmt.Sprintf(L("%d 分钟前"), int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf(L("%d 小时前"), int(d/time.Hour))
	}
	return fmt.Sprintf(L("%d 天前"), int(d/(24*time.Hour)))
}

// describe 是行里的状态文字，在分组判断之上补返工次数与时间。
func (r *panelRow) describe() (panelGroup, string) {
	g, text := r.classify()
	switch {
	case g == groupBusy && r.cur().rework > 0:
		text = fmt.Sprintf(L("第 %d 次返工"), r.cur().rework) + " · " + text
	case g == groupClosed && !r.notFound():
		text = L("已关闭")
		if when := ago(r.lastActive()); when != "" {
			text = fmt.Sprintf(L("%s关闭"), when)
		}
	// 有要看的提示时不拿“多久前”盖掉它。
	case (g == groupIdle || g == groupDone) && len(r.needs()) == 0 && !r.restBroken():
		at, completed := r.effective()
		if when := ago(at); completed {
			text = fmt.Sprintf(L("%s完成"), when)
		} else if when != "" {
			text = when
		}
	}
	return g, text
}

// 动作前缀最多这么宽，再长的多半是正文。
const panelPrefixMax = 16

// running 是已读到且在运行的成员数。
func (r *panelRow) running() (n int) {
	if r.live == nil && r.cached != nil {
		return r.cached.Running
	}
	if r.disk.team == nil {
		return 0
	}
	for _, key := range r.disk.team.members() {
		if _, known := r.mark(key); known {
			n++
		}
	}
	return n
}

// taskName 去掉标题开头的动作（如“最终复审：”）；去掉后为空就保留原样。
func taskName(title string) string {
	title = strings.TrimSpace(clean(title))
	// 全角冒号是分隔符，不是文案。
	for _, sep := range []string{string(rune(0xff1a)), ": "} {
		if head, rest, ok := strings.Cut(title, sep); ok && textWidth(head) <= panelPrefixMax && strings.TrimSpace(rest) != "" {
			return strings.TrimSpace(rest)
		}
	}
	return title
}

// taskText 是任务列；同名项目里有多个没任务的，附编组 ID 末几位作 tail 区分，截断时保留。
func (p *panel) taskText(r *panelRow) (text, tail, code string) {
	switch {
	case r.disk.team == nil:
		return "", "", ""
	case r.cur().title != "":
		return r.taskGoal(), "", ""
	}
	if r.key.runtime == "rex" {
		if label := clean(p.sessions[r.disk.team.Anchor.PaneID]); label != "" {
			return fmt.Sprintf(L("会话：%s"), label), "", styleDim
		}
	}
	same := 0
	for _, x := range p.rows {
		if x.cur().title == "" && x.disk.project == r.disk.project {
			same++
		}
	}
	if same > 1 {
		id := r.key.id
		tail = " ·" + id[max(0, len(id)-4):]
	}
	return L("还没有任务"), tail, styleDim
}

func groupEmoji(g panelGroup) string {
	switch g {
	case groupNeedYou:
		return "🔔"
	case groupDone:
		return "🎉"
	case groupStalled:
		return "🛑"
	case groupBusy:
		return "⏳"
	case groupIdle:
		return "✅"
	case groupRested:
		return "💤"
	case groupClosed:
		return "📦"
	case groupUnknown:
		return "❓"
	}
	return "🔄"
}

// bindingText 把身份核对结果写成用户能懂的话。
func bindingText(binding string) string {
	switch binding {
	case "candidate":
		return L("重启后待接回")
	case "resumable":
		return L("进程已退出，可续接")
	case "unverified":
		return L("身份未核实")
	}
	return binding
}

func (r *panelRow) memberState(key string) string {
	state := L("读取中…")
	// 只有确证 pane 还在，磁盘上的收起记录才可信。
	present := false
	switch {
	case r.live != nil && r.live.err != "":
		state = L("未知")
	case r.live != nil && r.live.view != nil:
		for _, m := range r.live.view.Members {
			if m.Key != key {
				continue
			}
			present = !m.gone() && m.PaneClosed != nil
			switch {
			case m.gone() && r.notFound():
				state = L("找不到")
			case m.gone():
				state = L("已关闭")
			case m.unproven:
				state = L("待核对")
			case m.awaiting:
				state = L("等你答复")
			case m.maybe:
				state = L("可能在等你授权")
			case m.Status == "working" && m.Background:
				state = backgroundText()
			case m.Status == "working":
				state = L("工作中")
			case m.Status == "blocked":
				state = L("受阻")
			case m.Status == "unknown":
				state = L("未知")
			default:
				state = L("空闲")
			}
			if m.Binding != "bound" && !m.gone() {
				state = bindingText(m.Binding)
			}
		}
	}
	if x := r.disk.rest[key]; x != nil && present {
		state = L("已收起")
		if x.Phase != "rested" {
			state = L("收起或恢复未完成")
		}
	}
	return state
}

func (a *panelAccept) line() string {
	switch {
	case a == nil || a.loading:
		return L("验收项：读取中…")
	case !a.indexed:
		return L("验收项：没有验收索引")
	}
	return fmt.Sprintf(L("验收项：齐全 %d · 缺证据 %d · 需重新核对 %d"), a.ok, a.missing, a.review)
}

func panelHelp() []string {
	return []string{
		L("↑↓    移动"),
		L("回车  打开：跳到在等你的成员，否则 Owner"),
		L("→ ←   进到成员 / 退回"),
		L("t     详情看全部轮次，再按回到列表"),
		L("s     收起编组或选中的成员（Rex）"),
		L("r     恢复收起的成员，或重绑重启后的编组（Rex）"),
		L("R     列出重启后等待接回的编组，确认一次全部接回（Rex）"),
		L("a     归档编组（先确认）"),
		L("/     搜索"),
		L("n     改名 Owner 所在的标签页"),
		L("m     当前 pane 的建组或管理"),
		L("再按打开面板的快捷键可来回切换（Rex）"),
		L("b     上报问题：先显示内容，确认后才打开浏览器"),
		L("Esc   逐级取消：搜索、全部轮次、成员、提示；没有可取消的时连按两下退出"),
		L("q Ctrl-C  退出"),
		"",
		L("W1! 等你答复或受阻   W1* 工作中"),
		L("W1z 已收起   W1- 已关闭   W1? 未知"),
		"",
		L("按任意键返回"),
	}
}

// ---- 画面 ----

// 窄于此列数时画不出能辨认的列表；宽于上限时不再拉开。
const (
	panelMinWidth = 20
	panelMaxWidth = 120
)

// render 返回不超过 rows 行、每行不超过 cols-1 列的画面。
func (p *panel) render(cols, rows int) []string {
	wide := cols >= panelTwoColumns
	w := min(max(cols-1, 0), panelMaxWidth)
	if wide {
		w = min(cols-1, panelWideMax)
	}
	p.anims = p.anims[:0]
	p.narrow = w < panelMinWidth
	if p.narrow {
		p.autorest.full = false
		if p.escPrompted() {
			return []string{fit(escPrompt(), w)}
		}
		return []string{fit(L("太窄，按 q 退出"), w)}
	}

	var foot []string
	for _, n := range p.notice {
		foot = append(foot, wrapText(clean(n), w)...)
	}
	switch {
	case p.mode == modeClient:
		for i, c := range p.clients {
			label := clean(c.Label)
			if label == "" {
				label = c.ID
			}
			foot = append(foot, fit(fmt.Sprintf("  %d  %s (%s, %s)", i+1, label, c.Platform, c.Transport), w))
		}
	}
	if p.mode == modeRename {
		foot = append(foot, p.renameLines(w)...)
	}
	foot = append(foot, p.style(strings.Repeat("─", w), styleDim))
	foot = append(foot, p.hints(cols, w)...)

	p.noteDone()
	out := []string{p.headLine(w)}
	if n := p.waiting(); n > 0 {
		out = append(out, p.line(w, span{fit(fmt.Sprintf(L("重启后有 %d 组等待接回，按 R 查看"), n), w), styleNeed}))
	}
	// 提示要么整段画出、什么都不挤掉正文第一行，要么不画。
	drawn := false
	if p.autorest.prompt && p.mode == modeList && !p.allRounds {
		prompt := autoPromptLines(w)
		if drawn = len(out)+1+len(prompt)+len(foot) <= rows; drawn {
			foot = append(prompt, foot...)
		}
	}
	p.autorest.full = drawn
	if p.mode == modeHelp {
		for _, l := range panelHelp() {
			out = append(out, fit(l, w))
		}
		return clip(append(out, foot...), rows)
	}

	room := max(rows-len(out)-len(foot), 1)
	if p.allRounds && p.selected() != nil {
		return clip(append(append(out, p.detail(w, room)...), foot...), rows)
	}
	if wide {
		return clip(append(append(out, p.boardWide(w, room, len(out))...), foot...), rows)
	}
	height := 0
	if len(p.rows) > 0 {
		n := len(p.boardList(w, room).lines)
		height = detailHeight(w, room, n)
		// 海面让位于详情：画了它详情就得收成一行时不画。
		if p.sceneTheme() != themeNone && room >= panelSeaRoom && detailHeight(w, room-1, n) == height {
			out = append(out, p.sea(len(out), w))
			room--
		}
	}
	var detail []string
	if len(p.rows) > 0 {
		detail = p.detail(w, height)
	}
	room -= len(detail)
	list := p.boardList(w, room)
	p.offset = list.scroll(p.offset, room)
	for _, l := range list.lines[p.offset:min(len(list.lines), p.offset+room)] {
		out = append(out, boardSingle(l))
	}
	for len(out) < rows-len(foot)-len(detail) {
		out = append(out, "")
	}
	out = append(out, detail...)
	return clip(append(out, foot...), rows)
}

// 宽度到这些值时顶部与列逐级放宽。
const (
	panelMidWidth  = 60
	panelFullWidth = 96
)

func (p *panel) hasRex() bool {
	for k := range p.rows {
		if k.runtime == "rex" {
			return true
		}
	}
	return false
}

// liveness 是顶部右侧的数据新旧说明。
func (p *panel) liveness() span {
	switch {
	case p.lost && p.seenAt.IsZero():
		return span{fmt.Sprintf(L("%s 断开"), p.hostName()), styleNeed}
	case p.lost:
		return span{fmt.Sprintf(L("%s 断开，%d 秒前的状态"), p.hostName(), int(panelNow().Sub(p.seenAt).Seconds())), styleNeed}
	case p.showingCache():
		return span{L("上次结果"), styleDim}
	case p.auto && !p.updated.IsZero():
		return span{updatedAgo(panelNow().Sub(p.updated)), styleDim}
	}
	return span{}
}

func (p *panel) hostName() string {
	if p.hostKind == "herdr" {
		return "Herdr"
	}
	return "Rex"
}

// updatedAgo 只分几档：画面不变时不重画。
func updatedAgo(d time.Duration) string {
	switch {
	case d < 5*time.Second:
		return L("刚刚更新")
	case d < 30*time.Second:
		return L("5 秒前更新")
	case d < time.Minute:
		return L("30 秒前更新")
	}
	return fmt.Sprintf(L("%d 分钟前更新"), int(d.Minutes()))
}

// 窄于此列数时只给一行最常用的键。
const panelHintColumns = 45

// hint 是底部的一个按键；compact 是放不下时的写法。
type hint struct{ key, label, compact string }

// hints 只列当前行可用的键：第一行是对选中项的操作，第二行是面板本身的操作。
func (p *panel) hints(cols, w int) []string {
	if cols < panelHintColumns {
		keys := L("回车 n ? q")
		if p.allRounds {
			keys = L("t 列表  ↑↓ 滚动")
		} else if p.clickable(hitKey) {
			var spans []span
			for i, k := range strings.Fields(keys) {
				if i > 0 {
					spans = append(spans, span{" ", ""})
				}
				spans = append(spans, p.button(k, hintKey(k), ""))
			}
			return []string{p.line(w, spans...)}
		}
		return []string{p.line(w, span{keys, ""})}
	}
	enter := hint{L("回车"), L("打开"), L("回车打开")}
	var actions []hint
	switch r := p.rows[p.sel.key]; {
	case p.sel.more:
		actions = []hint{{L("回车"), L("展开"), L("回车打开")}}
	case r != nil && p.matches(r):
		g, _ := r.classify()
		if g == groupClosed && !r.notFound() && p.sel.member == "" {
			enter = hint{L("回车"), L("重开"), L("回车重开")}
		}
		if p.sel.member != "" {
			enter = hint{L("回车"), L("去这个成员"), L("回车前往")}
		}
		actions = []hint{enter}
		if r.key.runtime != "orca" {
			actions = append(actions, hint{"n", L("改名"), L("n改名")})
		}
		if p.sel.member == "" {
			actions = append(actions, hint{"→", L("成员"), L("→成员")})
		} else {
			actions = append(actions, hint{"←", L("返回"), L("←返回")})
		}
		if r.key.runtime == "rex" {
			if g != groupClosed && g != groupUnknown && g != groupLoading && !r.allRested() {
				actions = append(actions, hint{"s", L("收起"), L("s收起")})
			}
			if len(r.disk.rest) > 0 || p.awaitsRebind(p.sel) {
				actions = append(actions, hint{"r", L("恢复"), L("r恢复")})
			}
		}
		actions = append(actions, hint{"a", L("归档"), L("a归档")})
		// 放得下才列 t，免得把别的键挤成缩写；帮助页里有。
		rounds := hint{"t", L("全部轮次"), L("t轮次")}
		if p.allRounds {
			rounds = hint{"t", L("回到列表"), L("t列表")}
		}
		if more := append(slices.Clone(actions), rounds); p.allRounds || fullWidth(more) <= w {
			actions = more
		}
	}
	move := hint{"↑↓", L("移动"), L("↑↓移动")}
	if p.allRounds && p.sel.member == "" {
		move = hint{"↑↓", L("滚动"), L("↑↓滚动")}
	}
	global := []hint{move, {"/", L("搜索"), L("/搜索")}, {"m", L("管理"), L("m管理")}}
	tail := []hint{{"?", L("帮助"), L("?帮助")}, {"q", L("退出"), L("q退出")}}
	// 窄屏放不下时不列上报键（帮助页里有），免得挤掉退出。
	if report := (hint{"b", L("上报"), L("b上报")}); compactWidth(append(append(slices.Clone(global), report), tail...)) <= w {
		global = append(global, report)
	}
	last := append(global, tail...)
	// 只有常驻面板能这样返回。
	if back := (hint{L("再按打开面板的快捷键"), L("返回刚才的会话"), ""}); p.dir != "" && p.hostKind == "rex" {
		if more := append(slices.Clone(last), back); fullWidth(more) <= w {
			last = more
		}
	}
	out := []string{p.hintLine(w, last)}
	if len(actions) > 0 {
		out = append([]string{p.hintLine(w, actions)}, out...)
	}
	return out
}

func compactWidth(hints []hint) int {
	n := len(hints) - 1
	for _, h := range hints {
		n += textWidth(h.compact)
	}
	return n
}

// fullWidth 是按键写全、间隔最小时的宽度。
func fullWidth(hints []hint) int {
	n := len(hints) - 1
	for _, h := range hints {
		n += textWidth(h.key + " " + h.label)
	}
	return n
}

func (p *panel) hintLine(w int, hints []hint) string {
	block := func(h hint) bool { return p.clickable(hitKey) && hintKey(h.key) != "" }
	for _, gap := range []string{"   ", "  ", " "} {
		var spans []span
		n := 0
		for i, h := range hints {
			sep := gap
			if i == 0 {
				sep = ""
			}
			n += textWidth(sep + h.key + " " + h.label)
			if block(h) {
				n += p.buttonExtra()
				spans = append(spans, span{sep, ""}, p.button(h.key+" "+h.label, hintKey(h.key), ""))
				continue
			}
			spans = append(spans, span{sep, ""}, span{h.key, styleBold}, span{" " + h.label, styleDim})
		}
		if n <= w {
			return p.line(w, spans...)
		}
	}
	short := make([]string, len(hints))
	for i, h := range hints {
		short[i] = h.compact
	}
	if !p.clickable(hitKey) {
		return p.line(w, span{strings.Join(short, " "), ""})
	}
	// 方括号本身能分开相邻的键，放不下时省掉空格。
	sep := " "
	if compactWidth(hints)+len(hints)*p.buttonExtra() > w {
		sep = ""
	}
	var spans []span
	for i, h := range hints {
		if i > 0 {
			spans = append(spans, span{sep, ""})
		}
		spans = append(spans, p.button(short[i], hintKey(h.key), ""))
	}
	return p.line(w, spans...)
}

func clip(lines []string, n int) []string { return lines[:min(len(lines), max(n, 1))] }

// wrapText 按显示宽度折行。连续的非空格 ASCII 整段换行，免得拆开单词和 [y/N]；比整行宽的才硬拆。
func wrapText(s string, w int) []string {
	var out []string
	line, n := "", 0
	add := func(part string, width int) {
		if n > 0 && n+width > w {
			out, line, n = append(out, line), "", 0
		}
		line, n = line+part, n+width
	}
	rs := []rune(s)
	for i := 0; i < len(rs); {
		j := i
		for j < len(rs) && rs[j] > ' ' && rs[j] < 0x7f {
			j++
		}
		if j > i && j-i <= w {
			add(string(rs[i:j]), j-i)
			i = j
			continue
		}
		for j = max(j, i+1); i < j; i++ {
			add(string(rs[i]), runeWidth(rs[i]))
		}
	}
	return append(out, line)
}

// enterLabel 是选中行末尾打开块上的字。
func (p *panel) enterLabel() string {
	if p.sel.more {
		return L("回车") + " " + L("展开")
	}
	if r := p.rows[p.sel.key]; r != nil && p.sel.member == "" {
		if g, _ := r.classify(); g == groupClosed && !r.notFound() {
			return L("回车") + " " + L("重开")
		}
	}
	return L("回车") + " " + L("打开")
}

// selectedRow 是打开了鼠标时的选中行：整行同一底色，保留各段的可点记号和闪色；open 放得下才画在末尾。
func (p *panel) selectedRow(w int, spans []span, open string) string {
	return p.selectedAs("› ", w, spans, open)
}

// selectedAs 同上，lead 是行首两列：两行一项的第二行不重复记号。
func (p *panel) selectedAs(lead string, w int, spans []span, open string) string {
	const opening = "48;5;231;38;5;25"
	out, used := p.style(lead, styleSelected), 2
	for _, s := range spans {
		if w-used <= 0 {
			break
		}
		text := fit(s.text, w-used)
		used += textWidth(text)
		code, tag, _ := strings.Cut(s.code, "\x00")
		switch code {
		case styleFlash:
		case stateStyle[stateYou], stateStyle[stateDone], stateStyle[stateStalled], stateStyle[stateBusy], stateStyle[stateIdle]: // 色块两栏同色
		case styleRunning: // 绿点留着自己的前景色
			code = styleSelected + ";" + styleRunning
		default:
			code = styleSelected
		}
		out += p.segment(text, tagged(code, tag))
	}
	if open != "" {
		if width := textWidth(open) + p.buttonExtra(); w-used > width {
			if tag := p.target(hitTarget{kind: hitKey, sel: p.sel, key: "enter"}); tag != "" {
				return out + p.style(strings.Repeat(" ", w-used-width), styleSelected) + p.segment(open, tagged(opening, tag))
			}
		}
	}
	return out + p.style(strings.Repeat(" ", max(0, w-used)), styleSelected)
}

// flashID 区分数值属于哪个编组的哪个任务。
func (r *panelRow) flashID() string {
	return r.key.runtime + "/" + r.key.id + "|" + r.cur().task + "|"
}
