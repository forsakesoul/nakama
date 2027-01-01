package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const transcriptReaders = 4

// unknownModel 是记录里认不出模型的请求；没有单价，金额只能是下限。
const unknownModel = "unknown"

// readsUsage：能从会话记录读出用量的引擎。
func readsUsage(kind string) bool {
	return kind == "claude" || kind == "codex" || kind == "pi" || kind == "agy"
}

// memberSessions 是一个成员键用过的全部会话：台账各行的 sender/target 与当前冻结身份；claude 另加转入后台作业的会话。
func (a *app) memberSessions(t *Team, rows []message, key string) []Ident {
	var out []Ident
	seen := map[[2]string]bool{}
	add := func(id *Ident) {
		if id == nil || id.Session == "" || seen[[2]string{id.Kind, id.Session}] {
			return
		}
		seen[[2]string{id.Kind, id.Session}] = true
		out = append(out, *id)
	}
	for _, m := range rows {
		if m.From == key {
			add(m.Sender)
		}
		if m.To == key {
			add(m.Target)
		}
	}
	if r := t.role(key); r != nil {
		add(r.Identity)
	}
	for _, id := range slices.Clone(out) {
		if id.Kind != "claude" {
			continue
		}
		lookup := claudeBgSession
		if a.bgSession != nil {
			lookup = a.bgSession
		}
		if bg, ok := lookup(id.Session); ok {
			add(&Ident{Kind: "claude", Session: bg})
		}
	}
	return out
}

// sessionFiles 返回一个会话的记录文件；main 为假表示主记录缺失（用量只能是下限）。
func sessionFiles(id Ident) (files []string, main bool) {
	if id.Kind == "agy" {
		path := agyDB(id.Session)
		if path != "" {
			files = []string{path}
		}
		return files, path != ""
	}
	if id.Kind != "claude" {
		if path, _, why := sessionTranscript(id.Kind, id.Session); why == "" {
			files, main = []string{path}, true
		}
		return files, main
	}
	if strings.ContainsAny(id.Session, `/\*?[`) {
		return nil, false
	}
	// 同一会话可能在多个项目目录下都有记录：全部读取，消息按 id 去重。
	files, _ = filepath.Glob(filepath.Join(claudeProjects(), "*", id.Session+".jsonl"))
	dirs, _ := filepath.Glob(filepath.Join(claudeProjects(), "*", id.Session, "subagents"))
	return withSubagents(files, dirs), len(files) > 0
}

func claudeProjects() string {
	root := os.Getenv("CLAUDE_CONFIG_DIR")
	if root == "" {
		root = filepath.Join(os.Getenv("HOME"), ".claude")
	}
	return filepath.Join(root, "projects")
}

func withSubagents(files, dirs []string) []string {
	for _, d := range dirs {
		_ = filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
			if err == nil && !e.IsDir() && strings.HasSuffix(p, ".jsonl") {
				files = append(files, p)
			}
			return nil
		})
	}
	return files
}

func (a *app) filesOf(id Ident) ([]string, bool) {
	if a.sessions != nil {
		return a.sessions(id)
	}
	return sessionFiles(id)
}

// usageRecord 是一次请求的用量；计价按请求进行，不能先汇总。
type usageRecord struct {
	id      string // 去重键：claude 为 message.id，codex 为 response_id；空表示不去重
	model   string
	prompt  int64 // 提示长度，决定价格档
	u       tokenUsage
	write5m int64
	write1h int64
	odd     bool // 记录显示非标准费率
	at      time.Time
}

// merge 合并同一消息的多行：各项取最大，模型取首行，时间取最早。
func (r *usageRecord) merge(v usageRecord) {
	if !v.at.IsZero() && (r.at.IsZero() || v.at.Before(r.at)) {
		r.at = v.at
	}
	r.u = maxUsage(r.u, v.u)
	r.write5m, r.write1h = max(r.write5m, v.write5m), max(r.write1h, v.write1h)
	r.prompt = max(r.prompt, v.prompt)
	r.odd = r.odd || v.odd
}

type usageSet struct {
	records []*usageRecord
	byID    map[string]*usageRecord
}

