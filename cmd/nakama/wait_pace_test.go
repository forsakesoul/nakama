package main

import (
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
}

func (h *deadWaitHost) Agent(string) (runtime.Agent, bool) { return h.agent, true }

func (h *deadWaitHost) Wait(_ string, d time.Duration, _ ...string) bool {
	h.waits, h.longest = h.waits+1, max(h.longest, d)
	return false
}

// working 分支的 Wait 立即失败时要停一下，不能连续起子进程。
func TestWaitRecipientWorkingWaitFails(t *testing.T) {
	a, fake, r, _ := waitEnv(t)
	h := &deadWaitHost{Host: herdr.Runtime{}, agent: runtime.Agent{PaneID: "B1", TerminalID: "T1", Kind: "claude", Session: "s", Status: "working"}}
	a.rt = h
	why := a.waitRecipient(r, identOf(h.agent), &waitState{deadline: fake.now.Add(10 * time.Minute)})
	eq(t, why, "timeout", "放弃原因")
	eq(t, h.longest, time.Minute, "Herdr 单次等待仍是一分钟")
	if h.waits > 121 {
		t.Fatalf("Wait 了 %d 次", h.waits)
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
