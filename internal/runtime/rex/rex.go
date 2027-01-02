// Package rex 是 runtime.Host 的 Rex 实现：只经 rex CLI，argv 逐参数直传、不经 shell，且从不自动拉起 Rex server。
// 成员地址是 block ID（Rex server 重启后不变）；Rex 没有 agent 名字，label 只作显示。
// 状态取自 block 的 program_status（OSC 7501），session 由各引擎按进程 pid 反查，见 session.go。
package rex

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
)

// Runtime 无状态。Exec、Getenv、OpenFiles 为空时使用真实 CLI、进程环境与 lsof；测试注入样本。
type Runtime struct {
	Exec      func(stdin []byte, args ...string) (stdout []byte, code int)
	Getenv    func(string) string
	OpenFiles func(pid int) []string
	Poll      time.Duration
	Pace      *Pace // 非空时 Wait 按它逐步放慢
	// Wake 非空时 Wait 在两次问询之间查它（只该读本地文件），为真就提前返回。
	Wake func() bool
	// PasteDelay 是粘贴与回车之间的间隔，零值为 300ms；只有测试的假宿主需要调短。
	PasteDelay time.Duration
	Feed       *Feed // 非空时成功的命令当作订阅的心跳；只有面板设置

	listed     *listing     // 非空时复用一次列举；只由 ReadOnlySnapshot 设置。
	deadline   time.Time    // 零值为不限时；只由 WithDeadline 设置。
	listFailed *atomic.Bool // 非空时记录列举是否失败过；只由 TrackListing 设置。
	memo       *sync.Map    // 非空时相同的 block 查询只问一次；只由 Memoized 设置。
}

// Memoized 返回一个相同的 block 查询只问一次的副本，只给一次很短的只读采集用：同一成员的状态在一次采集里要问好几遍，每遍都是一个子进程。
func (r Runtime) Memoized() Runtime {
	r.memo = &sync.Map{}
	return r
}

// listing 是一次 session 与 block 的列举：只缓存归属与是否完整，状态、进程与屏幕仍实时读取。
type listing struct {
	mu             sync.Mutex
	done, complete bool
	since          time.Time // 列举开始时间
	blocks         map[string]block
	sessions       map[string]string // 编号 → 名字，含没有 block 的
}

// mtimeSlack：文件系统的修改时间粒度比 time.Now 粗（Linux 可落后数毫秒），列举起点按此提前。
const mtimeSlack = 20 * time.Millisecond

// ExpireListing：列举开始之后写过的编组状态可能引用列举里没有的新 block，丢掉列举，下次查找重新列。
func (r Runtime) ExpireListing(written time.Time) {
	if l := r.listed; l != nil {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.done && !written.Before(l.since) {
			l.done = false
		}
	}
}

// ReadOnlySnapshot 返回一个在首次查找时列举一次、之后复用的副本，只给单次命令里的只读采集用。
// 发送、输入、拆分、关闭与写入之前必须换回逐次查询的 Runtime；同一检查点里据以判断的多次查找可以共用（见 checkpoint）。
func (r Runtime) ReadOnlySnapshot() Runtime {
	r.listed = &listing{}
	return r
}

// WithDeadline 返回到点即结束子进程、之后调用一律失败的副本，只给可以放弃的只读查询用。
func (r Runtime) WithDeadline(t time.Time) Runtime {
	r.deadline = t
	return r
}

// Expired 报告截止时间是否已过。
func (r Runtime) Expired() bool { return !r.deadline.IsZero() && !time.Now().Before(r.deadline) }

// TrackListing 返回记录列举失败的副本：列不出 block 与“block 不在”看起来一样，做决定前要能分开。
func (r Runtime) TrackListing() (Runtime, func() bool) {
	r.listFailed = &atomic.Bool{}
	return r, r.listFailed.Load
}

// command 按截止时间构造子进程；cancel 必须调用。
func (r Runtime) command(name string, args ...string) (*exec.Cmd, context.CancelFunc) {
	if r.deadline.IsZero() {
		return exec.Command(name, args...), func() {}
	}
	ctx, cancel := context.WithDeadline(context.Background(), r.deadline)
	c := exec.CommandContext(ctx, name, args...)
	c.WaitDelay = 100 * time.Millisecond // 孙进程占着管道时不等它
	return c, cancel
}

var _ runtime.Host = Runtime{}

