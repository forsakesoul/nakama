package main

import (
	"os"
	"testing"
	"time"
)

func TestDownListsOnlyOpenPanes(t *testing.T) {
	setup := func(t *testing.T) (*tenv, string, string, string) {
		e, id, _ := sendSetup(t, false)
		return e, id, e.str("roles", "O1", "pane"), e.str("roles", "W1", "pane")
	}
	writes := func(e *tenv) int {
		n := 0
		for _, argv := range e.argvs() {
			if len(argv) > 1 && argv[1] != "get" && argv[1] != "read" && argv[1] != "current" {
				n++
			}
		}
		return n
	}
	down := func(e *tenv, id string) string {
		t.Helper()
		before := writes(e)
		out := e.mustRun("down", "--team", id, "--yes")
		eq(t, writes(e), before, "没有写宿主")
		if _, err := os.Stat(newStore().file(id)); !os.IsNotExist(err) {
			t.Fatal("应已归档")
		}
		return out
	}

	e, id, o, w := setup(t)
	out := down(e, id)
	has(t, out, "pane "+o+" 未关闭", "还在的照旧")
	has(t, out, "pane "+w+" 未关闭", "还在的照旧")

	e, id, o, w = setup(t)
	e.rowDel(e.str("roles", "O1", "name"))
	e.rowDel(e.str("roles", "W1", "name"))
	t.Setenv("FAKE_CLOSED_PANES", o+","+w)
	out = down(e, id)
	hasNot(t, out, "pane "+o, "全关不列")
	hasNot(t, out, "pane "+w, "全关不列")

	t.Setenv("FAKE_CLOSED_PANES", "")
	e, id, o, w = setup(t)
	e.rowDel(e.str("roles", "W1", "name"))
	t.Setenv("FAKE_CLOSED_PANES", w)
	out = down(e, id)
	has(t, out, "pane "+o+" 未关闭", "部分关")
	hasNot(t, out, "pane "+w, "部分关")

	t.Setenv("FAKE_CLOSED_PANES", "")
	e, id, o, w = setup(t)
	e.rowDel(e.str("roles", "W1", "name"))
	t.Setenv("FAKE_PANE_QUERY_FAIL", w)
	out = down(e, id)
	has(t, out, "pane "+w+" 状态未知，请核对", "查询失败")

	t.Setenv("FAKE_PANE_QUERY_FAIL", "")
	e, id, o, w = setup(t)
	old := downQueryTimeout
	downQueryTimeout = 300 * time.Millisecond
	t.Cleanup(func() { downQueryTimeout = old })
	t.Setenv("NAKAMA_FAKE_HANG", "1")
	start := time.Now()
	out = down(e, id)
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("宿主卡住时须按期返回：%v", d)
	}
	has(t, out, "pane "+o+" 状态未知", "卡住")
	has(t, out, "pane "+w+" 状态未知", "卡住")
}

func TestDownOnRex(t *testing.T) {
	for _, hang := range []bool{false, true} {
		e := newEnv(t)
		e.fakeRexFixture()
		e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc", "advisor": "none" }, "projects": {} }`)
		e.mustRun("up")
		id, m := e.rexTeam(t)
		e.mustRun("init", "--team", id)
		want := "未关闭"
		if hang {
			old := downQueryTimeout
			downQueryTimeout = 300 * time.Millisecond
			t.Cleanup(func() { downQueryTimeout = old })
			t.Setenv("NAKAMA_FAKE_REX_SLEEP", "target.resolve=1m")
			want = "状态未知"
		}
		start := time.Now()
		out := e.mustRun("down", "--team", id, "--yes")
		if d := time.Since(start); d > 20*time.Second {
			t.Fatalf("宿主卡住时须按期返回：%v", d)
		}
		has(t, out, "pane "+rexRole(m, "W1")["pane"].(string)+" "+want, "Rex 成员状态")
	}
}
