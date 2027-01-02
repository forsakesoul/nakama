package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

// Rex 重启后的一键恢复（#164）：预检放行空闲 shell 成员、status/init 提示 resumable、pick --rebind 与管理菜单 b 入口。

func rexTeamBytes(t *testing.T, id string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "runtimes", "rex", "teams", id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func rexSendCount(e *tenv) int {
	return e.rexCount(" send -s ") + e.rexCount("send-key -s ")
}

// rexResumeRuns 统计在该 block 上输入恢复命令（含 --resume 的输入行）的次数。
func rexResumeRuns(e *tenv, pane string) int {
	n := 0
	for _, l := range e.rexCalls() {
		if strings.Contains(l, "send -s "+fakeRexSession+" -b "+pane+" ") && strings.Contains(l, "--resume") {
			n++
		}
	}
	return n
}

// statusMemberBinding 取 status 输出中某成员行（"<kind> <键> ..."）的 binding 字段；anchor 行不匹配。
func statusMemberBinding(out, rn string) string {
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[1] != rn {
			continue
		}
		for _, x := range f {
			if strings.HasPrefix(x, "binding=") {
				return x
			}
		}
		return ""
	}
	return ""
}

// rexRestartPids 模拟重启后 terminal 变化：全组 block 的 Pid 整体改值（terminal 为 pid:<Pid>）。
func (e *tenv) rexRestartPid(id string) {
	e.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == id {
				b.Pid += 1000
			}
		}
	})
}

func (e *tenv) rexRestartPids() {
	e.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			b.Pid += 1000
		}
	})
}

// rexPick 在进程内以给定输入运行 pick --rebind（Rex 运行时由 fakeRexFixture 指定）。
func (e *tenv) rexPick(in string) (bool, string) {
	return e.rexPickArgs(in, "--rebind")
}

// rexPickMenu 在进程内运行不带参数的 pick：已有编组进入管理菜单，输入里给出 b 与确认。
func (e *tenv) rexPickMenu(in string) (bool, string) {
	return e.rexPickArgs(in)
}

func (e *tenv) rexPickArgs(in string, args ...string) (bool, string) {
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore(), in: bufio.NewReader(strings.NewReader(in))}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	defer a.unlockAll()
	return a.cmdPick(args) == nil, buf.String()
}

// rexEnterBlock 让 pick 以该 block 为锚点（假 rex 的调用者与 REX_BLOCK 都指向它）。
func rexEnterBlock(t *testing.T, e *tenv, pane string) {
	t.Helper()
	e.rexCaller(pane)
	t.Setenv("REX_BLOCK", pane)
	t.Setenv("NAKAMA_ANCHOR_PANE", pane)
	t.Setenv("NAKAMA_ANCHOR_CWD", e.proj)
	withTTY(t, true)
}

// A1：换 PID 后只读预检把空闲 shell 成员列为将接回；shell 锚点 terminal 变化需 --confirm-anchor；零输入、状态不变。
func TestRexRestartPreflightResumes(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	e.rexRestartPids()
	before, state := rexSendCount(e), rexTeamBytes(t, id)
	out := e.mustFail("rebind", "--team", id, "--preflight")
	has(t, out, "rebind 将接回会话", "成员列为将接回")
	hasNot(t, out, "--retire", "不提示 --retire")
	hasNot(t, out, "agent get 失败", "不报 agent get 失败")
	m := regexp.MustCompile(`--confirm-anchor (\S+)`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("锚点 terminal 变化应要求 --confirm-anchor：\n%s", out)
	}
	out = e.mustRun("rebind", "--team", id, "--preflight", "--confirm-anchor", m[1])
	has(t, out, "预检通过", "确认后预检通过")
	has(t, out, "下一步：", "给出下一步命令")
	eq(t, rexSendCount(e), before, "预检零输入")
	eq(t, bytes.Equal(rexTeamBytes(t, id), state), true, "预检零状态写入")
}

