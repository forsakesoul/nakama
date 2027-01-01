package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// 关联仓库的跨组授权：默认没有，由用户在组外终端按一对编组给出。只防误用，不防同账号程序改文件。

const (
	grantsDirName = "grants"
	grantLockName = ".grant.lock"
	// unlinks.json 与 relations.json 放在一起：unlink 可能在看不到授权文件的运行时或状态目录里执行。
	unlinksName = "unlinks.json"
)

type grantSide struct {
	Team    string `json:"team"`
	Project string `json:"project"`
	Owner   string `json:"owner"`
	Kind    string `json:"kind"`
	Session string `json:"session"`
	Rebinds int    `json:"rebinds"` // 授权时已有的重绑记录数：之后换过会话即失效，换回来也不复活
}

type grantRecord struct {
	Version    int          `json:"version"`
	Generation string       `json:"generation"`
	GrantedAt  string       `json:"granted_at"`
	Unlinked   string       `json:"unlinked,omitempty"`
	Sides      [2]grantSide `json:"sides"`
	RevokedAt  string       `json:"revoked_at,omitempty"`
	Reason     string       `json:"reason,omitempty"`
}

func grantPath(st store, x, y string) string {
	if y < x {
		x, y = y, x
	}
	return filepath.Join(st.dir, grantsDirName, safeName(x)+"__"+safeName(y)+".json")
}

