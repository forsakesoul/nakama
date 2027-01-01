package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

type grantEnv struct {
	*tenv
	a, b, c, d string // a、d 同仓；b、c 各在独立仓库
	body       string
	dirs       map[string]string
}

// runIn 在组外终端里执行需要确认的命令。
func (g *grantEnv) runIn(input string, args ...string) (bool, string) {
	g.t.Helper()
	return g.runAt("", strings.NewReader(input), args...)
}

// runAt 从指定 pane（空串即组外终端）执行，确认答复从 in 读。
func (g *grantEnv) runAt(pane string, in io.Reader, args ...string) (bool, string) {
	g.t.Helper()
	g.t.Setenv("HERDR_PANE_ID", pane)
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: g.repoRoot, st: newStore(), in: bufio.NewReader(in)}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	defer a.unlockAll()
	err := a.dispatch(args)
	return err == nil, buf.String()
}

func (g *grantEnv) grant(x, y string) string {
	g.t.Helper()
	ok, out := g.runIn("y\n", "project", "grant", "--team", x, "--to-team", y)
	if !ok {
		g.t.Fatalf("授权应成功：\n%s", out)
	}
	return out
}

func (g *grantEnv) revoke(x, y string) {
	g.t.Helper()
	if ok, out := g.runIn("y\n", "project", "revoke", "--team", x, "--to-team", y); !ok {
		g.t.Fatalf("撤销应成功：\n%s", out)
	}
}

func (g *grantEnv) as(team string) *grantEnv {
	g.t.Setenv("HERDR_PANE_ID", ownerPane(g.t, team))
	return g
}

func (g *grantEnv) send(from, to, task string, extra ...string) (bool, string) {
	g.t.Helper()
	g.as(from)
	return g.run(append([]string{"send", "--team", from, "--task", task, "--to-team", to, "--title", "同步：x", "--file", g.body}, extra...)...)
}

// onConfirm 在命令读取确认答复时（提示已显示、尚未加锁）执行 fn，然后答 y。
type onConfirm struct {
	fn     func()
	answer io.Reader
}

func (r *onConfirm) Read(p []byte) (int, error) {
	if fn := r.fn; fn != nil {
		r.fn = nil
		fn()
	}
	return r.answer.Read(p)
}

func confirmAfter(fn func()) io.Reader {
	return &onConfirm{fn: fn, answer: strings.NewReader("y\n")}
}

// grantLocked 报告授权锁此刻是否被持有。
func grantLocked(t *testing.T) bool {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(projectsDir(), grantLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return true
	}
	syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// links 登记 a↔b、b↔c：a 与 c 之间没有直接关联。
func grantSetup(t *testing.T) *grantEnv {
	t.Helper()
	old, oldOut := stdinIsTTY, stdoutIsTTY
	stdinIsTTY, stdoutIsTTY = func() bool { return true }, func() bool { return true }
	t.Cleanup(func() { stdinIsTTY, stdoutIsTTY = old, oldOut })
	e := newEnv(t)
	e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc", "advisor": "none" }, "projects": {} }`)
	t.Setenv("NAKAMA_FAKE_RUN_SESSION", "1")    // 授权绑定 Owner 会话号
	t.Setenv("NAKAMA_FAKE_RENAME_INPLACE", "1") // 改名保留会话号
	for _, k := range []string{"REX_BLOCK", "ORCA_TERMINAL_HANDLE"} {
		t.Setenv(k, "")
	}
	g := &grantEnv{tenv: e, dirs: map[string]string{}, body: filepath.Join(e.root, "draft.md")}
	os.WriteFile(g.body, []byte("接口字段：id、name\n"), 0o644)
	up := func(dir, pane string) string {
		t.Setenv("FAKE_ANCHOR_CWD", dir)
		t.Setenv("FAKE_ANCHOR_PANE", pane)
		e.mustRun("up")
		id := newStore().findByAnchor(pane)
		e.mustRun("init", "--team", id)
		g.dirs[id] = dir
		return id
	}
	repo := func(name string) string {
		dir := filepath.Join(e.root, name)
		os.MkdirAll(dir, 0o755)
		if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
			t.Fatalf("git init: %v %s", err, out)
		}
		return dir
	}
	g.a = up(e.proj, "w0:p0")
	bDir, cDir := repo("repo-b"), repo("repo-c")
	g.b = up(bDir, "w0:p91")
	g.c = up(cDir, "w0:p92")
	g.d = up(e.proj, "w0:p93")
	e.mustRun("project", "init", e.proj, bDir)
	e.mustRun("project", "init", bDir, cDir)
	return g
}

func (g *grantEnv) rows(team, task string) int {
	return len(readLedger(filepath.Join(mustLoad(g.t, team).TaskDir, task)))
}

func (g *grantEnv) inbox(team string) []message {
	return inboxLatest(readLedger(filepath.Join(mustLoad(g.t, team).TaskDir, inboxDirName)))
}

