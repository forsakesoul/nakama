package main

import (
	"slices"
	"strings"
)

// mootRequests 返回 sub 台账里已用不上的未送达消息：续做、恢复类消息所指的原请求已结清、取消或被替换。
// 台账读不全或链接对不上时不算，仍按未送达处理。
func mootRequests(sub string) map[string]bool {
	rows, problem := readLedgerChecked(sub)
	if problem != (ledgerProblem{}) {
		return nil
	}
	return mootRows(rows)
}

// mootRows 同 mootRequests，rows 须是读全的台账。
func mootRows(rows []message) map[string]bool {
	last, order, delivered := indexLedger(rows)
	dead := deadRequests(rows)
	out := map[string]bool{}
	for _, req := range order {
		m := last[req].message
		exec, event := m.Fields["execution_request"], m.Fields["resumes"]
		if m.Delivery != "NOT_SENT" || m.Fields["status"] != "" || exec == "" && event == "" {
			continue
		}
		if event != "" {
			ev, ok := last[event]
			if !ok || ev.Fields["status"] == "" || ev.From != m.To || ev.Fields["responds_to"] == "" || exec != "" && exec != ev.Fields["responds_to"] {
				continue
			}
			exec = ev.Fields["responds_to"]
		}
		orig, ok := last[exec]
		if !ok || orig.To != m.To {
			continue
		}
		state := replyState(exec, last, delivered, "WAITING")
		// 取消消息本身会让原请求进 dead 集合，它只有在对方确认或原请求结清后才用不上。
		if slices.Contains([]string{"REPLIED", "SUPERSEDED", "CANCELLED"}, state) || strings.TrimSpace(m.Fields["cancels"]) == "" && dead[exec] {
			out[req] = true
		}
	}
	return out
}