func New() Runtime { return Runtime{} }

// bin 依次取 NAKAMA_REX_BIN、REX_BIN_DIR/rex（Rex 注入到每个终端）、PATH 中的 rex、Rex for Mac 的默认安装位置。
func bin(getenv func(string) string) string {
	if b := getenv("NAKAMA_REX_BIN"); b != "" {
		return b
	}
	if d := getenv("REX_BIN_DIR"); d != "" {
		return filepath.Join(d, "rex")
	}
	if p, err := exec.LookPath("rex"); err == nil {
		return p
	}
	return filepath.Join(getenv("HOME"), "Library", "Application Support", "com.superlogical.rex", "RexServer", "Versions", "Current", "Rex Server.app", "Contents", "MacOS", "rex")
}

func (r Runtime) getenv(k string) string {
	if r.Getenv != nil {
		return r.Getenv(k)
	}
	return os.Getenv(k)
}

func (r Runtime) poll() time.Duration {
	if r.Poll > 0 {
		return r.Poll
	}
	return 250 * time.Millisecond
}

// exitNotFound 是 rex 对“目标不存在”的退出码（block、session 均如此）。
const exitNotFound = 3

func (r Runtime) run(stdin []byte, args ...string) ([]byte, int) {
	if r.memo == nil || stdin != nil || len(args) < 2 || args[0] != "block" || args[1] != "call" {
		return r.spawn(stdin, args...)
	}
	key := strings.Join(args, "\x00")
	if v, ok := r.memo.Load(key); ok {
		return v.([]byte), 0
	}
	out, code := r.spawn(stdin, args...)
	if code == 0 {
		r.memo.Store(key, out)
	}
	return out, code
}

func (r Runtime) spawn(stdin []byte, args ...string) ([]byte, int) {
	out, code, _ := r.execute(stdin, nil, args...)
	return out, code
}

// execute 是执行 rex 命令的唯一入口（注入与真实子进程）：成功时登记订阅心跳。
func (r Runtime) execute(stdin []byte, stderr io.Writer, args ...string) (out []byte, code int, err error) {
	answered := r.Feed.beat()
	args = append([]string{"--autostart=false"}, args...)
	calls.Add(1)
	if r.Exec != nil {
		out, code = r.Exec(stdin, args...)
	} else {
		var so bytes.Buffer
		c, cancel := r.command(bin(os.Getenv), args...)
		defer cancel()
		c.Stdout, c.Stderr = &so, stderr
		if stdin != nil {
			c.Stdin = bytes.NewReader(stdin)
		}
		var ee *exec.ExitError
		switch err = c.Run(); {
		case err == nil:
			out = so.Bytes()
		case errors.As(err, &ee):
			out, code = so.Bytes(), ee.ExitCode()
		default:
			return nil, -1, err
		}
	}
	if code == 0 {
		answered()
	}
	return out, code, err
}

func (r Runtime) callJSON(v any, args ...string) bool {
	out, code := r.run(nil, args...)
	return code == 0 && json.Unmarshal(out, v) == nil
}

// block 是一个已定位的 block：所在 session 与 label。
type block struct{ Session, ID, Window, Label, SessionLabel string }

// fill 在快照还没列过时列一次；调用方持有 l.mu。
func (r Runtime) fill(l *listing) {
	if l.done {
		return
	}
	l.blocks, l.sessions, l.complete, l.done = map[string]block{}, nil, false, true
	r.listed = l
	l.since = time.Now().Add(-mtimeSlack)
	l.complete = r.list(func(x block) bool {
		l.blocks[x.ID] = x
		return false
	})
}

// locate 定位一个 block。有共用列举时查列举，否则用 target.resolve；旧宿主逐个 session 列举。
// gone=true 仅当确证它不存在。
func (r Runtime) locate(id string) (b block, ok, gone bool) {
	if id == "" {
		return block{}, false, false
	}
	if r.memo != nil {
		if v, hit := r.memo.Load(locateKey(id)); hit {
			return r.located(v.(resolved))
		}
	}
	if l := r.listed; l != nil {
		l.mu.Lock()
		defer l.mu.Unlock()
		r.fill(l)
		b, ok = l.blocks[id]
		// 列举可能是别的副本做的：没找到又没列全时，本副本也要知道这次结果不算数。
		if !ok && !l.complete && r.listFailed != nil {
			r.listFailed.Store(true)
		}
		return b, ok, !ok && l.complete
	}
	if found, supported := r.resolve([]string{id}); supported {
		x := found[id]
		if r.memo != nil {
			r.memo.Store(locateKey(id), x)
		}
		return r.located(x)
	}
	complete := r.list(func(x block) bool {
		if x.ID == id {
			b, ok = x, true
		}
		return ok
	})
	return b, ok, !ok && complete
}

