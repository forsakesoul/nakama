package main

// status --repo 给 Owner 看的各任务进度：全部由台账与已有的只读判定推出，不写任何文件。

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type taskProgress struct {
	Rework        *int          `json:"rework"`
	ReviewsFailed *int          `json:"reviews_failed"`
	Review        *string       `json:"review"` // not_started | pending | failed | blocked | passed
	Open          []openRequest `json:"open"`
	LastReport    *lastReport   `json:"last_report"`
}

type openRequest struct {
	Req    string  `json:"req"`
	Member string  `json:"member"`
	State  string  `json:"state"` // WAITING | BLOCKED | PAUSED | SENDING | UNKNOWN | NOT_SENT
	Since  *string `json:"since"`

	from string // 请求方
}

type lastReport struct {
	Req   string  `json:"req"`
	From  string  `json:"from"`
	Title string  `json:"title"`
	At    *string `json:"at"`
}

type repoAttention struct {
	Kind   string  `json:"kind"`
	Reason *string `json:"reason"`
	Member *string `json:"member"`
	Req    *string `json:"req"`
	Since  *string `json:"since"`
}

var reviewNames = [...]string{
	reviewNone:    "not_started",
	reviewPending: "pending",
	reviewFailed:  "failed",
	reviewBlocked: "blocked",
	reviewPassed:  "passed",
}

// callerIsMember 报告调用 pane 能否确认是某个编组的 Worker 或 Advisor。
// 须在按 --team 绑定运行时之前调用：判断用的是调用者自己的宿主。这是分工约定而非安全边界，确认不了就照常显示。
func (a *app) callerIsMember() bool {
	st, rt, done, h, stderr := a.st, a.rt, a.callerDone, a.callerH, a.stderr
	defer func() { a.st, a.rt, a.callerDone, a.callerH, a.stderr = st, rt, done, h, stderr }()
	a.stderr = io.Discard
	if a.selectHost() != nil {
		return false
	}
	pane := a.callerPane()
	if pane == "" {
		return false
	}
	for _, id := range a.st.findByPane(pane) {
		t, err := a.st.load(id)
		if err != nil {
			continue
		}
		for _, key := range t.members() {
			r := t.role(key)
			if kindOf(key) == "owner" || string(r.Pane) != pane || r.Identity == nil {
				continue
			}
			obj, msg := a.verifyIdentity(t, key, r.Identity, false)
			if msg == "" {
				return true
			}
			// 仅会话变了（如清空会话后）仍是这个成员。
			if _, ok := fillSession(*r.Identity, identOf(obj)); ok {
				return true
			}
			if _, ok := sessionDrift(t, key, *r.Identity, obj); ok {
				return true
			}
		}
	}
	return false
}

// repoTeam 是一个同仓编组的进度视图。
type repoTeam struct {
	closed   bool
	working  bool
	activity time.Time
	text     string // 编组行与各任务行；已关闭的编组只留读取错误
}

