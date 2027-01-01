package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// briefEnv 直接写台账、同步采集，成员状态按用例改。
type briefEnv struct {
	t   *testing.T
	e   *tenv
	f   *panelFake
	p   *panel
	k   panelKey
	now time.Time
}

func newBriefEnv(t *testing.T) *briefEnv {
	e, f, p, _ := panelRexEnv(t)
	return &briefEnv{t, e, f, p, p.sel.key, time.Now().Truncate(time.Second)}
}

func (b *briefEnv) append(task string, m message) {
	b.t.Helper()
	sub := filepath.Join(b.p.rows[b.k].disk.team.TaskDir, task)
	if err := os.MkdirAll(sub, 0o755); err != nil {
		b.t.Fatal(err)
	}
	line, _ := json.Marshal(m)
	f, err := os.OpenFile(filepath.Join(sub, ledgerName), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		b.t.Fatal(err)
	}
	defer f.Close()
	f.Write(append(line, '\n'))
}

// ask 是 O1 给 W1 的执行交接；ago 是距现在多久。
func (b *briefEnv) ask(req, title string, ago time.Duration, extra ...string) {
	task, _, _ := strings.Cut(req, "/")
	x := map[string]string{"reply": "async", "handoff": "h"}
	for i := 0; i+1 < len(extra); i += 2 {
		x[extra[i]] = extra[i+1]
	}
	b.append(task, message{At: b.now.Add(-ago).Format(time.RFC3339), Req: req, From: "O1", To: "W1", Title: title, Delivery: "SENT", Fields: x})
}

func (b *briefEnv) answer(req, status, delivery string, ago time.Duration) {
	task, id, _ := strings.Cut(req, "/")
	b.append(task, message{At: b.now.Add(-ago).Format(time.RFC3339), Req: task + "/W1-" + strings.TrimPrefix(id, "O1-") + status, From: "W1", To: "O1",
		Title: status, Delivery: delivery, Fields: map[string]string{"status": status, "responds_to": req, "handoff": "h"}})
}

// load 采集一次，并按 statuses 改成员状态；没写到的算空闲。
func (b *briefEnv) load(statuses ...string) *panelRow {
	b.t.Helper()
	b.p.load()
	r := b.p.rows[b.k]
	if r.live.err != "" {
		b.t.Fatal(r.live.err)
	}
	for i := range r.live.view.Members {
		m := &r.live.view.Members[i]
		m.Status, m.Stalled = "idle", nil
		for j := 0; j+1 < len(statuses); j += 2 {
			switch {
			case statuses[j] != m.Key:
			case statuses[j+1] == "stalled":
				m.Stalled = &stalledView{}
			default:
				m.Status = statuses[j+1]
			}
		}
	}
	return r
}

func group(r *panelRow) panelGroup { g, _ := r.classify(); return g }

func TestPanelBriefOldBlocked(t *testing.T) {
	b := newBriefEnv(t)
	blocked := func(r *panelRow) bool {
		return slices.ContainsFunc(r.needs(), func(it attentionItem) bool { return it.Kind == "blocked" })
	}
	b.ask("op/O1-000", "交接：接口", time.Hour)
	b.answer("op/O1-000", "BLOCKED", "SENT", 50*time.Minute)
	eq(t, blocked(b.load()), true, "当前任务的受阻照旧")
	// 只收到催进度：仍算受阻。
	b.append("op", message{At: b.now.Add(-40 * time.Minute).Format(time.RFC3339), Req: "op/O1-001", From: "O1", To: "W1", Title: "进度？",
		Delivery: "SENT", Fields: map[string]string{"reply": "async", "execution_request": "op/O1-000"}})
	eq(t, blocked(b.load()), true, "催办不算新交接")
	b.ask("op/O1-002", "交接：页面", 30*time.Minute)
	r := b.load()
	eq(t, blocked(r), false, "之后又收到执行交接")
	eq(t, slices.ContainsFunc(r.live.attention, func(it attentionItem) bool { return it.Kind == "blocked" }), true, "attention 不变")
	has(t, b.p.screen(120), "另有 1 条旧的未结：op/O1-000 BLOCKED", "详情可见")

	// 别的任务里的受阻：降级；那个任务之后成为当前任务就又算。
	b.ask("new/O1-000", "交接：下一件", 20*time.Minute)
	b.answer("new/O1-000", "BLOCKED", "SENT", 10*time.Minute)
	b.ask("next/O1-000", "交接：再下一件", 5*time.Minute)
	r = b.load()
	eq(t, r.brief().old["new/O1-000"].state, "BLOCKED", "非当前任务")
	eq(t, blocked(r), false, "全部降级")
}

