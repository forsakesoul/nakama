package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// 跨编组消息：同仓编组之间只允许 Owner 与 Owner 同步信息，不授予写入或审批权限。
// 发件台账记 To="<编组>:<成员键>"；收件编组在 <TaskDir>/.inbox/ 下保存入站台账与正文副本，按 (From, Req) 取末行。

const inboxDirName = ".inbox"

func isCross(to string) bool { return strings.Contains(to, ":") }

func splitCross(to string) (team, key string) {
	if team, key, ok := strings.Cut(to, ":"); ok {
		return team, key
	}
	return "", to
}

func crossKey(team, member string) string { return team + ":" + member }

// crossDeny 是跨编组发送在准入之后的拒绝。本组自己归属不了任何仓库时说明本组的原因；
// 只看发件方，对方存不存在仍然分不出来。
func (a *app) crossDeny(t *Team, input string) error {
	_, _, err := a.teamProject(t)
	var unverified repoUnverified
	switch {
	case errors.As(err, &unverified):
		return a.fail("%v", err)
	case errors.Is(err, errNotGit):
		return a.fail("%s", strings.TrimRight(a.notGitHint(t), "\n"))
	}
	return a.fail("%s", crossDenied(input))
}

// crossRefusal 是跨编组收件编组的准入：同仓或持有同一代有效授权、任务目录可用。首发与投递期重核共用。
// gen 是消息发出时的授权代次。返回非空原因即拒绝；本函数不输出，由调用方决定 fail 或 NOT_SENT。
func (a *app) crossRefusal(src, tt *Team, gen string) string {
	cur, ok := a.admitCross(src, tt)
	switch {
	case (!ok || cur != gen) && gen == "":
		return fmt.Sprintf(L("编组 %s 与 %s 不在同一仓库（或无法确认）：跨编组消息只在同仓编组之间进行。"), src.TeamID, tt.TeamID)
	case !ok || cur != gen:
		return L("跨仓授权已撤销或已失效：不再投递。")
	case !taskDirUsable(tt):
		return fmt.Sprintf(L("收件编组 %s 没有可用的任务目录，不能接收跨编组消息（不代建）。"), tt.TeamID)
	}
	return ""
}

// recipient 解析收件人所在编组与本地成员键。跨编组键不满足准入或读取失败时返回 nil 与原因；
// 调用方沿用各自的 nil 分支（deliver 记 NOT_SENT，resend/autoResend 拒绝，hint 提示无法补投）。
func (a *app) recipient(t *Team, m message) (*Team, string, string) {
	team, key := splitCross(m.To)
	if team == "" {
		return t, key, ""
	}
	tt, err := a.st.load(team)
	if err != nil {
		return nil, key, fmt.Sprintf(L("收件编组 %s 不可读取"), team)
	}
	if reason := a.crossRefusal(t, tt, m.Grant); reason != "" {
		return nil, key, reason
	}
	return tt, key, ""
}

// recipientGone 报告跨编组收件人的编组记录已经没了。
func (a *app) recipientGone(to string) bool {
	team, _ := splitCross(to)
	if team == "" {
		return false
	}
	_, err := os.Stat(a.st.file(safeName(team)))
	return errors.Is(err, os.ErrNotExist)
}

// deliveredFile 是投递给收件人的正文路径：跨仓只给对方收件箱里的副本，不给发件仓库的路径。
func deliveredFile(src, tt *Team, m message) string {
	if m.Grant == "" {
		return m.File
	}
	return bodyCopyPath(filepath.Join(tt.TaskDir, inboxDirName), src.TeamID, m.Req)
}

// crossGateHook 只供测试在输入门内制造收件人变化：生产中为空操作。
var crossGateHook = func() {}

