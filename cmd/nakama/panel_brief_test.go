package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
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
	screen := b.p.screen(120)
	has(t, screen, "另有 2 条旧的未结", "详情只写条数，催办跟着原交接")
	hasNot(t, screen, "op/O1-000", "不列请求号")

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
	eq(t, b.load().brief().pending, true, "没送到的回报算待办")
	// 催办的回复不是完成事件。
	b.append("ping", message{At: b.now.Add(-35 * time.Minute).Format(time.RFC3339), Req: "ping/O1-000", From: "O1", To: "W1", Title: "进度？",
		Delivery: "SENT", Fields: map[string]string{"reply": "async", "execution_request": "ping/O1-999"}})
	b.answer("ping/O1-000", "DONE", "SENT", 34*time.Minute)
	eq(t, b.load().brief().completed == nil, true, "催办不算完成")
	b.ask("gone/O1-000", "交接：取消掉", 30*time.Minute)
	b.append("gone", message{At: b.now.Add(-29 * time.Minute).Format(time.RFC3339), Req: "gone/O1-001", From: "O1", To: "W1", Title: "取消",
		Delivery: "SENT", Fields: map[string]string{"reply": "async", "cancels": "gone/O1-000", "handoff": "h"}})
	b.answer("gone/O1-001", "DONE", "SENT", 28*time.Minute)
	eq(t, b.load().brief().completed == nil, true, "取消确认不是完成")

	// 一件完成，但旧任务还有没回的请求。没送到的 DONE 随下面更晚的回报归旧，不靠它撑着待办。
	b.append("op", message{At: b.now.Add(-25 * time.Minute).Format(time.RFC3339), Req: "op/O1-002", From: "O1", To: "W1", Title: "审查",
		Delivery: "SENT", Fields: map[string]string{"reply": "async"}})
	b.ask("fin/O1-000", "交接：乙", 20*time.Minute)
	b.answer("fin/O1-000", "DONE", "SENT", 10*time.Minute)
	done("旧任务还有待办", false)
	os.RemoveAll(filepath.Join(b.p.rows[b.k].disk.team.TaskDir, "op"))
	done("全部结清", true)
	b.append("note", message{At: b.now.Add(-15 * time.Minute).Format(time.RFC3339), Req: "note/O1-000", From: "O1", To: "W1", Title: "知会", Delivery: "NOT_SENT"})
	eq(t, b.load().brief().pending, true, "没送到的消息算待办")
	os.RemoveAll(filepath.Join(b.p.rows[b.k].disk.team.TaskDir, "note"))
	done("Owner 在工作", false, "O1", "working")
	b.load("O1", "working", "W1", "working")
	has(t, b.p.screen(120), "O1 统筹 · W1 工作中", "没有请求时不编内容")
	done("有人状态不明", false, "W1", "unknown")
	done("有人停在框上", false, "W1", "blocked")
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
	b.p.drainBackground()
	eq(t, b.p.viewed.seen["rex/"+b.k.id].Key, b.p.rows[b.k].disk.team.TeamID+"/op/O1-001", "只认发起时看到的")
	eq(t, group(b.load()), groupDone, "途中那件仍提醒")

	b.p.noteOpening(b.k)
	b.p.acknowledge(b.k)
	b.p.drainBackground()
	eq(t, group(b.load()), groupIdle, "看过")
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
	// 没送到的旧消息：对方之后收到了新交接，归旧的；状态照实写。
	note := func(req, from, to, delivery string, ago time.Duration) {
		task, _, _ := strings.Cut(req, "/")
		b.append(task, message{At: b.now.Add(-ago).Format(time.RFC3339), Req: req, From: from, To: to, Title: "通知", Delivery: delivery})
	}
	b.append("op", message{At: b.now.Add(-35 * time.Minute).Format(time.RFC3339), Req: "op/O1-002", From: "O1", To: "W1", Title: "交接：没送到", Delivery: "NOT_SENT",
		Fields: map[string]string{"reply": "async", "handoff": "h"}})
	note("op/O1-003", "O1", "W1", "UNKNOWN", 34*time.Minute)
	r := b.load("W1", "stalled")
	eq(t, group(r), groupStalled, "最新一条没回且停滞")
	r = b.load()
	g, text := r.classify()
	eq(t, g, groupBusy, "最新一条没回："+text)
	eq(t, r.brief().doing["W1"].title, "第三", "在做最新的")
	// 停滞提示指向旧请求，而最新一条刚送到：还不算停住。
	eq(t, r.brief().old["op/O1-002"].state, "NOT_SENT", "没送到的旧交接")
	eq(t, r.brief().old["op/O1-003"].state, "UNKNOWN", "没核对的旧通知")
	eq(t, slices.ContainsFunc(r.needs(), func(it attentionItem) bool { return r.isOld(deref(it.Req)) }), false, "旧的不再催")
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
	eq(t, len(r.brief().old), 5, "旧的未结")
	eq(t, r.brief().old["op/O1-000"].state, "WAITING", "状态照实写")
	has(t, b.p.screen(120), "另有 5 条旧的未结", "详情可见")
	eq(t, slices.ContainsFunc(r.needs(), func(it attentionItem) bool { return it.Kind == "stalled" }), false, "面板不提旧请求停滞")
	// 发给 Owner 的没送到照算待办；发出时间在最后一条交接之后的也算。
	for _, c := range []struct{ req, from, to string }{{"next/W1-009", "W1", "O1"}, {"late/O1-000", "O1", "W1"}} {
		note(c.req, c.from, c.to, "NOT_SENT", 10*time.Second)
		r = b.load()
		eq(t, r.brief().pending, true, c.req+" 算待办")
		eq(t, r.brief().old[c.req].state, "", c.req+" 不归旧")
		eq(t, group(r) == groupDone, false, c.req+" 不算做完")
		note(c.req, c.from, c.to, "SENT", 5*time.Second)
	}
}

