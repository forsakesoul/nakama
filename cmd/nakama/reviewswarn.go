package main

// reviews 填错（常见是填成 Worker 的回报号）时，send 照常投递，只提醒这些编号归不上审查证据；
// 归属仍由 accept 判定，这里也不检查是否列全。

import (
	"fmt"
	"slices"
	"strings"
)

func (a *app) warnReviews(sub, task string, m message) {
	rows, problem := readLedgerChecked(sub)
	if problem != (ledgerProblem{}) {
		return
	}
	last, _, delivered := indexLedger(rows)
	groups, _ := buildGroups(sub, delivered)
	indexed := false
	for _, g := range groups {
		indexed = indexed || slices.ContainsFunc(g.executions(), func(h *acceptHandoff) bool { return len(h.items) > 0 })
	}
	if !indexed {
		return
	}
	// usable：req 是执行交接，自身或沿用的索引有有效项。
	usable := func(req string) bool {
		row, ok := last[req]
		if !ok || !isExecRow(row.message) {
			return false
		}
		g := groups[row.To]
		if g != nil {
			if h := g.handoffFor(req); h != nil {
				return h.eff != nil && len(h.eff.items) > 0
			}
		}
		// 还没送达的只读它自己的正文；没有索引块时参考该 Worker 已送达的当前索引，不当它已经送达。
		text, err := readAcceptBody(sub, req)
		if err != nil {
			return false
		}
		h := &acceptHandoff{}
		h.parse(text, acceptBodyPath(sub, req))
		if h.hasBlock {
			return len(h.items) > 0
		}
		return g != nil && g.cur != nil && len(g.cur.items) > 0
	}
	// handoff 返回已送达的执行交接与它所在的组；superseded 与 attributable 的“旧索引”同一判断。
	handoff := func(req string) (*acceptHandoff, *acceptGroup) {
		if g := groups[last[req].To]; g != nil {
			return g.handoffFor(req), g
		}
		return nil, nil
	}
	superseded := func(req string) bool {
		h, g := handoff(req)
		return h != nil && h.eff != g.cur
	}
	reviews := splitReqs(m.Fields["reviews"])
	// report 给出“req 是回报”时该怎么改；req 不是 Worker 回报时返回空。
	report := func(req string) string {
		row, ok := last[req]
		target := row.Fields["responds_to"]
		if !ok || kindOf(row.From) != "worker" || row.Fields["status"] == "" || target == "" {
			return ""
		}
		delivered, _ := handoff(target)
		switch {
		case !isExecRow(last[target].message):
			return fmt.Sprintf(L("%s 是回报，它答复的 %s 不是执行交接，请填带索引的执行交接"), req, target)
		case !usable(target):
			return fmt.Sprintf(L("%s 是回报，改填给它答复的 %s 补录索引或接手它的那次交接，没有就先补录"), req, target)
		case delivered == nil:
			return fmt.Sprintf(L("%s 是回报，它答复的 %s 还没有记为送达，请先核对该交接"), req, target)
		case superseded(target):
			return fmt.Sprintf(L("%s 是回报，它答复的 %s 的索引已被取代，请核对该 Worker 当前的交接"), req, target)
		case slices.Contains(reviews, target):
			return fmt.Sprintf(L("%s 是回报，%s 已在 reviews 里，删掉它即可"), req, target)
		}
		return fmt.Sprintf(L("%s 是回报，应填它答复的执行请求 %s"), req, target)
	}
	var wrong, other []string
	anyUsable := false
	for _, req := range reviews {
		_, known := last[req]
		switch {
		case !known:
			text := fmt.Sprintf(L("%s 不在本任务台账，要填完整请求号"), req)
			if full := task + "/" + req; !strings.Contains(req, "/") {
				if why := report(full); why != "" {
					text = fmt.Sprintf(L("%s（%s）"), text, why)
				} else if usable(full) && superseded(full) {
					text = fmt.Sprintf(L("%s（%s）"), text, fmt.Sprintf(L("%s 的索引已被取代，请核对该 Worker 当前的交接"), full))
				} else if usable(full) {
					text = fmt.Sprintf(L("%s 不在本任务台账，要填完整请求号 %s"), req, full)
				}
			}
			wrong = append(wrong, text)
		case report(req) != "":
			wrong = append(wrong, report(req))
		case usable(req) && superseded(req):
			other = append(other, fmt.Sprintf(L("%s 的索引已被取代，请核对该 Worker 当前的交接"), req))
		case usable(req):
			anyUsable = true
		default:
			other = append(other, fmt.Sprintf(L("%s 不是带可用验收索引的执行交接"), req))
		}
	}
	if !anyUsable {
		wrong = append(wrong, other...)
	}
	if len(wrong) > 0 {
		a.warnf(L("审查请求 %s 的 reviews 里有归不上审查证据的编号：%s。"), m.Req, strings.Join(wrong, L("；")))
	}
}
