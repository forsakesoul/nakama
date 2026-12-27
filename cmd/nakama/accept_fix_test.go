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

func (x *fixEnv) resume(to, req, stop string) {
	x.t.Helper()
	x.must("O1", to, "", "--reply", "async", "--set", "handoff="+x.version[req], "--set", "execution_request="+req, "--set", "resumes="+stop)
}

func (x *fixEnv) review(to, reviews string, kv ...string) string {
	x.t.Helper()
	return x.must("O1", to, "", append([]string{"--reply", "async", "--set", "reviews=" + reviews}, setArgs(kv)...)...)
}

func (x *fixEnv) drop(key string) {
	x.t.Helper()
	x.e.mustRun("drop", "--team", x.id, "--role", kindOf(key), "--instance", key[1:])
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

// legacy 绕过 send 写一条旧台账行。
func (x *fixEnv) legacy(inst, to, text string, kv ...string) string {
	x.t.Helper()
	req := x.task + "/" + inst
	fields := map[string]string{}
	for _, k := range kv {
		name, value, _ := strings.Cut(k, "=")
		fields[name] = value
	}
	dir := filepath.Join(mustLoad(x.t, x.id).TaskDir, x.task)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		x.t.Fatal(err)
	}
	path := filepath.Join(dir, inst+".md")
	if err := os.WriteFile(path, []byte("h\n\n"+text), 0o600); err != nil {
		x.t.Fatal(err)
	}
	line, _ := json.Marshal(message{At: "2026-01-01T00:00:00Z", Req: req, From: "O1", To: to, Title: "x", Fields: fields, Delivery: "SENT", File: path})
	fd, err := os.OpenFile(filepath.Join(dir, ledgerName), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		x.t.Fatal(err)
	}
	defer fd.Close()
	fd.Write(append(line, '\n'))
	return req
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

func (x *fixEnv) gapID(code, id string) acceptGap {
	x.t.Helper()
	all := x.gaps()
	for _, g := range all {
		if g.Code == code && g.ID == id {
			return g
		}
	}
	x.t.Fatalf("no %s %s in %+v", code, id, all)
	return acceptGap{}
}

// gap 取唯一匹配的缺口；group 为 "-" 表示空组。
func (x *fixEnv) gap(code, group string) acceptGap {
	x.t.Helper()
	if group == "-" {
		group = ""
	}
	all := x.gaps()
	for _, g := range all {
		// 空组、空 id 的行在文本里只剩一个字段位置，按整行认。
		if g.Code == code && (group == "" || g.Group == group) {
			return g
		}
	}
	x.t.Fatalf("no %s %s in %+v", code, group, all)
	return acceptGap{}
}

func (x *fixEnv) clean() {
	x.t.Helper()
	if gaps := x.gaps(); len(gaps) > 0 {
		x.t.Fatalf("gaps left: %+v", gaps)
	}
}

func (x *fixEnv) fixHas(g acceptGap, want ...string) {
	x.t.Helper()
	for _, w := range want {
		if !strings.Contains(g.Fix, w) {
			x.t.Errorf("%s fix lacks %q: %s", g.Code, w, g.Fix)
		}
	}
}

// takeover 只按提示里的 replaces、backfills 和要重写的声明拼接手交接。
func (x *fixEnv) takeover(to, fix, block string) string {
	x.t.Helper()
	m := fixReplaces.FindStringSubmatch(fix)
	if m == nil {
		x.t.Fatalf("no replaces in %s", fix)
	}
	kv := []string{"replaces=" + m[1]}
	if b := fixBackfills.FindStringSubmatch(fix); b != nil {
		kv = append(kv, "backfills="+b[1])
	}
	var lines []string
	for _, d := range fixRewrite.FindAllStringSubmatch(fix, -1) {
		lines = append(lines, changeLine(d[1], d[2], ""))
	}
	if len(lines) > 0 {
		block += declOf(lines...)
	}
	return x.exec(to, block, kv...)
}

// scenario 每例用独立任务号；编组变动在例末还原。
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

func TestFixEffectiveFailure(t *testing.T) {
	x := newFixEnv(t, 1)
	block := func() string { return blockOf(x.item("g1", "local", ""), x.item("g2", "local", "")) }
	x.scenario("Worker 请求已结", func() {
		h := x.exec("W1", block())
		r := x.report("W1", h, "DONE", evidenceOf(x.ev("g1", "fail", "local"), x.ev("g2", "fail", "local")))
		g := x.gap("effective_failure", "W1")
		x.fixHas(g, "由 W1 对请求 "+h+" 重新回报，带 replaces="+r, "须重报其中全部项（含其他失败项）", "或给 W1 发新的带完整索引的交接")
		x.report("W1", h, "DONE", evidenceOf(x.ev("g1", "pass", "local"), x.ev("g2", "pass", "local")), "replaces="+r)
		x.clean()
	})
	x.scenario("Worker 请求未结", func() {
		h := x.exec("W1", blockOf(x.item("g1", "local", "")))
		r := x.report("W1", h, "BLOCKED", evidenceOf(x.ev("g1", "fail", "local")))
		g := x.gap("effective_failure", "W1")
		x.fixHas(g, "先恢复并结清请求 "+h)
		if strings.Contains(g.Fix, "replaces") {
			t.Errorf("open request offers replaces: %s", g.Fix)
		}
		x.resume("W1", h, r)
		x.pass("W1", h, "g1")
		g = x.gap("effective_failure", "W1")
		x.fixHas(g, "带 replaces="+r)
		x.report("W1", h, "DONE", evidenceOf(x.ev("g1", "pass", "local")), "replaces="+r)
		x.clean()
	})
	x.scenario("恢复后的回报一并重报", func() {
		h := x.exec("W1", block())
		r1 := x.report("W1", h, "BLOCKED", evidenceOf(x.ev("g1", "fail", "local"), x.ev("g2", "pass", "local")))
		x.resume("W1", h, r1)
		r2 := x.report("W1", h, "DONE", evidenceOf(x.ev("g1", "pass", "local"), x.ev("g2", "fail", "local")))
		x.fixHas(x.gapID("effective_failure", "g1"), "带 replaces="+r1, "恢复后的回报 "+r2+" 也随之失效，其中的项须一并全部重报")
		x.report("W1", h, "DONE", evidenceOf(x.ev("g1", "pass", "local"), x.ev("g2", "fail", "local")), "replaces="+r1)
		x.gapID("effective_failure", "g2")
	})
	x.scenario("Advisor 答复整份失效", func() {
		h := x.exec("W1", blockOf(x.item("a", "review", ""), x.item("b", "review", "")))
		x.report("W1", h, "DONE", "")
		q1 := x.review("A1", h)
		x.report("A1", q1, "DONE", evidenceOf(x.ev("a", "fail", "review"), x.ev("b", "fail", "review")))
		q2 := x.review("A1", h)
		x.report("A1", q2, "DONE", evidenceOf(x.ev("b", "pass", "review")))
		x.fixHas(x.gapID("effective_failure", "a"), "带 replaces="+q1, "原审查答复整份失效，其中全部 review 项都要重新给结论")
		q3 := x.review("A1", h, "replaces="+q1)
		x.report("A1", q3, "DONE", evidenceOf(x.ev("a", "pass", "review"), x.ev("b", "pass", "review")))
		x.clean()
	})
	x.scenario("Advisor", func() {
		h1 := x.exec("W1", blockOf(x.item("rv", "review", "")))
		h2 := x.exec("W2", blockOf(x.item("rv", "review", "")))
		x.report("W1", h1, "DONE", "")
		x.report("W2", h2, "DONE", "")
		q := x.review("A1", h1+","+h2)
		x.report("A1", q, "DONE", evidenceOf(x.ev("rv", "fail", "review")))
		g := x.gap("effective_failure", "W1")
		x.fixHas(g, "带 replaces="+q+"，reviews 列全 "+h1+","+h2)
		x.drop("W1")
		x.fixHas(x.gap("effective_failure", "W1"), "带 replaces="+q) // 只需 Advisor，停用不改
		q2 := x.review("A1", h1+","+h2, "replaces="+q)
		x.report("A1", q2, "DONE", evidenceOf(x.ev("rv", "pass", "review")))
		x.clean()
	})
}

func TestFixSelfReview(t *testing.T) {
	x := newFixEnv(t, 0)
	owner := func() string { return blockOf(x.item("g", "review", `,"reviewer":"owner"`)) }
	self := func(h, result string) string {
		return strings.Replace(x.declaration("self_review", h, "g", ""), `"result":"pass"`, `"result":"`+result+`"`, 1)
	}
	x.scenario("自审失败后重发声明", func() {
		h := x.exec("W1", owner())
		x.report("W1", h, "DONE", "")
		d := x.must("O1", "W1", declOf(self(h, "fail")))
		g := x.gap("effective_failure", "W1")
		x.fixHas(g, "带 replaces="+d, "同一消息里的其他声明要一并重发")
		x.must("O1", "W1", declOf(self(h, "pass")), "--set", "replaces="+d)
		x.clean()
	})
	x.scenario("没有在册 Advisor 的 owner 项提示自审", func() {
		h := x.exec("W1", owner())
		x.report("W1", h, "DONE", "")
		if g := x.gap("no_valid_pass", "W1"); g.Fix != "由 Owner 对当前代码发 self_review 声明（handoff="+h+"、id=g）" {
			t.Errorf("fix: %s", g.Fix)
		}
		x.must("O1", "W1", declOf(self(h, "pass")))
		x.clean()
	})
	x.scenario("停用后归入接手", func() {
		h := x.exec("W1", owner())
		x.report("W1", h, "DONE", "")
		x.drop("W1")
		g := x.gap("no_valid_pass", "W1")
		x.fixHas(g, "W1 已停用")
		n := x.takeover("W2", g.Fix, owner())
		x.report("W2", n, "DONE", "")
		x.must("O1", "W2", declOf(self(n, "pass")))
		x.clean()
	})
	x.scenario("没有在册 Advisor 时先加入", func() {
		h := x.exec("W1", blockOf(x.item("rv", "review", "")))
		x.report("W1", h, "DONE", "")
		x.fixHas(x.gap("no_valid_pass", "W1"), "先加入一位 Advisor；补派验证或审查")
	})
}

func TestFixReviewRequests(t *testing.T) {
	x := newFixEnv(t, 1)
	block := func() string { return blockOf(x.item("rv", "review", "")) }
	start := func() (string, string) {
		h := x.exec("W1", block())
		x.report("W1", h, "DONE", "")
		return h, x.review("A1", h)
	}
	answer := func(a, q string) { x.report(a, q, "DONE", evidenceOf(x.ev("rv", "pass", "review"))) }
	x.scenario("答复缺证据且 Advisor 在册", func() {
		_, q := start()
		x.report("A1", q, "DONE", "")
		g := x.gap("review_no_valid_answer", "-")
		x.fixHas(g, "请 A1 对请求 "+q+" 补一份带 review 证据的答复，或发新审查请求带 replaces="+q)
		answer("A1", q)
		x.clean()
	})
	x.scenario("答复缺证据且 Advisor 停用", func() {
		h, q := start()
		x.report("A1", q, "DONE", "")
		x.drop("A1")
		g := x.gap("review_no_valid_answer", "-")
		x.fixHas(g, "先加入一位 Advisor；发新审查请求带 replaces="+q)
		if strings.Contains(g.Fix, "补一份") {
			t.Errorf("retired advisor asked: %s", g.Fix)
		}
		x.e.mustRun("add", "--team", x.id, "--role", "advisor", "--engine", "cc")
		x.e.mustRun("init", "--team", x.id)
		answer("A2", x.review("A2", h, "replaces="+q))
		x.clean()
	})
}

func TestFixOpenReviewRetired(t *testing.T) {
	x := newFixEnv(t, 1)
	x.e.mustRun("add", "--team", x.id, "--role", "advisor", "--engine", "cc")
	x.e.mustRun("init", "--team", x.id)
	h := x.exec("W1", blockOf(x.item("rv", "review", "")))
	x.report("W1", h, "DONE", "")
	q := x.review("A1", h)
	x.drop("A1")
	g := x.gap("request_open", "-")
	x.fixHas(g, "发新审查请求带 replaces="+q)
	if strings.Contains(g.Fix, "先加入") {
		t.Errorf("advisor still on roster: %s", g.Fix)
	}
	x.report("A2", x.review("A2", h, "replaces="+q), "DONE", evidenceOf(x.ev("rv", "pass", "review")))
	x.clean()
}

func TestFixTakeover(t *testing.T) {
	x := newFixEnv(t, 1)
	g1 := func() string { return x.item("g1", "local", "") }
	g2 := func() string { return x.item("g2", "local", "") }
	narrow := func(repo string) string {
		return fmt.Sprintf(`{"id":"g1","required":true,"via":"local","scope":{"repo":%q,"base":%q,"paths":["a.txt"]}}`, repo, x.base)
	}
	x.scenario("未结的早先交接也要替代", func() {
		h := x.exec("W1", blockOf(g1()))
		h2 := x.exec("W1", "无块\n")
		x.drop("W1")
		g := x.gap("handoff_without_block", "W1")
		x.fixHas(g, "replaces="+h+","+h2, "backfills="+h2)
		n := x.takeover("W2", g.Fix, blockOf(g1()))
		x.pass("W2", n, "g1")
		x.clean()
	})
	x.scenario("获准的缩小与删除须重写", func() {
		h := x.exec("W1", blockOf(g1(), g2()))
		h2 := x.exec("W1", blockOf(narrow(x.repo))+declOf(changeLine(h, "g1", ""), changeLine(h, "g2", "")))
		x.drop("W1")
		g := x.gap("no_valid_pass", "W1")
		x.fixHas(g, "replaces="+h+","+h2, "(handoff="+h+", id=g1)", "(handoff="+h+", id=g2)")
		n := x.takeover("W2", g.Fix, blockOf(narrow(x.repo)))
		x.report("W2", n, "DONE", evidenceOf(evLine(t, "g1", "pass", "local", gateSnapJSON(t, x.repo, x.base, []string{"a.txt"}), nil)))
		x.clean()
	})
	x.scenario("获准的 owner 项须重写", func() {
		owner := func() string { return blockOf(x.item("g", "review", `,"reviewer":"owner"`), g1()) }
		h := x.exec("W1", blockOf(x.item("g", "review", ""), g1()))
		h2 := x.exec("W1", owner()+declOf(changeLine(h, "g", "")))
		x.report("W1", h, "DONE", "")
		x.report("W1", h2, "DONE", "")
		x.drop("W1")
		g := x.gap("no_valid_pass", "W1")
		x.fixHas(g, "replaces="+h2, "(handoff="+h+", id=g)")
		n := x.takeover("W2", g.Fix, owner())
		x.pass("W2", n, "g1")
		q := x.review("A1", n)
		x.report("A1", q, "DONE", evidenceOf(x.ev("g", "pass", "review")))
		x.clean()
	})
	x.scenario("来源组已有新交接时不列重写声明", func() {
		h := x.exec("W2", blockOf(g1()))
		b := x.exec("W1", blockOf(narrow(x.repo))+declOf(changeLine(h, "g1", "")), "replaces="+h)
		x.exec("W2", blockOf(g2()))
		x.drop("W1")
		g := x.gap("no_valid_pass", "W1")
		x.fixHas(g, "replaces="+b)
		if strings.Contains(g.Fix, "handoff="+h) {
			t.Errorf("unbindable rewrite listed: %s", g.Fix)
		}
	})
	x.scenario("控制消息里的坏声明行也要替代", func() {
		h := x.exec("W1", blockOf(g1()))
		c := x.legacy("O1-050", "W1", declOf("{bad"), "handoff=h1", "reply=async", "resumes=x")
		x.drop("W1")
		g := x.gap("declaration_malformed", "-")
		x.fixHas(g, "replaces="+h+","+c)
		n := x.takeover("W2", g.Fix, blockOf(g1()))
		x.pass("W2", n, "g1")
		x.clean()
	})
	x.scenario("接手组也停用", func() {
		other := fmt.Sprintf(`{"id":"g1","required":true,"via":"local","scope":{"repo":%q,"base":%q,"paths":"*"}}`, x.repo2, x.base)
		x.exec("W2", blockOf(other))
		h := x.exec("W1", blockOf(g1()))
		b := x.exec("W2", blockOf(g1()), "replaces="+h)
		x.drop("W2")
		for _, g := range x.gaps() {
			if strings.HasPrefix(g.Fix, "先处理") {
				t.Errorf("hint waits on retired W2: %+v", g)
			}
		}
		x.drop("W1")
		g := x.gap("undeclared_change", "W1")
		x.fixHas(g, "W1,W2 已停用", h, b, "其中 g1 项：该项须为必需")
		n := x.takeover("W3", g.Fix, blockOf(g1()))
		x.pass("W3", n, "g1")
		// W2 自己那项与接手者仓库不同，另按它的提示补一条声明。
		m := regexp.MustCompile(`向 W3 发 change 声明（handoff=([^、]+)、id=g1、target=([^）]+)）`).FindStringSubmatch(x.gap("undeclared_change", "W2").Fix)
		if m == nil {
			t.Fatalf("no declaration hint")
		}
		x.must("O1", "W3", declOf(changeLine(m[1], "g1", m[2])))
		x.clean()
	})
	x.scenario("external 与 waiver 与未结", func() {
		waived := func() string { return x.item("w", "review", `,"waiver":"A","waiver_reason":"r"`) }
		m := func() string { return x.item("m", "manual", "") }
		h := x.exec("W1", blockOf(m(), waived()))
		x.report("W1", h, "BLOCKED", evidenceOf(x.ev("m", "pass", "manual")))
		x.drop("W1")
		for _, code := range []string{"external_unconfirmed", "waiver_unconfirmed", "request_open"} {
			x.fixHas(x.gap(code, "W1"), "W1 已停用", "replaces="+h)
		}
		n := x.takeover("W2", x.gap("request_open", "W1").Fix, blockOf(m(), waived()))
		r := x.report("W2", n, "DONE", evidenceOf(x.ev("m", "pass", "manual")))
		x.must("O1", "W2", declOf(x.declaration("external", n, "m", r), x.declaration("waiver", n, "w", "")))
		x.clean()
	})
	x.scenario("只缺 Advisor 证据的项保持原样", func() {
		h := x.exec("W1", blockOf(x.item("rv", "review", "")))
		h2 := x.exec("W2", blockOf(x.item("rv", "review", "")))
		x.report("W1", h, "DONE", "")
		x.report("W2", h2, "DONE", "")
		x.drop("W1")
		if g := x.gap("no_valid_pass", "W1"); g.Fix != "补派验证或审查，取得该项的有效通过证据" {
			t.Errorf("fix: %s", g.Fix)
		}
		q := x.review("A1", h)
		x.report("A1", q, "DONE", evidenceOf(x.ev("rv", "pass", "review")))
		if g := x.gap("merged_review_partial", "W1"); g.Fix != "补派审查，并在 reviews 中列全部相关执行 req" {
			t.Errorf("fix: %s", g.Fix)
		}
	})
}

func TestFixOtherCodes(t *testing.T) {
	x := newFixEnv(t, 1)
	g1 := func() string { return x.item("g1", "local", "") }
	const permanent = "历史记录已写坏，无法用新消息消除；由 Owner 核对并在任务记录中说明"
	exact := func(code, group, want string) {
		x.t.Helper()
		if g := x.gap(code, group); g.Fix != want {
			x.t.Errorf("%s fix: %s", code, g.Fix)
		}
	}
	x.scenario("no_index 在册", func() {
		h := x.exec("W1", "无块\n")
		g := x.gap("no_index", "-")
		x.fixHas(g, "向原 Worker 补发", "backfills="+h)
		n := x.exec("W1", blockOf(g1()), "backfills="+h)
		x.pass("W1", n, "g1")
		x.report("W1", h, "DONE", "")
		x.clean()
	})
	x.scenario("no_index 停用", func() {
		h := x.exec("W1", "无块\n")
		x.drop("W1")
		g := x.gap("no_index", "-")
		x.fixHas(g, "W1 已停用", "replaces="+h, "backfills="+h)
		n := x.takeover("W2", g.Fix, blockOf(g1()))
		x.pass("W2", n, "g1")
		x.clean()
	})
	x.scenario("body_unreadable", func() {
		h := x.exec("W1", blockOf(g1()))
		inst := strings.TrimPrefix(h, x.task+"/")
		if err := os.Remove(filepath.Join(mustLoad(t, x.id).TaskDir, x.task, inst+".md")); err != nil {
			t.Fatal(err)
		}
		exact("body_unreadable", "W1", "只能恢复原正文文件后重新核对；补发新交接不能消除")
		ledger := filepath.Join(mustLoad(t, x.id).TaskDir, x.task, ledgerName)
		fd, err := os.OpenFile(ledger, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		fd.WriteString("{bad\n")
		fd.Close()
		exact("record_errors", "-", "恢复丢失的正文后重新核对；写坏的历史行无法用新消息改正，由 Owner 核对并在任务记录中说明")
	})
	x.scenario("旧台账永久类", func() {
		x.legacy("O1-000", "W1", blockOf(g1(), "{bad"), "handoff=h", "reply=async")
		x.legacy("O1-001", "W2", blockOf("{bad"), "handoff=h", "reply=async")
		x.legacy("O1-002", "W1", blockOf(g1()), "handoff=h", "reply=async", "resumes=x")
		exact("index_incomplete", "W1", permanent)
		exact("empty_block", "W2", permanent)
		exact("control_block", "W1", permanent)
	})
	x.scenario("旧台账全空块停用接手", func() {
		x.legacy("O1-000", "W1", blockOf(), "handoff=h", "reply=async")
		x.legacy("O1-001", "W2", blockOf(x.item("o", "local", "")), "handoff=h", "reply=async")
		x.drop("W1")
		g := x.gap("empty_block", "W1")
		x.fixHas(g, "W1 已停用", "backfills=k")
		n := x.takeover("W2", g.Fix, blockOf(x.item("o", "local", "")))
		x.pass("W2", n, "o")
		x.clean()
	})
	x.scenario("声明行写坏", func() {
		h := x.exec("W1", blockOf(g1()))
		x.pass("W1", h, "g1")
		d := x.legacy("O1-050", "W1", declOf("{bad"))
		g := x.gap("declaration_malformed", "-")
		if g.Fix != "改正后重发该消息的全部声明，并带 replaces="+d {
			t.Errorf("fix: %s", g.Fix)
		}
		x.must("O1", "W1", "", "--set", "replaces="+d)
		x.clean()
		x.drop("W1")
		d = x.legacy("O1-060", "W1", declOf("{bad"))
		g = x.gap("declaration_malformed", "-")
		x.fixHas(g, "W1 已停用", "replaces="+h+","+d)
		n := x.takeover("W2", g.Fix, blockOf(g1()))
		x.pass("W2", n, "g1")
		x.clean()
	})
	x.scenario("声明行写坏且停用组没有执行交接", func() {
		h := x.exec("W1", blockOf(g1()))
		x.pass("W1", h, "g1")
		d := x.legacy("O1-050", "W2", declOf("{bad"))
		x.drop("W2")
		x.fixHas(x.gap("declaration_malformed", "-"), "原收件人已停用", "发给其他在册 Worker", "replaces="+d)
		x.must("O1", "W1", "", "--set", "replaces="+d)
		x.clean()
	})
	x.scenario("停用收件人的消息里还有有效声明", func() {
		g2 := x.item("g2", "local", "")
		h1 := x.exec("W1", blockOf(g1(), g2))
		x.pass("W1", h1, "g1", "g2")
		h2 := x.exec("W1", blockOf(g1()))
		x.pass("W1", h2, "g1")
		d := x.legacy("O1-070", "W1", declOf(changeLine(h1, "g2", h2), x.declaration("self_review", h2, "g1", ""), "{bad"))
		x.drop("W1")
		g := x.gap("declaration_malformed", "-")
		x.fixHas(g, "W1 已停用", d, "(handoff="+h1+", id=g2)", "self_review(id=g1)")
		n := x.takeover("W2", g.Fix, blockOf(g1()))
		x.pass("W2", n, "g1")
		x.clean()
	})
	x.scenario("交接内联声明写坏", func() {
		h := x.legacy("O1-000", "W1", blockOf(g1())+declOf("{bad"), "handoff=h", "reply=async")
		x.fixHas(x.gap("declaration_malformed", "-"), "给 W1 发带完整索引的新交接，带 replaces="+h, "一并重写")
		n := x.exec("W1", blockOf(g1()), "replaces="+h)
		x.pass("W1", n, "g1")
		x.clean()
	})
	x.scenario("交接内联声明写坏且停用", func() {
		h := x.legacy("O1-000", "W1", blockOf(g1())+declOf("{bad"), "handoff=h", "reply=async")
		x.drop("W1")
		g := x.gap("declaration_malformed", "-")
		x.fixHas(g, "W1 已停用", "replaces="+h, "一并重写")
		n := x.takeover("W2", g.Fix, blockOf(g1()))
		x.pass("W2", n, "g1")
		x.clean()
	})
	x.scenario("backfill_invalid 停用且目标无块", func() {
		old := x.exec("W2", "无块\n")
		x.legacy("O1-050", "W1", blockOf(g1()), "handoff=h", "reply=async", "backfills="+old)
		x.drop("W1")
		x.fixHas(x.gap("backfill_invalid", "W1"), "给 W2 发带块的新交接", "backfills="+old)
		x.exec("W2", blockOf(g1()), "backfills="+old)
		for _, g := range x.gaps() {
			if g.Code == "backfill_invalid" {
				t.Errorf("still: %+v", g)
			}
		}
	})
	x.scenario("backfill_invalid 停用且目标不存在", func() {
		x.legacy("O1-000", "W1", blockOf(g1()), "handoff=h", "reply=async", "backfills=k/O1-999")
		x.drop("W1")
		exact("backfill_invalid", "W1", permanent)
	})
	x.scenario("merged_review_scope 在册", func() {
		h1 := x.exec("W1", blockOf(x.item("a", "review", "")))
		h2 := x.exec("W2", blockOf(x.item("b", "review", "")))
		x.fixHas(x.gap("merged_review_scope", "-"), "给相关 Worker 各发新交接", "内联 change 声明")
		n1 := x.exec("W1", blockOf(x.item("s", "review", ""))+declOf(changeLine(h1, "a", "")))
		n2 := x.exec("W2", blockOf(x.item("s", "review", ""))+declOf(changeLine(h2, "b", "")))
		for w, reqs := range map[string][]string{"W1": {h1, n1}, "W2": {h2, n2}} {
			for _, r := range reqs {
				x.report(w, r, "DONE", "")
			}
		}
		q := x.review("A1", n1+","+n2)
		x.report("A1", q, "DONE", evidenceOf(x.ev("s", "pass", "review")))
		x.clean()
	})
	x.scenario("merged_review_scope 停用", func() {
		h1 := x.exec("W1", blockOf(x.item("a", "review", "")))
		x.exec("W2", blockOf(x.item("b", "review", "")))
		x.drop("W1")
		g := x.gap("merged_review_scope", "-")
		x.fixHas(g, "W1 已停用", "replaces="+h1, "给相关 Worker 各发新交接")
		x.takeover("W3", g.Fix, blockOf(x.item("b", "review", ""))+declOf(changeLine(h1, "a", "")))
		x.exec("W2", blockOf(x.item("b", "review", "")))
		for _, g := range x.gaps() {
			if g.Code == "merged_review_scope" {
				t.Errorf("still: %+v", g)
			}
		}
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
