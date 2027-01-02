package main

// 面板里的动作：执行前重读该组状态；收起、恢复、归档与建组沿用现有命令；回车按成员状态决定是否恢复，再跳转。

import (
	"bufio"
	"cmp"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// 测试可替换。
var (
	panelRest      = (*app).cmdRest
	panelWake      = (*app).cmdWake
	panelReopenAll = (*app).reopenAllAt
	panelDown      = (*app).cmdDown
	panelPick      = (*app).cmdPick
	panelActivate  = activateApp
	// 动作的输出看完再回面板。
	panelWaitReturn = func(p *panel, c *app) {
		if p.term != nil {
			c.waitEnter()
		}
	}
)

// panelReturn：正在面板里执行现有命令，结束时回到面板而不是关闭；panelWaited 记录命令自己是否已等过回车。
var panelReturn, panelWaited bool

// activateApp 把 pid 所在的 .app 带到前台；按路径打开，不按名称。
func activateApp(pid int) error {
	out, err := exec.Command("ps", "-o", "comm=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return err
	}
	path := strings.TrimSpace(string(out))
	i := strings.Index(path, ".app/Contents/")
	if !filepath.IsAbs(path) || i < 0 {
		return fmt.Errorf("pid %d: %s", pid, L("找不到所在的应用"))
	}
	return exec.Command("open", path[:i+len(".app")]).Run()
}

// fingerprint 是决定动作含义的状态：前半只来自状态文件，后半来自实时查询。工作与空闲的切换不算变化。
func (r *panelRow) fingerprint() string {
	var disk, live strings.Builder
	if t := r.disk.team; t != nil {
		fmt.Fprintf(&disk, "%d|%s|%s|%t", t.TeamRev, t.Phase, t.Anchor.PaneID, t.RebindPending != nil)
		if t.Pending != nil {
			fmt.Fprintf(&disk, "|%s.%s", t.Pending.Step, t.Pending.Role)
		}
		for _, k := range t.members() {
			fmt.Fprintf(&disk, "|%s=%s", k, t.role(k).Pane)
			if x := r.disk.rest[k]; x != nil {
				disk.WriteString("," + x.Phase)
			}
		}
	} else {
		disk.WriteString(r.disk.err)
	}
	if r.live != nil && r.live.view != nil && !r.outdated {
		for _, m := range r.live.view.Members {
			fmt.Fprintf(&live, "|%s=%t,%s,%t", m.Key, m.gone(), m.Binding, m.awaiting || m.maybe)
		}
		live.WriteString(r.live.err)
	}
	return disk.String() + "\x00" + live.String()
}

// printFor 是 op 作用在 sel 上时要对得上的画面状态。回车打开整组时去哪个成员由实时结果决定
// （要用户处理的、要去补投的），去处变了，旧画面上的这一下不能照做；其余动作和确认框不受它影响。
func (r *panelRow) printFor(op string, sel panelSel) string {
	s := r.fingerprint()
	if op != "enter" || sel.member != "" || r.disk.team == nil || r.live == nil || r.live.view == nil || r.outdated {
		return s
	}
	return s + "\x01" + r.target("")
}

// stale：画面上还没有实时状态时只比状态文件部分。
func stale(seen, now string) bool {
	if disk, live, _ := strings.Cut(seen, "\x00"); live == "" {
		cur, _, _ := strings.Cut(now, "\x00")
		return disk != cur
	}
	return seen != now
}

// report 写后台结果；确认框开着、或刚拒绝过一次确认时追加，不能冲掉那句提示。
func (p *panel) report(s string) {
	if p.mode == modeConfirm || p.held {
		p.notice, p.dirty = append(p.notice, s), true
		return
	}
	p.say("%s", s)
}

// undisturbed：后台结果返回时用户没有进入别的模式，也没有另外确认过别的动作。
func (p *panel) undisturbed() bool { return p.mode == modeList && !p.held }

// sayFail 与 reportFail 在给用户看的同时记一行日志。
func (p *panel) sayFail(op, format string, v ...any) {
	p.a.logFail(op, format, v...)
	p.say(format, v...)
}

func (p *panel) reportFail(op, s string) {
	p.a.logFail(op, "%s", s)
	p.report(s)
}

// preempted：要接着做的动作取消、不抢画面，cancelled 说明哪一步没做。
func (p *panel) preempted(cancelled string) bool {
	if p.undisturbed() {
		return false
	}
	p.report(cancelled)
	return true
}

func (p *panel) say(format string, v ...any) {
	p.notice = []string{fmt.Sprintf(format, v...)}
	p.dirty = true
}

// background 在后台跑 work，结果交回主循环；期间不接受第二个动作。
func (p *panel) background(work func() panelMsg) {
	p.busy, p.held = true, false
	go func() {
		defer p.a.recordPanic("action")
		var apply panelMsg
		func() {
			// 后台协程里的 panic 会直接结束进程、终端停在 raw 模式。
			defer func() {
				if e := recover(); e != nil {
					p.a.logPanic("action")
					apply = func(p *panel) { p.say(L("操作出错：%v"), e) }
				}
			}()
			apply = work()
		}()
		p.results <- func(p *panel) {
			p.busy = false
			apply(p)
		}
	}()
}

// recheck 重读一个编组的状态文件与实时状态，再交给 then。
func (p *panel) recheck(k panelKey, cancelled string, then func(p *panel, r *panelRow)) {
	store := p.a.st.sub(k.runtime)
	p.say("%s", L("正在读取编组状态…"))
	p.background(func() panelMsg {
		disk, live := loadPanelDisk(store, k.id), p.collectBounded(k, nil)
		return func(p *panel) {
			r := p.rows[k]
			if r == nil {
				return
			}
			// 复核结果比仍在路上的采集新。
			r.disk, r.live, r.cached, r.outdated, r.states, r.gen = disk, live, nil, false, nil, p.nextGen()
			p.recount(k)
			if p.preempted(cancelled) {
				return
			}
			p.notice = nil
			then(p, r)
		}
	})
}

// ask 打开确认框，冻结动作、目标与画面。
func (p *panel) ask(op string, sel panelSel, r *panelRow, question string) {
	p.mode, p.confirm, p.confirmOp, p.seen, p.confirmAt = modeConfirm, sel, op, r.fingerprint(), panelNow()
	p.notice, p.dirty = []string{question}, true
}

// confirmReopen：整组接回会一次启动全部成员，先问。op 记下锚点是沿用还是新建，确认后不换。
func (p *panel) confirmReopen(sel panelSel, r *panelRow, op string) {
	question := L("重开编组 %s（%s）？将沿用原锚点，接回 %s 的原对话 [y/N]")
	if op == "fresh" {
		question = L("重开编组 %s（%s）？将新建一个 Rex 会话，接回 %s 的原对话 [y/N]")
	}
	p.ask(op, sel, r, fmt.Sprintf(question, r.disk.project, r.key.id, strings.Join(r.disk.team.members(), " ")))
}

// act 执行 enter / s / r / a；seen 是按键时画面上的状态。
func (p *panel) act(op string, sel panelSel, seen string) {
	if p.busy {
		return
	}
	if op == "enter" {
		p.noteOpening(sel.key)
	}
	if op == "enter" {
		if r := p.rows[sel.key]; r != nil && sel.member == "" {
			// 跨编组的收件人不是本组成员，只说明去哪个窗口。
			if n := r.needs(); len(n) > 0 && isCross(actionMember(n[0])) {
				p.say("%s", needText(n[0]))
				return
			}
		}
		if p.fastJump(sel, seen) {
			return
		}
	}
	p.recheck(sel.key, L("你已进入别的操作，刚才的动作未执行。"), func(p *panel, r *panelRow) {
		if r.disk.team == nil || stale(seen, r.printFor(op, sel)) {
			p.say("%s", L("编组状态已变化，画面已刷新；未执行，请确认后再按一次。"))
			return
		}
		if !p.visible(sel.key) {
			p.say("%s", L("编组已不在当前画面里，未执行。"))
			return
		}
		p.run(op, sel)
	})
}

func (p *panel) run(op string, sel panelSel) {
	args := []string{"--team", sel.key.id}
	if sel.member != "" {
		args = append(args, "--member", sel.member)
	}
	switch op {
	case "enter":
		p.open(sel, true)
	case "s":
		p.external("rest", sel.key, func(c *app) error {
			err, sig := c.underSignals(func() error { return panelRest(c, args) })
			return firstErr(err, sig)
		})
	case "r":
		if p.awaitsRebind(sel) {
			p.rebind(sel, false)
			return
		}
		p.external("wake", sel.key, func(c *app) error {
			err, sig := c.underSignals(func() error { return panelWake(c, args) })
			return firstErr(err, sig)
		})
	case "fresh", "reopen":
		// 确认期间锚点状态可能变了；变了就不执行，不在沿用与新建之间切换。
		r, anchor := p.rows[sel.key], "closed"
		if op == "reopen" {
			anchor = "bound"
		}
		t := r.disk.team
		if r.live == nil || r.live.view == nil || r.live.err != "" || !r.allGone() || r.live.view.Anchor.Binding != anchor ||
			t.Pending != nil || t.RebindPending != nil || op == "reopen" && len(r.disk.rest) > 0 {
			p.say("%s", L("编组状态已变化，画面已刷新；未执行，请确认后再按一次。"))
			return
		}
		p.reopen(sel, op == "fresh")
	case "a":
		p.external("down", sel.key, func(c *app) error {
			err, sig := c.underSignals(func() error { return panelDown(c, []string{"--team", sel.key.id, "--yes"}) })
			return firstErr(err, sig)
		})
	}
}

func firstErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

// external 让出终端给现有命令，结束后回到面板。k 是命令作用的编组，命令限定在它的运行时；零值表示可能影响任何编组。
func (p *panel) external(op string, k panelKey, fn func(c *app) error) (err error) {
	runtime := k.runtime
	var out io.Writer = p.a.stdout
	if p.term != nil {
		p.drainRead()
		p.stopSignals()
		p.term.leave()
		out = p.term.out
	}
	c := p.child("herdr", out)
	c.tee, c.ttyOut = &errTee{w: out}, p.term != nil
	c.stderr = c.tee
	c.diag = &diagRec{}
	done := make(chan struct{})
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	var hangup bool
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		defer p.a.recordPanic("signals")
		for {
			select {
			case s := <-sig:
				// Ctrl-C 只取消当前命令；终端没了或被终止则连面板一起退出。
				hangup = hangup || s != syscall.SIGINT
				c.stop.Store(true)
			case <-done:
				return
			}
		}
	}()
	if p.term != nil {
		c.in = bufio.NewReader(p.term.lineReader(done))
	}
	if runtime != "" {
		old, had := os.LookupEnv("NAKAMA_RUNTIME")
		os.Setenv("NAKAMA_RUNTIME", runtime)
		defer func() {
			if had {
				os.Setenv("NAKAMA_RUNTIME", old)
			} else {
				os.Unsetenv("NAKAMA_RUNTIME")
			}
		}()
	}
	panelReturn, panelWaited = true, false
	defer func() {
		c.unlockAll()
		if !panelWaited {
			panelWaitReturn(p, c)
		}
		panelReturn = false
		signal.Stop(sig)
		close(done)
		<-watched
		p.quit = p.quit || hangup
		p.painted.lines = nil
		p.mouse.zones, p.mouse.press = nil, nil
		// 期间收不到焦点事件：重新确证在前台才动。
		p.scene.blurred = true
		p.shield()
		if p.term != nil && !p.quit {
			p.startSignals()
			if e := p.term.enter(); e != nil {
				p.quit = true
			}
		}
		// 菜单要按回车返回；重读后光标换了行时，多按的那一下不能落到新行上。
		before := p.sel
		p.reload()
		p.ensureSelection()
		if before != (panelSel{}) && p.sel != before {
			p.jumped = panelNow()
		}
		if k.id == "" {
			p.invalidate(panelKey{})
			for _, r := range p.rows {
				r.wantFull("action")
			}
			p.queue(p.sortedKeys()...)
		} else {
			p.invalidate(k)
			if r := p.rows[k]; r != nil {
				r.wantFull("action")
			}
			p.queue(k)
		}
	}()
	if err = fn(c); err != nil && err != errExit {
		c.errf("%v", err)
	}
	// bug 自身的失败不记，免得上报里套上报。
	if op != "bug" {
		p.a.logAction(c, op, k.id, err)
	}
	return err
}

