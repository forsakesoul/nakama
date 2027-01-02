package main

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
)

// boardPanel 是 lookPanel 加上结论、用量和编号。
func boardPanel(t *testing.T) *panel {
	t.Helper()
	p := lookPanel(t)
	p.settings = panelSettings{icons: iconsVoyage, motion: true}
	p.scene = panelScene{motion: true, emoji: true}
	p.noColor = true
	boardData(p)
	p.numbers.of = map[string]int{}
	for id, n := range map[string]int{"n1": 3, "n2": 5, "n3": 8, "b1": 12, "b2": 7, "idle00": 21} {
		p.numbers.of[numberedTeam{"rex", id}.key()] = n
	}
	return p
}

func plain(s string) string { return panelEscapes.ReplaceAllString(s, "") }

// 整屏快照：版式的任何变化都要在这里看得见。改版式后用 NAKAMA_UPDATE_SNAPSHOT=1 重写。
func TestBoardSnapshot(t *testing.T) {
	for _, lang := range []string{"zh", "en"} {
		t.Setenv("NAKAMA_LANG", lang)
		p := boardPanel(t)
		got := strings.Join(lookScreen(p, 150, 32), "\n") + "\n"
		path := "testdata/panel_board." + lang + ".txt"
		if os.Getenv("NAKAMA_UPDATE_SNAPSHOT") != "" {
			os.MkdirAll("testdata", 0o755)
			os.WriteFile(path, []byte(got), 0o644)
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, got, string(want), lang)
	}
}

// 150 列起分两栏，最宽 200；任何宽度下都不超宽，无颜色不带转义，哑终端不带 emoji。
func TestBoardWidths(t *testing.T) {
	for _, c := range []struct {
		cols int
		two  bool
	}{{80, false}, {120, false}, {149, false}, {150, true}, {151, true}, {201, true}, {260, true}} {
		for _, dumb := range []bool{false, true} {
			p := boardPanel(t)
			p.dumb = dumb
			p.scene.emoji = !dumb
			lines := lookScreen(p, c.cols, 30)
			limit := min(c.cols-1, panelMaxWidth)
			if c.two {
				limit = min(c.cols-1, panelWideMax)
			}
			name := fmt.Sprintf("%d 列 dumb=%v", c.cols, dumb)
			joined := strings.Join(lines, "\n")
			for _, l := range lines {
				if textWidth(l) > limit {
					t.Errorf("%s 超宽 %d：%q", name, textWidth(l), l)
				}
			}
			eq(t, strings.Contains(joined, " │ "), c.two, name+" 两栏")
			eq(t, strings.Contains(joined, "\x1b"), false, name+" 无颜色")
			if dumb {
				eq(t, strings.ContainsFunc(joined, func(r rune) bool { return r > 0x2600 && unicode.Is(unicode.So, r) && runeWidth(r) == 2 }), false, name+" 无 emoji")
			}
		}
	}
}

// 色块定宽、图标在同一列、文字从同一列开始；图标都占两列且不带变体选择符和连接符。
func TestBoardBadge(t *testing.T) {
	for _, lang := range []string{"zh", "en"} {
		t.Setenv("NAKAMA_LANG", lang)
		for _, icons := range []string{iconsVoyage, iconsAnimals, iconsNone} {
			look := boardLook{icons: icons}
			for s := stateYou; s <= stateBlocked; s++ {
				text := ""
				for _, x := range look.badge(s) {
					text += x.text
				}
				eq(t, textWidth(text), look.width(), lang+icons+" 定宽 "+text)
				before, _, _ := strings.Cut(text, stateTitle(s))
				want := 1
				if icons != iconsNone {
					want = 4
				}
				eq(t, textWidth(before), want, lang+icons+" 文字起始列 "+text)
			}
		}
	}
	for theme, set := range boardIcons {
		for i, frames := range set {
			for _, f := range frames {
				if textWidth(f) != 2 || strings.ContainsAny(f, "\ufe0f\u200d") {
					t.Errorf("%s 图标 %d %q 宽 %d", theme, i, f, textWidth(f))
				}
			}
		}
	}
}

