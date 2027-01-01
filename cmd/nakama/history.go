package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// 历史小结：clean 删除任务目录前追加一行。除数字与代码（含请求号）外只有编组 id、任务名、成员键与引擎名；
// 不存标题、交接版本、正文、路径、会话 id、证据 id 与错误原文。
const (
	historyName   = "history.jsonl"
	historySchema = 1
)

type historyRequests struct {
	Total        int            `json:"total"`
	States       map[string]int `json:"states"`
	Types        map[string]int `json:"types"`
	BlockedStops int            `json:"blocked_stops"`
}

type historyReviews struct {
	Rounds     int `json:"rounds"`
	Pass       int `json:"pass"`
	Fail       int `json:"fail"`
	Blocked    int `json:"blocked"`
	Unrecorded int `json:"unrecorded"`
	Pending    int `json:"pending"`
	Withdrawn  int `json:"withdrawn"`
	// FirstResult 是首个有结论的审查；BeforeFirstPass 是首次通过前的审查次数，从未通过为 null。
	FirstResult     string `json:"first_result"`
	BeforeFirstPass *int   `json:"before_first_pass"`
	Regressed       int    `json:"regressed_items"`
}

type historyMember struct {
	Key            string      `json:"key"`
	Role           string      `json:"role"`
	Engine         *string     `json:"engine"`
	Retired        bool        `json:"retired"`
	Tokens         *tokenUsage `json:"tokens"`
	CostUSD        *float64    `json:"cost_usd"`
	CostReasons    []string    `json:"cost_reasons"`
	CostLowerBound bool        `json:"cost_lower_bound"`
}

type historyRound struct {
	Req   string       `json:"req"`
	To    string       `json:"to"`
	Usage *reportUsage `json:"usage"`
}

type historyUsage struct {
	Design       *reportUsage   `json:"design"`
	Unattributed *reportUsage   `json:"unattributed"`
	Rounds       []historyRound `json:"rounds"`
}

type historyEntry struct {
	Schema         int             `json:"schema"`
	Runtime        string          `json:"runtime"`
	Team           string          `json:"team"`
	Task           string          `json:"task"`
	Messages       int             `json:"messages"`
	Start          *string         `json:"start"`
	End            *string         `json:"end"`
	Seconds        *int64          `json:"seconds"`
	CleanedAt      string          `json:"cleaned_at"`
	Version        string          `json:"nakama_version"`
	RulesSHA256    string          `json:"rules_sha256"`
	Rounds         int             `json:"handoff_rounds"`
	Followups      int             `json:"followup_handoffs"`
	AfterFailure   int             `json:"followups_after_failure"`
	Repeated       int             `json:"repeated_reports"`
	Retries        int             `json:"same_snapshot_retries"`
	Rejections     map[string]int  `json:"send_rejections"`
	Repo           *string         `json:"repo"`
	Requests       historyRequests `json:"requests"`
	Reviews        historyReviews  `json:"reviews"`
	Evidence       map[string]int  `json:"evidence"`
	Strict         reportStrict    `json:"strict"`
	LegacyExempt   bool            `json:"legacy_exempt"`
	Forced         bool            `json:"forced"`
	Members        []historyMember `json:"members"`
	CostUSD        *float64        `json:"cost_usd"`
	CostLowerBound bool            `json:"cost_lower_bound"`
	PricesAsOf     string          `json:"prices_as_of"`
	CustomPrices   bool            `json:"custom_prices"`
	PriceSources   []string        `json:"price_sources,omitempty"`
	ModelsDevDate  string          `json:"models_dev_date,omitempty"`
	HandoffUsage   *historyUsage   `json:"handoff_usage,omitempty"`
	// NoDelivery：有执行交接但没有一条送达。
	NoDelivery bool              `json:"no_delivered_handoff,omitempty"`
	Ownership  *historyOwnership `json:"ownership,omitempty"`
	// 总耗时的拆分；算不出时省略，旧记录没有。
	Breakdown *timeBreakdown `json:"time_breakdown,omitempty"`
}

func (a *app) historyFile() string { return filepath.Join(a.st.base().dir, historyName) }

