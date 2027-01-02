package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestPanelHints(t *testing.T) {
	for lang, words := range map[string][2][]string{
		"zh": {{"s 收起"}, {"n 改名", "a 归档"}},
		"en": {{"s rest"}, {"n ", "a arch"}},
	} {
		for _, rex := range []bool{true, false} {
			t.Run(lang, func(t *testing.T) {
				var p *panel
				if rex {
					_, _, p, _ = panelRexEnv(t)
				} else {
					_, _, p, _ = panelHerdrEnv(t)
				}
				t.Setenv("NAKAMA_LANG", lang)
				p.noColor = true
				for _, cols := range []int{45, 60, 80, 120} {
					lines := p.render(cols, 30)
					foot := strings.Join(lines[len(lines)-2:], "\n")
					for _, w := range words[1] {
						has(t, foot, w, "动作行")
					}
					for _, w := range words[0] {
						eq(t, strings.Contains(foot, w), rex, "收起恢复只在 Rex："+foot)
					}
					has(t, foot, "?", "第二行")
					eq(t, strings.Contains(foot, "…"), false, "不能截掉按键："+foot)
				}
				lines := p.render(44, 30)
				last := lines[len(lines)-1]
				eq(t, strings.Contains(last, "n ? q"), true, "窄屏一行："+last)
				eq(t, strings.Contains(lines[len(lines)-2], words[1][0]), false, "窄屏不列动作")
			})
		}
	}
}

func TestPanelNoTeams(t *testing.T) {
	e := newEnv(t)
	var out syncBuf
	p := newPanel(&app{stdout: &out, stderr: &out, root: e.repoRoot, st: newStore()})
	p.reload()
	screen := p.screen(100)
	has(t, screen, "按 m 建组", "提示")
	eq(t, strings.Contains(screen, "归档"), false, "没有可操作的行就不列动作")
}

// #259：收起记录只在确证 pane 还在时显示。
func TestPanelRestedNeedsKnownPane(t *testing.T) {
	e, f, p, _ := panelRexEnv(t)
	setRest(t, e, p.sel.key, "rested", "O1", "W1")
	p.reload()
	p.rows[p.sel.key].live = nil
	has(t, p.screen(100), "读取中", "还没读到实时状态")
	eq(t, strings.Contains(p.screen(100), "已收起"), false, "未读到不显示收起")

	p.load()
	p.press(t, "right")
	has(t, p.screen(100), "已收起", "读到且 pane 在")

	live := p.rows[p.sel.key].live
	for i := range live.view.Members {
		live.view.Members[i].PaneClosed = nil
	}
	screen := p.screen(100)
	eq(t, strings.Contains(screen, "已收起"), false, "读不到是否还在："+screen)

	f.close(memberPane(t, p, "O1"), memberPane(t, p, "W1"))
	p.load()
	screen = p.screen(100)
	has(t, screen, "已关闭", "关闭优先")
	eq(t, strings.Contains(screen, "已收起"), false, screen)
}