// 看不到跨仓行的观看者：时间、当前任务、标题只按可见行；隐藏的未结仍算待办，但不列出来。
func TestPanelBriefHiddenRows(t *testing.T) {
	b := newBriefEnv(t)
	b.ask("op/O1-000", "交接：本地", time.Hour)
	b.answer("op/O1-000", "DONE", "SENT", 50*time.Minute)
	team := b.p.rows[b.k].disk.team
	hidden := func(req, title string, ago time.Duration, fields map[string]string) {
		task, _, _ := strings.Cut(req, "/")
		b.append(task, message{At: b.now.Add(-ago).Format(time.RFC3339), Req: req, From: "O1", To: "W1", Title: title, Delivery: "SENT", Grant: "g", Fields: fields})
	}
	view := func() (*panelBrief, panelDisk) {
		a := &app{stdout: io.Discard, stderr: io.Discard, st: b.p.a.st, viewers: map[string]viewer{team.TeamID: {hide: true}}}
		d := panelDisk{team: team}
		d.readTask(a, team)
		return a.buildBrief(team), d
	}
	check := func(pending bool, name string) {
		got, d := view()
		eq(t, got.lastRow.Equal(b.now.Add(-50*time.Minute)), true, name+"：时间")
		eq(t, got.goal, "本地", name+"：标题")
		eq(t, got.pending, pending, name+"：待办")
		eq(t, len(got.old)+len(got.held)+len(got.doing), 0, name+"：不列隐藏请求")
		eq(t, d.task+" "+d.title, "op 交接：本地", name+"：磁盘标题")
		eq(t, d.at.Equal(got.lastRow) && !d.open, true, name+"：磁盘时间")
	}
	hidden("far/O1-000", "交接：外组已结", 10*time.Minute, map[string]string{"reply": "async", "handoff": "h"})
	b.append("far", message{At: b.now.Add(-9 * time.Minute).Format(time.RFC3339), Req: "far/W1-000", From: "W1", To: "O1", Title: "回", Delivery: "SENT", Grant: "g",
		Fields: map[string]string{"status": "DONE", "responds_to": "far/O1-000"}})
	check(false, "已结清")
	hidden("far/O1-001", "交接：外组待答", time.Minute, map[string]string{"reply": "async", "handoff": "h"})
	check(true, "待答")
	// 看得见的新交接让隐藏请求归旧：不再算待办，也不列进旧的未结。
	b.ask("later/O1-000", "交接：后来", 30*time.Second)
	b.answer("later/O1-000", "DONE", "SENT", 10*time.Second)
	got, _ := view()
	eq(t, len(got.old), 0, "隐藏的旧请求不列出")
	eq(t, got.pending, false, "归旧后不算待办")
}

// 一次计算里同一本台账和收件箱只打开一次，打开之后落盘的内容下一次才算。
func TestPanelBriefReadOnce(t *testing.T) {
	const far, other = "far", "task_other:O1"
	for _, c := range []struct {
		name, watched string // watched 是中途被改写的那本
		want          string // 选中的任务
		setup         func(b *briefEnv)
		late          func(b *briefEnv, path string)
	}{
		{"首读为空、随后隐藏行落盘", far, "op", func(b *briefEnv) {
			dir := filepath.Join(b.p.rows[b.k].disk.team.TaskDir, far)
			os.MkdirAll(dir, 0o700)
			os.WriteFile(filepath.Join(dir, ledgerName), nil, 0o600)
		}, func(b *briefEnv, _ string) {
			b.append(far, message{At: b.now.Add(-time.Minute).Format(time.RFC3339), Req: "far/O1-000", From: "O1", To: "W1", Title: "交接：外组", Delivery: "SENT", Grant: "g",
				Fields: map[string]string{"reply": "async", "handoff": "h"}})
		}},
		{"跨组请求的收件箱中途变空", inboxDirName, "later", func(b *briefEnv) {
			for _, req := range []string{"op/O1-001", "op/O1-002"} {
				b.append("op", message{At: b.now.Add(-30 * time.Minute).Format(time.RFC3339), Req: req, From: "O1", To: other, Title: "跨组", Delivery: "SENT",
					Fields: map[string]string{"reply": "async"}})
				b.append(inboxDirName, message{At: b.now.Add(-20 * time.Minute).Format(time.RFC3339), Req: "x/" + req[3:], From: other, To: "O1", Title: "回", Delivery: "SENT",
					Fields: map[string]string{"status": "DONE", "responds_to": req}})
			}
			// 跨组请求结清后 op 不再等回报，更晚派单的 later 才胜得出。
			b.ask("later/O1-000", "交接：更晚", 10*time.Minute)
			b.answer("later/O1-000", "DONE", "SENT", 5*time.Minute)
		}, func(_ *briefEnv, path string) { os.WriteFile(path, nil, 0o600) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newBriefEnv(t)
			b.ask("op/O1-000", "交接：本地", time.Hour)
			b.answer("op/O1-000", "DONE", "SENT", 50*time.Minute)
			c.setup(b)
			team := b.p.rows[b.k].disk.team
			path := filepath.Join(team.TaskDir, c.watched, ledgerName)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			opened := map[string]int{}
			swap(t, &ledgerOpening, func(p string) {
				if opened[p]++; p == path && opened[p] == 2 {
					c.late(b, path)
				}
			})
			once := func(what string) {
				for p, n := range opened {
					eq(t, n, 1, what+"只打开一次 "+p)
				}
				eq(t, opened[path], 1, what+"读过 "+c.watched)
				clear(opened)
				os.WriteFile(path, before, 0o600)
			}
			a := &app{stdout: io.Discard, stderr: io.Discard, st: b.p.a.st.sub("rex"), viewers: map[string]viewer{team.TeamID: {hide: true}}}
			d := panelDisk{team: team}
			d.readTask(a, team)
			eq(t, d.task, c.want, "磁盘选中的任务")
			once("首屏")
			got := a.buildBrief(team)
			once("摘要")
			eq(t, got.current.task, c.want, "摘要选中的任务")
			eq(t, got.complete && !got.pending, true, "按第一次读到的下结论")
			eq(t, a.reads == nil, true, "算完撤掉缓存")
		})
	}
}