// repoProgress 给视图补上进度字段，并返回读不出的任务（任务名 → 原因）与任务目录层面的问题。
func (a *app) repoProgress(view *teamView) (problems map[string]string, mods map[string]time.Time, dirProblem string) {
	t := view.team
	if len(view.Members) > 0 && !slices.ContainsFunc(view.Members, func(m memberView) bool { return !m.gone() }) {
		closed := true
		view.Closed = &closed
	} else if slices.ContainsFunc(view.Members, func(m memberView) bool { return m.PaneClosed != nil && !*m.PaneClosed }) {
		view.Closed = new(bool)
	}
	view.Attention = []repoAttention{}
	for _, it := range pendingItems(a.attentionFor(view)) {
		view.Attention = append(view.Attention, repoAttention{Kind: it.Kind, Reason: it.Reason, Member: it.Member, Req: it.Req, Since: it.Since})
	}

	problems, mods = map[string]string{}, map[string]time.Time{}
	switch view.TaskDir.State {
	case "missing":
		return problems, mods, L("任务目录缺失")
	case "not_dir":
		return problems, mods, L("任务目录不是目录")
	}
	tasks, err := a.listTasksChecked(t)
	if err != nil {
		dirProblem = L("任务目录读取失败")
	}
	files, err := a.rulesFor(t)
	if err != nil {
		files = nil
	}
	known := map[string]taskReport{}
	for _, r := range view.Tasks {
		known[r.Name] = r
	}
	reports := []taskReport{}
	for _, k := range a.visibleTasks(t, tasks) {
		mods[k.name] = k.mod
		sub := filepath.Join(t.TaskDir, k.name)
		rows, problem, sending := a.readProgressLedger(t, sub, k.name)
		rows = a.visibleRows(t, rows)
		r, ok := known[k.name]
		if !ok {
			r = taskReport{Name: k.name, Items: []reportItem{}}
		}
		p := &taskProgress{}
		if problem != "" {
			problems[k.name] = problem
		} else if f, ok := taskStatus(files, sub, rows); ok {
			review := reviewNames[f.review]
			p.Rework, p.ReviewsFailed, p.Review = &f.rework, &f.failed, &review
		}
		if len(rows) > 0 {
			var moot map[string]bool
			if problem == "" {
				moot = mootRows(rows)
			}
			p.Open, p.LastReport = a.openRequests(t, rows, sending, moot), latestReport(rows)
		}
		// 用不了的行里可能正是未结请求，读到零条不能当作没有。
		if problem != "" && len(p.Open) == 0 {
			p.Open = nil
		}
		r.Progress = p
		reports = append(reports, r)
	}
	view.Tasks = reports
	return problems, mods, dirProblem
}

// readTaskLedger 返回可用的台账行；problem 非空表示台账缺失、读不出或有用不了的行。不带原始行内容。
func readTaskLedger(sub, task string) (rows []message, problem string) {
	path := filepath.Join(sub, ledgerName)
	rows, diags, broken := readOwnedLedger(path, task)
	switch {
	case broken != "":
		return nil, L("台账读不出")
	case len(diags) > 0:
		line, why, _ := strings.Cut(strings.TrimPrefix(diags[0], path+":"), " ")
		return rows, fmt.Sprintf(L("台账有 %d 行无法使用（首个在第 %s 行：%s）"), len(diags), line, why)
	case len(rows) == 0:
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			return nil, L("台账缺失")
		}
		return nil, L("台账为空")
	}
	return rows, ""
}

// readProgressLedger 读任务台账。有未送达的请求时，先探测其尝试锁再重读整份台账：探测时锁已空闲的请求，
// 重读里必有终态。sending 是探测时仍在发送的请求。
func (a *app) readProgressLedger(t *Team, sub, task string) (rows []message, problem string, sending map[string]bool) {
	rows, problem = readTaskLedger(sub, task)
	last, order, _ := indexLedger(rows)
	sending, reread := map[string]bool{}, false
	for _, req := range order {
		if m := last[req].message; isOpenable(m) && unsent(m) {
			sending[req], reread = flockHeld(a.attemptLockPath(t.TeamID, req)), true
		}
	}
	if reread {
		if a.hookAfterProbe != nil {
			a.hookAfterProbe()
		}
		rows, problem = readTaskLedger(sub, task)
	}
	return rows, problem, sending
}

// isOpenable：要求答复且不是恢复控制的消息，才可能列为未结请求。
func isOpenable(m message) bool {
	return m.Fields["reply"] != "" && !(m.Fields["status"] == "" && m.Fields["resumes"] != "")
}

func unsent(m message) bool { return m.Delivery == "NOT_SENT" || m.Delivery == "UNKNOWN" }

// rowTime 取消息实际送达那一行的时间；重投追加的尾行不改变它。
func rowTime(rows []message, m ledgerMessage) string {
	if m.deliveredFrom > 0 {
		return rows[m.deliveredFrom-1].At
	}
	return m.At
}