// grantLock 让撤销、unlink 与“末次核验到提交”互斥。同一进程重入时直接放行。
func (a *app) grantLock() (release func(), err error) {
	if a.grantHeld {
		return func() {}, nil
	}
	if err := mkdirSecure(projectsDir()); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(projectsDir(), grantLockName), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	a.grantHeld = true
	return func() { a.grantHeld = false; syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

// 撤销方等锁超过这个时间就说明在等什么；测试改小。
var grantWaitNotice = 3 * time.Second

// grantLockNoticed 是撤销与解除关联用的 grantLock：持锁方是正在提交的跨仓消息，时限见 crossSubmitLimit。
func (a *app) grantLockNoticed() (release func(), err error) {
	done := make(chan struct{})
	go func() {
		release, err = a.grantLock()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(grantWaitNotice):
		a.outf("%s", L("正在等一条跨仓消息提交完，之后撤销生效。\n"))
		<-done
	}
	return release, err
}

type gitFact struct {
	key, root string
	err       error
}

var errGitUnprimed = errors.New("git facts not read before taking the grant lock")

// projectFacts 是授权判断用的 gitProject：临界区里只读进锁前查到的结果，不起子进程。
// 查不到（目录在此期间变了）按读取失败处理，即拒绝。
func (a *app) projectFacts(dir string) (key, root string, err error) {
	if a.grantHeld && a.gitFacts != nil {
		f, ok := a.gitFacts[dir]
		if !ok {
			return "", "", errGitUnprimed
		}
		return f.key, f.root, f.err
	}
	key, root, err = gitProject(dir)
	if a.gitFacts != nil {
		a.gitFacts[dir] = gitFact{key, root, err}
	}
	return key, root, err
}

// grantSection 进入一段须与撤销串行的临界区；gen 为空（不涉及授权）直接放行。
// prime 先在锁外把同样的核验跑一遍以查好 git 事实，调用方进锁后须再核一次。临界区里不做任何等待。
func (a *app) grantSection(gen string, prime func()) (release func(), err error) {
	if gen == "" || a.grantHeld {
		return func() {}, nil
	}
	a.gitFacts = map[string]gitFact{}
	prime()
	unlock, err := a.grantLock()
	if err != nil {
		a.gitFacts = nil
		return nil, err
	}
	return func() { unlock(); a.gitFacts = nil }, nil
}

// readGrantFile 拒绝符号链接与他人可读写的记录；不存在返回 (nil, nil)。
func readGrantFile(path string) (*grantRecord, error) {
	st, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !realDir(filepath.Dir(path)) || !st.Mode().IsRegular() || st.Mode().Perm()&0o077 != 0 {
		return nil, lerrf(L("授权记录不是私有的普通文件：%s"), path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rec grantRecord
	bad := func(s grantSide) bool { return s.Team == "" || s.Project == "" || s.Session == "" || s.Rebinds < 0 }
	if err := json.Unmarshal(b, &rec); err != nil || rec.Version != 1 || rec.Generation == "" || bad(rec.Sides[0]) || bad(rec.Sides[1]) {
		return nil, lerrf(L("授权记录无法解析：%s"), path)
	}
	return &rec, nil
}

func writeGrantFile(path string, rec *grantRecord) error {
	// mkdirSecure 会顺着符号链接改权限，须先确认。
	if st, err := os.Lstat(filepath.Dir(path)); err == nil && !st.IsDir() {
		return lerrf(L("授权记录不是私有的普通文件：%s"), path)
	}
	if err := mkdirSecure(filepath.Dir(path)); err != nil {
		return err
	}
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(path, append(b, '\n'))
}

func unlinkPair(x, y string) string {
	if y < x {
		x, y = y, x
	}
	sum := sha256.Sum256([]byte(x + "\x00" + y))
	return hex.EncodeToString(sum[:12])
}

func readUnlinks() (map[string]string, error) {
	m := map[string]string{}
	path := filepath.Join(projectsDir(), unlinksName)
	st, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, lerrf(L("授权记录不是私有的普通文件：%s"), path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	if m == nil {
		m = map[string]string{}
	}
	return m, nil
}

func randomToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// markUnlinked 作废这两个仓库之间已给出的全部授权；调用方持有授权锁。
func markUnlinked(x, y string) error {
	m, err := readUnlinks()
	if err != nil {
		return err
	}
	if m[unlinkPair(x, y)], err = randomToken(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(projectsDir(), unlinksName), append(b, '\n'))
}

func linkedProjects(x, y string) (bool, error) {
	idx, err := readProjectIndex()
	if err != nil {
		return false, err
	}
	peers, err := idx.related(x)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(peers, func(p worktreeRef) bool { return p.key == y }), nil
}

// ownerOf 取能绑定授权的 Owner：须已初始化且冻结了会话号。
func ownerOf(t *Team) *Role {
	r := t.role(ownerKey)
	if r == nil || !r.Inited || r.Stale || r.Identity == nil || r.Identity.Session == "" {
		return nil
	}
	return r
}

// checkGrant 按当前事实核对一份授权。dead 非空表示确定失效，原因可落盘；
// ok 为假且 dead 为空是暂时判断不了：按拒绝处理，但不作废授权。
func (a *app) checkGrant(rec *grantRecord) (ok bool, dead string) {
	if rec.RevokedAt != "" {
		return false, rec.Reason
	}
	// 放在读 git 之前：面板主线程读不了 git，也要能看出解除关联。读不出解除记录的仍按最后的暂时判断不了处理。
	x, y := rec.Sides[0].Project, rec.Sides[1].Project
	unlinks, unlinksErr := readUnlinks()
	if unlinksErr == nil && unlinks[unlinkPair(x, y)] != rec.Unlinked {
		return false, "unlinked"
	}
	for _, s := range rec.Sides {
		if !a.st.exists(s.Team) {
			return false, "team_gone"
		}
		t, err := a.st.load(s.Team)
		if err != nil || t.TeamID != s.Team {
			return false, ""
		}
		if len(t.Rebinds) < s.Rebinds {
			return false, "owner_changed"
		}
		for _, r := range t.Rebinds[s.Rebinds:] {
			for _, step := range r.Steps {
				if r.Result == "committed" && step.Role == ownerKey && step.Old.Session != step.New.Session {
					return false, "owner_changed"
				}
			}
		}
		o := t.role(ownerKey)
		if o == nil || o.Identity != nil && (o.Name != s.Owner || o.Identity.Kind != s.Kind || o.Identity.Session != "" && o.Identity.Session != s.Session) {
			return false, "owner_changed"
		}
		if ownerOf(t) == nil {
			return false, ""
		}
		key, _, err := a.teamProject(t)
		if errors.Is(err, errNotGit) {
			return false, "project_changed"
		}
		if err != nil {
			return false, ""
		}
		if key != s.Project {
			return false, "project_changed"
		}
	}
	if unlinksErr != nil {
		return false, ""
	}
	linked, err := linkedProjects(x, y)
	if err != nil {
		return false, ""
	}
	if !linked {
		return false, "unlinked"
	}
	return true, ""
}

func (rec *grantRecord) between(x, y string) bool {
	s := rec.Sides
	return s[0].Team == x && s[1].Team == y || s[0].Team == y && s[1].Team == x
}

// grantState 返回两组之间当前有效授权的代次。known 为假表示暂时判断不了。
// persist 为真时把确定的失效写回记录（投递前的准入核验）；只读视图传假，不写。
func (a *app) grantState(x, y string, persist bool) (gen string, known bool) {
	path := grantPath(a.st, x, y)
	if _, err := os.Lstat(path); err != nil {
		return "", errors.Is(err, fs.ErrNotExist)
	}
	rec, err := readGrantFile(path)
	if err != nil {
		return "", false
	}
	if rec == nil {
		return "", true
	}
	if !rec.between(x, y) {
		return "", false
	}
	ok, dead := a.checkGrant(rec)
	if ok {
		return rec.Generation, true
	}
	if dead != "" && rec.RevokedAt == "" && persist {
		a.retireGrant(path, rec.Generation, dead)
	}
	return "", dead != ""
}

// writeRetired 是测试缝：注入写回失败。
var writeRetired = writeGrantFile

// retireGrant 把确定的失效写回记录；记录已换代或已撤销就不动。
func (a *app) retireGrant(path, gen, reason string) {
	release, err := a.grantLock()
	if err != nil {
		a.retireFailed(err)
		return
	}
	defer release()
	rec, err := readGrantFile(path)
	if err != nil || rec == nil || rec.Generation != gen || rec.RevokedAt != "" {
		return
	}
	rec.RevokedAt, rec.Reason = time.Now().UTC().Format(time.RFC3339), reason
	if err := writeRetired(path, rec); err != nil {
		a.retireFailed(err)
	}
}

func (a *app) retireFailed(err error) {
	if !a.quietRetire {
		a.warnf("%v", err)
	}
}

// admitCross 报告 src 与 tt 现在能否跨组：同仓直接放行（代次为空），否则须有有效授权。
func (a *app) admitCross(src, tt *Team) (gen string, ok bool) {
	if a.sameProject(src, tt) {
		return "", true
	}
	gen, _ = a.grantState(src.TeamID, tt.TeamID, true)
	return gen, gen != ""
}

// grantMoot 报告按某代授权发出的跨仓消息是否已随授权失效而不再需要答复。
func (a *app) grantMoot(t *Team, peer, gen string) bool {
	if gen == "" {
		return false
	}
	// 代次换掉后旧消息不会恢复有效，不用等其余核验有结论。
	if rec, err := readGrantFile(grantPath(a.st, t.TeamID, peer)); err == nil && rec != nil && rec.between(t.TeamID, peer) && rec.Generation != gen {
		return true
	}
	cur, known := a.grantState(t.TeamID, peer, false)
	return known && cur != gen
}

func crossDenied(team string) string {
	return fmt.Sprintf(L("无法向编组 %s 发送跨编组消息：编组不存在，或不在同一仓库且未获授权。"), team)
}

// ---- 用户命令：nakama project grant / revoke ----

// hostPanes 读环境变量里的宿主 pane 号；inHost 表示终端带任何宿主环境变量。
func hostPanes() (panes []string, inHost bool) {
	for _, k := range []string{"HERDR_PANE_ID", "REX_BLOCK", "ORCA_TERMINAL_HANDLE"} {
		if v := os.Getenv(k); v != "" {
			panes = append(panes, v)
		}
	}
	return panes, len(panes) > 0 || os.Getenv("HERDR_PLUGIN_CONTEXT_JSON") != ""
}

// grantCallerOutside 只放行能确认不在任何编组里的终端。
func (a *app) grantCallerOutside() error {
	if !stdinIsTTY() || !stdoutIsTTY() {
		return a.fail("%s", L("授权与补绑命令须在组外的终端里由本人运行：stdin 与 stdout 都要是终端，不接受管道。"))
	}
	panes, inHost := hostPanes()
	// 不带宿主环境变量的终端不是成员 pane：编组文件损坏时也要能从这里撤销。
	if !inHost {
		return nil
	}
	unknown := func() error {
		return a.fail("%s", L("无法确认当前终端是不是某个编组的成员，未做任何改动；请到 Herdr、Rex 之外的普通终端里运行同一条命令。"))
	}
	st, rt, done, h, stderr := a.st, a.rt, a.callerDone, a.callerH, a.stderr
	a.stderr = io.Discard
	err := a.selectHost()
	pane := ""
	if err == nil {
		pane = a.callerPane()
	}
	a.st, a.rt, a.callerDone, a.callerH, a.stderr = st, rt, done, h, stderr
	if pane == "" {
		return unknown()
	}
	panes = append(panes, pane)
	for _, name := range runtimeNames {
		st := a.st.sub(name)
		ids, err := st.listChecked()
		if err != nil {
			return unknown()
		}
		for _, id := range ids {
			var t struct {
				Roles map[string]struct {
					Pane NullStr `json:"pane"`
				} `json:"roles"`
			}
			b, err := os.ReadFile(st.file(id))
			if err != nil || json.Unmarshal(b, &t) != nil {
				return unknown()
			}
			for _, r := range t.Roles {
				if r.Pane != "" && slices.Contains(panes, string(r.Pane)) {
					return a.fail("%s", L("编组成员（包括 Owner）不能给自己授权、撤权或补绑仓库：请在组外的终端里运行。"))
				}
			}
		}
	}
	return nil
}

func (a *app) notGitHint(t *Team) string {
	return fmt.Sprintf(L("编组 %s 的目录不是 Git 工作树。它实际在某个仓库里干活的话，在组外终端给它补绑（原成员、会话和台账不动）：\n  %s project bind --team %s --worktree <工作树>\n也可以从工作树里新建编组：\n  cd <工作树> && %s up --cwd \"$PWD\"\n"),
		t.TeamID, a.cliPrefix(), t.TeamID, a.cliPrefix())
}

// grantSideOf 读出授权要绑定的一方事实。
func (a *app) grantSideOf(id string) (side grantSide, root string, err error) {
	t, err := a.st.load(id)
	if err != nil || t.TeamID != id {
		return side, "", a.fail(L("读不到编组 %s（两个编组须在同一运行时与状态目录）。"), id)
	}
	key, root, err := a.teamProject(t)
	if errors.Is(err, errNotGit) {
		return side, "", a.fail("%s", strings.TrimRight(a.notGitHint(t), "\n"))
	}
	if err != nil {
		return side, "", a.fail("%v", err)
	}
	o := ownerOf(t)
	if o == nil {
		return side, "", a.fail(L("编组 %s 的 Owner 尚未初始化或没有会话号：让它完成 init 并收到首条输入后再授权。"), id)
	}
	return grantSide{Team: id, Project: key, Owner: o.Name, Kind: o.Identity.Kind, Session: o.Identity.Session, Rebinds: len(t.Rebinds)}, root, nil
}

func (a *app) cmdGrant(verb string, args []string) error {
	if len(args) != 4 || args[0] != "--team" || args[2] != "--to-team" || args[1] == "" || args[3] == "" {
		return a.fail(L("用法：%s project %s --team <编组 A> --to-team <编组 B>"), a.cliPrefix(), verb)
	}
	if err := a.grantCallerOutside(); err != nil {
		return err
	}
	x, err := a.teamArg(args[1])
	if err != nil {
		return err
	}
	y, err := a.teamArg(args[3])
	if err != nil {
		return err
	}
	// 短编号指明了运行时；授权只在同一个运行时里成立。
	rx, ry := a.pinned[x], a.pinned[y]
	if rx != "" && ry != "" && rx != ry {
		return a.fail("%s", L("两个编组须在同一运行时。"))
	}
	pin := rx + ry
	if rx != "" {
		pin = rx
	}
	if x == y {
		return a.fail("%s", L("两个编组须不同。"))
	}
	if verb == "revoke" {
		return a.revokeGrant(x, y, pin)
	}
	if err := a.bindTeam(x); err != nil {
		return err
	}
	if pin != "" && pin != a.runtimeName() {
		return a.fail("%s", L("两个编组须在同一运行时。"))
	}
	var sides [2]grantSide
	var roots [2]string
	for i, id := range []string{x, y} {
		var err error
		if sides[i], roots[i], err = a.grantSideOf(id); err != nil {
			return err
		}
	}
	if sides[0].Project == sides[1].Project {
		return a.fail("%s", L("两个编组在同一仓库，本来就能跨组发送，无需授权。"))
	}
	if linked, err := linkedProjects(sides[0].Project, sides[1].Project); err != nil {
		return a.fail("%v", err)
	} else if !linked {
		return a.fail(L("两个仓库尚未直接关联：先运行 %s project init %s %s"), a.cliPrefix(), posixQuote(roots[0]), posixQuote(roots[1]))
	}
	path := grantPath(a.st, x, y)
	// 提示前冻结：确认只对此刻看到的这些事实有效。
	seenUnlinks, err := readUnlinks()
	if err != nil {
		return a.fail("%v", err)
	}
	marker := seenUnlinks[unlinkPair(sides[0].Project, sides[1].Project)]
	prior := grantStamp(path)
	a.outf("%s", L("授权后，这两个编组的 Owner 可以互发同步消息（不授予读对方仓库、终端、台账的权限，也不授予写入、审批或部署权限）。\n授权只防误用，不防同一账号下的程序直接改文件。\n"))
	for i, s := range sides {
		a.outf(L("  仓库 %s\n    编组 %s  Owner %s（%s 会话 %s）\n"), roots[i], s.Team, s.Owner, s.Kind, s.Session)
	}
	yes, err := a.confirm(L("确认授权？[y/N] "))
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
	var primed error
	release, err := a.grantSection("grant", func() {
		for _, id := range []string{x, y} {
			if _, _, err := a.grantSideOf(id); err != nil && primed == nil {
				primed = err
				return
			}
		}
	})
	if err != nil {
		return a.fail("%v", err)
	}
	defer release()
	if primed != nil {
		return primed
	}
	for i, id := range []string{x, y} {
		now, _, err := a.grantSideOf(id)
		if err != nil {
			return err
		}
		if now != sides[i] {
			return a.fail(L("编组 %s 在确认期间发生变化，未授权；请重新运行。"), id)
		}
	}
	unlinks, err := readUnlinks()
	if err != nil {
		return a.fail("%v", err)
	}
	if linked, err := linkedProjects(sides[0].Project, sides[1].Project); err != nil || !linked || unlinks[unlinkPair(sides[0].Project, sides[1].Project)] != marker {
		return a.fail("%s", L("仓库关联在确认期间发生变化，未授权；请重新运行。"))
	}
	if grantStamp(path) != prior {
		return a.fail("%s", L("这一对编组的授权记录在确认期间发生变化，未做任何改动；请重新运行。"))
	}
	gen, err := randomToken()
	if err != nil {
		return a.fail("%v", err)
	}
	rec := &grantRecord{Version: 1, Generation: gen, GrantedAt: time.Now().UTC().Format(time.RFC3339), Unlinked: marker, Sides: sides}
	if err := writeGrantFile(path, rec); err != nil {
		return a.fail("%v", err)
	}
	a.outf(L("已授权 %s ↔ %s。撤销：%s project revoke --team %s --to-team %s\n"), x, y, a.cliPrefix(), x, y)
	return nil
}

// grantStamp 概括一份授权记录的现状：代次与是否已撤销。
func grantStamp(path string) string {
	rec, err := readGrantFile(path)
	switch {
	case err != nil:
		return "bad"
	case rec == nil:
		return ""
	}
	return rec.Generation + "|" + rec.RevokedAt
}

// revokeGrant 不要求任何一方仍在：按文件名在各运行时里找。
// only 非空时只在那个运行时里找（按短编号指明的组）。
func (a *app) revokeGrant(x, y, only string) error {
	// 只撤提示里看到的那一代。
	seen := map[string]string{}
	var paths []string
	for _, name := range runtimeNames {
		if only != "" && name != only {
			continue
		}
		st := a.st.sub(name)
		p := grantPath(st, x, y)
		rec, err := readGrantFile(p)
		if err != nil {
			return a.fail("%v", err)
		}
		if rec != nil && rec.RevokedAt == "" {
			paths, seen[p] = append(paths, p), rec.Generation
			for _, s := range rec.Sides {
				repo := s.Project
				if t, err := st.load(s.Team); err == nil {
					if key, root, err := a.teamProject(t); err == nil && key == s.Project {
						repo = root
					}
				}
				a.outf(L("  仓库 %s\n    编组 %s  Owner %s（%s 会话 %s）\n"), repo, s.Team, s.Owner, s.Kind, s.Session)
			}
		}
	}
	if len(paths) == 0 {
		a.outf(L("%s 与 %s 之间没有生效的授权。\n"), x, y)
		return nil
	}
	yes, err := a.confirm(L("确认撤销？[y/N] "))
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
	release, err := a.grantLockNoticed()
	if err != nil {
		return a.fail("%v", err)
	}
	defer release()
	var recs []*grantRecord
	for _, p := range paths {
		rec, err := readGrantFile(p)
		if err != nil || rec == nil {
			return a.fail(L("授权记录无法解析：%s"), p)
		}
		if rec.Generation != seen[p] {
			return a.fail("%s", L("这一对编组的授权记录在确认期间发生变化，未做任何改动；请重新运行。"))
		}
		recs = append(recs, rec)
	}
	for i, rec := range recs {
		if rec.RevokedAt == "" {
			rec.RevokedAt, rec.Reason = time.Now().UTC().Format(time.RFC3339), "revoked"
		}
		if err := writeGrantFile(paths[i], rec); err != nil {
			return a.fail("%v", err)
		}
	}
	a.outf(L("已撤销 %s ↔ %s 的授权：未结的跨仓消息不再需要答复，也不再投递。\n"), x, y)
	return nil
}

type grantPeer struct {
	Team      string `json:"team_id"`
	Number    int    `json:"number,omitempty"`
	Owner     string `json:"owner"`
	Available bool   `json:"available"`
}

// authorizedPeers 只列与本组有有效授权的对端，不读对方的任务、终端或台账。
func (a *app) authorizedPeers(t *Team) []grantPeer {
	out := []grantPeer{}
	entries, _ := os.ReadDir(filepath.Join(a.st.dir, grantsDirName))
	for _, e := range entries {
		rec, err := readGrantFile(filepath.Join(a.st.dir, grantsDirName, e.Name()))
		if err != nil || rec == nil {
			continue
		}
		for i, s := range rec.Sides {
			peer := rec.Sides[1-i]
			if s.Team != t.TeamID {
				continue
			}
			if gen, _ := a.grantState(t.TeamID, peer.Team, false); gen == "" {
				continue
			}
			tt, err := a.st.load(peer.Team)
			available := err == nil && taskDirUsable(tt) && tt.role(ownerKey) != nil && tt.role(ownerKey).deliverable()
			out = append(out, grantPeer{Team: peer.Team, Number: a.numberOf(peer.Team), Owner: peer.Owner, Available: available})
		}
	}
	slices.SortFunc(out, func(x, y grantPeer) int { return strings.Compare(x.Team, y.Team) })
	return out
}

// statusPeers 只给本组 Owner 与组外的本机用户列已授权的对端。
func (a *app) statusPeers(team string, asJSON bool) error {
	member := a.callerIsMember()
	if team == "" {
		if err := a.selectHost(); err != nil {
			return err
		}
		ids := a.st.findByPane(a.callerPane())
		if len(ids) != 1 {
			return a.fail("%s", L("认不出当前终端属于哪个编组：请加 --team。"))
		}
		team = ids[0]
	} else if err := a.bindTeam(team); err != nil {
		return err
	}
	t, err := a.st.load(team)
	if err != nil {
		return a.fail("%v", err)
	}
	if member || a.foreignViewer(t) {
		return a.fail("%s", L("跨仓对端只给本编组的 Owner 查看。"))
	}
	var unverified repoUnverified
	if _, _, err := a.teamProject(t); errors.Is(err, errNotGit) {
		return a.fail("%s", strings.TrimRight(a.notGitHint(t), "\n"))
	} else if errors.As(err, &unverified) {
		return a.fail("%v", err)
	}
	peers := a.authorizedPeers(t)
	if asJSON {
		b, err := json.Marshal(struct {
			Schema int         `json:"schema"`
			TeamID string      `json:"team_id"`
			Peers  []grantPeer `json:"peers"`
		}{jsonSchema, t.TeamID, peers})
		if err != nil {
			return a.fail("%v", err)
		}
		a.outf("%s\n", b)
		return nil
	}
	if len(peers) == 0 {
		a.outf("%s", L("（没有已授权的跨仓对端）\n"))
	}
	for _, p := range peers {
		a.outf("peer team=%s o1=%s available=%t\n", a.idWithNumber(p.Team), p.Owner, p.Available)
	}
	return nil
}

// ---- 视图：别的编组看不到跨仓对端 ----

// viewer 的 unsure 是认不出归属：noPane 表示宿主没给出 pane 号，否则是有编组文件读不出。
type viewer struct{ hide, unsure, noPane bool }

// foreignViewer 报告是否要对当前终端隐藏 t 的跨仓内容：别的编组，或有宿主环境却认不出归属。
func (a *app) foreignViewer(t *Team) bool { return a.viewerOf(t).hide }

func (a *app) viewerOf(t *Team) viewer {
	if v, ok := a.viewers[t.TeamID]; ok {
		return v
	}
	v := a.judgeViewer(t)
	if a.viewers == nil {
		a.viewers = map[string]viewer{}
	}
	a.viewers[t.TeamID] = v
	return v
}

func (a *app) judgeViewer(t *Team) viewer {
	panes, inHost := hostPanes()
	if !inHost {
		return viewer{}
	}
	// 只有插件上下文、没有 pane 号：聚焦窗口不能证明调用者是本组成员。
	if len(panes) == 0 {
		return viewer{hide: true, unsure: true, noPane: true}
	}
	for _, r := range t.Roles {
		if slices.Contains(panes, string(r.Pane)) {
			return viewer{}
		}
	}
	scan := a.scan
	if scan == nil {
		scan = &ownerScan{}
	}
	owners, unsure := scan.owners(a.st)
	for _, pane := range panes {
		if slices.ContainsFunc(owners[pane], func(id string) bool { return id != t.TeamID }) {
			return viewer{hide: true}
		}
	}
	return viewer{hide: unsure, unsure: unsure}
}

// ownerScan 记一次全部编组的 pane 归属；面板同一次加载里的各组共用，不逐组重扫。
type ownerScan struct {
	byPane map[string][]string
	unsure bool // 有编组文件读不出
}

func (c *ownerScan) owners(root store) (map[string][]string, bool) {
	if c.byPane != nil {
		return c.byPane, c.unsure
	}
	c.byPane = map[string][]string{}
	for _, name := range runtimeNames {
		st := root.sub(name)
		ids, err := st.listChecked()
		c.unsure = c.unsure || err != nil
		for _, id := range ids {
			other, err := st.load(id)
			if err != nil {
				c.unsure = true
				continue
			}
			c.byPane[other.Anchor.PaneID] = append(c.byPane[other.Anchor.PaneID], id)
			for _, r := range other.Roles {
				c.byPane[string(r.Pane)] = append(c.byPane[string(r.Pane)], id)
			}
		}
	}
	return c.byPane, c.unsure
}

// noteHidden 在认不出归属而确实略去了内容时提示一次。
func (a *app) noteHidden(t *Team) {
	if a.viewerOf(t).unsure && !a.hiddenNoted {
		a.hiddenNoted = true
		if a.viewerOf(t).noPane {
			a.warnf("%s", L("认不出当前窗口（宿主环境没有给出 pane 号），跨仓内容未显示。"))
		} else {
			a.warnf("%s", L("无法确认当前窗口属于哪个编组（有编组文件读不出），跨仓内容未显示。"))
		}
	}
}

func (a *app) hidePeer(t *Team, m message) bool {
	if m.Grant == "" || !a.foreignViewer(t) {
		return false
	}
	a.noteHidden(t)
	return true
}

// visibleRows 去掉对当前终端隐藏的行。
func (a *app) visibleRows(t *Team, rows []message) []message {
	cross := func(m message) bool { return m.Grant != "" }
	if !slices.ContainsFunc(rows, cross) || !a.foreignViewer(t) {
		return rows
	}
	a.noteHidden(t)
	return slices.DeleteFunc(slices.Clone(rows), cross)
}

// visibleTasks 去掉只含隐藏消息的任务：别的编组连任务名也看不到。
func (a *app) visibleTasks(t *Team, tasks []taskInfo) []taskInfo {
	if !a.foreignViewer(t) {
		return tasks
	}
	return slices.DeleteFunc(slices.Clone(tasks), func(k taskInfo) bool {
		rows := readLedger(filepath.Join(t.TaskDir, k.name))
		// 读出 0 行判断不了里面有什么；从没授权过的编组不会有要隐藏的请求。
		if len(rows) == 0 {
			return a.mayHoldCross(t)
		}
		return len(a.visibleRows(t, rows)) == 0
	})
}

// mayHoldCross 报告本组有没有做过跨仓授权（撤销过的记录也还在）。读不出按有。
func (a *app) mayHoldCross(t *Team) bool {
	name := safeName(t.TeamID)
	for _, rt := range runtimeNames {
		// 只有目录项确实不存在才算没授权过；链接、非目录和读取失败都按做过。
		dir := filepath.Join(a.st.sub(rt).dir, grantsDirName)
		st, err := os.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !st.IsDir() {
			return true
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return true
		}
		for _, e := range entries {
			x, y, ok := strings.Cut(strings.TrimSuffix(e.Name(), ".json"), "__")
			if ok && (x == name || y == name) {
				return true
			}
		}
	}
	return false
}
