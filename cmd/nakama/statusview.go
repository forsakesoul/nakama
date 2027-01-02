package main

// status、status --json 与 attention 共用的只读采集：一次读成结构化视图，再由文本或 JSON 呈现。
// 依赖 a.st / a.rt 的值必须在采集时算完：eachRuntime 返回后它们会复原。

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
)

type statusOpts struct {
	autoCompact bool // 执行 long-task contract 判定自动压缩（attention 不需要）
	screens     bool // 读屏判断成员是否在等用户答复（多出宿主调用，只有 attention 打开）
}

type teamView struct {
	TeamID    string        `json:"team_id"`
	Number    int           `json:"number,omitempty"` // 短编号
	Runtime   string        `json:"runtime"`
	Phase     string        `json:"phase"`
	TeamRev   int           `json:"team_rev"`
	CWD       string        `json:"cwd"`
	Anchor    anchorView    `json:"anchor"`
	Handoff   string        `json:"handoff"` // none | pending | delivered | unknown
	Members   []memberView  `json:"members"`
	Retired   []retiredView `json:"retired"`
	TaskDir   taskDirView   `json:"task_dir"`
	Tasks     []taskReport  `json:"tasks"`
	Inbox     *inboxReport  `json:"inbox"`
	Pending   *pendingView  `json:"pending"`
	RebindPen bool          `json:"rebind_pending"`
	// 以下两项只在 status --repo 时检查，否则为 null。
	Closed    *bool           `json:"closed"`
	Attention []repoAttention `json:"attention"`

	// UnreadTasks 是台账读不出的任务；"." 指任务目录本身。
	UnreadTasks []string `json:"unread_tasks,omitempty"`

	team *Team
}

type anchorView struct {
	Pane    string `json:"pane"`
	Binding string `json:"binding"`
	cwd     string
}

type memberView struct {
	Key         string       `json:"key"`
	Role        string       `json:"role"`
	Name        string       `json:"name"`
	Pane        *string      `json:"pane"`
	Engine      string       `json:"engine"`
	Inited      bool         `json:"inited"`
	Stale       bool         `json:"stale"`
	Status      string       `json:"status"`
	Binding     string       `json:"binding"`
	TeamUpdate  bool         `json:"team_update_pending"`
	Context     contextView  `json:"context"`
	IdleMinutes *int         `json:"idle_minutes"`
	Cold        bool         `json:"cold"`
	Compacting  string       `json:"compacting"` // none | active | stuck | unreadable
	Compactions *int         `json:"native_compactions_seen"`
	AutoCompact *autoCompact `json:"auto_compact"`
	LaunchDrift []string     `json:"launch_drift"`
	Stalled     *stalledView `json:"stalled"`
	PaneClosed  *bool        `json:"pane_closed"`    // 按 reopen 的关闭证据；读不到或未检查为 null
	Rest        *Rest        `json:"rest,omitempty"` // 收起状态；收起时 status=unknown、binding=unverified
	// Background：status 仍为 working，但成员停在提示符、只剩后台命令。
	Background bool `json:"background,omitempty"`

	closedHint  bool
	closedEmpty bool // 已关闭且 reopen 只因没有记录会话而拒绝

	reading  ctxReading
	drift    []string
	own      bool
	longTask []string
	blocked  []lateBlock // 台账为 SENT、投递后才被 hook 拒绝
	awaiting bool
	maybe    bool // blocked 且引擎认不出对话框：可能在等授权
	wait     waitReason
	unproven bool // 面板收到的事件对不上已核实的身份，复查完之前按待核对显示
	observed runtime.Agent
}

// gone：按 paneClosedMark 的证据确认 pane 已关闭；文本、JSON 与 attention 共用这一次判定。
func (m memberView) gone() bool { return m.PaneClosed != nil && *m.PaneClosed }

type contextView struct {
	Used      *int    `json:"used"`
	Window    *int    `json:"window"`
	Percent   *int    `json:"percent"`
	Threshold int     `json:"threshold"`
	Over      bool    `json:"over"`
	Reason    *string `json:"reason"`
}

