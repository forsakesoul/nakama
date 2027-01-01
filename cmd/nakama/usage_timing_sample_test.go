package main

// sampleTimedUsage 是面板用的假数据：两位 Worker 并行、一轮进行中、一处读不全。
func sampleTimedUsage() TeamUsage {
	n := func(v int) UsageCount { return UsageCount{N: &v} }
	low := func(v int) UsageCount { return UsageCount{N: &v, LowerBound: true, Reason: "unsupported_engine"} }
	s := func(v int64) *int64 { return &v }
	usd := func(v float64) *float64 { return &v }
	tok := func(v int64) *tokenUsage { return &tokenUsage{Input: v / 10, CacheRead: v - v/10*2, Output: v / 10} }
	row := func(i int, title, to string, secs *int64, you, team UsageCount, tokens int64, cost float64) RoundStat {
		return RoundStat{N: i, Req: "op/O1-00" + string(rune('0'+i)), Title: title, To: to, Seconds: secs, You: you, Team: team, Tokens: tok(tokens), CostUSD: usd(cost)}
	}
	running := row(3, "用量统计", "W1", s(2400), n(1), n(3), 8_900_000, 2.68)
	running.Running = true
	design := RoundStat{N: 0, Seconds: s(300), You: n(4), Team: n(0), Tokens: tok(2_700_000), CostUSD: usd(1.61)}
	rest := RoundStat{N: -1, You: n(1), Team: n(6), Tokens: tok(19_300_000), CostUSD: usd(9.64), LowerBound: true}
	member := func(key string, talks UsageCount, secs *int64, busy bool, cost float64) MemberUsage {
		return MemberUsage{Key: key, Talks: talks, Active: secs, Running: busy, UsageAmount: UsageAmount{Tokens: tok(1_000_000), CostUSD: usd(cost)}}
	}
	return TeamUsage{
		Input: UsageInput{Runtime: "rex", TeamID: "sample", TaskID: "op"}, Scope: usageScopeTask,
		Handoffs: n(3), Talks: low(6),
		UsageAmount: UsageAmount{Tokens: tok(38_600_000), CostUSD: usd(17.54), LowerBound: true, Reason: "unsupported_engine"},
		Members:     []MemberUsage{member("O1", n(5), nil, false, 9.1), member("W1", low(1), s(5700), true, 5.3), member("W2", n(0), s(2400), false, 3.14)},
		Timing: &TaskTiming{
			StartedAt: "2026-01-02T09:00:00Z", Total: s(11700), Busy: s(7800), AsOf: "2026-01-02T12:15:00Z", Running: true, Working: true,
			Design: &design, Unattributed: &rest, You: low(6), Team: n(15),
			Rounds: []RoundStat{
				row(1, "送达四项", "W1", s(3600), n(0), n(4), 6_500_000, 1.58),
				row(2, "面板三项", "W2", s(2400), n(0), n(2), 1_200_000, 2.03),
				running,
			},
		},
	}
}
