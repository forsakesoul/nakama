package main

import (
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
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
			w := cellWidth(string(r))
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
