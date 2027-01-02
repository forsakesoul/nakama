package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// 排队记录：Rex 重启会让后台补投进程退出，接回后凭它重派同一次投递。只有当初确实派过后台进程的请求才有记录。
// 与等待锁分开存放，锁的名字和内容保持原样，旧版本仍靠它互斥。

const (
	queuedMax       = 24 * time.Hour // 首次排队起超过它就不再自动送
	queuedMargin    = 30 * time.Second
	queuedUpdate    = "team-update.json"
	queuedRetargets = "retargeted_after_rebind "
)

// recoverWait 是重派进程等同代旧进程退出放锁的上限；测试里调短。等短了，旧进程随后也退出就没人接手。
var recoverWait = time.Minute

// waiterPoll 是同号请求占着等待锁时的重试间隔。
var waiterPoll = time.Second

type queuedRecord struct {
	Generation string `json:"generation"` // 清掉后重新登记会换代，旧进程不能清掉或沿用新记录
	TeamID     string `json:"team_id"`
	Req        string `json:"req,omitempty"` // 空表示 TEAM_UPDATE
	Via        string `json:"via,omitempty"` // 实际补投者
	From       string `json:"from,omitempty"`
	To         string `json:"to,omitempty"`
	Target     *Ident `json:"target,omitempty"`
	Sender     *Ident `json:"sender,omitempty"`
	ViaIdent   *Ident `json:"via_identity,omitempty"`
	TeamRev    int    `json:"team_rev,omitempty"`
	Rebinds    int    `json:"rebinds"` // 登记时已有的重绑记录条数，身份只沿之后的记录接续
	// Origin 把记录绑在那一条消息上：同号请求重新分配后对不上。
	Origin   messageOrigin     `json:"origin,omitzero"`
	Members  map[string]*Ident `json:"members,omitempty"` // TEAM_UPDATE 原来那一批待投成员
	QueuedAt string            `json:"queued_at"`
	Until    string            `json:"until"` // 绝对截止：等用户顺延也不能越过
}

// messageOrigin 取自请求在台账里的首行与正文。
type messageOrigin struct {
	At   string `json:"at"`
	From string `json:"from"`
	To   string `json:"to"`
	Body string `json:"body_sha256"`
}

// errOriginGone：台账里确认没有这条请求，或它的正文确认删了。别的错误都是读不出。
var errOriginGone = errors.New("request or body is gone")

func originOf(sub, req string) (messageOrigin, error) {
	rows, sure := ledgerFor(sub, req)
	if !sure {
		return messageOrigin{}, errors.New("ledger incomplete")
	}
	for _, m := range rows {
		if m.Req != req {
			continue
		}
		b, err := os.ReadFile(m.File)
		if errors.Is(err, fs.ErrNotExist) {
			return messageOrigin{}, errOriginGone
		}
		if err != nil {
			return messageOrigin{}, err
		}
		return messageOrigin{m.At, m.From, m.To, fmt.Sprintf("%x", sha256.Sum256(b))}, nil
	}
	return messageOrigin{}, errOriginGone
}

func (r queuedRecord) deadline() time.Time {
	at, err := time.Parse(time.RFC3339, r.Until)
	if err != nil {
		return time.Time{}
	}
	return at
}

// expired 提前 queuedMargin 停：核对通过到按键之间还有宿主调用。
func (r queuedRecord) expired() bool { return !waitNow().Before(r.deadline().Add(-queuedMargin)) }

// stamp 记首次排队与绝对截止。
func (r *queuedRecord) stamp() {
	now := waitNow().UTC()
	r.QueuedAt, r.Until = now.Format(time.RFC3339), now.Add(queuedMax).Format(time.RFC3339)
}

func (a *app) queuedDir(teamID string) string {
	return filepath.Join(a.st.dir, "queued", safeName(teamID))
}

func (a *app) queuedPath(teamID, req string) string {
	if req == "" {
		return filepath.Join(a.queuedDir(teamID), queuedUpdate)
	}
	task, inst, _ := strings.Cut(req, "/")
	return filepath.Join(a.queuedDir(teamID), safeName(task), safeName(inst)+".json")
}