// 任务名至少留 20 列：先去掉费用，再去掉总用时。
func TestBoardColumnsNarrow(t *testing.T) {
	row := &boardRow{number: "12", project: span{"herdr-nakama", ""}, time: span{"8d03h", ""}, cost: span{"≥$17.54", ""}, note: boardNote{lead: span{"x", ""}}}
	items := []boardItem{{row: row}}
	look := boardLook{icons: iconsVoyage}
	var last boardListCols
	for w := 100; w >= 50; w-- {
		c := boardColumns(w, look, items)
		if c.cost > 0 && c.time > 0 || c.time > 0 {
			if c.name < boardNameMin {
				t.Fatalf("%d 列任务名只剩 %d", w, c.name)
			}
		}
		if c.cost > 0 && c.time == 0 {
			t.Fatalf("%d 列先去掉了总用时", w)
		}
		last = c
	}
	eq(t, last.cost+last.time, 0, "很窄时两列都去掉")
	eq(t, boardColumns(79, look, items).name >= boardNameMin, true, "80 列")
}

// 矮到放不下整项时先保首行；上方的分组标题尽量一起露出来。
func TestBoardScroll(t *testing.T) {
	l := boardList{lines: make([]boardLine, 10), from: 5, to: 7}
	for _, c := range []struct{ offset, room, want int }{
		{0, 20, 0}, {0, 7, 0}, {0, 4, 3}, {9, 4, 4}, {0, 3, 4}, {0, 2, 5}, {0, 1, 5}, {9, 1, 5},
	} {
		eq(t, l.scroll(c.offset, c.room), c.want, fmt.Sprintf("offset=%d room=%d", c.offset, c.room))
	}
}

// 选中一行不挪任何一列，打开块只占空白：两行的项放第二行末尾，单行的项放任务名后。
func TestBoardSelectedKeepsColumns(t *testing.T) {
	const open = " 回车 打开 "
	for _, lang := range []string{"zh", "en"} {
		t.Setenv("NAKAMA_LANG", lang)
		for _, w := range []int{60, 80, 120, 150} {
			p := boardPanel(t)
			p.mouse.on = true
			items := p.boardItems()
			draw := func(at int) []string {
				for i := range items {
					items[i].selected = i == at
				}
				var out []string
				for _, l := range boardRows(p, w, boardLook{}, items, false, open).lines {
					s := plain(l.text)
					button := "[" + strings.TrimRight(open, " ") + "]" // 无色时按钮加方括号
					s = strings.Replace(s, button, strings.Repeat(" ", textWidth(button)), 1)
					s = strings.Replace(s, open, strings.Repeat(" ", textWidth(open)), 1)
					if r := []rune(s); len(r) > 2 {
						s = string(r[2:]) // 行首记号
					}
					out = append(out, strings.TrimRight(s, " "))
				}
				return out
			}
			bare := draw(-1)
			for at, it := range items {
				if it.row != nil {
					eq(t, strings.Join(draw(at), "\n"), strings.Join(bare, "\n"), fmt.Sprintf("%s %d 列选第 %d 项", lang, w, at))
				}
			}
		}
	}
}

// 第二行放不下时留最近开始的，末尾写还有几人；结尾该怎么办保住。
func TestBoardSecondLine(t *testing.T) {
	pieces := []boardDoing{{key: "W1", text: "改两栏排版", age: "4m"}, {key: "W2", text: "测内存", age: "16m"}, {key: "A1", text: "审查排版", age: "1h00m"}}
	// 开头一句只在进行中出现，结尾该怎么办只在等你和停住时出现。
	busy := boardNote{lead: span{"第 2 次返工", ""}, pieces: pieces}
	waiting := boardNote{tail: "到它的窗口处理", pieces: pieces}
	c := boardListCols{number: 2, badge: 11}
	p := &panel{noColor: true}
	for _, x := range []struct {
		w    int
		note boardNote
		want []string
	}{
		{120, busy, []string{"第 2 次返工 · W1 改两栏排版 4m · W2 测内存 16m · A1 审查排版 1h00m"}},
		{60, busy, []string{"第 2 次返工 · W1 ", "另有 2 人"}},
		{120, waiting, []string{"W1 改两栏排版 4m · W2 测内存 16m · A1 审查排版 1h00m · 到它的窗口处理"}},
		{60, waiting, []string{"W1 ", "另有 2 人", "到它的窗口处理"}},
	} {
		got := p.line(x.w, c.second(x.w, x.note)...)
		for _, want := range x.want {
			has(t, got, want, fmt.Sprintf("%d 列", x.w))
		}
		eq(t, textWidth(got) <= x.w, true, got)
	}
	eq(t, c.second(80, boardNote{}) == nil, true, "没有内容只有一行")
	// 和任务名相同而省掉正文的只写成员和时长；后台说明放不下时先压正文。
	has(t, p.line(120, c.second(120, boardNote{pieces: []boardDoing{{key: "A2", age: "8m"}, {key: "A1", age: "8m"}}})...), "A2 8m · A1 8m", "只写成员和时长")
	for _, x := range []struct {
		width int
		want  string
	}{{80, "改两栏排版和窄屏 · 后台命令还在跑"}, {26, "改两栏排… · 后台命令还在跑"}, {15, "改两栏排版和窄…"}} {
		eq(t, noted("改两栏排版和窄屏", "后台命令还在跑", x.width), x.want, fmt.Sprintf("%d 列", x.width))
	}
	// 说明比整列还长时压说明，不整个丢掉。
	eq(t, noted("改排版", "background command still running", 34), "改排版 · background command still…", "窄列留一截说明")
	// 任何宽度下，没写出来的人数都完整地记在“另有 N 人”里。
	for w := 60; w <= 120; w++ {
		got := p.line(w, c.second(w, busy)...)
		left := 0
		for _, d := range pieces {
			if !strings.Contains(got, d.key+" ") {
				left++
			}
		}
		if left > 0 {
			has(t, got, fmt.Sprintf("另有 %d 人", left), fmt.Sprintf("%d 列", w))
		}
	}
}