// manageSource 是常驻面板里建组或管理要用的锚点：最近一次经入口进来的那个 pane。
func (p *panel) manageSource() (pane, cwd, why string) {
	var s residentSource
	if p.dir.read("source.json", &s) != nil || s.Pane == "" || s.Pane == p.own {
		return "", "", L("没有来源 pane。到要建组或管理的 pane 里按快捷键进面板，再按 m。")
	}
	dir := s.CWD
	if dir == "" && p.hostKind == "rex" {
		if dir = p.sourceCWD[s.At]; dir == "" {
			p.fillSourceDir(s)
			return "", "", L("来源 pane 的目录还没读到，稍等再按 m。")
		}
	}
	x, ok := panelHost(p.hostKind, io.Discard).Pane(s.Pane)
	if !ok || x.CWD == "" || dir != "" && realPath(x.CWD) != realPath(dir) {
		return "", "", fmt.Sprintf(L("来源 pane %s 已失效，未执行。到要建组或管理的 pane 里按快捷键进面板，再按 m。"), s.Pane)
	}
	return s.Pane, x.CWD, ""
}

func (p *panel) manage() {
	if p.busy {
		return
	}
	var pane, cwd string
	if p.dir != "" {
		var why string
		if pane, cwd, why = p.manageSource(); why != "" {
			p.say("%s", why)
			return
		}
	}
	p.external("manage", panelKey{}, func(c *app) error {
		if pane != "" {
			os.Setenv("NAKAMA_ANCHOR_PANE", pane)
			os.Setenv("NAKAMA_ANCHOR_CWD", cwd)
			defer os.Unsetenv("NAKAMA_ANCHOR_PANE")
			defer os.Unsetenv("NAKAMA_ANCHOR_CWD")
		} else if os.Getenv("NAKAMA_ANCHOR_PANE") == "" {
			if err := c.selectHost(); err != nil {
				return err
			}
			pane := c.callerPane()
			x, ok := c.rt.Pane(pane)
			if pane == "" || !ok || x.CWD == "" {
				return c.fail("%s", L("无法确定当前 pane；请在要建组或管理的 pane 里运行 nakama。"))
			}
			os.Setenv("NAKAMA_ANCHOR_PANE", pane)
			os.Setenv("NAKAMA_ANCHOR_CWD", x.CWD)
			defer os.Unsetenv("NAKAMA_ANCHOR_PANE")
			defer os.Unsetenv("NAKAMA_ANCHOR_CWD")
		}
		return panelPick(c, nil)
	})
}

