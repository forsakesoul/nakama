package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// costEnv 记下每一次宿主调用，按假时钟一拍一拍地走。
type costEnv struct {
	p     *panel
	f     *panelFake
	clock *time.Time
	mu    sync.Mutex
	calls map[string]int
}

func newCostEnv(t *testing.T) *costEnv {
	t.Helper()
	_, f, p, _ := panelRexEnv(t)
	c := &costEnv{p: p, f: f, clock: fakeClock(t), calls: map[string]int{}}
	swap(t, &panelHost, func(string, io.Writer) runtime.Host {
		return rex.Runtime{Exec: func(in []byte, args ...string) ([]byte, int) {
			c.mu.Lock()
			defer c.mu.Unlock()
			last := args[len(args)-1]
			switch {
			case strings.HasPrefix(last, "session.") || last == "client.list" || last == "program_status" || last == "process" || last == "pwd" || last == "size":
				c.calls[last]++
			default:
				c.calls[args[1]]++
			}
			return f.exec(in, args...)
		}}
	})
	for _, k := range p.rows[p.sel.key].disk.team.members() {
		writeTranscript(t, p.rows[p.sel.key].disk.team.role(k).Identity.Session)
	}
	return c
}

// quiesce 跑完排着的采集，等后台查询都回来。
func (c *costEnv) quiesce(t *testing.T) {
	t.Helper()
	p := c.p
	for {
		busy := p.hostBusy || p.usageBusy
		for _, r := range p.rows {
			busy = busy || r.lightBusy
		}
		switch {
		case len(p.jobs) > 0:
			p.apply(p.runJob(<-p.jobs))
		case busy || len(p.results) > 0:
			select {
			case msg := <-p.results:
				p.apply(msg)
			case <-time.After(10 * time.Second):
				t.Fatal("后台查询没有结束")
			}
		default:
			return
		}
	}
}

func (c *costEnv) run(t *testing.T, d time.Duration, each func()) {
	t.Helper()
	for range int(d / panelTick) {
		*c.clock = c.clock.Add(panelTick)
		if each != nil {
			each()
		}
		c.p.tick(*c.clock)
		c.quiesce(t)
	}
}

// settle 走完首批采集后清零。
func (c *costEnv) settle(t *testing.T) {
	t.Helper()
	c.p.start()
	c.quiesce(t)
	c.run(t, time.Minute, nil)
	clear(c.calls)
}

func (c *costEnv) total() (n int) {
	for _, x := range c.calls {
		n += x
	}
	return n
}

func (c *costEnv) working(keys ...string) {
	team := c.p.rows[c.p.sel.key].disk.team
	c.f.blocks(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			for _, k := range keys {
				if b.ID == string(team.role(k).Pane) && b.Prog != nil {
					b.Prog.State = "working"
				}
			}
		}
	})
}

func TestPanelCostIdle(t *testing.T) {
	c := newCostEnv(t)
	c.settle(t)
	quiet := 0
	for range 120 {
		before := c.total()
		c.run(t, panelTick, nil)
		if c.total() == before {
			quiet++
		}
	}
	t.Log(c.calls)
	// 宿主列表五分钟一次，完整采集十五分钟一次，其余节拍一个子进程都不起。
	eq(t, c.calls["session.list"] <= 3 && c.calls["client.list"] <= 3 && c.calls["capture"] == 0 && c.calls["program_status"] == 0, true, "空闲 10 分钟")
	eq(t, c.total() <= 9 && quiet >= 117, true, "空闲 10 分钟总量")
}

// 问不到成员状态时马上列一次宿主；断开期间两次补列至少隔一分钟。
func TestPanelRelistAfterFailedCheck(t *testing.T) {
	c := newCostEnv(t)
	c.settle(t)
	p, r := c.p, c.p.rows[c.p.sel.key]
	role := r.disk.team.role("W1")
	role.Pane = "B999"
	ask := func(after time.Duration) time.Time {
		*c.clock = c.clock.Add(after)
		p.check(r, []string{"W1"}, *c.clock)
		c.quiesce(t)
		return p.hostAt
	}
	first := ask(time.Second)
	eq(t, first, *c.clock, "失败后立即列")
	eq(t, ask(30*time.Second), first, "一分钟内不重复")
	eq(t, ask(31*time.Second), *c.clock, "过了间隔再列")
}