func (a *app) openRequests(t *Team, rows []message, sending, moot map[string]bool) []openRequest {
	last, order, delivered := indexLedger(rows)
	out := []openRequest{}
	for _, req := range order {
		m := last[req]
		if !isOpenable(m.message) || moot[req] {
			continue
		}
		state, since := "WAITING", rowTime(rows, m)
		if isCross(m.To) {
			if state = a.crossState(t, m.message); state == "BLOCKED" {
				since = crossReportTime(t, req, m.To)
			}
		} else {
			state, _ = replyStateResume(req, last, delivered, state, func(_ string, row ledgerMessage) { since = rowTime(rows, row) })
		}
		if state == "WAITING" && unsent(m.message) {
			if m.Delivery == "NOT_SENT" && !requestLive(rows, m.message) {
				continue
			}
			state, since = m.Delivery, m.At
			// 再探测一次：第一次探测之后才开始的发送（新请求、改投）也算发送中。
			if sending[req] || flockHeld(a.attemptLockPath(t.TeamID, req)) {
				state = "SENDING"
			}
		}
		if slices.Contains([]string{"WAITING", "BLOCKED", "PAUSED", "SENDING", "UNKNOWN", "NOT_SENT"}, state) {
			out = append(out, openRequest{Req: req, Member: m.To, State: state, Since: strPtr(since), from: m.From})
		}
	}
	return out
}

func crossReportTime(t *Team, req, from string) (at string) {
	dir, err := inboxDir(t, false)
	if err != nil {
		return ""
	}
	for _, r := range inboxLatest(readLedger(dir)) {
		if r.From == from && r.Delivery == "SENT" && r.Fields["responds_to"] == req && r.Fields["status"] == "BLOCKED" {
			at = r.At
		}
	}
	return at
}

// latestReport 按有效送达顺序取组内最后一条带 status 的消息；发给别组的答复不算。
func latestReport(rows []message) *lastReport {
	_, _, delivered := indexLedger(rows)
	for i := len(delivered) - 1; i >= 0; i-- {
		if m := delivered[i]; m.Fields["status"] != "" && !crossRow(m.message) {
			return &lastReport{Req: m.Req, From: m.From, Title: m.Title, At: strPtr(rowTime(rows, m))}
		}
	}
	return nil
}

