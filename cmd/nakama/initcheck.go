package main

// 初始化和 [TEAM_UPDATE] 提交后同样核对会话记录（#314）：Claude 的 UserPromptSubmit hook 拦下它们时，
// 宿主仍报告提交成功。判断与补按沿用 hookblock.go、hookpress.go。

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// promptBody 去掉记录里粘贴内容的外层标记。
func promptBody(text string) string {
	text = strings.TrimLeft(text, "\n")
	if m := pastedOpenRe.FindString(text); m != "" {
		text = text[len(m):]
		if i := strings.LastIndex(text, "\n</pasted_content"); i >= 0 {
			text = text[:i]
		}
	}
	return strings.TrimSpace(text)
}

// promptCheck 是一次初始化类提交的记录基准；nil 表示没有记录可核对（不是 Claude）。
type promptCheck struct {
	probe hookProbe
	lines int
	ident Ident // 定位记录用的身份，session 可能是提交后才补全的
}

// noticeState 是提交前记录里关于本实例这条通知的结论。
type noticeState int

const (
	noticeNew      noticeState = iota // 没见过，包括还没有记录文件
	noticeBlocked                     // 只见过拒绝
	noticeReceived                    // 已经接收
	noticeUnsure                      // 判断不了：记录不止一份、打不开、读出错或末行残缺
)

// newPromptCheck 须在输入门内、Submit 之前调用。同一次读取回答两件事：seen 认得的输入此前是什么结论，
// 以及本次提交从哪里往后核。分两次读，中间由用户按回车送达的那行两边都看不到。
// 记录文件要到第一条输入有了结论才出现，事后再定位。
func newPromptCheck(r *Role, prompt string, seen func(string) bool) (*promptCheck, noticeState) {
	if g, ok := parseEngine(r.Engine); !ok || g.kind() != "claude" {
		return nil, noticeNew
	}
	want := promptBody(prompt)
	c := &promptCheck{probe: hookProbe{match: func(body string) bool { return body == want }}, lines: strings.Count(prompt, "\n")}
	paths := claudeRecords(r, *r.Identity, nil)
	switch {
	case len(paths) == 0:
		return c, noticeNew
	case len(paths) > 1:
		return c, noticeUnsure
	}
	// 末行可能正在写：隔一小会儿重读两次。
	for try := 0; ; try++ {
		state := c.read(paths[0], seen)
		if state != noticeUnsure || try == 2 {
			return c, state
		}
		rereadHook()
		sleepFor(recordRereadGap)
	}
}

// read 从头读一遍记录，并把提交后的核对起点定在最后一个完整行之后。
func (c *promptCheck) read(path string, seen func(string) bool) noticeState {
	f, err := os.Open(path)
	if err != nil {
		return noticeUnsure
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return noticeUnsure
	}
	c.probe.path, c.probe.info, c.probe.off = path, st, 0
	in := bufio.NewReaderSize(f, 64<<10)
	state := noticeNew
	for {
		line, n, err := readRecordLine(in)
		if err != nil && err != io.EOF {
			return noticeUnsure
		}
		if text, refused, _, ok := promptRecord(line); ok && seen(promptBody(text)) {
			if !refused {
				return noticeReceived
			}
			state = noticeBlocked
		}
		if err != nil {
			if n > 0 {
				return noticeUnsure
			}
			return state
		}
		c.probe.off += int64(n)
	}
}

// recordProven：宿主报停滞或超时，而只看一眼记录已经认出本条被接收（peek 下 SENT 只来自接收行）。
// check 为 nil 的 SENT 不是记录证明。
func recordProven(c *promptCheck, verdict string, kind runtime.SubmitKind) bool {
	return c != nil && verdict == "SENT" && (kind == runtime.SubmitStalled || kind == runtime.SubmitTimeout)
}

// receiptOutdated：凭会话记录认定接收之后、记 Inited 或清 TeamUpdate 之前，用冻结身份（连同提交后补全的会话）
// 再核一次宿主现况。记录只证明提交时那个会话收到了。认收的会话随本次保存固定为角色身份，之后不再从空值补；
// 核不过也固定，否则 resolve 会把后来的会话当首次补全。返回 ""、receiptChanged 或 receiptUnreadable。
// check 为 nil（没有记录可查的引擎）不核。
func (a *app) receiptOutdated(r *Role, c *promptCheck, verdict string) string {
	if c == nil || verdict != "SENT" {
		return ""
	}
	o, ok := a.rt.Agent(a.addr(r))
	if c.ident.Session != "" {
		id := c.ident
		r.Identity = &id
	}
	switch {
	case ok && sameTarget(c.ident, identOf(o)):
		return ""
	case !ok || onlyMissing(c.ident, identOf(o)):
		return receiptUnreadable
	}
	return receiptChanged
}