func TestGrantRoundTrip(t *testing.T) {
	g := grantSetup(t)
	ok, out := g.send(g.a, g.b, "op")
	eq(t, ok, false, "授权前不能发："+out)
	has(t, out, crossDenied(g.b), "泛化拒绝")

	out = g.grant(g.a, g.b)
	t.Log(out)
	for _, want := range []string{g.a, g.b, realPath(g.dirs[g.b]), "确认授权？"} {
		has(t, out, want, "确认前显示双方")
	}
	path := grantPath(newStore(), g.a, g.b)
	st, err := os.Stat(path)
	eq(t, err, nil, "记录存在")
	eq(t, st.Mode().Perm().String(), "-rw-------", "私有文件")
	raw, _ := os.ReadFile(path)
	t.Log(string(raw))

	ok, out = g.send(g.a, g.b, "op")
	eq(t, ok, true, out)
	p := g.lastPrompt(mustLoad(t, g.b).role("O1").Name)
	bInbox := filepath.Join(mustLoad(t, g.b).TaskDir, inboxDirName)
	has(t, p, "file="+filepath.Join(bInbox, g.a+"__op__O1-000.md"), "收件人拿本仓副本")
	hasNot(t, p, realPath(g.proj)+"/", "不给发件仓库路径")
	in := g.inbox(g.b)
	eq(t, len(in), 1, "入站一条")
	eq(t, in[0].Sender == nil && in[0].Grant != "", true, "入站行不带发件方身份")

	peers := g.as(g.a).mustRun("status", "--repo", "--peers", "--team", g.a)
	has(t, peers, "peer team="+g.b+" "+herdrNumber(t, g.b)+" 号 o1="+mustLoad(t, g.b).role("O1").Name+" available=true", "发现对端")
	hasNot(t, peers, g.c, "只列已授权")
	g.as(g.b)
	ok, out = g.run("send", "--team", g.b, "--task", "tb", "--to-team", g.a, "--responds-to", "op/O1-000", "--status", "DONE", "--title", "完成：x", "--file", g.body)
	eq(t, ok, true, out)
	has(t, g.as(g.a).mustRun("status", "--team", g.a), "task op: messages=1 open=0", "回复结清")

	// 同仓第三组看不到对端。只含跨仓消息的任务整个不出现，混合任务只算本地行。
	ok, out = g.send(g.a, g.b, "only274")
	eq(t, ok, true, out)
	ok, out = g.send(g.a, g.b, "mixed274")
	eq(t, ok, true, out)
	g.as(g.a).mustRun("send", "--team", g.a, "--task", "mixed274", "--to", "W1", "--title", "本地：y", "--file", g.body)
	has(t, g.as(g.a).mustRun("status", "--team", g.a), "task mixed274: messages=2", "本组看到全部")
	g.as(g.d)
	// 收起等准入判断用的推导不随观看者过滤。
	view := &app{stdout: &syncBuf{}, stderr: &syncBuf{}, st: newStore()}
	view.rt = herdr.Runtime{Stdout: view.stdout, Stderr: view.stderr}
	count := func(reports []taskReport) (open int) {
		for _, r := range reports {
			open += r.Open
		}
		return open
	}
	ta := mustLoad(t, g.a)
	eq(t, count(view.taskReports(ta)) > count(view.visibleTaskReports(ta)), true, "别组看不到的未结请求仍计入准入判断")
	seen := g.mustRun("status", "--team", g.a)
	has(t, seen, "task mixed274: messages=1", "只算可见行")
	has(t, seen, " tasks=1 ", "任务数不含隐藏任务")
	dir := filepath.Join(mustLoad(t, g.a).TaskDir, "mixed274")
	mine, _ := os.ReadDir(dir)
	size := int64(0)
	for _, f := range mine {
		info, err := f.Info()
		if err != nil {
			t.Fatal(err)
		}
		size += info.Size()
	}
	has(t, seen, fmt.Sprintf(" files=%d size=%s", len(mine), humanSize(size)), "files 与 size 只算可见任务")
	for _, args := range [][]string{{"status", "--team", g.a}, {"status", "--repo", "--team", g.d}, {"status", "--team", g.a, "--json"}, {"status", "--repo", "--team", g.d, "--json"}, {"attention"}} {
		_, out := g.run(args...)
		hasNot(t, out, "only274", strings.Join(args, " ")+" 不显示隐藏任务")
		hasNot(t, out, "task op:", strings.Join(args, " ")+" 不显示隐藏任务")
	}
	for _, args := range [][]string{{"status", "--team", g.a}, {"status", "--repo", "--team", g.d}, {"attention"}, {"status", "--team", g.a, "--json"}} {
		_, out := g.run(args...)
		hasNot(t, out, g.b, strings.Join(args, " ")+" 不显示对端")
		hasNot(t, out, "同步：x", strings.Join(args, " ")+" 不显示标题")
	}
	_, out = g.run("status", "--repo", "--peers", "--team", g.a)
	hasNot(t, out, g.b, "别组不能查对端")
}

func TestGrantRefusals(t *testing.T) {
	g := grantSetup(t)
	grantArgs := []string{"project", "grant", "--team", g.a, "--to-team", g.b}
	for _, key := range []string{"O1", "W1"} {
		ok, out := g.runAt(string(mustLoad(t, g.a).role(key).Pane), strings.NewReader("y\n"), grantArgs...)
		eq(t, ok, false, out)
		has(t, out, "不能给自己授权", key+" 自授被拒")
	}
	stdinIsTTY = func() bool { return false }
	ok, out := g.runIn("y\n", grantArgs...)
	eq(t, ok, false, "管道输入："+out)
	stdinIsTTY = func() bool { return true }
	ok, out = g.runIn("y\n", append(grantArgs, "--yes")...)
	eq(t, ok, false, "没有 --yes："+out)
	_, out = g.runIn("n\n", grantArgs...)
	has(t, out, "已取消", "答否")
	_, err := os.Stat(filepath.Dir(grantPath(newStore(), g.a, g.b)))
	eq(t, os.IsNotExist(err), true, "拒绝与取消零写入")

	// 不沿关联链传递：a↔b、b↔c 都授权后 a 仍发不到 c。
	g.grant(g.a, g.b)
	g.grant(g.b, g.c)
	ok, out = g.runIn("y\n", "project", "grant", "--team", g.a, "--to-team", g.c)
	eq(t, ok, false, "未直接关联："+out)
	_, unknown := g.send(g.a, "no-such-team", "op")
	_, denied := g.send(g.a, g.c, "op")
	eq(t, strings.ReplaceAll(unknown, "no-such-team", g.c), denied, "未授权与不存在同一句拒绝")
	t.Log(denied)
	eq(t, g.rows(g.a, "op"), 0, "零写入")
	t.Setenv("NAKAMA_LANG", "en")
	_, out = g.send(g.a, g.c, "op")
	has(t, out, "not authorized", "英文")
	t.Log(out)
}

func TestGrantRevokeWhileWaiting(t *testing.T) {
	g := grantSetup(t)
	g.grant(g.a, g.b)
	bOwner := mustLoad(t, g.b).role("O1").Name
	// 一条已送达待回复（a→b），一条忙时未送达（b→a）。
	ok, out := g.send(g.a, g.b, "op")
	eq(t, ok, true, out)
	t.Setenv("FAKE_WORKING_SUFFIX", "_design")
	ok, out = g.send(g.b, g.a, "tb")
	eq(t, ok, false, out)
	has(t, out, "delivery=NOT_SENT", "忙时未送达")
	ok, out = g.send(g.a, g.b, "op2")
	eq(t, ok, false, out)
	g.revoke(g.a, g.b)
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	prompts, inbound := len(g.prompts(bOwner)), len(g.inbox(g.b))

	for _, extra := range [][]string{nil, {"--wait-idle", "1m"}} {
		ok, out = g.as(g.a).run(append([]string{"send", "--team", g.a, "--resend", "op2/O1-000"}, extra...)...)
		eq(t, ok, false, "撤权后不补投："+out)
	}
	ok, out = g.as(g.b).run("send", "--team", g.b, "--task", "tb", "--to-team", g.a, "--responds-to", "op/O1-000", "--status", "DONE", "--title", "完成：x", "--file", g.body)
	eq(t, ok, false, "撤权后不能回复："+out)
	eq(t, len(g.prompts(bOwner)), prompts, "零投递")
	eq(t, len(g.inbox(g.b)), inbound, "收件箱不再新增")

	a := g.as(g.a).mustRun("status", "--team", g.a)
	t.Log(a)
	has(t, a, "REVOKED  op/O1-000", "已送达未答复")
	has(t, a, "task op: messages=1 open=0", "不计未结")
	has(t, a, "task op2: messages=1 open=0", "未送达也不计")
	b := g.as(g.b).mustRun("status", "--team", g.b)
	t.Log(b)
	has(t, b, "REVOKED "+g.a+":O1→O1 op/O1-000", "入站不再需要答复")
	has(t, b, "open=0 unreconciled", "入站不计")
	has(t, b, "task tb: messages=1 open=0", "反方向未送达不计")
	for _, team := range []string{g.a, g.b} {
		out := g.as(team).mustRun("attention")
		hasNot(t, out, "op/O1-000", "不提醒")
		hasNot(t, out, "tb/O1-000", "不提醒")
	}
	g.as(g.a).mustRun("accept", "--team", g.a, "--task", "op", "--strict")
	g.as(g.b).mustRun("accept", "--team", g.b, "--task", "tb", "--strict")

	// 重新授权不让旧消息复活。
	g.grant(g.a, g.b)
	ok, out = g.as(g.a).run("send", "--team", g.a, "--resend", "op2/O1-000")
	eq(t, ok, false, "旧代次不套用新授权："+out)
	eq(t, len(g.prompts(bOwner)), prompts, "零投递")
}

