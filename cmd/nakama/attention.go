package main

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// restStuckAfter：收起或恢复停在中间阶段超过它才列入 attention。
const restStuckAfter = 5 * time.Minute

type attentionItem struct {
	Runtime string  `json:"runtime"`
	TeamID  string  `json:"team_id"`
	Kind    string  `json:"kind"`
	Reason  *string `json:"reason"`
	Member  *string `json:"member"`
	Req     *string `json:"req"`
	Since   *string `json:"since"`
	Command string  `json:"command"`

	// from 是未送达消息的补投者；selfResend 表示他自己补投即可，不需要用户动手。
	from       string
	selfResend bool
	// approve 表示被 hook 拦下、还没提交：列出但不算等用户审批。pressed 表示被拦的消息已由用户提交，只差补投者登记。
	approve, pressed, unsure bool
	// gone 表示收件编组记录已经没了，只能取消或替代。
	gone bool
	// maybe：host_blocked 里认不出对话框、可能在等授权的。
	maybe bool
}

func (a *app) cmdAttention(args []string) error {
	v := &viewRun{a: a}
	notify := false
	for _, x := range args {
		v.json = v.json || x == "--json"
		notify = notify || x == "--notify"
	}
	items := []attentionItem{}
	finish := func(err error) error {
		if v.json {
			v.emit(struct {
				Schema int             `json:"schema"`
				Items  []attentionItem `json:"items"`
				Errors []jsonError     `json:"errors"`
			}{jsonSchema, items, append([]jsonError{}, v.errors...)})
		}
		return err
	}
	for _, x := range args {
		switch x {
		case "-h", "--help":
			a.outf("%s", L("用法：nakama attention [--json | --notify]\n"))
			return nil
		case "--json", "--notify":
		default:
			return finish(v.guard("bad_argument", "", func() error { return a.fail(L("未知参数：%s"), x) }))
		}
	}
	if notify {
		if v.json {
			return finish(v.guard("bad_argument", "", func() error { return a.fail(L("--notify 与 --json 不能同时使用")) }))
		}
		return a.attentionNotify()
	}
	v.strict = true // 读不出的状态目录必须报错，不能说成“没有需要处理的事项”
	unread := false
	err := v.teams("", false, func(t *Team) {
		if a.idInOtherRuntime(t.TeamID) {
			a.cliRuntime = a.runtimeName()
			defer func() { a.cliRuntime = "" }()
		}
		view := a.collectTeam(t, statusOpts{screens: true})
		found := pendingItems(a.attentionFor(view))
		items = append(items, found...)
		unread = unread || len(view.UnreadTasks) > 0
		if v.json {
			for _, name := range view.UnreadTasks {
				if name == "." {
					v.record("task_dir", t.TeamID, L("任务目录读不出"))
				} else {
					v.record("task_ledger", t.TeamID, name)
				}
			}
		}
		if !v.json && (len(found) > 0 || len(view.UnreadTasks) > 0) {
			a.outf(L("== 编组 %s（runtime=%s）==\n"), t.TeamID, a.runtimeName())
			a.renderUnread(view.UnreadTasks)
			for _, it := range found {
				a.renderAttention(it)
			}
		}
	})
	if err == nil && len(items) == 0 && !unread && !v.json {
		if len(v.errors) > 0 {
			a.outf("%s", L("可读的编组中没有需要处理的事项；另有编组读取失败，见上方错误。\n"))
		} else {
			a.outf("%s", L("没有需要处理的事项。\n"))
		}
	}
	return finish(err)
}

// pendingItems 去掉收件编组已不存在的事项：它不会再送达，也没有要处理的动作。
func pendingItems(items []attentionItem) []attentionItem {
	return slices.DeleteFunc(items, func(it attentionItem) bool { return it.gone })
}