type stalledView struct {
	Req     string `json:"req"`
	Minutes int    `json:"minutes"`
	since   time.Time
}

type retiredView struct {
	Key    string `json:"key"`
	Name   string `json:"name"`
	Pane   string `json:"pane"`
	Engine string `json:"engine"`
	Op     string `json:"op"`
}

type taskDirView struct {
	Path  *string `json:"path"`
	State string  `json:"state"` // ok | missing | not_dir | none
	Files *int    `json:"files"`
	Bytes *int64  `json:"bytes"`
	tasks int
}

type inboxReport struct {
	Inbound      int         `json:"inbound"`
	Open         []inboxItem `json:"open"`
	Revoked      []inboxItem `json:"revoked,omitempty"`
	Unreconciled []inboxItem `json:"unreconciled"`
	// 指针：没有问题时字段整个不出现。
	LedgerProblem *ledgerProblem `json:"ledger_problem,omitempty"`
}

type inboxItem struct {
	Req   string `json:"req"`
	From  string `json:"from"`
	To    string `json:"to"`
	title string
}

type pendingView struct {
	Step     string `json:"step"`
	Role     string `json:"role"`
	Delivery string `json:"delivery"`
}

func intPtr(n int) *int { return &n }

func ageText(d time.Duration) string {
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	case d >= 2*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}
	return fmt.Sprintf("%dm", int(d/time.Minute))
}
func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// collectTeam 只读；单个 agent get 失败按 unknown 继续。
func (a *app) collectTeam(t *Team, o statusOpts) *teamView {
	v := &teamView{
		TeamID: t.TeamID, Number: a.numberOf(t.TeamID), Runtime: a.runtimeName(), Phase: t.Phase, TeamRev: t.TeamRev, CWD: t.CWD,
		Anchor:  anchorView{Pane: t.Anchor.PaneID, Binding: a.rebindAnchorBinding(t), cwd: t.Anchor.CWD},
		Handoff: a.handoffState(t), Members: []memberView{}, Retired: []retiredView{}, Tasks: []taskReport{},
		RebindPen: t.RebindPending != nil, team: t,
	}
	v.Members = a.collectMembers(t, o)
	for _, x := range t.Retired {
		v.Retired = append(v.Retired, retiredView{Key: fmt.Sprintf("%s%d", strings.ToUpper(x.Role[:1]), x.Instance), Name: x.Name, Pane: x.Pane, Engine: x.Engine, Op: x.Op})
	}
	v.TaskDir = taskDirView{Path: strPtr(t.TaskDir), State: "none"}
	if st := taskDirState(t); st != "" {
		v.TaskDir.State = st
	} else if t.TaskDir != "" {
		tasks := a.visibleTasks(t, a.listTasks(t))
		var files int
		var size int64
		for _, k := range tasks {
			files, size = files+k.files, size+k.size
		}
		v.TaskDir.State, v.TaskDir.Files, v.TaskDir.Bytes, v.TaskDir.tasks = "ok", &files, &size, len(tasks)
		v.Tasks = append(v.Tasks, a.visibleTaskReports(t)...)
		v.UnreadTasks = a.visibleUnread(t)
		v.Inbox = a.inboxReport(t)
	}
	if p := t.Pending; p != nil {
		v.Pending = &pendingView{Step: p.Step, Role: p.Role, Delivery: p.Delivery}
	}
	return v
}

// collectMembers 按成员顺序返回。Rex 一次查询要起多个 CLI 进程，同组成员并发采集（最多 4 个）；
// collectMember 只读、不输出，唯一会写 app 的 callerPane 须在并发前求好。
func (a *app) collectMembers(t *Team, o statusOpts) []memberView {
	names := t.members()
	out := make([]memberView, len(names))
	limit := 1
	if a.isRex() {
		limit = 4
		a.callerPane()
	}
	slots := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i, rn := range names {
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-slots; wg.Done() }()
			out[i] = a.collectMember(t, rn, o)
		}()
	}
	wg.Wait()
	return out
}

