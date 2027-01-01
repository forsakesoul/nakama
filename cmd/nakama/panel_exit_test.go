package main

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// childMu 串起假宿主协程（启动假面板）与用例协程（查看、结束它）。
var childMu sync.Mutex

func starts(c *fakeChild) int {
	childMu.Lock()
	defer childMu.Unlock()
	return c.starts
}

func exitChild(c *fakeChild) {
	childMu.Lock()
	defer childMu.Unlock()
	c.exit()
}

func hookLocked(f *panelFake, hook func(string, []string) ([]byte, int, bool)) {
	f.setHook(func(line string, args []string) ([]byte, int, bool) {
		childMu.Lock()
		defer childMu.Unlock()
		return hook(line, args)
	})
}

// exiting 让假面板停在收尾里：标记已记下，live.lock 还持着。
func (c *fakeChild) exiting() {
	var ready residentRecord
	if err := c.d.read("ready.json", &ready); err != nil {
		c.t.Fatal(err)
	}
	if err := c.d.write("exit.json", residentRecord{Gen: ready.Gen}); err != nil {
		c.t.Fatal(err)
	}
}

func openAsync(a *app) <-chan error {
	done := make(chan error, 1)
	go func() { _, err := a.openResident(nil); done <- err }()
	return done
}

func TestPanelResidentExiting(t *testing.T) {
	setup := func(t *testing.T) (*panelFake, *fakeChild, *app, *syncBuf) {
		t.Helper()
		_, f, child, a, out := residentRex(t)
		t.Setenv("NAKAMA_CLIENT", "client:local")
		hookLocked(f, f.hook)
		swap(t, &residentExitWait, 5*time.Second)
		if _, err := a.openResident(nil); err != nil {
			t.Fatal(err, out.String())
		}
		return f, child, a, out
	}
	// waiting 确认入口还在等：没切换、没启动，也没占着 start.lock。
	waiting := func(t *testing.T, f *panelFake, child *fakeChild, switches int, done ...<-chan error) {
		t.Helper()
		time.Sleep(150 * time.Millisecond)
		for _, d := range done {
			select {
			case err := <-d:
				t.Fatal("旧面板还在退出就返回了：", err, f.log())
			default:
			}
		}
		eq(t, countCalls(f, "perform "), switches, "不切到退出中的面板："+f.log())
		eq(t, starts(child), 1, "旧代结束前不启动")
		release, ok, err := child.d.lock("start.lock", time.Second)
		if err != nil || !ok {
			t.Fatal("等待期间不应持着 start.lock", err)
		}
		release()
	}
	t.Run("收尾慢时等旧代结束再开", func(t *testing.T) {
		f, child, a, out := setup(t)
		child.exiting()
		done := openAsync(a)
		waiting(t, f, child, 1, done)
		exitChild(child)
		eq(t, <-done, nil, out.String())
		eq(t, starts(child), 2, f.log()+out.String())
		eq(t, countCalls(f, "perform "), 2, f.log())
	})
	t.Run("退出中连按两次只开一个", func(t *testing.T) {
		f, child, a, out := setup(t)
		child.exiting()
		b := &app{stdout: out, stderr: out, root: a.root, st: a.st}
		one, two := openAsync(a), openAsync(b)
		waiting(t, f, child, 1, one, two)
		exitChild(child)
		eq(t, <-one, nil, out.String())
		eq(t, <-two, nil, out.String())
		eq(t, starts(child), 2, f.log()+out.String())
		eq(t, countCalls(f, "perform "), 3, f.log())
	})
	t.Run("从退出中的面板里按仍记着原来源", func(t *testing.T) {
		f, child, a, out := setup(t)
		origin := child.d.sources()["client:local"].Pane
		var rec residentRecord
		if err := child.d.read("record.json", &rec); err != nil || origin == "" || origin == rec.Pane {
			t.Fatal(err, origin, rec.Pane)
		}
		t.Setenv("NAKAMA_ANCHOR_PANE", rec.Pane)
		child.exiting()
		done := openAsync(a)
		waiting(t, f, child, 1, done)
		exitChild(child)
		eq(t, <-done, nil, out.String())
		var s residentSource
		if err := child.d.read("source.json", &s); err != nil {
			t.Fatal(err)
		}
		eq(t, s.Pane, origin, "来源不是旧面板")
		eq(t, child.d.sources()["client:local"].Pane, origin, "返回位置不变")
	})
	t.Run("旧面板的位置已经查不到也是等它退完", func(t *testing.T) {
		f, child, a, out := setup(t)
		child.exiting()
		f.close("B90")
		done := openAsync(a)
		waiting(t, f, child, 1, done)
		exitChild(child)
		eq(t, <-done, nil, out.String())
		eq(t, starts(child), 2, f.log()+out.String())
	})
	t.Run("异常退出留下的标记不用等", func(t *testing.T) {
		_, child, a, out := setup(t)
		child.exiting()
		exitChild(child)
		start := time.Now()
		_, err := a.openResident(nil)
		eq(t, err, nil, out.String())
		eq(t, starts(child), 2, out.String())
		if d := time.Since(start); d > 2*time.Second {
			t.Fatal("锁已放开还在等", d)
		}
	})
	t.Run("旧代标记不挡新代", func(t *testing.T) {
		f, child, a, out := setup(t)
		child.d.write("exit.json", residentRecord{Gen: "旧代"})
		swap(t, &residentExitWait, 50*time.Millisecond)
		_, err := a.openResident(nil)
		eq(t, err, nil, out.String())
		eq(t, countCalls(f, "perform "), 2, f.log())
	})
	t.Run("等待超时不切到旧面板", func(t *testing.T) {
		f, child, a, out := setup(t)
		child.exiting()
		swap(t, &residentExitWait, 100*time.Millisecond)
		err := <-openAsync(a)
		eq(t, err != nil, true, out.String())
		has(t, out.String(), "还没退出完", "提示")
		eq(t, countCalls(f, "perform "), 1, f.log())
		eq(t, starts(child), 1, f.log())
	})
	t.Run("查完之后才开始退出也不切过去", func(t *testing.T) {
		f, child, a, out := setup(t)
		inner, fired := f.hook, false
		var once sync.Mutex
		released := make(chan struct{})
		// 入口核对已在运行的面板时会向宿主查位置：就在这时让旧面板开始退出。
		// inner 已经加了 childMu。
		f.setHook(func(line string, args []string) ([]byte, int, bool) {
			once.Lock()
			defer once.Unlock()
			if !fired && strings.Contains(line, "target.resolve") && strings.Contains(line, `"B90"`) {
				fired = true
				child.exiting()
				go func() { time.Sleep(200 * time.Millisecond); exitChild(child); close(released) }()
			}
			return inner(line, args)
		})
		_, err := a.openResident(nil)
		select {
		case <-released:
		case <-time.After(5 * time.Second):
			t.Fatal("假面板没有走到放锁：", f.log())
		}
		eq(t, err, nil, out.String())
		eq(t, fired, true, "经过了查询")
		eq(t, starts(child), 2, "切到的是新一代："+f.log()+out.String())
		eq(t, countCalls(f, "perform "), 2, f.log())
	})
}

