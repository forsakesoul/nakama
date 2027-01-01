package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// report 只读地汇总一个任务：交接轮次、审查结论、各成员耗时与 token 用量、当前的严格验收缺口。
// 不写状态、台账、任务目录与会话记录。时间戳为 1 秒精度，负差按 0。

const reportSchema = 1

// reportError：Message 是给人看的文字（随语言变化），Detail 是引用（台账行、请求号）；不适用的省略。
type reportError struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// refError 把 "<文件>:<行> <原因>" 形式的诊断拆成引用与文字。
func refError(code, diag string) reportError {
	ref, why, _ := strings.Cut(diag, " ")
	return reportError{Code: code, Message: why, Detail: ref}
}

// teamErrorCode 给 resolveTeam 的失败归类，代码与 status --json 相同。
func (a *app) teamErrorCode(cliTeam string) string {
	if rt := os.Getenv("NAKAMA_RUNTIME"); rt != "" && !validRuntime(rt) {
		return "bad_runtime"
	}
	if cliTeam != "" {
		n := 0
		for _, name := range runtimeNames {
			if a.st.sub(name).exists(cliTeam) {
				n++
			}
		}
		if n > 1 && os.Getenv("NAKAMA_RUNTIME") == "" {
			return "team_ambiguous"
		}
		return "team_not_found"
	}
	switch {
	case a.anchor.PaneID == "":
		return "host"
	case len(a.st.findByPane(a.anchor.PaneID)) > 1:
		return "team_ambiguous"
	}
	return "team_not_found"
}

type reportPeriod struct {
	Start   *string `json:"start"`
	End     *string `json:"end"`
	Seconds *int64  `json:"seconds"`
	Open    bool    `json:"open"`
}

type reportHandoff struct {
	Req     string `json:"req"`
	Handoff string `json:"handoff"`
	To      string `json:"to"`
	Title   string `json:"title"`
	State   string `json:"state"`
	Active  *int64 `json:"active_seconds"`
	// 没有有效送达或送达时间读不出时为 null。
	Usage *reportUsage `json:"usage"`
}

type reportHandoffs struct {
	Rounds int             `json:"rounds"`
	Items  []reportHandoff `json:"items"`
	// Design 是第一次交接送达前；Unattributed 是按时间分不清属于哪一轮的部分。
	Design       *reportUsage `json:"design"`
	Unattributed *reportUsage `json:"unattributed"`
}

type reportCross struct {
	Count  int    `json:"count"`
	Reason string `json:"reason"`
}

type reportRequests struct {
	Total        int            `json:"total"`
	States       map[string]int `json:"states"`
	BlockedStops int            `json:"blocked_stops"`
	CrossTeam    *reportCross   `json:"cross_team"`
}

type reportDelivery struct {
	Count          int   `json:"count"`
	Total          int64 `json:"total_seconds"`
	Max            int64 `json:"max_seconds"`
	NeverDelivered int   `json:"never_delivered"`
	Unknown        int   `json:"unknown"`
}

