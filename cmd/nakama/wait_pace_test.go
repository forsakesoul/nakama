package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// waitHost 是只回答等待路径几种查询的 Rex，时钟由 sleep 推进。
type waitHost struct {
	now   time.Time
	calls int
	state func() string // 上报的状态
	draw  func() string // 当前屏幕
}

func (h *waitHost) exec(_ []byte, args ...string) ([]byte, int) {
	h.calls++
	reply := func(v any) ([]byte, int) { b, _ := json.Marshal(v); return b, 0 }
	switch line := strings.Join(args[1:], " "); {
	case strings.HasPrefix(line, "api call target.resolve "):
		return reply(map[string]any{"results": []any{map[string]any{"query": "B1", "status": "resolved",
			"target": map[string]string{"kind": "block", "session_id": "S1", "window_id": "W1", "block_id": "B1"}}}})
	case strings.HasSuffix(line, " program_status"):
		if h.state() == "" {
			return reply(map[string]any{"records": []any{}})
		}
		return reply(map[string]any{"records": []any{map[string]any{"app": "claude-code", "state": h.state(), "updated_at": "t", "owner": map[string]int{"pid": 100}}}})
	case strings.HasSuffix(line, " process"):
		return reply(map[string]any{"child": map[string]any{"pid": 100}})
	case strings.HasSuffix(line, " size"):
		return reply(map[string]int{"rows": 50})
	case strings.HasPrefix(line, "capture "):
		return []byte(h.draw()), 0
	}
	return reply(map[string]any{})
}

// waitEnv 返回一个假时钟下的等待方：收件人是 B1 上的 claude。
func waitEnv(t *testing.T) (*app, *waitHost, *Role, Ident) {
	t.Helper()
	newEnv(t)
	h := &waitHost{now: time.Now(), state: func() string { return "idle" }, draw: func() string { return "" }}
	swap(t, &waitNow, func() time.Time { return h.now })
	swap(t, &waitSleep, func(d time.Duration) { h.now = h.now.Add(max(d, 0)) })
	a := &app{stdout: io.Discard, stderr: io.Discard, poll: time.Second,
		rt: rex.Runtime{Exec: h.exec, OpenFiles: func(int) []string { return nil }, Getenv: func(string) string { return "" }}}
	r := &Role{Name: "B1", Pane: "B1", Engine: "cc"}
	o, ok := a.rt.Agent("B1")
	eq(t, ok, true, "前置：读得到收件人")
	h.calls = 0
	return a, h, r, identOf(o)
}

