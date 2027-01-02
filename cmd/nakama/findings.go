package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
)

// report --findings：只从台账、回报正文与拒绝记录列事实，不下结论、不归因。
// 不读会话记录，也不对仓库取快照。

type priorPass struct {
	Req          string `json:"req"`
	SameSnapshot *bool  `json:"same_snapshot"` // 任一侧没有可比快照时为 null
}

type findingEvidence struct {
	Req      string     `json:"req"`
	From     string     `json:"from"`
	ID       string     `json:"id"`
	Result   string     `json:"result"`
	Check    string     `json:"check"`
	Previous *priorPass `json:"previous_pass"`
}

type findingReview struct {
	Req    string `json:"req"`
	Report string `json:"report"`
}

type findingBlocked struct {
	Req    string `json:"req"`
	From   string `json:"from"`
	Status string `json:"status"`
	Title  string `json:"title"`
}

type findingFollowup struct {
	Req   string `json:"req"`
	To    string `json:"to"`
	After string `json:"after"` // 之前最近一次 fail / blocked 证据或 BLOCKED 回报
}

type findingRepeat struct {
	Req     string   `json:"req"`
	Reports []string `json:"reports"`
}

type findingRetry struct {
	ID   string `json:"id"`
	Fail string `json:"fail_req"`
	Pass string `json:"pass_req"`
}

type findingRejection struct {
	Member string `json:"member"`
	Kind   string `json:"kind"`
	Count  int    `json:"count"`
}

type findingRuling struct {
	Req    string `json:"req"`
	ID     string `json:"id"` // 验收项
	Reason string `json:"reason"`
}

type taskFindings struct {
	Schema     int                `json:"schema"`
	Team       string             `json:"team"`
	Task       string             `json:"task"`
	Incomplete bool               `json:"incomplete"` // 仍有未结请求
	Unpassed   []findingEvidence  `json:"unpassed"`
	Unrecorded []findingReview    `json:"unrecorded_reviews"`
	Blocked    []findingBlocked   `json:"blocked"`
	Followups  []findingFollowup  `json:"followups"`
	Unsignaled int                `json:"followups_without_signal"`
	Repeated   []findingRepeat    `json:"repeated_reports"`
	Retries    []findingRetry     `json:"same_snapshot_retries"`
	Rejections []findingRejection `json:"send_rejections"`
	// 分不清是漏填 reviews 还是正常的设计核对，只列出，不算问题。
	Unreviewed []findingReview `json:"advisor_answers_without_reviews"`
	Errors     []reportError   `json:"errors"`
	// Owner 的疑点裁决，不算问题。
	Rulings []findingRuling `json:"rulings"`
	// 等待事实（#282）：只列请求号与时长。
	ReviewDelays []findingDelay `json:"review_delays"`
	Late         []findingLate  `json:"late_messages"`
	Undelivered  []findingLate  `json:"undelivered_messages"`

	repairs  map[string]bool        // 算作修复的执行交接
	patched  map[string][]timeRange // 执行交接 → 补充消息派修复的时段；终点为零表示仍未通过
	rejected map[string]int         // 种类 → 次数，含不足两次的
	scope    itemScope
}

// findingDelay 是一份执行交接送达后多久才第一次被审。
type findingDelay struct {
	Req    string `json:"req"`
	To     string `json:"to"`
	Review string `json:"review_req,omitempty"` // 空表示从未送审
	Done   bool   `json:"done"`
	// 送达到审查请求送达；从未送审时为 null。
	ToReview *int64 `json:"delivered_to_review_seconds"`
	// DONE 回报到审查请求送达；没有 DONE 或送达早于 DONE 时为 null。
	DoneToReview *int64 `json:"done_to_review_seconds"`
	// 上述时段（从未送审时到台账末条）里没有任何在途审查请求的秒数；未 DONE 又未送审的为 null。
	Unwatched *int64 `json:"no_review_in_flight_seconds"`
}

