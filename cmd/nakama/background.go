package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// 后台等待的期限：收件人忙时由独立进程等待，超时即保留 NOT_SENT / 待投标记，不再重试。
// 收件人压缩、在忙或等用户答复的时间不计入（见 waitRecipient）。
const backgroundWait = "30m"

const waiterGrace = 200 * time.Millisecond

// backgroundCommand 把运行时带给子进程：父进程按短编号定位到的组，子进程只拿到长编号，同名组时分不清。
func backgroundCommand(exe, runtime string, args []string) *exec.Cmd {
	cmd := exec.Command(exe, args...)
	env := os.Environ()
	// 重派的补投不能冒用发起接回的那个 pane 的身份，只按排队记录核实补投者。
	if slices.Contains(args, "--recover") {
		env = slices.DeleteFunc(env, func(v string) bool {
			return strings.HasPrefix(v, "REX_BLOCK=") || strings.HasPrefix(v, "HERDR_PANE_ID=")
		})
	}
	cmd.Env = append(env, "NAKAMA_RUNTIME="+runtime)
	return cmd
}

// spawnDetached 以独立会话启动本程序的子命令：stdio 接 /dev/null，父进程不等待子进程结束。
func spawnDetached(runtime string, args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer null.Close()
	cmd := backgroundCommand(exe, runtime, args)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = null, null, null
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// tryWaiter 非阻塞取后台等待者互斥锁：同一请求或编组只留一个等待进程，取不到即返回 false。进程退出时内核释放。
func (a *app) tryWaiter(key string) (func(), bool) { return a.tryWaiterFor(key, waiterGrace) }

func (a *app) tryWaiterFor(key string, grace time.Duration) (func(), bool) {
	dir := filepath.Join(a.st.dir, "waiters")
	if os.MkdirAll(dir, 0o700) != nil {
		return nil, false
	}
	f, err := os.OpenFile(a.waiterLockPath(key), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, false
	}
	// attention 的只读探测会短暂持共享锁；不等它放开，后台补投会把自己当成重复等待者静默退出。
	if !flockWithin(f, grace) {
		f.Close()
		return nil, false
	}
	// 内容只属于当前持有者（markWaiter）：取到和放开时都清掉，不留给下一个不写内容的持有者。
	f.Truncate(0)
	return func() { f.Truncate(0); syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, true
}

// markWaiter 在已取到的等待锁 resend-<请求号> 里写下编组号。锁名不带编组号（跨版本互斥靠它），
// 别的编组的同号请求也占这一把。写不进不影响补投，读的一方当归属不明。
func (a *app) markWaiter(req, teamID string) {
	os.WriteFile(a.waiterLockPath("resend-"+req), []byte(teamID), 0o600)
}

// 只有真忙态才可后台等待；pane 不可读、身份失败等不是对端忙，不派生。
func waitableVeto(reason string) bool {
	switch reason {
	case "awaiting_user", "codex_active", "input_draft_or_unknown":
		return true
	}
	return false
}

// 收件人忙导致的 NOT_SENT 才派生后台补投；引擎空闲不可靠、跨编组、失败类原因一律不派生，保留人工提示。
// 派生前释放本进程的尝试锁，子进程的 autoResend 据此取锁；重复等待者由 tryWaiter 拦下。
func (a *app) spawnResend(t *Team, from string, m *message, sync bool, release func()) bool {
	if a.spawn == nil || sync || !m.waitable || m.Delivery != "NOT_SENT" || isCross(m.To) {
		return false
	}
	r := t.role(m.To)
	if r == nil {
		return false
	}
	if g, ok := parseEngine(r.Engine); !ok || !g.caps().idle {
		return false
	}
	rel, ok := a.tryWaiter("resend-" + m.Req)
	// 拿没拿到等待锁都登记：同号的另一组占着时记录也在，接回后还能重派。拿到的要登记完再放开，
	// 否则旧一代进程会趁空取锁、随后因换代拒投。登记也须先于放开尝试锁。
	q, blocked := a.queueResend(t, from, m, !ok)
	if ok {
		rel()
	}
	if blocked {
		return false
	}
	if !ok && q == nil {
		// 没有记录的旧路径认不出占锁的是谁，保持不派。
		return false
	}
	release()
	args := []string{"send", "--team", t.TeamID, "--resend", m.Req, "--wait-idle", backgroundWait, "--from", from, "--background"}
	if q != nil {
		// 补投者写在记录里，不经命令行。
		args = []string{"send", "--team", t.TeamID, "--resend", m.Req, "--wait-idle", backgroundWait, "--background", "--recover", q.Generation}
	}
	if err := a.spawn(a.runtimeName(), args); err != nil {
		if q != nil && ok {
			a.dropQueued(*q)
		}
		a.warnf(L("后台补投进程启动失败（%s）：%v；请人工补投：%s"), m.Req, err, a.manualRedelivery(t.TeamID, from, m.Req))
		return false
	}
	return true
}

// allReady：全员已初始化且不 stale。
func (t *Team) allReady() bool {
	return !slices.ContainsFunc(t.members(), func(k string) bool { return !t.role(k).Inited || t.role(k).Stale })
}

// TEAM_UPDATE 只因对端忙而延后、且待投成员引擎空闲可靠时，派生 init --wait-idle 等它们空闲后重跑。调用前编组锁须已释放。
func (a *app) spawnTeamUpdateRetry(t *Team) bool {
	if a.spawn == nil || t.Pending != nil {
		return false
	}
	pending := false
	for _, rn := range t.initOrder() {
		r := t.role(rn)
		if !r.TeamUpdate {
			continue
		}
		if g, ok := parseEngine(r.Engine); !ok || !g.caps().idle || r.Rest != nil {
			return false
		}
		pending = true
	}
	if !pending {
		return false
	}
	// 普通 init 会顺带初始化别的成员（停在启动对话框时连原来要通知的人也收不到），带记录的子进程又要求
	// 全员已初始化且不 stale（sameBatch）：这时什么都不派，等用户处理后重跑 init 一起送。
	if !t.allReady() {
		a.warnf(L("编组里还有成员未初始化或 stale，[TEAM_UPDATE] 没有安排后台补投；处理后运行 %s init --team %s 补投。"), a.cliPrefix(), t.TeamID)
		return false
	}
	rel, ok := a.tryWaiter("team-update-" + t.TeamID)
	q, blocked := a.queueTeamUpdate(t, !ok)
	if ok {
		rel()
	}
	if blocked {
		return false
	}
	if !ok && q == nil {
		// 没有记录的旧路径认不出占锁的是谁，保持不派。
		return false
	}
	if q != nil && q.expired() {
		// 原批已过首次排队起的截止：不再派，记录留给下次接回列出。
		return false
	}
	// 占着锁的可能是上一批的等待者，它醒来会因换代拒投：照样派，同一代的重复进程自己退出。
	a.unlockAll()
	// --background 和 --recover 都表明是自动派出的（等待不同于人工给的时长）。
	args := []string{"init", "--team", t.TeamID, "--wait-idle", backgroundWait}
	if q != nil {
		args = append(args, "--recover", q.Generation)
	} else {
		// 没有记录可核对，把派出时的代次带过去：之后编组换过成员，子进程就停。
		args = append(args, "--background", "--team-rev", strconv.Itoa(t.TeamRev))
	}
	if err := a.spawn(a.runtimeName(), args); err != nil {
		// 锁被占着时记录可能正被那个进程用着，不删。
		if q != nil && ok {
			a.dropQueued(*q)
		}
		a.warnf(L("后台补投进程启动失败（%s）：%v；请人工补投：%s"), "[TEAM_UPDATE]", err, a.manualRedelivery(t.TeamID, "", ""))
		return false
	}
	return true
}

// waitTeamUpdates 在编组锁外等待待投 TEAM_UPDATE 的成员空闲（只读状态）。
// UNKNOWN、未初始化、stale、引擎不可靠一律立即返回原因，不等待也不重试；超时同样返回。
func (a *app) waitTeamUpdates(id string, ws *waitState) string {
	t, err := a.st.load(id)
	if err != nil {
		a.readFailed = true
		return "state_unreadable"
	}
	if t.RebindPending != nil {
		return "rebind_pending"
	}
	if t.Pending != nil {
		return "pending"
	}
	restHook("update-read")
	for _, rn := range t.initOrder() {
		r := t.role(rn)
		if !r.TeamUpdate {
			continue
		}
		if r.Rest != nil {
			return "member_resting"
		}
		if !r.Inited || r.Stale || r.Identity == nil {
			return "member_not_ready"
		}
		if g, ok := parseEngine(r.Engine); !ok || !g.caps().idle {
			return "engine_unreliable"
		}
		ws.notified = false
		ws.onAwait = func() { a.notifyNow(notificationFor(t, rn, "", reasonAwaitingUser())) }
		if why := a.waitRecipient(r, *r.Identity, ws); why == waitUnwanted {
			if a.queuedUnread {
				return "queued_unreadable"
			}
			return "queued_superseded"
		} else if why != "" {
			return why
		}
	}
	return ""
}
