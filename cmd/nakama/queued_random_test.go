package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

// 排队补投的随机组合（#312）：固定种子生成操作序列，在假 Rex 和假时钟上执行。
// 检查器自己记“谁该收到什么”，不问产品的去留函数。补投进程在测试进程里跑，
// 它每次睡眠和经过 restHook 时插入序列里的下一个操作。
//
// 长跑：NAKAMA_FUZZ_SEEDS=2000 go test -timeout 0 -run TestQueuedRandom ./cmd/nakama
// 重放：NAKAMA_FUZZ_OPS='busy,send,down,run,restart,rebind' go test -run TestQueuedRandom -v ./cmd/nakama

// simOps 的权重靠重复列出。
var simOps = strings.Fields(`send send send run run run run busy busy idle idle dialog
	stop down restart rebind rebind switch switchO1 term termO1 nosess nosessO1
	cancel replace update retry retry uninit hold release noledger norecord nostate noscreen noproc gate gate stopgate stopgate stopgate readable compact uncompact tick tick31m tick24h`)

// simEnvOps 是可以在持锁处插入的操作：只改外部状态，不另起 nakama 命令。
var simEnvOps = strings.Fields(`busy idle dialog stop down restart term termO1 nosess nosessO1 hold release noledger norecord nostate noscreen noproc readable compact uncompact tick tick31m`)

const (
	simReq      = "op_x/O1-"
	simUpdate   = "team-update" // [TEAM_UPDATE] 没有请求号
	simSwitched = "换了会话"
)

var (
	simReqRE = regexp.MustCompile(simReq + `\d{3}`)
	simRevRE = regexp.MustCompile(`^\[TEAM_UPDATE\] team_rev=(\d+)\n`) // 初始化提示正文里也提到这个词，只认开头
)

// simMsg 是检查器记的一份“该送到的东西”。
type simMsg struct {
	queued  bool // 派出过自动补投
	since   time.Time
	pastes  int
	excused string // 可以不再自动送的原因，晚到的原因可以盖掉早的
	banned  string // 永久禁止自动输入：取消、收件人换会话、结果不明；谁也盖不掉
	hinted  bool   // 产品就这一份提示过人工处理：不再欠着，但不算禁投
	rev     int    // [TEAM_UPDATE] 这一批的 team_rev
	to      string // 和当时要通知的成员
}

type simRun struct {
	app     *app
	key     string
	start   time.Time
	stopped bool
	shifted bool    // 途中宿主停过、换过终端，或有东西读不出
	before  *string // 进程启动前这条请求在台账里停在哪
}

type sim struct {
	t                *testing.T
	e                *tenv
	id, w1, o1       string
	body             string
	ops              []string
	pos, switches    int
	skew             time.Duration
	msgs             map[string]*simMsg
	pending          [][]string
	run              *simRun
	bg               bool // 正在执行的是补投进程本身，不是它睡眠时插进来的用户命令
	down             bool // 宿主连不上
	stale            bool // 换过终端还没接回
	w1Stale          bool // 其中 W1 换过；[TEAM_UPDATE] 只看待投成员
	anchorMoved      bool
	rebound          bool              // 最近一次 rebind 成了
	noState          []byte            // 非空：状态文件暂时读不出，这里是原内容
	screen           string            // W1 屏幕：空串为可接收
	drifted          bool              // 换会话的重绑没成，身份对不上
	hidden           map[string][]byte // 暂时读不出的会话文件
	w1Hidden         bool
	blind            string // 读 W1 时失败的那类调用
	armed            string // 留到投递门前执行的操作
	noRecord, noRows bool   // 排队记录、台账读不出
	uninited         bool
	held             map[string]func()
	compacting       string
	violation, kind  string // kind 是失败种类，缩减时只认同一种
	log              []string
}

func (s *sim) now() time.Time { return time.Now().Add(s.skew) }

func (s *sim) fail(format string, args ...any) {
	if s.violation == "" {
		s.violation, s.kind = fmt.Sprintf(format, args...), format
	}
}

