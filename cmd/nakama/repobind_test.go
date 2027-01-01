package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

// bindEnv 在 grantSetup 之上多一个从非 Git 目录启动的编组 n；repo-b 带提交，可以开工作树。
type bindEnv struct {
	*grantEnv
	n, plain, repo string
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	args = append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func (g *grantEnv) teamIn(dir, pane string) string {
	g.t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		g.t.Fatal(err)
	}
	g.t.Setenv("FAKE_ANCHOR_CWD", dir)
	g.t.Setenv("FAKE_ANCHOR_PANE", pane)
	g.mustRun("up")
	id := newStore().findByAnchor(pane)
	g.mustRun("init", "--team", id)
	g.dirs[id] = dir
	return id
}

func bindSetup(t *testing.T) *bindEnv {
	t.Helper()
	g := grantSetup(t)
	b := &bindEnv{grantEnv: g, plain: filepath.Join(g.root, "plain"), repo: g.dirs[g.b]}
	gitRun(t, b.repo, "commit", "-q", "--allow-empty", "-m", "init")
	b.n = g.teamIn(b.plain, "w0:p95")
	return b
}

func (b *bindEnv) worktree(name string) string {
	b.t.Helper()
	dir := filepath.Join(b.root, name)
	gitRun(b.t, b.repo, "worktree", "add", "-q", "--detach", dir)
	return realPath(dir)
}

func bindArgs(team, dir string) []string {
	return []string{"project", "bind", "--team", team, "--worktree", dir}
}

func (b *bindEnv) bind(dir string) string {
	b.t.Helper()
	ok, out := b.runIn("y\n", bindArgs(b.n, dir)...)
	if !ok {
		b.t.Fatalf("绑定应成功：\n%s", out)
	}
	return out
}

func (b *bindEnv) record() string {
	raw, _ := os.ReadFile(repoBindPath(newStore(), b.n))
	return string(raw)
}

// fileBytes 是状态文件与任务目录的全部字节。
func fileBytes(t *testing.T, paths ...string) string {
	t.Helper()
	var out strings.Builder
	for _, root := range paths {
		filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
			if err == nil && fi.Mode().IsRegular() {
				raw, _ := os.ReadFile(p)
				fmt.Fprintf(&out, "%s\n%s\n", p, raw)
			}
			return nil
		})
	}
	return out.String()
}

func TestProjectBindOpensSameRepoSendsOnly(t *testing.T) {
	b := bindSetup(t)
	ok, out := b.send(b.n, b.b, "op")
	eq(t, ok, false, "绑定前发不出："+out)
	before := fileBytes(t, newStore().file(b.n), mustLoad(t, b.n).TaskDir)
	out = b.bind(b.repo)
	for _, want := range []string{"双向互发消息", "任务名和进度", "不授予任何跨仓权限", b.b, "AGENTS.md", "启动目录和锚点的要求不变"} {
		has(t, out, want, "确认提示与结果")
	}
	eq(t, fileBytes(t, newStore().file(b.n), mustLoad(t, b.n).TaskDir), before, "状态与任务目录不变")
	for path, mode := range map[string]os.FileMode{repoBindPath(newStore(), b.n): 0o600, filepath.Dir(repoBindPath(newStore(), b.n)): 0o700} {
		fi, err := os.Stat(path)
		eq(t, err, nil, path)
		eq(t, fi.Mode().Perm(), mode, path)
	}

	ok, out = b.send(b.n, b.b, "op")
	eq(t, ok, true, out)
	ok, out = b.as(b.b).run("send", "--team", b.b, "--task", "tb", "--to-team", b.n, "--responds-to", "op/O1-000", "--status", "DONE", "--title", "完成：x", "--file", b.body)
	eq(t, ok, true, "同仓反向可回复："+out)
	ok, out = b.send(b.n, b.c, "op2")
	eq(t, ok, false, "另一仓库仍拒绝："+out)
	b.grant(b.n, b.c)
	ok, out = b.send(b.n, b.c, "op2")
	eq(t, ok, true, "关联加授权后可发："+out)

	record := b.record()
	ok, out = b.runIn("", bindArgs(b.n, b.repo)...)
	eq(t, ok, true, out)
	has(t, out, "已经绑定到", "重复绑定不再询问")
	eq(t, b.record(), record, "不重写")
}

