package main

// 用户正看着那个成员的 pane 时不弹通知，只做 Rex。任何一项读不到、对不上或超时都照弹。

import (
	"context"
	"maps"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// quietBudget 是一批通知判断“正看着”合计最多花的时间。
var quietBudget = 300 * time.Millisecond

// shownSessionScript 打印 Rex 正在显示的会话。锁屏、显示器休眠时不查；没有现成的自动化授权时不发
// Apple Event，以免在用户屏幕上弹授权框（launchd 起的进程就属于这种）。按 pid 指向，不会拉起应用。
const shownSessionScript = `function run(argv) {
  ObjC.import('Foundation'); ObjC.import('CoreServices'); ObjC.import('CoreGraphics');
  ObjC.bindFunction('AEDeterminePermissionToAutomateTarget', ['int', ['void *', 'unsigned int', 'unsigned int', 'bool']]);
  ObjC.bindFunction('CGSessionCopyCurrentDictionary', ['id', []]);
  var login = ObjC.deepUnwrap($.CGSessionCopyCurrentDictionary());
  if (!login || login.CGSSessionScreenIsLocked || $.CGDisplayIsAsleep($.CGMainDisplayID())) return 'away';
  var pid = parseInt(argv[0], 10);
  var target = $.NSAppleEventDescriptor.descriptorWithProcessIdentifier(pid);
  if ($.AEDeterminePermissionToAutomateTarget(target.aeDesc, 0x2a2a2a2a, 0x2a2a2a2a, false) !== 0) return 'denied';
  var s = Application(pid).currentSession();
  return s.id() + ' ' + s.remote();
}`

var (
	frontPIDRe = regexp.MustCompile(`(?:"pid"|\bpid)\s*=\s*(\d+)`)
	// Rex 给的 id 可能带前缀（<...>/session:<uuid>）；远端会话一律不认。
	shownSessionRe = regexp.MustCompile(`^(?:[^ ]*/)?(session:[^/ ]+) false\s*$`)
)

// desktopOutput 运行一个只问 macOS 的查询程序。
func desktopOutput(ctx context.Context, name string, args ...string) (string, error) {
	c := exec.CommandContext(ctx, name, args...)
	c.WaitDelay = 50 * time.Millisecond
	out, err := c.Output()
	return string(out), err
}

// platformDesktop 只在 macOS 返回查询入口。
func platformDesktop() func(context.Context, string, ...string) (string, error) {
	if runtime.GOOS != "darwin" {
		return nil
	}
	return desktopOutput
}

// viewed 返回这些 Rex pane 里用户此刻看得见的。没有要判断的 pane 时什么都不查。
func (a *app) viewed(panes []string) map[string]bool {
	wanted := map[string]bool{}
	for _, p := range panes {
		if p != "" {
			wanted[p] = true
		}
	}
	if len(wanted) == 0 || a.desktop == nil {
		return nil
	}
	deadline := time.Now().Add(quietBudget)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	front, err := a.desktop(ctx, "lsappinfo", "front")
	if err != nil {
		return nil
	}
	info, err := a.desktop(ctx, "lsappinfo", "info", "-only", "pid", strings.TrimSpace(front))
	m := frontPIDRe.FindStringSubmatch(info)
	if err != nil || m == nil {
		return nil
	}
	pid, _ := strconv.Atoi(m[1])
	host := rex.New().WithDeadline(deadline)
	clients, ok := host.Clients()
	if !ok || !slices.ContainsFunc(clients, func(c rex.Client) bool {
		return c.PID == pid && c.Transport == "unix" && c.Platform == "macos" && c.Kind == "app" && c.Connected
	}) {
		return nil
	}
	out, err := a.desktop(ctx, "osascript", "-l", "JavaScript", "-e", shownSessionScript, strconv.Itoa(pid))
	s := shownSessionRe.FindStringSubmatch(out)
	if err != nil || s == nil {
		return nil
	}
	shown, ok := host.Shown(s[1])
	if !ok || host.Expired() {
		return nil
	}
	maps.DeleteFunc(wanted, func(p string, _ bool) bool { return !shown[p] })
	return wanted
}
