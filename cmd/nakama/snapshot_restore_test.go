package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// checkAfter 在 setup 之后取证据快照，执行 change，返回有效性与不匹配原因。
func checkAfter(t *testing.T, paths []string, setup, change func(t *testing.T, repo string)) (string, snapCause) {
	t.Helper()
	repo, base := snapRepo(t)
	if setup != nil {
		setup(t, repo)
	}
	it := indexItem{ID: "g", Via: "local", Repo: repo, Base: base, All: paths == nil, Paths: paths}
	raw := gateSnapJSON(t, repo, base, paths)
	change(t, repo)
	run := &acceptRun{snap: takeSnapshot, cache: map[snapCacheKey]snapResult{}}
	v, _ := run.checkSnapshot(it, raw)
	eq(t, len(run.moved()), 0, "二次读取一致")
	return v, run.cause
}

func commitAll(t *testing.T, repo string) {
	t.Helper()
	snapGit(t, repo, "add", "-A")
	snapGit(t, repo, "commit", "-qm", "c")
}

func files(kv ...string) func(*testing.T, string) {
	return func(t *testing.T, repo string) {
		t.Helper()
		for i := 0; i < len(kv); i += 2 {
			writeRepoFile(t, repo, kv[i], kv[i+1])
		}
	}
}

func then(steps ...func(*testing.T, string)) func(*testing.T, string) {
	return func(t *testing.T, repo string) {
		t.Helper()
		for _, step := range steps {
			step(t, repo)
		}
	}
}

func git(args ...string) func(*testing.T, string) {
	return func(t *testing.T, repo string) { t.Helper(); snapGit(t, repo, args...) }
}

