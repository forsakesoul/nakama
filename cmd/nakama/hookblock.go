package main

// 投递后的会话记录核对（#261）：Claude 的 UserPromptSubmit hook 在宿主看到开始处理之后才可能拒绝输入，
// 只有会话记录能区分“已处理”和“被拒”。证据不足时一律维持原判定。

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
)

const (
	noteHookBlocked = "hook_blocked"
	// noteHookUnverified：被拦过、又判断不了是否已送达，转成结果不明等人核对。
	noteHookUnverified = "hook_unverified"
)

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
	if found := claudeRecords(r, id, globs); len(found) == 1 {
		return found[0]
	}
	return ""
}

// claudeRecords 列出匹配当前会话的记录文件（按真实路径去重）：要区分“没有”和“不止一份”的调用方用它。
func claudeRecords(r *Role, id Ident, globs *globCache) (out []string) {
	g, ok := parseEngine(r.Engine)
	s := id.Session
	if !ok || g.kind() != "claude" || s == "" || strings.ContainsAny(s, `/\*?[`) {
		return nil
	}
	if bg, ok := globs.bgSession(s); ok {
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
	for f := range found {
		out = append(out, f)
	}
	return out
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
	text, blocked, at, ok := promptRecord(line)
	if !ok {
		return promptEvent{}, false
	}
	head, ok := parsePromptHead(text)
	if !ok {
		return promptEvent{}, false
	}
	return promptEvent{head: head, blocked: blocked, at: at}, true
}

// promptRecord 认出记录里的一次输入并取它的原文，不要求带消息头。
func promptRecord(line []byte) (text string, blocked bool, at time.Time, ok bool) {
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
		return
	}
	switch v.Type {
	case "system":
		x := v.Ending
		if v.Subtype != "informational" || x == nil || x.Ending == nil || x.Ending.Kind != "blocked_by_hook" || x.Kept == nil || *x.Kept {
			return
		}
		var content string
		if json.Unmarshal(v.Content, &content) != nil {
			return
		}
		_, after, found := strings.Cut(content, "Original prompt: ")
		if !found {
			return
		}
		blocked, text = true, after
	case "user":
		if v.Message == nil || v.Message.Role != "user" {
			return
		}
		if json.Unmarshal(v.Message.Content, &text) != nil {
			var parts []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if json.Unmarshal(v.Message.Content, &parts) != nil || len(parts) == 0 || parts[0].Type != "text" {
				return "", false, at, false
			}
			text = parts[0].Text
		}
	default:
		return
	}
	at, _ = time.Parse(time.RFC3339, v.Timestamp)
	return text, blocked, at, true
}

// hookProbe 记下提交前记录文件的身份与末尾，之后只读新增的完整行。
type hookProbe struct {
	path string
	info os.FileInfo
	off  int64
	head promptHead
	// match 非 nil 时按正文认本条：初始化和 [TEAM_UPDATE] 没有消息头。
	match func(body string) bool
}

// own 报告这一行是不是本条、是不是拒绝；other 是另一条认得出的消息。
func (p hookProbe) own(line []byte) (mine, blocked, other bool) {
	text, blocked, _, ok := promptRecord(line)
	if !ok {
		return false, false, false
	}
	if p.match != nil {
		return p.match(promptBody(text)), blocked, false
	}
	head, ok := parsePromptHead(text)
	return ok && head == p.head, blocked, ok && head != p.head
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
	e := p.evidence()
	return e == runtime.EvidenceRejected, e != runtime.EvidencePending
}