// 筛选和搜索取交集；结果为空时回车什么都不做；Esc 先清搜索再取消筛选。
func TestBoardFilter(t *testing.T) {
	p := boardPanel(t)
	now := lookNow
	swap(t, &panelNow, func() time.Time { return now })
	p.a = &app{st: newStore()}
	p.ensureSelection()
	groups := func() (out []panelGroup) {
		for _, s := range p.selectable() {
			if !s.more {
				g, _ := p.rows[s.key].classify()
				out = append(out, g)
			}
		}
		return out
	}
	p.toggleFilter(groupBusy)
	eq(t, fmt.Sprint(groups()), fmt.Sprint([]panelGroup{groupBusy}), "只看进行中")
	p.search = "harbor"
	p.ensureSelection()
	eq(t, len(p.selectable()), 0, "交集为空")
	eq(t, p.sel, panelSel{}, "没有选中")
	p.jumped = time.Time{}
	p.key("enter")
	eq(t, p.busy, false, "回车不做事")
	has(t, strings.Join(p.render(150, 30), "\n"), "工作中 0", "空了的筛选仍能点掉")
	p.key("esc")
	eq(t, p.search, "", "先清搜索")
	eq(t, p.filtered, true, "筛选还在")
	now = now.Add(time.Second) // 挨得太近的两下 Esc 算一次
	p.key("esc")
	eq(t, p.filtered, false, "再取消筛选")
	eq(t, p.escPrompted(), false, "这两下不算退出")
	p.toggleFilter(groupBusy)
	p.toggleFilter(groupStalled)
	eq(t, fmt.Sprint(groups()), fmt.Sprint([]panelGroup{groupStalled}), "换一类")
	p.toggleFilter(groupStalled)
	eq(t, p.filtered, false, "再点一次取消")

	// 结论行各类的名字和数量不随筛选变；读不到的组也数出来。
	gone := lookTeam(p, "lost", "demo", "任务", "O1- W1-", time.Hour)
	delete(p.rows, gone.key)
	gone.key.runtime, gone.live.view.Anchor.Binding = "herdr", "gone"
	p.rows[gone.key] = gone
	p.rows[panelKey{"rex", "idle01"}].live = &panelLive{err: "x"}
	top := func() string { return strings.Join(p.render(150, 30)[:4], "\n") }
	for _, filtered := range []bool{false, true} {
		if filtered {
			p.toggleFilter(groupNeedYou)
		}
		has(t, top(), "已关闭或找不到 30", fmt.Sprint("筛选=", filtered))
		has(t, top(), "未知 1", fmt.Sprint("筛选=", filtered))
	}
}

// 两行一项：点哪一行都是它，方向键和滚轮按项走；右栏上点击不会打到左边那一项。
func TestBoardItemInput(t *testing.T) {
	p := boardPanel(t)
	p.a = &app{st: newStore()}
	p.mouse.on = true
	p.ensureSelection()
	p.moved, p.filled = true, true
	frame := func() []string {
		p.mouse.targets, p.mouse.nums = p.mouse.targets[:0], p.mouse.nums[:0]
		lines, zones, seen := p.mouse.resolve(p.render(150, 30))
		p.mouse.commit(zones, seen)
		return lines
	}
	lines := frame()
	at := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(plain(l), "ledger-api") })
	if at < 0 {
		t.Fatal(strings.Join(lines, "\n"))
	}
	click := func(x, y int) {
		p.mouse.guard = time.Time{}
		p.pointer(fmt.Sprintf("%s0;%d;%dM", evMouse, x+1, y+1))
		p.pointer(fmt.Sprintf("%s0;%d;%dm", evMouse, x+1, y+1))
	}
	first := p.sel.key.id
	click(120, at)
	eq(t, p.sel.key.id, first, "右栏上点不动左边")
	click(3, at+1)
	eq(t, p.sel.key.id, "n2", "点第二行选中这一项")
	order := p.selectable()
	i := slices.Index(order, p.sel)
	frame()
	p.pointer(evMouse + "65;3;3M")
	eq(t, p.sel, order[i+1], "滚轮走一项")
	p.key("up")
	eq(t, p.sel, order[i], "方向键走一项")
}

