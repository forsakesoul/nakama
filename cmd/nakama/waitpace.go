package main

// Rex 上等待收件人时的问询节奏与单项探测。Herdr、Orca 的等待不变。

import (
	"strings"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

var (
	waitNow   = time.Now
	waitSleep = sleepFor
)

const (
	// 前台最多每个轮询间隔问一次，后台补投放慢到五倍。
	backgroundPace = 5
	// 草稿、对话框、codex_active 期间的单项探测间隔。
	probeEvery = 15
	// 自动派出的补投等过 slowAfter 后放慢到 slowProbes 个轮询间隔问一次；空下来到送出仍在 30 秒内。
	slowAfter  = 30 * time.Minute
	slowProbes = 20
	// 收件人忙完后至少留这么久做核对和提交。
	afterBusy = time.Minute
	// 单次等待的上限；每过这么久问一次消息是否还该投（取消、替代、失效或成员移除）。
	rexWaitChunk = 5 * time.Minute
)

func (a *app) pace(slow bool) *rex.Pace {
	p := &rex.Pace{Max: a.poll, Now: waitNow, Sleep: waitSleep}
	if slow {
		p.Max *= backgroundPace
	}
	return p
}

// waitTurnEnd 在投递前等进行中的一轮结束。wake 见 rex.Runtime.Wake。
func (a *app) waitTurnEnd(r *Role, d time.Duration, wake ...func() bool) {
	if rx, ok := a.rt.(rex.Runtime); ok {
		rx.Pace = a.pace(false)
		if len(wake) > 0 {
			rx.Wake = wake[0]
		}
		rx.Wait(a.addr(r), d, "idle", "done", "blocked")
		return
	}
	a.rt.Wait(a.addr(r), d)
}

// probeBlocked 只问挡住投递的那一项。recheck 表示值得再做一次完整核对，读不到也交给完整核对去说明原因；
// read 单独报告这次读没读到：完整核对之前就到期时，超时要靠它区分。
func (a *app) probeBlocked(reason string, o runtime.Agent, id Ident) (recheck, read bool) {
	if reason == "codex_active" {
		v := a.nativeInputVeto(o, id)
		return v != reason, !strings.HasSuffix(v, "_unreadable")
	}
	screen, ok := a.rt.Screen(id.PaneID, true)
	switch {
	case !ok:
		return true, false
	case reason == "awaiting_user":
		return !awaitingUser(id.Kind, screen), true
	}
	return awaitingUser(id.Kind, screen) || emptyComposer(id.Kind, screen), true
}