const (
	receiptChanged    = "changed"
	receiptUnreadable = "unreadable"
)

// receiptHint 说明 receiptOutdated 之后怎么办，只写走得通的路：初始化阶段 swap 会被拒绝，Owner 不能替换或移除，
// 最后一个 Worker 不能移除。
func (a *app) receiptHint(t *Team, rn, why string, update bool) string {
	r, cli := t.role(rn), a.cliPrefix()
	if why == receiptUnreadable {
		return fmt.Sprintf(L("%s 的会话记录显示收到过，但现在读不全它的身份，不能据此收尾；不要重发。稍后到该 pane 核对：收到过运行 %s resolve --team %s --delivered，没收到用 --not-delivered 后重跑 init。"), r.Name, cli, t.TeamID)
	}
	kind, n := kindOf(rn), rn[1:]
	next := fmt.Sprintf(L("%s down --team %s 解散编组后重建"), cli, t.TeamID)
	switch {
	case kind == "owner":
	case update && t.changeAllowed():
		next = fmt.Sprintf(L("%s swap --team %s --role %s --instance %s 替换它"), cli, t.TeamID, kind, n)
	case kind == "advisor" || len(t.membersOf(kind)) > 1:
		next = fmt.Sprintf(L("%s drop --team %s --role %s --instance %s 移除它后重跑 init"), cli, t.TeamID, kind, n)
	}
	return fmt.Sprintf(L("%s 的会话记录显示收到过，但它之后换了会话，不能据此收尾；不要重发。在该 pane 切回会话 %s，再运行 %s resolve --team %s --delivered。切不回就运行 %s resolve --team %s --not-delivered，再运行 %s。"), r.Name, r.Identity.Session, cli, t.TeamID, cli, t.TeamID, next)
}

// confirmPrompt 返回 SENT、UNKNOWN 或 NOT_SENT（被拦且补按后仍未接收）。peek 只看一眼，不等待也不补按。
func (a *app) confirmPrompt(c *promptCheck, t *Team, rn string, peek bool) string {
	if c == nil {
		return "SENT"
	}
	r := t.role(rn)
	deadline := time.Now().Add(hookProbeWait)
	quiet := 0
	c.ident = *r.Identity
	for {
		p := &c.probe
		if p.path == "" {
			// 有的宿主要到第一条输入之后才上报 session。
			if c.ident.Session == "" {
				if o, ok := a.rt.Agent(string(r.Pane)); ok {
					if filled, ok := fillSession(c.ident, identOf(o)); ok {
						c.ident = filled
					}
				}
			}
			if path := claudeRecord(r, c.ident, nil); path != "" {
				if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() {
					p.path, p.info = path, st
				}
			}
		}
		whole := true // 末行没写完时它可能正是那次拒绝
		if p.path != "" {
			accepted, blocked, state := p.tally()
			whole = state != recordPartial
			switch {
			case accepted:
				return "SENT"
			case state == recordBroken:
				return "UNKNOWN"
			case blocked > 0 && peek:
				return "NOT_SENT"
			case blocked > 0:
				return a.pressPrompt(c, t, rn, deadline)
			}
		}
		if peek {
			return "UNKNOWN"
		}
		// 没有结论：只有还是原来那个成员、已经停下、读到的输入框确实是空的，才算没有 hook 拦过。
		// 有记录时连看两次，等它落盘。
		if whole && a.stoppedEmpty(c.ident) {
			if quiet++; quiet > 1 || p.path == "" {
				return "SENT"
			}
		} else {
			quiet = 0
		}
		if a.interrupted() || !time.Now().Before(deadline) {
			return "UNKNOWN"
		}
		sleepFor(min(max(a.poll, 100*time.Millisecond), time.Until(deadline)))
	}
}

// stoppedEmpty 报告 id 这个成员是否停着且输入框为空；空框按输入门的标准认，认不出、读不到都算否。
func (a *app) stoppedEmpty(id Ident) bool {
	o, ok := a.rt.Agent(id.PaneID)
	return ok && (o.Status == "idle" || o.Status == "done") && sameTarget(id, identOf(o)) && a.composerVeto(id) == ""
}

// noticeRead 读记录认结论，newPromptCheck 只经由它：任何凭旧记录认定已收的出口都先过 lastCheck，
// 不过就当没认出，veto 是原因。
func (a *app) noticeRead(r *Role, prompt string, seen func(string) bool) (c *promptCheck, state noticeState, veto string) {
	c, state = newPromptCheck(r, prompt, seen)
	if state == noticeReceived {
		if veto = a.lastCheck(r, time.Time{}, state); veto != "" {
			state = noticeNew
		}
	}
	return c, state, veto
}