// B1：预检给出的建议命令照抄即可执行：保留已给的 --confirm-anchor 与 --retire，且不带 --preflight；被停用的 A1 零输入。
func TestRexPreflightSuggestedCommandKeepsArgs(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	e.rexRestartPids()
	a1 := rexPane(e, id, "A1")
	out := e.mustRun("rebind", "--team", id, "--preflight", "--confirm-anchor", "pid:5001100", "--retire", "A1")
	has(t, out, "预检通过", "带确认与停用的预检通过")
	m := regexp.MustCompile(`下一步：(.+?)（`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("应给出下一步命令：\n%s", out)
	}
	cmd := m[1]
	has(t, cmd, "--confirm-anchor pid:5001100", "建议命令保留 --confirm-anchor")
	has(t, cmd, "--retire A1", "建议命令保留 --retire")
	hasNot(t, cmd, "--preflight", "建议命令不带 --preflight")
	fields := strings.Fields(cmd)
	var args []string
	for i, f := range fields {
		if f == "rebind" {
			args = fields[i+1:]
			break
		}
	}
	if args == nil {
		t.Fatalf("建议命令应含 rebind：%q", cmd)
	}
	before := e.rexCount("send -s " + fakeRexSession + " -b " + a1 + " ")
	e.mustRun(append([]string{"rebind"}, args...)...)
	eq(t, e.rexCount("send -s "+fakeRexSession+" -b "+a1+" ")-before, 0, "被 --retire 的 A1 零输入")
	eq(t, rexResumeRuns(e, rexPane(e, id, "W1")), 1, "W1 接回一次")
}

// B1：缺少锚点确认时，建议命令保留用户已给的 --confirm-session。
func TestRexPreflightSuggestedCommandKeepsSessionConfirm(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	w1 := rexPane(e, id, "W1")
	e.rexSetAgent(w1, "other-w1") // W1 上是另一会话：同 terminal，需 --confirm-session
	e.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == "B0" {
				b.Pid += 1000 // 只有锚点 terminal 变化，需 --confirm-anchor
			}
		}
	})
	out := e.mustFail("rebind", "--team", id, "--preflight", "--confirm-session", "W1=other-w1")
	m := regexp.MustCompile(`确认后重新执行：\n\s+(.+)`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("应给出确认后重新执行的命令：\n%s", out)
	}
	has(t, m[1], "--confirm-session W1=other-w1", "保留已给的 --confirm-session")
	has(t, m[1], "--confirm-anchor pid:5001100", "补上锚点确认")
	hasNot(t, m[1], "--preflight", "不带 --preflight")
}

// A2：status 显示 binding=resumable 与一键提示（含命令行后备）；rex_resume 未决时只给对账提示。
func TestRexRestartStatusResumable(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	_, out := e.run("status", "--team", id)
	has(t, out, "binding=resumable", "成员行 binding=resumable")
	has(t, out, "可用冻结会话接回", "一键恢复提示")
	has(t, out, "rebind --team "+id, "命令行后备")
	// N1：未决的 rex_resume 期间（即便换了 PID 出现 candidate），只给对账提示。
	e.rexRestartPids()
	e.rexTeamEdit(id, func(m map[string]any) {
		m["pending"] = map[string]any{"op_id": "1", "role": "O1", "step": "rex_resume", "delivery": "UNKNOWN"}
	})
	_, out = e.run("status", "--team", id)
	hasNot(t, out, "可用冻结会话接回", "rex_resume 未决时不给一键提示")
	hasNot(t, out, "--preflight", "rex_resume 未决时不给 candidate 的预检提示")
	has(t, out, "未恢复则手工完成恢复后重跑", "沿用对账正文（team.go 的对账提示）")
}

// A3：重启后跑 init：同 PID 与换 PID 都不标 stale，提示可接回；随后 rebind 可成功。
func TestRexRestartInitNotStale(t *testing.T) {
	for _, c := range []struct {
		name string
		pids bool
	}{{"same pid", false}, {"new pid", true}} {
		t.Run(c.name, func(t *testing.T) {
			e, id := rexUpInit(t)
			e.rexRestart()
			if c.pids {
				e.rexRestartPids()
			}
			_, out := e.run("init", "--team", id)
			if c.pids {
				// 锚点 terminal 变化时 init 先在锚点检查处停下（既有行为），成员提示不会输出；只断言锚点候选提示。
				has(t, out, "可能需要显式 rebind", "锚点候选提示")
			} else {
				has(t, out, "只剩空闲 shell", "init 提示可接回")
			}
			m := e.rexTeamMap(t, id)
			for _, rn := range []string{"O1", "W1", "A1"} {
				eq(t, m["roles"].(map[string]any)[rn].(map[string]any)["stale"] == true, false, rn+" 不被标 stale")
			}
			args := []string{"rebind", "--team", id}
			if c.pids {
				args = append(args, "--confirm-anchor", "pid:5001100")
			}
			e.mustRun(args...)
			_, out = e.run("status", "--team", id)
			hasNot(t, out, "binding=resumable", "接回后不再是 resumable")
		})
	}
}

