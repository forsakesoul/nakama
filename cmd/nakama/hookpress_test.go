package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// retryEnv 是收件人空闲、hook 可开可关的 Rex 编组：被拦的正文折叠留在假输入框里。
type retryEnv struct {
	*shellEnv
	blocking bool
	deaf     bool   // 补按的回车没有留下任何记录
	residue  string // 折叠在输入框里的正文
	box      string // 输入框里显示的内容
	n, keys  int    // 粘贴过几次；收件 pane 收到几次回车
	onSleep  func()
	during   func() // 首次被拒后、补按前的现场改动
}

const boxCursor = "\x1b[0m\x1b[7m \x1b[0m"

func retrySetup(t *testing.T, up ...string) *retryEnv {
	t.Helper()
	s := &retryEnv{shellEnv: shellSetup(t, up...), blocking: true}
	s.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == s.pane {
				b.Prog.State = "done"
			}
		}
	})
	s.status("idle", nil)
	s.install()
	return s
}

// install 让假 Rex 的 pane 像一个带折叠占位符的 Claude 输入框。
func (s *retryEnv) install() {
	t := s.t
	// 探测窗口按真实时间算，夹具默认的 200ms 放不下补按前的等待（等待本身走假时钟）。
	swap(t, &hookProbeWait, time.Minute)
	// 回车由下面的假输入框处理，停在提示符时的默认钩子不再写记录。
	swap(t, &fakeRexBusyEnter, func(*fakeRexBlock) {})
	sleep := waitSleep
	swap(t, &waitSleep, func(d time.Duration) {
		sleep(d)
		if f := s.onSleep; f != nil {
			s.onSleep = nil
			f()
		}
	})
	swap(t, &fakeRexOnCall, func(args []string) {
		args = rexArgs(args)
		switch {
		case args[0] == "send-key" && args[4] == s.pane:
			s.keys++
			if s.deaf && s.input() == "" {
				return
			}
			s.enter(s.input())
		case args[0] == "capture" && args[4] == s.pane:
			box := s.box
			if text := s.input(); text != "" {
				box = s.folded(text, s.n+1)
			}
			if box != "" {
				box += boxCursor
			}
			os.Setenv("NAKAMA_FAKE_REX_SCREEN_TEXT", "────────────────────\n❯\u00a0"+box+"\n────────────────────\n  ? for shortcuts\n")
		}
	})
	t.Setenv("NAKAMA_FAKE_REX_SCREEN", s.pane)
	t.Setenv("NAKAMA_FAKE_REX_SCREEN_TEXT", "")
}

func (s *retryEnv) folded(text string, n int) string {
	return fmt.Sprintf("[Pasted text #%d +%d lines]", n, strings.Count(text, "\n"))
}

// input 是假 Rex 里已粘贴、还没回车的正文。
func (s *retryEnv) input() string {
	var st fakeRexState
	b, _ := os.ReadFile(filepath.Join(s.root, "rex.json"))
	json.Unmarshal(b, &st)
	for _, x := range st.Blocks {
		if x.ID == s.pane {
			return x.Input
		}
	}
	return ""
}

func (s *retryEnv) enter(pasted string) {
	text := pasted
	if pasted == "" {
		if s.residue == "" || s.box != s.folded(s.residue, s.n) {
			return
		}
		text = s.residue
	} else {
		s.n++
	}
	if !s.blocking {
		s.residue, s.box = "", ""
		s.append(userEvent(text))
		return
	}
	s.residue, s.box = text, s.folded(text, s.n)
	s.append(shellBlocked(text))
	// 首次被拒之后的第一次睡眠就是补按前的等待。
	if pasted != "" && s.during != nil {
		s.onSleep, s.during = s.during, nil
	}
}

// launch 同 runWith，给定编组可被并发调用。
func (s *retryEnv) launch(args ...string) (bool, string) {
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: s.repoRoot, st: newStore(), in: bufio.NewReader(strings.NewReader(""))}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	a.spawn = func(string, []string) error { return nil }
	defer a.unlockAll()
	err := a.dispatch(args)
	return err == nil, buf.String()
}

