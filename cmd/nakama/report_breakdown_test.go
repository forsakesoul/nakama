package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	bdOwner = "33333333-aaaa-bbbb-cccc-000000000001"
	bdW1    = "33333333-aaaa-bbbb-cccc-000000000002"
	bdW2    = "33333333-aaaa-bbbb-cccc-000000000003"
	bdA1    = "33333333-aaaa-bbbb-cccc-000000000004"
)

// 会话记录行。prompt 是用户或 Nakama 打进来的一条消息，reply 结束一轮。
func prompt(sec int, text string) string {
	return fmt.Sprintf(`{"type":"user","uuid":"u%d","timestamp":"%s","message":{"role":"user","content":%q}}`, sec, stamp(sec), text)
}

func turnEnd(sec int) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":"%s","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"ok"}]}}`, stamp(sec))
}

func toolUse(sec int, id, name string) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":"%s","message":{"stop_reason":"tool_use","content":[{"type":"tool_use","id":%q,"name":%q,"input":{}}]}}`, stamp(sec), id, name)
}

func toolDone(sec int, id, result string) string {
	return fmt.Sprintf(`{"type":"user","timestamp":"%s","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q}]},"toolUseResult":%s}`, stamp(sec), id, result)
}

func notified(sec int, task string) string {
	return fmt.Sprintf(`{"type":"user","timestamp":"%s","origin":{"kind":"task-notification"},"message":{"role":"user","content":"<task-notification>\n<task-id>%s</task-id>\n<status>completed</status>\n</task-notification>"}}`, stamp(sec), task)
}

// work 是 from 到 to 的一轮。
func work(from, to int) []string { return []string{prompt(from, "go"), turnEnd(to)} }

func concatRows(groups ...[]string) (out []string) {
	for _, g := range groups {
		out = append(out, g...)
	}
	return out
}

// ask 发一个请求，带双方会话身份；done 是它的 DONE 回报。
func (r *reportEnv) ask(at int, req, to, session string, fields ...string) {
	if strings.HasPrefix(to, "W") {
		fields = append([]string{"handoff=h" + req}, fields...)
	}
	m := r.row(at, req, to, "SENT", append([]string{"reply=async"}, fields...)...)
	m.Sender, m.Target = ident("claude", bdOwner), ident("claude", session)
	r.add(m)
}

func (r *reportEnv) done(at int, req, responds string) {
	r.add(r.row(at, req, "O1", "SENT", "responds_to=~"+responds, "status=DONE", "handoff=h"+responds))
}

func (r *reportEnv) breakdown() timeBreakdown {
	r.t.Helper()
	v, _ := r.report()
	if v.Breakdown == nil {
		r.t.Fatal("没有耗时拆分")
	}
	b := *v.Breakdown
	eq(r.t, b.Execution+b.Repair+b.Review+b.WaitingUser+b.WaitingMember+b.Other, b.Total, "各类相加等于总时长")
	eq(r.t, num(v.Timing.Total), fmt.Sprint(b.Total), "总时长与 timing 同一口径")
	return b
}

// classes 依次是 执行 修复 审查 等用户 等其他成员 其他。
func classes(b timeBreakdown) string {
	return fmt.Sprint(b.Execution, b.Repair, b.Review, b.WaitingUser, b.WaitingMember, b.Other)
}

// ownerTurn 是 Owner 从 from 到 to 的一轮，由用户打字开始。
func ownerTurn(from, to int) []string { return []string{prompt(from, "接着做"), turnEnd(to)} }

// nakamaText 是 Nakama 打进会话的消息：不算用户发言。
const nakamaText = "[Nakama team=t task=op]\nreq=op/W1-001 from=W1 to=O1\nfile=/x.md\n"