// target：展开后选中的成员；否则第一个在等用户的成员，没有则 Owner。
func (r *panelRow) target(member string) string {
	if member != "" {
		return member
	}
	// 已关闭的成员没处可跳，组行仍去 Owner。
	if n := r.needs(); len(n) > 0 && n[0].Kind != "closed" && r.disk.team.role(actionMember(n[0])) != nil {
		return actionMember(n[0])
	}
	if who := r.handoffTo(); who != "" {
		return who
	}
	return ownerKey
}

// open 是回车。recover 为 false 表示刚恢复过，只核对后跳转。
func (p *panel) open(sel panelSel, recover bool) {
	r := p.rows[sel.key]
	if r == nil || r.disk.team == nil {
		return
	}
	if !p.visible(sel.key) {
		p.say("%s", L("编组已不在当前画面里，未执行。"))
		return
	}
	t, key, id := r.disk.team, r.target(sel.member), sel.key.id
	role := t.role(key)
	if role == nil {
		p.say(L("编组 %s 没有成员 %s。"), id, key)
		return
	}
	cli := p.child(sel.key.runtime, io.Discard).cliPrefix()
	if sel.key.runtime == "orca" {
		pane := string(role.Pane)
		p.sayFail("jump", L("暂不支持跳转到 Orca 编组。%s 在终端 %s，手工切换：orca terminal switch --terminal %s"), key, pane, pane)
		return
	}
	if r.live == nil || r.live.view == nil || r.live.err != "" {
		why := L("读取中…")
		if r.live != nil {
			why = clean(r.live.err)
		}
		p.sayFail("jump", L("读不到编组状态（%s），不恢复也不跳转；运行 %s status --team %s 查看。"), why, cli, id)
		return
	}
	v := r.live.view
	if t.RebindPending != nil {
		p.sayFail("jump", L("编组有未完成的重绑计划，不恢复也不跳转；先运行 %s rebind --team %s。"), cli, id)
		return
	}
	if t.Pending != nil {
		p.sayFail("jump", L("编组有未确认的操作（%s），不恢复也不跳转；先运行 %s status --team %s 核对。"), t.Pending.Step, cli, id)
		return
	}
	if recover && r.allGone() {
		switch {
		case v.Anchor.Binding == "bound" && len(r.disk.rest) == 0:
			p.confirmReopen(sel, r, "reopen")
			return
		case v.Anchor.Binding == "closed" && sel.key.runtime == "herdr":
			p.confirmFresh(sel, r)
			return
		case v.Anchor.Binding == "closed":
			p.confirmReopen(sel, r, "fresh")
			return
		case v.Anchor.Binding != "bound":
			p.sayFail("jump", L("锚点 pane 与记录不符（%s），不恢复也不跳转；先运行 %s rebind --team %s --preflight 核对。"), bindingText(v.Anchor.Binding), cli, id)
			return
		}
	}
	if x := r.disk.rest[key]; x != nil {
		if !recover {
			p.say(L("%s 仍是收起状态，未跳转。"), key)
			return
		}
		// 只唤醒要跳到的成员，其余等有消息时再恢复。
		args := []string{"--team", id, "--member", key}
		err := p.external("wake", sel.key, func(c *app) error {
			err, sig := c.underSignals(func() error { return panelWake(c, args) })
			return firstErr(err, sig)
		})
		p.after(panelSel{key: sel.key, member: key}, L("已恢复，但你已进入别的操作，未跳转。"), err)
		return
	}
	i := slices.IndexFunc(v.Members, func(m memberView) bool { return m.Key == key })
	switch {
	case i < 0:
		p.sayFail("jump", L("读不到编组状态，不恢复也不跳转；运行 %s status --team %s 查看。"), cli, id)
	case v.Members[i].gone() && sel.key.runtime == "herdr" && v.Anchor.Binding != "bound":
		p.sayFail("jump", "%s", L("当前 Herdr 会话里找不到这个编组；若它在别的会话，请到那边打开。"))
	case v.Members[i].gone():
		p.sayFail("jump", L("%s 的 pane 已关闭，未跳转；找回：%s reopen %s --member %s"), key, cli, id, key)
	case recover && sel.key.runtime == "rex" && rebindable(v.Members[i].Binding):
		p.rebind(panelSel{key: sel.key, member: key}, true)
	case v.Members[i].Binding != "bound":
		p.sayFail("jump", L("%s 与记录的身份不符（%s），不跳转；先运行 %s rebind --team %s --preflight 核对。"), key, bindingText(v.Members[i].Binding), cli, id)
	case sel.key.runtime == "herdr":
		p.jumpHerdr(panelSel{key: sel.key, member: key})
	default:
		p.chooseClient(panelSel{key: sel.key, member: key}, nil)
	}
}