func (s *retryEnv) post(extra ...string) (bool, string) {
	return s.launch(append([]string{"send", "--team", s.id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "派单", "--file", s.body}, extra...)...)
}

// allow 让之后的回车被接收。
func (s *retryEnv) allow() { s.blocking = false }

func (s *retryEnv) resend(extra ...string) (bool, string) {
	return s.launch(append([]string{"send", "--team", s.id, "--from", "O1", "--resend", "op/O1-000"}, extra...)...)
}

func (s *retryEnv) taskDir() string { return filepath.Join(s.team().TaskDir, "op") }

func (s *retryEnv) row(req string) message {
	s.t.Helper()
	m := lastRow(s.taskDir(), req)
	if m == nil {
		s.t.Fatalf("台账没有 %s", req)
	}
	return *m
}

func (s *retryEnv) state() string {
	m := s.row("op/O1-000")
	return m.Delivery + " " + m.Note
}

func (s *retryEnv) pastes() int { return s.allPastes() - s.initPastes }

func (s *retryEnv) setProg(state string) {
	s.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == s.pane {
				b.Prog.State = state
			}
		}
	})
}

func fakeScreen(composer string) {
	os.Setenv("NAKAMA_FAKE_REX_SCREEN_TEXT", "────────────────────\n"+composer+"\n────────────────────\n  ? x\n")
}