// historyLine 生成一个任务的小结行；台账缺失或为空时返回 nil。judged 与 snapshotOnly 来自本次清理的豁免前判定。
func (a *app) historyLine(t *Team, sub, task string, judged []acceptGap, snapshotOnly bool, exempt, forced bool) ([]byte, error) {
	defer a.memoSessions()()
	r, rows, err := a.collectReport(t, sub, task, time.Time{})
	if err != nil {
		return nil, errors.New(L("任务汇总失败，见上方诊断"))
	}
	last, order, _ := indexLedger(rows)
	if len(order) == 0 {
		return nil, nil
	}
	e := historyEntry{Schema: historySchema, Runtime: a.runtimeName(), Team: r.Team, Task: r.Task, Messages: len(order),
		Start: r.Period.Start, End: r.Period.End, Seconds: r.Period.Seconds,
		CleanedAt: time.Now().UTC().Format(time.RFC3339), Version: a.localVersion(), RulesSHA256: t.RulesSHA256,
		Rounds:   r.Handoffs.Rounds,
		Requests: historyRequests{Total: r.Requests.Total, States: r.Requests.States, BlockedStops: r.Requests.BlockedStops, Types: map[string]int{"execution": 0, "review": 0, "other": 0}},
		Evidence: map[string]int{"pass": 0, "fail": 0, "blocked": 0, "not_run": 0},
		Strict:   *strictSummary(judged), LegacyExempt: exempt, Forced: forced, Members: []historyMember{},
		CostUSD: r.CostUSD, CostLowerBound: r.CostLowerBound, PricesAsOf: r.PricesAsOf, CustomPrices: r.CustomPrices,
		PriceSources: r.PriceSources, ModelsDevDate: r.ModelsDevDate, Ownership: r.ownership}

	if len(judged) > 0 {
		e.Strict.SnapshotGapsOnly = &snapshotOnly
	}

	found, err := a.findings(t, sub, task)
	if err != nil {
		return nil, errors.New(L("任务汇总失败，见上方诊断"))
	}
	e.Followups, e.AfterFailure = len(found.Followups)+found.Unsignaled, len(found.Followups)
	e.Repeated, e.Retries, e.Rejections = len(found.Repeated), len(found.Retries), found.rejected
	e.Breakdown = a.breakdown(t, rows, found.repairs, found.patched, time.Time{})
	// 不在 Git 仓库里的编组没有仓库标识，不影响清理。
	if key, _, err := gitProject(t.CWD); err == nil {
		id := projectID(key)
		e.Repo = &id
	}

	e.NoDelivery = e.Rounds > 0 && !slices.ContainsFunc(order, func(req string) bool {
		m := last[req]
		return isHandoffRow(m.message) && m.deliveredFrom > 0
	})

	for _, req := range order {
		m := last[req]
		if !isRequest(m.message) {
			// 已送达回报里的证据只按结果计数；读不到的正文不影响清理。
			if m.Fields["responds_to"] == "" || m.deliveredFrom == 0 {
				continue
			}
			body, err := readAcceptBody(sub, m.Req)
			if err != nil {
				continue
			}
			_, inst, _ := strings.Cut(m.Req, "/")
			for _, b := range extractFenced(body) {
				if b.kind != "evidence" {
					continue
				}
				evs, _ := parseEvidenceBlock(b, inst+".md")
				for _, x := range evs {
					e.Evidence[x.Result]++
				}
			}
			continue
		}
		switch {
		case m.Fields["reviews"] != "" && kindOf(m.From) == "owner" && kindOf(m.To) == "advisor":
			e.Requests.Types["review"]++
		case m.Fields["handoff"] != "" && m.Fields["cancels"] == "" && kindOf(m.From) == "owner" && kindOf(m.To) == "worker":
			e.Requests.Types["execution"]++
		default:
			e.Requests.Types["other"]++
		}
	}

	v := r.Reviews
	e.Reviews = historyReviews{Rounds: v.Rounds, Pass: v.Pass, Fail: v.Fail, Blocked: v.Blocked, Unrecorded: v.Unrecorded, Pending: v.Pending, Withdrawn: v.Withdrawn}
	// 按“Worker 组 + id”记；一条合并审查的结论覆盖几个组时，退化只计一次。
	passed, regressed := map[string]bool{}, map[string]bool{}
	concluded := 0
	for _, x := range v.Items {
		if x.Result == "pending" || x.Result == "withdrawn" {
			continue
		}
		if concluded == 0 {
			e.Reviews.FirstResult = x.Result
		}
		if x.Result == "pass" && e.Reviews.BeforeFirstPass == nil {
			n := concluded
			e.Reviews.BeforeFirstPass = &n
		}
		concluded++
		for _, ev := range x.Evidence {
			keys := found.scope.keys(x.Advisor, x.Req, ev.ID)
			switch ev.Result {
			case "pass":
				for _, k := range keys {
					passed[k] = true
				}
			case "fail":
				counted := slices.ContainsFunc(keys, func(k string) bool { return regressed[k] })
				for _, k := range keys {
					if passed[k] {
						if !counted {
							e.Reviews.Regressed, counted = e.Reviews.Regressed+1, true
						}
						regressed[k] = true
					}
				}
			}
		}
	}
	for _, m := range r.Members {
		e.Members = append(e.Members, historyMember{m.Key, m.Role, m.Engine, m.Retired, m.Tokens, m.CostUSD, m.CostReasons, m.CostLowerBound})
	}
	if h := r.Handoffs; h.Rounds > 0 || h.Design != nil {
		u := &historyUsage{Design: h.Design, Unattributed: h.Unattributed, Rounds: []historyRound{}}
		for _, x := range h.Items {
			u.Rounds = append(u.Rounds, historyRound{Req: x.Req, To: x.To, Usage: x.Usage})
		}
		e.HandoffUsage = u
	}
	line, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	return append(line, '\n'), nil
}

