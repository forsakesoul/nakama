package rex

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
)

const workingRecord = `{"records":[{"app":"claude-code","state":"working","updated_at":"t1","owner":{"pid":300}}]}`

func backgroundFake() *fake {
	f := newFake(workingRecord)
	f.resp["api call -s S2 block.event -"] = "{}"
	f.resp["send-key -s S2 -b B1 enter"] = ""
	return f
}

func count(f *fake, part string) (n int) {
	for _, c := range f.calls {
		if strings.Contains(c, part) {
			n++
		}
	}
	return n
}

func background(ok bool, evidence func() runtime.Evidence) *runtime.Background {
	return &runtime.Background{PID: 300, Admit: func() bool { return ok }, Evidence: evidence, Done: func() bool { return false }}
}

// 准入之后、粘贴之前：无论此刻的状态词是什么，换了应用、进程或会话登记都零输入。
func TestSubmitBackgroundRechecksAnyState(t *testing.T) {
	for _, c := range []struct {
		name, app, state string
		pid              int
		admit, refused   bool
	}{
		{"已转忙", "claude-code", "working", 300, false, true},
		{"转 idle 且会话不符", "claude-code", "idle", 300, false, true},
		{"转 done 换了进程", "claude-code", "done", 301, true, true},
		{"转 error 换了应用", "codex", "error", 300, true, true},
		{"working 换了进程", "claude-code", "working", 301, true, true},
		{"idle 但仍是同一会话停在提示符", "claude-code", "idle", 300, true, false},
	} {
		f := backgroundFake()
		f.status = []string{fmt.Sprintf(`{"records":[{"app":%q,"state":%q,"updated_at":"t1","owner":{"pid":%d}}]}`, c.app, c.state, c.pid)}
		r := f.rt(nil)
		r.PasteDelay = time.Nanosecond
		out := r.Submit("B1", "hi", runtime.SubmitOpts{Background: background(c.admit, func() runtime.Evidence { return runtime.EvidenceAccepted })})
		typed := count(f, "block.event")+count(f, "send-key") > 0
		if typed == c.refused || c.refused && (out.Kind != runtime.SubmitBlocked || out.Code != "agent_working") {
			t.Errorf("%s: %+v typed=%v", c.name, out, typed)
		}
	}
}

// 停在提示符时状态一直是 working：只认调用方给的证据，不补回车。
func TestSubmitBackgroundEvidence(t *testing.T) {
	for _, c := range []struct {
		name     string
		evidence []runtime.Evidence
		kind     runtime.SubmitKind
		code     string
	}{
		{"accepted", []runtime.Evidence{runtime.EvidencePending, runtime.EvidenceAccepted}, runtime.SubmitSent, ""},
		{"rejected", []runtime.Evidence{runtime.EvidenceRejected}, runtime.SubmitRejected, "hook_blocked"},
		{"lost", []runtime.Evidence{runtime.EvidenceLost}, runtime.SubmitFailed, "evidence_lost"},
		{"pending", []runtime.Evidence{runtime.EvidencePending}, runtime.SubmitFailed, "turn_not_started"},
	} {
		f, rest := backgroundFake(), c.evidence
		next := func() runtime.Evidence {
			v := rest[0]
			if len(rest) > 1 {
				rest = rest[1:]
			}
			return v
		}
		r := f.rt(nil)
		r.PasteDelay = time.Nanosecond
		out := r.WithDeadline(time.Now().Add(300*time.Millisecond)).Submit("B1", "hi", runtime.SubmitOpts{Background: background(true, next)})
		if out.Kind != c.kind || out.Code != c.code || count(f, "send-key") != 1 {
			t.Errorf("%s: %+v enters=%d", c.name, out, count(f, "send-key"))
		}
	}
}

// 到期前开始、到期后才读完的接收照样是送达，但要标出来；到期后不再开始新的读取。
func TestSubmitBackgroundLateEvidence(t *testing.T) {
	for _, c := range []struct {
		first runtime.Evidence
		kind  runtime.SubmitKind
		code  string
	}{
		{runtime.EvidenceAccepted, runtime.SubmitSent, "late"},
		{runtime.EvidencePending, runtime.SubmitFailed, "turn_not_started"},
	} {
		f := backgroundFake()
		r := f.rt(nil)
		r.PasteDelay, r.Poll = time.Nanosecond, time.Minute
		deadline := time.Now().Add(200 * time.Millisecond)
		reads := 0
		next := func() runtime.Evidence {
			reads++
			time.Sleep(time.Until(deadline))
			return c.first
		}
		out := r.WithDeadline(deadline).Submit("B1", "hi", runtime.SubmitOpts{Background: background(true, next)})
		if out.Kind != c.kind || out.Code != c.code || reads != 1 {
			t.Errorf("%+v reads=%d", out, reads)
		}
	}
}

