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

// newPromptCheck 须在输入门内、Submit 之前调用。同一次读取回答两件事：seen 认得的输入此前有没有被接收
// （accepted；只见拒绝则 blocked），以及本次提交从哪里往后核。分两次读，中间由用户按回车送达的那行两边都看不到。
// 记录文件要到第一条输入有了结论才出现，事后再定位。
func newPromptCheck(r *Role, prompt string, seen func(string) bool) (c *promptCheck, accepted, blocked bool) {
	if g, ok := parseEngine(r.Engine); !ok || g.kind() != "claude" {
		return nil, false, false
	}
	want := promptBody(prompt)
	c = &promptCheck{probe: hookProbe{match: func(body string) bool { return body == want }}, lines: strings.Count(prompt, "\n")}
	path := claudeRecord(r, *r.Identity, nil)
	f, err := os.Open(path)
	if err != nil {
		return c, false, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return c, false, false
	}
	c.probe.path, c.probe.info = path, st
	in := bufio.NewReaderSize(f, 64<<10)
	for {
		line, n, err := readRecordLine(in)
		if err != nil && err != io.EOF {
			c.probe.off = st.Size()
			return c, false, blocked
		}
		if text, refused, _, ok := promptRecord(line); ok && seen(promptBody(text)) {
			if !refused {
				return c, true, false
			}
			blocked = true
		}
		if err != nil { // 没写完的末行留给提交之后再读
			return c, false, blocked
		}
		c.probe.off += int64(n)
	}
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
		if p.path != "" {
			switch accepted, blocked, state := p.tally(); {
			case accepted:
				return "SENT"
			case state == recordBroken:
				return "UNKNOWN"
			case blocked > 0 && peek:
				return "NOT_SENT"
			case blocked > 0:
				return a.pressPrompt(c, t, rn)
			}
		}
		if peek {
			return "UNKNOWN"
		}
		// 没有结论：只有还是原来那个成员、已经停下、读到的输入框确实是空的，才算没有 hook 拦过。
		// 有记录时连看两次，等它落盘。
		if a.stoppedEmpty(c.ident) {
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

// busyAfterBlock：用户刚按回车重新提交时，hook 给出结论之前记录里还没有接收行、框也是空的，
// 只看得出成员在工作；这时再粘贴就是第二份。Rex 的提交本来就拒绝，这里让别的宿主也一样。
func (a *app) busyAfterBlock(r *Role, blocked bool) bool {
	if !blocked {
		return false
	}
	o, ok := a.rt.Agent(string(r.Pane))
	return ok && o.Status == "working"
}

// pressPrompt 是被拦之后的补按与结算，次数和复核同普通消息。
func (a *app) pressPrompt(c *promptCheck, t *Team, rn string) string {
	base := c.ident
	p := hookPress{key: rn, base: base, before: c.probe, lines: c.lines, deadline: time.Now().Round(0).Add(hookProbeWait)}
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

// blockedHint 说明被拦下的正文还在输入框里，两种处理都不会送第二份。
func (a *app) blockedHint(t *Team, rn string) string {
	r := t.role(rn)
	return fmt.Sprintf(L("到 %s 的 pane %s 查看拦截原因并处理。被拦下的正文还留在输入框里：在那里按回车送达后重跑 %s init --team %s（认出已收到，不重发）；或按 Ctrl-U 清空后重跑（重新发送）。"),
		rn, string(r.Pane), a.cliPrefix(), t.TeamID)
}
