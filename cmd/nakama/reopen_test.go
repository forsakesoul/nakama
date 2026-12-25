package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func stubProbes(t *testing.T, alive func(int) bool) {
	t.Helper()
	oldAlive, oldFiles := pidAlive, userOpenFiles
	pidAlive = alive
	userOpenFiles = func() (map[int][]string, error) { return nil, nil }
	t.Cleanup(func() { pidAlive, userOpenFiles = oldAlive, oldFiles })
}

func writeTranscript(t *testing.T, session string) {
	t.Helper()
	dir := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "p")
	os.MkdirAll(dir, 0o755)
	if err := os.WriteFile(filepath.Join(dir, session+".jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// ---- Rex ----
type rexReopen struct {
	*tenv
	t  *testing.T
	id string
}

// 假进程的存活等同于假 rex 里某个 block 正上报该 pid。
func newRexReopen(t *testing.T) rexReopen {
	t.Helper()
	e, id := rexUpInit(t)
	stubProbes(t, func(pid int) bool {
		var st fakeRexState
		b, _ := os.ReadFile(filepath.Join(e.root, "rex.json"))
		json.Unmarshal(b, &st)
		for _, b := range st.Blocks {
			if b.Prog != nil && b.Prog.OwnerPID == pid {
				return true
			}
		}
		return false
	})
	r := rexReopen{e, t, id}
	for _, k := range []string{"O1", "W1", "A1"} {
		writeTranscript(t, r.session(k))
	}
	return r
}

func (r rexReopen) role(key string) map[string]any { return rexRole(r.rexTeamMap(r.t, r.id), key) }
func (r rexReopen) pane(key string) string         { return fmt.Sprint(r.role(key)["pane"]) }
func (r rexReopen) session(key string) string {
	return fmt.Sprint(r.role(key)["identity"].(map[string]any)["session"])
}
func (r rexReopen) bytes() string { return string(rexTeamBytes(r.t, r.id)) }
func (r rexReopen) sends() int    { return r.rexCount(" send -s ") }
func (r rexReopen) splits() int   { return r.rexCount("split -s ") }

func (r rexReopen) close(ids ...string) {
	r.rexEditState(func(st *fakeRexState) {
		kept := st.Blocks[:0]
		for _, b := range st.Blocks {
			if !strings.Contains(" "+strings.Join(ids, " ")+" ", " "+b.ID+" ") {
				kept = append(kept, b)
			}
		}
		st.Blocks = kept
	})
}

// newTab 模拟用户新开一个终端，在里面运行 nakama。
func (r rexReopen) newTab(id string) {
	r.rexEditState(func(st *fakeRexState) {
		st.Blocks = append(st.Blocks, &fakeRexBlock{ID: id, CWD: r.proj, Pid: 9000, Fg: "-zsh"})
	})
	r.rexCaller(id)
}

func TestReopenRexClosedMember(t *testing.T) {
	r := newRexReopen(t)
	old, sess, oldO1 := r.pane("W1"), r.session("W1"), fmt.Sprint(r.role("O1")["identity"])
	rev := fmt.Sprint(r.rexTeamMap(t, r.id)["team_rev"])
	r.close(old)

	before, splits := r.bytes(), r.splits()
	has(t, r.mustRun("status", "--team", r.id), "reopen "+r.id+" --member W1", "status 给出 reopen 命令")
	out := r.mustRun("reopen", r.id)
	has(t, out, "已关闭，可回到编组", "列表状态")
	has(t, out, "--member W1", "列表命令")
	has(t, out, "在线", "其他成员在线")
	eq(t, r.bytes(), before, "列表与 status 只读")
	eq(t, r.splits(), splits, "列表不 split")

	sends := r.sends()
	out = r.mustRun("reopen", r.id, "--member", "w1")
	has(t, out, "已回到编组", "回到编组")
	has(t, out, "init --team "+r.id, "全部在线后建议投递 TEAM_UPDATE")
	eq(t, r.sends(), sends+1, "恢复命令只运行一次")
	m := r.rexTeamMap(t, r.id)
	if r.pane("W1") == old {
		t.Fatal("W1 应换到新 pane")
	}
	eq(t, r.session("W1"), sess, "会话不变")
	eq(t, fmt.Sprint(m["pending"]), "<nil>", "pending 清除")
	eq(t, fmt.Sprint(r.role("O1")["identity"]), oldO1, "其他成员身份不变")
	eq(t, fmt.Sprint(r.role("O1")["team_update_pending"]), "true", "TEAM_UPDATE 待投递")
	if fmt.Sprint(m["team_rev"]) == rev {
		t.Fatal("team_rev 应递增")
	}
	eq(t, len(m["rebinds"].([]any)), 1, "审计一行")

	splits = r.splits()
	has(t, r.mustRun("reopen", r.id, "--member", "W1"), "已在线", "不重复启动")
	eq(t, r.splits(), splits, "在线成员不 split")
	eq(t, r.sends(), sends+1, "在线成员不再输入")
}

// 按角色名查找只列出该角色。
func TestReopenByRoleName(t *testing.T) {
	r := newRexReopen(t)
	out := r.mustRun("reopen", r.id+"_execute")
	has(t, out, "W1", "命中 Worker")
	hasNot(t, out, "  O1 ", "只列该角色")
	has(t, r.mustFail("reopen", r.id+"_exec"), "没有", "不做后缀解析")
}

func TestReopenRexAllClosedFromNewTab(t *testing.T) {
	r := newRexReopen(t)
	o1, w1, a1 := r.pane("O1"), r.pane("W1"), r.pane("A1")
	wsess := r.session("W1")
	r.close("B0", o1, w1, a1)
	r.newTab("N0")
	os.Remove(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "p", wsess+".jsonl"))

	sends := r.sends()
	out := r.mustFail("reopen", r.id, "--all")
	has(t, out, "O1 已回到编组", "O1 先恢复")
	has(t, out, "找不到会话", "W1 缺记录")
	has(t, out, "未执行：A1", "其余不执行")
	has(t, out, "仍处于关闭状态", "仍有关闭成员时不建议 init")
	eq(t, r.sends(), sends+1, "只恢复了一个")
	eq(t, fmt.Sprint(r.rexTeamMap(t, r.id)["anchor"].(map[string]any)["pane_id"]), "N0", "锚点改到调用者")

	writeTranscript(t, wsess)
	out = r.mustRun("reopen", r.id, "--all")
	has(t, out, "O1 已在线", "已恢复的不重复启动")
	has(t, out, "W1 已回到编组", "W1")
	has(t, out, "A1 已回到编组", "A1")
	eq(t, r.sends(), sends+3, "每个成员恰一次")
}

func TestReopenRexAllClosedNeedsFreeCallerPane(t *testing.T) {
	r := newRexReopen(t)
	r.close("B0", r.pane("O1"), r.pane("W1"), r.pane("A1"))
	before := r.bytes()
	t.Setenv("REX_BLOCK", "")
	has(t, r.mustFail("reopen", r.id, "--member", "O1"), "新开一个", "无调用者 pane")
	r.newTab("N0")
	r.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			b.CWD = r.root
		}
	})
	has(t, r.mustFail("reopen", r.id, "--member", "O1"), "cwd", "cwd 不符")
	eq(t, r.bytes(), before, "零写入")
}

