package main

// 用户正看着那个成员的 pane 时不弹通知，只做 Rex。任何一项读不到、对不上或超时都照弹。

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// quietBudget 是一批通知判断“正看着”合计最多花的时间，到点不等清理直接返回。
var (
	quietBudget = 300 * time.Millisecond
	quietNow    = time.Now
)

const (
	// idleAway 秒没有任何输入就当人已离开。
	idleAway = 120
	// minWindow 以下的是工具栏、标签条一类的辅助窗口，不算普通窗口。
	minWindow = 100
)

// shownSessionScript 打印 Rex 当前会话，以及判断它是否真在眼前要用的事实。锁屏、显示器休眠时不查；
// 没有现成的自动化授权时不发 Apple Event，以免在用户屏幕上弹授权框（launchd 起的进程就属于这种）。
// 按 pid 指向，不会拉起应用。最前应用与窗口要在读到会话之后取、会话在取完窗口后再读一次，
// 查询途中切走应用或会话才看得出来。windows 是在屏窗口（从前到后），all 是全部窗口（含最小化和隐藏的，顺序不可靠）。
// 窗口只取窗口号、pid、层级和大小，不读标题，不需要屏幕录制授权；两份都整份交给 Go 校验，在这里按 pid
// 筛会把 pid 读不出的行悄悄丢掉。输入空闲取 HID 事件源。
const shownSessionScript = `function run(argv) {
  ObjC.import('Cocoa'); ObjC.import('CoreServices'); ObjC.import('CoreGraphics');
  ObjC.bindFunction('AEDeterminePermissionToAutomateTarget', ['int', ['void *', 'unsigned int', 'unsigned int', 'bool']]);
  ObjC.bindFunction('CGSessionCopyCurrentDictionary', ['id', []]);
  ObjC.bindFunction('CGWindowListCopyWindowInfo', ['id', ['unsigned int', 'unsigned int']]);
  ObjC.bindFunction('CGEventSourceSecondsSinceLastEventType', ['double', ['int', 'unsigned int']]);
  var login = ObjC.deepUnwrap($.CGSessionCopyCurrentDictionary());
  if (!login || login.CGSSessionScreenIsLocked || $.CGDisplayIsAsleep($.CGMainDisplayID())) return 'away';
  var pid = parseInt(argv[0], 10);
  var target = $.NSAppleEventDescriptor.descriptorWithProcessIdentifier(pid);
  if ($.AEDeterminePermissionToAutomateTarget(target.aeDesc, 0x2a2a2a2a, 0x2a2a2a2a, false) !== 0) return 'denied';
  var s = Application(pid).currentSession();
  var id = s.id(), remote = s.remote();
  function list(option) {
    return ObjC.deepUnwrap($.CGWindowListCopyWindowInfo(option | 16, 0)).map(function (w) {
      var b = w.kCGWindowBounds || {};
      return [w.kCGWindowNumber, w.kCGWindowOwnerPID, w.kCGWindowLayer, b.Width, b.Height];
    });
  }
  var windows = list(1), all = list(0);
  var front = $.NSWorkspace.sharedWorkspace.frontmostApplication.processIdentifier;
  var idle = $.CGEventSourceSecondsSinceLastEventType(1, 0xffffffff);
  var after = Application(pid).currentSession();
  return JSON.stringify({session: id, remote: remote, sessionAfter: after.id(), remoteAfter: after.remote(),
    windows: windows, all: all, front: front, idle: idle});
}`

var (
	frontASNRe = regexp.MustCompile(`^ASN:0x[0-9a-fA-F]+-0x[0-9a-fA-F]+:$`)
	frontPIDRe = regexp.MustCompile(`(?:"pid"|\bpid)\s*=\s*(\S+)`)
	sessionRe  = regexp.MustCompile(`^session:\S+$`)
)

// frontPID 取最前应用的 pid；读不出唯一、完整的正整数时为 0。
func (a *app) frontPID(ctx context.Context) int {
	front, err := a.desktop(ctx, "lsappinfo", "front")
	asn := strings.TrimSpace(front)
	if err != nil || !frontASNRe.MatchString(asn) {
		return 0
	}
	info, err := a.desktop(ctx, "lsappinfo", "info", "-only", "pid", asn)
	m := frontPIDRe.FindAllStringSubmatch(info, -1)
	if err != nil || len(m) != 1 {
		return 0
	}
	pid, err := strconv.Atoi(m[0][1])
	if err != nil || pid < 0 {
		return 0
	}
	return pid
}