func (r Runtime) located(x resolved) (block, bool, bool) {
	// 既没找到又不能确认不在：本次结果不算数。
	if !x.ok && !x.gone && r.listFailed != nil {
		r.listFailed.Store(true)
	}
	return x.b, x.ok, x.gone
}

// list 逐个 session 列举 block 交给 visit，visit 返回 true 即停止；返回值表示走过的 session 全部列举成功。
func (r Runtime) list(visit func(block) bool) bool {
	var ss struct {
		Sessions []struct {
			ID    string `json:"session_id"`
			Label string `json:"label"`
		} `json:"sessions"`
	}
	failed := func() {
		if r.listFailed != nil {
			r.listFailed.Store(true)
		}
	}
	if !r.callJSON(&ss, "api", "call", "session.list") {
		failed()
		return false
	}
	if l := r.listed; l != nil {
		l.sessions = map[string]string{}
		for _, s := range ss.Sessions {
			l.sessions[s.ID] = s.Label
		}
	}
	complete := true
	for _, s := range ss.Sessions {
		var bl struct {
			Blocks []struct {
				ID     string `json:"block_id"`
				Label  string `json:"label"`
				Window string `json:"window_id"`
			} `json:"blocks"`
		}
		if !r.callJSON(&bl, "api", "call", "-s", s.ID, "session.list_blocks") {
			complete = false
			failed()
			continue
		}
		for _, x := range bl.Blocks {
			if visit(block{Session: s.ID, ID: x.ID, Window: x.Window, Label: x.Label, SessionLabel: s.Label}) {
				return complete
			}
		}
	}
	return complete
}

type procInfo struct {
	PID  int    `json:"pid"`
	Name string `json:"name"`
	CWD  string `json:"cwd"`
}

type process struct {
	Child      *procInfo `json:"child"`
	Foreground *procInfo `json:"foreground"`
}

func (r Runtime) process(b block) (process, bool) {
	var p process
	ok := r.callJSON(&p, "block", "call", "-s", b.Session, "-b", b.ID, "process")
	return p, ok && p.Child != nil && p.Child.PID > 0
}

// statusRecord 是 program_status 的一条记录（OSC 7501）。
type statusRecord struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	App       string `json:"app"`
	UpdatedAt string `json:"updated_at"`
	Owner     struct {
		PID int `json:"pid"`
	} `json:"owner"`
}

// programStatus 返回生效的那条记录（见 Effective）。
func (r Runtime) programStatus(b block) (statusRecord, bool, bool) {
	records, ok := r.records(b)
	if !ok {
		return statusRecord{}, false, false
	}
	rec, has := Effective(records)
	return rec.raw(), has, true
}

func (r Runtime) records(b block) ([]Record, bool) {
	var v struct {
		Records []statusRecord `json:"records"`
	}
	if !r.callJSON(&v, "block", "call", "-s", b.Session, "-b", b.ID, "program_status") {
		return nil, false
	}
	out := make([]Record, len(v.Records))
	for i, x := range v.Records {
		out[i] = x.record()
	}
	return out, true
}

// ProgramRecords 返回 block 上的全部状态记录；定位或读取失败时 ok=false，没有记录时为空。
func (r Runtime) ProgramRecords(pane string) ([]Record, bool) {
	b, ok, _ := r.locate(pane)
	if !ok {
		return nil, false
	}
	return r.records(b)
}

// appKind 把 Rex 上报的 app 名映射为 Nakama 的 agent 种类；未列出的 app 不是编组成员。
var appKind = map[string]string{"claude-code": "claude", "codex": "codex", "pi": "pi", "antigravity": "agy", "qodercli": "qodercli"}

// agentStatus 把 OSC 7501 状态映射为 Herdr 的状态词。error 是一轮失败后回到输入框，按 idle；未知值按规范视为 idle。
func agentStatus(state string) string {
	switch state {
	case "working", "blocked", "done", "idle":
		return state
	}
	return "idle"
}