// sinceText 是起算时刻到现在的粗略时长。
func sinceText(at *string, now time.Time) string {
	t, err := time.Parse(time.RFC3339, deref(at))
	if err != nil {
		return L("时长未知")
	}
	switch d := max(now.Sub(t), 0); {
	case d < time.Hour:
		return fmt.Sprintf(L("%d 分钟"), int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf(L("%d 小时"), int(d/time.Hour))
	default:
		return fmt.Sprintf(L("%d 天"), int(d/(24*time.Hour)))
	}
}

func openText(o openRequest, now time.Time) string {
	var s string
	team, key := splitCross(o.Member)
	switch {
	case o.State == "SENDING":
		s = fmt.Sprintf(L("正在发给 %s"), o.Member)
	case o.State == "UNKNOWN":
		s = fmt.Sprintf(L("发给 %s 的投递结果待核对"), o.Member)
	case o.State == "NOT_SENT":
		s = fmt.Sprintf(L("发给 %s 的请求待补投"), o.Member)
	case isCross(o.Member) && o.State == "WAITING":
		s = fmt.Sprintf(L("等编组 %s 的 %s 回复"), team, key)
	case isCross(o.Member):
		s = fmt.Sprintf(L("编组 %s 的 %s 受阻，等 %s 处理"), team, key, o.from)
	case o.State == "PAUSED":
		s = fmt.Sprintf(L("%s 暂停，等 %s 处理"), o.Member, o.from)
	case o.State == "BLOCKED":
		s = fmt.Sprintf(L("%s 受阻，等 %s 处理"), o.Member, o.from)
	default:
		s = fmt.Sprintf(L("等 %s 回报"), o.Member)
	}
	return fmt.Sprintf(L("%s：%s，已 %s"), o.Req, s, sinceText(o.Since, now))
}

func progressHead(p *taskProgress) string {
	if p.Review == nil {
		return L("轮次与审查未知")
	}
	state := reviewState(slices.Index(reviewNames[:], *p.Review))
	return fmt.Sprintf(L("%s；审查累计未过 %d 次，%s"), roundText(lang(), *p.Rework), *p.ReviewsFailed, reviewText(lang(), state))
}

// settled：审查通过且没有未结请求。只用来排到末尾，不等于任务结束。
func settled(p *taskProgress) bool {
	return p.Review != nil && *p.Review == "passed" && p.Open != nil && len(p.Open) == 0
}

// renderRepoTeam 在原有编组行之下写各任务进度。
func (a *app) renderRepoTeam(view *teamView) repoTeam {
	problems, mods, dirProblem := a.repoProgress(view)
	out := repoTeam{closed: view.Closed != nil && *view.Closed}
	out.working = slices.ContainsFunc(view.Members, func(m memberView) bool { return m.Binding == "bound" && m.Status == "working" })
	for _, at := range mods {
		if at.After(out.activity) {
			out.activity = at
		}
	}
	var buf bytes.Buffer
	stdout := a.stdout
	a.stdout = &buf
	defer func() { a.stdout = stdout }()
	if out.closed {
		if dirProblem != "" {
			a.outf(L("已关闭编组 %s：%s\n"), view.TeamID, dirProblem)
		}
		if b := view.Inbox; b != nil && b.LedgerProblem != nil {
			a.outf(L("已关闭编组 %s：%s\n"), view.TeamID, inboxProblemText(*b.LedgerProblem))
		}
		for _, r := range view.Tasks {
			if why := problems[r.Name]; why != "" {
				a.outf(L("已关闭编组 %s 任务 %s：%s\n"), view.TeamID, r.Name, why)
			}
		}
		out.text = buf.String()
		return out
	}

	a.statusRepoLine(view.team)
	if dirProblem != "" {
		a.outf("  %s\n", dirProblem)
	}
	if b := view.Inbox; b != nil && b.LedgerProblem != nil {
		a.outf("  %s\n", inboxProblemText(*b.LedgerProblem))
	}
	tasks := slices.Clone(view.Tasks)
	slices.SortStableFunc(tasks, func(x, y taskReport) int {
		if sx, sy := settled(x.Progress), settled(y.Progress); sx != sy {
			if sx {
				return 1
			}
			return -1
		}
		return mods[y.Name].Compare(mods[x.Name])
	})
	now := time.Now()
	for _, r := range tasks {
		p := r.Progress
		head := progressHead(p)
		if why := problems[r.Name]; why != "" {
			head = fmt.Sprintf(L("%s；%s"), why, head)
		}
		switch {
		case settled(p):
			head = fmt.Sprintf(L("%s；审查已通过，无未结请求"), head)
		case p.Open != nil && len(p.Open) == 0:
			head = fmt.Sprintf(L("%s；无未结请求"), head)
		}
		a.outf(L("  任务 %s：%s\n"), r.Name, head)
		for _, o := range p.Open {
			a.outf("    %s\n", openText(o, now))
		}
		if l := p.LastReport; l != nil {
			a.outf(L("    最近回报：%s「%s」\n"), l.From, l.Title)
		}
	}
	for _, it := range view.Attention {
		line := it.Kind
		if it.Reason != nil && it.Kind != "stalled" { // 停滞的原因就是时长，后面已经写了
			line += "(" + *it.Reason + ")"
		}
		for _, s := range []*string{it.Member, it.Req} {
			if s != nil {
				line += " " + *s
			}
		}
		if it.Since != nil {
			line = fmt.Sprintf(L("%s，已 %s"), line, sinceText(it.Since, now))
		}
		a.outf(L("  需关注：%s\n"), line)
	}
	out.text = buf.String()
	return out
}

// printRepoTeams：有成员在干活的编组在前，其余按最近活动倒序；已关闭的只留错误并给出数量。
func (a *app) printRepoTeams(teams []repoTeam) {
	slices.SortStableFunc(teams, func(x, y repoTeam) int {
		if x.working != y.working {
			if x.working {
				return -1
			}
			return 1
		}
		return y.activity.Compare(x.activity)
	})
	closed := 0
	for _, t := range teams {
		a.outf("%s", t.text)
		if t.closed {
			closed++
		}
	}
	if closed > 0 {
		a.outf(L("另有 %d 个编组的成员 pane 已全部关闭，未列出。\n"), closed)
	}
}
