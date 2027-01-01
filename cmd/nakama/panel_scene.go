package main

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// panelScreen 是已经成功写出去的物理帧。lines 为 nil 表示屏幕内容未知，下次整屏重画。
type panelScreen struct {
	lines      []string
	cols, rows int
}

// paint 返回把屏幕改成 lines 要写出的字节，没有要改的返回空串。
// 每一行都不超过 cols-1 列，样式在行内复位。
func (s *panelScreen) paint(lines []string, cols, rows int) string {
	sized := s.lines != nil && s.cols == cols && s.rows == rows
	if sized && slices.Equal(s.lines, lines) {
		return ""
	}
	// 比屏幕高的帧会滚屏，行号对不上，只能整屏写。
	if !sized || len(lines) > rows || len(s.lines) > rows {
		return "\x1b[H" + strings.Join(lines, "\x1b[K\r\n") + "\x1b[K\x1b[J"
	}
	var b strings.Builder
	for i, line := range lines {
		if i >= len(s.lines) || s.lines[i] != line {
			fmt.Fprintf(&b, "\x1b[%d;1H%s\x1b[K", i+1, line)
		}
	}
	if len(lines) < len(s.lines) {
		fmt.Fprintf(&b, "\x1b[%d;1H\x1b[J", len(lines)+1)
	}
	return b.String()
}

// ---- 动画 ----

// sceneTheme 对应配置项 panel.icons。
type sceneTheme uint8

const (
	themeSea sceneTheme = iota
	themePet
	themeNone
)

// sceneState 是小景表现的编组状态。
type sceneState uint8

const (
	sceneYou sceneState = iota
	sceneOn
	sceneStop
	sceneNew
	sceneIdle
	sceneClosed
)

// seaSpec 是第二行海面。
type seaSpec struct {
	width          int   // 占几列
	ships, stopped []int // 进行中、停住的编组编号，按列表顺序
	theme          sceneTheme
}

// sceneSpec 是右下角小景。
type sceneSpec struct {
	state         sceneState
	width, height int // 列数、文字行数（每行两个像素）
	theme         sceneTheme
}

const (
	sceneEvery   = time.Second     // 两帧之间至少隔这么久
	sceneIdleFor = 2 * time.Minute // 这么久没有操作就停
	sceneParty   = 5               // 彩带放几帧
	sceneMinCols = 30
	sceneMinRows = 7
	sceneMaxRows = 8
	sceneStill   = 3 // 静止时小景停在哪一帧
)

// sceneCell 是屏幕上的一格；宽字符的第二格 text 为空。
type sceneCell struct{ text, style string }

// sceneRegion 是排版留给动画的一块，行列从 0 起。
type sceneRegion struct {
	row, col int
	draw     func() [][]sceneCell
	cells    [][]sceneCell // 已经交给排版或写到屏幕上的那一帧
}

// panelScene 只产生内容；写屏都在面板主循环里。
type panelScene struct {
	motion  bool // 按 panel.motion 设置
	colors  bool // 256 色且没有 NO_COLOR
	emoji   bool
	blurred bool
	touched time.Time // 上次操作或重新得到焦点
	due     time.Time // 下一帧最早何时写；零值表示停表
	tick    int
	party   int // 还要放几帧彩带
	regions []*sceneRegion
}

func newPanelScene(noColor, dumb bool) panelScene {
	deep := strings.Contains(os.Getenv("TERM"), "256color") || os.Getenv("COLORTERM") != ""
	return panelScene{motion: true, colors: deep && !noColor, emoji: !dumb}
}

// begin 在每次整屏排版开始时调用，忘掉上一次的位置。
func (s *panelScene) begin() { s.regions = s.regions[:0] }

// sea 返回当前帧，正好 spec.width 列（没东西画时是空格），自带颜色和复位。
// row、col 是它在屏幕上的位置。返回值要原样拼进整行，不裁、不截、不在中间插样式。
func (s *panelScene) sea(row, col int, spec seaSpec) string {
	spec.ships, spec.stopped = slices.Clone(spec.ships), slices.Clone(spec.stopped)
	// 没有船也没有彩带的海面不会动，不占定时器。
	if spec.theme == themeNone || len(spec.ships) == 0 && s.party == 0 {
		return encodeCells(s.seaCells(spec))
	}
	return s.add(&sceneRegion{row: row, col: col, draw: func() [][]sceneCell { return [][]sceneCell{s.seaCells(spec)} }})[0]
}