func TestProjectBindKeepsRexStateBytes(t *testing.T) {
	for name, rest := range map[string]bool{"Rex": false, "Rex 带收起成员": true} {
		t.Run(name, func(t *testing.T) {
			e, id := restEnv(t)
			repo, plain := filepath.Join(e.root, "bound"), filepath.Join(e.root, "plain")
			os.MkdirAll(repo, 0o755)
			os.MkdirAll(plain, 0o755)
			gitRun(t, repo, "init", "-q")
			if rest {
				e.mustRun("rest", "--team", id, "--member", "W1")
			}
			e.rexTeamEdit(id, func(m map[string]any) { m["cwd"] = plain })
			for _, k := range []string{"HERDR_PANE_ID", "REX_BLOCK", "ORCA_TERMINAL_HANDLE", "HERDR_PLUGIN_CONTEXT_JSON"} {
				t.Setenv(k, "")
			}
			old, oldOut := stdinIsTTY, stdoutIsTTY
			stdinIsTTY, stdoutIsTTY = func() bool { return true }, func() bool { return true }
			t.Cleanup(func() { stdinIsTTY, stdoutIsTTY = old, oldOut })
			team := mustLoadRex(t, id)
			eq(t, team.hasRest(), rest, "前置")
			st := newStore().sub("rex")
			before := fileBytes(t, st.file(id), team.TaskDir)
			var buf syncBuf
			a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore(), in: bufio.NewReader(strings.NewReader("y\n"))}
			a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
			defer a.unlockAll()
			if err := a.dispatch(bindArgs(id, repo)); err != nil {
				t.Fatalf("绑定应成功：\n%s", buf.String())
			}
			eq(t, fileBytes(t, st.file(id), team.TaskDir), before, "状态与任务目录不变")
			eq(t, readableFile(repoBindPath(st, id)), true, "记录在 Rex 状态根")
		})
	}
}

func TestProjectBindRefusesWithoutWriting(t *testing.T) {
	b := bindSetup(t)
	gone := b.teamIn(filepath.Join(b.root, "gone"), "w0:p96")
	os.RemoveAll(filepath.Join(b.root, "gone"))
	broken := filepath.Join(b.root, "broken")
	brokenTeam := b.teamIn(broken, "w0:p97")
	os.WriteFile(filepath.Join(broken, ".git"), []byte("junk\n"), 0o644)

	refuse := func(name, team, dir, want string) {
		t.Helper()
		ok, out := b.runIn("y\n", bindArgs(team, dir)...)
		eq(t, ok, false, name+"："+out)
		has(t, out, want, name)
		eq(t, readableFile(repoBindPath(newStore(), team)), false, name+"：不写")
	}
	ok, out := b.runAt(ownerPane(t, b.n), strings.NewReader("y\n"), bindArgs(b.n, b.repo)...)
	eq(t, ok, false, out)
	has(t, out, "补绑仓库", "成员 pane")
	hasNot(t, out, "确认绑定", "成员 pane 在列出归属之前就拒绝")
	ok, out = b.runAt("", confirmAfter(func() { t.Setenv("HERDR_PANE_ID", ownerPane(t, b.n)) }), bindArgs(b.n, b.repo)...)
	eq(t, ok, false, out)
	has(t, out, "补绑仓库", "确认后再核一次终端")
	eq(t, b.record(), "", "不写")
	stdinIsTTY = func() bool { return false }
	refuse("管道输入", b.n, b.repo, "不接受管道")
	stdinIsTTY = func() bool { return true }
	refuse("启动目录是 Git", b.b, b.dirs[b.c], "本来就是 Git 工作树")
	refuse("启动目录不存在", gone, b.repo, "判断不了启动目录")
	refuse("Git 查询出错", brokenTeam, b.repo, "判断不了启动目录")
	refuse("目标不是工作树", b.n, b.plain, "不能作为工作树使用")

	_, out = b.runIn("n\n", bindArgs(b.n, b.repo)...)
	has(t, out, "已取消", "答否")
	eq(t, b.record(), "", "答否不写")

	dir := filepath.Dir(grantPath(newStore(), b.a, b.b))
	os.MkdirAll(dir, 0o700)
	bad := filepath.Join(dir, "x__y.json")
	os.WriteFile(bad, []byte("{"), 0o600)
	refuse("授权记录读不出", b.n, b.repo, "读不了授权记录")
	os.Remove(bad)

	b.bind(b.repo)
	record := b.record()
	ok, out = b.runIn("y\n", bindArgs(b.n, b.dirs[b.c])...)
	eq(t, ok, false, out)
	has(t, out, "不支持换仓库", "已绑别的仓库")
	eq(t, b.record(), record, "原记录不变")
}