func (a *app) renderAttention(it attentionItem) {
	line := "  " + it.Kind
	if it.Reason != nil {
		line += " reason=" + *it.Reason
	}
	if it.Member != nil {
		line += " member=" + *it.Member
	}
	if it.Req != nil {
		line += " req=" + *it.Req
	}
	if it.Since != nil {
		line += " since=" + *it.Since
	}
	a.outf("%s\n      %s\n", line, it.Command)
}

// idInOtherRuntime：同一编组 ID 在另一个运行时也存在时，建议命令须显式指定运行时，否则按歧义拒绝。
func (a *app) idInOtherRuntime(id string) bool {
	return slices.ContainsFunc(runtimeNames, func(name string) bool {
		return name != a.runtimeName() && a.st.sub(name).exists(id)
	})
}

// attentionFor 从视图里挑出需要人处理的事项。不列出仍在进行中的事：有后台等待者的 NOT_SENT、
// 正在发送的消息、命令仍持编组锁的 pending。
// 视图读于锁探测之前，持锁命令可能在两者之间做完：依赖锁的事项一律先探测，锁空闲再重读，仍成立才列出。
func (a *app) attentionFor(v *teamView) []attentionItem {
	t := v.team
	var out []attentionItem
	add := func(kind, reason, member, req, since, command string) {
		out = append(out, attentionItem{Runtime: v.Runtime, TeamID: v.TeamID, Kind: kind, Reason: strPtr(reason),
			Member: strPtr(member), Req: strPtr(req), Since: strPtr(since), Command: command})
	}
	cli := a.cliPrefix()
	rebind := cli + " rebind --team " + t.TeamID + " --preflight"
	status := cli + " status --team " + t.TeamID
	// 恢复或 reopen 未确认期间不给重绑提示。
	resuming := v.Pending != nil && (v.Pending.Step == "rex_resume" || v.Pending.Step == reopenStep)
	reopen := cli + " reopen " + t.TeamID
	// rebind 运行中绑定本就在变：锁被持有或提交过（team_rev 变了）就不按旧观测提示。
	unchanged := false
	if !a.teamLockHeld(t.TeamID) {
		cur, err := a.st.load(t.TeamID)
		unchanged = err == nil && cur.TeamRev == v.TeamRev
	}
	rebindable := unchanged && !resuming
	// 整组已关闭的编组是旧账，不再列出；单个成员关闭照常。
	allClosed := len(v.Members) > 0 && !slices.ContainsFunc(v.Members, func(m memberView) bool { return !m.gone() })
	if v.Anchor.Binding == "candidate" && rebindable && t.anchorRebindable(allClosed) {
		add("rebind_needed", "candidate", "anchor", "", "", rebind)
	}
	settled := map[string]bool{}
	for _, task := range v.Tasks {
		for _, it := range task.Items {
			settled[it.Req] = settled[it.Req] || it.Settled
		}
	}
	for _, m := range v.Members {
		if rest := m.Rest; rest != nil {
			// 收起是预期状态；只有停在中间阶段太久才需要人处理。
			if rest.Phase != restRested && phaseAge(rest) > restStuckAfter && unchanged {
				verb := "rest"
				if rest.Phase == restWaking {
					verb = "wake"
				}
				add("rest_unfinished", rest.Phase, m.Key, "", cmp.Or(rest.PhaseAt, rest.At), fmt.Sprintf("%s %s --team %s --member %s", cli, verb, t.TeamID, m.Key))
			}
			continue
		}
		read := a.runtimeName() + " " + a.rt.RecentCommand(a.addr(t.role(m.Key)), 120)
		switch {
		case m.Binding == "unverified": // pane 里未必还是这个成员
		case m.awaiting:
			add("awaiting_user", "", m.Key, "", "", read)
		case m.Status == "blocked":
			// 认不出的对话框（如 Rex 上的 Codex 授权）只能凭宿主状态列出，不发通知。
			add("awaiting_user", "host_blocked", m.Key, "", "", read)
			out[len(out)-1].maybe = m.maybe
		}
		switch {
		case m.gone():
			// 未确认的那次 reopen 由 pending 事项给出同一命令。
			pendingHere := v.Pending != nil && v.Pending.Step == reopenStep && v.Pending.Role == m.Key
			// 有未完成的 rebind 计划时由 plan_unfinished 项给出，不重复列成员。
			if !allClosed && unchanged && !pendingHere && t.RebindPending == nil {
				switch {
				case noSession(t.role(m.Key)):
					add("closed", "no_session", m.Key, "", "", status)
				case rejoinBlocker(t, m.Key) != "": // reopen 会拒绝，不建议它
					add("closed", "", m.Key, "", "", status)
				default:
					add("closed", "", m.Key, "", "", reopen+" --member "+m.Key)
				}
			}
		case m.Stale && m.Binding == "bound":
			add("rebind_needed", "stale", m.Key, "", "", fmt.Sprintf(L("关闭 pane %s 后运行 %s"), t.role(m.Key).Pane, reopen+" --member "+m.Key))
		case m.Stale:
			add("rebind_needed", "stale", m.Key, "", "", status)
		case (m.Binding == "candidate" || m.Binding == "resumable") && rebindable:
			add("rebind_needed", m.Binding, m.Key, "", "", rebind)
		}
		for _, b := range m.blocked {
			if settled[b.Req] {
				continue
			}
			add("undelivered", noteHookBlocked, m.Key, b.Req, "", b.action)
			out[len(out)-1].approve = true
		}
		if s := m.Stalled; s != nil {
			add("stalled", strconv.Itoa(s.Minutes)+"m", m.Key, s.Req, s.since.UTC().Format(time.RFC3339), read)
		}
	}
	if v.RebindPen && !a.teamLockHeld(t.TeamID) {
		if cur, err := a.st.load(t.TeamID); err == nil && cur.RebindPending != nil {
			add("rebind_needed", "plan_unfinished", "", "", cur.RebindPending.At, rebind)
		}
	}
	for _, task := range v.Tasks {
		sub := filepath.Join(t.TaskDir, task.Name)
		// 发送中的消息持尝试锁；有后台等待者的 NOT_SENT 会自行补投。
		// 发送方写完台账才放锁，所以先看完锁再读台账：复用的结果可能早于看锁，这里重读一次。
		busy := map[string]bool{}
		for _, it := range task.Items {
			if it.State != "NOT_SENT" && it.State != "UNKNOWN" || it.Settled {
				continue
			}
			// 被拦的消息后台不会补投，等待锁还在也照样要用户放行。
			held := hookRejection(a.reads.rows(sub), it.Req) != nil
			busy[it.Req] = flockHeld(a.attemptLockPath(t.TeamID, it.Req)) || !held && it.State == "NOT_SENT" && flockHeld(a.waiterLockPath("resend-"+it.Req))
		}
		if len(busy) > 0 {
			a.reads.forget(sub)
		}
		for _, it := range task.Items {
			switch it.State {
			case "BLOCKED":
				where := it.report
				if where == "" {
					where = status
				}
				add("blocked", "", it.To, it.Req, it.at, where)
			case "NOT_SENT", "UNKNOWN":
				if it.Settled || it.previousRound || busy[it.Req] {
					continue
				}
				// 拦截看整本台账，不看末行备注：之后没提交成的补投会换掉备注。
				rows := a.reads.rows(sub)
				held := hookRejection(rows, it.Req) != nil
				state := submitNone
				if held {
					state = a.paneDelivery(t, rows, it.Req)
				}
				m := rowOf(rows, it.Req)
				if m != nil && it.State == "NOT_SENT" && unverified(*m) {
					m.Delivery = "NOT_SENT" // 和任务清单同一口径，见 shownRows
				}
				if m == nil || m.Delivery != it.State || it.State == "NOT_SENT" && !requestLive(rows, *m) {
					continue
				}
				kind := "undelivered"
				// 被拦过又记成结果不明的，记录读得全时照被拦处理。
				if it.State == "UNKNOWN" && (!held || state == submitUnsure) {
					kind = "unknown_delivery"
				}
				reason, _, _ := strings.Cut(m.Note, " ")
				if !attentionReason(reason) {
					reason = ""
				}
				add(kind, reason, it.To, it.Req, it.at, it.hint)
				last := &out[len(out)-1]
				last.from = cmp.Or(m.Via, m.From)
				last.approve, last.pressed, last.unsure = held && state == submitNone, state == submitDone, state == submitUnsure
				if a.recipientGone(it.To) {
					last.approve, last.pressed, last.unsure, last.gone = false, false, false, true
				}
				last.selfResend = !held && kind == "undelivered" && a.selfResendable(v, sub, *m)
			}
		}
	}
	if v.Pending != nil && !a.teamLockHeld(t.TeamID) {
		if cur, err := a.st.load(t.TeamID); err == nil && cur.Pending != nil && cur.Pending.OpID == t.Pending.OpID {
			p := cur.Pending
			command := status
			if resolvable[p.Step] {
				command = cli + " resolve --team " + t.TeamID + " --delivered|--not-delivered"
			} else if p.Step == reopenStep {
				command = reopen + " --member " + p.Role
			} else if p.Step == "rex_resume" {
				command = cli + " rebind --team " + t.TeamID
			}
			since := ""
			if n, err := strconv.ParseInt(p.OpID, 10, 64); err == nil {
				since = time.Unix(0, n).UTC().Format(time.RFC3339)
			}
			add("pending_side_effect", p.Step, p.Role, "", since, command)
		}
	}
	if s := v.TaskDir.State; (s == "missing" || s == "not_dir") && !a.teamLockHeld(t.TeamID) {
		if cur, err := a.st.load(t.TeamID); err == nil {
			if s = taskDirState(cur); s != "" {
				command := status
				if s == "missing" {
					command = cli + " init --team " + t.TeamID
				}
				add("task_dir_missing", s, "", "", "", command)
			}
		}
	}
	return out
}

