package main

// 投递后的会话记录核对（#261）：Claude 的 UserPromptSubmit hook 在宿主看到开始处理之后才可能拒绝输入，
// 只有会话记录能区分“已处理”和“被拒”。证据不足时一律维持原判定。

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const noteHookBlocked = "hook_blocked"

// hookProbeWait 是投递成功后等会话记录给出结论的上限；包级变量以便测试缩短。
var hookProbeWait = 30 * time.Second

var (
	pastedOpenRe = regexp.MustCompile(`\A<pasted_content(\s[^>]*)?>\n`)
	envConfigRe  = regexp.MustCompile(`(?m)^[ \t]*(?:export[ \t]+)?CLAUDE_CONFIG_DIR=(.*)$`)
)

// claudeConfigDirs 列出成员的会话记录可能所在的配置目录。发件进程的 CLAUDE_CONFIG_DIR 不一定是收件人的：
// ccenv 的 env 文件可以另指一个。
func claudeConfigDirs(g engine) []string {
	home := os.Getenv("HOME")
	dirs := []string{filepath.Join(home, ".claude")}
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		dirs = append(dirs, d)
	}
	if g.launcher != "ccenv" {
		return dirs
	}
	cfg, err := loadConfig()
	if err != nil {
		return dirs
	}
	file := cfg.ccEnvFile()
	if g.envProfile != "" {
		file = asStr(cfg.ccEnvFiles()[g.envProfile])
	}
	b, err := readAtMost(file, maxBody)
	if err != nil {
		return dirs
	}
	for _, m := range envConfigRe.FindAllStringSubmatch(string(b), -1) {
		v := strings.Trim(strings.TrimSpace(m[1]), `"'`)
		if rest, ok := strings.CutPrefix(v, "~/"); ok {
			v = filepath.Join(home, rest)
		}
		v = strings.NewReplacer("${HOME}", home, "$HOME", home).Replace(v)
		if filepath.IsAbs(v) && !strings.Contains(v, "$") {
			dirs = append(dirs, v)
		}
	}
	return dirs
}

// claudeRecord 返回成员当前会话唯一的记录文件；不是 cc/ccenv、找不到或不止一个时返回空串。
func claudeRecord(r *Role, id Ident, globs *globCache) string {
	g, ok := parseEngine(r.Engine)
	s := id.Session
	if !ok || g.kind() != "claude" || s == "" || strings.ContainsAny(s, `/\*?[`) {
		return ""
	}
	if bg, ok := claudeBgSession(s); ok {
		s = bg
	}
	found := map[string]bool{}
	for _, d := range claudeConfigDirs(g) {
		files := globs.find(filepath.Join(d, "projects", "*", s+".jsonl"))
		for _, f := range files {
			if real, err := filepath.EvalSymlinks(f); err == nil {
				found[real] = true
			}
		}
	}
	if len(found) != 1 {
		return ""
	}
	for f := range found {
		return f
	}
	return ""
}

// promptHead 是投递文本开头的消息头与正文路径，用来认出记录里的同一条消息。
type promptHead struct{ req, from, to, file string }

func parsePromptHead(text string) (promptHead, bool) {
	text = strings.TrimLeft(text, "\n")
	if m := pastedOpenRe.FindString(text); m != "" {
		text = text[len(m):]
	}
	lines := strings.SplitN(text, "\n", 4)
	if len(lines) < 3 || !strings.HasPrefix(lines[0], "[") {
		return promptHead{}, false
	}
	h := promptHead{}
	for _, kv := range strings.Fields(lines[1]) {
		switch k, v, _ := strings.Cut(kv, "="); k {
		case "req":
			h.req = v
		case "from":
			h.from = v
		case "to":
			h.to = v
		}
	}
	file, ok := strings.CutPrefix(lines[2], "file=")
	h.file = file
	return h, ok && h.req != "" && h.from != "" && h.to != "" && h.file != ""
}

type promptEvent struct {
	head    promptHead
	blocked bool
	at      time.Time
}

