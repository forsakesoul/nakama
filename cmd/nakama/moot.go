package main

import (
	"slices"
	"strings"
)

// mootRequests 返回 sub 台账里已用不上的未送达消息：续做、恢复类消息所指的原请求已结清、取消或被替换。
// 台账读不全或链接对不上时不算，仍按未送达处理。
func mootRequests(sub string) map[string]bool { return mootFrom(readLedgerChecked(sub)) }

// mootFrom 同 mootRequests，参数是一次读台账的结果。
func mootFrom(rows []message, problem ledgerProblem) map[string]bool {
	if problem != (ledgerProblem{}) {
		return nil
	}
	return mootRows(rows)
}

// mootRows 同 mootRequests，rows 须是读全的台账。
func mootRows(rows []message) map[string]bool {
	last, order, delivered := indexLedger(rows)
	dead := voidedRequests(rows)
	out := map[string]bool{}
	for _, req := range order {
		if last[req].Delivery == "NOT_SENT" && superfluous(req, last, delivered, dead) {
			out[req] = true
		}
	}
	return out
}

// settledAway 报告 req 所指的事是否已经了结、不必再送；不看它自己的投递状态。
func settledAway(rows []message, req string) bool {
	last, _, delivered := indexLedger(rows)
	return superfluous(req, last, delivered, voidedRequests(rows))
}

func superfluous(req string, last map[string]ledgerMessage, delivered []ledgerMessage, dead map[string]bool) bool {
	m := last[req].message
	exec, event := m.Fields["execution_request"], m.Fields["resumes"]
	// 进度类消息：它回应的请求已经有了最终回报或被取消、替代，就用不上了。最终回报自己不算；BLOCKED 能恢复，不算最终回报。
	if re := m.Fields["responds_to"]; re != "" && !isCross(m.To) && m.Fields["status"] != "DONE" && m.Fields["status"] != "BLOCKED" {
		// 最终回报之后才登记的是更正或追问，仍要送达。
		by := 0
		state, _ := replyStateResume(re, last, delivered, "WAITING", func(_ string, row ledgerMessage) { by = row.registered })
		if _, ok := last[re]; ok && (dead[re] || state == "SUPERSEDED" || state == "CANCELLED" || state == "REPLIED" && last[req].registered < by) {
			return true
		}
	}
	if m.Fields["status"] != "" || exec == "" && event == "" {
		return false
	}
	if event != "" {
		ev, ok := last[event]
		if !ok || ev.Fields["status"] == "" || ev.From != m.To || ev.Fields["responds_to"] == "" || exec != "" && exec != ev.Fields["responds_to"] {
			return false
		}
		exec = ev.Fields["responds_to"]
	}
	orig, ok := last[exec]
	if !ok || orig.To != m.To {
		return false
	}
	state := replyState(exec, last, delivered, "WAITING")
	// 取消消息本身会让原请求进 dead 集合，它只有在对方确认或原请求结清后才用不上。
	return slices.Contains([]string{"REPLIED", "SUPERSEDED", "CANCELLED"}, state) ||
		strings.TrimSpace(m.Fields["cancels"]) == "" && !slices.Contains(splitReqs(m.Fields["replaces"]), exec) && dead[exec]
}
