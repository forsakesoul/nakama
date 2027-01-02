package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"github.com/forsakesoul/nakama/internal/runtime/orca"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// send：成员之间的业务消息投递。分配请求号、把正文落盘到任务目录、核对收件人身份与空闲状态、投递并记台账。
// 不取 team 锁：只读编组状态；请求号靠硬链接的排他语义在任务目录内无锁分配。
// send 由 agent 高频调用且随时可能被中断，而本插件的锁不自动接管，持锁会让一次中断卡死整个编组。
// 例外是 flock：请求尝试锁与收件人输入锁都由内核在进程退出时释放，被中断不会遗留。

// message 是台账（<任务目录>/<task_id>/ledger.jsonl）的一行；同一 req 以最后一行的 to / delivery 为准。
type message struct {
	At       string            `json:"at"`
	Req      string            `json:"req"`
	From     string            `json:"from"`
	To       string            `json:"to"`
	Title    string            `json:"title"`
	Fields   map[string]string `json:"fields,omitempty"`
	File     string            `json:"file"`
	Delivery string            `json:"delivery"` // NOT_SENT | SENT | UNKNOWN | SYNC（同步答复，不反向投递）
	Note     string            `json:"note,omitempty"`
	Via      string            `json:"via,omitempty"` // 转交者（通用转交）
	// 指针区分：投递行一律带该字段（含 0），旧台账与非投递行没有。只采数据，不据此改变投递判定。
	WaitMs *int64 `json:"wait_ms,omitempty"`
	// 首次发送时冻结的收发双方身份：自动补投跨进程只认它，不认之后 rebind 的新身份。旧台账没有该字段。
	Target *Ident `json:"target,omitempty"`
	Sender *Ident `json:"sender,omitempty"`
	// 跨仓消息发出时的授权代次；同仓与组内消息为空。代次变了就不再投递，也不自动套用新授权。
	Grant string `json:"grant,omitempty"`
	// 本次投递是否已在收件箱写入在途行（不持久化）：只有它存在时，发件终态落账后才需要补写收件箱终态行。
	inflight bool
	// 本次 NOT_SENT 是否因收件人忙（可后台等待）；失败类原因不置位，不持久化。
	waitable bool
	// 宿主在对话框前拒绝提交，不持久化。
	dialog bool
	// moved：后台准入后收件人状态已变，零输入；补投据此继续等。
	moved bool
	// manual：漂移登记消息的人工补投，没送出也不能交给后台。
	manual bool
	// verified：判断不了是否已送达、人核对过之后的这一次补投，不持久化。
	verified bool
	// redeliver：重发正文的补投，输入前要再查一次请求是否仍有效，不持久化。
	redeliver bool
}

const ledgerName = "ledger.jsonl"

var (
	msgIDRe    = regexp.MustCompile(`^[OWA][1-9][0-9]*-[0-9]{3,}$`)
	fieldKeyRe = regexp.MustCompile(`^[a-z][a-z_]{0,31}$`)
	// 由专用参数或命令本身决定的字段，不允许经 --set 覆盖。
	reservedFields = map[string]bool{"task": true, "req": true, "from": true, "to": true, "file": true, "status": true, "responds_to": true, "reply": true, "relayed_by": true, "from_team": true, "to_team": true}
	fieldOrder     = []string{"status", "responds_to", "reply", "reply_to"}
)

// 消息头：收件人看到的 prompt 与正文文件的开头一致，只用语言无关的 key=value。
func (m message) header() string {
	task, inst, _ := strings.Cut(m.Req, "/")
	kv := []string{"task=" + task, "req=" + m.Req, "from=" + m.From, "to=" + m.To}
	seen := map[string]bool{}
	for _, k := range fieldOrder {
		if v := m.Fields[k]; v != "" {
			kv, seen[k] = append(kv, k+"="+v), true
		}
	}
	var rest []string
	for k := range m.Fields {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	for _, k := range rest {
		kv = append(kv, k+"="+m.Fields[k])
	}
	if m.Via != "" {
		kv = append(kv, "relayed_by="+m.Via)
	}
	return fmt.Sprintf("[%s｜%s]\n%s", inst, m.Title, strings.Join(kv, " "))
}

// ledgerProblem：读台账时被丢掉的东西；零值表示没有。
type ledgerProblem struct {
	BadLines   int  `json:"bad_lines,omitempty"`
	FirstLine  int  `json:"first_line,omitempty"`
	Unreadable bool `json:"unreadable,omitempty"`
	// rowsBeforeBad 是最后一个坏行之前的有效行数。
	rowsBeforeBad int
}

func readLedger(sub string) []message {
	out, _ := readLedgerChecked(sub)
	return out
}

// readLedgerChecked 保留全部有效行；台账还没建不算问题。
func readLedgerChecked(sub string) ([]message, ledgerProblem) {
	path := filepath.Join(sub, ledgerName)
	if c := ledgerCache.Load(); c != nil {
		return c.read(path)
	}
	return parseLedger(path)
}

// ledgerFor 读台账；sure 为 false 表示看到的未必是 req 的最后一行：整份读失败（含读到一半出错），
// 或有坏行落在它最后一条有效行之后。后台这时不输入、不派、不删记录。
func ledgerFor(sub, req string) (rows []message, sure bool) {
	rows, p := readLedgerChecked(sub)
	last := -1
	for i := range rows {
		if rows[i].Req == req {
			last = i
		}
	}
	return rows, !p.Unreadable && (p.BadLines == 0 || last >= p.rowsBeforeBad)
}

// readLedgerBytes 读整份台账；测试里换成读到一半出错的。
var readLedgerBytes = io.ReadAll

func parseLedger(path string) ([]message, ledgerProblem) {
	f, err := openLedger(path)
	if err != nil {
		return nil, ledgerProblem{Unreadable: !errors.Is(err, os.ErrNotExist)}
	}
	b, err := readLedgerBytes(f)
	f.Close()
	out, p := parseRows(b)
	p.Unreadable = err != nil
	return out, p
}

func parseRows(b []byte) ([]message, ledgerProblem) {
	var p ledgerProblem
	var out []message
	for i, l := range strings.Split(string(b), "\n") {
		var m message
		if json.Unmarshal([]byte(l), &m) == nil && m.Req != "" {
			out = append(out, m)
		} else if strings.TrimSpace(l) != "" {
			if p.BadLines++; p.FirstLine == 0 {
				p.FirstLine = i + 1
			}
			p.rowsBeforeBad = len(out)
		}
	}
	return out, p
}

func (a *app) appendLedger(sub string, m message) error {
	p := filepath.Join(sub, ledgerName)
	if st, err := os.Lstat(p); err == nil && !st.Mode().IsRegular() {
		return a.fail(L("台账 %s 不是普通文件；拒绝写入。"), p)
	}
	m.At = time.Now().UTC().Format(time.RFC3339)
	line, _ := json.Marshal(m)
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = f.Write(append(line, '\n'))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		return a.fail(L("台账写入失败：%v"), err)
	}
	return nil
}

// 任务子目录：只认状态里记录的任务目录，路径上任何一级是符号链接都拒绝（与 listTasks 一致）。
// created 为真仅当本次调用实际 Mkdir 成功（即新建），供调用方决定是否提示。
func (a *app) taskSubdir(t *Team, task string, create bool) (sub string, created bool, err error) {
	if !taskDirUsable(t) {
		if taskDirState(t) == "missing" {
			return "", false, a.fail(L("任务目录 %s 已丢失或不可用：其中的台账与消息正文无法恢复，旧 task_id 的 req 不可补读；运行 `%s init --team %s` 重建空目录后用新的 task_id 继续。"), t.TaskDir, a.cliPrefix(), t.TeamID)
		}
		return "", false, a.fail(L("编组 %s 没有可用的任务目录；send 不可用。"), t.TeamID)
	}
	if !taskNameRe.MatchString(task) {
		return "", false, a.fail(L("task_id 只能用字母、数字、点、下划线和连字符：%s"), task)
	}
	sub = filepath.Join(t.TaskDir, task)
	if create {
		switch merr := os.Mkdir(sub, 0o700); {
		case merr == nil:
			created = true
		case !errors.Is(merr, os.ErrExist):
			return "", false, a.fail(L("无法创建任务目录 %s：%v"), sub, merr)
		}
	}
	if !realDir(sub) {
		return "", false, a.fail(L("任务目录不存在：%s"), task)
	}
	return sub, created, nil
}

// declLedger 只读本任务台账供声明引用核对：任务目录还不存在视为空台账。编组任务目录本身不可用时
// 不核对，由随后的 taskSubdir 报告真正原因。
func declLedger(t *Team, task string) func() (map[string]message, error) {
	if !taskDirUsable(t) || !taskNameRe.MatchString(task) {
		return nil
	}
	return func() (map[string]message, error) {
		rows, _, ledgerErr := readOwnedLedger(filepath.Join(t.TaskDir, task, ledgerName), task)
		if ledgerErr != "" {
			return nil, errors.New(ledgerErr)
		}
		last := map[string]message{}
		for _, m := range rows {
			last[m.Req] = m
		}
		return last, nil
	}
}

// 成员引用：成员键（不分大小写）或角色名。
func (a *app) memberRef(t *Team, s string) (string, error) {
	if k := strings.ToUpper(s); t.role(k) != nil {
		return k, nil
	}
	for _, k := range t.members() {
		if t.role(k).Name == s {
			return k, nil
		}
	}
	return "", a.fail(L("编组 %s 没有在册成员 %s（已停用的实例不再收发消息）。"), t.TeamID, s)
}

// 发件人：当前 pane 对应的成员；拿不到 pane 时才用 --from，两者都有则必须一致。
func (a *app) senderKey(t *Team, cliFrom string) (string, error) {
	byPane, pane := "", a.callerPane()
	for _, k := range t.members() {
		if pane != "" && string(t.role(k).Pane) == pane {
			byPane = k
		}
	}
	// 有 pane 却不是在册成员（如已停用的实例）：不能靠 --from 借用其他成员的名义。
	if pane != "" && byPane == "" {
		var owners []string
		for _, id := range a.st.findByPane(pane) {
			other, err := a.st.load(id)
			if err != nil {
				continue
			}
			for _, member := range other.members() {
				if string(other.role(member).Pane) == pane {
					owners = append(owners, id+"/"+member)
				}
			}
		}
		if len(owners) > 0 {
			return "", a.fail(L("当前 pane %s 不是编组 %s 的在册成员，不能发送。在册位置（编组/成员）：%s"), pane, t.TeamID, strings.Join(owners, ", "))
		}
		return "", a.fail(L("当前 pane %s 不是编组 %s 的在册成员，不能发送。"), pane, t.TeamID)
	}
	if cliFrom == "" {
		if byPane == "" {
			return "", a.fail(L("无法确定发件人：当前 pane 不是编组 %s 的成员，请用 --from 指定成员键。"), t.TeamID)
		}
		return byPane, nil
	}
	from, err := a.memberRef(t, cliFrom)
	if err != nil {
		return "", err
	}
	if byPane != "" && byPane != from {
		return "", a.fail(L("--from %s 与当前 pane 的成员 %s 不一致。"), from, byPane)
	}
	return from, nil
}

// 发件人：在册、已初始化且冻结身份仍匹配的成员；send 与 rules 共用。
// pane 被别的实例占用后，不能再以原成员名义写台账、发消息或读取规则。
func (a *app) verifiedSender(t *Team, cliFrom string) (string, error) {
	from, drift, err := a.senderOrDrift(t, cliFrom)
	if err != nil {
		return "", err
	}
	if drift != nil {
		return "", a.fail("%s", a.driftText(t, L("发件人"), from))
	}
	return from, nil
}

// 同 verifiedSender，但把“仅会话漂移”单独交还（pane、terminal、name 都不变，只有 session 不同，fillSession 也不放行）：
// 只有 cmdSend 新建消息的路径接受它，用来落账 NOT_SENT；其余调用方（rules、--resend、--wait-idle）仍按拒绝处理。
func (a *app) senderOrDrift(t *Team, cliFrom string) (string, *Ident, error) {
	from, err := a.senderKey(t, cliFrom)
	if err != nil {
		return "", nil, err
	}
	sr := t.role(from)
	if !sr.Inited || sr.Stale || sr.Identity == nil {
		return "", nil, a.fail(L("发件人 %s 尚未初始化。"), from)
	}
	if obj, msg := a.verifyIdentity(t, from, sr.Identity, false); msg != "" {
		if _, ok := fillSession(*sr.Identity, identOf(obj)); !ok {
			if observed, drifted := sessionDrift(t, from, *sr.Identity, obj); drifted {
				if a.senderMisreported(t, from, observed) {
					a.warnf(L("pane 上报的会话号 %s 没有原生记录，疑为误报；按冻结会话 %s 继续。"), observed.Session, sr.Identity.Session)
					return from, nil, nil
				}
				return from, &observed, nil
			}
			return "", nil, a.fail("%s", a.messageIdentityError(t, from, L("发件人"), *sr.Identity, obj, msg))
		}
	}
	return from, nil, nil
}

// 只有 session 变化：观测身份完整、任务名等于冻结名，且除 session 外与冻结身份（pane、terminal 等）一致。
func sessionDrift(t *Team, key string, expected Ident, obj runtime.Agent) (Ident, bool) {
	r, observed := t.role(key), identOf(obj)
	if observed.complete() && obj.Name == r.Name &&
		expected.Session != "" && observed.Session != "" && observed.Session != expected.Session {
		expected.PaneID = string(r.Pane)
		expected.Session = observed.Session
		return observed, sameIdent(expected, observed)
	}
	return Ident{}, false
}

func (a *app) messageIdentityError(t *Team, key, party string, expected Ident, obj runtime.Agent, reason string) string {
	if _, drifted := sessionDrift(t, key, expected, obj); drifted {
		return a.driftText(t, party, key)
	}
	return fmt.Sprintf(L("%s身份核验失败：%s"), party, reason)
}

func (a *app) driftText(t *Team, party, key string) string {
	return fmt.Sprintf(L("%s %s 会话绑定失配（binding=candidate，pane 与 terminal 未变）。请先运行 %s rebind --team %s --preflight，按预检证据核对前台会话 ID。"), party, key, a.cliPrefix(), t.TeamID)
}

// seqRetries 是取号冲突时的重试次数。
const seqRetries = 100

var errSeqLimit = errors.New("request sequence limit")

// nextSeq 把用过的序号 digits 并入下一个号。离 int 上限不足重试次数（含解析溢出）时拒绝：再加会回绕成非法请求号。
func nextSeq(next int, digits string) (int, error) {
	n, _ := strconv.Atoi(digits) // digits 全是数字，出错只能是溢出，此时返回 int 上限
	if n > math.MaxInt-seqRetries {
		return 0, errSeqLimit
	}
	return max(next, n+1), nil
}

// ledgerNextSeq 返回台账里用过的 instance 序号之后的下一个号；没送达的、只剩坏行认得出的也算用过。
func ledgerNextSeq(path, task, instance string) (next int, err error) {
	switch st, err := os.Stat(path); {
	case errors.Is(err, fs.ErrNotExist):
		return 0, nil
	case err != nil:
		return 0, err
	case !st.Mode().IsRegular():
		return 0, errors.New(L("台账不是普通文件"))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	id := regexp.MustCompile(regexp.QuoteMeta(task+"/"+instance+"-") + `([0-9]{3,})`)
	for _, line := range strings.Split(string(data), "\n") {
		text := line
		var m message
		if json.Unmarshal([]byte(line), &m) == nil {
			text = m.Req // 好行只认 req：标题和字段里提到的号不算
		}
		for _, x := range id.FindAllStringSubmatch(text, -1) {
			if next, err = nextSeq(next, x[1]); err != nil {
				return 0, err
			}
		}
	}
	return next, nil
}

// 分配请求号并落盘：序号取本实例在任务目录与台账里用过的最大值加一，硬链接已存在就换下一个号重试。
// 只看目录的话，最大号的正文被删后会复用请求号，覆盖台账里原来那一行。
func (a *app) allocMessage(sub string, m *message, task string, body []byte, checks ...func(req string) string) error {
	next, err := ledgerNextSeq(filepath.Join(sub, ledgerName), task, m.From)
	switch {
	case errors.Is(err, errSeqLimit):
		return a.fail(L("%s 的请求序号已到上限，未分配请求号。"), m.From)
	case err != nil:
		return a.fail(L("台账读取失败，未分配请求号：%v"), err)
	}
	ents, err := os.ReadDir(sub)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return a.fail(L("任务目录读取失败，未分配请求号：%v"), err)
	}
	for _, e := range ents {
		id := strings.TrimSuffix(e.Name(), ".md")
		if inst, seq, ok := strings.Cut(id, "-"); ok && inst == m.From && msgIDRe.MatchString(id) {
			if next, err = nextSeq(next, seq); err != nil {
				return a.fail(L("%s 的请求序号已到上限，未分配请求号。"), m.From)
			}
		}
	}
	for tries := 0; tries < seqRetries; tries, next = tries+1, next+1 {
		id := fmt.Sprintf("%s-%03d", m.From, next)
		m.Req, m.File = task+"/"+id, filepath.Join(sub, id+".md")
		if err := a.checkHeader(*m); err != nil {
			return err
		}
		for _, check := range checks {
			if why := check(m.Req); why != "" {
				return a.fail("%s", why)
			}
		}
		tmp, err := os.CreateTemp(sub, "."+id+".tmp.*")
		if err != nil {
			return a.fail(L("无法写入消息文件：%v"), err)
		}
		_, err = tmp.Write(append([]byte(m.header()+"\n\n"), body...))
		if cerr := tmp.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Link(tmp.Name(), m.File)
		}
		os.Remove(tmp.Name())
		if err == nil {
			return nil
		}
		if !errors.Is(err, os.ErrExist) {
			return a.fail(L("无法写入消息文件：%v"), err)
		}
	}
	return a.fail(L("无法分配请求号：%s 的序号持续冲突。"), m.From)
}

