package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
)

// detailPanel 是 lookPanel 加上 relay 的每轮数据，光标停在它上面。
func detailPanel(t *testing.T) (*panel, *panelRow, *TeamUsage) {
	t.Helper()
	p := lookPanel(t)
	p.noColor = true
	swap(t, &panelNow, func() time.Time { return time.Date(2026, 1, 2, 12, 15, 30, 0, time.UTC) })
	r := p.rows[panelKey{"rex", "b1"}]
	u := sampleTimedUsage()
	u.Input = UsageInput{Runtime: "rex", TeamID: "b1", TaskID: "op"}
	r.disk.task, r.disk.open, r.usage = "op", true, &u
	p.ensureSelection()
	p.moved, p.filled = true, true
	p.sel = panelSel{key: r.key}
	return p, r, &u
}

// drawn 当作这一帧已写到终端。
func drawn(p *panel, cols, rows int) string {
	screen := strings.Join(p.render(cols, rows), "\n")
	p.promptWritten()
	return screen
}

// detailOf 是最后一条分隔线到它上一条之间的部分。
func detailOf(t *testing.T, p *panel, cols, rows int) string {
	t.Helper()
	lines := p.render(cols, rows)
	var seps []int
	for i, l := range lines {
		if strings.HasPrefix(l, "───") {
			seps = append(seps, i)
		}
	}
	if len(seps) < 2 {
		t.Fatalf("没有详情区：\n%s", strings.Join(lines, "\n"))
	}
	return strings.Join(lines[seps[len(seps)-2]+1:seps[len(seps)-1]], "\n")
}

func TestPanelDetailWidths(t *testing.T) {
	p, _, _ := detailPanel(t)
	wide := detailOf(t, p, 120, 40)
	for _, want := range []string{"relay · 面板支持多宿主", "3 轮 · 用时 3h15m · 你 ≥6 条 · 组内 15 条 · ≥38.6M token · ≥$17.54",
		"● 第3轮 用量统计", "设计与讨论", "归不到某一轮", "≥19.3M", "你发给它", "▓", "░"} {
		has(t, wide, want, "120 列")
	}
	row := listRow(p.render(120, 40), "relay")
	for _, bad := range []string{"交接", "对话", "token"} {
		eq(t, strings.Contains(row, bad), false, "列表不再有 "+bad)
	}
	has(t, row, "3h15m", "列表有用时")
	// 海面让位于详情：80×30 画了它，列表就留不够行数。
	eq(t, strings.Contains(drawn(p, 80, 30), "~~~"), false, "80×30 不画海面")
	has(t, drawn(p, 80, 40), "~~~", "高一些照画")

	mid := detailOf(t, p, 80, 30)
	has(t, mid, "第3轮", "80 列先列轮次")
	eq(t, strings.Contains(mid, "你发给它"), false, "80 列不并排列成员："+mid)

	narrow := detailOf(t, p, 44, 30)
	for _, want := range []string{"1/3", "1/6", "$2.68", "≥$17.54", "归不到某一轮", "设计与讨论"} {
		has(t, narrow, want, "手机宽度")
	}

	short := detailOf(t, p, 80, 20)
	eq(t, strings.Count(short, "\n"), 0, "矮窗口收成一行："+short)
	has(t, short, "3 轮", "")
	has(t, detailOf(t, p, 44, 20), "≥6/15 · ≥$17.54", "又窄又矮时费用不被截掉")
	p.key("t")
	has(t, detailOf(t, p, 80, 20), "第1轮", "矮窗口按 t 仍能看全部")
}

// 任何宽高、光标停在哪里，选中行都看得见，行宽不超。
func TestPanelDetailSelectionVisible(t *testing.T) {
	for _, lang := range []string{"zh", "en"} {
		for _, size := range [][2]int{{120, 40}, {80, 30}, {80, 16}, {44, 24}, {44, 10}} {
			p, _, _ := detailPanel(t)
			t.Setenv("NAKAMA_LANG", lang)
			p.sel = panelSel{}
			p.ensureSelection()
			for range 20 {
				screen := drawn(p, size[0], size[1])
				at := fmt.Sprintf("%s %v\n%s", lang, size, screen)
				eq(t, strings.Count(screen, "› "), 1, "选中行："+at)
				eq(t, strings.Contains(screen, "\x1b"), false, "无颜色："+at)
				for _, l := range strings.Split(screen, "\n") {
					if textWidth(l) > size[0]-1 {
						t.Fatalf("超宽：%q\n%s", l, at)
					}
				}
				p.key("down")
			}
		}
	}
}

