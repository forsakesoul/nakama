package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// 后台补投等待期间原请求结清：注明后结束，不投递。
func TestBackgroundResendSkipsSettled(t *testing.T) {
	e, id, body := ccWorkerSetup(t)
	var spawns [][]string
	send := []string{"send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单：x", "--file", body}
	e.runWith(&spawns, append(send, "--reply", "async")...)
	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	e.runWith(&spawns, append(send, "--set", "execution_request=op_x/O1-000")...)
	eq(t, len(spawns), 1, "派生后台补投")
	writeLedgerRow(t, e, id, "op_x", message{Req: "op_x/W1-000", From: "W1", To: "O1", Title: "x", Delivery: "SENT",
		Fields: map[string]string{"status": "DONE", "responds_to": "op_x/O1-000"}})
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	n := e.count("agent", "prompt")
	ok, out := e.runWith(&spawns, spawns[0]...)
	eq(t, ok, true, out)
	has(t, out, "原请求已结清，无需补投", "注明")
	eq(t, e.count("agent", "prompt"), n, "不投递")
}

// TEAM_UPDATE 等待里收件人停在审批对话框：通知一次。
func TestWaitTeamUpdatesNotifiesApproval(t *testing.T) {
	e, id, _ := ccWorkerSetup(t)
	screen := filepath.Join(e.root, "composer.txt")
	writeFile(t, screen, []byte(claudeAsk))
	t.Setenv("FAKE_COMPOSER_FILE", screen)
	a := e.spawnApp(&[][]string{})
	var notes []string
	a.notify = func(title, body string) {
		notes = append(notes, title+" | "+body)
		writeFile(t, screen, nil)
	}
	tm, _ := a.st.load(id)
	tm.role("W1").TeamUpdate = true
	a.save(tm)
	a.unlockAll()
	eq(t, a.waitTeamUpdates(id, updateWait(10*time.Second)), "", "放行后就绪")
	eq(t, len(notes), 1, "通知一次")
}

// 跨编组发送时发件人会话漂移：登记 NOT_SENT，不投递。
func TestCrossSendSenderDriftNotSent(t *testing.T) {
	e, a, b, body := crossSetup(t)
	assignSession(e, a, "O1", "sess-old")
	o := mustLoad(t, a).role("O1")
	e.rowSet(o.Name, string(o.Pane), o.Identity.TerminalID, o.Identity.Kind, "sess-new")
	t.Setenv("HERDR_PANE_ID", string(o.Pane))
	n := e.count("agent", "prompt")
	_, out := e.run("send", "--team", a, "--task", "op", "--to-team", b, "--title", "x", "--file", body)
	has(t, out, "delivery=NOT_SENT", "登记未投递")
	eq(t, e.count("agent", "prompt"), n, "不投递")
}

// driftHost 在补投定下提交期限后把时钟拨过期限。
type driftHost struct {
	runtime.Host
	passed func()
}

func (h driftHost) Agent(target string) (runtime.Agent, bool) {
	h.passed()
	return h.Host.Agent(target)
}

// 补投把等待期限带进投递：过了期限就不提交。
func TestAutoResendPassesDeadlineToDeliver(t *testing.T) {
	e, id, body := ccWorkerSetup(t)
	var spawns [][]string
	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	e.runWith(&spawns, "send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "x", "--file", body)
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	a := e.spawnApp(&spawns)
	var offset time.Duration
	swap(t, &waitNow, func() time.Time { return time.Now().Add(offset) })
	a.rt = driftHost{Host: herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}, passed: func() {
		if !a.submitBy.IsZero() {
			offset = 2 * time.Hour
		}
	}}
	n := e.count("agent", "prompt")
	a.dispatch(spawns[0])
	a.unlockAll()
	eq(t, e.count("agent", "prompt"), n, "过期不提交")
	sub := filepath.Join(mustLoad(t, id).TaskDir, "op_x")
	eq(t, lastRow(sub, "op_x/O1-000").Delivery, "NOT_SENT", "保留未投递")
}