func TestPanelBriefRounds(t *testing.T) {
	b := newBriefEnv(t)
	b.ask("op/O1-000", "交接：第一", 30*time.Minute)
	b.ask("op/O1-001", "交接：第二", 20*time.Minute)
	b.ask("op/O1-002", "交接：第三", 10*time.Minute)
	stat := func(r *panelRow, req string, ago time.Duration) (int64, bool, string) {
		v := int64(ago / time.Second)
		sec, running, note := r.roundShown(RoundStat{Req: req, StartedAt: b.now.Add(-ago).Format(time.RFC3339), Seconds: &v, Running: true})
		return *sec, running, note
	}
	r := b.load()
	for _, c := range []struct {
		req     string
		ago     time.Duration
		sec     int64
		running bool
		note    string
	}{
		{"op/O1-000", 30 * time.Minute, 600, false, "未结"},
		{"op/O1-001", 20 * time.Minute, 600, false, "未结"},
		{"op/O1-002", 10 * time.Minute, 600, true, ""},
	} {
		sec, running, note := stat(r, c.req, c.ago)
		eq(t, sec, c.sec, c.req+" 用时")
		eq(t, running, c.running, c.req+" 走秒")
		eq(t, note, c.note, c.req)
	}
	eq(t, r.taskGoal(), "第一", "目标是第一条交接")
	eq(t, r.brief().progress, "第三", "进展是最近一条")
	eq(t, r.brief().doing["W1"].title, "第三", "在做最近送达的")

	b.answer("op/O1-000", "DONE", "SENT", 5*time.Minute)
	b.ask("op/O1-003", "交接：顶替", 4*time.Minute, "replaces", "op/O1-001")
	r = b.load()
	_, _, note := stat(r, "op/O1-000", 30*time.Minute)
	eq(t, note, "", "补回 DONE 后按完成显示")
	sec, running, note := stat(r, "op/O1-001", 20*time.Minute)
	eq(t, note, "已由后一轮接替", "replaces")
	eq(t, running || sec != 16*60, false, "用时到接替者送达")
}