// readRecord 读记录的原始字节；测试里换成会失败的。
var readRecord = os.ReadFile

// errQueuedDamaged：记录读得到但内容不完整。
var errQueuedDamaged = errors.New("damaged queued record")

// errQueuedUnread：登记时读不动已有记录，这次不能派后台进程：不带记录派出去会绕开它的代次与截止。
var errQueuedUnread = errors.New("queued record unreadable")

// whole 报告必需字段是否齐全：req 为空的是 TEAM_UPDATE 记录。
func (r queuedRecord) whole() bool {
	if r.Generation == "" || r.TeamID == "" || r.deadline().IsZero() {
		return false
	}
	full := func(i *Ident) bool { return i != nil && i.complete() }
	if r.Req == "" {
		for _, m := range r.Members {
			if !full(m) {
				return false
			}
		}
		return len(r.Members) > 0
	}
	o := r.Origin
	return r.Via != "" && r.From != "" && r.To != "" && o.At != "" && o.From != "" && o.To != "" && o.Body != "" &&
		full(r.Target) && full(r.ViaIdent) && (r.Sender == nil || r.Sender.complete())
}

func readQueuedFile(path string) (queuedRecord, error) {
	var r queuedRecord
	b, err := readRecord(path)
	if err != nil {
		return queuedRecord{}, err
	}
	if json.Unmarshal(b, &r) != nil || !r.whole() {
		return queuedRecord{}, errQueuedDamaged
	}
	return r, nil
}

func (a *app) readQueued(teamID, req string) (queuedRecord, bool) {
	r, err := readQueuedFile(a.queuedPath(teamID, req))
	return r, err == nil && r.TeamID == teamID && r.Req == req
}

// queuedCheck 核对自己这一代记录还在不在："" 是同一代；queued_superseded 是确认换代或已删；
// 读不出时分不清是哪种，本进程从此不再输入，收尾也不删记录，留给下次接回。
func (a *app) queuedCheck(q queuedRecord) string {
	if !a.queuedUnread {
		cur, err := readQueuedFile(a.queuedPath(q.TeamID, q.Req))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return "queued_superseded"
		case err == nil:
			if cur.TeamID == q.TeamID && cur.Req == q.Req && cur.Generation == q.Generation {
				return ""
			}
			return "queued_superseded"
		}
		return a.unreadable()
	}
	return "queued_unreadable"
}

// unreadable：投递前要核对的东西读不出，本进程不再输入，收尾也不删记录。
func (a *app) unreadable() string {
	a.queuedUnread = true
	return "queued_unreadable"
}

