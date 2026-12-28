package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func strictEvidence(t *testing.T, id, result string, snap any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"id": id, "result": result, "check": "go test", "env": "local", "snapshot": snap})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func evidenceBlock(line string) string {
	return "```nakama-evidence\n" + line + "\n```\n"
}

func strictGapsOf(t *testing.T, sub string, snap snapFunc) []acceptGap {
	t.Helper()
	gaps, _ := evalAccept(sub, "t", snap, true).strictGaps(strictCtx{})
	return gaps
}

func TestStrictLocalPassSatisfied(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", blockOf(indexLine("gate", "local", repo, base)))
	snap, err := takeSnapshot(repo, base, nil)
	if err != nil {
		t.Fatal(err)
	}
	acceptBody(t, sub, "t/W1-000", evidenceBlock(strictEvidence(t, "gate", "pass", snap)))
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
	if gaps := strictGapsOf(t, sub, takeSnapshot); len(gaps) != 0 {
		t.Fatalf("want no strict gaps, got %+v", gaps)
	}
	var buf bytes.Buffer
	a := &app{stdout: &buf, stderr: &buf}
	if err := a.runAcceptStrict(sub, "t", takeSnapshot, strictCtx{}); err != nil {
		t.Fatalf("strict pass must exit 0, got %v\n%s", err, buf.String())
	}
	if !strings.Contains(buf.String(), "严格检查：满足") || strings.Contains(buf.String(), "ACCEPTED") {
		t.Fatalf("unexpected output:\n%s", buf.String())
	}
}

func TestStrictLaterPassDoesNotOverrideFailure(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", blockOf(indexLine("gate", "local", repo, base)))
	snap, err := takeSnapshot(repo, base, nil)
	if err != nil {
		t.Fatal(err)
	}
	acceptBody(t, sub, "t/W1-000", evidenceBlock(strictEvidence(t, "gate", "fail", snap)))
	acceptBody(t, sub, "t/W1-001", evidenceBlock(strictEvidence(t, "gate", "pass", snap)))
	acceptRowsFile(t, sub,
		handoffRow("t/O1-001", "W1", "h1"),
		replyRow("t/W1-000", "W1", "t/O1-001", "h1"),
		replyRow("t/W1-001", "W1", "t/O1-001", "h1"))
	wantGap(t, strictGapsOf(t, sub, takeSnapshot), "effective_failure", "")
}

func TestStrictStaleSnapshotLacksValidPass(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", blockOf(indexLine("gate", "local", repo, base)))
	snap, err := takeSnapshot(repo, base, nil)
	if err != nil {
		t.Fatal(err)
	}
	acceptBody(t, sub, "t/W1-000", evidenceBlock(strictEvidence(t, "gate", "pass", snap)))
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
	if err := os.WriteFile(filepath.Join(repo, "changed.txt"), []byte("after evidence\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantGap(t, strictGapsOf(t, sub, takeSnapshot), "no_valid_pass", "")
}

func TestStrictWaiverNeedsDeclaration(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	item := `{"id":"rev","required":true,"via":"review","waiver":"no-code","waiver_reason":"docs only","scope":{"repo":"` + repo + `","base":"` + base + `","paths":"*"}}`
	acceptBody(t, sub, "t/O1-001", blockOf(item))
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"))
	wantGap(t, strictGapsOf(t, sub, takeSnapshot), "waiver_unconfirmed", "")
}

func TestStrictOpenRequestIsGap(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", blockOf(indexLine("gate", "local", repo, base)))
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"))
	wantGap(t, strictGapsOf(t, sub, takeSnapshot), "request_open", "t/O1-001")
}

func TestStrictExitCodeFollowsGaps(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", blockOf(indexLine("gate", "local", repo, base)))
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"))
	var buf bytes.Buffer
	a := &app{stdout: &buf, stderr: &buf}
	if err := a.runAcceptStrict(sub, "t", takeSnapshot, strictCtx{}); err == nil {
		t.Fatalf("strict with open gaps must exit non-zero\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "严格检查：未满足") || strings.Contains(buf.String(), "ACCEPTED") {
		t.Fatalf("unexpected output:\n%s", buf.String())
	}
}

func TestStrictKeepsOrdinaryReportAndIsReadOnly(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", blockOf(indexLine("gate", "local", repo, base)))
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"))
	before := dirHashes(t, sub)
	ordinary := runAcceptOut(t, sub, takeSnapshot)
	var buf bytes.Buffer
	a := &app{stdout: &buf, stderr: &buf}
	_ = a.runAcceptStrict(sub, "t", takeSnapshot, strictCtx{})
	if !strings.HasPrefix(buf.String(), ordinary) {
		t.Fatalf("strict output must start with the ordinary report\n%s\n---\n%s", ordinary, buf.String())
	}
	if after := dirHashes(t, sub); fmt.Sprint(before) != fmt.Sprint(after) {
		t.Fatalf("accept --strict must not write the task directory")
	}
}

func dirHashes(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = fmt.Sprintf("%x", sha256.Sum256(b))
	}
	return out
}

// strictVerdict 同一台账先跑普通 accept（须退出 0、不含 ACCEPTED），再跑 --strict：
// 无 codes 时须满足（退出 0），有 codes 时须未满足（非零）且每个缺口代码都出现在严格段。
func strictVerdict(t *testing.T, sub string, ctx strictCtx, codes ...string) string {
	t.Helper()
	ord := runAcceptOut(t, sub, takeSnapshot)
	if strings.Contains(ord, "ACCEPTED") {
		t.Fatalf("must never print ACCEPTED:\n%s", ord)
	}
	var buf bytes.Buffer
	a := &app{stdout: &buf, stderr: &buf}
	err := a.runAcceptStrict(sub, "t", takeSnapshot, ctx)
	out := buf.String()
	if !strings.HasPrefix(out, ord) {
		t.Errorf("strict output must begin with the ordinary report:\n%s\n---\n%s", ord, out)
	}
	if len(codes) == 0 {
		if err != nil {
			t.Fatalf("want strict pass, got %v:\n%s", err, out)
		}
		return out
	}
	if err == nil {
		t.Fatalf("want strict gaps %v, got pass:\n%s", codes, out)
	}
	for _, c := range codes {
		if !strings.Contains(out, "["+c+"]") {
			t.Errorf("missing gap %s in:\n%s", c, out)
		}
	}
	return out
}

// workerDone 写入 Worker 的 DONE 回报正文并返回其台账行（使交接不再 WAITING）。
func workerDone(t *testing.T, sub, handoff string) message {
	t.Helper()
	acceptBody(t, sub, "t/W1-900", "完成\n")
	return replyRow("t/W1-900", "W1", handoff, "h1")
}

func reviewReq(req, to, reviews, replaces string) message {
	f := map[string]string{"reviews": reviews, "reply": "async"}
	if replaces != "" {
		f["replaces"] = replaces
	}
	return message{Req: req, From: "O1", To: to, Title: "审查", Delivery: "SENT", File: req, Fields: f}
}

func TestStrictTwoAdvisorsOnePassOneFail(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	indexBody(t, sub, "t/O1-001", scopeLine("rev", "review", true, repo, base, `"*"`))
	snap := gateSnapJSON(t, repo, base, nil)
	evBody(t, sub, "t/A1-000", evLine(t, "rev", "pass", "review", snap, nil))
	evBody(t, sub, "t/A2-000", evLine(t, "rev", "fail", "review", snap, nil))
	acceptBody(t, sub, "t/O1-002", "审查\n")
	acceptBody(t, sub, "t/O1-003", "审查\n")
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), workerDone(t, sub, "t/O1-001"),
		reviewReq("t/O1-002", "A1", "t/O1-001", ""), reviewReq("t/O1-003", "A2", "t/O1-001", ""),
		replyRow("t/A1-000", "A1", "t/O1-002", ""), replyRow("t/A2-000", "A2", "t/O1-003", ""))
	strictVerdict(t, sub, strictCtx{}, "effective_failure")
}