// 进到成员后，各尺寸都能看到选中的成员。
func TestPanelDetailMemberVisible(t *testing.T) {
	for _, size := range [][2]int{{120, 40}, {80, 30}, {80, 20}, {44, 24}} {
		p, r, _ := detailPanel(t)
		r.expanded, p.sel.member = true, "O1"
		for _, key := range []string{"O1", "W1", "W2", "A1", "A2", "A2"} {
			eq(t, p.sel.member, key, "成员顺序")
			has(t, detailOf(t, p, size[0], size[1]), "› "+key, fmt.Sprint(size))
			p.key("down")
		}
	}
}

// 移动光标、看全部轮次、滚动只读内存：这个面板没有 app，读盘即崩；宿主与汇总被换成会失败的桩。
func TestPanelDetailReadsMemoryOnly(t *testing.T) {
	p, _, _ := detailPanel(t)
	swap(t, &panelHost, func(string, io.Writer) runtime.Host { t.Fatal("查了宿主"); return nil })
	swap(t, &panelSnapshot, func(*usageReader, context.Context, []UsageInput, time.Time) (UsageSnapshot, error) {
		t.Error("重算了用量")
		return UsageSnapshot{}, nil
	})
	for _, k := range []string{"down", "up", "t", "down", "down", "up", "t", "down", "down", "down"} {
		p.key(k)
		drawn(p, 120, 30)
	}
	eq(t, len(p.results), 0, "没有起后台任务")
}

// 详情内容和高度变化时，光标、搜索和滚动位置不变。
func TestPanelDetailKeepsPosition(t *testing.T) {
	p, r, u := detailPanel(t)
	for range 9 {
		p.key("down")
	}
	drawn(p, 80, 30)
	sel, offset := p.sel, p.offset
	eq(t, offset > 0, true, "列表滚过")
	// 别的编组的数据刷新、当前编组轮次变多。
	p.rows[sel.key].usage, p.rows[sel.key].disk.task = u, "op"
	u.Input.TeamID = sel.key.id
	first := drawn(p, 80, 30)
	for i := range 6 {
		u.Timing.Rounds = append(u.Timing.Rounds, RoundStat{N: 4 + i, Title: "又一轮", To: "W1"})
	}
	eq(t, drawn(p, 80, 30) != first, true, "详情变了")
	eq(t, p.sel, sel, "光标")
	eq(t, p.offset, offset, "滚动")
	p.search = "a"
	drawn(p, 80, 30)
	r.usage = nil
	drawn(p, 80, 30)
	eq(t, p.search, "a", "搜索")
}

// 超过 5 项时只列最近 4 项，更早的合成一行；按 t 看全部，新的在前。
func TestPanelDetailOlderRounds(t *testing.T) {
	p, _, u := detailPanel(t)
	n := func(v int) UsageCount { return UsageCount{N: &v} }
	secs := int64(600)
	for i := range 3 {
		u.Timing.Rounds = append(u.Timing.Rounds, RoundStat{N: 4 + i, Title: fmt.Sprintf("追加%d", i), To: "W1", Seconds: &secs, You: n(1), Team: n(2)})
	}
	screen := detailOf(t, p, 120, 40)
	has(t, screen, "更早的 2 轮和讨论", "合并")
	eq(t, strings.Contains(screen, "第1轮"), false, "早的不单列："+screen)
	has(t, screen, "归不到某一轮", "无法归属单独一行")
	for _, l := range strings.Split(screen, "\n") {
		if strings.Contains(l, "更早的") {
			// 设计 5 分钟、第 1 轮 1 小时、第 2 轮 40 分钟。
			has(t, l, "1h45m", "用时相加")
			has(t, l, "$5.22", "费用相加")
		}
	}
	p.key("t")
	all := detailOf(t, p, 120, 40)
	eq(t, slices.IsSorted([]int{strings.Index(all, "第6轮"), strings.Index(all, "第5轮"), strings.Index(all, "第1轮"), strings.Index(all, "设计与讨论")}), true, all)
	has(t, drawn(p, 120, 40), "t 回到列表", "提示")
	has(t, drawn(p, 120, 40), "↑↓ 滚动", "提示")
	// 放不下时上下键滚动，光标不动。
	sel := p.sel
	before := detailOf(t, p, 80, 14)
	p.key("down")
	eq(t, detailOf(t, p, 80, 14) != before, true, "滚动")
	eq(t, p.sel, sel, "光标不动")
}

