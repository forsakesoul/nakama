package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
)

// drain 应用已经到达的结果，直到短时间内没有新的。
func (p *panel) drain(t *testing.T) {
	t.Helper()
	for {
		select {
		case msg := <-p.results:
			p.apply(msg)
		case <-time.After(2 * time.Second):
			return
		}
	}
}

func newResult() *panelLive { return &panelLive{err: "new-result"} }

func TestPanelRefreshDoesNotDisturb(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	k := p.sel.key
	old := p.rows[k].live
	for name, mode := range map[string]panelMode{"确认": modeConfirm, "改名": modeRename, "搜索": modeSearch, "菜单": modeClient} {
		t.Run(name, func(t *testing.T) {
			r := p.rows[k]
			r.live, p.mode = old, mode
			p.apply(p.collected(panelJob{row: r, key: k, gen: r.gen}, newResult(), true))
			eq(t, r.live == old, true, "冻结期间不应用")
			eq(t, p.mode, mode, "模式不变")
			p.mode = modeList
			p.flush()
			eq(t, r.live.err, "new-result", "结束后应用")
		})
	}
}

func TestPanelRefreshStaleResults(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	k := p.sel.key
	gone := p.rows[k]
	job := panelJob{row: gone, key: k, gen: gone.gen}
	delete(p.rows, k)
	p.reload()
	eq(t, p.rows[k] != gone && p.rows[k].gen != job.gen, true, "重建的行代号不同")
	p.rows[k].inflight = true
	defer func() { p.rows[k].inflight = false }() // 手工设的采集没有结果可等，收尾不用等它
	p.apply(p.collected(job, newResult(), true))
	eq(t, p.rows[k].live == nil && p.rows[k].inflight, true, "旧结果不覆盖新行，也不结束新行的采集")
}

func TestPanelRefreshNoPileUp(t *testing.T) {
	swap(t, &panelDeadline, 20*time.Millisecond)
	release := make(chan struct{})
	swapPanelHost(t, func(string, io.Writer) runtime.Host { return stuckHost{release: release} })
	panelTeams(t, 1)
	p := newPanel(&app{stdout: &syncBuf{}, stderr: &syncBuf{}, st: newStore()})
	releaseOnCleanup(t, p, release)
	p.reload()
	keys := p.sortedKeys()
	p.queue(keys...)
	p.apply(p.runJob(<-p.jobs))
	r := p.rows[keys[0]]
	eq(t, r.live.err, "读取实时状态超时", "超时可见")
	p.queue(keys...)
	p.queue(keys...)
	eq(t, len(p.jobs), 0, "上一次还没返回时不再发起")
	eq(t, r.inflight && r.again, true, "记下要补一次")
}

func TestPanelRefreshFindsChanges(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	k := p.sel.key
	session := p.rows[k].disk.team.role("W1").Identity.Session
	writeTranscript(t, session)
	p.probe()
	p.rows[k].want = false
	p.probe()
	eq(t, p.rows[k].want || len(p.rows[k].touched) > 0, false, "没变化不查")
	path, _, err := transcriptStat(p.rows[k].disk.team.role("W1").Identity.Kind, session)
	if err != nil {
		t.Fatal(err)
	}
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString("{}\n")
	f.Close()
	p.probe()
	eq(t, p.rows[k].touched["W1"] && !p.rows[k].want, true, "记录文件变化只问这个成员")

	// 新增的编组也要发现。
	copyTeam(t, k, "zz_new")
	p.probe()
	r := p.rows[panelKey{"rex", "zz_new"}]
	eq(t, r != nil, true, "新编组")
	p.inquire(panelNow(), false)
	eq(t, r.inflight, true, "新编组排进采集")
}

func TestPanelDisconnectAndRecover(t *testing.T) {
	now := time.Now()
	swap(t, &panelNow, func() time.Time { return now })
	_, _, p, _ := panelRexEnv(t)
	p.auto, p.hostKind = true, "rex"
	p.applyHosts(map[string]panelHostView{"rex": {ok: true}}, now)
	p.updated = panelNow()
	has(t, p.screen(120), "刚刚更新", "连着")
	k := p.sel.key
	good := p.rows[k].live
	p.applyHosts(map[string]panelHostView{"rex": {}}, now)
	now = now.Add(7 * time.Second)
	has(t, p.screen(120), "Rex 断开，7 秒前的状态", "断开")
	r := p.rows[k]
	p.apply(p.collected(panelJob{row: r, key: k, gen: r.gen}, newResult(), true))
	eq(t, r.live == good, true, "断开时保留旧内容")
	p.applyHosts(map[string]panelHostView{"rex": {ok: true}}, now)
	has(t, p.screen(120), "刚刚更新", "恢复")
}

