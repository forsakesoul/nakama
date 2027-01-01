package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

const testBeat = 3 * time.Second // 与 rex 包里的心跳时限一致

const joinedLine = `{"type":"client_joined","payload":{}}`

type feedEnv struct {
	*costEnv
	feed *rex.Feed
	key  panelKey
	pane string
	pid  int
}

// newFeedEnv 是订阅已生效、基线已建好的面板。
func newFeedEnv(t *testing.T) *feedEnv {
	t.Helper()
	c := newCostEnv(t)
	p := c.p
	p.feed = rex.NewFeed()
	p.feed.After = c.after
	p.feed.SetUp(true)
	p.feed.Push([]byte(joinedLine))
	p.watchFeed()
	p.load()
	c.settle(t)
	p.takeStats()
	e := &feedEnv{costEnv: c, feed: p.feed, key: p.sel.key}
	e.pane = string(p.rows[e.key].disk.team.role("W1").Pane)
	rec, ok := rex.Effective(p.rows[e.key].live.records["W1"])
	if !ok || rec.PID == 0 {
		t.Fatalf("前置：W1 应有带 pid 的基线记录，得 %+v", p.rows[e.key].live.records["W1"])
	}
	e.pid = rec.PID
	return e
}

func statusLine(t *testing.T, pane, id, state string, pid int) []byte {
	t.Helper()
	name, payload := "program_status_changed", map[string]any{"id": id, "record": map[string]any{"state": state, "app": "claude-code", "owner": map[string]any{"pid": pid}}}
	if state == "" {
		name, payload = "program_status_removed", map[string]any{"id": id}
	}
	b, err := json.Marshal(map[string]any{"type": "session_event", "payload": map[string]any{"session_id": "s", "event": map[string]any{
		"type": "block_event", "payload": map[string]any{"block_id": pane, "name": name, "payload": payload}}}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// set 改假宿主上的状态；emit 只发事件。
func (e *feedEnv) set(state string, pid int) {
	e.f.blocks(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == e.pane && b.Prog != nil {
				b.Prog.State, b.Prog.OwnerPID = state, pid
			}
		}
	})
}

func (e *feedEnv) emit(t *testing.T, id, state string, pid int) {
	t.Helper()
	e.feed.Push(statusLine(t, e.pane, id, state, pid))
	e.p.drainFeed()
}

func (e *feedEnv) member() memberView { return *e.p.rows[e.key].member("W1") }

func TestPanelEventsUpdateWithoutHostCalls(t *testing.T) {
	e := newFeedEnv(t)
	for _, state := range []string{"working", "done", "working", "idle"} {
		e.set(state, e.pid)
		e.emit(t, "", state, e.pid)
		eq(t, e.member().Status, state, "事件直接改显示")
	}
	e.quiesce(t)
	eq(t, e.total(), 0, "普通变化不问宿主")
}

func TestPanelEventsKeepLatest(t *testing.T) {
	e := newFeedEnv(t)
	e.feed.Push(statusLine(t, e.pane, "", "idle", e.pid))
	e.feed.Push(statusLine(t, e.pane, "", "working", e.pid))
	e.p.drainFeed()
	eq(t, e.member().Status, "working", "同一记录只留最新")
}

func TestPanelEventsFrozen(t *testing.T) {
	e := newFeedEnv(t)
	before := e.member().Status
	e.p.mode = modeConfirm
	e.emit(t, "", "working", e.pid)
	eq(t, e.member().Status, before, "冻结时不改画面")
	e.p.mode = modeList
	e.p.flush()
	eq(t, e.member().Status, "working", "解除后应用")
}

// 换了进程可能换了会话：先写待核对，只复查这一个成员。
func TestPanelEventsNewProcessRechecks(t *testing.T) {
	e := newFeedEnv(t)
	e.set("working", e.pid+1)
	e.emit(t, "", "working", e.pid+1)
	m := e.member()
	eq(t, m.unproven, true, "待核对")
	e.quiesce(t)
	m = e.member()
	eq(t, m.unproven, false, "复查完")
	eq(t, e.calls["session.list"], 0, "只定位这一个 pane")
	eq(t, e.calls["program_status"] <= 1, true, "只问一个成员")
}

// 记录清除不等于空闲，也不等于关闭。
func TestPanelEventsRemovedRechecks(t *testing.T) {
	e := newFeedEnv(t)
	e.f.blocks(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == e.pane {
				b.Prog = nil
			}
		}
	})
	e.emit(t, "", "", 0)
	eq(t, e.member().unproven, true, "复查前待核对")
	e.quiesce(t)
	m := e.member()
	eq(t, m.Status == "idle" || m.gone(), false, "既不是空闲也不是已关闭："+m.Status)
}