func TestGrantInvalidation(t *testing.T) {
	g := grantSetup(t)
	state := func() string {
		a := &app{stdout: &syncBuf{}, stderr: &syncBuf{}, st: newStore()}
		gen, _ := a.grantState(g.a, g.b, true)
		return gen
	}
	g.grant(g.a, g.b)
	first := state()
	eq(t, first != "", true, "有效")
	edit := func(change func(*Role)) {
		tm := mustLoad(t, g.b)
		change(tm.role("O1"))
		if err := newStore().save(tm); err != nil {
			t.Fatal(err)
		}
	}
	// 重启后同一会话经 rebind 接回：terminal 变了，授权不变。
	before := mustLoad(t, g.b)
	for _, key := range before.members() {
		r := before.role(key)
		g.rowDel(r.Name)
		g.rowDel("@" + string(r.Pane))
		g.rowSet("@"+string(r.Pane), string(r.Pane), "term_new_"+string(r.Pane), r.Identity.Kind, r.Identity.Session)
	}
	t.Setenv("FAKE_ANCHOR_CWD", g.dirs[g.b]) // fake 按当前环境报 pane 目录
	t.Setenv("FAKE_ANCHOR_PANE", "w0:p91")
	g.mustRun("rebind", "--team", g.b)
	eq(t, mustLoad(t, g.b).role("O1").Identity.TerminalID, "term_new_"+string(before.role("O1").Pane), "已重绑")
	eq(t, state(), first, "同会话仍有效")
	old := *mustLoad(t, g.b).role("O1").Identity
	// 换会话即失效，换回来也不复活。
	edit(func(r *Role) { r.Identity.Session = "sess-other" })
	eq(t, state(), "", "换会话失效")
	edit(func(r *Role) { *r.Identity = old })
	eq(t, state(), "", "不复活")

	g.grant(g.a, g.b)
	eq(t, state() != "", true, "重新授权")
	g.mustRun("project", "unlink", g.proj, g.dirs[g.b])
	eq(t, state(), "", "unlink 失效")
	g.mustRun("project", "init", g.proj, g.dirs[g.b])
	eq(t, state(), "", "再关联不复活")

	// 看不到授权记录时发生的 unlink、再关联，同样不复活。
	g.grant(g.a, g.b)
	path := grantPath(newStore(), g.a, g.b)
	raw, _ := os.ReadFile(path)
	os.Remove(path)
	g.mustRun("project", "unlink", g.proj, g.dirs[g.b])
	g.mustRun("project", "init", g.proj, g.dirs[g.b])
	os.WriteFile(path, raw, 0o600)
	eq(t, state(), "", "unlink 标记作废")

	// 宽权限与符号链接一律不认。
	g.grant(g.a, g.b)
	os.Chmod(path, 0o644)
	eq(t, state(), "", "宽权限")
	os.Chmod(path, 0o600)
	eq(t, state() != "", true, "只是读不了，没有作废")
	g.mustRun("down", "--team", g.b, "--yes")
	eq(t, state(), "", "解散失效")
}

func TestGrantNonGitTeam(t *testing.T) {
	g := grantSetup(t)
	setTeamField(t, g.b, "cwd", t.TempDir())
	ok, out := g.runIn("y\n", "project", "grant", "--team", g.a, "--to-team", g.b)
	eq(t, ok, false, out)
	for _, want := range []string{"git rev-parse --show-toplevel --git-common-dir", `up --cwd "$PWD"`, "status --repo --team"} {
		has(t, out, want, "给出具体命令")
	}
	t.Log(out)
}

