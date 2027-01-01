package main

import (
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// vscreen 只认面板写出的几个控制序列，每格记字符和样式。
type vscreen struct {
	cells      [][]vcell
	x, y       int
	cols, rows int
	sgr        string
}

type vcell struct {
	r   rune // 宽字符的第二格为 0
	sgr string
}

var vsequence = regexp.MustCompile(`^\x1b\[([0-9;]*)([HKJm])`)

// newVScreen 的每一格先放上 fill：整屏重画和差分写出都得盖掉该盖的。
func newVScreen(cols, rows int, fill rune) *vscreen {
	v := &vscreen{cols: cols, rows: rows}
	for range rows {
		v.cells = append(v.cells, slices.Repeat([]vcell{{fill, ""}}, cols))
	}
	return v
}

func (v *vscreen) write(t *testing.T, s string) {
	t.Helper()
	for s != "" {
		if m := vsequence.FindStringSubmatch(s); m != nil {
			s = s[len(m[0]):]
			switch m[2] {
			case "H":
				v.y, v.x = 0, 0
				if a, b, ok := strings.Cut(m[1], ";"); ok {
					row, _ := strconv.Atoi(a)
					col, _ := strconv.Atoi(b)
					v.y, v.x = min(row, v.rows)-1, min(col, v.cols)-1
				}
			case "K", "J":
				for x := v.x; x < v.cols; x++ {
					v.cells[v.y][x] = vcell{' ', ""}
				}
				for y := v.y + 1; m[2] == "J" && y < v.rows; y++ {
					v.cells[y] = slices.Repeat([]vcell{{' ', ""}}, v.cols)
				}
			case "m":
				if m[1] == "" || m[1] == "0" {
					v.sgr = ""
				} else if strings.HasPrefix(m[1], "0;") {
					v.sgr = m[1][2:] + ";"
				} else {
					v.sgr += m[1] + ";"
				}
			}
			continue
		}
		r, n := utf8.DecodeRuneInString(s)
		s = s[n:]
		switch r {
		case '\r':
			v.x = 0
		case '\n':
			if v.y++; v.y == v.rows {
				v.y--
				v.cells = append(v.cells[1:], slices.Repeat([]vcell{{' ', ""}}, v.cols))
			}
		case 0x1b:
			t.Fatalf("不认识的控制序列：%q", s)
		default:
			w := runeWidth(r)
			if v.x+w > v.cols {
				t.Fatalf("写出了行尾：%q", string(r))
			}
			v.cells[v.y][v.x] = vcell{r, v.sgr}
			if w == 2 {
				v.cells[v.y][v.x+1] = vcell{0, v.sgr}
			}
			v.x += w
		}
	}
}

// 帧随机增删改、换尺寸、写失败后，差分写出的屏幕与整屏写出的一格不差。
func TestPanelPaintMatchesFullRepaint(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	pieces := []string{"a", "plain text ", "中文", "\x1b[31m红色\x1b[0m", "\x1b[7mSEL\x1b[0m", "\x1b[38;5;39m~~~~\x1b[0m", "    ", "，"}
	var s panelScreen
	cols, rows := 30, 8
	screen := newVScreen(cols, rows, 'X')
	line := func() (out string) {
		width := 0
		for range rng.IntN(6) {
			p := pieces[rng.IntN(len(pieces))]
			if w := cellWidth(regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(p, "")); width+w <= cols-1 {
				out, width = out+p, width+w
			}
		}
		return out
	}
	var lines []string
	diffed := 0
	for step := range 4000 {
		lost := rng.IntN(30) == 0
		if rng.IntN(40) == 0 {
			cols, rows = 24+rng.IntN(20), 4+rng.IntN(8)
			lines, lost = nil, true
		}
		if lost {
			// 外部命令、写失败或换尺寸之后，屏幕上是什么都有可能。
			screen = newVScreen(cols, rows, 'X')
			// 尺寸变了可以只靠尺寸认出来，其余靠清掉已写出的帧。
			if s.cols == cols && s.rows == rows || rng.IntN(2) == 0 {
				s.lines = nil
			}
		}
		next := slices.Clone(lines)
		switch rng.IntN(5) {
		case 0:
			next = next[:rng.IntN(len(next)+1)]
		case 1:
			for range 1 + rng.IntN(3) {
				next = append(next, line())
			}
		case 2, 3:
			if len(next) > 0 {
				next[rng.IntN(len(next))] = line()
			}
		}
		// 偶尔高过屏幕。
		next = next[:min(len(next), rows+2)]
		if len(next) == 0 {
			next = []string{line()}
		}
		same := s.lines != nil && s.cols == cols && s.rows == rows && slices.Equal(s.lines, next)
		out := s.paint(next, cols, rows)
		if same && out != "" {
			t.Fatalf("第 %d 步：帧没变还在写 %q", step, out)
		}
		if !same && s.lines != nil && !strings.HasSuffix(out, "\x1b[K\x1b[J") {
			diffed++
		}
		screen.write(t, out)
		s, lines = panelScreen{next, cols, rows}, next
		want := newVScreen(cols, rows, 'Y')
		want.write(t, (&panelScreen{}).paint(next, cols, rows))
		for y := range rows {
			if !slices.Equal(screen.cells[y], want.cells[y]) {
				t.Fatalf("第 %d 步第 %d 行不一致：%q\n帧 %q", step, y+1, out, next)
			}
		}
	}
	if diffed < 1000 {
		t.Fatalf("差分写出只走到 %d 次", diffed)
	}
}

// 只改一行时只写那一行。
func TestPanelPaintWritesChangedLines(t *testing.T) {
	s := panelScreen{[]string{"one", "two", "three"}, 20, 10}
	eq(t, s.paint([]string{"one", "TWO", "three"}, 20, 10), "\x1b[2;1HTWO\x1b[K", "改一行")
	eq(t, s.paint([]string{"one"}, 20, 10), "\x1b[2;1H\x1b[J", "变短清尾")
}

func testScene() panelScene {
	return panelScene{motion: true, colors: true, emoji: true}
}

// sceneFrame 仿照排版：左栏放海面，右栏放小景。
func sceneFrame(s *panelScene, state sceneState, theme sceneTheme, ships, stopped []int) []string {
	s.begin()
	lines := []string{"标题", s.sea(1, 0, seaSpec{width: 40, ships: ships, stopped: stopped, theme: theme})}
	view := s.view(2, 12, sceneSpec{state: state, width: 44, height: 12, theme: theme})
	for i := range sceneMaxRows {
		left := "\x1b[31m左栏\x1b[0m" + strings.Repeat(" ", 7) + "│"
		if i < len(view) {
			left += view[i]
		}
		lines = append(lines, left)
	}
	return lines
}

// 逐帧只写变了的片段，屏幕和物理帧都与那一帧整屏重画的一致。
func TestPanelSceneStepsMatchFullRepaint(t *testing.T) {
	const cols, rows = 80, 12
	for state := sceneYou; state <= sceneClosed; state++ {
		for _, theme := range []sceneTheme{themeSea, themePet, themeNone} {
			for _, emoji := range []bool{true, false} {
				s := testScene()
				s.emoji, s.party = emoji, sceneParty
				ships, stopped := []int{1, 12, 3}, []int{7}
				lines := sceneFrame(&s, state, theme, ships, stopped)
				screen := newVScreen(cols, rows, 'X')
				screen.write(t, (&panelScreen{}).paint(lines, cols, rows))
				moved := 0
				for step := range 90 {
					out := s.advance(lines)
					if out != "" {
						moved++
					}
					screen.write(t, out)
					fresh := s
					fresh.regions = nil
					want := sceneFrame(&fresh, state, theme, ships, stopped)
					if !slices.Equal(lines, want) {
						t.Fatalf("状态 %d 主题 %d 第 %d 帧：物理帧不一致\n%q\n%q", state, theme, step, lines, want)
					}
					full := newVScreen(cols, rows, 'Y')
					full.write(t, (&panelScreen{}).paint(want, cols, rows))
					for y := range rows {
						if !slices.Equal(screen.cells[y], full.cells[y]) {
							t.Fatalf("状态 %d 主题 %d 第 %d 帧第 %d 行不一致：%q", state, theme, step, y+1, out)
						}
					}
				}
				if theme == themeNone && moved != 0 || theme != themeNone && moved < 45 {
					t.Fatalf("状态 %d 主题 %d：90 帧里动了 %d 帧", state, theme, moved)
				}
			}
		}
	}
}

func TestPanelSceneSizes(t *testing.T) {
	s := testScene()
	for _, w := range []int{0, 1, 5, 9, 12, 40, 150} {
		for _, theme := range []sceneTheme{themeSea, themePet, themeNone} {
			line := s.sea(0, 0, seaSpec{width: w, ships: []int{1, 2, 3, 4, 5, 6, 7, 8, 9}, stopped: []int{10, 11}, theme: theme})
			eq(t, textWidth(stripSGR(line)), w, "海面正好占满")
		}
	}
	spec := sceneSpec{state: sceneOn, width: sceneMinCols, height: 20}
	eq(t, len(s.view(0, 0, spec)), sceneMaxRows, "最多这么高")
	for name, edit := range map[string]func(*sceneSpec, *panelScene){
		"窄":    func(c *sceneSpec, _ *panelScene) { c.width-- },
		"矮":    func(c *sceneSpec, _ *panelScene) { c.height = sceneMinRows - 1 },
		"不要图标": func(c *sceneSpec, _ *panelScene) { c.theme = themeNone },
		"没有颜色": func(_ *sceneSpec, s *panelScene) { s.colors = false },
	} {
		c, plain := spec, testScene()
		edit(&c, &plain)
		eq(t, plain.view(0, 0, c) == nil, true, name)
	}
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("COLORTERM", "")
	eq(t, newPanelScene(false, false).colors, true, "256 色")
	eq(t, newPanelScene(true, false).colors, false, "NO_COLOR")
	t.Setenv("TERM", "xterm")
	eq(t, newPanelScene(false, false).colors, false, "没有 256 色")
}

// 停表条件、彩带不补放、动画帧不动点击区和提示计时。
func TestPanelSceneClock(t *testing.T) {
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	swap(t, &panelNow, func() time.Time { return now })
	out, err := os.Create(filepath.Join(t.TempDir(), "screen"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	p := &panel{term: &panelTerm{in: out, out: out}, scene: testScene()}
	written := func() int64 {
		fi, err := out.Stat()
		if err != nil {
			t.Fatal(err)
		}
		return fi.Size()
	}
	arm := func() {
		p.scene.touched, p.scene.blurred, p.scene.motion, p.mode, p.busy = now, false, true, modeList, false
		p.painted = panelScreen{sceneFrame(&p.scene, sceneOn, themeSea, []int{1}, nil), 80, 12}
	}
	arm()
	eq(t, p.sceneDeadline(), now.Add(sceneEvery), "开表")
	p.animate()
	eq(t, written(), int64(0), "没到点不写")
	now = now.Add(sceneEvery)
	zones, shown := []hitZone{{}}, now.Add(-time.Hour)
	p.mouse.zones, p.autorest.shownAt = zones, shown
	p.animate()
	eq(t, written() > 0, true, "到点写一帧")
	eq(t, len(p.mouse.zones) == 1 && p.autorest.shownAt == shown && !p.dirty, true, "动画帧只动画面")
	size := written()
	p.animate()
	eq(t, written(), size, "间隔内不写第二帧")

	for name, stop := range map[string]func(){
		"失焦":   func() { p.pointer(evFocusOut) },
		"弹框":   func() { p.mode = modeConfirm },
		"忙着":   func() { p.busy = true },
		"静止":   func() { p.scene.motion = false },
		"久无操作": func() { now = now.Add(sceneIdleFor) },
		"帧未知":  func() { p.painted.lines = nil },
		"帧高过屏": func() { p.painted.rows = 3 },
		"没东西动": func() { p.scene.begin() },
	} {
		arm()
		p.sceneDeadline()
		stop()
		now = now.Add(sceneEvery)
		size = written()
		p.animate() // 停表前排队的节拍
		eq(t, written(), size, name+"后不写")
		eq(t, p.sceneDeadline().IsZero(), true, name+"后无定时器")
	}

	arm()
	p.pointer(evFocusOut)
	p.pointer(evMouse + "0;1;1M")
	eq(t, p.scene.blurred, false, "单击确证在前台")

	arm()
	p.pointer(evFocusOut)
	p.celebrate()
	eq(t, p.scene.party, 0, "不在前台不放")
	p.dirty = false
	p.pointer(evFocusIn)
	eq(t, p.scene.party, 0, "回到前台不补放")
	eq(t, p.painted.lines == nil && p.dirty, true, "回到前台整屏重画")
	p.painted = panelScreen{sceneFrame(&p.scene, sceneOn, themeSea, []int{1}, nil), 80, 12}
	eq(t, p.sceneDeadline().IsZero(), false, "重新得到焦点才恢复")
	p.dirty = false
	p.celebrate()
	eq(t, p.scene.party == sceneParty && p.dirty, true, "看着时放")
	p.dirty = false
	p.pointer(evFocusOut)
	p.settleScene()
	eq(t, p.scene.party == 0 && p.dirty, true, "放到一半失焦：重画掉")

	// 没有船：彩带放完就停表。
	p.scene.party, p.scene.touched, p.scene.blurred, p.dirty = 0, now, false, false
	sea := func() {
		p.dirty = false
		p.scene.begin()
		p.painted = panelScreen{[]string{p.scene.sea(0, 0, seaSpec{width: 40})}, 80, 12}
	}
	p.celebrate()
	sea()
	frames := 0
	for ; !p.sceneDeadline().IsZero() && frames < 20; frames++ {
		now = now.Add(sceneEvery)
		if p.animate(); p.dirty {
			sea()
		}
	}
	eq(t, frames, sceneParty, "放完彩带就停表")
	// 当时没有地方放的不留到以后。
	p.celebrate()
	p.scene.begin()
	p.dirty = false
	p.sceneDeadline()
	eq(t, p.scene.party, 0, "没排出海面时作废")

	// 动画帧写失败：屏幕内容未知，整屏重画。
	arm()
	p.sceneDeadline()
	now = now.Add(sceneEvery)
	out.Close()
	p.mouse.zones, p.dirty = zones, false
	p.animate()
	eq(t, p.painted.lines == nil && p.mouse.zones == nil && p.dirty, true, "写失败")
}

// 挂起期间收不到焦点事件：回来后按失焦算，整屏重画。
func TestPanelSceneSuspend(t *testing.T) {
	suspended := 0
	swap(t, &panelSuspend, func(*panelTerm) { suspended++ })
	p := &panel{term: &panelTerm{}, scene: testScene(), sig: make(chan os.Signal), painted: panelScreen{[]string{"x"}, 80, 12}}
	p.mouse.zones = []hitZone{{}}
	p.key("ctrl-z")
	eq(t, suspended, 1, "挂起")
	eq(t, p.scene.blurred && p.painted.lines == nil && p.mouse.zones == nil, true, "按失焦算，整屏重画")
	// 能收到按键就是在前台。
	p.key("ctrl-c")
	eq(t, p.scene.blurred, false, "按键恢复")
}

// 同样的内容出现两次时，认列号找到要换的那一处。
func TestPanelSceneIndexAtColumn(t *testing.T) {
	line := "\x1b[0mab\x1b[0m│\x1b[0mab\x1b[0m"
	eq(t, indexAtColumn(line, "\x1b[0mab", 3), strings.LastIndex(line, "\x1b[0mab"), "右边那处")
	eq(t, indexAtColumn(line, "\x1b[0mab", 1), -1, "没有这一列")
}