func TestPanelBriefDone(t *testing.T) {
	b := newBriefEnv(t)
	done := func(what string, want bool, statuses ...string) {
		t.Helper()
		eq(t, group(b.load(statuses...)) == groupDone, want, what)
	}
	b.ask("op/O1-000", "交接：甲", time.Hour)
	b.answer("op/O1-000", "CONTEXT_READY", "SENT", 50*time.Minute)
	done("中间回报", false)
	b.append("op", message{At: b.now.Add(-45 * time.Minute).Format(time.RFC3339), Req: "op/O1-001", From: "O1", To: "W1", Title: "续",
		Delivery: "SENT", Fields: map[string]string{"resumes": "op/W1-000CONTEXT_READY", "handoff": "h"}})
	b.answer("op/O1-000", "DONE", "NOT_SENT", 40*time.Minute)
	done("DONE 没送到", false)
	b.ask("gone/O1-000", "交接：取消掉", 30*time.Minute)
	b.append("gone", message{At: b.now.Add(-29 * time.Minute).Format(time.RFC3339), Req: "gone/O1-001", From: "O1", To: "W1", Title: "取消",
		Delivery: "SENT", Fields: map[string]string{"reply": "async", "cancels": "gone/O1-000", "handoff": "h"}})
	b.answer("gone/O1-001", "DONE", "SENT", 28*time.Minute)
	eq(t, b.load().brief().completed == nil, true, "取消确认不是完成")

	// 一件完成，但旧任务还有待办。
	b.ask("fin/O1-000", "交接：乙", 20*time.Minute)
	b.answer("fin/O1-000", "DONE", "SENT", 10*time.Minute)
	done("旧任务还有待办", false)
	os.RemoveAll(filepath.Join(b.p.rows[b.k].disk.team.TaskDir, "op"))
	done("全部结清", true)
	done("Owner 在工作", false, "O1", "working")
	b.load("O1", "working", "W1", "working")
	has(t, b.p.screen(120), "O1 统筹 · W1 工作中", "没有请求时不编内容")
	done("有人状态不明", false, "W1", "unknown")
	r := b.load()
	has(t, b.p.screen(120), "10 分钟前完成", "文字用完成时间")
	at, completed := r.effective()
	eq(t, completed && at.Equal(b.now.Add(-10*time.Minute)), true, "排序同一个值")

	swap(t, &panelNow, func() time.Time { return b.now.Add(-10*time.Minute + 59*time.Second) })
	done("不满一分钟", false)
	swap(t, &panelNow, func() time.Time { return b.now.Add(-10*time.Minute + time.Minute) })
	done("满一分钟", true)
	swap(t, &panelNow, func() time.Time { return b.now.Add(24 * time.Hour) })
	done("超过一天", false)
	swap(t, &panelNow, time.Now)

	// 对别组的回报不是本组的完成。
	key := b.load().brief().completed.key
	b.append("fin", message{At: b.now.Add(-5 * time.Minute).Format(time.RFC3339), Req: "fin/O1-009", From: "O1", To: "other:O1", Title: "回复别组",
		Delivery: "SENT", Fields: map[string]string{"status": "DONE", "responds_to": "fin/O1-000"}})
	eq(t, b.load().brief().completed.key, key, "跨组 DONE")

	b.ask("fin/O1-001", "交接：丙", 4*time.Minute)
	done("之后又发新请求", false)
	// 同一秒结清两件：键里两件都在，和只结一件时不同。
	b.answer("fin/O1-001", "DONE", "SENT", 3*time.Minute)
	one := b.load().brief().completed.key
	b.ask("fin/O1-002", "交接：丁", 4*time.Minute)
	b.answer("fin/O1-002", "DONE", "SENT", 3*time.Minute)
	two := b.load().brief().completed.key
	eq(t, one != two && strings.Contains(two, "fin/O1-001") && strings.Contains(two, "fin/O1-002"), true, "同一秒两次完成："+two)

	// 缓存行和读不全的不触发。
	r = b.load()
	eq(t, r.done(), true, "前置")
	live := r.live
	r.live, r.cached = nil, &panelCached{Group: groupIdle}
	eq(t, r.done(), false, "缓存行")
	r.live, r.cached = live, nil
	bad := filepath.Join(r.disk.team.TaskDir, "bad", ledgerName)
	if err := os.MkdirAll(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	done("台账读不全", false)
}

func TestPanelBriefSeen(t *testing.T) {
	b := newBriefEnv(t)
	finish := func(req string, ago time.Duration) {
		b.ask(req, "交接", ago+time.Minute)
		b.answer(req, "DONE", "SENT", ago)
	}
	finish("op/O1-000", time.Hour)
	// 首次安装：之前的完成都算看过。
	swap(t, &panelNow, func() time.Time { return b.now.Add(-30 * time.Minute) })
	b.p.loadSeen()
	swap(t, &panelNow, time.Now)
	eq(t, group(b.load()), groupIdle, "首次安装不刷屏")
	b.p.drainBackground()
	finish("op/O1-001", 10*time.Minute)
	eq(t, group(b.load()), groupDone, "新完成")

	b.f.noFocus = true
	b.p.press(t, "enter")
	eq(t, group(b.load()), groupDone, "打开失败不算看过："+b.p.noticeText())
	b.f.noFocus = false
	b.p.jumped = time.Time{}
	b.p.load()
	b.load()
	b.p.key("enter")
	finish("op/O1-002", 2*time.Minute) // 跳转途中新完成
	b.p.settle(t)
	eq(t, b.p.jumps > 0, true, "跳成："+b.p.noticeText())
	eq(t, b.p.viewed.seen["rex/"+b.k.id], b.p.rows[b.k].disk.team.TeamID+"/op/O1-001", "只认发起时看到的")
	eq(t, group(b.load()), groupDone, "途中那件仍提醒")

	b.p.noteOpening(b.k)
	b.p.acknowledge(b.k)
	eq(t, group(b.load()), groupIdle, "看过")
	b.p.drainBackground()
	// 重启仍记得；没看过的仍在。
	again := newPanel(b.p.a)
	again.reload()
	again.loadSeen()
	b.p = again
	eq(t, group(b.load()), groupIdle, "重启后仍是看过")
	finish("op/O1-003", 90*time.Second)
	eq(t, group(b.load()), groupDone, "之后的新完成")
	if fi, err := os.Stat(again.seenPath()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatal("seen.json 权限", err)
	}
}

func TestPanelBriefStalled(t *testing.T) {
	b := newBriefEnv(t)
	b.ask("op/O1-000", "交接：甲", time.Hour)
	for _, c := range []struct {
		name     string
		statuses []string
		want     panelGroup
	}{
		{"O1 空闲、W1 停住", []string{"W1", "stalled"}, groupStalled},
		{"一停一干", []string{"W1", "stalled", "O1", "working"}, groupBusy},
		{"一停一未知", []string{"W1", "stalled", "O1", "unknown"}, groupBusy},
		{"带请求的人没停滞", nil, groupBusy},
	} {
		eq(t, group(b.load(c.statuses...)), c.want, c.name)
	}
	b.answer("op/O1-000", "DONE", "SENT", 30*time.Minute)
	eq(t, group(b.load("W1", "stalled")) != groupStalled, true, "没有请求的空闲成员")
}

func TestPanelBriefWaitText(t *testing.T) {
	row := &panelRow{live: &panelLive{view: &teamView{Members: []memberView{{Key: "W1", wait: waitAuthorize}}}}}
	member := "W1"
	it := attentionItem{Kind: "awaiting_user", Member: &member}
	eq(t, row.itemText(it), "到 W1 的窗口授权", "认出的对话框")
	row.live.view.Members[0].wait = waitUnknown
	eq(t, row.itemText(it), needText(it), "认不出用通用提示")
	for screen, want := range map[string]waitReason{claudePerm: waitAuthorize, claudeAsk: waitAnswer, "❯ 1. x\r\nEnter to confirm · Esc to cancel": waitUnknown} {
		eq(t, dialogReason(screen), want, screen)
	}
}

// 连发几条交接、只回最后一条：更早的归旧的未结，不拦“做完了”，也不算在做和停住。
func TestPanelBriefSupersededHandoffs(t *testing.T) {
	b := newBriefEnv(t)
	b.ask("op/O1-000", "交接：第一", 40*time.Minute)
	b.ask("op/O1-001", "交接：第二", 30*time.Minute)
	b.ask("next/O1-000", "交接：第三", 20*time.Minute)
	r := b.load("W1", "stalled")
	eq(t, group(r), groupStalled, "最新一条没回且停滞")
	r = b.load()
	g, text := r.classify()
	eq(t, g, groupBusy, "最新一条没回："+text)
	eq(t, r.brief().doing["W1"].title, "第三", "在做最新的")
	// 停滞提示指向旧请求，而最新一条刚送到：还不算停住。
	b.ask("next/O1-001", "交接：第四", time.Minute)
	r = b.load()
	for i := range r.live.view.Members {
		if m := &r.live.view.Members[i]; m.Key == "W1" {
			m.Stalled = &stalledView{Req: "op/O1-000"}
		}
	}
	eq(t, len(r.stalled()), 0, "旧请求的停滞不算到新活上")

	b.answer("next/O1-001", "DONE", "SENT", 30*time.Second)
	swap(t, &panelNow, func() time.Time { return b.now.Add(2 * time.Minute) })
	r = b.load("W1", "stalled")
	eq(t, group(r), groupDone, "只回最后一条就算做完")
	eq(t, len(r.brief().doing), 0, "不显示旧活")
	eq(t, len(r.brief().old), 3, "旧的未结")
	eq(t, r.brief().old["op/O1-000"].state, "WAITING", "状态照实写")
	has(t, b.p.screen(120), "另有 3 条旧的未结", "详情可见")
	eq(t, slices.ContainsFunc(r.needs(), func(it attentionItem) bool { return it.Kind == "stalled" }), false, "面板不提旧请求停滞")
}
