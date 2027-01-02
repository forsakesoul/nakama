package main

// 面板的单击、能点与会变的记号。只在真实终端里打开（panelMouse.on），关着时画面与按键和原来一样。
//
// 能点的段和会变的数字在排版时夹上零宽记号，画面定稿后再换算成列范围：
// 滚动、裁剪、详情并排右移都不用另算坐标。

import (
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	panelClickGuard = 500 * time.Millisecond // 刚进入或刚得到焦点时的点击不算数
	panelFlashFor   = time.Second

	styleButton = "48;5;240;38;5;231"
	styleLive   = "1"
	styleFlash  = "30;42"

	markStart = "\x1b]nk;"
	markEnd   = "\x07"
)

type hitKind int

const (
	hitRow    hitKind = iota + 1 // 行内空白处：只选中
	hitTeam                      // 项目名：选中后按回车规则
	hitMember                    // 成员编号：选中后前往
	hitKey                       // 底色块：等于按键
	hitFilter                    // 结论行的一类：只看它，再点取消
)

// hitTarget 是画面上一处能点的东西；seen 是画它时的状态，点下去时对不上就不执行。
type hitTarget struct {
	kind hitKind
	sel  panelSel
	key  string
	seen string
	// group 是 hitFilter 要筛的那一类。
	group panelGroup
}

// hitZone 是 line 行上 [from, to) 列。
type hitZone struct {
	line, from, to int
	target         hitTarget
}

// flashNum 是画面上一个会变的数值。
type flashNum struct{ key, text string }

type panelMouse struct {
	on bool

	targets []hitTarget // 本次排版登记的
	nums    []flashNum
	slots   []animSlot // 本次 resolve 找到的会动图标
	zones   []hitZone  // 已经写到屏幕上的那一帧

	press *hitZone // 按下的那一块；松开要在同一块
	guard time.Time
	fired bool // 本批输入里已经执行过一次点击

	shown    map[string]string
	flash    map[string]time.Time
	flashDue time.Time
}

// ---- 记号 ----

// tagged 把记号附在样式后面，line 画这一段时再展开。
func tagged(code, tag string) string {
	if tag == "" {
		return code
	}
	return code + "\x00" + tag
}

// clickable 报告此刻画的这类目标能不能点：确认框、改名、选设备、帮助时不能；搜索时只有行能点。
func (p *panel) clickable(kind hitKind) bool {
	return p.mouse.on && (p.mode == modeList || p.mode == modeSearch && kind != hitKey)
}

// op 是点这个目标会执行的按键；只选中的行为空。
func (t hitTarget) op() string {
	switch t.kind {
	case hitKey:
		return t.key
	case hitRow, hitFilter:
		return ""
	}
	return "enter"
}

// target 登记一个目标并返回它的记号；不能点时为空。
func (p *panel) target(t hitTarget) string {
	if !p.clickable(t.kind) {
		return ""
	}
	if r := p.rows[t.sel.key]; r != nil && !t.sel.more {
		// 同一行的目标连着登记，指纹只算一次。
		if n := len(p.mouse.targets); n > 0 && p.mouse.targets[n-1].sel.key == t.sel.key && !p.mouse.targets[n-1].sel.more {
			t.seen, _, _ = strings.Cut(p.mouse.targets[n-1].seen, "\x01")
		} else {
			t.seen = r.fingerprint()
		}
		if t.op() == "enter" {
			t.seen = r.printFor("enter", t.sel)
		}
	}
	p.mouse.targets = append(p.mouse.targets, t)
	letter := "h"
	switch t.kind {
	case hitKey:
		letter = "b"
	case hitRow:
		letter = "r"
	case hitFilter:
		letter = "f"
	}
	return letter + strconv.Itoa(len(p.mouse.targets)-1)
}

func openMark(tag string) string { return markStart + tag + markEnd }

