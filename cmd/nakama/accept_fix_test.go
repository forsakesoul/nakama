package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// fixEnv 走真实的 send、drop、accept --strict：提示里要发的消息 send 收不收，只有这样才验得到。
type fixEnv struct {
	t                 *testing.T
	e                 *tenv
	id, task          string
	repo, base, repo2 string
	file              string
	n                 int
	version           map[string]string // 执行交接 → handoff 版本
}

var (
	fixSent       = regexp.MustCompile(`req=(\S+) delivery=SENT`)
	fixGapLine    = regexp.MustCompile(`(?m)^  \[(\w+)\] (\S*) (\S*) (\S*?)：(.*)；补救：(.*)$`)
	fixReplaces   = regexp.MustCompile(`replaces=([^，；。 ]+)`)
	fixBackfills  = regexp.MustCompile(`backfills=([^，；。 ]+)`)
	fixRewrite    = regexp.MustCompile(`\(handoff=([^,]+), id=([^)]+)\)`)
	fixBackfillTo = regexp.MustCompile(`给 (W\d) 发带块的新交接，并用 --set backfills=(\S+) 关联`)
)

// newFixEnv 起一个三 Worker 的编组；advisors 是在册 Advisor 数（0 或 1）。
func newFixEnv(t *testing.T, advisors int) *fixEnv {
	e := newEnv(t)
	e.config("normal")
	t.Setenv("NAKAMA_LANG", "zh")
	args := []string{"up", "--workers", "3"}
	if advisors > 0 {
		args = append(args, "--advisor", "cc")
	}
	e.mustRun(args...)
	id := e.teamID()
	e.mustRun("init", "--team", id)
	repo, base := snapRepo(t)
	repo2, _ := snapRepo(t)
	return &fixEnv{t: t, e: e, id: id, task: "k", repo: repo, base: base, repo2: repo2,
		file: filepath.Join(e.root, "b.md"), version: map[string]string{}}
}

func (x *fixEnv) send(from, to, text string, args ...string) (string, string) {
	x.t.Helper()
	if text == "" {
		text = "正文\n"
	}
	if err := os.WriteFile(x.file, []byte(text), 0o644); err != nil {
		x.t.Fatal(err)
	}
	_, out := x.e.run(append([]string{"send", "--team", x.id, "--from", from, "--task", x.task, "--to", to, "--title", "x", "--file", x.file}, args...)...)
	if m := fixSent.FindStringSubmatch(out); m != nil {
		return m[1], out
	}
	return "", out
}

func (x *fixEnv) must(from, to, text string, args ...string) string {
	x.t.Helper()
	req, out := x.send(from, to, text, args...)
	if req == "" {
		x.t.Fatalf("send %s→%s %v: %s", from, to, args, out)
	}
	return req
}

func setArgs(kv []string) []string {
	var out []string
	for _, k := range kv {
		out = append(out, "--set", k)
	}
	return out
}

func (x *fixEnv) exec(to, text string, kv ...string) string {
	x.t.Helper()
	x.n++
	v := fmt.Sprintf("h%d", x.n)
	req := x.must("O1", to, text, append([]string{"--reply", "async", "--set", "handoff=" + v}, setArgs(kv)...)...)
	x.version[req] = v
	return req
}

func (x *fixEnv) report(from, req, status, text string, kv ...string) string {
	x.t.Helper()
	args := []string{"--responds-to", req, "--status", status}
	if v := x.version[req]; v != "" {
		args = append(args, "--set", "handoff="+v)
	}
	return x.must(from, "O1", text, append(args, setArgs(kv)...)...)
}

func (x *fixEnv) review(to, reviews string, kv ...string) string {
	x.t.Helper()
	return x.must("O1", to, "", append([]string{"--reply", "async", "--set", "reviews=" + reviews}, setArgs(kv)...)...)
}

func (x *fixEnv) item(id, via, extra string) string {
	return fmt.Sprintf(`{"id":%q,"required":true,"via":%q,"scope":{"repo":%q,"base":%q,"paths":"*"}%s}`, id, via, x.repo, x.base, extra)
}

func (x *fixEnv) ev(id, result, env string) string {
	return evLine(x.t, id, result, env, gateSnapJSON(x.t, x.repo, x.base, nil), nil)
}

func evidenceOf(lines ...string) string {
	return "```nakama-evidence\n" + strings.Join(lines, "\n") + "\n```\n"
}

