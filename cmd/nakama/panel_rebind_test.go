package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// inputFunc 在面板里的命令读输入时执行一次，模拟等确认期间发生的事。
type inputFunc func() string

func (f *inputFunc) Read(b []byte) (int, error) { return copy(b, (*f)()), nil }

func rebindEnv(t *testing.T) (*tenv, *panelFake, *panel, *syncBuf) {
	t.Helper()
	e, f, p, out := panelRexEnv(t)
	e.rexRebooted()
	p.load()
	return e, f, p, out
}

func answer(p *panel, s string) { p.a.in = bufio.NewReader(strings.NewReader(s)) }

func TestPanelReopenConfirm(t *testing.T) {
	for _, c := range []struct{ name, want string }{{"沿用原锚点", "沿用原锚点"}, {"新建会话", "新建一个 Rex 会话"}} {
		fresh := c.name == "新建会话"
		t.Run(c.name, func(t *testing.T) {
			e, f, p, _ := panelRexEnv(t)
			id := p.sel.key.id
			closing := []string{memberPane(t, p, "O1"), memberPane(t, p, "W1")}
			if fresh {
				closing = append(closing, "B0")
			}
			f.close(closing...)
			p.load()
			acted := 0
			swap(t, &panelReopenAll, func(*app, string, string) (bool, error) { acted++; return true, nil })
			p.press(t, "enter")
			eq(t, p.mode, modeConfirm, "先确认："+p.noticeText())
			for _, want := range []string{id, "proj", "O1 W1", c.want, "[y/N]"} {
				has(t, p.noticeText(), want, "问题里写明")
			}
			p.press(t, "n")
			eq(t, fmt.Sprint(acted)+f.log(), "0", "n 不做任何事")

			p.press(t, "enter")
			// 确认期间锚点状态变了：不在沿用与新建之间切换。
			if fresh {
				e.rexEditState(func(st *fakeRexState) {
					st.Blocks = append(st.Blocks, &fakeRexBlock{ID: "B0", CWD: e.proj, Pid: 100, Fg: "-zsh"})
				})
			} else {
				f.close("B0")
			}
			p.press(t, "y")
			has(t, p.noticeText(), "状态已变化", "说明")
			eq(t, fmt.Sprint(acted)+f.log(), "0", "状态变了不执行")
		})
	}
}

// 读状态要几秒：结果和按键同时到时，框刚画出来就读到的 y 不算数。
func TestPanelEarlyYesIgnored(t *testing.T) {
	now := time.Now()
	swap(t, &panelNow, func() time.Time { return now })
	_, _, p, _ := panelRexEnv(t)
	called := false
	swap(t, &panelDown, func(*app, []string) error { called = true; return nil })
	p.key("a")
	p.key("y")
	p.settle(t)
	eq(t, p.mode, modeConfirm, "确认框还开着")
	eq(t, called, false, "没有归档")
	now = now.Add(panelSettle)
	p.key("y")
	p.settle(t)
	eq(t, called, true, "看到之后的 y 生效："+p.noticeText())

	_, f, p, _ := panelRexEnv(t)
	f.close(memberPane(t, p, "O1"), memberPane(t, p, "W1"))
	p.load()
	acted := false
	swap(t, &panelReopenAll, func(*app, string, string) (bool, error) { acted = true; return true, nil })
	p.key("enter")
	p.apply(<-p.results)
	p.key("y")
	p.settle(t)
	eq(t, p.mode, modeConfirm, "异步打开的确认框同样忽略："+p.noticeText())
	eq(t, acted, false, "没有接回")
}