// deliver 向在册收件人投递一次：只有 idle/done 才投递，working 有界等待一次；返回 delivery 与原因。
// 投递前先记 UNKNOWN：进程在 prompt 途中被杀时，台账不会把一次可能已送达的投递记成未发送。
func (a *app) deliver(t *Team, sub string, m *message, sync bool) (string, string) {
	delivery, note := a.deliverAwake(t, sub, m, sync)
	// 门内发现收件人刚被收起：退门恢复后只重来一次。
	if note == noteResting {
		delivery, note = a.deliverAwake(t, sub, m, sync)
		if note == noteResting {
			note = noteWakeFailed
		}
	}
	return delivery, note
}

const (
	noteResting    = "resting"
	noteWakeFailed = "wake_failed"
	// 补投进了输入门才发现请求已作废。
	noteRequestVoided = "request_voided"
	// 发件侧据收件箱补记的送达：作废的消息之后不再重放。
	noteInboxConfirmed = "inbox_confirmed"
)

// wakeAdmission 是跨仓消息的唤醒准入；同仓与组内消息返回 nil。
func (a *app) wakeAdmission(t *Team, m message) func() string {
	if m.Grant == "" {
		return nil
	}
	return func() string { _, _, why := a.recipient(t, m); return why }
}

// wakeFailure 是唤醒失败时记下的原因：授权已失效就记失效，不记成唤醒故障。
func wakeFailure(admit func() string) string {
	if admit != nil {
		if why := admit(); why != "" {
			return why
		}
	}
	return noteWakeFailed
}

func (a *app) deliverAwake(t *Team, sub string, m *message, sync bool) (string, string) {
	// 重投时 m 来自台账，旧值不得带出；耗时只计收件人状态等待，不含 agent prompt 本身。
	m.WaitMs = nil
	m.waitable, m.moved = false, false
	// 实际投递人（转交时是 Via）的身份按投递开始时的记录固定：补按前重载出来的可能已换代。
	var sender *Ident
	if r := t.role(cmp.Or(m.Via, m.From)); r != nil && r.Identity != nil {
		x := *r.Identity
		sender = &x
	}
	start := time.Now()
	mark := func() { ms := time.Since(start).Milliseconds(); m.WaitMs = &ms }
	// 收件人可能在另一个同仓编组：tt 为收件编组，key 为其中的本地成员键；发件台账与收件箱路径仍归 t、各自编组。
	tt, key, reason := a.recipient(t, *m)
	if tt == nil {
		mark()
		return "NOT_SENT", reason
	}
	cross := isCross(m.To)
	if !cross {
		a.rereadResting(t, key)
	}
	r := tt.role(key)
	if r == nil || !r.deliverable() {
		mark()
		return "NOT_SENT", fmt.Sprintf(L("收件人 %s 未完成初始化或身份待核对"), m.To)
	}
	if r.Rest != nil {
		admit := a.wakeAdmission(t, *m)
		if err := a.ensureAwake(tt.TeamID, key, admit); err != nil {
			a.warnf(L("收件人 %s 未能恢复：%v"), m.To, err)
			mark()
			return "NOT_SENT", wakeFailure(admit)
		}
		cur, err := a.st.load(tt.TeamID)
		if err != nil || cur.role(key) == nil || !cur.role(key).deliverable() {
			mark()
			return "NOT_SENT", noteWakeFailed
		}
		if !cross {
			*t = *cur
			tt = t
		} else {
			tt = cur
		}
		r = tt.role(key)
		// 唤醒可能等了几分钟：本人发送时，发件人在此期间被停用就不再投递。
		if s, err := a.st.load(t.TeamID); m.Via == "" && (err != nil || s.role(m.From) == nil || s.role(m.From).Identity == nil) {
			mark()
			return "NOT_SENT", fmt.Sprintf(L("发件人 %s 已停用或没有身份记录，不补投，消息保留为 NOT_SENT。"), m.From)
		}
	}
	a.retarget(t, tt, key, sub, m)
	// 本次发送的身份基准：空 session 首次补全后固定下来，之后的观测都与它比较。
	base := *r.Identity
	if m.Target != nil {
		if filled, ok := fillSession(base, *m.Target); ok {
			base = filled
		}
	}
	var seen runtime.Agent
	shell, background := false, false // 最近一次、门内那次观测到停在提示符、后台还有命令
	check := func() (string, string) {
		m.waitable = false
		obj, msg := a.verifyIdentity(tt, key, &base, false)
		if filled, ok := fillSession(base, identOf(obj)); ok {
			base, msg = filled, ""
		} else if msg != "" {
			msg = a.messageIdentityError(tt, key, L("收件人"), base, obj, msg)
		}
		// 冻结目标的 session 为空（codex/agy 首条 prompt 前）时，把首次观察到的值记入台账；之后的补投据此比对。
		if m.Target != nil && m.Target.Session == "" && base.Session != "" {
			target := *m.Target // 台账行可能是缓存里共用的，换新指针
			target.Session = base.Session
			m.Target = &target
		}
		if msg == "" {
			if msg = a.nativeInputVeto(obj, base); msg != "" {
				m.waitable = waitableVeto(msg)
			}
		}
		seen = obj
		// 派生的准入单独传：宿主原样报来的任何状态词都不能冒充它。
		shell = msg == "" && a.rexShellIdle(r, obj, base)
		return obj.Status, msg
	}
	// 空闲要连续观测到两次才算数：Herdr 对一轮进行中的 agent 偶尔会短暂报出 idle/done。
	settled := func() (string, string) {
		st, msg := check()
		if msg == "" && acceptsInput(st, shell) {
			sleepFor(a.poll)
			st, msg = check()
		}
		return st, msg
	}
	st, msg := settled()
	if msg == "" && st == "working" && !shell {
		d := time.Minute
		if !a.submitBy.IsZero() {
			d = min(d, a.submitBy.Sub(waitNow()))
		}
		a.waitTurnEnd(r, d, a.shellWake(r, seen, base))
		st, msg = settled()
		if m.Grant != "" {
			crossWaitHook()
			if _, _, why := a.recipient(t, *m); why != "" {
				mark()
				return "NOT_SENT", why
			}
		}
	}
	switch {
	case msg != "":
		mark()
		return "NOT_SENT", msg
	case !acceptsInput(st, shell):
		mark()
		// 收件人停在忙态也可能是用户按回车提交了被拒的这条，它正在处理。
		if hookRejection(readLedger(sub), m.Req) != nil {
			var admitted *Role
			current := true
			if cross {
				_, admitted, _ = a.crossRecipient(t, tt, key, r, m)
			} else {
				cur, err := a.st.load(tt.TeamID)
				current = err == nil && cur.role(key) != nil && cur.role(key).Name == r.Name && cur.role(key).Pane == r.Pane
			}
			if current && a.paneVerdict(t, sub, m, base, admitted) == submitDone {
				return "SENT", notePaneSubmitted
			}
		}
		m.waitable = true
		if st == "blocked" && a.awaitingUserScreen(base) {
			return "NOT_SENT", "awaiting_user"
		}
		return "NOT_SENT", fmt.Sprintf(L("%s 当前状态为 %s"), r.Name, st)
	case a.interrupted():
		mark()
		return "NOT_SENT", "interrupted"
	}
	// 等待期间成员可能被移除或替换（send 不取锁）：投递前重读在册状态。跨编组的重核在输入门内完成（见 gated）。
	if !cross {
		cur, err := a.st.load(tt.TeamID)
		if err != nil || cur.role(key) == nil || cur.role(key).Name != r.Name || cur.role(key).Pane != r.Pane {
			mark()
			return "NOT_SENT", fmt.Sprintf(L("编组 %s 没有在册成员 %s（已停用的实例不再收发消息）。"), tt.TeamID, m.To)
		}
	}
	if a.contextFull(r, m) {
		mark()
		m.waitable = true
		return "NOT_SENT", "context_full"
	}
	// 规则原文不在上下文时可据此重读；只进投递 prompt，不写入消息文件与台账。
	hint := fmt.Sprintf(L("规则原文不在上下文时先运行：%s rules --team %s"), a.cliPrefix(), tt.TeamID)
	if kindOf(key) == "worker" && m.Fields["status"] == "" && m.Fields["execution_request"] != "" && m.Fields["resumes"] != "" {
		if files, err := a.rulesFor(tt); err == nil && slices.Contains(protocolSections(files["protocol"]), "worker-recovery") {
			hint += " --section worker-recovery"
		}
	}
	if cross && m.Fields["status"] == "" {
		hint += "\n" + crossReplyHint(a.cliPrefix(), tt, t, m.Req)
	}
	// 先于 UNKNOWN 行落盘：中途被杀时该行也带耗时，最终行沿用同一值。
	mark()
	delivery, note := "NOT_SENT", ""
	var probe *hookProbe
	var probeBy time.Time
	var before *hookProbe // 粘贴前的记录位置，补按后的核对从这里读起
	prompted := ""
	// 锁键随身份而定：门内 check() 若首次补全 session，持有的旧门就不是压缩控制器会用的那把锁。
	held, rekey := base, false
	gated := func() { // 在 withInputGate(held, …) 内执行
		m.waitable = false
		// 跨编组：门内重新加载收件编组并核验准入、在册身份与冻结目标；此后的收件箱写入与 Submit 都用这一次的结果。
		ct, cr := tt, r
		if cross {
			var reason string
			if ct, cr, reason = a.crossRecipient(t, tt, key, r, m); reason != "" {
				note = reason
				return
			}
		}
		if now, err := a.st.load(ct.TeamID); err == nil && now.resting(key) != nil {
			note = noteResting
			return
		}
		// 门内再核一次：等待与取锁之间，身份、状态都可能变化（含 long-task 刚开始压缩后的 idle）。
		if st, msg := check(); msg != "" {
			note = msg
			return
		} else if background = shell; !acceptsInput(st, shell) {
			var admitted *Role
			if cross {
				admitted = cr
			}
			if a.paneVerdict(t, sub, m, base, admitted) == submitDone {
				delivery, note = "SENT", notePaneSubmitted
				return
			}
			m.waitable = true
			if st == "blocked" && a.awaitingUserScreen(base) {
				note = "awaiting_user"
				return
			}
			note = fmt.Sprintf(L("%s 当前状态为 %s"), r.Name, st)
			return
		}
		// 跨编组：门内在册身份与冻结目标都须与本次观测核过（或补全）的身份兼容，否则不提交。
		if cross && (!sameTarget(*cr.Identity, base) || !sameTarget(*m.Target, base)) {
			note = "identity_changed"
			return
		}
		bk, berr := a.lockKey(base)
		hk, herr := a.lockKey(held)
		if berr != nil || herr != nil {
			note = "compaction_state_unreadable"
			return
		}
		if bk != hk {
			rekey = true
			return
		}
		// 等待期间用户可能已在收件人 pane 里提交了上次被拒的这条：再投就重复了。只判断一次，两次读之间记录可能变化。
		switch a.paneVerdict(t, sub, m, base, cr) {
		case submitDone:
			delivery, note = "SENT", notePaneSubmitted
			return
		case submitUnsure:
			// 判断不了就不提交：只有人核对后的那一次补投可以过。
			if !m.verified {
				note = noteHookUnverified
				return
			}
		}
		// 查过以往的拦截意味着扫过记录（还可能等着重读）：身份和状态再核一次。
		if hookRejection(readLedger(sub), m.Req) != nil {
			if st, msg := check(); msg != "" {
				note = msg
				return
			} else if background = shell; !acceptsInput(st, shell) {
				m.waitable, note = true, fmt.Sprintf(L("%s 当前状态为 %s"), r.Name, st)
				return
			}
		}
		if note = a.composerVeto(base); note != "" {
			m.waitable = waitableVeto(note)
			return
		}
		// 状态行在门内现算：等门期间别的回报可能已经落账。
		text := hint
		if !cross {
			if line := a.ownerReportHint(tt, sub, *m); line != "" {
				text += "\n" + line
			}
		}
		// 记录查找要遍历目录，放在授权锁和期限复查之前。
		prompt := m.header() + "\nfile=" + deliveredFile(t, ct, *m) + "\n" + text
		probe = newHookProbe(cr, base, prompt)
		// 停在提示符的提交只能靠记录确认：取不到基准就不输入。
		if background && probe == nil {
			note, m.waitable = "record_unavailable", true
			return
		}
		// 等锁和核对花掉的时间之后再查一次期限。
		if !a.submitBy.IsZero() && !waitNow().Before(a.submitBy) {
			note = "timeout"
			return
		}
		// 授权锁从这里持到提交返回：撤销命令一返回，就不会再有输入。耗时检查都已在锁外做完。
		granted, unlock := cross && m.Grant != "", func() {}
		if granted {
			crossLockHook()
			release, err := a.grantSection(m.Grant, func() { a.recheckRecipient(t, tt, key, r, m) })
			if err != nil {
				note = "grant_lock_unavailable"
				return
			}
			unlock = func() {
				release()
				unlock = func() {}
			}
			defer func() { unlock() }()
			var reason string
			if ct, cr, reason = a.recheckRecipient(t, tt, key, r, m); reason != "" {
				note = reason
				return
			}
			if !sameTarget(*cr.Identity, base) || !sameTarget(*m.Target, base) {
				note = "identity_changed"
				return
			}
		}
		// 补投在等收件人期间可能又登记了取消或替代。
		restHook("redeliver-gate")
		if m.redeliver && !requestLive(readLedger(sub), *m) {
			probe, note = nil, noteRequestVoided
			return
		}
		// 等待期间作者、补投者、收件人或记录都可能变了：在尝试锁内、输入之前按最新状态核对。
		if m.redeliver && a.queued != nil {
			if why, drop := a.queuedRefusal(sub, *a.queued, m, false); why != "" {
				if drop {
					a.dropQueued(*a.queued)
				}
				probe, note = nil, why
				return
			}
		}
		m.Delivery, m.Note = "UNKNOWN", "in-flight"
		if a.appendLedger(sub, *m) != nil {
			note = "ledger"
			return
		}
		// 跨编组：收件箱在途行与副本先于 Submit 落盘；写失败则不 Submit，发件台账记 NOT_SENT。
		if cross {
			if err := a.inboxWrite(t, ct, *m, true); err != nil {
				note = "inbox"
				return
			}
			m.inflight = true
		}
		// 跨编组只有 async，所以持授权锁的提交不含等答复。
		opts := runtime.SubmitOpts{}
		if sync {
			opts.Wait = 120 * time.Second
		}
		// 取授权锁、落账、复制正文都花时间：到期就不提交，外层把已写的在途行收成 NOT_SENT。
		if !a.submitBy.IsZero() && !waitNow().Before(a.submitBy) {
			probe, note = nil, "timeout"
			return
		}
		if probe != nil {
			at := *probe
			before, prompted = &at, prompt
		}
		if background {
			opts.Background = backgroundSubmit(cr, base.Session, seen.OwnerPID, probe)
		}
		// 等输入锁和核对期间收到的停止信号：紧挨着提交再查一次，在途行同样收成 NOT_SENT。
		if m.redeliver && a.interrupted() {
			probe, note = nil, "interrupted"
			return
		}
		submitted := time.Now()
		host, limit := a.rt, time.Time{}
		if granted {
			limit = time.Now().Add(crossSubmitLimit - crossSubmitReserve)
			host = boundedHost(host, limit)
		}
		res := host.Submit(a.addr(cr), prompt, opts)
		// 到点被结束的子进程可能留下“被拦下”之类的输出，不能据此认定没有输入。
		expired := pastLimit(limit, res)
		unlock()
		probeBy = time.Now().Add(hookProbeWait)
		// 同步请求不在已有的 120 秒之外另加等待。
		if limit := submitted.Add(opts.Wait); sync && limit.Before(probeBy) {
			probeBy = limit
		}
		// 记录证据在提交里读过了，门外不再读第二遍。
		if background {
			probe = nil
		}
		switch {
		case expired:
			delivery, note = "UNKNOWN", "submit_timeout"
		case res.Kind == runtime.SubmitSent:
			delivery = "SENT"
		case res.Kind == runtime.SubmitRejected:
			note = noteHookBlocked
		case res.Kind == runtime.SubmitBlocked:
			// 宿主在对话框前拒绝且未发送任何输入：确证未送达。
			m.waitable = true
			// 停在提示符的收件人此刻可能已经空闲：补投接着等，不当作失败收场。
			m.moved = background
			if res.Code == "agent_working" {
				note = fmt.Sprintf(L("%s 仍在处理上一轮，输入未发出"), r.Name)
			} else {
				m.dialog = true
				note = fmt.Sprintf(L("%s 当前状态为 %s"), r.Name, "blocked")
			}
		case sync && res.Kind == runtime.SubmitTimeout:
			delivery, note = "SENT", "read_pending"
		default:
			code := res.Code
			if code == "" {
				code = "error"
			}
			delivery, note = "UNKNOWN", code
		}
	}
	gateReason := a.withInputGate(held, gated)
	if gateReason == "" && rekey {
		// 退出旧门，以补全后的固定身份进新门，窗口、身份、状态与输入框全部重查。补全只发生一次，第二次不会再换键。
		held, rekey, note = base, false, ""
		gateReason = a.withInputGate(held, gated)
		if gateReason == "" && rekey {
			note = "identity_rekey"
		}
	}
	if gateReason != "" {
		m.waitable = slices.Contains([]string{"input_busy", "compacting", "input_lock_unavailable"}, gateReason)
		return "NOT_SENT", gateReason
	}
	// 出了输入门才核对，台账此时仍是 UNKNOWN/in-flight：终态只写一次，假成功不会成为生效起点。
	if delivery == "SENT" && probe != nil && a.rejected(probe, probeBy) {
		delivery, note = "NOT_SENT", noteHookBlocked
	}
	// 本组、非同步、Rex 上的 Claude 被拦：结论一律由结算函数给出，首条拒绝之后可能已经有别的记录。
	if delivery == "NOT_SENT" && note == noteHookBlocked && before != nil && !cross && !sync && m.Fields["reply"] != "sync" && held.Kind == "claude" {
		if _, ok := a.rt.(rex.Runtime); ok {
			// 截止取原探测截止与发送总时限中较早者，两者都按墙上时间比：换算剩余时长会漏掉睡过的时间。
			deadline := probeBy.Round(0)
			if by := a.submitBy.Round(0); !a.submitBy.IsZero() && by.Before(deadline) {
				deadline = by
			}
			return a.settleRejected(t, sub, m, hookPress{key: key, base: held, sender: sender, before: *before,
				lines: strings.Count(prompted, "\n"), deadline: deadline})
		}
	}
	return delivery, note
}

