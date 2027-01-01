package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 管理浮层与面板各一个快捷键（#283）。本机没有 Lua 解释器，只锁住两个动作各自发出的命令。
func TestShortcutRexActions(t *testing.T) {
	b, err := os.ReadFile("../../rex/nakama.lua")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	has(t, src, `{ "nakama_pick", "Nakama: manage this team (create, add, replace, remove)", function() return { "pick" } end, false },`, "nakama_pick 开浮层、不等回车")
	has(t, src, `name = "nakama_panel", title = "Nakama: open the team panel"`, "面板动作")
	has(t, src, `keywords = "nakama team panel", run = panel,`, "面板动作复用常驻面板")
	eq(t, strings.Count(src, "run = panel,"), 1, "只有一个动作进面板")
	// rex do 报上来的是命令行自己的客户端：只有 app 才算操作的设备。
	has(t, src, `return info and info.kind == "app"`, "按客户端类型区分")
	hasNot(t, src, "if ctx.client_id then", "不能只看有没有客户端号")
	eq(t, strings.Count(src, "app_client(ctx)"), 3, "手机翻页与面板切换共用同一判断（含定义）")
	// 只有面板按设备记来源；其他动作不为它多查一次客户端。
	eq(t, strings.Count(src, "NAKAMA_CLIENT="), 1, "只有面板传客户端")
	_, inPanel, _ := strings.Cut(src, "local function panel(ctx)")
	inPanel, _, _ = strings.Cut(inPanel, "local function open(")
	has(t, inPanel, "NAKAMA_CLIENT=", "且就在 panel() 里")
	// 从终端触发时只能切正在显示焦点 block 的那个 app。
	has(t, src, "if b.block_id == ctx.block_id and is_app(b.owner) then return b.owner end", "按焦点 block 找 app")
	has(t, src, "no app shows this block", "没有可切的 app 时说明面板在哪")
}

func TestShortcutHerdrActions(t *testing.T) {
	setup := func(t *testing.T) (*tenv, *fakeHerdrHost, *Team) {
		e, f, _, team := panelHerdrEnv(t)
		fastResident(t)
		t.Setenv("HERDR_PLUGIN_CONTEXT_JSON", `{"focused_pane_id":"`+team.Anchor.PaneID+`"}`)
		t.Setenv("HERDR_SOCKET_PATH", filepath.Join(os.TempDir(), "h.sock"))
		return e, f, team
	}
	t.Run("pick 打开管理浮层", func(t *testing.T) {
		e, f, team := setup(t)
		e.mustRun("open-picker")
		argv := strings.Join(e.argvOf("plugin", "pane", "open"), " ")
		for _, want := range []string{"--entrypoint picker", "--placement overlay", "NAKAMA_ANCHOR_PANE=" + team.Anchor.PaneID, "NAKAMA_ANCHOR_CWD="} {
			has(t, argv, want, "浮层参数")
		}
		eq(t, strings.Count(f.log(), "new Nakama"), 0, "不开面板："+f.log())
	})
	t.Run("panel 切到常驻面板", func(t *testing.T) {
		e, f, _ := setup(t)
		server, _ := residentServer("herdr")
		d, err := newResidentDir("herdr", server)
		if err != nil {
			t.Fatal(err)
		}
		child := &fakeChild{t: t, d: d}
		t.Cleanup(child.exit)
		f.onRun, f.foreground = child.start, nil
		for range 2 {
			e.mustRun("open-picker", "--panel")
		}
		eq(t, strings.Count(f.log(), "new Nakama"), 1, "只建一个："+f.log())
		eq(t, strings.Count(f.log(), "workspace w9"), 2, f.log())
		eq(t, e.count("plugin", "pane"), 0, "不开浮层")
	})
	t.Run("清单里两个动作", func(t *testing.T) {
		b, err := os.ReadFile("../../herdr-plugin.toml")
		if err != nil {
			t.Fatal(err)
		}
		// 按 [[actions]] 分段核对，两个命令对调不能通过。
		got := map[string]string{}
		for _, block := range strings.Split(string(b), "\n[[") {
			var id, command string
			for _, line := range strings.Split(block, "\n") {
				if v, ok := strings.CutPrefix(line, "id = "); ok {
					id = v
				}
				if v, ok := strings.CutPrefix(line, "command = "); ok {
					command = v
				}
			}
			if strings.HasPrefix(block, "actions]]") {
				got[id] = command
			}
		}
		eq(t, got[`"pick"`], `["bin/nakama", "open-picker"]`, "pick")
		eq(t, got[`"panel"`], `["bin/nakama", "open-picker", "--panel"]`, "panel")
	})
}