// lockQueued 是记录的短锁：写、比较与删除都在里面，取不到就不动记录。锁文件放在编组目录外，删目录不带走它。
func (a *app) lockQueued(teamID string) (func(), error) {
	dir := a.queuedDir(teamID)
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(dir+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if !flockWithin(f, 0) {
		restHook("queued-busy")
		if !flockWithin(f, 5*time.Second) {
			f.Close()
			return nil, errQueuedBusy
		}
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

var errQueuedBusy = errors.New("queued record lock busy")

// saveQueued 换一个新代次写下记录。调用前须持短锁。
func (a *app) saveQueued(r *queuedRecord) error {
	var gen [8]byte
	if _, err := rand.Read(gen[:]); err != nil {
		return err
	}
	r.Generation = hex.EncodeToString(gen[:])
	path := a.queuedPath(r.TeamID, r.Req)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return writeAtomic(path, append(b, '\n'))
}

// register 登记一次排队。同一件事已有记录时沿用首次时间；等待锁被占着（held）时不换代，免得作废正在跑的那一个。
func (a *app) register(r *queuedRecord, held bool) error {
	unlock, err := a.lockQueued(r.TeamID)
	if err != nil {
		return err
	}
	defer unlock()
	restHook("queued-register")
	r.stamp()
	old, err := readQueuedFile(a.queuedPath(r.TeamID, r.Req))
	// 读不动的记录不覆盖：里面的首次排队时间和正在等的那一代都还有效。内容坏了的没法再用，照写新的。
	if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, errQueuedDamaged) {
		return fmt.Errorf("%w: %v", errQueuedUnread, err)
	}
	if err == nil && old.TeamID == r.TeamID && old.Req == r.Req && old.Origin == r.Origin {
		same := old.TeamRev == r.TeamRev
		// 只换终端的重绑也会抬高 team_rev：通知按是否仍是原批判断，免得推后首次排队的截止。
		if !same {
			t, err := a.st.load(r.TeamID)
			if err != nil {
				return err
			}
			same = sameUpdate(t, old)
		}
		if !same {
			return a.saveQueued(r)
		}
		if held {
			*r = old
			return nil
		}
		r.QueuedAt, r.Until = old.QueuedAt, old.Until
	}
	return a.saveQueued(r)
}

// dropQueued 只删自己那一代。
func (a *app) dropQueued(r queuedRecord) {
	unlock, err := a.lockQueued(r.TeamID)
	if err != nil {
		return
	}
	defer unlock()
	if cur, ok := a.readQueued(r.TeamID, r.Req); ok && cur.Generation == r.Generation {
		os.Remove(a.queuedPath(r.TeamID, r.Req))
	}
}

// voidQueued 在请求号重新分配、任务或编组删除时清掉残留记录。
func (a *app) voidQueued(teamID, path string) {
	if _, err := os.Lstat(path); err != nil {
		return
	}
	unlock, err := a.lockQueued(teamID)
	if err != nil {
		return
	}
	defer unlock()
	os.RemoveAll(path)
}

func (a *app) listQueued(teamID string) []queuedRecord {
	var out []queuedRecord
	filepath.WalkDir(a.queuedDir(teamID), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".json") {
			return nil
		}
		if r, err := readQueuedFile(path); err == nil && r.TeamID == teamID && a.queuedPath(teamID, r.Req) == path {
			out = append(out, r)
		}
		return nil
	})
	return out
}

// queueResend 在派生前登记；返回 nil 表示不登记（非 Rex、缺冻结身份或写不下），补投照旧派生，只是重启后不能接续。
// blocked 表示已有记录或台账读不出，调用方不得派生。
func (a *app) queueResend(t *Team, via string, m *message, held bool) (q *queuedRecord, blocked bool) {
	v := t.role(via)
	if !a.isRex() || m.Target == nil || v == nil || v.Identity == nil {
		return nil, false
	}
	origin, err := originOf(filepath.Dir(m.File), m.Req)
	if errors.Is(err, errOriginGone) {
		return nil, false
	}
	if err != nil {
		a.warnf(L("排队记录读不出（%v），这次不派后台补投；请人工 --resend。"), err)
		return nil, true
	}
	r := &queuedRecord{TeamID: t.TeamID, Req: m.Req, Via: via, From: m.From, To: m.To, Origin: origin,
		Target: identCopy(m.Target), ViaIdent: identCopy(v.Identity), Rebinds: len(t.Rebinds)}
	if m.Sender != nil {
		r.Sender = identCopy(m.Sender)
	}
	if err := a.register(r, held); err != nil {
		if errors.Is(err, errQueuedUnread) {
			a.warnf(L("排队记录读不出（%v），这次不派后台补投；请人工 --resend。"), err)
			return nil, true
		}
		a.warnf(L("排队记录写入失败：%v；宿主重启后这条消息要人工 --resend。"), err)
		return nil, false
	}
	return r, false
}

func (a *app) queueTeamUpdate(t *Team, held bool) (q *queuedRecord, blocked bool) {
	if !a.isRex() {
		return nil, false
	}
	r := &queuedRecord{TeamID: t.TeamID, TeamRev: t.TeamRev, Rebinds: len(t.Rebinds), Members: map[string]*Ident{}}
	for _, k := range t.members() {
		if x := t.role(k); x.TeamUpdate && x.Identity != nil {
			r.Members[k] = identCopy(x.Identity)
		}
	}
	if err := a.register(r, held); err != nil {
		if errors.Is(err, errQueuedUnread) {
			a.warnf(L("排队记录读不出（%v），这次不派后台补投；重跑 nakama init --team %s 补投。"), err, t.TeamID)
			return nil, true
		}
		a.warnf(L("排队记录写入失败：%v；宿主重启后重跑 nakama init --team %s 补投。"), err, t.TeamID)
		return nil, false
	}
	return r, false
}