func (s *usageSet) add(v usageRecord) {
	if v.id != "" {
		if old := s.byID[v.id]; old != nil {
			old.merge(v)
			return
		}
		if s.byID == nil {
			s.byID = map[string]*usageRecord{}
		}
		s.byID[v.id] = &v
	}
	s.records = append(s.records, &v)
}

type transcriptRead struct {
	usage     usageSet
	events    int // codex 用量事件数（含时段外）
	bad       int
	failed    bool
	why       string // failed 时的原因码
	estimated bool   // codex 没有逐请求记录，用累计事件推算
}

// eachLine 逐行读取，不设行长上限：记录里有十几 MB 的行。
func eachLine(path string, f func([]byte)) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	r := bufio.NewReaderSize(file, 1<<16)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			f(line)
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

type timeRange struct{ from, to time.Time } // [from, to)

// has：t 在时段内。解析不出的记录时间是零值，不算。
func (w timeRange) has(t time.Time) bool {
	return !t.IsZero() && !t.Before(w.from) && t.Before(w.to)
}

func maxUsage(a, b tokenUsage) tokenUsage {
	return tokenUsage{max(a.Input, b.Input), max(a.CacheRead, b.CacheRead), max(a.CacheWrite, b.CacheWrite), max(a.Output, b.Output)}
}

func (u *tokenUsage) add(v tokenUsage) {
	u.Input += v.Input
	u.CacheRead += v.CacheRead
	u.CacheWrite += v.CacheWrite
	u.Output += v.Output
}

// standardValue：记录缺该字段或为标准值。
func standardValue(v string, standard ...string) bool {
	return v == "" || slices.Contains(standard, v)
}

// parsedTranscript 是一个会话记录文件解析出的事件，与时段无关：
// report 整读后归并，usage 缓存事件、只解析追加的行，两者走同一份归并。
type parsedTranscript struct {
	kind   string
	path   string
	lines  int
	bad    int
	claude []claudeEvent
	codex  []codexEvent
	// piModel 是 Pi 会话当前的模型，小结类记录没有自带模型名。
	piModel string

	// 以下只在 wantTalks 时填。
	wantTalks bool
	talks     []talkEvent
	// codexTalks：没有主记录（带内容类型的 response_item）的旧格式才用它。
	legacyTalks []talkEvent
	mainTalks   bool
	badTalks    int
}

type claudeEvent struct {
	at time.Time
	usageRecord
}

func (p *parsedTranscript) feed(line []byte) {
	p.lines++
	if p.kind == "pi" {
		p.feedPi(line)
		return
	}
	if p.kind == "codex" {
		p.feedCodex(line)
		if p.wantTalks {
			p.codexTalk(line)
		}
		return
	}
	if isRequestBlob(line) {
		return
	}
	p.feedClaude(line)
	if p.wantTalks {
		p.claudeTalk(line)
	}
}

var requestBlob = []byte(`{"type":"api-request-blob",`)

// isRequestBlob：API 请求内容的存档行，动辄上百 KB、合计可达数 GB，既不是用量也不是用户消息。
// 只看首尾与两个用量标记、不解析。没写完整（不以 } 结尾）或含两个标记的返回假，照常解析：
// 其中带标记的坏行计入坏行。
func isRequestBlob(line []byte) bool {
	return bytes.HasPrefix(line, requestBlob) && bytes.HasSuffix(bytes.TrimRight(line, "\r\n"), []byte("}")) &&
		!(bytes.Contains(line, []byte(`"usage"`)) && bytes.Contains(line, []byte(`"assistant"`)))
}

func (p *parsedTranscript) usage(w timeRange) transcriptRead {
	if p.kind == "codex" {
		return p.codexUsage(w)
	}
	return p.claudeUsage(w)
}

func readUsage(kind, path string, w timeRange) transcriptRead {
	p := &parsedTranscript{kind: kind, path: path}
	var err error
	if kind == "agy" {
		var db *parsedTranscript
		if db, err = readAgy(context.Background(), path); err == nil {
			p = db
		}
	} else {
		err = eachLine(path, p.feed)
	}
	out := p.usage(w)
	if err != nil {
		out.failed, out.why = true, usageWhy(err)
	}
	return out
}