func TestPanelRebind(t *testing.T) {
	t.Run("回车确认后重绑并跳转", func(t *testing.T) {
		e, f, p, out := rebindEnv(t)
		id := p.sel.key.id
		answer(p, "y\n")
		p.press(t, "enter")
		for _, want := range []string{"编组 " + id, "接回会话", "anchor  block=B0 terminal pid:5000100 → pid:5001100", "按以上清单重绑？"} {
			has(t, out.String(), want, "清单")
		}
		for _, key := range []string{"O1", "W1"} {
			eq(t, rexResumeRuns(e, rexPane(e, id, key)), 1, key+" 接回一次")
		}
		eq(t, p.jumps > 0, true, "成功后跳转："+p.noticeText()+out.String())
		has(t, f.log(), "focus ", "移动焦点")
		eq(t, os.Getenv("NAKAMA_RUNTIME"), "", "运行时限定已还原")
	})
	t.Run("r 只刷新", func(t *testing.T) {
		e, f, p, out := rebindEnv(t)
		answer(p, "y\n")
		p.press(t, "r")
		has(t, p.noticeText(), "已重绑", out.String())
		eq(t, rexResumeRuns(e, rexPane(e, p.sel.key.id, "W1")), 1, "已接回")
		eq(t, p.jumps > 0, false, "不跳转")
		eq(t, f.log(), "", "不移焦点")
	})

	unchanged := func(t *testing.T, input func(t *testing.T, e *tenv, p *panel), want string) {
		t.Helper()
		e, f, p, out := rebindEnv(t)
		id := p.sel.key.id
		before := rexSendCount(e)
		input(t, e, p)
		state := rexTeamBytes(t, id)
		p.press(t, "enter")
		has(t, p.noticeText(), want, out.String())
		eq(t, rexSendCount(e), before, "零输入")
		eq(t, p.quit, false, "留在面板")
		eq(t, f.log(), "", "不跳转不建会话")
		if want != "状态已变化" {
			eq(t, string(rexTeamBytes(t, id)), string(state), "记录不变")
		}
	}
	for name, in := range map[string]string{"n": "n\n", "空回车": "\n", "输入中断": ""} {
		t.Run("取消："+name, func(t *testing.T) {
			unchanged(t, func(_ *testing.T, _ *tenv, p *panel) { answer(p, in) }, "已取消")
		})
	}
	t.Run("Ctrl-C", func(t *testing.T) {
		unchanged(t, func(_ *testing.T, _ *tenv, p *panel) {
			interrupt := inputFunc(func() string {
				_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
				time.Sleep(500 * time.Millisecond)
				return "y\n"
			})
			p.a.in = bufio.NewReader(&interrupt)
		}, "已取消")
	})
	t.Run("需人工", func(t *testing.T) {
		unchanged(t, func(t *testing.T, e *tenv, p *panel) {
			e.rexSetAgent(rexPane(e, p.sel.key.id, "W1"), "another")
			p.load()
			answer(p, "y\n")
		}, "需要单组处理")
	})
	t.Run("等确认时状态变化", func(t *testing.T) {
		unchanged(t, func(_ *testing.T, e *tenv, p *panel) {
			change := inputFunc(func() string {
				setBlock(e, "B0", func(b *fakeRexBlock) { b.Pid += 7 })
				return "y\n"
			})
			p.a.in = bufio.NewReader(&change)
		}, "状态已变化")
	})
	t.Run("锁被占用", func(t *testing.T) {
		unchanged(t, func(t *testing.T, _ *tenv, p *panel) {
			other := &app{stdout: &syncBuf{}, stderr: &syncBuf{}, st: newStore().sub("rex")}
			if err := other.lock("team-"+p.sel.key.id, "test"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(other.unlockAll)
			answer(p, "y\n")
		}, "重绑未完成")
	})
	t.Run("有未完成的重绑计划", func(t *testing.T) {
		unchanged(t, func(t *testing.T, e *tenv, p *panel) {
			e.rexTeamEdit(p.sel.key.id, func(m map[string]any) {
				w := roleMap(m, "W1")
				m["rebind_pending"] = map[string]any{"op_id": "1", "at": "2026-01-01T00:00:00Z", "steps": []any{map[string]any{
					"role": "W1", "pane": w["pane"], "name": "W1", "rename": false, "old": w["identity"], "new": w["identity"],
				}}}
			})
			p.reload()
			p.load()
			answer(p, "y\n")
		}, "rebind --team")
	})
}

func TestPanelRebindTriggers(t *testing.T) {
	woke := func(t *testing.T) *string {
		var got string
		swap(t, &panelWake, func(_ *app, args []string) error { got = strings.Join(args, " "); return nil })
		return &got
	}
	t.Run("目标已在线时回车照常跳转", func(t *testing.T) {
		e, _, p, out := rebindEnv(t)
		id := p.sel.key.id
		e.rexSetAgent(rexPane(e, id, "O1"), rexFrozenSession(t, e, id, "O1"))
		setBlock(e, rexPane(e, id, "O1"), func(b *fakeRexBlock) { b.Pid -= 1000 })
		p.load()
		answer(p, "y\n")
		p.press(t, "enter")
		eq(t, strings.Contains(out.String(), "按以上清单重绑"), false, "不重绑："+p.noticeText()+out.String())
		eq(t, p.jumps > 0, true, "直接跳转："+p.noticeText())
	})
	t.Run("有收起成员时 r 保持唤醒", func(t *testing.T) {
		e, _, p, out := rebindEnv(t)
		setRest(t, e, p.sel.key, "rested", "W1")
		p.reload()
		p.load()
		got := woke(t)
		p.press(t, "r")
		eq(t, *got, "--team "+p.sel.key.id, "唤醒整组："+out.String())
		*got = ""
		p.press(t, "right", "down", "down", "r")
		eq(t, *got, "--team "+p.sel.key.id+" --member W1", "唤醒选中成员")
		eq(t, strings.Contains(out.String(), "按以上清单重绑"), false, "没有重绑")
	})
	t.Run("混合时回车仍按目标重绑", func(t *testing.T) {
		e, _, p, out := rebindEnv(t)
		setRest(t, e, p.sel.key, "rested", "W1")
		p.reload()
		p.load()
		answer(p, "n\n")
		p.press(t, "enter")
		has(t, out.String(), "按以上清单重绑", p.noticeText())
	})
}

func TestPanelMemberStateWording(t *testing.T) {
	for lang, want := range map[string]map[string]string{
		"zh": {"candidate": "重启后待接回", "resumable": "进程已退出，可续接", "unverified": "身份未核实"},
		"en": {"candidate": "awaiting rebind", "resumable": "exited, resumable", "unverified": "unverified"},
	} {
		t.Run(lang, func(t *testing.T) {
			_, _, p, _ := panelRexEnv(t)
			t.Setenv("NAKAMA_LANG", lang)
			p.press(t, "right")
			for binding, text := range want {
				p.rows[p.sel.key].live.view.Members[0].Binding = binding
				screen := p.screen(80)
				has(t, screen, text, "完整显示")
				eq(t, strings.Contains(screen, "("+binding), false, "不露内部状态："+screen)
			}
		})
	}
}