// 子记录 blocked（启动授权）整体按 blocked，并读屏确认。
func TestPanelEventsChildBlockedReadsScreen(t *testing.T) {
	e := newFeedEnv(t)
	e.emit(t, "startup/trust", "blocked", e.pid)
	eq(t, e.member().Status, "blocked", "任一记录 blocked")
	eq(t, e.member().awaiting, false, "读屏确认之前不算等授权")
	e.quiesce(t)
	eq(t, e.calls["capture"] >= 1, true, "读过屏")
}

// 快照读取期间来过事件：快照生效后只复查那个成员。
func TestPanelEventsDuringSnapshot(t *testing.T) {
	e := newFeedEnv(t)
	p := e.p
	r := p.rows[e.key]
	old := p.refresh(e.key, nil)
	e.set("working", e.pid)
	e.feed.Push(statusLine(t, e.pane, "", "working", e.pid))
	r.inflight = true
	p.drainFeed()
	p.apply(p.collected(panelJob{row: r, key: e.key, gen: r.gen}, old, true))
	eq(t, r.checking["W1"], true, "旧快照盖过了事件，须复查")
	e.quiesce(t)
	eq(t, e.member().Status, "working", "以新的为准")
}

// 断线期间的事件收不到：重连后对账。
func TestPanelEventsReconnectReconciles(t *testing.T) {
	e := newFeedEnv(t)
	e.feed.SetUp(false)
	e.p.drainFeed()
	eq(t, e.p.feedUp, false, "断开")
	e.set("working", e.pid)
	e.feed.SetUp(true)
	e.p.drainFeed()
	e.quiesce(t)
	eq(t, e.member().Status, "working", "对账发现变化")
}

// 断开期间退回定时查询，间隔不低于一分钟。
func TestPanelFeedDownPollsSlowly(t *testing.T) {
	e := newFeedEnv(t)
	e.feed.SetUp(false)
	e.p.drainFeed()
	e.working("W1")
	e.p.rows[e.key].live.view.Members[1].Status = "working"
	clear(e.calls)
	e.run(t, 5*time.Minute, nil)
	n := e.calls["program_status"]
	eq(t, n > 0 && n <= 6, true, "5 分钟问 1 到 5 次")
}

// 订阅有效、成员状态一直在变的 10 分钟：宿主调用在上限内。
func TestPanelFeedBudget(t *testing.T) {
	e := newFeedEnv(t)
	writing := func() {
		writeTranscript(t, e.p.rows[e.key].disk.team.role("W1").Identity.Session)
	}
	i := 0
	e.run(t, 10*time.Minute, func() {
		writing()
		i++
		state := []string{"working", "done"}[i%2]
		e.set(state, e.pid)
		e.feed.Push(statusLine(t, e.pane, "", state, e.pid))
	})
	t.Log(e.calls)
	eq(t, e.total() <= 20, true, "10 分钟宿主调用")
	stats := e.p.takeStats()
	eq(t, regexp.MustCompile(`full_\w+=[1-9]`).MatchString(stats), false, "没有整组采集："+stats)
}

// screenHost 只回答读屏。
type screenHost struct {
	runtime.Host
	text string
	ok   bool
}

func (h screenHost) Screen(string, bool) (string, bool) { return h.text, h.ok }

// 只有读到对话框，或认不出对话框的引擎读屏后看不到输入框，才算在等人。
func TestApprovalScreenOnlyConfirmed(t *testing.T) {
	composer := "────────\r\n❯\u00a0\r\n────────\r\n"
	for name, c := range map[string]struct {
		kind, status, screen string
		ok, awaiting, maybe  bool
	}{
		"对话框":         {"claude", "blocked", claudePerm, true, true, false},
		"正常输入框":       {"claude", "blocked", composer, true, false, false},
		"claude 认不出":  {"claude", "blocked", "别的画面", true, false, false},
		"读屏失败":        {"codex", "blocked", "", false, false, false},
		"认不出的引擎":      {"codex", "blocked", "Approve? y/n", true, false, true},
		"认不出的引擎已离开阻塞": {"codex", "working", "Approve? y/n", true, false, false},
		"离开阻塞后的旧对话框":  {"claude", "working", claudePerm, true, false, false},
		"没列出的引擎":      {"cursor", "blocked", "Approve? y/n", true, false, false},
	} {
		a := &app{rt: screenHost{text: c.screen, ok: c.ok}}
		awaiting, maybe := a.approvalScreen(Ident{Kind: c.kind, PaneID: "B1"}, c.status)
		eq(t, fmt.Sprint(awaiting, maybe), fmt.Sprint(c.awaiting, c.maybe), name)
	}
}

// 假宿主上 W1 的屏幕换成 text。
func (e *feedEnv) screen(t *testing.T, text string) {
	t.Setenv("NAKAMA_FAKE_REX_SCREEN", e.pane)
	t.Setenv("NAKAMA_FAKE_REX_SCREEN_TEXT", text)
}

func (e *feedEnv) needsYou() bool {
	g, _ := e.p.rows[e.key].classify()
	return g == groupNeedYou
}