// A4 + B3：pick --rebind 从成员 block 或锚点 block 进入，管理菜单 b 走同一路径：预检 → n 零输入零写入 → y 后逐成员恰好恢复一次、
// 全员 bound、冻结会话不变、锚点 terminal 更新；再跑不重发。
func TestRexPickRebindFlow(t *testing.T) {
	entries := []struct {
		name  string
		block func(e *tenv, id string) string
		run   func(e *tenv, in string) (bool, string)
		// cancel 与 in 分别是取消与确认的完整输入（菜单路径先选 b）。
		cancel, in string
		// again 是全员接回后再次运行的输入：管理菜单只在需要重绑时显示 b，已一致则回车关闭。
		again string
	}{
		{"member W1 via pick --rebind", func(e *tenv, id string) string { return rexPane(e, id, "W1") }, (*tenv).rexPick, "n\n", "y\n", "y\n"},
		{"anchor B0 via pick --rebind", func(e *tenv, id string) string { return "B0" }, (*tenv).rexPick, "n\n", "y\n", "y\n"},
		{"member W1 via menu b", func(e *tenv, id string) string { return rexPane(e, id, "W1") }, (*tenv).rexPickMenu, "b\nn\n", "b\ny\n", "\n"},
	}
	for _, c := range entries {
		t.Run(c.name, func(t *testing.T) {
			e, id := rexUpInit(t)
			e.rexRestart()
			e.rexRestartPids()
			rexEnterBlock(t, e, c.block(e, id))
			frozen := map[string]string{}
			for _, rn := range []string{"O1", "W1", "A1"} {
				frozen[rn] = fmt.Sprint(e.rexTeamMap(t, id)["roles"].(map[string]any)[rn].(map[string]any)["identity"].(map[string]any)["session"])
			}
			// 取消：零输入、零状态写入。
			before, state := rexSendCount(e), rexTeamBytes(t, id)
			ok, out := c.run(e, c.cancel)
			eq(t, ok, true, "取消正常退出")
			has(t, out, "确认？", "进入 y/N 确认")
			eq(t, rexSendCount(e), before, "取消零输入")
			eq(t, bytes.Equal(rexTeamBytes(t, id), state), true, "取消零状态写入")
			// 确认：每个成员恰好恢复一次。
			ok, out = c.run(e, c.in)
			eq(t, ok, true, "确认后执行成功：\n"+out)
			for _, rn := range []string{"O1", "W1", "A1"} {
				eq(t, rexResumeRuns(e, rexPane(e, id, rn)), 1, rn+" 恢复命令恰好一次")
			}
			m := e.rexTeamMap(t, id)
			eq(t, m["pending"] == nil, true, "完成后无 pending")
			for _, rn := range []string{"O1", "W1", "A1"} {
				got := fmt.Sprint(m["roles"].(map[string]any)[rn].(map[string]any)["identity"].(map[string]any)["session"])
				eq(t, got, frozen[rn], rn+" 冻结会话不变")
			}
			eq(t, fmt.Sprint(m["anchor"].(map[string]any)["terminal_id"]), "pid:5001100", "锚点 terminal 更新为新 PID")
			out = e.mustRun("status", "--team", id)
			for _, rn := range []string{"O1", "W1", "A1"} {
				eq(t, statusMemberBinding(out, rn), "binding=bound", rn+" 成员行 binding=bound")
			}
			// 再跑一次不重发。
			runs := rexSendCount(e)
			ok, _ = c.run(e, c.again)
			eq(t, ok, true, "再次运行成功")
			eq(t, rexSendCount(e), runs, "再次运行不重发")
		})
	}
}

