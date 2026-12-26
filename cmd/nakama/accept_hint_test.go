package main

import (
	"errors"
	"fmt"
	"math/rand"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// hintItem 是随机台账里 g 项的可变部分；paths 为 nil 表示 "*"。
type hintItem struct {
	paths  []string
	base   string
	waiver string
	owner  bool
}

type hintLedger struct {
	*takeEnv
	n     int
	items map[string]*hintItem // 交接请求号 → 该版的 g 项；无块或删除了 g 时没有
	last  map[string]string    // Worker → 最后一个带块交接
	sent  map[string][]string  // Worker → 全部执行交接
}

func newHintLedger(e *gapEnv) *hintLedger {
	return &hintLedger{takeEnv: &takeEnv{gapEnv: e, bodies: map[string]string{}},
		items: map[string]*hintItem{}, last: map[string]string{}, sent: map[string][]string{}}
}

func (h *hintLedger) next() string { h.n++; return fmt.Sprintf("O1-%03d", h.n) }

func (h *hintLedger) line(it *hintItem) string {
	filler := h.item("o", false, "local", `"*"`, "")
	if it == nil {
		return blockOf(filler)
	}
	paths := `"*"`
	if it.paths != nil {
		paths = `["` + strings.Join(it.paths, `","`) + `"]`
	}
	extra := ""
	if it.owner {
		extra += `,"reviewer":"owner"`
	}
	if it.waiver != "" {
		extra += `,"waiver":"` + it.waiver + `","waiver_reason":"r"`
	}
	line := h.item("g", true, "review", paths, extra)
	if it.base != "" {
		line = strings.Replace(line, h.gapEnv.base, it.base, 1)
	}
	return blockOf(line, filler)
}

// send 追加一条执行交接；block 为假表示无索引块。
func (h *hintLedger) send(to string, block bool, it *hintItem, replaces, backfills []string, decl string) string {
	req := h.next()
	body := "交接\n"
	if block {
		body = h.line(it) + decl
		h.last[to] = "t/" + req
		if it != nil {
			h.items["t/"+req] = it
		}
	}
	h.hand(req, to, strings.Join(replaces, ","), body)
	if len(backfills) > 0 {
		h.rows[len(h.rows)-1].Fields["backfills"] = strings.Join(backfills, ",")
	}
	h.sent[to] = append(h.sent[to], "t/"+req)
	return "t/" + req
}

func (h *hintLedger) view(ctx strictCtx) []acceptGap {
	h.t.Helper()
	acceptRowsFile(h.t, h.sub, h.rows...)
	// 正文只写一次：请求号不复用，已落盘的不会变。
	for req, text := range h.bodies {
		if text != "" {
			acceptBody(h.t, h.sub, req, text)
			h.bodies[req] = ""
		}
	}
	noSnap := func(string, string, []string) (snapshot, error) { return snapshot{}, errors.New("unused") }
	return evalAccept(h.sub, "t", noSnap, false).requirementGaps(ctx)
}

var (
	hintDecl   = regexp.MustCompile(`handoff=(t/O1-\d+)、id=g、target=(t/O1-\d+)`)
	hintInline = regexp.MustCompile(`内联 change 声明（handoff=(t/O1-\d+)`)
	hintSource = regexp.MustCompile(`来源交接 (t/O1-\d+)`)
	hintAdds   = regexp.MustCompile(`并覆盖 (.*?) 新增的要求`)
	hintTo     = regexp.MustCompile(`(?:向|给) (W\d)`)
)

// restored 只按提示文字拼出新交接的 g 项，不套用合并规则：提示漏写的条件这里也不会满足。
func (h *hintLedger) restored(fix string) *hintItem {
	h.t.Helper()
	src := hintSource.FindStringSubmatch(fix)
	if src == nil || h.items[src[1]] == nil {
		h.t.Fatalf("hint names no usable source: %s", fix)
	}
	it := *h.items[src[1]]
	if m := hintAdds.FindStringSubmatch(fix); m != nil {
		for _, req := range strings.Split(m[1], ", ") {
			add := h.items[req]
			if add == nil {
				h.t.Fatalf("hint names %s without an item: %s", req, fix)
			}
			if it.paths == nil || add.paths == nil {
				it.paths = nil
			} else {
				it.paths = normalizePaths(append(slices.Clone(it.paths), add.paths...))
			}
		}
	}
	if strings.Contains(fix, "reviewer=advisor") {
		it.owner = false
	}
	if strings.Contains(fix, "不带 waiver") {
		it.waiver = ""
	}
	return &it
}

const (
	preferDecl = iota
	preferHandoff
	mixed
)

// follow 每次挑一条缺口照提示做，直到要求类缺口全部消除，返回步数。
func (h *hintLedger) follow(ctx strictCtx, mode int, r *rand.Rand) int {
	h.t.Helper()
	const limit = 60
	for step := 0; ; step++ {
		var open, actionable []acceptGap
		for _, g := range h.view(ctx) {
			switch g.Code {
			case "undeclared_change", "reviewer_owner_unauthorized":
				open = append(open, g)
				if !strings.HasPrefix(g.Fix, "先处理") {
					actionable = append(actionable, g)
				}
			case "handoff_without_block", "no_index", "empty_block", "backfill_invalid":
				open = append(open, g)
				actionable = append(actionable, g)
			}
		}
		if len(open) == 0 {
			return step
		}
		if len(actionable) == 0 || step == limit {
			h.t.Fatalf("stuck after %d steps (mode %d)\nrows %+v\ngaps %+v", step, mode, h.rows, open)
		}
		g := actionable[r.Intn(len(actionable))]
		if g.Code == "backfill_invalid" {
			// 发一个带有效项、backfills 正确（这里不带）的新交接。
			h.send(g.Group, true, &hintItem{paths: []string{"a"}}, nil, nil, "")
			continue
		}
		if g.Code == "handoff_without_block" || g.Code == "no_index" || g.Code == "empty_block" {
			// 补录交接沿用该组当前的索引。
			to := g.Group
			if to == "" {
				for w, sent := range h.sent {
					if slices.Contains(sent, g.Req) {
						to = w
					}
				}
			}
			it := h.items[h.last[to]]
			if h.last[to] == "" {
				it = &hintItem{paths: []string{"a"}}
			}
			h.send(to, true, it, nil, []string{g.Req}, "")
			continue
		}
		to := g.Group
		if m := hintTo.FindStringSubmatch(g.Fix); m != nil {
			to = m[1]
		}
		decl, inline := hintDecl.FindStringSubmatch(g.Fix), hintInline.FindStringSubmatch(g.Fix)
		canHand := hintSource.MatchString(g.Fix)
		useDecl := (decl != nil || inline != nil) && (!canHand || mode == preferDecl || mode == mixed && r.Intn(2) == 0)
		switch {
		case useDecl && decl != nil:
			req := h.next()
			h.declare(req, to, changeLine(decl[1], "g", decl[2]))
			if after := h.view(ctx); slices.Contains(after, g) {
				h.t.Fatalf("declaration had no effect on %+v\nrows %+v", g, h.rows)
			}
		case useDecl:
			h.send(to, true, nil, nil, nil, declOf(changeLine(inline[1], "g", "")))
		default:
			h.send(to, true, h.restored(g.Fix), nil, nil, "")
		}
	}
}

func (h *hintLedger) random(r *rand.Rand) {
	workers := []string{"W1", "W2", "W3"}[:2+r.Intn(2)]
	pick := func(s []string) string { return s[r.Intn(len(s))] }
	item := func() *hintItem {
		if r.Intn(8) == 0 {
			return nil
		}
		it := &hintItem{paths: [][]string{nil, {"a"}, {"b"}, {"c"}, {"a", "b"}, {"b", "c"}}[r.Intn(6)]}
		if r.Intn(6) == 0 {
			it.base = "b2"
		}
		if r.Intn(6) == 0 {
			it.waiver = []string{"A", "B"}[r.Intn(2)]
		}
		it.owner = r.Intn(6) == 0
		return it
	}
	var all []string
	for n := 3 + r.Intn(6); n > 0; n-- {
		to := pick(workers)
		switch {
		case r.Intn(12) == 0:
			req := h.next()
			h.hand(req, to, "", blockOf())
			h.sent[to] = append(h.sent[to], "t/"+req)
			all = append(all, "t/"+req)
		case len(all) > 1 && r.Intn(10) == 0:
			h.cancel(h.next(), to, pick(all))
		case len(all) > 1 && r.Intn(10) == 0:
			src, dst := pick(all), pick(all)
			h.declare(h.next(), to, changeLine(src, "g", dst))
		default:
			var replaces, backfills []string
			for _, w := range workers {
				if sent := h.sent[w]; w != to && len(sent) > 0 && r.Intn(2) == 0 {
					replaces = append(replaces, sent[len(sent)-1])
				}
			}
			if len(all) > 0 && r.Intn(5) == 0 {
				backfills = []string{pick(all)}
			}
			all = append(all, h.send(to, r.Intn(6) != 0, item(), replaces, backfills, ""))
		}
	}
}

func TestHintsConverge(t *testing.T) {
	env := newGapEnv(t)
	const perMode = 150
	for mode, name := range []string{"声明优先", "只发新交接", "混用"} {
		t.Run(name, func(t *testing.T) {
			r := rand.New(rand.NewSource(int64(215 + mode)))
			longest, ran := 0, 0
			for ran < perMode {
				h := newHintLedger(&gapEnv{t: t, sub: t.TempDir(), repo: env.repo, base: env.base})
				h.random(r)
				ctx := strictCtx{hadAdvisor: r.Intn(2) == 0}
				ran++
				longest = max(longest, h.follow(ctx, mode, r))
			}
			t.Logf("%d ledgers, longest %d steps", ran, longest)
		})
	}
}

// #204 的序列与两种“声明合法但不起作用”的形态。
func TestHintSequences(t *testing.T) {
	g := func(paths ...string) *hintItem { return &hintItem{paths: paths} }
	cases := map[string]func(h *hintLedger){
		"来回接手": func(h *hintLedger) {
			q := h.send("W1", true, g("a"), nil, nil, "")
			o2 := h.send("W2", true, g("b"), []string{q}, nil, "")
			o3 := h.send("W2", true, g("a"), nil, nil, "")
			o4 := h.send("W1", true, g("b"), []string{o2, o3}, nil, "")
			want := "handoff=" + q + "、id=g、target=" + o4
			if gap := gapWith(h.t, h.view(strictCtx{}), "W1", "g", undeclared); !strings.Contains(gap.Fix, want) {
				h.t.Errorf("fix: %s", gap.Fix)
			}
		},
		"来源等于目标": func(h *hintLedger) {
			h.send("W1", true, g("c"), nil, nil, "")
			o2 := h.send("W1", false, nil, nil, nil, "")
			o3 := h.send("W2", true, g("a"), []string{o2}, nil, "")
			h.send("W1", false, nil, []string{o3}, nil, "")
			for _, gap := range h.view(strictCtx{}) {
				if m := hintDecl.FindStringSubmatch(gap.Fix); m != nil && m[1] == m[2] {
					h.t.Errorf("self-bound declaration offered: %+v", gap)
				}
			}
		},
		"声明早已获准": func(h *hintLedger) {
			q := h.send("W1", true, g("a", "c"), nil, nil, "")
			h.send("W2", true, g("b"), nil, nil, "")
			o3 := h.send("W2", true, g("a"), []string{q}, nil, declOf(changeLine(q, "g", "")))
			o4 := h.send("W2", false, nil, nil, nil, "")
			h.send("W3", true, g("a", "b"), []string{o4}, nil, "")
			gap := gapWith(h.t, h.view(strictCtx{}), "W1", "g", undeclared)
			if strings.Contains(gap.Fix, "target="+o3) || !strings.HasPrefix(gap.Fix, "给 W2 发带完整索引的新交接") {
				h.t.Errorf("fix: %s", gap.Fix)
			}
		},
		"基线冲突只提示声明": func(h *hintLedger) {
			q := h.send("W1", true, g("a"), nil, nil, "")
			h.send("W2", true, &hintItem{paths: []string{"a"}, base: "b2"}, []string{q}, nil, "")
			gap := gapWith(h.t, h.view(strictCtx{}), "W1", "g", undeclared)
			if !strings.Contains(gap.Fix, "向 W2 发 change 声明") || strings.Contains(gap.Fix, "新交接") {
				h.t.Errorf("fix: %s", gap.Fix)
			}
		},
		"首次 owner 的自绑定声明仍提示": func(h *hintLedger) {
			q := h.send("W1", true, &hintItem{owner: true}, nil, nil, "")
			gap := gapWith(h.t, h.view(strictCtx{hadAdvisor: true}), "W1", "g", "reviewer_owner_unauthorized")
			if !strings.Contains(gap.Fix, "handoff="+q+"、id=g、target="+q) {
				h.t.Errorf("fix: %s", gap.Fix)
			}
		},
		"接手首次 owner 的项": func(h *hintLedger) {
			q := h.send("W1", true, &hintItem{owner: true}, nil, nil, "")
			self := "t/O1-002"
			h.send("W2", true, &hintItem{owner: true}, []string{q}, nil, declOf(changeLine(self, "g", self)))
		},
		"waiver 换档后换回": func(h *hintLedger) {
			for _, w := range []string{"A", "B", "A"} {
				h.send("W1", true, &hintItem{waiver: w}, nil, nil, "")
			}
		},
		"带 waiver 后缩范围且不带": func(h *hintLedger) {
			h.send("W1", true, &hintItem{paths: []string{"a", "b"}, waiver: "A"}, nil, nil, "")
			h.send("W1", true, g("c"), nil, nil, "")
		},
	}
	advisor := map[string]bool{"首次 owner 的自绑定声明仍提示": true, "接手首次 owner 的项": true}
	env := newGapEnv(t)
	for name, build := range cases {
		for mode := range 3 {
			t.Run(fmt.Sprintf("%s/%d", name, mode), func(t *testing.T) {
				h := newHintLedger(&gapEnv{t: t, sub: t.TempDir(), repo: env.repo, base: env.base})
				build(h)
				h.follow(strictCtx{hadAdvisor: advisor[name]}, mode, rand.New(rand.NewSource(1)))
			})
		}
	}
}

// #205：未获准版本新增的要求并入当前要求。
func TestUnapprovedAdditionsKept(t *testing.T) {
	ctx := strictCtx{hadAdvisor: true}
	review := func(e *takeEnv, paths, extra string) string {
		return blockOf(e.item("g", true, "review", paths, extra))
	}
	pending := []string{"W1/g/" + undeclared, "W1/g/" + noPass}
	t.Run("恢复原要求仍缺新增范围", func(t *testing.T) {
		for _, declared := range []bool{false, true} {
			e := newTakeEnv(t)
			e.hand("O1-001", "W1", "", blockOf(e.local("g", `["p2","p3"]`)))
			second := blockOf(e.local("g", `["p1"]`))
			if declared {
				second += declOf(changeLine("t/O1-001", "g", ""))
			}
			e.hand("O1-002", "W1", "", second)
			e.hand("O1-003", "W1", "", blockOf(e.local("g", `["p2","p3"]`)))
			gaps := e.want(strictCtx{}, pending...)
			gap := gapWith(t, gaps, "W1", "g", undeclared)
			src := "t/O1-001"
			if declared {
				src = "t/O1-002" // 已获准的变更换了来源，O1-003 是再次变更。
			} else if !strings.Contains(gap.Detail, "t/O1-002 新增的要求被去掉") || !strings.Contains(gap.Fix, "并覆盖 t/O1-002 新增的要求") {
				t.Errorf("text: %+v", gap)
			}
			e.declare("O1-004", "W1", changeLine(src, "g", "t/O1-003"))
			e.want(strictCtx{}, "W1/g/"+noPass)
		}
	})
	t.Run("基线不同", func(t *testing.T) {
		e := newTakeEnv(t)
		e.hand("O1-001", "W1", "", blockOf(e.local("g", `["p0"]`)))
		e.hand("O1-002", "W1", "", blockOf(strings.Replace(e.local("g", `["p0","p1"]`), e.base, "b2", 1)))
		e.hand("O1-003", "W1", "", blockOf(e.local("g", `["p0"]`)))
		e.want(strictCtx{}, pending...)
		e.hand("O1-004", "W1", "", blockOf(e.local("g", `["p0","p1"]`)))
		e.want(strictCtx{}, "W1/g/"+noPass)
	})
	t.Run("首次 owner 叠加新增范围", func(t *testing.T) {
		e := newTakeEnv(t)
		e.hand("O1-001", "W1", "", review(e, `["a"]`, `,"reviewer":"owner"`))
		e.hand("O1-002", "W1", "", review(e, `["b"]`, `,"reviewer":"owner"`))
		e.hand("O1-003", "W1", "", review(e, `["a"]`, ""))
		e.want(ctx, "W1/g/reviewer_owner_unauthorized", "W1/g/"+noPass)
		e.hand("O1-004", "W1", "", review(e, `["a","b"]`, ""))
		e.want(ctx, "W1/g/"+noPass)
	})
	t.Run("waiver 冲突后只能无豁免", func(t *testing.T) {
		e := newTakeEnv(t)
		e.hand("O1-001", "W1", "", review(e, `"*"`, `,"waiver":"A","waiver_reason":"r"`))
		e.hand("O1-002", "W1", "", review(e, `"*"`, `,"waiver":"B","waiver_reason":"r"`))
		e.hand("O1-003", "W1", "", review(e, `"*"`, `,"waiver":"A","waiver_reason":"r"`))
		e.want(ctx, "W1/g/"+undeclared, "W1/g/waiver_unconfirmed")
		e.hand("O1-004", "W1", "", review(e, `"*"`, ""))
		e.want(ctx, "W1/g/"+noPass)
	})
	t.Run("星号与具体路径合并", func(t *testing.T) {
		e := newTakeEnv(t)
		e.hand("O1-001", "W1", "", review(e, `["a"]`, ""))
		e.hand("O1-002", "W1", "", review(e, `"*"`, `,"reviewer":"owner"`))
		e.hand("O1-003", "W1", "", review(e, `["a"]`, ""))
		e.want(ctx, pending...)
		e.hand("O1-004", "W1", "", review(e, `"*"`, ""))
		e.want(ctx, "W1/g/"+noPass)
	})
}

// 基线相同时合并项是 P 与 H 的最小上界：X 不弱于合并项当且仅当 X 同时不弱于两者。
func TestMergeRequirementLeastUpperBound(t *testing.T) {
	var all []indexItem
	for _, paths := range [][]string{nil, {"a"}, {"b"}, {"a", "b"}} {
		for _, reviewer := range []string{"advisor", "owner"} {
			for _, waiver := range []string{"", "A", "B"} {
				all = append(all, indexItem{ID: "g", Required: true, Via: "review", Repo: "/r", Base: "b",
					All: paths == nil, Paths: paths, Reviewer: reviewer, Waiver: waiver})
			}
		}
	}
	for _, p := range all {
		for _, h := range all {
			j := mergeRequirement(p, h)
			for _, x := range all {
				if got, want := !weakens(j, x), !weakens(p, x) && !weakens(h, x); got != want {
					t.Fatalf("p=%+v h=%+v x=%+v j=%+v: %v != %v", p, h, x, j, got, want)
				}
			}
		}
	}
}

// #206：接手方可以补录原 Worker 的无块交接。
func TestTakeoverBackfill(t *testing.T) {
	type step struct {
		to, replaces, backfills string
		block                   bool
	}
	blockless := func(to, replaces string) step { return step{to: to, replaces: replaces} }
	with := func(to, replaces, backfills string) step { return step{to, replaces, backfills, true} }
	cases := map[string]struct {
		steps []step
		want  []string // code@序号
	}{
		"接手并补录":           {[]step{blockless("W1", ""), with("W2", "1", "1")}, nil},
		"补录后原组又接活":        {[]step{blockless("W1", ""), with("W2", "1", "1"), with("W1", "", "")}, nil},
		"原组先有新交接":         {[]step{blockless("W1", ""), with("W1", "", ""), with("W2", "1", "1")}, []string{"backfill_invalid@3", "handoff_without_block@1"}},
		"后续版本补录":          {[]step{blockless("W1", ""), with("W2", "1", ""), with("W2", "2", "1")}, nil},
		"两个接手方都补录":        {[]step{blockless("W1", ""), with("W2", "1", "1"), with("W3", "1", "1")}, nil},
		"补录更早的无块交接":       {[]step{blockless("W1", ""), with("W1", "", ""), with("W2", "2", "1")}, nil},
		"replaces 不是最后一个": {[]step{blockless("W1", ""), blockless("W1", ""), with("W2", "1", "1")}, []string{"backfill_invalid@3", "handoff_without_block@1", "handoff_without_block@2"}},
		"没有 replaces":     {[]step{blockless("W1", ""), with("W2", "", "1")}, []string{"backfill_invalid@2", "handoff_without_block@1"}},
		"链式只写 N":          {[]step{blockless("W1", ""), blockless("W2", "1"), with("W3", "2", "1,2")}, []string{"backfill_invalid@3", "handoff_without_block@1"}},
		"链式写全":            {[]step{blockless("W1", ""), blockless("W2", "1"), with("W3", "1,2", "1,2")}, nil},
		"目标晚于被接手的交接":      {[]step{blockless("W1", ""), with("W2", "1", "3"), blockless("W1", "")}, []string{"backfill_invalid@2", "handoff_without_block@1", "handoff_without_block@3"}},
	}
	reqs := func(list string) string {
		var out []string
		for _, n := range splitReqs(list) {
			out = append(out, "t/O1-00"+n)
		}
		return strings.Join(out, ",")
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newTakeEnv(t)
			for i, s := range c.steps {
				body := "交接\n"
				if s.block {
					body = blockOf(e.local("g", `"*"`))
				}
				e.hand(fmt.Sprintf("O1-00%d", i+1), s.to, reqs(s.replaces), body)
				if s.backfills != "" {
					e.rows[i].Fields["backfills"] = reqs(s.backfills)
				}
			}
			gaps, _ := e.gaps(strictCtx{})
			var got []string
			for _, g := range gaps {
				switch g.Code {
				case "backfill_invalid":
					got = append(got, g.Code+"@"+g.Req[len(g.Req)-1:])
				case "handoff_without_block":
					got = append(got, g.Code+"@"+g.Req[len(g.Req)-1:])
				}
			}
			slices.Sort(got)
			if got = slices.Compact(got); !slices.Equal(got, c.want) {
				t.Errorf("got %q want %q\n%+v", got, c.want, gaps)
			}
		})
	}
	t.Run("旧回报不被追认", func(t *testing.T) {
		e := newTakeEnv(t)
		e.hand("O1-001", "W1", "", "交接\n")
		e.rows = append(e.rows, replyRow("t/W1-000", "W1", "t/O1-001", "h-O1-001"))
		e.bodies["t/W1-000"] = "完成\n"
		evBody(t, e.sub, "t/W1-000", evLine(t, "g", "pass", "local", gateSnapJSON(t, e.repo, e.base, nil), nil))
		delete(e.bodies, "t/W1-000")
		e.hand("O1-002", "W2", "t/O1-001", blockOf(e.local("g", `"*"`)))
		e.rows[len(e.rows)-1].Fields["backfills"] = "t/O1-001"
		e.want(strictCtx{}, "W2/g/"+noPass)
	})
}