// view 返回小景的当前帧，共 min(spec.height, sceneMaxRows) 行，占第 row 行起；
// 画不了时返回 nil：themeNone、没有 256 色，或小于 sceneMinCols × sceneMinRows。拼法同 sea。
func (s *panelScene) view(row, col int, spec sceneSpec) []string {
	spec.height = min(spec.height, sceneMaxRows)
	if spec.theme == themeNone || !s.colors || spec.width < sceneMinCols || spec.height < sceneMinRows {
		return nil
	}
	return s.add(&sceneRegion{row: row, col: col, draw: func() [][]sceneCell { return s.viewCells(spec) }})
}

func (s *panelScene) add(r *sceneRegion) (out []string) {
	r.cells = r.draw()
	s.regions = append(s.regions, r)
	for _, row := range r.cells {
		out = append(out, encodeCells(row))
	}
	return out
}

// advance 走一帧：返回只改变化片段要写出的字节，并把物理帧 lines 改成写完后的样子。
// 排版没有原样放进帧里的行不动。
func (s *panelScene) advance(lines []string) string {
	s.tick++
	if s.party > 0 {
		s.party--
	}
	var out strings.Builder
	for _, r := range s.regions {
		next := r.draw()
		for i, cells := range next {
			row := r.row + i
			// 没变的行不编码：每帧都走到这里。
			if row >= len(lines) || slices.Equal(r.cells[i], cells) {
				continue
			}
			was, now := encodeCells(r.cells[i]), encodeCells(cells)
			at := indexAtColumn(lines[row], was, r.col)
			if at < 0 {
				continue
			}
			lines[row] = lines[row][:at] + now + lines[row][at+len(was):]
			writeRuns(&out, row, r.col, r.cells[i], cells)
			r.cells[i] = cells
		}
	}
	return out.String()
}

// writeRuns 只写 was 和 now 不同的那些连续格子。
func writeRuns(out *strings.Builder, row, col int, was, now []sceneCell) {
	for x := 0; x < len(now); x++ {
		if was[x] == now[x] {
			continue
		}
		end := x + 1
		for end < len(now) && (was[end] != now[end] || now[end].text == "") {
			end++
		}
		fmt.Fprintf(out, "\x1b[%d;%dH%s", row+1, col+x+1, encodeCells(now[x:end]))
		x = end - 1
	}
}

func encodeCells(cells []sceneCell) string {
	var b strings.Builder
	style, first := "", true
	for _, c := range cells {
		if c.text == "" {
			continue
		}
		if first || c.style != style {
			style, first = c.style, false
			if style == "" {
				b.WriteString("\x1b[0m")
			} else {
				b.WriteString("\x1b[0;" + style + "m")
			}
		}
		b.WriteString(c.text)
	}
	b.WriteString("\x1b[0m")
	return b.String()
}

// indexAtColumn 找 line 里显示列正好是 col 的那处 sub。
func indexAtColumn(line, sub string, col int) int {
	for from := 0; ; {
		i := strings.Index(line[from:], sub)
		if i < 0 {
			return -1
		}
		i += from
		if styledWidth(line[:i]) == col {
			return i
		}
		from = i + 1
	}
}

func stripSGR(s string) string {
	var b strings.Builder
	for {
		i := strings.Index(s, "\x1b[")
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:i])
		j := strings.IndexByte(s[i:], 'm')
		if j < 0 {
			return b.String()
		}
		s = s[i+j+1:]
	}
}

// styledWidth 是带样式文字的显示列数，不为去样式另拼一个串。
func styledWidth(s string) (w int) {
	for {
		i := strings.Index(s, "\x1b[")
		if i < 0 {
			return w + textWidth(s)
		}
		w += textWidth(s[:i])
		j := strings.IndexByte(s[i:], 'm')
		if j < 0 {
			return w
		}
		s = s[i+j+1:]
	}
}

