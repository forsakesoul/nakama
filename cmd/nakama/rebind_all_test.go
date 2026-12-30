package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

// rexAll 在进程内运行 rebind --all；hook 在清单列出之后、确认之前执行，模拟这段时间里的变化。
func (e *tenv) rexAll(in string, hook func(), args ...string) (bool, string) {
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore(), in: bufio.NewReader(strings.NewReader(in)), hookBatchListed: hook}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	defer a.unlockAll()
	err := a.dispatch(append([]string{"rebind", "--all"}, args...))
	return err == nil, buf.String()
}

func rexTeamFile(id string) string {
	return filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "runtimes", "rex", "teams", id+".json")
}

// rexSecondTeam 在另一个锚点 block 上再建一组。
func rexSecondTeam(t *testing.T, e *tenv, first string) string {
	t.Helper()
	e.rexEditState(func(st *fakeRexState) {
		st.Blocks = append(st.Blocks, &fakeRexBlock{ID: "A9", CWD: e.proj, Pid: 900, Fg: "-zsh"})
	})
	e.rexCaller("A9")
	e.mustRun("up")
	ents, _ := os.ReadDir(filepath.Dir(rexTeamFile(first)))
	for _, x := range ents {
		if id := strings.TrimSuffix(x.Name(), ".json"); id != first && strings.HasSuffix(x.Name(), ".json") {
			e.mustRun("init", "--team", id)
			return id
		}
	}
	t.Fatal("第二组没有建出来")
	return ""
}

func (e *tenv) rexRebooted() {
	e.rexRestart()
	e.rexRestartPids()
}

func setBlock(e *tenv, id string, f func(b *fakeRexBlock)) {
	e.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == id {
				f(b)
			}
		}
	})
}

func roleMap(m map[string]any, key string) map[string]any { return rexRole(m, key) }

func TestRexRebindAllRestores(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRebooted()
	ok, out := e.rexAll("", nil, "--yes")
	eq(t, ok, true, out)
	has(t, out, id, "列出编组")
	has(t, out, "anchor  block=B0 terminal pid:5000100 → pid:5001100", "明示锚点旧→新")
	has(t, out, "已恢复："+id, "汇总")
	for _, rn := range []string{"O1", "W1", "A1"} {
		eq(t, rexResumeRuns(e, rexPane(e, id, rn)), 1, rn+" 接回一次")
	}
	eq(t, e.rexTeamMap(t, id)["anchor"].(map[string]any)["terminal_id"], "pid:5001100", "锚点已更新")
	before := rexSendCount(e)
	ok, out = e.rexAll("", nil, "--yes")
	eq(t, ok, true, out)
	has(t, out, "没有需要恢复的编组", "再跑一次无事可做")
	eq(t, rexSendCount(e), before, "零输入")
}

func TestRexRebindAllNeedsConsent(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRebooted()
	before, state := rexSendCount(e), rexTeamBytes(t, id)
	unchanged := func(label string) {
		t.Helper()
		eq(t, rexSendCount(e), before, label+"：零输入")
		eq(t, string(rexTeamBytes(t, id)), string(state), label+"：记录不变")
	}
	withTTY(t, false)
	ok, out := e.rexAll("y\n", nil)
	eq(t, ok, false, out)
	has(t, out, "--yes", "非 TTY 要求 --yes")
	has(t, out, id, "仍然列出")
	unchanged("非 TTY")
	ok, out = e.rexAll("", nil, "--preflight", "--yes")
	eq(t, ok, true, out)
	unchanged("--preflight")
	withTTY(t, true)
	for _, in := range []string{"\n", "n\n", ""} {
		_, out = e.rexAll(in, nil)
		unchanged("回答 " + fmt.Sprintf("%q", in))
	}
	ok, out = e.rexAll("y\n", nil)
	eq(t, ok, true, out)
	has(t, out, "已恢复："+id, "确认后执行")
}

