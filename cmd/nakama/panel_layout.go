package main

// 面板排版：结论行、两行一项的列表、右栏详情和两栏拼接。这里只排传进来的内容，不读面板状态、不读盘。

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

const (
	// 终端到这么多列才分两栏；两栏时整屏最宽 panelWideMax。
	panelTwoColumns = 150
	panelWideMax    = 200
	panelColumnGap  = 3
)

// boardPen 是排版用到的两种画法，由面板提供。
type boardPen interface {
	buttonExtra() int
	line(w int, spans ...span) string
	selectedAs(lead string, w int, spans []span, open string) string
	openSpan(open string) (span, bool)
}

// boardSplit 把两栏时的总宽分给左右两栏。
func boardSplit(w int) (left, right int) {
	right = max(58, min(72, w*2/5))
	return w - right - panelColumnGap, right
}

// ---- 色块与图标 ----

// boardState 是色块表现的状态，编组和成员共用，两栏同色。
type boardState uint8

const (
	stateYou boardState = iota
	stateDone
	stateStalled
	stateBusy
	stateIdle
	stateRested
	stateClosed
	stateUnknown
	stateLoading
	stateBlocked
)

func groupState(g panelGroup) boardState {
	switch g {
	case groupNeedYou:
		return stateYou
	case groupDone:
		return stateDone
	case groupStalled:
		return stateStalled
	case groupBusy:
		return stateBusy
	case groupIdle:
		return stateIdle
	case groupRested:
		return stateRested
	case groupClosed:
		return stateClosed
	case groupUnknown:
		return stateUnknown
	}
	return stateLoading
}

func stateLabel(s boardState) string {
	switch s {
	case stateYou:
		return L("等你")
	case stateDone:
		return L("做完了")
	case stateStalled:
		return L("停住")
	case stateBusy:
		return L("工作中")
	case stateIdle:
		return L("空闲")
	case stateRested:
		return L("已收起")
	case stateClosed:
		return L("已关闭")
	case stateUnknown:
		return L("未知")
	case stateBlocked:
		return L("受阻")
	}
	return L("读取中")
}

// stateTitle 是单独成词时的写法：英文首字母大写。
func stateTitle(s boardState) string {
	label := stateLabel(s)
	if label != "" && label[0] >= 'a' && label[0] <= 'z' {
		label = string(label[0]-'a'+'A') + label[1:]
	}
	return label
}

var stateStyle = map[boardState]string{
	stateYou:     "48;5;166;38;5;231;1",
	stateDone:    "48;5;97;38;5;231;1",
	stateStalled: "48;5;179;38;5;16;1",
	stateBusy:    "48;5;29;38;5;231;1",
	stateIdle:    styleDim,
	stateBlocked: "48;5;179;38;5;16;1",
	stateRested:  styleGray,
	stateClosed:  styleGray,
	stateUnknown: styleGray,
	stateLoading: styleGray,
}

// boardIcon 是状态或成员动作前的图标；只用占两列、不带变体选择符和连接符的 emoji。
type boardIcon uint8

const (
	iconYou boardIcon = iota
	iconDone
	iconStalled
	iconBusy
	iconIdle
	iconRested
	iconClosed
	iconUnknown
	iconLoading
	iconBlocked
	iconRun
	iconFix
	iconReview
	iconWait
)

// 每个图标两帧，单帧的不动。帧与样稿一致。
var boardIcons = map[string][][]string{
	iconsVoyage: {{"🙋", "👋"}, {"🎁"}, {"⚓"}, {"⛵", "🌊"}, {"🎣"}, {"💤"}, {"📦"}, {"❓"}, {"🔄"}, {"🚧"},
		{"🔨", "💥"}, {"🔧", "🔩"}, {"🔭", "👀"}, {"☕"}},
	iconsAnimals: {{"🐶", "🦴"}, {"🦋"}, {"🐌"}, {"🐝", "🌼"}, {"🐱"}, {"💤"}, {"📦"}, {"❓"}, {"🔄"}, {"🚧"},
		{"🦫", "🌲"}, {"🐙", "🔧"}, {"🦉", "👀"}, {"🐢"}},
}

// boardLook 是色块的画法；icons 为 none 或终端画不了 emoji 时只写字。
type boardLook struct {
	icons string
	// move 登记一个会动的图标，返回它的记号；nil 时固定第一帧。
	move func(frames []string, style string) string
}

func (k boardLook) frames(i boardIcon) []string {
	if set := boardIcons[k.icons]; set != nil {
		return set[i]
	}
	return nil
}