func TestReopenRexAnchorClosedMembersAlive(t *testing.T) {
	r := newRexReopen(t)
	r.close("B0", r.pane("W1"))
	r.mustRun("reopen", r.id, "--member", "W1")
	eq(t, fmt.Sprint(r.rexTeamMap(t, r.id)["anchor"].(map[string]any)["pane_id"]), "B0", "有成员存活时锚点保持记录")
	r.rexCaller(r.pane("O1"))
	r.mustRun("rebind", "--team", r.id, "--preflight")
}

func TestReopenRexWrongSessionKeepsPending(t *testing.T) {
	r := newRexReopen(t)
	r.rexTeamEdit(r.id, func(m map[string]any) { rexRole(m, "W1")["stale"] = true })
	r.close(r.pane("W1"))
	sends := r.sends()
	t.Setenv("NAKAMA_FAKE_REX_RESUME_SESSION", "other-session")
	has(t, r.mustFail("reopen", r.id, "--member", "W1"), "不一致", "错会话")
	eq(t, fmt.Sprint(r.rexTeamMap(t, r.id)["pending"].(map[string]any)["step"]), "reopen", "pending 保留")
	eq(t, fmt.Sprint(r.role("W1")["stale"]), "true", "未观测到原会话不清 stale")
	eq(t, r.session("W1") != "other-session", true, "不冻结错误会话")

	has(t, r.mustFail("reopen", r.id, "--member", "W1"), "手工运行", "给出手工命令")
	eq(t, r.sends(), sends+1, "不再输入")
	has(t, r.mustFail("reopen", r.id, "--member", "A1"), "尚未确认", "其他成员先等对账")
	saved := pidAlive
	pidAlive = func(int) bool { return true }
	out := r.mustFail("reopen", r.id, "--member", "W1")
	has(t, out, "仍在运行", "会话在运行")
	hasNot(t, out, "--resume", "会话在运行时不给手工命令")
	pidAlive = saved

	t.Setenv("NAKAMA_FAKE_REX_RESUME_SESSION", "")
	r.close(r.pane("W1"))
	has(t, r.mustRun("reopen", r.id, "--member", "W1"), "已回到编组", "关掉该 pane 后重跑成功")
	eq(t, r.role("W1")["stale"] == true, false, "stale 清除")
	eq(t, r.sends(), sends+2, "第二次启动")
}