func TestStrictReplacedReviewThenRereviewPass(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	indexBody(t, sub, "t/O1-001", scopeLine("rev", "review", true, repo, base, `"*"`))
	snap := gateSnapJSON(t, repo, base, nil)
	evBody(t, sub, "t/A1-000", evLine(t, "rev", "fail", "review", snap, nil))
	evBody(t, sub, "t/A1-001", evLine(t, "rev", "pass", "review", gateSnapJSON(t, repo, base, nil), nil))
	acceptBody(t, sub, "t/O1-002", "审查\n")
	acceptBody(t, sub, "t/O1-004", "复审\n")
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), workerDone(t, sub, "t/O1-001"),
		reviewReq("t/O1-002", "A1", "t/O1-001", ""),
		replyRow("t/A1-000", "A1", "t/O1-002", ""),
		reviewReq("t/O1-004", "A1", "t/O1-001", "t/O1-002"),
		replyRow("t/A1-001", "A1", "t/O1-004", ""))
	strictVerdict(t, sub, strictCtx{})
}

func TestStrictFixedCodeThenNewPassSatisfies(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	indexBody(t, sub, "t/O1-001", indexLine("gate", "local", repo, base))
	evBody(t, sub, "t/W1-000", evLine(t, "gate", "fail", "local", gateSnapJSON(t, repo, base, nil), nil))
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("fixed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	evBody(t, sub, "t/W1-001", evLine(t, "gate", "pass", "local", gateSnapJSON(t, repo, base, nil), nil))
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), workerDone(t, sub, "t/O1-001"),
		replyRow("t/W1-000", "W1", "t/O1-001", "h1"), replyRow("t/W1-001", "W1", "t/O1-001", "h1"))
	strictVerdict(t, sub, strictCtx{})
}

func TestStrictRequestPausedOrBlockedIsOpen(t *testing.T) {
	for _, status := range []string{"CONTEXT_READY", "BLOCKED"} {
		t.Run(status, func(t *testing.T) {
			sub, repo, base := acceptFixture(t)
			indexBody(t, sub, "t/O1-001", indexLine("gate", "local", repo, base))
			acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"),
				message{Req: "t/W1-000", From: "W1", To: "O1", Title: "状态", Delivery: "SENT", File: "t/W1-000",
					Fields: map[string]string{"status": status, "responds_to": "t/O1-001", "handoff": "h1"}})
			strictVerdict(t, sub, strictCtx{}, "request_open")
		})
	}
}

func TestStrictReviewAnswerWithoutValidCandidate(t *testing.T) {
	cases := map[string]string{
		"empty body":        "",
		"unindexed id only": "```nakama-evidence\n" + `{"id":"other","result":"pass","check":"go test","env":"review"}` + "\n```\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			sub, repo, base := acceptFixture(t)
			indexBody(t, sub, "t/O1-001", scopeLine("rev", "review", true, repo, base, `"*"`))
			acceptBody(t, sub, "t/A1-000", body)
			acceptBody(t, sub, "t/O1-002", "审查\n")
			acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), workerDone(t, sub, "t/O1-001"),
				reviewReq("t/O1-002", "A1", "t/O1-001", ""), replyRow("t/A1-000", "A1", "t/O1-002", ""))
			strictVerdict(t, sub, strictCtx{}, "review_no_valid_answer", "no_valid_pass")
		})
	}
}

func TestStrictAdvisorBlockedIsFailure(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	indexBody(t, sub, "t/O1-001", scopeLine("rev", "review", true, repo, base, `"*"`))
	evBody(t, sub, "t/A1-000", evLine(t, "rev", "blocked", "review", gateSnapJSON(t, repo, base, nil), nil))
	acceptBody(t, sub, "t/O1-002", "审查\n")
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), workerDone(t, sub, "t/O1-001"),
		reviewReq("t/O1-002", "A1", "t/O1-001", ""), replyRow("t/A1-000", "A1", "t/O1-002", ""))
	strictVerdict(t, sub, strictCtx{}, "effective_failure")
}

// ownerRev 是 reviewer=owner 的必需 review 项（无 Advisor 编组的自审路径）。
func ownerRev(repo, base string) string {
	return `{"id":"rev","required":true,"via":"review","reviewer":"owner","scope":{"repo":"` + repo + `","base":"` + base + `","paths":"*"}}`
}

func TestStrictOwnerSelfReviewWithoutAdvisor(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	indexBody(t, sub, "t/O1-001", ownerRev(repo, base))
	snap := gateSnapJSON(t, repo, base, nil)
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), workerDone(t, sub, "t/O1-001"),
		channelDecl("t/O1-002", "W1"))
	acceptBody(t, sub, "t/O1-002", declOf(`{"kind":"self_review","handoff":"t/O1-001","id":"rev","result":"pass","reason":"自审","snapshot":`+string(snap)+`}`))
	out := strictVerdict(t, sub, strictCtx{})
	if !strings.Contains(out, "Owner 自审（非独立审查）") {
		t.Fatalf("missing self-review info line:\n%s", out)
	}
}

func TestStrictOwnerSelfReviewRejectedCases(t *testing.T) {
	cases := []struct {
		name  string
		from  string // 声明消息的发送方
		hand  string // 声明指向的交接
		drift bool   // 审后改代码，快照失配
		res   string
		codes []string
	}{
		{"worker-issued", "W1", "t/O1-001", false, "pass", []string{"no_valid_pass"}},
		{"points to missing handoff", "O1", "t/O1-000", false, "pass", []string{"no_valid_pass"}},
		{"snapshot mismatch", "O1", "t/O1-001", true, "pass", []string{"no_valid_pass"}},
		{"self-review fail", "O1", "t/O1-001", false, "fail", []string{"effective_failure"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sub, repo, base := acceptFixture(t)
			indexBody(t, sub, "t/O1-001", ownerRev(repo, base))
			snap := gateSnapJSON(t, repo, base, nil)
			acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), workerDone(t, sub, "t/O1-001"),
				message{Req: "t/O1-002", From: c.from, To: "W1", Title: "声明", Delivery: "SENT", File: "t/O1-002"})
			acceptBody(t, sub, "t/O1-002", declOf(`{"kind":"self_review","handoff":"`+c.hand+`","id":"rev","result":"`+c.res+`","reason":"自审","snapshot":`+string(snap)+`}`))
			if c.drift {
				if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("drift\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			strictVerdict(t, sub, strictCtx{}, c.codes...)
		})
	}
}

// 曾有 Advisor 的编组：无授权 → reviewer_owner_unauthorized；即使有 change 授权，owner 审查仍不独立 → owner_self_review_with_advisor。
func TestStrictOwnerWithAdvisorHistory(t *testing.T) {
	t.Run("no change declaration", func(t *testing.T) {
		sub, repo, base := acceptFixture(t)
		indexBody(t, sub, "t/O1-001", ownerRev(repo, base))
		acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"))
		strictVerdict(t, sub, strictCtx{hadAdvisor: true}, "reviewer_owner_unauthorized")
	})
	t.Run("authorized change still not independent", func(t *testing.T) {
		sub, repo, base := acceptFixture(t)
		acceptBody(t, sub, "t/O1-001", blockOf(ownerRev(repo, base))+declOf(`{"kind":"change","handoff":"t/O1-001","id":"rev","target":"t/O1-001","reason":"owner 审","auth":"owner"}`))
		acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"))
		out := strictVerdict(t, sub, strictCtx{hadAdvisor: true, hasAdvisor: true}, "owner_self_review_with_advisor")
		if strings.Contains(out, "[reviewer_owner_unauthorized]") {
			t.Fatalf("authorized change must not report unauthorized:\n%s", out)
		}
	})
}

func TestStrictWaiverValidAndAfterChange(t *testing.T) {
	waiverItem := func(repo, base string) string {
		return `{"id":"rev","required":true,"via":"review","waiver":"no-code","waiver_reason":"docs only","scope":{"repo":"` + repo + `","base":"` + base + `","paths":"*"}}`
	}
	t.Run("valid", func(t *testing.T) {
		sub, repo, base := acceptFixture(t)
		indexBody(t, sub, "t/O1-001", waiverItem(repo, base))
		acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), workerDone(t, sub, "t/O1-001"), channelDecl("t/O1-002", "W1"))
		acceptBody(t, sub, "t/O1-002", declOf(`{"kind":"waiver","handoff":"t/O1-001","id":"rev","result":"pass","reason":"no code","snapshot":`+string(gateSnapJSON(t, repo, base, nil))+`}`))
		strictVerdict(t, sub, strictCtx{})
	})
	t.Run("after change", func(t *testing.T) {
		sub, repo, base := acceptFixture(t)
		indexBody(t, sub, "t/O1-001", waiverItem(repo, base))
		acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), workerDone(t, sub, "t/O1-001"), channelDecl("t/O1-002", "W1"))
		acceptBody(t, sub, "t/O1-002", declOf(`{"kind":"waiver","handoff":"t/O1-001","id":"rev","result":"pass","reason":"no code","snapshot":`+string(gateSnapJSON(t, repo, base, nil))+`}`))
		if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("changed after waiver\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		strictVerdict(t, sub, strictCtx{}, "waiver_unconfirmed")
	})
}