func backgroundText() string { return L("后台命令还在跑") }

func (a *app) collectMember(t *Team, rn string, o statusOpts) memberView {
	r, kind := t.role(rn), kindOf(rn)
	m := memberView{Key: rn, Role: kind, Name: r.Name, Pane: strPtr(string(r.Pane)), Engine: r.Engine, Inited: r.Inited, Stale: r.Stale,
		Status: "unknown", TeamUpdate: r.TeamUpdate, Compacting: "none", LaunchDrift: []string{}}
	// status 只读：生命周期 status 取自记录 pane 的观测；binding 说明记录身份是否仍有效（bound/candidate/unverified）。
	label, obs := "unverified", runtime.Agent{}
	// 收起的成员 pane 里没有引擎是预期状态：不按它报 resumable、stalled 或 closed；pane 确证关闭时仍按关闭报。
	if r.Rest != nil {
		m.Rest = r.Rest
	}
	if r.Rest == nil || r.Pane != "" && a.paneState(t, string(r.Pane), recordedTerminal(r)) == paneClosed {
		label, obs = a.rebindRoleBinding(r)
	}
	m.Binding, m.observed = label, obs
	if obs.Status != "" {
		m.Status = obs.Status
	}
	if label == "bound" {
		p := a.observeProcess(r)
		m.drift = launchDrift(r, kind, p)
		m.LaunchDrift = append(m.LaunchDrift, launchDriftCodes(r, kind, p)...)
	}
	m.PaneClosed = a.paneClosedMark(t, r, label)
	m.closedHint = m.gone() && rejoinBlocker(t, rn) == ""
	if m.gone() {
		m.Rest = nil
	}
	m.closedEmpty = m.gone() && teamRejoinBlocker(t) == "" && noSession(r)
	// 本角色终端：调用方 pane 即记录 pane，且该 pane 上仍是冻结身份（防 pane 被另一会话复用）。
	m.own = label == "bound" && string(r.Pane) == a.callerPane()
	a.deriveMember(t, rn, &m)
	if o.autoCompact && (kind == "owner" || kind == "advisor") {
		if a.isOrca() {
			// Orca 首版不宣告自动压缩：读不到原生 transcript，也不执行 long-task contract 探测。
			m.AutoCompact = &autoCompact{State: "disabled", Reason: strPtr("orca_unsupported")}
		} else {
			ac, dirs := autoCompactDecide(r, kind, t.CWD, a.runtimeName(), m.own, m.reading.bgJob)
			m.AutoCompact, m.longTask = ac, dirs
		}
	}
	if o.screens && obs.PaneID != "" {
		m.awaiting, m.maybe, m.wait = a.approvalReason(identOf(obs), m.Status)
	}
	return m
}

