package main

import (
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

	rejected map[string]int // 种类 → 次数，含不足两次的
	scope    itemScope
}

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
		Rejections: []findingRejection{}, Unreviewed: []findingReview{}, Errors: []reportError{}, rejected: map[string]int{}}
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
	reports := map[string][]string{} // 请求 → 完结回报
	result := func(m ledgerMessage, keys []string, id, outcome, check string, snapshot json.RawMessage) {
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
			}
		default:
			if to != "" {
				reports[to] = append(reports[to], m.Req)
			}
		}
		body, err := readAcceptBody(sub, m.Req)
		if err != nil {
			f.Errors = append(f.Errors, reportError{Code: "body_unreadable", Detail: m.Req})
			recorded[m.Req] = true // 读不到不等于没附
			continue
		}
		_, inst, _ := strings.Cut(m.Req, "/")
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
				result(m, f.scope.keys(m.From, to, e.ID), e.ID, e.Result, e.Check, e.Snapshot)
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
					result(m, []string{w + " " + d.id}, d.id, d.result, d.reason, d.snapshot)
				}
			}
		}
	}
	sort.SliceStable(signals, func(i, j int) bool { return signals[i].row < signals[j].row })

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
		if from, ok := previous[m.To]; ok {
			after := ""
			for _, s := range signals {
				// 其他 Worker 自己的回报与本 Worker 的后续交接无关。
				if s.row > from && s.row < m.registered && (kindOf(s.from) != "worker" || s.from == m.To) {
					after = s.req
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
	for _, req := range order {
		if r := reports[req]; len(r) > 1 {
			f.Repeated = append(f.Repeated, findingRepeat{Req: req, Reports: r})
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
	return len(f.Unpassed) + len(f.Unrecorded) + len(f.Blocked) + len(f.Followups) + len(f.Repeated) + len(f.Retries) + len(f.Rejections)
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
	a.findingsList(L("被 send 拒绝"), len(f.Rejections), func(i int) string {
		x := f.Rejections[i]
		return fmt.Sprintf("%s %s ×%d", x.Member, x.Kind, x.Count)
	})
	switch {
	case len(f.Errors) > 0:
		a.outf("%s\n", L("有记录读取失败，清单不完整。"))
	case f.count() == 0:
		a.outf("%s\n", L("没有可汇总的问题"))
	}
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
