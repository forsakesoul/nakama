package main

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// 台账只追加：会让缺口永远消不掉的写法在 send 处拒绝，不留消息文件与台账行。
func TestSendRejectsUnremovableGaps(t *testing.T) {
	e, id, _ := sendSetup(t, false)
	body := filepath.Join(e.root, "h.md")
	item := `{"id":"g","required":true,"via":"local","scope":{"repo":"` + e.proj + `","base":"b","paths":"*"}}`
	args := func(text string, extra ...string) []string {
		os.WriteFile(body, []byte(text), 0o644)
		return append([]string{"send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "交接", "--file", body,
			"--reply", "async", "--set", "handoff=op_h1"}, extra...)
	}
	sub := func() string { return filepath.Join(mustLoad(t, id).TaskDir, "op") }
	state := func() string {
		ents, _ := os.ReadDir(sub())
		var names []string
		for _, x := range ents {
			names = append(names, x.Name())
		}
		sort.Strings(names)
		ledger, _ := os.ReadFile(filepath.Join(sub(), ledgerName))
		return strings.Join(names, ",") + "\n" + string(ledger)
	}
	rejected := func(name, want string, argv []string) {
		t.Helper()
		before := state()
		has(t, e.mustFail(argv...), want, name)
		eq(t, state(), before, name+"：目录与台账不变")
	}

	rejected("空索引块", "索引块没有任何有效项", args(blockOf()))
	e.mustRun(args("无块交接\n")...) // O1-000
	change := func(handoff, extra string) string {
		return blockOf(item) + declOf(`{"kind":"change","handoff":"`+handoff+`","id":"g","reason":"r","auth":"user"`+extra+`}`)
	}
	rejected("target 猜错", "与本交接实际请求号 op/O1-001 不符", args(change("op/O1-000", `,"target":"op/O1-099"`)))
	rejected("自绑定来源猜错", "与本交接实际请求号 op/O1-001 不符", args(change("op/O1-099", "")))
	rejected("补录写在无块交接上", "只能写在带有效索引块的真实执行交接上", args("无块\n", "--set", "backfills=op/O1-000"))
	rejected("补录目标不存在", "不能由本交接补录", args(blockOf(item), "--set", "backfills=op/O1-099"))
	writeLedgerRow(t, e, id, "op", message{Req: "op/O1-050", From: "O1", To: "W1", Title: "交接", Delivery: "NOT_SENT",
		Fields: map[string]string{"handoff": "op_h0", "reply": "async"}})
	rejected("补录目标未送达", "该交接未送达，去掉 backfills", args(blockOf(item), "--set", "backfills=op/O1-050"))
	writeLedgerRow(t, e, id, "op", message{Req: "op/O1-060", From: "O1", To: "W1", Title: "交接", Delivery: "UNKNOWN",
		Fields: map[string]string{"handoff": "op_h0", "reply": "async"}})
	unknown := args(blockOf(item), "--set", "backfills=op/O1-060")
	rejected("补录目标结果不明", "该交接的投递结果不明：先核对是否送达、结清后再发", unknown)
	hasNot(t, e.mustFail(unknown...), "去掉 backfills", "结果不明时不建议去掉")
	has(t, e.mustRun(args(change("op/O1-001", `,"target":"op/O1-001"`), "--set", "backfills=op/O1-000")...), "delivery=SENT", "猜对与有效补录照常送达")
	rejected("补录带块交接", "不能由本交接补录", args(blockOf(item), "--set", "backfills=op/O1-001"))
}

// 旧台账里已经写下的这三类缺口，照补救做一次即消除。
func TestLegacyGapsCanBeRemoved(t *testing.T) {
	codes := func(e *takeEnv) []string {
		gaps, _ := e.gaps(strictCtx{})
		var out []string
		for _, g := range gaps {
			if g.Code != "no_valid_pass" && g.Code != "request_open" {
				out = append(out, g.Code+"@"+g.Req[len(g.Req)-1:])
			}
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	want := func(t *testing.T, e *takeEnv, list ...string) {
		t.Helper()
		slices.Sort(list)
		if got := codes(e); !slices.Equal(got, list) {
			t.Errorf("got %q want %q", got, list)
		}
	}
	setup := func(t *testing.T) (*takeEnv, string) {
		e := newTakeEnv(t)
		return e, blockOf(e.local("g", `"*"`))
	}
	backfill := func(e *takeEnv, req string) { e.rows[len(e.rows)-1].Fields["backfills"] = req }

	t.Run("backfill_invalid", func(t *testing.T) {
		e, g := setup(t)
		e.hand("O1-001", "W1", "", g)
		e.hand("O1-002", "W1", "", g)
		backfill(e, "t/O1-009")
		want(t, e, "backfill_invalid@2")
		e.hand("O1-003", "W1", "", blockOf()) // 空块不算更新的交接
		want(t, e, "backfill_invalid@2", "empty_block@3")
		e.hand("O1-004", "W1", "", g)
		backfill(e, "t/O1-003")
		want(t, e)
	})
	t.Run("empty_block", func(t *testing.T) {
		e, g := setup(t)
		e.hand("O1-001", "W1", "", blockOf())
		e.hand("O1-002", "W1", "", g)
		want(t, e, "empty_block@1")
		e.hand("O1-003", "W1", "", g)
		backfill(e, "t/O1-001")
		want(t, e)
	})
	t.Run("空块不抹掉要求", func(t *testing.T) {
		e, g := setup(t)
		e.hand("O1-001", "W1", "", g)
		e.hand("O1-002", "W1", "", blockOf())
		e.want(strictCtx{}, "W1/g/no_valid_pass")
		want(t, e, "empty_block@2")
	})
	t.Run("空块之间不能互相消除", func(t *testing.T) {
		e, _ := setup(t)
		e.hand("O1-001", "W1", "", blockOf())
		e.hand("O1-002", "W1", "", blockOf())
		backfill(e, "t/O1-001")
		want(t, e, "backfill_invalid@2", "empty_block@1", "empty_block@2")
	})
	t.Run("declaration_malformed", func(t *testing.T) {
		e, g := setup(t)
		e.hand("O1-001", "W1", "", g)
		e.hand("O1-002", "W1", "", g+declOf(changeLine("t/O1-001", "g", "t/O1-009")))
		want(t, e, "declaration_malformed@2")
		e.hand("O1-003", "W1", "t/O1-002", g)
		want(t, e)
	})
}

// 合并只在 via 与 repo 相同时进行。
func TestMergeNeedsSameViaAndRepo(t *testing.T) {
	for name, change := range map[string]func(e *takeEnv, line string) string{
		"repo 不同": func(e *takeEnv, line string) string { return strings.Replace(line, e.repo, "/tmp/other", 1) },
		"via 不同":  func(_ *takeEnv, line string) string { return strings.Replace(line, `"local"`, `"ci"`, 1) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newTakeEnv(t)
			p := blockOf(e.local("g", `["p0"]`))
			e.hand("O1-001", "W1", "", p)
			e.hand("O1-002", "W1", "", change(e, blockOf(e.local("g", `["p0","p1"]`))))
			e.hand("O1-003", "W1", "", p)
			e.want(strictCtx{}, "W1/g/no_valid_pass")
		})
	}
}