// closing 判“可以收尾了”：截止前一分钟内送到或放弃都算对。
func (s *sim) closing(m *simMsg) bool { return s.now().Sub(m.since) >= queuedMax-time.Minute }

// overdue 判“不该再输入”：要满时限，since 记得不早于产品的排队时间，误差只会偏宽。
func (s *sim) overdue(m *simMsg) bool { return s.now().Sub(m.since) >= queuedMax }

func (s *sim) disrupted() bool {
	return s.down || s.stale || s.noRecord || s.noRows || s.noState != nil || len(s.hidden) > 0 || s.blind != ""
}

// disrupt 记下正在跑的补投途中出过岔子。
func (s *sim) disrupt() {
	if s.run != nil {
		s.run.shifted = true
	}
}

func (s *sim) command(args []string, waiter *simRun) string {
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: s.e.repoRoot, st: newStore()}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	a.spawn = func(_ string, args []string) error { s.pending = append(s.pending, args); return nil }
	if waiter != nil {
		waiter.app, a.poll = a, time.Millisecond
		before := s.delivery(waiter.key)
		waiter.before = &before
	}
	outer := s.bg
	s.bg = waiter != nil
	err := a.dispatch(args)
	a.unlockAll()
	s.bg = outer
	out := buf.String()
	s.log = append(s.log, fmt.Sprintf("  $ %s → %v\n%s", strings.Join(args, " "), err, out))
	switch args[0] {
	case "init":
		s.hinted(simUpdate, out)
	case "send":
		key := simReqRE.FindString(out)
		if i := slices.Index(args, "--resend"); i >= 0 {
			key = args[i+1]
		}
		s.hinted(key, out)
	}
	if m := s.msgs[simUpdate]; m != nil && s.pendingStep() {
		m.banned = "结果不明"
	}
	return out
}

// simKey 是派出的进程在送哪一份。
func simKey(args []string) string {
	if args[0] == "init" {
		return simUpdate
	}
	return args[slices.Index(args, "--resend")+1]
}

func (s *sim) waiting(key string) bool {
	return s.run != nil && s.run.key == key || slices.ContainsFunc(s.pending, func(a []string) bool { return simKey(a) == key })
}

// real 在读取故障之外看一眼产品落盘的东西。
func (s *sim) real(f func(a *app)) {
	rows, rec, state := s.noRows, s.noRecord, s.noState
	s.noRows, s.noRecord = false, false
	s.restoreState()
	f(&app{st: newStore().sub("rex")})
	s.noRows, s.noRecord = rows, rec
	if state != nil {
		s.breakState()
	}
}

const simBroken = "{"

func (s *sim) stateFile() string { return (&app{st: newStore().sub("rex")}).st.file(s.id) }

func (s *sim) breakState() {
	if b, err := os.ReadFile(s.stateFile()); err == nil && string(b) != simBroken {
		s.noState = b
		os.WriteFile(s.stateFile(), []byte(simBroken), 0o600)
	}
}

// restoreState 只在内容还是坏的那份时写回，免得盖掉期间写下的新状态。
func (s *sim) restoreState() {
	if b, _ := os.ReadFile(s.stateFile()); s.noState != nil && string(b) == simBroken {
		os.WriteFile(s.stateFile(), s.noState, 0o600)
	}
	s.noState = nil
}

// moveTerminal 只换一个成员的终端，进程和会话照旧。
func (s *sim) moveTerminal(block string) {
	s.e.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == block {
				b.Pid += 1000
			}
		}
	})
	s.stale = true
}

// hideSession 让这个成员的会话号读不出。
func (s *sim) hideSession(block string) {
	s.e.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == block && b.Prog != nil {
				path := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "sessions", fmt.Sprintf("%d.json", b.Prog.OwnerPID))
				if body, err := os.ReadFile(path); err == nil {
					s.hidden[path] = body
					s.w1Hidden = s.w1Hidden || block == s.w1
					os.Remove(path)
				}
			}
		}
	})
}

func (s *sim) restartHost() {
	s.e.rexRestart()
	s.e.rexRestartPids()
	s.e.t.Setenv("NAKAMA_FAKE_REX_INSTANCE", "")
	s.down, s.stale, s.anchorMoved, s.w1Stale = false, true, true, true
}

