package main

import (
	"strings"
	"testing"
)

// 期望列数按 Unicode East Asian Width 独立写死。
func TestPanelRuneWidth(t *testing.T) {
	for _, c := range []struct {
		s    string
		want int
	}{
		{"a", 1}, {"…", 1}, {"→", 1}, {"中", 2}, {"Ａ", 2}, {"ｱ", 1},
		{"✅", 2}, {"⚡", 2}, {"⭐", 2}, {"⌚", 2}, {"❌", 2}, {"⬛", 2}, {"🀄", 2}, {"🈁", 2}, {"🚀", 2}, {"🛻", 2}, {"🟢", 2},
		{"𠀀", 2}, {"ㄅ", 2}, {"ꥠ", 2}, {"𛀀", 2},
		{"é", 1}, {"❤️", 1}, {"\u200d", 0}, {"\u1161", 0}, {"👩‍💻", 4}, {"🇨🇳", 2}, {"✔", 1},
	} {
		eq(t, textWidth(c.s), c.want, "列数 "+c.s)
	}
	eq(t, fit("✅✅", 2), "…", "按两列截断")
	eq(t, pad("⭐", 4), "⭐  ", "按两列补齐")
}

// cellWidth 只认本用例里出现的字符，不复用被测实现。
func cellWidth(s string) (n int) {
	for _, r := range s {
		switch {
		case r >= 0x4e00 && r <= 0x9fff, r >= 0x3000 && r <= 0x303f, r >= 0xff01 && r <= 0xff60, r == '✅':
			n += 2
		default:
			n++
		}
	}
	return n
}

func TestPanelNarrowTerminal(t *testing.T) {
	_, f, p, _ := panelRexEnv(t)
	r := p.rows[p.sel.key]
	r.disk.project, r.disk.title = "✅✅✅✅✅✅✅✅", "很长的中文标题很长的中文标题"
	p.press(t, "right")
	p.say("%s", "很长的提示很长的提示很长的提示很长的提示很长的提示很长的提示")
	for _, help := range []bool{false, true} {
		if help {
			p.mode = modeHelp
		}
		for _, cols := range []int{5, 10, 20, 40, 60, 80} {
			lines := strings.Split(p.screen(cols), "\n")
			for _, line := range lines {
				if cellWidth(line) > cols-1 {
					t.Fatalf("%d 列超宽（%d）：%q", cols, cellWidth(line), line)
				}
			}
			eq(t, len(lines) == 1, cols <= 20, "太窄只给一行提示")
		}
	}
	// 看不见列表时不接受动作。
	p.mode = modeList
	f.reset()
	p.screen(10)
	p.press(t, "a", "y", "enter")
	eq(t, p.mode == modeList && p.quit == false && len(f.logged()) == 0, true, "窄屏不执行动作")
	p.press(t, "q")
	eq(t, p.quit, true, "仍可退出")
}