func TestPanelDetailUnreadable(t *testing.T) {
	p, r, u := detailPanel(t)
	one := 1
	u.Timing.You = UsageCount{N: &one, LowerBound: true}
	u.Timing.Total, u.Timing.Team = nil, UsageCount{}
	u.UsageAmount = UsageAmount{}
	screen := detailOf(t, p, 120, 40)
	has(t, screen, "用时 — · 你 ≥1 条 · 组内 — 条 · — token · —", "读不到写 —，下限写 ≥")
	eq(t, r.totalTime(), unknownValue, "列表用时")
	r.disk.task, r.usage = "", nil
	eq(t, r.totalTime(), "", "没有任务时用时留空")
	u.Scope, u.Timing, u.Input.TaskID, r.usage = usageScopeTeam, nil, "", u
	screen = detailOf(t, p, 120, 40)
	has(t, screen, "建组以来", "累计")
	eq(t, strings.Contains(screen, "组内"), false, "累计没有组内："+screen)
	eq(t, r.totalTime(), "", "")
}

// 进行中的用时随时间走；台账里没有未结请求就停住；同一分钟内画面不变。
func TestPanelDetailTicking(t *testing.T) {
	p, r, _ := detailPanel(t)
	at := time.Date(2026, 1, 2, 12, 15, 0, 0, time.UTC)
	swap(t, &panelNow, func() time.Time { return at })
	eq(t, r.totalTime(), "3h15m", "计算时刻")
	first := drawn(p, 120, 40)
	at = at.Add(59 * time.Second)
	eq(t, drawn(p, 120, 40), first, "同一分钟内容不变")
	at = at.Add(4 * time.Minute)
	eq(t, r.totalTime(), "3h19m", "在走")
	has(t, detailOf(t, p, 120, 40), "44m", "进行中的轮次")
	r.disk.open = false
	eq(t, r.totalTime(), "3h15m", "停表")
}

func TestPanelDetailKeys(t *testing.T) {
	p, r, _ := detailPanel(t)
	p.rows[r.key].accept = &panelAccept{at: panelNow(), indexed: true}
	kept := r.accept
	p.key("right")
	eq(t, p.sel.member, "O1", "进到第一个成员")
	screen := drawn(p, 120, 40)
	for _, want := range []string{"回车 去这个成员", "← 返回", "b1  rex · 验收项"} {
		has(t, screen, want, "成员里")
	}
	p.search = "relay"
	p.key("t")
	eq(t, p.sel.member, "", "全部轮次与成员互斥")
	for _, want := range []string{"搜索", "全部轮次"} {
		// 连发的 Esc 会被忽略，两下之间要隔开。
		at := panelNow().Add(time.Second)
		panelNow = func() time.Time { return at }
		p.key("esc")
		got := map[string]bool{"搜索": p.search == "" && p.allRounds, "全部轮次": !p.allRounds}[want]
		eq(t, got, true, "Esc 逐级："+want)
	}
	p.key("right")
	at := panelNow().Add(time.Second)
	panelNow = func() time.Time { return at }
	p.key("esc")
	eq(t, p.sel.member, "", "Esc 退出成员")
	p.key("right")
	p.key("left")
	p.key("right")
	eq(t, r.accept == kept, true, "一分钟内反复进出不重算")
	// 光标离开后结果留着。
	p.key("left")
	p.key("down")
	drawn(p, 120, 40)
	eq(t, r.accept == kept, true, "离开后缓存还在")
}