// external：ci 项须有效 pass、绑定 external 确认；确认只覆盖被确认的候选。
func TestStrictExternalEvidence(t *testing.T) {
	ciItem := func(repo, base string) string {
		return indexLine("ci", "ci", repo, base)
	}
	setup := func(t *testing.T) (sub, repo, base string) {
		sub, repo, base = acceptFixture(t)
		indexBody(t, sub, "t/O1-001", ciItem(repo, base))
		evBody(t, sub, "t/W1-000", evidenceLineResult(t, "ci", "ci:gate", "pass", nil))
		return
	}
	extDecl := func(t *testing.T, sub, evidence, result string) {
		acceptBody(t, sub, "t/O1-002", declOf(`{"kind":"external","handoff":"t/O1-001","id":"ci","result":"`+result+`","evidence":"`+evidence+`","reason":"外部确认"}`))
	}
	t.Run("confirmed pass satisfied", func(t *testing.T) {
		sub, _, _ := setup(t)
		acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), workerDone(t, sub, "t/O1-001"),
			replyRow("t/W1-000", "W1", "t/O1-001", "h1"), channelDecl("t/O1-002", "W1"))
		extDecl(t, sub, "t/W1-000", "pass")
		strictVerdict(t, sub, strictCtx{})
	})
	t.Run("unconfirmed", func(t *testing.T) {
		sub, _, _ := setup(t)
		acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), workerDone(t, sub, "t/O1-001"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
		strictVerdict(t, sub, strictCtx{}, "external_unconfirmed")
	})
	t.Run("new evidence after confirmation", func(t *testing.T) {
		sub, _, _ := setup(t)
		evBody(t, sub, "t/W1-001", evidenceLineResult(t, "ci", "ci:gate", "pass", nil))
		acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), workerDone(t, sub, "t/O1-001"),
			replyRow("t/W1-000", "W1", "t/O1-001", "h1"), channelDecl("t/O1-002", "W1"),
			replyRow("t/W1-001", "W1", "t/O1-001", "h1"))
		extDecl(t, sub, "t/W1-000", "pass")
		strictVerdict(t, sub, strictCtx{}, "external_unconfirmed")
	})
	t.Run("artifact rewritten is stale", func(t *testing.T) {
		sub, repo, base := acceptFixture(t)
		indexBody(t, sub, "t/O1-001", ciItem(repo, base))
		art := filepath.Join(repo, "report.txt")
		if err := os.WriteFile(art, []byte("v1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		sum := fmt.Sprintf("%x", sha256.Sum256([]byte("v1\n")))
		evBody(t, sub, "t/W1-000", `{"id":"ci","result":"pass","check":"go test","env":"ci:gate","artifact":"report.txt","artifact_sha256":"`+sum+`"}`)
		acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), workerDone(t, sub, "t/O1-001"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"),
			channelDecl("t/O1-002", "W1"))
		extDecl(t, sub, "t/W1-000", "pass")
		if err := os.WriteFile(art, []byte("v2\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		strictVerdict(t, sub, strictCtx{}, "no_valid_pass")
	})
	t.Run("confirmed but same item fails", func(t *testing.T) {
		sub, _, _ := setup(t)
		evBody(t, sub, "t/W1-001", evidenceLineResult(t, "ci", "ci:gate", "fail", nil))
		acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), workerDone(t, sub, "t/O1-001"),
			replyRow("t/W1-000", "W1", "t/O1-001", "h1"), channelDecl("t/O1-002", "W1"),
			replyRow("t/W1-001", "W1", "t/O1-001", "h1"))
		extDecl(t, sub, "t/W1-000", "pass")
		strictVerdict(t, sub, strictCtx{}, "effective_failure")
	})
}

// 合并审查：W1、W2 同仓共享 review id；一条覆盖全部相关执行 req 的 pass 才计入两组。
func TestStrictMergedReviewScope(t *testing.T) {
	setup := func(t *testing.T) (sub, repo, base string) {
		sub, repo, base = acceptFixture(t)
		indexBody(t, sub, "t/O1-001", scopeLine("rev", "review", true, repo, base, `"*"`))
		indexBody(t, sub, "t/O1-002", scopeLine("rev", "review", true, repo, base, `"*"`))
		acceptBody(t, sub, "t/W2-900", "完成\n")
		return
	}
	t.Run("one review covers both groups", func(t *testing.T) {
		sub, repo, base := setup(t)
		evBody(t, sub, "t/A1-000", evLine(t, "rev", "pass", "review", gateSnapJSON(t, repo, base, nil), nil))
		acceptBody(t, sub, "t/O1-003", "审查\n")
		acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), handoffRow("t/O1-002", "W2", "h2"),
			workerDone(t, sub, "t/O1-001"), replyRow("t/W2-900", "W2", "t/O1-002", "h2"),
			reviewReq("t/O1-003", "A1", "t/O1-001,t/O1-002", ""), replyRow("t/A1-000", "A1", "t/O1-003", ""))
		strictVerdict(t, sub, strictCtx{})
	})
	t.Run("two reviews each cover one group", func(t *testing.T) {
		sub, repo, base := setup(t)
		evBody(t, sub, "t/A1-000", evLine(t, "rev", "pass", "review", gateSnapJSON(t, repo, base, nil), nil))
		evBody(t, sub, "t/A1-001", evLine(t, "rev", "pass", "review", gateSnapJSON(t, repo, base, nil), nil))
		acceptBody(t, sub, "t/O1-003", "审查\n")
		acceptBody(t, sub, "t/O1-004", "审查\n")
		acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), handoffRow("t/O1-002", "W2", "h2"),
			workerDone(t, sub, "t/O1-001"), replyRow("t/W2-900", "W2", "t/O1-002", "h2"),
			reviewReq("t/O1-003", "A1", "t/O1-001", ""), replyRow("t/A1-000", "A1", "t/O1-003", ""),
			reviewReq("t/O1-004", "A1", "t/O1-002", ""), replyRow("t/A1-001", "A1", "t/O1-004", ""))
		strictVerdict(t, sub, strictCtx{}, "merged_review_partial")
	})
}

