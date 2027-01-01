package main

// 没有当前任务的编组给编组累计：从建组到现在全部成员（含换过的）的用量。
// 已清理任务以历史小结为准，会话记录里被小结认领的时段剔除，两边不重复。

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type usageTotal struct {
	mark string
	out  TeamUsage
}

// teamCreated 取规则快照、台账、历史小结与停用记录里最早的时间：快照可能重写过，单看它会漏掉之前的用量。
func teamCreated(a *app, t *Team, tasks map[string][]message, entries []historyEntry) (from time.Time) {
	earlier := func(at time.Time) {
		if !at.IsZero() && (from.IsZero() || at.Before(from)) {
			from = at
		}
	}
	if fi, err := os.Stat(a.st.ruleFile(t.TeamID)); err == nil {
		earlier(fi.ModTime())
	}
	for _, rows := range tasks {
		earlier(ledgerSpan(rowTimes(rows)).from)
	}
	for _, e := range entries {
		at, _ := time.Parse(time.RFC3339, deref(e.Start))
		earlier(at)
	}
	for _, r := range t.Retired {
		at, _ := time.Parse(time.RFC3339, r.At)
		earlier(at)
	}
	// 台账与快照的时间精度不同，向前取整到秒。
	return from.Truncate(time.Second)
}

// usageMark 是一个编组算用量要读的全部文件的状态：状态与规则快照、各任务台账（归属要看同组其他任务）、
// 历史小结、配置与价目、成员记录。
func usageMark(a *app, t *Team, tasks map[string][]message, sources map[string]*memberSource) string {
	var mark strings.Builder
	for _, path := range []string{a.st.file(t.TeamID), a.st.ruleFile(t.TeamID), a.historyFile(), a.memberSessionsFile(), configFile(),
		filepath.Join(filepath.Dir(configFile()), "config.json"), filepath.Join(a.st.base().dir, priceCacheName)} {
		statMark(&mark, path)
	}
	for _, name := range slices.Sorted(maps.Keys(tasks)) {
		mark.WriteString(name)
		statMark(&mark, filepath.Join(t.TaskDir, name, ledgerName))
	}
	for _, key := range slices.Sorted(maps.Keys(sources)) {
		mark.WriteString(key + " " + sources[key].gap + " ")
		for _, path := range slices.Sorted(maps.Keys(sources[key].files)) {
			mark.WriteString(path)
			if sources[key].files[path] == "agy" {
				mark.WriteString(agyState(path))
			} else {
				statMark(&mark, path)
			}
		}
	}
	return mark.String()
}

// cached 返回指纹没变的上次结果。进行中任务的用时停在 AsOf，读的一方按 Running 自行往后加。
func (u *usageReader) cached(in UsageInput, mark string) (TeamUsage, bool) {
	last, ok := u.totals[in.Runtime+"/"+in.TeamID]
	if !ok || last.mark != mark || last.out.Input.TaskID != in.TaskID {
		return TeamUsage{}, false
	}
	return last.out, true
}

// remember 缓存结果；期间有读失败或推迟重读时不缓存。
func (u *usageReader) remember(ctx context.Context, in UsageInput, mark string, before int64, out TeamUsage) {
	if ctx.Err() == nil && u.cache.unsettled.Load() == before {
		u.totals[in.Runtime+"/"+in.TeamID] = usageTotal{mark, out}
	}
}