// 定位和选设备不持锁，期间旧代可能没了：切换前复核，只切到仍在的那一代。
func TestPanelResidentChangesWhileChoosing(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(child *fakeChild)
		starts int
	}{
		{"记下标记后退出", func(child *fakeChild) { child.exiting(); child.exit() }, 2},
		{"没记标记就放锁", func(child *fakeChild) { child.exit() }, 2},
		{"换了一代", func(child *fakeChild) {
			var rec residentRecord
			child.d.read("record.json", &rec)
			rec.Gen = "新代"
			child.d.write("record.json", rec)
			child.d.write("ready.json", residentRecord{Gen: "新代"})
		}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, f, child, a, out := residentRex(t)
			t.Setenv("NAKAMA_CLIENT", "client:local")
			hookLocked(f, f.hook)
			if _, err := a.openResident(nil); err != nil {
				t.Fatal(err, out.String())
			}
			inner, fired := f.hook, 0
			f.setHook(func(line string, args []string) ([]byte, int, bool) {
				// 选设备时查客户端列表，这时位置已经定好。
				if strings.Contains(line, "client.list") {
					childMu.Lock()
					if fired++; fired == 1 {
						c.change(child)
					}
					childMu.Unlock()
				}
				return inner(line, args)
			})
			_, err := a.openResident(nil)
			eq(t, err, nil, out.String())
			eq(t, starts(child), c.starts, f.log()+out.String())
			eq(t, fired, 2, "重新判断后再选一次："+f.log())
			eq(t, countCalls(f, "perform "), 2, "旧代不切："+f.log())
		})
	}
}

