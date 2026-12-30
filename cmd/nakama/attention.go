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
	err := v.teams("", false, func(t *Team) {
		if a.idInOtherRuntime(t.TeamID) {
			a.cliRuntime = a.runtimeName()
			defer func() { a.cliRuntime = "" }()
		}
		found := a.attentionFor(a.collectTeam(t, statusOpts{screens: true}))
		items = append(items, found...)
		if !v.json && len(found) > 0 {
			a.outf(L("== 编组 %s（runtime=%s）==\n"), t.TeamID, a.runtimeName())
			for _, it := range found {
				a.renderAttention(it)
			}
		}
	})
	if err == nil && len(items) == 0 && !v.json {
		if len(v.errors) > 0 {
			a.outf("%s", L("可读的编组中没有需要处理的事项；另有编组读取失败，见上方错误。\n"))
		} else {
			a.outf("%s", L("没有需要处理的事项。\n"))
		}
	}
	return finish(err)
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
			add("undelivered", noteHookBlocked, m.Key, b.Req, "", b.action)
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
		for _, it := range task.Items {
			switch it.State {
			case "BLOCKED":
				where := it.report
				if where == "" {
					where = status
				}
				add("blocked", "", it.To, it.Req, it.at, where)
			case "NOT_SENT", "UNKNOWN":
				// 发送中的消息持尝试锁；有后台等待者的 NOT_SENT 会自行补投。
				if flockHeld(a.attemptLockPath(t.TeamID, it.Req)) || it.State == "NOT_SENT" && flockHeld(a.waiterLockPath("resend-"+it.Req)) {
					continue
				}
				m := lastRow(sub, it.Req)
				if m == nil || m.Delivery != it.State || it.State == "NOT_SENT" && !requestLive(readLedger(sub), *m) {
					continue
				}
				kind := "undelivered"
				if it.State == "UNKNOWN" {
					kind = "unknown_delivery"
				}
				reason, _, _ := strings.Cut(m.Note, " ")
				if !attentionReason(reason) {
					reason = ""
				}
				add(kind, reason, it.To, it.Req, it.at, it.hint)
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

// attentionReason 只放行固定的原因码：投递备注里还有本地化的整句，不能进枚举字段。
func attentionReason(note string) bool {
	switch note {
	case "awaiting_user", "codex_active", "input_draft_or_unknown", "compacting", "context_full", "interrupted",
		"in-flight", "read_pending", "pane_unreadable", "input_busy", "identity_changed", "recipient_not_found", "sender_identity_drift", noteHookBlocked:
		return true
	}
	return false
}
