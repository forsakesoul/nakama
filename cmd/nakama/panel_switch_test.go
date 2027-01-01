package main

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// switchEnv 是面板已经开着的现场；此后任何宿主命令都记数。
type switchEnv struct {
	t        *testing.T
	f        *panelFake
	child    *fakeChild
	a        *app
	out      *syncBuf
	server   string
	o1, w1   string
	hostCall atomic.Int32
}

func switchSetup(t *testing.T) *switchEnv {
	t.Helper()
	e, f, p, _ := panelRexEnv(t)
	s := &switchEnv{t: t, f: f, o1: memberPane(t, p, "O1"), w1: memberPane(t, p, "W1")}
	fastResident(t)
	t.Setenv("NAKAMA_RUNTIME", "rex")
	s.from(s.o1, "client:mac")
	server, ok := residentServer("rex")
	eq(t, ok, true, "宿主身份")
	d, err := newResidentDir("rex", server)
	if err != nil {
		t.Fatal(err)
	}
	s.server, s.child = server, &fakeChild{t: t, d: d}
	t.Cleanup(s.child.exit)
	f.setHook(func(line string, _ []string) ([]byte, int, bool) {
		if strings.HasPrefix(line, "new Nakama ") {
			f.setSessions(residentLabel)
			defer s.child.start()
		}
		return nil, 0, false
	})
	s.out = &syncBuf{}
	s.a = &app{stdout: s.out, stderr: s.out, root: e.repoRoot, st: newStore()}
	s.full()
	f.setHook(func(string, []string) ([]byte, int, bool) {
		s.hostCall.Add(1)
		return nil, 0, false
	})
	return s
}

func (s *switchEnv) from(pane, client string) {
	s.t.Setenv("NAKAMA_ANCHOR_PANE", pane)
	s.t.Setenv("NAKAMA_CLIENT", client)
}

// run 执行一次命令，返回它新打印的内容。
func (s *switchEnv) run(args ...string) string {
	s.t.Helper()
	before := len(s.out.String())
	if err := s.a.cmdOpenPanel(args); err != nil {
		s.t.Fatal(err, s.out.String())
	}
	return s.out.String()[before:]
}

// full 是完整打开：它打印要切去的位置或留下的原因。
func (s *switchEnv) full() string { s.t.Helper(); return s.run() }

func (s *switchEnv) fast() fastTarget {
	s.t.Helper()
	out := s.run("--host", s.server)
	var x fastTarget
	if err := json.Unmarshal([]byte(out[strings.LastIndex(out, "{"):]), &x); err != nil {
		s.t.Fatal(err, out)
	}
	return x
}

func (s *switchEnv) source() (src residentSource) {
	s.child.d.read("source.json", &src)
	return src
}

// 热路径：登记与完整打开相同，一条宿主命令都不起；面板里再按时回到这台设备上次离开的 pane。
func TestPanelSwitchFast(t *testing.T) {
	s := switchSetup(t)
	var rec residentRecord
	s.child.d.read("record.json", &rec)
	eq(t, s.fast(), fastTarget{Fast: true, Block: rec.Pane, Session: rec.Container}, "进面板")
	eq(t, s.source().Pane+" "+s.source().Client, s.o1+" client:mac", "切进去立刻按 m 用的就是这个")
	// 两台设备交错：各回各的，面板里按不改写来源。
	s.from(s.w1, "client:phone")
	eq(t, s.fast().Block, rec.Pane, "第二台进面板")
	s.from(rec.Pane, "client:mac")
	eq(t, s.fast(), fastTarget{Fast: true, Block: s.o1}, "第一台回去")
	s.from(rec.Pane, "client:phone")
	eq(t, s.fast(), fastTarget{Fast: true, Block: s.w1}, "第二台回去")
	eq(t, s.source().Pane, s.w1, "最近一次进来的 pane")
	eq(t, s.hostCall.Load(), int32(0), "没起 rex: "+s.f.log())
}

// 拿不准就什么都不记、不切，交给完整打开。
func TestPanelSwitchFallsBack(t *testing.T) {
	record := func(s *switchEnv) (r residentRecord) {
		s.child.d.read("record.json", &r)
		return r
	}
	for name, c := range map[string]func(s *switchEnv){
		// 面板崩溃、pane 里只剩 shell：锁没人持着。
		"crashed":      func(s *switchEnv) { s.child.exit() },
		"exiting":      func(s *switchEnv) { s.child.d.write("exit.json", residentRecord{Gen: record(s).Gen}) },
		"bad-mark":     func(s *switchEnv) { writeFile(s.t, s.child.d.path("exit.json"), []byte("{")) },
		"not-ready":    func(s *switchEnv) { s.child.d.write("ready.json", residentRecord{Gen: "older"}) },
		"no-container": func(s *switchEnv) { r := record(s); r.Container = ""; s.child.d.write("record.json", r) },
		"opening-elsewhere": func(s *switchEnv) {
			release, ok, err := s.child.d.lock("start.lock", 0)
			eq(s.t, ok && err == nil, true, "占住 start.lock")
			s.t.Cleanup(release)
		},
		"other-host": func(s *switchEnv) { s.server = "other" },
		"no-host":    func(s *switchEnv) { s.server = "" },
		"not-rex":    func(s *switchEnv) { s.t.Setenv("NAKAMA_RUNTIME", "herdr") },
		// 面板里按、这台设备没有记录过来源：留下的原因由完整打开说。
		"nowhere-back": func(s *switchEnv) { s.from(record(s).Pane, "client:new") },
	} {
		t.Run(name, func(t *testing.T) {
			s := switchSetup(t)
			s.from(s.w1, "client:mac")
			before, _ := os.ReadFile(s.child.d.path("source.json"))
			c(s)
			eq(t, s.fast(), fastTarget{}, "回退")
			after, _ := os.ReadFile(s.child.d.path("source.json"))
			eq(t, string(after), string(before), "来源没动")
			eq(t, s.hostCall.Load(), int32(0), "没起 rex")
		})
	}
}