func TestReopenRexRunFailureNeverTypesTwice(t *testing.T) {
	r := newRexReopen(t)
	r.close(r.pane("W1"))
	sends := r.sends()
	t.Setenv("NAKAMA_FAKE_REX_ENTER_FAIL", "1")
	has(t, r.mustFail("reopen", r.id, "--member", "W1"), "不重发", "Run 失败")
	t.Setenv("NAKAMA_FAKE_REX_ENTER_FAIL", "")
	has(t, r.mustFail("reopen", r.id, "--member", "W1"), "手工运行", "只给命令")
	eq(t, r.sends(), sends+1, "只输入过一次")

	before := r.bytes()
	has(t, r.mustFail("init", "--team", r.id), "reopen "+r.id, "init 指向 reopen")
	has(t, r.mustFail("resolve", "--team", r.id, "--delivered"), "reopen "+r.id, "resolve 指向 reopen")
	has(t, r.mustFail("rebind", "--team", r.id, "--preflight"), "reopen "+r.id, "rebind 指向 reopen")
	out := r.mustRun("status", "--team", r.id)
	has(t, out, "reopen "+r.id+" --member W1", "status 提示")
	hasNot(t, out, "candidate（", "不给 rebind 提示")
	eq(t, r.bytes(), before, "均不写状态")

	body := filepath.Join(r.root, "draft.md")
	os.WriteFile(body, []byte("正文\n"), 0o644)
	r.rexCaller(r.pane("O1"))
	has(t, r.mustRun("send", "--team", r.id, "--task", "op", "--to", "A1", "--title", "核对", "--file", body), "delivery=SENT", "其他成员照常收发")
}

func TestReopenRexConfirmationLost(t *testing.T) {
	r := newRexReopen(t)
	r.close(r.pane("W1"))
	sends := r.sends()
	t.Setenv("NAKAMA_FAKE_REX_ENTER_LOST", "1")
	r.mustFail("reopen", r.id, "--member", "W1")
	t.Setenv("NAKAMA_FAKE_REX_ENTER_LOST", "")
	has(t, r.mustRun("reopen", r.id, "--member", "W1"), "已回到编组", "对账收尾")
	eq(t, r.sends(), sends+1, "不重发")
}

// split 与 Run 之间会话在别处打开：pending 保留，不输入。
func TestReopenRexLiveBeforeRun(t *testing.T) {
	r := newRexReopen(t)
	r.close(r.pane("W1"))
	calls := 0
	pidAlive = func(int) bool { calls++; return calls > 1 }
	// 第一次探测只问到 W1 的旧记录。
	for _, f := range mustGlob(t, filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "sessions", "*.json")) {
		b, _ := os.ReadFile(f)
		if !strings.Contains(string(b), r.session("W1")) {
			os.Remove(f)
		}
	}
	sends := r.sends()
	has(t, r.mustFail("reopen", r.id, "--member", "W1"), "仍在运行", "Run 前复核")
	eq(t, r.sends(), sends, "零输入")
	eq(t, fmt.Sprint(r.rexTeamMap(t, r.id)["pending"].(map[string]any)["step"]), "reopen", "pending 保留")
	pidAlive = func(int) bool { return false }
	has(t, r.mustFail("reopen", r.id, "--member", "W1"), "手工运行", "新 pane 仍在：只给命令")
	eq(t, r.sends(), sends, "仍零输入")
}

