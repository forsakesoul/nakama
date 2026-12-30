package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBackgroundWork(t *testing.T) {
	since := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	now := since.Add(time.Hour)
	ms := func(d time.Duration) int64 { return now.Add(d).UnixMilli() }
	call := func(id, name, input, result string) string {
		return fmt.Sprintf(`{"type":"assistant","timestamp":"2026-01-01T12:00:01Z","message":{"content":[{"type":"tool_use","id":%q,"name":%q,"input":%s}]}}`, id, name, input) + "\n" +
			fmt.Sprintf(`{"type":"user","timestamp":"2026-01-01T12:00:02Z","message":{"content":[{"type":"tool_result","tool_use_id":%q}]},"toolUseResult":%s}`, id, result) + "\n"
	}
	note := func(id, status string) string {
		return fmt.Sprintf(`{"type":"user","timestamp":"2026-01-01T12:00:03Z","origin":{"kind":"task-notification"},"message":{"content":"<task-notification>\n<task-id>%s</task-id>\n<status>%s</status>\n<summary>x</summary>\n</task-notification>"}}`, id, status) + "\n"
	}
	bash := call("u1", "Bash", "{}", `{"backgroundTaskId":"b1"}`)
	once := func(due int64) string {
		return call("c1", "CronCreate", `{"cron":"5 12 1 1 *","recurring":false}`, fmt.Sprintf(`{"id":"j1","recurring":false,"durable":false,"nextFireAt":%d}`, due))
	}
	wake := func(due int64) string {
		return call("w1", "ScheduleWakeup", "{}", fmt.Sprintf(`{"scheduledFor":%d}`, due))
	}
	cases := []struct {
		name, log string
		open      []string
		unknown   bool
	}{
		{"后台命令未结束", bash, []string{"Bash b1"}, false},
		{"完成通知", bash + note("b1", "completed"), nil, false},
		{"排队通知", bash + `{"type":"attachment","attachment":{"type":"queued_command","prompt":"<task-notification>\n<task-id>b1</task-id>\n<status>failed</status>\n"}}` + "\n", nil, false},
		{"非终态", bash + note("b1", "running"), []string{"Bash b1"}, false},
		{"用户引用的通知不算", bash + `{"type":"user","timestamp":"2026-01-01T12:00:03Z","message":{"content":"<task-notification>\n<task-id>b1</task-id>\n<status>completed</status>"}}` + "\n", []string{"Bash b1"}, false},
		{"TaskStop", bash + call("u2", "TaskStop", "{}", `{"task_id":"b1","message":"ok"}`), nil, false},
		{"进程启动前的不算", strings.ReplaceAll(bash, "2026-01-01T12", "2026-01-01T11"), nil, false},
		{"异步子代理", call("u1", "Agent", "{}", `{"isAsync":true,"status":"async_launched","agentId":"a1"}`), []string{"Agent a1"}, false},
		{"同步子代理", call("u1", "Agent", "{}", `{"status":"completed","agentId":"a1"}`), nil, false},
		{"Monitor", call("u1", "Monitor", "{}", `{"taskId":"m1","timeoutMs":1,"persistent":true}`), []string{"Monitor m1"}, false},
		{"Workflow", call("u1", "Workflow", "{}", `{"taskId":"f1","status":"async_launched"}`), []string{"Workflow f1"}, false},
		{"续跑子代理", call("u1", "SendMessage", "{}", `{"success":true,"resumedAgentId":"a1"}`), []string{"SendMessage a1"}, false},
		{"组内队友", call("u1", "Agent", "{}", `{"status":"teammate_spawned","teammate_id":"t1"}`), nil, true},
		{"认不出的异步", call("u1", "Other", "{}", `{"status":"remote_launched"}`), nil, true},
		{"TaskUpdate 不是后台", call("u1", "TaskUpdate", "{}", `{"success":true,"taskId":"1"}`), nil, false},
		{"循环定时", call("c1", "CronCreate", `{"cron":"*/5 * * * *"}`, `{"id":"j1","recurring":true,"nextFireAt":1}`), []string{"CronCreate j1"}, false},
		{"一次性未到", once(ms(time.Minute)), []string{"CronCreate j1"}, false},
		{"一次性刚过", once(ms(-time.Minute)), []string{"CronCreate j1"}, false},
		{"一次性已触发", once(ms(-6 * time.Minute)), nil, false},
		{"定时已删", once(ms(time.Minute)) + call("c2", "CronDelete", "{}", `{"id":"j1"}`), nil, false},
		{"唤醒未到", wake(ms(time.Minute)), []string{"ScheduleWakeup"}, false},
		{"唤醒已过", wake(ms(-time.Second)), nil, false},
		{"唤醒停止", wake(ms(time.Minute)) + call("w2", "ScheduleWakeup", "{}", `{"stopped":true,"scheduledFor":0}`), nil, false},
		{"坏行", "{oops\n", nil, true},
		{"截断", strings.TrimSuffix(bash, "\n"), nil, true},
	}
	for _, c := range cases {
		open, err := backgroundWork(strings.NewReader(c.log), since, now)
		if (err != nil) != c.unknown || !c.unknown && !slices.Equal(open, c.open) {
			t.Errorf("%s：open=%v err=%v", c.name, open, err)
		}
	}
}

func TestShellDescendant(t *testing.T) {
	rows := []procRow{{3, 2, "zsh -c source /x/shell-snapshots/a.sh"}, {2, 1, "node"}}
	eq(t, shellDescendant(rows, 1), true, "孙进程")
	eq(t, shellDescendant(rows, 9), false, "无关进程")
}

func TestWakeRetarget(t *testing.T) {
	id := func(term, sess string) Ident {
		return Ident{TerminalID: term, PaneID: "p", Kind: "claude", Session: sess}
	}
	step := func(old, new Ident, confirm ...string) RebindRecord {
		return RebindRecord{Result: "committed", Confirm: confirm, Steps: []RebindStep{{Role: "W1", Old: old, New: new}}}
	}
	team := &Team{Rebinds: []RebindRecord{step(id("a", "s"), id("b", "s"), wakeConfirm), step(id("b", "s"), id("c", "s"), wakeConfirm)}}
	got, ok := wakeRetarget(team, "W1", id("a", "s"))
	eq(t, ok && got == id("c", "s"), true, "逐条相连")
	_, ok = wakeRetarget(team, "W2", id("a", "s"))
	eq(t, ok, false, "别的成员")
	team.Rebinds = []RebindRecord{step(id("a", "s"), id("b", "s"), "W1:session"), step(id("a", "s"), id("b", "t"), wakeConfirm)}
	_, ok = wakeRetarget(team, "W1", id("a", "s"))
	eq(t, ok, false, "非 wake 记录与换会话都不接")
}