// 列出之后任何一项变化：整组跳过、零输入，不采纳新值。
func TestRexRebindAllSkipsChanged(t *testing.T) {
	cases := map[string]func(t *testing.T, e *tenv, id string){
		"锚点 terminal 再变": func(t *testing.T, e *tenv, id string) {
			setBlock(e, "B0", func(b *fakeRexBlock) { b.Pid += 7 })
		},
		"成员 terminal 再变": func(t *testing.T, e *tenv, id string) {
			setBlock(e, rexPane(e, id, "W1"), func(b *fakeRexBlock) { b.Pid += 7 })
		},
		"冻结会话变": func(t *testing.T, e *tenv, id string) {
			e.rexTeamEdit(id, func(m map[string]any) {
				roleMap(m, "W1")["identity"].(map[string]any)["session"] = "other-session"
			})
		},
		"组版本变": func(t *testing.T, e *tenv, id string) {
			e.rexTeamEdit(id, func(m map[string]any) { m["team_rev"] = 9 })
		},
		"成员已自行起来": func(t *testing.T, e *tenv, id string) {
			e.rexSetAgent(rexPane(e, id, "W1"), rexFrozenSession(t, e, id, "W1"))
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			e, id := rexUpInit(t)
			e.rexRebooted()
			before := rexSendCount(e)
			var state []byte
			ok, out := e.rexAll("", func() { change(t, e, id); state = rexTeamBytes(t, id) }, "--yes")
			eq(t, ok, true, "跳过不算失败\n"+out)
			has(t, out, "已跳过："+id, out)
			eq(t, rexSendCount(e), before, "零输入")
			eq(t, string(rexTeamBytes(t, id)), string(state), "记录不变")
		})
	}
}

// 需要额外确认或状态不明的组不批量处理。
func TestRexRebindAllExclusions(t *testing.T) {
	edit := func(f func(m map[string]any)) func(*testing.T, *tenv, string) {
		return func(t *testing.T, e *tenv, id string) { e.rexTeamEdit(id, f) }
	}
	cases := []struct {
		name, want string
		prepare    func(t *testing.T, e *tenv, id string)
	}{
		{"会话与 terminal 同时变", "证据不足", func(t *testing.T, e *tenv, id string) { e.rexSetAgent(rexPane(e, id, "W1"), "another") }},
		{"原 terminal 上会话不同需确认", "需要单组确认", func(t *testing.T, e *tenv, id string) {
			w := rexPane(e, id, "W1")
			setBlock(e, w, func(b *fakeRexBlock) { b.Pid -= 1000 })
			e.rexSetAgent(w, "another")
		}},
		{"缺冻结会话", "缺少冻结会话", edit(func(m map[string]any) { delete(roleMap(m, "W1")["identity"].(map[string]any), "session") })},
		{"stale", "stale", edit(func(m map[string]any) { roleMap(m, "W1")["stale"] = true })},
		{"pending", "pending", edit(func(m map[string]any) {
			m["pending"] = map[string]any{"op_id": "1", "role": "W1", "step": "prompt", "delivery": "UNKNOWN"}
		})},
		{"pending rex_resume", "pending", edit(func(m map[string]any) {
			m["pending"] = map[string]any{"op_id": "1", "role": "W1", "step": "rex_resume", "delivery": "UNKNOWN"}
		})},
		{"RebindPending", "重绑计划", edit(func(m map[string]any) {
			w := roleMap(m, "W1")
			m["rebind_pending"] = map[string]any{"op_id": "1", "at": "2026-01-01T00:00:00Z", "steps": []any{map[string]any{
				"role": "W1", "pane": w["pane"], "name": "W1", "rename": false, "old": w["identity"], "new": w["identity"],
			}}}
		})},
		{"成员 block 已不在需停用", "无法读取 pane", func(t *testing.T, e *tenv, id string) {
			gone := rexPane(e, id, "A1")
			e.rexEditState(func(st *fakeRexState) {
				for i, b := range st.Blocks {
					if b.ID == gone {
						st.Blocks = append(st.Blocks[:i], st.Blocks[i+1:]...)
						return
					}
				}
			})
		}},
		{"前台不是 shell", "无法观测", func(t *testing.T, e *tenv, id string) {
			setBlock(e, rexPane(e, id, "W1"), func(b *fakeRexBlock) { b.Fg = "vim" })
		}},
		{"有受信任的恢复记录", "可能正在恢复", func(t *testing.T, e *tenv, id string) {
			t.Setenv("NAKAMA_FAKE_REX_TRUSTED", rexPane(e, id, "W1"))
		}},
		{"恢复记录读不出", "无法读取", func(t *testing.T, e *tenv, id string) {
			t.Setenv("NAKAMA_FAKE_REX_RECORDS_FAIL", rexPane(e, id, "W1"))
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, id := rexUpInit(t)
			e.rexRebooted()
			c.prepare(t, e, id)
			before, state := rexSendCount(e), rexTeamBytes(t, id)
			ok, out := e.rexAll("", nil, "--yes")
			eq(t, ok, true, out)
			has(t, out, "不批量处理：1 组", out)
			has(t, out, c.want, "原因")
			has(t, out, "rebind --team "+id+" --preflight", "单组命令")
			eq(t, rexSendCount(e), before, "零输入")
			eq(t, string(rexTeamBytes(t, id)), string(state), "记录不变")
		})
	}
}

