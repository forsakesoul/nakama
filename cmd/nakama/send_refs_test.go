package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBareEvidenceLines(t *testing.T) {
	ev := `{"id":"gate","result":"pass","check":"c","env":"local"}`
	for name, c := range map[string]struct {
		text string
		want int
	}{
		"裸行":          {"结论\n" + ev + "\n", 1},
		"缩进裸行":        {"  " + ev, 1},
		"普通代码块":       {"```\n" + ev + "\n```\n", 0},
		"带语言代码块":      {"```json\n" + ev + "\n```\n", 0},
		"波浪号":         {"~~~\n" + ev + "\n~~~\n", 0},
		"四反引号套三反引号":   {"````markdown\n```nakama-evidence\n" + ev + "\n```\n````\n", 0},
		"短围栏不闭合长围栏":   {"````\n```\n" + ev + "\n````\n", 0},
		"异种围栏不闭合":     {"~~~\n```\n" + ev + "\n~~~\n", 0},
		"未闭合围栏到末尾":    {"```\n" + ev + "\n", 0},
		"闭合后的裸行":      {"```\nx\n```\n" + ev, 1},
		"行内三反引号不开围栏":  {"```a``` 说明\n" + ev, 1},
		"合法证据块":       {"```nakama-evidence\n" + ev + "\n```\n", 0},
		"缺 env 的日志":   {`{"id":"x","result":"pass"}`, 0},
		"result 非法":   {`{"id":"x","result":"ok","env":"local"}`, 0},
		"env 非法":      {`{"id":"x","result":"pass","env":"prod"}`, 0},
		"列表项里的行":      {"- " + ev, 0},
		"external 声明": {`{"kind":"external","handoff":"op/O1-000","id":"ci","result":"pass","reason":"r","evidence":"op/W1-000"}`, 0},
	} {
		if got := len(bareEvidenceLines(c.text)); got != c.want {
			t.Errorf("%s: got %d want %d", name, got, c.want)
		}
	}
}

func TestSendRejectsBareEvidenceInReports(t *testing.T) {
	e, id, _ := sendSetup(t, false)
	body := filepath.Join(e.root, "bare.md")
	os.WriteFile(body, []byte("结论\n"+`{"id":"gate","result":"pass","check":"c","env":"ci:1"}`+"\n"), 0o644)
	args := []string{"send", "--team", id, "--from", "W1", "--task", "op", "--to", "O1", "--title", "回报：裸行", "--file", body}
	has(t, e.mustFail(append(args, "--status", "DONE")...), ":2 证据行在代码块外", "回报里的裸证据行被拒")
	has(t, e.mustRun(args...), "delivery=SENT", "不带 status 的消息不检查")
}

func TestSendChecksDeclarationRefs(t *testing.T) {
	e, id, _ := sendSetup(t, false)
	body := filepath.Join(e.root, "d.md")
	send := func(from, to, text string, extra ...string) []string {
		os.WriteFile(body, []byte(text), 0o644)
		return append([]string{"send", "--team", id, "--from", from, "--task", "op", "--to", to, "--title", "消息", "--file", body}, extra...)
	}
	// O1-000 是发给 W1 的交接，W1-000 是它的回报。
	e.mustRun(send("O1", "W1", "做\n", "--reply", "async", "--set", "handoff=op_h1")...)
	e.mustRun(send("W1", "O1", "完成\n", "--status", "DONE", "--responds-to", "op/O1-000", "--set", "handoff=op_h1")...)

	// O1-050 是发给 W2 的交接。
	other := handoffRow("op/O1-050", "W2", "op_h9")
	writeLedgerRow(t, e, id, "op", other)

	decl := func(kind, handoff, extra string) string {
		return declOf(`{"kind":"` + kind + `","handoff":"` + handoff + `","id":"g","reason":"r"` + extra + `}`)
	}
	external := func(handoff, evidence string) string {
		return decl("external", handoff, `,"result":"pass","evidence":"`+evidence+`"`)
	}
	change := func(handoff, target string) string {
		return decl("change", handoff, `,"auth":"user","target":"`+target+`"`)
	}
	inline := []string{"--reply", "async", "--set", "handoff=op_h2"}
	for name, c := range map[string]struct {
		to, text, want string
		extra          []string
	}{
		"handoff 是版本号":       {"W1", external("op_h1", "op/W1-000"), "不是版本号", nil},
		"handoff 是回报号":       {"W1", external("op/W1-000", "op/W1-000"), "不是版本号，也不是回报号", nil},
		"handoff 是别人的交接":     {"W1", external("op/O1-050", "op/W1-000"), "是发给 W2 的交接", nil},
		"evidence 不存在":       {"W1", external("op/O1-000", "op/W1-009"), "不是本任务台账里的请求号", nil},
		"evidence 不是回报":      {"W1", external("op/O1-000", "op/O1-000"), "不是回报", nil},
		"target 不存在":         {"W1", change("op/O1-000", "op/O1-009"), "声明 target", nil},
		"target 发给别人":        {"W1", change("op/O1-000", "op/O1-050"), "声明 target", nil},
		"内联 handoff 是回报号":    {"W1", change("op/W1-000", "op/W1-000"), "不是版本号", inline},
		"内联 handoff 前缀不对":    {"W1", decl("change", "op/W2-005", `,"auth":"user"`), "不是版本号", inline},
		"内联 target 是旧请求号":    {"W1", change("op/O1-000", "op/O1-000"), "是已有请求号", inline},
		"内联 target 前缀不对":     {"W1", change("op/O1-000", "op/W1-007"), "不可能是本交接", inline},
		"内联自绑定 target 与来源不同": {"W1", change("op/O1-005", "op/O1-006"), "不是版本号", inline},
	} {
		out := e.mustFail(send("O1", c.to, c.text, c.extra...)...)
		has(t, out, c.want, name)
	}
	// 两种自绑定写法与正常声明照常送达。
	e.mustRun(send("O1", "W1", external("op/O1-000", "op/W1-000"))...)
	e.mustRun(send("O1", "W1", "做\n"+decl("change", "op/O1-002", `,"auth":"user"`), inline...)...)
	e.mustRun(send("O1", "W1", "做\n"+change("op/O1-003", "op/O1-003"), inline...)...)
	e.mustRun(send("O1", "W1", "做\n"+decl("change", "op/O1-000", `,"auth":"user"`), inline...)...)

	if err := os.Chmod(filepath.Join(mustLoad(t, id).TaskDir, "op", ledgerName), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(mustLoad(t, id).TaskDir, "op", ledgerName), 0o600) })
	out := e.mustFail(send("O1", "W1", external("op/O1-000", "op/W1-000"))...)
	has(t, out, "无法读取本任务台账", "读取失败单独报告")
	if strings.Contains(out, "不是版本号") {
		t.Errorf("read failure must not read as missing: %s", out)
	}
}