// 归旧的未送达里还会动的照常提示；已归旧的请求不让它所在的任务抢占当前任务。
func TestPanelBriefSupersededStillMoving(t *testing.T) {
	for _, c := range []struct {
		name          string
		reply, held   bool
		late          bool // 旧请求送到过，回报迟到
		note          string
		old, approval bool
	}{
		{name: "没有后续的归旧", old: true},
		{name: "后台还在等补投", held: true},
		{name: "被 hook 拦下", note: noteHookBlocked, approval: true},
		{name: "旧任务结果不明的请求", reply: true, old: true},
		{name: "旧请求迟到的受阻回报", reply: true, late: true, old: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newBriefEnv(t)
			m := message{At: b.now.Add(-30 * time.Minute).Format(time.RFC3339), Req: "old/O1-000", From: "O1", To: "W1", Title: "交接：旧活", Delivery: "NOT_SENT", Note: c.note}
			if c.reply {
				m.Delivery, m.Fields = "UNKNOWN", map[string]string{"reply": "async", "handoff": "h"}
			}
			if c.late {
				m.Delivery = "SENT"
			}
			b.append("old", m)
			b.ask("next/O1-000", "交接：新活", 20*time.Minute)
			b.answer("next/O1-000", "DONE", "SENT", 10*time.Minute)
			if c.late {
				b.answer("old/O1-000", "BLOCKED", "SENT", 5*time.Minute)
			}
			if c.held {
				a := b.p.localApp("rex")
				defer holdFlock(t, a.waiterLockPath("resend-old/O1-000"), syscall.LOCK_EX)()
			}
			r := b.load()
			_, old := r.brief().old["old/O1-000"]
			eq(t, old, c.old, "归旧")
			eq(t, r.brief().pending, !c.old, "待办")
			eq(t, group(r) == groupDone, c.old, "做完了")
			_, text := r.classify()
			eq(t, strings.Contains(text, "自动送达"), c.held, "自动送达提示："+text)
			eq(t, slices.ContainsFunc(r.needs(), func(it attentionItem) bool { return deref(it.Req) == "old/O1-000" }), c.approval, "要用户处理")
			if c.old {
				eq(t, r.cur().task+" "+r.cur().title, "next 交接：新活", "当前任务")
				eq(t, r.brief().goal, "新活", "目标")
			}
		})
	}
}

