package main

// 系统通知：Nakama 没有常驻进程，只在命令运行到需要用户审批的时刻尽力发一条。
// 内容只有编组、成员、请求号和原因；发送失败或超时不影响退出码、投递结果与台账。

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

var notifyTimeout = 3 * time.Second

// notification 的 pane 是 Rex 编组里相关成员的 pane，用来判断用户是否正看着；为空时一律发。
type notification struct{ title, body, pane string }

// notifyArgv 返回发通知的命令。osascript 的标题与正文只经 argv 传入，不拼进脚本；当前平台无法发送时返回 nil。
func notifyArgv(herdrTeam bool, goos, title, body string) []string {
	switch {
	case herdrTeam:
		return []string{herdr.Bin(), "notification", "show", title, "--body", body, "--sound", "request"}
	case goos == "darwin":
		return []string{"osascript", "-e", "on run argv", "-e", "display notification (item 2 of argv) with title (item 1 of argv)", "-e", "end run", title, body}
	}
	return nil
}

func (a *app) systemNotify(title, body string) {
	argv := notifyArgv(a.named(), runtime.GOOS, title, body)
	if argv == nil {
		return
	}
	runNotifier(argv)
}

func runNotifier(argv []string) {
	ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
	defer cancel()
	c := exec.CommandContext(ctx, argv[0], argv[1:]...)
	c.WaitDelay = time.Second // 通知程序拉起的子进程不能拖住本命令
	_ = c.Run()
}

func notifyEnabled() bool {
	cfg, err := loadConfig()
	return err != nil || asMap(cfg.root["default_profile"])["notify"] != false
}

func notificationFor(t *Team, member, req, reason string) notification {
	pane := ""
	if r := t.role(member); r != nil && t.Runtime == "rex" {
		pane = string(r.Pane)
	}
	parts := []string{member}
	if req != "" {
		parts = append(parts, req)
	}
	return notification{title: "Nakama " + t.TeamID, body: strings.Join(append(parts, reason), " · "), pane: pane}
}

// notifyNow 立即发送：只用于锁外的等待过程。同一批只查一次用户在看哪里。
func (a *app) notifyNow(notes ...notification) {
	if a.notify == nil || !notifyEnabled() {
		return
	}
	panes := make([]string, len(notes))
	for i, n := range notes {
		panes[i] = n.pane
	}
	seen := a.viewed(panes)
	for _, n := range notes {
		if !seen[n.pane] {
			a.notify(n.title, n.body)
		}
	}
}

// notifyLater 排队到命令结束、所有锁释放后发送。
func (a *app) notifyLater(n notification) {
	if a.notify != nil {
		a.notes = append(a.notes, n)
	}
}

func (a *app) flushNotes() {
	if len(a.notes) == 0 {
		return
	}
	a.unlockAll()
	a.notifyNow(a.notes...)
	a.notes = nil
}

func reasonAwaitingUser() string { return L("成员正在等待你的答复") }
