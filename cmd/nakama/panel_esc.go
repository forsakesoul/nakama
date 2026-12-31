package main

// 连按两下 Esc 退出。终端没有松键事件，按住不放只能从连发的节奏认出来：
// 第二下之后再静默一小段才退出，这期间又来一个 Esc 就是按住，整串忽略。

import "time"

const (
	panelEscWindow = 1500 * time.Millisecond // 第一下之后多久内的第二下算数
	panelEscMerge  = 60 * time.Millisecond   // 比这还密的两下算一次
	panelEscSettle = 200 * time.Millisecond  // 第二下之后的静默期；连发间隔比它长的系统设置认不出按住
)

type panelEsc struct {
	last  time.Time // 上一个 Esc
	first time.Time // 已提示“再按一次”的那一下
	quit  time.Time // 静默到这时就退出
	held  bool      // 认出按住，忽略到松手
}

func escPrompt() string { return L("再按一次 Esc 关闭面板") }

// esc 处理一个 Esc；cancel 取消当前能取消的一层并报告有没有取消。
func (p *panel) esc(cancel func() bool) {
	now, e := panelNow(), &p.escape
	gap := now.Sub(e.last)
	e.last = now
	if e.held {
		if gap < panelEscSettle {
			return
		}
		e.held = false
	}
	if !e.quit.IsZero() {
		p.disarmEsc()
		e.held = true
		return
	}
	if gap < panelEscMerge {
		return
	}
	armed := !e.first.IsZero() && now.Sub(e.first) < panelEscWindow && p.escPrompted()
	if !armed && cancel() {
		p.disarmEsc()
		return
	}
	if armed {
		e.quit = now.Add(panelEscSettle)
		return
	}
	// 动作执行中不适用。
	if p.busy {
		return
	}
	e.first = now
	p.say("%s", escPrompt())
}

func (p *panel) escPrompted() bool { return len(p.notice) == 1 && p.notice[0] == escPrompt() }

func (p *panel) disarmEsc() {
	p.escape.first, p.escape.quit = time.Time{}, time.Time{}
	if p.escPrompted() {
		p.notice, p.dirty = nil, true
	}
}

// escDeadline 是下一次要处理超时的时刻；零值表示没有。
func (p *panel) escDeadline() time.Time {
	switch e := p.escape; {
	case !e.quit.IsZero():
		return e.quit
	case !e.first.IsZero():
		return e.first.Add(panelEscWindow)
	}
	return time.Time{}
}

func (p *panel) expireEsc() {
	at := p.escDeadline()
	if at.IsZero() || panelNow().Before(at) {
		return
	}
	if !p.escape.quit.IsZero() {
		p.quit = true
		return
	}
	p.disarmEsc()
}