func TestRexRebindAllOwnershipConflictAndIsolation(t *testing.T) {
	e, first := rexUpInit(t)
	second := rexSecondTeam(t, e, first)
	e.rexRebooted()

	t.Run("同一 block 记在两组", func(t *testing.T) {
		state := rexTeamBytes(t, second)
		shared := rexPane(e, first, "W1")
		e.rexTeamEdit(second, func(m map[string]any) {
			roleMap(m, "W1")["pane"] = shared
			roleMap(m, "W1")["identity"].(map[string]any)["pane_id"] = shared
			roleMap(m, "W1")["launch_identity"].(map[string]any)["pane_id"] = shared
		})
		before := rexSendCount(e)
		ok, out := e.rexAll("", nil, "--preflight")
		eq(t, ok, true, out)
		has(t, out, "不批量处理：2 组", out)
		has(t, out, "归属冲突", out)
		eq(t, rexSendCount(e), before, "零输入")
		os.WriteFile(rexTeamFile(second), state, 0o600)
	})

	t.Run("一组失败不影响其他组", func(t *testing.T) {
		ids := []string{first, second}
		if second < first {
			ids = []string{second, first}
		}
		t.Setenv("NAKAMA_FAKE_REX_ENTER_FAIL", rexPane(e, ids[0], "O1"))
		ok, out := e.rexAll("", nil, "--yes")
		eq(t, ok, false, "有未确认时非零\n"+out)
		has(t, out, "未确认："+ids[0], out)
		has(t, out, "已恢复："+ids[1], out)
		eq(t, rexResumeRuns(e, rexPane(e, ids[0], "O1")), 1, "不重发")
		before := rexSendCount(e)
		ok, out = e.rexAll("", nil, "--yes")
		has(t, out, "不批量处理：1 组", "未决的组留给单组处理")
		eq(t, rexSendCount(e), before, "不重发")
	})
}

func TestRebindAllFlagConflicts(t *testing.T) {
	for _, args := range [][]string{
		{"--all", "--team", "x"}, {"--all", "--confirm-anchor", "pid:1"}, {"--all", "--confirm-session", "W1=s"},
		{"--all", "--retire", "W1"}, {"--all", "--discard-pending"}, {"--yes", "--team", "x"},
	} {
		if _, _, err := parseRebindArgs(args); err == nil {
			t.Errorf("%v 应拒绝", args)
		}
	}
}

func withHumanOutput(t *testing.T, v bool) {
	old := humanOutput
	humanOutput = func() bool { return v }
	t.Cleanup(func() { humanOutput = old })
}

const hintText = "个编组待接回"

func rexHintMark() string {
	return filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "runtimes", "rex", rebindHintName)
}

func TestRexRebindHintOncePerInstance(t *testing.T) {
	e, _ := rexUpInit(t)
	withHumanOutput(t, true)
	hasNot(t, e.mustRun("status"), hintText, "没有候选不提示")
	if _, err := os.Stat(rexHintMark()); err == nil {
		t.Fatal("没有候选不应记标记")
	}
	e.rexRebooted()
	t.Setenv("NAKAMA_FAKE_REX_INSTANCE", "-")
	hasNot(t, e.mustRun("status"), hintText, "拿不到实例标识不提示")
	t.Setenv("NAKAMA_FAKE_REX_INSTANCE", "")

	withHumanOutput(t, false)
	plain, plainJSON := e.mustRun("status"), e.mustRun("status", "--json")
	hasNot(t, plain, hintText, "重定向不提示")
	withHumanOutput(t, true)
	eq(t, e.mustRun("status", "--json"), plainJSON, "--json 逐字节不变")
	out := e.mustRun("status")
	has(t, out, "Rex 重启后有 1 个编组待接回", "首次提示")
	has(t, out, "rebind --all", "给出命令")
	hasNot(t, e.mustRun("status"), hintText, "同一实例只提示一次")
	t.Setenv("NAKAMA_FAKE_REX_INSTANCE", "I2")
	has(t, e.mustRun("status"), hintText, "换实例后再提示")
}

