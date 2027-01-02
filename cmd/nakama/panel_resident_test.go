package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
)

type fakeChild struct {
	t       *testing.T
	d       residentDir
	release func()
	starts  int
}

// start 模拟面板进程启动：持锁并写就绪。
func (c *fakeChild) start() {
	var rec residentRecord
	if err := c.d.read("record.json", &rec); err != nil {
		c.t.Error(err)
		return
	}
	release, ok, err := c.d.lock("live.lock", 0)
	if !ok || err != nil {
		c.t.Error("面板锁应空闲", err)
		return
	}
	c.release, c.starts = release, c.starts+1
	c.d.write("ready.json", residentRecord{Gen: rec.Gen})
}

func (c *fakeChild) exit() {
	if c.release != nil {
		c.release()
		c.release = nil
	}
}

func fastResident(t *testing.T) {
	swap(t, &residentReadyWait, 300*time.Millisecond)
	swap(t, &residentPoll, time.Millisecond)
	swap(t, &residentExe, func() (string, error) { return "/opt/nakama", nil })
}

func residentRex(t *testing.T) (*tenv, *panelFake, *fakeChild, *app, *syncBuf) {
	t.Helper()
	e, f, p, _ := panelRexEnv(t)
	fastResident(t)
	t.Setenv("NAKAMA_RUNTIME", "rex")
	t.Setenv("NAKAMA_ANCHOR_PANE", memberPane(t, p, "O1"))
	d, err := newResidentDir("rex", "")
	if err != nil {
		t.Fatal(err)
	}
	if server, ok := residentServer("rex"); ok {
		d, _ = newResidentDir("rex", server)
	}
	child := &fakeChild{t: t, d: d}
	t.Cleanup(child.exit)
	var mu sync.Mutex
	f.setHook(func(line string, args []string) ([]byte, int, bool) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasPrefix(line, "new Nakama "):
			f.setSessions(residentLabel)
			defer child.start()
		case strings.HasPrefix(line, "send ") && strings.Contains(line, "-b B90"):
			f.set(func() { f.calls = append(f.calls, "relaunch") })
			child.start()
			return nil, 0, true
		}
		return nil, 0, false
	})
	var out syncBuf
	a := &app{stdout: &out, stderr: &out, root: e.repoRoot, st: newStore()}
	return e, f, child, a, &out
}