func terminalID(p process) string { return "pid:" + strconv.Itoa(p.Child.PID) }

// Agent：block 上有已知引擎上报状态才算有 agent。TerminalID 是 block 内顶层进程（split 出的 shell）的 pid，
// 同一 block 在 Rex 重启后换成新进程，因此重启即表现为 terminal 变化。
func (r Runtime) Agent(target string) (runtime.Agent, bool) {
	b, ok, _ := r.locate(target)
	if !ok {
		return runtime.Agent{}, false
	}
	rec, has, ok := r.programStatus(b)
	kind := appKind[rec.App]
	if !ok || !has || kind == "" {
		return runtime.Agent{}, false
	}
	p, ok := r.process(b)
	if !ok {
		return runtime.Agent{}, false
	}
	return runtime.Agent{
		PaneID: b.ID, TerminalID: terminalID(p), Kind: kind,
		Session: r.session(b, kind, rec.Owner.PID), Status: agentStatus(rec.State), OwnerPID: rec.Owner.PID,
	}, true
}

func (r Runtime) paneOf(b block) (runtime.Pane, bool) {
	p, ok := r.process(b)
	if !ok {
		return runtime.Pane{}, false
	}
	// Screen 恒读终端底部一屏，与客户端视口滚到哪里无关，所以滚动位置总是 0。
	bottom := 0
	return runtime.Pane{PaneID: b.ID, CWD: r.cwd(b, p), WorkspaceID: b.Session, TabID: b.Window, TerminalID: terminalID(p), ScrollOffset: &bottom}, true
}

// cwd 依次取 shell 经 OSC 7 上报的目录、前台进程的目录、顶层进程的目录（shell block 的顶层是 root 的 login，读不到）。
func (r Runtime) cwd(b block, p process) string {
	var v struct {
		PWD string `json:"pwd"`
	}
	if r.callJSON(&v, "block", "call", "-s", b.Session, "-b", b.ID, "pwd") {
		if u, err := url.Parse(v.PWD); err == nil && u.Scheme == "file" && u.Path != "" {
			return u.Path
		}
	}
	if p.Foreground != nil && p.Foreground.CWD != "" {
		return p.Foreground.CWD
	}
	return p.Child.CWD
}

func (r Runtime) Pane(id string) (runtime.Pane, bool) {
	b, ok, _ := r.locate(id)
	if !ok {
		return runtime.Pane{}, false
	}
	return r.paneOf(b)
}

func (r Runtime) PaneGone(id string) bool {
	_, ok, gone := r.locate(id)
	if ok && r.listed != nil {
		// 列举之后 block 可能已关闭：列举里还在时重新查一次再回答。
		r.listed, r.memo = nil, nil
		_, _, gone = r.locate(id)
	}
	return gone
}

// Caller 返回调用者所在的 block：REX_BLOCK 必须存在，且 rex whoami 读回同一个 block。
func (r Runtime) Caller() (string, error) {
	id := r.getenv("REX_BLOCK")
	if id == "" {
		return "", &Error{"rex_context_missing"}
	}
	var who struct {
		Block string `json:"block_id"`
	}
	if !r.callJSON(&who, "whoami", "--json") {
		return "", &Error{"rex_unreachable"}
	}
	if who.Block != id {
		return "", &Error{"rex_context_mismatch"}
	}
	return id, nil
}

// Error 的 Code 是稳定的英文原因码。
type Error struct{ Code string }

func (e *Error) Error() string { return "rex: " + e.Code }

func (r Runtime) CurrentPane() (runtime.Pane, bool) {
	id, err := r.Caller()
	if err != nil {
		return runtime.Pane{}, false
	}
	return r.Pane(id)
}

// shells 是可以接收一行命令的交互 shell。Rex 的 shell block 顶层是 login，前台才是 shell。
var shells = map[string]bool{"zsh": true, "bash": true, "fish": true, "sh": true, "dash": true, "ksh": true, "tcsh": true, "nu": true}

// ForegroundIs 报告 block 上没有程序上报状态，且前台进程就是 pid；读不出为否。
func (r Runtime) ForegroundIs(pane string, pid int) bool {
	b, ok, _ := r.locate(pane)
	if !ok {
		return false
	}
	_, has, ok := r.programStatus(b)
	p, pok := r.process(b)
	return ok && pok && !has && p.Foreground != nil && p.Foreground.PID == pid
}