// crossRecipient 是输入门内的跨编组复核：重新加载收件编组，依次核验准入、O1 的 name/pane 与开始时一致、
// 冻结的 Target 与观测身份兼容。返回本次加载的编组与成员，收件箱写入与 Submit 都用它。
func (a *app) crossRecipient(src, tt *Team, key string, r *Role, m *message) (*Team, *Role, string) {
	crossGateHook()
	return a.recheckRecipient(src, tt, key, r, m)
}

// recheckRecipient 是 crossRecipient 的核验部分，进授权临界区后再跑一次。
func (a *app) recheckRecipient(src, tt *Team, key string, r *Role, m *message) (*Team, *Role, string) {
	cur, err := a.st.load(tt.TeamID)
	if err != nil {
		return nil, nil, fmt.Sprintf(L("收件编组 %s 不可读取"), tt.TeamID)
	}
	if reason := a.crossRefusal(src, cur, m.Grant); reason != "" {
		return nil, nil, reason
	}
	cr := cur.role(key)
	if cr == nil || !cr.deliverable() || cr.Name != r.Name || cr.Pane != r.Pane {
		return nil, nil, fmt.Sprintf(L("编组 %s 没有在册成员 %s（已停用的实例不再收发消息）。"), tt.TeamID, m.To)
	}
	if m.Target == nil || !rosterMatches(*m.Target, *cr.Identity) {
		return nil, nil, "identity_changed"
	}
	return cur, cr, ""
}

// crossTarget 首发准入：--to-team 须同仓或已获授权、是规范 ID 且不是本编组、有可用任务目录与已 init 的 Owner。
// 不满足即在分配请求号之前拒绝。不存在与未授权给同一句话，不能用来探测别的项目。
// input 是用户写的目标（可能是短编号）；拒绝只回显它，不带出换得的长编号。
func (a *app) crossTarget(t *Team, toTeam, input string) (*Team, string, error) {
	tt, err := a.st.load(toTeam)
	if err != nil {
		return nil, "", a.crossDeny(t, input)
	}
	gen, ok := a.admitCross(t, tt)
	if !ok {
		return nil, "", a.crossDeny(t, input)
	}
	// 非规范写法（如 task/x）以加载后的 TeamID 判定；映射到本编组的变体同样拒绝。
	if tt.TeamID != toTeam {
		return nil, "", a.fail(L("--to-team 须写规范编组 ID：%s"), tt.TeamID)
	}
	if tt.TeamID == t.TeamID {
		return nil, "", a.fail(L("跨编组消息的收件编组不能是本编组（%s）。"), toTeam)
	}
	if reason := a.crossRefusal(t, tt, gen); reason != "" {
		return nil, "", a.fail("%s", reason)
	}
	if r := tt.role(ownerKey); r == nil || !r.Inited || r.Identity == nil {
		return nil, "", a.fail(L("收件编组 %s 的 Owner 尚未 init：请先在该编组完成 init，再发送跨编组消息。"), toTeam)
	}
	return tt, gen, nil
}

// crossResendGuard：跨编组重投只能由原发件 Owner 的实际 pane 发起。拒绝显式 --from；
// 调用方 pane 解析出的在册成员必须是原发件人，并通过身份核验（不只比较字符串）。
func (a *app) crossResendGuard(t *Team, m *message, explicit bool) error {
	if explicit {
		return a.fail(L("跨编组消息的重投不接受 --from；须在原发件人 %s 的 pane 中发起。"), m.From)
	}
	if a.callerPane() == "" {
		return a.fail(L("跨编组消息的重投须在原发件人 %s 的 pane 中发起（当前无法解析调用方 pane）。"), m.From)
	}
	from, err := a.verifiedSender(t, "")
	if err != nil {
		return err
	}
	if from != m.From {
		return a.fail(L("跨编组消息只能由原发件人 %s 的 pane 重投（当前是 %s）。"), m.From, from)
	}
	return nil
}

