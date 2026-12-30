package main

import (
	"strings"
	"testing"
)

func TestPanelRecheckDropsEarlierCollect(t *testing.T) {
	_, f, p, _ := panelRexEnv(t)
	p.queue(p.sel.key)
	old := p.runJob(<-p.jobs)
	f.close(memberPane(t, p, "W1"))
	p.press(t, "enter")
	has(t, p.noticeText(), "状态已变化", "复核发现关闭")
	fresh := p.rows[p.sel.key].live
	old(p)
	eq(t, p.rows[p.sel.key].live == fresh, true, "旧采集不覆盖复核结果")
}

func TestPanelUnreadableNeverRecovers(t *testing.T) {
	e, f, p, _ := panelRexEnv(t)
	woke, reopened := false, false
	swap(t, &panelWake, func(*app, []string) error { woke = true; return nil })
	swap(t, &panelReopenAll, func(*app, string, string) (bool, error) { reopened = true; return false, nil })
	setRest(t, e, p.sel.key, "rested", "O1")
	p.reload()
	p.load()
	f.failList = true
	p.press(t, "enter", "enter") // 第一次只刷新画面
	eq(t, woke, false, "读不到时不唤醒："+p.noticeText())
	has(t, p.noticeText(), "读不到 Rex 的状态", "说明原因")

	// 整组看似关闭、但本次采集不完整。
	f.failList = false
	p.load()
	v := p.rows[p.sel.key].live.view
	for i := range v.Members {
		v.Members[i].Binding = "closed"
	}
	v.Anchor.Binding = "closed"
	p.rows[p.sel.key].live.err = "读不到 Rex 的状态"
	f.calls = nil
	p.open(p.sel, true)
	p.settle(t)
	eq(t, reopened || strings.Contains(f.log(), "new "), false, "读不到时不接回："+f.log())
	has(t, p.noticeText(), "读不到 Rex 的状态", "说明原因")
}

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
	f.calls = nil
	p.screen(10)
	p.press(t, "a", "y", "enter")
	eq(t, p.mode == modeList && p.quit == false && len(f.calls) == 0, true, "窄屏不执行动作")
	p.press(t, "q")
	eq(t, p.quit, true, "仍可退出")
}

func TestPanelRefreshRecountsAcceptance(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	drain := func() {
		for p.rows[p.sel.key].accept.loading {
			(<-p.results)(p)
		}
	}
	p.press(t, "right")
	drain()
	stale := &panelAccept{indexed: true, ok: 1}
	p.rows[p.sel.key].accept = stale
	p.external(p.sel.key, func(*app) error { return nil })
	a := p.rows[p.sel.key].accept
	eq(t, a != nil && a != stale, true, "刷新后重新计算")
	drain()
	eq(t, p.rows[p.sel.key].accept.indexed, false, "按任务目录现状")
}