// crossSubmitLimit 限定持授权锁的那次提交：到点结束宿主子进程，结果按 UNKNOWN 记，不自动重发。测试改小。
var crossSubmitLimit = 30 * time.Second

// pastLimit 报告持授权锁的提交是否过了期限：被结束的子进程的输出、以及到点后才读到的接收都不能当真。
func pastLimit(limit time.Time, res runtime.SubmitOutcome) bool {
	return !limit.IsZero() && !time.Now().Before(limit) && (res.Kind != runtime.SubmitSent || res.Code == "late")
}

// crossSubmitReserve 留给结束子进程、收回管道，使整次提交不超过时限。
const crossSubmitReserve = time.Second

func boundedHost(h runtime.Host, deadline time.Time) runtime.Host {
	switch rt := h.(type) {
	case herdr.Runtime:
		return rt.WithDeadline(deadline)
	case rex.Runtime:
		return rt.WithDeadline(deadline)
	case orca.Runtime:
		return rt.WithDeadline(deadline)
	}
	return h
}

const (
	maxBody     = 64 << 10
	maxHeader   = 2 << 10
	maxReadback = 16 << 10
)

// 消息头原样进入收件人的 prompt，所以按实际请求号、收件人与转交者计算。
func (a *app) checkHeader(m message) error {
	if n := len(m.header()); n > maxHeader {
		return a.fail(L("消息头 %d 字节超过 2KB 上限（标题与 --set 合计），未发送：长内容放进正文文件。"), n)
	}
	return nil
}

func readAtMost(path string, n int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, n))
}

// tailBuffer 持续接收输出，只保留最后 max 字节（攒到两倍再裁，摊销拷贝）。
type tailBuffer struct {
	b       []byte
	max     int
	dropped bool
}

func (w *tailBuffer) Write(p []byte) (int, error) {
	w.b = append(w.b, p...)
	if len(w.b) > 2*w.max {
		w.b, w.dropped = append(w.b[:0:0], w.b[len(w.b)-w.max:]...), true
	}
	return len(p), nil
}

// 截掉超出部分后把起点推进到 UTF-8 字符边界，不输出半个字符。
func (w *tailBuffer) tail() ([]byte, bool) {
	b, cut := w.b, w.dropped
	if len(b) > w.max {
		b, cut = b[len(b)-w.max:], true
	}
	if cut {
		for len(b) > 0 && !utf8.RuneStart(b[0]) {
			b = b[1:]
		}
	}
	return b, cut
}

// 同步答复的回读会进入发件人的上下文：只保留最后 16KB，并给出完整读取的命令。
func (a *app) syncReadback(name string) {
	out := &tailBuffer{max: maxReadback}
	a.rt.Recent(name, 120, out, a.stderr)
	b, cut := out.tail()
	if cut {
		if !a.named() {
			a.outf(L("（回读超过 16KB，只显示最后 16KB；完整内容用下一行命令读取）\n  %s %s\n"), a.runtimeName(), a.rt.RecentCommand(name, 120))
		} else {
			a.outf(L("（回读超过 16KB，只显示最后 16KB；完整内容：%s %s）\n"), a.runtimeName(), a.rt.RecentCommand(name, 120))
		}
	}
	a.stdout.Write(b)
}

// settleSend 落账顺序：先写发件终态（权威），再补写收件箱终态；发件写失败则不写镜像。finishSend 与 autoResend 共用。
func (a *app) settleSend(t *Team, sub string, m *message) error {
	// 按回车送达是在授权锁外扫描出来的：锁内重验，两端在同一段临界区里记完。已持锁的调用方（settlePane）不重复进。
	if m.Grant != "" && m.Delivery == "SENT" && paneRegistered(m.Note) && !a.grantHeld {
		crossLockHook()
		release, err := a.grantSection(m.Grant, func() { a.recipient(t, *m) })
		if err != nil {
			return a.fail("%v", err)
		}
		defer release()
		if tt, _, why := a.recipient(t, *m); tt == nil {
			m.Delivery, m.Note, m.inflight = "NOT_SENT", why, false
		}
	}
	// 补记的送达没有经过提交前的在途行：收件箱写不进就不能让发件台账单独记成已送达。
	if m.inflight && paneRegistered(m.Note) {
		if err := a.inboxPending(t, *m); err != nil {
			return err
		}
	}
	if err := a.appendLedger(sub, *m); err != nil {
		return err
	}
	a.inboxFinal(t, *m)
	return nil
}

// release 非 nil 时（新消息路径）可在忙态 NOT_SENT 后派生后台补投，派生前释放尝试锁。
func (a *app) finishSend(t *Team, sub string, m *message, sync bool, from string, release func()) error {
	prev := lastRow(sub, m.Req)
	alreadyWaiting := prev != nil && prev.Note == "awaiting_user"
	m.dialog = false
	m.Delivery, m.Note = a.deliver(t, sub, m, sync)
	// 门内发现作废时输入门与授权锁都已放开，跨编组的还要收掉收件箱里的在途行。
	// 进门前结果不明的要先对过收件箱再改记，不能先落 NOT_SENT。
	if m.Note == noteRequestVoided && isCross(m.To) {
		if prev != nil && prev.Delivery == "UNKNOWN" {
			m.Delivery = "UNKNOWN"
		} else if err := a.settleSend(t, sub, m); err != nil {
			return err
		}
		return a.refuseVoided(t, sub, m)
	}
	if err := a.settleSend(t, sub, m); err != nil {
		return err
	}
	spawned := release != nil && a.spawnResend(t, from, m, sync, release)
	// 有后台等待者时由它在进入等待时通知；它只认得 Claude 的对话框，其他引擎的对话框拒绝由这里通知。
	unseen := false
	if r := t.role(m.To); spawned && m.dialog && r != nil {
		g, _ := parseEngine(r.Engine)
		unseen = g.kind() != "claude"
	}
	// 跨仓消息不发：通知可能晚于撤销才发出，对方编组自己的面板会显示等审批。
	if m.Delivery == "NOT_SENT" && m.Grant == "" && (m.Note == "awaiting_user" || m.dialog) && !alreadyWaiting &&
		(unseen || !spawned && !a.resendHeld(t.TeamID, m.Req)) {
		a.notifyLater(notificationFor(t, m.To, m.Req, reasonAwaitingUser()))
	}
	err := a.reportSend(t, m, sync)
	if spawned {
		a.warnf("%s", L("已在后台等待收件人空闲后补投（收件人压缩、工作中或等用户时顺延，累计最长 24h；结果见 status 或台账）。"))
	}
	return err
}

func (a *app) reportSend(t *Team, m *message, sync bool) error {
	a.outf("req=%s delivery=%s to=%s file=%s\n", m.Req, m.Delivery, m.To, m.File)
	switch {
	case m.Delivery == "SENT" && m.Note == "read_pending":
		return a.fail(L("已投递，但 120 秒内未取得答复（READ_PENDING）：按协议 get/read 补读，不重发。"))
	case m.Delivery == "SENT" && m.Note == notePaneSubmitted:
		a.outf("%s", L("这条消息已在收件人 pane 中送达，只做登记，没有重复投递。\n"))
		return nil
	case m.Delivery == "SENT":
		if r := t.role(m.To); sync && r != nil {
			a.syncReadback(a.addr(r))
		}
		return nil
	case m.Delivery == "UNKNOWN":
		return a.fail(L("投递结果不明（%s）：先 get/read 核对是否已送达，确认未送达再 --resend %s。对方输入框里可能留有没提交的正文，补投前先看一眼。"), m.Note, m.Req)
	}
	if m.Note == noteHookUnverified {
		return a.fail("%s", a.unsureHint(t, m.Req, *m))
	}
	if m.Note == noteRequestVoided {
		return a.fail(L("请求 %s 或其关联的执行请求已被取消、替代或失效，不再补投。仍需要时另发一条新消息。"), m.Req)
	}
	if m.manual {
		return a.fail(L("未投递（%s）：这条消息只能人工补投，不会后台自动补投；稍后在本 pane 再运行 --resend %s。"), m.Note, m.Req)
	}
	if m.Note == noteHookBlocked {
		return a.fail(L("未送达（hook_blocked）：被收件人的 UserPromptSubmit hook 拦下。到收件人 pane 查看原因，处理后在那里按回车即可送达；或先清空输入框（Ctrl-U），再在发件人 %s 的 pane 中用 --resend %s 补投。不会自动补投。"), cmp.Or(m.Via, m.From), m.Req)
	}
	if m.Note == "awaiting_user" {
		// 被 hook 拦下过的请求后台补投一定被拒，只给人工补投。
		task, _, _ := strings.Cut(m.Req, "/")
		if hookRejection(readLedger(filepath.Join(t.TaskDir, task)), m.Req) != nil {
			return a.fail(L("未投递（awaiting_user）：收件人正在等待用户答复，不会代答；这条消息被 hook 拦下过，只能人工补投：稍后用 --resend %s。"), m.Req)
		}
		return a.fail(L("未投递（awaiting_user）：收件人正在等待用户答复，不会代答；正文与请求号已保留，稍后用 --resend %s 补投，或后台运行 --resend %s --wait-idle 30m（等待用户期间不消耗额度）。"), m.Req, m.Req)
	}
	return a.fail(L("未投递（%s）：正文与请求号已保留，稍后用 --resend %s 补投。"), m.Note, m.Req)
}