// 同步请求：working 不算答完；确认接收后只等剩下的预算。
func TestSubmitBackgroundSyncBudget(t *testing.T) {
	accepted := func() runtime.Evidence { return runtime.EvidenceAccepted }
	f := backgroundFake()
	bg := background(true, accepted)
	bg.Done = func() bool { return true }
	r := f.rt(nil)
	r.PasteDelay = time.Nanosecond
	if out := r.Submit("B1", "hi", runtime.SubmitOpts{Wait: time.Minute, Background: bg}); out.Kind != runtime.SubmitSent {
		t.Fatalf("答完：%+v", out)
	}
	f = backgroundFake()
	r = f.rt(nil)
	r.PasteDelay = time.Nanosecond
	start := time.Now()
	slow := func() runtime.Evidence {
		if time.Since(start) < 400*time.Millisecond {
			return runtime.EvidencePending
		}
		return runtime.EvidenceAccepted
	}
	out := r.Submit("B1", "hi", runtime.SubmitOpts{Wait: 600 * time.Millisecond, Background: background(true, slow)})
	if took := time.Since(start); out.Kind != runtime.SubmitTimeout || took > 900*time.Millisecond {
		t.Fatalf("应只等余量：%+v after %s", out, took)
	}
}

// 同步请求只认比回车前新的 idle/done：后台准入后宿主可能早已转 idle，那条旧记录不是本条的完成。引擎退出不多等。
func TestSubmitBackgroundSyncIgnoresStaleIdle(t *testing.T) {
	record := func(state, at string) string {
		return fmt.Sprintf(`{"records":[{"app":"claude-code","state":%q,"updated_at":%q,"owner":{"pid":300}}]}`, state, at)
	}
	const t1, t2, t3 = "2026-01-01T00:00:01Z", "2026-01-01T00:00:02Z", "2026-01-01T00:00:03Z"
	for _, c := range []struct {
		name   string
		status []string // 依次为：提交前、回车前、等待中
		kind   runtime.SubmitKind
		early  bool
	}{
		{"回车前就 idle", []string{record("working", t1), record("idle", t2)}, runtime.SubmitTimeout, false},
		{"比回车前旧", []string{record("working", t2), record("working", t2), record("done", t1)}, runtime.SubmitTimeout, false},
		{"本条之后 idle", []string{record("working", t1), record("idle", t2), record("idle", t2), record("idle", t3)}, runtime.SubmitSent, true},
		{"引擎退出", []string{record("working", t1), record("working", t1), `{"records":[]}`}, runtime.SubmitTimeout, true},
	} {
		f := backgroundFake()
		f.status = c.status
		r := f.rt(nil)
		r.PasteDelay = time.Nanosecond
		wait := 600 * time.Millisecond
		if c.early {
			wait = time.Minute
		}
		start := time.Now()
		out := r.Submit("B1", "hi", runtime.SubmitOpts{Wait: wait, Background: background(true, func() runtime.Evidence { return runtime.EvidenceAccepted })})
		if took := time.Since(start); out.Kind != c.kind || c.early && took > 20*time.Second || !c.early && took < wait {
			t.Errorf("%s：%+v after %s", c.name, out, took)
		}
	}
}

// 本地唤醒在一次长间隔里分段查，宿主问询次数不增加。
func TestWaitWakes(t *testing.T) {
	now, slept := time.Unix(0, 0), []time.Duration{}
	f := newFake(workingRecord)
	r := f.rt(nil)
	r.Pace = &Pace{Max: 10 * time.Second, Now: func() time.Time { return now }, Sleep: func(d time.Duration) { now = now.Add(d); slept = append(slept, d) }}
	r.Pace.start = now.Add(-time.Minute)
	r.Wake = func() bool { return len(slept) == 3 }
	if !r.Wait("B1", time.Hour, "idle") || count(f, "program_status") != 1 {
		t.Fatalf("应提前返回且只问一次：%v %v", slept, f.calls)
	}
	for _, d := range slept {
		if d > wakeEvery {
			t.Fatalf("单段 %s", d)
		}
	}
}

// 回车前的基准读不到时，状态词分不出新旧：只认 Done。
func TestSubmitBackgroundSyncWithoutBaseline(t *testing.T) {
	const idle = `{"records":[{"app":"claude-code","state":"idle","updated_at":"2026-01-01T00:00:02Z","owner":{"pid":300}}]}`
	before := strings.Replace(workingRecord, "t1", "2026-01-01T00:00:01Z", 1)
	for name, baseline := range map[string]string{"读失败": "x", "没有记录": `{"records":[]}`} {
		for _, done := range []bool{false, true} {
			f := backgroundFake()
			f.status = []string{before, baseline, idle}
			r := f.rt(nil)
			r.PasteDelay = time.Nanosecond
			bg := background(true, func() runtime.Evidence { return runtime.EvidenceAccepted })
			asked := 0
			bg.Done = func() bool { asked++; return done && asked > 2 }
			wait, want := 200*time.Millisecond, runtime.SubmitTimeout
			if done {
				wait, want = time.Minute, runtime.SubmitSent
			}
			start := time.Now()
			out := r.Submit("B1", "hi", runtime.SubmitOpts{Wait: wait, Background: bg})
			if took := time.Since(start); out.Kind != want || done && took > 20*time.Second {
				t.Errorf("%s done=%v：%+v after %s", name, done, out, took)
			}
		}
	}
}
