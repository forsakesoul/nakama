package main

// Claude Code 停在提示符、后台还有命令时，会话登记的 status 是 shell，Rex 仍报 working。
// 这里是放开投递与显示标记的唯一判断，读不到或对不上一律按忙。

import (
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// claudeStatus 读引擎进程 pid 登记的会话状态与状态时刻。只认 Rex 解析会话时用的那个配置目录里的那一份。
func claudeStatus(g engine, pid int, session string, now time.Time) (status string, since time.Time, ok bool) {
	if g.kind() != "claude" || pid <= 0 || session == "" {
		return "", time.Time{}, false
	}
	o, started, ok := claudeSessionRecord(pid, session, now)
	if !ok {
		return "", time.Time{}, false
	}
	status, _ = field[string](o, "status")
	since, ok = jsonTime(o, "statusUpdatedAt", now)
	if !ok || since.Before(started) {
		return "", time.Time{}, false
	}
	// 状态写下之后又收到过提示：记录落后于实际。
	if _, has := o["promptedAt"]; has && status == "shell" {
		if at, ok := jsonTime(o, "promptedAt", now); !ok || at.After(since) {
			return "", time.Time{}, false
		}
	}
	return status, since, true
}

func atPrompt(r *Role, pid int, session string) bool {
	g, ok := parseEngine(r.Engine)
	if !ok {
		return false
	}
	status, _, ok := claudeStatus(g, pid, session, time.Now())
	return ok && status == "shell"
}

// shellIdle 报告这条观测是否停在提示符、只剩后台命令。id 是已核实的身份；
// 没有唯一的会话记录文件就无从确认送达，同样按忙。
func shellIdle(r *Role, o runtime.Agent, id Ident, globs *globCache) bool {
	return shellMark(r, o, id) && claudeRecord(r, id, globs) != ""
}

// shellMark 只读会话登记，不找记录文件：面板探测用它看有没有变化。
func shellMark(r *Role, o runtime.Agent, id Ident) bool {
	return o.Status == "working" && o.Kind == "claude" && id.Kind == "claude" &&
		(o.Session == "" || o.Session == id.Session) &&
		atPrompt(r, o.OwnerPID, id.Session)
}

func (a *app) rexShellIdle(r *Role, o runtime.Agent, id Ident) bool {
	_, ok := a.rt.(rex.Runtime)
	return ok && shellIdle(r, o, id, a.globs)
}

// shellWake 供等待中的本地唤醒：宿主不会为 busy 变 shell 发出任何变化。
func (a *app) shellWake(r *Role, o runtime.Agent, id Ident) func() bool {
	if _, ok := a.rt.(rex.Runtime); !ok || o.Kind != "claude" {
		return nil
	}
	return func() bool { return shellIdle(r, o, id, nil) }
}

// backgroundSubmit 是从 shell 准入时的提交选项。pid 是准入时的引擎进程，probe 须在提交前取好。
func backgroundSubmit(r *Role, session string, pid int, probe *hookProbe) *runtime.Background {
	g, _ := parseEngine(r.Engine)
	var admitted time.Time
	return &runtime.Background{
		PID: pid,
		Admit: func() bool {
			status, since, ok := claudeStatus(g, pid, session, time.Now())
			admitted = since
			return ok && status == "shell"
		},
		Evidence: probe.evidence,
		// 本条开始的那一轮结束：状态比准入时那一版新，且不再忙。
		Done: func() bool {
			status, since, ok := claudeStatus(g, pid, session, time.Now())
			return ok && (status == "shell" || status == "idle") && since.After(admitted)
		},
	}
}