// selfResendable 报告未送达的消息能否只靠补投者重发解决：拦截、身份问题、收件人停在对话框或不在场都要用户处理。
func (a *app) selfResendable(v *teamView, sub string, m message) bool {
	t := v.team
	resender := cmp.Or(m.Via, m.From)
	reason, _, _ := strings.Cut(m.Note, " ")
	switch reason {
	case noteWakeFailed, "identity_changed", "sender_identity_drift", "recipient_not_found", "pane_unreadable":
		return false
	}
	rows := a.reads.rows(sub)
	if hookRejection(rows, m.Req) != nil || resender == m.To || t.role(resender) == nil || senderDrifted(t, headOf(rows, m.Req)) {
		return false
	}
	tt, key, _ := a.recipient(t, m)
	if tt == nil || tt.role(key) == nil || !tt.role(key).deliverable() || a.compactionMark(tt.role(key)) == "stuck" {
		return false
	}
	if isCross(m.To) {
		return reason != "awaiting_user"
	}
	return slices.ContainsFunc(v.Members, func(x memberView) bool {
		return x.Key == key && (x.Rest != nil || !x.gone() && x.Binding == "bound" && !x.Stale && !x.awaiting && x.Status != "blocked")
	})
}

// attentionReason 只放行固定的原因码：投递备注里还有本地化的整句，不能进枚举字段。
func attentionReason(note string) bool {
	switch note {
	case "awaiting_user", "codex_active", "input_draft_or_unknown", "compacting", "context_full", "interrupted",
		"in-flight", "read_pending", "pane_unreadable", "input_busy", "identity_changed", "recipient_not_found", "sender_identity_drift", noteHookBlocked:
		return true
	}
	return false
}