// B2：同一 block 同时属于两个编组（锚点或成员）→ 拒绝并列出两组，不进入确认；无组 → 拒绝。
func TestPickRebindAmbiguousOrUnownedRejected(t *testing.T) {
	t.Run("two teams share the block", func(t *testing.T) {
		e, id := rexUpInit(t)
		e.rexRestart()
		m := e.rexTeamMap(t, id)
		m["team_id"] = "other-team"
		b, _ := json.Marshal(m)
		os.WriteFile(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "runtimes", "rex", "teams", "other-team.json"), b, 0o600)
		rexEnterBlock(t, e, "B0")
		before, state := rexSendCount(e), rexTeamBytes(t, id)
		ok, out := e.rexPick("y\n")
		eq(t, ok, false, "多组拒绝")
		has(t, out, id, "列出组 "+id)
		has(t, out, "other-team", "列出组 other-team")
		hasNot(t, out, "确认？", "不进入确认")
		eq(t, rexSendCount(e), before, "零输入")
		eq(t, bytes.Equal(rexTeamBytes(t, id), state), true, "零状态写入")
	})
	t.Run("block belongs to no team", func(t *testing.T) {
		e, _ := rexUpInit(t)
		e.rexEditState(func(st *fakeRexState) {
			st.Blocks = append(st.Blocks, &fakeRexBlock{ID: "BX", CWD: e.proj, Pid: fakeRexPidBase + 900, Fg: "-zsh"})
		})
		rexEnterBlock(t, e, "BX")
		ok, out := e.rexPick("y\n")
		eq(t, ok, false, "无组拒绝")
		has(t, out, "不属于任何编组", "无组提示")
		hasNot(t, out, "确认？", "不进入确认")
	})
}

// A5：预检拒绝路径：锚点已关闭（有 resumable 成员）拒绝；有冻结身份的锚点回到 shell 给手动恢复提示；会话漂移给 Rex 专属提示。
func TestRexRestartPreflightRefusals(t *testing.T) {
	t.Run("closed anchor with resumable members", func(t *testing.T) {
		e, id := rexUpInit(t)
		e.rexRestart()
		e.rexEditState(func(st *fakeRexState) {
			var keep []*fakeRexBlock
			for _, b := range st.Blocks {
				if b.ID != "B0" {
					keep = append(keep, b)
				}
			}
			st.Blocks = keep
		})
		out := e.mustFail("rebind", "--team", id, "--preflight")
		has(t, out, "锚点已关闭", "关闭锚点拒绝")
	})
	t.Run("anchor with frozen identity on an idle shell", func(t *testing.T) {
		e, id := rexUpInit(t)
		e.rexRestart()
		e.rexTeamEdit(id, func(m map[string]any) {
			anchor := m["anchor"].(map[string]any)
			anchor["identity"] = map[string]any{"terminal_id": "pid:5000100", "pane_id": "B0", "kind": "claude", "session": "anchor-sess"}
		})
		out := e.mustFail("rebind", "--team", id, "--preflight")
		has(t, out, "不接回锚点", "锚点 Rex 专属提示")
		has(t, out, "anchor-sess", "提示包含冻结会话")
	})
	t.Run("session drift asks to exit to shell", func(t *testing.T) {
		e, id := rexUpInit(t)
		e.rexRestart()
		o1 := rexPane(e, id, "O1")
		e.rexEditState(func(st *fakeRexState) {
			for _, b := range st.Blocks {
				if b.ID == o1 {
					b.Pid += 1000
				}
			}
		})
		e.rexSetAgent(o1, "other-session")
		out := e.mustFail("rebind", "--team", id, "--preflight")
		has(t, out, "退出当前会话回到空闲 shell", "会话漂移的 Rex 专属提示")
	})
}

// A5（表驱动）：冻结会话为空、block 被前台程序占用、block 读回失败、cwd 不符，都不列为可接回，按原规则报告。
// 占用状态 unknown 另见 TestRexPreflightOccupancyUnknownNotResumable（读回成功、只有占用判断失败）。
func TestRexPreflightNotResumableCases(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(e *tenv, id string)
		want   string
	}{
		{"frozen session empty", func(e *tenv, id string) {
			e.rexTeamEdit(id, func(m map[string]any) {
				m["roles"].(map[string]any)["W1"].(map[string]any)["identity"].(map[string]any)["session"] = ""
			})
		}, "agent get 失败"},
		{"block occupied by a foreground program", func(e *tenv, id string) {
			w1 := rexPane(e, id, "W1")
			e.rexEditState(func(st *fakeRexState) {
				for _, b := range st.Blocks {
					if b.ID == w1 {
						b.Fg = "vim"
					}
				}
			})
		}, "agent get 失败"},
		{"block unreadable pane readback fails", func(e *tenv, id string) {
			w1 := rexPane(e, id, "W1")
			e.rexEditState(func(st *fakeRexState) {
				var keep []*fakeRexBlock
				for _, b := range st.Blocks {
					if b.ID != w1 {
						keep = append(keep, b)
					}
				}
				st.Blocks = keep
			})
		}, "无法读取 pane"},
		{"cwd mismatch", func(e *tenv, id string) {
			w1 := rexPane(e, id, "W1")
			e.rexEditState(func(st *fakeRexState) {
				for _, b := range st.Blocks {
					if b.ID == w1 {
						b.CWD = "/elsewhere"
					}
				}
			})
		}, "当前目录是 /elsewhere"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, id := rexUpInit(t)
			e.rexRestart()
			c.mutate(e, id)
			w1 := rexPane(e, id, "W1")
			out := e.mustFail("rebind", "--team", id, "--preflight")
			hasNot(t, out, "block="+w1+" 空闲 shell", "不列为可接回")
			has(t, out, c.want, "按原规则报告")
		})
	}
}