// segment 画一段：项目名和成员加下划线，按键是底色块（无颜色时加方括号），哑终端保持纯文本。
func (p *panel) segment(text, code string) string {
	code, tag, _ := strings.Cut(code, "\x00")
	if tag == "" {
		return p.style(text, code)
	}
	if tag[0] == 'a' {
		return p.iconSegment(tag)
	}
	body := strings.TrimRight(text, " ")
	rest := p.style(text[len(body):], code)
	switch {
	case body == "":
		return rest
	case tag[0] == 'h' && !p.dumb:
		if p.noColor {
			body = "\x1b[4m" + body + "\x1b[0m"
		} else {
			body = "\x1b[" + strings.TrimPrefix(code+";4", ";") + "m" + body + "\x1b[0m"
		}
	case tag[0] == 'b' && p.noColor && !p.dumb:
		body = "[" + body + "]"
	default:
		body = p.style(body, code)
	}
	return openMark(tag) + body + openMark("/") + rest
}

// buttonExtra 是无颜色时一个底色块比文字多占的列数。
func (p *panel) buttonExtra() int {
	if p.mouse.on && p.noColor && !p.dumb {
		return 2
	}
	return 0
}

// hintKey 是底部提示对应的按键；没有单一按键的返回空串。
func hintKey(key string) string {
	switch key {
	case L("回车"):
		return "enter"
	case "→":
		return "right"
	case "←":
		return "left"
	case "n", "s", "r", "a", "t", "m", "/", "?", "q", "b":
		return key
	}
	return ""
}

// button 是一个底色块；key 为空或此刻不能点时是普通文字。
func (p *panel) button(text, key, code string) span {
	if key == "" {
		return span{text, code}
	}
	tag := p.target(hitTarget{kind: hitKey, sel: p.sel, key: key})
	if tag == "" {
		return span{text, code}
	}
	return span{text, tagged(styleButton, tag)}
}

// number 是一个会变的数值：进行中的和上一帧不同就闪一下。结束了的不登记，没闪完的也就停了。
func (p *panel) number(live bool, id, text, code string) span {
	if !live || !p.mouse.on || p.noColor || text == "" || text == unknownValue {
		return span{text, code}
	}
	now := panelNow()
	if prev, ok := p.mouse.shown[id]; ok && prev != text && !now.Before(p.mouse.flash[id]) {
		if p.mouse.flash == nil {
			p.mouse.flash = map[string]time.Time{}
		}
		p.mouse.flash[id] = now.Add(panelFlashFor)
	}
	if now.Before(p.mouse.flash[id]) {
		code = styleFlash
	}
	p.mouse.nums = append(p.mouse.nums, flashNum{id, text})
	return span{text, tagged(code, "n"+strconv.Itoa(len(p.mouse.nums)-1))}
}

// tone 是会变的数值在进行中与已结束时的样式。
func (p *panel) tone(live bool, code string) string {
	switch {
	case !p.mouse.on:
		return code
	case live:
		return styleLive
	}
	return styleGray
}

// dotted 把以“● ”开头的段拆成绿点和正文。
func dotted(spans []span) []span {
	for i, s := range spans {
		if rest, ok := strings.CutPrefix(s.text, "● "); ok {
			return slices.Concat(spans[:i], []span{{"● ", styleRunning}, {rest, s.code}}, spans[i+1:])
		}
	}
	return spans
}