// sameProject 同仓判定：统一用 teamProject 的公共目录 key；任一方取不到 key 一律视为不同仓。
func (a *app) sameProject(x, y *Team) bool {
	ka, _, errA := a.teamProject(x)
	kb, _, errB := a.teamProject(y)
	return errA == nil && errB == nil && ka == kb
}

// inboxDir 返回收件箱目录；create 为真时新建。路径上不是真实目录（如被预置为普通文件）即报错。
func inboxDir(tt *Team, create bool) (string, error) {
	if !taskDirUsable(tt) {
		return "", lerrf(L("编组 %s 没有可用的任务目录，收件箱不可用。"), tt.TeamID)
	}
	dir := filepath.Join(tt.TaskDir, inboxDirName)
	if create {
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", lerrf(L("无法创建收件箱 %s：%v"), dir, err)
		}
	}
	if !realDir(dir) {
		return "", lerrf(L("收件箱不是真实目录：%s"), dir)
	}
	return dir, nil
}

func bodyCopyPath(dir, srcTeam, req string) string {
	task, inst, _ := strings.Cut(req, "/")
	return filepath.Join(dir, srcTeam+"__"+task+"__"+inst+".md")
}

// ensureBodyCopy 排他创建正文副本（O_EXCL，不跟随符号链接）。已存在时只有“普通文件且内容与源完全一致”才复用，否则拒绝。
// 源文件由 allocMessage 生成：头部不超过 maxHeader，正文不超过 maxBody，中间为两个换行。
func ensureBodyCopy(path, src string) error {
	limit := maxHeader + maxBody + 2
	body, err := readAtMost(src, int64(limit)+1)
	if err != nil {
		return lerrf(L("无法读取正文副本来源 %s：%v"), src, err)
	}
	if len(body) > limit {
		return lerrf(L("正文副本来源超出上限：%s"), src)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		_, werr := f.Write(body)
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			os.Remove(path)
			return lerrf(L("无法写入正文副本 %s：%v"), path, werr)
		}
		return nil
	}
	if !errors.Is(err, os.ErrExist) {
		return lerrf(L("无法写入正文副本 %s：%v"), path, err)
	}
	st, lerr := os.Lstat(path)
	if lerr != nil || !st.Mode().IsRegular() {
		return lerrf(L("正文副本不是普通文件（可能是符号链接）：%s"), path)
	}
	old, rerr := readAtMost(path, int64(len(body))+1)
	if rerr != nil || !bytes.Equal(old, body) {
		return lerrf(L("正文副本与源内容不一致：%s"), path)
	}
	return nil
}

// inboxWriteHook 只供测试注入收件箱写入失败。
var inboxWriteHook = func(message) error { return nil }

// inboxWrite 向收件编组追加一行入站记录（From 带发件编组前缀，To 为本地键）。在途行先确保正文副本；终态行只追加台账。
func (a *app) inboxWrite(src, tt *Team, m message, inFlight bool) error {
	dir, err := inboxDir(tt, inFlight) // 终态行不重建已删掉的收件箱
	if err != nil {
		return err
	}
	copyPath := bodyCopyPath(dir, src.TeamID, m.Req)
	if inFlight {
		if err := ensureBodyCopy(copyPath, m.File); err != nil {
			return err
		}
	}
	if err := inboxWriteHook(m); err != nil {
		return err
	}
	_, key := splitCross(m.To)
	row := m
	row.From, row.To, row.File = src.TeamID+":"+m.From, key, copyPath
	if m.Grant != "" {
		row.Sender, row.Via = nil, ""
	}
	return a.appendLedger(dir, row)
}

// inboxFinal 在发件终态行落账之后补写收件箱终态行。收件箱写失败只告警，不重发；status 以 UNRECONCILED 显示。
func (a *app) inboxFinal(t *Team, m message) {
	if !m.inflight {
		return
	}
	warn := func(err error) {
		a.warnf(L("收件箱终态行写入失败：%v；status 会显示 UNRECONCILED，不重发。"), err)
		if m.Delivery == "SENT" && paneRegistered(m.Note) {
			a.warnf("%s", L("再运行一次 --resend 只会补写记录，不会重复投递。"))
		}
	}
	team, _ := splitCross(m.To)
	tt, err := a.st.load(team)
	if err != nil {
		warn(err)
		return
	}
	final := m
	final.inflight = false
	if err := a.inboxWrite(t, tt, final, false); err != nil {
		warn(err)
	}
}