func TestPanelDetailColorsAndFooter(t *testing.T) {
	p, _, _ := detailPanel(t)
	p.noColor = false
	screen := drawn(p, 120, 40)
	for code, what := range map[string]string{"\x1b[38;5;211m█": "你的一段", "\x1b[38;5;73m█": "组内一段", "\x1b[38;5;114m● ": "进行中"} {
		has(t, screen, code, what)
	}
	p.noColor, p.dir, p.hostKind, p.today = true, "x", "rex", UsageAmount{Tokens: &tokenUsage{}, CostUSD: new(float64)}
	has(t, drawn(p, 120, 40), "今天 0 · $0.00", "没用过写 0")
	p.today.LowerBound = true
	has(t, drawn(p, 120, 40), "今天 — · —", "下限是 0 等于没读到")
	footer := func(cols int) string {
		lines := p.render(cols, 40)
		return lines[len(lines)-1]
	}
	has(t, footer(120), "再按打开面板的快捷键 返回刚才的会话", "放得下")
	eq(t, strings.Contains(drawn(p, 60, 40), "返回刚才"), false, "放不下省略")
}

// 窄屏合计折成两行时，最后一行轮次不能被挤掉。
func TestPanelDetailNarrowKeepsAllRows(t *testing.T) {
	p, _, u := detailPanel(t)
	for i := range 3 {
		u.Timing.Rounds = append(u.Timing.Rounds, RoundStat{N: 4 + i, Title: "追加", To: "W1"})
	}
	screen := detailOf(t, p, 44, 40)
	for _, want := range []string{"≥$17.54", "第6轮", "更早的 2 轮和讨论", "归不到某一轮"} {
		has(t, screen, want, "手机宽度")
	}
}

// 成员多过详情能放下的行数时，选中的那个仍看得见。
func TestPanelDetailManyMembers(t *testing.T) {
	p, r, _ := detailPanel(t)
	for _, key := range []string{"W3", "W4", "W5", "W6"} {
		r.disk.team.Roles[key] = &Role{Name: "b1_" + key, Engine: "cc"}
	}
	r.expanded, p.sel.member = true, r.disk.team.members()[0]
	for _, key := range r.disk.team.members() {
		eq(t, p.sel.member, key, "成员顺序")
		for _, cols := range []int{120, 80} {
			has(t, detailOf(t, p, cols, 40), "› "+key, fmt.Sprint(cols))
		}
		p.key("down")
	}
}

// 引擎标在成员与状态之间，认不出的写法留空；成员单独成表时够 51 格才带，并排时轮次表仍放得下才带。
func TestPanelDetailMemberEngine(t *testing.T) {
	p, r, _ := detailPanel(t)
	for _, c := range []struct{ engine, want string }{
		{"nothing/x", "      "}, {"codex/gpt-x:high", "Codex "}, {"agy/model-x", "agy   "}, {"pi/model-x", "Pi    "},
		{"qoder/model-x", "Qoder "}, {"cc", "Claude"}, {"ccenv/model-x", "Claude"},
	} {
		r.disk.team.Roles["W1"] = &Role{Name: "b1_W1", Engine: c.engine}
		has(t, p.memberLine(r, "W1", 80), "W1  "+c.want+" 工作中 ", c.engine)
	}
	// 后台说明和任务名同列时，按扣过引擎的实际宽度只截一次；51 格扣完放不下两样，只写说明。
	busy := lookPanel(t)
	busy.noColor = true
	boardData(busy)
	b1 := busy.rows[panelKey{"rex", "b1"}]
	b1.member("W1").Background = true
	b1.live.brief.doing["W1"] = briefDoing{title: "改两栏排版并修复卡顿还有别的一长串事情"}
	narrow, wide := plain(busy.memberRowLine(b1, "W1", 51, true)), plain(busy.memberRowLine(b1, "W1", 66, true))
	has(t, narrow, "Claude 后台命令还在跑 ", "窄列")
	eq(t, strings.Count(narrow, "…"), 0, narrow)
	has(t, wide, "… · 后台命令还在跑 ", "说明完整")
	eq(t, strings.Count(wide, "…"), 1, "只截一处："+wide)
	// 整行对齐到费用：列宽、是否带引擎、并排时成员栏多宽一起核对。
	p.sel.member = "W1"
	side, slim := "› W1  Claude 工作中      ≥1    $5.30", "› W1  工作中       ≥1    $5.30"
	table, phone := "› W1  Claude 工作中                     ≥1    $5.30", "› W1  工作中                           ≥1    $5.30"
	for cols, want := range map[int]string{120: side, 100: side, 99: slim, 80: table, 52: table, 51: phone} {
		screen := detailOf(t, p, cols, 40)
		has(t, screen, want, fmt.Sprintf("%d 列：\n%s", cols, screen))
	}
	has(t, detailOf(t, p, 120, 40), "token", "120 列并排时轮次表仍有 token 列")
}

