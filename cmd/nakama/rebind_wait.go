package main

// 两处同时接回：一处还在等 y/N 时另一处可能已经做完。

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var (
	rebindPoll     = 2 * time.Second  // 等确认时多久看一次编组记录
	rebindLockWait = 90 * time.Second // 等另一次接回放锁的上限
	inputReady     = stdinReady       // 测试可替换
	// rebindOwnerGrace：别人刚建出锁目录、还没写 owner 的这段时间里再看几眼。
	rebindOwnerGrace = time.Second
)

// settledText 是清单过时、或轮到自己时发现已经不用做的同一句话。
func settledText() string { return L("已经接回，不用再选") }

// watchRebind 返回一个只读本地编组记录的检查：列出清单之后，别处是否已经把它接回来了。
// listed、res 是列清单时的记录与观测。已有计划按 OpID 和计划目标认；一般清单核对 pane、会话和观测到的
// terminal。别的变化只提示一次。
func (a *app) watchRebind(listed *Team, res rebindResult) func() bool {
	base, shown := len(listed.Rebinds), false
	before, _ := json.Marshal(listed)
	type target struct{ pane, session, terminal string }
	want := map[string]target{}
	plan := listed.RebindPending
	if plan == nil {
		for _, s := range res.steps {
			want[s.Role] = target{s.Pane, s.New.Session, s.New.TerminalID}
		}
		for _, r := range res.resumes {
			p, _ := a.rt.Pane(r.Pane) // 读不到 terminal 就认不了这个成员
			want[r.Role] = target{r.Pane, r.Session, p.TerminalID}
		}
	}
	id := listed.TeamID
	settled := func(cur *Team) bool {
		if cur.Pending != nil || cur.RebindPending != nil {
			return false
		}
		got, ops := map[string]Ident{}, map[string]bool{}
		for _, rec := range cur.Rebinds[min(base, len(cur.Rebinds)):] {
			if rec.Result != "committed" {
				continue
			}
			ops[rec.OpID] = true
			for _, s := range rec.Steps {
				got[s.Role] = s.New
			}
		}
		current := func(role, pane string, next Ident) bool {
			r := cur.role(role)
			return r != nil && string(r.Pane) == pane && r.Identity != nil && sameIdent(*r.Identity, next)
		}
		if plan != nil {
			return ops[plan.OpID] && (plan.AnchorNew == "" || cur.Anchor.TerminalID == plan.AnchorNew) &&
				!slices.ContainsFunc(plan.Steps, func(s RebindStep) bool { return !current(s.Role, s.Pane, s.New) })
		}
		if len(ops) == 0 || len(want) == 0 && res.anchorConfirm == "" || res.anchorConfirm != "" && cur.Anchor.TerminalID != res.anchorConfirm {
			return false
		}
		for role, w := range want {
			next, ok := got[role]
			if !ok || w.terminal == "" || next.TerminalID != w.terminal || next.Session != w.session || !current(role, w.pane, next) {
				return false
			}
		}
		return true
	}
	return func() bool {
		cur, err := a.st.load(id)
		if err != nil {
			return false
		}
		done := settled(cur)
		if now, _ := json.Marshal(cur); !done && !shown && !bytes.Equal(before, now) {
			shown = true
			a.outf("\n%s", L("编组记录有变化；按 y 会重新核对。\n"))
		}
		return done
	}
}

// confirmUnless 同 confirm；等输入期间 settled 返回 true 就改为“按回车返回”，之后读到的那一行只当返回。
// 不自己退出，也不逐字节读：没敲回车的字符仍由这一行收走，不会漏给 shell。
func (a *app) confirmUnless(prompt string, settled func() bool) (yes, done bool, err error) {
	if !stdinIsTTY() {
		yes, err = a.confirm(prompt)
		return yes, false, err
	}
	a.outf("%s", prompt)
	next := time.Now().Add(rebindPoll)
	for {
		stale := false
		for !stale && a.in.Buffered() == 0 && !a.stop.Load() && !inputReady(100*time.Millisecond) {
			if time.Now().Before(next) {
				continue
			}
			// 读记录期间已经敲了回车的，照常处理那一行，由锁内复核兜底。
			if settled() && !inputReady(0) {
				stale = true
				a.outf("\n%s", L("已经接回，不用再选；按回车返回"))
			}
			next = time.Now().Add(rebindPoll)
		}
		ans, err := a.readLine()
		// 停止信号先于“已经接回”：Ctrl-C 不能被当成返回，之后还去派补投。
		if a.stop.Load() || errors.Is(err, errExit) {
			return false, false, errExit
		}
		if stale {
			if panelReturn {
				panelWaited = true // 刚等过回车，面板不再等一次
			}
			a.outf("\n")
			return false, true, nil
		}
		if err != nil {
			return false, false, err
		}
		switch strings.ToLower(ans) {
		case "y", "yes":
			return true, false, nil
		case "", "n", "no":
			return false, false, nil
		}
		a.outf("%s", L("请输入 y 或 n [y/N] "))
	}
}

// rebindHolder 看锁目录的 owner：live 是另一个活着的 rebind 持有；unowned 是 owner 还没写出来（或锁刚放掉）。
// 遗留锁和别的操作持有的锁两个都是否。
func rebindHolder(dir string) (live, unowned bool) {
	b, err := os.ReadFile(filepath.Join(dir, "owner"))
	f := strings.Fields(string(b))
	if err != nil || !strings.HasSuffix(string(b), "\n") || len(f) != 2 {
		return false, true
	}
	pid, err := strconv.Atoi(f[0])
	return err == nil && pid > 0 && f[1] == "rebind" && syscall.Kill(pid, 0) == nil, false
}

// lockRebind 取 rebind 用的锁：另一处正在接回时等它做完，调用方随后重新读记录、重新观测。
// 等不等看取锁结果；遗留锁不接管。
func (a *app) lockRebind(key string) error {
	deadline := time.Now().Add(rebindLockWait)
	var unownedSince time.Time
	for said := false; ; {
		dir, err := a.mkdirLock(key, "rebind")
		if err == nil {
			return nil
		}
		if !errors.Is(err, fs.ErrExist) {
			break
		}
		live, unowned := rebindHolder(dir)
		switch {
		case !unowned:
			unownedSince = time.Time{}
		case unownedSince.IsZero():
			unownedSince = time.Now()
		}
		if !live && (!unowned || time.Since(unownedSince) > rebindOwnerGrace) || time.Now().After(deadline) {
			break
		}
		if live && !said {
			said = true
			a.outf("%s", L("另一处正在接回这一组，等它做完…\n"))
		}
		if a.interrupted() {
			return errExit
		}
		waitSleep(50 * time.Millisecond)
	}
	return a.lock(key, "rebind")
}