// 后台补投在 Rex 上用放慢的问询节奏。
func TestBackgroundResendUsesSlowPace(t *testing.T) {
	e := newEnv(t)
	e.fakeRexFixture()
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc", "advisor": "none" }, "projects": {} }`)
	e.mustRun("up")
	id, m := e.rexTeam(t)
	e.mustRun("init", "--team", id)
	m = e.rexTeamMap(t, id)
	pane := rexRole(m, "W1")["pane"].(string)
	state := func(s string) {
		e.rexEditState(func(st *fakeRexState) {
			for _, b := range st.Blocks {
				if b.ID == pane {
					b.Prog.State = s
				}
			}
		})
	}
	state("working")
	body := filepath.Join(e.root, "draft.md")
	writeFile(t, body, []byte("正文\n"))
	e.rexCaller(rexRole(m, "O1")["pane"].(string))
	var spawns [][]string
	var poll time.Duration // 首发不等收件人，补投才按一秒问询
	now, resending := time.Now(), false
	var asked []time.Time
	run := func(args []string) error {
		var buf syncBuf
		a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore(), poll: poll}
		a.rt = rex.Runtime{}
		a.spawn = func(_ string, args []string) error { spawns = append(spawns, args); return nil }
		defer a.unlockAll()
		return a.dispatch(args)
	}
	var sleeps []time.Duration
	swap(t, &waitNow, func() time.Time { return now })
	swap(t, &waitSleep, func(d time.Duration) {
		now = now.Add(max(d, time.Millisecond))
		if !resending {
			return
		}
		if sleeps = append(sleeps, d); len(sleeps) == 40 {
			state("idle")
		}
	})
	// 节奏看两次问状态相隔多久：睡眠会分段查本地文件，不等于问一次宿主。
	swap(t, &fakeRexOnCall, func(args []string) {
		if resending && args[len(args)-1] == "program_status" {
			asked = append(asked, now)
		}
	})
	run([]string{"send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "x", "--file", body})
	eq(t, len(spawns), 1, "派生后台补投")
	poll, resending = time.Second, true
	if err := run(spawns[0]); err != nil {
		t.Fatal(err)
	}
	var widest time.Duration
	for i := 1; i < len(asked); i++ {
		widest = max(widest, asked[i].Sub(asked[i-1]))
	}
	eq(t, widest, backgroundPace*time.Second, "后台节奏")
}

// 后台补投在等的时候请求被取消、或收件人被移出编组，下一次核对就结束，不等满期限。
func TestAutoResendStopsWhenUnwanted(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*testing.T, *hookEnv)
		want   string
	}{
		"取消": {func(t *testing.T, h *hookEnv) {
			sub := filepath.Join(mustLoad(t, h.id).TaskDir, "op")
			cancel := *lastRow(sub, "op/O1-000")
			cancel.Req, cancel.Delivery, cancel.Fields = "op/O1-001", "SENT", map[string]string{"cancels": "op/O1-000"}
			if err := (&app{stderr: &syncBuf{}}).appendLedger(sub, cancel); err != nil {
				t.Fatal(err)
			}
		}, "取消、替代或失效"},
		"移除成员": {func(t *testing.T, h *hookEnv) {
			team := mustLoad(t, h.id)
			delete(team.Roles, "A1")
			if err := newStore().save(team); err != nil {
				t.Fatal(err)
			}
		}, "收件人"},
	} {
		t.Run(name, func(t *testing.T) {
			h := advisedSetup(t)
			assignSession(h.tenv, h.id, "A1", "sess-advisor")
			t.Setenv("FAKE_STATUS", "working")
			h.run("send", "--team", h.id, "--from", "O1", "--task", "op", "--to", "A1", "--title", "请审", "--file", h.body)
			eq(t, lastRow(filepath.Join(mustLoad(t, h.id).TaskDir, "op"), "op/O1-000").Delivery, "NOT_SENT", "前置")
			start := time.Now()
			now, changed := start, false
			// 假 herdr 的 agent wait 立即返回：时间随读时钟和停顿一起走。
			advance := func(d time.Duration) {
				now = now.Add(d)
				if !changed && now.Sub(start) > time.Minute {
					changed = true
					c.change(t, h)
				}
			}
			swap(t, &waitNow, func() time.Time { advance(2 * time.Second); return now })
			swap(t, &waitSleep, advance)
			out := h.mustFail("send", "--team", h.id, "--from", "O1", "--resend", "op/O1-000", "--wait-idle", "30m", "--background")
			has(t, out, c.want, "说明原因")
			if waited := now.Sub(start); waited > rexWaitChunk+2*time.Minute {
				t.Fatalf("等了 %v：%s", waited, out)
			}
		})
	}
}