// Occupancy：block 上没有任何程序上报状态、且前台进程是 shell 才算 idle；其余一律 occupied。
func (r Runtime) Occupancy(pane string) (string, string) {
	b, ok, gone := r.locate(pane)
	switch {
	case gone:
		return "unknown", "block_not_found"
	case !ok:
		return "unknown", "rex_unreachable"
	}
	_, has, ok := r.programStatus(b)
	p, pok := r.process(b)
	switch {
	case !ok || !pok:
		return "unknown", "invalid_response"
	case has:
		return "occupied", ""
	case p.Foreground == nil || !shells[strings.TrimPrefix(p.Foreground.Name, "-")]:
		return "occupied", "foreground_program"
	}
	return "idle", ""
}

// NameOwner 按 label 查找：Rename 把 label 设为角色名，名字只用于显示与查重。
func (r Runtime) NameOwner(name string) (string, string) {
	var ss struct {
		Sessions []struct {
			ID string `json:"session_id"`
		} `json:"sessions"`
	}
	if !r.callJSON(&ss, "api", "call", "session.list") {
		return "", "unknown"
	}
	for _, s := range ss.Sessions {
		var bl struct {
			Blocks []struct {
				ID    string `json:"block_id"`
				Label string `json:"label"`
			} `json:"blocks"`
		}
		if !r.callJSON(&bl, "api", "call", "-s", s.ID, "session.list_blocks") {
			return "", "unknown"
		}
		for _, x := range bl.Blocks {
			if x.Label == name {
				return x.ID, "taken"
			}
		}
	}
	return "", "free"
}

func (r Runtime) Rename(pane, name string) bool {
	b, ok, _ := r.locate(pane)
	if !ok {
		return false
	}
	_, code := r.run(nil, "block", "rename", "-s", b.Session, b.ID, name)
	return code == 0
}

// Rex 的 block label 就是显示名，与 Rename 相同。
func (r Runtime) Label(pane, label string) bool { return r.Rename(pane, label) }

// Split 在 base 旁新开一个 shell block，不抢焦点；方向沿用 Herdr 的 right/down。
func (r Runtime) Split(base, dir, cwd string) (runtime.Pane, bool) {
	b, ok, _ := r.locate(base)
	if !ok {
		return runtime.Pane{}, false
	}
	if dir == "down" {
		dir = "below"
	}
	var v struct {
		Blocks []string `json:"block_ids"`
	}
	args := []string{"split", "-s", b.Session, "-b", b.ID, "--split", dir, "-c", cwd, "--focus=false", "--json"}
	// 成员里的 rex 调用（send、rules --initial）必须连回同一个 server；Rex 并不总是注入 REX_SERVER。
	if r.getenv("REX_SERVER") != "" {
		args = append(args, "--env", "REX_SERVER")
	}
	if !r.callJSON(&v, args...) || len(v.Blocks) != 1 {
		return runtime.Pane{}, false
	}
	nb := block{Session: b.Session, ID: v.Blocks[0], Window: b.Window}
	if p, ok := r.paneOf(nb); ok {
		return p, true
	}
	return runtime.Pane{PaneID: nb.ID, WorkspaceID: b.Session, TabID: b.Window}, true
}

// paste 以粘贴事件输入文本：多行正文不会在中途被当成回车提交。
func (r Runtime) paste(b block, text string) bool {
	req, _ := json.Marshal(map[string]any{"session_id": b.Session, "block_id": b.ID,
		"event": map[string]any{"type": "paste", "payload": map[string]string{"text": text}}})
	_, code := r.run(req, "api", "call", "-s", b.Session, "block.event", "-")
	return code == 0
}

func (r Runtime) key(b block, keys ...string) bool {
	_, code := r.run(nil, append([]string{"send-key", "-s", b.Session, "-b", b.ID}, keys...)...)
	return code == 0
}

// Hold 定位一次 pane，返回读当前屏幕与只按一次回车（不输入任何文本）两个动作：两者之间不再重新定位。
func (r Runtime) Hold(pane string) (screen func() (string, bool), enter func() bool, ok bool) {
	b, ok, _ := r.locate(pane)
	if !ok {
		return nil, nil, false
	}
	return func() (string, bool) { return r.screen(b, true) }, func() bool { return r.key(b, "enter") }, true
}