// 登记来源期间面板开始退出：一个目标都不给。
func TestPanelSwitchExitsWhileRegistering(t *testing.T) {
	for name, exit := range map[string]func(s *switchEnv, gen string){
		"marked": func(s *switchEnv, gen string) { s.child.d.write("exit.json", residentRecord{Gen: gen}) },
		// 标记写不进时面板撤掉就绪记录。
		"ready-removed": func(s *switchEnv, _ string) { os.Remove(s.child.d.path("ready.json")) },
		"lock-released": func(s *switchEnv, _ string) { s.child.exit() },
	} {
		t.Run(name, func(t *testing.T) {
			s := switchSetup(t)
			var rec residentRecord
			s.child.d.read("record.json", &rec)
			s.from(s.w1, "client:mac")
			done := false
			swap(t, &residentRegistered, func() { done = true; exit(s, rec.Gen) })
			eq(t, s.fast(), fastTarget{}, "不给目标")
			eq(t, done, true, "改动确实发生在登记之后")
			eq(t, s.source().Pane, s.w1, "来源已登记，完整打开重做一次也一样")
		})
	}
}

// 来源 pane 关了：热路径只给出它，动作核对不到后走完整打开，留在面板并说明；走两遍也不会改写来源或切回去。
func TestPanelSwitchThenFull(t *testing.T) {
	s := switchSetup(t)
	var rec residentRecord
	s.child.d.read("record.json", &rec)
	s.fast()
	s.from(rec.Pane, "client:mac")
	s.f.close(s.o1)
	eq(t, s.fast().Block, s.o1, "热路径不查它在不在")
	has(t, s.full(), "来源 pane 已关闭", "完整打开说明原因")
	eq(t, s.source().Pane, s.o1, "来源没被面板自己覆盖")
	// 从别处进来时热路径与完整打开记的是同一份。
	s.from(s.w1, "client:mac")
	s.fast()
	first := s.child.d.sources()["client:mac"]
	s.full()
	second := s.child.d.sources()["client:mac"]
	eq(t, second.Pane+" "+second.Client+" "+second.CWD, first.Pane+" "+first.Client+" "+first.CWD, "重做一次一样")
}

func TestPanelSwitchArgs(t *testing.T) {
	s := switchSetup(t)
	eq(t, s.a.cmdOpenPanel([]string{"--host"}) != nil, true, "缺值")
	eq(t, s.a.cmdOpenPanel([]string{"--fast", "x"}) != nil, true, "未知参数")
}

// 面板退出与按键并发：标记写下之后开始的按键都不走热路径。
func TestPanelSwitchWhileExiting(t *testing.T) {
	s := switchSetup(t)
	var rec residentRecord
	s.child.d.read("record.json", &rec)
	var marked atomic.Bool
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				late := marked.Load()
				if got := s.a.switchRunning(s.server); late && got.Fast {
					t.Error("退出标记写下后仍走热路径")
				}
			}
		}()
	}
	if err := s.child.d.write("exit.json", residentRecord{Gen: rec.Gen}); err != nil {
		t.Fatal(err)
	}
	marked.Store(true)
	wg.Wait()
	eq(t, s.a.switchRunning(s.server), fastTarget{}, "退出中")
}

// 热路径切进面板与鼠标点击的衔接：面板读到新来源时进入点击保护期，切换途中的点击不算数。
func TestPanelSwitchFastShieldsClicks(t *testing.T) {
	s := switchSetup(t)
	p := newPanel(&app{stdout: &syncBuf{}, stderr: &syncBuf{}, st: newStore().sub("rex")})
	p.drainOnCleanup(t)
	p.dir, p.sourceAt = s.child.d, s.source().At
	p.followSource()
	eq(t, p.mouse.guard.IsZero(), true, "来源没变不进保护期")
	s.from(s.w1, "client:mac")
	eq(t, s.fast().Fast, true, "走热路径")
	before := panelNow()
	p.followSource()
	eq(t, p.mouse.guard.Before(before.Add(panelClickGuard)), false, "切进来后进入保护期")
}