// 用户手工提交与等待中两处：授权失效后都不再写任何东西。
func TestGrantRevokeBeforeRegisterAndWait(t *testing.T) {
	g := grantSetup(t)
	assignSession(g.tenv, g.b, "O1", "sess-b-owner") // 先固定会话号：授权后再变即永久失效
	g.grant(g.a, g.b)
	owner := mustLoad(t, g.b).role("O1")
	record := filepath.Join(g.root, ".claude", "projects", "p", owner.Identity.Session+".jsonl")
	os.MkdirAll(filepath.Dir(record), 0o755)
	os.WriteFile(record, []byte("{}\n"), 0o644)
	t.Setenv("NAKAMA_FAKE_RECORD", record)

	// 被 hook 拦下后用户在收件人 pane 里提交。
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	ok, out := g.send(g.a, g.b, "op")
	eq(t, ok, false, out)
	p := g.prompts(owner.Name)
	appendRecord(record, "accepted", p[len(p)-1])
	t.Setenv("NAKAMA_FAKE_RECORD", "")
	// 忙时未送达的一条，用于等待中撤销。
	t.Setenv("FAKE_WORKING_SUFFIX", "_design")
	ok, out = g.send(g.a, g.b, "wait")
	eq(t, ok, false, out)
	has(t, out, "delivery=NOT_SENT", "忙时未送达")
	inbound, prompts := len(g.inbox(g.b)), len(g.prompts(owner.Name))

	path := grantPath(newStore(), g.a, g.b)
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(2*time.Second, func() { os.Remove(path) })
	start := time.Now()
	ok, out = g.as(g.a).run("send", "--team", g.a, "--resend", "wait/O1-000", "--wait-idle", "2m")
	eq(t, ok, false, out)
	has(t, out, "authorization_revoked", "等待中撤权即停")
	eq(t, time.Since(start) < time.Minute, true, "不等到期限")

	// 授权不存在时：手工提交不登记。
	before := g.rows(g.a, "op")
	g.as(g.a).run("send", "--team", g.a, "--resend", "op/O1-000")
	eq(t, g.rows(g.a, "op"), before, "不补记送达")

	eq(t, len(g.inbox(g.b)), inbound, "收件箱不新增")
	eq(t, len(g.prompts(owner.Name)), prompts, "零投递")
	t.Setenv("FAKE_WORKING_SUFFIX", "")

	// 对照：记录原样恢复（授权有效）时手工提交只登记。
	if err := os.WriteFile(path, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	out = g.as(g.a).mustRun("send", "--team", g.a, "--resend", "op/O1-000")
	has(t, out, "只做登记", "授权有效时登记")
	eq(t, len(g.prompts(owner.Name)), prompts, "零投递")
}

// wakeGrant 搭一个 Rex 上的跨仓授权：a 发给收起了 Owner 的 b。
func wakeGrant(t *testing.T) (e *tenv, a, b, pane, body string, grant, revoke func()) {
	t.Helper()
	e, a, b, body, grant, revoke = rexGrant(t)
	pane = rexPane(e, b, "O1")
	e.mustRun("rest", "--team", b, "--member", "O1")
	return
}

// rexGrant 搭 Rex 上两个跨仓且已授权 a→b 的编组，调用者是组外终端。
func rexGrant(t *testing.T) (e *tenv, a, b, body string, grant, revoke func()) {
	t.Helper()
	old, oldOut := stdinIsTTY, stdoutIsTTY
	stdinIsTTY, stdoutIsTTY = func() bool { return true }, func() bool { return true }
	t.Cleanup(func() { stdinIsTTY, stdoutIsTTY = old, oldOut })
	e, a = restEnv(t)
	bDir := filepath.Join(e.root, "repo-b")
	os.MkdirAll(bDir, 0o755)
	if out, err := exec.Command("git", "-C", bDir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	e.rexEditState(func(st *fakeRexState) {
		st.Blocks = append(st.Blocks, &fakeRexBlock{ID: "B90", CWD: bDir, Pid: 9000, Fg: "-zsh"},
			&fakeRexBlock{ID: "B91", CWD: e.proj, Pid: 9100, Fg: "-zsh"})
	})
	e.rexCaller("B90")
	e.mustRun("up")
	b = newStore().sub("rex").findByAnchor("B90")
	e.mustRun("init", "--team", b)
	e.writeRestTranscript(restSession(e, b, "O1"), "")
	e.rexCaller("B91") // 组外终端
	e.mustRun("project", "init", e.proj, bDir)
	// human 从不带宿主环境变量的终端授权或撤销。
	human := func(verb string) {
		t.Helper()
		block := os.Getenv("REX_BLOCK")
		os.Setenv("REX_BLOCK", "")
		defer os.Setenv("REX_BLOCK", block)
		var buf syncBuf
		h := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore(), in: bufio.NewReader(strings.NewReader("y\n"))}
		h.rt = herdr.Runtime{Stdout: &buf, Stderr: &buf}
		err := h.dispatch([]string{"project", verb, "--team", a, "--to-team", b})
		h.unlockAll()
		if err != nil {
			t.Fatalf("%s 应成功：%v\n%s", verb, err, buf.String())
		}
	}
	grant, revoke = func() { human("grant") }, func() { human("revoke") }
	grant()
	body = filepath.Join(e.root, "x.md")
	os.WriteFile(body, []byte("跨仓"), 0o644)
	return
}

// revokeAtAdmit 在唤醒动作的准入之前撤销授权。
func revokeAtAdmit(t *testing.T, revoke func()) (hit *bool) {
	old := restHook
	t.Cleanup(func() { restHook = old })
	hit = new(bool)
	restHook = func(stage string) {
		if stage == "admit" && !*hit {
			*hit = true
			revoke()
		}
	}
	return hit
}

// 等待进程还在：撤销后不放行它。授权仍在时照常恢复并送达。
func TestGrantRevokeBeforeWaiterRelease(t *testing.T) {
	e, a, b, pane, body, grant, revoke := wakeGrant(t)
	hit := revokeAtAdmit(t, revoke)
	e.rexCaller(rexPane(e, a, "O1"))
	send := func(task string) (bool, string) {
		return e.run("send", "--team", a, "--task", task, "--to-team", b, "--title", "同步：x", "--file", body)
	}
	ok, out := send("op")
	eq(t, ok, false, out)
	eq(t, *hit, true, "走到唤醒准入")
	has(t, out, L("跨仓授权已撤销或已失效：不再投递。"), "记失效原因")
	eq(t, restResumes(e, pane), 0, "撤权后不唤醒："+out)
	eq(t, restPhase(e, b, "O1"), restRested, "仍收起")

	e.rexCaller("B91")
	grant()
	e.rexCaller(rexPane(e, a, "O1"))
	ok, out = send("op2")
	eq(t, ok, true, out)
	eq(t, restResumes(e, pane), 1, "授权有效时恢复一次")
}

// 等待进程不在：撤销后不在 pane 里输入恢复命令。
func TestGrantRevokeBeforeRelaunch(t *testing.T) {
	e, a, b, pane, body, _, revoke := wakeGrant(t)
	e.restKillWaiter(b, "O1")
	e.restBlock(pane, func(f *fakeRexBlock) { f.Pid += 1000; f.Fg = "vim" })
	e.rexCaller(rexPane(e, a, "O1"))
	ok, out := e.run("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步：x", "--file", body)
	eq(t, ok, false, out)
	has(t, out, "delivery=NOT_SENT", "唤醒失败留下 NOT_SENT")
	e.restBlock(pane, func(f *fakeRexBlock) { f.Fg = "-zsh" })

	hit := revokeAtAdmit(t, revoke)
	ok, out = e.run("send", "--team", a, "--resend", "op/O1-000")
	eq(t, ok, false, out)
	eq(t, *hit, true, "走到唤醒准入")
	eq(t, restResumes(e, pane), 0, "撤权后不唤醒："+out)
	eq(t, restPhase(e, b, "O1"), restRested, "仍收起")
}

// 提示显示之后、答复之前发生变化：授权与撤销都不写，让用户重跑。
func TestGrantChangedDuringConfirm(t *testing.T) {
	g := grantSetup(t)
	path := grantPath(newStore(), g.a, g.b)
	args := func(verb string) []string { return []string{"project", verb, "--team", g.a, "--to-team", g.b} }

	ok, out := g.runAt("", confirmAfter(func() {
		g.mustRun("project", "unlink", g.proj, g.dirs[g.b])
		g.mustRun("project", "init", g.proj, g.dirs[g.b])
	}), args("grant")...)
	eq(t, ok, false, "确认期间解除再关联："+out)
	_, err := os.Lstat(path)
	eq(t, os.IsNotExist(err), true, "不写记录")

	ok, out = g.runAt("", confirmAfter(func() { g.grant(g.a, g.b) }), args("grant")...)
	eq(t, ok, false, "确认期间别处已授权："+out)

	var newer string
	ok, out = g.runAt("", confirmAfter(func() {
		g.grant(g.a, g.b)
		newer = grantStamp(path)
	}), args("revoke")...)
	eq(t, ok, false, "确认期间换了新授权："+out)
	eq(t, grantStamp(path), newer, "新授权保留")
	for _, team := range []string{g.a, g.b} {
		has(t, out, realPath(g.dirs[team]), "撤销时显示双方仓库")
	}
}

// 认不出调用者就拒绝；不带宿主环境变量的终端不受编组文件影响。
func TestGrantCallerUnknown(t *testing.T) {
	g := grantSetup(t)
	args := []string{"project", "grant", "--team", g.a, "--to-team", g.b}
	yes := func() io.Reader { return strings.NewReader("y\n") }
	const shell = "w0:p91" // b 的锚点 shell，不是成员 pane
	real := readDir
	broken := func() {
		readDir = func(dir string) ([]fs.DirEntry, error) {
			if filepath.Base(dir) == "teams" {
				ents, _ := os.ReadDir(dir)
				return ents, errors.New("partial")
			}
			return real(dir)
		}
	}
	t.Cleanup(func() { readDir = real })
	broken()
	for _, pane := range []string{shell, string(mustLoad(t, g.a).role("W1").Pane)} {
		ok, out := g.runAt(pane, yes(), args...)
		eq(t, ok, false, out)
		has(t, out, "普通终端", "枚举出错按无法确认拒绝")
	}
	readDir = real
	g.grant(g.a, g.b)

	os.WriteFile(newStore().file(g.c), []byte("{"), 0o600)
	revoke := []string{"project", "revoke", "--team", g.a, "--to-team", g.b}
	ok, out := g.runAt(shell, yes(), revoke...)
	eq(t, ok, false, out)
	has(t, out, "普通终端", "宿主终端不跳过坏文件")
	ok, out = g.runAt("", yes(), revoke...)
	eq(t, ok, true, out)
}

func TestGrantBadFiles(t *testing.T) {
	g := grantSetup(t)
	g.grant(g.a, g.b)
	path := grantPath(newStore(), g.a, g.b)
	good, err := readGrantFile(path)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{stdout: &syncBuf{}, stderr: &syncBuf{}, st: newStore()}
	for name, edit := range map[string]func(*grantRecord){
		"负计数": func(r *grantRecord) { r.Sides[0].Rebinds = -1 },
		"空会话": func(r *grantRecord) { r.Sides[1].Session = "" },
		"空编组": func(r *grantRecord) { r.Sides[1].Team = "" },
		"空仓库": func(r *grantRecord) { r.Sides[0].Project = "" },
	} {
		rec := *good
		edit(&rec)
		if err := writeGrantFile(path, &rec); err != nil {
			t.Fatal(err)
		}
		gen, known := a.grantState(g.a, g.b, true)
		eq(t, gen == "" && !known, true, name+" 按坏记录处理")
	}

	other := t.TempDir()
	os.Chmod(other, 0o755)
	dir := filepath.Dir(path)
	os.Rename(dir, dir+".bak")
	os.Symlink(other, dir)
	ok, out := g.runIn("y\n", "project", "grant", "--team", g.a, "--to-team", g.b)
	eq(t, ok, false, "grants 是符号链接："+out)
	st, _ := os.Stat(other)
	eq(t, st.Mode().Perm(), os.FileMode(0o755), "不改链接指向目录的权限")
	entries, _ := os.ReadDir(other)
	eq(t, len(entries), 0, "不写进链接指向的目录")
	os.Remove(dir)

	unlinks := filepath.Join(projectsDir(), unlinksName)
	target := filepath.Join(other, "u.json")
	os.WriteFile(target, []byte("{}"), 0o600)
	os.Remove(unlinks)
	os.Symlink(target, unlinks)
	ok, out = g.runIn("y\n", "project", "grant", "--team", g.a, "--to-team", g.b)
	eq(t, ok, false, "unlinks.json 是符号链接："+out)
}

// 准入之后、登记之前撤销：按未授权拒绝，不留任何行。
func TestGrantRevokeBeforeAllocate(t *testing.T) {
	g := grantSetup(t)
	g.grant(g.a, g.b)
	old := crossRegisterHook
	t.Cleanup(func() { crossRegisterHook = old })
	crossRegisterHook = func() {
		pane := os.Getenv("HERDR_PANE_ID")
		g.revoke(g.a, g.b)
		t.Setenv("HERDR_PANE_ID", pane)
	}
	ok, out := g.send(g.a, g.b, "op")
	eq(t, ok, false, out)
	has(t, out, crossDenied(g.b), "同一句拒绝")
	eq(t, g.rows(g.a, "op"), 0, "不留行")
	eq(t, len(g.inbox(g.b)), 0, "收件箱不新增")
}

// 补登记与补写：撤权后拒绝且不建副本；授权有效时副本在授权锁内写。
func TestGrantInboxWritesLocked(t *testing.T) {
	g := grantSetup(t)
	g.grant(g.a, g.b)
	ok, out := g.send(g.a, g.b, "op")
	eq(t, ok, true, out)
	ta, tb := mustLoad(t, g.a), mustLoad(t, g.b)
	sent := readLedger(filepath.Join(ta.TaskDir, "op"))
	m := sent[len(sent)-1]
	a := &app{stdout: &syncBuf{}, stderr: &syncBuf{}, st: newStore()}
	old := inboxWriteHook
	t.Cleanup(func() { inboxWriteHook = old })
	writes, unlocked := 0, 0
	inboxWriteHook = func(message) error {
		writes++
		if !grantLocked(t) {
			unlocked++
		}
		return nil
	}
	copyOf := func(req string) string {
		return bodyCopyPath(filepath.Join(tb.TaskDir, inboxDirName), g.a, req)
	}
	paths := map[string]func(message) error{
		"inboxPending": func(m message) error { return a.inboxPending(ta, m) },
		"syncInbox": func(m message) error {
			_, err := a.syncInbox(ta, m)
			return err
		},
	}
	n := 0
	next := func() message {
		n++
		x := m
		x.Req, x.Delivery, x.Note = fmt.Sprintf("op/O1-%03d", n), "SENT", notePaneSubmitted
		return x
	}
	for name, write := range paths {
		x := next()
		eq(t, write(x), nil, name)
		_, err := os.Stat(copyOf(x.Req))
		eq(t, err, nil, name+" 建副本")
	}
	eq(t, writes == 2 && unlocked == 0, true, fmt.Sprintf("写入都在授权锁内：%d/%d", unlocked, writes))
	g.revoke(g.a, g.b)
	for name, write := range paths {
		x := next()
		eq(t, write(x) != nil, true, name+" 撤权后拒绝")
		_, err := os.Stat(copyOf(x.Req))
		eq(t, os.IsNotExist(err), true, name+" 不建副本")
	}
	eq(t, writes, 2, "撤权后零写入")
}

// 期望：撤权后不排任何通知。
func TestGrantRevokedNoNotice(t *testing.T) {
	g := grantSetup(t)
	g.grant(g.a, g.b)
	t.Setenv("FAKE_WORKING_SUFFIX", "_design")
	g.send(g.a, g.b, "op")
	g.revoke(g.a, g.b)
	g.as(g.a)
	var buf syncBuf
	var notes []string
	a := &app{stdout: &buf, stderr: &buf, root: g.repoRoot, st: newStore(), notify: func(title, body string) { notes = append(notes, title+" | "+body) }}
	a.rt = herdr.Runtime{Stdout: &buf, Stderr: &buf}
	a.dispatch([]string{"send", "--team", g.a, "--resend", "op/O1-000", "--wait-idle", "1m"})
	a.flushNotes()
	a.unlockAll()
	eq(t, len(notes), 0, strings.Join(notes, "\n"))
}

// 英文环境：授权、拒绝、撤权后的状态走同一套判断，只换文案。
func TestGrantEnglish(t *testing.T) {
	g := grantSetup(t)
	t.Setenv("NAKAMA_LANG", "en")
	has(t, g.grant(g.a, g.b), "Authorize? [y/N]", "确认提示")
	ok, out := g.send(g.a, g.c, "x")
	eq(t, ok, false, out)
	has(t, out, crossDenied(g.c), "未授权拒绝")
	hasNot(t, out, "无法向编组", "英文")
	ok, out = g.send(g.a, g.b, "op")
	eq(t, ok, true, out)
	g.revoke(g.a, g.b)
	st := g.as(g.a).mustRun("status", "--team", g.a)
	has(t, st, "REVOKED  op/O1-000", "状态")
	has(t, st, L("授权已撤销，不再需要答复"), "撤权提示")
	hasNot(t, st, "授权已撤销", "英文")
}

// 编组锁被占住时，唤醒不带着授权锁干等：别处的撤销与授权核验立即能做。
func TestGrantWakeWaitsUnlocked(t *testing.T) {
	e, a, b, _, body, _, _ := wakeGrant(t)
	lock := filepath.Join(newStore().sub("rex").locksDir(), safeName("team-"+b)+".lock")
	old := restHook
	t.Cleanup(func() { restHook = old })
	blocked := make(chan time.Duration, 1)
	restHook = func(stage string) {
		if stage != "admit" {
			return
		}
		if err := os.Mkdir(lock, 0o700); err != nil {
			t.Error(err)
			return
		}
		go func() {
			defer os.Remove(lock)
			time.Sleep(500 * time.Millisecond) // 让发送方停在编组锁上
			other := &app{stdout: &syncBuf{}, stderr: &syncBuf{}, st: newStore().sub("rex")}
			start := time.Now()
			release, err := other.grantLock()
			if err == nil {
				release()
			}
			gen, _ := other.grantState(a, b, false)
			if err != nil || gen == "" {
				t.Error("授权核验应成功", err)
			}
			blocked <- time.Since(start)
		}()
	}
	e.rexCaller(rexPane(e, a, "O1"))
	ok, out := e.run("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步：x", "--file", body)
	eq(t, ok, true, out)
	eq(t, <-blocked < 200*time.Millisecond, true, "授权锁没有被占着")
}

// waking 写下之后才撤销：这次唤醒照常完成，但不再投递。
func TestGrantRevokeAfterWaking(t *testing.T) {
	for _, relaunch := range []bool{false, true} {
		t.Run(fmt.Sprint("relaunch=", relaunch), func(t *testing.T) {
			e, a, b, pane, body, _, revoke := wakeGrant(t)
			send := []string{"send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步：x", "--file", body}
			if relaunch {
				e.restKillWaiter(b, "O1")
				e.restBlock(pane, func(f *fakeRexBlock) { f.Pid += 1000; f.Fg = "vim" })
				e.rexCaller(rexPane(e, a, "O1"))
				e.run(send...)
				e.restBlock(pane, func(f *fakeRexBlock) { f.Fg = "-zsh" })
				send = []string{"send", "--team", a, "--resend", "op/O1-000"}
			}
			old := restHook
			t.Cleanup(func() { restHook = old })
			hit := false
			restHook = func(stage string) {
				if stage == "waking" && !hit {
					hit = true
					revoke()
				}
			}
			e.rexCaller(rexPane(e, a, "O1"))
			ok, out := e.run(send...)
			eq(t, ok, false, out)
			eq(t, hit, true, "写下 waking")
			has(t, out, "delivery=NOT_SENT", "撤权后不投递")
			eq(t, restResumes(e, pane), 1, "唤醒照常完成："+out)
			eq(t, restPhase(e, b, "O1"), "", "已恢复")
		})
	}
}

func inboxLine(out string) string {
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "inbox:") {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// 别的编组看到的收件数只含看得见的行：已答复、未送达的跨仓请求都不计。
func TestGrantViewerInboundCount(t *testing.T) {
	g := grantSetup(t)
	assignSession(g.tenv, g.a, "O1", "sess-a-owner")
	g.grant(g.a, g.b)
	record := filepath.Join(g.root, ".claude", "projects", "p", "sess-a-owner.jsonl")
	os.MkdirAll(filepath.Dir(record), 0o755)
	os.WriteFile(record, []byte("{}\n"), 0o644)
	seen := func() string { return inboxLine(g.as(g.d).mustRun("status", "--team", g.a)) }
	ok, out := g.send(g.b, g.a, "done274")
	eq(t, ok, true, out)
	g.as(g.a).mustRun("send", "--team", g.a, "--task", "tb", "--to-team", g.b, "--responds-to", "done274/O1-000", "--status", "DONE", "--title", "完成：x", "--file", g.body)
	hasNot(t, seen(), "inbound=1", "已答复")
	// 进了输入门又被 hook 拦下：收件箱里留一行 NOT_SENT。
	t.Setenv("NAKAMA_FAKE_RECORD", record)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	ok, out = g.send(g.b, g.a, "unsent274")
	eq(t, ok, false, out)
	t.Setenv("NAKAMA_FAKE_RECORD", "")
	eq(t, len(g.inbox(g.a)), 2, "收件箱两行")
	hasNot(t, seen(), "inbound=2", "未送达")
	hasNot(t, seen(), "inbound=1", "未送达")
	ok, out = g.send(g.d, g.a, "local274") // 同仓跨组，看得见
	eq(t, ok, true, out)
	has(t, seen(), "inbound=1 open=1", "混合只计可见")
	has(t, inboxLine(g.as(g.a).mustRun("status", "--team", g.a)), "inbound=3", "本组看全部")
}

// 认不出查看者时隐藏跨仓内容并提示；本组成员与组外终端照常看到。
func TestGrantViewerUnknown(t *testing.T) {
	g := grantSetup(t)
	g.grant(g.a, g.b)
	ok, out := g.send(g.a, g.b, "only274")
	eq(t, ok, true, out)
	real := readDir
	t.Cleanup(func() { readDir = real })
	readDir = func(dir string) ([]fs.DirEntry, error) {
		if filepath.Base(dir) == "teams" {
			ents, _ := os.ReadDir(dir)
			return ents, errors.New("partial")
		}
		return real(dir)
	}
	const notice = "跨仓内容未显示"
	view := func(pane string, args ...string) string {
		_, out := g.runAt(pane, strings.NewReader(""), args...)
		return out
	}
	for _, args := range [][]string{{"status", "--team", g.a}, {"status", "--team", g.a, "--json"}, {"status", "--repo", "--team", g.d}} {
		unknown := view("w0:p77", args...) // 不属于任何编组的宿主 pane
		hasNot(t, unknown, "only274", strings.Join(args, " "))
		hasNot(t, unknown, g.b, strings.Join(args, " "))
		eq(t, strings.Count(unknown, notice), 1, "提示一次："+unknown)
	}
	for name, pane := range map[string]string{"本组成员": string(mustLoad(t, g.a).role("W1").Pane), "组外终端": ""} {
		out := view(pane, "status", "--team", g.a)
		has(t, out, "only274", name)
		hasNot(t, out, notice, name)
	}
}

// 宿主只给插件上下文、没给 pane 号：聚焦窗口不算本组成员的依据。
func TestGrantViewerNoPane(t *testing.T) {
	g := grantSetup(t)
	g.grant(g.a, g.b)
	ok, out := g.send(g.a, g.b, "only274")
	eq(t, ok, true, out)
	for _, focused := range []string{string(mustLoad(t, g.c).role("W1").Pane), string(mustLoad(t, g.a).role("W1").Pane)} {
		t.Setenv("HERDR_PLUGIN_CONTEXT_JSON", fmt.Sprintf(`{"focused_pane_id":%q}`, focused))
		for _, args := range [][]string{{"status", "--team", g.a}, {"status", "--team", g.a, "--json"}} {
			_, out := g.runAt("", strings.NewReader(""), args...)
			hasNot(t, out, "only274", strings.Join(args, " "))
			hasNot(t, out, g.b, strings.Join(args, " "))
			has(t, out, "认不出当前窗口", "提示原因")
			hasNot(t, out, "有编组文件读不出", "不说成文件问题")
		}
	}
}

// 别组的状态文件内容不合法算读不出：不能据此认定当前窗口不在任何编组里。
func TestGrantViewerInvalidTeamFile(t *testing.T) {
	g := grantSetup(t)
	g.grant(g.a, g.b)
	ok, out := g.send(g.a, g.b, "only274")
	eq(t, ok, true, out)
	for _, content := range []string{"{}", "null"} {
		if err := os.WriteFile(newStore().file(g.c), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		_, out := g.runAt("w0:p77", strings.NewReader(""), "status", "--team", g.a)
		hasNot(t, out, "only274", content)
		has(t, out, "有编组文件读不出", content)
		_, out = g.runAt(string(mustLoad(t, g.a).role("W1").Pane), strings.NewReader(""), "status", "--team", g.a)
		has(t, out, "only274", "本组成员照常")
	}
}

// 宿主卡在提交里：撤销方说明在等什么，并在提交时限内完成；这条记 UNKNOWN。
func TestGrantRevokeWhileSubmitHangs(t *testing.T) {
	g := grantSetup(t)
	g.grant(g.a, g.b)
	limit, notice := crossSubmitLimit, grantWaitNotice
	t.Cleanup(func() { crossSubmitLimit, grantWaitNotice = limit, notice })
	crossSubmitLimit, grantWaitNotice = 3*time.Second, 200*time.Millisecond
	barrier := t.TempDir()
	t.Setenv("NAKAMA_FAKE_PROMPT_BARRIER", barrier)
	t.Setenv("NAKAMA_FAKE_PROMPT_BARRIER_NAME", mustLoad(t, g.b).role("O1").Name)
	t.Setenv("HERDR_PANE_ID", ownerPane(t, g.a))
	done := make(chan string, 1)
	go func() {
		var buf syncBuf
		a := &app{stdout: &buf, stderr: &buf, root: g.repoRoot, st: newStore(), in: bufio.NewReader(strings.NewReader(""))}
		a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
		defer a.unlockAll()
		a.dispatch([]string{"send", "--team", g.a, "--task", "op", "--to-team", g.b, "--title", "同步：x", "--file", g.body})
		done <- buf.String()
	}()
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(barrier, "ready")); err == nil {
			break
		}
		if time.Since(start) > 10*time.Second {
			t.Fatal("提交没有开始")
		}
	}
	eq(t, grantLocked(t), true, "提交在授权锁内")
	start := time.Now()
	_, out := g.runAt("", strings.NewReader("y\n"), "project", "revoke", "--team", g.a, "--to-team", g.b)
	has(t, out, "正在等一条跨仓消息提交完", "说明在等什么")
	has(t, out, "已撤销", "撤销完成")
	eq(t, time.Since(start) < crossSubmitLimit+3*time.Second, true, "时限内完成")
	sent := <-done
	rows := readLedger(filepath.Join(mustLoad(t, g.a).TaskDir, "op"))
	eq(t, rows[len(rows)-1].Delivery, "UNKNOWN", sent)
}

// 到时限才返回的“被拦下”不算确证未送达。
func TestGrantSubmitBlockedAfterDeadline(t *testing.T) {
	g := grantSetup(t)
	g.grant(g.a, g.b)
	limit := crossSubmitLimit
	t.Cleanup(func() { crossSubmitLimit = limit })
	crossSubmitLimit = 4 * time.Second
	t.Setenv("NAKAMA_FAKE_PROMPT_ERROR_THEN_HANG", "agent_blocked")
	_, out := g.send(g.a, g.b, "op")
	rows := readLedger(filepath.Join(mustLoad(t, g.a).TaskDir, "op"))
	last := rows[len(rows)-1]
	eq(t, last.Delivery, "UNKNOWN", out)
	eq(t, last.Note, "submit_timeout", out)
	has(t, out, "输入框里可能留有没提交的正文", "提示看一眼对方输入框")
}

// 扫描到手工提交之后、取锁之前：别人已记下同一请求则不重复记；授权被撤销则什么都不写。
func TestGrantRegisterRaces(t *testing.T) {
	g := grantSetup(t)
	assignSession(g.tenv, g.b, "O1", "sess-b-owner")
	g.grant(g.a, g.b)
	owner := mustLoad(t, g.b).role("O1")
	record := filepath.Join(g.root, ".claude", "projects", "p", owner.Identity.Session+".jsonl")
	os.MkdirAll(filepath.Dir(record), 0o755)
	os.WriteFile(record, []byte("{}\n"), 0o644)
	old := crossLockHook
	t.Cleanup(func() { crossLockHook = old })
	rejected := func(task string) (sub string) {
		t.Setenv("NAKAMA_FAKE_RECORD", record)
		t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
		ok, out := g.send(g.a, g.b, task)
		eq(t, ok, false, out)
		p := g.prompts(owner.Name)
		appendRecord(record, "accepted", p[len(p)-1])
		t.Setenv("NAKAMA_FAKE_RECORD", "")
		return filepath.Join(mustLoad(t, g.a).TaskDir, task)
	}
	register := func(sub, req string) (*message, error, []byte) {
		a := &app{stdout: &syncBuf{}, stderr: &syncBuf{}, root: g.repoRoot, st: newStore()}
		a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
		defer a.unlockAll()
		m, err := a.registerDelivery(mustLoad(t, g.a), sub, req, false)
		b, rerr := os.ReadFile(filepath.Join(sub, ledgerName))
		if rerr != nil {
			t.Fatal(rerr)
		}
		return m, err, b
	}

	sub := rejected("dup")
	hits := 0
	crossLockHook = func() {
		hits++
		rows := readLedger(sub)
		row := rows[len(rows)-1]
		row.Delivery, row.Note = "SENT", notePaneSubmitted
		if err := (&app{stderr: &syncBuf{}}).appendLedger(sub, row); err != nil {
			t.Fatal(err)
		}
	}
	m, err, _ := register(sub, "dup/O1-000")
	eq(t, hits, 1, "走到临界区")
	eq(t, m == nil && err == nil, true, "别人已记下")
	sent := 0
	for _, row := range readLedger(sub) {
		if row.Delivery == "SENT" {
			sent++
		}
	}
	eq(t, sent, 1, "只留一条")

	sub = rejected("gone")
	before, err := os.ReadFile(filepath.Join(sub, ledgerName))
	if err != nil {
		t.Fatal(err)
	}
	inbound := len(g.inbox(g.b))
	crossLockHook = func() {
		pane := os.Getenv("HERDR_PANE_ID")
		g.revoke(g.a, g.b)
		t.Setenv("HERDR_PANE_ID", pane)
	}
	m, err, after := register(sub, "gone/O1-000")
	eq(t, m == nil && err == nil, true, "撤销后不登记也不报错")
	eq(t, string(after), string(before), "台账零写入")
	eq(t, len(g.inbox(g.b)), inbound, "收件箱不新增")
}

// 首次投递等收件人忙完后重验：期间撤权记失效原因，不记成忙。
func TestGrantRevokeAfterWait(t *testing.T) {
	g := grantSetup(t)
	g.grant(g.a, g.b)
	old := crossWaitHook
	t.Cleanup(func() { crossWaitHook = old })
	hit := false
	crossWaitHook = func() {
		hit = true
		pane := os.Getenv("HERDR_PANE_ID")
		g.revoke(g.a, g.b)
		t.Setenv("HERDR_PANE_ID", pane)
	}
	t.Setenv("FAKE_WORKING_SUFFIX", "_design")
	ok, out := g.send(g.a, g.b, "op")
	eq(t, ok, false, out)
	eq(t, hit, true, "走到等待")
	has(t, out, L("跨仓授权已撤销或已失效：不再投递。"), "失效原因")
}

// 锁外检查做完、进授权临界区之前撤销：发送与补登记都停在临界区里的重验上。
func TestGrantRevokeBeforeLock(t *testing.T) {
	g := grantSetup(t)
	assignSession(g.tenv, g.b, "O1", "sess-b-owner")
	g.grant(g.a, g.b)
	owner := mustLoad(t, g.b).role("O1")
	record := filepath.Join(g.root, ".claude", "projects", "p", owner.Identity.Session+".jsonl")
	os.MkdirAll(filepath.Dir(record), 0o755)
	os.WriteFile(record, []byte("{}\n"), 0o644)
	old := crossLockHook
	t.Cleanup(func() { crossLockHook = old })
	hits := 0
	revoke := func() {
		hits++
		pane := os.Getenv("HERDR_PANE_ID")
		g.revoke(g.a, g.b)
		t.Setenv("HERDR_PANE_ID", pane)
	}

	crossLockHook = revoke
	sent := len(g.prompts(owner.Name))
	ok, out := g.send(g.a, g.b, "op")
	eq(t, ok, false, out)
	eq(t, hits, 1, "走到临界区")
	has(t, out, L("跨仓授权已撤销或已失效：不再投递。"), "锁内重验")
	eq(t, len(g.prompts(owner.Name)), sent, "零投递")
	eq(t, len(g.inbox(g.b)), 0, "收件箱不新增")

	// 补登记：扫描到了手工提交，落账前授权被撤销。
	crossLockHook = old
	g.grant(g.a, g.b)
	t.Setenv("NAKAMA_FAKE_RECORD", record)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	ok, out = g.send(g.a, g.b, "op2")
	eq(t, ok, false, out)
	p := g.prompts(owner.Name)
	appendRecord(record, "accepted", p[len(p)-1])
	t.Setenv("NAKAMA_FAKE_RECORD", "")
	inbound := g.inbox(g.b)
	crossLockHook = revoke
	g.as(g.a).run("send", "--team", g.a, "--resend", "op2/O1-000")
	eq(t, hits, 2, "走到临界区")
	for _, row := range readLedger(filepath.Join(mustLoad(t, g.a).TaskDir, "op2")) {
		eq(t, row.Delivery != "SENT", true, "不补记送达")
	}
	eq(t, len(g.inbox(g.b)), len(inbound), "收件箱不新增")
}