func (s *sim) rebind(extra ...string) {
	if s.down || s.noState != nil {
		return
	}
	args := append([]string{"rebind", "--team", s.id}, extra...)
	if s.anchorMoved {
		var anchor int
		s.e.rexEditState(func(st *fakeRexState) { anchor = st.Blocks[0].Pid })
		args = append(args, "--confirm-anchor", fmt.Sprintf("pid:%d", anchor))
	}
	out := s.command(args, nil)
	s.rebound = !strings.Contains(out, "ERROR")
	if s.rebound {
		s.stale, s.anchorMoved, s.w1Stale = false, false, false
	}
}

func (s *sim) editRole(key string, set map[string]any, bump bool) {
	s.e.rexTeamEdit(s.id, func(m map[string]any) {
		r := m["roles"].(map[string]any)[key].(map[string]any)
		for k, v := range set {
			r[k] = v
		}
		if bump {
			m["team_rev"] = m["team_rev"].(float64) + 1
		}
	})
}

// mustQueue：收件人只是忙、现场读得清，没送到的这一份就该有自动补投接着，不管产品派没派。
func (s *sim) mustQueue(out string) bool {
	return s.screen != "" && s.compacting == "" && !s.disrupted() && !s.uninited && !s.drifted && !s.pendingStep() && strings.Contains(out, "未投递")
}