func mustGlob(t *testing.T, p string) []string {
	t.Helper()
	m, err := filepath.Glob(p)
	if err != nil || len(m) == 0 {
		t.Fatalf("glob %s: %v %v", p, m, err)
	}
	return m
}

func TestReopenRefusalsWriteNothing(t *testing.T) {
	r := newRexReopen(t)
	r.close(r.pane("W1"))
	before, splits := r.bytes(), r.splits()
	sess := r.session("W1")
	refuse := func(want, why string) {
		t.Helper()
		has(t, r.mustFail("reopen", r.id, "--member", "W1"), want, why)
		eq(t, r.bytes(), before, why+"：零写入")
		eq(t, r.splits(), splits, why+"：不 split")
	}
	saved := pidAlive
	pidAlive = func(int) bool { return true }
	refuse("仍在运行", "别处打开")
	pidAlive = saved

	bad := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "sessions", "7.json")
	os.WriteFile(bad, []byte("{"), 0o600)
	refuse("无法确认", "记录读不出")
	os.Remove(bad)

	tr := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "p", sess+".jsonl")
	os.Remove(tr)
	refuse("找不到会话", "缺对话记录")
	writeTranscript(t, sess)

	os.Rename(r.proj, r.proj+".gone")
	refuse("工作目录不存在", "缺 cwd")
	os.Rename(r.proj+".gone", r.proj)

	has(t, r.mustFail("reopen", "task_nothing"), "建组的那台机器", "没有记录")
	eq(t, r.bytes(), before, "零写入")
}

func TestReopenSeveralMatchesAndOrca(t *testing.T) {
	r := newRexReopen(t)
	state := filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "runtimes")
	var m map[string]any
	json.Unmarshal(rexTeamBytes(t, r.id), &m)
	m["runtime"] = "orca"
	b, _ := json.Marshal(m)
	os.MkdirAll(filepath.Join(state, "orca", "teams"), 0o700)
	orca := filepath.Join(state, "orca", "teams", r.id+".json")
	os.WriteFile(orca, b, 0o600)
	t.Setenv("NAKAMA_RUNTIME", "")
	has(t, r.mustFail("reopen", r.id), "多条记录", "多处命中")
	t.Setenv("NAKAMA_RUNTIME", "orca")
	has(t, r.mustFail("reopen", r.id, "--all"), "Orca", "Orca 拒绝")
	after, _ := os.ReadFile(orca)
	eq(t, string(after), string(b), "零写入")
}

// 停用成员与归档编组只打开历史对话，状态文件逐字节不变。
func TestReopenHistoryOnly(t *testing.T) {
	r := newRexReopen(t)
	body := filepath.Join(r.root, "draft.md")
	os.WriteFile(body, []byte("正文\n"), 0o644)
	r.rexCaller(r.pane("O1"))
	r.mustRun("send", "--team", r.id, "--task", "op", "--to", "W1", "--title", "派单", "--file", body)
	old, sess := r.pane("W1"), r.session("W1")
	r.mustRun("swap", "--team", r.id, "--role", "worker")
	r.close(old)
	r.newTab("N0")

	before, sends := r.bytes(), r.sends()
	out := r.mustRun("reopen", r.id)
	has(t, out, "仅可打开历史对话", "停用成员")
	out = r.mustRun("reopen", r.id, "--member", "W1")
	has(t, out, "仅打开了历史对话", "历史")
	has(t, out, "不能在其中收发消息", "区分")
	eq(t, r.sends(), sends+1, "运行一次")
	eq(t, r.bytes(), before, "停用成员不写状态")
	has(t, strings.Join(r.rexCalls(), "\n"), "--resume '"+sess+"'", "续接台账里的会话")
	has(t, r.mustFail("reopen", r.id, "--member", "W1"), "仍在运行", "同一会话不开第二个写者")

	r.mustRun("down", "--team", r.id, "--yes")
	archive := filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "runtimes", "rex", "archive", r.id+".json")
	arch, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	r.close(r.pane2(arch, "O1"))
	out = r.mustRun("reopen", r.id, "--member", "O1")
	has(t, out, "仅打开了历史对话", "归档 Owner")
	after, _ := os.ReadFile(archive)
	eq(t, string(after), string(arch), "归档逐字节不变")
	has(t, r.mustFail("reopen", r.id, "--member", "O1"), "仍在运行", "同一归档第二次 reopen")
	if _, err := os.Stat(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "runtimes", "rex", "teams", r.id+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("不应重新生成在册状态")
	}

	t.Setenv("REX_BLOCK", "")
	r.close("N0")
	r.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			b.Prog = nil
		}
	})
	has(t, r.mustRun("reopen", r.id, "--member", "O1"), "cd ", "定位不到调用者时打印命令")
}

