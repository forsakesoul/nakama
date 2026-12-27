package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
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
	Errors     []reportError      `json:"errors"`

	rejected map[string]int // 种类 → 次数，含不足两次的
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
		Rejections: []findingRejection{}, Errors: []reportError{}, rejected: map[string]int{}}
	for _, d := range diags {
		f.Errors = append(f.Errors, refError("bad_ledger_line", strings.TrimPrefix(d, sub+string(filepath.Separator))))
	}
	last, order, delivered := indexLedger(rows)
	reqs := requestStates(t, rows, last, order, delivered)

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
	}
	passes, fails := map[string][]seen{}, map[string][]seen{}
	recorded := map[string]bool{} // 带证据行的回报
	type signal struct {
		row       int
		req, from string
	}
	var signals []signal
	reports := map[string][]string{} // 请求 → 完结回报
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
				switch e.Result {
				case "pass":
					// 只配最近一次同快照的 fail，且只配一次。
					for i := len(fails[e.ID]) - 1; i >= 0; i-- {
						if x := sameCode(fails[e.ID][i].snapshot, e.Snapshot); x != nil && *x {
							f.Retries = append(f.Retries, findingRetry{ID: e.ID, Fail: fails[e.ID][i].req, Pass: m.Req})
							fails[e.ID] = slices.Delete(fails[e.ID], i, i+1)
							break
						}
					}
					passes[e.ID] = append(passes[e.ID], seen{m.Req, e.Snapshot})
				case "fail", "blocked":
					item := findingEvidence{Req: m.Req, From: m.From, ID: e.ID, Result: e.Result, Check: e.Check}
					if p := passes[e.ID]; len(p) > 0 {
						prev := p[len(p)-1]
						item.Previous = &priorPass{Req: prev.req, SameSnapshot: sameCode(prev.snapshot, e.Snapshot)}
					}
					f.Unpassed = append(f.Unpassed, item)
					signals = append(signals, signal{m.deliveredFrom, m.Req, m.From})
					if e.Result == "fail" {
						fails[e.ID] = append(fails[e.ID], seen{m.Req, e.Snapshot})
					}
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
		if m.Fields["reviews"] != "" && kindOf(m.From) == "owner" && kindOf(m.To) == "advisor" && q.state == "REPLIED" && q.answer != "" &&
			!slices.ContainsFunc(reports[m.Req], func(r string) bool { return recorded[r] }) {
			f.Unrecorded = append(f.Unrecorded, findingReview{Req: m.Req, Report: q.answer})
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
	if f.Unsignaled > 0 {
		a.outf(L("另有 %d 个后续执行交接，之前没有登记未通过的结果\n"), f.Unsignaled)
	}
	for _, e := range f.Errors {
		a.outf("ERROR %s: %s\n", e.Code, strings.TrimSpace(e.Detail+" "+e.Message))
	}
}