// blocked 只在读屏确认后进“需要你”；期间审批记录变了要复读；离开后清掉。
func TestPanelNeedsYouAfterScreen(t *testing.T) {
	e := newFeedEnv(t)
	e.screen(t, "────────\r\n❯\u00a0\r\n────────\r\n")
	e.set("blocked", e.pid)
	e.emit(t, "", "blocked", e.pid)
	eq(t, e.needsYou(), false, "读屏之前")
	e.quiesce(t)
	eq(t, e.needsYou(), false, "看到输入框")

	e.screen(t, claudePerm)
	e.emit(t, "startup/trust", "blocked", e.pid)
	e.quiesce(t)
	eq(t, e.needsYou(), true, "记录变了复读到对话框")

	e.set("working", e.pid)
	e.screen(t, "")
	e.emit(t, "startup/trust", "", 0)
	e.emit(t, "", "working", e.pid)
	e.quiesce(t)
	eq(t, e.needsYou(), false, "离开 blocked")
}

// 读取期间来过事件的成员不装旧值。
func TestPanelSnapshotDoesNotOverwriteNewer(t *testing.T) {
	e := newFeedEnv(t)
	p, r := e.p, e.p.rows[e.key]
	e.set("working", e.pid)
	e.emit(t, "", "working", e.pid)
	e.quiesce(t)
	old := p.refresh(e.key, nil)
	e.set("done", e.pid)
	e.emit(t, "", "done", e.pid)
	p.apply(p.collected(panelJob{row: r, key: e.key, gen: r.gen}, old, true))
	eq(t, e.member().Status, "done", "旧快照不覆盖")
}

// 单个复查发起后成员又来了事件：那份结果不用，重新查。
func TestPanelRecheckVersion(t *testing.T) {
	e := newFeedEnv(t)
	p, r := e.p, e.p.rows[e.key]
	p.recheckMember(r, "W1")
	first := <-p.results
	r.bump("W1")
	p.apply(first)
	eq(t, len(r.checking), 1, "版本变了重新查")
	e.quiesce(t)
}

// 换 pane 后立即关注新的，旧结果作废。
func TestPanelRosterChangeRewatches(t *testing.T) {
	e := newFeedEnv(t)
	team := mustLoadRex(t, e.key.id)
	team.role("W1").Pane = "Bnewpane"
	team.role("W1").Identity.PaneID = "Bnewpane"
	if x := team.role("W1").LaunchIdentity; x != nil {
		x.PaneID = "Bnewpane"
	}
	if err := e.p.a.st.sub("rex").save(team); err != nil {
		t.Fatal(err)
	}
	e.p.probe()
	eq(t, e.p.rows[e.key].disk.err, "", "状态文件读得出")
	eq(t, e.member().unproven, true, "旧 pane 的结果作废")
	seq := e.feed.Seq()
	e.feed.Push(statusLine(t, "Bnewpane", "", "working", e.pid))
	eq(t, e.feed.TouchedSince("Bnewpane", seq), true, "新 pane 已关注")
	e.quiesce(t)
}

// 重连后重读屏幕；同时最多重建 2 组。
func TestPanelReconnectRebuildsBaseline(t *testing.T) {
	e := newFeedEnv(t)
	p := e.p
	e.set("blocked", e.pid)
	e.screen(t, "────────\r\n❯\u00a0\r\n────────\r\n")
	e.emit(t, "", "blocked", e.pid)
	e.quiesce(t)
	e.feed.SetUp(false)
	p.drainFeed()
	// 断流期间从空输入框换成审批：状态没变，只有重读屏幕能发现。
	e.screen(t, claudePerm)
	e.feed.SetUp(true)
	p.drainFeed()
	e.quiesce(t)
	eq(t, e.needsYou(), true, "重连后复读到对话框")

	for i := range 4 {
		copyTeam(t, e.key, siblingID(e.key.id, i+1))
	}
	p.reload()
	p.load()
	p.markBaseline(0)
	p.baselines()
	busy := 0
	for _, r := range p.rows {
		if r.baselining {
			busy++
		}
	}
	eq(t, busy, panelBaselines, "同时重建的组数")
	e.quiesce(t)
	for k, r := range p.rows {
		eq(t, r.baseline || r.baselining, false, k.id+" 全部重建完")
	}
}

// 同一组一秒内的连续事件只重算一次，过了间隔再补一次。
func TestPanelLocalCoalesced(t *testing.T) {
	e := newFeedEnv(t)
	p := e.p
	p.takeStats()
	for i := range 10 {
		state := []string{"working", "done"}[i%2]
		e.set(state, e.pid)
		e.emit(t, "", state, e.pid)
	}
	eq(t, p.stats["local"] <= 1, true, "限频")
	*e.clock = e.clock.Add(panelLocalGap)
	e.quiesce(t)
	eq(t, p.stats["local"] >= 1 && p.stats["local"] <= 3, true, "补一次")
}

