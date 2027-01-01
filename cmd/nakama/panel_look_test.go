package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

var lookNow = time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)

// lookTeam 按记号造一行：成员写成 "O1 W1! W2* A1z A2- A1?" 这样。
func lookTeam(p *panel, id, project, title, members string, age time.Duration) *panelRow {
	k := panelKey{"rex", id}
	team := &Team{TeamID: id, Roles: map[string]*Role{}}
	view := &teamView{Anchor: anchorView{Binding: "bound"}}
	r := &panelRow{key: k, disk: panelDisk{team: team, project: project, title: title, rest: map[string]*Rest{}, mod: lookNow.Add(-age)}, live: &panelLive{view: view}}
	for _, x := range strings.Fields(members) {
		key := strings.TrimRight(x, "!*z-?")
		team.Roles[key] = &Role{Name: id + "_" + key, Engine: "cc"}
		closed := false
		m := memberView{Key: key, Status: "idle", Binding: "bound", PaneClosed: &closed}
		switch x[len(key):] {
		case "!":
			m.awaiting = true
			r.live.attention = append(r.live.attention, attentionItem{Kind: "awaiting_user", Member: &m.Key})
		case "*":
			m.Status = "working"
		case "z":
			r.disk.rest[key] = &Rest{Phase: "rested"}
		case "-":
			gone := true
			m.PaneClosed = &gone
		case "?":
			m.Status = "unknown"
		}
		view.Members = append(view.Members, m)
	}
	p.rows[k] = r
	return r
}

// lookPanel：3 个需要你、2 个进行中、6 个空闲、29 个已关闭，全部是编的名字。
func lookPanel(t *testing.T) *panel {
	t.Helper()
	swap(t, &panelNow, func() time.Time { return lookNow })
	p := &panel{rows: map[panelKey]*panelRow{}}
	lookTeam(p, "n1", "harbor-ui", "最终复审：柜体与平台显示", "O1 W1! A1", time.Minute)
	lookTeam(p, "n2", "ledger-api", "对账差异报表导出", "O1 W1 W2! A1", 2*time.Minute)
	lookTeam(p, "n3", "mobile-app", "Final review: rebuild the sign-in screen", "O1 W1! W2 A1 A2", 3*time.Minute)
	b := lookTeam(p, "b1", "relay", "面板支持多宿主", "O1 W1* W2* A1 A2", time.Minute)
	b.disk.rework = 2
	lookTeam(p, "b2", "search-svc", "索引分批重建", "O1 W1* A1", 4*time.Minute)
	for i, x := range []struct{ project, title, members string }{
		{"tideline", "收尾改动", "O1 W1 A1"}, {"atlas", "", "O1 W1 A1"}, {"atlas", "", "O1 W1"},
		{"gateway", "告警去重", "O1 W1z W2z A1"}, {"docs-site", "执行：搜索结果排序", "O1 W1"}, {"billing", "权限页迁移到新框架并补齐历史数据的核对脚本", "O1 W1 W2 W3 W4 A1 A2"},
	} {
		r := lookTeam(p, fmt.Sprintf("idle%02d", i), x.project, x.title, x.members, time.Duration(12*(i+1))*time.Minute)
		if x.title != "" && i%2 == 0 {
			r.disk.done = r.disk.mod
		}
	}
	for i := range 29 {
		lookTeam(p, fmt.Sprintf("closed%02d", i), fmt.Sprintf("archive-%02d", i), "提醒接上断点恢复", "O1- W1- A1-", time.Duration(72+i*24)*time.Hour)
	}
	return p
}

func lookScreen(p *panel, cols, rows int) []string {
	p.ensureSelection()
	return p.render(cols, rows)
}

func TestPanelLookFits(t *testing.T) {
	for _, lang := range []string{"zh", "en"} {
		for _, cols := range []int{80, 120, 160} {
			for _, rows := range []int{24, 46} {
				p := lookPanel(t)
				p.noColor = true
				t.Setenv("NAKAMA_LANG", lang)
				lines := lookScreen(p, cols, rows)
				screen := strings.Join(lines, "\n")
				at := fmt.Sprintf("%s %dx%d\n%s", lang, cols, rows, screen)
				if len(lines) != rows {
					t.Fatalf("行数 %d：%s", len(lines), at)
				}
				for _, l := range lines {
					if w := textWidth(l); w > min(cols-1, panelMaxWidth) || strings.Contains(l, "\x1b") {
						t.Fatalf("超宽（%d）或带颜色：%q %s", w, l, at)
					}
				}
				// 要处理的、进行中和空闲的在一屏内。
				for _, want := range []string{"harbor-ui", "mobile-app", "relay", "search-svc", "tideline", "billing", "archive-00"} {
					has(t, screen, want, at)
				}
				eq(t, strings.Contains(screen, "archive-03"), false, "已关闭只列 3 个："+at)
			}
		}
	}
}