// findingLate 是 Owner 发给 Worker 的补充消息：很晚才送到，或一直没送到。
type findingLate struct {
	Req     string `json:"req"`
	To      string `json:"to"`
	Seconds *int64 `json:"seconds"` // 首次登记到首次送达；从未送达为 null
	Note    string `json:"note,omitempty"`
}

// lateAfter：补充消息超过这么久才送到才列出。
const lateAfter = 10 * time.Minute

// itemScope 把证据 id 限定到所属 Worker 组：不同组的同名项互不相干。
type itemScope struct {
	task string
	rows map[string]ledgerMessage
	ids  map[string]map[string]bool // Worker → 它的执行交接索引过的 id
}

func newItemScope(sub, task string, rows map[string]ledgerMessage, order []string) itemScope {
	s := itemScope{task: task, rows: rows, ids: map[string]map[string]bool{}}
	for _, req := range order {
		m := rows[req]
		if !isExecutionHandoff(m.message) {
			continue
		}
		body, err := readAcceptBody(sub, req)
		if err != nil {
			continue
		}
		for _, b := range extractFenced(body) {
			if b.kind != "acceptance" {
				continue
			}
			for _, l := range b.lines {
				var it struct {
					ID string `json:"id"`
				}
				if json.Unmarshal([]byte(l.text), &it) == nil && it.ID != "" {
					if s.ids[m.To] == nil {
						s.ids[m.To] = map[string]bool{}
					}
					s.ids[m.To][it.ID] = true
				}
			}
		}
	}
	return s
}

// keys 返回证据所属的键。Worker 的归自己；Advisor 的按所答审查请求 reviews 引用的交接归组，
// 优先只归索引里有该 id 的组。
func (s itemScope) keys(from, answered, id string) []string {
	switch kindOf(from) {
	case "worker":
		return []string{from + " " + id}
	case "advisor":
		var all, has []string
		for _, r := range splitReqs(s.rows[answered].Fields["reviews"]) {
			if !strings.Contains(r, "/") {
				r = s.task + "/" + r
			}
			w := s.rows[r].To
			if k := w + " " + id; w != "" && !slices.Contains(all, k) {
				all = append(all, k)
				if s.ids[w][id] {
					has = append(has, k)
				}
			}
		}
		if len(has) > 0 {
			return has
		}
		if len(all) > 0 {
			return all
		}
	}
	return []string{" " + id}
}

// sameCode 判断两份快照指的是否同一份代码；任一份缺失或不合法时返回 nil。
func sameCode(a, b json.RawMessage) *bool {
	x, why := decodeSnapshot(a)
	y, why2 := decodeSnapshot(b)
	if why != "" || why2 != "" {
		return nil
	}
	same := x.Repo == y.Repo && len(diffFields(x, y)) == 0
	return &same
}

// isExecutionHandoff 与 report 的交接轮次同一口径。
func isExecutionHandoff(m message) bool {
	return m.Fields["handoff"] != "" && m.Fields["execution_request"] == "" && m.Fields["resumes"] == "" && m.Fields["cancels"] == "" &&
		kindOf(m.From) == "owner" && !isCross(m.To) && kindOf(m.To) == "worker"
}