// after：恢复成功后重读状态并继续跳转，失败留在面板。
func (p *panel) after(sel panelSel, cancelled string, err error) {
	if err != nil {
		p.say("%s", L("恢复未完成，未跳转；原因见刚才的输出。"))
		return
	}
	p.recheck(sel.key, cancelled, func(p *panel, _ *panelRow) { p.open(sel, false) })
}

// reopen 接回整组已确证关闭的编组。fresh 时原锚点也已关闭，要新建容器作锚点；否则沿用原锚点。
func (p *panel) reopen(sel panelSel, fresh bool) {
	err := p.external("reopen", sel.key, func(c *app) error {
		cfg, err := loadConfig()
		if err != nil {
			return c.fail("%v", err)
		}
		c.piProvider, c.ccEnvFile, c.ccEnvFiles = cfg.piProvider(), cfg.ccEnvFile(), cfg.ccEnvFiles()
		c.useRuntime(sel.key.runtime)
		c.rt = panelHost(sel.key.runtime, c.stdout)
		release, held, err := lockPanelReopen(c.st.dir, sel.key.id)
		if err != nil {
			return c.fail("%v", err)
		}
		if !held {
			return c.fail("%s", L("另一处正在接回这个编组，未做任何操作。"))
		}
		defer release()
		t, err := c.st.load(sel.key.id)
		if err != nil {
			return c.fail("%v", err)
		}
		intent := newPanelReopenIntent(c.st.dir, sel.key.id)
		last, err := intent.pending()
		if err != nil {
			return c.fail("%v", err)
		}
		if last.adoptedBy(t) {
			if err := intent.clear(); err != nil {
				return c.fail("%v", err)
			}
			last = panelReopenMark{}
		}
		if !fresh {
			runErr, sigErr := c.underSignals(func() error {
				_, err := panelReopenAll(c, t.TeamID, "")
				return err
			})
			return firstErr(runErr, sigErr)
		}
		if !c.allClosed(t) {
			return c.fail("%s", L("并非全部 pane 都确证关闭，未恢复。"))
		}
		if !isDir(t.CWD) {
			return c.fail(L("工作目录不存在：%s（恢复该目录后重试）"), t.CWD)
		}
		if sel.key.runtime == "herdr" {
			return c.reopenInWorkspace(t, intent, last)
		}
		return c.reopenInSession(t, intent, last)
	})
	p.after(sel, L("已接回，但你已进入别的操作，未跳转。"), err)
}

