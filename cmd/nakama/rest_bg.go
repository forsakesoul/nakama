package main

// 收起前的后台工作检测：引擎进程一退出，它起的后台命令、子代理、Monitor 与定时任务都会丢。
// 只看当前进程启动之后的记录（Claude Code 2.1.354 的格式）；记录缺失、截断、有坏行或出现认不出的异步形式一律拒绝。

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

type bgEntry struct {
	Type      string          `json:"type"`
	Timestamp string          `json:"timestamp"`
	Operation string          `json:"operation"`
	Content   json.RawMessage `json:"content"`
	Message   struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	ToolUseResult json.RawMessage `json:"toolUseResult"`
	Origin        struct {
		Kind string `json:"kind"`
	} `json:"origin"`
	Attachment struct {
		Type   string          `json:"type"`
		Prompt json.RawMessage `json:"prompt"`
	} `json:"attachment"`
}

type bgBlock struct {
	Type    string         `json:"type"`
	ID      string         `json:"id"`
	Name    string         `json:"name"`
	Input   map[string]any `json:"input"`
	UseID   string         `json:"tool_use_id"`
	IsError bool           `json:"is_error"`
}

const taskNotification = "<task-notification>"

var (
	taskIDTag     = regexp.MustCompile(`<task-id>([^<]+)</task-id>`)
	taskStatusTag = regexp.MustCompile(`<status>([a-z_]+)</status>`)
	// 这几种状态之后任务不会再产生任何事情。
	terminalStatus = []string{"completed", "failed", "killed", "stopped", "cancelled"}
	// 一次性且分、时、日、月都固定的 cron：只有它能按计划时刻判定已触发。
	fixedCron = regexp.MustCompile(`^\d+ \d+ \d+ \d+ \S+$`)
)

// cronFiredAfter：一次性任务过了计划时刻这么久即算已触发。
const cronFiredAfter = 5 * time.Minute

type bgScan struct {
	names  map[string]bgBlock
	tasks  map[string]string // 任务 id -> 工具名；找到终态即删除
	crons  map[string]time.Time
	wakeup time.Time
}

// backgroundWork 读会话记录，返回 since 之后起、到现在仍在的后台工作；err 表示判断不了。纯函数。
func backgroundWork(r io.Reader, since, now time.Time) ([]string, error) {
	s := &bgScan{names: map[string]bgBlock{}, tasks: map[string]string{}, crons: map[string]time.Time{}}
	br := bufio.NewReaderSize(r, 1<<20)
	for line := 1; ; line++ {
		raw, err := br.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if len(raw) > 0 {
			if raw[len(raw)-1] != '\n' {
				return nil, fmt.Errorf("line %d: truncated", line)
			}
			if len(bytes.TrimSpace(raw)) > 0 {
				if err := s.line(raw, since); err != nil {
					return nil, fmt.Errorf("line %d: %w", line, err)
				}
			}
		}
		if err != nil {
			break
		}
	}
	var open []string
	for id, tool := range s.tasks {
		open = append(open, tool+" "+id)
	}
	for id, due := range s.crons {
		if due.IsZero() || now.Sub(due) <= cronFiredAfter {
			open = append(open, "CronCreate "+id)
		}
	}
	if s.wakeup.After(now) {
		open = append(open, "ScheduleWakeup")
	}
	sort.Strings(open)
	return open, nil
}

func (s *bgScan) line(raw []byte, since time.Time) error {
	var e bgEntry
	if err := json.Unmarshal(raw, &e); err != nil {
		return err
	}
	var blocks []bgBlock
	_ = json.Unmarshal(e.Message.Content, &blocks) // 字符串正文没有工具块
	for _, b := range blocks {
		if b.Type == "tool_use" {
			s.names[b.ID] = b
		}
	}
	// 只认引擎自己写的通知：用户消息和工具输出里引用同样的标签不算。
	switch {
	case e.Type == "user" && e.Origin.Kind == "task-notification":
		s.notification(e.Message.Content)
	case e.Type == "attachment" && e.Attachment.Type == "queued_command":
		s.notification(e.Attachment.Prompt)
	case e.Type == "queue-operation":
		s.notification(e.Content)
	}
	var result map[string]any
	if json.Unmarshal(e.ToolUseResult, &result) != nil || result == nil {
		// 读不出结果的定时任务调用判断不了建没建、删没删。
		for _, b := range blocks {
			if b.Type == "tool_result" && !b.IsError && s.names[b.UseID].Name == "CronCreate" {
				return errors.New("CronCreate: unreadable result")
			}
		}
		return nil
	}
	at, err := time.Parse(time.RFC3339, e.Timestamp)
	if err != nil {
		return errors.New("tool result without timestamp")
	}
	if at.Before(since) {
		return s.durable(blocks, result)
	}
	for _, b := range blocks {
		if b.Type != "tool_result" || b.IsError {
			continue
		}
		use, ok := s.names[b.UseID]
		if !ok {
			return errors.New("tool result without tool use")
		}
		return s.result(use, result)
	}
	return nil
}

// durable 记上一代进程建的持久定时任务：它们重启后仍然有效。创建、删除、是否持久判断不了的都当仍有效。
func (s *bgScan) durable(blocks []bgBlock, r map[string]any) error {
	id, _ := r["id"].(string)
	for _, b := range blocks {
		if b.Type != "tool_result" || b.IsError {
			continue
		}
		switch s.names[b.UseID].Name {
		case "CronCreate":
			if r["durable"] == false {
				continue
			}
			if id == "" {
				return errors.New("CronCreate: result without id")
			}
			s.crons[id] = time.Time{}
		case "CronDelete":
			delete(s.crons, id)
		}
	}
	return nil
}