// 拦一次后放行：等过之后补按一次就送达；再拦则记 hook_blocked，不按第二次。
func TestHookPressOnce(t *testing.T) {
	for name, c := range map[string]struct {
		prepare func(s *retryEnv)
		state   string
		keys    int
	}{
		"allowed-later": {prepare: func(s *retryEnv) { s.during = s.allow }, state: "SENT ", keys: 2},
		"still-blocked": {state: "NOT_SENT hook_blocked", keys: 2},
		// 停在提示符、只剩后台命令的收件人同样补按。
		"background": {prepare: func(s *retryEnv) {
			s.setProg("working")
			s.status("shell", nil)
			s.during = s.allow
		}, state: "SENT ", keys: 2},
		// 同一批记录里先拒后收算已接收。
		"rejected-then-accepted": {prepare: func(s *retryEnv) {
			s.during = func() {
				text := s.residue
				inner := fakeRexOnCall
				fakeRexOnCall = func(a []string) {
					n := s.keys
					inner(a)
					if s.keys > n {
						s.append(userEvent(text))
					}
				}
			}
		}, state: "SENT ", keys: 2},
		"no-new-record": {prepare: func(s *retryEnv) {
			s.deaf = true
			s.during = func() {}
			swap(s.t, &hookProbeWait, time.Second)
			swap(s.t, &hookPressDelay, 50*time.Millisecond)
		}, state: "UNKNOWN evidence_lost", keys: 2},
		"no-fingerprint": {prepare: func(s *retryEnv) {
			inner := fakeRexOnCall
			fakeRexOnCall = func(a []string) {
				inner(a)
				if b := rexArgs(a); b[0] == "capture" && b[4] == s.pane && s.box != "" {
					fakeScreen("❯\u00a0短正文" + boxCursor)
				}
			}
		}, state: "NOT_SENT hook_blocked", keys: 1},
		"window-too-short": {prepare: func(s *retryEnv) { swap(s.t, &hookProbeWait, 5*time.Second) }, state: "NOT_SENT hook_blocked", keys: 1},
		// 没进补按也要核到记录末尾：首批就先拒后收、框已清空。
		"accepted-before-press": {prepare: func(s *retryEnv) {
			s.afterPaste(func() {
				text := s.residue
				s.residue, s.box = "", ""
				s.append(userEvent(text))
			})
		}, state: "SENT ", keys: 1},
		// 末行正好写到一半：短等一次再读。
		"partial-line-completed": {prepare: func(s *retryEnv) {
			swap(s.t, &hookProbeWait, 5*time.Second)
			rest := ""
			swap(s.t, &hookPartialPause, func() {
				s.write(rest)
				rest = ""
			})
			s.afterPaste(func() {
				line := userEvent(s.residue) + "\n"
				s.write(line[:20])
				rest = line[20:]
			})
		}, state: "SENT ", keys: 1},
		"partial-line-left": {prepare: func(s *retryEnv) {
			swap(s.t, &hookProbeWait, 5*time.Second)
			s.afterPaste(func() { s.write(`{"type":"us`) })
		}, state: "UNKNOWN evidence_lost", keys: 1},
		// 读指纹那一屏慢：截止不顺延，剩下放不下等待就不按。
		"slow-screen": {prepare: func(s *retryEnv) {
			swap(s.t, &hookProbeWait, 4*time.Second)
			swap(s.t, &hookPressDelay, 2*time.Second)
			s.during = s.allow
			s.afterPaste(func() {
				inner, slept := fakeRexOnCall, false
				fakeRexOnCall = func(a []string) {
					if b := rexArgs(a); !slept && b[0] == "capture" && b[4] == s.pane {
						slept = true
						time.Sleep(2500 * time.Millisecond)
					}
					inner(a)
				}
			})
		}, state: "NOT_SENT hook_blocked", keys: 1},
		// 纯工具结果不是输入。
		"tool-result-only": {prepare: func(s *retryEnv) {
			s.during = func() {
				s.allow()
				s.append(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"ok"}]}}`)
			}
		}, state: "SENT ", keys: 2},
	} {
		t.Run(name, func(t *testing.T) {
			s := retrySetup(t)
			if c.prepare != nil {
				c.prepare(s)
			}
			ok, out := s.post("--reply", "async")
			eq(t, ok, c.state == "SENT ", out)
			eq(t, s.state(), c.state, out)
			eq(t, s.keys, c.keys, "回车次数")
			eq(t, s.pastes(), 1, "只粘贴一次")
		})
	}
}

// afterPaste 在首次回车处理完之后插入现场改动。
func (s *retryEnv) afterPaste(f func()) {
	inner, done := fakeRexOnCall, false
	fakeRexOnCall = func(a []string) {
		n := s.n
		inner(a)
		if !done && s.n > n {
			done = true
			f()
		}
	}
}

func (s *retryEnv) write(text string) {
	f, err := os.OpenFile(s.record, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		s.t.Error(err)
		return
	}
	defer f.Close()
	f.WriteString(text)
}

// 同步请求与跨编组不补按，也不重新结算：紧跟着的接收记录不改变首次拒绝的结论。
func TestHookPressScope(t *testing.T) {
	acceptedAfter := func(s *retryEnv) { s.afterPaste(func() { s.append(userEvent(s.residue)) }) }
	t.Run("sync", func(t *testing.T) {
		s := retrySetup(t)
		acceptedAfter(s)
		ok, out := s.post("--reply", "sync")
		eq(t, ok, false, out)
		eq(t, s.state(), "NOT_SENT hook_blocked", out)
		eq(t, s.keys, 1, "回车次数")
	})
	t.Run("cross", func(t *testing.T) {
		s, b, _ := crossRetrySetup(t)
		acceptedAfter(s)
		ok, out := s.launch("send", "--team", s.id, "--task", "op", "--to-team", b, "--title", "跨组", "--file", s.body)
		eq(t, ok, false, out)
		has(t, out, "hook_blocked", "被拦")
		eq(t, s.keys, 1, "回车次数")
	})
}

// 等待期间原请求有了最终回报，这条进度消息就不用送了。
func TestHookPressSettledWhileWaiting(t *testing.T) {
	s := retrySetup(t)
	m := message{Req: "op/W1-001", From: "W1", To: "O1", Delivery: "SENT", Fields: map[string]string{"reply": "async"}}
	if err := os.MkdirAll(s.taskDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	writeLedgerRowTo(t, s.taskDir(), m)
	s.during = func() {
		s.allow()
		done := m
		done.Req, done.From, done.To, done.Fields = "op/O1-009", "O1", "W1", map[string]string{"responds_to": "op/W1-001", "status": "DONE"}
		writeLedgerRowTo(t, s.taskDir(), done)
	}
	_, out := s.post("--reply", "async", "--responds-to", "op/W1-001")
	eq(t, s.keys, 1, "不按键: "+out)
	eq(t, s.state(), "NOT_SENT hook_blocked", out)
}

// 输入门忙过了截止：拿到门也不按，也不再向宿主查询。
func TestHookPressGateBusyPastDeadline(t *testing.T) {
	s := retrySetup(t)
	swap(t, &hookProbeWait, time.Second)
	swap(t, &hookPressDelay, 50*time.Millisecond)
	swap(t, &inputLockWait, 3*time.Second)
	var calls atomic.Int32
	released := make(chan struct{})
	s.during = func() {
		held := make(chan struct{})
		go func() {
			a := &app{st: newStore().sub("rex"), stdout: &syncBuf{}, stderr: &syncBuf{}}
			a.withInputGate(*s.team().role("W1").Identity, func() {
				close(held)
				time.Sleep(1500 * time.Millisecond)
				inner := fakeRexOnCall
				fakeRexOnCall = func(a []string) { calls.Add(1); inner(a) }
				close(released)
			})
		}()
		<-held
		s.allow()
	}
	_, out := s.post("--reply", "async")
	<-released
	eq(t, s.keys, 1, "不按键: "+out)
	eq(t, s.state(), "NOT_SENT hook_blocked", out)
	eq(t, calls.Load(), int32(0), "过期进门后的宿主调用")
}

// 发送总时限按墙上时间已过、waitNow 还落后（电脑睡过）：探测窗口够也不按。
func TestHookPressSubmitDeadlineByWallClock(t *testing.T) {
	s := retrySetup(t)
	s.box = "草稿"
	_, out := s.post("--reply", "async")
	eq(t, s.state(), "NOT_SENT input_draft_or_unknown", out)
	s.box = ""
	s.during = s.allow
	swap(t, &waitNow, func() time.Time { return time.Now().Add(-time.Hour) })
	_, out = s.resend("--wait-idle", "60s")
	eq(t, s.keys, 1, "不按键: "+out)
	eq(t, s.state(), "NOT_SENT hook_blocked", out)
}

// 转交时实际投递人是转交者：补按前它换了代（登记与实测一起换）就不按。
func TestHookPressForwarder(t *testing.T) {
	for name, rebound := range map[string]bool{"same": false, "rebound": true} {
		t.Run(name, func(t *testing.T) {
			s := retrySetup(t, "--workers", "2")
			s.box = "草稿"
			_, out := s.post("--reply", "async")
			eq(t, s.state(), "NOT_SENT input_draft_or_unknown", out)
			s.box = ""
			pane := string(s.team().role("W2").Pane)
			s.rexCaller(pane)
			s.during = func() {
				s.allow()
				if !rebound {
					return
				}
				s.rexEditState(func(st *fakeRexState) {
					for _, b := range st.Blocks {
						if b.ID == pane {
							b.Prog.OwnerPID += 1000
						}
					}
				})
				o, ok := rex.New().Agent(pane)
				tm := s.team()
				before := *tm.role("W2").Identity
				id := identOf(o)
				eq(t, ok && id.complete() && id != before, true, "转交者换代")
				tm.role("W2").Identity = &id
				if err := newStore().sub("rex").save(tm); err != nil {
					t.Fatal(err)
				}
			}
			_, out = s.launch("send", "--team", s.id, "--from", "W2", "--resend", "op/O1-000")
			want, keys := "SENT ", 2
			if rebound {
				want, keys = "NOT_SENT hook_blocked", 1
			}
			eq(t, s.state(), want, out)
			eq(t, s.keys, keys, "回车次数")
		})
	}
}

// 等待期间情况变了：一次键都不按，仍按记录结算。
func TestHookPressRechecks(t *testing.T) {
	other := func(s *retryEnv, fields map[string]string, from, to string) {
		m := s.row("op/O1-000")
		m.Req, m.File, m.Fields, m.From, m.To, m.Delivery, m.Note = "op/W1-009", "", fields, from, to, "SENT", ""
		writeLedgerRowTo(s.t, s.taskDir(), m)
	}
	edit := func(s *retryEnv, f func(tm *Team)) {
		tm := s.team()
		f(tm)
		if err := newStore().sub("rex").save(tm); err != nil {
			s.t.Fatal(err)
		}
	}
	const blocked = "NOT_SENT hook_blocked"
	for name, c := range map[string]struct {
		change func(s *retryEnv)
		state  string
	}{
		"edited":  {func(s *retryEnv) { s.box += "abc" }, blocked},
		"cleared": {func(s *retryEnv) { s.box, s.residue = "", "" }, blocked},
		"dialog": {func(s *retryEnv) {
			inner := fakeRexOnCall
			fakeRexOnCall = func(a []string) {
				inner(a)
				if b := rexArgs(a); b[0] == "capture" && b[4] == s.pane {
					fakeScreen("❯ 1. Yes\n  2. No\nEnter to confirm · Esc to cancel")
				}
			}
		}, blocked},
		"self-submitted": {func(s *retryEnv) {
			s.allow()
			text := s.residue
			s.residue, s.box = "", ""
			s.append(userEvent(text))
		}, "SENT "},
		"other-input":    {func(s *retryEnv) { s.append(userEvent("别的话")) }, "UNKNOWN evidence_lost"},
		"other-rejected": {func(s *retryEnv) { s.append(shellBlocked("别的话")) }, "UNKNOWN evidence_lost"},
		"mixed-input": {func(s *retryEnv) {
			s.append(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"ok"},{"type":"text","text":"别的话"}]}}`)
		}, "UNKNOWN evidence_lost"},
		"record-gone": {func(s *retryEnv) { writeFile(s.t, s.record, []byte("{}\n")) }, "UNKNOWN evidence_lost"},
		"cancelled":   {func(s *retryEnv) { other(s, map[string]string{"cancels": "op/O1-000"}, "O1", "W1") }, blocked},
		"replaced":    {func(s *retryEnv) { other(s, map[string]string{"replaces": "op/O1-000"}, "O1", "W1") }, blocked},
		"answered": {func(s *retryEnv) {
			other(s, map[string]string{"responds_to": "op/O1-000", "status": "DONE"}, "W1", "O1")
		}, blocked},
		"session": {func(s *retryEnv) { edit(s, func(tm *Team) { tm.role("W1").Identity.Session = "other" }) }, blocked},
		"host-session": {func(s *retryEnv) {
			s.rexEditState(func(st *fakeRexState) {
				for _, b := range st.Blocks {
					if b.ID == s.pane {
						b.Prog.OwnerPID++
					}
				}
			})
		}, blocked},
		"busy":                {func(s *retryEnv) { s.setProg("working"); s.status("busy", nil) }, blocked},
		"removed":             {func(s *retryEnv) { edit(s, func(tm *Team) { tm.role("W1").Inited = false }) }, blocked},
		"sender":              {func(s *retryEnv) { edit(s, func(tm *Team) { tm.role("O1").Inited = false }) }, blocked},
		"slept-past-deadline": {func(s *retryEnv) { time.Sleep(1100 * time.Millisecond) }, blocked},
	} {
		t.Run(name, func(t *testing.T) {
			s := retrySetup(t)
			if name == "slept-past-deadline" {
				swap(t, &hookProbeWait, time.Second)
				swap(t, &hookPressDelay, 50*time.Millisecond)
			}
			done := false
			s.during = func() {
				done = true
				c.change(s)
			}
			_, out := s.post("--reply", "async")
			eq(t, done, true, "改动确实发生")
			eq(t, s.keys, 1, "不按键")
			eq(t, s.state(), c.state, out)
		})
	}
}

