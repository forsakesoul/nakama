package main

// 收起的补充准入：手动和自动都要过的几项写在 restBlocker 里调用，只有自动收起要过的在 autoBlocker。
// 读不到一律拒绝。

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// procCommand 是进程的命令行，按空白切开；核对的参数值本身不含空格。可替换。
var procCommand = func(pid int) []string {
	out, _ := exec.Command("ps", "-ww", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	return strings.Fields(string(out))
}

// launchArgs 从 argv 取 --model 与 --effort；同一参数出现两次或没有值时还原不了。
func launchArgs(argv []string) (model, effort string, ok bool) {
	seen := map[string]string{}
	for i := 0; i < len(argv); i++ {
		name, value, joined := strings.Cut(argv[i], "=")
		if name != "--model" && name != "--effort" {
			continue
		}
		if !joined {
			if i+1 >= len(argv) {
				return "", "", false
			}
			i++
			value = argv[i]
		}
		if _, twice := seen[name]; twice || value == "" || strings.HasPrefix(value, "-") {
			return "", "", false
		}
		seen[name] = value
	}
	return seen["--model"], seen["--effort"], true
}

var pctAssign = regexp.MustCompile(`(?:^|\s)CLAUDE_AUTOCOMPACT_PCT_OVERRIDE=(\S*)`)

// launchPct 解析压缩比例：没有是 0，出现两次或不是数字算读不出。
func launchPct(values []string) (int, bool) {
	if len(values) == 0 {
		return 0, true
	}
	n, err := strconv.Atoi(values[0])
	return n, err == nil && len(values) == 1
}

// observeRex 读成员引擎实际用的参数：托管成员取父进程的登记，其余读进程。
func (a *app) observeRex(t *Team, key string) launchObs {
	host := a.rt.(rex.Runtime) // 收起只支持 Rex，入口已拒绝其他运行时
	r := t.role(key)
	if rec, hosted := a.hostedEngine(t, key); hosted {
		pct, ok := launchPct([]string{rec.Pct})
		return launchObs{ok: ok && rec.Model != "" && rec.Effort != "", model: rec.Model, effort: rec.Effort, pct: pct}
	}
	pid, ok := host.AgentPID(string(r.Pane))
	if !ok {
		return launchObs{}
	}
	g, _ := parseEngine(r.Engine)
	argv := procCommand(pid)
	if !slices.ContainsFunc(argv[:min(2, len(argv))], func(v string) bool { return filepath.Base(v) == agentBinary[g.launcher] }) {
		return launchObs{}
	}
	model, effort, argsOK := launchArgs(argv)
	var values []string
	for _, m := range pctAssign.FindAllStringSubmatch(procEnv(pid), -1) {
		values = append(values, m[1])
	}
	pct, pctOK := launchPct(values)
	return launchObs{ok: argsOK && pctOK, model: model, effort: effort, pct: pct}
}

// launchBlocker：启动参数读不到或与记录不符，恢复后会悄悄换掉配置。
func (a *app) launchBlocker(t *Team, key string) error {
	r := t.role(key)
	o := a.observeRex(t, key)
	if !o.ok {
		return refuse("launch_unreadable", "%s", L("读不到引擎进程的启动参数。"))
	}
	drift := launchDriftCodes(r, kindOf(key), o)
	if g, _ := parseEngine(r.Engine); g.launcher == "cc" && g.effort != "" && o.effort != g.effort {
		drift = append(drift, "effort_mismatch")
	}
	if r.NativeCompactPct > 0 && o.pct > 0 && o.pct != r.NativeCompactPct {
		drift = append(drift, "native_compact_mismatch")
	}
	if len(drift) > 0 {
		return refuse("launch_drift", L("进程启动参数与记录不一致（%s）。"), strings.Join(drift, ", "))
	}
	return nil
}

// ---- 严格读取：不存在、类型不对、解不出都算不知道。----

type object map[string]json.RawMessage

func parseObject(b []byte) (o object, ok bool) {
	err := json.Unmarshal(b, &o)
	return o, err == nil && o != nil
}

func field[T any](o object, key string) (v T, ok bool) {
	raw, has := o[key]
	return v, has && string(raw) != "null" && json.Unmarshal(raw, &v) == nil
}

// jsonTime 读合理的毫秒时间戳：不早于 2020 年，不晚于现在加 1 分钟。
func jsonTime(o object, key string, now time.Time) (time.Time, bool) {
	ms, ok := field[float64](o, key)
	at := time.UnixMilli(int64(ms))
	return at, ok && sane(at, now)
}

func sane(at, now time.Time) bool { return at.UTC().Year() >= 2020 && !at.After(now.Add(time.Minute)) }

// ---- Shikigami ----

const shikigamiReopenTTL = 2 * time.Minute

func shikigamiDir() string {
	return filepath.Join(envOr("OCS_HOME", filepath.Join(os.Getenv("HOME"), ".ocs")), "lark")
}

// shikigami 读式神的收起状态：on 是它的自动收起开着；err 是这段会话正被它收起或拉起，或状态读不懂。
func shikigami(session, pane string) (on bool, err error) {
	unreadable := refuse("shikigami_unreadable", "%s", L("读不懂 Shikigami 的收起状态。"))
	b, e := os.ReadFile(filepath.Join(shikigamiDir(), "put-away.json"))
	switch {
	case errors.Is(e, fs.ErrNotExist):
	case e != nil:
		return false, unreadable
	default:
		o, _ := parseObject(b)
		var ok, listed bool
		on, ok = field[bool](o, "on")
		puts, listed := field[[]object](o, "puts")
		if !ok || !listed {
			return false, unreadable
		}
		for _, p := range puts {
			id, ok := field[string](p, "id")
			if !ok || id == "" {
				return false, unreadable
			}
			block, isString := field[string](p, "block")
			if _, has := p["block"]; has && !isString {
				return false, unreadable
			}
			if id == session || pane != "" && block == pane {
				return on, refuse("shikigami_managed", "%s", L("该会话正由 Shikigami 收起管理。"))
			}
		}
	}
	st, e := os.Stat(filepath.Join(shikigamiDir(), "reopen-claude-"+session[:min(8, len(session))]+".lock"))
	switch {
	case e == nil && time.Since(st.ModTime()) <= shikigamiReopenTTL:
		return on, refuse("shikigami_waking", "%s", L("Shikigami 正在拉起这段会话。"))
	case e != nil && !errors.Is(e, fs.ErrNotExist):
		return false, unreadable
	}
	return on, nil
}

// ---- 只有自动收起要过的几项 ----

const (
	autoIdle      = time.Hour
	autoIdleOwner = 24 * time.Hour
)

// autoThreshold 返回成员要空闲多久才收起；false 表示这个成员不自动收起。
func autoThreshold(s restAuto, key string) (time.Duration, bool) {
	if kindOf(key) != "owner" {
		return autoIdle, true
	}
	return autoIdleOwner, s.Owner != restOwnerKeep
}

// autoEngine：只有写全模型与 effort 的 cc 能完整核对。
func autoEngine(raw string) bool {
	g, ok := parseEngine(raw)
	return ok && g.launcher == "cc" && g.model != "" && g.effort != "" && !engineWindowRe.MatchString(g.model) && aliasReason(raw) == ""
}

// aliasReason：会话记录里是模型全名，别名对不上。状态和面板显示返回的原因。
func aliasReason(raw string) string {
	if g, ok := parseEngine(raw); ok && g.launcher == "cc" && slices.Contains([]string{"haiku", "sonnet", "opus", "fable", "best", "default", "opusplan"}, g.model) {
		return L("不自动收起：模型写的是别名")
	}
	return ""
}

// claudeSessionRecord 读引擎进程自己写的会话登记；对不上成员的进程和会话、启动时间不合理即 false。
func claudeSessionRecord(pid int, session string, now time.Time) (o object, started time.Time, ok bool) {
	dir := envOr("CLAUDE_CONFIG_DIR", filepath.Join(os.Getenv("HOME"), ".claude"))
	b, err := os.ReadFile(filepath.Join(dir, "sessions", strconv.Itoa(pid)+".json"))
	o, parsed := parseObject(b)
	got, hasPID := field[int](o, "pid")
	sid, hasSID := field[string](o, "sessionId")
	started, ok = jsonTime(o, "startedAt", now)
	return o, started, err == nil && parsed && hasPID && got == pid && hasSID && sid == session && ok
}

// autoBlocker 是自动收起在 restBlocker 之上的条件。焦点放最后查。
func (a *app) autoBlocker(t *Team, key string, now time.Time) error {
	r := t.role(key)
	host, ok := a.rt.(rex.Runtime)
	if !ok || !autoEngine(r.Engine) {
		return refuse("auto_unsupported", "%s", L("自动收起只支持 Rex 上写明模型与 effort 的 cc 成员。"))
	}
	s := a.restAutoSettings()
	threshold, wanted := autoThreshold(s, key)
	if !s.Enabled || !wanted {
		return refuse("auto_off", "%s", L("自动收起已关闭。"))
	}
	on, err := shikigami(r.Identity.Session, string(r.Pane))
	if err != nil {
		return err
	}
	if on {
		return refuse("shikigami_on", "%s", L("Shikigami 的自动收起开着，这里只提醒。"))
	}
	clients, ok := host.Clients()
	if !ok {
		return refuse("devices_unknown", "%s", L("读不到连接着的设备。"))
	}
	for _, c := range clients {
		if c.Kind == "app" && !slices.Contains([]string{"macos", "linux", "windows"}, c.Platform) {
			return refuse("mobile_client", L("有非桌面设备连着（%s）。"), c.Platform)
		}
	}
	idleUnknown := refuse("idle_unknown", "%s", L("读不到空闲起点。"))
	pid, ok := host.AgentPID(string(r.Pane))
	if !ok {
		return idleUnknown
	}
	o, started, ok := claudeSessionRecord(pid, r.Identity.Session, now)
	statusAt, statusOK := jsonTime(o, "statusUpdatedAt", now)
	// 本进程还没收到过提示时没有 promptedAt，用 startedAt。
	promptedAt, promptOK := started, true
	if _, has := o["promptedAt"]; has {
		promptedAt, promptOK = jsonTime(o, "promptedAt", now)
	}
	updated, ok2 := host.StatusUpdated(string(r.Pane))
	path, _, why := sessionTranscript("claude", r.Identity.Session)
	if !ok || !statusOK || !promptOK || !ok2 || !sane(updated, now) || why != "" {
		return idleUnknown
	}
	info, err := os.Stat(path)
	if err != nil || !sane(info.ModTime(), now) {
		return idleUnknown
	}
	since := slices.MaxFunc([]time.Time{updated, statusAt, promptedAt, info.ModTime()}, time.Time.Compare)
	if now.Sub(since) < threshold {
		return refuse("not_idle_yet", "%s", L("空闲时间还不够。"))
	}
	g, _ := parseEngine(r.Engine)
	unverified := func(why string) error {
		return refuse("model_unverified", L("无法确认模型与 effort 没有变过（%s）。"), why)
	}
	f, err := os.Open(path)
	if err != nil {
		return unverified(err.Error())
	}
	defer f.Close()
	if why := modelChanged(f, started, g.model, g.effort); why != "" {
		return unverified(why)
	}
	screen, ok := host.Screen(string(r.Pane), false)
	if !ok {
		return unverified("screen")
	}
	if m := effortHint.FindAllStringSubmatch(screen, -1); len(m) > 0 && m[len(m)-1][1] != g.effort {
		return unverified("screen effort=" + m[len(m)-1][1])
	}
	return a.focusBlocker(r)
}

// focusBlocker：成员是所在窗口的焦点、或读不到焦点时不收。
func (a *app) focusBlocker(r *Role) error {
	// 只有过了 autoBlocker 的 Rex 成员会走到这里。
	focused, ok := a.rt.(rex.Runtime).Focused(string(r.Pane))
	switch {
	case !ok:
		return refuse("focus_unknown", "%s", L("读不到焦点。"))
	case focused:
		return refuse("focused", "%s", L("该 pane 是所在窗口的焦点。"))
	}
	return nil
}

// Claude Code 在输入框旁显示的当前 effort。
var effortHint = regexp.MustCompile(`\b(low|medium|high|xhigh|max) · /effort\b`)

var switchCommands = []string{"/model", "/effort", "/config"}

// modelChanged 查主链：本进程启动后切换过模型或 effort、最近一条回复的模型与登记不符、或记录读不懂时返回原因。纯函数。
func modelChanged(r io.Reader, since time.Time, model, effort string) string {
	br := bufio.NewReaderSize(r, 1<<20)
	latest := ""
	for {
		raw, err := br.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "unreadable"
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			var e struct {
				Type          string  `json:"type"`
				Timestamp     string  `json:"timestamp"`
				Sidechain     bool    `json:"isSidechain"`
				Content       any     `json:"content"`
				Effort        *string `json:"effort"`
				PerTurnEffort *string `json:"perTurnEffort"`
				Message       struct {
					Model   string `json:"model"`
					Content any    `json:"content"`
				} `json:"message"`
			}
			if raw[len(raw)-1] != '\n' || json.Unmarshal(raw, &e) != nil {
				return "unreadable"
			}
			said := e.Type == "user" || e.Type == "system"
			// 合成记录是接口错误等占位，不是模型回合。
			turn := e.Type == "assistant" && e.Message.Model != "<synthetic>"
			if !e.Sidechain && turn {
				latest = e.Message.Model
			}
			if !e.Sidechain && (said || turn) {
				at, terr := time.Parse(time.RFC3339, e.Timestamp)
				switch {
				case turn && terr != nil:
					return "unreadable"
				// 没有时间戳的切换命令归不了时，按切换过处理。
				case terr == nil && at.Before(since):
				case turn:
					if e.Message.Model != model || e.Effort == nil || *e.Effort != effort || e.PerTurnEffort == nil || *e.PerTurnEffort != effort {
						return "turn"
					}
				default:
					for _, c := range switchCommands {
						if said := "<command-name>" + c + "</command-name>"; saidIn(e.Content, said) || saidIn(e.Message.Content, said) {
							return c
						}
					}
				}
			}
		}
		if err != nil {
			if latest != model {
				return "latest_model"
			}
			return ""
		}
	}
}

// saidIn 在字符串正文或文本块里找 want；工具结果不算。
func saidIn(content any, want string) bool {
	if text, ok := content.(string); ok {
		return strings.Contains(text, want)
	}
	blocks, _ := content.([]any)
	return slices.ContainsFunc(blocks, func(v any) bool {
		b, _ := v.(map[string]any)
		text, _ := b["text"].(string)
		return b["type"] == "text" && strings.Contains(text, want)
	})
}
