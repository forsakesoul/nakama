package main

// 用量：后台单飞取快照，按任务编号对到行上；列里的下限加 ≥，读不到写“—”。

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	panelUsageEvery   = time.Minute
	panelUsageTimeout = 30 * time.Second
	panelUsageBackoff = 15 * time.Minute // 连续失败时重试间隔的上限
)

// 测试可替换。
var panelSnapshot = func(u *usageReader, ctx context.Context, in []UsageInput, now time.Time) (UsageSnapshot, error) {
	return u.Snapshot(ctx, in, now)
}

// retryAfter 是连续失败 fails 次后的重试间隔：1、2、4、8 分钟，之后每 15 分钟。
func retryAfter(fails int) time.Duration {
	return min(panelUsageEvery<<min(max(fails-1, 0), 4), panelUsageBackoff)
}

// retryGap 在连续失败时逐次翻倍，免得一直算不出来时反复占 CPU。
func (p *panel) retryGap(gap time.Duration) time.Duration {
	if p.usageFails == 0 {
		return gap
	}
	return max(gap, retryAfter(p.usageFails))
}

// requestUsage 只在有变化时算，且两次至少隔 gap；跨过零点时“今天”要重算。
func (p *panel) requestUsage(now time.Time, gap time.Duration) {
	// 摘要换了当前任务时，上次算的用量对不上了。
	for _, r := range p.rows {
		if r.usageTask != "" && r.usageTask != r.cur().task {
			p.usageStale = true
		}
	}
	if p.usageHeld || p.usageBusy || !p.usageAt.IsZero() && now.YearDay() == p.usageAt.YearDay() && (!p.usageStale || now.Sub(p.usageAt) < p.retryGap(gap)) {
		return
	}
	var inputs []UsageInput
	for k, r := range p.rows {
		if r.disk.team != nil {
			r.usageTask = r.cur().task
			inputs = append(inputs, UsageInput{Runtime: k.runtime, TeamID: k.id, TaskID: r.usageTask})
		}
	}
	slices.SortFunc(inputs, func(a, b UsageInput) int { return strings.Compare(a.Runtime+a.TeamID, b.Runtime+b.TeamID) })
	if p.usage == nil {
		p.usage = newUsageReader(p.a)
		p.usage.cache.agyEvery = agyPanelEvery
	}
	p.usageBusy, p.usageStale, p.usageAt = true, false, now
	reader := p.usage
	a := p.a
	go func() {
		defer a.recordPanic("usage")
		ctx, cancel := context.WithTimeout(context.Background(), panelUsageTimeout)
		defer cancel()
		var snap UsageSnapshot
		var err error
		start := time.Now()
		func() {
			defer func() {
				if e := recover(); e != nil {
					a.logPanic("usage")
					err = fmt.Errorf("%v", e)
				}
			}()
			snap, err = panelSnapshot(reader, ctx, inputs, now)
		}()
		p.results <- timed("usage", start, func(p *panel) {
			p.usageBusy = false
			// 有库推迟了重读，过一会儿要再算一次。
			p.usageStale = p.usageStale || reader.cache.deferred.Load()
			if err != nil {
				p.usageStale = true
				p.usageFails++
				if p.usageFails == 1 {
					p.a.logFail("usage", "%v", err)
				}
				return
			}
			p.usageFails = 0
			p.refreshed("usage", func(p *panel) { p.applyUsage(snap) })
		})
	}()
}

// releaseUsage 在首批采集都回来后放开首次用量计算：读全部会话记录要几秒 CPU，不和第一屏抢。
func (p *panel) releaseUsage() {
	if !p.usageHeld || p.frozen() || p.hostBusy {
		return
	}
	for _, r := range p.rows {
		if r.inflight && !r.overdue { // 卡住的查询不能让用量一直不算
			return
		}
	}
	p.usageHeld = false
	p.requestUsage(panelNow(), 0)
}

func (p *panel) applyUsage(snap UsageSnapshot) {
	p.today = snap.Today
	for i := range snap.Teams {
		t := &snap.Teams[i]
		// 期间换了任务的结果不用。
		if r := p.rows[panelKey{t.Input.Runtime, t.Input.TeamID}]; r != nil && r.cur().task == t.Input.TaskID {
			r.usage = t
		}
	}
}

// teamUsage 是属于当前任务的用量；任务换了就当还没有。
func (r *panelRow) teamUsage() *TeamUsage {
	if r.usage == nil || r.usage.Input.TaskID != r.cur().task {
		return nil
	}
	return r.usage
}

const unknownValue = "—"

// lowerBound 给只读到一部分的数加 ≥；下限是 0 等于没读到。zero 按格式化前的原值判，正数下限不能因为舍入成未知。
func lowerBound(s string, low, zero bool) string {
	switch {
	case !low:
		return s
	case zero:
		return unknownValue
	}
	return "≥" + s
}

func countText(c UsageCount) string {
	if c.N == nil {
		return unknownValue
	}
	return lowerBound(strconv.Itoa(*c.N), c.LowerBound, *c.N == 0)
}

func tokensText(a UsageAmount) string {
	if a.Tokens == nil {
		return unknownValue
	}
	n := a.Tokens.Input + a.Tokens.CacheRead + a.Tokens.CacheWrite + a.Tokens.Output
	s := strconv.FormatInt(n, 10)
	switch {
	case n >= 1_000_000:
		s = fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1000:
		s = fmt.Sprintf("%.0fK", float64(n)/1e3)
	}
	return lowerBound(s, a.LowerBound, n == 0)
}

func costText(a UsageAmount) string {
	if a.CostUSD == nil {
		return unknownValue
	}
	v := *a.CostUSD
	s := fmt.Sprintf("$%.2f", v)
	// 不足一分钱的下限按单价表保留的六位小数写，不按两位小数舍入：舍成 $0.00 读不通，进到 $0.01 又高过下限。
	if a.LowerBound && v > 0 && v < 0.01 {
		s = "$" + strconv.FormatFloat(math.Round(v*1e6)/1e6, 'f', -1, 64)
	}
	return lowerBound(s, a.LowerBound, v == 0)
}