func TestPanelLookText(t *testing.T) {
	p := lookPanel(t)
	p.noColor = true
	screen := strings.Join(lookScreen(p, 120, 46), "\n")
	for _, want := range []string{
		"🤝 Nakama   今天 — · —   40 个编组 · ", "/ 搜索", "🔔 需要你 3", "⏳ 进行中 2", "✅ 空闲 6", "📦 已关闭 29",
		"到 W1 的窗口答复对话框", "第 2 次返工 · W1 W2 工作中", "O1 W1* W2* A1 A2", "O1 W1z W2z A1", "O1- W1- A1-",
		"› harbor-ui", "柜体与平台显示", "rebuild the sign-in screen", "搜索结果排序",
		"还没有任务 ·le01", "12 分钟前完成", "3 天前关闭", "还有 26 个，按回车展开",
	} {
		has(t, screen, want, "画面")
	}
	for _, bad := range []string{"最终复审", "Final review", "执行：", "──  ", "需要你 ("} {
		eq(t, strings.Contains(screen, bad), false, "不该有 "+bad+"\n"+screen)
	}
	has(t, screen, "\n\n⏳", "行数够时组间有空行")
	eq(t, strings.Contains(strings.Join(lookScreen(p, 80, 24), "\n"), "\n\n⏳"), false, "不够时去掉空行")

	p.dumb = true
	screen = strings.Join(lookScreen(p, 120, 46), "\n")
	for _, e := range []string{"🤝", "🔔", "⏳", "✅", "📦"} {
		eq(t, strings.Contains(screen, e), false, "dumb 不画 emoji")
	}
	for _, e := range "🤝🔔⏳✅💤📦❓🔄🌱" {
		eq(t, runeWidth(e), 2, "emoji 占两列："+string(e))
	}
}

func TestPanelLookColors(t *testing.T) {
	p := lookPanel(t)
	screen := strings.Join(lookScreen(p, 120, 46), "\n")
	for code, what := range map[string]string{
		"\x1b[48;5;25;38;5;231m› ": "选中行整行底色", "\x1b[1;38;5;166m🔔": "需要你用橙色",
		"\x1b[36mO1\x1b[0m": "Owner 颜色", "\x1b[33mW1*\x1b[0m": "Worker 颜色", "\x1b[32mA1\x1b[0m": "Advisor 颜色", "\x1b[90mO1-\x1b[0m": "离线变灰",
		"\x1b[2m───": "分隔线", "\x1b[1ms\x1b[0m\x1b[2m 收起": "按键加亮",
	} {
		has(t, screen, code, what)
	}
}

// 窄列里截掉的是“还没有任务”，不是区分用的编号。
func TestPanelLookKeepsIDTail(t *testing.T) {
	p := lookPanel(t)
	p.noColor = true
	screen := strings.Join(lookScreen(p, 80, 24), "\n")
	for _, id := range []string{"·le01", "·le02"} {
		has(t, screen, id, "编号")
	}
}

func TestPanelChipOverflow(t *testing.T) {
	chips := []chip{{"O1", "", ""}, {"W1", "", ""}, {"W2", "*", ""}, {"W3", "", ""}, {"A1", "!", ""}}
	for w, want := range map[int]string{20: "O1 W1 W2* W3 A1!", 11: "W2* A1! +3", 14: "O1 W2* A1! +2"} {
		got := ""
		for _, s := range chipSpans(chips, w) {
			got += s.text
		}
		eq(t, got, want, fmt.Sprintf("宽 %d", w))
	}
}

func TestPanelTaskName(t *testing.T) {
	for in, want := range map[string]string{
		"最终复审：柜体显示": "柜体显示", "Final review: x": "x", "复审：": "复审：", "10:30 的问题": "10:30 的问题",
		"这是一句很长很长的正文开头：后半句": "这是一句很长很长的正文开头：后半句",
	} {
		eq(t, taskName(in), want, in)
	}
}

func TestPanelLoadingHidesProcessCount(t *testing.T) {
	p := lookPanel(t)
	p.noColor = true
	has(t, p.render(120, 46)[0], "个进程", "读完时显示")
	p.rows[panelKey{"rex", "b1"}].live = nil
	eq(t, strings.Contains(p.render(120, 46)[0], "进程"), false, "没读完不显示")
}

func TestPanelFoldClosed(t *testing.T) {
	p := lookPanel(t)
	p.noColor = true
	screen := func() string { return strings.Join(lookScreen(p, 120, 80), "\n") }
	screen()
	for range 14 {
		p.key("down")
	}
	eq(t, p.sel.more, true, "“还有 N 个”可以选中："+screen())
	eq(t, len(p.rows), 40, "")
	for _, k := range []string{"s", "r", "a", "n"} {
		p.key(k)
		eq(t, p.mode, modeList, "折叠行上没有动作")
	}
	p.key("enter")
	has(t, screen(), "archive-28", "回车展开")
	eq(t, p.sel.key.id, "closed03", "光标落在展开出来的第一个")
	p.key("left")
	eq(t, p.sel.more, true, "← 收回")
	eq(t, strings.Contains(screen(), "archive-28"), false, "收回了")
	p.key("right")
	has(t, screen(), "archive-28", "→ 展开")
	p.fold()
	p.search = "archive-2"
	has(t, screen(), "archive-28", "搜索查全部且不折叠")
}