func (a *app) findings(t *Team, sub, task string) (*taskFindings, error) {
	rows, diags, ledgerErr := readOwnedLedger(filepath.Join(sub, ledgerName), task)
	if ledgerErr != "" {
		return nil, a.fail(L("台账读取失败：%s"), ledgerName)
	}
	f := &taskFindings{Schema: reportSchema, Team: t.TeamID, Task: task, Unpassed: []findingEvidence{}, Unrecorded: []findingReview{},
		Blocked: []findingBlocked{}, Followups: []findingFollowup{}, Repeated: []findingRepeat{}, Retries: []findingRetry{},
		Rejections: []findingRejection{}, Unreviewed: []findingReview{}, Errors: []reportError{}, rejected: map[string]int{},
		Rulings: []findingRuling{}, ReviewDelays: []findingDelay{}, Late: []findingLate{}, Undelivered: []findingLate{}, repairs: map[string]bool{}, patched: map[string][]timeRange{}}
	for _, d := range diags {
		f.Errors = append(f.Errors, refError("bad_ledger_line", strings.TrimPrefix(d, sub+string(filepath.Separator))))
	}
	// 台账丢了而正文还在：不能当作没有问题。
	if ledgerLost(sub) {
		f.Errors = append(f.Errors, reportError{Code: "ledger_missing", Detail: ledgerName})
	}
	last, order, delivered := indexLedger(rows)
	f.scope = newItemScope(sub, task, last, order)
	reqs := a.requestStates(t, rows, last, order, delivered)

	// 已送达的回报与声明，按送达先后。
	var said []ledgerMessage
	for _, req := range order {
		m := last[req]
		if m.deliveredFrom != 0 && !isCross(m.To) && (m.Fields["status"] != "" || !isRequest(m.message)) {
			said = append(said, m)
		}
	}
	sort.SliceStable(said, func(i, j int) bool { return said[i].deliveredFrom < said[j].deliveredFrom })

	type seen struct {
		req      string
		snapshot json.RawMessage
		n        int // 登记次序
		used     bool
	}
	passes, fails := map[string][]*seen{}, map[string][]*seen{}
	count := 0
	recorded := map[string]bool{} // 带证据行的回报
	type signal struct {
		row       int
		req, from string
	}
	var signals []signal
	// marks 是算返工的证据与解决它的回报：同一来源之后对同一份交接给过 pass 才清掉它此前的 fail，Worker 的 BLOCKED 由它对同一请求的 DONE 清掉。
	// 先后按回报首次登记算：Owner 在送达前就可能读过并派了返工。
	type mark struct {
		row            int
		worker, source string
		clears         bool
		on             []string // 审的是哪些交接；BLOCKED 一类记所答请求
	}
	var marks []mark
	handoffs := handoffOf(reqs)
	// targets 把所审的请求归到 w 的执行交接。
	targets := func(reviewed []string, w string) (out []string) {
		for _, x := range reviewed {
			if !strings.Contains(x, "/") {
				x = task + "/" + x
			}
			if last[x].To == w {
				out = append(out, cmp.Or(handoffs[x], x))
			}
		}
		return out
	}
	reports := map[string][]string{} // 请求 → 完结回报
	result := func(m ledgerMessage, keys, reviewed []string, id, outcome, check string, snapshot json.RawMessage) {
		count++
		row := &seen{req: m.Req, snapshot: snapshot, n: count}
		switch outcome {
		case "pass":
			// 只配最近一次同快照的 fail，且只配一次。
			var match *seen
			for _, k := range keys {
				for _, x := range fails[k] {
					if same := sameCode(x.snapshot, snapshot); !x.used && same != nil && *same && (match == nil || x.n > match.n) {
						match = x
					}
				}
			}
			if match != nil {
				match.used = true
				f.Retries = append(f.Retries, findingRetry{ID: id, Fail: match.req, Pass: m.Req})
			}
			for _, k := range keys {
				passes[k] = append(passes[k], row)
				if w, _, _ := strings.Cut(k, " "); kindOf(w) == "worker" {
					marks = append(marks, mark{m.registered, w, m.From, true, targets(reviewed, w)})
				}
			}
		case "fail", "blocked":
			item := findingEvidence{Req: m.Req, From: m.From, ID: id, Result: outcome, Check: check}
			var prev *seen
			for _, k := range keys {
				if p := passes[k]; len(p) > 0 && (prev == nil || p[len(p)-1].n > prev.n) {
					prev = p[len(p)-1]
				}
			}
			if prev != nil {
				item.Previous = &priorPass{Req: prev.req, SameSnapshot: sameCode(prev.snapshot, snapshot)}
			}
			f.Unpassed = append(f.Unpassed, item)
			// Advisor 只有 fail 算返工的证据；Worker 自己的 fail、blocked 都算。
			if outcome == "fail" || kindOf(m.From) == "worker" {
				for _, k := range keys {
					if w, _, _ := strings.Cut(k, " "); kindOf(w) == "worker" {
						marks = append(marks, mark{m.registered, w, m.From, false, targets(reviewed, w)})
					}
				}
			}
			signals = append(signals, signal{m.deliveredFrom, m.Req, m.From})
			if outcome == "fail" {
				for _, k := range keys {
					fails[k] = append(fails[k], row)
				}
			}
		}
	}
	for _, m := range said {
		status, to := m.Fields["status"], m.Fields["responds_to"]
		switch status {
		case "":
		case "BLOCKED", "CONTEXT_READY", "PAUSED":
			if status != "PAUSED" {
				f.Blocked = append(f.Blocked, findingBlocked{Req: m.Req, From: m.From, Status: status, Title: m.Title})
			}
			if status == "BLOCKED" {
				signals = append(signals, signal{m.deliveredFrom, m.Req, m.From})
				marks = append(marks, mark{m.registered, m.From, "BLOCKED", false, []string{to}})
			}
		default:
			if to != "" {
				reports[to] = append(reports[to], m.Req)
			}
			if status == "DONE" {
				marks = append(marks, mark{m.registered, m.From, "BLOCKED", true, []string{to}})
			}
		}
		body, err := readAcceptBody(sub, m.Req)
		if err != nil {
			f.Errors = append(f.Errors, reportError{Code: "body_unreadable", Detail: m.Req})
			recorded[m.Req] = true // 读不到不等于没附
			continue
		}
		_, inst, _ := strings.Cut(m.Req, "/")
		reviewed := []string{to}
		if kindOf(m.From) == "advisor" {
			reviewed = splitReqs(last[to].Fields["reviews"])
		}
		for _, b := range extractFenced(body) {
			if b.kind != "evidence" {
				continue
			}
			evs, errs := parseEvidenceBlock(b, inst+".md")
			for _, e := range errs {
				f.Errors = append(f.Errors, refError("evidence_invalid", e))
			}
			for _, e := range evs {
				recorded[m.Req] = true
				result(m, f.scope.keys(m.From, to, e.ID), reviewed, e.ID, e.Result, e.Check, e.Snapshot)
			}
		}
		// Owner 自审的结果与快照写在声明行里，没有单独的证据行。
		if status != "" || kindOf(m.From) != "owner" {
			continue
		}
		for _, b := range extractFenced(body) {
			if b.kind != "declaration" {
				continue
			}
			decls, _ := parseDeclBlock(b, inst+".md", m, false)
			for _, d := range decls {
				if w := last[d.handoff].To; d.kind == "self_review" && w != "" {
					result(m, []string{w + " " + d.id}, []string{d.handoff}, d.id, d.result, d.reason, d.snapshot)
				}
			}
		}
	}
	sort.SliceStable(signals, func(i, j int) bool { return signals[i].row < signals[j].row })

	// openOn 判断 x 在交接 h 上到第 row 行时仍未解决；h 为空时任何一次通过都算清掉。
	openOn := func(x mark, h string, row int) bool {
		return !x.clears && x.row < row && !slices.ContainsFunc(marks, func(c mark) bool {
			return c.clears && c.worker == x.worker && c.source == x.source && c.row > x.row && c.row < row &&
				(h == "" || slices.Contains(c.on, h))
		})
	}
	// open 判断 x 覆盖的交接里还有没解决的；几份可以分开通过。
	open := func(x mark, row int) bool {
		if len(x.on) == 0 {
			return openOn(x, "", row)
		}
		return slices.ContainsFunc(x.on, func(h string) bool { return openOn(x, h, row) })
	}
	previous := map[string]int{} // Worker → 上一个执行交接的登记行
	for _, q := range reqs {
		m := q.m
		if isCross(m.To) {
			continue
		}
		if q.state == "WAITING" || q.state == "BLOCKED" || q.state == "PAUSED" {
			f.Incomplete = true
		}
		if kindOf(m.From) == "owner" && kindOf(m.To) == "advisor" && q.state == "REPLIED" && q.answer != "" &&
			!slices.ContainsFunc(reports[m.Req], func(r string) bool { return recorded[r] }) {
			if x := (findingReview{Req: m.Req, Report: q.answer}); m.Fields["reviews"] != "" {
				f.Unrecorded = append(f.Unrecorded, x)
			} else {
				f.Unreviewed = append(f.Unreviewed, x)
			}
		}
		if !isExecutionHandoff(m.message) || q.state == "SUPERSEDED" || q.state == "CANCELLED" || m.deliveredFrom == 0 && m.Delivery != "UNKNOWN" {
			continue
		}
		// 换人接手：被替代交接上没解决的 fail 记在原 Worker 名下。
		for _, r := range splitReqs(m.Fields["replaces"]) {
			if !strings.Contains(r, "/") {
				r = task + "/" + r
			}
			if h := cmp.Or(handoffs[r], r); slices.ContainsFunc(marks, func(x mark) bool {
				return x.source != "BLOCKED" && slices.Contains(x.on, h) && openOn(x, h, m.registered)
			}) {
				f.repairs[m.Req] = true
			}
		}
		if from, ok := previous[m.To]; ok {
			after := ""
			for _, s := range signals {
				// 其他 Worker 自己的回报与本 Worker 的后续交接无关。
				if s.row > from && s.row < m.registered && (kindOf(s.from) != "worker" || s.from == m.To) {
					after = s.req
				}
			}
			// 返工只看派这份时仍未解决的问题。
			for _, x := range marks {
				if x.worker == m.To && x.row > from && open(x, m.registered) {
					f.repairs[m.Req] = true
				}
			}
			if after == "" {
				f.Unsignaled++
			} else {
				f.Followups = append(f.Followups, findingFollowup{Req: m.Req, To: m.To, After: after})
			}
		}
		previous[m.To] = m.registered
	}
	// 不另派交接、用补充消息派的修复：同一份交接上审查 fail 未解决时，从补充送达起算，到同一审查者通过为止。
	at := rowTimes(rows)
	for _, req := range order {
		m := last[req]
		if m.deliveredFrom == 0 || m.Delivery == "SYNC" || kindOf(m.From) != "owner" || isCross(m.To) || kindOf(m.To) != "worker" ||
			isExecutionHandoff(m.message) || m.Fields["cancels"] != "" {
			continue
		}
		h := handoffs[req]
		if r := m.Fields["execution_request"]; h == "" && r != "" {
			if !strings.Contains(r, "/") {
				r = task + "/" + r
			}
			h = cmp.Or(handoffs[r], r)
		}
		for _, x := range marks {
			// 补充发出前已通过的，下面算出的终点早于送达，不会成段。
			if x.clears || x.row >= m.registered || x.worker != m.To || kindOf(x.source) != "advisor" && kindOf(x.source) != "owner" || !slices.Contains(x.on, h) {
				continue
			}
			until := time.Time{}
			for _, c := range marks {
				if c.clears && c.worker == x.worker && c.source == x.source && c.row > x.row && slices.Contains(c.on, h) && (until.IsZero() || at[c.row].Before(until)) {
					until = at[c.row]
				}
			}
			if until.IsZero() || until.After(at[m.deliveredFrom]) {
				f.patched[h] = append(f.patched[h], timeRange{at[m.deliveredFrom], until})
			}
		}
	}
	for _, req := range order {
		if r := reports[req]; len(r) > 1 {
			f.Repeated = append(f.Repeated, findingRepeat{Req: req, Reports: r})
		}
	}

	f.waits(task, rows, last, order, reqs)
	// 有效与否用 accept 的声明判定；这里不比对快照，给一个不碰仓库的取法。
	listed := map[[4]string]bool{}
	for _, d := range evalAccept(sub, task, func(string, string, []string) (snapshot, error) { return snapshot{}, errors.New("unused") }, false).decls {
		// history 只是所指交接的索引换了新版，裁决本身没被取消或替代；同样的内容重发只列第一次。
		key := [4]string{d.handoff, d.id, d.reason, d.evidence}
		if d.kind == "ruling" && d.state != "invalid" && !listed[key] {
			listed[key] = true
			f.Rulings = append(f.Rulings, findingRuling{Req: d.msg.Req, ID: d.id, Reason: d.reason})
		}
	}
	f.readRejections(a, task)
	return f, nil
}