// inboxInFlight 报告收件箱里这条消息的末行是否为在途。有坏行时仍看读得出的行；读不到收件箱按不是处理，后续准入与写入会照常拒绝。
func (a *app) inboxInFlight(t *Team, m message) bool {
	_, row, _ := a.inboxRow(t, m)
	return row != nil && row.Delivery == "UNKNOWN" && row.Note == "in-flight"
}

// inboxRow 读收件箱里这条消息的末行。收件编组或收件箱已经没了时行为 nil、不算错误；读不全算错误，同时给出读得出的末行。
func (a *app) inboxRow(t *Team, m message) (*Team, *message, error) {
	team, _ := splitCross(m.To)
	if _, err := os.Lstat(a.st.file(team)); errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	tt, err := a.st.load(team)
	if err != nil {
		return nil, nil, err
	}
	if tt.TaskDir == "" {
		return nil, nil, nil
	}
	if _, err := os.Lstat(filepath.Join(tt.TaskDir, inboxDirName)); errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	dir, err := inboxDir(tt, false)
	if err != nil {
		return nil, nil, err
	}
	rows, problem := readLedgerChecked(dir)
	if problem != (ledgerProblem{}) {
		err = errors.New(L("收件箱台账读不全"))
	}
	return tt, inboxFind(rows, crossKey(t.TeamID, m.From), m.Req), err
}

// inboxPending 在补记跨编组送达之前写收件箱在途行。只写收件箱：发件台账的在途行会盖掉 hook 拒绝的判定。
func (a *app) inboxPending(t *Team, m message) error {
	release, err := a.grantSection(m.Grant, func() { a.recipient(t, m) })
	if err != nil {
		return a.fail(L("收件箱写入失败：%v；送达未登记，没有重复投递。"), err)
	}
	defer release()
	team, _ := splitCross(m.To)
	tt, err := a.st.load(team)
	if err == nil && m.Grant != "" {
		if reason := a.crossRefusal(t, tt, m.Grant); reason != "" {
			return a.fail("%s", reason)
		}
	}
	if err == nil {
		m.Delivery, m.Note = "UNKNOWN", "in-flight"
		err = a.inboxWrite(t, tt, m, true)
	}
	if err != nil {
		return a.fail(L("收件箱写入失败：%v；送达未登记，没有重复投递。"), err)
	}
	return nil
}

// syncInbox 处理发件台账已记 pane_submitted 送达、收件箱没有跟上的跨编组消息：只补写收件箱终态，不提交。
// 返回 false 表示不属于这种情况。调用方持有 m 的尝试锁。
func (a *app) syncInbox(t *Team, m message) (bool, error) {
	failed := func(why any) (bool, error) {
		return true, a.fail(L("收件箱记录未能同步：%v；没有重复投递。"), why)
	}
	release, err := a.grantSection(m.Grant, func() { a.recipient(t, m) })
	if err != nil {
		return failed(err)
	}
	defer release()
	team, key := splitCross(m.To)
	tt, err := a.st.load(team)
	if err != nil {
		return failed(err)
	}
	if reason := a.crossRefusal(t, tt, m.Grant); reason != "" {
		return failed(reason)
	}
	dir, err := inboxDir(tt, true)
	if err != nil {
		return failed(err)
	}
	rows, problem := readLedgerChecked(dir)
	if problem != (ledgerProblem{}) {
		return failed(L("收件箱台账读不全"))
	}
	old := inboxFind(rows, crossKey(t.TeamID, m.From), m.Req)
	if old != nil && old.Delivery == "SENT" {
		return false, nil
	}
	if old != nil && (old.To != key || old.File != bodyCopyPath(dir, t.TeamID, m.Req) || m.Target == nil || old.Target == nil || !rosterMatches(*m.Target, *old.Target)) {
		return failed(L("收件箱里的记录与发件台账对不上"))
	}
	if err := a.inboxWrite(t, tt, m, true); err != nil {
		return failed(err)
	}
	a.outf("req=%s delivery=SENT to=%s file=%s\n", m.Req, m.To, m.File)
	a.outf("%s", L("收件箱记录已同步，没有重复投递。\n"))
	return true, nil
}

