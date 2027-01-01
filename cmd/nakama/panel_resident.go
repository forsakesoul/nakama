package main

// 常驻面板的唯一性与启动。面板进程在整个生命周期持有 live.lock；入口持 start.lock 直到面板写下就绪。
// record.json 只由入口写，ready.json、exit.json 只由面板写，两边不会互相覆盖。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

const residentLabel = "Nakama"

const residentCommand = "panel-resident"

var (
	residentReadyWait = 15 * time.Second
	residentPoll      = 100 * time.Millisecond
	// 打开面板时等退出中的面板或别的入口，合计最多这么久；要盖过收尾里取消自动收起的 10 秒。
	residentExitWait = 20 * time.Second
	// 退出的面板关自己的 session 前等 start.lock：入口查它是否退完时会短暂持锁。
	residentLeaveWait = time.Second
)

// residentRegistered 供用例在热路径登记完来源之后插入现场变化。
var residentRegistered = func() {}

// residentWaiting 供用例确认入口已经进入等待。
var residentWaiting = func() {}

// residentExe 测试可替换。
var residentExe = os.Executable

// 面板进程要沿用的环境变量：决定状态、配置与记录放在哪里。
var residentEnvKeys = []string{
	"HERDR_PLUGIN_STATE_DIR", "HERDR_PLUGIN_CONFIG_DIR", "HERDR_PLUGIN_ROOT", "XDG_CONFIG_HOME",
	"CLAUDE_CONFIG_DIR", "CODEX_HOME", "PI_CODING_AGENT_DIR", "NAKAMA_LANG", "NO_COLOR",
}

type residentRecord struct {
	Gen       string `json:"gen"`
	Container string `json:"container"`
	Pane      string `json:"pane"`
	// 只在 ready.json 里：面板进程启动时的版本与程序文件，用来认出更新之后还在运行旧程序的面板。
	Version string          `json:"version,omitempty"`
	Program string          `json:"program,omitempty"`
	running *residentRecord // 已在运行的面板的就绪记录；不落盘
	// 以下只在本次命令里用：面板所在的 window，或在面板里再按快捷键时要返回的位置与留下的原因。
	window string
	back   *panelTarget
	stay   string
}

// programIdentity 区分换过内容的程序；读不到返回空。不比路径：同一个程序可经软链或别的路径进来。
func programIdentity() string {
	exe, err := residentExe()
	if err != nil {
		return ""
	}
	st, err := os.Stat(exe)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d", st.Size(), st.ModTime().UnixNano())
}

// warnOldPanel 照常切过去，只提醒一次。旧面板画不出这句话，经 Rex 动作进来时本命令的输出也看不到，所以另发一条系统通知。
// 在切换之后调用，不持 start.lock。detached 时调用方正等本命令返回才能切换，通知不等它发完。
func (a *app) warnOldPanel(ready residentRecord, detached bool) {
	program := programIdentity()
	if ready.Version == a.localVersion() && ready.Program != "" && (program == "" || ready.Program == program) {
		return
	}
	msg := L("面板还是旧版本，按 q 关掉再打开")
	a.warnf("%s", msg)
	n := notification{title: residentLabel, body: msg}
	if !detached {
		a.notifyNow(n)
	} else if a.notify != nil && notifyEnabled() {
		detachNotifier(notifyArgv(a.named(), runtime.GOOS, n.title, n.body))
	}
}

// panelTarget 是交给 Rex 动作去切的位置。
type panelTarget struct {
	Session string `json:"session_id"`
	Window  string `json:"window_id"`
	Block   string `json:"block_id"`
}

// residentSource 是最近一次从哪里进入面板：m 建组的锚点与跳转的客户端。
type residentSource struct {
	Pane   string `json:"pane"`
	CWD    string `json:"cwd"`
	Client string `json:"client"`
	At     int64  `json:"at"`
}

type residentDir string

func (d residentDir) path(name string) string { return filepath.Join(string(d), name) }