// evidence 读新增内容给出结论；结论只给一次，读过的部分不再读。
func (p *hookProbe) evidence() runtime.Evidence {
	f, err := os.Open(p.path)
	if err != nil {
		return runtime.EvidenceLost
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !os.SameFile(p.info, st) || st.Size() < p.off {
		return runtime.EvidenceLost
	}
	b, err := io.ReadAll(io.LimitReader(io.NewSectionReader(f, p.off, st.Size()-p.off), ctxTailBytes))
	if err != nil {
		return runtime.EvidenceLost
	}
	end := bytes.LastIndexByte(b, '\n') + 1
	if end == 0 {
		if len(b) == ctxTailBytes { // 超长行读不完，放弃
			return runtime.EvidenceLost
		}
		return runtime.EvidencePending
	}
	p.off += int64(end)
	for _, line := range bytes.Split(b[:end], []byte("\n")) {
		if e, ok := parsePromptEvent(line); ok && e.head == p.head {
			if e.blocked {
				return runtime.EvidenceRejected
			}
			return runtime.EvidenceAccepted
		}
	}
	return runtime.EvidencePending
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

// noteReplyConfirmed 标记另一种补记的 SENT：读不全记录，收件人自己的回报证明它收到了。
const noteReplyConfirmed = "reply_confirmed"

// noteHookVerified：人核对过、这一次补投认领了那次核对；之后中断，下次重新核对。
const noteHookVerified = "hook_verified"

// paneRegistered 报告这条 SENT 是只补记、没有投递的。
func paneRegistered(note string) bool {
	return note == notePaneSubmitted || note == noteReplyConfirmed
}

// unverified 报告这一行是不是“被拦过、判断不了”时记下的结果不明：它不是一次提交。
func unverified(m message) bool { return m.Delivery == "UNKNOWN" && m.Note == noteHookUnverified }

// hookRejection 返回 req 最后一次真正提交被 hook 拒绝时的那一行；末行不是 NOT_SENT 或 unverified 返回 nil。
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
		case m.Delivery == "SENT" || m.Delivery == "SYNC" || m.Delivery == "UNKNOWN" && m.Note != "in-flight" && !unverified(*m):
			hit = nil
		}
	}
	if hit == nil || last.Delivery != "NOT_SENT" && !unverified(*last) || last.To != hit.To {
		return nil
	}
	return hit
}

// recordEvents 读记录末尾里可认的提交事件。
func recordEvents(path string) []promptEvent {
	if path == "" {
		return nil
	}
	out, _, err := recordParsed.get(path, path, func(tail []byte) (out []promptEvent) {
		for _, line := range bytes.Split(tail, []byte("\n")) {
			// 认得出的事件都带消息头里的 req=。
			if !mayContain(line, "req=") {
				continue
			}
			if e, ok := parsePromptEvent(line); ok {
				out = append(out, e)
			}
		}
		return out
	})
	if err != nil {
		return nil
	}
	return out
}

var recordParsed = &tailCache[[]promptEvent]{}

// submitState 是被拒的消息事后有没有在收件人 pane 里提交。没有被拒过的一律 submitNone。
type submitState int

const (
	submitNone   submitState = iota // 没提交过
	submitDone                      // 用户已在 pane 里提交
	submitUnsure                    // 记录读不到或读不全，判断不了
)

// paneDelivery 只读判断被拒的消息之后是否由用户在收件人 pane 里提交了。
func (a *app) paneDelivery(t *Team, rows []message, req string) submitState {
	hit := hookRejection(rows, req)
	if hit == nil {
		return submitNone
	}
	tt, key, _ := a.recipient(t, *hit)
	if tt == nil {
		return submitNone
	}
	r := tt.role(key)
	if r == nil || r.Identity == nil {
		return submitNone
	}
	at, err := time.Parse(time.RFC3339, hit.At)
	if err != nil {
		return submitUnsure
	}
	// 只有 claude 有可核对的记录，也只有它会记下 hook 拦截。
	if g, ok := parseEngine(r.Engine); !ok || g.kind() != "claude" {
		return submitNone
	}
	return submittedSince(tt, key, r, hit, deliveredFile(t, tt, *hit), at, a.globs)
}