func remove(name string) func(*testing.T, string) {
	return func(t *testing.T, repo string) {
		t.Helper()
		if err := os.Remove(filepath.Join(repo, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func symlink(target, name string) func(*testing.T, string) {
	return func(t *testing.T, repo string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(repo, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRestoreSnapshotAfterCommit(t *testing.T) {
	two := files("new.txt", "n\n", "dir/other.txt", "o\n", "a.txt", "a2\n")
	one := files("new.txt", "abc")
	special := []string{"-x", "a b.txt", "中文.txt", "*.go", "--stdin", "q\"uote"}
	specialFiles := func(t *testing.T, repo string) {
		for _, n := range special {
			writeRepoFile(t, repo, n, n)
		}
	}
	conflict := func(t *testing.T, repo string) {
		blob := strings.TrimSpace(snapGit(t, repo, "rev-parse", "HEAD:a.txt"))
		c := exec.Command("git", "-C", repo, "update-index", "--index-info")
		c.Stdin = strings.NewReader("0 0000000000000000000000000000000000000000\tnew.txt\n100644 " + blob + " 1\tnew.txt\n100644 " + blob + " 2\tnew.txt\n")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	for _, c := range []struct {
		name          string
		paths         []string
		setup, change func(*testing.T, string)
		want          string
	}{
		{"全部提交", nil, two, commitAll, "match"},
		{"只提交一部分", nil, two, then(git("add", "new.txt"), git("commit", "-qm", "c")), "match"},
		{"只暂存不提交", nil, two, git("add", "-A"), "match"},
		{"限定 paths", []string{"a.txt", "dir"}, two, commitAll, "match"},
		{"改名后提交", nil, then(remove("a.txt"), files("c.txt", "a\n")), commitAll, "match"},
		{"特殊文件名", nil, specialFiles, commitAll, "match"},
		{"提交后又改", nil, two, then(commitAll, files("new.txt", "changed\n")), "stale"},
		{"提交后同秒等长改动", nil, two, then(commitAll, files("new.txt", "m\n")), "stale"},
		{"提交后删掉", nil, two, then(commitAll, remove("new.txt")), "stale"},
		{"提交时多带新文件", nil, two, then(files("extra.txt", "x\n"), commitAll), "stale"},
		{"之后多出未跟踪文件", nil, two, then(commitAll, files("extra.txt", "x\n")), "stale"},
		{"新文件改为忽略并删除跟踪", nil, two, then(commitAll, git("rm", "-q", "--cached", "new.txt"), files(".git/info/exclude", "new.txt\n")), "stale"},
		{"只有大小写相同", nil, one, then(remove("new.txt"), files("New.txt", "abc"), commitAll), "stale"},
		{"现在是同内容的符号链接", nil, one, then(remove("new.txt"), symlink("abc", "new.txt"), commitAll), "stale"},
		{"跟踪的是普通文件、工作树换成链接", nil, one, then(commitAll, remove("new.txt"), symlink("abc", "new.txt")), "stale"},
		{"跟踪的是链接、工作树是普通文件", nil, one, then(remove("new.txt"), symlink("abc", "new.txt"), commitAll, remove("new.txt"), files("new.txt", "abc")), "stale"},
		{"冲突项不还原", nil, one, then(commitAll, conflict), "stale"},
		{"没有新文件", nil, files("a.txt", "a2\n"), then(commitAll, files("a.txt", "a3\n")), "stale"},
	} {
		v, cause := checkAfter(t, c.paths, c.setup, c.change)
		eq(t, v, c.want, c.name)
		eq(t, cause == causeCodeChanged, c.want == "stale", c.name+" 原因")
	}
}

// gitDirState 按相对路径记下仓库目录与工作树里每个文件的 mtime 与字节。
func gitDirState(t *testing.T, repo string) map[string]string {
	t.Helper()
	out := map[string]string{}
	filepath.Walk(repo, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().IsRegular() {
			b, _ := os.ReadFile(p)
			rel, _ := filepath.Rel(repo, p)
			out[filepath.ToSlash(rel)] = info.ModTime().String() + "\x02" + string(b)
		}
		return nil
	})
	return out
}

// stateChanges 只列出变化的文件名和变化类型，不带内容。
func stateChanges(before, after map[string]string) string {
	var out []string
	for p, was := range before {
		now, ok := after[p]
		switch {
		case !ok:
			out = append(out, "删除 "+p)
		case now != was:
			_, old, _ := strings.Cut(was, "\x02")
			_, cur, _ := strings.Cut(now, "\x02")
			kind := "内容变化 "
			if old == cur {
				kind = "mtime 变化 "
			}
			out = append(out, kind+p)
		}
	}
	for p := range after {
		if _, ok := before[p]; !ok {
			out = append(out, "新增 "+p)
		}
	}
	sort.Strings(out)
	return strings.Join(out, "; ")
}

func TestRestoreSnapshotLeavesRepositoryAlone(t *testing.T) {
	for _, split := range []bool{false, true} {
		repo, base := snapRepo(t)
		if split {
			snapGit(t, repo, "config", "core.splitIndex", "true")
			snapGit(t, repo, "config", "splitIndex.maxPercentChange", "0")
			snapGit(t, repo, "update-index", "--split-index")
		}
		writeRepoFile(t, repo, "new.txt", "n\n")
		it := indexItem{Repo: repo, Base: base, All: true}
		raw := gateSnapJSON(t, repo, base, nil)
		commitAll(t, repo)
		if split {
			// 只留当前引用的那份，移出条目时若写出共享 index 就会多出一个文件。
			snapGit(t, repo, "update-index", "--no-split-index")
			old, _ := filepath.Glob(filepath.Join(repo, ".git/sharedindex.*"))
			for _, f := range old {
				os.Remove(f)
			}
			snapGit(t, repo, "update-index", "--split-index")
		}
		marker := filepath.Join(t.TempDir(), "hook-ran")
		if err := os.MkdirAll(filepath.Join(repo, ".git/hooks"), 0o755); err != nil { // 空模板不带钩子目录
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, ".git/hooks/post-index-change"), []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		// split index 的共享文件只比内容与清单：git 读取时可能更新它的 mtime。
		state := func() map[string]string {
			files := gitDirState(t, repo)
			for p, v := range files {
				if strings.Contains(p, "sharedindex.") {
					_, files[p], _ = strings.Cut(v, "\x02")
				}
			}
			return files
		}
		before := state()
		v, _ := (&acceptRun{snap: takeSnapshot, cache: map[snapCacheKey]snapResult{}}).checkSnapshot(it, raw)
		eq(t, v, "match", "还原后相同")
		eq(t, stateChanges(before, state()), "", "真实 index、工作树的字节与 mtime 和共享 index 内容不变")
		eq(t, exists(marker), false, "不触发 hook")
	}
}

func TestRestoreSnapshotWithoutIndex(t *testing.T) {
	repo, base := snapRepo(t)
	writeRepoFile(t, repo, "new.txt", "n\n")
	raw := gateSnapJSON(t, repo, base, nil)
	index := filepath.Join(repo, ".git/index")
	if err := os.Remove(index); err != nil {
		t.Fatal(err)
	}
	writeRepoFile(t, repo, "new.txt", "changed\n")
	run := &acceptRun{snap: takeSnapshot, cache: map[snapCacheKey]snapResult{}}
	v, _ := run.checkSnapshot(indexItem{Repo: repo, Base: base, All: true}, raw)
	eq(t, v, "stale", "缺 index 时不还原")
	eq(t, exists(index), false, "不创建真实 index")
}

// failingGit 在 PATH 前放一个 git：update-index 失败，其余照常。
func failingGit(t *testing.T) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git 不可用")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\nfor a; do [ \"$a\" = update-index ] && { echo boom >&2; exit 1; }; done\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestRestoreSnapshotFailureAndDrift(t *testing.T) {
	setup := func() (indexItem, []byte, string) {
		repo, base := snapRepo(t)
		writeRepoFile(t, repo, "new.txt", "n\n")
		raw := gateSnapJSON(t, repo, base, nil)
		commitAll(t, repo)
		return indexItem{Repo: repo, Base: base, All: true}, raw, repo
	}

	// 已跟踪的新文件只在第一次读取时与证据相同：二次读取要发现。
	it, raw, repo := setup()
	reads := 0
	run := &acceptRun{cache: map[snapCacheKey]snapResult{}, snap: func(r, b string, p []string) (snapshot, error) {
		s, err := takeSnapshot(r, b, p)
		if reads++; reads == 2 {
			writeRepoFile(t, repo, "new.txt", "drift\n")
		}
		return s, err
	}}
	v, _ := run.checkSnapshot(it, raw)
	eq(t, v, "match", "第一次相同")
	eq(t, len(run.moved()), 1, "还原键的二读漂移")
	eq(t, run.identityChanged, true, "身份不同")

	// 二次读取时文件退回未跟踪：内容相同，但不再是同一种比较。
	it, raw, repo = setup()
	run = &acceptRun{snap: takeSnapshot, cache: map[snapCacheKey]snapResult{}}
	run.checkSnapshot(it, raw)
	snapGit(t, repo, "rm", "-q", "--cached", "new.txt")
	eq(t, len(run.moved()) > 0, true, "二读发现")

	// 二次读取时还原失败。
	it, raw, _ = setup()
	run = &acceptRun{snap: takeSnapshot, cache: map[snapCacheKey]snapResult{}}
	run.checkSnapshot(it, raw)
	failingGit(t)
	eq(t, len(run.moved()), 1, "二读失败")
	eq(t, run.readFailed, true, "读失败")

	// 第一次还原就失败：结果未知，不能说代码已变。
	it, raw, _ = setup()
	run = &acceptRun{snap: takeSnapshot, cache: map[snapCacheKey]snapResult{}}
	v, why := run.checkSnapshot(it, raw)
	eq(t, v, "unknown", why)
	eq(t, run.cause, causeOther, "原因")
	has(t, why, "boom", "带上 git 的错误")
}

// 一个 scope 的还原键与另一个 scope 的普通键不能撞在一起。
func TestRestoreSnapshotKeysDoNotCollide(t *testing.T) {
	repo, base := snapRepo(t)
	writeRepoFile(t, repo, "z.go", "z\n")
	a := []string{"*.go"}
	raw := gateSnapJSON(t, repo, base, a)
	commitAll(t, repo)
	run := &acceptRun{snap: takeSnapshot, cache: map[snapCacheKey]snapResult{}}
	if _, err := run.snapshotOf(repo, base, []string{"*.go", "restore", "z.go"}); err != nil {
		t.Fatal(err)
	}
	v, why := run.checkSnapshot(indexItem{Repo: repo, Base: base, Paths: a}, raw)
	eq(t, v, "match", why)
	eq(t, len(run.calls), 3, "两个 scope 各取一次，外加一次还原")
}

// 仓库与子模块配置的 fsmonitor 和 hook 都不能在取快照时执行。
func TestSnapshotRunsNoRepositoryScripts(t *testing.T) {
	t.Setenv("GIT_TEMPLATE_DIR", "") // submodule add 建的子模块仓库也不吃本机模板
	sub, _ := snapRepo(t)
	repo, base := snapRepo(t)
	snapGit(t, repo, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", sub, "sm")
	commitAll(t, repo)
	writeRepoFile(t, repo, "sm/a.txt", "changed\n")
	writeRepoFile(t, repo, "new.txt", "n\n")
	dir := t.TempDir()
	log, script := filepath.Join(dir, "ran"), filepath.Join(dir, "script.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho \"$0\" >> '"+log+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	install := func(at string) {
		gitDir := strings.TrimSpace(snapGit(t, at, "rev-parse", "--absolute-git-dir"))
		b, err := os.ReadFile(script)
		if err == nil {
			err = os.MkdirAll(filepath.Join(gitDir, "hooks"), 0o755)
		}
		if err == nil {
			err = os.WriteFile(filepath.Join(gitDir, "hooks/post-index-change"), b, 0o755)
		}
		if err != nil {
			t.Fatal(err)
		}
		snapGit(t, at, "config", "core.fsmonitor", script)
	}
	install(filepath.Join(repo, "sm"))
	s, err := takeSnapshot(repo, base, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, exists(log), false, "子模块的脚本")
	install(repo)
	os.Remove(log)
	if s, err = takeSnapshot(repo, base, nil); err != nil {
		t.Fatal(err)
	}
	eq(t, exists(log), false, "takeSnapshot")
	// 把新文件提交掉，让还原走到 update-index。
	quiet := []string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + os.DevNull}
	snapGit(t, repo, append(quiet, "add", "new.txt")...)
	snapGit(t, repo, append(quiet, "commit", "-qm", "c")...)
	// 子模块自己的 index 除外：git 查看子模块改动时会刷新它（ACC-2 的限制）。
	state := func() map[string]string {
		files := gitDirState(t, repo)
		delete(files, ".git/modules/sm/index")
		return files
	}
	before := state()
	restored, err := restoreSnapshot(repo, base, nil, []string{"new.txt"})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, restored.PatchSha, s.PatchSha, "还原结果不变")
	eq(t, exists(log), false, "restoreSnapshot")
	eq(t, stateChanges(before, state()), "", "仓库 index 与工作树的字节和 mtime 不变")
}

// 读不了的路径不能当成代码变化。
func TestTrackedRegularLstatError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root 不受目录权限限制")
	}
	repo, base := snapRepo(t)
	writeRepoFile(t, repo, "d/new.txt", "n\n")
	commitAll(t, repo)
	dir := filepath.Join(repo, "d")
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	_, err := restoreSnapshot(repo, base, nil, []string{"d/new.txt"})
	if err == nil {
		t.Fatal("应返回错误")
	}
	has(t, err.Error(), "permission denied", "带上原因")
}

func TestMaybeSameContent(t *testing.T) {
	snap := func(patch string, kv ...string) snapshot {
		s := snapshot{PatchSha: patch}
		for i := 0; i < len(kv); i += 2 {
			s.Untracked = append(s.Untracked, snapFile{kv[i], kv[i+1]})
		}
		return s
	}
	for _, c := range []struct {
		name string
		a, b snapshot
		want bool
	}{
		{"新文件转为已跟踪", snap("p1", "n", "1"), snap("p2"), true},
		{"部分转为已跟踪", snap("p1", "n", "1", "m", "2"), snap("p2", "m", "2"), true},
		{"patch 相同则确有不同", snap("p1", "n", "1"), snap("p1"), false},
		{"路径集合相同", snap("p1", "n", "1"), snap("p2", "n", "1"), false},
		{"共有路径内容不同", snap("p1", "n", "1", "m", "2"), snap("p2", "m", "3"), false},
	} {
		eq(t, maybeSameContent(c.a, c.b), c.want, c.name)
		eq(t, maybeSameContent(c.b, c.a), c.want, c.name+"（反向）")
	}
}

// 走完整判定：提交新文件后 local 与 review 项仍通过；提交前失败、提交后通过、之后又改，不能说缺口只来自代码变化。
func TestRestoreSnapshotThroughAccept(t *testing.T) {
	x := newFixEnv(t, 1)
	h := x.exec("W1", blockOf(x.item("g1", "local", ""), x.item("rv", "review", "")))
	writeRepoFile(t, x.repo, "new.txt", "n\n")
	x.pass("W1", h, "g1")
	x.report("A1", x.review("A1", h), "DONE", evidenceOf(x.ev("rv", "pass", "review")))
	x.clean()
	commitAll(t, x.repo)
	x.clean()

	// 自审声明里的快照同样能还原。
	z := newFixEnv(t, 0)
	h = z.exec("W1", blockOf(z.item("rv", "review", `,"reviewer":"owner"`)))
	writeRepoFile(t, z.repo, "new.txt", "n\n")
	z.report("W1", h, "DONE", "正文\n")
	z.send("O1", "W1", declOf(z.declaration("self_review", h, "rv", "")))
	z.clean()
	commitAll(t, z.repo)
	z.clean()

	// commit 为假是对照：两次证据只差代码内容时，缺口确实只来自代码变化。
	for _, commit := range []bool{false, true} {
		y := newFixEnv(t, 0)
		h = y.exec("W1", blockOf(y.item("g1", "local", "")))
		writeRepoFile(t, y.repo, "new.txt", "n\n")
		if !commit {
			writeRepoFile(t, y.repo, "a.txt", "failed\n")
		}
		y.report("W1", h, "DONE", evidenceOf(y.ev("g1", "fail", "local")))
		if commit {
			commitAll(t, y.repo)
		} else {
			writeRepoFile(t, y.repo, "a.txt", "passed\n")
		}
		y.pass("W1", h, "g1")
		writeRepoFile(t, y.repo, "later.txt", "x\n")
		_, out := y.e.run("report", "--team", y.id, "--task", y.task, "--json")
		has(t, out, fmt.Sprintf(`"snapshot_gaps_only":%v`, !commit), "失败与通过可能是同一份内容")
	}
}
