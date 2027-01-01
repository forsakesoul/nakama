package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPanelRecheckDropsEarlierCollect(t *testing.T) {
	_, f, p, _ := panelRexEnv(t)
	p.queue(p.sel.key)
	old := p.runJob(<-p.jobs)
	f.close(memberPane(t, p, "W1"))
	// 回车走核对目标的快路径，整组复核用收起来验。
	p.press(t, "s")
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
	f.set(func() { f.failList = true })
	p.press(t, "enter", "enter") // 第一次只刷新画面
	eq(t, woke, false, "读不到时不唤醒："+p.noticeText())
	has(t, p.noticeText(), "读不到 Rex 的状态", "说明原因")

	// 整组看似关闭、但本次采集不完整。
	f.set(func() { f.failList = false })
	p.load()
	v := p.rows[p.sel.key].live.view
	for i := range v.Members {
		v.Members[i].Binding = "closed"
	}
	v.Anchor.Binding = "closed"
	p.rows[p.sel.key].live.err = "读不到 Rex 的状态"
	f.reset()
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
	f.reset()
	p.screen(10)
	p.press(t, "a", "y", "enter")
	eq(t, p.mode == modeList && p.quit == false && len(f.logged()) == 0, true, "窄屏不执行动作")
	p.press(t, "q")
	eq(t, p.quit, true, "仍可退出")
}

func TestPanelRefreshRecountsAcceptance(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	drain := func() {
		for p.rows[p.sel.key].accept.busy {
			(<-p.results)(p)
		}
	}
	p.press(t, "right")
	drain()
	stale := &panelAccept{indexed: true, ok: 1}
	p.rows[p.sel.key].accept = stale
	p.external("test", p.sel.key, func(*app) error { return nil })
	eq(t, p.scene.blurred, true, "返回后按失焦算，不动")
	a := p.rows[p.sel.key].accept
	eq(t, a == stale && a.busy, true, "刷新后重新计算，旧数字先留着")
	drain()
	eq(t, p.rows[p.sel.key].accept.indexed, false, "按任务目录现状")
}

func TestPanelUnreadableIsNeverShownClosed(t *testing.T) {
	_, f, p, _ := panelRexEnv(t)
	f.close("B0", memberPane(t, p, "O1"), memberPane(t, p, "W1"))
	p.load()
	p.rows[p.sel.key].live.err = "读不到 Rex 的状态"
	p.press(t, "right")
	screen := p.screen(100)
	has(t, screen, "未知 1", "分组与计数")
	has(t, screen, "读不到 Rex 的状态", "说明原因")
	for _, bad := range []string{"已关闭", "全部关闭", "关2"} {
		eq(t, strings.Contains(screen, bad), false, "读不到时不显示"+bad+"：\n"+screen)
	}
}

func TestPanelHiddenTeamTakesNoAction(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	team := p.sel.key
	var acted []string
	swap(t, &panelRest, func(*app, []string) error { acted = append(acted, "rest"); return nil })
	swap(t, &panelWake, func(*app, []string) error { acted = append(acted, "wake"); return nil })
	swap(t, &panelDown, func(*app, []string) error { acted = append(acted, "down"); return nil })
	p.press(t, "/", "z", "z", "z", "enter")
	has(t, p.screen(100), "没有匹配的编组", "搜索无结果")
	eq(t, p.sel, panelSel{}, "清掉选中项")
	p.press(t, "s", "r", "a", "y", "enter", "right", "left")
	eq(t, len(acted) == 0 && !p.quit && p.mode == modeList && !p.rows[team].expanded, true, "画面外的编组不动："+strings.Join(acted, ",")+p.noticeText())
	p.press(t, "?")
	eq(t, p.mode, modeHelp, "帮助照常")
	p.press(t, "x", "esc")
	eq(t, p.sel, panelSel{key: team}, "清除搜索后选中第一项")

	// 归档确认弹出后编组从画面里消失。
	p.press(t, "a")
	p.search = "zzz"
	p.press(t, "y")
	eq(t, len(acted), 0, "确认不作用于画面外："+p.noticeText())

	// 复核途中编组被过滤掉。
	p.search = ""
	p.ensureSelection()
	p.key("s")
	p.search = "zzz"
	p.settle(t)
	eq(t, len(acted), 0, "复核后不作用于画面外："+p.noticeText())

	// 编组全部消失。
	p.search = ""
	p.rows = map[panelKey]*panelRow{}
	p.press(t, "s", "enter")
	eq(t, p.sel, panelSel{}, "没有编组时无选中项")
}

func TestPanelReopenIntent(t *testing.T) {
	e, f, p, out := panelRexEnv(t)
	team := p.sel.key
	f.close("B0", memberPane(t, p, "O1"), memberPane(t, p, "W1"))
	p.load()
	marker := filepath.Join(newStore().sub("rex").dir, "reopen", team.id+".session")
	news := func() int { return strings.Count(f.log(), "new proj") }
	die := true
	stateFile := newStore().sub("rex").file(team.id)
	original, readErr := os.ReadFile(stateFile)
	eq(t, readErr, nil, "读状态")
	swap(t, &panelReopenAll, func(_ *app, _, pane string) (bool, error) {
		if die {
			panic("killed")
		}
		setTeam(t, e, team, func(m map[string]any) { m["anchor"].(map[string]any)["pane_id"] = pane })
		return true, nil
	})
	func() {
		defer func() { _ = recover() }()
		p.press(t, "enter", "y")
	}()
	die, p.busy = false, false
	b, err := os.ReadFile(marker)
	eq(t, err == nil && string(b) == "proj\nB90", true, "中断后留下意图："+string(b))
	if fi, err := os.Stat(marker); err == nil {
		eq(t, fi.Mode().Perm(), os.FileMode(0o600), "权限")
	}

	f.set(func() { f.sessions = []string{"proj"} }) // 上次建出的 session 还在
	p.load()
	p.press(t, "enter", "y")
	eq(t, news(), 1, "不建第二个："+f.log())
	has(t, out.String(), "session proj", "给出名字")

	f.set(func() { f.sessions = nil })
	p.load()
	p.press(t, "enter", "y")
	eq(t, news(), 2, "同名消失后继续："+out.String())
	_, err = os.Stat(marker)
	eq(t, os.IsNotExist(err), true, "成功后无残留")

	// 假接回只改了锚点 pane ID，换回原状态再测锁。
	writeFile(t, stateFile, original)
	p.reload()

	// 另一个面板正持有锁。
	release, ok, err := lockPanelReopen(newStore().sub("rex").dir, team.id)
	eq(t, ok && err == nil, true, "取锁")
	defer release()
	p.load()
	p.press(t, "enter", "y")
	eq(t, news(), 2, "另一处在接回时什么都不建")
	has(t, out.String(), "另一处正在接回", "提示")
}