// settleReopenMark：只有锚点已写入编组、或本次建的容器确认关掉后才清记录。
func (a *app) settleReopenMark(i panelReopenIntent) {
	if err := i.clear(); err != nil {
		a.warnf("%v", err)
	}
}

// adoptAll 接回全部成员，再从磁盘读回新锚点是否已记入；known 为 false 表示读不回，不能当作任何一种。
func (a *app) adoptAll(teamID string, mark panelReopenMark) (adopted, known bool, err error) {
	runErr, sigErr := a.underSignals(func() error {
		_, err := panelReopenAll(a, teamID, mark.pane)
		return err
	})
	t, loadErr := a.st.load(teamID)
	return loadErr == nil && mark.adoptedBy(t), loadErr == nil, firstErr(runErr, sigErr)
}

// reopenInSession 新建一个 Rex session 作锚点。失败时只关掉本次建出且仍空闲的那个。
func (a *app) reopenInSession(t *Team, intent panelReopenIntent, last panelReopenMark) error {
	rx, ok := a.rt.(rex.Runtime)
	if !ok {
		return a.fail("%s", L("读不到 Rex 的状态"))
	}
	labels, ok := rx.SessionLabels()
	if !ok {
		return a.fail("%s", L("读不到 Rex 的 session 列表，未恢复。"))
	}
	if last.label != "" {
		if labels[last.label] {
			return a.fail(L("上次接回没走完，session %s 还在；核对后关闭或改名它，再重试。"), last.label)
		}
		if err := intent.clear(); err != nil {
			return a.fail("%v", err)
		}
	}
	// Rex 会裁掉首尾空白；记下的名字要和列表里的一致。
	base := strings.TrimSpace(clean(filepath.Base(t.CWD)))
	label := base
	for i := 2; labels[label]; i++ {
		label = base + "-" + strconv.Itoa(i)
	}
	if err := intent.record(panelReopenMark{label: label}); err != nil {
		return a.fail("%v", err)
	}
	session, block, err := rx.NewSession(label, t.CWD)
	if err != nil {
		if session != "" {
			a.warnf(L("已建出 session %s，但认不出其中的 block，保留它。"), label)
		}
		return a.fail(L("新建 Rex session 失败：%v"), err)
	}
	mark := panelReopenMark{label: label, pane: block}
	if err := intent.record(mark); err != nil {
		a.warnf("%v", err)
	}
	idle := func() bool { state, _ := rx.Occupancy(block); return state == "idle" }
	for i := 0; i < 50 && !idle(); i++ {
		time.Sleep(a.poll / 5)
	}
	adopted, known, err := a.adoptAll(t.TeamID, mark)
	if err != nil {
		blocks, ok := rx.SessionBlocks(session)
		switch {
		case !known:
			a.warnf(L("读不回编组状态，不确定 %s 是否已记为锚点；保留它和接回记录。"), label)
		case adopted:
			a.settleReopenMark(intent)
			a.warnf(L("新 session %s 已记为编组锚点，保留。"), label)
		case ok && slices.Equal(blocks, []string{block}) && idle() && rx.KillSession(session) == nil:
			a.settleReopenMark(intent)
			a.outf(L("已关闭本次新建的 session %s。\n"), label)
		default:
			a.warnf(L("无法确认新建的 session %s 仍是空的，保留它；确认无用后手工关闭。"), label)
		}
		return err
	}
	a.settleAdopted(intent, label, adopted)
	return nil
}