func TestPanelCache(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	k := p.sel.key
	group, text := p.rows[k].classify()
	p.saveCache()
	next := func() *panel {
		q := newPanel(&app{stdout: &syncBuf{}, stderr: &syncBuf{}, st: newStore()})
		q.reload()
		q.loadCache()
		return q
	}
	q := next()
	g, s := q.rows[k].classify()
	eq(t, g == group && s == text, true, "先画上次结果")
	has(t, q.screen(120), "上次结果", "标明是旧的")
	eq(t, q.rows[k].live == nil, true, "缓存不当作实时状态")
	eq(t, q.rows[k].allGone(), false, "不据缓存做决定")
	for _, bad := range []string{"{", `{"version":99,"rows":{}}`} {
		writeFile(t, p.cachePath(), []byte(bad))
		g, _ := next().rows[k].classify()
		eq(t, g, groupLoading, "损坏或版本不符忽略")
	}
}

func TestPanelJumpKeepsPanel(t *testing.T) {
	_, f, p, _ := panelRexEnv(t)
	p.press(t, "right")
	p.search = "proj"
	sel := p.sel
	p.press(t, "enter")
	eq(t, p.jumps, 1, p.noticeText()+f.log())
	eq(t, p.quit, false, "面板留着")
	eq(t, p.sel == sel && p.search == "proj" && p.rows[sel.key].expanded, true, "光标、搜索、展开都在")

	clock := fakeClock(t)
	esc := func() { *clock = clock.Add(time.Second); p.press(t, "esc") }
	esc()
	eq(t, p.search == "" && p.rows[sel.key].expanded, true, "先清搜索")
	esc()
	eq(t, p.rows[sel.key].expanded, false, "再收展开")
	p.say("x")
	esc()
	eq(t, p.noticeText(), "", "再清提示")
	eq(t, p.quit, false, "逐级取消不退出")
}

func TestPanelManageSource(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	called := ""
	swap(t, &panelPick, func(*app, []string) error {
		called = os.Getenv("NAKAMA_ANCHOR_PANE") + "|" + os.Getenv("NAKAMA_ANCHOR_CWD")
		return nil
	})
	p.dir, p.own = residentDir(t.TempDir()), "B0"
	pane := memberPane(t, p, "O1")
	for name, s := range map[string]residentSource{
		"没有来源":    {},
		"面板自己":    {Pane: "B0", At: 1},
		"pane 已关": {Pane: "nope", At: 1},
		"目录变了":    {Pane: pane, CWD: "/elsewhere", At: 1},
	} {
		p.dir.write("source.json", s)
		p.press(t, "m")
		eq(t, called, "", name+"："+p.noticeText())
		has(t, p.noticeText(), "来源", name)
	}
	p.dir.write("source.json", residentSource{Pane: pane, At: 1})
	p.press(t, "m")
	eq(t, called, "", "目录还没读到")
	has(t, p.noticeText(), "稍等再按 m", "说明原因")
	for p.sourceCWD[1] == "" {
		select {
		case fn := <-p.results:
			fn(p)
		case <-time.After(10 * time.Second):
			t.Fatal("目录没有补上")
		}
	}
	p.press(t, "m")
	has(t, called, pane+"|", "用来源 pane 作锚点："+p.noticeText())
	eq(t, os.Getenv("NAKAMA_ANCHOR_PANE"), "", "环境已还原")
}

// 旧任务补投消息不能把当前任务切走。
func TestPanelCurrentTaskByFirstRow(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	team := p.rows[p.sel.key].disk.team
	write := func(task, lines string, mod time.Time) {
		path := filepath.Join(team.TaskDir, task, ledgerName)
		os.MkdirAll(filepath.Dir(path), 0o700)
		writeFile(t, path, []byte(lines))
		os.Chtimes(path, mod, mod)
	}
	row := func(at, title string) string {
		return `{"req":"` + title + `","at":"` + at + `","from":"O1","to":"W1","title":"` + title + `"}` + "\n"
	}
	write("old", row("2026-01-01T00:00:00Z", "旧任务")+row("2026-03-01T00:00:00Z", "补投"), time.Now().Add(time.Hour))
	write("new", row("2026-02-01T00:00:00Z", "新任务"), time.Now())
	p.reload()
	d := p.rows[p.sel.key].disk
	eq(t, d.task+" "+d.title, "new 新任务", "标题与编号同一个任务")
}