// deriveMember 重算只由本地文件和时间决定的字段，不问宿主：用量、压缩、闲置、停滞、迟到拦截。
// 用到 m 已有的观测（Binding、Status、observed）。
func (a *app) deriveMember(t *Team, rn string, m *memberView) {
	r, kind := t.role(rn), kindOf(rn)
	m.reading = a.contextUsage(r, m.observed)
	threshold := roleThreshold(r, kind) // 只读一次配置：OVER 与 WARN 不会因中途改阈值而不一致
	m.Context = m.reading.view(threshold)
	// 只有 codex 与 agy 的记录解析会数压缩；刚压缩完没有用量读数时计数仍然有效。
	m.Compactions = nil
	if k := m.reading.kind; k == "codex" || k == "agy" {
		m.Compactions = intPtr(m.reading.nativeCompactions)
	}
	m.Compacting = a.compactionMark(r)
	m.Background = false
	if m.Compacting == "none" && m.Binding == "bound" && m.Status == "working" && r.Identity != nil {
		o := m.observed
		o.Status = m.Status
		m.Background = a.rexShellIdle(r, o, *r.Identity)
	}
	// 压缩中、工作中的记录 mtime 不代表闲置
	m.IdleMinutes, m.Cold = nil, false
	if m.Compacting == "none" && r.Identity != nil && (m.Status == "idle" || m.Status == "done") {
		if n, cold, ok := m.reading.idle(r.Identity.Kind, time.Now()); ok {
			m.IdleMinutes, m.Cold = &n, cold
		}
	}
	// 停滞：空闲可靠的 Worker/Advisor 带着未结请求停下，且不在压缩窗口内；只提示，不自动投递。
	m.Stalled = nil
	if g, ok := parseEngine(r.Engine); ok && m.Compacting == "none" && stallEligible(kind, m.Status, m.Binding, "", g.caps().idle) {
		now := time.Now()
		if req, d, ok := a.stalledFor(t, rn, m.reading.mtime, now); ok {
			m.Stalled = &stalledView{Req: req, Minutes: int(d / time.Minute), since: now.Add(-d)}
		}
	}
	m.blocked = a.lateBlocks(t, rn, m.reading.path)
}

// paneClosedMark：绑定成立或可接回说明 pane 还在，不必再问宿主。
func (a *app) paneClosedMark(t *Team, r *Role, label string) *bool {
	closed := false
	if label == "bound" || label == "resumable" {
		return &closed
	}
	if r.Pane == "" || a.isOrca() {
		return nil
	}
	switch a.paneState(t, string(r.Pane), recordedTerminal(r)) {
	case paneClosed:
		closed = true
	case paneUnreadable:
		return nil
	}
	return &closed
}

func (a *app) inboxReport(t *Team) *inboxReport {
	v, exists := a.summarizeInbox(t, a.visibleRows)
	if !exists {
		return nil
	}
	items := func(ms []message) []inboxItem {
		out := []inboxItem{}
		for _, r := range ms {
			out = append(out, inboxItem{Req: r.Req, From: r.From, To: r.To, title: r.Title})
		}
		return out
	}
	out := &inboxReport{Inbound: v.inbound, Open: items(v.open), Unreconciled: items(v.unreconciled)}
	if len(v.revoked) > 0 {
		out.Revoked = items(v.revoked)
	}
	if v.problem != (ledgerProblem{}) {
		out.LedgerProblem = &v.problem
	}
	return out
}

func inboxProblemText(p ledgerProblem) string {
	if p.Unreadable {
		return L("收件箱台账读不出，跨编组请求的状态可能不准")
	}
	return fmt.Sprintf(L("收件箱台账有 %d 行用不了（首个在第 %d 行），跨编组请求的状态可能不准"), p.BadLines, p.FirstLine)
}