// 后台补投等 10 分钟，每种挡路原因的宿主调用都不超过 150 次。
func TestWaitRecipientCallBudget(t *testing.T) {
	const window = 10 * time.Minute
	for name, c := range map[string]struct {
		state, screen string
		compacting    bool
		shell         string // 非空：补投按后台准入等待，会话登记是这个状态
		limit         int
	}{
		"working":      {state: "working", limit: 150},
		"草稿":           {state: "idle", screen: "────────\r\n❯\u00a0没打完的字\r\n────────\r\n", limit: 150},
		"对话框":          {state: "idle", screen: claudePerm, limit: 150},
		"blocked":      {state: "blocked", screen: claudePerm, limit: 150},
		"认不出的 blocked": {state: "blocked", screen: "别的画面", limit: 150},
		"压缩窗口":         {state: "idle", compacting: true, limit: 0},
		"持续忙、后台准入开着":   {state: "working", shell: "busy", limit: 150},
		"停在提示符但有草稿":    {state: "working", shell: "shell", screen: "────────\r\n❯\u00a0没打完的字\r\n────────\r\n", limit: 150},
	} {
		t.Run(name, func(t *testing.T) {
			a, h, r, id := waitEnv(t)
			h.state = func() string { return c.state }
			h.draw = func() string { return c.screen }
			if c.compacting {
				key, err := a.lockKey(id)
				if err != nil {
					t.Fatal(err)
				}
				os.MkdirAll(filepath.Join(ltRoot(), "locks", key), 0o700)
			}
			// 对话框期间期限顺延，靠累计上限收尾。
			swap(t, &awaitingUserCap, window)
			if c.shell != "" {
				dir := filepath.Join(os.Getenv("HOME"), ".claude")
				writeFile(t, filepath.Join(dir, "sessions", "100.json"), []byte(fmt.Sprintf(
					`{"pid":100,"sessionId":"s","startedAt":1577836800000,"status":%q,"statusUpdatedAt":%d}`, c.shell, time.Now().UnixMilli())))
				writeFile(t, filepath.Join(dir, "projects", "p", "s.jsonl"), []byte("{}\n"))
				a.rt = rex.Runtime{Exec: h.exec, OpenFiles: func(int) []string { return nil },
					Getenv: func(k string) string { return map[string]string{"CLAUDE_CONFIG_DIR": dir}[k] }}
				o, _ := a.rt.Agent("B1")
				id, h.calls = identOf(o), 0
				eq(t, id.Session, "s", "前置")
			}
			start := h.now
			why := a.waitRecipient(r, id, &waitState{deadline: h.now.Add(window), slow: true, shell: c.shell != ""})
			eq(t, why, "timeout", "放弃原因")
			if got := h.now.Sub(start); got < window || got > window+time.Minute {
				t.Fatalf("等了 %v", got)
			}
			if h.calls > c.limit {
				t.Fatalf("宿主调用 %d 次，上限 %d", h.calls, c.limit)
			}
			t.Logf("宿主调用 %d 次", h.calls)
		})
	}
}

// 挡路的事消失后，一个探测间隔内放行，并做过完整核对。
func TestWaitRecipientProceedsWhenClear(t *testing.T) {
	for name, c := range map[string]struct{ state, screen string }{
		"草稿清掉":    {"idle", "────────\r\n❯\u00a0没打完的字\r\n────────\r\n"},
		"一轮结束":    {"working", ""},
		"对话框答复完了": {"idle", claudePerm},
	} {
		t.Run(name, func(t *testing.T) {
			a, h, r, id := waitEnv(t)
			clearAt := h.now.Add(90 * time.Second)
			done := func() bool { return !h.now.Before(clearAt) }
			h.state = func() string {
				if done() {
					return "idle"
				}
				return c.state
			}
			h.draw = func() string {
				if done() || c.screen == "" {
					return "────────\r\n❯\u00a0\r\n────────\r\n"
				}
				return c.screen
			}
			eq(t, a.waitRecipient(r, id, &waitState{deadline: h.now.Add(10 * time.Minute), slow: true}), "", "可以投递")
			if late := h.now.Sub(clearAt); late < 0 || late > probeEvery*a.poll {
				t.Fatalf("放行晚了 %v", late)
			}
		})
	}
}

