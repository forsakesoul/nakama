package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/forsakesoul/nakama/internal/runtime"
)

func typeKeys(s string) (out []string) {
	for _, r := range s {
		out = append(out, string(r))
	}
	return out
}

func TestPanelRename(t *testing.T) {
	_, f, p, _ := panelHerdrEnv(t)
	p.press(t, "n")
	has(t, p.screen(100), fmt.Sprintf("编组 %s（%s）的新名字（回车确认，Esc 取消，Ctrl-U 清空）：old_", p.rename.project, p.sel.key.id), "预填现名并写明编组")
	p.press(t, "backspace", "backspace", "backspace")
	p.press(t, typeKeys("-中文名q")...)
	p.press(t, "up", "left", "backspace", "enter")
	eq(t, f.log(), "rename w1:t1 -中文名", "宽字符按字删除，方向键不进名字："+p.noticeText())
	has(t, p.noticeText(), "已改名为 -中文名", "结果")
}

func TestPanelRenameWritesNothing(t *testing.T) {
	for name, keys := range map[string][]string{
		"取消":  {"x", "esc"},
		"没改":  {"enter"},
		"清空":  {"backspace", "backspace", "backspace", "enter"},
		"全空白": {"backspace", "backspace", "backspace", " ", "enter"},
		"控制符": {"\u0085", "enter", "esc"},
	} {
		t.Run(name, func(t *testing.T) {
			_, f, p, _ := panelHerdrEnv(t)
			p.press(t, "n")
			p.press(t, keys...)
			eq(t, f.log(), "", "不写："+p.noticeText())
			eq(t, p.mode, modeList, "回到列表")
		})
	}
}

func TestPanelRenameChanged(t *testing.T) {
	for name, change := range map[string]func(f *fakeHerdrHost, owner string){
		"换了标签页":    func(f *fakeHerdrHost, _ string) { f.tab = "w1:t2" },
		"名字被改过":    func(f *fakeHerdrHost, _ string) { f.tabLabel = "other" },
		"Owner 没了": func(f *fakeHerdrHost, owner string) { delete(f.agents, owner) },
	} {
		t.Run(name, func(t *testing.T) {
			_, f, p, team := panelHerdrEnv(t)
			p.press(t, "n", "x")
			change(f, string(team.role("O1").Pane))
			p.press(t, "enter")
			eq(t, f.log(), "", "不写："+p.noticeText())
		})
	}
}

func TestPanelRenameOwnerUnverified(t *testing.T) {
	_, f, p, team := panelHerdrEnv(t)
	delete(f.agents, string(team.role("O1").Pane))
	p.press(t, "n")
	eq(t, p.mode, modeList, "不进输入框")
	has(t, p.noticeText(), "核对不到 Owner", "原因")
}

func TestPanelRenameUncertain(t *testing.T) {
	_, f, p, _ := panelHerdrEnv(t)
	f.renameErr = errors.New("timeout")
	p.press(t, "n", "x", "enter")
	has(t, p.noticeText(), "不重试", "说明")
	eq(t, strings.Count(f.log(), "rename "), 1, "只写一次")
}

// 读现名还没返回时敲的字不能当成命令。
func TestPanelRenameIgnoresKeysWhileReading(t *testing.T) {
	_, _, p, _ := panelHerdrEnv(t)
	p.key("n")
	p.key("a")
	p.key("q")
	p.settle(t)
	eq(t, p.mode, modeRename, "仍在改名")
	eq(t, p.quit, false, "没有退出")
	eq(t, string(p.rename.input), "old", "读取期间的输入丢弃")
}

func TestPanelRenameRexLimit(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	f := &fakeHerdrHost{}
	swap(t, &panelTabsOf, func(runtime.Host) (panelTabHost, bool) { return f, true })
	p.press(t, "n")
	p.press(t, typeKeys(strings.Repeat("长", 129))...)
	p.press(t, "enter")
	eq(t, f.log(), "", "超长不写")
	has(t, p.noticeText(), "128", "上限")
	p.press(t, "backspace", "enter")
	has(t, f.log(), "rename ", "128 个字符可以："+p.noticeText())
}

func TestPanelRenameClearKeys(t *testing.T) {
	keys, _ := splitKeys([]byte{0x15, 0x17}, false)
	eq(t, strings.Join(keys, ","), "ctrl-u,ctrl-w", "按键解析")

	_, f, p, _ := panelHerdrEnv(t)
	p.press(t, "n", "ctrl-u")
	eq(t, string(p.rename.input), "", "清空预填的旧名")
	p.press(t, typeKeys("新 名字 尾词  ")...)
	p.press(t, "ctrl-w")
	eq(t, string(p.rename.input), "新 名字 ", "删一个词连同尾部空格")
	p.press(t, "ctrl-w", "ctrl-w", "ctrl-w")
	eq(t, string(p.rename.input), "", "删空后再按无事")
	p.press(t, "x", "enter")
	eq(t, f.log(), "rename w1:t1 x", p.noticeText())

	p.press(t, "/", "a", "b", "ctrl-w")
	eq(t, p.search, "ab", "搜索框里 Ctrl-W 无动作")
	p.press(t, "ctrl-u")
	eq(t, p.search, "", "搜索框支持清空")
	eq(t, p.mode, modeSearch, "仍在搜索")
	p.press(t, "esc", "a")
	eq(t, p.mode, modeConfirm, "归档确认")
	p.press(t, "ctrl-u", "ctrl-w")
	eq(t, p.mode, modeConfirm, "确认框里这两个键无动作")
	p.press(t, "n", "?", "ctrl-u")
	eq(t, p.mode, modeHelp, "帮助里无动作")
}

// 改名框与接回确认在 80 列英文下折行，内容不丢。
func TestPanelPromptsNameTheTeamInEnglish(t *testing.T) {
	_, f, p, _ := panelHerdrEnv(t)
	t.Setenv("NAKAMA_LANG", "en")
	id := p.sel.key.id
	p.press(t, "n")
	screen := strings.ReplaceAll(p.screen(80), "\n", "")
	has(t, screen, "("+id+") (Enter confirms, Esc cancels, Ctrl-U clears): old_", "改名框")
	p.press(t, "esc")
	f.elsewhere()
	p.load()
	p.press(t, "enter")
	screen = strings.ReplaceAll(p.screen(80), "\n", "")
	has(t, screen, "("+id+") is not in the current Herdr session", "接回确认")
	has(t, screen, "[y/N]", "确认提示不丢")
}