// 收件箱里别组发来还没回的请求算待办；局部重算也看得到。发出去的跨组受阻不归旧的。
func TestPanelBriefInbox(t *testing.T) {
	b := newBriefEnv(t)
	b.ask("op/O1-000", "交接：甲", time.Hour)
	b.answer("op/O1-000", "DONE", "SENT", 10*time.Minute)
	r := b.load()
	eq(t, group(r), groupDone, "前置")
	inbox := func(line string) {
		dir := filepath.Join(r.disk.team.TaskDir, inboxDirName)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(filepath.Join(dir, ledgerName), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		f.WriteString(line + "\n")
	}
	row, _ := json.Marshal(message{At: b.now.Add(-time.Minute).Format(time.RFC3339), Req: "x/O1-000", From: "task_other:O1", To: "O1",
		Title: "同步", Delivery: "SENT", Fields: map[string]string{"reply": "async"}})
	inbox(string(row))
	local, ok := computeLocal(b.p.localApp("rex"), b.k.id, *r.live, slices.Clone(r.live.view.Members))
	eq(t, ok && local.brief.pending && local.brief.complete, true, "局部重算带上收件箱")
	eq(t, group(b.load()) == groupDone, false, "别组的请求还没回")
	// 发给别组的请求得到回复，不是本组的完成。
	key := b.load().brief().completed.key
	b.append("op", message{At: b.now.Add(-5 * time.Minute).Format(time.RFC3339), Req: "op/O1-001", From: "O1", To: "task_other:O1", Title: "问别组",
		Delivery: "SENT", Fields: map[string]string{"reply": "async"}})
	reply, _ := json.Marshal(message{At: b.now.Add(-4 * time.Minute).Format(time.RFC3339), Req: "x/O1-001", From: "task_other:O1", To: "O1",
		Title: "答", Delivery: "SENT", Fields: map[string]string{"status": "DONE", "responds_to": "op/O1-001"}})
	inbox(string(reply))
	eq(t, b.load().brief().completed.key, key, "跨组结清不触发")
	inbox("{半行")
	eq(t, b.load().brief().complete, false, "收件箱有坏行")
	// 收件箱有正文、台账却是空的：丢了记录。
	dir := filepath.Join(r.disk.team.TaskDir, inboxDirName)
	if err := os.WriteFile(filepath.Join(dir, ledgerName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	eq(t, b.load().brief().complete, true, "空收件箱")
	if err := os.WriteFile(filepath.Join(dir, "O1-000.md"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	eq(t, b.load().brief().complete, false, "有正文没有行")
}

// 有坏行就不下结论：不报完成，不降级旧请求。
func TestPanelBriefBrokenLedger(t *testing.T) {
	b := newBriefEnv(t)
	b.ask("op/O1-000", "交接：甲", time.Hour)
	b.ask("op/O1-001", "交接：乙", 30*time.Minute)
	b.answer("op/O1-001", "DONE", "SENT", 10*time.Minute)
	r := b.load()
	eq(t, group(r), groupDone, "前置")
	f, err := os.OpenFile(filepath.Join(r.disk.team.TaskDir, "op", ledgerName), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("{半行")
	f.Close()
	r = b.load()
	eq(t, group(r) == groupDone || group(r) == groupStalled, false, "读不全")
	eq(t, r.brief().complete, false, "complete")
	eq(t, len(r.brief().old), 0, "不降级")
	_, completed := r.effective()
	eq(t, completed, false, "不写完成")
}

// 恢复过的请求按恢复生效点算先后和停滞起点；同任务同一秒按行序；询问类受阻一直算待办。
func TestPanelBriefResumed(t *testing.T) {
	b := newBriefEnv(t)
	b.ask("op/O1-000", "交接：甲", time.Hour)
	b.answer("op/O1-000", "BLOCKED", "SENT", 50*time.Minute)
	b.ask("op/O1-001", "交接：乙", 40*time.Minute)
	b.answer("op/O1-001", "DONE", "SENT", 30*time.Minute)
	eq(t, b.load().brief().old["op/O1-000"].state, "BLOCKED", "前置：受阻后又派了新活")
	b.append("op", message{At: b.now.Add(-time.Minute).Format(time.RFC3339), Req: "op/O1-002", From: "O1", To: "W1", Title: "续做：甲", Delivery: "SENT",
		Fields: map[string]string{"resumes": "op/W1-000BLOCKED", "execution_request": "op/O1-000", "handoff": "h"}})
	r := b.load("W1", "stalled")
	eq(t, len(r.brief().old), 0, "恢复后不算旧")
	eq(t, r.brief().doing["W1"].title, "甲", "在做恢复的这条，标题用原派单")
	_, inHand := r.doing("W1")
	eq(t, inHand, true, "恢复前写的受阻回报不算回过恢复后的这轮")
	eq(t, group(r), groupBusy, "刚恢复，不算停住")
	eq(t, r.brief().pending, true, "待办")

	b.ask("op/O1-003", "交接：丙", 20*time.Second)
	b.ask("op/O1-004", "交接：丁", 20*time.Second)
	b.answer("op/O1-004", "DONE", "SENT", 10*time.Second)
	r = b.load()
	eq(t, r.brief().pending, false, "同一秒按行序，前单归旧")

	// 别的任务里的询问受阻：不归旧的，仍算待办、仍提醒。
	b.append("ask", message{At: b.now.Add(-2 * time.Hour).Format(time.RFC3339), Req: "ask/O1-000", From: "O1", To: "W1", Title: "问一下", Delivery: "SENT",
		Fields: map[string]string{"reply": "async"}})
	b.answer("ask/O1-000", "BLOCKED", "SENT", 90*time.Minute)
	r = b.load()
	eq(t, r.brief().pending, true, "询问受阻算待办")
	eq(t, slices.ContainsFunc(r.needs(), func(it attentionItem) bool { return it.Kind == "blocked" && deref(it.Req) == "ask/O1-000" }), true, "仍提醒")
}

// 停滞只认当前状态和有效绑定。
func TestPanelBriefStalledCurrent(t *testing.T) {
	b := newBriefEnv(t)
	b.ask("op/O1-000", "交接：甲", time.Hour)
	r := b.load("W1", "stalled")
	eq(t, group(r), groupStalled, "前置")
	set := func(change func(*memberView)) {
		for i := range r.live.view.Members {
			if m := &r.live.view.Members[i]; m.Key == "W1" {
				change(m)
			}
		}
	}
	set(func(m *memberView) { m.Status = "blocked" })
	eq(t, len(r.stalled()), 0, "状态变了")
	set(func(m *memberView) { m.Status, m.Binding = "idle", "candidate" })
	eq(t, len(r.stalled()), 0, "身份没确证")

	// 订阅报了新状态：上次算的停滞结论立即作废。
	rec := rex.Record{State: "idle", App: "claude", PID: 1}
	set(func(m *memberView) { m.Status, m.Binding, m.observed.Kind = rec.Status(), "bound", rec.Kind() })
	r.live.records = map[string][]rex.Record{"W1": {rec}}
	rec.State = "working"
	b.p.applyChange(r, "W1", rex.Change{Record: rec})
	eq(t, r.member("W1").Status, "working", "状态已改")
	eq(t, r.member("W1").Stalled == nil, true, "停滞作废")

	// 采集时列出的停滞提示，重算完成前也不能再用。
	item := attentionItem{Kind: "stalled", Member: strPtr("W1"), Req: strPtr("op/O1-000")}
	r.live.attention = []attentionItem{item}
	stalled := func() bool {
		return slices.ContainsFunc(r.needs(), func(it attentionItem) bool { return it.Kind == "stalled" })
	}
	eq(t, stalled(), false, "状态已是工作中")
	set(func(m *memberView) { m.Status, m.Stalled = "idle", &stalledView{Req: "op/O1-000"} })
	eq(t, stalled(), true, "此刻仍停着")
	set(func(m *memberView) { m.Stalled.Req = "op/O1-009" })
	eq(t, stalled(), false, "停的是另一条")
	set(func(m *memberView) { m.Stalled.Req, m.Binding = "op/O1-000", "candidate" })
	eq(t, stalled(), false, "身份没确证")
}

// “更早的 N 轮”里有没结的要写出来。
func TestPanelBriefOlderRounds(t *testing.T) {
	r := &panelRow{live: &panelLive{view: &teamView{}, brief: &panelBrief{rounds: map[string]briefRound{
		"a": {until: time.Unix(100, 0)}, "b": {replaced: true, until: time.Unix(200, 0)}}}}}
	l := r.olderLine([]RoundStat{{N: 1, Req: "a"}, {N: 2, Req: "b"}, {N: 3, Req: "c"}})
	eq(t, l.title, "更早的 3 轮和讨论（1 轮未结 · 1 轮已被接替）", "合并行正题在前")
}

// 两个面板各记各的；写失败不算看过也不顺带确认；退出时没写完的仍算没看过。
func TestPanelBriefSeenConcurrent(t *testing.T) {
	e := newEnv(t)
	newOne := func() *panel {
		p := newPanel(&app{stdout: io.Discard, stderr: io.Discard, st: newStore(), root: e.repoRoot})
		p.loadSeen()
		p.drainBackground()
		return p
	}
	done := func(key string, ago time.Duration) briefDone {
		return briefDone{key, time.Now().Add(time.Hour - ago).Truncate(time.Second)}
	}
	ack := func(p *panel, id string, d briefDone) {
		p.opening = panelOpening{panelKey{"rex", id}, d}
		p.acknowledge(panelKey{"rex", id})
	}
	seen := func(p *panel, id string, d briefDone) bool { return p.viewed.has(panelKey{"rex", id}, d) }
	one, two := newOne(), newOne()
	newer, older := done("a2", time.Minute), done("a1", 2*time.Minute)
	ack(one, "a", newer)
	one.drainBackground()
	ack(two, "b", done("b1", time.Minute))
	ack(two, "a", older)
	two.drainBackground()
	again := newOne()
	eq(t, seen(again, "a", newer) && seen(again, "b", done("b1", time.Minute)), true, "互不覆盖，旧确认不盖新事件")

	lock := again.seenPath() + ".lock"
	os.Remove(lock)
	if err := os.Mkdir(lock, 0o700); err != nil {
		t.Fatal(err)
	}
	failed := done("c1", time.Minute)
	ack(again, "c", failed)
	again.drainBackground()
	eq(t, seen(again, "c", failed), false, "写失败不算看过")
	os.Remove(lock)
	ack(again, "d", done("d1", time.Minute))
	again.drainBackground()
	eq(t, seen(newOne(), "c", failed), false, "下一次写不顺带确认")

	// 别人占着锁时退出：限时返回，磁盘上还没有这条。
	held, err := os.OpenFile(lock, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	syscall.Flock(int(held.Fd()), syscall.LOCK_EX)
	swap(t, &panelSeenFlush, 50*time.Millisecond)
	late := done("e1", time.Minute)
	ack(again, "e", late)
	again.flushSeen()
	f, _ := readSeen(again.seenPath())
	eq(t, f.Seen["rex/e"].Key, "", "没写完")
	held.Close()
	again.drainBackground()
	eq(t, seen(again, "e", late), true, "锁放开后写成")
}

// 同一秒的两个事件取并集，写的先后和回调的先后都不影响结果。
func TestPanelBriefSeenSameSecond(t *testing.T) {
	e := newEnv(t)
	newOne := func() *panel {
		p := newPanel(&app{stdout: io.Discard, stderr: io.Discard, st: newStore(), root: e.repoRoot})
		p.loadSeen()
		p.drainBackground()
		return p
	}
	at := time.Now().Add(time.Hour).Truncate(time.Second)
	one, both := briefDone{"g/op/O1-000", at}, briefDone{"g/op/O1-000,op/O1-001", at}
	for i, order := range [][]briefDone{{one, both}, {both, one}} {
		k := panelKey{"rex", strconv.Itoa(i)}
		p := newOne()
		for _, d := range order {
			p.opening = panelOpening{k, d}
			p.acknowledge(k)
			p.viewed.writes.Wait()
		}
		// 回调倒着到。
		var msgs []panelMsg
		for range order {
			msgs = append(msgs, <-p.results)
		}
		slices.Reverse(msgs)
		for _, msg := range msgs {
			p.apply(msg)
		}
		for name, panel := range map[string]*panel{"本面板": p, "重启后": newOne()} {
			eq(t, panel.viewed.has(k, both) && panel.viewed.has(k, one), true, name+strconv.Itoa(i))
		}
	}
	s := &panelSeen{seen: map[string]panelSeenEntry{"rex/a": {one.key, at}}}
	eq(t, s.has(panelKey{"rex", "a"}, both), false, "多出来的那件没看过")
	eq(t, s.has(panelKey{"rex", "a"}, briefDone{"other/op/O1-000", at}), false, "换代不算")
}

// 没有后续交接时，别的任务里受阻的交接也归旧；台账丢了行就不下结论。
func TestPanelBriefOtherTaskBlocked(t *testing.T) {
	b := newBriefEnv(t)
	b.ask("op/O1-000", "交接：甲", time.Hour)
	b.answer("op/O1-000", "BLOCKED", "SENT", 50*time.Minute)
	b.append("ask", message{At: b.now.Add(-time.Minute).Format(time.RFC3339), Req: "ask/O1-000", From: "O1", To: "W1", Title: "问一下", Delivery: "SENT",
		Fields: map[string]string{"reply": "async"}})
	r := b.load()
	eq(t, r.brief().old["op/O1-000"].state, "BLOCKED", "非当前任务")

	lost := filepath.Join(r.disk.team.TaskDir, "lost")
	if err := os.MkdirAll(lost, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(lost, "O1-000.md"), []byte("x"), 0o600)
	eq(t, b.load().brief().complete, false, "有正文没台账")
}

// 空闲组按有效完成时间排，不按状态文件时间；读不全的不当完成时间。
func TestPanelBriefOrder(t *testing.T) {
	p := &panel{rows: map[panelKey]*panelRow{}}
	add := func(id string, mod, done time.Duration, complete bool) {
		k := panelKey{"rex", id}
		now := time.Now()
		p.rows[k] = &panelRow{key: k, disk: panelDisk{mod: now.Add(-mod)}, live: &panelLive{view: &teamView{},
			brief: &panelBrief{complete: complete, lastRow: now.Add(-2 * done), completed: &briefDone{"k", now.Add(-done)}}}}
	}
	add("early", time.Minute, 3*time.Hour, true)
	add("late", time.Hour, 2*time.Hour, true)
	eq(t, p.sortedKeys()[0].id, "late", "按完成时间")
	_, completed := p.rows[panelKey{"rex", "late"}].effective()
	eq(t, completed, true, "读全")
	add("broken", time.Hour, time.Minute, false)
	_, completed = p.rows[panelKey{"rex", "broken"}].effective()
	eq(t, completed, false, "读不全不写完成")
}

// 送不到的事项排最后，也不计进 +N。
func TestPanelGoneItemsLast(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	p.load()
	r := p.rows[p.sel.key]
	gone, here := "task_0123456789ab:O1", "W1"
	r.live.attention = []attentionItem{{Kind: "undelivered", Member: &gone, gone: true}, {Kind: "blocked", Member: &here}}
	_, text := r.classify()
	has(t, text, "W1 受阻", "还能处理的在前")
	hasNot(t, text, "+1", "送不到的不计")
}

// addBlockedW2 在现场里加一个受阻的成员。
func addBlockedW2(r *panelRow) {
	m := *r.member("W1")
	m.Key, m.Status = "W2", "blocked"
	r.live.view.Members = append(r.live.view.Members, m)
}

// 有成员状态读不到时，受阻提示同样不能漏。
func TestPanelBlockedWhileUnknown(t *testing.T) {
	b := newBriefEnv(t)
	r := b.load("W1", "unknown")
	addBlockedW2(r)
	eq(t, group(r), groupUnknown, "分组不变")
	_, shown := r.describe()
	eq(t, strings.Count(shown, "W2 受阻"), 1, shown)
	eq(t, strings.Count(r.needLine().text, "W2 受阻"), 1, r.needLine().text)
	// 要处理的那条已经点名受阻时不再接一遍。
	who := "W2"
	r.live.attention = []attentionItem{{Kind: "blocked", Member: &who}}
	_, shown = r.describe()
	eq(t, strings.Count(shown, "W2 受阻"), 1, shown)
	eq(t, strings.Count(r.needLine().text, "W2 受阻"), 1, r.needLine().text)
}

// 只剩补投者自己能重发的未送达消息时：有人干活才算进行中，全员空闲归空闲并指向补投者。
func TestPanelBriefUnsentIsNotBusy(t *testing.T) {
	for name, c := range map[string]struct {
		status []string
		extra  int // 另外再欠几条
		group  panelGroup
		text   string
		from   string // 补投者，缺省 O1
		mutate func(r *panelRow)
		also   string // 同时要看得到的另一件事
	}{
		"全员空闲":   {group: groupIdle, text: "有消息没送到，到 O1 处理"},
		"成员自己补投": {group: groupIdle, text: "有消息没送到，到 W1 处理", from: "W1"},
		"多条":     {extra: 1, group: groupIdle, text: "2 条没送到，到 O1 处理"},
		"发件人在工作": {status: []string{"O1", "working"}, group: groupBusy, text: "等 O1 补投"},
		"成员状态未知": {status: []string{"W1", "unknown"}, group: groupUnknown, text: "读不到 W1 的状态 · 有消息没送到，到 O1 处理"},
		// 提示写的是谁，回车就去谁那里。
		"别人在工作": {status: []string{"O1", "working"}, group: groupBusy, text: "等 W1 补投", from: "W1"},
		"另有后台等待": {group: groupBusy, text: "等 W1 空下来后自动送达", from: "W1", mutate: func(r *panelRow) {
			r.live.notSent = append(r.live.notSent, notSent{held: true, to: "W1", req: "op/O1-099"})
		}},
		// 现状没确认的成员不算空闲，去处照样写出来。
		// 另有成员受阻：两件事都写出来，去处仍是补投者。
		"另有成员受阻且状态未知": {status: []string{"W1", "unknown"}, group: groupUnknown, text: "到 O1 处理", also: "W2 受阻", mutate: addBlockedW2},
		"另有成员受阻":      {group: groupIdle, text: "有消息没送到，到 O1 处理", also: "W2 受阻", mutate: addBlockedW2},
		"受阻且别人在工作":    {status: []string{"O1", "working"}, group: groupBusy, text: "等 O1 补投", also: "W2 受阻", mutate: addBlockedW2},
		"身份没核实":       {group: groupUnknown, text: "读不到 W1 的状态 · 有消息没送到，到 O1 处理", mutate: func(r *panelRow) { r.member("W1").Binding = "unverified" }},
		"受阻正在复查": {group: groupUnknown, text: "读不到 W1 的状态 · 有消息没送到，到 O1 处理", mutate: func(r *panelRow) {
			r.member("W1").Status, r.checking = "blocked", map[string]bool{"W1": true}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBriefEnv(t)
			b.ask("op/O1-000", "交接：旧活", time.Hour) // 挂着的等回报不盖过没送到
			for i := 0; i <= c.extra; i++ {
				b.append("op", message{At: b.now.Add(-30 * time.Minute).Format(time.RFC3339), Req: fmt.Sprintf("op/O1-%03d", i+1), From: "O1", To: "W1",
					Title: "同步", Delivery: "NOT_SENT", Note: "compacting", Fields: map[string]string{"reply": "async", "execution_request": "op/O1-000"}})
			}
			r := b.load(c.status...)
			for i := range r.live.attention {
				if it := &r.live.attention[i]; it.Kind == "undelivered" {
					it.selfResend, it.from = true, cmp.Or(c.from, "O1") // 假宿主没有可补投的前提，直接给结论
				}
			}
			if c.mutate != nil {
				c.mutate(r)
			}
			g, text := r.classify()
			eq(t, g, c.group, text)
			_, shown := r.describe()
			has(t, shown, c.text, "行里的状态")
			eq(t, len(r.needs()), 0, "不算要用户处理")
			who, n := r.resenders()
			eq(t, r.target(""), cmp.Or(c.from, "O1"), "回车去补投者")
			eq(t, r.target("O1"), "O1", "点选的成员照旧")
			has(t, r.needLine().text, unsentText(who, n), "详情首句与回车同一个人")
			if c.group == groupIdle {
				has(t, b.p.screen(120), c.text, "列表")
			}
			detail := r.needLine().text
			has(t, shown, c.also, "行里的另一件事")
			has(t, detail, c.also, "详情里的另一件事")
			if c.also != "" {
				// 画面上两处都放得下两件事：列表第二行和详情首行。
				eq(t, strings.Count(b.p.screen(120), c.also), 2, b.p.screen(120))
				has(t, b.p.screen(120), shown, "列表第二行是完整的状态句")
				eq(t, strings.Count(detail, c.also), 1, detail)
			} else {
				hasNot(t, shown+detail, "受阻", "没人受阻不写")
			}
		})
	}
}

// 等回报的收件成员 pane 已关：没人会回，不再停在进行中。
func TestPanelBriefWaitingOnClosedPane(t *testing.T) {
	b := newBriefEnv(t)
	b.ask("op/O1-000", "交接：活", time.Hour)
	r := b.load()
	eq(t, group(r), groupBusy, "在册时等回报算进行中")
	closed := true
	for i := range r.live.view.Members {
		if m := &r.live.view.Members[i]; m.Key == "W1" {
			m.PaneClosed = &closed
		}
	}
	g, text := r.classify()
	eq(t, g, groupIdle, text)
}

// 成员已对这条或更晚的请求写过最终回报（不论送达），没在工作时这条不再算他手上的活。
func TestPanelBriefAnsweredIsNotInHand(t *testing.T) {
	for name, c := range map[string]struct {
		report func(b *briefEnv)
		status []string
		inHand bool
	}{
		"回报没送到": {report: func(b *briefEnv) { b.answer("op/O1-000", "DONE", "NOT_SENT", time.Hour) }},
		"已回完更晚的请求": {report: func(b *briefEnv) {
			b.ask("op/O1-001", "交接：后一件", 2*time.Hour)
			b.answer("op/O1-001", "DONE", "SENT", time.Hour)
		}},
		"只回过进度": {report: func(b *briefEnv) {
			b.append("op", message{At: b.now.Add(-time.Hour).Format(time.RFC3339), Req: "op/W1-000P", From: "W1", To: "O1", Title: "进度",
				Delivery: "SENT", Fields: map[string]string{"responds_to": "op/O1-000"}})
		}, inHand: true},
		"回的是别人的请求": {report: func(b *briefEnv) {
			b.append("op", message{At: b.now.Add(-2 * time.Hour).Format(time.RFC3339), Req: "op/O1-005", From: "O1", To: "A1", Title: "审", Delivery: "SENT",
				Fields: map[string]string{"reply": "async"}})
			b.answer("op/O1-005", "DONE", "SENT", time.Hour) // W1 写的，回的却是 A1 的请求
			b.append("op", message{At: b.now.Add(-time.Hour).Format(time.RFC3339), Req: "op/A1-005", From: "A1", To: "O1", Title: "回报",
				Delivery: "SENT", Fields: map[string]string{"status": "DONE", "responds_to": "op/O1-005"}})
		}, inHand: true},
		"又在工作": {report: func(b *briefEnv) { b.answer("op/O1-000", "DONE", "NOT_SENT", time.Hour) }, status: []string{"W1", "working"}, inHand: true},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBriefEnv(t)
			b.ask("op/O1-000", "交接：旧活", 3*time.Hour)
			// 更早的非交接请求同样挂在成员名下。
			b.append("op", message{At: b.now.Add(-200 * time.Minute).Format(time.RFC3339), Req: "op/O1-009", From: "O1", To: "W1", Title: "查一下",
				Delivery: "SENT", Fields: map[string]string{"reply": "async"}})
			c.report(b)
			r := b.load(c.status...)
			_, working := r.doing("W1")
			eq(t, working, c.inHand, "手上的活")
			eq(t, b.p.boardMember(r, "W1").age != "", c.inHand, "做了多久")
			eq(t, b.p.boardMember(r, "O1").what == "在等 W1", c.inHand, "负责人的那一格与“另有几人”")
			eq(t, r.brief().pending, true, "待办口径不变")
			_, _, waits := (&app{}).oldestWaiting(r.disk.team, "W1")
			eq(t, waits, c.status == nil && c.inHand, "status、attention 的停滞起算同一口径")
			note := b.p.boardNote(b.load(append(c.status, "O1", "working")...), groupBusy, "")
			eq(t, slices.ContainsFunc(note.pieces, func(d boardDoing) bool { return d.key == "W1" }), c.inHand, "第二行列出的人（放不下的计入“另有 N 人”）")
			r = b.load(c.status...)
			g, text := r.classify()
			if c.status == nil {
				eq(t, g == groupBusy, c.inHand, "等回报："+text)
				stalled := b.load("W1", "stalled")
				old := time.Now().Add(-time.Hour)
				stalled.member("W1").Stalled.since = old
				eq(t, slices.Contains(stalled.stalled(), "W1"), c.inHand, "停滞推断")
			}
		})
	}
}

// 没送到 Owner 的回报：同一成员对更晚请求的回报已经送到，就和它回的请求一起归旧。
func TestPanelBriefOldReports(t *testing.T) {
	const report = "op/W1-000DONE"
	for name, c := range map[string]struct {
		first, later string // 两条回报的投递结果；later 为空表示后一条还没回
		answers      string // 后一条回报回的请求
		note         string
		toWorker     bool // 后一条是别的成员问的，回报没到 Owner
		resending    bool
		old          bool
	}{
		"后面的回报送到了":    {first: "NOT_SENT", later: "SENT", old: true},
		"只有它自己":       {first: "NOT_SENT"},
		"后一条也没送到":     {first: "NOT_SENT", later: "NOT_SENT"},
		"送到的是更早那条的回报": {first: "NOT_SENT", later: "SENT", answers: "op/O1-009"},
		"后面只回过成员":     {first: "NOT_SENT", later: "SENT", toWorker: true},
		"结果不明":        {first: "UNKNOWN", later: "SENT"},
		"被 hook 拦下":   {first: "NOT_SENT", later: "SENT", note: noteHookBlocked},
		"正在补投":        {first: "NOT_SENT", later: "SENT", resending: true},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBriefEnv(t)
			plain := func(req string, ago time.Duration) {
				b.append("op", message{At: b.now.Add(-ago).Format(time.RFC3339), Req: req, From: "O1", To: "W1", Title: "审查",
					Delivery: "SENT", Fields: map[string]string{"reply": "async"}})
			}
			plain("op/O1-009", 4*time.Hour)
			plain("op/O1-000", 3*time.Hour)
			b.append("op", message{At: b.now.Add(-150 * time.Minute).Format(time.RFC3339), Req: report, From: "W1", To: "O1", Title: "回报",
				Delivery: c.first, Note: c.note, Fields: map[string]string{"status": "DONE", "responds_to": "op/O1-000", "handoff": "h"}})
			b.ask("op/O1-001", "交接：后一件", 2*time.Hour)
			switch {
			case c.toWorker:
				b.append("op", message{At: b.now.Add(-90 * time.Minute).Format(time.RFC3339), Req: "op/W2-000", From: "W2", To: "W1", Title: "问", Delivery: "SENT",
					Fields: map[string]string{"reply": "async"}})
				b.append("op", message{At: b.now.Add(-time.Hour).Format(time.RFC3339), Req: "op/W1-009", From: "W1", To: "W2", Title: "答", Delivery: c.later,
					Fields: map[string]string{"status": "DONE", "responds_to": "op/W2-000"}})
			case c.later != "":
				b.answer(cmp.Or(c.answers, "op/O1-001"), "DONE", c.later, time.Hour)
			}
			if c.resending {
				a := b.p.localApp("rex")
				defer holdFlock(t, a.waiterLockPath("resend-"+report), syscall.LOCK_EX)()
			}
			r := b.load()
			eq(t, r.isOld(report), c.old, "回报归旧")
			eq(t, r.isOld("op/O1-000"), c.old, "它回的请求")
			if c.old {
				eq(t, slices.ContainsFunc(r.needs(), func(it attentionItem) bool { return deref(it.Req) == report }), false, "不再提示")
				has(t, b.p.screen(120), "另有 2 条旧的未结", "详情只写条数")
			}
		})
	}
	// 同一请求两份回报，先登记的后送到：按最晚送达的那次比。
	t.Run("反序补投", func(t *testing.T) {
		b := newBriefEnv(t)
		b.ask("op/O1-000", "交接：旧活", 3*time.Hour)
		b.ask("op/O1-001", "交接：后一件", 2*time.Hour)
		report := func(req, to, delivery string, ago time.Duration) {
			b.append("op", message{At: b.now.Add(-ago).Format(time.RFC3339), Req: req, From: "W1", To: "O1", Title: "回报",
				Delivery: delivery, Fields: map[string]string{"status": "DONE", "responds_to": to, "handoff": "h"}})
		}
		report("op/W1-001a", "op/O1-001", "NOT_SENT", 100*time.Minute)
		report("op/W1-001b", "op/O1-001", "SENT", time.Hour)
		report("op/W1-000", "op/O1-000", "NOT_SENT", 50*time.Minute)
		report("op/W1-001a", "op/O1-001", "SENT", 30*time.Minute)
		r := b.load()
		eq(t, r.isOld("op/W1-000"), true, "之后有送达，旧回报归旧")
		eq(t, group(r), groupDone, "做完了")
	})

	// 只剩归旧的回报时不算待办。
	b := newBriefEnv(t)
	b.ask("op/O1-000", "交接：旧活", 3*time.Hour)
	b.answer("op/O1-000", "DONE", "NOT_SENT", 150*time.Minute)
	eq(t, b.load().brief().pending, true, "还没有更晚的回报")
	b.ask("op/O1-001", "交接：后一件", 2*time.Hour)
	b.answer("op/O1-001", "DONE", "SENT", time.Hour)
	eq(t, b.load().brief().pending, false, "归旧后不算待办")
}

// “回过”只认本轮对这条的有效回报，或严格更晚送达的请求被回过。
func TestPanelBriefAnswerScope(t *testing.T) {
	consult := func(b *briefEnv, task, req string, ago time.Duration) {
		b.append(task, message{At: b.now.Add(-ago).Format(time.RFC3339), Req: req, From: "O1", To: "W1", Title: "咨询",
			Delivery: "SENT", Fields: map[string]string{"reply": "async"}})
	}
	// 回报状态 × 请求状态 × 有无更早未回请求。000 是更早的咨询，001 是回报所答的交接。
	t.Run("矩阵", func(t *testing.T) {
		for _, state := range []string{"有效", "被替换", "已取消", "恢复过"} {
			for _, delivery := range []string{"SENT", "NOT_SENT", "UNKNOWN"} {
				for _, earlier := range []bool{true, false} {
					name := fmt.Sprintf("%s/%s/更早%t", state, delivery, earlier)
					// 送达过的一直算；没送到的只在请求仍有效时算；上一轮写的不算。
					counted := state == "有效" || delivery == "SENT" && state != "恢复过"
					t.Run(name, func(t *testing.T) {
						b := newBriefEnv(t)
						if earlier {
							consult(b, "op", "op/O1-000", time.Hour)
						}
						b.ask("op/O1-001", "交接", 50*time.Minute)
						report := func(status, delivery string, ago time.Duration) {
							b.append("op", message{At: b.now.Add(-ago).Format(time.RFC3339), Req: "op/W1-001" + status, From: "W1", To: "O1", Title: status,
								Delivery: delivery, Fields: map[string]string{"status": status, "responds_to": "op/O1-001", "handoff": "h"}})
						}
						change := func(to string, f map[string]string) {
							b.append("op", message{At: b.now.Add(-30 * time.Minute).Format(time.RFC3339), Req: "op/O1-002", From: "O1", To: to, Title: "改", Delivery: "SENT", Fields: f})
						}
						switch state {
						case "恢复过": // 上一轮的回报，之后受阻、恢复
							if delivery != "SENT" {
								report("DONE", delivery, 45*time.Minute)
							}
							report("BLOCKED", "SENT", 40*time.Minute)
							change("W1", map[string]string{"resumes": "op/W1-001BLOCKED", "execution_request": "op/O1-001", "handoff": "h"})
						default:
							report("DONE", delivery, 45*time.Minute)
							if state == "被替换" {
								change("W2", map[string]string{"reply": "async", "handoff": "h2", "replaces": "op/O1-001"})
							}
							if state == "已取消" {
								change("W1", map[string]string{"reply": "async", "handoff": "h", "cancels": "op/O1-001"})
							}
						}
						r := b.load()
						eq(t, r.spent("op/O1-001"), counted, "本条算回过")
						eq(t, r.spent("op/O1-000"), counted && earlier, "更早那条算回过")
						// 停滞（status、attention 同一来源）：真停工必须报。
						want := ""
						switch {
						case earlier && !counted:
							want = "op/O1-000"
						case state == "已取消" && delivery == "SENT": // 取消请求本身等他确认
							want = "op/O1-002"
						case state == "已取消" && !counted: // 取消还没确认，原请求仍挂着
							want = "op/O1-001"
						case state == "恢复过":
							want = "op/O1-001"
						}
						req, _, _ := (&app{}).stalledFor(r.disk.team, "W1", time.Time{}, b.now)
						eq(t, req, want, "停滞请求")
					})
				}
			}
		}
	})
	t.Run("跨任务同一秒分不清先后", func(t *testing.T) {
		for _, c := range [][2]string{{"aaa/O1-000", "bbb/O1-000"}, {"bbb/O1-000", "aaa/O1-000"}} {
			b := newBriefEnv(t)
			b.ask("aaa/O1-000", "交接：甲", time.Hour)
			b.ask("bbb/O1-000", "交接：乙", time.Hour)
			b.answer(c[0], "DONE", "NOT_SENT", 30*time.Minute) // 没送到：请求仍是 WAITING
			r := b.load()
			eq(t, r.spent(c[1]), false, "同秒的另一条不算回过")
			d, _ := r.doing("W1")
			eq(t, d.req, c[1], "回过的那条不盖住没回的")
		}
	})
	t.Run("同任务同一秒按行序", func(t *testing.T) {
		b := newBriefEnv(t)
		consult(b, "op", "op/O1-000", time.Hour)
		consult(b, "op", "op/O1-001", time.Hour)
		consult(b, "op", "op/O1-002", time.Hour)
		b.answer("op/O1-001", "DONE", "SENT", 30*time.Minute)
		r := b.load()
		eq(t, fmt.Sprint(r.spent("op/O1-000"), r.spent("op/O1-001"), r.spent("op/O1-002")), "true true false", "只有排在前面的算")
	})
	t.Run("恢复后补报的旧回报", func(t *testing.T) {
		b := newBriefEnv(t)
		b.ask("op/O1-000", "交接：甲", time.Hour)
		b.answer("op/O1-000", "BLOCKED", "SENT", 50*time.Minute)
		b.append("op", message{At: b.now.Add(-30 * time.Minute).Format(time.RFC3339), Req: "op/O1-002", From: "O1", To: "W1", Title: "续做：甲", Delivery: "SENT",
			Fields: map[string]string{"resumes": "op/W1-000BLOCKED", "execution_request": "op/O1-000", "handoff": "h"}})
		b.answer("op/O1-000", "BLOCKED", "SENT", 20*time.Minute) // 同一个请求号又报一次
		eq(t, b.load().spent("op/O1-000"), false, "旧回报不算这一轮的")
		b.append("op", message{At: b.now.Add(-10 * time.Minute).Format(time.RFC3339), Req: "op/W1-003", From: "W1", To: "O1", Title: "完成", Delivery: "NOT_SENT",
			Fields: map[string]string{"status": "DONE", "responds_to": "op/O1-000", "handoff": "h", "resume_req": "op/O1-002", "resumes": "op/W1-000BLOCKED"}})
		eq(t, b.load().spent("op/O1-000"), true, "本轮没送到的最终回报算")
	})
	t.Run("别组同号的回报", func(t *testing.T) {
		b := newBriefEnv(t)
		consult(b, "op", "op/O1-000", time.Hour)
		b.append("op", message{At: b.now.Add(-time.Minute).Format(time.RFC3339), Req: "op/W1-000", From: "W1", To: "team_other/O1", Title: "回给别组",
			Delivery: "NOT_SENT", Fields: map[string]string{"status": "DONE", "responds_to": "op/O1-000"}})
		eq(t, b.load().spent("op/O1-000"), false, "不是给请求方的")
	})
	t.Run("最早一条回过时停滞改看下一条", func(t *testing.T) {
		b := newBriefEnv(t)
		for i, id := range []string{"op/O1-000", "op/O1-001", "op/O1-002"} {
			consult(b, "op", id, time.Duration(60-15*i)*time.Minute)
		}
		b.answer("op/O1-001", "DONE", "SENT", 40*time.Minute)
		r := b.load("O1", "working", "W1", "stalled")
		req, since, ok := (&app{}).oldestWaiting(r.disk.team, "W1")
		eq(t, fmt.Sprint(req, ok, since.Equal(b.now.Add(-30*time.Minute))), "op/O1-002true true", "补选没回的，时钟按它的送达")
		r.member("W1").Stalled.Req = req
		n := r.needs() // 条目来自真实采集，不是这里塞的
		eq(t, len(n) == 1 && n[0].Kind == "stalled" && deref(n[0].Req) == req, true, "Owner 在工作时照样看得到")
		has(t, r.needLine().text, "留意：", "详情写出来")
		eq(t, r.target(""), "W1", "回车去停着的人")
	})
}