// 任何宽高、是否看全部轮次、是否在成员里，都不崩、不超高。
// 矮窗口（高 1–12）与各分界宽度逐个测，其余抽样。
func TestPanelDetailAllSizes(t *testing.T) {
	p, _, _ := detailPanel(t)
	var widths, heights []int
	for w := 1; w <= 130; w++ {
		near := slices.ContainsFunc([]int{panelMinWidth, panelHintColumns, 60, panelWrapWidth, 96, panelMaxWidth}, func(b int) bool { return w >= b-1 && w <= b+1 })
		if w <= 24 || near || w%9 == 0 || w == 130 {
			widths = append(widths, w)
		}
	}
	for h := 1; h <= 40; h++ {
		if h <= 12 || h%5 == 0 || h == 13 || h == 39 {
			heights = append(heights, h)
		}
	}
	for _, v := range []struct {
		all    bool
		notice int
	}{{false, 0}, {true, 0}, {false, 3}, {true, 3}, {true, 16}, {true, 22}} {
		all := v.all
		p.notice = slices.Repeat([]string{"提示"}, v.notice)
		for _, member := range []string{"", "W1"} {
			for _, w := range widths {
				for _, h := range heights {
					p.allRounds, p.sel.member = all, member
					if n := len(p.render(w, h)); n > h {
						t.Fatalf("all=%v member=%q %dx%d：%d 行", all, member, w, h, n)
					}
				}
			}
		}
	}
}

// 编组有变化时旧的验收项数字留着；不足一分钟只记待重算，到期算一次；离开成员视图不算。
func TestPanelDetailAcceptRecount(t *testing.T) {
	p, r, _ := detailPanel(t)
	p.results = make(chan panelMsg, 4)
	p.a = &app{st: newStore()}
	at := panelNow()
	panelNow = func() time.Time { return at }
	p.key("right")
	p.apply(<-p.results)
	r.accept.ok, r.accept.indexed = 3, true
	old := r.accept
	at = at.Add(30 * time.Second)
	for range 3 {
		p.recount(r.key)
		p.dueAccept()
	}
	eq(t, r.accept == old && old.stale && !old.busy, true, "不足一分钟只记待重算")
	has(t, detailOf(t, p, 120, 40), "齐全 3", "旧数字还在")
	at = at.Add(31 * time.Second)
	p.dueAccept()
	p.recount(r.key)
	p.dueAccept()
	eq(t, r.accept == old && old.busy, true, "到期只起一次")
	has(t, detailOf(t, p, 120, 40), "齐全 3", "重算中不闪读取中")
	p.apply(<-p.results)
	eq(t, len(p.results), 0, "只算了一次")
	eq(t, r.accept.stale, true, "计算期间的变化留到下次")
	p.key("left")
	at = at.Add(2 * time.Minute)
	p.dueAccept()
	eq(t, r.accept.busy, false, "离开成员视图不算")
}

