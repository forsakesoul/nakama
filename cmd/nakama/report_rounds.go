package main

// 把各成员的逐请求用量分到“设计”、各轮执行交接和“无法归属”。全部是纯函数，只读台账推出的结果。

import (
	"slices"
	"time"
)

const (
	bucketDesign       = -1
	bucketUnattributed = -2
)

// reportUsage 是一段时间的用量；Tokens、CostUSD 为 null 表示没有数据，零表示读到了但没用。
type reportUsage struct {
	Tokens         *tokenUsage  `json:"tokens"`
	CostUSD        *float64     `json:"cost_usd"`
	CostLowerBound bool         `json:"cost_lower_bound"`
	Members        []reportPart `json:"members"`

	odd         bool // 段内有非标准费率的请求
	tokensLower bool // 段内 token 只是下限
}

type reportPart struct {
	Key            string      `json:"key"`
	Tokens         *tokenUsage `json:"tokens"`
	TokensReason   *string     `json:"tokens_reason"`
	CostUSD        *float64    `json:"cost_usd"`
	CostLowerBound bool        `json:"cost_lower_bound"`

	badLines bool // 成员的会话记录有无法解析的行
}

// roundMark 是一条执行交接在台账里的位置：delivered 为首次送达的行号（0 表示没有），
// settled 为使它结清的那一行的送达行号（0 表示未结清）。
type roundMark struct {
	to                 string
	delivered, settled int
}

type roundBound struct {
	item  int
	start time.Time
	group map[string]int // 与本轮重叠时：收件 Worker → 它自己那条交接；不重叠为 nil
}

type roundPlan struct {
	bounds  []roundBound
	dirty   []bool // 下标 0 是设计段，i+1 是 bounds[i]：其中混有起点读不出的交接
	unknown []bool // 按交接下标：没有送达，或送达时间读不出
}

// planRounds 按送达顺序排出各轮起点。at 为各台账行的时间（下标即行号）。
func planRounds(at []time.Time, marks []roundMark) roundPlan {
	p := roundPlan{dirty: []bool{false}, unknown: make([]bool, len(marks))}
	var sent []int
	for i, m := range marks {
		if m.delivered > 0 {
			sent = append(sent, i)
		} else {
			p.unknown[i] = true
		}
	}
	slices.SortStableFunc(sent, func(a, b int) int { return marks[a].delivered - marks[b].delivered })
	for n, i := range sent {
		m := marks[i]
		start := at[m.delivered]
		if start.IsZero() {
			p.unknown[i] = true
			p.dirty[len(p.bounds)] = true
			continue
		}
		b := roundBound{item: i, start: start}
		// 倒序找其他 Worker 在 m 送达时仍未结清的交接，每个 Worker 取最近一条。
		for j := n - 1; j >= 0; j-- {
			other := marks[sent[j]]
			if other.to == m.to || other.delivered >= m.delivered || other.settled != 0 && other.settled <= m.delivered {
				continue
			}
			if b.group == nil {
				b.group = map[string]int{m.to: i}
			}
			if _, ok := b.group[other.to]; !ok {
				b.group[other.to] = sent[j]
			}
		}
		p.bounds = append(p.bounds, b)
		p.dirty = append(p.dirty, false)
	}
	return p
}

// bucket 返回成员 key 在 t 时刻的一次请求归哪一段：交接下标、bucketDesign 或 bucketUnattributed。
func (p roundPlan) bucket(key string, t time.Time) int {
	// n 是起点都不晚于 t 的前若干轮：同一秒取最后一轮；时钟回拨的一轮不会早于它前面的轮次。
	n := 0
	for n < len(p.bounds) && !p.bounds[n].start.After(t) {
		n++
	}
	switch {
	case t.IsZero() || p.dirty[n]:
		return bucketUnattributed
	case n == 0:
		return bucketDesign
	}
	b := p.bounds[n-1]
	if b.group == nil {
		return b.item
	}
	if i, ok := b.group[key]; ok && !p.unknown[i] {
		return i
	}
	return bucketUnattributed
}

// mixed：存在无法按时间归属的时段。
func (p roundPlan) mixed() bool {
	return slices.Contains(p.dirty, true) || slices.ContainsFunc(p.bounds, func(b roundBound) bool { return b.group != nil })
}

// memberShare 是一个成员在一段里的累计。
type memberShare struct {
	tokens   tokenUsage
	cost     float64
	priced   int
	unpriced int
	odd      bool
}