// appendHistory 单次追加并落盘。内容总以换行开头：别的进程即使恰好写坏半行，本行仍独立成行；
// 读取跳过空行。
func appendHistory(path string, line []byte) (err error) {
	switch st, err := os.Lstat(path); {
	case err == nil && !st.Mode().IsRegular():
		return errors.New(L("历史小结文件不是普通文件；拒绝写入"))
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	if _, err := f.Write(append([]byte{'\n'}, line...)); err != nil {
		return err
	}
	return f.Sync()
}

// readHistory 按（运行时、编组、任务、时段起点）去重：取消息数最大的行，相同取首行。
// 删除中途失败后重跑会再写一行，那时正文可能已缺。
func readHistory(path string) (entries []historyEntry, bad int, err error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, 0, err
	}
	if !st.Mode().IsRegular() {
		return nil, 0, errors.New(L("历史小结文件不是普通文件"))
	}
	at := map[[4]string]int{}
	err = eachLine(path, func(line []byte) {
		if len(strings.TrimSpace(string(line))) == 0 {
			return
		}
		var e historyEntry
		if json.Unmarshal(line, &e) != nil || e.Schema != historySchema || e.Team == "" || e.Task == "" {
			bad++
			return
		}
		key := [4]string{e.Runtime, e.Team, e.Task, deref(e.Start)}
		i, seen := at[key]
		switch {
		case !seen:
			at[key] = len(entries)
			entries = append(entries, e)
		case e.Messages > entries[i].Messages:
			entries[i] = e
		}
	})
	return entries, bad, err
}

// status：严格验收满足、未豁免且有送达过的执行交接即通过，是否带 --force 不影响。合并、变基或删工作树之后清理只能强制，
// 清理时记下缺口只来自代码对不上或目录读不到、各必需项最近证据都通过的另算一类（这些证据未必针对同一份代码）；没记这一项的旧行仍按强制清理。
func (e *historyEntry) status() string {
	only := e.Strict.SnapshotGapsOnly
	switch {
	case !e.LegacyExempt && e.Strict.Satisfied:
		if e.Rounds == 0 || e.NoDelivery {
			return "no_handoff"
		}
		return "passed"
	case e.Forced && !e.LegacyExempt && e.Rounds > 0 && only != nil && *only:
		return "passed_then_changed"
	case e.Forced:
		return "forced"
	case e.LegacyExempt:
		return "exempt"
	}
	return "failed"
}