func TestProjectBindRechecksAfterConfirm(t *testing.T) {
	for name, c := range map[string]struct {
		change func(b *bindEnv, target string)
		want   string
	}{
		"编组解散": {func(b *bindEnv, _ string) { b.mustRun("down", "--team", b.n, "--yes") }, "读不到编组"},
		"Owner 换会话": {func(b *bindEnv, _ string) {
			tm := mustLoad(b.t, b.n)
			tm.role("O1").Identity.Session = "other"
			if err := newStore().save(tm); err != nil {
				b.t.Fatal(err)
			}
		}, "发生变化"},
		"Owner 换终端": {func(b *bindEnv, _ string) {
			tm := mustLoad(b.t, b.n)
			tm.role("O1").Identity.TerminalID = "term_other"
			if err := newStore().save(tm); err != nil {
				b.t.Fatal(err)
			}
		}, "发生变化"},
		"启动目录变成 Git": {func(b *bindEnv, _ string) { gitRun(b.t, b.plain, "init", "-q") }, "本来就是 Git 工作树"},
		"工作树换了仓库": {func(b *bindEnv, target string) {
			os.Remove(filepath.Join(target, ".git"))
			gitRun(b.t, target, "init", "-q")
		}, "发生变化"},
		"另一个终端先绑了": {func(b *bindEnv, _ string) { b.bind(b.repo) }, "发生变化"},
	} {
		t.Run(name, func(t *testing.T) {
			b := bindSetup(t)
			target := b.worktree("wt")
			var other string
			in := confirmAfter(func() {
				c.change(b, target)
				other = b.record()
				b.t.Setenv("HERDR_PANE_ID", "")
			})
			ok, out := b.runAt("", in, bindArgs(b.n, target)...)
			eq(t, ok, false, out)
			has(t, out, c.want, "拒绝原因")
			eq(t, b.record(), other, "本次不写")
		})
	}
}

// 绑过的组核验不了时一律拒绝：不退回启动目录，授权记录也不作废。
func TestBoundTeamUnverifiableWorktree(t *testing.T) {
	for name, spoil := range map[string]func(t *testing.T, wt string){
		"工作树删除": func(t *testing.T, wt string) { os.RemoveAll(wt) },
		"换成别的仓库": func(t *testing.T, wt string) {
			os.Remove(filepath.Join(wt, ".git"))
			gitRun(t, wt, "init", "-q")
		},
		"变成普通目录": func(t *testing.T, wt string) { os.Remove(filepath.Join(wt, ".git")) },
	} {
		t.Run(name, func(t *testing.T) {
			b := bindSetup(t)
			wt := b.worktree("wt")
			b.bind(wt)
			b.grant(b.n, b.c)
			record, grant := b.record(), grantStamp(grantPath(newStore(), b.n, b.c))
			spoil(t, wt)
			for _, to := range []string{b.b, b.c} {
				ok, out := b.send(b.n, to, "op")
				eq(t, ok, false, "发送："+out)
			}
			for _, args := range [][]string{{"status", "--repo", "--team", b.n}, {"status", "--repo", "--peers", "--team", b.n}} {
				ok, out := b.runIn("", args...)
				eq(t, ok, false, out)
				has(t, out, "核验不了", strings.Join(args, " "))
				hasNot(t, out, "不是 Git 工作树。它实际", "不当成没绑")
			}
			ok, out := b.runIn("y\n", "project", "grant", "--team", b.n, "--to-team", b.c)
			eq(t, ok, false, "授权："+out)
			has(t, out, "核验不了", "授权")
			eq(t, grantStamp(grantPath(newStore(), b.n, b.c)), grant, "授权没有作废")

			b.bind(b.worktree("wt2"))
			eq(t, b.record() != record, true, "记录已换工作树")
			ok, out = b.send(b.n, b.c, "op")
			eq(t, ok, true, "换同仓另一棵后恢复："+out)
		})
	}
}