// Run 在 block 的 shell 里键入一行命令并回车（此时 block 上还没有 agent）。
func (r Runtime) Run(pane, command string) bool {
	b, ok, _ := r.locate(pane)
	if !ok {
		return false
	}
	_, code := r.run(nil, "send", "-s", b.Session, "-b", b.ID, command)
	return code == 0 && r.key(b, "enter")
}

// ClearLine 清掉 shell 提示符上的残留输入。bash 的 Ctrl+U 只删光标左侧，所以先到行尾。
func (r Runtime) ClearLine(pane string) bool {
	b, ok, _ := r.locate(pane)
	return ok && r.key(b, "ctrl+e", "ctrl+u")
}

// Shell 是前台进程的程序名（去掉登录 shell 的前导 -）。
func (r Runtime) Shell(pane string) (string, bool) {
	b, ok, _ := r.locate(pane)
	if !ok {
		return "", false
	}
	p, ok := r.process(b)
	if !ok || p.Foreground == nil {
		return "", false
	}
	return strings.TrimPrefix(p.Foreground.Name, "-"), true
}

// rootRecord 读 pane 上的根状态记录。
func (r Runtime) rootRecord(pane string) (statusRecord, bool) {
	b, ok, _ := r.locate(pane)
	if !ok {
		return statusRecord{}, false
	}
	rec, has, ok := r.programStatus(b)
	return rec, ok && has
}

// AgentPID 是上报程序状态的进程 pid。
func (r Runtime) AgentPID(pane string) (int, bool) {
	rec, ok := r.rootRecord(pane)
	return rec.Owner.PID, ok && rec.Owner.PID > 0
}

// StatusUpdated 是程序状态最后一次变化的时间。
func (r Runtime) StatusUpdated(pane string) (time.Time, bool) {
	rec, ok := r.rootRecord(pane)
	at, err := time.Parse(time.RFC3339Nano, rec.UpdatedAt)
	return at, ok && err == nil
}

// Focused 报告 pane 是否是它所在窗口的焦点；视图里找不到它算读不到。
func (r Runtime) Focused(pane string) (focused, ok bool) {
	b, ok, _ := r.locate(pane)
	if !ok {
		return false, false
	}
	var v struct {
		Windows []struct {
			Focused string `json:"focused_block_id"`
			Layers  []struct {
				Blocks []struct {
					ID string `json:"block_id"`
				} `json:"blocks"`
			} `json:"layers"`
		} `json:"windows"`
	}
	if !r.callJSON(&v, "api", "call", "-s", b.Session, "session.view") {
		return false, false
	}
	for _, w := range v.Windows {
		var ids []string
		for _, l := range w.Layers {
			for _, x := range l.Blocks {
				ids = append(ids, x.ID)
			}
		}
		// 焦点为空或指向窗外时算读不到。
		if slices.Contains(ids, b.ID) {
			return w.Focused == b.ID, slices.Contains(ids, w.Focused)
		}
	}
	return false, false
}

// ResumeRecords 是 block 上 program_resume_records 的条数；ok=false 表示读不出。
func (r Runtime) ResumeRecords(pane string) (int, bool) {
	b, ok, _ := r.locate(pane)
	if !ok {
		return 0, false
	}
	var v struct {
		Records *[]json.RawMessage `json:"records"`
	}
	if !r.callJSON(&v, "block", "call", "-s", b.Session, "-b", b.ID, "program_resume_records") || v.Records == nil {
		return 0, false
	}
	return len(*v.Records), true
}

// Rex 下所有引擎都经 Run 启动（调用方按 manualLaunch 绕开），不模拟 Herdr 的 agent start。
func (r Runtime) StartOnce(name, kind, pane string, extra []string) runtime.StartOutcome {
	return runtime.StartFailed
}

const submitStartWait = 20 * time.Second