// queuedRefusal 按最新已提交的状态核对这一代记录还能不能投这条消息；drop 表示记录作废。
// inflight 用于补按回车：那时末行是本次投递的 UNKNOWN/in-flight。
func (a *app) queuedRefusal(sub string, q queuedRecord, m *message, inflight bool) (why string, drop bool) {
	if why := a.queuedCheck(q); why != "" {
		return why, false
	}
	origin, err := originOf(sub, q.Req)
	if err != nil && !errors.Is(err, errOriginGone) {
		return a.unreadable(), false
	}
	if err != nil || origin != q.Origin || m.To != q.To || m.From != q.From {
		return "queued_message_changed", true
	}
	rows, sure := ledgerFor(sub, q.Req)
	if !sure {
		return a.unreadable(), false
	}
	last := rowOf(rows, q.Req)
	if last == nil || last.Delivery != "NOT_SENT" && !(inflight && last.Delivery == "UNKNOWN" && last.Note == "in-flight") {
		return "queued_superseded", false
	}
	if q.expired() {
		return "queued_expired", false
	}
	t, err := a.st.load(q.TeamID)
	if err != nil {
		return a.unreadable(), false
	}
	if recovering(t) {
		return "rebind_pending", false
	}
	if !reaches(t, q.Via, q.ViaIdent, nil, q.Rebinds) || !reaches(t, q.To, q.Target, nil, q.Rebinds) ||
		t.role(q.From) == nil || q.Sender != nil && !reaches(t, q.From, q.Sender, nil, q.Rebinds) {
		return "queued_identity_changed", true
	}
	return "", false
}

// guardRefusal 在没有要核对的排队记录时放行。
func (a *app) guardRefusal() string {
	if a.submitGuard == nil {
		return ""
	}
	return a.submitGuard()
}

// recovering：接回做到一半，身份还没定下来。
func recovering(t *Team) bool {
	return t.RebindPending != nil || t.Pending != nil && t.Pending.Step == "rex_resume"
}

// updateRefusal 是 TEAM_UPDATE 的同一核对：超出原来那一批就停。
func (a *app) updateRefusal(q queuedRecord) string {
	if why := a.queuedCheck(q); why != "" {
		return why
	}
	if q.expired() {
		return "queued_expired"
	}
	t, err := a.st.load(q.TeamID)
	switch {
	case err != nil:
		return a.unreadable()
	case recovering(t):
		return "rebind_pending"
	case !sameBatch(t, q):
		return "queued_batch_changed"
	}
	return ""
}

// sameBatch：登记之后只发生过不换成员的重绑，且还待投的都是原来那一批里没换过会话的成员。
func sameBatch(t *Team, r queuedRecord) bool {
	if r.Rebinds > len(t.Rebinds) {
		return false
	}
	rev := r.TeamRev
	for _, rec := range t.Rebinds[r.Rebinds:] {
		if rec.Result != "committed" || slices.Contains(rec.Confirm, wakeConfirm) {
			continue
		}
		if len(rec.Retire) > 0 {
			return false
		}
		rev++
	}
	return t.TeamRev == rev && !slices.ContainsFunc(t.members(), func(k string) bool {
		x := t.role(k)
		return !x.Inited || x.Stale || x.TeamUpdate && !reaches(t, k, r.Members[k], nil, r.Rebinds)
	})
}

// sameUpdate：同一批里还有人待投。
func sameUpdate(t *Team, r queuedRecord) bool {
	return sameBatch(t, r) && slices.ContainsFunc(t.members(), func(k string) bool { return t.role(k).TeamUpdate })
}