func TestPanelCostWriting(t *testing.T) {
	c := newCostEnv(t)
	c.settle(t)
	team := c.p.rows[c.p.sel.key].disk.team
	path, _, err := transcriptStat("claude", team.role("W1").Identity.Session)
	if err != nil {
		t.Fatal(err)
	}
	c.run(t, 5*time.Minute, func() {
		f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		f.WriteString("{}\n")
		f.Close()
	})
	t.Log(c.calls)
	// 一直在写：15 秒问一次这个成员的状态，状态没变不做完整采集。
	eq(t, c.calls["program_status"] >= 15 && c.calls["program_status"] <= 24 && c.calls["capture"] <= 2, true, "连续写 5 分钟")
}

func TestPanelCostWorking(t *testing.T) {
	c := newCostEnv(t)
	k := c.p.sel.key
	copyTeam(t, k, "zz_two")
	dir := c.p.rows[k].disk.team.TaskDir
	two := strings.ReplaceAll(dir, k.id, "zz_two")
	if two != dir {
		os.MkdirAll(filepath.Dir(two), 0o700)
		if err := os.CopyFS(two, os.DirFS(dir)); err != nil {
			t.Fatal(err)
		}
	}
	c.p.reload()
	c.working("W1")
	c.settle(t)
	c.run(t, 5*time.Minute, nil)
	t.Log(c.calls)
	// 两组各一个成员在工作：各 30 秒问一次状态。
	eq(t, c.calls["program_status"] >= 16 && c.calls["program_status"] <= 34 && c.calls["capture"] <= 6, true, "两组工作 5 分钟")
}

func TestPanelComingBackRefreshes(t *testing.T) {
	c := newCostEnv(t)
	c.settle(t)
	p := c.p
	p.auto = true
	p.key("down")
	c.quiesce(t)
	sel := p.sel
	*c.clock = c.clock.Add(20 * time.Second)
	c.working("W1")
	clear(c.calls)
	p.key("x")
	c.quiesce(t)
	eq(t, c.calls["program_status"] > 0 && p.rows[p.sel.key].waiting("W1"), true, "按键后立刻看到")
	eq(t, p.sel, sel, "光标不动")
	clear(c.calls)
	p.key("x")
	c.quiesce(t)
	eq(t, c.total(), 0, "连续按键不重复查")
}

func TestPanelGlobCache(t *testing.T) {
	root := t.TempDir()
	clock := fakeClock(t)
	for _, d := range []string{"a", "b"} {
		os.MkdirAll(filepath.Join(root, d), 0o700)
	}
	writeFile(t, filepath.Join(root, "a", "s1.jsonl"), []byte("{}"))
	c := newGlobCache()
	find := func(name string) int { return len(c.find(filepath.Join(root, "*", name))) }
	eq(t, find("s1.jsonl") == 1 && find("s1.jsonl") == 1 && c.looks == 1, true, "找到的记住")
	eq(t, find("s2.jsonl"), 0, "还没有")
	writeFile(t, filepath.Join(root, "b", "s2.jsonl"), []byte("{}"))
	eq(t, find("s2.jsonl") == 0 && c.looks == 2, true, "一分钟内不再找")
	*clock = clock.Add(globRetry)
	eq(t, find("s2.jsonl") == 1 && c.looks == 3, true, "到时再找")
	eq(t, find("s*.jsonl"), 2, "带通配的文件名")
	os.Remove(filepath.Join(root, "a", "s1.jsonl"))
	eq(t, find("s1.jsonl"), 0, "删掉的不返回")
}

// 光标停到只有缓存结果的编组上时先补采，回车时比对得上。
func TestPanelCachedRowReadOnSelect(t *testing.T) {
	c := newCostEnv(t)
	p, k := c.p, c.p.sel.key
	r := p.rows[k]
	r.live, r.cached = nil, &panelCached{Group: groupClosed, Text: "x"}
	p.auto = true
	p.key("down")
	p.key("up")
	eq(t, r.inflight, true, "停上去就补采")
	c.quiesce(t)
	eq(t, r.live != nil, true, "读到了")
}