// 自动派出的补投：压缩和在忙不耗期限，等过半小时后问得更稀，空下来 30 秒内放行；累计到上限收尾。
// 人工给时长的补投照旧到时即停。
func TestWaitRecipientOutlivesBusy(t *testing.T) {
	const budget, busy = 30 * time.Minute, 3 * time.Hour
	for name, c := range map[string]struct {
		compacting, patient bool
		cap                 time.Duration
		why                 string
		ends                time.Duration // 从开始到返回
		late                int           // 半小时后每 10 分钟的宿主调用上限
	}{
		"在忙":     {patient: true, cap: 24 * time.Hour, ends: busy, late: 40},
		"压缩":     {compacting: true, patient: true, cap: 24 * time.Hour, ends: busy},
		"在忙到上限":  {patient: true, cap: time.Hour, why: "timeout", ends: time.Hour, late: 40},
		"压缩到上限":  {compacting: true, patient: true, cap: time.Hour, why: "timeout", ends: time.Hour},
		"人工时长在忙": {cap: 24 * time.Hour, why: "timeout", ends: budget},
		"人工时长压缩": {compacting: true, cap: 24 * time.Hour, why: "timeout", ends: budget},
	} {
		t.Run(name, func(t *testing.T) {
			a, h, r, id := waitEnv(t)
			swap(t, &awaitingUserCap, c.cap)
			key, err := a.lockKey(id)
			if err != nil {
				t.Fatal(err)
			}
			lock := filepath.Join(ltRoot(), "locks", key)
			if c.compacting {
				os.MkdirAll(lock, 0o700)
			}
			start := h.now
			clearAt := start.Add(busy)
			swap(t, &waitSleep, func(d time.Duration) {
				if h.now = h.now.Add(max(d, 0)); !h.now.Before(clearAt) {
					os.RemoveAll(lock)
				}
			})
			h.state = func() string {
				if !c.compacting && h.now.Before(clearAt) {
					return "working"
				}
				return "idle"
			}
			h.draw = func() string { return "────────\r\n❯\u00a0\r\n────────\r\n" }
			// 记下第二个小时前半段的调用数，量放慢之后的节奏。
			var from, to int
			inner := h.exec
			a.rt = rex.Runtime{OpenFiles: func(int) []string { return nil }, Getenv: func(string) string { return "" },
				Exec: func(in []byte, args ...string) ([]byte, int) {
					out, code := inner(in, args...)
					if at := h.now.Sub(start); at >= 40*time.Minute && at < 50*time.Minute {
						to++
					} else if at < 10*time.Minute {
						from++
					}
					return out, code
				}}
			notified := 0
			why := a.waitRecipient(r, id, &waitState{deadline: start.Add(budget), slow: true, patient: c.patient,
				onAwait: func() { notified++ }})
			eq(t, why, c.why, "放弃原因")
			eq(t, notified, 0, "忙和压缩不是等用户")
			if got := h.now.Sub(start); got < c.ends || got > c.ends+30*time.Second {
				t.Fatalf("%v 后返回，应在 %v 起 30 秒内", got, c.ends)
			}
			if to > c.late && c.patient {
				t.Fatalf("放慢后 10 分钟调用 %d 次，上限 %d", to, c.late)
			}
			t.Logf("10 分钟宿主调用：开头 %d，放慢后 %d", from, to)
		})
	}
}

// 单项探测和 Wait 都看不到成员没了：记录消失后在一个 rexWaitChunk 内放弃。
func TestWaitRecipientNoticesGone(t *testing.T) {
	for name, c := range map[string]struct {
		state, screen string
		within        time.Duration
	}{
		"单项探测中": {"idle", "────────\r\n❯\u00a0没打完的字\r\n────────\r\n", rexWaitChunk + time.Minute},
		"等状态中":  {"working", "", 2 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			a, h, r, id := waitEnv(t)
			goneAt := h.now.Add(time.Minute)
			h.state = func() string {
				if h.now.Before(goneAt) {
					return c.state
				}
				return ""
			}
			h.draw = func() string { return c.screen }
			eq(t, a.waitRecipient(r, id, &waitState{deadline: h.now.Add(time.Hour), slow: true}), "recipient_not_found", "放弃原因")
			if late := h.now.Sub(goneAt); late > c.within {
				t.Fatalf("发现晚了 %v", late)
			}
		})
	}
}

// deadWaitHost 是 Wait 立即失败的 Herdr，收件人一直在工作。
type deadWaitHost struct {
	runtime.Host
	agent   runtime.Agent
	waits   int
	longest time.Duration
	runaway func() // 次数远超上限时叫停，免得假时钟不走、用例空转
}

func (h *deadWaitHost) Agent(string) (runtime.Agent, bool) { return h.agent, true }

func (h *deadWaitHost) Wait(_ string, d time.Duration, _ ...string) bool {
	h.waits, h.longest = h.waits+1, max(h.longest, d)
	if h.waits > 1000 && h.runaway != nil {
		h.runaway()
	}
	return false
}