// rebindChain 沿 from 之后已提交的重绑步骤，把 start 接到现在。每一步只许换 terminal：
// 断链、换会话（含换了又换回）、停用都返回 false。
func rebindChain(t *Team, member string, start Ident, from int) ([]Ident, bool) {
	if from < 0 || from > len(t.Rebinds) {
		return nil, false
	}
	cur, chain := start, []Ident{start}
	for _, rec := range t.Rebinds[from:] {
		if rec.Result != "committed" {
			continue
		}
		if slices.Contains(rec.Retire, member) {
			return nil, false
		}
		for _, s := range rec.Steps {
			if s.Role != member {
				continue
			}
			if cur.Session == "" || !rosterMatches(cur, s.Old) || !sameButTerminal(s.Old, s.New) {
				return nil, false
			}
			cur = s.New
			chain = append(chain, cur)
		}
	}
	return chain, true
}

// reaches 报告 recorded 能否沿重绑记录接到成员现在的在册身份；at 非 nil 时还要求它是途经的某一步。
func reaches(t *Team, member string, recorded, at *Ident, from int) bool {
	r := t.role(member)
	if recorded == nil || r == nil || r.Identity == nil {
		return false
	}
	chain, ok := rebindChain(t, member, *recorded, from)
	return ok && rosterMatches(chain[len(chain)-1], *r.Identity) &&
		(at == nil || slices.ContainsFunc(chain, func(x Ident) bool { return rosterMatches(*at, x) }))
}

// bridgeQueued 把台账里冻结的身份接到重绑后的身份，并留一行。调用方持请求尝试锁；写失败不得提交。
func (a *app) bridgeQueued(t *Team, sub string, q queuedRecord, m *message) error {
	changed := false
	move := func(member string, recorded *Ident, frozen **Ident) {
		r := t.role(member)
		if *frozen == nil || r == nil || r.Identity == nil || rosterMatches(**frozen, *r.Identity) {
			return
		}
		if reaches(t, member, recorded, *frozen, q.Rebinds) {
			*frozen, changed = identCopy(r.Identity), true
		}
	}
	move(m.To, q.Target, &m.Target)
	move(m.From, q.Sender, &m.Sender)
	if !changed {
		return nil
	}
	row := *m
	row.Note = queuedRetargets + row.Note
	return a.appendLedger(sub, row)
}

// queuedFinal：台账已经给出结论，不会再自动送。读不到台账行时不下结论；看到的未必是末行时按 busy，记录不动也不派。
//
// busy：有人还持着尝试锁、末行是在途，结果未定，记录不能动；没人持锁的遗留在途照旧按 UNKNOWN 转人工。
func (a *app) queuedFinal(t *Team, sub, req string) (final, busy bool) {
	release, free := a.lockAttempt(t, req, 0)
	if free {
		defer release()
	}
	rows, sure := ledgerFor(sub, req)
	if !sure {
		return false, true
	}
	m := rowOf(rows, req)
	if m == nil {
		return false, false
	}
	if !free && m.Delivery == "UNKNOWN" && m.Note == "in-flight" {
		return false, true
	}
	return m.Delivery != "NOT_SENT" || !requestLive(rows, *m) || mootRequests(sub)[req] ||
		m.Note == noteHookBlocked || hookRejection(rows, req) != nil || a.paneDeliveryWait(t, rows, req) == submitUnsure, false
}

func (a *app) hostUnreachable() bool {
	host, ok := a.rt.(rex.Runtime)
	if !ok {
		return false
	}
	_, _, ok = host.Instance()
	return !ok
}

// memberChange 是等满时长后成员相对在册身份的状态，按轻重排。
type memberChange int

const (
	memberSame      memberChange = iota // 全部一致，或确认退出且终端没换
	memberRestarted                     // 可能是 Rex 重启：只换了终端，或会话号、成员、pane 这会儿读不出
	memberReplaced                      // 换了：已知的会话、kind、pane 有不符，或不在册、pane 不在
)