// total 汇总编组累计。记录文件与状态都没变时直接用上次结果，时段末尾的“现在”不影响已落盘的记录。
func (u *usageReader) total(ctx context.Context, a *app, t *Team, in UsageInput, now time.Time) TeamUsage {
	out := TeamUsage{Input: in, Scope: usageScopeTeam, Members: []MemberUsage{}}
	lower := func(why *string, bound *bool, reason string) {
		if reason != "" {
			*bound = true
			if *why == "" {
				*why = reason
			}
		}
	}

	all := []historyEntry{}
	entries, badHistory, herr := a.history()
	for _, e := range entries {
		if e.Runtime == a.runtimeName() && e.Team == t.TeamID {
			all = append(all, e)
		}
	}
	historyGap := ""
	if badHistory > 0 || herr != nil && !errors.Is(herr, fs.ErrNotExist) {
		historyGap = "history_unreadable"
	}

	tasks, badLedger := map[string][]message{}, false
	if taskDirUsable(t) {
		dirs, _ := readDir(t.TaskDir)
		for _, d := range dirs {
			if d.IsDir() && taskNameRe.MatchString(d.Name()) {
				rows, diags, why := a.ledgerOf(filepath.Join(t.TaskDir, d.Name(), ledgerName), d.Name())
				tasks[d.Name()] = rows
				badLedger = badLedger || len(diags) > 0 || why != ""
			}
		}
	}

	sources := teamSources(a, t, tasks)
	used := map[string]bool{}
	for _, rows := range tasks {
		for _, m := range rows {
			used[m.From], used[m.To] = true, true
		}
	}
	for _, e := range all {
		if e.Ownership != nil {
			for _, k := range e.Ownership.Involved {
				used[k] = true
			}
		}
		for _, m := range e.Members {
			// 只剩小结、找不到任何会话：任务之外的用量读不到。
			if sources[m.Key] == nil {
				sources[m.Key] = &memberSource{files: map[string]string{}, gap: "no_session"}
			}
			used[m.Key] = used[m.Key] || m.Tokens != nil && *m.Tokens != (tokenUsage{})
		}
	}
	keys := slices.Sorted(maps.Keys(sources))

	mark := usageMark(a, t, tasks, sources)
	if out, ok := u.cached(in, mark); ok {
		return out
	}
	before := u.cache.unsettled.Load()

	cfg, err := loadConfig()
	book := priceBook{cache: loadPriceCache(a.st.base().dir)}
	if err == nil {
		book.custom, err = cfg.tokenPrices()
	}
	if err == nil {
		book.overrides, err = cfg.priceModels()
	}
	from := teamCreated(a, t, tasks, all)
	why := ""
	switch {
	case err != nil:
		why = "config_invalid"
	case from.IsZero():
		why = "no_period"
	}
	if why != "" {
		out.Reason, out.Handoffs.Reason, out.Talks.Reason = why, why, why
		return out
	}
	w := timeRange{from, now.Add(time.Second)}

	// 已清理任务小结优先于残留的任务目录。
	rounds, summarized := 0, map[[2]string]bool{}
	for _, e := range all {
		rounds += e.Rounds
		summarized[[2]string{e.Task, deref(e.Start)}] = true
	}
	for name, rows := range tasks {
		start := ledgerSpan(rowTimes(rows)).from
		if !start.IsZero() && summarized[[2]string{name, start.UTC().Format(time.RFC3339)}] {
			continue
		}
		last, order, _ := indexLedger(rows)
		for _, req := range order {
			if m := last[req]; isRequest(m.message) && isExecutionHandoff(m.message) {
				rounds++
			}
		}
	}
	out.Handoffs.N = &rounds
	if badLedger {
		lower(&out.Handoffs.Reason, &out.Handoffs.LowerBound, "bad_ledger_line")
	}
	lower(&out.Handoffs.Reason, &out.Handoffs.LowerBound, historyGap)

	talks, byMember, _ := a.countTalks(sources, w)
	lower(&talks.Reason, &talks.LowerBound, historyGap)
	out.Talks = talks

	tokensGap, costBound, overlapped := "", false, false
	lower(&tokensGap, &out.LowerBound, historyGap)
	for _, key := range keys {
		s := sources[key]
		gap := s.gap
		// 从没收发过的成员还没有记录，是没用过，不是读不到。
		if !used[key] && (gap == "no_session" || gap == "transcript_missing") {
			gap = ""
		}
		var records usageSet
		read := 0
		for _, path := range slices.Sorted(maps.Keys(s.files)) {
			p, err := u.cache.load(ctx, s.files[path], path)
			if err != nil {
				gap = usageWhy(err)
			}
			if p == nil {
				continue
			}
			res := p.usage(w)
			if res.bad > 0 {
				gap = "transcript_bad_lines"
			}
			if p.kind == "codex" && res.events == 0 {
				gap = "no_token_events"
				continue
			}
			if res.estimated {
				gap = "no_request_records"
			}
			read++
			for _, x := range res.usage.records {
				records.add(*x)
			}
		}
		// 该成员的会话都读到时，旧小结里的“不支持”已经过时。
		allRead := gap == "" && read > 0 && read == len(s.files)
		// 小结里有数的时段以小结为准。没有归属标记又彼此重叠的小结相加会重复，记录读得全就从记录算。
		overlapping := overlappingSummaries(all, key)
		lost := false
		var claims []*cleanedTask
		var past []historyMember
		var kept []historyEntry
		for i, e := range all {
			for _, m := range e.Members {
				if m.Key != key {
					continue
				}
				if m.Tokens == nil {
					if used[key] && len(m.CostReasons) > 0 && m.CostReasons[0] != "no_session" &&
						!(allRead && m.CostReasons[0] == "unsupported_engine") {
						gap = m.CostReasons[0]
					}
					continue
				}
				var c *cleanedTask
				start, e1 := time.Parse(time.RFC3339, deref(e.Start))
				end, e2 := time.Parse(time.RFC3339, deref(e.End))
				if e1 == nil && e2 == nil {
					c = &cleanedTask{span: timeRange{start, end.Add(time.Second)}}
					if e.Ownership != nil {
						c.segments = e.Ownership.Segments
					}
				}
				// 小结记了用量、已知会话都读到了却一条记录也没有：会话清单缺了一部分。
				missing := allRead && c != nil && *m.Tokens != (tokenUsage{}) &&
					!slices.ContainsFunc(records.records, func(x *usageRecord) bool { return c.claims(key, x.at) })
				lost = lost || missing
				if overlapping[i] && allRead && !missing {
					continue
				}
				past, kept = append(past, m), append(kept, e)
				if c != nil {
					claims = append(claims, c)
				}
			}
		}
		// 按最终加回的小结判重叠：两份都读不到记录时照样可能重复。
		doubled := len(overlappingSummaries(kept, key)) > 0
		if lost && gap == "" {
			gap = "no_session"
		}
		records.records = slices.DeleteFunc(records.records, func(x *usageRecord) bool {
			return slices.ContainsFunc(claims, func(c *cleanedTask) bool { return c.claims(key, x.at) })
		})
		sum := &reportMember{}
		sum.priceMember(records, book)
		x := MemberUsage{Key: key, Talks: byMember[key]}
		if read > 0 || len(past) > 0 || gap == "" {
			x.Tokens, x.CostUSD = sum.Tokens, sum.CostUSD
		}
		bound := len(sum.UnpricedModels) > 0
		for _, m := range past {
			x.Tokens.add(*m.Tokens)
			bound = bound || m.CostLowerBound
			if m.CostUSD != nil {
				if x.CostUSD == nil {
					x.CostUSD = new(float64)
				}
				*x.CostUSD = roundUSD(*x.CostUSD + *m.CostUSD)
			}
		}
		x.Reason = gap
		if gap == "" && len(sum.CostReasons) > 0 {
			x.Reason = sum.CostReasons[0]
		}
		x.LowerBound = gap != "" || bound
		if doubled {
			// 可能多算，不能写成下限。
			overlapped, x.MissingRecords = true, gap != ""
			out.MissingRecords = out.MissingRecords || x.MissingRecords
			x.Reason, x.LowerBound = "summary_overlap", false
			if tokensGap == "" {
				tokensGap = "summary_overlap"
			}
		}
		costBound = costBound || bound
		lower(&tokensGap, &out.LowerBound, gap)
		if x.Tokens != nil {
			if out.Tokens == nil {
				out.Tokens = &tokenUsage{}
			}
			out.Tokens.add(*x.Tokens)
		}
		if x.CostUSD != nil {
			if out.CostUSD == nil {
				out.CostUSD = new(float64)
			}
			*out.CostUSD = roundUSD(*out.CostUSD + *x.CostUSD)
		}
		out.Members = append(out.Members, x)
	}
	out.Reason = tokensGap
	out.LowerBound = out.LowerBound || costBound
	if overlapped {
		// 有一个成员可能多算，合计就不能标下限。
		out.Reason, out.LowerBound = "summary_overlap", false
	}
	u.remember(ctx, in, mark, before, out)
	return out
}

// overlappingSummaries 找出与同成员另一条小结时段相交、两条里至少一条没有归属标记的小结。
func overlappingSummaries(all []historyEntry, key string) map[int]bool {
	spans := map[int]timeRange{}
	for i, e := range all {
		from, e1 := time.Parse(time.RFC3339, deref(e.Start))
		to, e2 := time.Parse(time.RFC3339, deref(e.End))
		counted := slices.ContainsFunc(e.Members, func(m historyMember) bool { return m.Key == key && m.Tokens != nil })
		if counted && e1 == nil && e2 == nil {
			spans[i] = timeRange{from, to.Add(time.Second)}
		}
	}
	out := map[int]bool{}
	for i, v := range spans {
		for j, w := range spans {
			unmarked := all[i].Ownership == nil || all[j].Ownership == nil
			if i != j && unmarked && v.from.Before(w.to) && w.from.Before(v.to) {
				out[i] = true
			}
		}
	}
	return out
}