// settleAdopted：接回命令成功后也只在读到锚点已落盘时清记录。
func (a *app) settleAdopted(i panelReopenIntent, name string, adopted bool) {
	if !adopted {
		a.warnf(L("读不回编组状态，不确定 %s 是否已记为锚点；保留它和接回记录。"), name)
		return
	}
	a.settleReopenMark(i)
}

// ---- 跳转 ----

// jumpPin 是按键时固定的跳转目标；切换前后都要和它一致。
type jumpPin struct {
	member   string
	instance int
	pane     string
	ident    Ident
}

func pinOf(t *Team, member string) *jumpPin {
	role := t.role(member)
	if role == nil || role.Identity == nil {
		return nil
	}
	return &jumpPin{member, role.Instance, string(role.Pane), *role.Identity}
}

// fastJump：上次读到目标成员仍在、身份一致且没有待处理事项时不等整组采集，直接核对目标就跳。
// 需要恢复、唤醒、接回或重绑的一律返回 false，走完整复核。
func (p *panel) fastJump(sel panelSel, seen string) bool {
	r := p.rows[sel.key]
	if sel.key.runtime != "rex" || r == nil || r.disk.team == nil || r.live == nil || r.live.view == nil || r.live.err != "" ||
		r.outdated || !p.visible(sel.key) || stale(seen, r.printFor("enter", sel)) {
		return false
	}
	t, key := r.disk.team, r.target(sel.member)
	m, pin := r.member(key), pinOf(t, key)
	if t.Pending != nil || t.RebindPending != nil || r.disk.rest[key] != nil || pin == nil || m == nil || m.gone() || m.Binding != "bound" {
		return false
	}
	p.chooseClient(panelSel{key: sel.key, member: key}, pin)
	return true
}

