package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// waiting 让 a 向 b 发一条跨编组请求；返回 a 的收件箱里应有的答复行。
func (x *repoEnv) waiting() message {
	x.t.Helper()
	x.put(x.a, "op", x.at(row("op/O1-000", "O1", x.b+":O1", "同步：进度", map[string]string{"reply": "async"}), 5))
	return row("tb/O1-000", x.b+":O1", "O1", "完成：同步", map[string]string{"status": "DONE", "responds_to": "op/O1-000"})
}

func TestInboxBrokenHint(t *testing.T) {
	x := newRepoEnv(t)
	x.waiting()
	reply := x.waiting()
	ledger := filepath.Join(x.dir(x.a, inboxDirName), ledgerName)
	other := x.at(row("tb/O1-009", x.b+":O1", "O1", "无关", map[string]string{"status": "DONE", "responds_to": "op/none"}), 1)
	write := func(text string) {
		t.Helper()
		os.MkdirAll(filepath.Dir(ledger), 0o700)
		if err := os.WriteFile(ledger, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	outputs := func() (string, string, *inboxReport) {
		t.Helper()
		plain := x.mustRun("status", "--team", x.a)
		repo := x.repo()
		ok, out, stderr := x.runSplit("status", "--json", "--team", x.a)
		eq(t, ok, true, stderr)
		var d struct {
			Teams []struct {
				Inbox *inboxReport `json:"inbox"`
			} `json:"teams"`
		}
		if err := json.Unmarshal([]byte(out), &d); err != nil {
			t.Fatal(err)
		}
		hasNot(t, plain+repo+out, "机密", "不含坏行原文")
		return plain, repo, d.Teams[0].Inbox
	}
	silent := func(why string) {
		t.Helper()
		plain, repo, b := outputs()
		hasNot(t, plain+repo, "收件箱台账", why)
		if b != nil && b.LedgerProblem != nil {
			t.Fatalf("%s：%+v", why, b.LedgerProblem)
		}
		_, raw := x.doc()
		hasNot(t, raw, "ledger_problem", why)
	}
	hinted := func(why, text string, want ledgerProblem) {
		t.Helper()
		plain, repo, b := outputs()
		has(t, plain, "unreconciled=0\n    "+text+"\n", why)
		has(t, block(t, repo, x.a), "\n  "+text+"\n", why+" --repo")
		hasNot(t, block(t, repo, x.b), "收件箱台账", why+"：只写在本编组下")
		if b == nil || b.LedgerProblem == nil || *b.LedgerProblem != want {
			t.Fatalf("%s：%+v", why, b)
		}
	}

	silent("收件箱未建")
	write("")
	silent("空文件")
	x.put(x.a, inboxDirName, reply)
	silent("完好")
	has(t, x.mustRun("status", "--team", x.a), "task op: messages=1 open=0", "完好时已答复")

	x.put(x.a, inboxDirName, other)
	valid, _ := os.ReadFile(ledger)
	write(string(valid) + "{答复机密\n\n" + `{"to":"机密"}` + "\n")
	const two = "收件箱台账有 2 行用不了（首个在第 2 行），跨编组请求的状态可能不准"
	hinted("答复行损坏，混有效行", two, ledgerProblem{BadLines: 2, FirstLine: 2})
	has(t, x.mustRun("status", "--team", x.a), "WAITING  op/O1-000", "状态推导不变")

	write("  \n\t\r\n")
	silent("只有空白行")
	write(" \n\t\r\n机密\n  \n")
	hinted("空白行不计但占行号", "收件箱台账有 1 行用不了（首个在第 3 行），跨编组请求的状态可能不准", ledgerProblem{BadLines: 1, FirstLine: 3})

	write("机密\n")
	hinted("全坏", "收件箱台账有 1 行用不了（首个在第 1 行），跨编组请求的状态可能不准", ledgerProblem{BadLines: 1, FirstLine: 1})

	// 成员看到的 --repo 与没有问题时相同。
	for _, key := range []string{"W1", "A1"} {
		t.Setenv("HERDR_PANE_ID", string(mustLoad(t, x.a).role(key).Pane))
		hasNot(t, x.repo(), "收件箱台账", key)
		_, raw := x.doc()
		hasNot(t, raw, "ledger_problem", key)
	}
	t.Setenv("HERDR_PANE_ID", string(mustLoad(t, x.a).role("O1").Pane))

	os.Remove(ledger)
	if err := os.Mkdir(ledger, 0o700); err != nil {
		t.Fatal(err)
	}
	hinted("读不出", "收件箱台账读不出，跨编组请求的状态可能不准", ledgerProblem{Unreadable: true})

	t.Setenv("NAKAMA_LANG", "en")
	has(t, x.repo(), "  the inbox ledger cannot be read, so cross-team request states may be wrong\n", "英文")
	os.Remove(ledger)
	write("x\n")
	has(t, x.mustRun("status", "--team", x.a), "the inbox ledger has 1 unusable line(s), first at line 1", "英文")
}

func TestInboxBrokenHintClosedTeam(t *testing.T) {
	x := newRepoEnv(t)
	sub := x.dir(x.b, inboxDirName)
	os.MkdirAll(sub, 0o700)
	os.WriteFile(filepath.Join(sub, ledgerName), []byte("机密\n"), 0o600)
	var gone []string
	for _, key := range mustLoad(t, x.b).members() {
		gone = append(gone, string(mustLoad(t, x.b).role(key).Pane))
		x.closePane(x.b, key)
	}
	t.Setenv("FAKE_CLOSED_PANES", strings.Join(gone, ","))
	out := x.repo()
	hasNot(t, out, "repo team="+x.b+" ", "全关不逐个列")
	has(t, out, "已关闭编组 "+x.b+"：收件箱台账有 1 行用不了（首个在第 1 行）", "已关闭编组仍写出")
}
