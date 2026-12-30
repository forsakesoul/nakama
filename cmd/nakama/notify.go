package main

// 系统通知：Nakama 没有常驻进程，只在命令运行到需要人处理的时刻尽力发一条。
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

type notification struct{ title, body string }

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

func notificationFor(teamID, member, req, reason string) notification {
	parts := []string{member}
	if req != "" {
		parts = append(parts, req)
	}
	return notification{title: "Nakama " + teamID, body: strings.Join(append(parts, reason), " · ")}
}

// notifyNow 立即发送：只用于锁外的等待过程。
func (a *app) notifyNow(n notification) {
	if a.notify != nil && notifyEnabled() {
		a.notify(n.title, n.body)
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
	for _, n := range a.notes {
		a.notifyNow(n)
	}
	a.notes = nil
}

func reasonBlockedReport() string { return L("回报受阻（BLOCKED），待处理") }
func reasonAwaitingUser() string  { return L("成员正在等待你的答复") }
func reasonSenderDrift() string   { return L("发件人会话号与记录不符，消息未送达") }
func reasonResendGaveUp() string  { return L("后台补投已放弃，消息未送达") }
func reasonResendUnknown() string {
	return L("后台补投结果不明，先核对是否已送达，不要直接重发")
}
func reasonUpdateGaveUp() string { return L("[TEAM_UPDATE] 重试已放弃，仍有成员未收到") }

// notifyResendGiveUp：--resend --wait-idle 结束时请求仍未送达（取消、替代的请求除外）。
func (a *app) notifyResendGiveUp(t *Team, from, req string) {
	task, inst, _ := strings.Cut(req, "/")
	if !msgIDRe.MatchString(inst) {
		return
	}
	sub, _, err := a.taskSubdir(t, task, false)
	if err != nil {
		return
	}
	m := lastRow(sub, req)
	// SYNC 行不是一次放弃：对它 --resend --wait-idle 本身就是用法错误。
	if m == nil || m.Delivery == "SENT" || m.Delivery == "SYNC" || !requestLive(readLedger(sub), *m) || (isCross(m.To) && from != m.From) {
		return
	}
	reason := reasonResendGaveUp()
	if m.Delivery == "UNKNOWN" {
		reason = reasonResendUnknown()
	}
	a.notifyLater(notificationFor(t.TeamID, m.To, req, reason))
}

// notifyUpdateGiveUp：init --wait-idle 结束后仍有成员没收到 TEAM_UPDATE，或状态读不出、无法确认。
// 编组已不存在、或状态可读且无人待收（含另一个 init 正持锁投递完成）时不通知。
func (a *app) notifyUpdateGiveUp(id string) {
	var waiting []string
	t, err := a.st.load(id)
	if err == nil {
		for _, rn := range t.initOrder() {
			// 收起成员的待投是预期状态。
			if r := t.role(rn); r.TeamUpdate && r.Rest == nil {
				waiting = append(waiting, rn)
			}
		}
		if len(waiting) == 0 {
			return
		}
	} else if !a.st.exists(id) {
		return
	}
	member := strings.Join(waiting, ",")
	if member == "" {
		member = "-"
	}
	a.notifyLater(notificationFor(id, member, "", reasonUpdateGaveUp()))
}