// renderTeam 把视图按固定文本输出；WARN 写 stderr 且位置固定（合并输出时顺序也不变）。
func (a *app) renderTeam(v *teamView) {
	t := v.team
	phase := v.Phase
	if !a.named() {
		phase += " runtime=" + a.runtimeName()
	}
	a.outf(L("== 编组 %s（phase=%s）==\n"), a.idWithNumber(v.TeamID), phase)
	a.outf("anchor=%s cwd=%s binding=%s\n", v.Anchor.Pane, v.Anchor.cwd, v.Anchor.Binding)
	a.outf("protocol_sha256=%s\n", t.ProtocolVersion)
	switch v.Handoff {
	case "unknown":
		a.outf("%s\n", fmt.Sprintf(L("交接：结果不明（UNKNOWN）；核对 Owner 后运行 nakama resolve --team %s --delivered|--not-delivered"), v.TeamID))
	case "pending":
		a.outf("%s\n", L("交接：待投（READY 后由 init 投递首个任务）"))
	case "delivered":
		a.outf("%s\n", L("交接：已投"))
	}
	allClosed := len(v.Members) > 0 && !slices.ContainsFunc(v.Members, func(m memberView) bool { return !m.gone() })
	candidate := v.Anchor.Binding == "candidate" && t.anchorRebindable(allClosed)
	resumable := false
	for _, m := range v.Members {
		candidate = candidate || m.Binding == "candidate" && !m.gone() // 关闭的成员只能 reopen
		resumable = resumable || m.Binding == "resumable"
		a.renderMember(v.TeamID, m)
	}
	for _, x := range v.Retired {
		a.outf("  retired %s name=%s pane=%s engine=%s op=%s\n", x.Key, x.Name, x.Pane, x.Engine, x.Op)
	}
	a.renderStuck(v)
	switch v.TaskDir.State {
	case "missing", "not_dir":
		a.outf("  task_dir=%s %s\n", t.TaskDir, v.TaskDir.State)
		if v.TaskDir.State == "missing" {
			a.warnf(L("任务目录 %s 已丢失：台账与消息正文无法恢复，send 不可用；运行 `%s init --team %s` 重建空目录后用新的 task_id 继续。任何活跃编组的任务目录都不要直接 rm，只经 clean 命令。"), t.TaskDir, a.cliPrefix(), t.TeamID)
		} else {
			a.warnf(L("任务目录 %s 存在但不是真实目录（或其项目目录已不在），send 不可用；请人工核对。任何活跃编组的任务目录都不要直接 rm，只经 clean 命令。"), t.TaskDir)
		}
	case "ok":
		a.outf("  task_dir=%s tasks=%d files=%d size=%s\n", t.TaskDir, v.TaskDir.tasks, *v.TaskDir.Files, humanSize(*v.TaskDir.Bytes))
		a.renderTasks(v)
	}
	// Rex 未决恢复期间只给对账提示，不再给一键恢复或 candidate 的预检提示（N1）。
	rexResuming := v.Pending != nil && (v.Pending.Step == "rex_resume" || v.Pending.Step == reopenStep)
	if candidate && !rexResuming {
		a.outf(L("  提示：存在 candidate（同 pane/kind 的候选，不保证可重绑）：可能需要显式 rebind --team %s，请先 --preflight 核对；status 不改动状态。\n"), t.TeamID)
	}
	if resumable && !rexResuming {
		a.outf(L("  提示：Rex 重启后成员 block 为空闲 shell，可用冻结会话接回：在编组任一 block 用 Nakama 管理菜单 b，或命令面板 Nakama: rebind（会先只读预检再接回）；命令行：%s rebind --team %s\n"), a.cliPrefix(), t.TeamID)
	}
	if p := v.Pending; p != nil {
		a.outf("  pending: step=%s delivery=%s\n", p.Step, p.Delivery)
		if p.Step == reopenStep {
			a.outf(L("  成员 %s 的 reopen 未确认：运行 %s reopen %s --member %s 对账，不会重发命令。\n"), p.Role, a.cliPrefix(), t.TeamID, p.Role)
		} else if p.Step == "rex_resume" {
			a.warnf(L("存在未确认的 Rex 恢复（role=%s）：不重发。"), p.Role)
			a.outf(L("  到该 block 核对；确认已恢复则重跑 nakama rebind --team %s 对账，未恢复则手工完成恢复后重跑。\n"), t.TeamID)
		} else if p.Delivery == "UNKNOWN" || p.Delivery == "NOT_SENT" {
			role := p.Role
			if role == "" {
				role = "?"
			}
			if !a.named() {
				a.warnf(L("存在未确认副作用（role=%s step=%s delivery=%s）：先读取该成员的屏幕人工核对，不重发。")+"%s", role, p.Step, p.Delivery, a.readHint(t.role(p.Role)))
			} else {
				a.warnf(L("存在未确认副作用（role=%s step=%s delivery=%s）：先 herdr agent get/read 人工核对，不重发。"), role, p.Step, p.Delivery)
			}
			if resolvable[p.Step] {
				a.outf(L("  人工核对后用 nakama resolve --team %s --delivered 或 --not-delivered 处理。\n"), t.TeamID)
			}
		}
	}
}