func TestBreakdownClasses(t *testing.T) {
	cases := []struct {
		name  string
		build func(r *reportEnv)
		want  string
		extra func(t *testing.T, b timeBreakdown)
	}{
		{name: "用户叫停时请求仍在途", build: func(r *reportEnv) {
			r.claude(bdOwner, concatRows(ownerTurn(0, 12), ownerTurn(60, 62))...)
			r.claude(bdW1, prompt(10, "go"), toolUse(11, "t", "Bash"), prompt(30, "[Request interrupted by user]"))
			r.ask(10, "O1-001", "W1", bdW1)
			r.done(110, "W1-001", "O1-001")
		}, want: "20 0 0 30 0 50", extra: func(t *testing.T, b timeBreakdown) { eq(t, b.OwnerHandling, int64(2), "Owner 处理") }},
		{name: "等用户时另一 Worker 在干活", build: func(r *reportEnv) {
			r.claude(bdOwner, concatRows(ownerTurn(0, 10), ownerTurn(90, 92))...)
			r.claude(bdW1, work(10, 20)...)
			r.claude(bdW2, work(40, 60)...)
			r.ask(10, "O1-001", "W1", bdW1)
			r.ask(10, "O1-002", "W2", bdW2)
			r.done(20, "W1-001", "O1-001")
			r.done(110, "W2-001", "O1-002")
		}, want: "30 0 0 50 0 20"},
		{name: "两个 Worker 并行", build: func(r *reportEnv) {
			r.claude(bdW1, work(10, 30)...)
			r.claude(bdW2, work(20, 50)...)
			r.ask(10, "O1-001", "W1", bdW1)
			r.ask(20, "O1-002", "W2", bdW2)
			r.done(30, "W1-001", "O1-001")
			r.done(50, "W2-001", "O1-002")
		}, want: "40 0 0 0 0 0"},
		{name: "中途改派", build: func(r *reportEnv) {
			r.claude(bdW1, work(10, 60)...)
			r.claude(bdW2, work(50, 70)...)
			r.ask(10, "O1-001", "W1", bdW1)
			r.ask(40, "O1-002", "W2", bdW2, "replaces=~O1-001")
			r.done(80, "W2-001", "O1-002")
		}, want: "50 0 0 0 0 20"},
		{name: "审查与执行同时", build: func(r *reportEnv) {
			r.claude(bdW1, work(10, 30)...)
			r.claude(bdA1, work(20, 50)...)
			r.ask(10, "O1-001", "W1", bdW1)
			r.ask(20, "O1-002", "A1", bdA1, "reviews=~O1-001")
			r.done(30, "W1-001", "O1-001")
			r.done(50, "A1-001", "O1-002")
		}, want: "20 0 20 0 0 0", extra: func(t *testing.T, b timeBreakdown) { eq(t, b.ExecutionWithReview, int64(10), "同时") }},
		{name: "空档由 Nakama 消息结束", build: func(r *reportEnv) {
			r.claude(bdOwner, prompt(0, "go"), turnEnd(10), prompt(60, nakamaText), turnEnd(62))
			r.claude(bdW1, work(10, 20)...)
			r.ask(10, "O1-001", "W1", bdW1)
			r.done(70, "W1-001", "O1-001")
		}, want: "10 0 0 0 0 50"},
		{name: "空档由后台通知结束", build: func(r *reportEnv) {
			r.claude(bdOwner, prompt(0, "go"), turnEnd(10), notified(60, "x"), turnEnd(62))
			r.claude(bdW1, work(10, 20)...)
			r.ask(10, "O1-001", "W1", bdW1)
			r.done(70, "W1-001", "O1-001")
		}, want: "10 0 0 0 0 50"},
		{name: "Owner 有未结束的后台命令", build: func(r *reportEnv) {
			r.claude(bdOwner, prompt(0, "go"), toolUse(1, "b", "Bash"), toolDone(2, "b", `{"backgroundTaskId":"bg"}`), turnEnd(10), prompt(60, "好了吗"), turnEnd(62))
			r.claude(bdW1, work(10, 20)...)
			r.ask(10, "O1-001", "W1", bdW1)
			r.done(70, "W1-001", "O1-001")
		}, want: "10 0 0 0 0 50"},
		{name: "Owner 的定时检查不扣", build: func(r *reportEnv) {
			r.claude(bdOwner, prompt(0, "go"), toolUse(1, "c", "CronCreate"), toolDone(2, "c", `{"id":"c1"}`), turnEnd(10), prompt(60, "好了吗"), turnEnd(62))
			r.claude(bdW1, work(10, 20)...)
			r.ask(10, "O1-001", "W1", bdW1)
			r.done(70, "W1-001", "O1-001")
		}, want: "10 0 0 40 0 10"},
		{name: "写到一半的尾行不算坏行", build: func(r *reportEnv) {
			r.claude(bdOwner, concatRows(ownerTurn(0, 10), ownerTurn(60, 62))...)
			appendRaw(r, bdOwner, `{"type":"assi`)
			r.claude(bdW1, work(10, 20)...)
			r.ask(10, "O1-001", "W1", bdW1)
			r.done(70, "W1-001", "O1-001")
		}, want: "10 0 0 40 0 10"},
		{name: "任务时段之外的异常不影响本任务", build: func(r *reportEnv) {
			r.claude(bdOwner, concatRows([]string{toolDone(-100000, "gone", `{"backgroundTaskId":"old"}`), "{broken"}, ownerTurn(0, 10), ownerTurn(60, 62), []string{toolDone(900, "later", `{}`), "{broken"})...)
			r.claude(bdW1, work(10, 20)...)
			r.ask(10, "O1-001", "W1", bdW1)
			r.done(70, "W1-001", "O1-001")
		}, want: "10 0 0 40 0 10", extra: func(t *testing.T, b timeBreakdown) { eq(t, strings.Join(b.Unreadable, ","), "", "不算坏记录") }},
		{name: "任务时段内的异常仍算坏记录", build: func(r *reportEnv) {
			r.claude(bdOwner, concatRows(ownerTurn(0, 10), []string{toolDone(30, "gone", `{}`)}, ownerTurn(60, 62))...)
			r.claude(bdW1, work(10, 20)...)
			r.ask(10, "O1-001", "W1", bdW1)
			r.done(70, "W1-001", "O1-001")
		}, want: "10 0 0 0 0 50", extra: func(t *testing.T, b timeBreakdown) { eq(t, strings.Join(b.Unreadable, ","), "O1", "坏记录") }},
		{name: "Owner 上一轮被打断", build: func(r *reportEnv) {
			r.claude(bdOwner, prompt(0, "go"), toolUse(1, "t", "Bash"), prompt(10, "[Request interrupted by user]"), prompt(60, "接着"), turnEnd(62))
			r.claude(bdW1, work(10, 20)...)
			r.ask(10, "O1-001", "W1", bdW1)
			r.done(70, "W1-001", "O1-001")
		}, want: "10 0 0 0 0 50"},
		{name: "提问到答复算等用户", build: func(r *reportEnv) {
			r.claude(bdW1, prompt(10, "go"), toolUse(20, "q", "AskUserQuestion"), toolDone(50, "q", `{}`), turnEnd(60))
			r.ask(10, "O1-001", "W1", bdW1)
			r.done(60, "W1-001", "O1-001")
		}, want: "20 0 0 30 0 0"},
		{name: "后台命令跨过一轮结束", build: func(r *reportEnv) {
			r.claude(bdW1, prompt(10, "go"), toolUse(11, "b", "Bash"), toolDone(12, "b", `{"backgroundTaskId":"bg"}`), turnEnd(13), notified(50, "bg"), turnEnd(55))
			r.ask(10, "O1-001", "W1", bdW1)
			r.done(60, "W1-001", "O1-001")
		}, want: "45 0 0 0 0 5"},
		{name: "后台命令没有结束记录", build: func(r *reportEnv) {
			r.claude(bdOwner, concatRows(ownerTurn(0, 5), ownerTurn(40, 42))...)
			r.claude(bdW1, prompt(10, "go"), toolUse(11, "b", "Bash"), toolDone(12, "b", `{"backgroundTaskId":"bg"}`), turnEnd(13))
			r.ask(10, "O1-001", "W1", bdW1)
			r.done(60, "W1-001", "O1-001")
		}, want: "3 0 0 0 0 47"},
		{name: "会话缺失", build: func(r *reportEnv) {
			r.claude(bdOwner, concatRows(ownerTurn(0, 5), ownerTurn(40, 42))...)
			r.ask(10, "O1-001", "W1", bdW1)
			r.done(60, "W1-001", "O1-001")
		}, want: "0 0 0 0 0 50", extra: func(t *testing.T, b timeBreakdown) { eq(t, strings.Join(b.Unreadable, ","), "W1", "缺失") }},
		{name: "坏行不算等用户", build: func(r *reportEnv) {
			r.claude(bdOwner, prompt(0, "go"), turnEnd(10), "{broken", prompt(60, "接着"), turnEnd(62))
			r.claude(bdW1, work(10, 20)...)
			r.ask(10, "O1-001", "W1", bdW1)
			r.done(70, "W1-001", "O1-001")
		}, want: "10 0 0 0 0 50", extra: func(t *testing.T, b timeBreakdown) { eq(t, strings.Join(b.Unreadable, ","), "O1", "坏行") }},
		{name: "BLOCKED 到恢复算等其他成员", build: func(r *reportEnv) {
			r.claude(bdW1, concatRows(work(10, 20), work(50, 60))...)
			r.ask(10, "O1-001", "W1", bdW1)
			r.add(r.row(20, "W1-001", "O1", "SENT", "responds_to=~O1-001", "status=BLOCKED", "handoff=hO1-001"))
			r.ask(50, "O1-002", "W1", bdW1, "resumes=~W1-001", "execution_request=~O1-001", "handoff=hO1-001")
			r.add(r.row(60, "W1-002", "O1", "SENT", "responds_to=~O1-001", "status=DONE", "handoff=hO1-001", "resume_req=~O1-002", "resumes=~W1-001"))
		}, want: "20 0 0 0 30 0"},
		{name: "登记后才送达算等其他成员", build: func(r *reportEnv) {
			r.claude(bdW1, work(40, 60)...)
			r.add(r.row(10, "O1-001", "W1", "NOT_SENT", "reply=async", "handoff=hO1-001"))
			r.ask(40, "O1-001", "W1", bdW1)
			r.done(60, "W1-001", "O1-001")
		}, want: "20 0 0 0 30 0"},
		{name: "同一秒与时钟回拨", build: func(r *reportEnv) {
			r.claude(bdW1, prompt(30, "go"), turnEnd(30), prompt(50, "go"), turnEnd(40))
			r.ask(10, "O1-001", "W1", bdW1)
			r.done(10, "W1-001", "O1-001")
			r.ask(60, "O1-002", "W1", bdW1)
			r.done(20, "W1-002", "O1-002")
		}, want: "0 0 0 0 0 50"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := roundEnv(t)
			c.build(r)
			b := r.breakdown()
			eq(t, classes(b), c.want, "分类")
			if c.extra != nil {
				c.extra(t, b)
			}
		})
	}
}