// 未跟踪文件新增、删除或修改都使审查后的 pass stale。
func TestStrictUntrackedChangeMakesPassStale(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(t *testing.T, repo string)
	}{
		{"added", func(t *testing.T, repo string) {
			if err := os.WriteFile(filepath.Join(repo, "n.txt"), []byte("new\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"deleted", func(t *testing.T, repo string) {
			if err := os.Remove(filepath.Join(repo, "u.txt")); err != nil {
				t.Fatal(err)
			}
		}},
		{"modified", func(t *testing.T, repo string) {
			if err := os.WriteFile(filepath.Join(repo, "u.txt"), []byte("changed\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sub, repo, base := acceptFixture(t)
			if err := os.WriteFile(filepath.Join(repo, "u.txt"), []byte("untracked\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			indexBody(t, sub, "t/O1-001", indexLine("gate", "local", repo, base))
			evBody(t, sub, "t/W1-000", evLine(t, "gate", "pass", "local", gateSnapJSON(t, repo, base, nil), nil))
			acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
			c.mutate(t, repo)
			strictVerdict(t, sub, strictCtx{}, "no_valid_pass")
		})
	}
}

// 核对期间代码变化：快照函数第二次起返回不同指纹，严格判定须报 moved_during_check。
func TestStrictMovedDuringCheck(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	indexBody(t, sub, "t/O1-001", indexLine("gate", "local", repo, base))
	evBody(t, sub, "t/W1-000", evLine(t, "gate", "pass", "local", gateSnapJSON(t, repo, base, nil), nil))
	acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"))
	calls := 0
	moving := func(repo, base string, paths []string) (snapshot, error) {
		calls++
		s, err := takeSnapshot(repo, base, paths)
		if err == nil && calls > 1 {
			s.PatchSha += "x"
		}
		return s, err
	}
	var buf bytes.Buffer
	a := &app{stdout: &buf, stderr: &buf}
	if err := a.runAcceptStrict(sub, "t", moving, strictCtx{}); err == nil {
		t.Fatalf("moved check must not pass:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "[moved_during_check]") {
		t.Fatalf("missing moved_during_check:\n%s", buf.String())
	}
}

// 取消（cancels）与替代（replaces）后，旧交接的 pass 不放行；迟到回报（早于请求生效）不计入。
func TestStrictCancelReplaceAndLateReply(t *testing.T) {
	supersede := func(t *testing.T, field string) string {
		sub, repo, base := acceptFixture(t)
		indexBody(t, sub, "t/O1-001", indexLine("gate", "local", repo, base))
		indexBody(t, sub, "t/O1-002", indexLine("gate", "local", repo, base))
		evBody(t, sub, "t/W1-000", evLine(t, "gate", "pass", "local", gateSnapJSON(t, repo, base, nil), nil))
		acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"),
			message{Req: "t/O1-002", From: "O1", To: "W1", Title: "交接", Delivery: "SENT", File: "t/O1-002",
				Fields: map[string]string{"handoff": "h2", "reply": "async", field: "t/O1-001"}})
		return sub
	}
	for _, field := range []string{"cancels", "replaces"} {
		t.Run(field, func(t *testing.T) {
			sub := supersede(t, field)
			strictVerdict(t, sub, strictCtx{}, "no_valid_pass")
		})
	}
	t.Run("late reply", func(t *testing.T) {
		sub, repo, base := acceptFixture(t)
		indexBody(t, sub, "t/O1-001", indexLine("gate", "local", repo, base))
		evBody(t, sub, "t/W1-000", evLine(t, "gate", "pass", "local", gateSnapJSON(t, repo, base, nil), nil))
		acceptRowsFile(t, sub, replyRow("t/W1-000", "W1", "t/O1-001", "h1"), handoffRow("t/O1-001", "W1", "h1"),
			workerDone(t, sub, "t/O1-001"))
		strictVerdict(t, sub, strictCtx{}, "no_valid_pass")
	})
}

// 参数错误：未知参数或缺 --task 只给用法/诊断，不进入严格段。
func TestStrictArgumentErrors(t *testing.T) {
	var buf bytes.Buffer
	a := &app{stdout: &buf, stderr: &buf}
	if err := a.cmdAccept([]string{"--bogus"}); err == nil {
		t.Fatalf("unknown flag must fail")
	}
	if err := a.cmdAccept([]string{"--strict"}); err == nil {
		t.Fatalf("missing --task must fail")
	}
	if strings.Contains(buf.String(), "严格检查") {
		t.Fatalf("argument errors must not enter the strict section:\n%s", buf.String())
	}
}

// 审查归属：必需 review 项是否由该请求答复决定 review_no_valid_answer，与快照是否放行无关。
func TestStrictRequiredReviewAttribution(t *testing.T) {
	setup := func(t *testing.T) (sub, repo, base string) {
		sub, repo, base = acceptFixture(t)
		indexBody(t, sub, "t/O1-001", scopeLine("rev", "review", true, repo, base, `"*"`), scopeLine("opt", "review", false, repo, base, `"*"`))
		return
	}
	t.Run("A1 answers only the optional item", func(t *testing.T) {
		sub, repo, base := setup(t)
		evBody(t, sub, "t/A1-000", evLine(t, "opt", "pass", "review", gateSnapJSON(t, repo, base, nil), nil))
		evBody(t, sub, "t/A2-000", evLine(t, "rev", "pass", "review", gateSnapJSON(t, repo, base, nil), nil))
		acceptBody(t, sub, "t/O1-002", "审查\n")
		acceptBody(t, sub, "t/O1-003", "审查\n")
		acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), workerDone(t, sub, "t/O1-001"),
			reviewReq("t/O1-002", "A1", "t/O1-001", ""), replyRow("t/A1-000", "A1", "t/O1-002", ""),
			reviewReq("t/O1-003", "A2", "t/O1-001", ""), replyRow("t/A2-000", "A2", "t/O1-003", ""))
		out := strictVerdict(t, sub, strictCtx{}, "review_no_valid_answer")
		if !strings.Contains(out, "t/O1-002") {
			t.Fatalf("gap must name the optional-only request:\n%s", out)
		}
	})
	t.Run("stale A1 fail does not block fresh A2 pass", func(t *testing.T) {
		sub, repo, base := acceptFixture(t)
		indexBody(t, sub, "t/O1-001", scopeLine("rev", "review", true, repo, base, `"*"`))
		evBody(t, sub, "t/A1-000", evLine(t, "rev", "fail", "review", gateSnapJSON(t, repo, base, nil), nil))
		if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("fixed\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		evBody(t, sub, "t/A2-000", evLine(t, "rev", "pass", "review", gateSnapJSON(t, repo, base, nil), nil))
		acceptBody(t, sub, "t/O1-002", "审查\n")
		acceptBody(t, sub, "t/O1-003", "审查\n")
		acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), workerDone(t, sub, "t/O1-001"),
			reviewReq("t/O1-002", "A1", "t/O1-001", ""), replyRow("t/A1-000", "A1", "t/O1-002", ""),
			reviewReq("t/O1-003", "A2", "t/O1-001", ""), replyRow("t/A2-000", "A2", "t/O1-003", ""))
		strictVerdict(t, sub, strictCtx{})
	})
}

// ownerRevDeclared 写入 reviewer=owner 项与同交接的 change 声明（owner 审查获准）。
func ownerRevDeclared(t *testing.T, sub, repo, base string) {
	t.Helper()
	acceptBody(t, sub, "t/O1-001", blockOf(ownerRev(repo, base))+declOf(`{"kind":"change","handoff":"t/O1-001","id":"rev","target":"t/O1-001","reason":"owner 审","auth":"owner"}`))
}

// ownerSelfPass 写入 Owner 发给 W1 的 self_review pass 声明（快照当前匹配）。
func ownerSelfPass(t *testing.T, sub, repo, base string) message {
	t.Helper()
	acceptBody(t, sub, "t/O1-002", declOf(`{"kind":"self_review","handoff":"t/O1-001","id":"rev","result":"pass","reason":"自审","snapshot":`+string(gateSnapJSON(t, repo, base, nil))+`}`))
	return channelDecl("t/O1-002", "W1")
}

// Owner 自审的 Advisor 状态：在册 Advisor 存在时不能自审；已停用 Advisor 且获准时自审合法；Advisor 失败不被自审吞掉。
func TestStrictOwnerAdvisorState(t *testing.T) {
	t.Run("retired advisor, authorized, self pass satisfies", func(t *testing.T) {
		sub, repo, base := acceptFixture(t)
		ownerRevDeclared(t, sub, repo, base)
		acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), workerDone(t, sub, "t/O1-001"), ownerSelfPass(t, sub, repo, base))
		out := strictVerdict(t, sub, strictCtx{hadAdvisor: true, hasAdvisor: false})
		if !strings.Contains(out, "Owner 自审（非独立审查）") {
			t.Fatalf("missing self-review info line:\n%s", out)
		}
	})
	t.Run("retired advisor fail is not swallowed by self pass", func(t *testing.T) {
		sub, repo, base := acceptFixture(t)
		ownerRevDeclared(t, sub, repo, base)
		evBody(t, sub, "t/A1-000", evLine(t, "rev", "fail", "review", gateSnapJSON(t, repo, base, nil), nil))
		acceptBody(t, sub, "t/O1-003", "审查\n")
		acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), workerDone(t, sub, "t/O1-001"),
			reviewReq("t/O1-003", "A1", "t/O1-001", ""), replyRow("t/A1-000", "A1", "t/O1-003", ""),
			ownerSelfPass(t, sub, repo, base))
		strictVerdict(t, sub, strictCtx{hadAdvisor: true, hasAdvisor: false}, "effective_failure")
	})
	t.Run("in-roster advisor forbids owner self pass", func(t *testing.T) {
		sub, repo, base := acceptFixture(t)
		ownerRevDeclared(t, sub, repo, base)
		acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), workerDone(t, sub, "t/O1-001"), ownerSelfPass(t, sub, repo, base))
		strictVerdict(t, sub, strictCtx{hadAdvisor: true, hasAdvisor: true}, "owner_self_review_with_advisor")
	})
}