// width 是色块的固定列数：最长的状态名加两边空格，有图标再加 3。
func (k boardLook) width() int {
	n := 0
	for s := stateYou; s <= stateBlocked; s++ {
		n = max(n, textWidth(stateTitle(s)))
	}
	if boardIcons[k.icons] != nil {
		n += 3
	}
	return n + 2
}

// badge 是左对齐的色块：图标固定在同一列，文字从同一列开始。icon 省略时用状态自己的。
func (k boardLook) badge(s boardState, icon ...boardIcon) []span {
	i := boardIcon(s)
	if len(icon) > 0 {
		i = icon[0]
	}
	code, w := stateStyle[s], k.width()
	frames := k.frames(i)
	if frames == nil {
		return []span{{pad(" "+stateTitle(s), w), code}}
	}
	mark := code
	if k.move != nil && len(frames) > 1 {
		mark = tagged(code, k.move(frames, code))
	}
	return []span{{" ", code}, {frames[0], mark}, {pad(" "+stateTitle(s), w-1-textWidth(frames[0])), code}}
}

// ---- 结论行 ----

// boardCount 是结论行里的一类；tag 是点它筛选的记号。
type boardCount struct {
	group panelGroup
	n     int
	tag   string
	name  string // 替换默认的类别名
}

func (c boardCount) text() string {
	if c.group == groupNeedYou {
		return fmt.Sprintf(L("%d 组等你"), c.n)
	}
	return fmt.Sprintf("%s %d", cmp.Or(c.name, stateTitle(groupState(c.group))), c.n)
}

// boardTop 是结论行的内容。counts 按显示顺序；没有的不显示，正在筛的那一类即使空了也留着好取消。
type boardTop struct {
	title    span
	counts   []boardCount
	filter   panelGroup
	filtered bool
	today    string // 今天的 token 与费用，放不下先去掉
	right    []span // 搜索与数据新旧
}

// minor 是放不下时先去掉的类别。
func (c boardCount) minor() bool { return c.group == groupIdle || c.group == groupClosed }

func boardHeader(pen boardPen, w int, top boardTop) string {
	build := func(minor, today bool) ([]span, int) {
		spans, used := []span{top.title}, textWidth(top.title.text)
		for _, c := range top.counts {
			active := top.filtered && top.filter == c.group
			if c.n == 0 && !active || c.minor() && !minor && !active {
				continue
			}
			code := styleDim
			switch c.group {
			case groupNeedYou:
				code = stateStyle[stateYou]
			case groupDone:
				code = "38;5;141;1"
			case groupStalled:
				code = "38;5;179;1"
			case groupBusy:
				code = styleRunning + ";1"
			}
			text := c.text()
			if c.group == groupNeedYou {
				text = " " + text + " "
			}
			if active {
				code += ";4"
			}
			spans = append(spans, span{"  ", ""}, span{text, tagged(code, c.tag)})
			used += 2 + textWidth(text)
		}
		for _, s := range top.right {
			used += textWidth(s.text)
			if _, tag, ok := strings.Cut(s.code, "\x00"); ok && tag[0] == 'b' {
				used += pen.buttonExtra()
			}
		}
		if today && top.today != "" {
			used += 3 + textWidth(top.today)
		}
		return spans, used
	}
	var spans []span
	used, today := 0, false
	for _, try := range []struct{ minor, today bool }{{true, true}, {true, false}, {false, false}} {
		today = try.today
		if spans, used = build(try.minor, try.today); used+2 <= w {
			break
		}
	}
	if used+2 > w {
		return pen.line(w, spans...)
	}
	spans = append(spans, span{strings.Repeat(" ", w-used), ""})
	if today && top.today != "" {
		spans = append(spans, span{top.today, styleDim}, span{"   ", ""})
	}
	return pen.line(w, append(spans, top.right...)...)
}

// ---- 列表 ----

// boardDoing 是第二行里的一段：谁在做什么、多久。
type boardDoing struct {
	key, text, age string
	after          string // 跟在 text 后面的说明，放不下时先压 text
	need           bool
	tag            string // 点成员记号跳过去
}

// boardNote 是两行一项的第二行：开头一段、各成员、结尾该怎么办。全空就只有一行。
type boardNote struct {
	lead   span
	pieces []boardDoing
	tail   string
}

func (n boardNote) empty() bool { return n.lead.text == "" && len(n.pieces) == 0 }