// inboxLatest 按 (From, Req) 取末行，顺序为首次出现的顺序。
func inboxLatest(rows []message) []message {
	idx := map[string]int{}
	var out []message
	for _, r := range rows {
		k := r.From + "\x00" + r.Req
		if i, ok := idx[k]; ok {
			out[i] = r
			continue
		}
		idx[k] = len(out)
		out = append(out, r)
	}
	return out
}

func inboxFind(rows []message, from, req string) *message {
	for _, r := range inboxLatest(rows) {
		if r.From == from && r.Req == req {
			return &r
		}
	}
	return nil
}

// crossReplyState 由发件方收件箱推导出站跨编组请求的状态：只认末行已送达的 DONE（REPLIED）与 BLOCKED。
func crossReplyState(t *Team, req, to string) string {
	return (*ledgerReads)(nil).crossReply(t, req, to)
}

func (reads *ledgerReads) crossReply(t *Team, req, to string) string {
	dir, err := inboxDir(t, false)
	if err != nil {
		return "WAITING"
	}
	state := "WAITING"
	for _, r := range inboxLatest(reads.rows(dir)) {
		if r.From != to || r.Fields["responds_to"] != req || r.Delivery != "SENT" {
			continue
		}
		switch r.Fields["status"] {
		case "DONE":
			return "REPLIED"
		case "BLOCKED":
			state = "BLOCKED"
		}
	}
	return state
}

// crossState 在回复状态之上区分授权失效：没等到回复的跨仓请求不再需要答复。
func (a *app) crossState(t *Team, m message) string {
	state := a.reads.crossReply(t, m.Req, m.To)
	if team, _ := splitCross(m.To); state != "REPLIED" && a.grantMoot(t, team, m.Grant) {
		return stateRevoked
	}
	return state
}

const stateRevoked = "REVOKED"

// repliedKeys 收集本编组各任务台账中“请求号末行已送达”的回复，键为 "收件方\x00responds_to"。
func (a *app) repliedKeys(t *Team) map[string]bool {
	out := map[string]bool{}
	for _, k := range a.listTasks(t) {
		last, order, _ := indexLedger(readLedger(filepath.Join(t.TaskDir, k.name)))
		for _, req := range order {
			row := last[req].message
			if row.Delivery == "SENT" && row.Fields["responds_to"] != "" {
				out[row.To+"\x00"+row.Fields["responds_to"]] = true
			}
		}
	}
	return out
}

// inboxView 是收件箱的只读汇总。inbound 与 open 只统计入站请求（reply=async 且无 status）；回复不计入。
type inboxView struct {
	inbound      int
	open         []message
	revoked      []message // 授权失效后不再需要答复的入站请求
	unreconciled []message
	problem      ledgerProblem
}

// inboxSummary 汇总收件箱。exists 为假表示收件箱不存在（尚未收到跨编组消息）。
func (a *app) inboxSummary(t *Team) (v inboxView, exists bool) {
	return a.summarizeInbox(t, func(_ *Team, rows []message) []message { return rows })
}

// summarizeInbox 的 view 决定哪些行参与计数；准入判断用 inboxSummary 看全量，展示传 visibleRows。
func (a *app) summarizeInbox(t *Team, view func(*Team, []message) []message) (v inboxView, exists bool) {
	return a.summarizeInboxReplied(t, view, func() map[string]bool { return a.repliedKeys(t) })
}