func (d residentDir) read(name string, v any) error {
	b, err := os.ReadFile(d.path(name))
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func (d residentDir) write(name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeAtomic(d.path(name), b)
}

// lock 取目录里的固定锁文件；ok 为 false 表示别人持有。
func (d residentDir) lock(name string, wait time.Duration) (release func(), ok bool, err error) {
	f, err := os.OpenFile(d.path(name), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, false, err
	}
	if !flockWithin(f, wait) {
		f.Close()
		return nil, false, nil
	}
	return func() { f.Close() }, true, nil
}

// panelHostKind 是面板要放进哪个宿主；空串表示就在当前终端里跑（不在 Rex/Herdr 里，或是 Orca）。
func panelHostKind() string {
	herdrCtx := os.Getenv("HERDR_PANE_ID") != "" || os.Getenv("HERDR_PLUGIN_CONTEXT_JSON") != ""
	switch v := os.Getenv("NAKAMA_RUNTIME"); {
	case v == "rex" || v == "herdr":
		return v
	case v != "":
		return ""
	case herdrCtx:
		return "herdr"
	case os.Getenv("ORCA_TERMINAL_HANDLE") != "":
		return ""
	case os.Getenv("REX_BLOCK") != "":
		return "rex"
	}
	return ""
}

// residentServer 标识宿主 server。Rex 用 host_id：动作里启动的进程不一定带 REX_SERVER。
func residentServer(kind string) (string, bool) {
	if kind == "herdr" {
		return os.Getenv("HERDR_SOCKET_PATH") + "|" + os.Getenv("XDG_CONFIG_HOME"), true
	}
	rx, ok := panelHost("rex", os.Stderr).(rex.Runtime)
	if !ok {
		return "", false
	}
	host, _, ok := rx.Instance()
	return host, ok
}

// newResidentDir 按状态根、运行时、宿主 server 区分面板。
func newResidentDir(kind, server string) (residentDir, error) {
	// 目录还不存在时 realPath 原样返回：先建出来，入口和面板进程才算出同一个哈希。
	if err := mkdirSecure(newStore().dir); err != nil {
		return "", err
	}
	root := realPath(newStore().dir)
	sum := sha256.Sum256([]byte(root + "\x00" + kind + "\x00" + server))
	d := filepath.Join(newStore().dir, "panel", hex.EncodeToString(sum[:8]))
	return residentDir(d), mkdirSecure(d)
}

// residentHost 是放面板的容器操作。ok=false 一律表示读不到，不能当作不存在。
type residentHost interface {
	create(cwd string, env, argv []string) (container, pane string, err error)
	// locate 返回 pane 所在的容器与 window（Herdr 没有）；exists=false 且 ok=true 表示确证不在。
	locate(pane string) (container, window string, exists, ok bool)
	idle(pane string) bool
	run(pane, command string) bool
	// orphan 在上次新建结果不明时判断能不能再建。
	orphan() (blocked bool, ok bool)
}

type rexResident struct{ rx rex.Runtime }

func (h rexResident) create(cwd string, env, argv []string) (string, string, error) {
	return h.rx.NewCommandSession(residentLabel, cwd, env, argv)
}

func (h rexResident) locate(pane string) (string, string, bool, bool) {
	session, window, found, gone := h.rx.Position(pane)
	return session, window, found, found || gone
}

func (h rexResident) idle(pane string) bool {
	state, _ := h.rx.Occupancy(pane)
	return state == "idle"
}

func (h rexResident) run(pane, command string) bool { return h.rx.Run(pane, command) }

func (h rexResident) orphan() (bool, bool) {
	labels, ok := h.rx.SessionLabels()
	return labels[residentLabel], ok
}

// sessionCleaner 是能核对并清掉面板自己那个 session 的宿主（只有 Rex）：面板经 exec 在恢复出的 shell 里启动时，
// 退出后 pane 没了、session 还在，下次打开又建一个。只按记录里的 session id 操作，读不全或有别的 block 一律不动。
type sessionCleaner interface {
	sessionOf(pane string) (string, bool)
	sessionBlocks(session string) ([]string, bool)
	kill(session string) error
}

func (h rexResident) sessionOf(pane string) (string, bool) {
	session, _, ok := h.rx.Locate(pane)
	return session, ok
}

func (h rexResident) sessionBlocks(session string) ([]string, bool) {
	return h.rx.SessionBlocks(session)
}

func (h rexResident) kill(session string) error { return h.rx.KillSession(session) }

// leaveSession 是正常退出的最后一步：记录里的 session 就是自己所在的、且只剩自己时清掉它。
// 持 start.lock 做，入口正在打开面板时不动（它自己会清空 session）；清掉后本进程随之结束。
func leaveSession(d residentDir, host sessionCleaner, gen, own string, release func()) {
	unlock, ok, err := d.lock("start.lock", residentLeaveWait)
	if err != nil || !ok {
		return
	}
	defer unlock()
	var rec residentRecord
	if own == "" || d.read("record.json", &rec) != nil || rec.Gen != gen || rec.Container == "" {
		return
	}
	if session, ok := host.sessionOf(own); !ok || session != rec.Container {
		return
	}
	if blocks, ok := host.sessionBlocks(rec.Container); !ok || len(blocks) != 1 || blocks[0] != own {
		return
	}
	release()
	_ = host.kill(rec.Container)
}

// exitMark 表示当前记录的这一代写过退出标记；err 非空是标记文件在但读不出。
func (d residentDir) exitMark() (bool, error) {
	var rec, mark residentRecord
	if d.read("record.json", &rec) != nil {
		return false, nil
	}
	if err := d.read("exit.json", &mark); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		return false, err
	}
	return mark.Gen != "" && mark.Gen == rec.Gen, nil
}