func (a *app) cmdSend(args []string) error {
	v, help, err := a.parseArgs(args,
		L("用法：nakama send --team <id> --task <task_id> --to <成员键> --title <动作：对象> --file <正文文件>\n            [--status DONE|BLOCKED|CONTEXT_READY] [--responds-to <req>] [--reply sync|async] [--set key=value]... [--no-deliver] [--from <成员键>]\n       nakama send --team <id> --task <task_id> --to-team <编组> --title <动作：对象> --file <正文文件> [--reply async]\n       nakama send --team <id> --task <task_id> --to-team <编组> --responds-to <req> --status DONE|BLOCKED --title <动作：对象> --file <正文文件>\n       nakama send --team <id> --resend <req> [--to <成员键>] [--from <成员键>]\n       nakama send --team <id> --resend <req> --wait-idle <时长> [--from <成员键>]\n"),
		[]string{"--team", "--from", "--to", "--to-team", "--task", "--title", "--file", "--status", "--responds-to", "--reply", "--set", "--resend", "--wait-idle", "--recover"}, []string{"--no-deliver", "--background"})
	if help || err != nil {
		return err
	}
	id, err := a.resolveTeam(first(v["--team"]), "", "")
	if err != nil {
		return err
	}
	if gen := first(v["--recover"]); gen != "" {
		d, err := time.ParseDuration(first(v["--wait-idle"]))
		_, bg := v["--background"]
		if err != nil || d <= 0 || d > maxWaitIdle || !bg || len(v) != 5 || first(v["--resend"]) == "" {
			return a.fail(L("--recover 只供接回后重派后台补投使用。"))
		}
		return a.resendRecovered(id, first(v["--resend"]), gen, d)
	}
	t, err := a.st.load(id)
	if err != nil {
		return a.fail("%v", err)
	}
	if toTeam := first(v["--to-team"]); toTeam != "" {
		return a.sendCross(t, v, toTeam)
	}
	from, drift, err := a.senderOrDrift(t, first(v["--from"]))
	if err != nil {
		return err
	}
	// 发件人仅会话漂移时只有“新建消息”可以落账（见下方）；补投、转交与同步答复仍按拒绝处理。
	_, noDeliver := v["--no-deliver"]
	if drift != nil && (first(v["--wait-idle"]) != "" || first(v["--resend"]) != "" || noDeliver) {
		return a.fail("%s", a.driftText(t, L("发件人"), from))
	}
	if w := first(v["--wait-idle"]); w != "" {
		d, err := time.ParseDuration(w)
		if err != nil || d <= 0 || d > maxWaitIdle || first(v["--resend"]) == "" || first(v["--to"]) != "" {
			return a.fail(L("--wait-idle 只能与 --resend 同用（不能改收件人），时长为 1s–60m，如 30m：%s"), w)
		}
		// 每个请求只认一个等待者：取到锁的持有到退出。自动派生的取不到即静默退出；
		// 手动的照常等待和投递，只是不再重复发“等待答复”通知。
		_, a.background = v["--background"]
		rel, ok := a.tryWaiter("resend-" + first(v["--resend"]))
		if ok {
			defer rel()
			a.markWaiter(first(v["--resend"]), t.TeamID)
		} else if _, bg := v["--background"]; bg {
			return nil
		} else {
			a.quietAwait = true
		}
		err = a.autoResend(t, from, first(v["--resend"]), d, first(v["--from"]) != "")
		return err
	}
	if req := first(v["--resend"]); req != "" {
		for k := range v {
			if k != "--team" && k != "--from" && k != "--to" && k != "--resend" {
				return a.fail(L("--resend 只能与 --team / --from / --to 同用。"))
			}
		}
		return a.resend(t, from, req, first(v["--to"]), first(v["--from"]) != "")
	}

	task, title, file := first(v["--task"]), first(v["--title"]), first(v["--file"])
	if task == "" || title == "" || file == "" || first(v["--to"]) == "" {
		return a.fail(L("send 需要 --task、--to、--title 和 --file。"))
	}
	if strings.ContainsAny(title, "\r\n") {
		return a.fail(L("--title 不能换行。"))
	}
	to, err := a.memberRef(t, first(v["--to"]))
	if err != nil {
		return err
	}
	if to == from {
		return a.fail(L("不能发给自己（%s）。"), from)
	}
	fields := map[string]string{}
	if s := first(v["--status"]); s != "" {
		if s != "DONE" && s != "BLOCKED" && s != "CONTEXT_READY" {
			return a.fail(L("--status 只能是 DONE、BLOCKED 或 CONTEXT_READY。"))
		}
		fields["status"] = s
	}
	if s := first(v["--reply"]); s != "" {
		if s != "sync" && s != "async" {
			return a.fail(L("--reply 只能是 sync 或 async。"))
		}
		// 回报不是请求：带 --status 的消息若再要求答复，会在状态视图里变成一条永远等不到答复的请求。
		if fields["status"] != "" {
			return a.fail(L("--status 与 --reply 不能同用：回报不要求对方再答复。"))
		}
		fields["reply"], fields["reply_to"] = s, from
	}
	if s := first(v["--responds-to"]); s != "" {
		linkedTask, inst, _ := strings.Cut(s, "/")
		if !taskNameRe.MatchString(linkedTask) || !msgIDRe.MatchString(inst) {
			return a.fail(L("--responds-to 须为完整请求号（如 op_x/O1-001）：%s"), s)
		}
		if linkedTask != task {
			return a.fail(L("回报须使用原请求的任务：请设置 --task %s。"), linkedTask)
		}
		fields["responds_to"] = s
	}
	for _, kv := range v["--set"] {
		k, val, ok := strings.Cut(kv, "=")
		if !ok || !fieldKeyRe.MatchString(k) || val == "" || strings.ContainsAny(val, " \t\r\n") || (reservedFields[k]) {
			return a.fail(L("--set 须为 key=value（key 为小写字母和下划线，value 不含空白，且不是专用参数已有的字段）：%s"), kv)
		}
		fields[k] = val
	}
	if !readableFile(file) {
		return a.fail(L("正文文件不是普通可读文件：%s"), file)
	}
	// 最多读上限加一字节即可判定超限，不把超大文件整个读进内存。
	body, err := readAtMost(file, maxBody+1)
	if err != nil || strings.TrimSpace(string(body)) == "" {
		return a.fail(L("正文文件为空或不可读：%s"), file)
	}
	// 硬上限在建任务目录与分配请求号之前检查：超限时不留消息文件、不记台账。
	if len(body) > maxBody {
		n := int64(len(body))
		if st, err := os.Stat(file); err == nil {
			n = st.Size()
		}
		return a.fail(L("正文 %d 字节超过 64KB 上限，未发送：证据类内容改传路径，结论类内容按本角色输出格式压缩。"), n)
	}
	// 请求号尚未分配，先用最短的号预检，避免为必然超限的消息建任务目录；分配出实际号后在 allocMessage 内再精确检查。
	if err := a.checkHeader(message{Req: task + "/" + from + "-000", From: from, To: to, Title: title, Fields: fields}); err != nil {
		return err
	}
	// 回报填成了恢复控制号：在任何写台账的步骤之前改关联到原请求，之后的检查都只看原请求号。
	linkedControl, err := a.relinkResume(t, task, fields, from, to, drift == nil)
	if err != nil {
		return err
	}
	if linkedControl != "" {
		if err := a.checkHeader(message{Req: task + "/" + from + "-000", From: from, To: to, Title: title, Fields: fields}); err != nil {
			return err
		}
	}
	// 只落盘的回报请求方收不到，异步请求会一直等下去。查不到原请求或它没写 reply 的不猜。
	if orig := fields["responds_to"]; noDeliver && orig != "" && !isCross(to) && taskDirUsable(t) && taskNameRe.MatchString(task) {
		if row := lastRow(filepath.Join(t.TaskDir, task), orig); row != nil && row.Fields["reply"] == "async" {
			return a.fail(L("%s 是异步请求，--no-deliver 的回报只落盘、对方收不到；去掉 --no-deliver 重发。"), orig)
		}
	}
	// 请求或恢复控制若是被 hook 拒绝后由用户在本 pane 按回车提交的，先补记送达，回报才有生效起点可落。
	unconfirmed, err := a.proveByReport(t, task, message{From: from, To: to, Fields: fields}, drift == nil, true)
	if err != nil {
		return err
	}
	if fields["resume_req"] != "" {
		if err := a.checkHeader(message{Req: task + "/" + from + "-000", From: from, To: to, Title: title, Fields: fields}); err != nil {
			return err
		}
	}
	if err := a.checkRework(t, task, message{From: from, To: to, Fields: fields}); err != nil {
		return err
	}
	// 格式错误的结构化块落台账后会永久成为 record_errors，所以在建目录与分配请求号之前拒绝。
	if errs := checkSendBlocks(string(body), file, task, from, to, fields, declLedger(t, task)); len(errs) > 0 {
		a.noteRejection(t, task, from, to, blockKinds(errs))
		return a.fail("%s", L("正文中的结构化块格式不合规，未投递、未写台账：")+"\n  "+strings.Join(errs, "\n  "))
	}
	if taskDirUsable(t) && taskNameRe.MatchString(task) {
		if errs := checkBackfills(string(body), file, filepath.Join(t.TaskDir, task), task, from, to, fields); len(errs) > 0 {
			a.noteRejection(t, task, from, to, []string{"backfills"})
			return a.fail("%s", L("backfills 不成立，未投递、未写台账：")+"\n  "+strings.Join(errs, "\n  "))
		}
	}
	// 提示而不阻断：大正文与任务目录过多都会推高后续 prompt 与恢复成本。
	sub, created, err := a.taskSubdir(t, task, true)
	if err != nil {
		return err
	}
	if control := fields["resume_req"]; control != "" && fields["status"] != "" {
		if row := lastRow(sub, control); row != nil && (row.Delivery == "NOT_SENT" || row.Delivery == "SYNC") {
			return a.fail(L("恢复控制 %s 尚未送达；请结束本轮，收到实际恢复通知后再回报。"), control)
		}
	}
	// 恢复后的回报漏带恢复字段会被台账丢弃（整条链卡死），所以在 resume_req 守卫之后由 send 补齐；显式填错则拒绝。
	if err := a.fillResumeFields(sub, fields, from, to); err != nil {
		return err
	}
	// 恢复所指的暂停/阻塞事件若还没送达，Owner 此时发恢复会先于事件到达；必须在 allocMessage 之前拒绝，不留文件与台账行。
	if ev := fields["resumes"]; ev != "" && fields["status"] == "" {
		// UNKNOWN 只警告，与 resume_req 守卫一致：结果不明不等于未送达，核实后放行。
		if row := lastRow(sub, ev); row != nil && row.Delivery == "NOT_SENT" {
			return a.fail(L("暂停/阻塞事件 %s 仍为 NOT_SENT；请结束本轮，收到该通知后再发恢复。"), ev)
		} else if row != nil && row.Delivery == "UNKNOWN" {
			if !a.named() {
				var r *Role
				if tt, key, _ := a.recipient(t, *row); tt != nil {
					r = tt.role(key)
				}
				a.warnf(L("暂停/阻塞事件 %s 的投递结果不明（UNKNOWN）：先读取收件人的屏幕核实它是否已送达；仍继续发送恢复。")+"%s", ev, a.readHint(r))
			} else {
				a.warnf(L("暂停/阻塞事件 %s 的投递结果不明（UNKNOWN）：先用 herdr agent read 核实它是否已送达；仍继续发送恢复。"), ev)
			}
		}
	}
	if len(body) > 16384 {
		a.warnf(L("正文 %d 字节超过 16KB：正文偏长，证据类内容改传路径，结论类内容按本角色输出格式压缩。"), len(body))
	}
	if created {
		if n := len(a.listTasks(t)); n >= 5 {
			a.warnf(L("本编组已有 %d 个任务目录：交付后的新独立需求建议用户新建编组，已结任务可交由用户清理。"), n)
		}
	}
	m := message{From: from, To: to, Title: title, Fields: fields, Delivery: "NOT_SENT", Target: identCopy(t.role(to).Identity), Sender: identCopy(t.role(from).Identity)}
	if drift != nil {
		m.Sender = identCopy(drift)
		m.Note = "sender_identity_drift"
	}
	if noDeliver {
		m.Delivery = "SYNC"
	}
	inline, selfRef := inlineReqCheck(string(body), file, from, to, fields, declLedger(t, task)), false
	if err := a.allocMessage(sub, &m, task, body, func(req string) string {
		why, mismatch := inline(req)
		selfRef = selfRef || mismatch
		return why
	}); err != nil {
		if selfRef {
			a.noteRejection(t, task, from, to, []string{"self_ref"})
		}
		return err
	}
	// 请求号可能是清理或重建后重新分到的：同号的旧排队记录作废。
	a.voidQueued(t.TeamID, a.queuedPath(t.TeamID, m.Req))
	// 首条台账行之前就持有尝试锁：后台补投读到这条 NOT_SENT 时，会等本次发送结束再判断。
	restHook("send")
	lock, ok := a.lockAttempt(t, m.Req, inputLockWait)
	if !ok {
		return a.fail(L("无法取得请求 %s 的投递锁。"), m.Req)
	}
	release := sync.OnceFunc(lock)
	defer release()
	if err := a.appendLedger(sub, m); err != nil {
		return err
	}
	if linkedControl != "" {
		a.warnf(L("--responds-to 填的是恢复控制，已改为原请求：%s → %s。"), linkedControl, fields["responds_to"])
	}
	a.warnUnconfirmed(unconfirmed)
	// 只提醒不拒绝：之后用 backfills 补录是合法做法。
	if isExecRow(m) && !hasAcceptBlock(string(body)) {
		a.warnf(L("执行交接 %s 没有 nakama-acceptance 索引块，送达后若不补录，accept --strict 会报 handoff_without_block。代码任务请等它送达，在发给同一 Worker 的下一次交接里附上索引块，并加 --set backfills=%s 一并补录；没有后续交接时单独补一次。改派给其他 Worker 时按 accept --strict 的提示补录。"), m.Req, m.Req)
	}
	if isReviewRequest(m) {
		a.warnReviews(sub, task, m)
	}
	if noDeliver {
		a.outf("req=%s delivery=%s to=%s file=%s\n", m.Req, m.Delivery, m.To, m.File)
		return nil
	}
	if drift != nil {
		// 已登记 NOT_SENT 且不投递；重绑确认新会话后，由本 pane 的 --resend 补投。
		a.outf("req=%s delivery=%s to=%s file=%s\n", m.Req, m.Delivery, m.To, m.File)
		return a.fail(L("发件人会话 ID 已漂移；消息已登记为 NOT_SENT（req=%s）；先运行 %s rebind --team %s --preflight 核对，重绑后在本 pane 运行 %s send --team %s --resend %s"),
			m.Req, a.cliPrefix(), t.TeamID, a.cliPrefix(), t.TeamID, posixQuote(m.Req))
	}
	err = a.finishSend(t, sub, &m, fields["reply"] == "sync", from, release)
	// 只给自己新发且已送达的交接与审查请求：补投、转交时看到输出的未必是 Owner。
	if m.Delivery == "SENT" && (isHandoffRow(m) || isReviewRequest(m)) {
		if line := a.statusHint(t, sub, task, nil); line != "" {
			a.outf("%s\n", line)
		}
	}
	return err
}

// 漂移登记的消息在作者重绑确认新会话之前不得被任何人转交或补投：按消息本身判断，不看调用者。
// 取首个登记行的 note（补投失败会追加新行覆盖末行 note）；作者重绑后在册身份与 sender 重新兼容，即解除。
// 例外是 driftRecoverable 的消息：原作者可在自己的 pane 用 resend 人工补投。
func senderDriftPending(t *Team, sub, req string) bool {
	return senderDrifted(t, senderDriftHead(sub, req))
}

// senderDrifted 同 senderDriftPending，row 是这条请求在台账里的第一行。
func senderDrifted(t *Team, row *message) bool {
	if row == nil {
		return false
	}
	r := t.role(row.From)
	return row.Note == "sender_identity_drift" && row.Sender != nil && r != nil && r.Identity != nil && !rosterMatches(*row.Sender, *r.Identity)
}

// resendSeenHook 在记下进来时的状态后调用，只供测试排进并发次序。
var resendSeenHook = func() {}

// resend：沿用原请求号重投（重试、RESULT_REPLAY 补报）；发件人不是原作者时即为转交，原 from 不变。
func (a *app) resend(t *Team, from, req, cliTo string, explicitFrom bool) error {
	task, inst, _ := strings.Cut(req, "/")
	if !msgIDRe.MatchString(inst) {
		return a.fail(L("--resend 须为完整请求号（如 op_x/W1-003）：%s"), req)
	}
	sub, _, err := a.taskSubdir(t, task, false)
	if err != nil {
		return err
	}
	// 进来时第一次看到的状态，须在任何补记之前取：原命令可能正在补按，之后送达的这次不能再投一遍。
	seen := lastRow(sub, req)
	resendSeenHook()
	// 原作者补投自己的回报：和首次回报一样先补记。资格不符的不补记，留给锁内的检查说明原因；
	// 补记在取回报的尝试锁之前做完，两把锁不嵌套。
	var pre *message
	var unconfirmed []string
	if row := seen; row != nil && row.From == from && row.Fields["status"] != "" {
		pre = row
		send, eligible := *row, true
		switch {
		case isCross(row.To):
			if eligible = cliTo == ""; eligible {
				if err := a.crossResendGuard(t, row, explicitFrom); err != nil {
					return err
				}
				tt, key, _ := a.recipient(t, *row)
				eligible = tt != nil && tt.role(key) != nil
			}
		case cliTo != "":
			if send.To, err = a.memberRef(t, cliTo); err != nil {
				return err
			}
		default:
			eligible = t.role(row.To) != nil
		}
		if eligible && send.To != from {
			if unconfirmed, err = a.proveByStoredReport(t, sub, from, send); err != nil {
				return err
			}
		}
	}
	// 显式重投保留既有语义（含对已送达消息的 RESULT_REPLAY 补报与转交），只是与在途尝试串行。
	release, ok := a.lockAttempt(t, req, attemptWait)
	if !ok {
		return a.fail(L("请求 %s 仍有投递在进行；等它结束并重跑 status 后再处理。"), req)
	}
	defer release()
	m := lastRow(sub, req)
	if m == nil || m.File != filepath.Join(sub, inst+".md") || !readableFile(m.File) {
		return a.fail(L("台账中没有可重投的消息：%s"), req)
	}
	// 排队等锁期间别人已经送达：这次只报告，不重放。
	if seen != nil && seen.Delivery != "SENT" && m.Delivery == "SENT" {
		a.outf("req=%s delivery=SENT to=%s file=%s\n", m.Req, m.To, m.File)
		a.outf("%s", L("原命令已送达，没有重复投递。\n"))
		return nil
	}
	if m.Delivery == "SENT" && m.Note == noteInboxConfirmed && !requestLive(readLedger(sub), *m) {
		a.reportInboxConfirmed(*m)
		return nil
	}
	if pre != nil && m.To != pre.To {
		return a.fail(L("回报 %s 的收件人已改为 %s，这次没有投递；重跑这条命令。"), req, m.To)
	}
	a.warnUnconfirmed(unconfirmed)
	if senderDriftPending(t, sub, req) {
		if cliTo != "" || from != m.From || !a.atOwnPane(t, from) || !a.driftRecoverable(t, sub, req) {
			return a.fail("%s", a.senderDriftRefusal(t, sub, req, m.From))
		}
		m.manual = true
		a.warnf(L("这条消息是在会话号漂移时登记的，补投前请核对正文仍然适用：%s"), m.File)
	}
	if isCross(m.To) {
		if cliTo != "" {
			return a.fail(L("跨编组消息不能改投（--to）。"))
		}
		if err := a.crossResendGuard(t, m, explicitFrom); err != nil {
			return err
		}
		if tt, key, reason := a.recipient(t, *m); tt == nil || tt.role(key) == nil {
			// 授权撤销或收件人停用后投不了，作废的照样要能收尾。被 hook 拦过的证明不了没送达，不在这里改记。
			if rows := readLedger(sub); (m.Delivery == "UNKNOWN" || m.Delivery == "NOT_SENT") && !requestLive(rows, *m) && hookRejection(rows, req) == nil {
				return a.refuseVoided(t, sub, m)
			}
			if tt == nil {
				return a.fail("%s", reason)
			}
			return a.fail(L("收件人 %s 未在册（已停用的实例不再收发消息）。"), m.To)
		}
	} else if cliTo != "" {
		if m.To, err = a.memberRef(t, cliTo); err != nil {
			return err
		}
	} else if t.role(m.To) == nil {
		if m.Delivery == "UNKNOWN" && !requestLive(readLedger(sub), *m) {
			return a.refuseVoided(t, sub, m)
		}
		return a.fail(L("编组 %s 没有在册成员 %s（已停用的实例不再收发消息）。"), t.TeamID, m.To)
	}
	if m.To == from {
		return a.fail(L("不能发给自己（%s）。"), from)
	}
	// 被拒后用户在收件人 pane 里提交过：只登记，再投一次就重复了。改投给别人照常投递。
	if cliTo == "" {
		// 判断不了时不直接投：记成 UNKNOWN，人核对后再 --resend 一次才投递。这次投递若又没成，下次重新核对。
		switch rows := readLedger(sub); {
		case a.paneDeliveryWait(t, rows, req) != submitUnsure:
		case unverified(*m):
			// 核对只管这一次：先落账认领，之后中断下次重新核对。
			m.Delivery, m.Note, m.WaitMs = "NOT_SENT", noteHookVerified, nil
			if err := a.appendLedger(sub, *m); err != nil {
				a.warnf("%s", L("这次没有投递，核对结论没有用掉；重试前请再核对一次。"))
				return err
			}
			m.verified = true
		default:
			hint := a.unsureHint(t, req, *m)
			m.Delivery, m.Note, m.WaitMs = "UNKNOWN", noteHookUnverified, nil
			if err := a.appendLedger(sub, *m); err != nil {
				return err
			}
			return a.fail("%s", hint)
		}
		done, err := a.registerDelivery(t, sub, req, false)
		if err != nil {
			return err
		}
		if done != nil {
			a.outf("req=%s delivery=SENT to=%s file=%s\n", done.Req, done.To, done.File)
			a.outf("%s", L("这条消息已在收件人 pane 中送达，只做登记，没有重复投递。\n"))
			return nil
		}
		// 收件箱停在在途：上次补记只写成了收件箱。此时证明不了用户提交过，再投可能重复。
		if isCross(m.To) && hookRejection(readLedger(sub), req) != nil && a.inboxInFlight(t, *m) {
			return a.fail(L("请求 %s 的收件箱记录停在在途，无法确认收件人是否已经收到；没有投递。请到收件人 %s 的 pane 人工核对。"), req, m.To)
		}
		if isCross(m.To) && m.Delivery == "SENT" && paneRegistered(m.Note) {
			if handled, err := a.syncInbox(t, *m); handled {
				return err
			}
		}
	}
	// UNKNOWN 补投同样是重发正文；SENT、SYNC 的补报不拦。
	if m.Delivery == "NOT_SENT" || m.Delivery == "UNKNOWN" {
		if !requestLive(readLedger(sub), *m) {
			return a.refuseVoided(t, sub, m)
		}
		m.redeliver = true
	}
	m.Via = ""
	if from != m.From {
		m.Via = from
	}
	// 转交会追加 relayed_by，收件人也可能改变：按最终消息头检查，超限不投递。
	if err := a.checkHeader(*m); err != nil {
		return err
	}
	return a.finishSend(t, sub, m, m.Via == "" && m.Fields["reply"] == "sync", "", nil)
}