// pickTarget 决定切哪台设备：正在操作的那台（pane 的当前 owner），否则唯一已连接的应用。-1 表示要让用户选。
func pickTarget(owner string, apps []rex.Client) int {
	if i := slices.IndexFunc(apps, func(c rex.Client) bool { return c.ID == owner }); i >= 0 {
		return i
	}
	if len(apps) == 1 {
		return 0
	}
	return -1
}

func clientName(c rex.Client) string {
	if s := clean(c.Label); s != "" {
		return s
	}
	return c.ID
}

// paneOwner 返回正占用 pane 的客户端；读不到为空。
func paneOwner(rx rex.Runtime, pane string) string {
	if pane == "" {
		return ""
	}
	session, _, ok, _ := rx.Position(pane)
	if !ok {
		return ""
	}
	return rx.Owner(session, pane)
}

func connectedApps(all []rex.Client) []rex.Client {
	return slices.DeleteFunc(slices.Clone(all), func(c rex.Client) bool { return c.Kind != "app" || !c.Connected })
}

// chooseClient 找出正在操作面板的那台设备并切它；认不出且连着多台时让用户选，只对这次有效。
func (p *panel) chooseClient(sel panelSel, pin *jumpPin) {
	if r := p.rows[sel.key]; pin == nil && r != nil && r.disk.team != nil {
		pin = pinOf(r.disk.team, sel.member)
	}
	own := cmp.Or(p.own, os.Getenv("REX_BLOCK"))
	p.say("%s", L("正在跳转…"))
	p.background(func() panelMsg {
		rx, ok := panelHost("rex", io.Discard).(rex.Runtime)
		var all []rex.Client
		var owner string
		if ok {
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer p.a.recordPanic("owner")
				owner = paneOwner(rx, own)
			}()
			all, ok = rx.Clients()
			<-done
		}
		apps := connectedApps(all)
		return func(p *panel) {
			// 读失败和没法跳转的原因照常报告；只有要切换或弹选择框时才看用户是否已走开。
			switch i := pickTarget(owner, apps); {
			case !p.visible(sel.key):
				p.report(L("编组已不在当前画面里，未跳转。"))
			case !ok:
				p.reportFail("jump", L("读不到 Rex 的客户端列表，未跳转。"))
			case len(apps) == 0:
				p.reportFail("jump", L("没有已连接的 Rex 应用，未跳转。"))
			case p.preempted(L("你已进入别的操作，未跳转。")):
			case i >= 0:
				p.switchTo(sel, pin, apps[i])
			default:
				p.askClient(sel, pin, apps)
			}
		}
	})
}

func (p *panel) askClient(sel panelSel, pin *jumpPin, apps []rex.Client) {
	p.mode, p.clients, p.jump, p.pin = modeClient, apps[:min(len(apps), 9)], sel, pin
	p.say("%s", L("选择要切换的客户端（按数字，Esc 取消）："))
}