// marked 把读不出的标记也算上：宁可不切过去。
func (d residentDir) marked() bool {
	marked, err := d.exitMark()
	return marked || err != nil
}

// clearBadMark 删掉读不出的旧标记，否则新面板会一直被当成正在退出。只在没有别的面板活着时调用。
func (d residentDir) clearBadMark() error {
	if err := d.read("exit.json", &residentRecord{}); err == nil || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err := os.Remove(d.path("exit.json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// held 表示有面板进程持着 live.lock。调用方持 start.lock，免得探锁挡住正在启动的面板。
func (d residentDir) held() bool {
	free, idle, err := d.lock("live.lock", 0)
	if err != nil {
		return false
	}
	if idle {
		free()
		return false
	}
	return true
}

// current 表示 gen 这一代面板现在可以切过去。调用方持 start.lock。
func (d residentDir) current(gen string) bool {
	var rec, ready residentRecord
	return d.read("record.json", &rec) == nil && rec.Gen == gen && d.read("ready.json", &ready) == nil && ready.Gen == gen &&
		d.held() && !d.marked()
}

// abandoned 表示记录仍是 gen、没有面板活着、也没有它正常退出的标记：启动后自己没了。调用方持 start.lock。
func (d residentDir) abandoned(gen string) bool {
	var rec residentRecord
	return d.read("record.json", &rec) == nil && rec.Gen == gen && !d.held() && !d.marked()
}

type herdrResidentHost interface {
	panelHerdrHost
	FocusWorkspace(string) error
}

type herdrResident struct{ h herdrResidentHost }

func (h herdrResident) create(cwd string, env, argv []string) (string, string, error) {
	workspace, pane, err := h.h.NewWorkspace(residentLabel, cwd)
	if err != nil {
		return workspace, pane, err
	}
	// 新 pane 的 shell 还没起来时输入会丢。
	for range 50 {
		if h.idle(pane) {
			break
		}
		time.Sleep(residentPoll)
	}
	if !h.h.Run(pane, residentShellLine(env, argv)) {
		return workspace, pane, errors.New("herdr pane run")
	}
	return workspace, pane, nil
}

func (h herdrResident) locate(pane string) (string, string, bool, bool) {
	if x, ok := h.h.Pane(pane); ok && x.WorkspaceID != "" {
		return x.WorkspaceID, "", true, true
	}
	return "", "", false, h.h.PaneGone(pane)
}

func (h herdrResident) idle(pane string) bool {
	if state, _ := h.h.Occupancy(pane); state != "idle" {
		return false
	}
	procs, ok := h.h.Foreground(pane)
	return ok && len(procs) == 1 && idleShell(procs[0].Argv)
}

func (h herdrResident) run(pane, command string) bool { return h.h.Run(pane, command) }

// Herdr 列不出 workspace 名，记录由用户核对后删除。
func (h herdrResident) orphan() (bool, bool) { return true, true }

func residentShellLine(env, argv []string) string {
	parts := []string{"exec", "env"}
	for _, s := range slices.Concat(env, argv) {
		parts = append(parts, posixQuote(s))
	}
	return strings.Join(parts, " ")
}

func newResidentHost(kind string) (residentHost, bool) {
	switch h := panelHost(kind, os.Stderr).(type) {
	case rex.Runtime:
		return rexResident{h}, true
	case herdr.Runtime:
		return herdrResident{h}, true
	case herdrResidentHost:
		return herdrResident{h}, true
	}
	return nil, false
}

// source 记下这次从哪个 pane 进来。读不到就留空：面板里按 m 时会说明。
func (a *app) panelSource(kind string) residentSource {
	s := residentSource{Client: os.Getenv("NAKAMA_CLIENT"), At: time.Now().UnixNano()}
	s.Pane = os.Getenv("NAKAMA_ANCHOR_PANE")
	if s.Pane == "" {
		s.Pane = os.Getenv(map[string]string{"rex": "REX_BLOCK", "herdr": "HERDR_PANE_ID"}[kind])
	}
	return s
}

func (a *app) sourceDir(kind, pane string) string {
	if x, ok := panelHost(kind, a.stderr).Pane(pane); pane != "" && ok {
		return x.CWD
	}
	return ""
}

// 按客户端分开记来源 pane，在面板里再按快捷键时各回各的。
const sourcesFile = "sources.json"

func (d residentDir) sources() map[string]residentSource {
	m := map[string]residentSource{}
	_ = d.read(sourcesFile, &m)
	if m == nil {
		m = map[string]residentSource{}
	}
	return m
}

// sourcesKept 是最多记几台设备的来源。
const sourcesKept = 8

// remember 记下一台设备的来源，超出上限时丢最旧的。
func (d residentDir) remember(s residentSource) error {
	all := d.sources()
	all[s.Client] = s
	for len(all) > sourcesKept {
		oldest := s.Client
		for id, x := range all {
			if x.At < all[oldest].At {
				oldest = id
			}
		}
		delete(all, oldest)
	}
	return d.write(sourcesFile, all)
}

// openResident 切到常驻面板，没有才新建。handled=false 表示应在当前终端里跑。
// report 非空时不切焦点，只把目标交给它：发起的客户端正在等这条命令返回。
func (a *app) openResident(report func(residentRecord)) (handled bool, err error) {
	kind := panelHostKind()
	if kind == "" {
		return false, nil
	}
	server, ok := residentServer(kind)
	host, supported := newResidentHost(kind)
	if !ok || !supported {
		return true, a.fail("%s", L("读不到宿主状态，未打开面板。"))
	}
	d, err := newResidentDir(kind, server)
	if err != nil {
		return true, a.fail("%v", err)
	}
	o := &residentOpen{kind: kind, dir: d, host: host, source: a.panelSource(kind), report: report, panes: d.panelPanes()}
	for {
		retry, err := a.openOnce(o)
		if !retry {
			return true, err
		}
		o.startBudget()
		if o.expired() {
			return true, a.giveUp(o)
		}
		residentWaiting()
		time.Sleep(residentPoll)
	}
}

// panelPanes 是现任与上一个面板占过的 pane：它们不是可返回的来源。开头就记下，之后别处可能已经换了新面板。
func (d residentDir) panelPanes() []string {
	var panes []string
	for _, name := range []string{"record.json", "exit.json"} {
		var r residentRecord
		if d.read(name, &r) == nil && r.Pane != "" {
			panes = append(panes, r.Pane)
		}
	}
	return panes
}

// enterFrom 登记这次从哪里进入面板，返回实际记下的来源；inside 表示是在运行中的面板里按的，什么都不记。
// idle 表示面板没在运行；持 start.lock 调用。重做一次结果相同。
func (a *app) enterFrom(d residentDir, kind string, source residentSource, idle bool, panes []string) (residentSource, bool, error) {
	var prior residentRecord
	atPanel := d.read("record.json", &prior) == nil && source.Pane != "" && prior.Pane == source.Pane && !idle
	if kind == "rex" && atPanel {
		return source, true, nil
	}
	// 从已经退出的面板里按的（Rex 上它随后就没了）：沿用这台设备上次离开的 pane。
	if kind == "rex" && !atPanel && slices.Contains(panes, source.Pane) {
		source.Pane = d.sources()[source.Client].Pane
	}
	// 面板已在运行时不为来源目录多问宿主，由面板事后补。
	if kind != "rex" || idle {
		source.CWD = a.sourceDir(kind, source.Pane)
	}
	if err := d.write("source.json", source); err != nil {
		return source, false, err
	}
	if kind == "rex" && source.Pane != "" && source.Client != "" {
		if err := d.remember(source); err != nil {
			return source, false, err
		}
	}
	return source, false, nil
}

// fastTarget 是热路径交给 Rex 动作的结果：Block 现在在哪个 session、window 由动作在进程内核对。
// Session 非空时那个 pane 必须还在这个 session。Fast 为 false 时动作改走完整的 open-panel。
type fastTarget struct {
	Fast    bool   `json:"fast"`
	Block   string `json:"block_id,omitempty"`
	Session string `json:"session_id,omitempty"`
}

// switchRunning 只处理面板已就绪的情形：做与完整打开相同的登记，不启动任何宿主命令。
// 任何一项拿不准都返回零值且不切换；server 只用来选状态目录。
func (a *app) switchRunning(server string) fastTarget {
	const kind = "rex"
	if server == "" || panelHostKind() != kind {
		return fastTarget{}
	}
	d, err := newResidentDir(kind, server)
	if err != nil {
		return fastTarget{}
	}
	panes := d.panelPanes()
	release, ok, err := d.lock("start.lock", 0)
	if err != nil || !ok {
		return fastTarget{}
	}
	defer release()
	var rec, ready residentRecord
	if d.read("record.json", &rec) != nil || rec.Gen == "" || rec.Pane == "" || rec.Container == "" || !d.current(rec.Gen) ||
		d.read("ready.json", &ready) != nil {
		return fastTarget{}
	}
	source, inside, err := a.enterFrom(d, kind, a.panelSource(kind), false, panes)
	if err != nil {
		return fastTarget{}
	}
	out := fastTarget{Fast: true, Block: rec.Pane, Session: rec.Container}
	if inside {
		// 没有可返回的 pane 时由完整打开说明原因。
		back := d.sources()[source.Client].Pane
		if back == "" || back == rec.Pane {
			return fastTarget{}
		}
		out = fastTarget{Fast: true, Block: back}
	}
	// 面板开始退出不取 start.lock：登记这段时间里它可能已经在退，交出目标前再查一次。
	residentRegistered()
	if !d.current(rec.Gen) {
		return fastTarget{}
	}
	a.warnOldPanel(ready, true)
	return out
}

// residentOpen 是一次打开在重试之间保留的东西。
type residentOpen struct {
	kind     string
	dir      residentDir
	host     residentHost
	source   residentSource
	report   func(residentRecord)
	panes    []string
	deadline time.Time // 非零：退出预算在走，到点放弃
	badMark  bool      // 等待期间见过读不出的退出标记
}

// startBudget 开始计退出预算；一次打开只开始一次。
func (o *residentOpen) startBudget() {
	if o.deadline.IsZero() {
		o.deadline = time.Now().Add(residentExitWait)
	}
}

func (o *residentOpen) expired() bool { return !o.deadline.IsZero() && !time.Now().Before(o.deadline) }

// unbudgeted 执行 f，这段时间不算进退出预算：新面板启动另有时限，用户选设备不限时。
func (o *residentOpen) unbudgeted(f func()) {
	start := time.Now()
	f()
	if !o.deadline.IsZero() {
		o.deadline = o.deadline.Add(time.Since(start))
	}
}

func (a *app) giveUp(o *residentOpen) error {
	marked, err := o.dir.exitMark()
	switch {
	case o.badMark || err != nil:
		return a.unreadableMark(o.dir)
	case marked:
		return a.fail("%s", L("上一个面板还没退出完，没有打开新面板；稍后再按一次。"))
	}
	return a.fail("%s", L("另一处正在打开面板，未做任何操作。"))
}

// lockStart 是打开面板时取 start.lock 的唯一入口：见到退出标记或锁被占就开始计预算，拿到锁后超时也放弃。
func (a *app) lockStart(o *residentOpen) (func(), error) {
	for {
		marked, markErr := o.dir.exitMark()
		o.badMark = o.badMark || markErr != nil
		if marked || markErr != nil {
			o.startBudget()
		}
		release, ok, err := o.dir.lock("start.lock", 0)
		switch {
		case err != nil:
			return nil, a.fail("%v", err)
		case ok && !o.expired():
			return release, nil
		case ok:
			release()
			return nil, a.giveUp(o)
		}
		o.startBudget()
		if o.expired() {
			return nil, a.giveUp(o)
		}
		time.Sleep(residentPoll)
	}
}

func (a *app) unreadableMark(d residentDir) error {
	return a.fail(L("面板的退出标记读不出；关掉旧面板后再按一次（%s）。"), d.path("exit.json"))
}

// openOnce 做一次打开；retry 表示面板正在退出或换了代，什么都没切，重新判断。
// 定位面板、选设备都不持锁；切换前在一次 start.lock 里复核并记来源，切换发出后不重试。
func (a *app) openOnce(o *residentOpen) (retry bool, err error) {
	kind, d, source := o.kind, o.dir, o.source
	release, err := a.lockStart(o)
	if err != nil {
		return false, err
	}
	defer release()
	free, idle, err := d.lock("live.lock", 0)
	if err != nil {
		return false, a.fail("%v", err)
	}
	if idle {
		free()
	} else if marked, err := d.exitMark(); err != nil {
		return false, a.unreadableMark(d)
	} else if marked {
		return true, nil // 面板记下标记了，但还持着 live.lock 收尾
	}
	// 在面板自己的 pane 里按快捷键：不改写来源，回到这台设备上次离开的 pane。
	source, inside, err := a.enterFrom(d, kind, source, idle, o.panes)
	if err != nil {
		return false, a.fail("%v", err)
	}
	var rec residentRecord
	o.unbudgeted(func() { rec, err = a.ensureResident(d, o.host, source.CWD) })
	if err != nil {
		return false, err
	}
	if inside {
		rec.back, rec.stay = a.wayBack(d.sources()[source.Client].Pane, rec.Pane)
	}
	release()
	var switchTo func() error
	var chosen string // 在终端里为这次打开选定的设备
	o.unbudgeted(func() {
		if o.report == nil {
			switchTo, chosen, err = a.focusResident(kind, d, rec, source)
			return
		}
		if rec.stay == "" && rec.back == nil && rec.window == "" {
			if rx, ok := panelHost("rex", a.stderr).(rex.Runtime); ok {
				rec.Container, rec.window, _ = rx.Locate(rec.Pane)
			}
		}
		switchTo = func() error { o.report(rec); return nil }
	})
	if err != nil {
		return false, err
	}
	unlock, err := a.lockStart(o)
	if err != nil {
		return false, err
	}
	defer unlock()
	if _, err := d.exitMark(); err != nil && d.held() {
		return false, a.unreadableMark(d)
	}
	if !d.current(rec.Gen) {
		// 本次刚启动的这一代自己没了：再启动只会重演。换了代或正常退出的重新判断。
		if rec.running == nil && d.abandoned(rec.Gen) {
			return false, a.fail("%s", L("面板刚启动就退出了，没有切过去；稍后再按一次。"))
		}
		return true, nil
	}
	if chosen != "" {
		source.Client = chosen
		if err := d.remember(source); err != nil {
			return false, a.fail("%v", err)
		}
	}
	unlock()
	err = switchTo()
	if rec.running != nil {
		a.warnOldPanel(*rec.running, o.report != nil)
	}
	return false, err
}

func (a *app) ensureResident(d residentDir, host residentHost, cwd string) (residentRecord, error) {
	var rec residentRecord
	recErr := d.read("record.json", &rec)
	free, ok, err := d.lock("live.lock", 0)
	if err != nil {
		return rec, a.fail("%v", err)
	}
	var running residentRecord
	ready := func() bool {
		running = residentRecord{}
		return d.read("ready.json", &running) == nil && running.Gen == rec.Gen && rec.Gen != ""
	}
	if !ok { // 面板活着
		container, exists, read := "", false, false
		if recErr == nil && ready() && rec.Pane != "" {
			container, rec.window, exists, read = host.locate(rec.Pane)
		}
		if !read || !exists || container != rec.Container {
			return rec, a.fail(L("面板已在运行，但核对不到它所在的位置（记录 %s），未新建；请手动切到 %s。"), d.path("record.json"), residentLabel)
		}
		rec.running = &running
		return rec, nil
	}
	free()
	if err := d.clearBadMark(); err != nil {
		return rec, a.fail(L("删不掉读不出的退出标记 %s，面板未启动：%v"), d.path("exit.json"), err)
	}
	if recErr != nil && !errors.Is(recErr, fs.ErrNotExist) {
		a.warnf(L("面板记录 %s 读不出，按没有记录处理。"), d.path("record.json"))
		rec = residentRecord{}
	}
	// 上次留下的空 session 先清掉；清不掉照常往下走。
	if c, ok := host.(sessionCleaner); ok && rec.Container != "" {
		if blocks, listed := c.sessionBlocks(rec.Container); listed && len(blocks) == 0 && c.kill(rec.Container) == nil {
			rec = residentRecord{}
		}
	}
	exe, err := residentExe()
	if err != nil {
		return rec, a.fail("%v", err)
	}
	gen := fmt.Sprint(time.Now().UnixNano())
	var env []string
	for _, k := range residentEnvKeys {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	argv := []string{exe, residentCommand, "--gen", gen}
	switch {
	case rec.Pane != "":
		container, _, exists, read := host.locate(rec.Pane)
		if !read {
			return rec, a.fail("%s", L("读不到宿主状态，未打开面板。"))
		}
		same := exists && container == rec.Container
		if same && host.idle(rec.Pane) {
			rec.Gen = gen
			if err := d.write("record.json", rec); err != nil {
				return rec, a.fail("%v", err)
			}
			if !host.run(rec.Pane, residentShellLine(env, argv)) {
				return rec, a.fail("%s", L("面板启动结果不确定，不重试；稍后再运行一次。"))
			}
			return rec, a.awaitResident(ready)
		}
		// 上次启动还没就绪且 pane 里有东西在跑：可能就是那个面板。
		if same && !ready() {
			return rec, a.fail(L("上次启动的面板还没就绪，未再建一个；处理那个 pane 后重试（记录 %s）。"), d.path("record.json"))
		}
	case recErr == nil && rec.Gen != "":
		blocked, read := host.orphan()
		if !read || blocked {
			return rec, a.fail(L("上次新建面板的结果不明，未再建一个；核对名为 %s 的会话并关闭后删除 %s 再重试。"), residentLabel, d.path("record.json"))
		}
	}
	rec = residentRecord{Gen: gen}
	if err := d.write("record.json", rec); err != nil {
		return rec, a.fail("%v", err)
	}
	if cwd == "" {
		cwd, _ = os.UserHomeDir()
	}
	container, pane, err := host.create(cwd, env, argv)
	rec.Container, rec.Pane = container, pane
	if e := d.write("record.json", rec); e != nil {
		return rec, a.fail("%v", e)
	}
	if err != nil {
		return rec, a.fail(L("新建面板失败，不重试：%v"), err)
	}
	return rec, a.awaitResident(ready)
}

func (a *app) awaitResident(ready func() bool) error {
	for deadline := time.Now().Add(residentReadyWait); !ready(); time.Sleep(residentPoll) {
		if time.Now().After(deadline) {
			return a.fail("%s", L("面板还没就绪，未再建一个；稍后再运行一次。"))
		}
	}
	return nil
}

// wayBack 找回离开面板前的 pane；没有、就是面板自己或已不在时说明原因，留在面板。
func (a *app) wayBack(pane, own string) (*panelTarget, string) {
	rx, ok := panelHost("rex", a.stderr).(rex.Runtime)
	if !ok || pane == "" || pane == own {
		return nil, L("没有可返回的来源 pane，留在面板。")
	}
	session, window, found, _ := rx.Position(pane)
	if !found || window == "" {
		return nil, L("来源 pane 已关闭或读不到，留在面板。")
	}
	return &panelTarget{session, window, pane}, ""
}

// focusResident 定位面板、选好设备，返回真正发出切换的函数：两步之间调用方要复核面板还在。
// chosen 是入口没给客户端时选定的那台，由调用方复核后记到来源上。
func (a *app) focusResident(kind string, d residentDir, rec residentRecord, source residentSource) (switchTo func() error, chosen string, err error) {
	switch h := panelHost(kind, a.stderr).(type) {
	case herdrResidentHost:
		return func() error {
			if err := h.FocusWorkspace(rec.Container); err != nil {
				return a.fail(L("切换结果不确定，不重试：")+"%v", err)
			}
			return nil
		}, "", nil
	case rex.Runtime:
		session, window, ok := h.Locate(rec.Pane)
		client, why := "", L("读不到面板的位置")
		if ok && window != "" {
			client, why = a.residentClient(h, source)
		}
		if client != "" && source.Client == "" && source.Pane != "" && source.Pane != rec.Pane {
			chosen = client
		}
		return func() error {
			if client == "" {
				a.outf(L("面板在 Rex 的 session %s 里，请手动切换过去（%s）。\n"), residentLabel, why)
				return nil
			}
			if err := h.SelectSession(client, session, window); err != nil {
				if switchRefused(err) {
					return a.fail("%s", L("这台电脑的 Rex 还不允许被切换：在它的 设置 → 通用 里打开 Remote Control，然后再按一次回车。只需设置一次。"))
				}
				return a.fail(L("客户端切换失败：%v；焦点未动，也不重试（超时的请求之后仍可能执行）。"), err)
			}
			if err := h.FocusBlock(session, rec.Pane); err != nil {
				return a.fail(L("已切到目标会话，但移动焦点失败：%v"), err)
			}
			return nil
		}, chosen, nil
	}
	return func() error { return nil }, "", nil
}

// residentClient 决定命令行运行 nakama 时切哪台设备：入口给出的、调用 pane 的 owner、唯一应用、在终端里选。
func (a *app) residentClient(rx rex.Runtime, source residentSource) (id, why string) {
	all, ok := rx.Clients()
	if !ok {
		return "", L("读不到 Rex 的客户端列表")
	}
	apps := connectedApps(all)
	if len(apps) == 0 {
		return "", L("没有已连接的 Rex 应用")
	}
	// 入口给出的客户端就是发起的那台，断开了也不换一台；命令行则看调用 pane 正被谁占用。
	i := -1
	if source.Client != "" {
		if i = slices.IndexFunc(apps, func(c rex.Client) bool { return c.ID == source.Client }); i < 0 {
			return "", L("发起的客户端已断开")
		}
	} else {
		i = pickTarget(paneOwner(rx, source.Pane), apps)
	}
	switch {
	case i >= 0:
		return apps[i].ID, ""
	case !stdinIsTTY() || a.in == nil:
		return "", L("连着多个应用，没有交互终端可选")
	}
	apps = apps[:min(len(apps), 9)]
	for n, c := range apps {
		a.outf("  %d  %s\n", n+1, clientName(c))
	}
	a.outf("%s", L("要切换哪一个？输入数字，回车取消："))
	line, err := a.readLine()
	if n, e := strconv.Atoi(strings.TrimSpace(line)); err == nil && e == nil && n >= 1 && n <= len(apps) {
		return apps[n-1].ID, ""
	}
	return "", L("没有选择")
}

// cmdOpenPanel 给 Rex 动作用：保证面板在，打印要切去的位置。带 --host（宿主的 host_id）时只走热路径。
func (a *app) cmdOpenPanel(args []string) error {
	if len(args) == 2 && args[0] == "--host" {
		b, _ := json.Marshal(a.switchRunning(args[1]))
		a.outf("%s\n", b)
		return nil
	}
	if len(args) != 0 {
		return a.fail(L("未知参数：%s"), strings.Join(args, " "))
	}
	handled, err := a.openResident(func(rec residentRecord) {
		var v any
		switch {
		case rec.stay != "":
			v = map[string]string{"message": rec.stay}
		case rec.back != nil:
			v = rec.back
		default:
			v = panelTarget{rec.Container, rec.window, rec.Pane}
		}
		b, _ := json.Marshal(v)
		a.outf("%s\n", b)
	})
	if !handled {
		return a.fail("%s", L("读不到宿主状态，未打开面板。"))
	}
	return err
}

// cmdResidentPanel 是面板进程本身。
func (a *app) cmdResidentPanel(args []string) error {
	if len(args) != 2 || args[0] != "--gen" {
		return a.fail(L("未知参数：%s"), strings.Join(args, " "))
	}
	kind := panelHostKind()
	server, ok := residentServer(kind)
	if kind == "" || !ok {
		return a.fail("%s", L("读不到宿主状态，未打开面板。"))
	}
	d, err := newResidentDir(kind, server)
	if err != nil {
		return a.fail("%v", err)
	}
	release, ok, err := d.lock("live.lock", 0)
	if err != nil || !ok {
		return a.fail("%s", L("面板已经开着，本次不再启动。"))
	}
	defer release()
	var rec residentRecord
	own := os.Getenv(map[string]string{"rex": "REX_BLOCK", "herdr": "HERDR_PANE_ID"}[kind])
	// 启动代号对不上说明这是迟到的旧启动。
	if d.read("record.json", &rec) != nil || rec.Gen != args[1] || rec.Pane != "" && own != "" && rec.Pane != own {
		return a.fail("%s", L("这次启动已过期，不再运行面板。"))
	}
	if err := d.clearBadMark(); err != nil {
		return a.fail(L("删不掉读不出的退出标记 %s，面板未启动：%v"), d.path("exit.json"), err)
	}
	if err := d.write("ready.json", residentRecord{Gen: rec.Gen, Pane: own, Version: a.localVersion(), Program: programIdentity()}); err != nil {
		return a.fail("%v", err)
	}
	quit, err := a.runPanel(d, own, rec.Gen)
	// 到这里终端已经恢复、缓存已经写好。
	if host, ok := newResidentHost(kind); ok && quit && err == nil {
		if c, ok := host.(sessionCleaner); ok {
			leaveSession(d, c, rec.Gen, own, release)
		}
	}
	return err
}

// detachNotifier 起通知程序后不等它。
var detachNotifier = func(argv []string) {
	if argv == nil {
		return
	}
	c := exec.Command(argv[0], argv[1:]...)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if c.Start() == nil {
		go func() { _ = c.Wait() }()
	}
}