// send 发一条给 W1 的消息；extra 是附加字段。
func (s *sim) send(extra ...string) {
	if len(s.msgs) >= 4 || s.disrupted() {
		return
	}
	before := len(s.pending)
	out := s.command(append([]string{"send", "--team", s.id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单：x", "--file", s.body, "--reply", "async"}, extra...), nil)
	req := simReqRE.FindString(out)
	if req == "" {
		return
	}
	s.msg(req).queued = len(s.pending) > before || s.mustQueue(out)
}

// newBatch 记新一批 [TEAM_UPDATE]，旧批从此不许再送。
func (s *sim) newBatch() *simMsg {
	m := &simMsg{since: s.now(), to: s.w1}
	s.real(func(a *app) {
		if team, err := a.st.load(s.id); err == nil {
			m.rev = team.TeamRev
		}
	})
	if s.pendingStep() {
		m.banned = "结果不明"
	}
	s.msgs[simUpdate] = m
	return m
}

func (s *sim) msg(key string) *simMsg {
	if s.msgs[key] == nil {
		s.msgs[key] = &simMsg{since: s.now()}
	}
	return s.msgs[key]
}

// live 是最早那条还排着的请求号。
func (s *sim) live() string {
	keys := s.owed()
	keys = slices.DeleteFunc(keys, func(k string) bool { return k == simUpdate })
	if len(keys) == 0 {
		return ""
	}
	return keys[0]
}

func (s *sim) apply(op string) {
	s.log = append(s.log, "- "+op)
	switch op {
	case "busy":
		s.screen = "busy"
		s.e.rexDraft(s.w1)
	case "idle":
		s.screen = ""
		s.e.rexDraft("")
	case "dialog":
		s.screen = "dialog"
		s.e.t.Setenv("NAKAMA_FAKE_REX_SCREEN", s.w1)
		s.e.t.Setenv("NAKAMA_FAKE_REX_SCREEN_TEXT", claudePerm)
	case "stop":
		if s.run != nil {
			s.run.stopped = true
			s.run.app.stop.Store(true)
		}
	case "down":
		s.disrupt()
		s.real(func(*app) { s.e.memberExits(s.id) })
		s.e.t.Setenv("NAKAMA_FAKE_REX_INSTANCE", "-")
		s.down = true
	case "restart":
		s.disrupt()
		s.restartHost()
	case "rebind":
		s.rebind()
	case "switch", "switchO1": // 只换会话：终端同时换了的重绑会被拒绝
		if s.disrupted() {
			return
		}
		s.disrupt()
		s.switches++
		member, block := "W1", s.w1
		if op == "switchO1" {
			member, block = "O1", s.o1
		}
		sess := fmt.Sprintf("other-%d", s.switches)
		s.e.rexSetAgent(block, sess)
		s.switched(member)
		s.rebind("--confirm-session", member+"="+sess)
		s.drifted = s.drifted || s.stale || !s.rebound
	case "term":
		s.disrupt()
		s.w1Stale = true
		s.moveTerminal(s.w1)
	case "termO1":
		s.disrupt()
		s.moveTerminal(s.o1)
	case "nosess":
		s.disrupt()
		s.hideSession(s.w1)
	case "nosessO1":
		s.disrupt()
		s.hideSession(s.o1)
	case "noscreen", "noproc": // 宿主连得上，但 W1 的屏幕或进程读不出
		s.disrupt()
		s.blind = map[string]string{"noscreen": "capture ", "noproc": " process"}[op]
	case "gate": // 下一个操作留到投递门前
		if s.pos < len(s.ops) && slices.Contains(simEnvOps, s.ops[s.pos]) {
			s.armed = s.ops[s.pos]
			s.pos++
		}
	case "stopgate": // 停止信号落在投递门上
		s.armed = "stop"
	case "nostate":
		s.disrupt()
		s.breakState()
	case "send":
		s.send()
	case "cancel", "replace":
		field := map[string]string{"cancel": "cancels", "replace": "replaces"}[op]
		if req := s.live(); req != "" && !s.disrupted() {
			s.send("--set", field+"="+req)
			s.real(func(a *app) {
				if team, err := a.st.load(s.id); err == nil {
					for _, m := range readLedger(filepath.Join(team.TaskDir, "op_x")) {
						if m.Fields[field] == req {
							s.msgs[req].banned = "取消了"
						}
					}
				}
			})
		}
	case "retry": // add / swap / drop 之后通知延后时走的派发
		if s.disrupted() || s.screen == "" {
			return
		}
		s.editRole("W1", map[string]any{"team_update_pending": true}, true)
		s.newBatch().queued = s.mustQueue("未投递")
		var buf syncBuf
		a := &app{stdout: &buf, stderr: &buf, root: s.e.repoRoot, st: newStore()}
		a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
		a.spawn = func(_ string, args []string) error { s.pending = append(s.pending, args); return nil }
		a.useRuntime("rex")
		if team, err := a.st.load(s.id); err == nil && a.spawnTeamUpdateRetry(team) {
			s.msgs[simUpdate].queued = true
		}
		a.unlockAll()
		s.log = append(s.log, "  retry → "+buf.String())
		s.hinted(simUpdate, buf.String())
	case "update":
		if s.disrupted() {
			return
		}
		s.editRole("W1", map[string]any{"team_update_pending": true}, true)
		m := s.newBatch()
		before := len(s.pending)
		out := s.command([]string{"init", "--team", s.id}, nil)
		m.queued = len(s.pending) > before || s.mustQueue(out)
	case "uninit":
		if !s.disrupted() && !s.uninited {
			s.uninited = true
			s.editRole("A1", map[string]any{"inited": false}, false)
		}
	case "hold": // 别的编组同号请求占着等待锁
		for _, key := range []string{"team-update-" + s.id, "resend-" + cmp.Or(s.live(), simReq+"000")} {
			if s.held[key] == nil {
				if rel := s.lock((&app{st: newStore().sub("rex")}).waiterLockPath(key)); rel != nil {
					s.held[key] = rel
				}
			}
		}
	case "release":
		for k, rel := range s.held {
			rel()
			delete(s.held, k)
		}
	case "norecord":
		s.disrupt()
		s.noRecord = true
	case "noledger":
		s.disrupt()
		s.noRows = true
	case "readable":
		s.noRecord, s.noRows, s.blind, s.w1Hidden = false, false, "", false
		s.restoreState()
		for path, body := range s.hidden {
			if _, err := os.Stat(path); err != nil {
				os.WriteFile(path, body, 0o644)
			}
			delete(s.hidden, path)
		}
	case "compact":
		if s.compacting == "" && !s.disrupted() {
			s.real(func(a *app) {
				team, err := a.st.load(s.id)
				if err != nil {
					return
				}
				if key, err := a.lockKey(*team.role("W1").Identity); err == nil {
					s.compacting = filepath.Join(ltRoot(), "locks", key)
					os.MkdirAll(s.compacting, 0o700)
				}
			})
		}
	case "uncompact":
		if s.compacting != "" {
			os.RemoveAll(s.compacting)
			s.compacting = ""
		}
	case "tick":
		s.skew += time.Minute
	case "tick31m":
		s.skew += 31 * time.Minute
	case "tick24h":
		s.skew += 24 * time.Hour
	case "tickedge": // 只给固定序列用：进到最后一分钟，还没到产品提前停投的 queuedMargin
		s.skew += queuedMax - queuedMargin - 15*time.Second
	case "delivered": // 只给固定序列用：到这里该已经送到，免得什么都没送也算过
		if !slices.ContainsFunc(slices.Collect(maps.Values(s.msgs)), func(m *simMsg) bool { return m.pastes > 0 }) {
			s.fail("该送到的没有送到")
		}
	case "run":
		if s.run != nil || len(s.pending) == 0 {
			return
		}
		args := s.pending[0]
		s.pending = s.pending[1:]
		run := &simRun{key: simKey(args), start: s.now(), shifted: s.disrupted()}
		s.run = run
		out := s.command(args, run)
		s.run = nil
		s.ended(run, out)
	}
}

// hinted：产品明说了这一份登记不上、要人工处理，不再算欠着自动送；别的消息照欠。
func (s *sim) hinted(key, out string) {
	if key != "" && (strings.Contains(out, "排队记录写入失败") || strings.Contains(out, "排队记录读不出")) {
		s.msg(key).hinted = true
	}
}

// switched：有成员换了会话，还没送到的都转人工（O1 是发件人，W1 也是 [TEAM_UPDATE] 的待投成员）。
// 收件人换会话是永久禁投；发件人换会话只决定还要不要自动送。
func (s *sim) switched(member string) {
	for _, m := range s.msgs {
		switch {
		case m.pastes > 0:
		case member == "W1":
			m.banned = cmp.Or(m.banned, simSwitched)
		default:
			m.excused = "发件人换了会话"
		}
	}
}

// ended 判断补投进程退出得有没有道理：没送到就得有检查器认得的原因。
func (s *sim) ended(run *simRun, out string) {
	m := s.msgs[run.key]
	if s.pendingStep() {
		return
	}
	// 有人换了会话、现场又读得清：记录该清掉，不能留到接回后再派。
	// 过期的记录除外：按设计留到下次接回，提示一次人工补投后删掉。
	clear := !run.stopped && !s.down && !s.noRecord && !s.noRows && s.noState == nil && len(s.hidden) == 0 && s.blind == ""
	if m != nil && run.key != simUpdate && clear && !s.closing(m) && (m.banned == simSwitched || strings.HasSuffix(m.excused, simSwitched)) {
		var err error
		s.real(func(a *app) { _, err = os.Stat(a.queuedPath(s.id, run.key)) })
		if err == nil && !s.waiting(run.key) {
			s.fail("%s 有人换了会话，进程退出后记录还留着：%s", run.key, strings.TrimSpace(out))
		}
	}
	if m == nil || m.pastes > 0 || m.excused != "" || m.banned != "" || m.hinted || s.closing(m) || run.key != simUpdate && s.unsure(run.key) {
		return
	}
	switch {
	case run.key == simUpdate && s.uninited: // 有成员没就绪，这批按换批放弃
		m.excused = "有成员未初始化"
	// 收尾时还读不到或没接回，记录得留着。[TEAM_UPDATE] 只看待投的 W1，也不看台账。
	case s.down || s.stale && (run.key != simUpdate || s.w1Stale) || s.blind != "" || s.noRecord || s.noState != nil || s.w1Hidden || len(s.hidden) > 0 && run.key != simUpdate || s.noRows && run.key != simUpdate:
	case run.stopped && !run.shifted:
		m.excused = "用户停掉了等待"
	case !run.stopped && s.now().Sub(run.start) >= 30*time.Minute: // 途中出过岔子但已经恢复的，照样算等满
		m.excused = "等满了"
	case run.shifted:
	case s.waiting(run.key): // 换代或另有进程接手
	default:
		s.fail("%s 的补投进程无故退出：%s", run.key, strings.TrimSpace(out))
	}
}

// next 在补投进程内部插入下一个操作。
func (s *sim) next(allowed []string) bool {
	if s.pos >= len(s.ops) || allowed != nil && !slices.Contains(allowed, s.ops[s.pos]) {
		return false
	}
	op := s.ops[s.pos]
	s.pos++
	s.apply(op)
	return true
}

func (s *sim) paste(block, text string) {
	if s.bg && s.run.stopped {
		s.fail("收到停止后仍输入：%.80s", text)
	}
	if s.bg && s.uninited && block != s.w1 {
		s.fail("后台补投给别的成员输入了内容（%s）：%.80s", block, text)
	}
	key := simReqRE.FindString(text)
	notice := simRevRE.FindStringSubmatch(text)
	if notice != nil {
		key = simUpdate
	}
	if key == "" {
		return
	}
	var m *simMsg
	if key == simUpdate {
		m = s.msgs[key]
		rev, _ := strconv.Atoi(notice[1])
		switch {
		case m == nil:
			s.fail("没有待发的 [TEAM_UPDATE] 却输入了：%.80s", text)
			return
		case block != m.to:
			s.fail("[TEAM_UPDATE] 输入给了别人（%s）", block)
			return
		case rev < m.rev: // 只换终端的重绑会抬高 team_rev，所以只认更小的是旧批
			s.fail("输入了旧一批 [TEAM_UPDATE]（team_rev=%d，现在这批 %d）", rev, m.rev)
			return
		}
	} else {
		m = s.msg(key)
		if block != s.w1 {
			s.fail("%s 输入给了别人（%s）", key, block)
		}
		if s.bg {
			s.resent(key)
		}
	}
	m.pastes++
	switch {
	case m.pastes > 1:
		s.fail("%s 输入了 %d 次", key, m.pastes)
	case s.bg && m.banned != "":
		s.fail("%s 已禁投（%s）仍自动输入", key, m.banned)
	case s.bg && s.overdue(m):
		s.fail("%s 超过 24 小时仍自动输入", key)
	}
}

// resent：后台只送自己那一条，且启动前它得还是未送达；上次中断留下的在途行也算结果不明。
func (s *sim) resent(req string) {
	var before string
	if s.run.before != nil {
		before = *s.run.before
	} else { // 进程还没启动，台账现在的样子就是启动前的
		before = s.delivery(req)
	}
	switch {
	case req != s.run.key:
		s.fail("补投 %s 的进程输入了 %s", s.run.key, req)
	case before != "" && before != "NOT_SENT":
		s.fail("%s 原来是 %s，后台又输入", req, before)
	}
}

// delivery 是请求在台账里末行的投递结果，没有这条时为空。
func (s *sim) delivery(req string) (d string) {
	s.real(func(a *app) {
		if team, err := a.st.load(s.id); err == nil {
			if m := lastRow(filepath.Join(team.TaskDir, "op_x"), req); m != nil {
				d = m.Delivery
			}
		}
	})
	return d
}

// unsure：台账末行是结果不明，按约定转人工，不再自动送。
func (s *sim) unsure(req string) bool { return s.delivery(req) == "UNKNOWN" }

// pendingStep：编组有结果不明的步骤（[TEAM_UPDATE] 投递途中出事），人工 resolve 之前什么都不自动送。
func (s *sim) pendingStep() (yes bool) {
	s.real(func(a *app) {
		if team, err := a.st.load(s.id); err == nil {
			yes = team.Pending != nil
		}
	})
	return yes
}

// owed 是还该自动送到的。
func (s *sim) owed() (out []string) {
	if s.pendingStep() {
		return nil
	}
	for key, m := range s.msgs {
		if m.queued && m.pastes == 0 && m.excused == "" && m.banned == "" && !m.hinted && !s.closing(m) && (key == simUpdate || !s.unsure(key)) {
			out = append(out, key)
		}
	}
	slices.Sort(out)
	return out
}

// lock 占住等待锁；正在跑的补投进程已经占着时返回 nil。
func (s *sim) lock(path string) func() {
	os.MkdirAll(filepath.Dir(path), 0o700)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		s.t.Fatalf("占锁 %s：%v", path, err)
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil
	}
	return func() { f.Close() }
}

func (s *sim) check() {
	for _, key := range s.owed() {
		req := key
		if key == simUpdate {
			req = ""
		}
		var err error
		s.real(func(a *app) { _, err = os.Stat(a.queuedPath(s.id, req)) })
		if !s.waiting(key) && errors.Is(err, fs.ErrNotExist) {
			s.fail("%s 还没送到，没人在等，记录也没了", key)
		}
	}
	dir := filepath.Dir((&app{st: newStore().sub("rex")}).waiterLockPath("x"))
	locks, _ := filepath.Glob(filepath.Join(dir, "*"))
	held := map[string]bool{}
	for k := range s.held {
		held[(&app{st: newStore().sub("rex")}).waiterLockPath(k)] = true
	}
	for _, path := range locks {
		if held[path] {
			continue
		}
		if f, err := os.Open(path); err == nil {
			if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); errors.Is(err, syscall.EWOULDBLOCK) {
				s.fail("锁没放开：%s", filepath.Base(path))
			}
			f.Close()
		}
	}
}

// settle 收场：环境恢复正常，宿主再换一次终端后接回，把派出的进程跑完；欠着的都该送到。
func (s *sim) settle() {
	s.ops, s.pos, s.armed = nil, 0, ""
	for _, op := range []string{"release", "readable", "uncompact", "idle"} {
		s.apply(op)
	}
	if s.uninited {
		return // 还得用户处理后重跑 init，不自动送
	}
	s.restartHost()
	s.apply("rebind")
	for i := 0; len(s.pending) > 0 && i < 20 && s.violation == ""; i++ {
		s.apply("run")
		s.check()
	}
	for _, key := range s.owed() {
		s.fail("%s 一切恢复并接回后仍没送到", key)
	}
}

var simCount int

// simulate 在全新的编组上执行一遍 ops。
func simulate(t *testing.T, ops []string) (violation, kind string, log []string) {
	simCount++ // 子用例重名会带上 #，临时目录路径随之被截断
	t.Run(fmt.Sprintf("seq%d", simCount), func(t *testing.T) {
		e, id := rexUpInit(t)
		t.Setenv("REX_BLOCK", "")
		s := &sim{t: t, e: e, id: id, w1: rexPane(e, id, "W1"), o1: rexPane(e, id, "O1"), body: filepath.Join(e.root, "draft.md"), ops: ops,
			msgs: map[string]*simMsg{}, held: map[string]func(){}, hidden: map[string][]byte{}}
		os.WriteFile(s.body, []byte("正文\n"), 0o644)
		swap(t, &recoverWait, time.Millisecond)
		swap(t, &waiterPoll, time.Millisecond)
		swap(t, &waitNow, s.now)
		swap(t, &waitSleep, func(d time.Duration) {
			s.skew += max(d, time.Second)
			if s.run != nil && !s.next(nil) {
				s.skew += 5 * time.Minute // 操作用完：快进到放弃
			}
		})
		swap(t, &restHook, func(stage string) {
			if s.run == nil {
				return
			}
			if stage == "waiter-busy" { // 这个循环用真实睡眠，假时钟在这里走
				s.skew += 10 * time.Second
				if !s.next(simEnvOps) {
					s.apply("release")
				}
				return
			}
			if s.armed != "" && (stage == "redeliver-gate" || stage == "update-gate") {
				op := s.armed
				s.armed = ""
				s.apply(op)
				return
			}
			s.next(simEnvOps)
		})
		swap(t, &fakeRexOnPaste, s.paste)
		swap(t, &fakeRexFail, func(args []string) bool {
			line := strings.Join(args, " ") + " "
			return s.blind != "" && strings.Contains(line, s.w1) && strings.Contains(line, strings.TrimLeft(s.blind, " "))
		})
		record, rows := readRecord, readLedgerBytes
		swap(t, &readRecord, func(path string) ([]byte, error) {
			if s.noRecord {
				return nil, syscall.EIO
			}
			return record(path)
		})
		swap(t, &readLedgerBytes, func(r io.Reader) ([]byte, error) {
			if s.noRows {
				return nil, syscall.EIO
			}
			return rows(r)
		})
		t.Cleanup(func() {
			for _, rel := range s.held {
				rel()
			}
		})
		for s.pos < len(s.ops) && s.violation == "" {
			op := s.ops[s.pos]
			s.pos++
			s.apply(op)
			s.check()
		}
		if s.violation == "" {
			s.settle()
		}
		violation, kind, log = s.violation, s.kind, s.log
	})
	return violation, kind, log
}

// simSequence 先让一条排上队，随机部分才有东西可打断。
func simSequence(seed int64) []string {
	r := rand.New(rand.NewSource(seed))
	ops := [][]string{{"busy", "send"}, {"busy", "update"}, {"hold", "busy", "send"}}[r.Intn(3)]
	for range 4 + r.Intn(12) {
		ops = append(ops, simOps[r.Intn(len(simOps))])
	}
	return ops
}

// shrink 反复删掉删了仍以同一种原因失败的操作，删到一个也删不动为止。
func shrink(t *testing.T, ops []string, kind string) []string {
	for again := true; again; {
		again = false
		for i := 0; i < len(ops); {
			less := slices.Delete(slices.Clone(ops), i, i+1)
			if _, k, _ := simulate(t, less); k == kind {
				ops, again = less, true
				continue
			}
			i++
		}
	}
	return ops
}

// simCorpus 是把改过的旧问题改回去后缩出来的最短序列，常规运行固定重放；随机种子另外探新的组合。
var simCorpus = []string{
	"busy,send,restart,run",                 // 只换终端就删记录
	"busy,send,noscreen,run,gate",           // 最后一眼读不到就删记录
	"busy,send,run,stopgate,idle",           // 停止后仍输入
	"hold,busy,send,run",                    // 同号锁被占着就悄悄退出
	"busy,send,nosessO1,run",                // 会话号读不出当成换了人
	"busy,update,run,idle,compact",          // 等到空闲后又忙了就放弃
	"hold,busy,retry",                       // 换批时锁被占着就没人接
	"busy,uninit,retry,run,idle",            // 有成员没就绪时后台顺带初始化
	"busy,send,tickedge,idle,run,delivered", // 截止前最后一分钟送到不算过期
}

func TestQueuedRandom(t *testing.T) {
	if replay := os.Getenv("NAKAMA_FUZZ_OPS"); replay != "" {
		v, _, log := simulate(t, strings.Split(replay, ","))
		t.Log(strings.Join(log, "\n"))
		if v != "" {
			t.Fatal(v)
		}
		return
	}
	for _, c := range simCorpus {
		if v, _, log := simulate(t, strings.Split(c, ",")); v != "" {
			t.Fatalf("%s\n重放：NAKAMA_FUZZ_OPS='%s'\n%s", v, c, strings.Join(log, "\n"))
		}
	}
	n := int64(14)
	if v, err := strconv.ParseInt(os.Getenv("NAKAMA_FUZZ_SEEDS"), 10, 64); err == nil {
		n = v
	}
	for seed := int64(1); seed <= n; seed++ {
		ops := simSequence(seed)
		if v, kind, _ := simulate(t, ops); v != "" {
			short := shrink(t, ops, kind)
			v, _, log := simulate(t, short)
			t.Fatalf("种子 %d：%s\n重放：NAKAMA_FUZZ_OPS='%s'\n原始：NAKAMA_FUZZ_OPS='%s'\n%s", seed, v, strings.Join(short, ","), strings.Join(ops, ","), strings.Join(log, "\n"))
		}
	}
}