// 全部轮次跟着按 t 时的编组：折叠、编组消失、搜索、进成员时退出。
func TestPanelDetailRoundsBoundToTeam(t *testing.T) {
	t.Run("折叠", func(t *testing.T) {
		p, _, _ := detailPanel(t)
		p.showClosed, p.sel = true, panelSel{key: panelKey{"rex", "closed05"}}
		p.key("t")
		p.key("left")
		drawn(p, 80, 30)
		was := p.sel
		p.key("up")
		eq(t, p.sel != was, true, "列表可见时上下键移动光标")
	})
	t.Run("编组消失", func(t *testing.T) {
		p, r, _ := detailPanel(t)
		p.key("t")
		p.apply(func(p *panel) { delete(p.rows, r.key) })
		eq(t, p.allRounds, false, "回到列表")
	})
	for _, k := range []string{"t", "right"} {
		t.Run("搜索 "+k, func(t *testing.T) {
			p, _, _ := detailPanel(t)
			p.key(k)
			p.key("/")
			p.key("a")
			was := p.sel
			p.key("down")
			eq(t, p.sel.key != was.key, true, "下键换编组")
		})
	}
	t.Run("互斥", func(t *testing.T) {
		p, _, _ := detailPanel(t)
		p.key("right")
		p.key("t")
		has(t, detailOf(t, p, 80, 30), "第1轮", "成员里按 t 看得到轮次")
		p.roundScroll = 2
		p.key("t")
		p.key("t")
		eq(t, p.roundScroll, 0, "再按 t 从头看")
		p.key("right")
		eq(t, p.allRounds, false, "全部轮次里按 → 进成员")
		p.key("left")
		eq(t, p.sel.member, "", "← 清掉成员")
	})
}

// 选中的成员被移出编组时停在第一个成员上。
func TestPanelDetailMemberRemoved(t *testing.T) {
	p, r, _ := detailPanel(t)
	r.expanded, p.sel.member = true, "W2"
	delete(r.disk.team.Roles, "W2")
	p.ensureSelection()
	eq(t, p.sel.member, "O1", "")
}

// 合并行：条数、token、用时有一项读不到就写下限；里面有进行中的就带记号并走表。
func TestPanelDetailOlderLine(t *testing.T) {
	p, r, _ := detailPanel(t)
	_ = p
	one, secs, cost := 1, int64(600), 1.0
	full := RoundStat{N: 1, Seconds: &secs, You: UsageCount{N: &one}, Team: UsageCount{N: &one}, Tokens: &tokenUsage{Input: 10}, CostUSD: &cost}
	lost := RoundStat{N: 2}
	// 不足一分钟写 <1m；下限是 0 写未知记号，不写 ≥0。
	eq(t, durText(59)+" "+durText(60), "<1m 1m", "用时")
	// 下限按原值判零：正数不足显示单位时保留精度，精确值照旧。
	for _, x := range []struct {
		secs      int64
		cost      float64
		low, full string
	}{{0, 0, "— —", "<1m $0.00"}, {59, 0.004, "≥59s ≥$0.004", "<1m $0.00"}, {60, 0.004, "≥1m ≥$0.004", "1m $0.00"}, {60, 0.006, "≥1m ≥$0.006", "1m $0.01"}} {
		part := RoundStat{N: 1, Seconds: &x.secs, CostUSD: &x.cost}
		low, exact := r.olderLine([]RoundStat{part, lost}), r.olderLine([]RoundStat{{N: 1, Seconds: &x.secs, Tokens: full.Tokens, CostUSD: &x.cost}})
		eq(t, low.time+" "+costText(low.amount), x.low, fmt.Sprint("下限 ", x.secs))
		eq(t, exact.time+" "+costText(exact.amount), x.full, fmt.Sprint("精确 ", x.secs))
	}
	none := 0
	eq(t, countText(UsageCount{N: &none, LowerBound: true})+tokensText(UsageAmount{Tokens: &tokenUsage{}, LowerBound: true}), unknownValue+unknownValue, "条数和 token 的 0 下限")
	l := r.olderLine([]RoundStat{full, lost})
	eq(t, countText(l.you)+" "+countText(l.team)+" "+l.time, "≥1 ≥1 ≥10m", "条数与用时")
	eq(t, tokensText(l.amount)+" "+costText(l.amount), "≥10 ≥$1.00", "token 与费用")
	eq(t, l.running, false, "")
	running := full
	running.Running = true
	at := time.Date(2026, 1, 2, 12, 45, 0, 0, time.UTC)
	swap(t, &panelNow, func() time.Time { return at })
	l = r.olderLine([]RoundStat{running, full})
	eq(t, fmt.Sprint(l.running, " ", l.time), "true 50m", "进行中的加上 30 分钟")
}