// submittedSince 是“被拦那次投给了哪个会话”的唯一判断：按台账行的时间找当时的会话，先读那份记录，
// 确定没有才看之后的会话。hit.Target 是首次冻结的身份，不当作这次的会话。
// file 是投递文本里的正文路径：跨仓时是收件箱副本。globs 只有面板的定期采集非空，投递与登记走完整查找。
func submittedSince(t *Team, key string, r *Role, hit *message, file string, at time.Time, globs *globCache) submitState {
	cur := *r.Identity
	past := pastSessions(t, key, at)
	// 换人、重开等不写 Rebinds 的换会话：现在的会话与首次冻结的不同，又没有记录说明它在被拦之前就换好了。
	// 有后续重绑时也要核对最早那一份接得上，否则中间漏了一次没记录的换会话。
	first := append(slices.Clip(past), cur)[0]
	if hit.Target != nil && hit.Target.Session != "" && hit.Target.Session != first.Session && !rebound(t, key, first.Session) {
		return submitUnsure
	}
	head := promptHead{hit.Req, hit.From, hit.To, file}
	for _, id := range append(past, cur) {
		path := claudeRecord(r, id, globs.within(globRetry))
		if path == "" {
			return submitUnsure
		}
		if s := scanPane(path, head, at); s != submitNone {
			return s
		}
	}
	return submitNone
}

// sessionChanges 是成员经重绑记录换过会话的步骤，按先后。
func sessionChanges(t *Team, key string, visit func(at time.Time, step RebindStep)) {
	for _, record := range t.Rebinds {
		if record.Result != "committed" {
			continue
		}
		// 时间读不出的记录当作刚发生：宁可多读一份旧记录。
		at, err := time.Parse(time.RFC3339, record.At)
		if err != nil {
			at = time.Now()
		}
		for _, s := range record.Steps {
			if s.Role == key && s.Old.Session != s.New.Session {
				visit(at, s)
			}
		}
	}
}

// pastSessions 返回成员在 since 及之后换掉的会话，按先后，不含当前会话。
func pastSessions(t *Team, key string, since time.Time) (out []Ident) {
	r := t.role(key)
	sessionChanges(t, key, func(at time.Time, s RebindStep) {
		if at.Before(since) || r != nil && r.Identity != nil && s.Old.Session == r.Identity.Session ||
			slices.ContainsFunc(out, func(id Ident) bool { return id.Session == s.Old.Session }) {
			return
		}
		out = append(out, s.Old)
	})
	return out
}

// rebound 报告是否有重绑记录把成员换到过 session。
func rebound(t *Team, key, session string) (found bool) {
	sessionChanges(t, key, func(_ time.Time, s RebindStep) { found = found || s.New.Session == session })
	return found
}

// pastRecords 是成员换掉的会话里还读得到的记录文件。
func pastRecords(t *Team, key string, globs *globCache) (out []string) {
	r := t.role(key)
	if r == nil {
		return nil
	}
	for _, id := range pastSessions(t, key, time.Time{}) {
		if path := claudeRecord(r, id, globs); path != "" {
			out = append(out, path)
		}
	}
	return out
}

// paneDeliveryWait 给要据此投递或登记的命令用：记录末行可能正在写，隔一小会儿重读两次再下“判断不了”的结论。
// 面板不用它，下一次刷新自然重读。
func (a *app) paneDeliveryWait(t *Team, rows []message, req string) submitState {
	s := a.paneDelivery(t, rows, req)
	for range 2 {
		if s != submitUnsure {
			break
		}
		gap := recordRereadGap
		if !a.submitBy.IsZero() {
			gap = min(gap, a.submitBy.Sub(waitNow()))
		}
		if gap <= 0 {
			break
		}
		rereadHook()
		sleepFor(gap)
		s = a.paneDelivery(t, rows, req)
	}
	return s
}

const recordRereadGap = 100 * time.Millisecond

// rereadHook 只供测试在两次读之间改变记录。
var rereadHook = func() {}

// paneScan 是一份记录读到哪里、得出了什么；之后只读新增部分，面板不反复读大文件。
type paneScan struct {
	info                os.FileInfo
	off                 int64 // 已处理的完整行末尾
	rejected, delivered bool
}

type paneScanKey struct {
	path string
	head promptHead
	at   int64
}

var (
	paneScansMu sync.Mutex
	paneScans   = map[paneScanKey]paneScan{}
)

// recordLineMax 以上的行不读，按判断不了处理；包级变量以便测试缩小。
var (
	recordLineMax   = 32 << 20
	recordChunkSize = int64(1 << 20)
)