// replaced 报告除终端和读不出的字段之外身份是否变了：缺号不算换号。
func replaced(recorded, observed Ident) bool {
	observed.TerminalID = recorded.TerminalID
	for _, f := range []struct {
		was string
		now *string
	}{{recorded.Session, &observed.Session}, {recorded.Kind, &observed.Kind}, {recorded.PaneID, &observed.PaneID}} {
		if f.was == "" || *f.now == "" {
			*f.now = f.was
		}
	}
	return !sameIdent(recorded, observed)
}

// restarted 对照 frozen（排队时冻结的身份，nil 不比）、在册身份和当前观测。
func (a *app) restarted(t *Team, member string, frozen *Ident) memberChange {
	r := t.role(member)
	if r == nil || r.Identity == nil {
		return memberReplaced
	}
	state := memberSame
	if frozen != nil && !rosterMatches(*frozen, *r.Identity) {
		if replaced(*frozen, *r.Identity) {
			return memberReplaced
		}
		state = memberRestarted
	}
	p, ok := a.rt.Pane(string(r.Pane))
	if !ok {
		if a.rt.PaneGone(string(r.Pane)) {
			return memberReplaced
		}
		return memberRestarted
	}
	if p.TerminalID != r.Identity.TerminalID {
		state = memberRestarted
	}
	o, found := a.rt.Agent(a.addr(r))
	switch {
	case !found:
		if !a.agentGone(r) {
			state = memberRestarted
		}
	case replaced(*r.Identity, identOf(o)):
		return memberReplaced
	case r.Identity.Session != "" && o.Session == "":
		state = memberRestarted
	}
	return state
}

// agentGone 在成员观测不到时区分确认不在（pane 没了，或前台只剩 shell）与这会儿读不出。
func (a *app) agentGone(r *Role) bool {
	state, _ := a.rt.Occupancy(string(r.Pane))
	return state == "idle" || a.rt.PaneGone(string(r.Pane))
}

// settleResend 在后台补投进程退出前决定记录的去留：宿主连不上、接回做到一半、看起来是重启换了 terminal，
// 或过了截止还没列过时留下。台账在此之前已经落盘，两步之间崩溃时重派进程会按台账清掉记录。
func (a *app) settleResend(t *Team, sub string, q queuedRecord, deadline time.Time, started bool) {
	final, busy := a.queuedFinal(t, sub, q.Req)
	if busy {
		return
	}
	if !final {
		if a.queuedUnread || a.readFailed || a.keepQueued || q.expired() {
			return
		}
		timedOut := !waitNow().Before(deadline)
		// 到时了却还没开始等收件人：不算等满，留给下次接回。
		if timedOut && !started || !timedOut && a.interrupted() {
			return
		}
		// 超时也要认重启：最后一次轮询之后 Rex 换了 terminal、接回做到一半或宿主连不上，都不算等满。
		if a.hostUnreachable() {
			return
		}
		cur, err := a.st.load(t.TeamID)
		rows, sure := ledgerFor(sub, q.Req)
		m := rowOf(rows, q.Req)
		if err != nil || !sure || m == nil || recovering(cur) {
			return
		}
		worst := memberSame
		check := func(member string, frozen *Ident) {
			worst = max(worst, a.restarted(cur, member, frozen))
		}
		check(m.To, m.Target)
		if m.Sender != nil {
			check(m.From, m.Sender)
		}
		if q.Via != m.From {
			check(q.Via, q.ViaIdent)
		}
		// 任一换了就清理；否则任一可能重启就留给下次接回。
		if worst == memberRestarted {
			return
		}
	}
	a.dropQueued(q)
}

// settleUpdate 是 TEAM_UPDATE 后台等待者的同一判断。
func (a *app) settleUpdate(q queuedRecord, rebinds int, timedOut, started bool) {
	t, err := a.st.load(q.TeamID)
	if err != nil {
		return
	}
	if sameUpdate(t, q) {
		if a.queuedUnread || a.readFailed || a.keepQueued || q.expired() || timedOut && !started {
			return
		}
		if !timedOut && a.interrupted() || a.hostUnreachable() || recovering(t) || len(t.Rebinds) > rebinds {
			return
		}
		for _, k := range t.members() {
			if r := t.role(k); r.TeamUpdate && r.Identity != nil {
				// 换了的成员不再算数，看其余待投的。
				if a.restarted(t, k, nil) == memberRestarted {
					return
				}
			}
		}
	}
	a.dropQueued(q)
}