func TestRexRebindHintConcurrentAndPick(t *testing.T) {
	e, _ := rexUpInit(t)
	e.rexRebooted()
	withHumanOutput(t, true)
	lock, err := os.OpenFile(filepath.Join(filepath.Dir(rexHintMark()), rebindHintLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	hasNot(t, e.mustRun("status"), hintText, "另一个进程持锁时不提示")
	syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)

	out := make(chan string, 4)
	for i := 0; i < 4; i++ {
		go func() {
			var buf syncBuf
			a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore()}
			a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
			a.rebindHint()
			out <- buf.String()
		}()
	}
	n := 0
	for i := 0; i < 4; i++ {
		n += strings.Count(<-out, hintText)
	}
	eq(t, n, 1, "并发只提示一次")

	t.Setenv("NAKAMA_FAKE_REX_INSTANCE", "I2")
	rexEnterBlock(t, e, "B0")
	_, menu := e.rexPickMenu("q\n")
	has(t, menu, hintText, "pick 菜单提示")
}

func TestRebindNotifiable(t *testing.T) {
	for _, c := range []struct {
		runtime, reason string
		want            bool
	}{
		{"rex", "candidate", true}, {"rex", "resumable", true}, {"rex", "stale", false},
		{"rex", "plan_unfinished", false}, {"herdr", "candidate", false}, {"orca", "resumable", false},
	} {
		var it attentionItem
		b, _ := json.Marshal(map[string]string{"kind": "rebind_needed", "runtime": c.runtime, "reason": c.reason})
		json.Unmarshal(b, &it)
		eq(t, notifiable(it), c.want, c.runtime+"/"+c.reason)
	}
}

func rexListCalls(e *tenv) int { return e.rexCount("session.list_blocks") }

// 列清单只列举一次；确认后的复核与执行换回逐次查询。
func TestRexRebindAllSnapshotOnlyWhileListing(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRebooted()
	before, atListed := rexListCalls(e), 0
	ok, out := e.rexAll("", func() { atListed = rexListCalls(e) }, "--yes")
	eq(t, ok, true, out)
	has(t, out, "已恢复："+id, out)
	eq(t, atListed-before, 1, "列清单阶段只列举一次")
	if n := rexListCalls(e) - atListed; n < 3 {
		t.Fatalf("执行阶段应逐次查询，只列举了 %d 次", n)
	}
}

func closeBlocks(e *tenv, ids ...string) {
	e.rexEditState(func(st *fakeRexState) {
		st.Blocks = slices.DeleteFunc(st.Blocks, func(b *fakeRexBlock) bool { return slices.Contains(ids, b.ID) })
	})
}

func TestRexRebindAllIgnoresFullyClosedTeam(t *testing.T) {
	e, id := rexUpInit(t)
	panes := []string{rexPane(e, id, "O1"), rexPane(e, id, "W1"), rexPane(e, id, "A1")}
	e.rexRebooted()
	closeBlocks(e, panes...)
	withHumanOutput(t, true)
	hasNot(t, e.mustRun("status"), hintText, "不计入提示")
	ok, out := e.rexAll("", nil, "--preflight")
	eq(t, ok, true, out)
	has(t, out, "没有需要恢复的编组", "不列出")
}