// refuseVoided 拒绝补投作废的消息。结果不明的说明人已核对过没送达：先记为未送达，"需要你"和自动收起才不再被它占着。
// 跨编组的还要收掉收件箱里的在途行；上次只写成发件台账时，再运行一次补上。
func (a *app) refuseVoided(t *Team, sub string, m *message) error {
	var inbox *Team
	if isCross(m.To) && (m.Delivery == "UNKNOWN" || m.Delivery == "NOT_SENT") {
		release, err := a.grantSection(m.Grant, func() { a.recipient(t, *m) })
		if err != nil {
			return a.fail("%v", err)
		}
		defer release()
		tt, row, err := a.inboxRow(t, *m)
		if err != nil {
			return a.fail(L("收件箱记录读不出：%v；两侧都没有改记。先按收件编组 status 的提示处理坏行，再运行 --resend %s。"), err, m.Req)
		}
		if row != nil && row.Delivery == "SENT" {
			// 结果不明的以收件箱为准补记，"需要你"和自动收起才放得开。
			if m.Delivery == "UNKNOWN" {
				m.Delivery, m.Note, m.WaitMs = "SENT", noteInboxConfirmed, nil
				if err := a.appendLedger(sub, *m); err != nil {
					return err
				}
				a.reportInboxConfirmed(*m)
				return nil
			}
			return a.fail(L("请求 %s 已作废，但收件箱记录显示收件人已经收到，两侧记录都没有改动。"), m.Req)
		}
		if row != nil && row.Delivery == "UNKNOWN" && row.Note == "in-flight" {
			inbox = tt
		}
	}
	if m.Delivery == "UNKNOWN" {
		m.Delivery, m.Note, m.WaitMs = "NOT_SENT", noteRequestVoided, nil
		if err := a.appendLedger(sub, *m); err != nil {
			return err
		}
	}
	if inbox != nil {
		final := *m
		final.Delivery, final.Note, final.WaitMs, final.inflight = "NOT_SENT", noteRequestVoided, nil, false
		if err := a.inboxWrite(t, inbox, final, false); err != nil {
			return a.fail(L("请求 %s 已记为未送达，但收件箱记录没能收尾：%v；再运行一次 --resend %s 补写，不会投递。"), m.Req, err, m.Req)
		}
	}
	return a.fail(L("请求 %s 或其关联的执行请求已被取消、替代或失效，不再补投。仍需要时另发一条新消息。"), m.Req)
}

func (a *app) reportInboxConfirmed(m message) {
	a.outf("req=%s delivery=SENT to=%s file=%s\n", m.Req, m.To, m.File)
	a.outf("%s", L("收件人已经收到（收件箱有记录），只补了发件侧记录，没有投递。\n"))
}

// Rows in one ledger can share a timestamp. Use append order to distinguish a
// fast reply during a successful prompt from one preceding a later retry.
type ledgerMessage struct {
	message
	registered, lastRow, deliveredFrom int
	// receivedFrom 是回报从哪一行起算数。事后补记的送达，收件人在被 hook 拒绝的那次投递后就可能收到了。
	blocked, receivedFrom int
}

func indexLedger(rows []message) (map[string]ledgerMessage, []string, []ledgerMessage) {
	last := make(map[string]ledgerMessage)
	var order []string
	for i, m := range rows {
		row := i + 1
		entry := last[m.Req]
		if entry.registered == 0 {
			entry.registered = row
			order = append(order, m.Req)
		}
		if entry.To != m.To {
			entry.deliveredFrom, entry.blocked, entry.receivedFrom = 0, 0, 0
		}
		if m.Delivery == "NOT_SENT" && m.Note == noteHookBlocked {
			entry.blocked = row
		}
		// A synchronous answer is already returned to its requester when recorded.
		// Replaying it later must not move that answer to another recovery cycle.
		syncAnswer := m.Delivery == "SYNC" && m.Fields["status"] != "" && last[m.Fields["responds_to"]].Fields["reply"] == "sync"
		if (m.Delivery == "SENT" || syncAnswer) && entry.deliveredFrom == 0 {
			entry.deliveredFrom = row
			if entry.To == m.To && entry.Delivery == "UNKNOWN" && entry.Note == "in-flight" {
				entry.deliveredFrom = entry.lastRow
			}
			entry.receivedFrom = entry.deliveredFrom
			if paneRegistered(m.Note) && entry.blocked > 0 {
				entry.receivedFrom = entry.blocked
			}
		}
		entry.message, entry.lastRow = m, row
		last[m.Req] = entry
	}
	// Keep the display in registration order, but apply transitions where the
	// successful attempt began. Retrying an old report cannot backdate its effect.
	var delivered []ledgerMessage
	for i, m := range rows {
		entry := last[m.Req]
		if (entry.Delivery == "SENT" && entry.deliveredFrom == i+1) ||
			(entry.Delivery == "SYNC" && entry.registered == i+1) {
			delivered = append(delivered, entry)
		}
	}
	return last, order, delivered
}

func (report ledgerMessage) answers(request message, allowLegacyDone bool) bool {
	// Direct legacy DONEs can omit the version. A report consuming a resume must match it.
	// A request without handoff (Owner review requests usually carry none, while an Advisor
	// reply must) is not version-filtered; a versioned request is still compared strictly.
	return report.From == request.To && report.To == request.From &&
		versionAnswers(request, report.message, allowLegacyDone) &&
		(report.Delivery == "SENT" || (report.Delivery == "SYNC" && request.Fields["reply"] == "sync"))
}

// fromPreviousRound 报告 req 是否确认属于上一轮：没送到的最终回报，登记在所回请求的恢复控制之前，
// 或消费字段指向更早的恢复控制。结果不明的可能已经送达，仍走核对提示。
func fromPreviousRound(req string, last map[string]ledgerMessage, delivered []ledgerMessage) bool {
	m := last[req]
	if m.Delivery != "NOT_SENT" || !finalReport(m.message) || isCross(m.To) {
		return false
	}
	orig, ok := last[m.Fields["responds_to"]]
	if !ok || orig.To != m.From || orig.From != m.To {
		return false
	}
	_, resume := replyStateResume(orig.Req, last, delivered, "WAITING")
	consumed := m.Fields["resume_req"]
	return resume.Req != "" && (m.registered < resume.receivedFrom || consumed != "" && consumed != resume.Req)
}

// inRound 表示回报是请求这一轮的：首次登记在请求送达（或恢复控制送达）之后，消费字段与本轮恢复控制一致。
// 按首次登记位置算，之后补报同一个请求号不改变归属。
func (report ledgerMessage) inRound(request, resume ledgerMessage) bool {
	x := report.Fields
	// 无消费字段的旧式恢复仍可回报。带消费字段的回报必须命中已送达的本轮控制。
	linked := x["resume_req"] != "" || x["resumes"] != "" || resume.Fields["execution_request"] != ""
	return report.registered >= max(request.receivedFrom, resume.receivedFrom) &&
		(!linked || resume.Req != "" && x["resume_req"] == resume.Req && x["resumes"] == resume.Fields["resumes"])
}

func versionAnswers(request, report message, allowLegacyDone bool) bool {
	version := report.Fields["handoff"]
	return request.Fields["handoff"] == "" || version == request.Fields["handoff"] ||
		(allowLegacyDone && version == "" && report.Fields["status"] == "DONE")
}

// replyState 推导单个请求的答复状态：从给定初态出发，按已送达的回报、替代、取消与停点逐行推进。
// 纯函数，只读台账行；rows 为本台账已送达行，跨编组请求由调用方给出 state 并传 nil。
func replyState(req string, last map[string]ledgerMessage, rows []ledgerMessage, state string) string {
	state, _ = replyStateResume(req, last, rows, state)
	return state
}

// replyStateResume 同 replyState，并返回等待中的停点所对应的已消费恢复控制（无则为零值）。
// observe 可选：每次状态迁移后以新状态与触发它的行调用。
func replyStateResume(req string, last map[string]ledgerMessage, rows []ledgerMessage, state string, observe ...func(string, ledgerMessage)) (string, ledgerMessage) {
	m := last[req].message
	cancel, event := "", ""
	var resume ledgerMessage
	for _, row := range rows {
		other, x := row.Req, row.Fields
		if x["responds_to"] == req && x["status"] != "" {
			// 无消费字段的旧式恢复仍可回报。带消费字段的回报必须命中已送达的本轮控制。
			if !row.answers(m, resume.Req == "") || state != "WAITING" || !row.inRound(last[req], resume) {
				continue
			}
		}
		prev := state
		switch {
		case state == "REPLIED" || state == "SUPERSEDED" || state == "CANCELLED":
		case slices.Contains(splitReqs(x["replaces"]), req):
			state = "SUPERSEDED"
		case cancelsReq(x["cancels"], req, row.To, m.To):
			cancel = other
		case cancel != "" && x["responds_to"] == cancel && x["status"] == "DONE" && row.answers(last[cancel].message, true):
			state = "CANCELLED"
		case x["responds_to"] == req && x["status"] == "DONE":
			state = "REPLIED"
		case x["responds_to"] == req && x["status"] == "BLOCKED":
			state, event = "BLOCKED", other
		case x["responds_to"] == req && x["status"] == "CONTEXT_READY":
			state, event = "PAUSED", other
		case event != "" && x["status"] == "" && x["resumes"] == event &&
			row.registered >= last[event].deliveredFrom && row.Delivery == "SENT" && kindOf(row.From) == "owner" && row.To == m.To &&
			x["handoff"] == m.Fields["handoff"] && (x["execution_request"] == "" || x["execution_request"] == req):
			state, event, resume = "WAITING", "", row
		}
		if state != prev {
			for _, f := range observe {
				f(state, row)
			}
		}
	}
	return state, resume
}

// cancelsReq 报告取消消息是否作用于请求 req。一次列多个请求时只对发给同一收件人的生效：
// 收件人的确认不能替别人确认停写。
func cancelsReq(cancels, req, cancelTo, reqTo string) bool {
	ids := splitReqs(cancels)
	return slices.Contains(ids, req) && (len(ids) == 1 || cancelTo == reqTo)
}

// taskReport 是一个任务的只读视图：status 打印，同仓编组汇总只读其计数。
type taskReport struct {
	Name     string       `json:"task_id"`
	Messages int          `json:"messages"`
	Open     int          `json:"open"`
	Items    []reportItem `json:"items"`
	// Progress 只在 status --repo 且调用者可看进度时填写。
	Progress *taskProgress `json:"progress"`
}

type reportItem struct {
	Req   string `json:"req"`
	From  string `json:"from"`
	To    string `json:"to"`
	Title string `json:"title"`
	State string `json:"state"` // NOT_SENT | UNKNOWN | WAITING | BLOCKED | PAUSED

	// Settled：续做、恢复类消息所指的原请求已结束，无需补投。
	Settled bool `json:"settled,omitempty"`

	// previousRound：恢复前写的、没送到的回报。不算这一轮的，也不再叫人补投。
	previousRound bool

	hint   string
	msg    message
	at     string // 当前状态的起算时刻
	report string // BLOCKED 回报的正文文件
}

// isRequest：要求答复、确已送出或结果不明、且不是恢复控制的消息。status 的未结请求与 report 共用。
func isRequest(m message) bool {
	return m.Fields["reply"] != "" && m.Delivery != "NOT_SENT" && !(m.Fields["status"] == "" && m.Fields["resumes"] != "")
}

// newTaskGrace 只用于提示（status、attention、面板）：新任务先落正文、后写首行台账，刚建时不该误报。
// 收起门禁不用宽限：那一刻分不清是刚建还是丢了记录，放过会让丢失的请求没人跟。
const newTaskGrace = 10 * time.Second

// unreadHidden 代替任务名：台账读不出就判断不了里面有没有跨仓请求。
const unreadHidden = "?"

// visibleUnread 是给人看的 unreadTasks：外组观看者只知道有读不出的记录。
func (a *app) visibleUnread(t *Team) []string {
	out := a.unreadTasks(t)
	if len(out) == 0 || out[0] == "." || !a.foreignViewer(t) || !a.mayHoldCross(t) {
		return out
	}
	return []string{unreadHidden}
}

// lostLedger：任务里有消息正文，台账却缺失或没有一行有效。是丢了记录，不是空任务。
func lostLedger(reads *ledgerReads, sub string, grace time.Duration) bool {
	rows, problem := reads.checked(sub)
	return lostRows(sub, rows, problem, grace)
}

// lostRows 同上，用调用方已经读到的那一份。
func lostRows(sub string, rows []message, problem ledgerProblem, grace time.Duration) bool {
	if problem.Unreadable || len(rows) > 0 {
		return problem.Unreadable
	}
	// 列不出正文时不能当空任务；目录刚被删除除外。
	bodies, err := readDir(sub)
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	return slices.ContainsFunc(bodies, func(f os.DirEntry) bool {
		id, md := strings.CutSuffix(f.Name(), ".md")
		if !md || !msgIDRe.MatchString(id) {
			return false
		}
		info, err := f.Info()
		return grace <= 0 || err == nil && time.Since(info.ModTime()) > grace
	})
}

// unreadTasks 列出读不出台账的任务；这样的任务 taskReports 里没有条目，不能当作空闲。
// 任务目录本身读不了时给 "."。面板、status、attention 共用这一个判断。
func (a *app) unreadTasks(t *Team) []string { return a.unreadTasksAfter(t, newTaskGrace) }

func (a *app) unreadTasksAfter(t *Team, grace time.Duration) (out []string) {
	if !taskDirUsable(t) {
		if t.TaskDir != "" {
			if _, err := os.Stat(t.TaskDir); err != nil && !errors.Is(err, os.ErrNotExist) {
				return []string{"."}
			}
		}
		return nil
	}
	ents, err := readDir(t.TaskDir)
	if err != nil {
		return []string{"."}
	}
	for _, e := range ents {
		if !e.IsDir() || !taskNameRe.MatchString(e.Name()) {
			continue
		}
		sub := filepath.Join(t.TaskDir, e.Name())
		// 打开方式与读台账一致（跟随符号链接）；不是普通文件的不打开。
		st, err := os.Stat(filepath.Join(sub, ledgerName))
		unread := err != nil && !errors.Is(err, os.ErrNotExist) || err == nil && !st.Mode().IsRegular()
		if unread || lostLedger(a.reads, sub, grace) {
			out = append(out, e.Name())
		}
	}
	return out
}

// shownRows 给只读视图改写台账副本：被拦过又记成结果不明、记录读得全后确定没提交过的，按未送达看。
func (a *app) shownRows(t *Team, rows []message) []message {
	shown := map[string]bool{}
	for _, m := range rows {
		if _, seen := shown[m.Req]; !seen && unverified(m) {
			shown[m.Req] = hookRejection(rows, m.Req) != nil && a.paneDelivery(t, rows, m.Req) == submitNone
		}
	}
	out := slices.Clone(rows)
	for i := range out {
		if unverified(out[i]) && shown[out[i].Req] {
			out[i].Delivery = "NOT_SENT"
		}
	}
	return out
}

// visibleTaskReports 是给人看的任务清单，见 shownRows。据此放行收起等动作的判断用 taskReports。
// 先按观看者过滤再判断送达状态：看不到的跨仓请求不参与后面的任何提示。
func (a *app) visibleTaskReports(t *Team) []taskReport {
	return a.reportsOf(t, func(t *Team, rows []message) []message { return a.shownRows(t, a.visibleRows(t, rows)) })
}

// taskReports 按台账推导未答复请求与未送达消息。只读，是给人和压缩后的角色看的线索；
// 请求是否结清仍由各角色按协议裁决。hint 挂在状态行之后，不计入 open：open 只统计等待、阻塞、停点与未送达的请求。
func (a *app) taskReports(t *Team) []taskReport {
	return a.reportsOf(t, func(_ *Team, rows []message) []message { return rows })
}