// resolve 去掉记号，记下这一帧的目标位置和画出来的数值。
func (m *panelMouse) resolve(lines []string) (out []string, zones []hitZone, seen []flashNum) {
	out = make([]string, len(lines))
	m.slots = m.slots[:0]
	for y, line := range lines {
		if !strings.Contains(line, markStart) {
			out[y] = line
			continue
		}
		var b strings.Builder
		type open struct {
			tag  string
			from int
		}
		var stack []open
		col, row := 0, ""
		for i := 0; i < len(line); {
			if rest, ok := strings.CutPrefix(line[i:], markStart); ok {
				end := strings.Index(rest, markEnd)
				tag := rest[:end]
				i += len(markStart) + end + len(markEnd)
				switch tag[0] {
				case 'r':
					row = tag
				case '/':
					o := stack[len(stack)-1]
					stack = stack[:len(stack)-1]
					n, _ := strconv.Atoi(o.tag[1:])
					if o.tag[0] == 'a' {
						m.slots = append(m.slots, animSlot{y, o.from, n})
					} else if o.tag[0] == 'n' {
						seen = append(seen, m.nums[n])
					} else {
						zones = append(zones, hitZone{y, o.from, col, m.targets[n]})
					}
				default:
					stack = append(stack, open{tag, col})
				}
				continue
			}
			// 只在 ESC 处试正则：逐字符试会把整行反复扫一遍，空闲时的 CPU 就超了。
			if line[i] == 0x1b {
				if esc := panelEscapes.FindStringIndex(line[i:]); esc != nil && esc[0] == 0 {
					b.WriteString(line[i : i+esc[1]])
					i += esc[1]
					continue
				}
			}
			r, n := utf8.DecodeRuneInString(line[i:])
			col += runeWidth(r)
			b.WriteString(line[i : i+n])
			i += n
		}
		// 整行的目标排在段后面：段优先。
		if row != "" {
			n, _ := strconv.Atoi(row[1:])
			zones = append(zones, hitZone{y, 0, panelMaxWidth, m.targets[n]})
		}
		out[y] = b.String()
	}
	return out, zones, seen
}

// commit 在这一帧确实写到屏幕上后生效。
func (m *panelMouse) commit(zones []hitZone, seen []flashNum) {
	if !slices.Equal(zones, m.zones) {
		m.zones, m.press = zones, nil
	}
	shown, flash := map[string]string{}, map[string]time.Time{}
	m.flashDue = time.Time{}
	now := panelNow()
	for _, n := range seen {
		shown[n.key] = n.text
		if at := m.flash[n.key]; now.Before(at) {
			flash[n.key] = at
			if m.flashDue.IsZero() || at.Before(m.flashDue) {
				m.flashDue = at
			}
		}
	}
	m.shown, m.flash = shown, flash
}

func (m *panelMouse) at(x, y int) *hitZone {
	for _, z := range m.zones {
		if z.line == y && x >= z.from && x < z.to {
			return &z
		}
	}
	return nil
}

// shield 丢掉按下状态，接下来半秒内的鼠标不算数。
func (p *panel) shield() {
	p.mouse.press, p.mouse.guard = nil, panelNow().Add(panelClickGuard)
}

// ---- 事件 ----

// 解码器交给主循环的非按键事件都以 NUL 开头，按键不会是这样。
const (
	evFocusIn  = "\x00in"
	evFocusOut = "\x00out"
	evBad      = "\x00bad"
	evMouse    = "\x00<"
)

// pointer 处理鼠标与焦点事件，它们不走按键分支。
func (p *panel) pointer(ev string) {
	switch ev {
	case evFocusIn:
		p.scene.blurred, p.scene.touched = false, panelNow()
		// 不在前台时别的程序可能写花了屏幕：整屏重画一次。
		p.painted.lines, p.dirty = nil, true
		p.shield()
		return
	case evFocusOut:
		p.scene.blurred = true
		p.mouse.press = nil
		return
	case evBad:
		// 断开的单击会先露出一个 Esc：认出来就撤掉待退，两个包各断一次不能凑成连按两下。
		p.mouse.press = nil
		p.disarmEsc()
		return
	}
	body, ok := strings.CutPrefix(ev, evMouse)
	if !ok || p.mouse.fired {
		return
	}
	final := body[len(body)-1]
	f := strings.Split(body[:len(body)-1], ";")
	button, _ := strconv.Atoi(f[0])
	x, _ := strconv.Atoi(f[1])
	y, _ := strconv.Atoi(f[2])
	// 按下就算有了动作：撤掉“再按一次 Esc”。
	if final == 'M' {
		p.scene.touched, p.scene.blurred = panelNow(), false
		p.disarmEsc()
		p.escape.held = false
	}
	if p.narrow || p.mode == modeConfirm || p.mode == modeRename || p.mode == modeClient || panelNow().Before(p.mouse.guard) {
		p.mouse.press = nil
		return
	}
	switch {
	case button == 64 || button == 65:
		p.mouse.press = nil
		if p.mode == modeList || p.mode == modeSearch {
			p.key(map[int]string{64: "up", 65: "down"}[button])
		}
	case final == 'M':
		p.mouse.press = p.mouse.at(x-1, y-1)
	default:
		pressed := p.mouse.press
		p.mouse.press = nil
		if z := p.mouse.at(x-1, y-1); pressed != nil && z != nil && *z == *pressed {
			p.click(z.target)
		}
	}
}

