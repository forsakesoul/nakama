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
