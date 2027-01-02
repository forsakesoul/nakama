package main

// 两处同时接回：一处还在等 y/N 时另一处可能已经做完。

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var (
	rebindPoll     = 2 * time.Second  // 等确认时多久看一次编组记录
	rebindLockWait = 90 * time.Second // 等另一次接回放锁的上限
	inputReady     = stdinReady       // 测试可替换
)

// settledText 是清单过时、或轮到自己时发现已经不用做的同一句话。
func settledText() string { return L("已经接回，不用再选") }

// watchRebind 返回一个只读本地编组记录的检查：列出清单之后，别处是否已经把它接回来了。
// listed、res 是列清单时的记录与观测。别的变化只提示一次。
func (a *app) watchRebind(listed *Team, res rebindResult) func() bool {
	base, shown := len(listed.Rebinds), false
	before, _ := json.Marshal(listed)
	// 成员键 → 清单上观测到的新 terminal；待接回的成员还没有，留空。
	want := map[string]string{}
	for _, s := range res.steps {
		want[s.Role] = s.New.TerminalID
	}
	for _, r := range res.resumes {
		want[r.Role] = ""
	}
	id := listed.TeamID
	return func() bool {
		cur, err := a.st.load(id)
		if err != nil {
			return false
		}
		got := map[string]Ident{}
		committed := false
		for _, rec := range cur.Rebinds[min(base, len(cur.Rebinds)):] {
			if rec.Result != "committed" {
				continue
			}
			committed = true
			for _, s := range rec.Steps {
				got[s.Role] = s.New
			}
		}
		done := committed && cur.Pending == nil && cur.RebindPending == nil &&
			(res.anchorConfirm == "" || cur.Anchor.TerminalID == res.anchorConfirm)
		for role, terminal := range want {
			r := cur.role(role)
			next, ok := got[role]
			done = done && ok && r != nil && r.Identity != nil && *r.Identity == next && (terminal == "" || next.TerminalID == terminal)
		}
		if now, _ := json.Marshal(cur); !done && !shown && !bytes.Equal(before, now) {
			shown = true
			a.outf("\n%s", L("编组记录有变化；按 y 会重新核对。\n"))
		}
		return done
	}
}

// confirmUnless 同 confirm；等输入期间 settled 返回 true 就提前结束，这时一个字节也没读走。
func (a *app) confirmUnless(prompt string, settled func() bool) (yes, done bool, err error) {
	if !stdinIsTTY() {
		yes, err = a.confirm(prompt)
		return yes, false, err
	}
	a.outf("%s", prompt)
	for next := time.Now().Add(rebindPoll); a.in.Buffered() == 0 && !a.stop.Load() && !inputReady(100*time.Millisecond); {
		if time.Now().Before(next) {
			continue
		}
		if settled() {
			a.outf("\n")
			return false, true, nil
		}
		next = time.Now().Add(rebindPoll)
	}
	// 输入已经到了（或要停了）：余下的重问与普通确认一样。
	yes, err = a.confirm("")
	return yes, false, err
}

// rebindHolder 报告锁目录是否被另一个活着的 rebind 进程持有；遗留锁和别的操作持有的锁都不等。
func rebindHolder(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, "owner"))
	if err != nil {
		return false
	}
	f := strings.Fields(string(b))
	if len(f) != 2 || f[1] != "rebind" {
		return false
	}
	pid, err := strconv.Atoi(f[0])
	return err == nil && pid > 0 && syscall.Kill(pid, 0) == nil
}

// lockRebind 取 rebind 用的锁：另一处正在接回时等它做完，调用方随后重新读记录、重新观测。
func (a *app) lockRebind(key string) error {
	dir := filepath.Join(a.st.locksDir(), safeName(key)+".lock")
	deadline := time.Now().Add(rebindLockWait)
	for said := false; rebindHolder(dir) && time.Now().Before(deadline) && !a.interrupted(); {
		if !said {
			said = true
			a.outf("%s", L("另一处正在接回这一组，等它做完…\n"))
		}
		a.pause(min(200*time.Millisecond, time.Until(deadline)))
	}
	return a.lock(key, "rebind")
}