func (r rexReopen) pane2(raw []byte, key string) string {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		r.t.Fatal(err)
	}
	return fmt.Sprint(rexRole(m, key)["pane"])
}

// ---- Herdr ----
func herdrReopenEnv(t *testing.T) *tenv {
	t.Helper()
	e := newEnv(t)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(e.root, "claude"))
	t.Setenv("NAKAMA_FAKE_RUN_SESSION", "1")
	t.Setenv("NAKAMA_FAKE_RENAME_INPLACE", "1")
	stubProbes(t, func(int) bool { return false })
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc", "advisor": "none" }, "projects": {} }`)
	e.mustRun("up")
	e.mustRun("init", "--team", e.teamID())
	for _, k := range []string{"O1", "W1"} {
		writeTranscript(t, e.str("roles", k, "identity", "session"))
	}
	return e
}

func (e *tenv) herdrClose(t *testing.T, pane string) {
	t.Helper()
	rows := readRows(e.names())
	kept := rows[:0]
	for _, r := range rows {
		if r.pane != pane {
			kept = append(kept, r)
		}
	}
	writeRows(e.names(), kept)
	t.Setenv("FAKE_CLOSED_PANES", pane)
}

func TestReopenHerdrRejoinRestoresName(t *testing.T) {
	e := herdrReopenEnv(t)
	id, old := e.teamID(), e.str("roles", "W1", "pane")
	e.herdrClose(t, old)
	has(t, e.mustRun("status", "--team", id), "reopen "+id+" --member W1", "status 提示")
	runs := e.count("pane", "run")
	has(t, e.mustRun("reopen", id, "--member", "W1"), "已回到编组", "回到编组")
	pane := e.str("roles", "W1", "pane")
	if pane == old {
		t.Fatal("应换 pane")
	}
	eq(t, e.count("pane", "run"), runs+1, "一次")
	if e.argvOf("agent", "rename", pane) == nil {
		t.Fatal("应恢复角色名")
	}
	eq(t, e.str("roles", "W1", "identity", "pane_id"), pane, "身份同 pane")
	eq(t, e.str("roles", "W1", "launch_identity", "pane_id"), pane, "启动身份同 pane")
	has(t, e.mustRun("reopen", id, "--member", "W1"), "已在线", "幂等")
}

func TestReopenHerdrClosedEvidence(t *testing.T) {
	e := herdrReopenEnv(t)
	id, pane := e.teamID(), e.str("roles", "W1", "pane")
	sess := e.str("roles", "W1", "identity", "session")
	e.herdrClose(t, pane)
	t.Setenv("FAKE_CLOSED_PANES", "")
	before := func() string { b, _ := os.ReadFile(e.stateFile()); return string(b) }
	state := before()

	t.Setenv("FAKE_PANE_TERM", pane+"=term_new")
	out := e.mustFail("reopen", id, "--member", "W1")
	has(t, out, "rebind", "同 tab 换 terminal 不算关闭")
	has(t, out, "--resume '"+sess+"'", "给出手工命令")

	t.Setenv("FAKE_PANE_TERM", "")
	t.Setenv("FAKE_PANE_QUERY_FAIL", pane)
	has(t, e.mustFail("reopen", id, "--member", "W1"), "读不到", "读不到不算关闭")
	eq(t, before(), state, "零写入")

	// 同号 pane 被复用：terminal 与 cwd 都对不上记录。
	t.Setenv("FAKE_PANE_QUERY_FAIL", "")
	t.Setenv("FAKE_PANE_TERM", pane+"=term_new")
	t.Setenv("FAKE_PANE_CWD", pane+"="+e.root)
	has(t, e.mustRun("reopen", id, "--member", "W1"), "已回到编组", "复用视为关闭")
}