// recordSlack：拒绝那一行写在落账之前，用户也可能在落账前就按了回车，所以往前多读一分钟。
const recordSlack = time.Minute

func scanPane(path string, head promptHead, at time.Time) submitState {
	paneScansMu.Lock()
	defer paneScansMu.Unlock()
	k := paneScanKey{path, head, at.Unix()}
	f, err := os.Open(path)
	if err != nil {
		return submitUnsure
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return submitUnsure
	}
	c, ok := paneScans[k]
	if !ok || !os.SameFile(c.info, st) || st.Size() < c.off {
		off, err := recordStart(f, st.Size(), at.Add(-recordSlack))
		if err != nil {
			return submitUnsure
		}
		c = paneScan{off: off}
	}
	c.info = st
	in := bufio.NewReaderSize(io.NewSectionReader(f, c.off, st.Size()-c.off), 64<<10)
	partial := false
	for {
		line, n, err := readRecordLine(in)
		if err == io.EOF {
			partial = n > 0
			break
		}
		if err != nil {
			return submitUnsure
		}
		c.off += int64(n)
		if e, ok := parsePromptEvent(line); ok && e.head == head {
			c.rejected = c.rejected || e.blocked
			// 没看到那次拒绝时，只认不早于落账时间的输入：更早的是上一次成功投递。
			c.delivered = !e.blocked && (c.rejected || !e.at.Before(at))
		}
	}
	paneScans[k] = c
	switch {
	case c.delivered:
		return submitDone
	case partial: // 末行还没写完，可能正是这次提交
		return submitUnsure
	}
	return submitNone
}

var errLongLine = errors.New("record line too long")

// readRecordLine 读一整行；n 是读过的字节数。没有换行的末尾返回 io.EOF。
func readRecordLine(in *bufio.Reader) (line []byte, n int, err error) {
	for {
		part, err := in.ReadSlice('\n')
		n += len(part)
		if n > recordLineMax {
			return nil, n, errLongLine
		}
		line = append(line, part...)
		if err != bufio.ErrBufferFull {
			return line, n, err
		}
	}
}

// recordStart 从文件尾按块往前找一行早于 cutoff 的记录，返回它的起点；找不到返回 0。没有时间的行不作依据。
func recordStart(f *os.File, size int64, cutoff time.Time) (int64, error) {
	for off := size - recordChunkSize; off > 0; off -= recordChunkSize {
		// 从前一个字节起读：落点恰好是行首时不丢掉这一行。
		in := bufio.NewReaderSize(io.NewSectionReader(f, off-1, size-off+1), 64<<10)
		// 落点多半在一行中间，先丢掉。
		_, pos, err := readRecordLine(in)
		old, fresh := false, false
		for read := 0; err == nil && !fresh && int64(read) < recordChunkSize; {
			line, n, lerr := readRecordLine(in)
			if err = lerr; err != nil {
				break
			}
			var v struct {
				Timestamp string `json:"timestamp"`
			}
			if json.Unmarshal(line, &v) == nil {
				if ts, perr := time.Parse(time.RFC3339, v.Timestamp); perr == nil {
					old, fresh = old || ts.Before(cutoff), fresh || !ts.Before(cutoff)
				}
			}
			read += n
		}
		if err != nil && err != io.EOF {
			return 0, err
		}
		// 记录里的时间不保证递增：整块带时间的行都早于截止点才停。
		if old && !fresh {
			return off - 1 + int64(pos), nil
		}
	}
	return 0, nil
}

// registerDelivery 补记一条 SENT（跨编组同步镜像），不提交任何输入。调用方持有 req 的尝试锁。
// replied 表示身份核实过的收件人已经回报，判断不了时它就是送达证据。
func (a *app) registerDelivery(t *Team, sub, req string, replied bool) (*message, error) {
	// 扫描会话记录在授权锁外；锁内只重验和写入，取锁期间台账变了就重来。
	for range seqRetries {
		before, err := os.ReadFile(filepath.Join(sub, ledgerName))
		if err != nil {
			return nil, nil
		}
		rows := readLedger(sub)
		note := deliveryProof(a.paneDeliveryWait(t, rows, req), replied)
		if note == "" {
			return nil, nil
		}
		m := *hookRejection(rows, req)
		m.Delivery, m.Note, m.WaitMs, m.inflight = "SENT", note, nil, isCross(m.To)
		done, changed, err := a.settlePane(t, sub, &m, before)
		if !changed {
			return done, err
		}
	}
	return nil, a.fail(L("请求 %s 正在补投，回报未登记；稍后重发这条回报。"), req)
}