// 已被 cancels/invalidates 的审查请求（即使 WAITING）不残留 request_open；取消确认与复审 pass 满足。
func TestStrictDeadReviewRequestIsSkipped(t *testing.T) {
	for _, c := range []struct {
		name    string
		field   string
		confirm bool
	}{{"cancels with confirmation", "cancels", true}, {"invalidates", "invalidates", false}} {
		t.Run(c.name, func(t *testing.T) {
			sub, repo, base := acceptFixture(t)
			indexBody(t, sub, "t/O1-001", scopeLine("rev", "review", true, repo, base, `"*"`))
			acceptBody(t, sub, "t/O1-002", "审查\n")
			acceptBody(t, sub, "t/O1-003", "取消\n")
			acceptBody(t, sub, "t/O1-004", "复审\n")
			acceptBody(t, sub, "t/A1-000", "取消确认\n")
			evBody(t, sub, "t/A1-001", evLine(t, "rev", "pass", "review", gateSnapJSON(t, repo, base, nil), nil))
			rows := []message{handoffRow("t/O1-001", "W1", "h1"), workerDone(t, sub, "t/O1-001"),
				reviewReq("t/O1-002", "A1", "t/O1-001", ""),
				{Req: "t/O1-003", From: "O1", To: "A1", Title: "取消", Delivery: "SENT", File: "t/O1-003",
					Fields: map[string]string{c.field: "t/O1-002", "reply": "async"}}}
			if c.confirm {
				rows = append(rows, replyRow("t/A1-000", "A1", "t/O1-003", ""))
			}
			rows = append(rows, reviewReq("t/O1-004", "A1", "t/O1-001", ""), replyRow("t/A1-001", "A1", "t/O1-004", ""))
			acceptRowsFile(t, sub, rows...)
			strictVerdict(t, sub, strictCtx{})
		})
	}
}

