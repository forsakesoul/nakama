package main

import (
	"slices"
	"strings"
	"testing"
)

type takeEnv struct {
	*gapEnv
	rows   []message
	bodies map[string]string
}

func newTakeEnv(t *testing.T) *takeEnv {
	return &takeEnv{gapEnv: newGapEnv(t), bodies: map[string]string{}}
}

// local 是一条必需的 local 项；paths 为 JSON 值。
func (e *takeEnv) local(id, paths string) string { return e.item(id, true, "local", paths, "") }

// hand 追加一条 Owner→Worker 交接；replaces 为空表示不带该字段。
func (e *takeEnv) hand(req, to, replaces string, body ...string) {
	m := handoffRow("t/"+req, to, "h-"+req)
	if replaces != "" {
		m.Fields["replaces"] = replaces
	}
	e.rows = append(e.rows, m)
	e.bodies[m.Req] = strings.Join(body, "")
}

func (e *takeEnv) declare(req, to, line string) {
	e.rows = append(e.rows, channelDecl("t/"+req, to))
	e.bodies["t/"+req] = declOf(line)
}

func (e *takeEnv) cancel(req, to, target string) {
	e.rows = append(e.rows, message{Req: "t/" + req, From: "O1", To: to, Title: "取消", Delivery: "SENT", File: req, Fields: map[string]string{"cancels": target}})
	e.bodies["t/"+req] = "取消\n"
}

func (e *takeEnv) gaps(ctx strictCtx) ([]acceptGap, []string) {
	e.t.Helper()
	acceptRowsFile(e.t, e.sub, e.rows...)
	for req, text := range e.bodies {
		acceptBody(e.t, e.sub, req, text)
	}
	return evalAccept(e.sub, "t", takeSnapshot, true).strictGaps(ctx)
}

// itemGaps 把带 id 的缺口写成 组/id/code，便于整组比较：多报与漏报都算失败。
func itemGaps(gaps []acceptGap) []string {
	var out []string
	for _, g := range gaps {
		if g.ID != "" {
			out = append(out, g.Group+"/"+g.ID+"/"+g.Code)
		}
	}
	slices.Sort(out)
	return out
}

func (e *takeEnv) want(ctx strictCtx, want ...string) []acceptGap {
	e.t.Helper()
	gaps, _ := e.gaps(ctx)
	slices.Sort(want)
	if got := itemGaps(gaps); !slices.Equal(got, want) {
		e.t.Errorf("item gaps\n got  %q\n want %q\n all %+v", got, want, gaps)
	}
	return gaps
}

func changeLine(handoff, id, target string) string {
	s := `{"kind":"change","handoff":"` + handoff + `","id":"` + id + `","reason":"r","auth":"user"`
	if target != "" {
		s += `,"target":"` + target + `"`
	}
	return s + "}"
}

func gapWith(t *testing.T, gaps []acceptGap, group, id, code string) acceptGap {
	t.Helper()
	for _, g := range gaps {
		if g.Group == group && g.ID == id && g.Code == code {
			return g
		}
	}
	t.Errorf("no gap %s/%s/%s in %+v", group, id, code, gaps)
	return acceptGap{}
}

const noPass, undeclared = "no_valid_pass", "undeclared_change"