func TestBoundRecordUnreadableIsNotUnbound(t *testing.T) {
	for name, spoil := range map[string]func(path string){
		"损坏":     func(p string) { os.WriteFile(p, []byte("{"), 0o600) },
		"链接":     func(p string) { os.Rename(p, p+".real"); os.Symlink(p+".real", p) },
		"文件权限过宽": func(p string) { os.Chmod(p, 0o644) },
		"目录权限过宽": func(p string) { os.Chmod(filepath.Dir(p), 0o755) },
		"编组不符": func(p string) {
			raw, _ := os.ReadFile(p)
			os.WriteFile(p, []byte(strings.Replace(string(raw), `"team": "`, `"team": "x`, 1)), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := bindSetup(t)
			b.bind(b.repo)
			spoil(repoBindPath(newStore(), b.n))
			ok, out := b.send(b.n, b.b, "op")
			eq(t, ok, false, "发送："+out)
			ok, out = b.runIn("", "status", "--repo", "--team", b.n)
			eq(t, ok, false, out)
			has(t, out, "仓库绑定记录", "按无法核验拒绝")
			ok, out = b.runIn("y\n", bindArgs(b.n, b.repo)...)
			eq(t, ok, false, out)
			has(t, out, "没有做任何改动", "不覆盖读不出的记录")
		})
	}
}

// 启动目录后来变成别的仓库，归属仍看绑定；授权临界区里没有预查结果时不起 git。
func TestBoundTeamIgnoresStartDirectory(t *testing.T) {
	b := bindSetup(t)
	b.bind(b.repo)
	gitRun(t, b.plain, "init", "-q")
	ok, out := b.send(b.n, b.b, "op")
	eq(t, ok, true, out)
	has(t, b.mustRun("status", "--repo", "--team", b.n), b.b, "按绑定的仓库列同仓编组")
	wt := b.worktree("wt")
	has(t, b.bind(wt), "原工作树", "启动目录已是 Git 仍可换工作树")

	a := &app{stdout: io.Discard, stderr: io.Discard, st: newStore(), grantHeld: true, gitFacts: map[string]gitFact{}}
	_, _, err := a.teamProject(mustLoad(t, b.n))
	var unverified repoUnverified
	eq(t, errors.As(err, &unverified), true, fmt.Sprint(err))
	eq(t, errors.Is(err, errNotGit), false, "不作废授权")
	a.gitFacts[wt] = gitFact{key: "k", root: wt}
	_, _, err = a.teamProject(mustLoad(t, b.n))
	eq(t, errors.As(err, &unverified), true, "只认锁外查到的结果")
}

// 旧授权还在、原目录不再是 Git：直接绑回同一仓库，那份授权会复活。
func TestProjectBindBlocksGrantRevival(t *testing.T) {
	b := bindSetup(t)
	wt := b.worktree("start")
	n := b.teamIn(wt, "w0:p96")
	b.grant(n, b.c)
	os.Remove(filepath.Join(wt, ".git")) // 期间没有命令触发作废

	path := grantPath(newStore(), n, b.c)
	gen := strings.TrimSuffix(grantStamp(path), "|")
	key, root, err := gitProject(b.repo)
	eq(t, err, nil, "repo")
	if err := writeRepoBinding(newStore(), &repoBinding{Version: 1, Team: n, Project: key, Root: root}); err != nil {
		t.Fatal(err)
	}
	a := &app{stdout: io.Discard, stderr: io.Discard, st: newStore()}
	got, _ := a.grantState(n, b.c, false)
	eq(t, got, gen, "不拦的话旧授权复活")
	os.Remove(repoBindPath(newStore(), n))

	ok, out := b.runIn("y\n", bindArgs(n, b.repo)...)
	eq(t, ok, false, out)
	has(t, out, "project revoke --team "+n+" --to-team "+b.c, "给出撤销命令")
	eq(t, readableFile(repoBindPath(newStore(), n)), false, "不写")
	b.revoke(n, b.c)
	ok, out = b.runIn("y\n", bindArgs(n, b.repo)...)
	eq(t, ok, true, out)
	ok, out = b.send(n, b.c, "op")
	eq(t, ok, false, "撤销过的不复活："+out)
}