// 跳转前的复核换掉实时结果后，轻量查询记下的旧状态不能再拿来比。
func TestPanelStatusAfterJump(t *testing.T) {
	c := newCostEnv(t)
	c.settle(t)
	p, k := c.p, c.p.sel.key
	r := p.rows[k]
	role := r.disk.team.role("W1")
	path, _, err := transcriptStat("claude", role.Identity.Session)
	if err != nil {
		t.Fatal(err)
	}
	set := func(state string) {
		c.f.blocks(func(st *fakeRexState) {
			for _, b := range st.Blocks {
				if b.ID == string(role.Pane) && b.Prog != nil {
					b.Prog.State = state
				}
			}
		})
	}
	write := func() {
		f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		f.WriteString("{}\n")
		f.Close()
	}
	status := func() string { return p.rows[k].member("W1").Status }

	set("working")
	c.run(t, time.Minute, write)
	eq(t, r.states["W1"], "working", "轻量查询记下在工作")
	eq(t, status(), "working", "画面在工作")

	set("idle")
	r.expanded, p.sel = true, panelSel{key: k, member: "W1"}
	p.press(t, "enter")
	eq(t, p.jumps, 1, "跳过去了")
	eq(t, status(), "idle", "复核读到空闲")

	set("working")
	c.run(t, 30*time.Second, write)
	eq(t, status(), "working", "30 秒内更新")

	set("idle")
	c.run(t, time.Minute, write)
	p.press(t, "enter")
	set("working")
	*c.clock = c.clock.Add(panelReturned)
	p.refreshNow()
	c.quiesce(t)
	eq(t, status(), "working", "切回时立即更新")
}

// 复核之前发出的轻量查询晚到，不记进新结果。
func TestPanelLateStatusDropped(t *testing.T) {
	c := newCostEnv(t)
	c.settle(t)
	r := c.p.rows[c.p.sel.key]
	c.p.check(r, []string{"W1"}, *c.clock)
	fresh := *r.live
	r.live, r.states = &fresh, nil
	c.quiesce(t)
	eq(t, len(r.states), 0, "旧答案丢弃")
}

// 算失败后按最短间隔重试，连续失败逐次拉长到 15 分钟；成功或用户回来后复位。
func TestPanelUsageRetry(t *testing.T) {
	c := newCostEnv(t)
	c.settle(t)
	p := c.p
	var at []time.Time
	fail := true
	swap(t, &panelSnapshot, func(_ *usageReader, _ context.Context, _ []UsageInput, now time.Time) (UsageSnapshot, error) {
		at = append(at, now)
		if fail {
			return UsageSnapshot{}, context.DeadlineExceeded
		}
		return UsageSnapshot{}, nil
	})
	*c.clock = time.Date(2030, 1, 1, 1, 0, 0, 0, time.Local)
	p.usageStale = true
	c.run(t, time.Hour, nil)
	var gaps []int
	for i := 1; i < len(at); i++ {
		gaps = append(gaps, int(at[i].Sub(at[i-1]).Round(time.Minute)/time.Minute))
	}
	eq(t, fmt.Sprint(gaps), "[1 2 4 8 15 15]", "重试间隔")
	p.refreshNow()
	c.quiesce(t)
	eq(t, p.usageFails <= 1, true, "用户回来后复位")
	fail = false
	c.run(t, 2*time.Minute, nil)
	eq(t, p.usageFails == 0 && !p.usageStale, true, "成功后复位")
}

// 按回车后、复核返回前换了客户端，这次仍跳到按键时那台。
func TestPanelJumpTargetFrozen(t *testing.T) {
	_, f, p, _ := panelRexEnv(t)
	f.clients = []map[string]any{appClient("client:local", "macos", "unix"), appClient("client:remote", "macos", "tailscale")}
	k := p.sel.key
	p.rows[k].expanded, p.sel = true, panelSel{key: k, member: "W1"}
	p.client = "client:local"
	p.confirmAt = time.Time{}
	p.key("enter")
	p.client = "client:remote"
	p.settle(t)
	has(t, f.log(), `"client_id":"client:local"`, "跳到按键时那台")
	eq(t, strings.Contains(f.log(), `"client_id":"client:remote"`), false, "没跳到后来那台")
}