// renderStuck 给卡住的压缩锁一段处理步骤；只给指引，锁由人删。
func (a *app) renderStuck(v *teamView) {
	var locks []string
	for _, m := range v.Members {
		if m.Compacting != "stuck" {
			continue
		}
		id := *v.team.role(m.Key).Identity
		key, err := a.lockKey(id)
		if err != nil {
			continue
		}
		if _, since, err := a.compactionState(id); err == nil {
			locks = append(locks, fmt.Sprintf("    %s: mtime=%d rmdir %s", m.Key, since.Unix(), posixQuote(filepath.Join(ltRoot(), "locks", key))))
		}
	}
	if len(locks) == 0 {
		return
	}
	a.outf(L(`  压缩锁超过 10 分钟没放开（compaction-stuck）。超时本身不是删锁的理由。
    先认准当前这次请求：在 %s/*/request.json 里找 lock 等于下面路径的，取 created_at 最新的一份（历次请求写的是同一路径，旧的不算数）
    下面全部成立才删：
      1. 它旁边的 state.json 是 phase=blocked 且 lock_released=false
      2. pgrep -fl 'compact.py run' 里没有进程指向 lock 相同的请求
      3. 同一会话在它的 created_at 之后有新增的原生压缩记录，收件人现在仍是这个会话
      4. 下面锁的 mtime 不晚于它的 created_at
    - 全部成立：运行下面的 rmdir（非空会失败，失败就停）；后台还在等的会自动送达，没有后台在补投的才用 --resend
    - 控制器还在或仍在压缩：等待，不动锁
    - 换了会话：按身份漂移处理，不删锁、不补投
    - 其他情况（最新一份是 restore_sent 或别的阶段、读不到、锁比它新）：归属不明，不删锁，告诉用户
`), ltRoot())
	a.outf("%s\n", strings.Join(locks, "\n"))
}

func (a *app) renderMember(teamID string, m memberView) {
	pane := "?"
	if m.Pane != nil {
		pane = *m.Pane
	}
	upd := ""
	if m.TeamUpdate {
		upd = " team_update=pending"
	}
	for _, d := range m.drift {
		upd += " " + d
	}
	ctx := m.reading.format(m.Context.Over)
	if m.Role == "worker" && m.reading.nativeCompactions >= 2 {
		ctx += fmt.Sprintf(" native_compactions_seen=%d", m.reading.nativeCompactions)
	}
	if m.IdleMinutes != nil {
		ctx += idleText(*m.IdleMinutes, m.Cold)
	}
	mark := map[string]string{"active": " compacting", "stuck": " compaction-stuck", "unreadable": " compaction=unreadable"}[m.Compacting]
	ac := ""
	if m.AutoCompact != nil {
		ac = m.AutoCompact.String()
	}
	stall := ""
	if s := m.Stalled; s != nil {
		stall = fmt.Sprintf(" stalled=%dm", s.Minutes)
		if slices.ContainsFunc(m.blocked, func(b lateBlock) bool { return b.Req == s.Req }) {
			a.warnf(L("成员 %s 空闲 %dm 仍未回报请求 %s：这条投递后被 UserPromptSubmit hook 拦下，成员没有收到。"), m.Key, s.Minutes, s.Req)
		} else {
			a.warnf(L("成员 %s 空闲 %dm 仍未回报请求 %s：可补发 CONTEXT_RESUME 或询问进度（不会自动投递）。"), m.Key, s.Minutes, s.Req)
		}
	}
	if rest := m.Rest; rest != nil {
		label := map[string]string{restStopping: L("收起中"), restRested: L("已收起"), restWaking: L("恢复中")}[rest.Phase]
		stall += fmt.Sprintf(" %s %s", label, ageText(phaseAge(rest)))
	}
	if m.Background {
		stall += " " + backgroundText()
	}
	if why := aliasReason(m.Engine); why != "" && a.isRex() && a.restAutoSettings().Enabled {
		stall += " " + why
	}
	a.outf("  %-7s %-3s name=%s pane=%s engine=%s inited=%t stale=%t status=%s binding=%s%s %s%s%s%s\n", m.Role, m.Key, m.Name, pane, m.Engine, m.Inited, m.Stale, m.Status, m.Binding, upd, ctx, mark, ac, stall)
	for _, b := range m.blocked {
		a.warnf(L("成员 %s 的会话记录显示 %s 投递后被 UserPromptSubmit hook 拦下（台账仍为 SENT）：%s"), m.Key, b.Req, b.action)
	}
	if m.closedHint {
		a.outf(L("          pane 已关闭，续接原会话：%s reopen %s --member %s\n"), a.cliPrefix(), teamID, m.Key)
	}
	if m.closedEmpty {
		a.outf("%s", L("          pane 已关闭，没有记录会话：只能替换（swap / drop），Owner 则重建编组\n"))
	}
	if len(m.longTask) > 0 {
		a.outf("          long_task=%s\n", strings.Join(m.longTask, ","))
	}
	// 调用方自己的 OVER 另写到 stderr：Owner/Advisor 常用 grep 过滤 stdout，会把本角色行一起滤掉（#42）。
	if m.Context.Over && m.Role != "worker" && m.own {
		a.warnf(L("本角色 %s 已到整理阈值（%s%s）：派单后只剩等待或到其他安全停点时，在本轮按协议整理上下文。"), m.Key, ctx, ac)
	}
}