type historyTask struct {
	historyEntry
	Status  string `json:"status"`
	Overlap bool   `json:"overlap"`
}

type historyBucket struct {
	Tasks int     `json:"tasks"`
	Cost  float64 `json:"cost_usd"`
	lower bool    // 有任务缺金额或只是下限
}

type historyTotals struct {
	Tasks          int                      `json:"tasks"`
	Passed         int                      `json:"passed"`
	Changed        int                      `json:"passed_then_changed"`
	CostUSD        float64                  `json:"cost_usd"`
	CostPerPassed  *float64                 `json:"cost_per_passed_usd"`
	ByStatus       map[string]historyBucket `json:"by_status"`
	Overlapping    int                      `json:"overlapping_tasks"`
	CostMissing    int                      `json:"cost_missing_tasks"`
	CostLowerBound int                      `json:"cost_lower_bound_tasks"`
}

// summarizeHistory 只用当时存下的金额，不按现价重算。
func summarizeHistory(entries []historyEntry) ([]historyTask, historyTotals) {
	tasks := make([]historyTask, 0, len(entries))
	for _, e := range entries {
		tasks = append(tasks, historyTask{historyEntry: e, Status: e.status()})
	}
	slices.SortStableFunc(tasks, func(a, b historyTask) int { return strings.Compare(deref(a.End), deref(b.End)) })
	// 时间戳同为 UTC RFC3339，可按字符串比较；端点相接也算重叠（用量窗口含末秒）。
	for i := range tasks {
		for j := i + 1; j < len(tasks); j++ {
			a, b := &tasks[i], &tasks[j]
			if a.Runtime == b.Runtime && a.Team == b.Team && a.Start != nil && b.Start != nil && *a.Start <= deref(b.End) && *b.Start <= deref(a.End) &&
				!(a.Ownership.splits(b.Task) && b.Ownership.splits(a.Task)) {
				a.Overlap, b.Overlap = true, true
			}
		}
	}
	s := historyTotals{Tasks: len(tasks), ByStatus: map[string]historyBucket{}}
	for _, t := range tasks {
		b := s.ByStatus[t.Status]
		b.Tasks++
		b.lower = b.lower || t.CostUSD == nil || t.CostLowerBound
		if t.CostUSD != nil {
			b.Cost = roundUSD(b.Cost + *t.CostUSD)
			s.CostUSD = roundUSD(s.CostUSD + *t.CostUSD)
		} else {
			s.CostMissing++
		}
		s.ByStatus[t.Status] = b
		if t.CostUSD != nil && t.CostLowerBound {
			s.CostLowerBound++
		}
		if t.Overlap {
			s.Overlapping++
		}
	}
	s.Passed, s.Changed = s.ByStatus["passed"].Tasks, s.ByStatus["passed_then_changed"].Tasks
	if n := s.Passed + s.Changed; n > 0 {
		v := roundUSD(s.CostUSD / float64(n))
		s.CostPerPassed = &v
	}
	return tasks, s
}

func historyStatus(code string) string {
	switch code {
	case "passed":
		return L("通过")
	case "passed_then_changed":
		return L("最近证据都通过，但与清理时的代码对不上或目录已不在")
	case "failed":
		return L("未通过")
	case "exempt":
		return L("豁免")
	case "forced":
		return L("强制清理")
	case "no_handoff":
		return L("无执行交接")
	}
	return code
}

func (a *app) printHistoryRounds(h *historyUsage) {
	if h == nil || len(h.Rounds) == 0 {
		return
	}
	cost := func(u *reportUsage) string {
		if u == nil {
			return L("不可用")
		}
		return money(u.CostUSD, u.CostLowerBound)
	}
	if h.Design != nil {
		a.outf(L("    设计 %s\n"), cost(h.Design))
	}
	for _, r := range h.Rounds {
		a.outf("    %s → %s %s\n", r.Req, r.To, cost(r.Usage))
	}
	if h.Unattributed != nil {
		a.outf(L("    无法归属 %s\n"), cost(h.Unattributed))
	}
}