func (a *app) reportsOf(t *Team, view func(*Team, []message) []message) []taskReport {
	binding := map[string]string{} // 收件人 -> 绑定标签，一次 status 只对每个收件人查一次
	var out []taskReport
	for _, task := range a.taskNames(t) {
		dir := filepath.Join(t.TaskDir, task)
		last, order, delivered := indexLedger(view(t, a.reads.rows(dir)))
		if len(order) == 0 {
			continue
		}
		rows, problem := a.reads.checked(dir)
		items, moot := []reportItem{}, mootFrom(rows, problem)
		for _, req := range order {
			m := last[req].message
			item := func(state string) reportItem {
				return reportItem{Req: req, From: m.From, To: m.To, Title: m.Title, State: state, msg: m, at: m.At}
			}
			// 授权失效后没送到、没答复的跨仓消息不再需要处理：列出但不计入 open，也不冒充 DONE / BLOCKED。
			if isCross(m.To) && (m.Delivery != "SENT" || isRequest(m) && a.reads.crossReply(t, req, m.To) != "REPLIED") {
				if peer, _ := splitCross(m.To); a.grantMoot(t, peer, m.Grant) {
					it := item(stateRevoked)
					it.Settled, it.hint = true, L("授权已撤销，不再需要答复")
					if moot == nil {
						moot = map[string]bool{}
					}
					moot[req] = true
					items = append(items, it)
					continue
				}
			}
			if m.Delivery == "NOT_SENT" || m.Delivery == "UNKNOWN" {
				it := item(m.Delivery)
				if it.Settled = moot[req]; it.Settled {
					it.hint = L("原请求已结清，无需补投")
				} else if (m.Delivery == "NOT_SENT" || m.Delivery == "UNKNOWN") && !requestLive(rows, m) && a.paneDelivery(t, rows, req) == submitNone {
					// 仍计入 open（fixture 规定），只是不再提示补投。用户可能已在收件人 pane 里提交的，照旧说明。
					it.hint = L("已被取消、替代或失效，不再补投")
					if m.Delivery == "UNKNOWN" {
						it.hint = fmt.Sprintf(L("已被取消、替代或失效，不再补投。确认没送达后在 %s 的 pane 中运行 %s send --team %s --resend %s 登记，不会投递。"), cmp.Or(m.Via, m.From), a.cliPrefix(), t.TeamID, posixQuote(req))
					}
				} else if fromPreviousRound(req, last, delivered) && hookRejection(rows, req) == nil && a.paneDelivery(t, rows, req) == submitNone {
					it.previousRound, it.hint = true, L("请求已恢复，这是恢复前的旧回报，不用补投。")
				} else {
					it.hint = a.resendHint(t, dir, req, m)
				}
				items = append(items, it)
			}
			// 确证没送出去的请求只列为未送达，不再同时算作等待答复。
			if !isRequest(m) {
				continue
			}
			state := "WAITING"
			rows := delivered
			if isCross(m.To) {
				// 跨编组回复不在本台账：只认收件箱里已送达的 DONE / BLOCKED。
				state = a.reads.crossReply(t, req, m.To)
				rows = nil
			}
			state = replyState(req, last, rows, state)
			if state == "WAITING" || state == "BLOCKED" || state == "PAUSED" {
				it := item(state)
				if state == "BLOCKED" {
					report := func(m message) {
						if m.Fields["responds_to"] == req && m.Fields["status"] == "BLOCKED" {
							it.at, it.report = m.At, m.File
						}
					}
					for _, row := range rows {
						report(row.message)
					}
					if dir, err := inboxDir(t, false); isCross(m.To) && err == nil {
						for _, row := range inboxLatest(a.reads.rows(dir)) {
							if row.From == m.To && row.Delivery == "SENT" {
								report(row)
							}
						}
					}
				}
				// 收件人绑定失配时其回报会被发送端拒绝，WAITING 因此永远不会结清；提示不计入 open。
				if state == "WAITING" {
					it.hint = a.bindingHint(t, m, binding)
				}
				items = append(items, it)
			}
		}
		open := 0
		for _, it := range items {
			if !it.Settled {
				open++
			}
		}
		out = append(out, taskReport{Name: task, Messages: len(order), Open: open, Items: items})
	}
	return out
}

func (a *app) bindingHint(t *Team, m message, cache map[string]string) string {
	to := m.To
	tt, key, _ := a.recipient(t, m)
	if tt == nil || tt.role(key) == nil {
		return ""
	}
	r := tt.role(key)
	if r.Rest != nil {
		return ""
	}
	label, ok := cache[to]
	if !ok {
		label, _ = a.rebindRoleBinding(r)
		cache[to] = label
	}
	// 只提示 candidate 与 resumable（Rex 空闲 shell，可由 rebind 接回）：unverified 还包括宿主不可达、观测失败，那不是绑定问题，提示只会增加噪声。
	if label != "candidate" && label != "resumable" {
		return ""
	}
	return fmt.Sprintf(L("收件人 %s 绑定失配（binding=%s）：其回报会被发送端拒绝；运行 %s rebind --team %s --preflight 核对"),
		to, label, a.cliPrefix(), tt.TeamID)
}

// 未送达消息的补投提示。补投者取台账末行的 Via（转交者），否则取原发件人：resend 以当前 pane 解析发件人，
// 非原作者即记为转交；沿用末行 Via，以保留上一次转交的身份。只提示，不自动补投。
// fillResumeFields 补齐恢复后回报漏带的 resume_req / resumes。仅当原请求按已送达台账正等待一次已消费、带 execution_request 的恢复控制，
// 且本消息方向（原收件人回给原发件人）与交接版本相符时生效；空缺字段取该控制的值，显式给出不同值则报错、不写消息。
func (a *app) fillResumeFields(sub string, fields map[string]string, from, to string) error {
	req := fields["responds_to"]
	if req == "" || fields["status"] == "" || isCross(to) {
		return nil
	}
	last, _, delivered := indexLedger(readLedger(sub))
	orig, ok := last[req]
	if !ok || orig.To != from || orig.From != to || (orig.Fields["handoff"] != "" && fields["handoff"] != orig.Fields["handoff"]) {
		return nil
	}
	state, resume := replyStateResume(req, last, delivered, "WAITING")
	if state != "WAITING" || resume.Req == "" || resume.Fields["execution_request"] == "" {
		return nil
	}
	if key, want := bindResume(fields, resume); key != "" {
		return a.fail(L("恢复字段不一致：%s 应为 %s，收到 %s；未发送。"), key, want, fields[key])
	}
	return nil
}

// bindResume 把 fields 缺少的 resume_req / resumes 按控制补齐；已填了别的值时返回该字段与应填值，不改 fields。
func bindResume(fields map[string]string, control ledgerMessage) (key, want string) {
	values := [][2]string{{"resume_req", control.Req}, {"resumes", control.Fields["resumes"]}}
	for _, v := range values {
		if got := fields[v[0]]; got != "" && got != v[1] {
			return v[0], v[1]
		}
	}
	for _, v := range values {
		if v[1] != "" {
			fields[v[0]] = v[1]
		}
	}
	return "", ""
}

// relinkResume 处理 --responds-to 指向本任务某条恢复控制的回报（MSG-16）：这条控制正是原请求当前已消费的
// 恢复时，把 fields 改关联到原请求并返回控制号；否则拒绝。不是这种回报时返回空串，不改 fields。
// 唯一的写入是补记：控制被 hook 拦下后由用户在本 pane 提交，且补记后能通过全部核对。
func (a *app) relinkResume(t *Team, task string, fields map[string]string, from, to string, verified bool) (string, error) {
	req := fields["responds_to"]
	if req == "" || fields["status"] == "" || isCross(to) || !taskDirUsable(t) || !taskNameRe.MatchString(task) {
		return "", nil
	}
	sub := filepath.Join(t.TaskDir, task)
	var rows []message
	var control *message
	read := func() error {
		owned, diags, problem := readOwnedLedger(filepath.Join(sub, ledgerName), task)
		rows, control = owned, nil
		for i := range rows {
			if rows[i].Req == req {
				control = &rows[i]
			}
		}
		if control == nil && problem == "" && len(diags) > 0 {
			problem = strings.Join(diags, "; ")
		}
		if problem != "" {
			return a.fail(L("台账无法核对，未发送：%s"), problem)
		}
		return nil
	}
	if err := read(); err != nil {
		return "", err
	}
	if control == nil || !isResumeControl(*control) {
		return "", nil
	}
	stop, orig := control.Fields["resumes"], ""
	for _, m := range rows {
		if m.Req == stop && (m.Fields["status"] == "BLOCKED" || m.Fields["status"] == "CONTEXT_READY") {
			orig = m.Fields["responds_to"]
		}
	}
	if exec := control.Fields["execution_request"]; orig == "" || exec != "" && exec != orig {
		return "", a.fail(L("%s 是恢复控制，但台账无法确定它恢复的原请求（停点 %s），未发送。若要说明不接受这条恢复，请发不带 --status 的普通消息。"), req, stop)
	}
	refuse := func(why string) (string, error) {
		return "", a.fail(L("%s 是恢复控制，它恢复的原请求是 %s；%s，未发送。若要说明不接受这条恢复，请发不带 --status 的普通消息。"), req, orig, why)
	}
	// unconfirmed 按控制末行拒绝：UNKNOWN 不推断结果，其余用 why。
	unconfirmed := func(why string) (string, error) {
		if control.Delivery == "UNKNOWN" {
			why = L("控制 %s 的投递结果不明，请发件人先核对投递")
		}
		return refuse(fmt.Sprintf(why, req))
	}
	// check 按 ledger 判断这条控制能否代表原请求的当前恢复，通过时改写 fields。
	check := func(ledger []message) (why string) {
		last, _, delivered := indexLedger(ledger)
		o, ok := last[orig]
		c := last[req].message
		switch {
		case !ok:
			return L("台账里没有原请求")
		case o.To != from || o.From != to || c.To != from:
			return fmt.Sprintf(L("%s 不是这条请求的收件人，或回报没有发给原发件人"), from)
		case o.Fields["handoff"] != "" && fields["handoff"] != o.Fields["handoff"]:
			return fmt.Sprintf(L("回报的 handoff 应为 %s"), o.Fields["handoff"])
		}
		if current, newer := replacedResume(ledger, orig, stop, req, from); current != "" {
			return fmt.Sprintf(L("%s 已被 %s 替换，但生效的仍是它；核对做的确实是停点 %s 之后的工作，再用原请求号回报，并显式带 --set resume_req=%s --set resumes=%s"),
				current, newer, stop, current, stop)
		}
		if dead := deadRequests(ledger); dead[orig] || dead[req] || dead[stop] {
			return L("原请求、控制或停点已被取消、替代或失效")
		}
		applied := false
		state, resume := replyStateResume(orig, last, delivered, "WAITING", func(s string, row ledgerMessage) {
			applied = applied || s == "WAITING" && row.Req == req
		})
		switch {
		case state == "WAITING" && resume.Req == req:
		case state == "REPLIED":
			return L("原请求已结清")
		case state == "WAITING" && resume.Req != "":
			return fmt.Sprintf(L("原请求当前生效的恢复是 %s"), resume.Req)
		case applied:
			return L("这条控制生效后原请求又已停下")
		default:
			return L("这条控制没有生效，请发件人核对版本与停点")
		}
		next := maps.Clone(fields)
		next["responds_to"] = orig
		if key, want := bindResume(next, resume); key != "" {
			return fmt.Sprintf(L("%s 应为 %s，收到 %s"), key, want, next[key])
		}
		maps.Copy(fields, next)
		return ""
	}
	if control.Delivery != "SENT" {
		// 持锁者可能正在补投或结算，等它结束再读。
		release, ok := a.lockAttempt(t, req, inputLockWait)
		if !ok {
			return unconfirmed(L("控制 %s 正在投递，稍后重发这条回报"))
		}
		defer release()
		if err := read(); err != nil {
			return "", err
		}
	}
	switch {
	case control.Delivery == "SENT":
		if why := check(rows); why != "" {
			return refuse(why)
		}
	case (control.Delivery == "NOT_SENT" || unverified(*control)) && deliveryProof(a.paneDeliveryWait(t, rows, req), verified) != "":
		// 先在内存里按补记之后的台账核对，通不过就不写。
		sent := *hookRejection(rows, req)
		sent.Delivery, sent.Note = "SENT", notePaneSubmitted
		if why := check(append(slices.Clip(rows), sent)); why != "" {
			return refuse(why)
		}
		m, err := a.registerDelivery(t, sub, req, verified)
		if err != nil {
			return "", err
		}
		if m == nil {
			return unconfirmed(L("控制 %s 尚未送达"))
		}
	default:
		return unconfirmed(L("控制 %s 尚未送达"))
	}
	return req, nil
}

// blockedResumes 找能让原请求当前停点继续、末次提交被 hook 拦下的控制；proven 是其中能证明用户已提交的。
func (a *app) blockedResumes(t *Team, rows []message, fields map[string]string, from, to string, verified bool) (blocked, proven []string) {
	orig := fields["responds_to"]
	last, order, delivered := indexLedger(rows)
	o, ok := last[orig]
	if !ok || o.To != from || o.From != to || o.Fields["handoff"] != "" && fields["handoff"] != o.Fields["handoff"] {
		return nil, nil
	}
	// replyStateResume 返回的恢复控制在再次停下后仍指上一轮，停点只能从状态迁移里取。
	stop := ""
	state, _ := replyStateResume(orig, last, delivered, "WAITING", func(s string, row ledgerMessage) {
		if stop = ""; s == "BLOCKED" || s == "PAUSED" {
			stop = row.Req
		}
	})
	if state != "BLOCKED" && state != "PAUSED" {
		return nil, nil
	}
	dead := deadRequests(rows)
	for _, req := range order {
		c := last[req]
		if !resumesStop(c.message, o.message, stop, from) || dead[orig] || dead[req] || dead[stop] || hookRejection(rows, req) == nil {
			continue
		}
		if key, _ := bindResume(maps.Clone(fields), c); key != "" {
			continue
		}
		blocked = append(blocked, req)
		if deliveryProof(a.paneDelivery(t, rows, req), verified) != "" {
			proven = append(proven, req)
		}
	}
	return blocked, proven
}

// isResumeControl：Owner 发出、让停下的请求继续的控制。
func isResumeControl(m message) bool {
	return kindOf(m.From) == "owner" && m.Fields["status"] == "" && m.Fields["resumes"] != "" && m.Fields["cancels"] == "" && m.Fields["reply"] != "sync"
}

// resumesStop 报告控制 c 是否发给 to、让 orig 从停点 stop 继续。
func resumesStop(c, orig message, stop, to string) bool {
	exec := c.Fields["execution_request"]
	return isResumeControl(c) && c.Fields["resumes"] == stop && c.To == to && c.Fields["handoff"] == orig.Fields["handoff"] && (exec == "" || exec == orig.Req)
}

// replacedResume：req 与当前生效的控制是“后一条用 replaces 替换前一条”的一对，且前一条只因这次替换失效时，
// 返回生效的控制号与替换它的控制号。
func replacedResume(rows []message, orig, stop, req, from string) (current, newer string) {
	last, order, delivered := indexLedger(rows)
	o := last[orig].message
	state, resume := replyStateResume(orig, last, delivered, "WAITING")
	if state != "WAITING" || resume.Req == "" || last[resume.Req].Delivery != "SENT" || !resumesStop(last[resume.Req].message, o, stop, from) {
		return "", ""
	}
	for _, c := range order {
		m := last[c].message
		if c != resume.Req && (req == resume.Req || req == c) && slices.Contains(splitReqs(m.Fields["replaces"]), resume.Req) &&
			m.Delivery == "SENT" && resumesStop(m, o, stop, from) {
			newer = c
		}
	}
	if dead := deadRequests(rows); newer == "" || dead[orig] || dead[stop] || dead[newer] {
		return "", ""
	}
	for _, m := range rows {
		for _, k := range []string{"cancels", "replaces", "invalidates"} {
			if slices.Contains(splitReqs(m.Fields[k]), resume.Req) && (k != "replaces" || m.Req != newer) {
				return "", ""
			}
		}
	}
	return resume.Req, newer
}

func lastRow(sub, req string) *message {
	return rowOf(readLedger(sub), req)
}

// rowOf 返回 rows 中 req 的末行。
func rowOf(rows []message, req string) *message {
	var m *message
	for _, e := range rows {
		if e.Req == req {
			e := e
			m = &e
		}
	}
	return m
}

func identCopy(i *Ident) *Ident {
	if i == nil {
		return nil
	}
	c := *i
	return &c
}

// 观测身份是否仍是冻结目标：session 为空的目标只接受 fillSession 的单向补全。
func sameTarget(target, got Ident) bool {
	if target.Session == "" {
		_, ok := fillSession(target, got)
		return ok || got == target
	}
	return got == target
}

// 在册身份与冻结目标兼容：任一方 session 为空时允许另一方是它的单向补全（send 不写编组状态，在册值可能一直为空）。
func rosterMatches(target, roster Ident) bool {
	return sameTarget(target, roster) || sameTarget(roster, target)
}

// 指令仍有效：它本身没有出现在任何一行的 cancels / replaces / invalidates 中（替代它的还没送达也算，旧交接不得抢投），
// 它关联的执行请求（execution_request / resumes / responds_to）没有作废（见 voidedRequests）。
// 补投、status 与 attention 共用。
func requestLive(ledger []message, m message) bool {
	// 替代消息不因它自己的 replaces 而作废；原请求另被别人取消或替代的照样作废。
	voided := voidedRequests(slices.DeleteFunc(slices.Clone(ledger), func(e message) bool { return e.Req == m.Req }))
	// 取消消息要送到才能生效，不因它要取消的请求而作废。
	for _, v := range splitReqs(m.Fields["cancels"]) {
		delete(voided, v)
	}
	return !deadRequests(ledger)[m.Req] && relatedRequestsLive(voided, m)
}

// voidedRequests 收集连带关联消息一起作废的请求：被取消或失效的（取消还没送达也算，补投不得抢在它前面），
// 以及替代它的请求可能已经送达的。替代没送出时收件人仍在做原请求，补充照常投递；原请求自己从没送出过的除外。
func voidedRequests(ledger []message) map[string]bool {
	out, lastDelivery := map[string]bool{}, map[string]string{}
	for _, e := range ledger {
		if e.Delivery == "SENT" {
			out[e.Req] = true
		}
		lastDelivery[e.Req] = e.Delivery
	}
	for req, d := range lastDelivery {
		if d == "UNKNOWN" || d == "SYNC" {
			out[req] = true
		}
	}
	voided, replaced := map[string]bool{}, map[string][]string{}
	for _, e := range ledger {
		for _, k := range []string{"cancels", "replaces", "invalidates"} {
			for _, v := range strings.Split(e.Fields[k], ",") {
				if v != "" && (k != "replaces" || out[e.Req] || !out[v]) {
					voided[v] = true
				}
				if v != "" && k == "replaces" {
					replaced[e.Req] = append(replaced[e.Req], v)
				}
			}
		}
	}
	// 替代成链时，中间那份没送达也不影响：末端送达后，更早的都作废。
	seen := map[string]bool{}
	var through func(req string)
	through = func(req string) {
		for _, v := range replaced[req] {
			if !seen[v] {
				seen[v], voided[v] = true, true
				through(v)
			}
		}
	}
	for req := range replaced {
		if out[req] {
			through(req)
		}
	}
	return voided
}