// 事件流为空时，对方编组的记录变化也要让本组重算。
func TestPanelCrossRecordRefreshesWithoutFeed(t *testing.T) {
	c := newCostEnv(t)
	p, k := c.p, c.p.sel.key
	other := siblingID(k.id, 1)
	copyTeam(t, k, other)
	p.reload()
	p.load()
	r := p.rows[k]
	session := mustLoadRex(t, other).role("O1").Identity.Session
	writeTranscript(t, session)
	item := attentionItem{Kind: "undelivered", Member: strPtr(crossKey(other, "O1")), unsure: true}
	watch := func() {
		live := *r.live
		live.attention = []attentionItem{item}
		r.live = &live
		p.probe()
	}
	watch()
	path, _, err := transcriptStat("claude", session)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("{}\n")
	f.Close()
	p.takeStats()
	watch()
	eq(t, r.relocal, true, "记下要重算")
	p.inquire(panelNow(), false)
	c.quiesce(t)
	eq(t, p.stats["local"] > 0, true, "真的刷新")
}

// manyTeams 把面板扩到 n 组，各组 pane 互不相同。
func (c *costEnv) manyTeams(t *testing.T, n int) {
	t.Helper()
	p, k := c.p, c.p.sel.key
	team := p.rows[k].disk.team
	panes := recordedPanes(team)
	for i := 1; i < n; i++ {
		id := siblingID(k.id, i)
		copyTeam(t, k, id)
		path := p.a.st.sub("rex").file(id)
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		suffix := "n" + strconv.Itoa(i)
		for _, pane := range panes {
			b = bytes.ReplaceAll(b, []byte(`"`+pane+`"`), []byte(`"`+pane+suffix+`"`))
		}
		writeFile(t, path, b)
		c.f.blocks(func(st *fakeRexState) {
			for _, x := range st.Blocks {
				if slices.Contains(panes, x.ID) {
					dup := *x
					dup.ID += suffix
					st.Blocks = append(st.Blocks, &dup)
				}
			}
		})
	}
	p.reload()
}

// 11 组订阅有效的稳态 10 分钟，跨一次 15 分钟对账，含审批复查和布局变化：全部宿主命令不超过 60 次。
// 订阅进程按一次计；假宿主另有 16 个空 session。
func TestPanelElevenTeamsBudget(t *testing.T) {
	elevenTeamsBudget(t, func(t *testing.T, p *panel, pane string) { p.feed.Push(layoutLine(t, "block_created", pane)) }, 1, 60)
}

// 断线重连另计：重连后每组重建一次基线。
func TestPanelElevenTeamsReconnectBudget(t *testing.T) {
	elevenTeamsBudget(t, func(t *testing.T, p *panel, _ string) {
		p.feed.SetUp(false)
		p.drainFeed()
		p.feed.SetUp(true)
		p.feed.Push([]byte(joinedLine))
	}, 3, 200) // 两个订阅进程，加重连那次的自查询
}

func elevenTeamsBudget(t *testing.T, at60 func(*testing.T, *panel, string), extra, limit int) {
	t.Helper()
	c := newCostEnv(t)
	p := c.p
	c.manyTeams(t, 11)
	c.f.hook = func(line string, _ []string) ([]byte, int, bool) {
		if line == "api call session.list" {
			sessions := []map[string]string{{"session_id": fakeRexSession}}
			for i := range 16 {
				sessions = append(sessions, map[string]string{"session_id": "extra" + strconv.Itoa(i)})
			}
			b, _ := json.Marshal(map[string]any{"sessions": sessions})
			return b, 0, true
		}
		if strings.HasPrefix(line, "api call -s extra") {
			return []byte(`{"blocks":[]}`), 0, true
		}
		return nil, 0, false
	}
	p.feed = rex.NewFeed()
	p.feed.After = c.after
	p.feed.SetUp(true)
	p.feed.Push([]byte(joinedLine))
	p.watchFeed()
	p.drainFeed()
	c.settle(t)
	e := &feedEnv{costEnv: c, feed: p.feed, key: p.sel.key}
	e.pane = string(p.rows[e.key].disk.team.role("W1").Pane)
	c.run(t, 8*time.Minute, nil)
	c.reset()
	from := *c.clock
	tick := 0
	c.run(t, 10*time.Minute, func() {
		tick++
		switch tick {
		case 12:
			e.screen(t, claudePerm)
			e.set("blocked", 0)
			p.feed.Push(statusLine(t, e.pane, "", "blocked", 0))
		case 36:
			e.screen(t, "")
			e.set("working", 0)
			p.feed.Push(statusLine(t, e.pane, "", "working", 0))
		case 60:
			at60(t, p, e.pane)
		}
		p.drainFeed()
	})
	t.Log(len(p.rows), c.calls, p.takeStats())
	due := 0
	for _, r := range p.rows {
		if r.reconciledAt.After(from) {
			due++
		}
	}
	eq(t, due >= 6 && due <= 8, true, "10 分钟里对账的组数 "+strconv.Itoa(due))
	n := c.total() + extra
	t.Log("宿主命令", n)
	eq(t, n <= limit, true, "宿主命令 "+strconv.Itoa(n))
}