// currentRepo 是当前目录所在仓库的标识，与小结里记的是同一个；取不到为空。
func currentRepo() string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	key, _, err := gitProject(dir)
	if err != nil {
		return ""
	}
	return projectID(key)
}

// printHistory 列历史小结；here 只看当前仓库的记录。
func (a *app) printHistory(team string, here, asJSON bool) error {
	entries, bad, err := readHistory(a.historyFile())
	missing := errors.Is(err, fs.ErrNotExist)
	if err != nil && !missing {
		return a.fail(L("历史小结读取失败：%v"), err)
	}
	if team != "" {
		rt := a.pinned[team]
		entries = slices.DeleteFunc(entries, func(e historyEntry) bool { return e.Team != team || rt != "" && e.Runtime != rt })
	}
	if here {
		// 取不到仓库标识时什么都不给：别的项目的编组与任务名不能露出来。
		repo := currentRepo()
		entries = slices.DeleteFunc(entries, func(e historyEntry) bool { return repo == "" || deref(e.Repo) != repo })
		bad = 0
	}
	tasks, s := summarizeHistory(entries)
	// 归属标记只供归属计算与重叠判断，不进输出。
	for i := range tasks {
		tasks[i].Ownership = nil
	}
	if asJSON {
		a.writeJSON(struct {
			Schema   int           `json:"schema"`
			Tasks    []historyTask `json:"tasks"`
			Totals   historyTotals `json:"totals"`
			BadLines int           `json:"bad_lines"`
		}{historySchema, tasks, s, bad})
		return nil
	}
	if bad > 0 {
		a.warnf(L("历史小结有 %d 行无法解析，已跳过。"), bad)
	}
	if len(tasks) == 0 {
		a.outf("%s\n", L("还没有历史小结。"))
		return nil
	}
	for _, t := range tasks {
		mark := ""
		if t.Overlap {
			mark = L("  [时段重叠]")
		}
		end := deref(t.End)
		if end == "" {
			end = "-"
		}
		a.outf(L("%s  %s/%s  %s  交接 %d 轮  审查失败 %d 次  %s%s\n"), end, t.Team, t.Task, historyStatus(t.Status),
			t.Rounds, t.Reviews.Fail, money(t.CostUSD, t.CostLowerBound), mark)
		a.printHistoryRounds(t.HandoffUsage)
		a.printBreakdown(t.Breakdown)
	}
	lower := s.CostMissing+s.CostLowerBound > 0
	per := "-"
	if s.CostPerPassed != nil {
		per = money(s.CostPerPassed, lower)
	}
	if s.Changed > 0 {
		a.outf(L("任务 %d，通过 %d（其中 %d 个最近证据都通过，但与清理时的代码对不上或目录已不在），总金额 %s，总金额 ÷ 通过数 %s\n"), s.Tasks, s.Passed+s.Changed, s.Changed, money(&s.CostUSD, lower), per)
	} else {
		a.outf(L("任务 %d，通过 %d，总金额 %s，总金额 ÷ 通过数 %s\n"), s.Tasks, s.Passed, money(&s.CostUSD, lower), per)
	}
	for _, code := range []string{"failed", "exempt", "forced", "no_handoff"} {
		if b := s.ByStatus[code]; b.Tasks > 0 {
			a.outf(L("  其中%s %d 个，金额 %s（已计入总金额）\n"), historyStatus(code), b.Tasks, money(&b.Cost, b.lower))
		}
	}
	if s.Overlapping > 0 {
		a.outf(L("  %d 个任务与同编组其他任务时段重叠，总金额有重复计算。\n"), s.Overlapping)
	}
	if lower {
		a.outf(L("  %d 个任务没有金额，%d 个任务金额只是下限。\n"), s.CostMissing, s.CostLowerBound)
	}
	a.outf("%s\n", L("金额为清理时按当时单价折算的估算，不是账单。"))
	return nil
}