var bodyNameRe = regexp.MustCompile(`^[OWA][0-9]+-[0-9]{3,}\.md$`)

// ledgerLost：台账不存在或只剩空白，任务目录里却有消息正文。readOwnedLedger 把这两种都当作零行、无错误。
func ledgerLost(sub string) bool {
	p := filepath.Join(sub, ledgerName)
	if st, err := os.Stat(p); err == nil && !st.Mode().IsRegular() {
		return false // 读管道会阻塞
	}
	b, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, fs.ErrNotExist) || len(strings.TrimSpace(string(b))) > 0 {
		return false
	}
	ents, err := os.ReadDir(sub)
	return err == nil && slices.ContainsFunc(ents, func(e os.DirEntry) bool { return bodyNameRe.MatchString(e.Name()) })
}

// count 是清单条数，不含没有信号的后续交接。
func (f *taskFindings) count() int {
	return len(f.Unpassed) + len(f.Unrecorded) + len(f.Blocked) + len(f.Followups) + len(f.Repeated) + len(f.Retries) + len(f.Rejections) +
		len(f.Late) + len(f.Undelivered)
}

// waits 列两类等待事实：交接送达后多久才被审，以及迟到或没送到的补充消息。
func (f *taskFindings) waits(task string, rows []message, last map[string]ledgerMessage, order []string, reqs []reportRequest) {
	at := rowTimes(rows)
	end := ledgerSpan(at).to.Add(-time.Second)
	handoffs := handoffOf(reqs)
	var reviewing []timeRange
	first := map[string]ledgerMessage{} // 执行交接 → 最早送达的审查请求
	for _, q := range reqs {
		m := q.m
		// 与 report 的审查请求同一条件：设计咨询不算审查。
		if isCross(m.To) || kindOf(m.To) != "advisor" || kindOf(m.From) != "owner" || m.Fields["reviews"] == "" {
			continue
		}
		for _, s := range q.spans {
			if s.to.IsZero() {
				s.to = end
			}
			reviewing = append(reviewing, s)
		}
		if m.deliveredFrom == 0 {
			continue
		}
		for _, r := range splitReqs(m.Fields["reviews"]) {
			if !strings.Contains(r, "/") {
				r = task + "/" + r
			}
			h := handoffs[r]
			if x, seen := first[h]; h != "" && at[m.deliveredFrom].Compare(at[last[h].deliveredFrom]) >= 0 && (!seen || m.deliveredFrom < x.deliveredFrom) {
				first[h] = m
			}
		}
	}
	busy := spans(reviewing...)
	unwatched := func(from, to time.Time) *int64 {
		var n int64
		for _, s := range spans(timeRange{from, to}).minus(busy) {
			n += seconds(s.from, s.to)
		}
		return &n
	}
	for _, q := range reqs {
		m := q.m
		if !isExecutionHandoff(m.message) || m.deliveredFrom == 0 || q.state == "SUPERSEDED" || q.state == "CANCELLED" {
			continue
		}
		sent := at[m.deliveredFrom]
		x := findingDelay{Req: m.Req, To: m.To, Done: q.state == "REPLIED" && last[q.answer].Fields["status"] == "DONE"}
		if r, ok := first[m.Req]; ok {
			x.Review = r.Req
			n := seconds(sent, at[r.deliveredFrom])
			x.ToReview, x.Unwatched = &n, unwatched(sent, at[r.deliveredFrom])
			if x.Done && !at[r.deliveredFrom].Before(q.ended) {
				d := seconds(q.ended, at[r.deliveredFrom])
				x.DoneToReview = &d
			}
		} else if x.Done {
			x.Unwatched = unwatched(sent, end)
		}
		f.ReviewDelays = append(f.ReviewDelays, x)
	}

	hooked := map[string]bool{}
	for _, m := range rows {
		if m.Note == noteHookBlocked {
			hooked[m.Req] = true
		}
	}
	for _, req := range order {
		m := last[req]
		if kindOf(m.From) != "owner" || isCross(m.To) || kindOf(m.To) != "worker" || m.Delivery == "SYNC" || isExecutionHandoff(m.message) {
			continue
		}
		from := at[m.registered]
		// 收件人此刻手上有没结清的执行交接，补充才耽误事。
		if !slices.ContainsFunc(reqs, func(q reportRequest) bool {
			return q.m.To == m.To && isExecutionHandoff(q.m.message) && q.m.deliveredFrom > 0 &&
				!at[q.m.deliveredFrom].After(from) && (q.ended.IsZero() || from.Before(q.ended))
		}) {
			continue
		}
		x := findingLate{Req: req, To: m.To}
		if hooked[req] {
			x.Note = noteHookBlocked
		}
		switch {
		case m.deliveredFrom > 0:
			if n := seconds(from, at[m.deliveredFrom]); n >= int64(lateAfter/time.Second) {
				x.Seconds = &n
				f.Late = append(f.Late, x)
			}
		case m.Delivery != "UNKNOWN":
			f.Undelivered = append(f.Undelivered, x)
		}
	}
}