// Submit：blocked 时不输入（Blocked）；否则粘贴正文并回车，只有观察到本轮开始（working，或更新时间前进后的 done）才算 Sent。
// 回车被吞（正文留在输入框）时最多补按两次；始终无法证明开始则为 Failed（是否送达不明）。
func (r Runtime) Submit(target, text string, o runtime.SubmitOpts) runtime.SubmitOutcome {
	b, ok, _ := r.locate(target)
	if !ok {
		return runtime.SubmitOutcome{Kind: runtime.SubmitFailed, Code: "block_unreachable"}
	}
	before, has, ok := r.programStatus(b)
	bg := o.Background
	switch {
	case !ok || !has:
		return runtime.SubmitOutcome{Kind: runtime.SubmitFailed, Code: "agent_not_found"}
	case before.State == "blocked":
		return runtime.SubmitOutcome{Kind: runtime.SubmitBlocked, Code: "agent_blocked"}
	// 后台准入不看此刻的状态词：换了应用、进程或会话登记都零输入。
	case bg != nil && !(appKind[before.App] == "claude" && before.Owner.PID == bg.PID && bg.Admit()):
		return runtime.SubmitOutcome{Kind: runtime.SubmitBlocked, Code: "agent_working"}
	// 正在处理上一轮时粘贴会被当作排队或吞掉，且无法区分于本轮的开始；零输入拒绝。
	case bg == nil && before.State == "working":
		return runtime.SubmitOutcome{Kind: runtime.SubmitBlocked, Code: "agent_working"}
	}
	if !r.paste(b, text) {
		return runtime.SubmitOutcome{Kind: runtime.SubmitFailed, Code: "paste_failed"}
	}
	settle := cmp.Or(r.PasteDelay, 300*time.Millisecond) // 让 TUI 先处理完粘贴，紧跟的回车才不会被并入粘贴
	if !r.deadline.IsZero() {
		settle = min(settle, time.Until(r.deadline))
	}
	time.Sleep(settle)
	// 后台准入允许宿主在读 before 之后才转 idle：同步等待要拿回车前的记录当基准。
	// 读不到时留空记录：时间解析不出，状态词就不算本条完成，只认 bg.Done。
	var sent statusRecord
	if bg != nil && o.Wait > 0 {
		if s, has, ok := r.programStatus(b); ok && has {
			sent = s
		}
	}
	if r.Expired() || !r.key(b, "enter") {
		return runtime.SubmitOutcome{Kind: runtime.SubmitFailed, Code: "enter_failed"}
	}
	// before 已排除 working，因此 working 必然是本轮开始；done/blocked 须 updated_at 相对 before 前进，否则是上一轮的旧记录。
	started := func(s statusRecord) bool {
		if s.State == "working" {
			return true
		}
		return s.UpdatedAt != before.UpdatedAt && (s.State == "done" || s.State == "blocked")
	}
	begin, retries := time.Now(), 0
	// 调用方给了总时限时，等开始不超过它。
	deadline := begin.Add(submitStartWait)
	if !r.deadline.IsZero() && r.deadline.Before(deadline) {
		deadline = r.deadline
	}
	// 后台命令让状态一直是 working：只认记录里的本条消息，也不盲补回车。
	for bg != nil {
		// 到期不再开始新的读取；已经开始的那次读完。
		if !time.Now().Before(deadline) {
			return runtime.SubmitOutcome{Kind: runtime.SubmitFailed, Code: "turn_not_started"}
		}
		v := bg.Evidence()
		// 扫描之后再看期限：到期后才读到的接收照样算送达，但要让调用方知道。
		late := !time.Now().Before(deadline)
		switch v {
		case runtime.EvidenceAccepted:
			// 同步请求只等剩下的预算。
			if left := o.Wait - time.Since(begin); o.Wait > 0 && !bg.Done() {
				r.Wake = bg.Done
				// 回车前就有的 idle/done 是上一轮的，不算本条完成。
				fresh := func(_, s statusRecord) bool {
					at, err := time.Parse(time.RFC3339Nano, s.UpdatedAt)
					base, baseErr := time.Parse(time.RFC3339Nano, sent.UpdatedAt)
					return err == nil && baseErr == nil && at.After(base) && (agentStatus(s.State) == "idle" || agentStatus(s.State) == "done")
				}
				if left <= 0 || !r.waitFor(target, left, fresh) {
					return runtime.SubmitOutcome{Kind: runtime.SubmitTimeout, Code: "timeout"}
				}
			}
			if late {
				return runtime.SubmitOutcome{Kind: runtime.SubmitSent, Code: "late"}
			}
			return runtime.SubmitOutcome{Kind: runtime.SubmitSent}
		case runtime.EvidenceRejected:
			return runtime.SubmitOutcome{Kind: runtime.SubmitRejected, Code: "hook_blocked"}
		case runtime.EvidenceLost:
			return runtime.SubmitOutcome{Kind: runtime.SubmitFailed, Code: "evidence_lost"}
		}
		time.Sleep(min(r.poll(), time.Until(deadline)))
	}
	for {
		s, has, ok := r.programStatus(b)
		// 先判到期，再判是否开始：到期后读到的状态不算数。
		if !time.Now().Before(deadline) {
			return runtime.SubmitOutcome{Kind: runtime.SubmitFailed, Code: "turn_not_started"}
		}
		if ok && has && started(s) {
			break
		}
		if retries < 2 && time.Since(begin) > time.Duration(retries+1)*3*time.Second {
			retries++
			r.key(b, "enter")
		}
		time.Sleep(min(r.poll(), time.Until(deadline)))
	}
	if o.Wait > 0 && !r.Wait(target, o.Wait, "idle", "done") {
		return runtime.SubmitOutcome{Kind: runtime.SubmitTimeout, Code: "timeout"}
	}
	return runtime.SubmitOutcome{Kind: runtime.SubmitSent}
}