// parsePromptEvent 认两种记录：用户输入被接收，和被 hook 拒绝且没有保留。
// 结构化字段必须显式存在；工具结果、元信息与子代理里引用的同样文字不算。
func parsePromptEvent(line []byte) (promptEvent, bool) {
	var v struct {
		Type      string `json:"type"`
		Subtype   string `json:"subtype"`
		Timestamp string `json:"timestamp"`
		Meta      bool   `json:"isMeta"`
		Sidechain bool   `json:"isSidechain"`
		Content   json.RawMessage
		Ending    *struct {
			Ending *struct {
				Kind string `json:"kind"`
			} `json:"ending"`
			Kept *bool `json:"promptKept"`
		} `json:"promptSubmitEnding"`
		Message *struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &v) != nil || v.Meta || v.Sidechain {
		return promptEvent{}, false
	}
	var e promptEvent
	text := ""
	switch v.Type {
	case "system":
		x := v.Ending
		if v.Subtype != "informational" || x == nil || x.Ending == nil || x.Ending.Kind != "blocked_by_hook" || x.Kept == nil || *x.Kept {
			return promptEvent{}, false
		}
		var content string
		if json.Unmarshal(v.Content, &content) != nil {
			return promptEvent{}, false
		}
		_, after, ok := strings.Cut(content, "Original prompt: ")
		if !ok {
			return promptEvent{}, false
		}
		e.blocked, text = true, after
	case "user":
		if v.Message == nil || v.Message.Role != "user" {
			return promptEvent{}, false
		}
		if json.Unmarshal(v.Message.Content, &text) != nil {
			var parts []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if json.Unmarshal(v.Message.Content, &parts) != nil || len(parts) == 0 || parts[0].Type != "text" {
				return promptEvent{}, false
			}
			text = parts[0].Text
		}
	default:
		return promptEvent{}, false
	}
	head, ok := parsePromptHead(text)
	if !ok {
		return promptEvent{}, false
	}
	e.head = head
	e.at, _ = time.Parse(time.RFC3339, v.Timestamp)
	return e, true
}

// hookProbe 记下提交前记录文件的身份与末尾，之后只读新增的完整行。
type hookProbe struct {
	path string
	info os.FileInfo
	off  int64
	head promptHead
}

// newHookProbe 须在 Submit 之前调用；没有可靠基准时返回 nil。
func newHookProbe(r *Role, id Ident, text string) *hookProbe {
	head, ok := parsePromptHead(text)
	path := claudeRecord(r, id, nil)
	if !ok || path == "" {
		return nil
	}
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return nil
	}
	return &hookProbe{path: path, info: st, off: st.Size(), head: head}
}