const findingsShown = 10

func printable(r rune) rune {
	if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
		return ' '
	}
	return r
}

// findingsList 打印一类清单，超过上限的只给数量。
func (a *app) findingsList(title string, n int, line func(int) string) {
	if n == 0 {
		return
	}
	a.outf("%s\n", title)
	for i := range min(n, findingsShown) {
		// check、标题等是成员写的自由文字：换行与终端控制符不得原样输出。
		a.outf("  %s\n", strings.Map(printable, line(i)))
	}
	if n > findingsShown {
		a.outf(L("  另有 %d 条，用 --json 查看\n"), n-findingsShown)
	}
}

func (a *app) printFindings(f *taskFindings) {
	a.outf(L("问题清单 %s / %s\n"), f.Team, f.Task)
	if f.Incomplete {
		a.outf("%s\n", L("仍有未结请求，清单不完整。"))
	}
	a.findingsList(L("未通过的结果"), len(f.Unpassed), func(i int) string {
		x := f.Unpassed[i]
		s := fmt.Sprintf("%s %s %s=%s  %s", x.Req, x.From, x.ID, x.Result, x.Check)
		if p := x.Previous; p != nil {
			switch {
			case p.SameSnapshot == nil:
				s += fmt.Sprintf(L("（同项此前最近一次通过：%s）"), p.Req)
			case *p.SameSnapshot:
				s += fmt.Sprintf(L("（同项此前最近一次通过：%s，快照相同）"), p.Req)
			default:
				s += fmt.Sprintf(L("（同项此前最近一次通过：%s，快照不同）"), p.Req)
			}
		}
		return s
	})
	a.findingsList(L("未记录结果的审查"), len(f.Unrecorded), func(i int) string {
		return fmt.Sprintf("%s → %s", f.Unrecorded[i].Req, f.Unrecorded[i].Report)
	})
	a.findingsList(L("受阻"), len(f.Blocked), func(i int) string {
		x := f.Blocked[i]
		return fmt.Sprintf("%s %s %s  %s", x.Req, x.From, x.Status, x.Title)
	})
	a.findingsList(L("后续执行交接"), len(f.Followups), func(i int) string {
		x := f.Followups[i]
		return fmt.Sprintf(L("%s → %s，之前最近一次：%s"), x.Req, x.To, x.After)
	})
	a.findingsList(L("同一请求多次回报"), len(f.Repeated), func(i int) string {
		return fmt.Sprintf("%s ← %s", f.Repeated[i].Req, strings.Join(f.Repeated[i].Reports, ", "))
	})
	a.findingsList(L("同一项、同一快照先 fail 后 pass"), len(f.Retries), func(i int) string {
		x := f.Retries[i]
		return fmt.Sprintf("%s  %s → %s", x.ID, x.Fail, x.Pass)
	})
	a.findingsList(L("补充消息迟到"), len(f.Late), func(i int) string {
		x := f.Late[i]
		return strings.TrimSpace(fmt.Sprintf("%s → %s  %s %s", x.Req, x.To, humanDuration(x.Seconds), x.Note))
	})
	a.findingsList(L("补充消息从未送达"), len(f.Undelivered), func(i int) string {
		x := f.Undelivered[i]
		return strings.TrimSpace(fmt.Sprintf("%s → %s  %s", x.Req, x.To, x.Note))
	})
	a.findingsList(L("被 send 拒绝"), len(f.Rejections), func(i int) string {
		x := f.Rejections[i]
		return fmt.Sprintf("%s %s ×%d", x.Member, x.Kind, x.Count)
	})
	// 裁决要列全，不按 findingsShown 截断。
	if len(f.Rulings) > 0 {
		a.outf("%s\n", L("裁决"))
		for _, x := range f.Rulings {
			a.outf("  %s\n", strings.Map(printable, fmt.Sprintf("%s %s  %s", x.Req, x.ID, x.Reason)))
		}
	}
	switch {
	case len(f.Errors) > 0:
		a.outf("%s\n", L("有记录读取失败，清单不完整。"))
	case f.count() == 0:
		a.outf("%s\n", L("没有可汇总的问题"))
	}
	a.findingsList(L("执行交接送达到首次送审"), len(f.ReviewDelays), func(i int) string {
		x := f.ReviewDelays[i]
		if x.Review == "" {
			if !x.Done {
				return fmt.Sprintf(L("%s → %s  尚未送审"), x.Req, x.To)
			}
			return fmt.Sprintf(L("%s → %s  已 DONE、从未送审，其间没有在途审查 %s"), x.Req, x.To, humanDuration(x.Unwatched))
		}
		s := fmt.Sprintf(L("%s → %s  %s 后送审 %s，其间没有在途审查 %s"), x.Req, x.To, humanDuration(x.ToReview), x.Review, humanDuration(x.Unwatched))
		if x.DoneToReview != nil {
			s += fmt.Sprintf(L("；DONE 后 %s 送审"), humanDuration(x.DoneToReview))
		}
		return s
	})
	a.findingsList(L("发给 Advisor、没写 reviews、答复也没附证据的请求（设计核对属正常）"), len(f.Unreviewed), func(i int) string {
		return fmt.Sprintf("%s → %s", f.Unreviewed[i].Req, f.Unreviewed[i].Report)
	})
	if f.Unsignaled > 0 {
		a.outf(L("另有 %d 个后续执行交接，之前没有登记未通过的结果\n"), f.Unsignaled)
	}
	for _, e := range f.Errors {
		a.outf("ERROR %s: %s\n", e.Code, strings.TrimSpace(e.Detail+" "+e.Message))
	}
}