func countCalls(f *panelFake, prefix string) (n int) {
	for _, c := range f.logged() {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func TestPanelResidentRex(t *testing.T) {
	open := func(t *testing.T, a *app, out *syncBuf) {
		t.Helper()
		if handled, err := a.openResident(nil); !handled || err != nil {
			t.Fatal(handled, err, out.String())
		}
	}
	t.Run("开两次只建一个", func(t *testing.T) {
		_, f, child, a, out := residentRex(t)
		open(t, a, out)
		open(t, a, out)
		eq(t, countCalls(f, "new Nakama"), 1, f.log())
		eq(t, child.starts, 1, "只启动一次")
		for _, want := range []string{"--shell=none", "--env HERDR_PLUGIN_STATE_DIR=", "-- /opt/nakama panel-resident --gen "} {
			has(t, f.log(), want, "启动方式")
		}
		eq(t, countCalls(f, "perform "), 2, "两次都切过去："+f.log())
		eq(t, countCalls(f, "focus "), 2, f.log())
	})
	t.Run("同时打开两次", func(t *testing.T) {
		_, f, child, a, out := residentRex(t)
		b := &app{stdout: out, stderr: out, root: a.root, st: a.st}
		var wg sync.WaitGroup
		for _, x := range []*app{a, b} {
			wg.Add(1)
			go func() { defer wg.Done(); x.openResident(nil) }()
		}
		wg.Wait()
		eq(t, countCalls(f, "new Nakama"), 1, f.log())
		eq(t, child.starts, 1, out.String())
	})
	t.Run("宿主重启后在空 shell 里重新启动", func(t *testing.T) {
		_, f, child, a, out := residentRex(t)
		open(t, a, out)
		child.exit()
		open(t, a, out)
		eq(t, countCalls(f, "new Nakama"), 1, "不新建："+f.log()+out.String())
		eq(t, countCalls(f, "relaunch"), 1, f.log())
	})
	t.Run("pane 已不在则新建", func(t *testing.T) {
		_, f, child, a, out := residentRex(t)
		open(t, a, out)
		child.exit()
		f.close("B90")
		open(t, a, out)
		eq(t, countCalls(f, "new Nakama"), 2, f.log()+out.String())
	})
	t.Run("记录损坏", func(t *testing.T) {
		_, f, child, a, out := residentRex(t)
		open(t, a, out)
		writeFile(t, child.d.path("record.json"), []byte("{"))
		_, err := a.openResident(nil)
		eq(t, err != nil, true, "面板活着时不新建："+out.String())
		has(t, out.String(), "核对不到", "说明")
		eq(t, countCalls(f, "new Nakama"), 1, f.log())
		child.exit()
		open(t, a, out)
		eq(t, countCalls(f, "new Nakama"), 2, "面板没了按无记录处理")
	})
	t.Run("新建结果不明", func(t *testing.T) {
		_, f, _, a, out := residentRex(t)
		inner := f.hook
		f.setHook(func(line string, args []string) ([]byte, int, bool) {
			if strings.HasPrefix(line, "new Nakama ") {
				f.set(func() { f.calls = append(f.calls, "new Nakama lost") })
				f.setSessions(residentLabel)
				return []byte("timeout"), 1, true
			}
			return inner(line, args)
		})
		_, err := a.openResident(nil)
		eq(t, err != nil, true, out.String())
		_, err = a.openResident(nil)
		eq(t, err != nil, true, "同名会话在时不再建")
		eq(t, countCalls(f, "new Nakama"), 1, f.log()+out.String())
		f.setSessions()
		f.setHook(inner)
		open(t, a, out)
		eq(t, countCalls(f, "new Nakama"), 2, "确认不在后再建")
	})
	t.Run("没就绪时不再建第二个", func(t *testing.T) {
		_, f, _, a, out := residentRex(t)
		f.setHook(func(line string, _ []string) ([]byte, int, bool) {
			if strings.HasPrefix(line, "new Nakama ") {
				f.setSessions(residentLabel)
			}
			return nil, 0, false
		})
		_, err := a.openResident(nil)
		eq(t, err != nil, true, "超时")
		has(t, out.String(), "还没就绪", "说明")
		f.blocks(func(st *fakeRexState) { st.Blocks[len(st.Blocks)-1].Fg = "nakama" })
		_, err = a.openResident(nil)
		eq(t, err != nil, true, out.String())
		eq(t, countCalls(f, "new Nakama"), 1, f.log())
		eq(t, countCalls(f, "kill "), 0, "不杀已有的")
	})
	t.Run("动作里不切焦点", func(t *testing.T) {
		_, f, _, a, out := residentRex(t)
		if err := a.cmdOpenPanel(nil); err != nil {
			t.Fatal(err, out.String())
		}
		for _, want := range []string{`"session_id":"`, `"block_id":"B90"`} {
			has(t, out.String(), want, "返回目标")
		}
		eq(t, countCalls(f, "perform ")+countCalls(f, "focus "), 0, f.log())
	})
	t.Run("来源随每次进入更新", func(t *testing.T) {
		_, _, child, a, out := residentRex(t)
		open(t, a, out)
		var first, second residentSource
		child.d.read("source.json", &first)
		t.Setenv("NAKAMA_ANCHOR_PANE", "B0")
		t.Setenv("NAKAMA_CLIENT", "client:local")
		open(t, a, out)
		child.d.read("source.json", &second)
		eq(t, second.Pane+" "+second.Client, "B0 client:local", "更新")
		eq(t, second.At > first.At && first.Pane != second.Pane, true, "时间更新")
	})
}

func TestPanelResidentStaleLaunch(t *testing.T) {
	_, _, child, a, out := residentRex(t)
	child.d.write("record.json", residentRecord{Gen: "new", Pane: "B90"})
	err := a.cmdResidentPanel([]string{"--gen", "old"})
	eq(t, err != nil, true, "迟到的启动拒绝")
	has(t, out.String(), "已过期", "说明")
	child.start()
	out2 := &syncBuf{}
	a.stdout, a.stderr = out2, out2
	eq(t, a.cmdResidentPanel([]string{"--gen", "new"}) != nil, true, "已有面板时拒绝")
	has(t, out2.String(), "已经开着", "说明")
}

func (f *fakeHerdrHost) FocusWorkspace(ws string) error {
	f.calls = append(f.calls, "workspace "+ws)
	return nil
}
func (f *fakeHerdrHost) Panes() (out []string, ok bool) {
	for id := range f.panes {
		out = append(out, id)
	}
	slices.Sort(out)
	return out, !f.listUnreadable
}
func (f *fakeHerdrHost) Run(pane, command string) bool {
	f.calls = append(f.calls, "run "+pane+" "+command)
	if f.onRun != nil {
		f.onRun()
	}
	return true
}

func TestPanelResidentHerdr(t *testing.T) {
	_, f, _, team := panelHerdrEnv(t)
	fastResident(t)
	t.Setenv("HERDR_PANE_ID", team.Anchor.PaneID)
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(os.TempDir(), "h.sock"))
	server, _ := residentServer("herdr")
	d, err := newResidentDir("herdr", server)
	if err != nil {
		t.Fatal(err)
	}
	child := &fakeChild{t: t, d: d}
	t.Cleanup(child.exit)
	f.onRun = child.start
	f.foreground = nil
	var _ runtime.Host = f
	var out syncBuf
	a := &app{stdout: &out, stderr: &out, st: newStore()}
	for range 2 {
		if handled, err := a.openResident(nil); !handled || err != nil {
			t.Fatal(handled, err, out.String())
		}
	}
	eq(t, strings.Count(f.log(), "new Nakama"), 1, f.log())
	eq(t, strings.Count(f.log(), "workspace w9"), 2, "两次都切过去："+f.log())
	has(t, f.log(), "run w9:p1 exec env ", "面板随 shell 退出而结束")
}

// emptyHost 同时扮演放面板的宿主与可清理的 session。
type emptyHost struct {
	child    *fakeChild
	blocks   map[string][]string // 不在表里：读不到
	own      string              // own 所在的 session
	killed   []string
	killFail bool
	created  int
}

func (h *emptyHost) create(string, []string, []string) (string, string, error) {
	h.created++
	// 面板进程在记录写好之后才读它。
	h.child.start()
	return "S2", "B2", nil
}
func (h *emptyHost) locate(string) (string, string, bool, bool) { return "", "", false, true }
func (h *emptyHost) idle(string) bool                           { return false }
func (h *emptyHost) run(string, string) bool                    { return false }
func (h *emptyHost) orphan() (bool, bool)                       { return true, true }
func (h *emptyHost) sessionOf(string) (string, bool)            { return h.own, h.own != "" }
func (h *emptyHost) sessionBlocks(s string) ([]string, bool) {
	b, ok := h.blocks[s]
	return b, ok
}
func (h *emptyHost) kill(s string) error {
	if h.killFail {
		return errors.New("kill failed")
	}
	h.killed = append(h.killed, s)
	return nil
}

func TestPanelResidentLeaveSession(t *testing.T) {
	for _, c := range []struct {
		name   string
		host   emptyHost
		rec    residentRecord
		locked bool
		killed bool
	}{
		{"只剩自己", emptyHost{own: "S1", blocks: map[string][]string{"S1": {"B1"}}}, residentRecord{Gen: "g", Container: "S1"}, false, true},
		{"还有别的 block", emptyHost{own: "S1", blocks: map[string][]string{"S1": {"B1", "B7"}}}, residentRecord{Gen: "g", Container: "S1"}, false, false},
		{"剩下的不是自己", emptyHost{own: "S1", blocks: map[string][]string{"S1": {"B7"}}}, residentRecord{Gen: "g", Container: "S1"}, false, false},
		{"列举失败", emptyHost{own: "S1"}, residentRecord{Gen: "g", Container: "S1"}, false, false},
		{"记录指向别的 session", emptyHost{own: "S1", blocks: map[string][]string{"S1": {"B1"}, "S3": {"B1"}}}, residentRecord{Gen: "g", Container: "S3"}, false, false},
		{"记录已是别的启动", emptyHost{own: "S1", blocks: map[string][]string{"S1": {"B1"}}}, residentRecord{Gen: "other", Container: "S1"}, false, false},
		{"入口正在打开", emptyHost{own: "S1", blocks: map[string][]string{"S1": {"B1"}}}, residentRecord{Gen: "g", Container: "S1"}, true, false},
	} {
		d := residentDir(t.TempDir())
		d.write("record.json", c.rec)
		if c.locked {
			unlock, _, _ := d.lock("start.lock", 0)
			defer unlock()
		}
		released := false
		leaveSession(d, &c.host, "g", "B1", func() { released = true })
		eq(t, len(c.host.killed) == 1, c.killed, c.name)
		eq(t, released, c.killed, c.name+"：清掉前先放面板锁")
	}
}

func TestPanelResidentEmptySession(t *testing.T) {
	for _, c := range []struct {
		name     string
		blocks   map[string][]string
		killFail bool
		killed   int
	}{
		{"空 session", map[string][]string{"S1": nil}, false, 1},
		{"里面有别的", map[string][]string{"S1": {"B7"}}, false, 0},
		{"列举失败", nil, false, 0},
		{"清理失败照常打开", map[string][]string{"S1": nil}, true, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			fastResident(t)
			d := residentDir(t.TempDir())
			d.write("record.json", residentRecord{Gen: "old", Container: "S1", Pane: "B1"})
			child := &fakeChild{t: t, d: d}
			t.Cleanup(child.exit)
			h := &emptyHost{child: child, blocks: c.blocks, killFail: c.killFail}
			a := &app{stdout: &syncBuf{}, stderr: &syncBuf{}}
			rec, err := a.ensureResident(d, h, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			eq(t, len(h.killed), c.killed, "清理")
			eq(t, fmt.Sprint(h.created, rec.Container), "1S2", "新建")
		})
	}
}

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