func TestTakeover(t *testing.T) {
	cases := map[string]func(t *testing.T){
		"完整接手": func(t *testing.T) {
			e := newTakeEnv(t)
			e.hand("O1-001", "W1", "", blockOf(e.local("g1", `"*"`), e.local("g2", `"*"`)))
			e.hand("O1-002", "W2", "t/O1-001", blockOf(e.local("g1", `"*"`), e.local("g2", `"*"`)))
			e.want(strictCtx{}, "W2/g1/"+noPass, "W2/g2/"+noPass)
			_, infos := e.gaps(strictCtx{})
			if got := strings.Join(infos, "\n"); !strings.Contains(got, "W1 的 g1,g2 已随 W2 的交接 t/O1-002 移出") {
				t.Errorf("handover info missing: %q", got)
			}
		},
		"漏项": func(t *testing.T) {
			e := newTakeEnv(t)
			e.hand("O1-001", "W1", "", blockOf(e.local("g1", `"*"`), e.local("g2", `"*"`)))
			e.hand("O1-002", "W2", "t/O1-001", blockOf(e.local("g1", `"*"`)))
			gaps := e.want(strictCtx{}, "W1/g2/"+undeclared, "W1/g2/"+noPass, "W2/g1/"+noPass)
			g := gapWith(t, gaps, "W1", "g2", undeclared)
			if g.Req != "t/O1-002" || !strings.Contains(g.Fix, "向 W2 发 change 声明（handoff=t/O1-001、id=g2、target=t/O1-002）") {
				t.Errorf("req/fix: %+v", g)
			}
			e.declare("O1-003", "W2", changeLine("t/O1-001", "g2", "t/O1-002"))
			e.want(strictCtx{}, "W2/g1/"+noPass)
		},
		"改弱": func(t *testing.T) {
			e := newTakeEnv(t)
			e.hand("O1-001", "W1", "", blockOf(e.local("g1", `"*"`)))
			e.hand("O1-002", "W2", "t/O1-001", blockOf(e.local("g1", `["a.txt"]`)))
			e.want(strictCtx{}, "W1/g1/"+undeclared, "W1/g1/"+noPass, "W2/g1/"+noPass)
		},
		"声明发给原组无效并附原因": func(t *testing.T) {
			e := newTakeEnv(t)
			e.hand("O1-001", "W1", "", blockOf(e.local("g1", `"*"`)))
			e.hand("O1-002", "W2", "t/O1-001", blockOf(e.local("g1", `["a.txt"]`)))
			e.declare("O1-003", "W1", changeLine("t/O1-001", "g1", "t/O1-002"))
			gaps := e.want(strictCtx{}, "W1/g1/"+undeclared, "W1/g1/"+noPass, "W2/g1/"+noPass)
			if g := gapWith(t, gaps, "W1", "g1", undeclared); !strings.Contains(g.Detail, "声明 t/O1-003 未起作用") {
				t.Errorf("detail: %s", g.Detail)
			}
		},
		"换 repo 无声明": func(t *testing.T) {
			e := newTakeEnv(t)
			e.hand("O1-001", "W1", "", blockOf(e.local("g1", `"*"`)))
			e.hand("O1-002", "W2", "t/O1-001", blockOf(strings.Replace(e.local("g1", `"*"`), e.repo, "/tmp/other", 1)))
			e.want(strictCtx{}, "W1/g1/"+undeclared, "W1/g1/"+noPass, "W2/g1/"+noPass)
		},
		"换 repo 内联声明": func(t *testing.T) {
			e := newTakeEnv(t)
			e.hand("O1-001", "W1", "", blockOf(e.local("g1", `"*"`)))
			e.hand("O1-002", "W2", "t/O1-001", blockOf(strings.Replace(e.local("g1", `"*"`), e.repo, "/tmp/other", 1)),
				declOf(changeLine("t/O1-001", "g1", "")))
			e.want(strictCtx{}, "W2/g1/"+noPass)
		},
		"拆给两个 Worker": func(t *testing.T) {
			e := newTakeEnv(t)
			e.hand("O1-001", "W1", "", blockOf(e.local("g1", `"*"`), e.local("g2", `"*"`)))
			e.hand("O1-002", "W2", "t/O1-001", blockOf(e.local("g1", `"*"`)))
			e.hand("O1-003", "W3", "t/O1-001", blockOf(e.local("g2", `"*"`)))
			e.want(strictCtx{}, "W2/g1/"+noPass, "W3/g2/"+noPass)
		},
		"原组又接活后不再被接手": func(t *testing.T) {
			e := newTakeEnv(t)
			e.hand("O1-001", "W1", "", blockOf(e.local("g1", `"*"`), e.local("g2", `"*"`)))
			e.hand("O1-002", "W2", "t/O1-001", blockOf(e.local("g1", `"*"`)))
			e.hand("O1-003", "W1", "", blockOf(e.local("g2", `"*"`)))
			e.hand("O1-004", "W2", "t/O1-002", blockOf(e.local("g1", `"*"`), e.local("g2", `"*"`)))
			e.want(strictCtx{}, "W1/g2/"+noPass, "W2/g1/"+noPass, "W2/g2/"+noPass)
		},
		"接手后原组重新要求": func(t *testing.T) {
			e := newTakeEnv(t)
			e.hand("O1-001", "W1", "", blockOf(e.local("g1", `"*"`)))
			e.hand("O1-002", "W2", "t/O1-001", blockOf(e.local("g1", `"*"`)))
			e.hand("O1-003", "W1", "", blockOf(e.local("g1", `"*"`)))
			e.want(strictCtx{}, "W1/g1/"+noPass, "W2/g1/"+noPass)
		},
		"接手组自有同 id 要求": func(t *testing.T) {
			e := newTakeEnv(t)
			p1, p2 := e.local("g", `["a.txt"]`), e.local("g", `["b.txt"]`)
			e.hand("O1-001", "W1", "", blockOf(p1))
			e.hand("O1-002", "W2", "", blockOf(p2))
			e.hand("O1-003", "W2", "t/O1-001", blockOf(p1))
			e.hand("O1-004", "W2", "", blockOf(p2))
			// O1-003 为 W2 新增的范围在 O1-004 去掉，须另行声明。
			e.want(strictCtx{}, "W1/g/"+undeclared, "W1/g/"+noPass, "W2/g/"+undeclared, "W2/g/"+noPass)
		},
		"照抄被改弱的交接不算满足": func(t *testing.T) {
			e := newTakeEnv(t)
			e.hand("O1-001", "W1", "", blockOf(e.local("g", `"*"`)))
			e.hand("O1-002", "W1", "", blockOf(e.local("g", `["a.txt"]`)))
			e.hand("O1-003", "W2", "t/O1-002", blockOf(e.local("g", `["a.txt"]`)))
			gaps := e.want(strictCtx{}, "W1/g/"+undeclared, "W1/g/"+noPass, "W2/g/"+noPass)
			if g := gapWith(t, gaps, "W1", "g", undeclared); g.Req != "t/O1-002" {
				t.Errorf("first pending request must stay: %+v", g)
			}
		},
		"照抄原要求则补回并移走": func(t *testing.T) {
			e := newTakeEnv(t)
			e.hand("O1-001", "W1", "", blockOf(e.local("g", `"*"`)))
			e.hand("O1-002", "W1", "", blockOf(e.local("g", `["a.txt"]`)))
			e.hand("O1-003", "W2", "t/O1-002", blockOf(e.local("g", `"*"`)))
			e.want(strictCtx{}, "W2/g/"+noPass)
		},
		"N 未送达": func(t *testing.T) {
			e := newTakeEnv(t)
			e.hand("O1-001", "W1", "", blockOf(e.local("g", `"*"`)))
			e.hand("O1-002", "W2", "t/O1-001", blockOf(e.local("g", `"*"`)))
			e.rows[1].Delivery = "NOT_SENT"
			gaps := e.want(strictCtx{}, "W1/g/"+noPass)
			if g := gapWith(t, gaps, "W1", "g", noPass); !strings.Contains(g.Fix, "replaces=t/O1-001") {
				t.Errorf("fix: %s", g.Fix)
			}
		},
		"只取消": func(t *testing.T) {
			e := newTakeEnv(t)
			e.hand("O1-001", "W1", "", blockOf(e.local("g", `"*"`)))
			e.cancel("O1-002", "W1", "t/O1-001")
			gaps := e.want(strictCtx{}, "W1/g/"+noPass)
			if g := gapWith(t, gaps, "W1", "g", noPass); !strings.Contains(g.Fix, "replaces=t/O1-001") {
				t.Errorf("fix: %s", g.Fix)
			}
		},
		"N 取消后 replaces=Q": func(t *testing.T) {
			e := newTakeEnv(t)
			e.hand("O1-001", "W1", "", blockOf(e.local("g", `"*"`)))
			e.hand("O1-002", "W2", "t/O1-001", blockOf(e.local("g", `"*"`)))
			e.cancel("O1-003", "W2", "t/O1-002")
			e.hand("O1-004", "W3", "t/O1-001", blockOf(e.local("g", `"*"`)))
			e.want(strictCtx{}, "W2/g/"+noPass, "W3/g/"+noPass)
		},
		"N 取消后 replaces=N": func(t *testing.T) {
			e := newTakeEnv(t)
			e.hand("O1-001", "W1", "", blockOf(e.local("g", `"*"`)))
			e.hand("O1-002", "W2", "t/O1-001", blockOf(e.local("g", `"*"`)))
			e.cancel("O1-003", "W2", "t/O1-002")
			e.hand("O1-004", "W3", "t/O1-002", blockOf(e.local("g", `"*"`)))
			e.want(strictCtx{}, "W3/g/"+noPass)
		},
		"N 被 N2 取代后声明失效并补发": func(t *testing.T) {
			e := newTakeEnv(t)
			e.hand("O1-001", "W1", "", blockOf(e.local("g1", `"*"`), e.local("g2", `"*"`)))
			e.hand("O1-002", "W2", "t/O1-001", blockOf(e.local("g1", `"*"`)), declOf(changeLine("t/O1-001", "g2", "")))
			e.want(strictCtx{}, "W2/g1/"+noPass)
			e.hand("O1-003", "W2", "t/O1-002", blockOf(e.local("g1", `"*"`)))
			gaps := e.want(strictCtx{}, "W1/g2/"+undeclared, "W1/g2/"+noPass, "W2/g1/"+noPass)
			if g := gapWith(t, gaps, "W1", "g2", undeclared); !strings.Contains(g.Fix, "target=t/O1-003") {
				t.Errorf("fix must name the current index source: %s", g.Fix)
			}
			e.declare("O1-004", "W2", changeLine("t/O1-001", "g2", "t/O1-003"))
			e.want(strictCtx{}, "W2/g1/"+noPass)
		},
		"Q 不是最后一个": func(t *testing.T) {
			e := newTakeEnv(t)
			e.hand("O1-001", "W1", "", blockOf(e.local("g1", `"*"`)))
			e.hand("O1-002", "W1", "", blockOf(e.local("g1", `"*"`), e.local("g2", `"*"`)))
			e.hand("O1-003", "W2", "t/O1-001", blockOf(e.local("g1", `"*"`), e.local("g2", `"*"`)))
			e.want(strictCtx{}, "W1/g1/"+noPass, "W1/g2/"+noPass, "W2/g1/"+noPass, "W2/g2/"+noPass)
		},
		"已移出的 review 项不参与合并审查": func(t *testing.T) {
			e := newTakeEnv(t)
			e.hand("O1-001", "W1", "", blockOf(e.item("rev", true, "review", `["a.txt"]`, "")))
			e.hand("O1-002", "W2", "t/O1-001", blockOf(e.item("rev", true, "review", `"*"`, "")))
			for _, g := range e.want(strictCtx{}, "W2/rev/"+noPass) {
				if g.Code == "merged_review_scope" {
					t.Errorf("moved item still merged: %+v", g)
				}
			}
		},
		"声明不代替接受": func(t *testing.T) {
			e := takeoverBlocked(t)
			gaps := e.want(strictCtx{}, "W1/g/"+undeclared, "W1/g/"+noPass, "W2/g/"+undeclared, "W2/g/"+noPass)
			g := gapWith(t, gaps, "W1", "g", undeclared)
			if !strings.Contains(g.Detail, "声明已获准，但 W2 的 g 尚未被接受") || !strings.Contains(g.Fix, "先处理 W2 的 g 待决") || strings.Contains(g.Fix, "change 声明") {
				t.Errorf("blocked hint: %+v", g)
			}
			// 按提示处理 W2 自己的待决，原声明随即生效。
			if w2 := gapWith(t, gaps, "W2", "g", undeclared); !strings.Contains(w2.Fix, "handoff=t/O1-002、id=g、target=t/O1-003") {
				t.Errorf("taker hint: %+v", w2)
			}
			e.declare("O1-004", "W2", changeLine("t/O1-002", "g", "t/O1-003"))
			e.want(strictCtx{}, "W2/g/"+noPass)
		},
		"接手组恢复自有要求后仍报缺口": func(t *testing.T) {
			e := takeoverBlocked(t)
			e.hand("O1-004", "W2", "t/O1-003", blockOf(e.local("g", `["b.txt"]`)))
			gaps := e.want(strictCtx{}, "W1/g/"+undeclared, "W1/g/"+noPass, "W2/g/"+undeclared, "W2/g/"+noPass)
			if g := gapWith(t, gaps, "W2", "g", undeclared); !strings.Contains(g.Detail, "t/O1-003 新增的要求被去掉") {
				t.Errorf("detail: %+v", g)
			}
			e.declare("O1-005", "W2", changeLine("t/O1-002", "g", "t/O1-004"))
			gaps = e.want(strictCtx{}, "W1/g/"+undeclared, "W1/g/"+noPass, "W2/g/"+noPass)
			if g := gapWith(t, gaps, "W1", "g", undeclared); !strings.Contains(g.Fix, "向 W2 发 change 声明（handoff=t/O1-001、id=g、target=t/O1-004）") {
				t.Errorf("hint: %+v", g)
			}
			e.declare("O1-006", "W2", changeLine("t/O1-001", "g", "t/O1-004"))
			e.want(strictCtx{}, "W2/g/"+noPass)
		},
		"reviewer 改为 owner": func(t *testing.T) {
			e := newTakeEnv(t)
			adv := e.item("rev", true, "review", `"*"`, "")
			own := e.item("rev", true, "review", `"*"`, `,"reviewer":"owner"`)
			ctx := strictCtx{hadAdvisor: true}
			e.hand("O1-001", "W1", "", blockOf(adv))
			e.hand("O1-002", "W2", "t/O1-001", blockOf(own))
			e.want(ctx, "W1/rev/"+undeclared, "W1/rev/"+noPass, "W2/rev/reviewer_owner_unauthorized", "W2/rev/"+noPass)
			e.bodies["t/O1-002"] = blockOf(own) + declOf(changeLine("t/O1-001", "rev", ""))
			e.want(ctx, "W2/rev/"+noPass)
		},
	}
	for name, run := range cases {
		t.Run(name, run)
	}
}