// 没能执行的组计入“未执行”、非零退出并给原因。
func TestRexRebindAllNotExecuted(t *testing.T) {
	cases := map[string]struct {
		want    string
		prepare func(t *testing.T, e *tenv, id string)
	}{
		"锁被占用": {"锁被占用", func(t *testing.T, e *tenv, id string) {
			dir := filepath.Join(filepath.Dir(filepath.Dir(rexTeamFile(id))), "locks", "team-"+id+".lock")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		"记录读不出": {"状态文件校验失败", func(t *testing.T, e *tenv, id string) {
			e.rexTeamEdit(id, func(m map[string]any) { m["schema_version"] = 999 })
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e, id := rexUpInit(t)
			e.rexRebooted()
			before := rexSendCount(e)
			ok, out := e.rexAll("", func() { c.prepare(t, e, id) }, "--yes")
			eq(t, ok, false, "非零退出\n"+out)
			has(t, out, "未执行："+id, out)
			has(t, out, "编组 "+id+" 未执行：", "给出原因")
			has(t, out, c.want, "原因内容")
			eq(t, rexSendCount(e), before, "零输入")
		})
	}
}

// 列不出 session 或 block 时不能说“没有需要恢复”。
func TestRexRebindAllListFailure(t *testing.T) {
	for _, mode := range []string{"session", "blocks", "partial"} {
		t.Run(mode, func(t *testing.T) {
			e, id := rexUpInit(t)
			e.rexRebooted()
			before, state := rexSendCount(e), rexTeamBytes(t, id)
			t.Setenv("NAKAMA_FAKE_REX_LIST_FAIL", mode)
			ok, out := e.rexAll("", nil, "--yes")
			eq(t, ok, false, out)
			has(t, out, "列举 Rex 的 session 或 block 失败", "给出原因")
			hasNot(t, out, "没有需要恢复", "不说没有")
			withHumanOutput(t, true)
			hasNot(t, rexHintOnly(e), hintText, "不提示")
			if _, err := os.Stat(rexHintMark()); err == nil {
				t.Fatal("列举失败不应记标记")
			}
			eq(t, rexSendCount(e), before, "零输入")
			eq(t, string(rexTeamBytes(t, id)), string(state), "记录不变")

			if mode == "partial" {
				return // 逐次查询在前一个 session 里找到 block 就停，走不到列不出的那个
			}
			t.Setenv("NAKAMA_FAKE_REX_LIST_FAIL", "")
			ok, out = e.rexAll("", func() { t.Setenv("NAKAMA_FAKE_REX_LIST_FAIL", mode) }, "--yes")
			eq(t, ok, false, out)
			has(t, out, "未执行："+id, "锁内复核列举失败")
			hasNot(t, out, "已无需恢复", "不当作无需恢复")
			eq(t, rexSendCount(e), before, "零输入")
		})
	}
}

// rexHintOnly 只跑提示本身，不带 status 的其他采集。
func rexHintOnly(e *tenv) string {
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore()}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	a.rebindHint()
	return buf.String()
}

// 第二组的查询无响应：到点放弃，第一组已经数出来的部分结果也不提示、不记标记。
func TestRexRebindHintTimeout(t *testing.T) {
	e, id := rexUpInit(t)
	later := max(id, rexSecondTeam(t, e, id)) // 编组按 ID 顺序扫描
	slow := rexPane(e, later, "O1")
	e.rexRebooted()
	withHumanOutput(t, true)
	old := rebindHintTimeout
	rebindHintTimeout = 3 * time.Second
	t.Cleanup(func() { rebindHintTimeout = old })
	t.Setenv("NAKAMA_FAKE_REX_SLEEP", "-b "+slow+" program_status=8s")
	start := time.Now()
	hasNot(t, rexHintOnly(e), hintText, "超时不提示")
	if d := time.Since(start); d > 7*time.Second {
		t.Fatalf("到点应结束子进程，实际用时 %v", d)
	}
	if _, err := os.Stat(rexHintMark()); err == nil {
		t.Fatal("超时不应记标记")
	}
}

func TestRexNamingHintTimeout(t *testing.T) {
	e := newEnv(t)
	e.fakeRexFixture()
	t.Setenv("NAKAMA_FAKE_REX_SKILL", `{"harnesses":[{"id":"claude","session_naming":true}]}`)
	t.Setenv("NAKAMA_FAKE_REX_SLEEP", "skill status=6s")
	old := namingTimeout
	namingTimeout = 300 * time.Millisecond
	t.Cleanup(func() { namingTimeout = old })
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc", "advisor": "none" }, "projects": {} }`)
	hasNot(t, e.mustRun("up"), "session-naming", "超时不提醒，建组照常成功")
}

// 后台作业的输出仍是终端，但不在前台进程组。
func TestHumanOutputNeedsForeground(t *testing.T) {
	oldTTY, oldFg := outputIsTTY, outputForeground
	t.Cleanup(func() { outputIsTTY, outputForeground = oldTTY, oldFg })
	outputIsTTY = func(uintptr) bool { return true }
	for _, fg := range []bool{true, false} {
		outputForeground = func(uintptr) bool { return fg }
		eq(t, humanOutput(), fg, "只在前台提示")
	}
}

func TestRexRebindAllCommandNamesRuntime(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRebooted()
	t.Setenv("NAKAMA_FAKE_REX_TRUSTED", rexPane(e, id, "W1"))
	_, out := e.rexAll("", nil, "--preflight")
	hasNot(t, out, "NAKAMA_RUNTIME=rex", "不重名不带")
	other := filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "teams")
	os.MkdirAll(other, 0o700)
	os.WriteFile(filepath.Join(other, id+".json"), rexTeamBytes(t, id), 0o600)
	_, out = e.rexAll("", nil, "--preflight")
	line := ""
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "rebind --team "+id) {
			line = l
		}
	}
	has(t, line, "NAKAMA_RUNTIME=rex", "重名时带运行时")
}