func (a *app) renderUnread(names []string) {
	for _, name := range names {
		switch name {
		case ".":
			a.outf("  %s\n", L("任务目录读不出"))
		case unreadHidden:
			a.outf("  %s\n", L("有任务记录读不出来"))
		default:
			a.outf("  task %s: %s\n", name, L("台账读不出"))
		}
	}
}

func (a *app) renderTasks(v *teamView) {
	a.renderUnread(v.UnreadTasks)
	for _, r := range v.Tasks {
		a.outf("  task %s: messages=%d open=%d\n", r.Name, r.Messages, r.Open)
		// 和停滞判定同一个来源：只有本轮有效、还没送到的回报才提示在等谁。
		var said answers
		if rows := a.reads.rows(filepath.Join(v.team.TaskDir, r.Name)); slices.ContainsFunc(r.Items, func(x reportItem) bool { return x.State == "NOT_SENT" && finalReport(x.msg) }) {
			last, order, delivered := indexLedger(rows)
			said.read(r.Name, rows, last, order, delivered)
		}
		for _, it := range r.Items {
			a.outf("    %-8s %s %s→%s %s\n", it.State, it.Req, it.From, it.To, it.Title)
			it.hint = a.replyPendingHint(v, r, said, it)
			if it.hint != "" {
				a.outf("      %s\n", it.hint)
			}
		}
	}
	if b := v.Inbox; b != nil {
		a.outf("  inbox: inbound=%d open=%d unreconciled=%d\n", b.Inbound, len(b.Open), len(b.Unreconciled))
		if p := b.LedgerProblem; p != nil {
			a.outf("    %s\n", inboxProblemText(*p))
		}
		for _, r := range b.Open {
			a.outf("    WAITING %s→%s %s %s\n", r.From, r.To, r.Req, r.title)
		}
		for _, r := range b.Revoked {
			a.outf(L("    REVOKED %s→%s %s %s（授权已撤销，不再需要答复）\n"), r.From, r.To, r.Req, r.title)
		}
		for _, r := range b.Unreconciled {
			a.outf("    UNRECONCILED %s %s\n", r.From, r.Req)
		}
	}
}

