package main

import (
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// hostLines 记录面板发出的全部宿主命令。
func hostLines(f *panelFake) *[]string {
	lines := &[]string{}
	var mu sync.Mutex // 定位是并行的
	f.setHook(func(line string, _ []string) ([]byte, int, bool) {
		mu.Lock()
		defer mu.Unlock()
		*lines = append(*lines, line)
		return nil, 0, false
	})
	return lines
}

func TestPanelFastJumpCommands(t *testing.T) {
	_, f, p, _ := panelRexEnv(t)
	f.setSessions("a", "b", "c", "d", "e")
	lines := hostLines(f)
	p.press(t, "enter")
	eq(t, p.jumps, 1, "跳过去了："+p.noticeText())
	all := strings.Join(*lines, "\n")
	eq(t, strings.Contains(all, "session.list"), false, "不列举 session："+all)
	eq(t, len(*lines) <= 12, true, "命令数："+all)
}

func TestPanelFastJumpKeepsPinnedTarget(t *testing.T) {
	// 按键之后、移焦点之前目标换了会话或换了人，都不能把焦点交过去。
	for name, change := range map[string]func(map[string]any){
		"会话": func(r map[string]any) { r["identity"].(map[string]any)["session"] = "s-new" },
		"实例": func(r map[string]any) { r["instance"] = 9 },
		"收起": func(r map[string]any) {
			r["rest"] = map[string]any{"at": "2026-01-01T00:00:00Z", "phase": "rested", "op_id": "1"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, f, p, _ := panelRexEnv(t)
			k := p.sel.key
			done := false
			f.setHook(func(line string, _ []string) ([]byte, int, bool) {
				if !done && strings.HasPrefix(line, "api call client.perform ") {
					done = true
					setTeam(t, e, k, func(m map[string]any) {
						if name == "收起" {
							m["schema_version"] = schemaVersionV8
						}
						change(rexRole(m, "O1"))
					})
				}
				return nil, 0, false
			})
			p.press(t, "enter")
			eq(t, done, true, "走到切换")
			eq(t, strings.Contains(f.log(), "focus "), false, "不移焦点："+f.log())
			has(t, p.noticeText(), "未跳转", "说明原因")
		})
	}
}

func TestPickTarget(t *testing.T) {
	a, b := rex.Client{ID: "client:a"}, rex.Client{ID: "client:b"}
	both := []rex.Client{a, b}
	for _, c := range []struct {
		name, owner string
		apps        []rex.Client
		want        int
	}{
		{"owner 决定", "client:b", both, 1},
		{"没有 owner 且多台", "", both, -1},
		{"owner 已断开且多台", "client:c", both, -1},
		{"只有一台", "", both[:1], 0},
	} {
		eq(t, pickTarget(c.owner, c.apps), c.want, c.name)
	}
}

// 两台设备各自操作同一个面板，只切正在操作的那台。
func TestPanelJumpFollowsOwner(t *testing.T) {
	_, f, p, _ := panelRexEnv(t)
	f.set(func() {
		f.clients = []map[string]any{appClient("client:local", "macos", "unix"), appClient("client:remote", "macos", "tailscale")}
	})
	for _, owner := range []string{"client:remote", "client:local"} {
		ownPanel(f, p, owner)
		f.reset()
		p.press(t, "enter")
		has(t, f.log(), `"client_id":"`+owner+`"`, "切操作的那台")
		eq(t, strings.Count(f.log(), "perform "), 1, "只切一次")
	}
}

// 面板已在运行时再次进入：只定位一次，不读来源目录；在面板里再按快捷键回到离开前的 pane。
func TestPanelShortcutFastPathAndBack(t *testing.T) {
	_, f, child, a, out := residentRex(t)
	source := os.Getenv("NAKAMA_ANCHOR_PANE")
	open := func(client string) string {
		t.Helper()
		t.Setenv("NAKAMA_CLIENT", client)
		before := len(out.String())
		if err := a.cmdOpenPanel(nil); err != nil {
			t.Fatal(err, out.String())
		}
		return out.String()[before:]
	}
	has(t, open("client:local"), `"block_id":"`+recordPane(child)+`"`, "新建")
	lines := hostLines(f)
	has(t, open("client:local"), `"block_id":"`+recordPane(child)+`"`, "已在运行")
	all := strings.Join(*lines, "\n")
	eq(t, strings.Contains(all, "session.list") || strings.Contains(all, " pwd"), false, "不列举、不读目录："+all)
	eq(t, strings.Count(all, "target.resolve"), 1, "只定位一次："+all)

	t.Setenv("NAKAMA_ANCHOR_PANE", recordPane(child))
	has(t, open("client:local"), `"block_id":"`+source+`"`, "回到来源")
	has(t, open("client:other"), "没有可返回的来源 pane", "别的设备没有来源")
	t.Setenv("NAKAMA_ANCHOR_PANE", source)
	open("client:local")
	f.close(source)
	t.Setenv("NAKAMA_ANCHOR_PANE", recordPane(child))
	has(t, open("client:local"), "来源 pane 已关闭", "来源没了就留下")
}

// recordPane 是常驻面板记录里的 pane。
func recordPane(c *fakeChild) string {
	var rec residentRecord
	if err := c.d.read("record.json", &rec); err != nil {
		c.t.Fatal(err)
	}
	return rec.Pane
}

// ownPanel 让面板所在的 pane 正被 owner 占用。
func ownPanel(f *panelFake, p *panel, owner string) {
	p.own = "B-panel"
	f.blocks(func(st *fakeRexState) {
		st.Blocks = slices.DeleteFunc(st.Blocks, func(b *fakeRexBlock) bool { return b.ID == p.own })
		st.Blocks = append(st.Blocks, &fakeRexBlock{ID: p.own, Owner: owner, Fg: "nakama", Pid: 9100})
	})
}