// split 失败停在第 3 步：状态可读，重跑从头开始。
func TestReopenHerdrSplitFailureRestarts(t *testing.T) {
	e := herdrReopenEnv(t)
	id := e.teamID()
	e.herdrClose(t, e.str("roles", "W1", "pane"))
	b, _ := os.ReadFile(e.log + ".split")
	n := 0
	fmt.Sscan(string(b), &n)
	t.Setenv("NAKAMA_FAKE_SPLIT_FAIL_AT", fmt.Sprint(n+1))
	runs := e.count("pane", "run")
	has(t, e.mustFail("reopen", id, "--member", "W1"), "split", "split 失败")
	eq(t, e.str("pending", "step"), "reopen", "pending 保留")
	eq(t, e.count("pane", "run"), runs, "未输入")
	t.Setenv("NAKAMA_FAKE_SPLIT_FAIL_AT", "")
	has(t, e.mustRun("reopen", id, "--member", "W1"), "已回到编组", "重跑从头开始")
	eq(t, e.count("pane", "run"), runs+1, "一次")
}

func TestReopenHerdrEmptySessionWaits(t *testing.T) {
	e := herdrReopenEnv(t)
	id := e.teamID()
	e.herdrClose(t, e.str("roles", "W1", "pane"))
	sess := e.str("roles", "W1", "identity", "session")
	t.Setenv("NAKAMA_FAKE_RUN_SESSION", "")
	has(t, e.mustFail("reopen", id, "--member", "W1"), "尚未上报会话", "空会话不算匹配")
	eq(t, e.str("pending", "step"), "reopen", "pending 保留")
	eq(t, e.str("roles", "W1", "identity", "session"), sess, "不补写冻结会话")
	pane := e.str("roles", "W1", "pane")
	runs := e.count("pane", "run")
	e.rowSet("@"+pane, pane, "term_"+pane, "claude", sess)
	has(t, e.mustRun("reopen", id, "--member", "W1"), "已回到编组", "会话上报后收尾")
	eq(t, e.count("pane", "run"), runs, "不再输入")
}

func TestProbeSession(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	stubProbes(t, func(pid int) bool { return pid == 20 })
	eq(t, probeSession("claude", "s").state, sessionDead, "没有 sessions 目录")
	dir := filepath.Join(root, "sessions")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "10.json"), []byte(`{"pid":10,"sessionId":"s","kind":"interactive","parkedJobId":"j"}`), 0o600)
	eq(t, probeSession("claude", "s").state, sessionDead, "进程已退出")
	os.WriteFile(filepath.Join(dir, "20.json"), []byte(`{"pid":20,"sessionId":"t","kind":"bg","jobId":"j"}`), 0o600)
	eq(t, probeSession("claude", "s"), liveness{sessionLive, 20}, "后台作业仍在")

	const id = "0199aaaa-bbbb-cccc-dddd-eeeeffff0000"
	userOpenFiles = func() (map[int][]string, error) {
		return map[int][]string{7: {"/h/.codex/sessions/2026/12/25/rollout-x-" + id + ".jsonl"}, 8: {"/h/.gemini/antigravity-cli/brain/" + id}}, nil
	}
	eq(t, probeSession("codex", id), liveness{sessionLive, 7}, "codex")
	eq(t, probeSession("agy", id), liveness{sessionLive, 8}, "agy")
	eq(t, probeSession("codex", "other").state, sessionDead, "codex 无持有者")
	userOpenFiles = func() (map[int][]string, error) { return nil, errors.New("timeout") }
	eq(t, probeSession("qodercli", id).state, sessionUnknown, "lsof 失败")
	eq(t, probeSession("pi", id).state, sessionUnknown, "pi")
	eq(t, liveBlocker(Ident{Kind: "pi", Session: id}, true), "", "--yes 放行 pi")
	if liveBlocker(Ident{Kind: "pi", Session: id}, false) == "" || liveBlocker(Ident{Kind: "codex", Session: id}, true) == "" {
		t.Fatal("unknown 应拒绝")
	}
}

