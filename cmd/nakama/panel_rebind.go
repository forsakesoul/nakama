package main

// 面板里重绑一个 Rex 编组：扫描、清单与执行复用 rebind --all，只处理选中的那组。

import (
	"fmt"
	"slices"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

func rebindable(binding string) bool { return binding == "candidate" || binding == "resumable" }

// awaitsRebind 决定 r 是否走重绑。有收起的成员时保持唤醒。
func (p *panel) awaitsRebind(sel panelSel) bool {
	r := p.rows[sel.key]
	if sel.key.runtime != "rex" || r.disk.team == nil || len(r.disk.rest) > 0 {
		return false
	}
	t := r.disk.team
	if t.RebindPending != nil || t.Pending != nil && t.Pending.Step == "rex_resume" {
		return true
	}
	if r.live == nil || r.live.view == nil || r.live.err != "" {
		return false
	}
	v := r.live.view
	return v.Anchor.Binding == "candidate" && !r.allGone() ||
		slices.ContainsFunc(v.Members, func(m memberView) bool { return !m.gone() && rebindable(m.Binding) })
}

// rebind 在面板内重绑选中的编组；jump 表示由回车触发，成功后接着跳转。
func (p *panel) rebind(sel panelSel, jump bool) {
	flush := func() {
		if p.term != nil {
			p.term.flush()
		}
	}
	var result, note, cli string
	var child *app
	p.external("rebind", sel.key, func(c *app) error {
		child = c
		result, note = c.panelRebind(sel.key.id, flush)
		cli = c.teamCLI(sel.key.id)
		if c.stop.Load() && result != "cancelled" && result != "unknown" {
			result = "interrupted"
		}
		if result != "done" {
			return errExit
		}
		return nil
	})
	// “按回车返回”期间按下的 Ctrl-C 同样取消后面的跳转。
	if result == "done" && child.stop.Load() {
		result = "interrupted"
	}
	p.a.logRebind(sel.key.id, result)
	switch result {
	case "done":
		if jump && !p.quit {
			p.after(sel, L("已重绑，但你已进入别的操作，未跳转。"), nil)
			return
		}
		p.say("%s", L("已重绑。"))
	case "cancelled":
		p.say("%s", L("已取消，未重绑。"))
	case "none":
		p.say("%s", L("没有需要接回的成员。"))
	case "manual":
		p.say(L("需要单组处理：%s；运行 %s rebind --team %s --preflight"), note, cli, sel.key.id)
	case "skipped":
		if note == L("列出之后状态有变化；重新运行 rebind --all 查看") {
			note = L("列出之后状态有变化；再按一次查看")
		}
		if note == settledText() {
			p.say("%s", note)
		} else {
			p.say(L("状态已变化，未重绑：%s"), note)
		}
	case "unknown":
		p.say(L("重绑结果未确认，不会自动重发；到对应 block 核对后运行 %s rebind --team %s。"), cli, sel.key.id)
		if note != "" {
			p.notice = append(p.notice, note)
		}
	case "interrupted":
		p.say(L("重绑时收到中断，未跳转；运行 %s status --team %s 核对。"), cli, sel.key.id)
	default:
		if note != "" {
			p.say(L("重绑未完成：%s"), note)
		} else {
			p.say("%s", L("重绑未完成；原因见刚才的输出。"))
		}
	}
}

// rejoinable 报告这一行在重启后是否等着接回，只看面板已有的实时状态，不另外查询宿主。
// 只有上次结果、读取失败、整组收起或全部已关闭的不算；锚点只是换了目录的看不出来，仍会出现在接回清单里。
func (r *panelRow) rejoinable() bool {
	t := r.disk.team
	if r.key.runtime != "rex" || t == nil || r.live == nil || r.live.view == nil || r.live.err != "" || r.allGone() || r.allRested() {
		return false
	}
	if t.RebindPending != nil || t.Pending != nil && t.Pending.Step == "rex_resume" {
		return true
	}
	v := r.live.view
	return v.Anchor.Binding == "candidate" && t.anchorRebindable(false) ||
		slices.ContainsFunc(v.Members, func(m memberView) bool { return r.disk.rest[m.Key] == nil && !m.gone() && rebindable(m.Binding) })
}

func (p *panel) waiting() (n int) {
	for _, r := range p.rows {
		if r.rejoinable() {
			n++
		}
	}
	return n
}

// rebindAll 让出终端做一次接回：扫描、清单、询问与执行都是 rebind --all 那一份。
func (p *panel) rebindAll() {
	if p.busy || !p.hasRex() {
		return
	}
	p.external("rebind_all", panelKey{runtime: "rex"}, func(c *app) error {
		cfg, err := loadConfig()
		if err != nil {
			return c.fail("%v", err)
		}
		c.piProvider, c.ccEnvFile, c.ccEnvFiles = cfg.piProvider(), cfg.ccEnvFile(), cfg.ccEnvFiles()
		c.useRuntime("rex")
		c.rt = panelHost("rex", c.stdout)
		return c.rebindAllOn(rebindOpts{all: true, confirm: map[string]string{}, onResult: p.a.logRebind, beforeAsk: func() {
			if p.term != nil {
				p.term.flush()
			}
		}})
	})
}

// panelRebind 返回 batchRun 的结果，另有 none、manual、cancelled。等确认时不持锁。
func (a *app) panelRebind(id string, flush func()) (result, note string) {
	fail := func(format string, v ...any) (string, string) {
		note := fmt.Sprintf(format, v...)
		a.errf(format, v...)
		return "failed", note
	}
	cfg, err := loadConfig()
	if err != nil {
		return fail("%v", err)
	}
	a.piProvider, a.ccEnvFile, a.ccEnvFiles = cfg.piProvider(), cfg.ccEnvFile(), cfg.ccEnvFiles()
	a.useRuntime("rex")
	a.rt = panelHost("rex", a.stdout)
	host, ok := a.rt.(rex.Runtime)
	if ok {
		_, _, ok = host.Instance()
	}
	if !ok {
		return fail("%s", L("无法连接当前的 Rex server。"))
	}
	teams, broken, err := a.rexTeams()
	if err != nil {
		return fail("%v", err)
	}
	if err := broken[id]; err != nil {
		return fail("%v", err)
	}
	i := slices.IndexFunc(teams, func(t *Team) bool { return t.TeamID == id })
	if i < 0 {
		return fail("%s", L("编组记录已不可读"))
	}
	// 归属冲突要对照全部编组，扫描与执行只针对这一组。
	tracked, listFailed := host.TrackListing()
	a.rt = tracked.ReadOnlySnapshot()
	b, need := a.batchScan(teams[i], teamPanes(teams))
	a.rt = host
	switch {
	case listFailed():
		return fail("%s", L("列举 Rex 的 session 或 block 失败"))
	case !need:
		a.redispatchQueued(id)
		return "none", ""
	case b.reason != "":
		a.outf(L("  原因：%s\n  单组处理：%s rebind --team %s --preflight\n"), b.reason, a.teamCLI(id), id)
		return "manual", b.reason
	}
	a.outBatchTeam(b)
	flush()
	yes, settled, err := a.confirmUnless(L("按以上清单重绑？[y/N] "), a.watchRebind(b.team, b.res))
	if settled {
		a.outf("%s\n", settledText())
		a.redispatchQueued(id)
		return "skipped", settledText()
	}
	if err != nil || !yes || a.stop.Load() {
		return "cancelled", ""
	}
	return a.batchRun(b)
}