// Wait 轮询 program_status：until 为空时等状态变化，否则等到其一；ok=false 为超时或读不到。
func (r Runtime) Wait(target string, timeout time.Duration, until ...string) bool {
	return r.waitFor(target, timeout, func(first, s statusRecord) bool {
		if len(until) == 0 {
			return s.State != first.State || s.UpdatedAt != first.UpdatedAt
		}
		return slices.Contains(until, agentStatus(s.State))
	})
}

func (r Runtime) waitFor(target string, timeout time.Duration, reached func(first, s statusRecord) bool) bool {
	deadline := r.Pace.now().Add(timeout)
	// 子进程也不越过期限；留一秒给刚好到点的最后一问。
	if end := time.Now().Add(timeout + time.Second); r.deadline.IsZero() || end.Before(r.deadline) {
		r.deadline = end
	}
	b, ok, _ := r.locate(target)
	if !ok {
		return false
	}
	s, has, ok := r.programStatus(b)
	if !ok {
		return false
	}
	first, gone := s, 0
	for {
		if ok && has && reached(first, s) {
			return true
		}
		// 连续两次读得到却没有记录：引擎退出或记录被清，交给调用方重新核对。
		if ok && !has {
			if gone++; gone == 2 {
				return false
			}
		} else {
			gone = 0
		}
		if !r.Pace.now().Before(deadline) {
			return false
		}
		if r.Pace.pause(r.poll(), deadline, r.Wake) {
			return true
		}
		// 只在读不到或记录没了时重新定位。
		if !ok || !has {
			if moved, found, _ := r.locate(target); found {
				b = moved
			}
		}
		s, has, ok = r.programStatus(b)
	}
}

func (r Runtime) Refresh() {}

// Screen 返回当前可见屏幕。ansi=true 时把 Rex 的 VT 输出规范化为 Herdr 同形的“每行 SGR 文本”，供输入框判定使用。
func (r Runtime) Screen(pane string, ansi bool) (string, bool) {
	b, ok, _ := r.locate(pane)
	if !ok {
		return "", false
	}
	return r.screen(b, ansi)
}

func (r Runtime) screen(b block, ansi bool) (string, bool) {
	var size struct {
		Rows int `json:"rows"`
	}
	if !r.callJSON(&size, "block", "call", "-s", b.Session, "-b", b.ID, "size") || size.Rows <= 0 {
		return "", false
	}
	format := "text"
	if ansi {
		format = "vt"
	}
	out, code := r.run(nil, "capture", "-s", b.Session, "-b", b.ID, "--format", format)
	if code != 0 {
		return "", false
	}
	return VisibleScreen(string(out), size.Rows, ansi), true
}

func (r Runtime) Recent(target string, lines int, stdout, stderr io.Writer) {
	b, ok, _ := r.locate(target)
	if !ok {
		io.WriteString(stderr, "rex: block not found: "+target+"\n")
		return
	}
	out, _ := r.run(nil, "capture", "-s", b.Session, "-b", b.ID, "--unwrap", "--trim")
	rows := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(rows) > lines {
		rows = rows[len(rows)-lines:]
	}
	io.WriteString(stdout, strings.Join(rows, "\n")+"\n")
}

func (r Runtime) RecentCommand(target string, lines int) string {
	// -s 接受完整 block ID；不带它时 rex 只在调用者的当前会话里找。
	return "capture -s " + target + " -b " + target + " --unwrap --trim | tail -n " + strconv.Itoa(lines)
}