// split 已发生但读回失败：成员记录未改，重跑另开新 pane，全程只输入一次。
func TestReopenHerdrSplitReadBackFailureRestarts(t *testing.T) {
	e := herdrReopenEnv(t)
	id, old := e.teamID(), e.str("roles", "W1", "pane")
	e.herdrClose(t, old)
	b, _ := os.ReadFile(e.log + ".split")
	n := 0
	fmt.Sscan(string(b), &n)
	t.Setenv("FAKE_PANE_QUERY_FAIL", fmt.Sprintf("w0:p%d", 10+n))
	runs := e.count("pane", "run")
	has(t, e.mustFail("reopen", id, "--member", "W1"), "terminal_id", "读回失败")
	eq(t, e.str("roles", "W1", "pane"), old, "成员记录未改")
	eq(t, e.str("pending", "step"), "reopen", "pending 保留")
	eq(t, e.count("pane", "run"), runs, "未输入")
	t.Setenv("FAKE_PANE_QUERY_FAIL", "")
	has(t, e.mustRun("reopen", id, "--member", "W1"), "已回到编组", "重跑从头开始")
	eq(t, e.count("pane", "run"), runs+1, "一次")
}

// ---- 审查修复 ----

// 整组 pane 已关，锚点的 pane、workspace、tab 编号被别的项目复用：不得在其中 split，锚点改到调用者。
func TestReopenHerdrReusedAnchorIsNotABase(t *testing.T) {
	for name, reused := range map[string]func(e *tenv) string{
		"anchor": func(e *tenv) string { return e.str("anchor", "pane_id") },
		"member": func(e *tenv) string { return e.str("roles", "W1", "pane") },
	} {
		t.Run(name, func(t *testing.T) {
			e := herdrReopenEnv(t)
			id, anchor := e.teamID(), e.str("anchor", "pane_id")
			foreign := reused(e)
			closed := []string{}
			for _, p := range []string{anchor, e.str("roles", "O1", "pane"), e.str("roles", "W1", "pane")} {
				if p != foreign {
					closed = append(closed, p)
				}
			}
			writeRows(e.names(), nil)
			t.Setenv("FAKE_CLOSED_PANES", strings.Join(closed, ","))
			t.Setenv("FAKE_PANE_TERM", foreign+"=term_foreign")
			t.Setenv("FAKE_PANE_CWD", foreign+"="+e.root)
			t.Setenv("HERDR_PANE_ID", "w0:p50")

			out := e.mustRun("reopen", id, "--all")
			has(t, out, "O1 已回到编组", "O1")
			has(t, out, "W1 已回到编组", "W1")
			eq(t, e.str("anchor", "pane_id"), "w0:p50", "锚点改到调用者")
			for _, argv := range e.argvs() {
				if len(argv) > 2 && argv[0] == "pane" && argv[1] == "split" && slices.Contains(argv[2:], foreign) && foreign != anchor {
					t.Fatalf("不得以被复用的 pane 为起点：%v", argv)
				}
			}
			has(t, e.mustRun("init", "--team", id), "READY", "之后 init 能就绪")
			t.Setenv("HERDR_PANE_ID", e.str("roles", "O1", "pane"))
			e.mustRun("rebind", "--team", id, "--preflight")
		})
	}
}

// down 之后 pane 仍开着：pi 归档成员按记录 pane 上的会话判活，--yes 也不放行。
func TestReopenPiHistoryStillInRecordedPane(t *testing.T) {
	e := herdrReopenEnv(t)
	id, pane, name := e.teamID(), e.str("roles", "W1", "pane"), e.str("roles", "W1", "name")
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc", "advisor": "none", "pi_provider": "prov" }, "projects": {} }`)
	dir := filepath.Join(e.root, ".pi", "agent", "sessions", "p")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "x_pisess.jsonl"), []byte("{}\n"), 0o600)
	e.rowSet(name, pane, "term_"+pane, "pi", "pisess")
	e.stateSet(func(m map[string]any) {
		w := dig(m, "roles", "W1").(map[string]any)
		w["engine"] = "pi/some-model"
		for _, k := range []string{"identity", "launch_identity"} {
			w[k].(map[string]any)["kind"], w[k].(map[string]any)["session"] = "pi", "pisess"
		}
	})
	e.mustRun("down", "--team", id, "--yes")
	t.Setenv("HERDR_PANE_ID", "w0:p50")
	runs := e.count("pane", "run")

	out := e.mustRun("reopen", id)
	has(t, out, "仍在记录的 pane "+pane, "列表说明")
	hasNot(t, out, "--member W1", "不给命令")
	has(t, e.mustFail("reopen", id, "--member", "W1", "--yes"), "仍在记录的 pane", "--yes 不放行")
	eq(t, e.count("pane", "run"), runs, "零输入")

	// 宿主读不到时照旧：pi 凭 --yes 打开。
	t.Setenv("NAKAMA_FAKE_GET_FAIL", "1")
	has(t, e.mustRun("reopen", id), "--member W1 --yes", "读不到时给出命令")
}