// summarizeInboxReplied 让读过任务台账的调用方自己给出“已回过”的请求。
func (a *app) summarizeInboxReplied(t *Team, view func(*Team, []message) []message, repliedKeys func() map[string]bool) (v inboxView, exists bool) {
	if !taskDirUsable(t) {
		return v, false
	}
	dir := filepath.Join(t.TaskDir, inboxDirName)
	if !realDir(dir) {
		return v, false
	}
	replied := repliedKeys()
	rows, problem := readLedgerChecked(dir)
	return a.inboxOf(t, rows, problem, view, replied), true
}

// inboxOf 汇总已经读到的收件箱。
func (a *app) inboxOf(t *Team, rows []message, problem ledgerProblem, view func(*Team, []message) []message, replied map[string]bool) (v inboxView) {
	v.problem = problem
	for _, r := range view(t, inboxLatest(rows)) {
		// 对账缺口与行种无关：请求和回复的在途末行都要单列。
		if r.Delivery == "UNKNOWN" && r.Note == "in-flight" {
			v.unreconciled = append(v.unreconciled, r)
		}
		if r.Fields["status"] != "" || r.Fields["reply"] != "async" {
			continue
		}
		v.inbound++
		if r.Delivery == "SENT" && !replied[r.From+"\x00"+r.Req] {
			if src, _ := splitCross(r.From); a.grantMoot(t, src, r.Grant) {
				v.revoked = append(v.revoked, r)
			} else {
				v.open = append(v.open, r)
			}
		}
	}
	return v
}

// crossReplyHint 写进跨编组请求的投递 prompt（不写文件），告诉收件方如何回复。回复本身不附。
func crossReplyHint(cli string, tt *Team, sender *Team, req string) string {
	return fmt.Sprintf(L("跨编组回复：%s send --team %s --task <本编组任务 ID> --to-team %s --responds-to %s --status DONE|BLOCKED --title <动作：对象> --file <正文文件>。跨编组消息只用于信息同步，不授予写入或审批权限。"),
		cli, tt.TeamID, sender.TeamID, req)
}