func layoutLine(t *testing.T, name, pane string) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"type": "session_event", "payload": map[string]any{"session_id": fakeRexSession, "event": map[string]any{
		"type": "block_event", "payload": map[string]any{"block_id": pane, "name": name, "payload": map[string]any{}}}}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// 断线重连期间在途的整组结果，不能把重连后读到的成员改回去。
func TestPanelStaleCollectionAfterReconnect(t *testing.T) {
	e := newFeedEnv(t)
	p, r := e.p, e.p.rows[e.key]
	e.set("working", e.pid)
	e.emit(t, "", "working", e.pid)
	e.quiesce(t)
	j := panelJob{row: r, key: e.key, gen: r.gen, at: p.markRead(r)}
	old := p.refresh(e.key, nil)
	e.feed.SetUp(false)
	p.drainFeed()
	e.set("done", e.pid)
	e.feed.SetUp(true)
	p.drainFeed()
	e.quiesce(t)
	eq(t, e.member().Status, "done", "前置：重连后读到")
	p.apply(p.collected(j, old, true))
	eq(t, e.member().Status, "done", "旧结果不装")
	e.quiesce(t)
}

// 在途结果里已经离册的成员不再装回来。
func TestPanelStaleCollectionDropsRetired(t *testing.T) {
	e := newFeedEnv(t)
	p, r := e.p, e.p.rows[e.key]
	j := panelJob{row: r, key: e.key, gen: r.gen, at: p.markRead(r)}
	old := p.refresh(e.key, nil)
	team := *r.disk.team
	team.Roles = maps.Clone(team.Roles)
	delete(team.Roles, "W1")
	r.disk.team = &team
	p.apply(p.collected(j, old, true))
	eq(t, r.member("W1") == nil, true, "离册的剔除")
	e.quiesce(t)
}

// 冻结期间存下的单成员结果，应用时版本变了就重查。
func TestPanelFrozenRecheckRechecksVersion(t *testing.T) {
	e := newFeedEnv(t)
	p, r := e.p, e.p.rows[e.key]
	e.set("working", e.pid)
	p.recheckMember(r, "W1")
	msg := <-p.results
	p.busy = true
	p.apply(msg)
	r.bump("W1")
	p.busy = false
	p.flush()
	eq(t, r.checking["W1"], true, "重排")
	e.quiesce(t)
}

func TestPanelMemberRecordsBounded(t *testing.T) {
	e := newFeedEnv(t)
	for i := range 600 {
		e.emit(t, "rec"+strconv.Itoa(i), "working", e.pid)
	}
	eq(t, len(e.p.rows[e.key].live.records["W1"]) <= panelRecordsMax, true, "记录有上限")
	e.quiesce(t)
}

// 审批确认后切走：屏幕上还留着旧对话框也立即撤下。
func TestPanelNeedsYouClearsWithStaleDialog(t *testing.T) {
	e := newFeedEnv(t)
	e.screen(t, claudePerm)
	e.set("blocked", e.pid)
	e.emit(t, "", "blocked", e.pid)
	e.quiesce(t)
	eq(t, e.needsYou(), true, "前置：已确认")
	e.set("working", e.pid)
	e.emit(t, "", "working", e.pid)
	eq(t, e.needsYou(), false, "复读之前就撤下")
	e.quiesce(t)
	eq(t, e.needsYou(), false, "旧画面不算")
}

// 认不出对话框的那一种也要定期复读。
func TestPanelRereadsMaybe(t *testing.T) {
	e := newFeedEnv(t)
	p, r := e.p, e.p.rows[e.key]
	p.mutate(r, "W1", func(m *memberView) { m.maybe = true })
	delete(r.checkedAt, "W1")
	p.inquire(panelNow(), false)
	eq(t, r.checking["W1"], true, "复读")
	e.quiesce(t)
}

// 订阅还没生效时不采集；生效后每组采一次；订阅建不起来就照常采。
func TestPanelBaselineWaitsForFeed(t *testing.T) {
	c := newCostEnv(t)
	p := c.p
	c.manyTeams(t, 3)
	p.takeStats()
	p.feed = rex.NewFeed()
	p.watchFeed()
	p.start()
	c.quiesce(t)
	for k, r := range p.rows {
		eq(t, !r.inflight && r.fullAt.IsZero(), true, k.id+" 订阅生效前不采")
	}
	p.feed.SetUp(true)
	p.drainFeed()
	c.quiesce(t)
	c.run(t, 30*time.Second, nil)
	stats := p.takeStats()
	has(t, stats, "full_first=0", "生效后那次就是基线")
	n := 0
	for _, field := range strings.Fields(stats) {
		if k, v, _ := strings.Cut(field, "="); strings.HasPrefix(k, "full_") {
			x, _ := strconv.Atoi(v)
			n += x
		}
	}
	eq(t, n, len(p.rows), "每组一次："+stats)
}

