package main

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
)

// proveByReport 是“一条回报证明哪些请求已收到”的唯一判断，只看台账事实：它的 responds_to，以及它消费的
// 恢复控制。report.To 是这次实际发往的成员。first 表示回报还没登记，缺的消费字段可以补进 report.Fields；
// 已登记的回报不改。unconfirmed 是拦下过、仍无法确认送达的控制。调用方不持有任何尝试锁。
func (a *app) proveByReport(t *Team, task string, report message, verified, first bool) (unconfirmed []string, err error) {
	req := report.Fields["responds_to"]
	if req == "" {
		return nil, nil
	}
	owner, sender, requester := t, report.From, report.To
	if isCross(report.To) {
		team, key := splitCross(report.To)
		tt, err := a.st.load(team)
		if err != nil {
			return nil, nil // 收件编组读不到，后面的准入会说明原因
		}
		owner, sender, requester = tt, crossKey(t.TeamID, report.From), key
	} else if report.Fields["status"] == "" {
		return nil, nil
	}
	if err := a.registerReported(owner, report, sender, requester, verified); err != nil || isCross(report.To) {
		return nil, err
	}
	return a.registerConsumedResume(t, task, report, verified, first)
}

func (a *app) warnUnconfirmed(controls []string) {
	if len(controls) > 0 {
		a.warnf(L("恢复控制 %s 被 hook 拦下过，无法确认已送达：这条回报可能不计入，请先核对那条恢复消息。"), strings.Join(controls, ","))
	}
}

// proveByStoredReport 在补投一条已登记的回报之前补记；row.To 是这次实际要发往的成员。转交的回报不算。
func (a *app) proveByStoredReport(t *Team, sub, from string, row message) ([]string, error) {
	if row.From != from || row.Fields["status"] == "" || row.Fields["responds_to"] == "" {
		return nil, nil
	}
	// 漂移登记、还不许补投的回报，后面会被拒绝。
	if senderDriftPending(t, sub, row.Req) && !(a.atOwnPane(t, from) && a.driftRecoverable(t, sub, row.Req)) {
		return nil, nil
	}
	task, _, _ := strings.Cut(row.Req, "/")
	return a.proveByReport(t, task, row, true, false)
}

// registerReported 补记 responds_to 所指的请求：回报人须是它当前的收件人，回报须发给它的发件人，版本对得上。
// sender 与 requester 按请求台账所在编组 owner 的写法给出。
func (a *app) registerReported(owner *Team, report message, sender, requester string, verified bool) error {
	req := report.Fields["responds_to"]
	task, _, _ := strings.Cut(req, "/")
	if !slices.Contains(a.taskNames(owner), task) {
		return nil
	}
	sub := filepath.Join(owner.TaskDir, task)
	proves := func() bool {
		m := lastRow(sub, req)
		return m != nil && m.To == sender && m.From == requester && versionAnswers(*m, report, report.Fields["resume_req"] == "")
	}
	if !proves() || hookRejection(readLedger(sub), req) == nil {
		return nil
	}
	restHook("report-lock")
	release, ok := a.lockAttempt(owner, req, inputLockWait)
	if !ok {
		// 持锁的补投可能在回报之后才补记 SENT，生效起点晚于回报；没结清就不让回报落账。
		rows := readLedger(sub)
		if m := lastRow(sub, req); hookRejection(rows, req) == nil && m != nil && m.Note != "in-flight" {
			return nil
		}
		return a.fail(L("请求 %s 正在补投，这条回报没有投递；稍后重试。"), req)
	}
	defer release()
	// 取锁前后收件人可能已被改投：回报只能证明发给它自己的那一次。
	if !proves() {
		return nil
	}
	_, err := a.registerDelivery(owner, sub, req, verified)
	return err
}

// registerConsumedResume 处理让原请求继续的恢复控制被 hook 拦下后由用户在回报人 pane 提交的情况（MSG-16）：
// 唯一可证明的那条控制补记送达。未登记的回报同时补齐恢复字段；已登记的回报缺这些字段时无法关联，拒绝补投。
func (a *app) registerConsumedResume(t *Team, task string, report message, verified, first bool) ([]string, error) {
	from, to := report.From, report.To
	if report.Fields["status"] == "" || !taskDirUsable(t) || !taskNameRe.MatchString(task) {
		return nil, nil
	}
	fields := report.Fields
	if !first {
		fields = maps.Clone(fields)
	}
	sub := filepath.Join(t.TaskDir, task)
	find := func(rows []message) (blocked, proven []string, err error) {
		blocked, proven = a.blockedResumes(t, rows, fields, from, to, verified)
		if first || report.Fields["resume_req"] != "" {
			return blocked, proven, nil
		}
		// 回报登记之后才发出的控制，它不可能消费过。
		last, _, delivered := indexLedger(rows)
		// 控制已单独确认送达、正等着带恢复字段的回报：没投递过的旧回报投出去也不计入。
		if state, resume := replyStateResume(fields["responds_to"], last, delivered, "WAITING"); state == "WAITING" &&
			resume.Fields["execution_request"] != "" && last[report.Req].deliveredFrom == 0 {
			return nil, nil, a.fail(L("回报 %s 缺少恢复字段，无法确认它对应哪条恢复控制（%s），没有补投；请重新登记一条回报。"), report.Req, resume.Req)
		}
		for _, c := range blocked {
			if last[c].registered < last[report.Req].registered {
				return nil, nil, a.fail(L("回报 %s 缺少恢复字段，无法确认它对应哪条恢复控制（%s），没有补投；请重新登记一条回报。"), report.Req, c)
			}
		}
		return nil, nil, nil
	}
	blocked, proven, err := find(readLedger(sub))
	if err != nil || len(proven) != 1 {
		return blocked, err
	}
	req := proven[0]
	release, ok := a.lockAttempt(t, req, inputLockWait)
	if !ok {
		return nil, a.fail(L("控制 %s 正在投递，稍后重发这条回报"), req)
	}
	defer release()
	rows := readLedger(sub)
	blocked, proven, err = find(rows)
	if err != nil || len(proven) != 1 || proven[0] != req {
		return blocked, err
	}
	// 先在内存里按补记之后的台账核对，通不过就不写。
	sent := *hookRejection(rows, req)
	sent.Delivery, sent.Note = "SENT", notePaneSubmitted
	last, _, delivered := indexLedger(append(slices.Clip(rows), sent))
	state, resume := replyStateResume(fields["responds_to"], last, delivered, "WAITING")
	if state != "WAITING" || resume.Req != req {
		return blocked, nil
	}
	m, err := a.registerDelivery(t, sub, req, verified)
	if err != nil || m == nil {
		return blocked, err
	}
	bindResume(fields, resume)
	return nil, nil
}