// deadRequests 收集台账中已被取消、替代或失效的请求号；一次构造，多次判定时复用。
func deadRequests(ledger []message) map[string]bool {
	dead := map[string]bool{}
	for _, e := range ledger {
		for _, k := range []string{"cancels", "replaces", "invalidates"} {
			for _, v := range strings.Split(e.Fields[k], ",") {
				if v != "" {
					dead[v] = true
				}
			}
		}
	}
	return dead
}

func requestLiveWith(dead map[string]bool, m message) bool {
	return !dead[m.Req] && relatedRequestsLive(dead, m)
}

// relatedRequestsLive 只查 m 关联的请求是否存活，不看 m 自身。
func relatedRequestsLive(dead map[string]bool, m message) bool {
	for _, k := range []string{"execution_request", "resumes", "responds_to"} {
		// 跨编组回复的 responds_to 指向对方编组的请求号，不能用本组台账的 dead 集合判定。
		if k == "responds_to" && isCross(m.To) {
			continue
		}
		if v := m.Fields[k]; v != "" && dead[v] {
			return false
		}
	}
	return true
}

// awaitingUserCap 是不消耗 --wait-idle 额度的等待的硬上限：人工补投按等用户答复的累计时间算；
// 自动派出的补投从第一次开始等起就固定了最晚时刻，一切耗时都算在内。测试可改小。
var awaitingUserCap = 24 * time.Hour

// waitState 记录补投的等待期限：awaiting 期间 deadline 顺延，累计 awaited 不得超过 awaitingUserCap。
type waitState struct {
	deadline time.Time
	awaited  time.Duration
	onAwait  func() // 首次进入“等用户答复”时调用一次
	notified bool
	slow     bool      // 后台等待：问得更稀
	pace     *rex.Pace // 跨多次重进保留
	// wanted 报告这条消息是否还该投（请求有效、成员仍在）；每个 rexWaitChunk 问一次。nil 不问。
	wanted func() bool
	moot   func() bool // 跨仓消息：授权在等待中失效即停
	shell  bool        // 标准 send：收件人停在提示符、只剩后台命令时也可投递
	// patient：自动派出的后台补投。派完就没人会再发起，收件人压缩或在忙的时间不能算进期限。
	patient bool
	since   time.Time // 第一次开始等的时刻，跨多次重进保留
	busy    bool      // 上一轮看到收件人压缩或在忙
	// started：已经开始探测收件人。没开始就到时的排队记录要留下。
	started bool
	// record：这次等待超时要决定一条排队记录删不删。
	record bool
}

func acceptsInput(st string, shell bool) bool { return shell || st == "idle" || st == "done" }

const (
	maxWaitIdle = 60 * time.Minute
	attemptWait = 4 * time.Minute // 覆盖首次发送最多 60 秒的空闲等待与 120 秒的同步等待
)

// autoResend：后台等收件人空闲后补投一条确认未送达的消息。只处理 NOT_SENT；已送达即退出，结果不明停下。
// 等待在锁外：working 用 agent wait，idle 但处于压缩窗口时轮询压缩锁；deadline 只约束提交之前。
func (a *app) autoResend(t *Team, from, req string, d time.Duration, explicitFrom bool) error {
	task, inst, _ := strings.Cut(req, "/")
	if !msgIDRe.MatchString(inst) {
		return a.fail(L("--resend 须为完整请求号（如 op_x/W1-003）：%s"), req)
	}
	sub, _, err := a.taskSubdir(t, task, false)
	if err != nil {
		return err
	}
	// 只有带 --recover 派出的进程沿排队记录接续身份、并在退出时决定记录去留；人工与手传 --background 不变。
	queued := a.queued
	ws := &waitState{deadline: waitNow().Add(d), slow: a.background, shell: true, patient: a.background, record: queued != nil}
	if queued != nil {
		defer func() { a.settleResend(t, sub, *queued, ws.deadline, ws.started) }()
	}
	if m := lastRow(sub, req); m != nil && isCross(m.To) {
		if err := a.crossResendGuard(t, m, explicitFrom); err != nil {
			return err
		}
	}
	warned := false
	for {
		// 后台进程据末行决定输入和登记，读不全就停；人工 --resend 不变。
		if _, sure := ledgerFor(sub, req); a.background && !sure {
			a.readFailed = true
			return a.fail(L("未投递（%s）：台账一时读不全，记录保留。"), "ledger_incomplete")
		}
		if done, err := a.lockAndRegister(t, sub, req); err != nil {
			return err
		} else if done {
			continue
		}
		m := lastRow(sub, req)
		restHook("auto-resend-read")
		switch {
		case m == nil || m.File != filepath.Join(sub, inst+".md") || !readableFile(m.File):
			// 只有确认请求或正文没了，收尾才删排队记录。
			if _, err := originOf(sub, req); queued != nil && !errors.Is(err, errOriginGone) {
				a.readFailed = true
			}
			return a.fail(L("台账中没有可重投的消息：%s"), req)
		case m.Delivery == "SENT":
			a.outf("req=%s delivery=SENT to=%s file=%s\n", m.Req, m.To, m.File)
			a.outf("%s", L("已送达，结束等待。\n"))
			return nil
		case m.Delivery != "NOT_SENT":
			return a.fail(L("请求 %s 的最后结果为 %s，不自动补投：先按 status 提示核对。"), req, m.Delivery)
		case a.paneDeliveryWait(t, readLedger(sub), req) == submitUnsure:
			return a.fail("%s", a.unsureHint(t, req, *m))
		case m.Note == noteHookBlocked || hookRejection(readLedger(sub), req) != nil:
			return a.fail(L("请求 %s 被收件人的 UserPromptSubmit hook 拦下，不自动补投：到收件人 pane 查看原因后在那里按回车，或清空输入框后人工 --resend。"), req)
		case m.Target == nil:
			return a.fail(L("请求 %s 没有冻结的收件人身份（旧台账），不自动补投：按 status 提示人工核对后再 --resend。"), req)
		case !requestLive(readLedger(sub), *m):
			// 这里没持尝试锁，m 可能已经过时：只报告。收件箱真有残留时由人工 --resend 持锁收尾。
			return a.fail(L("请求 %s 或其关联的执行请求已被取消、替代或失效，不再补投。仍需要时另发一条新消息。"), req)
		case mootRequests(sub)[req]:
			a.outf("%s\n", L("原请求已结清，无需补投"))
			return nil
		}
		if isCross(m.To) && from != m.From {
			return a.fail(L("跨编组消息只能由原发件人 %s 补投。"), m.From)
		}
		tt, key, reason := a.recipient(t, *m)
		if tt == nil {
			if team, _ := splitCross(m.To); team != "" && !a.recipientGone(m.To) {
				if _, err := a.st.load(team); err != nil {
					a.readFailed = true
				}
			}
			return a.fail("%s", reason)
		}
		if !isCross(m.To) {
			a.rereadResting(t, key)
		}
		if tt.role(key) == nil || tt.role(key).Identity == nil {
			return a.fail(L("收件人 %s 未在册（已停用的实例不再收发消息）。"), m.To)
		}
		unconfirmed, err := a.proveByStoredReport(t, sub, from, *m)
		if err != nil {
			return err
		}
		if !warned && len(unconfirmed) > 0 {
			warned = true
			a.warnUnconfirmed(unconfirmed)
		}
		// 唤醒和等待之前先核一次；真正输入前在输入门里再核。
		if queued != nil {
			if why, drop := a.queuedRefusal(sub, *queued, m, false); why != "" {
				if drop {
					a.dropQueued(*queued)
				}
				if why == "queued_unreadable" {
					return a.fail(L("未投递（%s）：排队记录一时读不出，记录保留，下次接回再续送。"), why)
				}
				return a.fail(L("未投递（%s）：排队记录已不能用于这条消息，按 status 提示人工 --resend。"), why)
			}
		}
		if tt.role(key).Rest != nil {
			// 唤醒是副作用：带记录的补投到时或被停后不做。
			if queued != nil {
				why := ""
				if a.interrupted() {
					why = "interrupted"
				} else if !waitNow().Before(ws.deadline) {
					why = "timeout"
				}
				if why != "" {
					return a.fail(L("未投递（%s）：等待收件人空闲未成功，消息保留为 NOT_SENT。"), why)
				}
			}
			admit := a.wakeAdmission(t, *m)
			if err := a.ensureAwake(tt.TeamID, key, admit); err != nil {
				a.warnf(L("收件人 %s 未能恢复：%v"), m.To, err)
				restHook("wake-failed")
				row, lerr := a.whileNotSent(t, sub, req, ws.deadline.Sub(waitNow()), func(cur *message) error {
					cur.Note = wakeFailure(admit)
					return a.appendLedger(sub, *cur)
				})
				switch {
				case lerr != nil:
					return lerr
				case row == nil:
					continue // 别的补投已写下结果
				}
				return a.reportSend(t, row, false)
			}
			// 恢复可能换了 terminal：用刚写下的编组状态重新取收件人。
			if cur, err := a.st.load(t.TeamID); err == nil {
				*t = *cur
			}
			continue
		}
		r := tt.role(key)
		if queued != nil && tt == t && (!rosterMatches(*m.Target, *r.Identity) || m.Sender != nil && t.role(m.From) != nil && t.role(m.From).Identity != nil && !rosterMatches(*m.Sender, *t.role(m.From).Identity)) {
			row, lerr := a.whileNotSent(t, sub, req, ws.deadline.Sub(waitNow()), func(cur *message) error {
				return a.bridgeQueued(t, sub, *queued, cur)
			})
			if lerr != nil {
				return lerr
			}
			if row == nil {
				continue
			}
			m = row
		}
		if !rosterMatches(*m.Target, *r.Identity) || m.Sender != nil && t.role(m.From) != nil && t.role(m.From).Identity != nil && !rosterMatches(*m.Sender, *t.role(m.From).Identity) {
			restHook("retarget")
			row, lerr := a.whileNotSent(t, sub, req, ws.deadline.Sub(waitNow()), func(cur *message) error {
				a.retarget(t, tt, key, sub, cur)
				return nil
			})
			if lerr != nil {
				return lerr
			}
			if row == nil {
				continue
			}
			m = row
		}
		if g, ok := parseEngine(r.Engine); !ok || !g.caps().idle {
			return a.fail(L("%s 的引擎（%s）空闲状态不可靠，不能后台自动补投：等它空闲后人工 --resend。"), m.To, r.Engine)
		}
		if !rosterMatches(*m.Target, *r.Identity) {
			return a.fail(L("%s 的在册身份与首次发送时不同（可能已重绑），不自动补投：按 status 提示人工核对。"), m.To)
		}
		if senderDriftPending(t, sub, req) {
			return a.fail("%s", a.senderDriftRefusal(t, sub, req, m.From))
		}
		// 唤醒期间重读过编组：发件人可能已被停用。
		if from == m.From && (t.role(from) == nil || t.role(from).Identity == nil) {
			return a.fail(L("发件人 %s 已停用或没有身份记录，不补投，消息保留为 NOT_SENT。"), from)
		}
		if from == m.From && m.Sender != nil && !rosterMatches(*m.Sender, *t.role(from).Identity) {
			return a.fail(L("发件人 %s 的身份与首次发送时不同，不自动补投。"), from)
		}
		to, granted := m.To, m.Grant != ""
		ws.onAwait = func() {
			if !a.quietAwait && !granted {
				a.notifyNow(notificationFor(t, to, req, reasonAwaitingUser()))
			}
		}
		if m.Grant != "" {
			frozen := *m
			ws.moot = func() bool { _, _, why := a.recipient(t, frozen); return why != "" }
		}
		ws.wanted = func() bool {
			// 换代或到期就让出等待锁：对话框会把期限一直顺延，不查就挡住新一代和同号请求。
			if queued != nil {
				if a.queuedCheck(*queued) != "" || queued.expired() {
					return false
				}
			}
			rows, sure := ledgerFor(sub, req)
			if a.background && !sure {
				return true // 这一批看不准：接着等，输入前还会再核
			}
			cur := rowOf(rows, req)
			if cur == nil || cur.Delivery != "NOT_SENT" || !requestLive(readLedger(sub), *cur) || mootRequests(sub)[req] {
				return false
			}
			// 同组成员取自内存里的编组：先读最新的，成员被移除才看得到。
			if latest, err := a.st.load(t.TeamID); err == nil {
				*t = *latest
			}
			tt, key, why := a.recipient(t, *cur)
			return why == "" && tt.role(key) != nil && tt.role(key).Identity != nil && tt.role(key).deliverable()
		}
		if why := a.waitRecipient(r, *m.Target, ws); why == waitUnwanted {
			continue // 回循环开头按最新结果处理
		} else if why != "" {
			return a.fail(L("未投递（%s）：等待收件人空闲未成功，消息保留为 NOT_SENT。"), why)
		}
		release, ok := a.lockAttempt(t, req, ws.deadline.Sub(waitNow()))
		if !ok {
			return a.fail(L("未投递（%s）：等待收件人空闲未成功，消息保留为 NOT_SENT。"), "attempt_busy")
		}
		// 锁内重读：首次发送或另一个补投可能刚结束。
		rows, sure := ledgerFor(sub, req)
		if a.background && !sure {
			release()
			continue
		}
		m = rowOf(rows, req)
		if m.Fields["status"] != "" && m.To != to {
			release()
			return a.fail(L("回报 %s 的收件人已改为 %s，这次没有投递；重跑这条命令。"), req, m.To)
		}
		if m.Delivery != "NOT_SENT" || !requestLive(readLedger(sub), *m) || mootRequests(sub)[req] {
			release()
			continue
		}
		// 等待期间收件人可能被移除、down 或重绑：锁内按最新编组状态核对准入、可投递与身份兼容，变化即停止，不以新身份投递。
		if cur, curKey, why := a.recipient(t, *m); why != "" {
			release()
			return a.fail(L("未投递（%s）：收件人在等待期间已变化，消息保留为 NOT_SENT。"), why)
		} else if cr := cur.role(curKey); cr == nil || !cr.deliverable() || !rosterMatches(*m.Target, *cr.Identity) {
			release()
			return a.fail(L("未投递（%s）：收件人在等待期间已变化，消息保留为 NOT_SENT。"), "identity_changed")
		}
		// 等待期间用户可能已在收件人 pane 里提交。
		if done, err := a.registerDelivery(t, sub, req, false); err != nil || done != nil {
			release()
			if err != nil {
				return err
			}
			continue
		}
		// 最后一次真正提交仍是被拦下的：回到循环开头按 hook_blocked 拒绝。
		if hookRejection(readLedger(sub), req) != nil {
			release()
			continue
		}
		m.Via = ""
		if from != m.From {
			m.Via = from
		}
		if err := a.checkHeader(*m); err != nil {
			release()
			return err
		}
		a.submitBy = ws.deadline
		m.redeliver = true
		m.Delivery, m.Note = a.deliver(t, sub, m, false)
		a.submitBy = time.Time{}
		err = a.settleSend(t, sub, m)
		// 作废的收件箱收尾和手工补投一样在尝试锁内做完。
		if err == nil && m.Note == noteRequestVoided && isCross(m.To) {
			err = a.refuseVoided(t, sub, m)
		}
		release()
		if err != nil {
			return err
		}
		if m.Delivery == "NOT_SENT" && waitNow().Before(ws.deadline) && m.Note != noteHookBlocked && (m.moved || m.Note == "codex_active" || m.Note == "input_draft_or_unknown" || m.Note == "awaiting_user" || a.recipientBusy(r, *m.Target)) {
			continue // 取锁与提交之间收件人又忙了或进入压缩：仍在期限内就继续等
		}
		return a.reportSend(t, m, false)
	}
}

// rereadResting 处理同组收件人：手里的编组记录可能读在它收起之前，刚读到已收起就换用新记录。
func (a *app) rereadResting(t *Team, key string) bool {
	cur, err := a.st.load(t.TeamID)
	if err != nil || cur.resting(key) == nil {
		return false
	}
	*t = *cur
	return true
}

// whileNotSent 在请求尝试锁内重读台账，仍是 NOT_SENT 且请求有效才执行 fn；否则返回 nil，由调用方按新结果处理。
func (a *app) whileNotSent(t *Team, sub, req string, d time.Duration, fn func(m *message) error) (*message, error) {
	release, ok := a.lockAttempt(t, req, max(d, inputLockWait))
	if !ok {
		return nil, a.fail(L("未投递（%s）：等待收件人空闲未成功，消息保留为 NOT_SENT。"), "attempt_busy")
	}
	defer release()
	rows, sure := ledgerFor(sub, req)
	m := rowOf(rows, req)
	// 后台按看不准的末行追加，会把旧的 NOT_SENT 盖到已送达之后。
	if a.background && !sure || m == nil || m.Delivery != "NOT_SENT" || !requestLive(readLedger(sub), *m) {
		return nil, nil
	}
	return m, fn(m)
}

// waitUnwanted：等待中请求被取消或成员不在了，调用方重新完整核对。
const waitUnwanted = "unwanted"