// 第 7 个成员能走到：矮窗口里成员表跟着选中项走。
func TestBoardEveryMember(t *testing.T) {
	p := boardPanel(t)
	r := lookTeam(p, "many", "fleet", "很多人", "O1 W1* W2 W3 A1 A2 A3", time.Second)
	for _, height := range []int{14, 20, 40} {
		for _, key := range r.disk.team.members() {
			p.sel, p.moved, p.filled = panelSel{key: r.key, member: key}, true, true
			screen := strings.Join(p.render(150, height), "\n")
			has(t, screen, "› "+key, fmt.Sprintf("高 %d", height))
			if height >= 20 {
				has(t, screen, r.key.id+"  "+r.key.runtime+" · 验收项", "两栏也写编组 ID 与验收项")
			}
		}
	}
}

// 窗口再矮，旧的未结也有入口。
func TestBoardOldEntry(t *testing.T) {
	p := boardPanel(t)
	p.sel, p.moved, p.filled = panelSel{key: panelKey{"rex", "b1"}}, true, true
	for _, cols := range []int{80, 150} {
		for _, rows := range []int{8, 10, 14, 20, 40} {
			screen := strings.Join(p.render(cols, rows), "\n")
			// 窄窗口矮到连详情都不画时除外。
			if cols < panelTwoColumns && rows < 10 {
				continue
			}
			if !strings.Contains(screen, "旧的未结") && !strings.Contains(screen, "旧未结 1") {
				t.Errorf("%d×%d 没有旧未结入口：\n%s", cols, rows, screen)
			}
		}
	}
}

// 空闲组里真实的受阻提示不被“多久前”盖掉。
func TestBoardBlockedNotOverwritten(t *testing.T) {
	p := boardPanel(t)
	r := p.rows[panelKey{"rex", "idle01"}]
	r.live.attention = []attentionItem{{Kind: "blocked", Member: strPtr("W1"), Req: strPtr("op/O1-000")}}
	_, text := r.describe()
	has(t, text, "W1 受阻", "保留提示")
	has(t, r.needLine().text, "留意", "详情开头")
}

// 会动的图标和海面同一个节拍，只改那两格；关掉动画、失焦时固定第一帧。
func TestBoardIconMotion(t *testing.T) {
	setup := func() *panel {
		p := boardPanel(t)
		p.a = &app{st: newStore()}
		p.noColor, p.mouse.on = false, true
		p.term = &panelTerm{}
		p.scene = panelScene{motion: true, emoji: true, colors: true, touched: lookNow}
		p.ensureSelection()
		return p
	}
	frame := func(p *panel) []string {
		p.mouse.targets, p.mouse.nums = p.mouse.targets[:0], p.mouse.nums[:0]
		p.scene.begin()
		lines, _, _ := p.mouse.resolve(p.render(150, 30))
		p.addIcons()
		return lines
	}
	p := setup()
	lines := frame(p)
	before := slices.Clone(lines)
	has(t, strings.Join(lines, "\n"), "🙋", "第一帧")
	out := p.scene.advance(lines)
	has(t, out, "👋", "换帧只写图标")
	eq(t, strings.Contains(out, "harbor"), false, "不整行重画")
	for i := range lines {
		eq(t, textWidth(stripSGR(lines[i])), textWidth(stripSGR(before[i])), "换帧后列宽不变")
	}
	p.scene.advance(lines)
	eq(t, strings.Count(strings.Join(lines, ""), "🙋"), strings.Count(strings.Join(before, ""), "🙋"), "两帧循环")

	p.scene.advance(lines)
	frame(p)
	p.scene.blurred = true
	p.dirty = false
	p.settleIcons()
	eq(t, p.dirty, true, "停在第二帧时重画")
	eq(t, strings.Contains(strings.Join(frame(p), ""), "👋"), false, "失焦固定第一帧")

	p = setup()
	p.scene.motion, p.settings.motion = false, false
	frame(p)
	eq(t, len(p.mouse.slots), 0, "关掉动画不登记")
}