func (s *bgScan) notification(raw json.RawMessage) {
	var text string
	if json.Unmarshal(raw, &text) != nil || !strings.HasPrefix(text, taskNotification) {
		return
	}
	head, body := text, ""
	if i := strings.Index(text, "<summary>"); i >= 0 {
		head, body = text[:i], text[i:]
	}
	id := taskIDTag.FindStringSubmatch(head)
	if id == nil {
		return
	}
	status := taskStatusTag.FindStringSubmatch(head)
	if status != nil && slices.Contains(terminalStatus, status[1]) || strings.Contains(body, "<event>[Monitor timed out") {
		delete(s.tasks, id[1])
	}
}

func (s *bgScan) result(use bgBlock, r map[string]any) error {
	str := func(k string) string { v, _ := r[k].(string); return v }
	// start 登记一个返回了任务 id 的异步调用；拿不到 id 就无从确认它结束。
	start := func(keys ...string) error {
		for _, k := range keys {
			if id := str(k); id != "" {
				s.tasks[id] = use.Name
				return nil
			}
		}
		return fmt.Errorf("%s: async result without task id", use.Name)
	}
	// 认不出的派生状态（如组内队友）无从确认它何时结束。
	if status := str("status"); strings.HasSuffix(status, "_spawned") {
		return fmt.Errorf("%s: unrecognized status %s", use.Name, status)
	}
	async := r["isAsync"] == true || strings.HasSuffix(str("status"), "_launched")
	switch use.Name {
	case "TaskStop", "KillShell":
		delete(s.tasks, str("task_id"))
		delete(s.tasks, str("shell_id"))
		return nil
	case "CronCreate":
		id := str("id")
		if id == "" {
			return errors.New("CronCreate: result without id")
		}
		var due time.Time // 零值表示一直在
		cron, _ := use.Input["cron"].(string)
		if next, ok := r["nextFireAt"].(float64); ok && r["recurring"] == false && r["durable"] != true && fixedCron.MatchString(cron) {
			due = time.UnixMilli(int64(next))
		}
		s.crons[id] = due
		return nil
	case "CronDelete":
		delete(s.crons, str("id"))
		return nil
	case "ScheduleWakeup":
		at, ok := r["scheduledFor"].(float64)
		switch {
		case r["stopped"] == true:
			s.wakeup = time.Time{}
		case ok && at > 0:
			s.wakeup = time.UnixMilli(int64(at))
		default:
			return errors.New("ScheduleWakeup: unrecognized result")
		}
		return nil
	case "Monitor", "Workflow":
		return start("taskId")
	case "SendMessage":
		if str("resumedAgentId") != "" {
			return start("resumedAgentId")
		}
	}
	switch {
	case str("backgroundTaskId") != "":
		return start("backgroundTaskId")
	case async:
		return start("agentId", "taskId")
	}
	return nil
}

// ---- 进程侧证据 ----

type procRow struct {
	pid, ppid int
	command   string
}

// listProcesses 可替换：测试不得依赖本机真实进程。
var listProcesses = func() ([]procRow, error) {
	out, err := exec.Command("ps", "-A", "-ww", "-o", "pid=,ppid=,command=").Output()
	if err != nil {
		return nil, err
	}
	var rows []procRow
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		pid, e1 := strconv.Atoi(f[0])
		ppid, e2 := strconv.Atoi(f[1])
		if e1 == nil && e2 == nil {
			rows = append(rows, procRow{pid, ppid, strings.Join(f[2:], " ")})
		}
	}
	return rows, nil
}

// shellDescendant 报告 pid 的后代里是否有 Claude 起的命令 shell（参数含 shell-snapshots）。
func shellDescendant(rows []procRow, pid int) bool {
	under := map[int]bool{pid: true}
	for changed := true; changed; {
		changed = false
		for _, p := range rows {
			if under[p.ppid] && !under[p.pid] {
				under[p.pid], changed = true, true
				if strings.Contains(p.command, "shell-snapshots") {
					return true
				}
			}
		}
	}
	return false
}

// backgroundBlocker 核对成员当前引擎进程的后台工作；任何一步读不到都拒绝。
func (a *app) backgroundBlocker(r *Role) error {
	unknown := func(why any) error {
		return refuse("background_unknown", L("无法确认有没有后台工作（%v）。"), why)
	}
	host, ok := a.rt.(rex.Runtime)
	if !ok {
		return unknown("runtime")
	}
	pid, ok := host.AgentPID(string(r.Pane))
	if !ok {
		return unknown("pid")
	}
	_, started, ok := claudeSessionRecord(pid, r.Identity.Session, time.Now())
	if !ok {
		return unknown("sessions/" + strconv.Itoa(pid) + ".json")
	}
	path, _, why := sessionTranscript("claude", r.Identity.Session)
	if why != "" {
		return unknown(why)
	}
	f, err := os.Open(path)
	if err != nil {
		return unknown(err)
	}
	defer f.Close()
	open, err := backgroundWork(f, started, time.Now())
	if err != nil {
		return unknown(err)
	}
	if len(open) > 0 {
		return refuse("background_work", L("还有后台工作或定时任务：%s。"), strings.Join(open, ", "))
	}
	rows, err := listProcesses()
	if err != nil {
		return unknown(err)
	}
	if shellDescendant(rows, pid) {
		return refuse("background_work", L("还有后台工作或定时任务：%s。"), "shell")
	}
	return nil
}