// working 分支的 Wait 失败时要停一下，不能连续起子进程；自动派出的补投不论失败多快多慢，都在固定的最晚时刻收尾。
func TestWaitRecipientWorkingWaitFails(t *testing.T) {
	t.Run("Herdr", func(t *testing.T) {
		a, fake, r, _ := waitEnv(t)
		h := &deadWaitHost{Host: herdr.Runtime{}, agent: runtime.Agent{PaneID: "B1", TerminalID: "T1", Kind: "claude", Session: "s", Status: "working"}, runaway: func() { a.stop.Store(true) }}
		a.rt = h
		why := a.waitRecipient(r, identOf(h.agent), &waitState{deadline: fake.now.Add(10 * time.Minute)})
		eq(t, why, "timeout", "放弃原因")
		eq(t, h.longest, time.Minute, "Herdr 单次等待仍是一分钟")
		if h.waits > 121 {
			t.Fatalf("Wait 了 %d 次", h.waits)
		}
	})
	for name, c := range map[string]struct {
		patient       bool
		call, process time.Duration // 每次宿主调用、查进程那一次花的时间
		ends          time.Duration
		waits         int // program_status 上限
	}{
		"Rex 立即失败":      {call: 10 * time.Millisecond, ends: 10 * time.Minute, waits: 300},
		"Rex 立即失败，自动补投": {patient: true, call: 10 * time.Millisecond, ends: time.Hour, waits: 1600},
		"Rex 慢失败，自动补投":  {patient: true, call: time.Millisecond, process: 2 * time.Second, ends: time.Hour, waits: 4000},
	} {
		t.Run(name, func(t *testing.T) {
			a, h, r, id := waitEnv(t)
			swap(t, &awaitingUserCap, time.Hour)
			h.state = func() string { return "working" }
			start, asked := h.now, 0
			rx := a.rt.(rex.Runtime)
			rx.Exec = func(in []byte, args ...string) ([]byte, int) {
				h.now = h.now.Add(c.call)
				switch line := strings.Join(args, " "); {
				case strings.HasSuffix(line, " process"):
					h.now = h.now.Add(c.process)
				case strings.HasSuffix(line, " program_status"):
					// 查收件人那次答得上，紧接着 Wait 里那次失败。
					if asked++; asked%2 == 0 {
						return nil, 1
					}
				}
				if h.now.Sub(start) > 2*time.Hour || asked > c.waits {
					a.stop.Store(true) // 停不下来时别让用例空转
				}
				return h.exec(in, args...)
			}
			a.rt = rx
			ws := &waitState{deadline: start.Add(10 * time.Minute), slow: true, patient: c.patient}
			eq(t, a.waitRecipient(r, id, ws), "timeout", "放弃原因")
			if got := h.now.Sub(start); got < c.ends || got > c.ends+10*time.Second {
				t.Fatalf("%v 后返回，应在 %v", got, c.ends)
			}
			if asked > c.waits {
				t.Fatalf("问了 %d 次，上限 %d", asked, c.waits)
			}
		})
	}
}