// A6：实际 rebind 对已在跑原会话的成员不重发，其余空闲成员照常接回。
func TestRexRebindMixedRunningAndIdle(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	o1 := rexPane(e, id, "O1")
	frozen := rexFrozenSession(t, e, id, "O1")
	e.rexSetAgent(o1, frozen)
	o1Before := e.rexCount("send -s " + fakeRexSession + " -b " + o1 + " ")
	e.mustRun("rebind", "--team", id)
	eq(t, e.rexCount("send -s "+fakeRexSession+" -b "+o1+" "), o1Before, "已在跑的 O1 不重发")
	eq(t, e.rexTeamMap(t, id)["pending"] == nil, true, "完成后无 pending")
}

func rexFrozenSession(t *testing.T, e *tenv, id, rn string) string {
	t.Helper()
	return strings.TrimSpace(fmt.Sprint(e.rexTeamMap(t, id)["roles"].(map[string]any)[rn].(map[string]any)["identity"].(map[string]any)["session"]))
}

// pick --rebind 只在 Rex 运行时接受；其他宿主报未知参数，零副作用。
func TestPickRebindRejectedOutsideRex(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.anchorEnv(t)
	withTTY(t, true)
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore(), in: bufio.NewReader(strings.NewReader("\n"))}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	defer a.unlockAll()
	if err := a.cmdPick([]string{"--rebind"}); err == nil {
		t.Fatal("非 Rex 下 pick --rebind 应拒绝")
	}
	has(t, buf.String(), "未知参数", "非 Rex 报未知参数")
	e.noSideEffects(t)
}

// occupancyHost：pane 读回与编组一致、agent 缺失，只有占用判断返回 unknown（invalid_response）。
type occupancyHost struct {
	*resumeHost
	occupancy map[string]int
}

func (h *occupancyHost) Occupancy(p string) (string, string) {
	h.occupancy[p]++
	return "unknown", "invalid_response"
}

// 占用状态 unknown 时，即使 pane 读回通过、agent 缺失、有冻结会话，也不列为可接回，并给出问题。
func TestRexPreflightOccupancyUnknownNotResumable(t *testing.T) {
	t.Setenv("HERDR_PLUGIN_CONFIG_DIR", t.TempDir())
	t.Setenv("HERDR_PLUGIN_STATE_DIR", t.TempDir())
	h := &occupancyHost{resumeHost: &resumeHost{touched: map[string]int{}, ran: map[string]int{}}, occupancy: map[string]int{}}
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, rt: h, st: newStore().sub("rex")}
	tm := &Team{Runtime: "rex", Roles: map[string]*Role{}, Anchor: Anchor{PaneID: "anchor", WorkspaceID: "ws", TabID: "tab", CWD: "/p"}}
	for _, k := range []string{"O1", "W1"} {
		tm.Roles[k] = &Role{Pane: NullStr("block:" + k), Engine: "codex/gpt-6-luna:low", Identity: &Ident{PaneID: "block:" + k, Kind: "codex", Session: "s-" + k}}
	}
	res := a.observeRebind(tm, rebindOpts{confirm: map[string]string{}, preflight: true})
	if h.occupancy["block:W1"] == 0 {
		t.Fatal("预检应调用过 Occupancy 判断 W1 的占用")
	}
	eq(t, len(res.resumes), 0, "占用 unknown 时不列为可接回")
	if len(res.problems) == 0 {
		t.Fatal("占用 unknown 应作为问题报告")
	}
}