// 台账不可读或只有坏行时，严格段不得输出通过断言。
func TestStrictUnreadableLedgerIsNotPass(t *testing.T) {
	cases := map[string]func(t *testing.T, sub string){
		"bad line only": func(t *testing.T, sub string) {
			if err := os.WriteFile(filepath.Join(sub, ledgerName), []byte("{bad json\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"ledger unreadable": func(t *testing.T, sub string) {
			if err := os.Mkdir(filepath.Join(sub, ledgerName), 0o700); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			sub, _, _ := acceptFixture(t)
			setup(t, sub)
			var buf bytes.Buffer
			a := &app{stdout: &buf, stderr: &buf}
			err := a.runAcceptStrict(sub, "t", takeSnapshot, strictCtx{})
			out := buf.String()
			if err == nil || !strings.Contains(out, "严格检查：未满足") {
				t.Fatalf("unreadable or bad ledger must not pass:\n%s", out)
			}
			if strings.Contains(out, "严格检查：满足") || strings.Contains(out, "无执行交接，严格检查通过") {
				t.Fatalf("must not print a pass assertion:\n%s", out)
			}
		})
	}
}

// 仅控制消息带索引（control_block）且无执行交接：只报未满足，不输出通过断言。
func TestStrictControlBlockOnlyIsNotPass(t *testing.T) {
	sub, repo, base := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", blockOf(indexLine("gate", "local", repo, base)))
	acceptRowsFile(t, sub, message{Req: "t/O1-001", From: "O1", To: "W1", Title: "控制", Delivery: "SENT", File: "t/O1-001",
		Fields: map[string]string{"handoff": "h1", "reply": "async", "execution_request": "t/O1-000"}})
	strictVerdict(t, sub, strictCtx{}, "control_block")
	var buf bytes.Buffer
	a := &app{stdout: &buf, stderr: &buf}
	_ = a.runAcceptStrict(sub, "t", takeSnapshot, strictCtx{})
	if strings.Contains(buf.String(), "无执行交接，严格检查通过") {
		t.Fatalf("control-only ledger must not print the pass line:\n%s", buf.String())
	}
}

// 仅坏声明（合法的 Owner→Worker 声明消息，正文 JSON 损坏）且无执行交接：只报未满足，不输出通过断言。
func TestStrictBadDeclarationOnlyIsNotPass(t *testing.T) {
	sub, _, _ := acceptFixture(t)
	acceptBody(t, sub, "t/O1-002", declOf("{bad json"))
	acceptRowsFile(t, sub, channelDecl("t/O1-002", "W1"))
	strictVerdict(t, sub, strictCtx{}, "declaration_malformed")
	var buf bytes.Buffer
	a := &app{stdout: &buf, stderr: &buf}
	_ = a.runAcceptStrict(sub, "t", takeSnapshot, strictCtx{})
	if strings.Contains(buf.String(), "无执行交接，严格检查通过") {
		t.Fatalf("bad-declaration-only ledger must not print the pass line:\n%s", buf.String())
	}
}

// #183：基线前进后 h2 替代 h1，按新基线重出证据；只差 change 声明时不通过，声明后通过。
func TestStrictRebasedHandoffReplacesOldBase(t *testing.T) {
	sub, repo, oldBase := acceptFixture(t)
	acceptBody(t, sub, "t/O1-001", blockOf(indexLine("gate", "local", repo, oldBase)))
	if err := os.WriteFile(filepath.Join(repo, "b.txt"), []byte("new base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	snapGit(t, repo, "commit", "-qam", "new base")
	newBase := strings.TrimSpace(snapGit(t, repo, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	acceptBody(t, sub, "t/O1-002", blockOf(indexLine("gate", "local", repo, newBase)))
	acceptBody(t, sub, "t/W1-000", "基线已变\n")
	acceptBody(t, sub, "t/W1-001", evidenceBlock(strictEvidence(t, "gate", "pass", gateSnapJSON(t, repo, newBase, nil))))
	blocked := replyRow("t/W1-000", "W1", "t/O1-001", "h1")
	blocked.Fields["status"] = "BLOCKED"
	h2 := handoffRow("t/O1-002", "W1", "h2")
	h2.Fields["replaces"] = "t/O1-001"
	rows := []message{handoffRow("t/O1-001", "W1", "h1"), blocked, h2, replyRow("t/W1-001", "W1", "t/O1-002", "h2")}
	acceptRowsFile(t, sub, rows...)
	if out := strictVerdict(t, sub, strictCtx{}, "undeclared_change"); !strings.Contains(out, "未满足（1 项）") {
		t.Errorf("want undeclared_change as the only gap:\n%s", out)
	}

	acceptBody(t, sub, "t/O1-003", changeDecl("t/O1-001", "t/O1-002"))
	acceptRowsFile(t, sub, append(rows, channelDecl("t/O1-003", "W1"))...)
	strictVerdict(t, sub, strictCtx{})
}

// ---- snapshot_gaps_only（ACC-37）----

type gapsOnlyCase struct {
	sub, repo, base string
}

func newGapsOnlyCase(t *testing.T) gapsOnlyCase {
	t.Helper()
	sub, repo, base := acceptFixture(t)
	repo, err := filepath.EvalSymlinks(repo) // 目录读不到时只能按字面比对路径。
	if err != nil {
		t.Fatal(err)
	}
	return gapsOnlyCase{sub, repo, base}
}

// handoff 写单 Worker 的交接索引与一条回报；evidence 依次写进 W1-000、W1-001…。
func (c gapsOnlyCase) handoff(t *testing.T, index []string, evidence ...string) {
	t.Helper()
	indexBody(t, c.sub, "t/O1-001", index...)
	rows := []message{handoffRow("t/O1-001", "W1", "h1"), workerDone(t, c.sub, "t/O1-001")}
	for i, line := range evidence {
		req := fmt.Sprintf("t/W1-%03d", i)
		evBody(t, c.sub, req, line)
		rows = append(rows, replyRow(req, "W1", "t/O1-001", "h1"))
	}
	acceptRowsFile(t, c.sub, rows...)
}

func (c gapsOnlyCase) local(id string) string { return indexLine(id, "local", c.repo, c.base) }

func (c gapsOnlyCase) ev(t *testing.T, id, result string, extra map[string]any) string {
	t.Helper()
	return evLine(t, id, result, "local", gateSnapJSON(t, c.repo, c.base, nil), extra)
}

func (c gapsOnlyCase) touch(t *testing.T, name string) { writeRepoFile(t, c.repo, name, name+"\n") }

func (c gapsOnlyCase) remove(t *testing.T) {
	t.Helper()
	if err := os.RemoveAll(c.repo); err != nil {
		t.Fatal(err)
	}
}

// secondRead 让每个 paths 键的第二次读取走 f。
func secondRead(f func(key string, s snapshot) (snapshot, error)) snapFunc {
	seen := map[string]int{}
	return func(repo, base string, paths []string) (snapshot, error) {
		key := strings.Join(paths, ",")
		seen[key]++
		s, err := takeSnapshot(repo, base, paths)
		if err == nil && seen[key] > 1 {
			return f(key, s)
		}
		return s, err
	}
}

// failFirstRead 只让每个 paths 键的首次读取失败。
func failFirstRead() snapFunc {
	seen := map[string]bool{}
	return func(repo, base string, paths []string) (snapshot, error) {
		if key := strings.Join(paths, ","); !seen[key] {
			seen[key] = true
			return snapshot{}, fmt.Errorf("模拟读取失败")
		}
		return takeSnapshot(repo, base, paths)
	}
}

func failRead(string, snapshot) (snapshot, error) {
	return snapshot{}, fmt.Errorf("模拟读取失败")
}

func drift(_ string, s snapshot) (snapshot, error) { s.PatchSha += "x"; return s, nil }

// waived 写一个通过的 local 项和一个带 waiver 声明的审查项；result 非空时 Advisor 另给该结论。写完后代码再变。
func (c gapsOnlyCase) waived(t *testing.T, result string) {
	t.Helper()
	item := `{"id":"rev","required":true,"via":"review","waiver":"no-code","waiver_reason":"docs only","scope":{"repo":"` + c.repo + `","base":"` + c.base + `","paths":"*"}}`
	indexBody(t, c.sub, "t/O1-001", c.local("g"), item)
	evBody(t, c.sub, "t/W1-000", c.ev(t, "g", "pass", nil))
	c.touch(t, "later.txt")
	acceptBody(t, c.sub, "t/O1-002", declOf(`{"kind":"waiver","handoff":"t/O1-001","id":"rev","result":"pass","reason":"no code","snapshot":`+string(gateSnapJSON(t, c.repo, c.base, nil))+`}`))
	rows := []message{handoffRow("t/O1-001", "W1", "h1"), workerDone(t, c.sub, "t/O1-001"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"), channelDecl("t/O1-002", "W1")}
	if result != "" {
		acceptBody(t, c.sub, "t/O1-003", "审查\n")
		evBody(t, c.sub, "t/A1-000", evLine(t, "rev", result, "review", gateSnapJSON(t, c.repo, c.base, nil), nil))
		rows = append(rows, reviewReq("t/O1-003", "A1", "t/O1-001", ""), replyRow("t/A1-000", "A1", "t/O1-003", ""))
	}
	acceptRowsFile(t, c.sub, rows...)
}

// selfReviewed 写一个通过的全树 local 项和一个 Advisor 已通过的审查项，另发 self_review 声明（replaced 时再用 pass 声明替代它），之后代码变化。
// owner 为真时审查项是 reviewer=owner 且只看 a.txt，代码变化后它仍匹配、没有缺口；否则它随之过期。
func (c gapsOnlyCase) selfReviewed(t *testing.T, owner bool, result string, replaced bool) {
	t.Helper()
	c.touch(t, "a.txt")
	item, paths := scopeLine("rev", "review", true, c.repo, c.base, `"*"`), []string(nil)
	if owner {
		item = `{"id":"rev","required":true,"via":"review","reviewer":"owner","scope":{"repo":"` + c.repo + `","base":"` + c.base + `","paths":["a.txt"]},"ref":"x"}`
		paths = []string{"a.txt"}
	}
	indexBody(t, c.sub, "t/O1-001", c.local("g"), item)
	evBody(t, c.sub, "t/W1-000", c.ev(t, "g", "pass", nil))
	acceptBody(t, c.sub, "t/O1-003", "审查\n")
	evBody(t, c.sub, "t/A1-000", evLine(t, "rev", "pass", "review", gateSnapJSON(t, c.repo, c.base, paths), nil))
	decl := func(req, result string) {
		acceptBody(t, c.sub, req, declOf(`{"kind":"self_review","handoff":"t/O1-001","id":"rev","result":"`+result+`","reason":"自审","snapshot":`+string(gateSnapJSON(t, c.repo, c.base, paths))+`}`))
	}
	decl("t/O1-002", result)
	rows := []message{handoffRow("t/O1-001", "W1", "h1"), workerDone(t, c.sub, "t/O1-001"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"),
		reviewReq("t/O1-003", "A1", "t/O1-001", ""), replyRow("t/A1-000", "A1", "t/O1-003", ""), channelDecl("t/O1-002", "W1")}
	if replaced {
		decl("t/O1-004", "pass")
		again := channelDecl("t/O1-004", "W1")
		again.Fields = map[string]string{"replaces": "t/O1-002"}
		rows = append(rows, again)
	}
	acceptRowsFile(t, c.sub, rows...)
	c.touch(t, "later.txt")
}

// failThenPass 写一条带产物的旧 fail（相对路径按仓库解析）和一条针对更新代码的 pass，之后代码再变。
func (c gapsOnlyCase) failThenPass(t *testing.T, artifact string) {
	t.Helper()
	p := artifact
	if !filepath.IsAbs(p) {
		p = filepath.Join(c.repo, p)
	}
	if err := os.WriteFile(p, []byte("log\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fail := c.ev(t, "g", "fail", map[string]any{"artifact": artifact, "artifact_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte("log\n")))})
	c.touch(t, "later.txt")
	c.handoff(t, []string{c.local("g")}, fail, c.ev(t, "g", "pass", nil))
	c.touch(t, "latest.txt")
}

// external 写一个通过的 local 项和一个已确认通过的 ci 项；earlier 非空时是 ci 项更早的一条证据。
func (c gapsOnlyCase) external(t *testing.T, earlier string) {
	t.Helper()
	indexBody(t, c.sub, "t/O1-001", c.local("g"), indexLine("ci", "ci", c.repo, c.base))
	lines := []string{c.ev(t, "g", "pass", nil)}
	if earlier != "" {
		lines = append(lines, earlier)
	}
	evBody(t, c.sub, "t/W1-000", lines...)
	evBody(t, c.sub, "t/W1-001", evidenceLineResult(t, "ci", "ci:gate", "pass", nil))
	acceptBody(t, c.sub, "t/O1-002", declOf(`{"kind":"external","handoff":"t/O1-001","id":"ci","result":"pass","evidence":"t/W1-001","reason":"外部确认"}`))
	acceptRowsFile(t, c.sub, handoffRow("t/O1-001", "W1", "h1"), workerDone(t, c.sub, "t/O1-001"),
		replyRow("t/W1-000", "W1", "t/O1-001", "h1"), replyRow("t/W1-001", "W1", "t/O1-001", "h1"), channelDecl("t/O1-002", "W1"))
}

// otherHex 返回与 s 不同的等长十六进制串。
func otherHex(s string) string {
	if s[0] == '0' {
		return "1" + s[1:]
	}
	return "0" + s[1:]
}

func TestSnapshotGapsOnly(t *testing.T) {
	cases := []struct {
		name string
		want bool
		run  func(t *testing.T, c gapsOnlyCase) snapFunc
	}{
		{"无缺口", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.handoff(t, []string{c.local("g")}, c.ev(t, "g", "pass", nil))
			return takeSnapshot
		}},
		{"代码已变", true, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.handoff(t, []string{c.local("g")}, c.ev(t, "g", "pass", nil))
			c.touch(t, "later.txt")
			return takeSnapshot
		}},
		{"目录删除", true, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.handoff(t, []string{c.local("g")}, c.ev(t, "g", "pass", nil))
			c.remove(t)
			return takeSnapshot
		}},
		{"纯次轮读取失败", true, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.handoff(t, []string{c.local("g")}, c.ev(t, "g", "pass", nil))
			return secondRead(failRead)
		}},
		{"核对中身份变化", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.handoff(t, []string{c.local("g")}, c.ev(t, "g", "pass", nil))
			return secondRead(drift)
		}},
		{"读取失败与身份变化混合", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.touch(t, "a.txt")
			c.handoff(t, []string{c.local("g"), scopeLine("h", "local", true, c.repo, c.base, `["a.txt"]`)},
				c.ev(t, "g", "pass", nil),
				evLine(t, "h", "pass", "local", gateSnapJSON(t, c.repo, c.base, []string{"a.txt"}), nil))
			return secondRead(func(key string, s snapshot) (snapshot, error) {
				if key == "" {
					return failRead(key, s)
				}
				return drift(key, s)
			})
		}},
		{"另有无法核对的记录", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.handoff(t, []string{c.local("g")}, c.ev(t, "g", "pass", nil))
			// 再登记一条没有正文文件的回报。
			acceptRowsFile(t, c.sub, handoffRow("t/O1-001", "W1", "h1"), workerDone(t, c.sub, "t/O1-001"),
				replyRow("t/W1-000", "W1", "t/O1-001", "h1"), replyRow("t/W1-009", "W1", "t/O1-001", "h1"))
			c.touch(t, "later.txt")
			return takeSnapshot
		}},
		{"只有可选项读取失败", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.handoff(t, []string{scopeLine("g", "local", false, c.repo, c.base, `"*"`)}, c.ev(t, "g", "pass", nil))
			return secondRead(failRead)
		}},
		{"目录删除且证据仓库路径不同", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			var other map[string]any
			json.Unmarshal(gateSnapJSON(t, c.repo, c.base, nil), &other)
			other["repo"] = c.repo + "-other"
			c.handoff(t, []string{c.local("g")}, evLine(t, "g", "pass", "local", other, nil))
			c.remove(t)
			return takeSnapshot
		}},
		{"目录删除且证据 base 不同", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			var other map[string]any
			json.Unmarshal(gateSnapJSON(t, c.repo, c.base, nil), &other)
			other["base"] = strings.Repeat("0", 40)
			c.handoff(t, []string{c.local("g")}, evLine(t, "g", "pass", "local", other, nil))
			c.remove(t)
			return takeSnapshot
		}},
		{"目录删除且两侧 base 都是名字", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			var other map[string]any
			json.Unmarshal(gateSnapJSON(t, c.repo, c.base, nil), &other)
			other["base"] = "release-branch"
			c.handoff(t, []string{indexLine("g", "local", c.repo, "release-branch")}, evLine(t, "g", "pass", "local", other, nil))
			c.remove(t)
			return takeSnapshot
		}},
		{"首轮匹配的 fail 与 pass 快照不同", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			pass := c.ev(t, "g", "pass", nil)
			c.touch(t, "later.txt")
			c.handoff(t, []string{c.local("g")}, c.ev(t, "g", "fail", nil), pass)
			return secondRead(failRead)
		}},
		{"同快照不同 head 的 fail", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			var other map[string]any
			json.Unmarshal(gateSnapJSON(t, c.repo, c.base, nil), &other)
			other["head"] = strings.Repeat("0", 40)
			c.handoff(t, []string{c.local("g")}, evLine(t, "g", "fail", "local", other, nil), c.ev(t, "g", "pass", nil))
			c.touch(t, "later.txt")
			return takeSnapshot
		}},
		{"无快照的 fail 无法比对", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.handoff(t, []string{c.local("g")}, evidenceLineResult(t, "g", "local", "fail", nil), c.ev(t, "g", "pass", nil))
			c.touch(t, "later.txt")
			return takeSnapshot
		}},
		{"无缺口项的最新结果非 pass", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.touch(t, "a.txt")
			// g 的旧 pass 仍匹配 a.txt 范围之外的当前代码，之后的 fail 来自另一份代码；h 只是代码已变。
			g := scopeLine("g", "local", true, c.repo, c.base, `["a.txt"]`)
			snapG := func(result string) string {
				return evLine(t, "g", result, "local", gateSnapJSON(t, c.repo, c.base, []string{"a.txt"}), nil)
			}
			old := snapG("pass")
			writeRepoFile(t, c.repo, "a.txt", "other\n")
			fail := snapG("fail")
			writeRepoFile(t, c.repo, "a.txt", "a.txt\n")
			c.handoff(t, []string{g, c.local("h")}, old, fail, c.ev(t, "h", "pass", nil))
			c.touch(t, "later.txt")
			return takeSnapshot
		}},
		{"完全缺证据", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.handoff(t, []string{c.local("g")})
			return takeSnapshot
		}},
		{"一项代码已变、另一项缺证据", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.handoff(t, []string{c.local("g"), c.local("h")}, c.ev(t, "g", "pass", nil))
			c.touch(t, "later.txt")
			return takeSnapshot
		}},
		{"check 为空", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.handoff(t, []string{c.local("g")}, c.ev(t, "g", "pass", map[string]any{"check": " "}))
			c.touch(t, "later.txt")
			return takeSnapshot
		}},
		{"paths 不符", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.touch(t, "a.txt")
			c.handoff(t, []string{scopeLine("g", "local", true, c.repo, c.base, `["a.txt"]`)}, c.ev(t, "g", "pass", nil))
			c.remove(t)
			return takeSnapshot
		}},
		{"base 不是完整 SHA", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.handoff(t, []string{indexLine("g", "local", c.repo, "HEAD")}, c.ev(t, "g", "pass", nil))
			c.remove(t)
			return takeSnapshot
		}},
		{"只丢了证据仓库", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			var lost map[string]any
			json.Unmarshal(gateSnapJSON(t, c.repo, c.base, nil), &lost)
			lost["repo"] = c.repo + "-gone"
			c.handoff(t, []string{c.local("g")}, evLine(t, "g", "pass", "local", lost, nil))
			return takeSnapshot
		}},
		{"另有 external 缺口", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.handoff(t, []string{c.local("g"), indexLine("ci", "ci", c.repo, c.base)},
				c.ev(t, "g", "pass", nil), evidenceLineResult(t, "ci", "ci:gate", "pass", nil))
			c.touch(t, "later.txt")
			return takeSnapshot
		}},
		{"目录删除且 scope 写短 SHA", true, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.handoff(t, []string{indexLine("g", "local", c.repo, c.base[:7])}, c.ev(t, "g", "pass", nil))
			c.remove(t)
			return takeSnapshot
		}},
		{"目录删除且短 SHA 不符", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.handoff(t, []string{indexLine("g", "local", c.repo, otherHex(c.base[:7]))}, c.ev(t, "g", "pass", nil))
			c.remove(t)
			return takeSnapshot
		}},
		{"目录删除且 base 是分支名", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.handoff(t, []string{indexLine("g", "local", c.repo, "feature-branch")}, c.ev(t, "g", "pass", nil))
			c.remove(t)
			return takeSnapshot
		}},
		{"目录删除且短 SHA 少于 7 位", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.handoff(t, []string{indexLine("g", "local", c.repo, c.base[:6])}, c.ev(t, "g", "pass", nil))
			c.remove(t)
			return takeSnapshot
		}},
		{"owner 项旧 pass 之后又有 fail", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			indexBody(t, c.sub, "t/O1-001", c.local("g"), ownerRev(c.repo, c.base))
			evBody(t, c.sub, "t/W1-000", c.ev(t, "g", "pass", nil))
			c.touch(t, "later.txt")
			rows := []message{handoffRow("t/O1-001", "W1", "h1"), workerDone(t, c.sub, "t/O1-001"), replyRow("t/W1-000", "W1", "t/O1-001", "h1")}
			for i, result := range []string{"pass", "fail"} {
				if result == "fail" {
					c.touch(t, "tmp.txt")
				}
				q, r := fmt.Sprintf("t/O1-00%d", i+3), fmt.Sprintf("t/A1-00%d", i)
				acceptBody(t, c.sub, q, "审查\n")
				evBody(t, c.sub, r, evLine(t, "rev", result, "review", gateSnapJSON(t, c.repo, c.base, nil), nil))
				rows = append(rows, reviewReq(q, "A1", "t/O1-001", ""), replyRow(r, "A1", q, ""))
			}
			if err := os.Remove(filepath.Join(c.repo, "tmp.txt")); err != nil {
				t.Fatal(err)
			}
			acceptRowsFile(t, c.sub, rows...)
			return takeSnapshot
		}},
		{"waiver 项有同快照 fail", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.waived(t, "fail")
			return takeSnapshot
		}},
		{"waiver 项只有声明没有候选", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.waived(t, "")
			return takeSnapshot
		}},
		{"external 带快照 fail 后无快照 pass 且次轮读取失败", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.external(t, evLine(t, "ci", "fail", "ci:gate", gateSnapJSON(t, c.repo, c.base, nil), nil))
			return secondRead(failRead)
		}},
		{"external 过期 fail 后的 pass 没有快照", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			fail := evLine(t, "ci", "fail", "ci:gate", gateSnapJSON(t, c.repo, c.base, nil), nil)
			c.touch(t, "before.txt")
			c.external(t, fail)
			c.touch(t, "later.txt")
			return takeSnapshot
		}},
		{"已确认的 external pass 与过期 local 并存", true, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.external(t, "")
			c.touch(t, "later.txt")
			return takeSnapshot
		}},
		{"同快照 fail 用仓库符号链接", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			var other map[string]any
			json.Unmarshal(gateSnapJSON(t, c.repo, c.base, nil), &other)
			alias := filepath.Join(t.TempDir(), "alias")
			if err := os.Symlink(c.repo, alias); err != nil {
				t.Fatal(err)
			}
			other["repo"] = alias
			c.handoff(t, []string{c.local("g")}, evLine(t, "g", "fail", "local", other, nil), c.ev(t, "g", "pass", nil))
			c.touch(t, "later.txt")
			return takeSnapshot
		}},
		{"Advisor 过期 pass 且有 self_review fail", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.selfReviewed(t, false, "fail", false)
			return takeSnapshot
		}},
		{"Advisor 过期 pass 且有 self_review pass", true, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.selfReviewed(t, false, "pass", false)
			return takeSnapshot
		}},
		{"self_review fail 已被替代", true, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.selfReviewed(t, false, "fail", true)
			return takeSnapshot
		}},
		{"无缺口的 owner 项有 self_review fail", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.selfReviewed(t, true, "fail", false)
			return takeSnapshot
		}},
		{"无缺口的 owner 项有 self_review pass", true, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.selfReviewed(t, true, "pass", false)
			return takeSnapshot
		}},
		{"目录删除且 scope 经链接加 .. 书写", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			parent := filepath.Dir(c.repo)
			link := filepath.Join(parent, "link")
			if err := os.Symlink(t.TempDir(), link); err != nil {
				t.Fatal(err)
			}
			// 不能用 filepath.Join：它会把 link/.. 消掉。
			scope := link + "/../" + filepath.Base(c.repo)
			c.handoff(t, []string{indexLine("g", "local", scope, c.base)}, c.ev(t, "g", "pass", nil))
			c.remove(t)
			return takeSnapshot
		}},
		{"首轮读取失败次轮恢复且有当前代码 fail", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			pass := c.ev(t, "g", "pass", nil)
			c.touch(t, "later.txt")
			c.handoff(t, []string{c.local("g")}, c.ev(t, "g", "fail", nil), pass)
			return failFirstRead()
		}},
		{"目录删除且另一快照有 fail", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			fail := c.ev(t, "g", "fail", nil)
			c.touch(t, "later.txt")
			c.handoff(t, []string{c.local("g")}, fail, c.ev(t, "g", "pass", nil))
			c.remove(t)
			return takeSnapshot
		}},
		{"目录删除且只有通过证据的多条记录", true, func(t *testing.T, c gapsOnlyCase) snapFunc {
			older := c.ev(t, "g", "pass", nil)
			c.touch(t, "later.txt")
			c.handoff(t, []string{c.local("g")}, older, c.ev(t, "g", "pass", nil))
			c.remove(t)
			return takeSnapshot
		}},
		{"非 pass 的相对路径产物随目录删除", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.failThenPass(t, "out.log")
			c.remove(t)
			return takeSnapshot
		}},
		{"非 pass 的产物被改写", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			art := filepath.Join(t.TempDir(), "out.log")
			c.failThenPass(t, art)
			if err := os.WriteFile(art, []byte("rewritten\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return takeSnapshot
		}},
		{"代码已变且产物完好的旧 fail", true, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.failThenPass(t, filepath.Join(t.TempDir(), "out.log"))
			return takeSnapshot
		}},
		{"另有过期的 ci 项缺口", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			c.handoff(t, []string{c.local("g"), indexLine("ci", "ci", c.repo, c.base)},
				c.ev(t, "g", "pass", nil), evLine(t, "ci", "pass", "ci:gate", gateSnapJSON(t, c.repo, c.base, nil), nil))
			c.touch(t, "later.txt")
			return takeSnapshot
		}},
		{"另有 owner 自审项缺口", false, func(t *testing.T, c gapsOnlyCase) snapFunc {
			owner := `{"id":"o","required":true,"via":"review","reviewer":"owner","scope":{"repo":"` + c.repo + `","base":"` + c.base + `","paths":"*"},"ref":"x"}`
			c.handoff(t, []string{c.local("g"), owner}, c.ev(t, "g", "pass", nil))
			c.touch(t, "later.txt")
			return takeSnapshot
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newGapsOnlyCase(t)
			snap := tc.run(t, c)
			v := evalAccept(c.sub, "t", snap, true)
			gaps, _ := v.strictGaps(strictCtx{})
			if got := v.snapshotGapsOnly(gaps); got != tc.want {
				t.Fatalf("got %v want %v\n%+v", got, tc.want, gaps)
			}
		})
	}
}