func TestPanelCursorStaysOnTop(t *testing.T) {
	p := lookPanel(t)
	p.noColor = true
	now := lookNow
	swap(t, &panelNow, func() time.Time { return now })
	lookScreen(p, 120, 46)
	first := p.sel.key
	eq(t, first.id, "n1", "第一行")
	// 第一行换了分组：没按过移动键时光标也跟着那个编组。
	p.apply(func(p *panel) { p.rows[first].live.attention = nil })
	eq(t, p.sel.key.id, "n1", "光标固定在编组上")

	acted := func(k string) bool {
		p.mode = modeList
		p.key(k)
		return p.mode != modeList
	}
	// 选中的编组消失才换行，紧接着的按键不作数。
	p.apply(func(p *panel) { delete(p.rows, first) })
	eq(t, p.sel.key.id != "n1", true, "改选第一行")
	eq(t, acted("a"), false, "自动换行后立即按键不作数")
	now = now.Add(panelSettle)
	eq(t, acted("a"), true, "过后照常")
	p.mode = modeList

	p.key("down")
	chosen := p.sel
	p.apply(func(p *panel) { p.rows[panelKey{"rex", "n2"}].live.attention = nil })
	eq(t, p.sel, chosen, "移动过后跟着编组")
	p.key("up")
	eq(t, acted("a"), true, "用户自己移动不受限")
}

func TestPanelSelectedClosedStaysListed(t *testing.T) {
	p := lookPanel(t)
	p.noColor = true
	p.sel, p.moved = panelSel{key: panelKey{"rex", "closed20"}}, true
	has(t, strings.Join(lookScreen(p, 120, 80), "\n"), "› archive-20", "选中的不被折叠藏起")
}

// 同名且没任务的编组靠 ID 尾缀区分，任何宽度都不能截掉。
func TestPanelLookKeepsIDSuffix(t *testing.T) {
	for _, lang := range []string{"zh", "en"} {
		p := lookPanel(t)
		p.noColor = true
		t.Setenv("NAKAMA_LANG", lang)
		for _, id := range []string{"same-aaa1", "same-bbb2"} {
			lookTeam(p, id, "a-very-long-project-name", "", "O1 W1! W2! W3 W4 A1 A2", time.Minute)
		}
		for cols := 45; cols <= 120; cols++ {
			lines := lookScreen(p, cols, 80)
			screen := strings.Join(lines, "\n")
			at := fmt.Sprintf("%s %d 列\n%s", lang, cols, screen)
			for _, l := range lines {
				if textWidth(l) > cols-1 {
					t.Fatalf("超宽：%q %s", l, at)
				}
			}
			for _, tail := range []string{" ·aaa1", " ·bbb2"} {
				has(t, screen, tail, at)
			}
		}
	}
}

func TestPanelMoveClearsJumpGuard(t *testing.T) {
	p := lookPanel(t)
	p.noColor = true
	now := lookNow
	swap(t, &panelNow, func() time.Time { return now })
	lookScreen(p, 120, 46)
	jump := func() {
		p.mode, p.moved = modeList, false
		p.sel = panelSel{key: panelKey{"rex", "gone"}}
		p.apply(func(*panel) {})
		eq(t, p.jumped, now, "前置：自动换行")
	}
	jump()
	p.key("up") // 已在第一行，没换
	p.key("a")
	eq(t, p.mode, modeList, "没换行时保护照旧")
	jump()
	p.key("down")
	p.key("a")
	eq(t, p.mode, modeConfirm, "自己换了行立即生效")
}

func TestWrapTextKeepsASCIIRunsWhole(t *testing.T) {
	for _, c := range []struct {
		name, in string
		w        int
		want     []string
	}{
		{"确认标记", "接回原对话 [y/N]", 15, []string{"接回原对话 ", "[y/N]"}},
		{"英文单词", "resumes the conversations", 20, []string{"resumes the ", "conversations"}},
		{"超长单段", "id abcdefghij", 4, []string{"id a", "bcde", "fghi", "j"}},
		{"中英混排", "重开编组proj吗", 9, []string{"重开编组", "proj吗"}},
		{"宽度很小", "a 中b", 2, []string{"a ", "中", "b"}},
		{"放不下的宽字", "中a", 1, []string{"中", "a"}},
		{"空串", "", 5, []string{""}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := wrapText(c.in, c.w)
			eq(t, strings.Join(got, "|"), strings.Join(c.want, "|"), "折行")
			eq(t, strings.Join(got, ""), c.in, "不丢字")
			for _, l := range got {
				if textWidth(l) > max(c.w, 2) {
					t.Errorf("超宽：%q", l)
				}
			}
		})
	}
}