// window 是窗口列表的一行；任一字段缺失、类型或数值不对时解码失败。
type window struct {
	number, pid, layer int
	width, height      float64
}

func (w *window) UnmarshalJSON(b []byte) error {
	var v []*float64 // JSON.stringify 把缺值和非有限值写成 null
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	if len(v) != 5 || slices.Contains(v, nil) || *v[0] < 1 || *v[0] != math.Trunc(*v[0]) || *v[1] < 1 || *v[1] != math.Trunc(*v[1]) ||
		*v[2] != math.Trunc(*v[2]) || *v[3] < 0 || *v[4] < 0 {
		return errors.New("bad window")
	}
	*w = window{int(*v[0]), int(*v[1]), int(*v[2]), *v[3], *v[4]}
	return nil
}

func (w window) normal() bool { return w.layer == 0 && w.width >= minWindow && w.height >= minWindow }

// onlyWindow 报告 pid 恰好只有一个普通窗口（含最小化和隐藏的：脚本接口分不出哪个窗口是哪个会话），
// 在屏的正是这一个，且普通层里排在它前面的只有 pid 自己的辅助窗口。两份列表取样有先后，按窗口号对上。
func onlyWindow(shown, all []window, pid int) bool {
	var own []int
	for _, w := range all {
		if w.pid == pid && w.normal() {
			own = append(own, w.number)
		}
	}
	if len(own) != 1 {
		return false
	}
	visible := 0
	for _, w := range shown {
		if w.pid != pid {
			if w.layer == 0 && visible == 0 {
				return false
			}
		} else if w.normal() {
			if w.number != own[0] {
				return false
			}
			visible++
		}
	}
	return visible == 1
}

// inView 解读 shownSessionScript 的输出：pid 仍在最前、只有一个普通窗口且没被挡、近期有输入、
// 查询前后是同一个本地会话，才返回会话 id。
func inView(out string, pid int) (string, bool) {
	var v struct {
		Session, SessionAfter string
		Remote, RemoteAfter   *bool
		Front                 int
		Windows, All          []window
		Idle                  *float64 // 非有限值经 JSON.stringify 成为 null
	}
	if json.Unmarshal([]byte(out), &v) != nil || v.Remote == nil || *v.Remote || v.RemoteAfter == nil || *v.RemoteAfter ||
		v.SessionAfter != v.Session || v.Front != pid || v.Idle == nil || *v.Idle < 0 || *v.Idle >= idleAway ||
		!onlyWindow(v.Windows, v.All, pid) {
		return "", false
	}
	id := v.Session[strings.LastIndex(v.Session, "/")+1:]
	return id, sessionRe.MatchString(id)
}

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
	deadline := quietNow().Add(quietBudget)
	limit := time.After(quietBudget)
	seen := make(chan map[string]bool, 1)
	// 查询子进程的时限留出六分之一给清理；清理再慢，外层也到点返回。
	inner := deadline.Add(-quietBudget / 6)
	go func() { seen <- a.shownAmong(wanted, inner) }()
	select {
	case v := <-seen:
		// 两个分支同时就绪时 select 随机选，过点的结果不用。
		if quietNow().Before(deadline) {
			return v
		}
	case <-limit:
	}
	return nil
}

func (a *app) shownAmong(wanted map[string]bool, deadline time.Time) map[string]bool {
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	pid := a.frontPID(ctx)
	if pid == 0 {
		return nil
	}
	host := rex.New().WithDeadline(deadline)
	clients, ok := host.Clients()
	if !ok || !slices.ContainsFunc(clients, func(c rex.Client) bool {
		return c.PID == pid && c.Transport == "unix" && c.Platform == "macos" && c.Kind == "app" && c.Connected
	}) {
		return nil
	}
	out, err := a.desktop(ctx, "osascript", "-l", "JavaScript", "-e", shownSessionScript, strconv.Itoa(pid))
	session, ok := inView(out, pid)
	if err != nil || !ok {
		return nil
	}
	shown, ok := host.Shown(session)
	if !ok || host.Expired() {
		return nil
	}
	maps.DeleteFunc(wanted, func(p string, _ bool) bool { return !shown[p] })
	return wanted
}