func (p *parsedTranscript) feedClaude(line []byte) {
	if !bytes.Contains(line, []byte(`"usage"`)) || !bytes.Contains(line, []byte(`"assistant"`)) {
		return
	}
	var row struct {
		Type      string `json:"type"`
		Timestamp string `json:"timestamp"`
		Message   struct {
			ID    string `json:"id"`
			Model string `json:"model"`
			Usage *struct {
				Input    int64 `json:"input_tokens"`
				Read     int64 `json:"cache_read_input_tokens"`
				Create   int64 `json:"cache_creation_input_tokens"`
				Output   int64 `json:"output_tokens"`
				Creation struct {
					FiveMinutes int64 `json:"ephemeral_5m_input_tokens"`
					OneHour     int64 `json:"ephemeral_1h_input_tokens"`
				} `json:"cache_creation"`
				Speed string `json:"speed"`
				Geo   string `json:"inference_geo"`
				Tier  string `json:"service_tier"`
			} `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &row) != nil {
		p.bad++
		return
	}
	u := row.Message.Usage
	ts, err := time.Parse(time.RFC3339Nano, row.Timestamp)
	if row.Type != "assistant" || u == nil || row.Message.Model == "<synthetic>" || err != nil {
		return
	}
	key := row.Message.ID
	if key == "" {
		key = fmt.Sprintf("%s:%d", p.path, p.lines)
	}
	p.claude = append(p.claude, claudeEvent{ts, usageRecord{
		id: key, at: ts, model: row.Message.Model, u: tokenUsage{u.Input, u.Read, u.Create, u.Output},
		write5m: u.Creation.FiveMinutes, write1h: u.Creation.OneHour,
		odd: !standardValue(u.Speed, "standard") || !standardValue(u.Geo, "global", "not_available") || !standardValue(u.Tier, "standard"),
	}})
}

func (p *parsedTranscript) claudeUsage(w timeRange) transcriptRead {
	out := transcriptRead{bad: p.bad}
	for _, row := range p.claude {
		if w.has(row.at) {
			out.usage.add(row.usageRecord)
		}
	}
	// 多行合并完才知道提示长度。
	for _, r := range out.usage.records {
		r.prompt = r.u.Input + r.u.CacheRead + max(r.u.CacheWrite, r.write5m+r.write1h)
	}
	return out
}

type codexTotals struct {
	Input  int64 `json:"input_tokens"`
	Cached int64 `json:"cached_input_tokens"`
	Write  int64 `json:"cache_write_input_tokens"`
	Output int64 `json:"output_tokens"`
}

func (c codexTotals) less(p codexTotals) bool {
	return c.Input < p.Input || c.Cached < p.Cached || c.Write < p.Write || c.Output < p.Output
}

// input_tokens 含缓存读与缓存写。
func (c codexTotals) record(id, model, tier string) usageRecord {
	return usageRecord{id: id, model: model, prompt: c.Input, odd: !standardValue(tier, "default", "standard", "auto"),
		u: tokenUsage{Input: max(c.Input-c.Cached-c.Write, 0), CacheRead: max(c.Cached, 0), CacheWrite: max(c.Write, 0), Output: max(c.Output, 0)}}
}

// sub 逐项返回 c-p，不足的记 0。
func (c codexTotals) sub(p codexTotals) codexTotals {
	return codexTotals{max(c.Input-p.Input, 0), max(c.Cached-p.Cached, 0), max(c.Write-p.Write, 0), max(c.Output-p.Output, 0)}
}

const (
	codexTurn = iota
	codexRequest
	codexSettings
	codexCount
)

type codexEvent struct {
	kind                  int
	id, turn, model, tier string
	usage, last           codexTotals // 请求用量；累计事件为 total 与 last
	at                    time.Time   // 读不出时为零值，不在任何时段内
}

func (p *parsedTranscript) feedCodex(line []byte) {
	if !bytes.Contains(line, []byte(`"token_count"`)) && !bytes.Contains(line, []byte(`"token_usage_record"`)) &&
		!bytes.Contains(line, []byte(`"turn_context"`)) && !bytes.Contains(line, []byte(`"thread_settings_applied"`)) {
		return
	}
	var row struct {
		Type      string `json:"type"`
		Timestamp string `json:"timestamp"`
		Payload   struct {
			Type       string       `json:"type"`
			ResponseID string       `json:"response_id"`
			TurnID     string       `json:"turn_id"`
			Model      string       `json:"model"`
			Usage      *codexTotals `json:"usage"`
			Settings   struct {
				Tier string `json:"service_tier"`
			} `json:"thread_settings"`
			Info *struct {
				Total *codexTotals `json:"total_token_usage"`
				Last  codexTotals  `json:"last_token_usage"`
			} `json:"info"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &row) != nil {
		p.bad++
		return
	}
	q := row.Payload
	at, err := time.Parse(time.RFC3339Nano, row.Timestamp)
	if err != nil {
		at = time.Time{}
	}
	switch {
	case row.Type == "turn_context":
		p.codex = append(p.codex, codexEvent{kind: codexTurn, turn: q.TurnID, model: q.Model})
	case row.Type == "token_usage_record" && q.Usage != nil:
		p.codex = append(p.codex, codexEvent{kind: codexRequest, id: q.ResponseID, turn: q.TurnID, model: q.Model, usage: *q.Usage, at: at})
	case row.Type == "event_msg" && q.Type == "thread_settings_applied":
		p.codex = append(p.codex, codexEvent{kind: codexSettings, tier: q.Settings.Tier})
	case row.Type == "event_msg" && q.Type == "token_count" && q.Info != nil && q.Info.Total != nil:
		p.codex = append(p.codex, codexEvent{kind: codexCount, usage: *q.Info.Total, last: q.Info.Last, at: at})
	}
}

// 优先用逐请求的 token_usage_record；没有记录覆盖的部分退回累计值：相邻求差；
// 没有更早的事件（含继承累计值的分叉会话）或累计值回退时，用该事件自己的 last_token_usage。
func (p *parsedTranscript) codexUsage(w timeRange) transcriptRead {
	out := transcriptRead{bad: p.bad}
	type request struct {
		id, turn, model, tier string
		usage                 codexTotals
		in                    bool
		at                    time.Time
	}
	var requests []request
	var estimated, uncovered []usageRecord // uncovered：累计增量里超出逐请求记录的部分
	var pending codexTotals                // 尚未被累计事件抵掉的记录用量
	seen := map[string]tokenUsage{}        // 同一 response_id 已抵扣的逐项最大值，口径同 merge
	var prev *codexTotals
	turns := map[string]string{}
	model, tier, events := "", "", 0
	for _, row := range p.codex {
		switch row.kind {
		case codexTurn:
			model = row.model
			turns[row.turn] = row.model
		case codexRequest:
			id := row.id
			requests = append(requests, request{id, row.turn, row.model, tier, row.usage, w.has(row.at), row.at})
			u := row.usage.record("", "", "").u
			if id != "" {
				old := seen[id]
				seen[id] = maxUsage(old, u)
				u = tokenUsage{Input: seen[id].Input - old.Input, CacheRead: seen[id].CacheRead - old.CacheRead,
					CacheWrite: seen[id].CacheWrite - old.CacheWrite, Output: seen[id].Output - old.Output}
			}
			pending = codexTotals{pending.Input + u.Input + u.CacheRead + u.CacheWrite, pending.Cached + u.CacheRead, pending.Write + u.CacheWrite, pending.Output + u.Output}
		case codexSettings:
			tier = row.tier
		case codexCount:
			events++
			total := row.usage
			d := row.last
			if prev != nil && !total.less(*prev) {
				d = codexTotals{total.Input - prev.Input, total.Cached - prev.Cached, total.Write - prev.Write, total.Output - prev.Output}
			}
			// 首个事件的累计值不等于本次值时带着继承来的部分，差额不是本会话漏记的。
			inherited := prev == nil && total != row.last
			// 时间窗外的也参与抵扣，只是不计入结果。
			extra := d.sub(pending)
			pending = pending.sub(d)
			if w.has(row.at) {
				keep := func(list *[]usageRecord, c codexTotals) {
					r := c.record("", model, tier)
					r.at = row.at
					*list = append(*list, r)
				}
				if d != (codexTotals{}) {
					keep(&estimated, d)
				}
				if !inherited && extra != (codexTotals{}) {
					keep(&uncovered, extra)
				}
			}
			prev = &total
		}
	}
	if len(requests) == 0 {
		out.events, out.estimated = events, len(estimated) > 0
		for _, r := range estimated {
			out.usage.add(r)
		}
		return out
	}
	out.events = len(requests)
	// Codex 先写逐请求记录、再写累计事件：超出记录之和的增量按推算补进来。
	out.estimated = len(uncovered) > 0
	for _, r := range uncovered {
		out.usage.add(r)
	}
	// 切换模型后首个用量可能早于该轮的 turn_context，读完整个文件再归属。
	for _, q := range requests {
		if !q.in {
			continue
		}
		if q.model == "" {
			q.model = turns[q.turn]
		}
		r := q.usage.record(q.id, q.model, q.tier)
		r.at = q.at
		out.usage.add(r)
	}
	return out
}

// priceMember 逐请求累加用量与金额，返回实际用到的单价来源。
// 同一模型要么全部请求都计价，要么都不计：合计与各轮用同一个结论。
func (m *reportMember) priceMember(used usageSet, book priceBook) (sources map[string]bool) {
	var total tokenUsage
	byModel := map[string][]*usageRecord{}
	for _, r := range used.records {
		total.add(r.u)
		if r.u != (tokenUsage{}) {
			byModel[r.model] = append(byModel[r.model], r)
		}
	}
	sources, m.prices = map[string]bool{}, map[string]modelPrice{}
	mappedMissing := false
	for name, records := range byModel {
		chosen, mapped, ok := book.pick(name, records)
		if ok {
			m.prices[name], sources[chosen.source] = chosen.price, true
		} else {
			mappedMissing = mappedMissing || mapped
		}
	}
	var cost float64
	priced, odd := 0, false
	models := map[string]*reportModel{}
	for _, r := range used.records {
		if r.u == (tokenUsage{}) {
			continue
		}
		x := models[r.model]
		if x == nil {
			x = &reportModel{Model: r.model}
			models[r.model] = x
		}
		x.Requests++
		x.Tokens.add(r.u)
		x.Write1h += r.write1h
		odd = odd || r.odd
		p, ok := m.prices[r.model]
		if !ok {
			continue
		}
		c := p.cost(*r)
		cost += c
		priced++
		if x.Cost == nil {
			x.Cost = new(float64)
		}
		*x.Cost += c
	}
	m.Tokens = &total
	for _, name := range slices.Sorted(maps.Keys(models)) {
		x := models[name]
		if x.Cost != nil {
			*x.Cost = roundUSD(*x.Cost)
		} else {
			m.UnpricedModels = append(m.UnpricedModels, name)
		}
		m.Models = append(m.Models, *x)
	}
	if priced > 0 || len(models) == 0 {
		v := roundUSD(cost)
		m.CostUSD = &v
	}
	if len(m.UnpricedModels) > 0 {
		m.CostReasons = append(m.CostReasons, "no_price")
	}
	if mappedMissing {
		m.CostReasons = append(m.CostReasons, "price_models_unavailable")
	}
	if odd {
		m.CostReasons = append(m.CostReasons, "nonstandard_rate")
	}
	return sources
}

// reportTokens 填各成员的用量；证明不了的给 null 与稳定原因码，只缺一部分时给下限。
func (a *app) reportTokens(t *Team, attributed *attribution, keys []string, members map[string]*reportMember, r *taskSummary, book priceBook) {
	rows, span := attributed.me.rows, attributed.me.span
	w := attributed.readWindow()
	sessionRows := attributed.sessionRows()
	type job struct {
		key, kind, path string
		res             transcriptRead
	}
	var jobs []*job
	missing := map[string]string{} // 成员 → 缺口原因
	unavailable := func(key, why string) {
		if missing[key] == "" {
			missing[key] = why
		}
	}
	for _, key := range keys {
		m := members[key]
		if attributed.short {
			unavailable(key, "bad_ledger_line")
		}
		switch {
		case a.isOrca():
			unavailable(key, "orca_unsupported")
			continue
		case span.from.IsZero():
			unavailable(key, "no_period")
			continue
		}
		ids := a.memberSessions(t, sessionRows, key)
		if len(ids) == 0 {
			why := "no_session"
			if m.Engine != nil {
				if g, ok := parseEngine(*m.Engine); ok && !readsUsage(g.kind()) {
					why = "unsupported_engine"
				}
			}
			unavailable(key, why)
		}
		for _, id := range ids {
			if !readsUsage(id.Kind) {
				unavailable(key, "unsupported_engine")
				continue
			}
			files, main := a.filesOf(id)
			if !main {
				unavailable(key, "transcript_missing")
			}
			for _, f := range files {
				jobs = append(jobs, &job{key: key, kind: id.Kind, path: f})
			}
		}
	}

	read := readUsage
	if a.transcripts != nil {
		read = a.transcripts
	}
	limit := make(chan struct{}, transcriptReaders)
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		limit <- struct{}{}
		go func() {
			defer func() { <-limit; wg.Done() }()
			j.res = read(j.kind, j.path, w)
		}()
	}
	wg.Wait()

	sources := map[string]bool{}
	for _, key := range keys {
		m := members[key]
		var used usageSet
		read, bad, estimated := 0, 0, false
		for _, j := range jobs {
			if j.key != key {
				continue
			}
			bad += j.res.bad
			switch {
			case j.res.failed:
				unavailable(key, j.res.why)
				r.Errors = append(r.Errors, reportError{Code: j.res.why, Detail: key})
				continue
			case j.kind == "codex" && j.res.events == 0:
				unavailable(key, "no_token_events")
				continue
			}
			if j.res.why != "" {
				// 这次没读成，用的是上次读到的数。
				unavailable(key, j.res.why)
				r.Errors = append(r.Errors, reportError{Code: j.res.why, Detail: key})
			}
			read++
			estimated = estimated || j.res.estimated
			for _, x := range j.res.usage.records {
				used.add(*x)
			}
		}
		if attributed.active() {
			// 合并完同一消息再按归属过滤；过滤在计价之前。
			owned := attributed.owned(key)
			used.records = slices.DeleteFunc(used.records, func(x *usageRecord) bool {
				return !slices.ContainsFunc(owned, func(v timeRange) bool { return !x.at.Before(v.from) && x.at.Before(v.to) })
			})
		}
		if bad > 0 {
			r.Errors = append(r.Errors, reportError{Code: "transcript_bad_lines", Detail: fmt.Sprintf("%s: %d", key, bad)})
		}
		// 按累计事件推算只影响金额的可信度，tokens_* 字段保持原义。
		if estimated {
			m.CostReasons = append(m.CostReasons, "no_request_records")
		}
		// 坏行可能正是带用量的行：金额只能是下限。
		if bad > 0 {
			m.CostReasons = append(m.CostReasons, "transcript_bad_lines")
		}
		if why := missing[key]; why != "" {
			m.TokensReason = &why
			m.LowerBound = read > 0
			m.CostReasons = append(m.CostReasons, why)
		}
		if read > 0 {
			m.used = used.records
			maps.Copy(sources, m.priceMember(used, book))
		}
		m.CostLowerBound = m.LowerBound || estimated || bad > 0 || len(m.UnpricedModels) > 0
		if m.CostUSD != nil {
			if r.CostUSD == nil {
				r.CostUSD = new(float64)
			}
			*r.CostUSD = roundUSD(*r.CostUSD + *m.CostUSD)
		}
		// 某个成员的用量整个缺失时，任务金额同样只是下限。
		// 既没参加本任务又没有用量的成员（多为停用实例）不参与判断。
		if len(m.Models) > 0 || slices.ContainsFunc(rows, func(x message) bool { return x.From == key || x.To == key }) {
			r.CostLowerBound = r.CostLowerBound || m.CostLowerBound || m.Tokens == nil && m.TokensReason != nil
			r.tokensLowerBound = r.tokensLowerBound || m.LowerBound || bad > 0 || m.Tokens == nil && m.TokensReason != nil
		}
	}
	r.CustomPrices = sources[sourceCustom]
	// 只用内置表时不写来源：输出与记录同以前一样。
	if sources[sourceCustom] || sources[sourceModels] {
		r.PriceSources = slices.Sorted(maps.Keys(sources))
		if sources[sourceModels] {
			r.ModelsDevDate = book.cache.Fetched
		}
	}
}