// lastCheck 是读完记录之后、紧贴提交（或认定已收）的最后一次检查：读记录要扫全份、遇残行还会等着重读，
// 之前查过的停止、期限、许可、身份和输入框这段时间都可能变。宿主读取全部在前，许可、期限和停止最后查，
// 查完直接提交。已接收的不提交，不查输入框和忙态。
//
// agent_working：用户刚按回车重新提交时，hook 给出结论之前记录里还没有接收行、框也是空的，只看得出
// 成员在工作，这时再粘贴就是第二份。Rex 的提交本来就拒绝，这里让别的宿主也一样。
func (a *app) lastCheck(r *Role, until time.Time, state noticeState) string {
	if state != noticeReceived {
		if why := a.composerVeto(*r.Identity); why != "" {
			return why
		}
	}
	o, ok := a.rt.Agent(a.addr(r))
	switch {
	case !ok || !sameTarget(*r.Identity, identOf(o)):
		return "identity_changed"
	case state == noticeBlocked && o.Status == "working":
		return "agent_working"
	}
	if why := a.guardRefusal(); why != "" {
		return why
	}
	if !until.IsZero() && !time.Now().Before(until) || !a.submitBy.IsZero() && !waitNow().Before(a.submitBy) {
		return "timeout"
	}
	if a.interrupted() {
		return "interrupted"
	}
	return ""
}

// pressPrompt 是被拦之后的补按与结算，次数和复核同普通消息；截止沿用核对开始时定下的那个。
func (a *app) pressPrompt(c *promptCheck, t *Team, rn string, deadline time.Time) string {
	base := c.ident
	p := hookPress{key: rn, base: base, before: c.probe, lines: c.lines, deadline: deadline.Round(0)}
	pressed := a.pressResidue(p, func(rx rex.Runtime, row string) bool {
		cur, err := a.st.load(t.TeamID)
		if err != nil {
			return false
		}
		r := cur.role(rn)
		if r == nil || r.Identity == nil || r.Stale || r.Rest != nil || !rosterMatches(base, *r.Identity) {
			return false
		}
		if accepted, blocked, state := p.before.tally(); accepted || state != recordClean || blocked != 1 {
			return false
		}
		return a.pressHeld(p.limited(rx).Memoized(), p, r, row, func() bool { return a.guardRefusal() == "" })
	})
	delivery, _ := a.settlePress(p, pressed)
	return delivery
}

// sameNotice 认同一实例收过的初始化或同一版 [TEAM_UPDATE]：正文里的映射可能已经变了，不要求逐字相同。
func sameNotice(t *Team, key, first string) func(string) bool {
	self, rules := strings.TrimSpace(selfLine(t, key)), "rules --team "+t.TeamID+"\n"
	return func(body string) bool {
		return strings.HasPrefix(body, first) && strings.Contains(body, self) && strings.Contains(body+"\n", rules)
	}
}

// initNotice、updateNotice 认记录里本实例的初始化、本版的 [TEAM_UPDATE]。
func initNotice(t *Team, rn, prompt string) func(string) bool {
	first, _, _ := strings.Cut(prompt, "=")
	return sameNotice(t, rn, first+"=")
}

func updateNotice(t *Team, rn string) func(string) bool {
	return sameNotice(t, rn, fmt.Sprintf("[TEAM_UPDATE] team_rev=%d\n", t.TeamRev))
}

// unsureNotice 是判断不了此前收没收过时给人的说明。
func (a *app) unsureNotice(t *Team, rn string) string {
	return fmt.Sprintf(L("%s 的会话记录读不出、读不全或不止一份，判断不了此前是否收到过；未发送。到它的 pane %s 核对，记录恢复正常后重跑 %s init --team %s。"),
		rn, string(t.role(rn).Pane), a.cliPrefix(), t.TeamID)
}

// blockedHint 说明被拦下的正文还在输入框里，两种处理都不会送第二份。
func (a *app) blockedHint(t *Team, rn string) string {
	r := t.role(rn)
	return fmt.Sprintf(L("到 %s 的 pane %s 查看拦截原因并处理。被拦下的正文还留在输入框里：在那里按回车送达后重跑 %s init --team %s（认出已收到，不重发）；或按 Ctrl-U 清空后重跑（重新发送）。"),
		rn, string(r.Pane), a.cliPrefix(), t.TeamID)
}