// manualRedelivery 是自动补投放弃时给人照做的命令；req 为空是 [TEAM_UPDATE]。
func (a *app) manualRedelivery(teamID, from, req string) string {
	if req == "" {
		return fmt.Sprintf("%s init --team %s", a.teamCLI(teamID), teamID)
	}
	return fmt.Sprintf(L("在 %s 的 pane 里运行 %s send --team %s --resend %s"), from, a.teamCLI(teamID), teamID, req)
}

// redispatchQueued 在接回之后重派本组排队的投递。调用前须放开全部锁；这里只做粗筛，子进程取锁后完整核对。
// 重复调用无害：同一请求只有一个等待者，多出来的拿不到锁就退出。
func (a *app) redispatchQueued(teamID string) {
	if a.spawn == nil || !a.isRex() || a.stop.Load() {
		return
	}
	records := a.listQueued(teamID)
	if len(records) == 0 {
		return
	}
	t, err := a.st.load(teamID)
	if err != nil || t.RebindPending != nil {
		return
	}
	for _, q := range records {
		var args []string
		what := "[TEAM_UPDATE]"
		if q.Req == "" {
			if !sameUpdate(t, q) {
				a.dropQueued(q)
				continue
			}
			args = []string{"init", "--team", teamID, "--wait-idle", backgroundWait, "--recover", q.Generation}
		} else {
			task, _, _ := strings.Cut(q.Req, "/")
			sub, _, err := a.taskSubdir(t, task, false)
			if err != nil {
				continue
			}
			final, busy := a.queuedFinal(t, sub, q.Req)
			if busy {
				// 正在投的那个进程自己会处理结果。
				continue
			}
			if final {
				a.dropQueued(q)
				continue
			}
			what = q.Req
			args = []string{"send", "--team", teamID, "--resend", q.Req, "--wait-idle", backgroundWait, "--background", "--recover", q.Generation}
		}
		manual := a.manualRedelivery(teamID, q.From, q.Req)
		if q.expired() {
			// 只列这一次；status 里仍是未送达。
			a.outf(L("排队超过 24 小时，不再自动补投：%s；仍需要时人工补投：%s\n"), what, manual)
			a.dropQueued(q)
			continue
		}
		// 紧挨着派生查：核对记录期间收到停止信号也不派，记录留给下次接回。
		if a.stop.Load() {
			return
		}
		if err := a.spawn(a.runtimeName(), args); err != nil {
			a.warnf(L("后台补投进程启动失败（%s）：%v；请人工补投：%s"), what, err, manual)
			continue
		}
		// 后台等满时长后记录即删，重跑 rebind 不会再送，只给一直有效的人工命令。
		if q.Req == "" {
			a.outf(L("已安排在后台继续：[TEAM_UPDATE]；没送到的话运行 %s init --team %s。\n"), a.teamCLI(teamID), teamID)
			continue
		}
		a.outf(L("已安排在后台继续：%s；没送到的话在 %s 的 pane 里运行 %s send --team %s --resend %s。\n"), q.Req, q.From, a.teamCLI(teamID), teamID, q.Req)
	}
}

// recoverWaiterKey 是本组这一条、这一代记录的续送锁。不认代次的话，旧代还在等收件人时新代会当自己重复退出，
// 旧代随后又因换代拒投。等待锁 resend-<请求号> 不带编组号（跨版本互斥靠它，名字不改），
// 别的编组的同号请求也会占着它；只有这把取不到，才能断定本组这一代已经有进程在处理。
func recoverWaiterKey(teamID, req, generation string) string {
	return "recover-" + teamID + "-" + req + "-" + generation
}