func TestPanelUsage(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	k := p.sel.key
	num := func(n int) UsageCount { return UsageCount{N: &n} }
	amount := func(tokens int64, cost float64, low bool) UsageAmount {
		return UsageAmount{Tokens: &tokenUsage{Input: tokens}, CostUSD: &cost, LowerBound: low}
	}
	var asked []UsageInput
	swap(t, &panelSnapshot, func(_ *usageReader, _ context.Context, in []UsageInput, _ time.Time) (UsageSnapshot, error) {
		asked = in
		return UsageSnapshot{Today: amount(138_200_000, 61.4, false), Teams: []TeamUsage{{
			Input: in[0], Handoffs: num(3), Talks: UsageCount{}, UsageAmount: amount(29_800_000, 12.31, true),
			Members: []MemberUsage{{Key: "W1", Talks: num(5), UsageAmount: amount(10_800_000, 2.21, false)}},
		}}}, nil
	})
	p.requestUsage(time.Now(), 0)
	p.apply(<-p.results)
	eq(t, len(asked), 1, "全部编组一起取")
	p.press(t, "right")
	wide := p.screen(120)
	for _, want := range []string{"今天 138.2M · $61.40", "费用", "3 轮", "≥29.8M token", "≥$12.31", "你发给它", "$2.21", "—"} {
		has(t, wide, want, "120 列")
	}
	eq(t, strings.Contains(wide, "B2"), false, "不显示 block 编号："+wide)
	mid := p.screen(80)
	has(t, mid, "≥$12.31", "80 列保留费用")
	has(t, mid, "≥29.8M token", "80 列的 token 在详情里")
	narrow := p.screen(44)
	has(t, narrow, "≥$12.31", "44 列留费用")
	for cols := 40; cols <= 130; cols++ {
		p.noColor = true
		for _, l := range p.render(cols, 30) {
			if textWidth(l) > min(cols-1, panelMaxWidth) {
				t.Fatalf("%d 列超宽：%q", cols, l)
			}
		}
	}
	// 换了任务后旧数字不再显示。
	p.rows[k].disk.task = "another"
	eq(t, strings.Contains(p.screen(120), "≥$12.31"), false, "旧任务的数字")
}

func TestPanelSessionNameAndHints(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	r := p.rows[p.sel.key]
	r.disk.title = ""
	p.sessions = map[string]string{r.disk.team.Anchor.PaneID: "支付排查"}
	has(t, p.screen(120), "会话：支付排查", "没有任务时显示会话名")
	p.sessions = nil
	has(t, p.screen(120), "还没有任务", "读不到保持原文案")
	eq(t, strings.Contains(p.screen(120), "r 恢复"), false, "没有收起或待接回的成员不列 r")
}

func TestPanelRebindInterruptedWhileWaiting(t *testing.T) {
	_, f, p, out := rebindEnv(t)
	answer(p, "y\n")
	swap(t, &panelWaitReturn, func(_ *panel, c *app) { c.stop.Store(true) })
	p.press(t, "enter")
	eq(t, p.jumps, 0, "不跳转："+p.noticeText()+out.String())
	has(t, p.noticeText(), "中断", "说明")
	eq(t, strings.Contains(f.log(), "focus "), false, f.log())
}

// 打开时首次用量计算等首批采集回来再开始。
func TestPanelUsageWaitsForFirstReads(t *testing.T) {
	c := newCostEnv(t)
	p := c.p
	p.start()
	eq(t, p.usageBusy || !p.usageAt.IsZero(), false, "采集中不算用量")
	p.tick(*c.clock)
	eq(t, p.usageBusy || !p.usageAt.IsZero(), false, "节拍也不提前算")
	c.quiesce(t)
	eq(t, !p.usageHeld && !p.usageAt.IsZero(), true, "采完就算")
}

// 超过期限仍没返回的查询不拖住首次用量。
func TestPanelUsageNotHeldByHungRead(t *testing.T) {
	c := newCostEnv(t)
	p := c.p
	k := p.sortedKeys()[0]
	r := p.rows[k]
	p.usageHeld, r.inflight = true, true
	defer func() { r.inflight = false }() // 同上
	p.releaseUsage()
	eq(t, p.usageHeld, true, "还在采就等")
	p.apply(p.collected(panelJob{key: k, gen: r.gen, row: r}, nil, false))
	eq(t, p.usageHeld, false, "超期就不再等")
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