// pause 停 d，收到中断就提前返回。
func (a *app) pause(d time.Duration) {
	for step := 200 * time.Millisecond; d > 0 && !a.interrupted(); d -= step {
		waitSleep(min(d, step))
	}
}

// waitRecipient 在锁外等收件人可接收输入；返回非空表示放弃的原因。
// 收件人停在“等用户答复”的对话框时低频轮询，这段时间不消耗 deadline（顺延），只受 awaitingUserCap 约束。
func (a *app) waitRecipient(r *Role, target Ident, ws *waitState) string {
	host := a.rt
	defer func() { a.rt = host }()
	rx, paced := host.(rex.Runtime)
	if paced && ws.pace == nil {
		ws.pace = a.pace(ws.slow)
	}
	// 读不到而放弃的返回都记 readFailed：后台收尾不拿这次结果删排队记录，人工命令的返回不受影响。
	unread := func(why string) string {
		a.readFailed = true
		return why
	}
	// 超时返回都走 timeout：要决定排队记录去留时，等待途中读到过什么都不作数，当场再看一眼收件人。
	timeout := func() string {
		if ws.record && ws.started {
			a.rt = boundedHost(host, time.Now().Add(lastLookBudget))
			a.lastLook(r, target, ws.shell)
		}
		return "timeout"
	}
	if ws.since.IsZero() {
		ws.since = waitNow()
	}
	// latest 是自动派出的补投的最晚时刻，任何顺延都不越过它；iter 是本轮开始的时刻。
	latest, iter := ws.since.Add(awaitingUserCap), ws.since
	limit := func(t time.Time) time.Time {
		if ws.patient && t.After(latest) {
			return latest
		}
		return t
	}
	// ease 是单步间隔：自动派出的补投等过 slowAfter 后放慢。
	ease := func(every time.Duration) time.Duration {
		if !ws.patient || waitNow().Sub(ws.since) < slowAfter {
			return every
		}
		if paced {
			ws.pace.Max = max(ws.pace.Max, slowProbes*a.poll)
		}
		return max(every, slowProbes*a.poll)
	}
	// hold 等一段收件人压缩或在忙的时间：自动派出的补投不为这一整轮消耗期限。
	hold := func(step time.Duration, wait func(time.Duration)) string {
		if !ws.patient {
			wait(min(step, ws.deadline.Sub(waitNow())))
			return ""
		}
		left := latest.Sub(waitNow())
		if left <= 0 {
			return timeout()
		}
		wait(min(step, left))
		ws.deadline = limit(ws.deadline.Add(waitNow().Sub(iter)))
		ws.busy = true
		return ""
	}
	// grace 是忙完后做核对和提交至少要有的期限：之前可能已被草稿等耗到所剩无几。
	grace := func() time.Time {
		if t := limit(waitNow().Add(afterBusy)); t.After(ws.deadline) {
			return t
		}
		return ws.deadline
	}
	// freed 在收件人由忙转为不忙时给一次 grace。
	freed := func() {
		if !ws.busy {
			return
		}
		ws.busy, ws.deadline = false, grace()
		if paced {
			h := rx.WithDeadline(time.Now().Add(ws.deadline.Sub(waitNow())))
			h.Pace = ws.pace
			a.rt = h
		}
	}
	// extend 记一段等用户的时间：顺延期限，累计到上限返回原因。
	extend := func(step time.Duration) string {
		if ws.onAwait != nil && !ws.notified {
			ws.notified = true
			ws.onAwait()
		}
		if ws.awaited >= awaitingUserCap {
			return timeout()
		}
		step = min(step, awaitingUserCap-ws.awaited)
		if ws.patient {
			step = max(0, min(step, latest.Sub(waitNow())))
		}
		waitSleep(step)
		ws.awaited += step
		ws.deadline = limit(ws.deadline.Add(step))
		return ""
	}
	awaitUser := func() string { return extend(max(10*a.poll, 100*time.Millisecond)) }
	// blocked 在 Rex 上按单项探测等到挡路的那件事消失。
	blocked := func(reason string, o runtime.Agent) string {
		every := ease(max(probeEvery*a.poll, 100*time.Millisecond))
		start := waitNow()
		for {
			if reason == "awaiting_user" {
				if why := extend(every); why != "" {
					return why
				}
			} else {
				waitSleep(min(every, ws.deadline.Sub(waitNow())))
			}
			switch active, _, err := a.compactionState(target); {
			case a.interrupted():
				return "interrupted"
			case err != nil:
				return unread("compaction_state_unreadable")
			// 成员被移除、请求被取消单项探测看不到，到点回循环开头核对。
			case active || !waitNow().Before(ws.deadline) || waitNow().Sub(start) >= rexWaitChunk:
				return ""
			}
			a.rt = rx.WithDeadline(time.Now().Add(ws.deadline.Sub(waitNow())))
			if a.probeBlocked(reason, o, identOf(o)) {
				return ""
			}
		}
	}
	checked := waitNow()
	for {
		iter = waitNow()
		ws.deadline = limit(ws.deadline)
		switch {
		case a.interrupted():
			return "interrupted"
		case ws.moot != nil && ws.moot():
			return "authorization_revoked"
		case !waitNow().Before(ws.deadline):
			return timeout()
		}
		ws.started = true
		if ws.wanted != nil && waitNow().Sub(checked) >= rexWaitChunk {
			if checked = waitNow(); !ws.wanted() {
				return waitUnwanted
			}
		}
		active, _, err := a.compactionState(target)
		if err != nil {
			return unread("compaction_state_unreadable")
		}
		deadline := ws.deadline
		if paced {
			// 压缩窗口内只看本地锁；解锁后下一轮完整核对身份。
			if active {
				if why := hold(ease(2*a.poll), waitSleep); why != "" {
					return why
				}
				continue
			}
			until := deadline
			if ws.busy {
				until = grace() // 刚忙完：这次查询不能因为期限所剩无几而查不到
			}
			h := rx.WithDeadline(time.Now().Add(until.Sub(waitNow())))
			h.Pace = ws.pace
			a.rt = h
		}
		o, found := a.rt.Agent(a.addr(r))
		switch {
		case !found && !waitNow().Before(ws.deadline):
			return timeout()
		case !found:
			// 一次观测不到不等于退出了：pane 没了或只剩 shell 才算确认。
			if !a.agentGone(r) {
				return unread("recipient_not_found")
			}
			return "recipient_not_found"
		case !sameTarget(target, identOf(o)):
			if o.Session == "" && target.Session != "" {
				return unread("identity_changed") // 会话号这次没读到
			}
			return "identity_changed"
		case active:
			// 压缩窗口内角色多半是 idle，agent wait 会立即返回，只能轮询锁。
			if why := hold(ease(2*a.poll), waitSleep); why != "" {
				return why
			}
		case o.Status == "idle" || o.Status == "done" || ws.shell && a.rexShellIdle(r, o, target):
			freed()
			deadline = ws.deadline
			reason := a.nativeInputVeto(o, identOf(o))
			if reason == "" {
				reason = a.composerVeto(identOf(o))
			}
			switch reason {
			case "awaiting_user", "codex_active", "input_draft_or_unknown":
				var why string
				switch {
				case paced:
					why = blocked(reason, o)
				case reason == "awaiting_user":
					why = awaitUser()
				default:
					waitSleep(min(deadline.Sub(waitNow()), ease(max(2*a.poll, 100*time.Millisecond))))
				}
				if why != "" {
					return why
				}
			default:
				if strings.HasSuffix(reason, "_unreadable") {
					return unread(reason)
				}
				return reason
			}
		case o.Status == "working":
			d := time.Minute
			if paced {
				d = rexWaitChunk
				ease(0) // 只为把 Wait 的问询间隔放慢
			}
			why := hold(d, func(d time.Duration) {
				rt := a.rt
				if paced {
					end := ws.deadline
					if ws.patient {
						end = limit(waitNow().Add(d)) // 忙的时间不占预算，整块都要问得到
					}
					h := rx.WithDeadline(time.Now().Add(end.Sub(waitNow())))
					h.Pace = ws.pace
					var shell func() bool
					if ws.shell {
						shell = a.shellWake(r, o, target)
					}
					// 每个问询间隙看一眼停止信号，不等整块结束。
					h.Wake = func() bool { return a.interrupted() || shell != nil && shell() }
					rt = h
				}
				start := waitNow()
				var ok bool
				if paced {
					ok = rt.(rex.Runtime).Wait(a.addr(r), d, "idle", "done", "blocked")
				} else {
					ok = rt.Wait(a.addr(r), time.Duration(d.Milliseconds())*time.Millisecond)
				}
				if !ok && waitNow().Sub(start) < time.Second {
					// Wait 立即失败：停一下，避免连续起子进程。
					a.pause(min(d, 5*time.Second))
				}
			})
			if why != "" {
				return why
			}
		case o.Status == "blocked" && a.awaitingUserScreen(identOf(o)):
			freed()
			var why string
			if paced {
				why = blocked("awaiting_user", o)
			} else {
				why = awaitUser()
			}
			if why != "" {
				return why
			}
		default: // blocked / unknown：等它自己变化，不代答
			freed()
			deadline = ws.deadline
			// --until 若包含当前状态会立即满足而忙循环，故排除当前状态。
			chunk := time.Minute
			if paced {
				chunk = rexWaitChunk
			}
			ms := min(deadline.Sub(waitNow()), chunk).Milliseconds()
			var until []string
			for _, s := range []string{"idle", "working", "blocked", "done", "unknown"} {
				if s != o.Status {
					until = append(until, s)
				}
			}
			if h, ok := a.rt.(rex.Runtime); ok {
				h.Wake = a.interrupted
				a.rt = h
			}
			start := waitNow()
			if !a.rt.Wait(a.addr(r), time.Duration(ms)*time.Millisecond, until...) && waitNow().Sub(start) < time.Second {
				// 旧 herdr 可能不认 --until 而立即失败：退回轮询，避免忙循环。
				a.pause(min(deadline.Sub(waitNow()), 5*time.Second))
			}
		}
	}
}

// lastLookBudget 是超时后那一次核对的预算：等待自己的期限这时已经用完。
const lastLookBudget = 2 * time.Second

// lastLook 只决定排队记录去留，不投递：任一项读不到记 readFailed，已经可以投递记 keepQueued，
// 两者记录都留下；读到了且仍不能投递（含确认退出、身份已换）才照常清理。
func (a *app) lastLook(r *Role, target Ident, shell bool) {
	restHook("last-look")
	o, found := a.rt.Agent(a.addr(r))
	switch {
	case !found:
		a.readFailed = a.readFailed || !a.agentGone(r)
		return
	case !sameTarget(target, identOf(o)):
		a.readFailed = a.readFailed || o.Session == "" && target.Session != ""
		return
	}
	switch active, _, err := a.compactionState(target); {
	case err != nil:
		a.readFailed = true
	case active:
	case o.Status == "idle" || o.Status == "done" || shell && a.rexShellIdle(r, o, target):
		reason := a.nativeInputVeto(o, identOf(o))
		if reason == "" {
			reason = a.composerVeto(identOf(o))
		}
		a.keepQueued = reason == ""
		a.readFailed = a.readFailed || strings.HasSuffix(reason, "_unreadable")
	case o.Status == "blocked":
		_, read := a.readAwaiting(identOf(o))
		a.readFailed = a.readFailed || !read
	}
}

func (a *app) recipientBusy(r *Role, target Ident) bool {
	if active, _, _ := a.compactionState(target); active {
		return true
	}
	o, ok := a.rt.Agent(a.addr(r))
	return ok && sameTarget(target, identOf(o)) && o.Status == "working"
}

// readHint 是非 Herdr 编组提示末尾的读屏命令行。命令单独成行，整行复制不会带上说明文字；
// 定位不到成员时为空，正文里已写明要读屏。
func (a *app) readHint(r *Role) string {
	if r == nil || r.Pane == "" {
		return ""
	}
	return "\n  " + fmt.Sprintf(L("读屏命令：%s"), a.runtimeName()+" "+a.rt.RecentCommand(a.addr(r), 120))
}

// unsureHint：消息被 hook 拦过，但读不全收件人的记录，只能由人读屏核对。
func (a *app) unsureHint(t *Team, req string, m message) string {
	read := ""
	if tt, key, _ := a.recipient(t, m); tt != nil {
		read = a.readHint(tt.role(key))
	}
	return fmt.Sprintf(L("读不全收件人 %s 的会话记录，判断不了 %s 是否已送达：先读屏核对，确认未送达再在 %s 的 pane 中运行 %s send --team %s --resend %s（原文还在输入框里就直接在那里按回车，或先按 Ctrl-U 清空）"),
		m.To, req, cmp.Or(m.Via, m.From), a.cliPrefix(), t.TeamID, posixQuote(req)) + read
}

func (a *app) resendHint(t *Team, sub, req string, m message) string {
	resender := m.From
	if m.Via != "" {
		resender = m.Via
	}
	if a.recipientGone(m.To) {
		team, _ := splitCross(m.To)
		return fmt.Sprintf(L("收件编组 %s 已不存在，不会再送达。"), team)
	}
	tt, key, _ := a.recipient(t, m)
	rows := a.reads.rows(sub)
	state := a.paneDelivery(t, rows, req)
	if state == submitNone && unverified(m) && hookRejection(rows, req) != nil {
		m.Delivery = "NOT_SENT" // 记录读得全了，确定没提交过
	}
	if state == submitUnsure {
		return a.unsureHint(t, req, m)
	}
	if state == submitDone {
		return fmt.Sprintf(L("这条消息已在收件人 pane 中送达：在发件人 %s 的 pane 中运行 %s send --team %s --resend %s 登记，不会重复投递。"), resender, a.cliPrefix(), t.TeamID, posixQuote(req))
	}
	if resender == m.To || t.role(resender) == nil || tt == nil || tt.role(key) == nil {
		return fmt.Sprintf(L("无法直接补投（%s → %s），由 Owner 按协议处理。"), resender, m.To)
	}
	if r := tt.role(key); !r.deliverable() {
		// 未初始化可由 init 解决；已初始化而 stale 或身份缺失，需 Owner 核对，不属于成员自行处理。
		if !r.Inited {
			return fmt.Sprintf(L("收件人 %s 未完成初始化：先完成 init，再重跑 status 按提示处理。"), m.To)
		}
		return fmt.Sprintf(L("收件人 %s 身份待核对：由 Owner 核对身份并按协议处理。"), m.To)
	}
	// 锁卡住时补投只会再得到 compacting；处理步骤在成员行下，这里不另写一份。
	if m.Delivery == "NOT_SENT" && a.compactionMark(tt.role(key)) == "stuck" {
		return fmt.Sprintf(L("卡在收件人 %s 的压缩锁，补投不会成功：按 %s status --team %s 里给 %s 的处理步骤做。"), m.To, a.cliPrefix(), tt.TeamID, key)
	}
	if senderDrifted(t, headOf(rows, req)) {
		if !a.driftRecoverable(t, sub, req) {
			return fmt.Sprintf(L("发件人 %s 会话 ID 已漂移，重绑前任何人都不能补投：先运行 %s rebind --team %s --preflight 核对并重绑，再在 %s 的 pane 中运行 %s send --team %s --resend %s"), m.From, a.cliPrefix(), t.TeamID, m.From, a.cliPrefix(), t.TeamID, posixQuote(req))
		}
		// UNKNOWN 可能已经送达：落到下面的读屏核对提示，不直接叫人补投。
		if m.Delivery != "UNKNOWN" {
			return fmt.Sprintf(L("发件人 %s 登记时上报的会话号没有原生记录：先确认原 send 已结束并重跑 status；仍为 NOT_SENT 时核对正文 %s，再在 %s 的 pane 中运行 %s send --team %s --resend %s（不转交、不改投、不自动补投）。"), m.From, m.File, m.From, a.cliPrefix(), t.TeamID, posixQuote(req))
		}
		resender = m.From
	}
	if m.Delivery == "UNKNOWN" && !a.named() {
		return fmt.Sprintf(L("先确认原 send 已结束并重跑 status；仍为 UNKNOWN 时读取 %s 的屏幕核对 %s 是否已送达，确认未送达再在 %s 的 pane 中运行 %s send --team %s --resend %s"),
			m.To, req, resender, a.cliPrefix(), t.TeamID, posixQuote(req)) + a.readHint(tt.role(key))
	}
	if m.Delivery == "UNKNOWN" {
		return fmt.Sprintf(L("先确认原 send 已结束并重跑 status；仍为 UNKNOWN 时用 herdr agent read %s 核对 %s 是否已送达，确认未送达再在 %s 的 pane 中运行 %s send --team %s --resend %s"),
			tt.role(key).Name, req, resender, a.cliPrefix(), t.TeamID, posixQuote(req))
	}
	blocked := ""
	if hookRejection(rows, req) != nil {
		blocked = L("被收件人的 UserPromptSubmit hook 拦下，未送达：到收件人 pane 查看原因，处理后在那里按回车即可送达；或先清空输入框（Ctrl-U）再补投。")
	}
	// NOT_SENT 也可能在途（send 正等待忙碌收件人），先确认原 send 已结束，避免与之双投。
	return blocked + fmt.Sprintf(L("先确认原 send 已结束并重跑 status；仍为 NOT_SENT 时在 %s 的 pane 中运行 %s send --team %s --resend %s"), resender, a.cliPrefix(), t.TeamID, posixQuote(req))
}