// 忙完只多给一次一分钟，且不越过最晚时刻。
func TestWaitRecipientGraceAfterBusy(t *testing.T) {
	const budget = 10 * time.Second
	for name, c := range map[string]struct {
		cap, idleAt time.Duration
		draft       bool // 忙完停在草稿
		why         string
		ends        time.Duration
	}{
		"忙完有草稿": {cap: time.Hour, idleAt: 10 * time.Minute, draft: true, why: "timeout", ends: 11 * time.Minute},
		"贴着上限":  {cap: 10*time.Minute + 20*time.Second, idleAt: 10 * time.Minute, draft: true, why: "timeout", ends: 10*time.Minute + 20*time.Second},
		"忙完可投":  {cap: time.Hour, idleAt: 10 * time.Minute, ends: 10 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			a, h, r, id := waitEnv(t)
			swap(t, &awaitingUserCap, c.cap)
			start := h.now
			h.state = func() string {
				if h.now.Sub(start) < c.idleAt {
					return "working"
				}
				return "idle"
			}
			h.draw = func() string {
				if c.draft {
					return "────────\r\n❯\u00a0没打完的字\r\n────────\r\n"
				}
				return "────────\r\n❯\u00a0\r\n────────\r\n"
			}
			ws := &waitState{deadline: start.Add(budget), slow: true, patient: true}
			eq(t, a.waitRecipient(r, id, ws), c.why, "放弃原因")
			if got := h.now.Sub(start); got < c.ends || got > c.ends+30*time.Second {
				t.Fatalf("%v 后返回，应在 %v", got, c.ends)
			}
			if ws.deadline.After(start.Add(c.cap)) {
				t.Fatalf("期限越过最晚时刻 %v", ws.deadline.Sub(start.Add(c.cap)))
			}
		})
	}
}

// 同一次补投重进等待时沿用节奏；codex_active 消失后单项探测放行。
func TestWaitPaceKeptAndCodexProbe(t *testing.T) {
	a, h, r, id := waitEnv(t)
	h.draw = func() string { return "────────\r\n❯\u00a0\r\n────────\r\n" }
	ws := &waitState{deadline: h.now.Add(time.Minute), slow: true}
	eq(t, a.waitRecipient(r, id, ws), "", "可以投递")
	pace := ws.pace
	eq(t, pace != nil, true, "有节奏")
	a.waitRecipient(r, id, ws)
	eq(t, ws.pace, pace, "节奏沿用")
	o, _ := a.rt.Agent("B1")
	eq(t, a.probeBlocked("codex_active", o, id), true, "已不在处理则放行")
}

// 末秒才拿到锁也不越过期限提交：台账不出现 in-flight，也不向收件人输入。
func TestDeliverPastDeadlineDoesNotSubmit(t *testing.T) {
	e, id, body := sendSetup(t, false)
	e.mustRun("send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "x", "--file", body, "--no-deliver")
	a := &app{stdout: io.Discard, stderr: io.Discard, st: newStore(), root: e.repoRoot}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	team, err := a.st.load(id)
	if err != nil {
		t.Fatal(err)
	}
	sub, _, err := a.taskSubdir(team, "op", false)
	if err != nil {
		t.Fatal(err)
	}
	m := lastRow(sub, "op/O1-000")
	before := len(readLedger(sub))
	a.submitBy = time.Now().Add(-time.Second)
	delivery, note := a.deliver(team, sub, m, false)
	eq(t, delivery+" "+note, "NOT_SENT timeout", "放弃")
	eq(t, len(readLedger(sub)), before, "不写在途记录")
}

// 请求取消或成员移除单项探测看不到：working 与 blocked 都在一个 rexWaitChunk 内回头核对。
func TestWaitRecipientStopsWhenUnwanted(t *testing.T) {
	for name, c := range map[string]struct{ state, screen string }{
		"working": {"working", ""},
		"草稿":      {"idle", "────────\r\n❯\u00a0没打完的字\r\n────────\r\n"},
		"对话框":     {"blocked", claudePerm},
	} {
		t.Run(name, func(t *testing.T) {
			a, h, r, id := waitEnv(t)
			h.state = func() string { return c.state }
			h.draw = func() string { return c.screen }
			cancelAt := h.now.Add(time.Minute)
			ws := &waitState{deadline: h.now.Add(30 * time.Minute), slow: true, wanted: func() bool { return h.now.Before(cancelAt) }}
			eq(t, a.waitRecipient(r, id, ws), waitUnwanted, "放弃原因")
			if late := h.now.Sub(cancelAt); late > rexWaitChunk+time.Minute {
				t.Fatalf("发现晚了 %v", late)
			}
		})
	}
}

// 停止信号在下一个问询间隙就发现，不等五分钟一块等完。
func TestWaitRecipientStopsOnSignal(t *testing.T) {
	for name, c := range map[string]struct {
		state, screen string
		within        time.Duration
	}{
		"working":      {"working", "", 5 * time.Second},
		"认不出的 blocked": {"blocked", "别的画面", 5 * time.Second},
		"草稿":           {"idle", "────────\r\n❯\u00a0没打完的字\r\n────────\r\n", 30 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			a, h, r, id := waitEnv(t)
			h.state = func() string { return c.state }
			h.draw = func() string { return c.screen }
			stopAt := h.now.Add(time.Minute)
			swap(t, &waitSleep, func(d time.Duration) {
				if h.now = h.now.Add(max(d, 0)); !h.now.Before(stopAt) {
					a.stop.Store(true)
				}
			})
			eq(t, a.waitRecipient(r, id, &waitState{deadline: h.now.Add(time.Hour), slow: true}), "interrupted", "放弃原因")
			if late := h.now.Sub(stopAt); late > c.within {
				t.Fatalf("发现晚了 %v", late)
			}
		})
	}
}