// appendRaw 在会话记录末尾接一段没有换行的内容。
func appendRaw(r *reportEnv, session, text string) {
	path := filepath.Join(r.claudeDir, "projects", "p", session+".jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, text...), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func TestBreakdownRepairNeedsEvidence(t *testing.T) {
	run := func(t *testing.T, reviewResult string) timeBreakdown {
		r := roundEnv(t)
		r.claude(bdW1, concatRows(work(10, 20), work(50, 60))...)
		r.claude(bdA1, work(20, 40)...)
		r.ask(10, "O1-001", "W1", bdW1)
		r.done(20, "W1-001", "O1-001")
		r.ask(20, "O1-002", "A1", bdA1, "reviews=~O1-001")
		r.done(40, "A1-001", "O1-002")
		r.body("A1-001", "```nakama-evidence\n"+`{"id":"x","result":"`+reviewResult+`","env":"review"}`+"\n```\n")
		r.ask(50, "O1-003", "W1", bdW1)
		r.done(60, "W1-002", "O1-003")
		return r.breakdown()
	}
	t.Run("审查 fail 之后的交接算修复", func(t *testing.T) { eq(t, classes(run(t, "fail")), "10 10 20 0 0 10", "分类") })
	t.Run("新功能交接不算修复", func(t *testing.T) { eq(t, classes(run(t, "pass")), "20 0 20 0 0 10", "分类") })
	t.Run("别的 Worker 被审出 fail 不算", func(t *testing.T) {
		r := roundEnv(t)
		r.claude(bdW1, concatRows(work(10, 20), work(50, 60))...)
		r.claude(bdW2, work(10, 20)...)
		r.claude(bdA1, work(20, 40)...)
		r.ask(10, "O1-001", "W1", bdW1)
		r.ask(10, "O1-004", "W2", bdW2)
		r.done(20, "W1-001", "O1-001")
		r.done(20, "W2-001", "O1-004")
		r.ask(20, "O1-002", "A1", bdA1, "reviews=~O1-004")
		r.done(40, "A1-001", "O1-002")
		r.body("A1-001", "```nakama-evidence\n"+`{"id":"x","result":"fail","env":"review"}`+"\n```\n")
		r.ask(50, "O1-003", "W1", bdW1)
		r.done(60, "W1-002", "O1-003")
		eq(t, classes(r.breakdown()), "20 0 20 0 0 10", "分类")
	})
	// 交接 1 在途时的结论序列之后派新功能交接。
	sequence := func(t *testing.T, want string, results ...[2]string) {
		r := roundEnv(t)
		r.claude(bdW1, concatRows(work(10, 20), work(50, 60))...)
		r.ask(10, "O1-001", "W1", bdW1)
		for i, x := range results {
			n := fmt.Sprintf("%03d", i+1)
			member, result := x[0], x[1]
			r.ask(20+i, "O1-1"+n, member, bdA1, "reviews=~O1-001")
			r.done(20+i, member+"-"+n, "O1-1"+n)
			r.body(member+"-"+n, "```nakama-evidence\n"+`{"id":"x","result":"`+result+`","env":"review"}`+"\n```\n")
		}
		r.done(40, "W1-001", "O1-001")
		r.ask(50, "O1-003", "W1", bdW1)
		r.done(60, "W1-002", "O1-003")
		b := r.breakdown()
		eq(t, fmt.Sprint(b.Execution, b.Repair), want, "执行与修复")
	}
	t.Run("同一 Advisor 复审通过后不算修复", func(t *testing.T) { sequence(t, "20 0", [2]string{"A1", "fail"}, [2]string{"A1", "pass"}) })
	t.Run("另一位 Advisor 通过清不掉", func(t *testing.T) { sequence(t, "10 10", [2]string{"A1", "fail"}, [2]string{"A2", "pass"}) })
	t.Run("通过之后又 fail 仍算", func(t *testing.T) { sequence(t, "10 10", [2]string{"A1", "pass"}, [2]string{"A1", "fail"}) })
	// W1 的第一块送审时并行派给它第二块；审查结论回来后再派第三份。
	twoSlices := func(t *testing.T, repair int64, results ...[3]string) {
		r := roundEnv(t)
		r.claude(bdW1, concatRows(work(10, 18), work(22, 28), work(50, 60))...)
		r.ask(10, "O1-001", "W1", bdW1)
		r.done(20, "W1-001", "O1-001")
		r.ask(22, "O1-002", "W1", bdW1)
		r.done(28, "W1-002", "O1-002")
		for i, x := range results {
			n := fmt.Sprintf("%03d", i+1)
			r.ask(30+i*2, "O1-1"+n, "A1", bdA1, "reviews="+x[0])
			r.done(31+i*2, "A1-"+n, "O1-1"+n)
			r.body("A1-"+n, "```nakama-evidence\n"+`{"id":"`+x[1]+`","result":"`+x[2]+`","env":"review"}`+"\n```\n")
		}
		r.ask(50, "O1-003", "W1", bdW1)
		r.done(60, "W1-003", "O1-003")
		eq(t, r.breakdown().Repair, repair, "修复")
	}
	t.Run("另一块的 pass 清不掉这一块的 fail", func(t *testing.T) {
		twoSlices(t, 10, [3]string{"~O1-001", "x", "fail"}, [3]string{"~O1-002", "x", "pass"})
	})
	t.Run("同一块复审通过后不算", func(t *testing.T) {
		twoSlices(t, 0, [3]string{"~O1-001", "x", "fail"}, [3]string{"~O1-001", "x", "pass"})
	})
	t.Run("合并 fail 逐份通过后不算", func(t *testing.T) {
		twoSlices(t, 0, [3]string{"~O1-001,~O1-002", "x", "fail"}, [3]string{"~O1-001", "x", "pass"}, [3]string{"~O1-002", "x", "pass"})
	})
	t.Run("合并 fail 只通过一份仍算", func(t *testing.T) {
		twoSlices(t, 10, [3]string{"~O1-001,~O1-002", "x", "fail"}, [3]string{"~O1-001", "x", "pass"})
	})
	t.Run("接手已通过的那一份不算", func(t *testing.T) {
		for replaced, repair := range map[string]int64{"~O1-001": 0, "~O1-002": 10} {
			r := roundEnv(t)
			r.claude(bdW1, concatRows(work(10, 18), work(22, 28))...)
			r.claude(bdW2, work(50, 60)...)
			r.ask(10, "O1-001", "W1", bdW1)
			r.done(20, "W1-001", "O1-001")
			r.ask(22, "O1-002", "W1", bdW1)
			r.done(28, "W1-002", "O1-002")
			for i, x := range [][2]string{{"~O1-001,~O1-002", "fail"}, {"~O1-001", "pass"}} {
				n := fmt.Sprintf("%03d", i+1)
				r.ask(30+i*2, "O1-1"+n, "A1", bdA1, "reviews="+x[0])
				r.done(31+i*2, "A1-"+n, "O1-1"+n)
				r.body("A1-"+n, "```nakama-evidence\n"+`{"id":"x","result":"`+x[1]+`","env":"review"}`+"\n```\n")
			}
			r.ask(50, "O1-003", "W2", bdW2, "replaces="+replaced)
			r.done(60, "W2-001", "O1-003")
			eq(t, r.breakdown().Repair, repair, replaced)
		}
	})
	t.Run("合并终审换 id 通过后不算", func(t *testing.T) {
		twoSlices(t, 0, [3]string{"~O1-001", "a", "fail"}, [3]string{"~O1-001,~O1-002", "merged", "pass"})
	})
	t.Run("Owner 自审只清它审的那份", func(t *testing.T) {
		r := roundEnv(t)
		r.claude(bdW1, concatRows(work(10, 18), work(22, 28), work(50, 60))...)
		r.ask(10, "O1-001", "W1", bdW1)
		r.done(20, "W1-001", "O1-001")
		r.ask(22, "O1-002", "W1", bdW1)
		r.done(28, "W1-002", "O1-002")
		for i, x := range [][2]string{{"op/O1-001", "fail"}, {"op/O1-002", "pass"}} {
			n := fmt.Sprintf("O1-1%02d", i)
			r.add(r.row(30+i, n, "W1", "SENT"))
			r.body(n, "```nakama-declaration\n"+`{"kind":"self_review","handoff":"`+x[0]+`","id":"x","result":"`+x[1]+`","reason":"r","snapshot":`+findingSnap("p1", "")+`}`+"\n```\n")
		}
		r.ask(50, "O1-003", "W1", bdW1)
		r.done(60, "W1-003", "O1-003")
		eq(t, r.breakdown().Repair, int64(10), "修复")
	})
	// 交接在途时不另派交接，用补充消息派修复。
	supplement := func(t *testing.T, want string, before, after []string) {
		r := roundEnv(t)
		r.claude(bdW1, concatRows(work(10, 20), work(30, 40), work(60, 70))...)
		r.ask(10, "O1-001", "W1", bdW1)
		verdict := func(at, i int, result string) {
			n := fmt.Sprintf("%03d", i)
			r.ask(at, "O1-1"+n, "A1", bdA1, "reviews=~O1-001")
			r.done(at+1, "A1-"+n, "O1-1"+n)
			r.body("A1-"+n, "```nakama-evidence\n"+`{"id":"x","result":"`+result+`","env":"review"}`+"\n```\n")
		}
		for i, x := range before {
			verdict(21+i*2, i+1, x)
		}
		r.ask(30, "O1-002", "W1", bdW1, "execution_request=~O1-001")
		for i, x := range after {
			verdict(45+i*2, len(before)+i+1, x)
		}
		r.done(50, "W1-001", "O1-002")
		r.done(80, "W1-002", "O1-001")
		b := r.breakdown()
		eq(t, fmt.Sprint(b.Execution, b.Repair), want, "执行与修复")
	}
	t.Run("fail 后的补充算修复", func(t *testing.T) { supplement(t, "10 20", []string{"fail"}, nil) })
	t.Run("复审通过后回到执行", func(t *testing.T) { supplement(t, "20 10", []string{"fail"}, []string{"pass"}) })
	t.Run("没有 fail 的补充算执行", func(t *testing.T) { supplement(t, "30 0", []string{"pass"}, nil) })
	t.Run("通过之后才发的补充算执行", func(t *testing.T) { supplement(t, "30 0", []string{"fail", "pass"}, nil) })
	t.Run("补充发出之后才 fail 的不算", func(t *testing.T) { supplement(t, "30 0", nil, []string{"fail"}) })
	t.Run("Owner 自审 fail 后的补充算修复", func(t *testing.T) {
		r := roundEnv(t)
		r.claude(bdW1, concatRows(work(10, 20), work(30, 40))...)
		r.ask(10, "O1-001", "W1", bdW1)
		r.add(r.row(25, "O1-100", "W1", "SENT"))
		r.body("O1-100", "```nakama-declaration\n"+`{"kind":"self_review","handoff":"op/O1-001","id":"x","result":"fail","reason":"r","snapshot":`+findingSnap("p1", "")+`}`+"\n```\n")
		r.ask(30, "O1-002", "W1", bdW1, "execution_request=~O1-001")
		r.done(40, "W1-001", "O1-001")
		b := r.breakdown()
		eq(t, fmt.Sprint(b.Execution, b.Repair), "10 10", "执行与修复")
	})
	t.Run("换人接手时原交接的 fail 仍算", func(t *testing.T) {
		r := roundEnv(t)
		r.claude(bdW1, work(10, 20)...)
		r.claude(bdW2, work(30, 40)...)
		r.ask(10, "O1-001", "W1", bdW1)
		r.done(20, "W1-001", "O1-001")
		r.ask(21, "O1-101", "A1", bdA1, "reviews=~O1-001")
		r.done(22, "A1-001", "O1-101")
		r.body("A1-001", "```nakama-evidence\n"+`{"id":"x","result":"fail","env":"review"}`+"\n```\n")
		r.ask(30, "O1-002", "W2", bdW2, "replaces=~O1-001")
		r.done(40, "W2-001", "O1-002")
		b := r.breakdown()
		eq(t, fmt.Sprint(b.Execution, b.Repair), "10 10", "执行与修复")
	})
	t.Run("送达前预读后派的修复算修复", func(t *testing.T) {
		r := roundEnv(t)
		r.claude(bdW1, concatRows(work(10, 20), work(40, 50), work(80, 90))...)
		r.ask(10, "O1-001", "W1", bdW1)
		r.done(20, "W1-001", "O1-001")
		r.ask(22, "O1-101", "A1", bdA1, "reviews=~O1-001")
		// 结论 30 秒登记，修复 40 秒派出，回报 45 秒才送达。
		report := []string{"responds_to=~O1-101", "status=DONE"}
		r.add(r.row(30, "A1-001", "O1", "NOT_SENT", report...))
		r.ask(40, "O1-002", "W1", bdW1)
		r.add(r.row(45, "A1-001", "O1", "SENT", report...))
		r.body("A1-001", "```nakama-evidence\n"+`{"id":"x","result":"fail","env":"review"}`+"\n```\n")
		r.done(50, "W1-002", "O1-002")
		r.ask(52, "O1-102", "A1", bdA1, "reviews=~O1-002")
		r.done(60, "A1-002", "O1-102")
		r.body("A1-002", "```nakama-evidence\n"+`{"id":"x","result":"pass","env":"review"}`+"\n```\n")
		r.ask(80, "O1-003", "W1", bdW1)
		r.done(90, "W1-003", "O1-003")
		b := r.breakdown()
		eq(t, fmt.Sprint(b.Execution, b.Repair), "20 10", "执行与修复")
	})
	t.Run("BLOCKED 恢复并 DONE 后不算", func(t *testing.T) {
		r := roundEnv(t)
		r.claude(bdW1, concatRows(work(10, 20), work(30, 40), work(50, 60))...)
		r.ask(10, "O1-001", "W1", bdW1)
		r.add(r.row(20, "W1-001", "O1", "SENT", "responds_to=~O1-001", "status=BLOCKED", "handoff=hO1-001"))
		r.ask(30, "O1-002", "W1", bdW1, "resumes=~W1-001", "execution_request=~O1-001", "handoff=hO1-001")
		r.add(r.row(40, "W1-002", "O1", "SENT", "responds_to=~O1-001", "status=DONE", "handoff=hO1-001", "resume_req=~O1-002", "resumes=~W1-001"))
		r.ask(50, "O1-003", "W1", bdW1)
		r.done(60, "W1-003", "O1-003")
		eq(t, r.breakdown().Repair, int64(0), "修复")
	})
	t.Run("别人在执行时的修复另列", func(t *testing.T) {
		r := roundEnv(t)
		r.claude(bdW1, concatRows(work(10, 20), work(50, 90))...)
		r.claude(bdW2, work(60, 80)...)
		r.claude(bdA1, work(20, 40)...)
		r.ask(10, "O1-001", "W1", bdW1)
		r.done(20, "W1-001", "O1-001")
		r.ask(20, "O1-002", "A1", bdA1, "reviews=~O1-001")
		r.done(40, "A1-001", "O1-002")
		r.body("A1-001", "```nakama-evidence\n"+`{"id":"x","result":"fail","env":"review"}`+"\n```\n")
		r.ask(50, "O1-003", "W1", bdW1)
		r.ask(60, "O1-004", "W2", bdW2)
		r.done(80, "W2-001", "O1-004")
		r.done(90, "W1-002", "O1-003")
		b := r.breakdown()
		eq(t, fmt.Sprint(b.Execution, b.Repair, b.ExecutionWithRepair), "30 20 20", "另列")
		has(t, r.mustRun("report", "--team", r.id, "--task", "op"), "执行与修复同时 20s", "文本")
	})
}

func TestBreakdownEstimatedEngine(t *testing.T) {
	r := roundEnv(t)
	m := r.row(10, "O1-001", "W1", "SENT", "reply=async", "handoff=hO1-001")
	m.Target = ident("agy", "s")
	r.add(m)
	r.done(60, "W1-001", "O1-001")
	b := r.breakdown()
	eq(t, classes(b), "50 0 0 0 0 0", "按在途估算")
	eq(t, strings.Join(b.Estimated, ","), "W1", "标注")
	text := r.mustRun("report", "--team", r.id, "--task", "op")
	has(t, text, "按请求在途估算：W1", "文本标注")
	has(t, text, "Owner 停下后等到用户发言", "文案")
}

func TestBreakdownHistory(t *testing.T) {
	e, id, _ := histEnv(t, "pass")
	other := historyEntry{Schema: historySchema, Team: "elsewhere", Task: "secret-task"}
	repo := "0000"
	other.Repo = &repo
	show := func(args ...string) string { return e.mustRun(append([]string{"report", "--history"}, args...)...) }
	// 零条。
	t.Chdir(e.proj)
	has(t, show("--repo"), "还没有历史小结", "零条")

	snapGit(t, e.proj, "init", "-q")
	e.mustRun("clean", "--team", id, "--task", "op", "--yes")
	entries, bad := history(t)
	eq(t, fmt.Sprint(len(entries), bad), "1 0", "一条")
	b := entries[0].Breakdown
	if b == nil {
		t.Fatal("历史里应有拆分")
	}
	eq(t, b.Execution+b.Repair+b.Review+b.WaitingUser+b.WaitingMember+b.Other, b.Total, "各类相加等于总时长")
	has(t, show("--repo"), "/op", "本仓库一条")

	line, err := json.Marshal(other)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(historyPath(), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.Write(append(line, '\n'))
	f.Close()
	// 两条：不带开关照旧全列，带开关看不到另一项目。
	has(t, show(), "secret-task", "不带开关")
	has(t, show(), "耗时拆分", "文本带拆分")
	hasNot(t, show("--repo"), "secret-task", "另一项目")
	hasNot(t, show("--repo", "--json"), "secret-task", "另一项目 JSON")
	has(t, show("--repo"), "/op", "本仓库仍在")
	// 取不到仓库标识时什么都不给。
	t.Chdir(t.TempDir())
	hasNot(t, show("--repo", "--json"), `"task":`, "不在仓库里")
	has(t, e.mustFail("report", "--team", id, "--repo"), "只能与 --history 一起使用", "单独用")

	// 旧结构读新行不算坏行；旧版本写的行照读。
	var old struct {
		Schema int    `json:"schema"`
		Team   string `json:"team"`
		Task   string `json:"task"`
	}
	data, err := os.ReadFile(historyPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if err := json.Unmarshal([]byte(l), &old); err != nil || old.Schema != historySchema {
			t.Fatalf("%v %s", err, l)
		}
	}
	os.WriteFile(historyPath(), []byte(`{"schema":1,"team":"x","task":"old"}`+"\n"), 0o600)
	entries, bad = history(t)
	eq(t, fmt.Sprint(len(entries), bad, entries[0].Breakdown == nil), "1 0 true", "旧行")
	has(t, show(), "x/old", "旧行可列")
}

func TestSpanSet(t *testing.T) {
	at := func(a, b int) timeRange {
		return timeRange{reportBase.Add(time.Duration(a) * time.Second), reportBase.Add(time.Duration(b) * time.Second)}
	}
	show := func(s spanSet) string {
		var out []string
		for _, x := range s {
			out = append(out, fmt.Sprintf("%d-%d", int(x.from.Sub(reportBase).Seconds()), int(x.to.Sub(reportBase).Seconds())))
		}
		return strings.Join(out, " ")
	}
	a := spans(at(0, 10), at(5, 20), at(30, 40), at(50, 45), at(60, 60))
	eq(t, show(a), "0-20 30-40", "归一")
	b := spans(at(2, 4), at(8, 35))
	eq(t, show(a.intersect(b)), "2-4 8-20 30-35", "交")
	eq(t, show(a.minus(b)), "0-2 4-8 35-40", "差")
	eq(t, show(a.union(b)), "0-40", "并")
}

func TestFindingsWaits(t *testing.T) {
	r := newReportEnv(t)
	// 交接 650 秒后送审；DONE 后 40 秒审查请求才送达，登记早于 DONE。
	r.handoff(0, "O1-001", "W1", "SENT")
	// 在途时的补充：刚好十分钟才送到、差一秒、一直没送到、被 hook 拦下。
	r.add(r.row(1, "O1-002", "W1", "NOT_SENT", "reply=async"), r.row(1, "O1-003", "W1", "NOT_SENT", "reply=async"))
	r.add(r.row(2, "O1-004", "W1", "NOT_SENT", "reply=async"))
	blocked := r.row(3, "O1-005", "W1", "NOT_SENT", "reply=async")
	blocked.Note = noteHookBlocked
	r.add(blocked)
	// 设计咨询和不是 Owner 发的请求不算在途审查。
	r.add(r.row(30, "O1-011", "A2", "SENT", "reply=async"))
	r.reply(200, "A2-001", "O1-011", "DONE")
	r.add(r.row(210, "W2-009", "A2", "SENT", "reply=async", "reviews=~O1-001"))
	r.reply(300, "A2-002", "W2-009", "DONE")
	r.add(r.row(600, "O1-003", "W1", "SENT", "reply=async"), r.row(601, "O1-002", "W1", "SENT", "reply=async"))
	r.add(r.row(605, "O1-006", "A1", "NOT_SENT", "reply=async", "reviews=~O1-001"))
	r.reply(610, "W1-001", "O1-001", "DONE")
	r.add(r.row(650, "O1-006", "A1", "SENT", "reply=async", "reviews=~O1-001"))
	r.reply(660, "A1-001", "O1-006", "DONE")
	// 从未送审：一份 DONE，一份还在做；DONE 那份之后有 30 秒别的审查在途。
	r.handoff(700, "O1-007", "W1", "SENT")
	r.reply(710, "W1-002", "O1-007", "DONE")
	r.add(r.row(720, "O1-008", "A1", "SENT", "reply=async", "reviews=~O1-000"))
	r.reply(750, "A1-002", "O1-008", "DONE")
	r.handoff(800, "O1-009", "W2", "SENT")
	// 交接之外、没有在途执行时发的消息不算。
	r.add(r.row(801, "O1-010", "W1", "NOT_SENT", "reply=async"))

	f, text := r.findings()
	show := func(p *int64) string { return num(p) }
	var delays, late, never []string
	for _, x := range f.ReviewDelays {
		delays = append(delays, strings.Join([]string{x.Req, x.Review, fmt.Sprint(x.Done), show(x.ToReview), show(x.DoneToReview), show(x.Unwatched)}, " "))
	}
	for _, x := range f.Late {
		late = append(late, x.Req+" "+show(x.Seconds)+" "+x.Note)
	}
	for _, x := range f.Undelivered {
		never = append(never, x.Req+" "+x.Note)
	}
	eq(t, strings.Join(delays, ";"), "op/O1-001 op/O1-006 true 650 40 650;op/O1-007  true null null 71;op/O1-009  false null null null", "送审")
	eq(t, strings.Join(late, ";"), "op/O1-002 600 ", "迟到")
	eq(t, strings.Join(never, ";"), "op/O1-004 ;op/O1-005 hook_blocked", "没送到")
	for _, want := range []string{"补充消息迟到", "补充消息从未送达", "执行交接送达到首次送审", "尚未送审", "从未送审", "DONE 后"} {
		has(t, text, want, "文本")
	}
}

func TestBreakdownCodexTurns(t *testing.T) {
	event := func(sec int, kind string) string {
		return `{"type":"event_msg","timestamp":"` + stamp(sec) + `","payload":{"type":"` + kind + `"}}`
	}
	r := roundEnv(t)
	r.codex(bdW1, event(10, "task_started"), event(20, "task_complete"), event(30, "task_started"), event(35, "turn_aborted"))
	m := r.row(10, "O1-001", "W1", "SENT", "reply=async", "handoff=hO1-001")
	m.Target = ident("codex", bdW1)
	r.add(m)
	r.done(50, "W1-001", "O1-001")
	eq(t, classes(r.breakdown()), "15 0 0 0 0 25", "分类")
}

func TestScanActivityOpenTurn(t *testing.T) {
	r := roundEnv(t)
	at := func(sec int) time.Time { return reportBase.Add(time.Duration(sec) * time.Second) }
	for name, c := range map[string]struct {
		lines   []string
		ongoing bool
		to      int
	}{
		"工具返回后还没结束": {[]string{prompt(10, "go"), toolUse(11, "t", "Bash"), toolDone(20, "t", "{}")}, true, 60},
		"请求已不在途":    {[]string{prompt(10, "go"), toolUse(11, "t", "Bash"), toolDone(20, "t", "{}")}, false, 20},
		"正常结束":      {work(10, 20), true, 20},
		"中断":        {[]string{prompt(10, "go"), toolUse(11, "t", "Bash"), prompt(20, "[Request interrupted by user]")}, true, 20},
	} {
		t.Run(name, func(t *testing.T) {
			r.claude(bdW1, c.lines...)
			act, err := scanActivity("claude", filepath.Join(r.claudeDir, "projects", "p", bdW1+".jsonl"), timeRange{at(0), at(60)}, c.ongoing, false)
			if err != nil {
				t.Fatal(err)
			}
			got := act.turnSpans()
			eq(t, len(got), 1, "轮次")
			eq(t, int(got[0].to.Sub(reportBase).Seconds()), c.to, "终点")
		})
	}
}

// 记录损坏的成员，读出来的轮次也不可信；别的成员照常。
func TestBreakdownMissingRecordIsOther(t *testing.T) {
	r := roundEnv(t)
	broken := concatRows(work(10, 20), []string{"{坏行"}, work(30, 40))
	r.claude(bdW1, broken...)
	r.claude(bdA1, broken...)
	r.claude(bdW2, work(40, 50)...)
	r.ask(10, "O1-001", "W1", bdW1)
	r.ask(10, "O1-002", "A1", bdA1, "reviews=~O1-001")
	r.ask(40, "O1-003", "W2", bdW2)
	r.done(50, "W2-001", "O1-003")
	r.done(60, "A1-001", "O1-002")
	r.done(60, "W1-001", "O1-001")
	b := r.breakdown()
	eq(t, classes(b), "10 0 0 0 0 40", "分类")
	eq(t, strings.Join(b.Unreadable, ","), "A1,O1,W1", "列出")
}

func TestBreakdownReplacedSessionOpenTurn(t *testing.T) {
	// 旧会话在工具执行中被杀，没留结束记录；请求一直在途，执行秒数不随当前时间变。
	run := func(t *testing.T, replaced bool) timeBreakdown {
		r := roundEnv(t)
		r.claude(bdW1, prompt(10, "go"), toolUse(11, "t", "Bash"))
		r.ask(10, "O1-001", "W1", bdW1)
		if replaced {
			r.claude(bdW2, work(40, 50)...)
			r.ask(40, "O1-002", "W1", bdW2)
		}
		return r.breakdown()
	}
	t.Run("换过会话停在最后一条记录", func(t *testing.T) { eq(t, run(t, true).Execution, int64(11), "执行") })
	t.Run("没换会话延到当前", func(t *testing.T) {
		b := run(t, false)
		eq(t, b.Execution, b.Total, "执行")
	})
}

func TestBreakdownMissingNotEstimated(t *testing.T) {
	r := roundEnv(t)
	m := r.row(10, "O1-001", "W1", "SENT", "reply=async", "handoff=hO1-001")
	m.Target = ident("agy", "s")
	r.add(m)
	r.done(20, "W1-001", "O1-001")
	r.ask(30, "O1-002", "W1", bdW1) // 没有会话记录
	r.done(40, "W1-002", "O1-002")
	b := r.breakdown()
	eq(t, strings.Join(b.Estimated, ","), "", "估算名单")
	eq(t, strings.Join(b.Unreadable, ","), "O1,W1", "缺失名单")
}

func TestBreakdownUnansweredQuestion(t *testing.T) {
	ask := []string{prompt(10, "go"), toolUse(20, "q", "AskUserQuestion")}
	run := func(t *testing.T, old []string, second bool) timeBreakdown {
		r := roundEnv(t)
		r.claude(bdW1, old...)
		r.ask(10, "O1-001", "W1", bdW1)
		if second {
			r.claude(bdW2, work(30, 60)...)
			r.ask(30, "O1-002", "W1", bdW2)
		}
		return r.breakdown()
	}
	answered := func(t *testing.T, b timeBreakdown) {
		eq(t, fmt.Sprint(b.Execution, b.WaitingUser), "40 0", "执行与等用户")
	}
	t.Run("换新会话继续干活", func(t *testing.T) { answered(t, run(t, ask, true)) })
	t.Run("接回原会话继续干活", func(t *testing.T) { answered(t, run(t, concatRows(ask, work(30, 60)), false)) })
	t.Run("仍在等答复算到当前", func(t *testing.T) {
		b := run(t, ask, false)
		eq(t, fmt.Sprint(b.Execution, b.WaitingUser), fmt.Sprint(10, b.Total-10), "执行与等用户")
	})
}

func TestBreakdownOwnerBadRecordIsUnused(t *testing.T) {
	r := roundEnv(t)
	r.claude(bdOwner, prompt(0, "go"), toolUse(10, "q", "AskUserQuestion"), "{坏行", toolDone(40, "q", `{}`), turnEnd(50))
	r.claude(bdW1, work(50, 60)...)
	r.ask(10, "O1-001", "W1", bdW1)
	r.done(60, "W1-001", "O1-001")
	b := r.breakdown()
	eq(t, fmt.Sprint(b.Execution, b.WaitingUser, b.OwnerHandling, b.Other), "10 0 0 40", "分类")
	eq(t, strings.Join(b.Unreadable, ","), "O1", "列出")
}

// 同一会话在别的项目目录下留着旧副本：一份读到了结束的轮次，旧副本里它不算没结束。
func TestBreakdownStaleSessionCopy(t *testing.T) {
	stale := func(r *reportEnv, lines ...string) {
		writeLines(r.t, filepath.Join(r.claudeDir, "projects", "old", bdW1+".jsonl"), lines...)
	}
	run := func(t *testing.T, full, old []string) timeBreakdown {
		r := roundEnv(t)
		r.claude(bdW1, full...)
		stale(r, old...)
		r.ask(10, "O1-001", "W1", bdW1)
		return r.breakdown()
	}
	cut := []string{prompt(10, "go"), toolUse(11, "t", "Bash")}
	t.Run("按读到结束的那份算", func(t *testing.T) { eq(t, run(t, work(10, 30), cut).Execution, int64(20), "执行") })
	t.Run("旧副本里未答复的提问一起丢", func(t *testing.T) {
		q := []string{prompt(10, "go"), toolUse(11, "q", "AskUserQuestion")}
		b := run(t, concatRows(q, []string{toolDone(12, "q", `{}`), turnEnd(30)}), q)
		eq(t, fmt.Sprint(b.Execution, b.WaitingUser), "19 1", "执行与等用户")
	})
	t.Run("旧副本里没结束的后台任务一起丢", func(t *testing.T) {
		launched := []string{prompt(10, "go"), toolUse(11, "b", "Bash"), toolDone(12, "b", `{"backgroundTaskId":"bg"}`)}
		r := roundEnv(t)
		r.claude(bdOwner, prompt(40, "go"), toolUse(40, "a", "AskUserQuestion"), toolDone(50, "a", `{}`), turnEnd(50))
		r.claude(bdW1, concatRows(launched, []string{notified(20, "bg"), turnEnd(30)})...)
		stale(r, launched...)
		r.ask(10, "O1-001", "W1", bdW1)
		eq(t, r.breakdown().WaitingUser, int64(10), "等用户")
	})
	t.Run("两份都没结束照常延长", func(t *testing.T) {
		b := run(t, cut, cut)
		eq(t, b.Execution, b.Total, "执行")
	})
	t.Run("别的会话同一秒开始不合并", func(t *testing.T) {
		r := roundEnv(t)
		r.claude(bdW1, cut...)
		r.claude(bdW2, work(10, 20)...)
		r.ask(10, "O1-001", "W1", bdW1)
		r.ask(10, "O1-002", "W1", bdW2)
		b := r.breakdown()
		eq(t, b.Execution, b.Total, "执行")
	})
}
