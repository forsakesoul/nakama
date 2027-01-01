package main

// 自动收起只由常驻面板发起：记下各成员从何时起空闲，每分钟在后台查一次。

import (
	"fmt"
	"io"
	"strings"
	"time"
)

const panelAutoEvery = time.Minute

// 面板退出时最多等后台这么久（终端这时已经恢复）；剩下的由 reconcileStopping 收场。
var panelAutoStopWait = 10 * time.Second

type panelAutoRest struct {
	at       time.Time
	busy     bool
	prompt   bool      // 有提示要问
	full     bool      // 最近一次渲染是否完整画出了提示
	shownAt  time.Time // 完整提示从何时起写在终端上；零值时 z、x 不生效
	cancel   *app      // 进行中的检查用的 app，置 stop 即取消
	done     chan struct{}
	failed   map[string]time.Time // 后台检查进行中时归它所有
	reminded map[string]bool      // 本次打开面板已经提醒过的成员
	logged   string               // 上次记过日志的设置错误
}

// noteIdle：起点是面板第一次看到成员 idle 或 done 的时间，状态换了就清掉。
// 结果作废、还没读回来的不算换了状态。
func (p *panel) noteIdle() {
	if p.dir == "" {
		return
	}
	now := panelNow()
	for k, r := range p.rows {
		if k.runtime != "rex" || r.live == nil {
			continue
		}
		if r.live.view == nil || r.live.err != "" {
			r.idle = nil
			continue
		}
		next := map[string]time.Time{}
		for _, m := range r.live.view.Members {
			if m.Status != "idle" && m.Status != "done" {
				continue
			}
			if at, ok := r.idle[m.Key]; ok {
				next[m.Key] = at
			} else {
				next[m.Key] = now
			}
		}
		r.idle = next
	}
}

// autoRest 不占 busy：检查和收起期间按键与绘制照常。
func (p *panel) autoRest(now time.Time) {
	x := &p.autorest
	if p.dir == "" || !hostingSupported || x.busy || now.Sub(x.at) < panelAutoEvery {
		return
	}
	var idle []idleMember
	for k, r := range p.rows {
		for member, since := range r.idle {
			idle = append(idle, idleMember{k.id, member, since})
		}
	}
	if len(idle) == 0 {
		return
	}
	x.at, x.busy = now, true
	c := p.child("rex", io.Discard)
	c.autoFailed = x.failed
	done := make(chan struct{})
	x.cancel, x.done = c, done
	go func() {
		defer p.a.recordPanic("rest-auto")
		var out autoRestResult
		defer func() {
			close(done)
			p.results <- func(p *panel) {
				p.autorest.failed = c.autoFailed
				p.autoRested(out)
			}
		}()
		out = c.autoRestCheck(idle, now)
	}()
}

// cancelAutoRest 取消进行中的检查：还没发出的收起信号不再发。不做可能阻塞的事。
func (p *panel) cancelAutoRest() {
	if x := &p.autorest; x.busy && x.cancel != nil {
		x.cancel.stop.Store(true)
	}
}

// waitAutoRest 等取消掉的检查收尾。
func (p *panel) waitAutoRest() {
	x := &p.autorest
	if !x.busy || x.done == nil {
		return
	}
	select {
	case <-x.done:
	case <-time.After(panelAutoStopWait):
	}
}

func (p *panel) autoRested(out autoRestResult) {
	x := &p.autorest
	x.busy = false
	switch {
	case out.Prompt && !x.prompt:
		x.prompt = true
	case !out.Prompt && x.prompt:
		// 别处用命令做过选择就撤掉；只是暂时没有够久的成员时留着。
		if s, err := p.a.readRestAuto(); err != nil || s.Asked || s.Enabled {
			x.prompt = false
		}
	}
	switch m := out.Tried; {
	case m != nil && out.Err != nil:
		p.a.logFail("rest-auto", "%s/%s: %v", m.Team, m.Member, out.Err)
	case m != nil:
		k := panelKey{"rex", m.Team}
		if r := p.rows[k]; r != nil {
			r.wantFull("action")
			p.queue(k)
		}
	case out.Err != nil && out.Err.Error() != x.logged:
		x.logged = out.Err.Error()
		p.a.logFail("rest-auto", "%v", out.Err)
	}
	p.remind(out.Reminders)
}

// remind 不盖掉还在画面上的话，留到下一分钟。
func (p *panel) remind(members []idleMember) {
	if len(p.notice) > 0 || p.mode != modeList {
		return
	}
	x := &p.autorest
	var names []string
	for _, m := range members {
		key := m.Team + "/" + m.Member
		r := p.rows[panelKey{"rex", m.Team}]
		if r == nil || x.reminded[key] {
			continue
		}
		if x.reminded == nil {
			x.reminded = map[string]bool{}
		}
		x.reminded[key] = true
		names = append(names, fmt.Sprintf("%s %s", r.disk.project, m.Member))
	}
	if len(names) > 0 {
		p.say(L("%s 空闲很久了，但不是父进程启动的：手动收起再唤醒一次后支持自动收起。"), strings.Join(names, L("、")))
	}
}

func autoPromptLines(w int) []string {
	return append(wrapText(L("成员空闲久了可以自动收起，现在关着。按 z 打开，按 x 不再提示。"), w),
		wrapText(L("代价：打开后由 Nakama 启动的成员，重启 Rex 后不会自动拉起，要按 R 接回。"), w)...)
}

// promptWritten 在一帧写成功后调用：没画全就解除，重新画全后重新计时。
func (p *panel) promptWritten() {
	switch x := &p.autorest; {
	case !x.full:
		x.shownAt = time.Time{}
	case x.shownAt.IsZero():
		x.shownAt = panelNow()
	}
}

func (p *panel) answerAuto(enable bool) {
	// 没看到代价不能打开。
	if at := p.autorest.shownAt; at.IsZero() || panelNow().Sub(at) < panelSettle || p.allRounds {
		return
	}
	if p.busy {
		p.say("%s", L("上一个动作还没结束；稍后再按一次。"))
		return
	}
	c := p.child("rex", io.Discard)
	p.background(func() panelMsg {
		err := c.answerRestAutoPrompt(enable)
		on := c.restAutoSettings().Enabled
		return func(p *panel) {
			if err != nil {
				p.sayFail("rest-auto", L("没记下自动收起的选择：%v"), err)
				return
			}
			p.autorest.prompt, p.autoRestOn = false, on
			if on {
				p.say("%s", L("自动收起已打开；要关闭运行 nakama rest auto off。"))
			} else {
				p.say("%s", L("自动收起关着；要打开运行 nakama rest auto on。"))
			}
		}
	})
}