// boardRow 是列表里的一个编组。
type boardRow struct {
	group        panelGroup
	missing      bool // 找不到，不能写成已关闭
	number       string
	project      span
	name, status span
	time, cost   span
	note         boardNote
	tail         string // 区分同名编组的 ID 尾缀
}

// boardItem 是列表里的一项：分组标题、编组或“还有 N 个”。
type boardItem struct {
	header   span // 非空时是分组标题
	more     string
	row      *boardRow
	selected bool
	tag      string // 整项的点击记号；两行同一个
}

// boardLine 是一个物理行；tag 非空时点这一行就是点那一项。
type boardLine struct {
	text, tag string
}

// boardList 是排好的列表；from、to 是选中项占的行 [from, to)，没有选中时 from 为 -1。
type boardList struct {
	lines    []boardLine
	from, to int
}

type boardListCols struct{ number, badge, project, name, status, time, cost int }

// lead 是编号列连同它后面的空格；没有编号列时不占位。
func (c boardListCols) lead() int {
	if c.number == 0 {
		return 0
	}
	return c.number + 1
}

// 任务名至少留这么多列。
const boardNameMin = 20

// boardColumns 先保项目和任务名：窄了依次收状态列、去掉费用、去掉总用时。
// status 只给单行的项；两行的项把它让给任务名。
func boardColumns(w int, look boardLook, items []boardItem) boardListCols {
	number := 0
	for _, it := range items {
		if r := it.row; r != nil {
			number = max(number, textWidth(r.number))
		}
	}
	// 编号最先让位：带着它会挤到别的列时不放。
	with, without := fitColumns(w, look, items, number), fitColumns(w, look, items, 0)
	if with.project < without.project || with.status < without.status || with.time < without.time || with.cost < without.cost || with.name == 0 {
		return without
	}
	return with
}

func fitColumns(w int, look boardLook, items []boardItem, number int) boardListCols {
	c := boardListCols{number: number, badge: look.width(), cost: 6, time: 6}
	project, status := 0, 0
	for _, it := range items {
		r := it.row
		if r == nil {
			continue
		}
		c.cost = max(c.cost, textWidth(r.cost.text))
		c.time = max(c.time, textWidth(r.time.text))
		project = max(project, textWidth(r.project.text))
		if r.note.empty() {
			status = max(status, textWidth(r.status.text))
		}
	}
	c.project = min(project, 16)
	if w < panelFullWidth {
		c.project = min(project, 12)
	}
	c.status = min(status, 24)
	// 行首记号 2 列，列间 1 列。
	rest := func() int {
		n := 2 + c.lead() + c.badge + 1 + c.project + 1
		for _, x := range []int{c.status, c.time, c.cost} {
			if x > 0 {
				n += x + 1
			}
		}
		return w - n
	}
	if over := boardNameMin - rest(); over > 0 {
		c.status = max(min(c.status, 14), c.status-over)
	}
	if rest() < boardNameMin {
		c.cost = 0
	}
	if rest() < boardNameMin {
		c.time = 0
	}
	if over := boardNameMin - rest(); over > 0 {
		c.project = max(min(c.project, 8), c.project-over)
	}
	if rest() < 8 {
		c.status = 0
	}
	c.name = max(0, rest())
	return c
}

func boardRight(s span, width int) []span {
	text := fit(s.text, width)
	return []span{{strings.Repeat(" ", max(0, width-textWidth(text))), ""}, {text, s.code}}
}

// rowSpans 是编组的第一行。
func (c boardListCols) rowSpans(look boardLook, r *boardRow, extra int, open ...span) []span {
	cell := func(s span, width int) span { return span{pad(s.text, width), s.code} }
	var out []span
	if c.number > 0 {
		out = append(boardRight(span{r.number, styleDim}, c.number), span{" ", ""})
	}
	state := groupState(r.group)
	if r.missing {
		state = stateUnknown
	}
	out = append(append(out, look.badge(state)...), span{" ", ""}, cell(r.project, c.project), span{" ", ""})
	name := c.name
	if !r.note.empty() && c.status > 0 {
		name += 1 + c.status
	}
	// 同名编组靠尾缀区分，只截正文。
	title := span{fit(r.name.text, name-textWidth(r.tail)) + r.tail, r.name.code}
	// 打开块只占任务名后面的空白，各列位置和截断宽度不因选中而变。
	if len(open) > 0 {
		// 方括号也占列。
		out = append(append(out, cell(title, name-textWidth(open[0].text)-extra)), open[0])
	} else {
		out = append(out, cell(title, name))
	}
	if r.note.empty() && c.status > 0 {
		out = append(out, span{" ", ""}, cell(r.status, c.status))
	}
	for i, width := range []int{c.time, c.cost} {
		if width > 0 {
			out = append(append(out, span{" ", ""}), boardRight([]span{r.time, r.cost}[i], width)...)
		}
	}
	return out
}