// 两个同仓 Worker 组各有通过的审查：覆盖全部执行请求才算，各审一组的局部通过不算。
func TestSnapshotGapsOnlyNeedsFullReviewCoverage(t *testing.T) {
	for _, full := range []bool{true, false} {
		c := newGapsOnlyCase(t)
		indexBody(t, c.sub, "t/O1-001", scopeLine("rev", "review", true, c.repo, c.base, `"*"`))
		indexBody(t, c.sub, "t/O1-002", scopeLine("rev", "review", true, c.repo, c.base, `"*"`))
		acceptBody(t, c.sub, "t/W2-900", "完成\n")
		acceptBody(t, c.sub, "t/O1-003", "审查\n")
		acceptBody(t, c.sub, "t/O1-004", "审查\n")
		first, second := "t/O1-001", "t/O1-002"
		if full {
			first, second = "t/O1-001,t/O1-002", "t/O1-001,t/O1-002"
		}
		evBody(t, c.sub, "t/A1-000", evLine(t, "rev", "pass", "review", gateSnapJSON(t, c.repo, c.base, nil), nil))
		evBody(t, c.sub, "t/A1-001", evLine(t, "rev", "pass", "review", gateSnapJSON(t, c.repo, c.base, nil), nil))
		acceptRowsFile(t, c.sub, handoffRow("t/O1-001", "W1", "h1"), handoffRow("t/O1-002", "W2", "h2"),
			workerDone(t, c.sub, "t/O1-001"), replyRow("t/W2-900", "W2", "t/O1-002", "h2"),
			reviewReq("t/O1-003", "A1", first, ""), replyRow("t/A1-000", "A1", "t/O1-003", ""),
			reviewReq("t/O1-004", "A1", second, ""), replyRow("t/A1-001", "A1", "t/O1-004", ""))
		c.touch(t, "later.txt")
		v := evalAccept(c.sub, "t", takeSnapshot, true)
		gaps, _ := v.strictGaps(strictCtx{hadAdvisor: true, hasAdvisor: true})
		if got := v.snapshotGapsOnly(gaps); got != full {
			t.Fatalf("full=%v got %v\n%+v", full, got, gaps)
		}
	}
}

// 读取失败的说明与补救不再写成代码变化；缺口代码与退出码不变。
func TestAcceptUnreadableWording(t *testing.T) {
	c := newGapsOnlyCase(t)
	c.handoff(t, []string{c.local("g")}, c.ev(t, "g", "pass", nil))
	c.remove(t)
	var buf bytes.Buffer
	a := &app{stdout: &buf, stderr: &buf}
	if err := a.runAcceptStrict(c.sub, "t", takeSnapshot, strictCtx{}); err == nil {
		t.Fatal("must not pass")
	}
	out := buf.String()
	for _, want := range []string{"代码目录或基线无法读取", "[moved_during_check]", "[no_valid_pass]", "恢复代码目录"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "核对期间代码变化") {
		t.Fatalf("read failure reported as change:\n%s", out)
	}
	if plain := runAcceptOut(t, c.sub, takeSnapshot); !strings.HasPrefix(plain, "代码目录或基线无法读取") {
		t.Fatalf("plain accept:\n%s", plain)
	}
}