// silentHost：成员观测不到，并且这一问就耗过了期限。
type silentHost struct {
	runtime.Host
	now  *time.Time
	gone bool
}

func (h silentHost) Agent(string) (runtime.Agent, bool) {
	*h.now = h.now.Add(time.Hour)
	return runtime.Agent{}, false
}
func (h silentHost) Occupancy(string) (string, string) { return "", "" }
func (h silentHost) PaneGone(string) bool              { return h.gone }

// 超时要决定排队记录去留时，当场再看一眼收件人：读不到或已经可以投递就留着记录，读到了仍不能投递才清理。
func TestWaitRecipientTimeoutLastLook(t *testing.T) {
	const draft = "────────\r\n❯\u00a0没打完的字\r\n────────\r\n"
	const empty = "────────\r\n❯\u00a0\r\n────────\r\n"
	// 问询探测每 15 个轮询间隔一次：期限只比它多一点，第二次读屏耗掉 300ms 就跨过期限。
	const edge = 15*time.Second + 250*time.Millisecond
	never := func(int) bool { return false }
	first := func(n int) bool { return n == 1 }
	second := func(n int) bool { return n == 2 }
	fromSecond := func(n int) bool { return n >= 2 }
	all := func(int) bool { return true }
	type scene struct {
		state, app, screen string
		window             time.Duration
		fails              func(read int) bool // 第几次读屏失败
		slowSecond         bool
		lost, back         time.Duration // 状态问询从 lost 起失败，back 起恢复（0 表示不恢复）
		freed              bool          // 到期限时输入框已空
		restarted          string        // 收尾前收件人所在的编组发生了什么
		kept               bool
	}
	for name, c := range map[string]scene{
		"一直读得到":            {state: "blocked", screen: "别的画面", fails: never},
		"中途一次读不到":          {state: "blocked", screen: "别的画面", fails: first},
		"屏幕一直读不到":          {state: "blocked", screen: "别的画面", fails: all, kept: true},
		"状态问询持续失联":         {state: "blocked", screen: "别的画面", window: 30 * time.Minute, fails: never, lost: 26 * time.Minute, kept: true},
		"状态问询中途恢复":         {state: "blocked", screen: "别的画面", window: 30 * time.Minute, fails: never, lost: 26 * time.Minute, back: 29 * time.Minute},
		"授权框探测失败、最后读得到":    {state: "blocked", screen: claudePerm, window: 250 * time.Millisecond, fails: second, slowSecond: true},
		"授权框从探测起读不到":       {state: "blocked", screen: claudePerm, window: 250 * time.Millisecond, fails: fromSecond, slowSecond: true, kept: true},
		"草稿从探测起读不到":        {state: "idle", screen: draft, window: edge, fails: fromSecond, slowSecond: true, kept: true},
		"codex 在处理从探测起读不到": {state: "idle", app: "codex", screen: "• Planning (3s • esc to interrupt)", window: edge, fails: fromSecond, slowSecond: true, kept: true},
		"超时前只换了终端":         {state: "blocked", screen: "别的画面", fails: never, restarted: "terminal", kept: true},
		"超时前会话也换了":         {state: "blocked", screen: "别的画面", fails: never, restarted: "session"},
		"最后一眼已经空闲":         {state: "idle", screen: draft, window: 10 * time.Second, fails: never, freed: true, kept: true},
	} {
		t.Run(name, func(t *testing.T) {
			// wait 按同一现场等一次，返回等待方、等待状态和宿主调用次数。
			wait := func(t *testing.T, record bool) (*app, *waitState, int) {
				a, h, r, id := waitEnv(t)
				swap(t, &awaitingUserCap, max(c.window, 10*time.Minute)) // 对话框顺延期限，靠累计上限收尾
				start, reads := h.now, 0
				window := cmp.Or(c.window, 10*time.Minute)
				h.state = func() string { return c.state }
				h.draw = func() string {
					if c.freed && h.now.Sub(start) >= window {
						return empty
					}
					return c.screen
				}
				rx := a.rt.(rex.Runtime)
				rx.Exec = func(in []byte, args ...string) ([]byte, int) {
					if since := h.now.Sub(start); args[len(args)-1] == "program_status" && c.lost > 0 && since >= c.lost && (c.back == 0 || since < c.back) {
						h.calls++
						return nil, 1
					}
					if args[1] == "capture" {
						reads++
						if reads == 2 && c.slowSecond {
							h.now = h.now.Add(300 * time.Millisecond)
						}
						if c.fails(reads) {
							h.calls++
							return nil, 1
						}
					}
					out, code := h.exec(in, args...)
					if c.app != "" {
						out = bytes.ReplaceAll(out, []byte("claude-code"), []byte(c.app))
					}
					return out, code
				}
				a.rt = rx
				if c.app != "" {
					o, ok := a.rt.Agent("B1")
					eq(t, ok, true, "读收件人")
					id = identOf(o)
					eq(t, id.Kind, c.app, "引擎")
				}
				h.calls = 0
				ws := &waitState{deadline: start.Add(window), slow: true, patient: true, record: record}
				eq(t, a.waitRecipient(r, id, ws), "timeout", "放弃原因")
				return a, ws, h.calls
			}
			var plain int
			t.Run("无记录", func(t *testing.T) {
				a, _, calls := wait(t, false)
				plain = calls
				eq(t, a.readFailed || a.keepQueued, false, "前台等待不判断记录去留")
			})
			a, ws, calls := wait(t, true)
			if calls <= plain {
				t.Fatalf("有记录时才多看一眼：%d 次调用，无记录 %d 次", calls, plain)
			}
			e, id, _, _ := queuedUp(t)
			if c.restarted != "" {
				e.rexRestartPids()
			}
			if c.restarted == "session" {
				e.rexSetAgent(rexPane(e, id, "W1"), "other-session")
			}
			st := queuedState(t)
			st.useRuntime("rex")
			team, err := st.st.load(id)
			eq(t, err, nil, "读编组")
			q, ok := st.readQueued(id, queuedReq)
			eq(t, ok, true, "记录")
			st.readFailed, st.keepQueued = a.readFailed, a.keepQueued
			st.settleResend(team, filepath.Join(team.TaskDir, "op_x"), q, ws.deadline, ws.started)
			eq(t, hasRecord(t, id), c.kept, "记录去留")
		})
	}
	for name, gone := range map[string]bool{"观测不到": false, "确认退出": true} {
		t.Run(name, func(t *testing.T) {
			a, h, r, id := waitEnv(t)
			a.rt = silentHost{a.rt, &h.now, gone}
			eq(t, a.waitRecipient(r, id, &waitState{deadline: h.now.Add(10 * time.Minute), record: true}), "timeout", "放弃原因")
			eq(t, a.readFailed, !gone, "是否记读失败")
		})
	}
}