// #259：沿用原锚点接回的拒绝路径，每条都不能动任何成员。
func TestReopenAllKeepsAnchorOnlyWhenProven(t *testing.T) {
	cases := map[string]func(t *testing.T, e *tenv, f *panelFake, p *panel){
		"重绑计划": func(t *testing.T, e *tenv, _ *panelFake, p *panel) {
			setTeam(t, e, p.sel.key, func(m map[string]any) {
				m["rebind_pending"] = map[string]any{"op_id": "1", "at": "2026-01-01T00:00:00Z", "steps": []any{}, "rested": []any{"O1"}}
			})
		},
		"未确认操作": func(t *testing.T, e *tenv, _ *panelFake, p *panel) {
			setTeam(t, e, p.sel.key, func(m map[string]any) {
				m["pending"] = map[string]any{"op_id": "1", "role": "O1", "step": "reopen", "delivery": "UNKNOWN"}
			})
		},
		"candidate": func(t *testing.T, e *tenv, _ *panelFake, p *panel) {
			setTeam(t, e, p.sel.key, func(m map[string]any) { m["anchor"].(map[string]any)["terminal_id"] = "pid:1" })
		},
		"unverified": func(t *testing.T, e *tenv, _ *panelFake, p *panel) {
			setTeam(t, e, p.sel.key, func(m map[string]any) { m["anchor"].(map[string]any)["tab_id"] = "W-other" })
		},
		"换过目录": func(t *testing.T, e *tenv, _ *panelFake, p *panel) {
			setTeam(t, e, p.sel.key, func(m map[string]any) { m["anchor"].(map[string]any)["cwd"] = t.TempDir() })
		},
		"锚点 agent 不符": func(t *testing.T, e *tenv, _ *panelFake, p *panel) {
			setTeam(t, e, p.sel.key, func(m map[string]any) {
				a := m["anchor"].(map[string]any)
				a["identity"] = map[string]any{"terminal_id": a["terminal_id"], "pane_id": a["pane_id"], "kind": "claude", "session": "gone"}
			})
		},
		"锚点已关":  func(_ *testing.T, _ *tenv, f *panelFake, _ *panel) { f.close("B0") },
		"成员还开着": nil,
	}
	reasons := map[string]string{
		"重绑计划": "重绑计划", "未确认操作": "未确认的操作", "candidate": "（candidate）", "unverified": "（unverified）",
		"锚点 agent 不符": "锚点 pane 里的 agent", "换过目录": "（unverified）", "锚点已关": "（closed）", "成员还开着": "没有确证关闭",
	}
	for name, prepare := range cases {
		t.Run(name, func(t *testing.T) {
			e, f, p, out := panelRexEnv(t)
			// 记录齐全：少了守卫时接回会真的成功。
			for _, k := range []string{"O1", "W1"} {
				writeTranscript(t, p.rows[p.sel.key].disk.team.role(k).Identity.Session)
			}
			if prepare != nil {
				f.close(memberPane(t, p, "O1"), memberPane(t, p, "W1"))
				prepare(t, e, f, p)
			}
			c := p.child("rex", out)
			path := newStore().sub("rex").file(p.sel.key.id)
			before, _ := os.ReadFile(path)
			_, err := c.reopenAllAt(p.sel.key.id, "")
			eq(t, err != nil, true, "应拒绝："+out.String())
			has(t, out.String(), reasons[name], "拒绝原因")
			after, _ := os.ReadFile(path)
			eq(t, string(after), string(before), "状态不变")
		})
	}
}

func TestReopenAllKeepsAnchor(t *testing.T) {
	_, f, p, out := panelRexEnv(t)
	o1 := memberPane(t, p, "O1")
	for _, k := range []string{"O1", "W1"} {
		writeTranscript(t, p.rows[p.sel.key].disk.team.role(k).Identity.Session)
	}
	f.close(o1, memberPane(t, p, "W1"))
	p.load()
	p.press(t, "enter", "y")
	team, err := newStore().sub("rex").load(p.sel.key.id)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, team.Anchor.PaneID, "B0", "锚点不变")
	eq(t, string(team.role("O1").Pane) != o1, true, "成员接到新 pane："+out.String()+p.noticeText())
	eq(t, team.Pending == nil, true, "没有遗留操作："+out.String())
	eq(t, strings.Contains(f.log(), "new "), false, "不新建 session")
}

// #259：记录里的 block 已是锚点时清掉记录继续，0.2.27 的纯名字记录照旧对账。
func TestPanelReopenAdoptedMark(t *testing.T) {
	for mark, news := range map[string]string{"proj\nB0": "new proj-2 ", "proj": ""} {
		t.Run(strconv.Quote(mark), func(t *testing.T) {
			_, f, p, out := panelRexEnv(t)
			f.close("B0", memberPane(t, p, "O1"), memberPane(t, p, "W1"))
			f.set(func() { f.sessions = []string{"proj"} })
			p.load()
			path := filepath.Join(newStore().sub("rex").dir, "reopen", p.sel.key.id+".session")
			os.MkdirAll(filepath.Dir(path), 0o700)
			writeFile(t, path, []byte(mark))
			swap(t, &panelReopenAll, func(*app, string, string) (bool, error) { return true, nil })
			p.press(t, "enter", "y")
			if news == "" {
				eq(t, strings.Contains(f.log(), "new "), false, "session 还在时不重复建："+out.String())
			} else {
				has(t, f.log(), news, "清掉记录后按重名顺延："+out.String()+p.noticeText())
			}
		})
	}
}