// click 执行一个目标：只走现有的按键与选择，画面上看到的和现在对不上就只刷新。
func (p *panel) click(t hitTarget) {
	p.dirty = true
	if t.kind == hitFilter {
		p.mouse.fired = true
		p.toggleFilter(t.group)
		return
	}
	if t.kind == hitKey {
		// 对选中项的操作绑定画它时的那一项。
		switch t.key {
		case "enter", "s", "r", "a", "n", "t", "right", "left":
			if !p.same(t) {
				p.sayMoved(t)
				return
			}
		}
		p.mouse.fired = true
		p.jumped = time.Time{}
		p.key(t.key)
		return
	}
	if !slices.Contains(p.selectable(), panelSel{key: t.sel.key, more: t.sel.more}) {
		return
	}
	if !t.sel.more {
		r := p.rows[t.sel.key]
		// 这里只看行变没变；回车去处由下面的 same 比，变了才说得出话。
		base, _, _ := strings.Cut(t.seen, "\x01")
		if stale(base, r.fingerprint()) {
			return
		}
		if t.sel.member != "" && (r.disk.team == nil || !slices.Contains(r.disk.team.members(), t.sel.member)) {
			return
		}
	}
	if p.mode == modeSearch {
		p.mode = modeList
	}
	p.pick(t.sel)
	// pick 收尾会应用搜索期间存下的刷新：行变了或光标挪走了，只留选中。
	if t.kind == hitRow {
		return
	}
	if !p.same(t) {
		p.sayMoved(t)
		return
	}
	p.mouse.fired = true
	p.key("enter")
}

// same 报告光标仍在 t 指的那一项上，且那一行和画它时一样。
func (p *panel) same(t hitTarget) bool {
	if p.sel != t.sel {
		return false
	}
	// “还有 N 个”没有对应的行；别的行没了就是目标已删，不能放行去开旁边的。
	if p.sel.more {
		return true
	}
	r := p.rows[p.sel.key]
	return r != nil && !stale(t.seen, r.printFor(t.op(), t.sel))
}

// sayMoved：要打开的那一下因为画面已经变了而没做时说明一句。
func (p *panel) sayMoved(t hitTarget) {
	if t.op() == "enter" && p.sel == t.sel {
		p.say("%s", L("编组状态已变化，画面已刷新；未执行，请确认后再按一次。"))
	}
}

// pick 把光标直接放到 sel 上，收尾和用方向键走过去一样。
func (p *panel) pick(sel panelSel) {
	defer p.flush()
	if r := p.rows[p.sel.key]; r != nil {
		r.expanded = false
	}
	member := sel.member
	sel.member = ""
	p.allRounds, p.roundScroll = false, 0
	p.sel, p.moved, p.filled, p.jumped = sel, true, true, time.Time{}
	p.keyAt = panelNow()
	if member != "" {
		p.expand(sel.key)
		p.sel.member = member
	}
	p.ensureSelection()
	p.readSelected()
}

// ---- 解码 ----

const (
	panelMouseMax   = 24          // 完整的 SGR 鼠标序列不会更长
	panelMouseQuiet = time.Second // 丢弃中的残尾隔这么久没有新字节就算结束
)