// 提示只给确证非 Git 的组；绑定后清理的任务记进仓库历史，解散照常。
func TestProjectBindHintsAndCleanup(t *testing.T) {
	b := bindSetup(t)
	hint := "project bind --team " + b.n + " --worktree"
	for _, args := range [][]string{{"status", "--repo", "--team", b.n}, {"status", "--repo", "--peers", "--team", b.n}, {"project", "grant", "--team", b.n, "--to-team", b.b}} {
		ok, out := b.runIn("y\n", args...)
		eq(t, ok, false, out)
		has(t, out, hint, strings.Join(args, " "))
		eq(t, strings.Index(out, hint) < strings.Index(out, "up --cwd"), true, "补绑排在新建之前："+out)
	}
	os.WriteFile(filepath.Join(b.plain, ".git"), []byte("junk\n"), 0o644)
	ok, out := b.runIn("", "status", "--repo", "--team", b.n)
	eq(t, ok, false, out)
	hasNot(t, out, hint, "查询出错不给")
	os.Remove(filepath.Join(b.plain, ".git"))

	b.bind(b.repo)
	ok, out = b.send(b.n, b.b, "op")
	eq(t, ok, true, out)
	b.t.Setenv("HERDR_PANE_ID", "")
	b.mustRun("clean", "--team", b.n, "--task", "op", "--yes", "--force")
	entries, _, err := readHistory((&app{st: newStore()}).historyFile())
	eq(t, err, nil, "历史")
	key, _, _ := gitProject(b.repo)
	eq(t, len(entries) == 1 && entries[0].Repo != nil && *entries[0].Repo == projectID(key), true, fmt.Sprintf("%+v", entries))
	for dir, listed := range map[string]bool{b.repo: true, b.dirs[b.c]: false} {
		t.Chdir(dir)
		out = b.mustRun("report", "--history", "--repo", "--json")
		eq(t, strings.Contains(out, b.n), listed, dir+"："+out)
	}
	b.mustRun("down", "--team", b.n, "--yes")
}

// 根目录也要对得上：仓库里面的工作树删掉后变成普通目录，key 仍是这个仓库。
func TestBoundWorktreeInsideRepositoryNeedsSameRoot(t *testing.T) {
	b := bindSetup(t)
	wt := b.worktree(filepath.Join("repo-b", "wt"))
	b.bind(wt)
	os.Remove(filepath.Join(wt, ".git"))
	key, _, err := gitProject(wt)
	eq(t, err, nil, "前置：落进外层仓库")
	outer, _, _ := gitProject(b.repo)
	eq(t, key, outer, "前置：key 相同")
	ok, out := b.runIn("", "status", "--repo", "--team", b.n)
	eq(t, ok, false, out)
	has(t, out, "核验不了", "根目录不符")
	hasNot(t, out, "请用 --team 指定编组", "只报绑定的问题")
	ok, out = b.send(b.n, b.b, "op")
	eq(t, ok, false, out)
	has(t, out, "核验不了", "发送说明是本组的问题")
}

// 发不出时说明本组的原因；对方存不存在仍是同一句。
func TestCrossSendRefusalNamesOwnRepository(t *testing.T) {
	b := bindSetup(t)
	_, unknown := b.send(b.n, "no-such-team", "op")
	_, existing := b.send(b.n, b.b, "op")
	has(t, existing, "project bind --team "+b.n, "没绑的给补绑命令")
	eq(t, unknown, existing, "分不出对方是否存在")
	wt := b.worktree("wt")
	b.bind(wt)
	os.RemoveAll(wt)
	_, unknown = b.send(b.n, "no-such-team", "op")
	_, existing = b.send(b.n, b.b, "op")
	has(t, existing, "核验不了", "绑定的工作树没了")
	eq(t, unknown, existing, "分不出对方是否存在")
}

// 授权临界区里复核已绑定组的归属，不起 git。
func TestBoundTeamAdmissionStartsNoGitUnderGrantLock(t *testing.T) {
	b := bindSetup(t)
	b.bind(b.repo)
	b.grant(b.n, b.c)
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git 不可用")
	}
	dir := t.TempDir()
	called := filepath.Join(dir, "called")
	script := "#!/bin/sh\n: > '" + called + "'\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	a := &app{stdout: io.Discard, stderr: io.Discard, st: newStore()}
	src, tt := mustLoad(t, b.n), mustLoad(t, b.c)
	gen, ok := a.admitCross(src, tt)
	eq(t, ok && gen != "", true, "前置：已授权")
	release, err := a.grantSection(gen, func() { a.admitCross(src, tt) })
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	eq(t, grantLocked(t), true, "在授权锁内")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	now, ok := a.admitCross(src, tt)
	eq(t, ok && now == gen, true, "锁内复核通过")
	eq(t, readableFile(called), false, "锁内没有起 git")
}

// reopen 与 rebind 不看绑定：绑定前后的结果一样。
func TestProjectBindLeavesReopenAndRebindAlone(t *testing.T) {
	b := bindSetup(t)
	run := func() string {
		_, list := b.runIn("", "reopen", b.n)
		_, check := b.runAt(ownerPane(t, b.n), strings.NewReader(""), "rebind", "--team", b.n, "--preflight")
		return list + check
	}
	before := run()
	b.bind(b.repo)
	eq(t, run(), before, "输出不变")
}