// 接手的 review 项只要求覆盖接手方的执行请求，原组不再参与覆盖与合并审查。
func TestTakeoverReviewCoverage(t *testing.T) {
	e := newTakeEnv(t)
	rev := e.item("rev", true, "review", `"*"`, "")
	e.hand("O1-001", "W1", "", blockOf(rev))
	e.hand("O1-002", "W2", "t/O1-001", blockOf(rev))
	e.rows = append(e.rows, replyRow("t/W2-000", "W2", "t/O1-002", "h-O1-002"))
	e.bodies["t/W2-000"] = "完成\n"
	e.rows = append(e.rows, reviewReq("t/O1-003", "A1", "t/O1-002", ""), replyRow("t/A1-000", "A1", "t/O1-003", ""))
	e.bodies["t/O1-003"] = "审查\n"
	evBody(t, e.sub, "t/A1-000", evLine(t, "rev", "pass", "review", gateSnapJSON(t, e.repo, e.base, nil), nil))
	gaps, _ := e.gaps(strictCtx{hasAdvisor: true, hadAdvisor: true})
	if len(gaps) != 0 {
		t.Errorf("want satisfied, got %+v", gaps)
	}
}

// #201：索引与旧证据里的 ["*"] 都按 "*" 比较；从 ["*"] 改为混写算缩小范围。
func TestStarPathsNormalized(t *testing.T) {
	e := newTakeEnv(t)
	items, errs := parseIndexBlock(extractFenced(blockOf(e.local("g", `["*","*"]`)))[0], "f", map[string]bool{})
	if len(errs) != 0 || !items[0].All {
		t.Fatalf("index: %+v %v", items, errs)
	}
	old, why := decodeSnapshot([]byte(`{"repo":"r","base":"b","head":"h","paths":["*"],"patch_sha256":"p","untracked":[]}`))
	if why != "" || !pathsMatch(old.Paths, items[0]) {
		t.Errorf("evidence: %v %s", old.Paths, why)
	}
	mixed, _ := parseIndexBlock(extractFenced(blockOf(e.local("g", `["*","a"]`)))[0], "f", map[string]bool{})
	if !weakens(items[0], mixed[0]) {
		t.Error("star to mixed list must count as weakening")
	}
}