func (p *panel) pickClient(k string) {
	if k == "esc" || k == "q" {
		p.mode = modeList
		p.say("%s", L("已取消。"))
		return
	}
	if n, err := strconv.Atoi(k); err == nil && n >= 1 && n <= len(p.clients) {
		p.mode, p.notice = modeList, nil
		p.switchTo(p.jump, p.pin, p.clients[n-1])
	}
}

func (p *panel) switchTo(sel panelSel, pin *jumpPin, client rex.Client) {
	p.say("%s", L("正在跳转…"))
	p.background(func() panelMsg {
		jumped, note := p.jumpTo(sel, pin, client)
		return func(p *panel) {
			if p.undisturbed() {
				p.notice = nil
			}
			if note != "" {
				p.report(note)
			}
			if jumped {
				p.jumps++
				p.count("jumps")
				p.acknowledge(sel.key)
			}
			// 整组状态跳转后再补；没跳成也说明画面可能旧了。
			if r := p.rows[sel.key]; r != nil {
				r.wantFull("action")
				p.queue(sel.key)
			}
		}
	})
}

// switchRefused 认出对方应用没开 Remote Control 时的拒绝。
func switchRefused(err error) bool { return strings.Contains(err.Error(), "code=refused") }

// jumpTo 先切目标客户端到 session，再把焦点给目标 block。jumped 表示焦点已移过去，note 是需要告诉用户的事。
func (p *panel) jumpTo(sel panelSel, pin *jumpPin, client rex.Client) (jumped bool, note string) {
	c := p.child("rex", io.Discard)
	// 给用户的文字带宿主的原始报错；日志里的同一句按参数脱敏。
	no := func(format string, v ...any) (bool, string) {
		p.a.logFail("jump", format, v...)
		for i, x := range v {
			if err, ok := x.(error); ok {
				v[i] = clean(err.Error())
			}
		}
		return false, fmt.Sprintf(format, v...)
	}
	rx, ok := c.rt.(rex.Runtime)
	if !ok {
		return no("%s", L("读不到 Rex 的状态"))
	}
	// 切换前和移焦点前各读一次记录和宿主，都要与按键时固定的目标一致；一次核对内复用定位结果。
	verify := func() (rex.Runtime, bool) {
		once := rx.Memoized()
		t, err := c.st.load(sel.key.id)
		if err != nil || pin == nil || t.Pending != nil || t.RebindPending != nil {
			return once, false
		}
		now := pinOf(t, pin.member)
		if now == nil || *now != *pin || t.role(pin.member).Rest != nil {
			return once, false
		}
		c.rt = once
		label, _ := c.rebindRoleBinding(t.role(pin.member))
		return once, label == "bound"
	}
	once, ok := verify()
	if !ok {
		return no(L("目标 pane 已不属于 %s，未跳转。"), sel.member)
	}
	session, window, ok := once.Locate(pin.pane)
	if !ok || window == "" {
		return no(L("%s 的 block 不在任何窗口里，未跳转。"), sel.member)
	}
	if err := rx.SelectSession(client.ID, session, window); err != nil {
		if switchRefused(err) {
			return no("%s", L("这台电脑的 Rex 还不允许被切换：在它的 设置 → 通用 里打开 Remote Control，然后再按一次回车。只需设置一次。"))
		}
		return no(L("客户端切换失败：%v；焦点未动，也不重试（超时的请求之后仍可能执行）。"), err)
	}
	if _, ok := verify(); !ok {
		return no(L("目标 pane 已不属于 %s，未跳转。"), sel.member)
	}
	if err := rx.FocusBlock(session, pin.pane); err != nil {
		return no(L("已切到目标会话，但移动焦点失败：%v"), err)
	}
	// 只有本机本用户的 Mac 应用才能由这里带到前台。
	if client.Platform == "macos" && client.Transport == "unix" && client.UID == os.Getuid() {
		if err := panelActivate(client.PID); err != nil {
			p.a.logFail("jump", L("已跳转，但没能把 Rex 带到前台：%v（按 q 退出）"), err)
			return true, fmt.Sprintf(L("已跳转，但没能把 Rex 带到前台：%v（按 q 退出）"), err)
		}
	}
	return true, ""
}
