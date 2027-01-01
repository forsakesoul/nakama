package main

// 三个部分的衔接：关闭的 pane 在 status、status --json、attention 里与 reopen 说法一致。

import (
	"encoding/json"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func jsonMembers(t *testing.T, e *tenv) map[string]any {
	t.Helper()
	_, out, _ := e.runSplit("status", "--json")
	got := map[string]any{}
	for _, raw := range parseDoc(t, out).Teams[0]["members"].([]any) {
		m := raw.(map[string]any)
		got[m["key"].(string)] = m["pane_closed"]
	}
	return got
}

func (e *tenv) itemsOf(t *testing.T, kind string) []attentionItem {
	t.Helper()
	return slices.DeleteFunc(e.attention(t).Items, func(x attentionItem) bool { return x.Kind != kind })
}

func TestStatusAndAttentionForClosedPanes(t *testing.T) {
	e := herdrReopenEnv(t)
	id := e.teamID()
	o1, w1 := e.str("roles", "O1", "pane"), e.str("roles", "W1", "pane")
	got := jsonMembers(t, e)
	eq(t, got["O1"], any(false), "在线")
	eq(t, len(e.itemsOf(t, "closed")), 0, "都在线")

	e.herdrClose(t, w1)
	golden(t, e, "closed_member", []string{id}, "status", "--team", id)
	got = jsonMembers(t, e)
	eq(t, got["W1"], any(true), "已关闭")
	eq(t, got["O1"], any(false), "在线")
	items := e.itemsOf(t, "closed")
	eq(t, len(items), 1, "一项")
	eq(t, *items[0].Member, "W1", "成员")
	has(t, items[0].Command, "reopen "+id+" --member W1", "命令")
	for _, x := range e.itemsOf(t, "rebind_needed") {
		if x.Member != nil && *x.Member == "W1" {
			t.Fatalf("关闭的成员不再列为 rebind_needed：%+v", x)
		}
	}

	t.Setenv("FAKE_PANE_QUERY_FAIL", w1)
	t.Setenv("FAKE_CLOSED_PANES", "")
	eq(t, jsonMembers(t, e)["W1"], nil, "读不到为 null")
	eq(t, len(e.itemsOf(t, "closed")), 0, "读不到不算关闭")
	t.Setenv("FAKE_PANE_QUERY_FAIL", "")

	e.herdrClose(t, o1)
	t.Setenv("FAKE_CLOSED_PANES", o1+","+w1)
	items = e.itemsOf(t, "closed")
	eq(t, len(items), 0, "整组关闭是旧账，不列出")
}

func TestStatusAndAttentionForPendingReopen(t *testing.T) {
	e := herdrReopenEnv(t)
	id := e.teamID()
	e.stateSet(func(m map[string]any) {
		m["pending"] = map[string]any{"op_id": "1", "role": "W1", "step": "reopen", "delivery": "UNKNOWN"}
	})
	// 同号 pane 上换了会话，本应提示重绑：reopen 未确认期间不提示。
	p := e.str("roles", "W1", "pane")
	e.rowDel("@" + p)
	e.rowSet(e.str("roles", "W1", "name"), p, "term_other", "claude", "s2")
	golden(t, e, "pending_reopen", []string{id}, "status", "--team", id)
	_, out, _ := e.runSplit("status", "--json")
	eq(t, parseDoc(t, out).Teams[0]["pending"].(map[string]any)["step"], any("reopen"), "pending.step")
	items := e.itemsOf(t, "pending_side_effect")
	eq(t, len(items), 1, "一项")
	has(t, items[0].Command, "reopen "+id+" --member W1", "命令是 reopen 而不是 status")
	eq(t, len(e.itemsOf(t, "rebind_needed")), 0, "不提示重绑")
}

func TestAttentionStaleOnlineMember(t *testing.T) {
	e := herdrReopenEnv(t)
	id := e.teamID()
	e.stateSet(func(m map[string]any) { m["roles"].(map[string]any)["W1"].(map[string]any)["stale"] = true })
	items := e.itemsOf(t, "rebind_needed")
	eq(t, len(items), 1, "一项")
	eq(t, *items[0].Reason, "stale", "原因")
	has(t, items[0].Command, "关闭 pane "+e.str("roles", "W1", "pane"), "先关 pane")
	has(t, items[0].Command, "reopen "+id+" --member W1", "再 reopen")
}

// status 的未结请求与 report 的请求用同一个判定。
func TestRequestFilterShared(t *testing.T) {
	for _, c := range []struct {
		name string
		m    message
		want bool
	}{
		{"请求", message{Delivery: "SENT", Fields: map[string]string{"reply": "async"}}, true},
		{"结果不明仍算", message{Delivery: "UNKNOWN", Fields: map[string]string{"reply": "async"}}, true},
		{"确证没送出", message{Delivery: "NOT_SENT", Fields: map[string]string{"reply": "async"}}, false},
		{"不要求答复", message{Delivery: "SENT"}, false},
		{"恢复控制", message{Delivery: "SENT", Fields: map[string]string{"reply": "async", "resumes": "op/W1-000"}}, false},
	} {
		eq(t, isRequest(c.m), c.want, c.name)
	}
}

// reopen 自己逐次查询：复用一次列举的只有只读采集。
func TestReopenKeepsFreshLookups(t *testing.T) {
	t.Run("同一个 block 再查读到新值", func(t *testing.T) {
		r := newRexReopen(t)
		a := &app{stdout: io.Discard, stderr: io.Discard, root: r.repoRoot, st: newStore()}
		a.rt = rex.Runtime{}
		defer a.unlockAll()
		if err := a.dispatch([]string{"reopen", r.id}); err != nil {
			t.Fatal(err)
		}
		pane := rexRole(r.rexTeamMap(t, r.id), "W1")["pane"].(string)
		status := func() string {
			o, ok := a.rt.Agent(pane)
			eq(t, ok, true, "读得到 W1")
			return o.Status
		}
		set := func(state string) {
			r.rexEditState(func(st *fakeRexState) {
				for _, b := range st.Blocks {
					if b.ID == pane {
						b.Prog.State = state
					}
				}
			})
		}
		set("idle")
		eq(t, status(), "idle", "第一次")
		set("working")
		eq(t, status(), "working", "宿主变化后再查")
	})
	r := newRexReopen(t)
	mark := len(r.rexCalls())
	r.mustRun("reopen", r.id)
	fresh := 0
	for _, l := range r.rexCalls()[mark:] {
		_, req, ok := strings.Cut(l, "api call target.resolve ")
		if !ok {
			continue
		}
		var q struct {
			Queries []string `json:"queries"`
		}
		if err := json.Unmarshal([]byte(req), &q); err != nil {
			t.Fatal(err)
		}
		// 复用结果的副本先一次批量预取；现查是一次一个。
		if len(q.Queries) != 1 {
			t.Fatalf("reopen 不应批量预取：%s", l)
		}
		fresh++
	}
	if fresh < 2 {
		t.Fatalf("reopen 须逐次查询：%d", fresh)
	}
}

// 复用 workspace 号时，新开给 O1 的 pane 可能拿到 W1 记录过的 ID：W1 仍算关闭，可回到编组。
func TestReopenHerdrPaneIDTakenByAnotherMember(t *testing.T) {
	e := herdrReopenEnv(t)
	id := e.teamID()
	o1, w1 := e.str("roles", "O1", "pane"), e.str("roles", "W1", "pane")
	e.stateSet(func(m map[string]any) {
		r := m["roles"].(map[string]any)["W1"].(map[string]any)
		for _, k := range []string{"identity", "launch_identity"} {
			r[k].(map[string]any)["terminal_id"] = "term_before_restart"
		}
		if r["pane_terminal"] != nil {
			r["pane_terminal"] = "term_before_restart"
		}
	})
	e.herdrClose(t, w1)
	e.herdrClose(t, o1)
	// 下一次 split 给出 W1 的 pane ID。
	writeFile(t, e.log+".split", []byte("1"))
	out := e.mustRun("reopen", id, "--member", "O1")
	eq(t, e.str("roles", "O1", "pane"), w1, "前提：复用了 W1 的 ID")
	has(t, out, "W1 仍处于关闭状态", "结尾点名 W1")
	eq(t, jsonMembers(t, e)["W1"], any(true), "W1 按关闭列出")
	text := e.mustRun("status", "--team", id)
	has(t, text, "reopen "+id+" --member W1", "文本同样提示 reopen")
	hasNot(t, text, "存在 candidate", "关闭的成员不按 candidate 提示重绑")
	has(t, e.mustRun("reopen", id, "--member", "W1"), "已回到编组", "W1 回到编组")
	if _, err := os.Stat(e.stateFile()); err != nil {
		t.Fatal(err)
	}
}

// 复用的 pane ID 换了目录、里面还是同 kind 的会话：文本与 JSON 都按关闭处理，不提示重绑。
func TestStatusReusedPaneElsewhereIsClosed(t *testing.T) {
	e := herdrReopenEnv(t)
	id := e.teamID()
	pane := e.str("roles", "W1", "pane")
	e.rowDel(e.str("roles", "W1", "name"))
	e.paneRowSet(pane, "term_new", "claude", "s2")
	eq(t, jsonMembers(t, e)["W1"], any(false), "同一 tab 同一目录只是换了终端")
	has(t, e.mustRun("status", "--team", id), "存在 candidate", "前提：是 candidate")
	t.Setenv("FAKE_PANE_CWD", pane+"="+e.root)
	eq(t, jsonMembers(t, e)["W1"], any(true), "JSON")
	text := e.mustRun("status", "--team", id)
	has(t, text, "reopen "+id+" --member W1", "文本")
	hasNot(t, text, "存在 candidate", "不提示重绑")
}

// 每个成员只判定一次关闭：关闭的问一次 pane get，candidate 问两次（确认还在、再读终端）。
func TestStatusHostCallsForClosedEvaluation(t *testing.T) {
	e := herdrReopenEnv(t)
	id := e.teamID()
	pane := e.str("roles", "W1", "pane")
	gets := func() (n int) {
		for _, v := range e.argvs() {
			if len(v) > 2 && v[0] == "pane" && v[1] == "get" && v[2] == pane {
				n++
			}
		}
		return n
	}
	count := func(args ...string) int {
		before := gets()
		e.runSplit(args...)
		return gets() - before
	}
	bound := count("status", "--team", id)
	e.rowDel(e.str("roles", "W1", "name"))
	e.paneRowSet(pane, "term_new", "claude", "s2")
	candidate := count("status", "--team", id)
	eq(t, candidate-bound, 2, "candidate")
	eq(t, count("status", "--team", id, "--json"), candidate, "JSON 与文本一样")
	e.herdrClose(t, pane)
	eq(t, count("status", "--team", id)-bound, 1, "关闭")
}

func TestClosedMemberThatReopenRefuses(t *testing.T) {
	member := func(m map[string]any) map[string]any { return m["roles"].(map[string]any)["W1"].(map[string]any) }
	for _, c := range []struct {
		name   string
		edit   func(m map[string]any)
		listed bool
		reason string
	}{
		{"没有记录会话", func(m map[string]any) { member(m)["identity"].(map[string]any)["session"] = "" }, true, "no_session"},
		{"未初始化", func(m map[string]any) { member(m)["inited"] = false }, true, "no_session"},
		{"phase 不稳定", func(m map[string]any) { m["phase"] = "changing" }, true, ""},
		{"rebind 计划未完成", func(m map[string]any) {
			id := member(m)["identity"]
			m["rebind_pending"] = map[string]any{"op_id": "1", "at": "2026-01-01T00:00:00Z", "steps": []any{map[string]any{
				"role": "W1", "pane": member(m)["pane"], "name": member(m)["name"], "rename": false, "old": id, "new": id}}}
		}, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := herdrReopenEnv(t)
			id := e.teamID()
			e.stateSet(c.edit)
			e.herdrClose(t, e.str("roles", "W1", "pane"))
			items := e.itemsOf(t, "closed")
			eq(t, len(items) == 1, c.listed, "是否列出")
			if c.listed {
				reason := ""
				if items[0].Reason != nil {
					reason = *items[0].Reason
				}
				eq(t, reason, c.reason, "原因")
				has(t, items[0].Command, "status --team "+id, "命令")
			} else {
				eq(t, len(e.itemsOf(t, "rebind_needed")), 1, "只由计划项给出")
			}
			for _, x := range e.attention(t).Items {
				hasNot(t, x.Command, "reopen", "不建议会被拒绝的命令")
			}
			_, text, _ := e.runSplit("status", "--team", id)
			hasNot(t, text, "reopen "+id+" --member W1", "文本同条件")
			eq(t, strings.Contains(text, "没有记录会话：只能替换"), c.reason == "no_session", "只有缺会话时单独成行")
		})
	}
}