// takeoverBlocked：N 带着获准的声明接手 g，但 W2 自己的 g 因 N 缩窄而待决。
func takeoverBlocked(t *testing.T) *takeEnv {
	e := newTakeEnv(t)
	e.hand("O1-001", "W1", "", blockOf(e.local("g", `["a.txt","c.txt"]`)))
	e.hand("O1-002", "W2", "", blockOf(e.local("g", `["b.txt"]`)))
	e.hand("O1-003", "W2", "t/O1-001", blockOf(e.local("g", `["a.txt"]`)), declOf(changeLine("t/O1-001", "g", "")))
	return e
}

// review 项跨组接手时的覆盖要求与合并审查。
func TestTakeoverReviewScopes(t *testing.T) {
	ctx := strictCtx{hasAdvisor: true, hadAdvisor: true}
	// reviewed 追加一次 Advisor 审查及其通过证据。
	reviewed := func(e *takeEnv, req, reply, reviews string) {
		e.rows = append(e.rows, reviewReq("t/"+req, "A1", reviews, ""), replyRow("t/"+reply, "A1", "t/"+req, ""))
		e.bodies["t/"+req] = "审查\n"
		evBody(e.t, e.sub, "t/"+reply, evLine(e.t, "rev", "pass", "review", gateSnapJSON(e.t, e.repo, e.base, nil), nil))
	}
	done := func(e *takeEnv, req, from, responds, handoff string) {
		e.rows = append(e.rows, replyRow("t/"+req, from, "t/"+responds, "h-"+handoff))
		e.bodies["t/"+req] = "完成\n"
	}
	// W1 的 rev 由 W2 接手，W3 另有同一个 rev。
	three := func(t *testing.T) *takeEnv {
		e := newTakeEnv(t)
		rev := e.item("rev", true, "review", `"*"`, "")
		e.hand("O1-001", "W1", "", blockOf(rev))
		e.hand("O1-002", "W3", "", blockOf(rev))
		e.hand("O1-003", "W2", "t/O1-001", blockOf(rev))
		done(e, "W2-000", "W2", "O1-003", "O1-003")
		done(e, "W3-000", "W3", "O1-002", "O1-002")
		return e
	}
	t.Run("审查只写 N", func(t *testing.T) {
		e := three(t)
		reviewed(e, "O1-004", "A1-000", "t/O1-003")
		e.want(ctx, "W2/rev/merged_review_partial", "W3/rev/"+noPass)
	})
	t.Run("审查写旧的 Q", func(t *testing.T) {
		e := three(t)
		reviewed(e, "O1-004", "A1-000", "t/O1-001,t/O1-002")
		e.want(ctx, "W2/rev/"+noPass, "W3/rev/merged_review_partial")
	})
	t.Run("Q 的审查未答复", func(t *testing.T) {
		e := newTakeEnv(t)
		rev := e.item("rev", true, "review", `"*"`, "")
		e.hand("O1-001", "W1", "", blockOf(rev))
		e.rows = append(e.rows, reviewReq("t/O1-002", "A1", "t/O1-001", ""))
		e.bodies["t/O1-002"] = "审查\n"
		e.hand("O1-003", "W2", "t/O1-001", blockOf(rev))
		done(e, "W2-000", "W2", "O1-003", "O1-003")
		reviewed(e, "O1-004", "A1-000", "t/O1-003")
		if gaps, _ := e.gaps(ctx); len(gaps) != 0 {
			t.Errorf("want satisfied, got %+v", gaps)
		}
	})
	t.Run("缩小范围", func(t *testing.T) {
		e := newTakeEnv(t)
		e.hand("O1-001", "W1", "", blockOf(e.item("rev", true, "review", `["a.txt","b.txt"]`, "")))
		e.hand("O1-002", "W2", "t/O1-001", blockOf(e.item("rev", true, "review", `["a.txt"]`, "")))
		merged := func(gaps []acceptGap) bool {
			return slices.ContainsFunc(gaps, func(g acceptGap) bool { return g.Code == "merged_review_scope" })
		}
		if gaps := e.want(ctx, "W1/rev/"+undeclared, "W1/rev/"+noPass, "W2/rev/"+noPass); !merged(gaps) {
			t.Errorf("want merged_review_scope: %+v", gaps)
		}
		e.declare("O1-003", "W2", changeLine("t/O1-001", "rev", "t/O1-002"))
		if gaps := e.want(ctx, "W2/rev/"+noPass); merged(gaps) {
			t.Errorf("merged gap must clear: %+v", gaps)
		}
	})
}
