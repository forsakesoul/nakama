package main

// Owner 回复用户用的状态行由台账推出，随发送结果和回报通知给出；任何一处算不准就不给，由 Owner 手写。

import (
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type reviewState int

const (
	reviewNone reviewState = iota
	reviewPending
	reviewFailed
	reviewBlocked
	reviewPassed
)

var reworkRe = regexp.MustCompile(`^[1-9][0-9]*$`)

type statusFacts struct {
	rework, failed int
	review         reviewState
}

// statusText 按给定语言拼出两行。语言跟随编组冻结的规则，不跟随运行命令的环境。
func statusText(l string, f statusFacts) string {
	return Lin(l, "回复用户时第一行照抄下面这行，只把“…”换成实际内容：") + "\n" +
		fmt.Sprintf(Lin(l, "%s｜审查：累计未过 %d 次，%s｜本轮：…｜下一步：…｜需要你：…"), roundText(l, f.rework), f.failed, reviewText(l, f.review))
}

func roundText(l string, rework int) string {
	if rework > 0 {
		return fmt.Sprintf(Lin(l, "第 %d 次返工"), rework)
	}
	return Lin(l, "首次实施")
}

func reviewText(l string, r reviewState) string {
	return [...]string{
		reviewNone:    Lin(l, "当前未开始"),
		reviewPending: Lin(l, "当前待审"),
		reviewFailed:  Lin(l, "当前未过"),
		reviewBlocked: Lin(l, "当前受阻"),
		reviewPassed:  Lin(l, "当前通过"),
	}[r]
}

func isHandoffRow(m message) bool { return isExecRow(m) && m.Fields["cancels"] == "" }

func isReviewRequest(m message) bool {
	return kindOf(m.From) == "owner" && kindOf(m.To) == "advisor" && len(splitReqs(m.Fields["reviews"])) > 0 && m.Fields["reply"] != "" && m.Fields["status"] == ""
}

func reworkRound(rows []message) int {
	last, _, _ := indexLedger(rows)
	n := 0
	for _, m := range last {
		if m.Delivery == "SENT" && isHandoffRow(m.message) {
			if v, err := strconv.Atoi(m.Fields["rework"]); err == nil {
				n = max(n, v)
			}
		}
	}
	return n
}

func (a *app) checkRework(t *Team, task string, m message) error {
	value, set := m.Fields["rework"]
	if !set {
		return nil
	}
	if !isHandoffRow(m) {
		return a.fail("%s", L("rework 只能写在发给 Worker 的执行交接上（带 handoff 与 --reply async）。"))
	}
	var rows []message
	if taskDirUsable(t) && taskNameRe.MatchString(task) {
		var broken string
		rows, _, broken = readOwnedLedger(filepath.Join(t.TaskDir, task, ledgerName), task)
		if broken != "" {
			return a.fail(L("台账读取失败：%s"), ledgerName)
		}
	}
	current := reworkRound(rows)
	if n, err := strconv.Atoi(value); !reworkRe.MatchString(value) || err != nil || n != current+1 && (n != current || current == 0) {
		return a.fail(L("rework=%s 不对：当前已送达的返工次数是 %d，只能写当前次数或下一次；首次实施不写。"), value, current)
	}
	return nil
}

// answersReview 报告这份审查答复能否确定归到被审交接上：只认审查证据；被审交接有验收索引时，
// 证据 id 必须都是其中的 review 项，且要求 Advisor 审的项都有结论。
func answersReview(groups map[string]*acceptGroup, last map[string]ledgerMessage, reviews []string, evs []evidence) bool {
	allowed, required := map[string]bool{}, []string{}
	indexed, plain := 0, 0
	for _, req := range reviews {
		q, ok := last[req]
		if !ok || !isHandoffRow(q.message) || groups[q.To] == nil {
			return false
		}
		h := groups[q.To].handoffFor(req)
		if h == nil || h.eff != nil && len(h.eff.errs) > 0 {
			return false
		}
		if h.eff == nil {
			plain++
			continue
		}
		indexed++
		for _, it := range h.eff.items {
			if it.Via != "review" {
				continue
			}
			allowed[it.ID] = true
			if it.Reviewer == "advisor" && it.Waiver == "" {
				required = append(required, it.ID)
			}
		}
	}
	if len(reviews) == 0 || len(evs) == 0 || indexed > 0 && plain > 0 {
		return false
	}
	answered := map[string]bool{}
	for _, e := range evs {
		if e.Via != "review" || indexed > 0 && !allowed[e.ID] {
			return false
		}
		answered[e.ID] = true
	}
	return !slices.ContainsFunc(required, func(id string) bool { return !answered[id] })
}

// reviewVerdict 是一次结论为 pass 或 fail 的审查；sent 与 answered 是请求和结论的送达行号。
type reviewVerdict struct {
	sent, answered int
	failed         bool
	reviews        []string
	items          map[reviewItem]bool // 审查项 → 是否通过；同一 id 有任一行没过就是没过
}

// reviewItem 跨交接认审查项：同一个 id 换了仓库就不是同一项。被审交接没有索引时 repo 为空。
type reviewItem struct{ repo, id string }

// reviewItems 按被审交接的有效索引给证据定仓库。一个 id 对上多个仓库时分不清审的是哪个：
// 通过不记，没过则每个仓库都记没过。
func reviewItems(groups map[string]*acceptGroup, last map[string]ledgerMessage, reviews []string, evs []evidence) map[reviewItem]bool {
	repos := map[string][]string{}
	for _, req := range reviews {
		h := groups[last[req].To].handoffFor(req)
		if h.eff == nil {
			continue
		}
		for _, it := range h.eff.items {
			if it.Via == "review" && !slices.Contains(repos[it.ID], it.Repo) {
				repos[it.ID] = append(repos[it.ID], it.Repo)
			}
		}
	}
	passed := map[string]bool{}
	for _, e := range evs {
		ok, seen := passed[e.ID]
		passed[e.ID] = e.Result == "pass" && (ok || !seen)
	}
	items := map[reviewItem]bool{}
	for id, ok := range passed {
		switch in := repos[id]; {
		case len(in) == 0:
			items[reviewItem{id: id}] = ok
		case len(in) == 1:
			items[reviewItem{in[0], id}] = ok
		case !ok:
			for _, repo := range in {
				items[reviewItem{repo, id}] = false
			}
		}
	}
	return items
}

// reworkReviewed：在 before 之前，未过的审查 v 有发给被审 Worker 的返工交接，v 之后的每个返工交接都复审出了结论，
// 且 v 没过的审查项后来通过了。复审又未过时，那一次自己也要过这个判断。
func reworkReviewed(v reviewVerdict, before int, handoffs []ledgerMessage, verdicts []reviewVerdict, last map[string]ledgerMessage) bool {
	fixed := false
	for _, x := range handoffs {
		if x.Fields["rework"] == "" || x.deliveredFrom <= v.answered || x.deliveredFrom >= before {
			continue
		}
		if !slices.ContainsFunc(verdicts, func(p reviewVerdict) bool {
			return p.sent > x.deliveredFrom && p.answered < before && slices.Contains(p.reviews, x.Req)
		}) {
			return false
		}
		fixed = fixed || slices.ContainsFunc(v.reviews, func(req string) bool { return last[req].To == x.To })
	}
	for item, ok := range v.items {
		if !ok && !slices.ContainsFunc(verdicts, func(p reviewVerdict) bool {
			return p.sent > v.answered && p.answered < before && p.items[item]
		}) {
			return false
		}
	}
	return fixed
}

// ledgerFacts 由一个任务的台账和正文推出状态行内容；没有执行交接或有任何歧义时返回 false。
func ledgerFacts(sub string, rows []message) (statusFacts, bool) {
	var f statusFacts
	rows = slices.DeleteFunc(slices.Clone(rows), crossRow)
	last, order, delivered := indexLedger(rows)
	bodies := map[string]string{}
	for _, m := range delivered {
		text, err := readAcceptBody(sub, m.Req)
		if err != nil {
			return f, false
		}
		bodies[m.Req] = text
	}
	for _, req := range order {
		m := last[req]
		// 投递结果不明的交接、审查请求和审查回报可能已经到了，也可能没有。
		answersReviewRequest := m.Fields["status"] != "" && isReviewRequest(last[m.Fields["responds_to"]].message)
		if m.Delivery == "UNKNOWN" && (isHandoffRow(m.message) || isReviewRequest(m.message) || answersReviewRequest) {
			return f, false
		}
	}
	decls, declErrs := collectDeclarations(sub, delivered)
	if len(declErrs) > 0 || slices.ContainsFunc(decls, func(d acceptDecl) bool { return d.kind == "self_review" }) {
		return f, false
	}
	groups, _ := buildGroups(sub, delivered)
	// evidence 返回正文里的证据行；格式错误时第二个返回值为假。
	evidenceIn := func(req string) ([]evidence, bool) {
		_, inst, _ := strings.Cut(req, "/")
		var out []evidence
		for _, b := range extractFenced(bodies[req]) {
			if b.kind != "evidence" {
				continue
			}
			evs, errs := parseEvidenceBlock(b, inst+".md")
			if len(errs) > 0 {
				return nil, false
			}
			out = append(out, evs...)
		}
		return out, true
	}

	var handoffs []ledgerMessage
	for _, m := range delivered {
		if isHandoffRow(m.message) {
			handoffs = append(handoffs, m)
			if v, err := strconv.Atoi(m.Fields["rework"]); err == nil {
				f.rework = max(f.rework, v)
			}
		}
		// 没写 reviews 的请求却收到了带审查证据的回报：无法知道它审的是什么。
		if q := m.Fields["responds_to"]; kindOf(m.From) == "advisor" && m.Fields["status"] == "DONE" && q != "" && len(splitReqs(last[q].Fields["reviews"])) == 0 {
			if evs, ok := evidenceIn(m.Req); !ok || len(evs) > 0 {
				return f, false
			}
		}
	}
	if len(handoffs) == 0 {
		return f, false
	}
	latest := handoffs[len(handoffs)-1].deliveredFrom

	sinceLatest, latestReview := 0, 0
	openAt, answeredAt := math.MaxInt, 0 // 最早未结束与最晚已有结论的审查请求
	var verdicts []reviewVerdict
	for _, m := range delivered {
		if !isReviewRequest(m.message) {
			continue
		}
		var answer ledgerMessage
		state, _ := replyStateResume(m.Req, last, delivered, "WAITING", func(s string, row ledgerMessage) {
			if s == "REPLIED" {
				answer = row
			}
		})
		if state == "SUPERSEDED" || state == "CANCELLED" {
			continue
		}
		current := reviewPending
		var answered []evidence
		switch state {
		case "BLOCKED":
			current = reviewBlocked
		case "REPLIED":
			evs, ok := evidenceIn(answer.Req)
			if !ok || !answersReview(groups, last, splitReqs(m.Fields["reviews"]), evs) {
				return f, false
			}
			answered = evs
			results := make([]string, len(evs))
			for i, e := range evs {
				results[i] = e.Result
			}
			switch {
			case slices.Contains(results, "fail"):
				current = reviewFailed
				f.failed++
			case slices.Contains(results, "blocked"):
				current = reviewBlocked
			case slices.ContainsFunc(results, func(r string) bool { return r != "pass" }):
				return f, false
			default:
				current = reviewPassed
			}
		}
		if current == reviewFailed || current == reviewPassed {
			reviews := splitReqs(m.Fields["reviews"])
			verdicts = append(verdicts, reviewVerdict{m.deliveredFrom, answer.deliveredFrom, current == reviewFailed, reviews, reviewItems(groups, last, reviews, answered)})
		}
		if state == "REPLIED" {
			answeredAt = max(answeredAt, m.deliveredFrom)
		} else {
			openAt = min(openAt, m.deliveredFrom)
		}
		if m.deliveredFrom > latest {
			sinceLatest++
		}
		if m.deliveredFrom > latestReview {
			latestReview, f.review = m.deliveredFrom, current
		}
	}
	// 较早的审查还没结束而较新的已有结论：accept --strict 会报 request_open。
	if sinceLatest > 1 || openAt < answeredAt {
		return f, false
	}
	// 审查未过之后的交接没标返工次数时，只有那次未过已经返工并复审完，才能确定它不是修复。
	for _, h := range handoffs {
		if h.Fields["rework"] != "" {
			continue
		}
		for _, v := range verdicts {
			if v.failed && v.answered < h.deliveredFrom && !reworkReviewed(v, h.deliveredFrom, handoffs, verdicts, last) {
				return f, false
			}
		}
	}
	if f.review == reviewPassed && latest > latestReview {
		f.review = reviewPending
	}
	return f, true
}

// taskStatus 由任务台账推出轮次与审查状态，状态行与 status --repo 同源；旧规则或有任何歧义时返回 false。
func taskStatus(files ruleFiles, sub string, rows []message) (statusFacts, bool) {
	// 旧编组的规则里没有 rework，它们不会标返工，次数会算错。
	if !strings.Contains(files["protocol"], "--set rework=") {
		return statusFacts{}, false
	}
	return ledgerFacts(sub, rows)
}

// statusHint 返回要附在发送结果或回报通知后的两行；不适用或算不准时为空。
// pending 非 nil 时把这条正在投递的消息当作已送达。
func (a *app) statusHint(t *Team, sub, task string, pending *message) string {
	files, err := a.rulesFor(t)
	if err != nil {
		return ""
	}
	rows, diags, broken := readOwnedLedger(filepath.Join(sub, ledgerName), task)
	if broken != "" || len(diags) > 0 {
		return ""
	}
	if pending != nil {
		m := *pending
		m.Delivery, m.Note = "SENT", ""
		rows = append(rows, m)
	}
	f, ok := taskStatus(files, sub, rows)
	if !ok {
		return ""
	}
	l := "en"
	if strings.Contains(files["protocol"], Lin("zh", "首次实施")) {
		l = "zh"
	}
	return statusText(l, f)
}

func (a *app) ownerReportHint(t *Team, sub string, m message) string {
	status, q := m.Fields["status"], m.Fields["responds_to"]
	if status != "DONE" && status != "BLOCKED" || q == "" || isCross(m.To) || kindOf(m.To) != "owner" {
		return ""
	}
	task, _, _ := strings.Cut(m.Req, "/")
	request := lastRow(sub, q)
	if request == nil || !isHandoffRow(*request) && !isReviewRequest(*request) {
		return ""
	}
	return a.statusHint(t, sub, task, &m)
}