// awaitWaiter 轮询取等待锁，直到取到、过了 until、收到停止信号或 wanted 不再成立。
// 取到锁时这三样可能刚好变了，所以取到后再核一遍，不成立就放掉。
func (a *app) awaitWaiter(key string, until time.Time, wanted func() bool) (func(), bool) {
	live := func() bool { return !a.stop.Load() && waitNow().Before(until) && wanted() }
	for {
		if rel, ok := a.tryWaiterFor(key, 0); ok {
			if !live() {
				rel()
				return nil, false
			}
			return rel, true
		}
		restHook("waiter-busy")
		if !live() {
			return nil, false
		}
		sleepFor(waiterPoll)
	}
}

// awaitRecoveredUpdate 是带记录的 TEAM_UPDATE 等待者取锁：本代一把去重锁，再排旧名的编组等待锁
// （旧版本和手工 init --wait-idle 也持这一把）。release 为 nil 时直接按 err 返回；取到时 ws.deadline 收到记录截止内。
func (a *app) awaitRecoveredUpdate(id, generation string, ws *waitState) (q queuedRecord, release func(), err error) {
	own, ok := a.tryWaiterFor(recoverWaiterKey(id, "team-update", generation), recoverWait)
	if !ok {
		a.outf("%s\n", fmt.Sprintf(L("编组 %s 已有后台补投等待者，不重复等待。"), id))
		return q, nil, nil
	}
	current := func() bool {
		r, ok := a.readQueued(id, "")
		if ok {
			q = r
		}
		return ok && r.Generation == generation && !r.expired()
	}
	if !current() {
		own()
		// 只认启动时给的那一代；读不到编组要出声。
		if _, err := a.st.load(id); err != nil {
			return q, nil, a.fail("%v", err)
		}
		return q, nil, nil
	}
	if end := q.deadline(); end.Before(ws.deadline) {
		ws.deadline = end
	}
	shared, ok := a.awaitWaiter("team-update-"+id, ws.deadline, current)
	if !ok {
		own()
		return q, nil, nil
	}
	return q, func() { shared(); own() }, nil
}

// resendRecovered 是带记录的后台补投进程，首次派生与接回后重派走同一条路：只认启动时给的那一代，补投者只取记录里的。
func (a *app) resendRecovered(id, req, generation string, d time.Duration) error {
	// 换代时旧进程几秒内自己退出，所以有界等一下。
	own, ok := a.tryWaiterFor(recoverWaiterKey(id, req, generation), recoverWait)
	if !ok {
		return nil
	}
	defer own()
	current := func() (queuedRecord, bool) {
		q, ok := a.readQueued(id, req)
		return q, ok && q.Generation == generation && !q.expired()
	}
	q, ok := current()
	if !ok {
		return nil
	}
	until := waitNow().Add(d)
	if end := q.deadline(); end.Before(until) {
		until = end
	}
	rel, ok := a.awaitWaiter("resend-"+req, until, func() bool { _, ok := current(); return ok })
	if !ok {
		return nil
	}
	defer rel()
	a.markWaiter(req, id)
	if q, ok = current(); !ok {
		return nil
	}
	t, err := a.st.load(id)
	if err != nil {
		return a.fail("%v", err)
	}
	task, _, _ := strings.Cut(req, "/")
	sub, _, err := a.taskSubdir(t, task, false)
	if err != nil {
		return err
	}
	origin, err := originOf(sub, req)
	if err != nil && !errors.Is(err, errOriginGone) {
		return a.fail(L("未投递（%s）：排队记录一时读不出，记录保留，下次接回再续送。"), a.unreadable())
	}
	if err != nil || origin != q.Origin {
		a.dropQueued(q)
		return a.fail(L("未投递（%s）：排队记录已不能用于这条消息，按 status 提示人工 --resend。"), "queued_message_changed")
	}
	from, err := a.verifiedSender(t, q.Via)
	if err != nil {
		a.settleResend(t, sub, q, q.deadline(), false)
		return err
	}
	restHook("recover-ready")
	// 没真正开始等收件人就到时或被停的，记录留给下次接回。
	left := until.Sub(waitNow())
	if a.stop.Load() || left <= 0 {
		return nil
	}
	a.background, a.queued = true, &q
	return a.autoResend(t, from, req, left, false)
}