// 第一次读到的结果不放彩带；之后变成“做完了”才放，第一行报是哪一组。
func TestBoardParty(t *testing.T) {
	p := boardPanel(t)
	p.a = &app{st: newStore()}
	p.term = &panelTerm{}
	p.scene.touched = lookNow
	r := p.rows[panelKey{"rex", "idle00"}]
	brief := r.live.brief
	r.live.brief = nil
	p.render(150, 30)
	eq(t, p.scene.party, 0, "还没做完")
	r.live.brief = brief
	head := p.render(150, 30)[0]
	eq(t, p.scene.party, sceneParty, "放彩带")
	has(t, head, "21 号 · tideline 做完了！", "报是哪一组")

	// 读取中之后第一次看到结果就是做完了：不算刚做完。
	p.scene.party, p.party = 0, panelKey{}
	live := r.live
	r.live = nil
	p.render(150, 30)
	r.live = live
	p.render(150, 30)
	eq(t, p.scene.party, 0, "首次读到不放彩带")

	// 缓存里是空闲、读不到一下再恢复：都不是两次实时读到的变化。
	for name, before := range map[string]*panelLive{"缓存行": nil, "读不到": {err: "x"}} {
		p.groups = map[panelKey]panelGroup{}
		r.live, r.cached = before, &panelCached{Group: groupIdle}
		p.render(150, 30)
		r.live, r.cached = live, nil
		p.render(150, 30)
		eq(t, p.scene.party, 0, name)
	}
	// 实时读到过空闲，中间读不到，恢复时已做完：仍放。
	r.live.brief = nil
	p.render(150, 30)
	r.live = &panelLive{err: "x"}
	p.render(150, 30)
	r.live, live.brief = live, brief
	p.render(150, 30)
	eq(t, p.scene.party, sceneParty, "两次实时分组之间的变化")
}

func TestPanelSettings(t *testing.T) {
	def := panelSettings{iconsVoyage, true}
	for _, c := range []struct {
		root  string
		want  panelSettings
		warns int
	}{
		{`{}`, def, 0},
		{`{"panel":{"icons":"animals","motion":"off"}}`, panelSettings{iconsAnimals, false}, 0},
		{`{"panel":{"icons":"none","motion":"on"}}`, panelSettings{iconsNone, true}, 0},
		{`{"panel":{"icons":"cats","motion":false}}`, def, 2},
		{`{"panel":"voyage"}`, def, 1},
	} {
		e := newEnv(t)
		e.rawConfig(c.root)
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		got, warn := cfg.panelSettings()
		eq(t, got, c.want, c.root)
		eq(t, len(warn), c.warns, c.root)
	}
}

// boardData 给 lookPanel 配上台账结论与用量：需要你、做完了、停住、进行中各有。
func boardData(p *panel) {
	brief := func(id string, b panelBrief) {
		b.complete, b.inHand = true, b.doing
		p.rows[panelKey{"rex", id}].live.brief = &b
	}
	ago := func(m int) time.Time { return lookNow.Add(-time.Duration(m) * time.Minute) }
	n := func(v int) UsageCount { return UsageCount{N: &v} }
	i64 := func(v int64) *int64 { return &v }
	usd := func(v float64) *float64 { return &v }
	tok := func(v int) *tokenUsage { return &tokenUsage{Input: int64(v)} }
	for id, task := range map[string]string{"n1": "t1", "n2": "t2", "n3": "t3", "b1": "op", "b2": "t5"} {
		r := p.rows[panelKey{"rex", id}]
		u := sampleTimedUsage()
		u.Input = UsageInput{Runtime: "rex", TeamID: id, TaskID: task}
		u.Members = []MemberUsage{{Key: "O1", Talks: n(4), UsageAmount: UsageAmount{CostUSD: usd(16.32), Tokens: tok(1)}},
			{Key: "W1", Talks: n(2), UsageAmount: UsageAmount{CostUSD: usd(9.58), Tokens: tok(1)}},
			{Key: "A1", Talks: n(0), UsageAmount: UsageAmount{CostUSD: usd(1.54), Tokens: tok(1)}}}
		r.disk.task, r.disk.open, r.usage = task, true, &u
	}
	_, _ = i64, n
	brief("b1", panelBrief{goal: "0.2.35 面板", progress: "排版第二轮", pending: true,
		doing: map[string]briefDoing{"W1": {title: "改两栏排版", since: ago(4)}, "W2": {title: "测 CPU 和内存", since: ago(16)}},
		old:   map[string]briefHeld{"v0234/O1-003": {state: "BLOCKED"}}})
	brief("b2", panelBrief{goal: "索引分批重建", pending: true, responsible: []string{"W1"}, doing: map[string]briefDoing{"W1": {title: "索引分批重建", since: ago(40)}}})
	for i := range p.rows[panelKey{"rex", "b2"}].live.view.Members {
		m := &p.rows[panelKey{"rex", "b2"}].live.view.Members[i]
		m.Status = "idle"
		if m.Key == "W1" {
			m.Stalled = &stalledView{}
		}
	}
	brief("idle00", panelBrief{goal: "收尾改动", completed: &briefDone{key: "x", at: ago(5)}})
	brief("n1", panelBrief{goal: "柜体与平台显示", pending: true, doing: map[string]briefDoing{"W1": {title: "最终复审", since: ago(6)}}})
}