func (s *panelScene) seaCells(spec seaSpec) []sceneCell {
	w := max(spec.width, 0)
	water := sceneCell{" ", ""}
	if spec.theme != themeNone {
		water.text = "~"
		if s.colors {
			water.style = "38;5;67"
		}
	}
	row := slices.Repeat([]sceneCell{water}, w)
	if spec.theme == themeNone {
		return row
	}
	ship, stop, end := "⛵", "⚓", "🌴"
	if spec.theme == themePet {
		ship, stop, end = "🐝", "🐌", "🌻"
	}
	if !s.emoji {
		ship, stop, end = ">", "x", ""
	}
	// put 在第 x 列写 text，放不下整段就不写；盖掉半个宽字符时另一半补回水面。
	put := func(x int, text string) {
		if x < 0 || x+textWidth(text) > w {
			return
		}
		for _, r := range text {
			n := runeWidth(r)
			if row[x].text == "" {
				row[x-1] = water
			}
			if x+n < w && row[x+n].text == "" {
				row[x+n] = water
			}
			row[x] = sceneCell{string(r), water.style}
			if n == 2 {
				row[x+1] = sceneCell{"", water.style}
			}
			x += n
		}
	}
	tick := 0
	if s.motion {
		tick = s.tick
	}
	if span := w - 10; span > 0 {
		for i, n := range spec.ships {
			put((i*span/len(spec.ships)+tick)%span, ship+strconv.Itoa(n))
		}
		for i, n := range spec.stopped {
			put(span*72/100+i*5, stop+strconv.Itoa(n))
		}
	}
	put(w-4, end)
	if s.party > 0 && s.emoji && w > 8 {
		for i := range 14 {
			put((i*37+s.tick*11)%(w-8), []string{"🎉", "✨", "🎊"}[i%3])
		}
	}
	return row
}

// ---- 主循环一侧 ----

// animating 报告现在能不能动：失焦、弹框、忙着执行动作、久无操作时停表。
func (p *panel) animating() bool {
	s := &p.scene
	return s.motion && p.term != nil && !s.blurred && !p.busy && !p.narrow &&
		(p.mode == modeList || p.mode == modeSearch) && panelNow().Sub(s.touched) < sceneIdleFor
}

// celebrate 放一次彩带；当下不能动就不放，也不补放。要在下一次排版之前调用。
func (p *panel) celebrate() {
	if p.animating() {
		p.scene.party, p.dirty = sceneParty, true
	}
}

// settleScene 在画之前停表：停下时还挂着的彩带整屏重画掉。
func (p *panel) settleScene() {
	if !p.animating() {
		p.scene.due = time.Time{}
		if p.scene.party > 0 {
			p.scene.party, p.dirty = 0, true
		}
	}
}

// sceneDeadline 返回下一帧的时间，没有可动的东西时为零值。
func (p *panel) sceneDeadline() time.Time {
	s := &p.scene
	if !p.animating() || len(s.regions) == 0 || p.painted.lines == nil || len(p.painted.lines) > p.painted.rows {
		s.due = time.Time{}
		// 排完了也没有地方放：作废，不留到以后补放。
		if !p.dirty && len(s.regions) == 0 {
			s.party = 0
		}
	} else if s.due.IsZero() {
		s.due = panelNow().Add(sceneEvery)
	}
	return s.due
}

// animate 写一帧动画。只动画面：不换点击区、不推进提示计时、不读盘、不问宿主。
func (p *panel) animate() {
	now := panelNow()
	// 停表之后排队到达的节拍不算。
	if at := p.sceneDeadline(); at.IsZero() || now.Before(at) {
		return
	}
	p.scene.due = now.Add(sceneEvery)
	// 彩带放完重排一次：没有船的海面不再占定时器。
	p.dirty = p.dirty || p.scene.party == 1
	if out := p.scene.advance(p.painted.lines); out != "" {
		if _, err := p.term.out.WriteString(out); err != nil {
			p.writeFailed()
		}
	}
}

// writeFailed：写了多少不知道，下次整屏重画，当作没看到提示。
func (p *panel) writeFailed() {
	p.painted.lines, p.autorest.shownAt, p.dirty = nil, time.Time{}, true
	p.mouse.zones, p.mouse.press = nil, nil
}