// 结清后停在台账最后一行的时刻；只有进行中的数值走表。
func TestPanelDetailStopKeepsTime(t *testing.T) {
	_, r, u := detailPanel(t)
	at := time.Date(2026, 1, 2, 12, 45, 0, 0, time.UTC)
	swap(t, &panelNow, func() time.Time { return at })
	eq(t, r.totalTime(), "3h45m", "在走")
	r.disk.open, r.disk.at = false, at
	at = at.Add(time.Hour)
	eq(t, r.totalTime(), "3h45m", "不倒退")
	r.disk.open = true
	u.Timing.Running = false
	eq(t, r.totalTime(), "3h15m", "做完的不走表")
}

func TestPanelDetailStates(t *testing.T) {
	p, r, u := detailPanel(t)
	r.usage = nil
	has(t, detailOf(t, p, 120, 40), "读取中…", "首次读到前")
	p.usageFails = 1
	has(t, detailOf(t, p, 120, 40), "读不到用量", "读取失败")
	p.usageFails = 0
	r.disk.task = ""
	has(t, detailOf(t, p, 120, 40), "还没有任务", "没有任务")
	r.disk.task, r.usage = "op", u
	u.Timing, u.Reason, u.Tokens = nil, "team_invalid", nil
	has(t, detailOf(t, p, 120, 40), "读不到用量", "编组读不出")
	u.Reason = ""
	has(t, detailOf(t, p, 120, 40), "还没有每轮数据", "确实没有")
	r.disk.team, r.disk.err = nil, "bad json"
	screen := detailOf(t, p, 120, 40)
	has(t, screen, "状态文件读不出", "")
	has(t, screen, "bad json", "")
}

func TestPanelDetailPhoneHintAndEscapes(t *testing.T) {
	p, _, u := detailPanel(t)
	u.Timing.Rounds[0].To = "W1\x1b]0;x\x07"
	eq(t, strings.Contains(drawn(p, 120, 40), "\x1b"), false, "执行者里的控制序列去掉")
	p.key("t")
	lines := p.render(44, 30)
	has(t, lines[len(lines)-1], "t 列表  ↑↓ 滚动", "手机宽度下的返回提示")
}

// 送达结果未知的请求算进行中。
func TestAwaitsReplyUnknownDelivery(t *testing.T) {
	row := func(delivery string) []message {
		return []message{{Req: "a/O1-001", From: "O1", To: "W1", Delivery: delivery, Fields: map[string]string{"reply": "async"}}}
	}
	eq(t, (&app{}).awaitsReply(nil, row("UNKNOWN")), true, "结果未知")
	eq(t, (&app{}).awaitsReply(nil, row("NOT_SENT")), false, "没送到")
	resume := row("SENT")[0]
	resume.Req, resume.Fields = "a/O1-002", map[string]string{"reply": "async", "resumes": "a/O1-001"}
	eq(t, (&app{}).awaitsReply(nil, []message{resume}), false, "恢复指令不单独等回报")
}

// 全部轮次下详情不足 8 行只画一行合计。
func TestPanelDetailShortRounds(t *testing.T) {
	p, _, _ := detailPanel(t)
	p.key("t")
	for height, table := range map[int]bool{7: false, 8: true} {
		body := strings.Join(p.detail(100, height), "\n")
		eq(t, strings.Contains(body, "内容"), table, fmt.Sprintf("高 %d：%s", height, body))
		has(t, body, "3 轮", "合计在")
	}
}