// scan 读新增内容。done 表示不必再等：有了结论，或基准已经失效。
func (p *hookProbe) scan() (blocked, done bool) {
	f, err := os.Open(p.path)
	if err != nil {
		return false, true
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !os.SameFile(p.info, st) || st.Size() < p.off {
		return false, true
	}
	b, err := io.ReadAll(io.LimitReader(io.NewSectionReader(f, p.off, st.Size()-p.off), ctxTailBytes))
	if err != nil {
		return false, true
	}
	end := bytes.LastIndexByte(b, '\n') + 1
	if end == 0 {
		return false, len(b) == ctxTailBytes // 超长行读不完，放弃
	}
	p.off += int64(end)
	for _, line := range bytes.Split(b[:end], []byte("\n")) {
		if e, ok := parsePromptEvent(line); ok && e.head == p.head {
			return e.blocked, true
		}
	}
	return false, false
}

// rejected 等到有结论或 deadline；只有明确看到本条被拒绝才返回 true。至少读一次。
func (a *app) rejected(p *hookProbe, deadline time.Time) bool {
	for {
		blocked, done := p.scan()
		if done || a.interrupted() || !time.Now().Before(deadline) {
			return blocked
		}
		sleepFor(min(max(a.poll, 100*time.Millisecond), time.Until(deadline)))
	}
}

// notePaneSubmitted 标记补记的 SENT：被拒后由用户在收件人 pane 里按回车提交，Nakama 没有再投递。
const notePaneSubmitted = "pane_submitted"

// hookRejection 返回 req 最后一次真正提交被 hook 拒绝时的那一行；末行不是 NOT_SENT 返回 nil。
// 之后因输入框有草稿等原因记下的 NOT_SENT 没有提交过，不改变这个结论。
func hookRejection(rows []message, req string) *message {
	var hit, last *message
	for i := range rows {
		m := &rows[i]
		if m.Req != req {
			continue
		}
		last = m
		switch {
		case m.Delivery == "NOT_SENT" && m.Note == noteHookBlocked:
			hit = m
		case m.Delivery == "SENT" || m.Delivery == "SYNC" || m.Delivery == "UNKNOWN" && m.Note != "in-flight":
			hit = nil
		}
	}
	if hit == nil || last.Delivery != "NOT_SENT" || last.To != hit.To {
		return nil
	}
	return hit
}

// recordEvents 读记录末尾里可认的提交事件。
func recordEvents(path string) []promptEvent {
	if path == "" {
		return nil
	}
	tail, err := readTail(path, ctxTailBytes)
	if err != nil {
		return nil
	}
	var out []promptEvent
	for _, line := range bytes.Split(tail, []byte("\n")) {
		if e, ok := parsePromptEvent(line); ok {
			out = append(out, e)
		}
	}
	return out
}

// paneDelivered 报告被拒的消息之后是否由用户在收件人 pane 里提交了。只读；判断不了返回 false。
func (a *app) paneDelivered(t *Team, rows []message, req string) bool {
	hit := hookRejection(rows, req)
	if hit == nil {
		return false
	}
	tt, key, _ := a.recipient(t, hit.To)
	if tt == nil {
		return false
	}
	r := tt.role(key)
	if r == nil || r.Identity == nil {
		return false
	}
	at, err := time.Parse(time.RFC3339, hit.At)
	if err != nil {
		return false
	}
	head := promptHead{hit.Req, hit.From, hit.To, hit.File}
	rejected, delivered := false, false
	for _, e := range recordEvents(claudeRecord(r, *r.Identity, nil)) {
		if e.head != head {
			continue
		}
		rejected = rejected || e.blocked
		// 没看到那次拒绝时，只认不早于落账时间的输入：更早的是上一次成功投递。
		delivered = !e.blocked && (rejected || !e.at.Before(at))
	}
	return delivered
}

// registerPaneDelivery 补记一条 SENT（跨编组同步镜像），不提交任何输入。调用方持有 req 的尝试锁。
func (a *app) registerPaneDelivery(t *Team, sub, req string) (*message, error) {
	rows := readLedger(sub)
	if !a.paneDelivered(t, rows, req) {
		return nil, nil
	}
	m := *hookRejection(rows, req)
	m.Delivery, m.Note, m.WaitMs, m.inflight = "SENT", notePaneSubmitted, nil, isCross(m.To)
	if err := a.settleSend(t, sub, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// paneSubmitted 报告 m 是否已由用户在收件人 pane 里提交：是则调用方直接结清，不再投递。改投给别人不认。
// 跨编组时 cr 是门内准入取得的在册成员，准入失败传 nil；它与冻结目标都须与核过的身份 base 兼容。
func (a *app) paneSubmitted(t *Team, sub string, m *message, base Ident, cr *Role) bool {
	rows := readLedger(sub)
	if !a.paneDelivered(t, rows, m.Req) {
		return false
	}
	hit := hookRejection(rows, m.Req)
	cross := isCross(m.To)
	if hit.To != m.To || cross && (cr == nil || !sameTarget(*cr.Identity, base) || !sameTarget(*m.Target, base)) {
		return false
	}
	m.Via, m.inflight = hit.Via, cross
	return true
}

// lockAndRegister 同 registerPaneDelivery，自己取尝试锁；取不到就维持现状。
func (a *app) lockAndRegister(t *Team, sub, req string) (bool, error) {
	if hookRejection(readLedger(sub), req) == nil {
		return false, nil
	}
	release, ok := a.lockAttempt(t, req, inputLockWait)
	if !ok {
		return false, nil
	}
	defer release()
	m, err := a.registerPaneDelivery(t, sub, req)
	return m != nil, err
}

// registerBeforeReport 在收件人登记回报之前补记请求的送达，否则回报落在没有生效起点的请求上。
// owner 是请求台账所在的编组，recipient 是该台账里记录的收件人。
func (a *app) registerBeforeReport(owner *Team, req, recipient string) error {
	task, _, _ := strings.Cut(req, "/")
	if !slices.ContainsFunc(a.listTasks(owner), func(k taskInfo) bool { return k.name == task }) {
		return nil
	}
	sub := filepath.Join(owner.TaskDir, task)
	if m := lastRow(sub, req); m == nil || m.To != recipient {
		return nil
	}
	if hookRejection(readLedger(sub), req) == nil {
		return nil
	}
	release, ok := a.lockAttempt(owner, req, inputLockWait)
	if !ok {
		// 持锁的补投可能在回报之后才补记 SENT，生效起点晚于回报；没结清就不让回报落账。
		rows := readLedger(sub)
		if m := lastRow(sub, req); hookRejection(rows, req) == nil && m != nil && m.Note != "in-flight" {
			return nil
		}
		return a.fail(L("请求 %s 正在补投，回报未登记；稍后重发这条回报。"), req)
	}
	defer release()
	_, err := a.registerPaneDelivery(owner, sub, req)
	return err
}

// lateBlock 是台账记为 SENT、记录里随后才出现拒绝的一条消息；action 是给人看的下一步。
type lateBlock struct{ Req, action string }

// lateBlocks 只读扫描成员记录末尾，找出投递之后才被 hook 拒绝的消息。不改台账。
// path 是调用方已经定位到的记录，空串时自行定位。
func (a *app) lateBlocks(t *Team, key, path string) []lateBlock {
	r := t.role(key)
	if r == nil || r.Identity == nil {
		return nil
	}
	if g, ok := parseEngine(r.Engine); !ok || g.kind() != "claude" {
		return nil
	}
	if path == "" {
		path = claudeRecord(r, *r.Identity, a.globs)
	}
	// 按文件顺序，同一条消息以最后一次记录为准。
	type id struct{ req, from, file string }
	last := map[id]promptEvent{}
	var order []id
	for _, e := range recordEvents(path) {
		k := id{e.head.req, e.head.from, e.head.file}
		if _, seen := last[k]; !seen {
			order = append(order, k)
		}
		last[k] = e
	}
	var out []lateBlock
	for _, k := range order {
		e := last[k]
		if !e.blocked {
			continue
		}
		m, action, ok := a.sentTo(t, key, e.head)
		if !ok {
			continue
		}
		if at, err := time.Parse(time.RFC3339, m.At); err == nil && !e.at.Before(at) {
			out = append(out, lateBlock{Req: m.Req, action: action})
		}
	}
	return out
}

// answered 报告收件人是否已经对这条消息回报过：回报过就是收到了。
func answered(rows []message, m message) bool {
	return slices.ContainsFunc(rows, func(x message) bool {
		return x.From == m.To && x.Fields["responds_to"] == m.Req && x.Fields["status"] != ""
	})
}

// sentToHook 只供测试在持有共享锁、尚未读台账时插入动作。
var sentToHook = func() {}

// sentTo 找台账末行为 SENT、与消息头对得上且仍然有效的那条投递，并给出下一步。
// 本组消息看任务台账；跨编组入站看收件箱和发件编组的台账，读不到发件编组时不给补投命令。
func (a *app) sentTo(t *Team, key string, h promptHead) (message, string, bool) {
	task, inst, _ := strings.Cut(h.req, "/")
	// 只认合规的请求号：消息头来自记录文件，不拿它直接拼路径。
	if !taskNameRe.MatchString(task) || !msgIDRe.MatchString(inst) {
		return message{}, "", false
	}
	resend := func(team, sender string) string {
		return fmt.Sprintf(L("到该 pane 查看原因，处理后在那里按回车即可送达；或清空输入框（Ctrl-U）后，在发件人 %s 的 pane 中运行 %s send --team %s --resend %s"),
			sender, a.cliPrefix(), team, posixQuote(h.req))
	}
	if h.to == key {
		if !slices.ContainsFunc(a.listTasks(t), func(k taskInfo) bool { return k.name == task }) {
			return message{}, "", false
		}
		// 尝试锁被独占：正在补投，结果出来之前不提示。
		release, ok := shareLock(a.attemptLockPath(t.TeamID, h.req))
		if !ok {
			return message{}, "", false
		}
		defer release()
		sentToHook()
		rows := readLedger(filepath.Join(t.TaskDir, task))
		m := rowOf(rows, h.req)
		if m == nil || m.Delivery != "SENT" || m.To != key || m.File != h.file || !requestLive(rows, *m) || answered(rows, *m) {
			return message{}, "", false
		}
		return *m, resend(t.TeamID, cmp.Or(m.Via, m.From)), true
	}
	if h.to != t.TeamID+":"+key {
		return message{}, "", false
	}
	dir, err := inboxDir(t, false)
	if err != nil {
		return message{}, "", false
	}
	// judge 在发件编组的尝试锁内重读收件箱与发件行；done 为 false 时看下一条同号记录。
	judge := func(src, from string) (m message, action string, ok, done bool) {
		// 跨编组的尝试锁记在发件编组名下。
		release, locked := shareLock(a.attemptLockPath(src, h.req))
		if !locked {
			return
		}
		defer release()
		sentToHook()
		in := inboxFind(readLedger(dir), crossKey(src, from), h.req)
		if in == nil || in.To != key || in.Delivery != "SENT" {
			return
		}
		m = *in
		unknown := fmt.Sprintf(L("到该 pane 查看原因，处理后在那里按回车即可送达；发件编组 %s 的台账读不到，不给补投命令"), src)
		st, err := a.st.load(src)
		if err != nil || !taskDirUsable(st) {
			return m, unknown, true, true
		}
		sub := filepath.Join(st.TaskDir, task)
		if filepath.Join(sub, inst+".md") != h.file {
			return
		}
		rows, problem := readLedgerChecked(sub)
		sent := rowOf(rows, h.req)
		if problem != (ledgerProblem{}) || sent == nil {
			return m, unknown, true, true
		}
		// 发件编组还没收到过回复时没有收件箱，读起来是空的。
		if _, p := readLedgerChecked(filepath.Join(st.TaskDir, inboxDirName)); p != (ledgerProblem{}) {
			return m, unknown, true, true
		}
		if sent.Delivery != "SENT" || !requestLive(rows, *sent) || crossReplyState(st, h.req, sent.To) != "WAITING" {
			return message{}, "", false, true
		}
		return m, resend(src, from), true, true
	}
	for _, m := range inboxLatest(readLedger(dir)) {
		src, from := splitCross(m.From)
		if m.Req != h.req || m.To != key || from != h.from {
			continue
		}
		if m, action, ok, done := judge(src, from); done {
			return m, action, ok
		}
	}
	return message{}, "", false
}