func TestPanelFeedFailureFallsBack(t *testing.T) {
	c := newCostEnv(t)
	p := c.p
	p.feed = rex.NewFeed()
	p.feed.Run(func() (io.Reader, func(), error) { return nil, nil, errors.New("no events") }, func() {})
	defer p.feed.Close()
	select {
	case <-p.feed.Wake():
	case <-time.After(5 * time.Second):
		t.Fatal("失败没有通知")
	}
	p.drainFeed()
	eq(t, p.feedPending(), false, "不再等订阅")
	p.start()
	c.quiesce(t)
	eq(t, p.rows[p.sel.key].live != nil, true, "照常采")
}

// Herdr 的列表至少隔一分钟，切回面板也一样。
func TestPanelHerdrListGap(t *testing.T) {
	c := newCostEnv(t)
	p := c.p
	calls := 0
	swap(t, &panelHost, func(string, io.Writer) runtime.Host { return countingPanes{n: &calls} })
	p.rows = map[panelKey]*panelRow{{"herdr", "x"}: {key: panelKey{"herdr", "x"}}}
	now := panelNow()
	for _, after := range []time.Duration{0, 15 * time.Second, 45 * time.Second, 61 * time.Second} {
		p.checkHosts(now.Add(after), panelReturned, "")
		if p.hostBusy {
			p.apply(<-p.results)
		}
	}
	eq(t, calls, 2, "0 秒与 61 秒各一次")
}

type countingPanes struct {
	runtime.Host
	n *int
}

func (c countingPanes) Panes() ([]string, bool) { *c.n++; return nil, true }