// 等待不占输入门；此时人工补投只会等原命令结束并报告已送达。
func TestHookPressWaitsOutsideGate(t *testing.T) {
	s := retrySetup(t)
	gate, resent := "unset", make(chan string, 1)
	s.during = func() {
		a := &app{st: newStore().sub("rex"), stdout: &syncBuf{}, stderr: &syncBuf{}}
		gate = a.withInputGate(*s.team().role("W1").Identity, func() {})
		seen := make(chan struct{})
		swap(s.t, &resendSeenHook, func() { close(seen) })
		go func() {
			_, out := s.resend()
			resent <- out
		}()
		<-seen // 它读到在途状态之后才放行
		s.allow()
	}
	ok, out := s.post("--reply", "async")
	eq(t, ok, true, out)
	eq(t, gate, "", "别的请求能进门")
	has(t, <-resent, "原命令已送达", "人工补投")
	eq(t, s.pastes(), 1, "只送达一次")
	eq(t, s.keys, 2, "回车次数")
}

// crossRetrySetup 是 Rex 上两个已授权的编组：a 的 Owner 发给 b 的 Owner。
func crossRetrySetup(t *testing.T) (s *retryEnv, b string, revoke func()) {
	t.Helper()
	clock := time.Now()
	swap(t, &waitNow, func() time.Time { return clock })
	swap(t, &waitSleep, func(d time.Duration) { clock = clock.Add(d) })
	e, a, b, body, _, revoke := rexGrant(t)
	tm, err := newStore().sub("rex").load(b)
	if err != nil {
		t.Fatal(err)
	}
	r := tm.role("O1")
	e.rexCaller(rexPane(e, a, "O1"))
	s = &retryEnv{shellEnv: &shellEnv{tenv: e, t: t, id: a, body: body, pane: string(r.Pane), record: claudeRecord(r, *r.Identity, nil)}, blocking: true}
	s.initPastes = s.allPastes()
	s.install()
	return s, b, revoke
}