func TestPanelResidentExitEdges(t *testing.T) {
	setup := func(t *testing.T) (*panelFake, *fakeChild, *app, *syncBuf, string) {
		t.Helper()
		_, f, child, a, out := residentRex(t)
		t.Setenv("NAKAMA_CLIENT", "client:local")
		hookLocked(f, f.hook)
		swap(t, &residentExitWait, 5*time.Second)
		if _, err := a.openResident(nil); err != nil {
			t.Fatal(err, out.String())
		}
		origin := child.d.sources()["client:local"].Pane
		if origin == "" {
			t.Fatal("没记下来源")
		}
		return f, child, a, out, origin
	}
	finish := func(t *testing.T, done <-chan error) error {
		t.Helper()
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			t.Fatal("入口没有返回")
			return nil
		}
	}
	source := func(t *testing.T, child *fakeChild) string {
		t.Helper()
		var s residentSource
		if err := child.d.read("source.json", &s); err != nil {
			t.Fatal(err)
		}
		return s.Pane
	}
	t.Run("标记读不出时立即报错", func(t *testing.T) {
		for name, spoil := range map[string]func(path string) error{
			"是个目录": func(path string) error { return os.Mkdir(path, 0o755) },
			"内容损坏": func(path string) error { return os.WriteFile(path, []byte("{"), 0o600) },
		} {
			t.Run(name, func(t *testing.T) {
				f, child, a, out, _ := setup(t)
				if err := spoil(child.d.path("exit.json")); err != nil {
					t.Fatal(err)
				}
				start := time.Now()
				eq(t, finish(t, openAsync(a)) != nil, true, out.String())
				has(t, out.String(), child.d.path("exit.json"), "给出文件路径")
				if d := time.Since(start); d > 2*time.Second {
					t.Fatal("不应等满退出预算", d)
				}
				eq(t, countCalls(f, "perform "), 1, f.log())
			})
		}
	})
	t.Run("删不掉读不出的标记时不启动新面板", func(t *testing.T) {
		_, child, a, out, _ := setup(t)
		exitChild(child)
		if err := os.MkdirAll(child.d.path("exit.json/x"), 0o755); err != nil {
			t.Fatal(err)
		}
		eq(t, finish(t, openAsync(a)) != nil, true, out.String())
		has(t, out.String(), "删不掉读不出的退出标记", "提示")
		eq(t, starts(child), 1, out.String())
	})
	t.Run("标记写不进时撤掉就绪记录", func(t *testing.T) {
		f, child, a, out, _ := setup(t)
		var ready residentRecord
		if err := child.d.read("ready.json", &ready); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(child.d.path("exit.json"), 0o755); err != nil {
			t.Fatal(err)
		}
		diagOff = false
		t.Cleanup(func() { diagOff = true })
		(&panel{a: a, dir: child.d, gen: ready.Gen}).markExiting()
		// 之后磁盘恢复了，面板仍在收尾：也不能切过去。
		if err := os.Remove(child.d.path("exit.json")); err != nil {
			t.Fatal(err)
		}
		eq(t, finish(t, openAsync(a)) != nil, true, out.String())
		eq(t, countCalls(f, "perform "), 1, f.log())
		has(t, logText(t, a.st), "panel-exit", "写进面板日志")
	})
	t.Run("退出方占着 start.lock 时按总时限放弃", func(t *testing.T) {
		for _, whileChoosing := range []bool{false, true} {
			name := "打开前就占着"
			if whileChoosing {
				name = "选设备时才开始退出并占锁"
			}
			t.Run(name, func(t *testing.T) {
				f, child, a, out, _ := setup(t)
				var unlock func()
				hold := func() {
					release, ok, err := child.d.lock("start.lock", time.Second)
					if !ok || err != nil {
						t.Error("拿不到 start.lock", err)
						return
					}
					unlock = release
					child.exiting()
				}
				if whileChoosing {
					inner := f.hook
					f.setHook(func(line string, args []string) ([]byte, int, bool) {
						if strings.Contains(line, "client.list") && unlock == nil {
							hold()
						}
						return inner(line, args)
					})
				} else {
					hold()
				}
				swap(t, &residentExitWait, 300*time.Millisecond)
				start := time.Now()
				eq(t, finish(t, openAsync(a)) != nil, true, out.String())
				defer unlock()
				has(t, out.String(), "还没退出完", "提示")
				if d := time.Since(start); d > 2*time.Second {
					t.Fatal("超过了总时限", d)
				}
				eq(t, countCalls(f, "perform "), 1, f.log())
			})
		}
	})
	t.Run("别的入口一直占着 start.lock 时也按总时限放弃", func(t *testing.T) {
		for _, badMark := range []bool{false, true} {
			name := "没有标记"
			if badMark {
				name = "标记读不出时给出路径"
			}
			t.Run(name, func(t *testing.T) {
				f, child, a, out, _ := setup(t)
				want := "另一处正在打开面板"
				if badMark {
					want = child.d.path("exit.json")
					if err := os.WriteFile(want, []byte("{"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				unlock, ok, err := child.d.lock("start.lock", time.Second)
				if !ok || err != nil {
					t.Fatal(err)
				}
				defer unlock()
				swap(t, &residentExitWait, 300*time.Millisecond)
				start := time.Now()
				eq(t, finish(t, openAsync(a)) != nil, true, out.String())
				has(t, out.String(), want, "提示")
				if d := time.Since(start); d > 2*time.Second {
					t.Fatal("超过了总时限", d)
				}
				eq(t, countCalls(f, "perform "), 1, f.log())
			})
		}
	})
	t.Run("预算用完后锁空出来也不继续", func(t *testing.T) {
		f, child, a, out, _ := setup(t)
		child.exiting()
		swap(t, &residentExitWait, time.Second)
		swap(t, &residentPoll, 1200*time.Millisecond)
		waited := 0
		// 入口看过旧面板、进入等待时才放锁；睡醒时预算已经用完。
		swap(t, &residentWaiting, func() {
			if waited++; waited == 1 {
				exitChild(child)
			}
		})
		eq(t, finish(t, openAsync(a)) != nil, true, out.String())
		eq(t, waited, 1, "入口等过一次")
		eq(t, starts(child), 1, f.log()+out.String())
		eq(t, countCalls(f, "perform "), 1, f.log())
	})
	t.Run("退出方先持 start.lock", func(t *testing.T) {
		_, child, a, out, origin := setup(t)
		var rec residentRecord
		child.d.read("record.json", &rec)
		t.Setenv("NAKAMA_ANCHOR_PANE", rec.Pane)
		unlock, ok, err := child.d.lock("start.lock", time.Second)
		if !ok || err != nil {
			t.Fatal(err)
		}
		child.exiting()
		done := openAsync(a)
		time.Sleep(150 * time.Millisecond)
		exitChild(child) // 入口拿到 start.lock 时旧代已经不在
		unlock()
		eq(t, finish(t, done), nil, out.String())
		eq(t, source(t, child), origin, "来源不是旧面板")
		eq(t, child.d.sources()["client:local"].Pane, origin, "返回位置不变")
	})
	t.Run("第二个入口来晚时新面板已经开了", func(t *testing.T) {
		_, child, a, out, origin := setup(t)
		child.d.write("exit.json", residentRecord{Gen: "旧代", Pane: "B77"})
		t.Setenv("NAKAMA_ANCHOR_PANE", "B77")
		eq(t, finish(t, openAsync(a)), nil, out.String())
		eq(t, source(t, child), origin, "旧面板的 pane 不当来源")
		eq(t, child.d.sources()["client:local"].Pane, origin, "返回位置不变")
	})
}

// 本次刚启动的那一代在选设备时没了：只有它自己没了才报错，换了代或正常退出的重新判断。
func TestPanelResidentFirstStartChangesWhileChoosing(t *testing.T) {
	exitNormally := func(child *fakeChild) { child.exiting(); child.exit() }
	for _, c := range []struct {
		name   string
		change func(child *fakeChild)
		ok     bool
		starts int
	}{
		{"退出后别处开了新一代", func(child *fakeChild) {
			exitNormally(child)
			var rec residentRecord
			child.d.read("record.json", &rec)
			rec.Gen = "新代"
			child.d.write("record.json", rec)
			child.start()
		}, true, 2},
		{"正常退出", exitNormally, true, 2},
		{"没记标记自己没了", func(child *fakeChild) { child.exit() }, false, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, f, child, a, out := residentRex(t)
			t.Setenv("NAKAMA_CLIENT", "client:local")
			inner, fired := f.hook, false
			hookLocked(f, func(line string, args []string) ([]byte, int, bool) {
				if strings.Contains(line, "client.list") && !fired {
					fired = true
					c.change(child)
				}
				return inner(line, args)
			})
			_, err := a.openResident(nil)
			eq(t, err == nil, c.ok, out.String())
			eq(t, fired, true, "经过了选设备")
			eq(t, starts(child), c.starts, f.log()+out.String())
			if c.ok {
				eq(t, countCalls(f, "perform "), 1, f.log())
			} else {
				has(t, out.String(), "刚启动就退出", "提示")
			}
		})
	}
}