// 丢弃状态：坏掉或超时的鼠标序列，后面的字节都不能当按键。不存字节，长度不限。
//
// 单个 ESC 超时后按键照发，之后依次只等 [ 和 <（late → angle），每等到一个重新计时；
// 等到 < 就丢到序列结束（rest）。等待中来了别的输入，立刻按普通输入处理。
type mouseDiscard struct {
	late  bool // 等 ESC 之后的 [
	held  bool // [ 到了，还在 pending 里等下一次读
	angle bool // 等 <
	rest  bool // 认出过 ESC [ <，丢到 M、m、新的 ESC、Ctrl-C 或静默够久为止
	until time.Time
}

func (d *mouseDiscard) arm(angle bool) {
	*d = mouseDiscard{angle: angle, rest: !angle, until: panelNow().Add(panelMouseQuiet)}
}

// afterEsc 记下一个超时发出的 Esc。Esc 照常生效，这里只多认它后面的 [<。
func (d *mouseDiscard) afterEsc() {
	*d = mouseDiscard{late: true, until: panelNow().Add(panelMouseQuiet)}
}

// matchLate 处理 Esc 之后等 [ 的阶段。[ 单独到时先留一次读（半截序列的短超时），
// 超时就照常当按键发出，但继续等 <。ev 是要先发出的事件，hold 表示这批先不解。
func (d *mouseDiscard) matchLate(b []byte, flush bool) (rest []byte, ev string, hold bool) {
	if !d.late || len(b) == 0 {
		return b, "", false
	}
	now := panelNow()
	if !now.Before(d.until) || b[0] != '[' {
		d.late = false
		return b, "", false
	}
	if !d.held {
		d.held, d.until = true, now.Add(panelMouseQuiet)
	}
	switch {
	case len(b) == 1 && !flush:
		return b, "", true
	case len(b) == 1:
		d.late, d.angle = false, true
		return nil, "[", false
	case b[1] == '<':
		d.arm(false)
		return b[2:], evBad, false
	}
	d.late = false
	return b, "", false
}

// eat 吞掉残尾，返回剩下的输入。
func (d *mouseDiscard) eat(b []byte) []byte {
	if !d.angle && !d.rest {
		return b
	}
	now := panelNow()
	if !now.Before(d.until) {
		*d = mouseDiscard{}
		return b
	}
	if d.angle && len(b) > 0 {
		d.angle, d.rest = false, b[0] == '<'
		if d.rest {
			b, d.until = b[1:], now.Add(panelMouseQuiet)
		}
	}
	for d.rest && len(b) > 0 {
		c := b[0]
		// 这两个字节不会出现在鼠标序列里：到了就结束丢弃，照常处理。
		if c == 0x1b || c == 0x03 {
			d.rest = false
			break
		}
		b, d.rest, d.until = b[1:], c != 'M' && c != 'm', now.Add(panelMouseQuiet)
	}
	return b
}

// sgrMouse 解 b 开头的 ESC [ <。n 为 0 表示还没收全。
func sgrMouse(b []byte, flush bool, d *mouseDiscard) (ev string, n int) {
	for i := 3; i < len(b) && i < panelMouseMax; i++ {
		switch c := b[i]; {
		case c == ';' || c >= '0' && c <= '9':
			continue
		case c == 'M' || c == 'm':
			return mouseEvent(string(b[3:i]), c), i + 1
		case c == 0x1b:
			return evBad, i
		default:
			d.arm(false)
			return evBad, i
		}
	}
	if len(b) < panelMouseMax && !flush {
		return "", 0
	}
	d.arm(false)
	return evBad, min(len(b), panelMouseMax)
}

// mouseEvent 只认不带修饰键的左键和滚轮。
func mouseEvent(body string, final byte) string {
	f := strings.Split(body, ";")
	if len(f) != 3 {
		return evBad
	}
	var v [3]int
	for i, s := range f {
		x, err := strconv.Atoi(s)
		if err != nil || len(s) > 5 {
			return evBad
		}
		v[i] = x
	}
	if v[1] < 1 || v[2] < 1 || v[0] != 0 && (v[0] != 64 && v[0] != 65 || final != 'M') {
		return evBad
	}
	return evMouse + body + string(final)
}
