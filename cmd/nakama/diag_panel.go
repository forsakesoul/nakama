package main

// 长驻进程（面板）的记录入口：单条事件、goroutine 的 panic 记录和定时开销采样。

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

const costSampleEvery = 10 * time.Minute

// logEvent 立刻写一行；format 与 fail 同样只留固定文案和安全参数。
func (a *app) logEvent(event, format string, v ...any) {
	a.writeEvent(event, "", format, v)
}

// logFail 是 logEvent 的失败版：带 ERROR 前缀，上报时归到失败一类。
func (a *app) logFail(event, format string, v ...any) {
	a.writeEvent(event, "ERROR: ", format, v)
}

func (a *app) writeEvent(event, level, format string, v []any) {
	defer func() { _ = recover() }()
	now := time.Now()
	e := a.newEntry(now)
	e.Event = event
	// 带级别的事件即使没有文案也要留下 ERROR，上报时靠它认失败。
	if format != "" || level != "" {
		rec := a.diag
		if rec == nil {
			rec = &diagRec{}
		}
		rec.mu.Lock()
		e.Diags = []string{strings.TrimSpace(level + rec.render(format, v))}
		rec.mu.Unlock()
	}
	appendLog(a.st, e, now)
}

// logAction 记下面板里一次没做成的动作。c 是只为这次动作建的 app，诊断不会跨动作积累。
func (a *app) logAction(c *app, event, team string, err error) {
	defer func() { _ = recover() }()
	c.diag.mu.Lock()
	diags := slices.Clone(c.diag.diags)
	c.diag.mu.Unlock()
	// errExit 且没有任何诊断是用户取消。
	if err == nil || err == errExit && len(diags) == 0 {
		return
	}
	if err != errExit && len(diags) == 0 {
		diags = []string{"ERROR: " + cleanError(err)}
	}
	if teamIDRe.MatchString(team) {
		diags = append(diags, "team="+team)
	}
	now := time.Now()
	e := c.newEntry(now)
	e.Event, e.Diags = event, diags
	appendLog(a.st, e, now)
}

// logRebind 记一组的接回结果；result 是固定的几个词。
func (a *app) logRebind(team, result string) {
	defer func() { _ = recover() }()
	if !teamIDRe.MatchString(team) {
		team = "?"
	}
	now := time.Now()
	e := a.newEntry(now)
	e.Event, e.Diags = "rebind_result", []string{"team=" + team + " result=" + result}
	appendLog(a.st, e, now)
}

// recordPanic 供 goroutine 直接 defer：记下调用栈后原样抛出。
func (a *app) recordPanic(where string) {
	if v := recover(); v != nil {
		a.logPanic(where)
		panic(v)
	}
}

// logPanic 供已有 recover 的地方记录；只能在 recover 所在的 defer 里调用，栈才还在。
func (a *app) logPanic(where string) {
	defer func() { _ = recover() }()
	now := time.Now()
	e := a.newEntry(now)
	e.Event, e.Diags, e.Stack = "panic", []string{where}, stackFrames()
	appendLog(a.st, e, now)
}

// costSampler 由调用方在已有节拍上反复触发，到点才在后台记一次。
type costSampler struct {
	at          time.Time
	self, child time.Duration
	calls       int64
	busy        atomic.Bool
}

var residentKB = func() (int64, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	return n, err == nil
}

// cpuTime 是本进程与已回收子进程的 CPU 时间。
func cpuTime(who int) time.Duration {
	var r syscall.Rusage
	if syscall.Getrusage(who, &r) != nil {
		return 0
	}
	return time.Duration(r.Utime.Nano() + r.Stime.Nano())
}

func hostCalls() int64 { return rex.Calls() + herdr.Calls() }

// tick 第一次只记起点。
func (s *costSampler) tick(a *app, now time.Time, stats func() string) {
	if !s.at.IsZero() && now.Sub(s.at) < costSampleEvery || !s.busy.CompareAndSwap(false, true) {
		return
	}
	first, since := s.at.IsZero(), now.Sub(s.at)
	self, child, calls := cpuTime(syscall.RUSAGE_SELF), cpuTime(syscall.RUSAGE_CHILDREN), hostCalls()
	dSelf, dChild, dCalls := self-s.self, child-s.child, calls-s.calls
	s.at, s.self, s.child, s.calls = now, self, child, calls
	if first {
		s.busy.Store(false)
		return
	}
	why := stats()
	go func() {
		defer s.busy.Store(false)
		defer a.recordPanic("cost")
		rss := "?"
		if kb, ok := residentKB(); ok {
			rss = strconv.FormatInt(kb, 10)
		}
		a.logCost(since, dSelf, dChild, dCalls, rss, why)
	}()
}

// logCost 的字段都是数字，直接拼，不经脱参。
func (a *app) logCost(since, self, child time.Duration, calls int64, rssKB, stats string) {
	now := time.Now()
	e := a.newEntry(now)
	e.Event = "cost"
	e.Diags = []string{"window_s=" + strconv.Itoa(int(since.Seconds())) + " self_cpu_ms=" + strconv.FormatInt(self.Milliseconds(), 10) +
		" child_cpu_ms=" + strconv.FormatInt(child.Milliseconds(), 10) + " rss_kb=" + rssKB + " host_calls=" + strconv.FormatInt(calls, 10), stats}
	appendLog(a.st, e, now)
}