func rexArgs(a []string) []string {
	if len(a) > 0 && a[0] == "--autostart=false" {
		return a[1:]
	}
	return a
}

func writeLedgerRowTo(t *testing.T, sub string, m message) {
	t.Helper()
	b, _ := json.Marshal(m)
	f, err := os.OpenFile(filepath.Join(sub, ledgerName), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.Write(append(b, '\n'))
}

// 接回后补投被 hook 拦下：补按回车前复用排队检查，拒绝后改过正文就零按键。
func TestHookPressQueuedRecheck(t *testing.T) {
	for name, c := range map[string]struct {
		changed, stop bool
		keys          int
		state         string
	}{
		"原样":       {keys: 2, state: "SENT "},
		"拒绝后改正文":   {changed: true, keys: 1, state: "NOT_SENT hook_blocked"},
		"复核期间收到停止": {stop: true, keys: 1, state: "NOT_SENT hook_blocked"},
	} {
		t.Run(name, func(t *testing.T) {
			s := retrySetup(t)
			t.Setenv("REX_BLOCK", "")
			s.box = "draft"
			var waiters, none [][]string
			s.runWith(&waiters, "send", "--team", s.id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "派单", "--file", s.body, "--reply", "async")
			s.box = ""
			eq(t, len(waiters), 1, "排队")
			s.during = func() {
				if c.changed {
					writeFile(t, s.row("op/O1-000").File, []byte("另一条\n"))
				} else {
					s.allow()
				}
			}
			a := s.spawnApp(&none)
			var buf syncBuf
			a.stdout, a.stderr = &buf, &buf
			defer a.unlockAll()
			swap(t, &restHook, func(stage string) {
				if c.stop && stage == "press-checked" {
					a.stop.Store(true)
				}
			})
			a.dispatch(waiters[0])
			out := buf.String()
			eq(t, s.keys, c.keys, out) // 第一下是投递本身的回车
			eq(t, s.state(), c.state, out)
		})
	}
}