// settlePane 在授权临界区里重验并落账；changed 表示台账已变，须重新扫描。
func (a *app) settlePane(t *Team, sub string, m *message, before []byte) (done *message, changed bool, err error) {
	if m.Grant != "" {
		crossLockHook()
	}
	release, err := a.grantSection(m.Grant, func() { a.recipient(t, *m) })
	if err != nil {
		return nil, false, a.fail("%v", err)
	}
	defer release()
	if m.Grant != "" {
		if now, err := os.ReadFile(filepath.Join(sub, ledgerName)); err != nil || !bytes.Equal(now, before) {
			return nil, true, nil
		}
		if tt, _, _ := a.recipient(t, *m); tt == nil {
			return nil, false, nil
		}
	}
	if err := a.settleSend(t, sub, m); err != nil {
		return nil, false, err
	}
	return m, false, nil
}

// deliveryProof 返回可以据以补记送达的备注，空串表示证明不了。
func deliveryProof(s submitState, replied bool) string {
	switch {
	case s == submitDone:
		return notePaneSubmitted
	case s == submitUnsure && replied:
		return noteReplyConfirmed
	}
	return ""
}

// paneVerdict 一次判断被拒的 m 在投递前处于哪种状态；submitDone 时改写 m，调用方直接结清。改投给别人按没提交过。
// 跨编组时 cr 是门内准入取得的在册成员，准入失败传 nil；它与冻结目标都须与核过的身份 base 兼容，否则按判断不了。
func (a *app) paneVerdict(t *Team, sub string, m *message, base Ident, cr *Role) submitState {
	rows := readLedger(sub)
	hit := hookRejection(rows, m.Req)
	if hit == nil || hit.To != m.To {
		return submitNone
	}
	s := a.paneDeliveryWait(t, rows, m.Req)
	if s != submitDone {
		return s
	}
	cross := isCross(m.To)
	if cross && (cr == nil || !sameTarget(*cr.Identity, base) || !sameTarget(*m.Target, base)) {
		return submitUnsure
	}
	m.Via, m.inflight = hit.Via, cross
	return submitDone
}

// lockAndRegister 同 registerDelivery，自己取尝试锁；取不到就维持现状。
func (a *app) lockAndRegister(t *Team, sub, req string) (bool, error) {
	if hookRejection(readLedger(sub), req) == nil {
		return false, nil
	}
	release, ok := a.lockAttempt(t, req, inputLockWait)
	if !ok {
		return false, nil
	}
	defer release()
	m, err := a.registerDelivery(t, sub, req, false)
	return m != nil, err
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
	var events []promptEvent
	for _, p := range append(pastRecords(t, key, a.globs), path) {
		events = append(events, recordEvents(p)...)
	}
	for _, e := range events {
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
		if !slices.Contains(a.taskNames(t), task) {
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
		if a.hidePeer(t, m) {
			return message{}, "", false, true
		}
		unknown := fmt.Sprintf(L("到该 pane 查看原因，处理后在那里按回车即可送达；发件编组 %s 的台账读不到，不给补投命令"), src)
		st, err := a.st.load(src)
		if err != nil || !taskDirUsable(st) {
			return m, unknown, true, true
		}
		sub := filepath.Join(st.TaskDir, task)
		// 跨仓投递给的是收件箱里的正文副本。
		if m.Grant == "" && filepath.Join(sub, inst+".md") != h.file || m.Grant != "" && m.File != h.file {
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
		if sent.Delivery != "SENT" || !requestLive(rows, *sent) || a.crossState(st, *sent) != "WAITING" {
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