// 自动派出的补投等过原定时长后仍在：收件人一空下来按原编号送一次；累计到上限停手，台账仍是未送达。
// 人工给时长的照旧到时退出。
func TestAutoResendOutlivesBusyRecipient(t *testing.T) {
	for name, c := range map[string]struct {
		compacting, background bool
		cap                    time.Duration
		sent                   bool
	}{
		"一直工作后空闲": {background: true, cap: 24 * time.Hour, sent: true},
		"一直压缩后空闲": {compacting: true, background: true, cap: 24 * time.Hour, sent: true},
		"累计到上限":   {background: true, cap: 10 * time.Minute},
		"人工时长":    {cap: 24 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			h := advisedSetup(t)
			assignSession(h.tenv, h.id, "A1", "sess-advisor")
			swap(t, &awaitingUserCap, c.cap)
			team := mustLoad(t, h.id)
			sub, advisor := filepath.Join(team.TaskDir, "op"), team.role("A1")
			t.Setenv("FAKE_STATUS", "working")
			h.run("send", "--team", h.id, "--from", "O1", "--task", "op", "--to", "A1", "--title", "请审", "--file", h.body)
			eq(t, lastRow(sub, "op/O1-000").Delivery, "NOT_SENT", "前置")
			prompts := len(h.prompts(advisor.Name))
			lock := ""
			if c.compacting {
				key, err := (&app{rt: herdr.Runtime{}}).lockKey(*advisor.Identity)
				if err != nil {
					t.Fatal(err)
				}
				lock = filepath.Join(ltRoot(), "locks", key)
				os.MkdirAll(lock, 0o700)
				t.Setenv("FAKE_STATUS", "idle")
			}
			start := time.Now()
			now, cleared := start, false
			// 假 herdr 的 agent wait 立即返回：时间随读时钟和停顿一起走，45 分钟后收件人空下来。
			advance := func(d time.Duration) {
				if now = now.Add(d); !cleared && now.Sub(start) > 45*time.Minute {
					cleared = true
					os.RemoveAll(lock)
					t.Setenv("FAKE_STATUS", "idle")
				}
			}
			swap(t, &waitNow, func() time.Time { advance(2 * time.Second); return now })
			swap(t, &waitSleep, func(d time.Duration) { advance(max(d, 2*time.Second)) })
			args := []string{"send", "--team", h.id, "--from", "O1", "--resend", "op/O1-000", "--wait-idle", "30m"}
			if c.background {
				args = append(args, "--background")
			}
			ok, out := h.run(args...)
			eq(t, ok, c.sent, out)
			want, more := "NOT_SENT", 0
			if c.sent {
				want, more = "SENT", 1
			} else {
				has(t, out, "timeout", "放弃原因")
				eq(t, cleared, false, "到时就停，不等收件人空下来："+out)
			}
			eq(t, lastRow(sub, "op/O1-000").Delivery, want, out)
			eq(t, len(h.prompts(advisor.Name)), prompts+more, "原编号恰好送一次")
		})
	}
}

func TestPauseStopsOnInterrupt(t *testing.T) {
	sleeps := 0
	swap(t, &waitSleep, func(time.Duration) { sleeps++ })
	a := &app{stderr: &syncBuf{}}
	a.stop.Store(true)
	a.pause(time.Hour)
	eq(t, sleeps, 0, "收到中断就不再停顿")
}