// sendCross 处理 send --to-team：Owner 之间的跨编组请求，或对已收到的跨编组请求的回复（--responds-to）。
// 准入全部在分配请求号之前完成；不接受 --to / --from / --set / --no-deliver / 重投参数。
func (a *app) sendCross(t *Team, v map[string][]string, toTeam string) error {
	for _, k := range []string{"--to", "--from", "--set", "--no-deliver", "--resend", "--wait-idle"} {
		if _, ok := v[k]; ok {
			return a.fail(L("跨编组消息不支持 %s。"), k)
		}
	}
	task, title, file := first(v["--task"]), first(v["--title"]), first(v["--file"])
	if task == "" || title == "" || file == "" {
		return a.fail(L("send 需要 --task、--title 和 --file。"))
	}
	if strings.ContainsAny(title, "\r\n") {
		return a.fail(L("--title 不能换行。"))
	}
	status, responds, reply := first(v["--status"]), first(v["--responds-to"]), first(v["--reply"])
	switch {
	case responds == "" && status != "":
		return a.fail(L("跨编组请求不带 --status；回复须同时给出 --responds-to。"))
	case responds != "" && status != "DONE" && status != "BLOCKED":
		return a.fail(L("跨编组回复的 --status 只能是 DONE 或 BLOCKED。"))
	case responds != "" && reply != "":
		return a.fail(L("跨编组回复不能同时带 --reply：回复不要求对方再答复。"))
	case responds == "" && reply != "" && reply != "async":
		return a.fail(L("跨编组请求只能用 --reply async。"))
	}
	if linked, inst, _ := strings.Cut(responds, "/"); responds != "" && (!taskNameRe.MatchString(linked) || !msgIDRe.MatchString(inst)) {
		return a.fail(L("--responds-to 须为完整请求号（如 op_x/O1-001）：%s"), responds)
	}
	// 先认证发件 Owner，再查目标。
	from, drift, err := a.senderOrDrift(t, "")
	if err != nil {
		return err
	}
	if kindOf(from) != "owner" {
		return a.fail(L("跨编组消息只允许 Owner 发送：当前成员是 %s。"), from)
	}
	// 短编号只在发件人认出之后换；查不到、别的运行时与未授权给同一句话。
	input := toTeam
	// 会话漂移时按编号一律先拒绝，不查表：否则能从结果分辨号在不在、指向哪个组。
	if drift != nil && isTeamNumber(input) {
		return a.fail("%s", a.driftText(t, L("发件人"), from))
	}
	// 拒绝只许回显编号，失效授权写回失败的告警带着文件路径和长编号，不打出来。
	a.quietRetire = isTeamNumber(input)
	id, rt, ok, err := a.lookupNumber(input)
	if err != nil {
		return a.fail(L("编号表读不出，不能按编号找编组（%v）；改用长编组 ID。"), err)
	}
	if !ok || rt != "" && rt != a.runtimeName() {
		return a.crossDeny(t, input)
	}
	toTeam = id
	tt, gen, err := a.crossTarget(t, toTeam, input)
	if err != nil {
		return err
	}
	// 跨仓授权绑定会话：漂移直接拒绝，不登记。
	if gen != "" && drift != nil {
		return a.fail("%s", a.driftText(t, L("发件人"), from))
	}
	if responds != "" {
		// 对方的请求可能是被 hook 拒绝后由用户在本 pane 按回车提交的：先补记送达，下面的入站校验才认它。
		report := message{From: from, To: crossKey(tt.TeamID, ownerKey), Fields: map[string]string{"status": status, "responds_to": responds}}
		if _, err := a.proveByReport(t, task, report, drift == nil, true); err != nil {
			return err
		}
		dir, err := inboxDir(t, false)
		if err != nil {
			return a.fail("%v", err)
		}
		in := inboxFind(readLedger(dir), crossKey(tt.TeamID, ownerKey), responds)
		if in == nil || in.Fields["reply"] != "async" || in.Fields["status"] != "" ||
			(in.Delivery != "SENT" && !(in.Delivery == "UNKNOWN" && in.Note == "in-flight")) {
			return a.fail(L("回复 %s 没有对应的来自 %s:O1 的入站 async 请求：拒绝，防止伪造回复。"), responds, toTeam)
		}
		if in.Grant != gen {
			return a.fail(L("请求 %s 是在已撤销或失效的授权下发来的：不再需要答复。"), responds)
		}
	}
	if !readableFile(file) {
		return a.fail(L("正文文件不是普通可读文件：%s"), file)
	}
	body, err := readAtMost(file, maxBody+1)
	if err != nil || strings.TrimSpace(string(body)) == "" {
		return a.fail(L("正文文件为空或不可读：%s"), file)
	}
	if len(body) > maxBody {
		return a.fail(L("正文 %d 字节超过 64KB 上限，未发送：证据类内容改传路径，结论类内容按本角色输出格式压缩。"), len(body))
	}
	fields := map[string]string{"from_team": t.TeamID, "to_team": tt.TeamID}
	if responds != "" {
		fields["status"], fields["responds_to"] = status, responds
	} else {
		fields["reply"], fields["reply_to"] = "async", from
	}
	to := crossKey(tt.TeamID, ownerKey)
	if err := a.checkHeader(message{Req: task + "/" + from + "-000", From: from, To: to, Title: title, Fields: fields}); err != nil {
		return err
	}
	if errs := checkSendBlocks(string(body), file, task, from, to, fields, nil); len(errs) > 0 {
		return a.fail("%s", L("正文中的结构化块格式不合规，未投递、未写台账：")+"\n  "+strings.Join(errs, "\n  "))
	}
	m := message{From: from, To: to, Title: title, Fields: fields, Delivery: "NOT_SENT", Grant: gen, Target: identCopy(tt.role(ownerKey).Identity), Sender: identCopy(t.role(from).Identity)}
	if drift != nil {
		m.Sender = identCopy(drift)
		m.Note = "sender_identity_drift"
	}
	sub, release, err := a.registerCross(t, tt, &m, task, body, input)
	if err != nil {
		return err
	}
	defer release()
	if drift != nil {
		a.outf("req=%s delivery=%s to=%s file=%s\n", m.Req, m.Delivery, m.To, m.File)
		return a.fail(L("发件人会话 ID 已漂移；消息已登记为 NOT_SENT（req=%s）；先运行 %s rebind --team %s --preflight 核对，重绑后在本 pane 运行 %s send --team %s --resend %s"),
			m.Req, a.cliPrefix(), t.TeamID, a.cliPrefix(), t.TeamID, posixQuote(m.Req))
	}
	err = a.finishSend(t, sub, &m, false, "", nil)
	a.echoCrossTarget(tt, gen != "")
	return err
}