// noted 把说明接在正文后面；放不下时先压正文。正文剩不到 8 列时改压说明，
// 说明连 11 列都留不出来就只留正文。
func noted(text, after string, width int) string {
	if after == "" {
		return fit(text, width)
	}
	tail := " · " + after
	if room := width - textWidth(tail); room >= 8 || textWidth(text) <= room {
		return fit(text, room) + tail
	}
	if width-textWidth(text+" · ") >= 11 {
		return fit(text+tail, width)
	}
	return fit(text, width)
}

// full 是不截断时的正文连同说明。
func (d boardDoing) full() string {
	if d.after == "" {
		return d.text
	}
	return d.text + " · " + d.after
}

func (d boardDoing) width() int {
	n := textWidth(d.key)
	if text := d.full(); text != "" {
		n += 1 + textWidth(text)
	}
	if d.age != "" {
		n += 1 + textWidth(d.age)
	}
	return n
}

// second 是第二行，和项目列对齐。成员按传入的先后留，放不下的写“另有 N 人”。
func (c boardListCols) second(w int, note boardNote) []span {
	if note.empty() {
		return nil
	}
	indent := c.lead() + c.badge + 1
	out := []span{{strings.Repeat(" ", indent), ""}}
	room := w - 2 - indent
	if note.tail != "" {
		room -= 3 + textWidth(note.tail)
	}
	used := false
	sep := func() {
		if used {
			out = append(out, span{" · ", styleDim})
			room -= 3
		}
		used = true
	}
	if note.lead.text != "" {
		sep()
		text := fit(note.lead.text, room)
		out, room = append(out, span{text, note.lead.code}), room-textWidth(text)
	}
	more := func(n int) string { return fmt.Sprintf(L("另有 %d 人"), n) }
	for i, d := range note.pieces {
		// 后面还有人时给“另有 N 人”留位置。
		avail := room
		if used {
			avail -= 3
		}
		if left := len(note.pieces) - i - 1; left > 0 {
			avail -= 3 + textWidth(more(left))
		}
		text := d.full()
		if over := d.width() - avail; over > 0 {
			if i > 0 {
				sep()
				out = append(out, span{more(len(note.pieces) - i), styleDim})
				break
			}
			// 第一个一定写：压它的文字，不压成员记号和时长。
			text = noted(d.text, d.after, max(4, textWidth(text)-over))
		}
		sep()
		code := ""
		if d.need {
			code = styleNeed
		}
		out = append(out, span{d.key, tagged(roleStyle[keyKind(d.key)], d.tag)})
		if text != "" {
			out = append(out, span{" ", ""}, span{text, code})
		}
		room -= d.width() - textWidth(d.full()) + textWidth(text)
		if d.age != "" {
			out = append(out, span{" ", ""}, span{d.age, styleDim})
		}
	}
	if note.tail != "" {
		out = append(out, span{" · " + note.tail, styleDim})
	}
	return out
}

// boardRows 排出列表；一项一行或两行，选中和点击按项走。
func boardRows(pen boardPen, w int, look boardLook, items []boardItem, spaced bool, open string) boardList {
	out := boardList{from: -1}
	col := boardColumns(w, look, items)
	add := func(tag, lead string, selected bool, open string, spans []span) {
		text := ""
		if selected {
			text = pen.selectedAs(lead, w, spans, open)
		} else {
			text = pen.line(w, append([]span{{"  ", ""}}, spans...)...)
		}
		out.lines = append(out.lines, boardLine{text, tag})
	}
	for _, it := range items {
		start := len(out.lines)
		switch {
		case it.header.text != "":
			if spaced && len(out.lines) > 0 {
				out.lines = append(out.lines, boardLine{})
			}
			out.lines = append(out.lines, boardLine{text: pen.line(w, it.header)})
			continue
		case it.row == nil:
			add(it.tag, "› ", it.selected, open, []span{{strings.Repeat(" ", col.lead()+col.badge+1), ""}, {it.more, styleDim}})
		default:
			second := col.second(w, it.row.note)
			// 打开块放第二行末尾；那里放不下或只有一行时放任务名后的空白，再放不下就不画（底部有同样提示）。
			var inline []span
			tail := ""
			if it.selected && open != "" {
				width := textWidth(open) + pen.buttonExtra()
				used := 2
				for _, s := range second {
					used += textWidth(s.text)
				}
				name := col.name
				if !it.row.note.empty() && col.status > 0 {
					name += 1 + col.status
				}
				switch {
				case second != nil && w-used > width:
					tail = open
				case name-textWidth(it.row.name.text)-textWidth(it.row.tail) > width:
					if s, ok := pen.openSpan(open); ok {
						// buttonExtra 是无颜色时的方括号，一并从任务名的空白里扣。
						inline = []span{s}
					}
				}
			}
			add(it.tag, "› ", it.selected, "", col.rowSpans(look, it.row, pen.buttonExtra(), inline...))
			if second != nil {
				add(it.tag, "  ", it.selected, tail, second)
			}
		}
		if it.selected {
			out.from, out.to = start, len(out.lines)
		}
	}
	return out
}