// 成员色块按 mark/memberState 判一次，详情首句不与它相反：拿不准时不写“现在不用你管”，身份没核实时不写“等你”。
func TestBoardMemberState(t *testing.T) {
	swap(t, &panelNow, func() time.Time { return lookNow })
	const quiet = "现在不用你管"
	unread := "读不到 W1 的状态"
	for _, c := range []struct {
		name  string
		set   func(*panelRow, *memberView)
		state boardState
		what  string
		first string
	}{
		{"空闲", func(*panelRow, *memberView) {}, stateIdle, "没有手上的活", quiet},
		{"工作中", func(_ *panelRow, m *memberView) { m.Status = "working" }, stateBusy, "工作中", quiet},
		{"只剩后台命令", func(_ *panelRow, m *memberView) { m.Status, m.Background = "working", true }, stateBusy, "后台命令还在跑", quiet},
		{"手上有事且后台命令在跑", func(r *panelRow, m *memberView) {
			m.Status, m.Background = "working", true
			r.live.brief.doing = map[string]briefDoing{"W1": {title: "改排版"}}
		}, stateBusy, "改排版", quiet},
		{"受阻", func(_ *panelRow, m *memberView) { m.Status = "blocked" }, stateBlocked, "受阻", "留意：W1 受阻，到它的窗口看看"},
		{"等你", func(_ *panelRow, m *memberView) { m.awaiting = true }, stateYou, "对话框等你答复", "要你处理"},
		{"身份未核实却有对话框", func(_ *panelRow, m *memberView) { m.awaiting, m.Binding = true, "unverified" }, stateUnknown, "身份未核实", unread},
		{"会话变过且开着对话框", func(_ *panelRow, m *memberView) { m.awaiting, m.Binding = true, "candidate" }, stateYou, "对话框等你答复", "要你处理"},
		{"会话变过没有对话框", func(_ *panelRow, m *memberView) { m.Binding = "candidate" }, stateUnknown, "重启后待接回", unread},
		{"受阻但屏幕已回到输入框", func(_ *panelRow, m *memberView) { m.Status, m.wait = "blocked", waitComposer }, stateIdle, "没有手上的活", quiet},
		{"读屏后未证实", func(_ *panelRow, m *memberView) { m.maybe, m.unproven = true, true }, stateUnknown, "待核对", unread},
		{"状态未知", func(_ *panelRow, m *memberView) { m.Status = "unknown" }, stateUnknown, "未知", unread},
		{"收起没做完", func(r *panelRow, m *memberView) { r.disk.rest[m.Key] = &Rest{Phase: "stopping"} }, stateUnknown, "收起或恢复未完成", "留意"},
		{"收起但 pane 没读到", func(r *panelRow, m *memberView) { r.disk.rest[m.Key], m.PaneClosed = &Rest{Phase: "rested"}, nil }, stateUnknown, "未知", unread},
		{"已收起", func(r *panelRow, m *memberView) { r.disk.rest[m.Key] = &Rest{Phase: "rested"} }, stateRested, "已收起", quiet},
		{"已关闭", func(_ *panelRow, m *memberView) { gone := true; m.PaneClosed = &gone }, stateClosed, "已关闭", quiet},
		{"记录没读全", func(r *panelRow, _ *memberView) { r.live.brief.complete = false }, stateIdle, "没有手上的活", "记录没读全，暂时说不准"},
		{"还没有记录", func(r *panelRow, _ *memberView) { r.live.brief = nil }, stateIdle, "没有手上的活", "记录没读全，暂时说不准"},
	} {
		p := &panel{rows: map[panelKey]*panelRow{}}
		r := lookTeam(p, "s1", "demo", "任务", "O1 W1", time.Minute)
		r.live.brief = &panelBrief{complete: true}
		c.set(r, &r.live.view.Members[1])
		got, first := p.boardMember(r, "W1"), r.needLine().text
		eq(t, got.state, c.state, c.name)
		has(t, got.what, c.what, c.name)
		has(t, first, c.first, c.name)
		eq(t, got.need, c.state == stateYou, c.name+"：只有等你才引用户过去")
		// 知道手上的事才另加后台说明，不知道时说明本身就是状态。
		after := ""
		if c.name == "手上有事且后台命令在跑" {
			after = "后台命令还在跑"
		}
		eq(t, got.after, after, c.name)
		eq(t, strings.HasPrefix(first, "要你处理"), c.state == stateYou, c.name+"："+first)
		if first == quiet && !slices.Contains([]boardState{stateIdle, stateBusy, stateRested, stateClosed}, got.state) {
			t.Errorf("%s：首句说不用管，成员却是 %q", c.name, got.what)
		}
		if mark, _ := r.mark("W1"); mark == "?" {
			eq(t, got.state, stateUnknown, c.name+"：记号是未知")
		}
		if got.state == stateUnknown { // 单栏成员表用 memberState，和两栏说法一致
			eq(t, got.what, r.memberState("W1"), c.name)
		}
	}
}

