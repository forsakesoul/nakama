package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// 常驻面板：选设备可能停在提示上，切焦点时 start.lock 必须已经放开。
func TestResidentReleasesLockBeforeFocus(t *testing.T) {
	_, f, child, a, out := residentRex(t)
	checked := false
	inner := f.hook
	f.hook = func(line string, args []string) ([]byte, int, bool) {
		if strings.HasPrefix(line, "api call client.perform ") {
			release, ok, err := child.d.lock("start.lock", 0)
			eq(t, ok && err == nil, true, "start.lock 已放开")
			if ok {
				release()
			}
			checked = true
		}
		if inner != nil {
			return inner(line, args)
		}
		return nil, 0, false
	}
	if handled, err := a.openResident(nil); !handled || err != nil {
		t.Fatal(handled, err, out.String())
	}
	eq(t, checked, true, "切过焦点："+f.log())
}

// 来源最多记 sourcesKept 台，丢最旧的。
func TestResidentSourcesCapped(t *testing.T) {
	d := residentDir(t.TempDir())
	for i := range sourcesKept + 2 {
		if err := d.remember(residentSource{Client: "c" + string(rune('a'+i)), At: int64(i + 1)}); err != nil {
			t.Fatal(err)
		}
	}
	all := d.sources()
	eq(t, len(all), sourcesKept, "上限")
	_, first := all["ca"]
	_, second := all["cb"]
	eq(t, first || second, false, "丢最旧的")
}

// 状态目录经软链且还不存在时，前后两次要算出同一个面板目录。
func TestResidentDirStableBeforeStateExists(t *testing.T) {
	real, link := t.TempDir(), filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERDR_PLUGIN_STATE_DIR", filepath.Join(link, "state"))
	first, err := newResidentDir("rex", "s")
	if err != nil {
		t.Fatal(err)
	}
	second, err := newResidentDir("rex", "s")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, second, first, "同一目录")
}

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
	eq(t, a.waitTeamUpdates(id, 10*time.Second), "", "放行后就绪")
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