func (x *fixEnv) pass(w, req string, ids ...string) string {
	x.t.Helper()
	var lines []string
	for _, id := range ids {
		lines = append(lines, x.ev(id, "pass", "local"))
	}
	return x.report(w, req, "DONE", evidenceOf(lines...))
}

func (x *fixEnv) declaration(kind, handoff, id, evidence string) string {
	m := map[string]any{"kind": kind, "handoff": handoff, "id": id, "result": "pass", "reason": "r"}
	if evidence != "" {
		m["evidence"] = evidence
	}
	if kind != "external" {
		m["snapshot"] = gateSnapJSON(x.t, x.repo, x.base, nil)
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func (x *fixEnv) gaps() []acceptGap {
	x.t.Helper()
	_, out := x.e.run("accept", "--team", x.id, "--task", x.task, "--strict")
	var gaps []acceptGap
	for _, m := range fixGapLine.FindAllStringSubmatch(out, -1) {
		gaps = append(gaps, acceptGap{Code: m[1], Group: m[2], Req: m[3], ID: m[4], Detail: m[5], Fix: m[6]})
	}
	if len(gaps) == 0 && !strings.Contains(out, "严格检查：满足") {
		x.t.Fatalf("accept: %s", out)
	}
	return gaps
}

func (x *fixEnv) clean() {
	x.t.Helper()
	if gaps := x.gaps(); len(gaps) > 0 {
		x.t.Fatalf("gaps left: %+v", gaps)
	}
}

func (x *fixEnv) scenario(name string, f func()) {
	x.t.Run(name, func(t *testing.T) {
		outer := x.t
		x.t, x.e.t = t, t
		x.task, x.n, x.version = fmt.Sprintf("k%d", len(x.version)+x.n+rand.Intn(1<<30)), 0, map[string]string{}
		state := x.e.stateFile()
		saved, err := os.ReadFile(state)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			os.WriteFile(state, saved, 0o600)
			x.t, x.e.t = outer, outer
		}()
		f()
	})
}

// 停用一个 Worker 后只按提示文字拼接手交接，须在有限步内消除全部缺口。
func TestHintsConvergeAfterRetire(t *testing.T) {
	env := newGapEnv(t)
	const rounds = 400
	r := rand.New(rand.NewSource(216))
	longest, ran := 0, 0
	for ran < rounds {
		h := newHintLedger(&gapEnv{t: t, sub: t.TempDir(), repo: env.repo, base: env.base})
		h.random(r)
		var used []string
		for w := range h.sent {
			used = append(used, w)
		}
		if len(used) == 0 {
			continue
		}
		slices.Sort(used)
		// 停用一到两个，原有 Worker 多于一个时至少留一个。
		r.Shuffle(len(used), func(i, j int) { used[i], used[j] = used[j], used[i] })
		gone := map[string]bool{}
		for _, w := range used[:1+r.Intn(max(1, min(2, len(used)-1)))] {
			gone[w] = true
		}
		ctx := strictCtx{hadAdvisor: r.Intn(2) == 0, retired: gone}
		ctx.hasAdvisor = ctx.hadAdvisor
		ran++
		longest = max(longest, h.followRetired(ctx, r))
	}
	t.Logf("%d ledgers, longest %d steps", ran, longest)
}

func (h *hintLedger) strictView(ctx strictCtx) []acceptGap {
	h.t.Helper()
	h.view(ctx) // 写盘
	noSnap := func(string, string, []string) (snapshot, error) { return snapshot{}, errors.New("unused") }
	gaps, _ := evalAccept(h.sub, "t", noSnap, true).strictGaps(ctx)
	return gaps
}

// followRetired 只处理要求类与结构类缺口（证据类由接手者的回报解决，见 TestFixTakeover）。
func (h *hintLedger) followRetired(ctx strictCtx, r *rand.Rand) int {
	h.t.Helper()
	const limit = 80
	// 接手者每次取还没有交接的 Worker（提示的首选），接手后原缺口须立即消失。
	fresh := 3
	heir := func() string {
		fresh++
		return fmt.Sprintf("W%d", fresh)
	}
	send := func(to string, block bool, it *hintItem, replaces, backfills []string, decl string) {
		if ctx.retired[to] {
			h.t.Fatalf("hint sends to retired %s\nrows %+v", to, h.rows)
		}
		h.send(to, block, it, replaces, backfills, decl)
	}
	// 接手交接带双方当前的必需项：提示只说“全部必需项”，取各自末个带块交接。
	current := func(w string) *hintItem { return h.items[h.last[w]] }
	for step := 0; ; step++ {
		var open, actionable []acceptGap
		for _, g := range h.strictView(ctx) {
			switch g.Code {
			case "undeclared_change", "reviewer_owner_unauthorized", "handoff_without_block", "no_index", "empty_block", "backfill_invalid":
				// 停用组写错的 backfills 指向带块交接时是永久缺口，提示如实说明。
				if g.Code == "backfill_invalid" && g.Fix == permanentFix() && ctx.retired[g.Group] {
					continue
				}
				open = append(open, g)
				if !strings.HasPrefix(g.Fix, "先处理") {
					actionable = append(actionable, g)
				}
			}
		}
		if len(open) == 0 {
			return step
		}
		if len(actionable) == 0 || step == limit {
			h.t.Fatalf("stuck after %d steps (retired %v)\nrows %+v\ngaps %+v", step, ctx.retired, h.rows, open)
		}
		g := actionable[r.Intn(len(actionable))]
		if strings.Contains(g.Fix, "已停用") {
			to := heir()
			replaces := splitReqs(fixReplaces.FindStringSubmatch(g.Fix)[1])
			var backfills []string
			if m := fixBackfills.FindStringSubmatch(g.Fix); m != nil {
				backfills = splitReqs(m[1])
			}
			var lines []string
			for _, d := range fixRewrite.FindAllStringSubmatch(g.Fix, -1) {
				lines = append(lines, changeLine(d[1], d[2], ""))
			}
			decl := ""
			if len(lines) > 0 {
				decl = declOf(lines...)
			}
			var it *hintItem
			if hintSource.MatchString(g.Fix) {
				it = h.restored(g.Fix)
			} else {
				for _, w := range slices.Sorted(maps.Keys(ctx.retired)) {
					if strings.Contains(g.Fix, w) && current(w) != nil {
						it = current(w)
					}
				}
			}
			send(to, true, it, replaces, backfills, decl)
			for _, left := range h.strictView(ctx) {
				if left.Group == g.Group && left.Code == g.Code && left.ID == g.ID && left.Req == g.Req {
					h.t.Fatalf("takeover left %+v\nhint %s\nrows %+v", left, g.Fix, h.rows)
				}
			}
			continue
		}
		switch g.Code {
		case "backfill_invalid":
			if m := fixBackfillTo.FindStringSubmatch(g.Fix); m != nil {
				it := current(m[1])
				if it == nil {
					it = &hintItem{paths: []string{"a"}}
				}
				send(m[1], true, it, nil, []string{m[2]}, "")
				continue
			}
			send(g.Group, true, &hintItem{paths: []string{"a"}}, nil, nil, "")
			continue
		case "handoff_without_block", "no_index", "empty_block":
			to := g.Group
			if to == "" {
				for w, sent := range h.sent {
					if slices.Contains(sent, g.Req) {
						to = w
					}
				}
			}
			it := current(to)
			if h.last[to] == "" {
				it = &hintItem{paths: []string{"a"}}
			}
			send(to, true, it, nil, []string{g.Req}, "")
			continue
		}
		to := g.Group
		if m := hintTo.FindStringSubmatch(g.Fix); m != nil {
			to = m[1]
		}
		decl, inline := hintDecl.FindStringSubmatch(g.Fix), hintInline.FindStringSubmatch(g.Fix)
		useDecl := (decl != nil || inline != nil) && (!hintSource.MatchString(g.Fix) || r.Intn(2) == 0)
		switch {
		case useDecl && decl != nil:
			if ctx.retired[to] {
				h.t.Fatalf("hint declares to retired %s: %+v", to, g)
			}
			h.declare(h.next(), to, changeLine(decl[1], "g", decl[2]))
			if after := h.strictView(ctx); slices.Contains(after, g) {
				h.t.Fatalf("declaration had no effect on %+v\nrows %+v", g, h.rows)
			}
		case useDecl:
			send(to, true, nil, nil, nil, declOf(changeLine(inline[1], "g", "")))
		default:
			send(to, true, h.restored(g.Fix), nil, nil, "")
		}
	}
}