// 选中行除色块和打开按钮外整行同一底色；空闲没有自己的底色。
func TestBoardSelectedBackground(t *testing.T) {
	p := boardPanel(t)
	p.a = &app{st: newStore()}
	p.noColor, p.mouse.on = false, true
	p.ensureSelection()
	p.sel = panelSel{key: panelKey{"rex", "idle01"}}
	p.moved, p.filled = true, true
	line := ""
	for _, l := range p.render(150, 30) {
		if line == "" && strings.Contains(l, "› ") {
			line = l
		}
	}
	line, _, _ = strings.Cut(line, "│")
	has(t, line, stateTitle(stateIdle), "选中的是空闲组")
	for _, code := range panelEscapes.FindAllString(line, -1) {
		if strings.Contains(code, "48;5;") && !strings.Contains(code, "48;5;25") && !strings.Contains(code, "48;5;231") {
			t.Errorf("选中行里有别的底色 %q：%q", code, line)
		}
	}
	for _, s := range []string{stateStyle[stateIdle], styleDim} {
		eq(t, strings.Contains(s, "48;5;"), false, "空闲不带底色 "+s)
	}
}

// 面板的“需要你”和 attention 的 awaiting_user 对同一批状态给出同样的成员。
func TestPanelAwaitingMatchesAttention(t *testing.T) {
	e, id, _ := sendSetup(t, false)
	a := e.spawnApp(&[][]string{})
	team := mustLoad(t, id)
	v := a.collectTeam(team, statusOpts{})
	r := &panelRow{key: panelKey{"herdr", id}, disk: panelDisk{team: team, rest: map[string]*Rest{}}, live: &panelLive{view: v}}
	members := func(items []attentionItem) string {
		var out []string
		for _, it := range items {
			if it.Kind == "awaiting_user" {
				out = append(out, deref(it.Member))
			}
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	for _, binding := range []string{"bound", "candidate", "resumable", "unverified"} {
		for name, c := range map[string]struct {
			status          string
			awaiting, maybe bool
		}{"空闲": {"idle", false, false}, "认出对话框": {"blocked", true, false}, "可能在等授权": {"blocked", false, true}} {
			for i := range v.Members {
				m := &v.Members[i]
				m.Binding, m.Status, m.awaiting, m.maybe = binding, c.status, c.awaiting, c.maybe
			}
			eq(t, members(r.needs()), members(a.attentionFor(v)), binding+" "+name)
		}
	}
}

// 受阻而认不出在等什么：空闲组的状态列、进行中组第二行开头写明；不改分组；屏幕正常和复查中不提示。
func TestBoardBlockedHint(t *testing.T) {
	p := boardPanel(t)
	p.a = &app{st: newStore()}
	idle, busy := p.rows[panelKey{"rex", "idle01"}], p.rows[panelKey{"rex", "b1"}]
	idle.live.brief = &panelBrief{complete: true}
	set := func(r *panelRow, status string, wait waitReason, keys ...string) {
		for i := range r.live.view.Members {
			if m := &r.live.view.Members[i]; slices.Contains(keys, m.Key) {
				m.Status, m.wait = status, wait
			}
		}
	}
	note := func() string {
		g, status := busy.describe()
		n := p.boardNote(busy, g, status)
		text := n.lead.text
		for _, x := range n.pieces {
			text += " | " + x.key + " " + x.text
		}
		return text
	}
	status := func() string {
		g, text := idle.describe()
		eq(t, g, groupIdle, "分组不变")
		return text
	}
	before := status()
	set(idle, "blocked", waitUnknown, "W1")
	set(busy, "blocked", waitUnknown, "W1")
	eq(t, status(), "W1 受阻", "空闲组换掉多久前")
	has(t, note(), "W1 受阻", "第二行开头")
	eq(t, strings.Count(note(), "W1 受阻"), 1, note())
	hasNot(t, note(), "改两栏排版", "受阻成员手上的活不再列")
	has(t, note(), "W2 测 CPU 和内存", "别人照列")
	g, _ := busy.classify()
	eq(t, g, groupBusy, "分组不变")
	has(t, plain(strings.Join(lookScreen(p, 150, 34), "\n")), "W1 受阻", "画出来了")

	set(idle, "blocked", waitUnknown, "A1")
	eq(t, status(), "W1 等 2 人受阻", "多人")
	has(t, idle.needLine().text, "W1 A1 受阻", "详情用同一份名单")

	set(idle, "blocked", waitComposer, "W1", "A1")
	eq(t, status(), before, "屏幕回到输入框不提示")
	hasNot(t, idle.needLine().text, "受阻", "详情首句也一样")
	eq(t, idle.memberState("W1"), "空闲", "成员行不写受阻")

	set(idle, "blocked", waitUnknown, "W1")
	idle.checking = map[string]bool{"W1": true}
	eq(t, status(), before, "复查中先不提示")
}

// 成员现状没确认时，首句、组状态、详情和绿点都不下肯定的结论。
func TestPanelUnsettledMembers(t *testing.T) {
	member := func(r *panelRow, key string) *memberView { return r.member(key) }

	p := boardPanel(t)
	idle := p.rows[panelKey{"rex", "idle01"}]
	idle.live.brief = &panelBrief{complete: true}
	eq(t, idle.needLine().text, "现在不用你管", "前置")
	member(idle, "W1").Status = "blocked"
	idle.checking = map[string]bool{"W1": true}
	eq(t, idle.needLine().text, "读不到 W1 的状态", "受阻的成员正在复查")
	eq(t, len(idle.blockedMembers()), 0, "列表照旧不提示")

	// 名册里刚加进来、还没采到的成员。
	idle.checking, member(idle, "W1").Status = nil, "idle"
	idle.live.brief = &panelBrief{complete: true, completed: &briefDone{key: "x", at: panelNow().Add(-time.Hour)}}
	eq(t, idle.done(), true, "前置：做完了")
	idle.disk.team.Roles["W9"] = &Role{Engine: "cc"}
	eq(t, idle.done(), false, "缺人不能说做完了")
	g, text := idle.classify()
	eq(t, g, groupUnknown, "组状态")
	eq(t, text, "读不到 W9 的状态", "组状态")
	idle.live.brief = &panelBrief{complete: true}
	has(t, idle.needLine().text, "W9", "首句写出缺的人")
	member(idle, "W1").Status = "working"
	eq(t, idle.needLine().text, "读不到 W9 的状态", "有人在干活时首句也不说不用管")
	member(idle, "W1").Status = "idle"
	for i := range idle.live.view.Members {
		gone := true
		idle.live.view.Members[i].PaneClosed = &gone
	}
	eq(t, idle.allGone(), false, "缺人不能说全部关闭")
	idle.disk.rest["W9"] = &Rest{Phase: "rested"}
	eq(t, idle.allGone(), true, "收起的不算缺")

	// 详情的“谁在做什么”和成员色块一致。
	busy := p.rows[panelKey{"rex", "b1"}]
	lines := func() string { return plain(strings.Join(p.briefLines(busy, 150), "\n")) }
	has(t, lines(), "W1 改两栏排版", "前置")
	for name, change := range map[string]func(m *memberView){
		"待核对":  func(m *memberView) { m.unproven = true },
		"会话变过": func(m *memberView) { m.Binding = "candidate" },
		"身份未核": func(m *memberView) { m.Binding = "unverified" },
	} {
		m := member(busy, "W1")
		saved := *m
		change(m)
		hasNot(t, lines(), "改两栏排版", name)
		has(t, lines(), "W1 "+busy.memberState("W1"), name)
		if m.Binding != "bound" {
			mark, _ := busy.mark("W1")
			eq(t, mark, "?", name+"：没有工作中的绿点")
			_, text := busy.activity()
			hasNot(t, text, "W1", name+"：组状态不写它在工作")
		}
		*m = saved
	}
}
