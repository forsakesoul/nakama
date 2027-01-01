package main

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// 从非 Git 目录启动的编组可以由用户补绑一个仓库。绑定单独存放：编组状态不变，旧版本读不到它、照旧按非 Git 处理。

const repoBindDirName = "repos"

type repoBinding struct {
	Version int    `json:"version"`
	Team    string `json:"team"`
	Project string `json:"project"`
	Root    string `json:"worktree"`
	BoundAt string `json:"bound_at"`
}

func repoBindPath(st store, id string) string {
	return filepath.Join(st.dir, repoBindDirName, safeName(id)+".json")
}

// readRepoBinding：没有记录返回 (nil, nil)。其余读不出的都是错误，不能当成没绑。
func readRepoBinding(st store, id string) (*repoBinding, error) {
	path := repoBindPath(st, id)
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	bad := func() error { return lerrf(L("仓库绑定记录不是私有的普通文件：%s"), path) }
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	if !dir.IsDir() || dir.Mode().Perm()&0o077 != 0 {
		return nil, bad()
	}
	f, err := openPlain(path, os.O_RDONLY)
	if errors.Is(err, syscall.ELOOP) {
		return nil, bad()
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st2, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st2.Mode().Perm()&0o077 != 0 {
		return nil, bad()
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	var b repoBinding
	if json.Unmarshal(raw, &b) != nil || b.Version != 1 || b.Team != id || !filepath.IsAbs(b.Project) || !filepath.IsAbs(b.Root) {
		return nil, lerrf(L("仓库绑定记录无法解析：%s"), path)
	}
	return &b, nil
}

func writeRepoBinding(st store, b *repoBinding) error {
	path := repoBindPath(st, b.Team)
	// mkdirSecure 会顺着符号链接改权限，须先确认。
	if fi, err := os.Lstat(filepath.Dir(path)); err == nil && !fi.IsDir() {
		return lerrf(L("仓库绑定记录不是私有的普通文件：%s"), path)
	}
	if err := mkdirSecure(filepath.Dir(path)); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(path, append(raw, '\n'))
}

// repoUnverified 是绑过仓库但此刻核验不了。它不带 errNotGit：只按暂时判断不了处理，不作废授权，也不退回启动目录。
type repoUnverified struct{ msg string }

func (e repoUnverified) Error() string { return e.msg }

// teamProject 是编组归属哪个仓库的唯一读取口径：没绑的查启动目录，绑过的只认记录的工作树。
// git 一律经 projectFacts，授权临界区和面板主线程靠它不起子进程。
func (a *app) teamProject(t *Team) (key, root string, err error) {
	b, err := readRepoBinding(a.st.sub(t.Runtime), t.TeamID)
	if err != nil {
		return "", "", repoUnverified{err.Error()}
	}
	if b == nil {
		return a.projectFacts(t.CWD)
	}
	key, root, err = a.projectFacts(b.Root)
	if err == nil && key == b.Project && root == b.Root {
		return key, root, nil
	}
	if err == nil {
		err = errors.New(L("那里现在是另一个仓库或工作树"))
	}
	return "", "", repoUnverified{lerrf(L("编组 %s 绑定的工作树核验不了（%s）：%v。恢复它，或在组外终端用同一仓库的另一棵工作树运行 %s project bind --team %s --worktree <工作树>"),
		t.TeamID, b.Root, err, a.cliPrefix(), t.TeamID).Error()}
}

// bindFacts 是确认提示所依据的事实；确认后在编组锁内重读，任何一项变了就不写。
type bindFacts struct {
	origin, root, key string
	owner             string
	ident             Ident
	rebinds           int
	prior             repoBinding
}

func (a *app) bindFactsOf(id, worktree string) (f bindFacts, err error) {
	t, err := a.st.load(id)
	if err != nil || t.TeamID != id {
		return f, a.fail(L("读不到编组 %s。"), id)
	}
	f.origin, f.rebinds = t.CWD, len(t.Rebinds)
	if o := t.role(ownerKey); o != nil {
		f.owner = o.Name
		if o.Identity != nil {
			f.ident = *o.Identity
		}
	}
	prior, err := readRepoBinding(a.st, id)
	if err != nil {
		return f, a.fail(L("%v。没有做任何改动；核对后删掉这个文件再运行。"), err)
	}
	if prior != nil {
		f.prior = *prior
	} else {
		// 只对确证不是 Git 的启动目录开放；查询出错不算确证。
		switch _, _, err := gitProject(t.CWD); {
		case err == nil:
			return f, a.fail(L("编组 %s 的启动目录本来就是 Git 工作树（%s），不能改绑别处。"), id, t.CWD)
		case !errors.Is(err, errNotGit):
			return f, a.fail(L("判断不了启动目录是不是 Git 工作树，没有做任何改动：%v"), err)
		}
	}
	if f.key, f.root, err = gitProject(worktree); err != nil {
		return f, a.fail(L("%s 不能作为工作树使用：%v"), worktree, err)
	}
	if prior != nil {
		if prior.Project != f.key {
			return f, a.fail(L("编组 %s 已经绑定了另一个仓库（%s）；不支持换仓库。"), id, prior.Root)
		}
		return f, nil
	}
	return f, a.noLiveGrant(id)
}

// noLiveGrant 拒绝带着未撤销的旧授权绑定：绑回同一仓库会让它重新生效。
func (a *app) noLiveGrant(id string) error {
	dir := filepath.Join(a.st.dir, grantsDirName)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return a.fail(L("读不了授权记录，没有做任何改动：%v"), err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		rec, err := readGrantFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return a.fail(L("读不了授权记录，没有做任何改动：%v"), err)
		}
		if rec == nil || rec.RevokedAt != "" {
			continue
		}
		for i, s := range rec.Sides {
			if s.Team == id {
				return a.fail(L("编组 %s 还有未撤销的授权。先撤销：%s project revoke --team %s --to-team %s"), id, a.cliPrefix(), id, rec.Sides[1-i].Team)
			}
		}
	}
	return nil
}

// sameRepoTeams 列出本运行时里归属同一仓库的其他编组。
func (a *app) sameRepoTeams(id, key string) []string {
	var out []string
	ids := a.st.list()
	slices.Sort(ids)
	for _, other := range ids {
		if other == id {
			continue
		}
		t, err := a.st.load(other)
		if err != nil {
			continue
		}
		if k, _, err := a.teamProject(t); err == nil && k == key {
			out = append(out, a.idWithNumber(other))
		}
	}
	return out
}

func (a *app) cmdBind(args []string) error {
	if len(args) != 4 || args[0] != "--team" || args[2] != "--worktree" || args[1] == "" || args[3] == "" {
		return a.fail(L("用法：%s project bind --team <编组> --worktree <工作树>"), a.cliPrefix())
	}
	if err := a.grantCallerOutside(); err != nil {
		return err
	}
	id, err := a.teamArg(args[1])
	if err != nil {
		return err
	}
	if err := a.bindTeam(id); err != nil {
		return err
	}
	worktree, err := filepath.Abs(args[3])
	if err != nil {
		return a.fail("%v", err)
	}
	f, err := a.bindFactsOf(id, worktree)
	if err != nil {
		return err
	}
	if f.prior.Root == f.root {
		a.outf(L("编组 %s 已经绑定到 %s。\n"), id, f.root)
		return nil
	}
	a.outf(L("给编组 %s 补绑仓库：\n  Owner    %s\n  启动目录 %s（保持不变）\n  工作树   %s\n  仓库     %s\n"), a.idWithNumber(id), f.owner, f.origin, f.root, f.key)
	if f.prior.Root != "" {
		a.outf(L("  原工作树 %s\n"), f.prior.Root)
	}
	a.outf("%s", L("绑定后：\n  - 本组与同一仓库的其他编组可以双向互发消息，不需要授权。\n  - 同一仓库的编组能看到本组的任务名和进度。\n  - 不授予任何跨仓权限。\n"))
	if peers := a.sameRepoTeams(id, f.key); len(peers) > 0 {
		a.outf(L("现在同一仓库的编组：%s\n"), strings.Join(peers, L("、")))
	} else {
		a.outf("%s", L("现在没有同一仓库的其他编组。\n"))
	}
	yes, err := a.confirm(L("确认绑定？[y/N] "))
	if err != nil {
		return a.fail("%s", L("输入结束，已取消。"))
	}
	if !yes {
		a.outf("%s", L("已取消。\n"))
		return nil
	}
	if err := a.grantCallerOutside(); err != nil {
		return err
	}
	if err := a.lock("team-"+id, "bind"); err != nil {
		return err
	}
	defer a.unlockAll()
	now, err := a.bindFactsOf(id, worktree)
	if err != nil {
		return err
	}
	was, is := f.ident, now.ident
	f.ident, now.ident = Ident{}, Ident{}
	if !sameIdent(was, is) || now != f {
		return a.fail(L("编组 %s 在确认期间发生变化，未绑定；请重新运行。"), id)
	}
	b := &repoBinding{Version: 1, Team: id, Project: f.key, Root: f.root, BoundAt: time.Now().UTC().Format(time.RFC3339)}
	if err := writeRepoBinding(a.st, b); err != nil {
		return a.fail("%v", err)
	}
	a.outf(L("已绑定 %s → %s。\n启动目录和锚点的要求不变。这个仓库的项目规则不会自动加入本组，请让 Owner 自己读 %s。\n"), id, f.root, filepath.Join(f.root, "AGENTS.md"))
	return nil
}