// 列举之后才接回成员的编组：按它的状态修改时间重新列举，不把新 block 当作已关闭。
func TestCollectorRelistsTeamWrittenAfterListing(t *testing.T) {
	r := newRexReopen(t)
	first := "a-first"
	copyRexTeam(t, r.id, first)
	r.close(r.pane("W1"))
	ageTeams(t, first, r.id)
	a := r.spawnApp(&[][]string{})
	var visited []string
	err := (&viewRun{a: a}).teams("", false, func(tm *Team) {
		view := a.collectTeam(tm, statusOpts{})
		visited = append(visited, tm.TeamID)
		if tm.TeamID == first {
			r.mustRun("reopen", r.id, "--member", "W1")
			return
		}
		for _, x := range view.Members {
			if x.Key == "W1" {
				eq(t, x.gone(), false, "pane_closed")
			}
		}
		for _, it := range a.attentionFor(view) {
			if it.Kind == "closed" {
				t.Errorf("刚接回的成员不能列为 closed：%+v", it)
			}
		}
	})
	eq(t, err, nil, "采集")
	eq(t, strings.Join(visited, ","), first+","+r.id, "访问顺序")
}

// copyRexTeam 以新的编组名复制一份 Rex 编组状态（角色名随前缀改）。
func copyRexTeam(t *testing.T, id, as string) {
	t.Helper()
	raw, err := os.ReadFile(newStore().sub("rex").file(id))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, newStore().sub("rex").file(as), []byte(strings.ReplaceAll(string(raw), id, as)))
	if _, err := newStore().sub("rex").load(as); err != nil {
		t.Fatal(err)
	}
}