// scroll 返回让选中项露出来的起始行：上方的分组标题尽量一起露出来，放不下整项时先保首行。
func (l boardList) scroll(offset, room int) int {
	offset = min(max(offset, 0), max(0, len(l.lines)-room))
	if l.from < 0 {
		return offset
	}
	if l.to > offset+room {
		offset = l.to - room
	}
	if l.from-1 < offset {
		offset = l.from - 1
		if l.to > offset+room {
			offset = l.from
		}
	}
	return max(0, offset)
}

// ---- 右栏详情 ----

// boardMember 是详情里的一个成员。
type boardMember struct {
	key           string
	state         boardState
	icon          boardIcon
	what, age     string
	after         string // 跟在 what 后面的说明
	cost          span
	more          string // 选中时多出的一行
	selected      bool
	tag           string
	need, stalled bool
}

// boardDetail 是右栏的内容。rounds 返回表头和最多 body 行轮次；totals 返回按给定宽度折好的合计行。
type boardDetail struct {
	state   boardState
	title   string
	need    span // 要不要你管
	members []boardMember
	rounds  func(w, body int) []string
	totals  func(w int) []string
	old     int    // 旧的未结条数
	foot    string // 进到成员后的编组 ID 与验收项
}

// 右栏剩下这么多空行才留给小景。
const boardSceneRows = 7

// boardMembers 返回表头和最多 body 个成员（选中的多一行说明）；选中的保持可见，所以每个都走得到。
func boardMembers(pen boardPen, w int, look boardLook, members []boardMember, body int) []string {
	const age, cost = 6, 7
	badge := look.width()
	what := max(8, w-2-3-1-badge-1-1-age-1-cost)
	at := slices.IndexFunc(members, func(m boardMember) bool { return m.selected })
	shown := body
	if at >= 0 && members[at].more != "" && body > 1 {
		shown--
	}
	start := max(0, min(at-shown+1, len(members)-shown))
	head := L("成员")
	if len(members) > shown {
		head += fmt.Sprintf(" %d/%d", min(len(members), start+shown), len(members))
	}
	out := []string{pen.line(w, span{pad("  "+head, 2+3+1+badge+1+what), styleDim}, span{" ", ""},
		span{strings.Repeat(" ", max(0, age-textWidth(L("多久")))) + L("多久"), styleDim}, span{" ", ""},
		span{strings.Repeat(" ", max(0, cost-textWidth(L("费用")))) + L("费用"), styleDim})}
	for _, m := range members[start:min(len(members), start+shown)] {
		code := ""
		switch {
		case m.need:
			code = styleNeed
		case m.stalled:
			code = "38;5;179"
		case m.state != stateBusy:
			code = styleDim
		}
		spans := append([]span{{pad(m.key, 3), tagged(roleStyle[keyKind(m.key)], m.tag)}, {" ", ""}}, look.badge(m.state, m.icon)...)
		spans = append(spans, span{" ", ""}, span{pad(noted(m.what, m.after, what), what), code}, span{" ", ""})
		spans = append(spans, boardRight(span{m.age, styleDim}, age)...)
		spans = append(spans, span{" ", ""})
		spans = append(spans, boardRight(m.cost, cost)...)
		if !m.selected {
			out = append(out, pen.line(w, append([]span{{"  ", ""}}, spans...)...))
			continue
		}
		out = append(out, pen.selectedAs("› ", w, spans, ""))
		if m.more != "" && body > 1 {
			out = append(out, pen.line(w, span{strings.Repeat(" ", 2+3+1+badge+1), ""}, span{m.more, styleDim}))
		}
	}
	return out
}