// stale 但 pane 与会话都在：不清 stale、不算在线。
func TestReopenStaleButIntact(t *testing.T) {
	r := newRexReopen(t)
	r.rexTeamEdit(r.id, func(m map[string]any) { rexRole(m, "W1")["stale"] = true })
	before, splits := r.bytes(), r.splits()
	out := r.mustRun("reopen", r.id+"_execute")
	has(t, out, "在线但 stale", "列表")
	has(t, out, "--member W1", "列表命令")
	has(t, r.mustFail("reopen", r.id, "--member", "W1"), "不能接收消息", "非零退出")
	r.mustFail("reopen", r.id, "--all")
	eq(t, r.bytes(), before, "不清 stale")
	eq(t, r.splits(), splits, "不 split")
}

// 恢复失败后不提示 init：前面成功的成员也一样，pending 会让 init 拒绝。
func TestReopenNoInitAdviceAfterFailure(t *testing.T) {
	r := newRexReopen(t)
	r.close(r.pane("W1"))
	t.Setenv("NAKAMA_FAKE_REX_RESUME_SESSION", "other-session")
	out := r.mustFail("reopen", r.id, "--member", "W1")
	hasNot(t, out, "init --team", "失败的成员不算回到编组")

	// 先收掉上面的 pending：它会让 W1 排到最前。
	t.Setenv("NAKAMA_FAKE_REX_RESUME_SESSION", "")
	r.close(r.pane("W1"))
	r.mustRun("reopen", r.id, "--member", "W1")

	// O1 恢复成功、W1 停在未确认：假宿主对两者都报 O1 的会话。
	r.close(r.pane("W1"), r.pane("O1"))
	t.Setenv("NAKAMA_FAKE_REX_RESUME_SESSION", r.session("O1"))
	out = r.mustFail("reopen", r.id, "--member", "O1", "--member", "W1")
	has(t, out, "O1 已回到编组", "前面的成员成功")
	hasNot(t, out, "init --team", "有未确认的 pending")
}

// 启动对话框在屏时保留 pending，消失后重跑直接收尾、不再输入。
func TestReopenStartupDialogKeepsPending(t *testing.T) {
	e := herdrReopenEnv(t)
	id := e.teamID()
	e.herdrClose(t, e.str("roles", "W1", "pane"))
	t.Setenv("FAKE_PANE_TEXT", "Do you trust this folder?\nEnter confirm · Esc cancel")
	runs := e.count("pane", "run")
	has(t, e.mustFail("reopen", id, "--member", "W1"), "启动对话框", "对话框在屏")
	eq(t, e.str("pending", "step"), "reopen", "pending 保留")
	t.Setenv("FAKE_PANE_TEXT", "")
	has(t, e.mustRun("reopen", id, "--member", "W1"), "已回到编组", "对话框消失后收尾")
	eq(t, e.count("pane", "run"), runs+1, "只输入一次")
}

// 重开后还没收发过消息就被换下：会话取自 rebinds 审计行。
func TestReopenRetiredSessionFromAudit(t *testing.T) {
	r := newRexReopen(t)
	sess := r.session("W1")
	r.close(r.pane("W1"))
	r.mustRun("reopen", r.id, "--member", "W1")
	pane := r.pane("W1")
	r.rexCaller(r.pane("O1"))
	r.mustRun("swap", "--team", r.id, "--role", "worker")
	r.close(pane)
	r.newTab("N0")
	has(t, r.mustRun("reopen", r.id, "--member", "W1"), "仅打开了历史对话", "审计行提供会话")
	has(t, strings.Join(r.rexCalls(), "\n"), "--resume '"+sess+"'", "原会话")
}