// 没有按键时两次重画至少隔半秒；按键立即重画。
func TestPanelDrawCoalesced(t *testing.T) {
	c := newCostEnv(t)
	p := c.p
	out, err := os.Create(filepath.Join(t.TempDir(), "screen"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	p.term = &panelTerm{in: out, out: out}
	defer func() { p.term = nil }()
	p.dirty = true
	p.draw()
	p.dirty = true
	p.draw()
	eq(t, p.dirty && !p.drawDue.IsZero(), true, "合并到稍后")
	p.urgent = true
	p.draw()
	eq(t, p.dirty, false, "按键立即画")
}

// 丢过事件（订阅没换代）同样让在途的整组结果作废。
func TestPanelStaleCollectionAfterLostEvents(t *testing.T) {
	e := newFeedEnv(t)
	p, r := e.p, e.p.rows[e.key]
	e.set("working", e.pid)
	e.emit(t, "", "working", e.pid)
	e.quiesce(t)
	j := panelJob{row: r, key: e.key, gen: r.gen, at: p.markRead(r)}
	old := p.refresh(e.key, nil)
	e.set("done", e.pid)
	e.feed.Push([]byte(`{"program_status_changed"`))
	p.drainFeed()
	e.quiesce(t)
	eq(t, e.member().Status, "done", "前置：核对后读到")
	p.apply(p.collected(j, old, true))
	eq(t, e.member().Status, "done", "旧结果不装")
	e.quiesce(t)
}

// 同一订阅代次里，先发起后回来的整组结果不能盖掉单成员复查读到的新值；本地重算不占读取序号。
func TestPanelOlderReadDoesNotOverwrite(t *testing.T) {
	e := newFeedEnv(t)
	p, r := e.p, e.p.rows[e.key]
	e.set("working", e.pid)
	e.emit(t, "", "working", e.pid)
	e.quiesce(t)
	j := panelJob{row: r, key: e.key, gen: r.gen, at: p.markRead(r)}
	old := p.refresh(e.key, nil)
	e.set("done", e.pid)
	p.recheckMember(r, "W1")
	e.quiesce(t)
	eq(t, e.member().Status, "done", "前置：复查读到")
	e.reset()
	p.apply(p.collected(j, old, true))
	eq(t, e.member().Status, "done", "旧结果不装")
	e.quiesce(t)
	eq(t, e.calls["program_status"], 0, "更新的已经装上，不重查")

	seq := r.loaded["W1"]
	eq(t, p.requestLocal(r), true, "前置：能本地重算")
	e.quiesce(t)
	eq(t, r.loaded["W1"], seq, "本地重算不推进")
}

func manyRecords(n int) func(string, []string) ([]byte, int, bool) {
	return func(line string, _ []string) ([]byte, int, bool) {
		if !strings.Contains(line, "program_status") {
			return nil, 0, false
		}
		var records []map[string]any
		for i := range n {
			records = append(records, map[string]any{"id": strconv.Itoa(i), "state": "working", "app": "claude-code"})
		}
		b, _ := json.Marshal(map[string]any{"records": records})
		return b, 0, true
	}
}

// 记录上限管所有入口：复查和整组采集装入时都不缓存超限记录；之后的事件合并成至少隔 5 秒的单成员复查。
func TestPanelRecordsOverLimit(t *testing.T) {
	e := newFeedEnv(t)
	p, r := e.p, e.p.rows[e.key]
	e.f.hook = manyRecords(panelRecordsMax + 26)
	p.recheckMember(r, "W1")
	e.quiesce(t)
	eq(t, len(r.live.records["W1"]), 0, "复查不缓存超限记录")
	eq(t, r.overflow["W1"], true, "记下超限")
	eq(t, e.member().Status, "working", "状态按完整记录算")

	r.overflow = nil
	j := panelJob{row: r, key: e.key, gen: r.gen, at: p.markRead(r)}
	p.apply(p.collected(j, p.refresh(e.key, nil), true))
	eq(t, len(r.live.records["W1"]), 0, "整组采集也不缓存")
	eq(t, r.overflow["W1"], true, "整组采集记下超限")
	e.quiesce(t)

	p.setMember(r, "W1", func(m *memberView) { m.awaiting = true })
	e.quiesce(t)
	p.setMember(r, "W1", func(m *memberView) { m.awaiting = true })
	e.reset()
	e.emit(t, "startup/trust", "working", e.pid)
	eq(t, e.member().awaiting, false, "旧的等授权先清")
	for i := range 20 {
		*e.clock = e.clock.Add(time.Second)
		e.emit(t, "rec"+strconv.Itoa(i), "working", e.pid)
		p.locals()
		e.quiesce(t)
	}
	n := e.calls["program_status"]
	eq(t, n >= 3 && n <= 5, true, "20 秒里合并复查："+strconv.Itoa(n))
	eq(t, len(r.live.records["W1"]), 0, "事件也不重新缓存")
}

// 事件引出的列举只问 Rex。
func TestPanelEventListsOnlyRex(t *testing.T) {
	e := newFeedEnv(t)
	p := e.p
	calls, host := 0, panelHost
	swap(t, &panelHost, func(kind string, w io.Writer) runtime.Host {
		if kind == "herdr" {
			return countingPanes{n: &calls}
		}
		return host(kind, w)
	})
	p.rows[panelKey{"herdr", "x"}] = &panelRow{key: panelKey{"herdr", "x"}}
	e.feed.Push(layoutLine(t, "block_created", e.pane))
	p.drainFeed()
	delete(p.rows, panelKey{"herdr", "x"})
	e.quiesce(t)
	eq(t, calls, 0, "不列 Herdr")
}

// later 让假时钟走过 d，再做到点的本地活计。
func (e *feedEnv) later(t *testing.T, d time.Duration) {
	t.Helper()
	*e.clock = e.clock.Add(d)
	e.elapse(d)
	e.p.locals()
	e.quiesce(t)
}

// 查询引出事件就是订阅的心跳；问到了宿主却一行事件都没有，丢掉重连。读失败的查询不拿来判断。
func TestPanelQueryExpectsEvent(t *testing.T) {
	for _, c := range []struct {
		name               string
		quiet, fails, lost bool
		part               bool // 部分命令成功
	}{{"有事件", false, false, false, false}, {"无事件", true, false, true, false}, {"全部失败", true, true, false, false}, {"部分成功", true, false, true, true}} {
		t.Run(c.name, func(t *testing.T) {
			e := newFeedEnv(t)
			p, r := e.p, e.p.rows[e.key]
			diagOff = false
			t.Cleanup(func() { diagOff = true })
			e.later(t, testBeat+panelRecheckGap) // 收掉建基线时挂的检查
			e.quiet = c.quiet
			if c.fails { // 一条命令都没成功
				e.f.hook = func(string, []string) ([]byte, int, bool) { return nil, 1, true }
			}
			if c.part {
				e.f.hook = failRecords
			}
			p.recheckMember(r, "W1")
			e.quiesce(t)
			e.later(t, testBeat-time.Second)
			eq(t, p.feedUp, true, "不到时间不判")
			e.later(t, 2*time.Second)
			eq(t, p.feedUp, !c.lost, "订阅是否仍可用")
			eq(t, e.feed.Drain().Up, !c.lost, "订阅本身也丢掉")
			eq(t, len(logLines(t, p, "feed_stale")), map[bool]int{true: 1}[c.lost], "失效记一条")
		})
	}
}

func failRecords(line string, _ []string) ([]byte, int, bool) {
	if strings.Contains(line, "program_status") {
		return nil, 1, true
	}
	return nil, 0, false
}

// 断开和重连合并在同一次 Drain 里，新一代也重建基线。
func TestPanelMergedReconnectRebuilds(t *testing.T) {
	e := newFeedEnv(t)
	e.set("working", e.pid)
	e.feed.SetUp(false)
	e.feed.SetUp(true)
	e.p.drainFeed()
	e.quiesce(t)
	eq(t, e.member().Status, "working", "重连后重读")
}

// 定时核对先读到新值、事件随后才到：直接采用，不丢订阅、不整份重建。
func TestPanelEventAfterReconcile(t *testing.T) {
	e := newFeedEnv(t)
	p, r := e.p, e.p.rows[e.key]
	e.set("working", e.pid)
	p.reconcile(r, panelNow())
	e.quiesce(t)
	eq(t, e.member().Status, "working", "核对读到的直接采用")
	e.emit(t, "", "working", e.pid)
	e.later(t, testBeat+time.Second)
	eq(t, p.feedUp, true, "订阅照常")
	for _, x := range p.rows {
		eq(t, x.baseline || x.baselining, false, "不重建")
	}
}

// 超限成员上布局事件连发，也要遵守复查间隔。
func TestPanelLayoutBurstKeepsGap(t *testing.T) {
	e := newFeedEnv(t)
	p, r := e.p, e.p.rows[e.key]
	e.f.hook = manyRecords(panelRecordsMax + 26)
	p.recheckMember(r, "W1")
	e.quiesce(t)
	eq(t, r.overflow["W1"], true, "前置")
	e.reset()
	for range 20 {
		e.feed.Push(layoutLine(t, "block_created", e.pane))
		p.drainFeed()
		e.later(t, time.Second)
	}
	n := e.calls["program_status"]
	eq(t, n >= 3 && n <= 5, true, "20 秒里的复查次数："+strconv.Itoa(n))
}

// 较新的一次读取失败，不挡住较早发起的成功结果；失败只补查一次。
func TestPanelFailedReadKeepsOlderSuccess(t *testing.T) {
	e := newFeedEnv(t)
	p, r := e.p, e.p.rows[e.key]
	e.set("working", e.pid)
	e.emit(t, "", "working", e.pid)
	e.quiesce(t)
	j := panelJob{row: r, key: e.key, gen: r.gen, at: p.markRead(r)}
	old := p.refresh(e.key, nil)
	e.f.hook = failRecords
	e.reset()
	p.recheckMember(r, "W1")
	e.quiesce(t)
	eq(t, e.member().Status, "unknown", "前置：读失败")
	p.apply(p.collected(j, old, true))
	eq(t, e.member().Status, "working", "较早的成功结果仍装入")
	eq(t, len(r.retried), 1, "较早的结果不取消补查")
	once := e.calls["program_status"]
	for range 4 {
		e.later(t, panelRecheckGap)
	}
	eq(t, e.calls["program_status"], 2*once, "只补查一次")
}

func TestPanelFirstEventAfterQuietDoesNotRebuild(t *testing.T) {
	e := newFeedEnv(t)
	e.run(t, 9*time.Minute, nil)
	gen := e.feed.Gen()
	e.set("working", e.pid)
	e.emit(t, "", "working", e.pid)
	eq(t, e.feed.Gen(), gen, "订阅没换")
	for _, r := range e.p.rows {
		eq(t, r.baseline || r.baselining, false, "不整份重建")
	}
}

// 整组基线和布局列举也是心跳：收到一行后再没有事件，丢掉订阅。
func TestPanelAnyQueryIsHeartbeat(t *testing.T) {
	for name, trigger := range map[string]func(*testing.T, *feedEnv){
		"重连基线": func(_ *testing.T, e *feedEnv) {
			e.feed.SetUp(false)
			e.feed.SetUp(true)
			e.feed.Push([]byte(joinedLine))
		},
		"布局列举": func(t *testing.T, e *feedEnv) { e.feed.Push(layoutLine(t, "session_moved", "")) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newFeedEnv(t)
			e.later(t, testBeat+panelRecheckGap) // 收掉建基线时挂的检查
			eq(t, e.p.feedUp, true, "前置")
			e.quiet = true
			trigger(t, e)
			e.p.drainFeed()
			e.quiesce(t)
			e.later(t, testBeat)
			eq(t, e.p.feedUp, false, "丢掉订阅")
		})
	}
}

// 任何一次更新的成功结果装入后，下一轮失败可以再补查。
func TestPanelRetryClearedByNewerSuccess(t *testing.T) {
	e := newFeedEnv(t)
	p, r := e.p, e.p.rows[e.key]
	e.f.hook = failRecords
	p.recheckMember(r, "W1")
	e.quiesce(t)
	e.later(t, panelRecheckGap)
	eq(t, len(r.retried), 1, "前置：补查过")
	e.f.hook = nil
	p.queue(e.key)
	e.quiesce(t)
	eq(t, len(r.retried), 0, "整组读成功即清")
}