// splitRounds 把各成员的用量分段。members 带着逐请求记录和整任务的合计；involved 是本任务台账里出现过的成员。
// 返回设计、与 marks 同序的各轮（没有有效起点的为 nil）和无法归属。
func splitRounds(p roundPlan, members []reportMember, involved map[string]bool) (design *reportUsage, rounds []*reportUsage, unattributed *reportUsage) {
	// 段的顺序：设计、按起点排列的各轮、无法归属；金额按这个顺序做累计舍入。
	order := []int{bucketDesign}
	for _, b := range p.bounds {
		order = append(order, b.item)
	}
	order = append(order, bucketUnattributed)
	parts := map[int][]reportPart{}
	read := false           // 至少一个成员读到了记录
	noted := map[int]bool{} // 段内有请求
	priced, unpriced, odd := map[int]bool{}, map[int]bool{}, map[int]bool{}
	global := false // 有成员的缺口不知落在哪段

	for _, m := range members {
		shares := map[int]*memberShare{}
		share := func(bucket int) *memberShare {
			if shares[bucket] == nil {
				shares[bucket] = &memberShare{}
			}
			return shares[bucket]
		}
		for _, r := range m.used {
			if r.u == (tokenUsage{}) {
				continue
			}
			s := share(p.bucket(m.Key, r.at))
			s.tokens.add(r.u)
			s.odd = s.odd || r.odd
			if price, ok := m.prices[r.model]; ok {
				s.cost += price.cost(*r)
				s.priced++
			} else {
				s.unpriced++
			}
		}
		read = read || m.Tokens != nil
		takesPart := len(m.Models) > 0 || involved[m.Key]
		// 缺记录、坏行和按累计值推算的部分不知道落在哪段，这样的成员在每一段都列出。
		badLines := slices.Contains(m.CostReasons, "transcript_bad_lines")
		partial := takesPart && (m.TokensReason != nil || badLines || slices.Contains(m.CostReasons, "no_request_records"))
		global = global || partial

		last := bucketDesign
		for _, bucket := range order {
			if s := shares[bucket]; s != nil && s.priced > 0 {
				last = bucket
			}
		}
		cum, done := 0.0, 0.0
		costs := map[int]float64{}
		for _, bucket := range order {
			s := shares[bucket]
			if s == nil || s.priced == 0 {
				continue
			}
			cum += s.cost
			next := roundUSD(cum)
			// 合计按记录顺序累加，这里按段累加，舍入结果可能差 1 微美元：不让累计值超过合计，末段才不会为负。
			if m.CostUSD != nil {
				if next = min(next, *m.CostUSD); bucket == last {
					next = *m.CostUSD
				}
			}
			costs[bucket], done = roundUSD(next-done), next
		}

		for _, bucket := range order {
			s := shares[bucket]
			if s == nil && !partial {
				continue
			}
			part := reportPart{Key: m.Key, TokensReason: m.TokensReason, CostLowerBound: partial, badLines: badLines}
			if m.Tokens != nil {
				part.Tokens = &tokenUsage{}
				if s != nil {
					*part.Tokens = s.tokens
				}
				if s == nil || s.priced > 0 || s.unpriced == 0 {
					v := costs[bucket]
					part.CostUSD = &v
				}
			}
			if s != nil {
				noted[bucket] = true
				priced[bucket] = priced[bucket] || s.priced > 0
				unpriced[bucket] = unpriced[bucket] || s.unpriced > 0
				odd[bucket] = odd[bucket] || s.odd
				part.CostLowerBound = part.CostLowerBound || s.unpriced > 0
			}
			parts[bucket] = append(parts[bucket], part)
		}
	}

	build := func(bucket int) *reportUsage {
		if !read && len(parts[bucket]) == 0 {
			return nil
		}
		u := &reportUsage{Members: parts[bucket], odd: odd[bucket]}
		if u.Members == nil {
			u.Members = []reportPart{}
		}
		if read {
			u.Tokens = &tokenUsage{}
		}
		cost := 0.0
		for _, part := range u.Members {
			if part.Tokens != nil {
				u.Tokens.add(*part.Tokens)
			}
			if part.CostUSD != nil {
				cost = roundUSD(cost + *part.CostUSD)
			}
			u.CostLowerBound = u.CostLowerBound || part.CostLowerBound
			u.tokensLower = u.tokensLower || part.badLines || part.TokensReason != nil
		}
		// 段里只有无单价的用量时金额未知，不能写成 0。
		if priced[bucket] || !unpriced[bucket] && read {
			u.CostUSD = &cost
		}
		return u
	}

	design = build(bucketDesign)
	rounds = make([]*reportUsage, len(p.unknown))
	for i := range rounds {
		if !p.unknown[i] {
			rounds[i] = build(i)
		}
	}
	if noted[bucketUnattributed] || global && p.mixed() {
		unattributed = build(bucketUnattributed)
	}
	// 时段整个归到“无法归属”的设计或交接，本段数字只是下限。
	for i, dirty := range p.dirty {
		if !dirty {
			continue
		}
		u := design
		if i > 0 {
			u = rounds[p.bounds[i-1].item]
		}
		if u != nil {
			u.CostLowerBound, u.tokensLower = true, true
		}
	}
	return design, rounds, unattributed
}