// echoCrossTarget 让发错组当场看得出来：编号、项目，同仓再加对方当前任务。没有编号不显示。
func (a *app) echoCrossTarget(tt *Team, otherRepo bool) {
	n := a.numberOf(tt.TeamID)
	if n == 0 {
		return
	}
	parts := []string{numberText(n), clean(filepath.Base(tt.CWD))}
	// 跨仓授权只准发消息，不含读对方任务；同仓也不带出对方与第三方跨仓的往来。
	if !otherRepo {
		if task := a.currentTaskOf(tt, func(rows []message) ([]message, bool) {
			own := slices.DeleteFunc(slices.Clone(rows), func(m message) bool { return m.Grant != "" })
			return own, len(own) == 0 && (len(rows) > 0 || a.mayHoldCross(tt))
		}); task != "" {
			parts = append(parts, task)
		}
	}
	a.outf("%s\n", strings.Join(parts, " · "))
}

// crossLockHook 只供测试在锁外检查与进授权临界区之间制造授权变化：生产中为空操作。
var crossLockHook = func() {}

// crossWaitHook 只供测试在首次投递的等待返回后制造授权变化：生产中为空操作。
var crossWaitHook = func() {}

// crossRegisterHook 只供测试在准入与登记之间制造授权变化：生产中为空操作。
var crossRegisterHook = func() {}

// registerCross 分配请求号并记下首发行，成功时返回任务目录与尝试锁的释放函数。
// 跨仓授权在同一临界区里重验，已失效就按未授权拒绝，不留任何记录。
// 别处的顺序是尝试锁 → 授权锁，这里反过来，所以尝试锁只试一次、不等。
func (a *app) registerCross(t, tt *Team, m *message, task string, body []byte, input string) (sub string, release func(), err error) {
	crossRegisterHook()
	unhold, err := a.grantSection(m.Grant, func() { a.admitCross(t, tt) })
	if err != nil {
		return "", nil, a.fail("%v", err)
	}
	defer unhold()
	if m.Grant != "" {
		if cur, ok := a.admitCross(t, tt); !ok || cur != m.Grant {
			return "", nil, a.crossDeny(t, input)
		}
	}
	if sub, _, err = a.taskSubdir(t, task, true); err != nil {
		return "", nil, err
	}
	if err := a.allocMessage(sub, m, task, body); err != nil {
		return "", nil, err
	}
	release, ok := a.lockAttempt(t, m.Req, 0)
	if !ok {
		return "", nil, a.fail(L("无法取得请求 %s 的投递锁。"), m.Req)
	}
	if err := a.appendLedger(sub, *m); err != nil {
		release()
		return "", nil, err
	}
	return sub, release, nil
}