type tokenUsage struct {
	Input      int64 `json:"input"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
	Output     int64 `json:"output"`
}

type reportMember struct {
	Key          string         `json:"key"`
	Role         string         `json:"role"`
	Retired      bool           `json:"retired"`
	Engine       *string        `json:"engine"`
	Requests     int            `json:"requests"`
	Active       *int64         `json:"active_seconds"`
	Paused       *int64         `json:"paused_seconds"`
	OpenSegments int            `json:"open_segments"`
	Delivery     reportDelivery `json:"delivery"`
	Tokens       *tokenUsage    `json:"tokens"`
	TokensReason *string        `json:"tokens_reason"`
	LowerBound   bool           `json:"tokens_lower_bound"`

	CostUSD        *float64      `json:"cost_usd"`
	CostReasons    []string      `json:"cost_reasons"`
	CostLowerBound bool          `json:"cost_lower_bound"`
	Models         []reportModel `json:"models"`
	UnpricedModels []string      `json:"unpriced_models"`

	// Busy 是该成员处理请求的时间（并集）；没有处理过请求时不写。
	Busy    *int64 `json:"busy_seconds,omitempty"`
	working bool

	used []*usageRecord
	// prices 是本成员各模型选定的单价；没有的模型不计价。
	prices map[string]modelPrice
}

type reportModel struct {
	Model    string     `json:"model"`
	Requests int        `json:"requests"`
	Tokens   tokenUsage `json:"tokens"`
	Write1h  int64      `json:"cache_write_1h"`
	Cost     *float64   `json:"cost_usd"`
}

type reportEvidence struct {
	ID     string `json:"id"`
	Result string `json:"result"`
}

type reportReview struct {
	Req      string           `json:"req"`
	Advisor  string           `json:"advisor"`
	Reviews  []string         `json:"reviews"`
	State    string           `json:"state"`
	Evidence []reportEvidence `json:"evidence"`
	Result   string           `json:"result"`
}

type reportReviews struct {
	Rounds     int            `json:"rounds"`
	Pass       int            `json:"pass"`
	Fail       int            `json:"fail"`
	Blocked    int            `json:"blocked"`
	Unrecorded int            `json:"unrecorded"`
	Pending    int            `json:"pending"`
	Withdrawn  int            `json:"withdrawn"`
	Items      []reportReview `json:"items"`
}

type reportStrict struct {
	Satisfied bool           `json:"satisfied"`
	Gaps      int            `json:"gaps"`
	Codes     map[string]int `json:"codes"`
	// 即时 report 恒填；history.jsonl 只在清理时的判定有缺口时填。
	SnapshotGapsOnly *bool `json:"snapshot_gaps_only,omitempty"`
}

type taskSummary struct {
	Schema   int            `json:"schema"`
	Team     string         `json:"team"`
	Task     string         `json:"task"`
	Period   reportPeriod   `json:"period"`
	Handoffs reportHandoffs `json:"handoffs"`
	Requests reportRequests `json:"requests"`
	Members  []reportMember `json:"members"`
	Reviews  reportReviews  `json:"reviews"`
	Strict   *reportStrict  `json:"strict"`
	Errors   []reportError  `json:"errors"`
	// 任务仍在进行、用量算到时段末尾之后时才写。
	UsageUntil *string `json:"usage_until,omitempty"`
	// 用时、每轮消息数与金额；台账没有时间记录时不写。
	Timing *TaskTiming `json:"timing,omitempty"`
	// 总耗时按类拆分；只有 report 与历史小结算它，面板用量不算。
	Breakdown *timeBreakdown `json:"time_breakdown,omitempty"`
	// 有别的任务时段重叠时才写。
	Attribution *reportAttribution `json:"attribution,omitempty"`

	CostUSD        *float64 `json:"cost_usd"`
	CostLowerBound bool     `json:"cost_lower_bound"`
	PricesAsOf     string   `json:"prices_as_of"`
	CustomPrices   bool     `json:"custom_prices"`
	// 用到内置表以外的单价时列出实际来源与 models.dev 价格的获取日期。
	PriceSources  []string `json:"price_sources,omitempty"`
	ModelsDevDate string   `json:"models_dev_date,omitempty"`

	tokensLowerBound bool
	ownership        *historyOwnership
}

func (a *app) cmdReport(args []string) error {
	asJSON := slices.Contains(args, "--json")
	var said bytes.Buffer
	out := a.stderr
	if asJSON {
		// 失败原因同时进 JSON 对象：调用方只解析标准输出。
		a.stderr = io.MultiWriter(out, &said)
		defer func() { a.stderr = out }()
	}
	failed := func(code string, err error) error {
		if asJSON {
			a.writeJSON(struct {
				Schema int           `json:"schema"`
				Errors []reportError `json:"errors"`
			}{reportSchema, []reportError{{Code: code, Message: strings.TrimSpace(strings.TrimPrefix(said.String(), "ERROR: "))}}})
		}
		return err
	}
	v, help, err := a.parseArgs(args, L("用法：nakama report --team <id> --task <task_id> [--json]\n")+L("      nakama report --history [--team <id>] [--repo] [--json]   # 历史小结\n")+L("      nakama report --team <id> --task <task_id> --findings [--json]   # 问题清单\n"), []string{"--team", "--task"}, []string{"--json", "--history", "--findings", "--repo"})
	if help {
		return nil
	}
	if err != nil {
		return failed("bad_argument", err)
	}
	task := first(v["--task"])
	_, findings := v["--findings"]
	_, here := v["--repo"]
	if _, history := v["--history"]; here && !history {
		return failed("bad_argument", a.fail(L("--repo 只能与 --history 一起使用。")))
	}
	if _, history := v["--history"]; history {
		if findings {
			return failed("bad_argument", a.fail(L("--history 不能与 --findings 同时使用。")))
		}
		if task != "" {
			return failed("bad_argument", a.fail(L("--history 不能与 --task 同时使用。")))
		}
		if err := a.printHistory(first(v["--team"]), here, asJSON); err != nil {
			return failed("history", err)
		}
		return nil
	}
	if task == "" {
		return failed("bad_argument", a.fail(L("report 需要 --task。")))
	}
	id, err := a.resolveTeam(first(v["--team"]), "", "")
	if err != nil {
		return failed(a.teamErrorCode(first(v["--team"])), err)
	}
	t, err := a.st.load(id)
	if err != nil {
		return failed("team_invalid", a.fail("%v", err))
	}
	sub, _, err := a.taskSubdir(t, task, false)
	if err != nil {
		return failed("task", err)
	}
	if findings {
		f, err := a.findings(t, sub, task)
		if err != nil {
			return failed("task", err)
		}
		if asJSON {
			a.writeJSON(f)
			return nil
		}
		a.printFindings(f)
		return nil
	}
	r, err := a.buildReport(t, sub, task)
	if err != nil {
		return failed("task", err)
	}
	if asJSON {
		a.writeJSON(r)
		return nil
	}
	a.printReport(r)
	return nil
}

func (a *app) writeJSON(v any) {
	b, _ := json.Marshal(v)
	a.outf("%s\n", b)
}

type reportRequest struct {
	m            ledgerMessage
	state        string
	active       int64
	paused       int64
	segments     int // 已闭合的执行段
	pauses       int
	open         bool
	blockedStops int
	answer       string      // 使请求结清的回报
	settled      int         // 使请求结清的那一行的送达行号；0 表示未结清
	spans        []timeRange // 处理中的时段；还没结束的 to 为零值
	ended        time.Time   // 结清时刻
	held         []timeRange // BLOCKED、PAUSED 等恢复的时段；还没恢复的 to 为零值
}

func seconds(from, to time.Time) int64 {
	if from.IsZero() || to.IsZero() || to.Before(from) {
		return 0
	}
	return int64(to.Sub(from) / time.Second)
}

// requestStates 按台账推出各请求的状态与执行、暂停时长。授权失效在这里判定：归属、findings 与报告看同一个状态。
func (a *app) requestStates(t *Team, rows []message, last map[string]ledgerMessage, order []string, delivered []ledgerMessage) []reportRequest {
	at := rowTimes(rows)
	var reqs []reportRequest
	for _, req := range order {
		m := last[req]
		if !isRequest(m.message) {
			continue
		}
		q := reportRequest{m: m, state: "WAITING"}
		if isCross(m.To) {
			q.state = replyState(req, last, nil, a.reads.crossReply(t, req, m.To))
			if peer, _ := splitCross(m.To); q.state != "REPLIED" && a.grantMoot(t, peer, m.Grant) {
				q.state = stateRevoked
			}
		} else {
			var running, stopped time.Time
			running = at[m.deliveredFrom]
			q.state, _ = replyStateResume(req, last, delivered, "WAITING", func(state string, row ledgerMessage) {
				done := state == "REPLIED" || state == "SUPERSEDED" || state == "CANCELLED"
				if q.settled == 0 && done {
					q.settled = row.deliveredFrom
				}
				if done && q.ended.IsZero() {
					q.ended = at[row.registered]
				}
				if !stopped.IsZero() && (done || state == "WAITING") {
					q.held = append(q.held, timeRange{stopped, at[row.registered]})
				}
				if done {
					stopped = time.Time{}
				}
				if (done || state == "BLOCKED" || state == "PAUSED") && !running.IsZero() {
					q.spans = append(q.spans, timeRange{running, at[row.registered]})
				}
				switch state {
				case "BLOCKED", "PAUSED", "REPLIED":
					if !running.IsZero() {
						q.active += seconds(running, at[row.registered])
						q.segments++
						running = time.Time{}
					}
					if state == "REPLIED" {
						q.answer = row.Req
						return
					}
					if state == "BLOCKED" {
						q.blockedStops++
					}
					stopped = at[row.registered]
				case "WAITING":
					running = at[row.deliveredFrom]
					if !stopped.IsZero() {
						q.paused += seconds(stopped, running)
						q.pauses++
						stopped = time.Time{}
					}
				}
			})
			if !stopped.IsZero() && (q.state == "BLOCKED" || q.state == "PAUSED") {
				q.held = append(q.held, timeRange{from: stopped})
			}
			q.open = q.state == "WAITING" && !running.IsZero() || q.state == "BLOCKED" || q.state == "PAUSED"
			if q.state == "WAITING" && !running.IsZero() {
				q.spans = append(q.spans, timeRange{from: running})
			}
		}
		reqs = append(reqs, q)
	}
	return reqs
}

// rowTimes 按行号（从 1 起）给出台账时间；无法解析的为零值。
func rowTimes(rows []message) []time.Time {
	at := make([]time.Time, len(rows)+1)
	for i, m := range rows {
		if ts, err := time.Parse(time.RFC3339, m.At); err == nil {
			at[i+1] = ts
		}
	}
	return at
}

func (a *app) buildReport(t *Team, sub, task string) (*taskSummary, error) {
	defer a.memoSessions()()
	if a.transcripts == nil {
		// 用量与真人对话读同一批记录：共用一份解析结果。
		cache := newUsageCache()
		load := a.parsed
		a.transcripts = cache.reader(context.Background())
		a.parsed = func(kind, path string) (*parsedTranscript, error) {
			return cache.load(context.Background(), kind, path)
		}
		defer func() { a.transcripts, a.parsed = nil, load }()
	}
	now := time.Now()
	r, rows, err := a.collectReport(t, sub, task, now)
	if err != nil {
		return nil, err
	}
	if found, err := a.findings(t, sub, task); err == nil {
		r.Breakdown = a.breakdown(t, rows, found.repairs, found.patched, now)
	}
	view := evalAccept(sub, task, takeSnapshot, true)
	gaps, _ := view.strictGaps(strictContext(t))
	r.Strict = strictSummary(gaps)
	only := view.snapshotGapsOnly(gaps)
	r.Strict.SnapshotGapsOnly = &only
	return r, nil
}

func strictSummary(gaps []acceptGap) *reportStrict {
	strict := &reportStrict{Satisfied: len(gaps) == 0, Gaps: len(gaps), Codes: map[string]int{}}
	for _, g := range gaps {
		strict.Codes[g.Code]++
	}
	return strict
}

// collectReport 汇总台账与会话记录，不做严格判定。同时返回台账行。
// now 是进行中任务的用量截止时刻；零值表示只算台账时段。
func (a *app) collectReport(t *Team, sub, task string, now time.Time) (*taskSummary, []message, error) {
	cfg, err := loadConfig()
	if err != nil {
		return nil, nil, a.fail("%v", err)
	}
	book := priceBook{cache: loadPriceCache(a.st.base().dir)}
	if book.custom, err = cfg.tokenPrices(); err != nil {
		return nil, nil, a.fail("%v", err)
	}
	if book.overrides, err = cfg.priceModels(); err != nil {
		return nil, nil, a.fail("%v", err)
	}
	rows, diags, ledgerErr := a.ledgerOf(filepath.Join(sub, ledgerName), task)
	if ledgerErr != "" {
		return nil, nil, a.fail(L("台账读取失败：%s"), ledgerName)
	}
	r := &taskSummary{Schema: reportSchema, Team: t.TeamID, Task: task, Errors: []reportError{}, PricesAsOf: pricesAsOf,
		Handoffs: reportHandoffs{Items: []reportHandoff{}}, Members: []reportMember{}, Reviews: reportReviews{Items: []reportReview{}},
		Requests: reportRequests{States: map[string]int{"WAITING": 0, "PAUSED": 0, "BLOCKED": 0, "REPLIED": 0, "SUPERSEDED": 0, "CANCELLED": 0}}}
	for _, d := range diags {
		// 诊断带任务目录全路径，只保留文件名与行号。
		r.Errors = append(r.Errors, refError("bad_ledger_line", strings.TrimPrefix(d, sub+string(filepath.Separator))))
	}
	at := rowTimes(rows)
	attributed := a.attribute(t, task, rows, len(diags) > 0, now)
	r.Attribution = attributed.report()
	start, end := attributed.me.span.from, attributed.me.span.to
	if !end.IsZero() {
		end = end.Add(-time.Second)
	}
	if !start.IsZero() {
		s, e, n := start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339), seconds(start, end)
		r.Period = reportPeriod{Start: &s, End: &e, Seconds: &n}
	}
	if until := attributed.me.until; until.After(attributed.me.span.to) {
		v := until.Add(-time.Second).UTC().Format(time.RFC3339)
		r.UsageUntil = &v
	}

	last, order, delivered := indexLedger(rows)
	reqs := a.requestStates(t, rows, last, order, delivered)

	members := map[string]*reportMember{}
	member := func(key string) *reportMember {
		if members[key] == nil {
			members[key] = &reportMember{Key: key, Role: kindOf(key), CostReasons: []string{}, Models: []reportModel{}, UnpricedModels: []string{}}
		}
		return members[key]
	}
	for _, key := range t.members() {
		e := t.role(key).Engine
		member(key).Engine = &e
	}
	for i := range t.Retired {
		x := &t.Retired[i]
		m := member(memberKey(x.Role, x.Instance))
		e := x.Engine
		m.Retired, m.Engine = true, &e
	}
	for _, m := range rows {
		member(m.From)
		if !isCross(m.To) {
			member(m.To)
		}
	}

	add := func(p **int64, n int64) {
		if *p == nil {
			*p = new(int64)
		}
		**p += n
	}
	var marks []roundMark // 与 r.Handoffs.Items 同序
	for _, q := range reqs {
		m := q.m
		r.Requests.Total++
		r.Requests.States[q.state]++
		r.Requests.BlockedStops += q.blockedStops
		if q.state == "WAITING" || q.state == "BLOCKED" || q.state == "PAUSED" {
			r.Period.Open = true
		}
		timed := q.state != "SUPERSEDED" && q.state != "CANCELLED"
		var active *int64
		if timed && q.segments > 0 {
			active = &q.active
		}
		if isExecutionHandoff(m.message) {
			r.Handoffs.Items = append(r.Handoffs.Items, reportHandoff{Req: m.Req, Handoff: m.Fields["handoff"], To: m.To, Title: m.Title, State: q.state, Active: active})
			marks = append(marks, roundMark{to: m.To, delivered: m.deliveredFrom, settled: q.settled})
		}
		if isCross(m.To) {
			if r.Requests.CrossTeam == nil {
				r.Requests.CrossTeam = &reportCross{Reason: "cross_team_recipient"}
			}
			r.Requests.CrossTeam.Count++
			continue
		}
		who := member(m.To)
		who.Requests++
		if timed {
			if q.segments > 0 {
				add(&who.Active, q.active)
			}
			if q.pauses > 0 {
				add(&who.Paused, q.paused)
			}
			if q.open {
				who.OpenSegments++
			}
		}
		if reviews := m.Fields["reviews"]; reviews != "" && kindOf(m.From) == "owner" && kindOf(m.To) == "advisor" {
			r.addReview(sub, q, splitReqs(reviews))
		}
	}
	r.Handoffs.Rounds = len(r.Handoffs.Items)

	// SYNC 行是同步答复，从不反向投递，不算投递。
	for _, req := range order {
		m := last[req]
		if isCross(m.To) || m.Delivery == "SYNC" {
			continue
		}
		d := &member(m.To).Delivery
		if m.deliveredFrom == 0 {
			// 结果不明不能算作没送到。
			if m.Delivery == "UNKNOWN" {
				d.Unknown++
			} else {
				d.NeverDelivered++
			}
			continue
		}
		wait := seconds(at[m.registered], at[m.deliveredFrom])
		d.Count++
		d.Total += wait
		d.Max = max(d.Max, wait)
	}

	var keys []string
	for k := range members {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		ri, rj := slices.Index(roleOrder, kindOf(keys[i])), slices.Index(roleOrder, kindOf(keys[j]))
		return ri < rj || ri == rj && keyInstance(keys[i]) < keyInstance(keys[j])
	})
	a.reportTokens(t, attributed, keys, members, r, book)
	for _, k := range keys {
		r.Members = append(r.Members, *members[k])
	}
	r.ownership = attributed.ownership(r.Members)
	involved := map[string]bool{}
	for _, m := range rows {
		involved[m.From], involved[m.To] = true, true
	}
	plan := planRounds(at, marks)
	design, rounds, unattributed := splitRounds(plan, r.Members, involved)
	r.Handoffs.Design, r.Handoffs.Unattributed = design, unattributed
	for i, u := range rounds {
		r.Handoffs.Items[i].Usage = u
	}
	if !now.IsZero() {
		r.Timing = a.taskTiming(t, task, rows, reqs, plan, r, now, len(diags) > 0)
	}

	return r, rows, nil
}

func (r *taskSummary) addReview(sub string, q reportRequest, reviewed []string) {
	item := reportReview{Req: q.m.Req, Advisor: q.m.To, Reviews: reviewed, State: q.state, Evidence: []reportEvidence{}, Result: "unrecorded"}
	switch q.state {
	case "WAITING", "BLOCKED", "PAUSED":
		item.Result = "pending"
	case "SUPERSEDED", "CANCELLED":
		item.Result = "withdrawn"
	}
	if q.answer != "" {
		body, err := readAcceptBody(sub, q.answer)
		if err != nil {
			r.Errors = append(r.Errors, reportError{Code: "body_unreadable", Detail: q.answer})
		}
		_, inst, _ := strings.Cut(q.answer, "/")
		for _, b := range extractFenced(body) {
			if b.kind != "evidence" {
				continue
			}
			evs, errs := parseEvidenceBlock(b, inst+".md")
			for _, e := range errs {
				r.Errors = append(r.Errors, refError("evidence_invalid", e))
			}
			for _, e := range evs {
				item.Evidence = append(item.Evidence, reportEvidence{e.ID, e.Result})
			}
		}
		count := map[string]int{}
		for _, e := range item.Evidence {
			count[e.Result]++
		}
		switch {
		case count["fail"] > 0:
			item.Result = "fail"
		case count["blocked"] > 0:
			item.Result = "blocked"
		case len(item.Evidence) > 0 && count["pass"] == len(item.Evidence):
			item.Result = "pass"
		}
	}
	r.Reviews.Rounds++
	switch item.Result {
	case "pass":
		r.Reviews.Pass++
	case "fail":
		r.Reviews.Fail++
	case "blocked":
		r.Reviews.Blocked++
	case "pending":
		r.Reviews.Pending++
	case "withdrawn":
		r.Reviews.Withdrawn++
	default:
		r.Reviews.Unrecorded++
	}
	r.Reviews.Items = append(r.Reviews.Items, item)
}

// ---- 文本输出 ----

func humanDuration(n *int64) string {
	if n == nil {
		return "-"
	}
	d := time.Duration(*n) * time.Second
	switch {
	case d >= time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d/time.Hour), int(d%time.Hour/time.Minute))
	case d >= time.Minute:
		return fmt.Sprintf("%dm%02ds", int(d/time.Minute), int(d%time.Minute/time.Second))
	}
	return fmt.Sprintf("%ds", *n)
}

func humanTokens(n int64) string {
	switch {
	case n >= 999_950:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1000:
		return fmt.Sprintf("%.0fK", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}

// money：下限加“≥”，算不出写“不可用”。
func money(v *float64, lowerBound bool) string {
	switch {
	case v == nil:
		return L("不可用")
	// 不足 1 美分的下限只能说大于零，说不了小于 1 美分。
	case *v > 0 && *v < 0.01 && lowerBound:
		return ">$0.00"
	case *v > 0 && *v < 0.01:
		return "<$0.01"
	case lowerBound:
		return fmt.Sprintf("≥$%.2f", *v)
	}
	return fmt.Sprintf("$%.2f", *v)
}

func tokenReason(code string) string {
	switch code {
	case "orca_unsupported":
		return L("Orca 编组暂不支持")
	case "unsupported_engine":
		return L("该引擎暂不支持")
	case "no_session":
		return L("台账与状态中没有该成员的会话")
	case "transcript_missing":
		return L("找不到会话记录")
	case "transcript_unreadable":
		return L("会话记录读取失败")
	case "no_sqlite":
		return L("本机没有 sqlite3")
	case "db_busy":
		return L("会话数据库正忙")
	case "db_timeout":
		return L("读取会话数据库超时")
	case "db_changing":
		return L("会话数据库正在变化")
	case "db_wal_only":
		return L("会话数据库只剩 -wal，暂时读不了")
	case "db_truncated":
		return L("会话数据库输出不完整")
	case "no_token_events":
		return L("会话记录中没有用量事件")
	case "no_period":
		return L("台账没有时间记录")
	case "bad_ledger_line":
		return L("台账有坏行")
	case "summary_overlap":
		return L("旧小结时段重叠，可能重复计算")
	}
	return code
}

func totalTokens(u tokenUsage) string {
	return humanTokens(u.Input + u.CacheRead + u.CacheWrite + u.Output)
}

// usageLine 是一段用量的一行文字：合计与各成员。
func usageLine(u *reportUsage) string {
	tokens := L("不可用")
	if u.Tokens != nil {
		tokens = totalTokens(*u.Tokens)
		if u.tokensLower {
			tokens = "≥" + tokens
		}
	}
	line := fmt.Sprintf(L("token %s，金额 %s"), tokens, money(u.CostUSD, u.CostLowerBound))
	var parts []string
	for _, p := range u.Members {
		switch {
		case p.Tokens == nil:
			why := ""
			if p.TokensReason != nil {
				why = tokenReason(*p.TokensReason)
			}
			parts = append(parts, fmt.Sprintf(L("%s 不可用（%s）"), p.Key, why))
		case p.TokensReason != nil:
			parts = append(parts, fmt.Sprintf(L("%s %s %s（下限：%s）"), p.Key, totalTokens(*p.Tokens), money(p.CostUSD, p.CostLowerBound), tokenReason(*p.TokensReason)))
		case p.badLines:
			parts = append(parts, fmt.Sprintf("%s ≥%s %s", p.Key, totalTokens(*p.Tokens), money(p.CostUSD, p.CostLowerBound)))
		default:
			parts = append(parts, fmt.Sprintf("%s %s %s", p.Key, totalTokens(*p.Tokens), money(p.CostUSD, p.CostLowerBound)))
		}
	}
	if len(parts) > 0 {
		line += fmt.Sprintf(L("（%s）"), strings.Join(parts, L("；")))
	}
	if u.odd {
		line += L("（估算不准：有非标准费率的请求，仍按标准价计）")
	}
	return line
}

// taskTokens 是各成员读到的 token 总数；有成员缺数据时加“≥”，一个都没有写“不可用”。
func taskTokens(r *taskSummary) string {
	var sum tokenUsage
	read := false
	for _, m := range r.Members {
		if m.Tokens != nil {
			sum.add(*m.Tokens)
			read = true
		}
	}
	switch {
	case !read:
		return L("不可用")
	case r.tokensLowerBound:
		return "≥" + totalTokens(sum)
	}
	return totalTokens(sum)
}

// priceNote 写明金额实际用到的单价来源与日期。
func priceNote(r *taskSummary) string {
	if r.PriceSources == nil {
		return fmt.Sprintf(L("内置单价截至 %s"), r.PricesAsOf)
	}
	var parts []string
	for _, s := range r.PriceSources {
		switch s {
		case sourceModels:
			parts = append(parts, fmt.Sprintf(L("models.dev 单价（%s 获取）"), r.ModelsDevDate))
		case sourceBuiltin:
			parts = append(parts, fmt.Sprintf(L("内置单价截至 %s"), r.PricesAsOf))
		case sourceCustom:
			parts = append(parts, L("自定义单价"))
		}
	}
	return strings.Join(parts, L("；"))
}

func (a *app) printAttribution(x *reportAttribution) {
	if x == nil || len(x.SplitWith) == 0 {
		a.outf("%s\n", L("token 按时间段归属：同一会话在此时段内的其他工作也计入。"))
	} else {
		a.outf(L("同编组任务 %s 与本任务时段重叠：重叠部分按成员当时在做的任务归属，只计入一个任务；Owner 同时推进多个任务时按最近一次收发估算。同一会话里与编组任务无关的工作仍计入。\n"), strings.Join(x.SplitWith, ", "))
	}
	if x == nil {
		return
	}
	if len(x.UnsplitWith) > 0 {
		a.outf(L("无法与同编组任务 %s 拆分（台账读不出或有坏行，或只有旧版本的小结），重叠部分可能重复计算。\n"), strings.Join(x.UnsplitWith, ", "))
	}
	if x.HistoryUnreadable {
		a.outf("%s\n", L("历史小结读取失败或有无法解析的行，已清理任务的用量可能没扣全，可能重复计算。"))
	}
}

func (a *app) printReport(r *taskSummary) {
	a.outf(L("任务小结 %s / %s\n"), r.Team, r.Task)
	if r.Period.Start != nil {
		state := L("请求均已结清")
		if r.Period.Open {
			state = L("仍有未结请求")
		}
		if r.UsageUntil != nil {
			a.outf(L("时段 %s → %s（%s，%s）；任务仍在进行，用量算到 %s\n"), *r.Period.Start, *r.Period.End, humanDuration(r.Period.Seconds), state, *r.UsageUntil)
		} else {
			a.outf(L("时段 %s → %s（%s，%s）；最后一条台账记录之后 Owner 的工作不计入\n"), *r.Period.Start, *r.Period.End, humanDuration(r.Period.Seconds), state)
		}
	}
	timing := r.Timing
	{
		// 总耗时这一行总是写：没写时读小结的人会拿时段或各轮用时自己算。
		var total, busy *int64
		if timing != nil {
			total, busy = timing.Total, timing.Busy
		}
		line := fmt.Sprintf(L("总耗时 %s，其中有成员在做的时间 %s"), spent(total), spent(busy))
		if timing != nil && timing.Running {
			line += L("（仍在进行）")
		}
		a.outf("%s\n", line)
	}
	// stat 是第 i 轮的用时与条数；i 为 -1 时是设计与讨论。
	stat := func(i int) *RoundStat {
		switch {
		case timing == nil:
			return &RoundStat{}
		case i < 0:
			return timing.Design
		}
		return &timing.Rounds[i]
	}
	a.outf(L("交接 %d 轮\n"), r.Handoffs.Rounds)
	if u := r.Handoffs.Design; u != nil && r.Handoffs.Rounds > 0 {
		a.outf(L("  设计：%s\n"), usageLine(u))
		a.printRoundStat(stat(-1), true)
	}
	for i, h := range r.Handoffs.Items {
		a.outf("  %s %s → %s %s %s  %s\n", h.Req, h.Handoff, h.To, h.State, humanDuration(h.Active), h.Title)
		if h.Usage != nil {
			a.outf("     %s\n", usageLine(h.Usage))
		} else {
			a.outf("%s\n", L("     本轮用量不可用（没有送达记录或送达时间读不出）"))
		}
		a.printRoundStat(stat(i), true)
	}
	if u := r.Handoffs.Unattributed; u != nil && r.Handoffs.Rounds > 0 {
		var rest *RoundStat
		if timing != nil {
			rest = timing.Unattributed
		}
		a.outf(L("  无法归属：%s\n"), usageLine(u))
		a.printRoundStat(rest, false)
		a.outf("%s\n", L("     多个 Worker 同时执行时，Owner、Advisor 的用量分不清属于哪一轮；送达时间读不出的时段也记在这里。"))
	}
	if timing != nil && r.Handoffs.Rounds > 0 {
		a.outf("%s\n", L("几轮可以同时进行，各轮用时相加可能大于总耗时。"))
		a.printTimeline(timing)
	}
	a.printBreakdown(r.Breakdown)
	s := r.Requests.States
	a.outf(L("请求 %d：已回复 %d，等待 %d，阻塞 %d，暂停 %d，已替代 %d，已取消 %d；BLOCKED 共 %d 次\n"),
		r.Requests.Total, s["REPLIED"], s["WAITING"], s["BLOCKED"], s["PAUSED"], s["SUPERSEDED"], s["CANCELLED"], r.Requests.BlockedStops)
	if n := s[stateRevoked]; n > 0 {
		a.outf(L("  其中跨仓授权撤销后不再需要答复 %d\n"), n)
	}
	if c := r.Requests.CrossTeam; c != nil {
		a.outf(L("  其中跨编组请求 %d（对方不在本编组，不计时长）\n"), c.Count)
	}
	v := r.Reviews
	a.outf(L("审查 %d 轮：通过 %d，失败 %d，阻塞 %d，未记录 %d，未出结论 %d，已撤回 %d\n"), v.Rounds, v.Pass, v.Fail, v.Blocked, v.Unrecorded, v.Pending, v.Withdrawn)
	for _, x := range v.Items {
		var ev []string
		for _, e := range x.Evidence {
			ev = append(ev, e.ID+"="+e.Result)
		}
		a.outf("  %s %s [%s] %s → %s %s\n", x.Req, x.Advisor, strings.Join(x.Reviews, ","), x.State, x.Result, strings.Join(ev, " "))
	}
	a.outf("%s\n", L("成员"))
	for _, m := range r.Members {
		engine := "-"
		if m.Engine != nil {
			engine = *m.Engine
		}
		if m.Retired {
			engine += L("（停用实例）")
		}
		a.outf(L("  %s %s：请求 %d，执行 %s，暂停 %s，未闭合 %d；收到投递 %d 次，等待合计 %s、最长 %s，未送达 %d，结果不明 %d\n"),
			m.Key, engine, m.Requests, humanDuration(m.Active), humanDuration(m.Paused), m.OpenSegments,
			m.Delivery.Count, humanDuration(&m.Delivery.Total), humanDuration(&m.Delivery.Max), m.Delivery.NeverDelivered, m.Delivery.Unknown)
		if u := m.Tokens; u != nil {
			note := ""
			if m.LowerBound {
				note = fmt.Sprintf(L("（下限：%s）"), tokenReason(*m.TokensReason))
			} else if slices.Contains(m.CostReasons, "transcript_bad_lines") {
				note = L("（下限：会话记录有无法解析的行）")
			}
			a.outf(L("     token：输入 %s，缓存读 %s，缓存写 %s，输出 %s%s\n"), humanTokens(u.Input), humanTokens(u.CacheRead), humanTokens(u.CacheWrite), humanTokens(u.Output), note)
		} else if m.TokensReason != nil {
			a.outf(L("     token：不可用（%s）\n"), tokenReason(*m.TokensReason))
		}
		if m.Tokens != nil || m.TokensReason != nil {
			note := ""
			if slices.Contains(m.CostReasons, "nonstandard_rate") {
				note += L("（估算不准：有非标准费率的请求，仍按标准价计）")
			}
			if slices.Contains(m.CostReasons, "no_request_records") {
				note += L("（下限：Codex 记录没有逐请求用量，按累计事件推算）")
			}
			if slices.Contains(m.CostReasons, "transcript_bad_lines") {
				note += L("（下限：会话记录有无法解析的行）")
			}
			if len(m.UnpricedModels) > 0 {
				names := slices.Clone(m.UnpricedModels)
				for i, n := range names {
					if n == "" {
						names[i] = L("未知型号")
					}
				}
				note += fmt.Sprintf(L("（无单价：%s）"), strings.Join(names, ", "))
			}
			if slices.Contains(m.CostReasons, "price_models_unavailable") {
				note += L("（price_models 指定的条目没有缓存到可用单价）")
			}
			a.outf(L("     金额：%s%s\n"), money(m.CostUSD, m.CostLowerBound), note)
		}
	}
	a.outf(L("token 合计 %s，金额合计 %s（%s）\n"), taskTokens(r), money(r.CostUSD, r.CostLowerBound), priceNote(r))
	a.outf("%s\n", L("金额是按公开单价折算的估算，不是账单；认不出的折扣与加价（合同价、订阅、区域处理、后台请求折扣、Codex 的 12 小时缓存写与子代理）不在内。"))
	a.printAttribution(r.Attribution)
	if x := r.Strict; x != nil {
		if x.Satisfied {
			a.outf("%s\n", L("严格验收（当前）：满足"))
		} else {
			var codes []string
			for c, n := range x.Codes {
				codes = append(codes, fmt.Sprintf("%s×%d", c, n))
			}
			sort.Strings(codes)
			a.outf(L("严格验收（当前）：缺口 %d 项（%s）\n"), x.Gaps, strings.Join(codes, ", "))
			if x.SnapshotGapsOnly != nil && *x.SnapshotGapsOnly {
				a.outf("%s\n", L("各必需项最近一次证据都是通过，缺口来自当前代码与当时快照不同，或代码目录已无法读取；这不代表审查未通过，也不代表之后的改动已审查。"))
			}
		}
	}
	for _, e := range r.Errors {
		a.outf("ERROR %s: %s\n", e.Code, strings.TrimSpace(e.Detail+" "+e.Message))
	}
}