// replyPendingHint 把“回报已写好、还没送到”说清楚，免得看的人续接或重派；其余条目原样返回。
// 结果不明、被 hook 拦下的照原提示。只用已采到的成员状态、台账行和现有锁探测。
func (a *app) replyPendingHint(v *teamView, r taskReport, said answers, it reportItem) string {
	req := it.msg.Fields["responds_to"]
	q := said.asked[req]
	if it.State != "NOT_SENT" || it.Settled || q == nil || !slices.Contains(q.pending, it.Req) || !slices.ContainsFunc(r.Items, func(x reportItem) bool {
		return x.Req == req && x.State == "WAITING"
	}) {
		return it.hint
	}
	if hookRejection(a.reads.rows(filepath.Join(v.team.TaskDir, r.Name)), it.Req) != nil {
		return it.hint
	}
	state := L("状态读不到")
	for _, m := range v.Members {
		switch {
		case m.Key != it.To:
		case m.Compacting == "stuck":
			state = L("压缩卡住")
		case m.Compacting == "active":
			state = L("压缩中")
		case m.Status == "working":
			state = L("忙")
		case m.Status == "idle" || m.Status == "done":
			state = L("空闲")
		}
	}
	// 普通 status 不读屏，在等答复只能取台账里记下的投递原因。
	if reason, _, _ := strings.Cut(it.msg.Note, " "); reason == "awaiting_user" {
		state = L("上次投递时在等答复")
	}
	if flockHeld(a.attemptLockPath(v.team.TeamID, it.Req)) || a.resendHeld(v.team.TeamID, it.Req) {
		// 后台在等也过不了卡住的锁：不放开就一直投不出去。
		if tt, key, _ := a.recipient(v.team, it.msg); tt != nil && tt.role(key) != nil && a.compactionMark(tt.role(key)) == "stuck" {
			return fmt.Sprintf(L("%s 对 %s 的回报还没送到 %s，卡在收件人的压缩锁：按 status --team %s 里给 %s 的步骤放开后，后台会自动送达，不用补发；不要重新派活。"), it.From, req, it.To, tt.TeamID, key)
		}
		return fmt.Sprintf(L("%s 对 %s 的回报还没送到 %s（%s）：后台会自动补投；不用补发 CONTEXT_RESUME，也不要重新派活。"), it.From, req, it.To, state)
	}
	if flockHeld(a.waiterLockPath("resend-" + it.Req)) {
		return fmt.Sprintf(L("%s 对 %s 的回报还没送到 %s（%s），认不出后台是不是在给本组补投；不要重新派活。"), it.From, req, it.To, state) + it.hint
	}
	return fmt.Sprintf(L("%s 对 %s 的回报还没送到 %s（%s），后台没有在补投；不要重新派活。"), it.From, req, it.To, state) + it.hint
}

// statusRepoLine 输出一个同仓编组的摘要行。只读；近似字段在行内标明，放在行尾。
func (a *app) statusRepoLine(t *Team) {
	owner, pane, st := "-", "?", "unknown"
	if r := t.role(ownerKey); r != nil {
		owner, pane = r.Name, string(r.Pane)
		if _, o := a.rebindRoleBinding(r); o.Status != "" {
			st = o.Status
		}
	}
	latest, request := "-", "?"
	tasks := a.visibleTasks(t, a.listTasks(t))
	if len(tasks) > 0 {
		sort.SliceStable(tasks, func(i, j int) bool { return tasks[i].mod.After(tasks[j].mod) })
		latest = tasks[0].name
		for _, row := range a.visibleRows(t, readLedger(filepath.Join(t.TaskDir, latest))) {
			if row.From == ownerKey && row.Fields["reply"] != "" {
				request = row.Title
			}
		}
	}
	open := 0
	for _, r := range a.visibleTaskReports(t) {
		open += r.Open
	}
	inbox, _ := a.summarizeInbox(t, a.visibleRows)
	a.outf("repo team=%s phase=%s o1=%s pane=%s status=%s task=%s open=%d inbound=%d inbound_open=%d inbound_unreconciled=%d last_request=%s(approx)\n",
		a.idWithNumber(t.TeamID), t.Phase, owner, pane, st, latest, open, inbox.inbound, len(inbox.open), len(inbox.unreconciled), request)
}