// ageTeams 把编组状态的修改时间拨到过去：刚写下的状态会让只读采集重新列举。
func ageTeams(t *testing.T, ids ...string) {
	t.Helper()
	past := time.Now().Add(-time.Hour)
	for _, id := range ids {
		if err := os.Chtimes(newStore().sub("rex").file(id), past, past); err != nil {
			t.Fatal(err)
		}
	}
}

// Herdr 可能把本组旧 pane 的编号分给新开的 pane：成员全部确证关闭后不因本组记录拒绝；别的编组记着它仍然拒绝。
func TestReopenHerdrAllClosedReusedOwnPaneID(t *testing.T) {
	e := herdrReopenEnv(t)
	id := e.teamID()
	o1, w1 := e.str("roles", "O1", "pane"), e.str("roles", "W1", "pane")
	anchor := e.str("anchor", "pane_id")
	e.herdrClose(t, o1)
	e.herdrClose(t, w1)
	t.Setenv("FAKE_CLOSED_PANES", o1+","+w1) // herdrClose 只留最后一个
	// 调用者是一个新 workspace 里的 pane，编号与记录的锚点相同。
	t.Setenv("FAKE_ANCHOR_PANE", anchor)
	t.Setenv("HERDR_PANE_ID", anchor)
	e.stateSet(func(m map[string]any) { m["anchor"].(map[string]any)["tab_id"] = "w0:t0" }) // 旧锚点记在已经没了的 tab
	t.Setenv("FAKE_PANE_TERM", anchor+"=term_new_workspace")
	raw, err := os.ReadFile(e.stateFile())
	if err != nil {
		t.Fatal(err)
	}
	other := newStore().file("task_ffffffffffff")
	writeFile(t, other, []byte(strings.ReplaceAll(string(raw), id, "task_ffffffffffff")))
	has(t, e.mustFail("reopen", id, "--member", "O1"), "已属于某个编组", "别组记录仍拒绝")
	if err := os.Remove(other); err != nil {
		t.Fatal(err)
	}
	has(t, e.mustRun("reopen", id, "--member", "O1"), "已回到编组", "本组旧编号可用")
}