// boardNeed 把旧未结的条数并进“要不要你管”那一行。
func boardNeed(pen boardPen, w int, need span, old int) string {
	note := " · " + fmt.Sprintf(L("旧未结 %d"), old)
	return pen.line(w, span{fit(need.text, w-textWidth(note)), need.code}, span{note, styleDim})
}

// boardSide 排右栏，最多 height 行。依次是要不要你管、谁在做什么、轮次、合计、旧的未结。
// 矮的时候先压轮次，再压成员；旧的未结放不下整行时并到“要不要你管”后面。
// scene 是末尾留给小景的空行数，0 表示不画。
func boardSide(pen boardPen, w, height int, look boardLook, d boardDetail) (out []string, scene int) {
	if height <= 0 {
		return nil, 0
	}
	title := pen.line(w, append(look.badge(d.state), span{" ", ""}, span{d.title, styleBold})...)
	old := ""
	if d.old > 0 {
		old = fmt.Sprintf(L("另有 %d 条旧的未结"), d.old)
	}
	need := pen.line(w, d.need)
	// 成员至少留表头和三行，放不下就不单列旧的未结。
	if old != "" && height < 7 {
		need, old = boardNeed(pen, w, d.need, d.old), ""
	}
	out = []string{title, need}
	if height <= len(out) {
		return out[:height], 0
	}
	var tail []string
	if old != "" {
		tail = []string{pen.line(w, span{old, styleDim})}
	}
	// 矮到放不下成员表头和一行时不写。
	if d.foot != "" && height-len(out)-len(tail) > 3 {
		tail = append(tail, pen.line(w, span{d.foot, styleDim}))
	}
	room := height - len(out) - len(tail)
	gap := func() {
		if room > 0 {
			out, room = append(out, ""), room-1
		}
	}
	if room >= 3 {
		gap()
	}
	if room >= 2 {
		// 成员和轮次分剩下的高度：成员先拿，给轮次留表头加两行和一行合计。
		body := max(1, min(len(d.members)+1, room-1-5))
		if room < 10 {
			body = max(1, min(len(d.members)+1, room-1))
		}
		table := boardMembers(pen, w, look, d.members, body)
		out = append(out, table[:min(len(table), room)]...)
		room -= min(len(table), room)
	}
	var totals []string
	if d.totals != nil {
		totals = d.totals(w)
	}
	if d.rounds != nil && room >= 3 {
		gap()
		body := room - 1
		if body > len(totals)+1 {
			body -= len(totals) + 1
		} else {
			totals = nil
		}
		if body > 0 {
			table := d.rounds(w, body)
			out = append(out, table[:min(len(table), room)]...)
			room -= min(len(table), room)
		}
	}
	if len(totals) > 0 && room >= len(totals) {
		if room > len(totals) {
			gap()
		}
		out, room = append(out, totals...), room-len(totals)
	}
	if len(tail) > 0 {
		out = append(out, tail...)
	}
	if room > boardSceneRows {
		scene = min(room-1, boardSceneRows+1)
	}
	return out, scene
}

// ---- 两栏拼接 ----

// boardVisible 是一行画出来占的列数。
func boardVisible(s string) int {
	for {
		i := strings.Index(s, markStart)
		if i < 0 {
			break
		}
		j := strings.Index(s[i+len(markStart):], markEnd)
		if j < 0 {
			break
		}
		s = s[:i] + s[i+len(markStart)+j+len(markEnd):]
	}
	return textWidth(panelEscapes.ReplaceAllString(s, ""))
}

// boardSingle 是一栏时的列表行：整行可点。
func boardSingle(l boardLine) string {
	if l.tag == "" {
		return l.text
	}
	return openMark(l.tag) + l.text
}

// boardJoin 把左右两栏拼成 height 行。左栏整项的记号只圈左栏，点右栏不会打到左边那一项。
func boardJoin(pen boardPen, left []boardLine, right []string, width, height int) []string {
	out := make([]string, height)
	for i := range out {
		var l boardLine
		if i < len(left) {
			l = left[i]
		}
		text := l.text + strings.Repeat(" ", max(0, width-boardVisible(l.text)))
		if l.tag != "" {
			text = openMark("h"+l.tag[1:]) + text + openMark("/")
		}
		out[i] = text + pen.line(panelColumnGap, span{" │ ", styleDim})
		if i < len(right) {
			out[i] += right[i]
		}
	}
	return out
}
