package main

// 自动刷新：每 5 秒 stat 一次本地文件，有变化才问宿主；没有事情发生时不起子进程。
// 刷新只读，不触发任何写操作。确认框、输入框、菜单或动作进行中时只收数据，结束后再应用。

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

const (
	panelTick       = 5 * time.Second
	panelAskGap     = 15 * time.Second // 同一组两次询问的最短间隔
	panelBusyEvery  = 30 * time.Second // 正在工作或等你的成员
	panelOtherEvery = 60 * time.Second // 记录文件看不出动静的引擎
	panelFullEvery  = 15 * time.Minute
	panelHostEvery  = 5 * time.Minute
	panelSnapReuse  = time.Minute // 共用的 Rex 列举用多久
	panelRelistGap  = time.Minute // 查状态失败后两次补列宿主的最短间隔
	panelSaveEvery  = 30 * time.Second
	panelReturned   = 15 * time.Second // 这么久没动，算用户刚回来
)

// ---- 变化探测 ----

// sigCache 是一轮探测里各组共用的读取：授权目录和解除记录只取一次。
type sigCache struct {
	grants  map[string][]os.DirEntry
	unlinks string
}

func (c *sigCache) grantEntries(dir string) []os.DirEntry {
	if e, ok := c.grants[dir]; ok {
		return e
	}
	if c.grants == nil {
		c.grants = map[string][]os.DirEntry{}
	}
	e, _ := readDir(dir)
	c.grants[dir] = e
	return e
}

// unlinkMark 含读不读得出：权限变化不动修改时间。
func (c *sigCache) unlinkMark() string {
	if c.unlinks == "" {
		var b strings.Builder
		statMark(&b, filepath.Join(projectsDir(), unlinksName))
		if _, err := readUnlinks(); err != nil {
			b.WriteString("!")
		}
		c.unlinks = b.String()
	}
	return c.unlinks
}

// signature 只读本地文件：状态文件和任务台账，两部分用 \x00 隔开。
func (p *panel) signature(r *panelRow) string { return p.signatureWith(r, &sigCache{}) }

func (p *panel) signatureWith(r *panelRow, c *sigCache) string {
	var b strings.Builder
	statMark(&b, p.a.st.sub(r.key.runtime).file(r.key.id))
	b.WriteByte(0)
	if t := r.disk.team; t != nil && taskDirUsable(t) {
		ents, _ := readDir(t.TaskDir)
		for _, e := range ents {
			if e.IsDir() && taskNameRe.MatchString(e.Name()) {
				statMark(&b, filepath.Join(t.TaskDir, e.Name(), ledgerName))
			}
		}
		// 跨组回报写在收件箱，撤销写在授权记录：两处变了当前任务也可能换。
		statMark(&b, filepath.Join(t.TaskDir, inboxDirName, ledgerName))
		// 授权记录按两边编组命名：只看带本组的，别的编组改授权不牵动这里。
		dir, id := filepath.Join(p.a.st.sub(r.key.runtime).dir, grantsDirName), safeName(r.key.id)
		granted := false
		for _, e := range c.grantEntries(dir) {
			name, isGrant := strings.CutSuffix(e.Name(), ".json")
			if x, y, ok := strings.Cut(name, "__"); isGrant && ok && (x == id || y == id) {
				b.WriteString(e.Name())
				statMark(&b, filepath.Join(dir, e.Name()))
				granted = true
			}
		}
		// 解除关联不改授权记录。
		if granted {
			b.WriteString(c.unlinkMark())
		}
		// 忙与停在提示符互换时宿主没有事件：标记变化触发本地补算。
		if r.key.runtime == "rex" {
			for _, key := range t.members() {
				role, m := t.role(key), r.member(key)
				if m == nil || role == nil || role.Identity == nil || m.Status != "working" {
					continue
				}
				o := m.observed
				o.Status = m.Status
				if shellMark(role, o, *role.Identity) {
					b.WriteString("shell:" + key + ";")
				}
			}
		}
	}
	return b.String()
}

// noteSignature 记下本地文件的变化：状态文件变了要整组采集，只有台账变了本地重算即可。
func (r *panelRow) noteSignature(sig string) {
	if r.sig != "" && sig != r.sig {
		if state := func(s string) string { x, _, _ := strings.Cut(s, "\x00"); return x }; state(sig) != state(r.sig) {
			r.wantFull("state")
		} else {
			r.relocal = true
		}
	}
	r.sig = sig
}

// wantFull 要求整组采集；why 只用于开销计数。
func (r *panelRow) wantFull(why string) {
	if !r.want {
		r.want, r.why = true, why
	}
}

// count 累计一类宿主查询的次数，随 cost 日志写出后清零。
func (p *panel) count(kind string) {
	if p.stats == nil {
		p.stats = map[string]int{}
	}
	p.stats[kind]++
}

// spent 累计一类工作的墙钟耗时，随 cost 日志写出；只在界面协程调用。
func (p *panel) spent(kind string, d time.Duration) {
	if p.stats == nil {
		p.stats = map[string]int{}
	}
	p.stats["busy_"+kind] += int(d.Microseconds())
}

// timed 把后台工作的耗时随结果带回界面协程。
func timed(kind string, start time.Time, msg panelMsg) panelMsg {
	d := time.Since(start)
	return func(p *panel) {
		p.spent(kind, d)
		msg(p)
	}
}

// takeStats 按固定顺序给出各类次数和耗时。
func (p *panel) takeStats() string {
	var out []string
	for _, k := range []string{"full_first", "full_state", "full_ledger", "full_light", "full_hosts", "full_timer", "full_retry", "full_action", "full_baseline", "full_other", "local", "light", "lists", "jumps"} {
		out = append(out, k+"="+strconv.Itoa(p.stats[k]))
	}
	var busy []string
	for _, k := range []string{"local", "usage", "full", "probe"} {
		busy = append(busy, k+":"+strconv.Itoa(p.stats["busy_"+k]/1000))
	}
	out = append(out, "busy_ms="+strings.Join(busy, ","))
	p.stats = nil
	return strings.Join(out, " ")
}

// localApp 是只读本地文件的 app：宿主一律问不到，不起子进程。
func (p *panel) localApp(runtimeName string) *app {
	c := p.child(runtimeName, io.Discard)
	switch runtimeName {
	case "rex":
		c.rt = rex.Runtime{Exec: func([]byte, ...string) ([]byte, int) { return nil, 1 }}
	case "herdr":
		// 截止时间已过：查询一律失败，不起进程。
		c.rt = herdr.Runtime{Stdout: io.Discard, Stderr: io.Discard}.WithDeadline(time.Unix(1, 0))
	}
	c.globs = p.globs.at(panelNow())
	return c
}

func (r *panelRow) localable() bool { return r.derivable() && !r.inflight }

// derivable 表示手上有一份能在本地重算的结果。
func (r *panelRow) derivable() bool {
	return r.key.runtime != "orca" && r.live != nil && r.live.view != nil && r.live.err == ""
}

// localEvery：有成员停着、手上还有没回的请求时，停滞提示随时会到点，每分钟算一次；
// 其余只为后台映射这类没有信号的变化兜底。
func (r *panelRow) localEvery() time.Duration {
	for _, m := range r.live.view.Members {
		if m.Stalled != nil || m.Status != "idle" && m.Status != "done" {
			continue
		}
		for _, task := range r.live.view.Tasks {
			if slices.ContainsFunc(task.Items, func(it reportItem) bool { return it.State == "WAITING" && it.To == m.Key }) {
				return panelLocalAge
			}
		}
	}
	return panelLocalSlow
}

// computeLocal 只用本地文件重算任务与待办，成员沿用 old；可以在后台跑。
func computeLocal(c *app, id string, old panelLive, members []memberView) (*panelLive, bool) {
	c.reads = newLedgerReads()
	t, err := c.st.load(id)
	if err != nil {
		return nil, false
	}
	view := *old.view
	view.team, view.Tasks, view.UnreadTasks = t, c.visibleTaskReports(t), c.visibleUnread(t)
	// 迟到拦截和停滞由台账与记录一起算出，沿用旧值会在消息答复后继续挂着。
	view.Members = members
	for i := range view.Members {
		if m := &view.Members[i]; t.role(m.Key) != nil {
			c.deriveMember(t, m.Key, m)
		}
	}
	live := old
	live.view, live.attention = &view, c.attentionFor(&view)
	c.waited(&view, &live)
	live.brief = c.buildBrief(t)
	return &live, true
}

// requestLocal 安排一次后台重算，同一组连续的请求合并；做不到时返回 false。
func (p *panel) requestLocal(r *panelRow) bool {
	if !r.localable() {
		return false
	}
	r.localDirty = true
	p.locals()
	return true
}

// locals 发起到期的本地重算。
func (p *panel) locals() {
	p.localDue = time.Time{}
	now := panelNow()
	p.rechecksDue(now)
	for k, r := range p.rows {
		if !r.localDirty || r.localBusy || !r.localable() {
			continue
		}
		if due := r.localAt.Add(panelLocalGap); now.Before(due) {
			if p.localDue.IsZero() || due.Before(p.localDue) {
				p.localDue = due
			}
			continue
		}
		r.localDirty, r.localBusy, r.localAt = false, true, now
		p.count("local")
		c, base, gen, a, at := p.localApp(k.runtime), r.live, r.gen, p.a, p.markLocal(r)
		start := time.Now()
		old, members := *base, slices.Clone(base.view.Members)
		go func() {
			var live *panelLive
			defer func() {
				if recover() != nil {
					a.logPanic("local")
				}
				p.results <- timed("local", start, func(p *panel) {
					r.localBusy = false
					if live == nil || p.rows[k] != r || r.gen != gen {
						return
					}
					p.refreshed("local/"+k.runtime+"/"+k.id, func(p *panel) {
						// 期间成员又变了：按新的重算。
						if r.live != base {
							r.localDirty = true
							return
						}
						if len(p.install(r, at, live, live.view.Members, live.records)) > 0 {
							r.localDirty = true
							return
						}
						r.live, r.cached, p.dirty = live, nil, true
					})
				})
			}()
			live, _ = computeLocal(c, k.id, old, members)
		}()
	}
}

// checkLocks 在后台看补投锁和压缩锁有没有变：它们的开始与结束不写记录文件。
func (p *panel) checkLocks() {
	if p.lockBusy {
		return
	}
	type row struct {
		k       panelKey
		c       *app
		team    *Team
		notSent []notSent
		members []memberView
	}
	var rows []row
	for k, r := range p.rows {
		if r.localable() && r.disk.team != nil {
			rows = append(rows, row{k, p.localApp(k.runtime), r.disk.team, r.live.notSent, r.live.view.Members})
		}
	}
	if len(rows) == 0 {
		return
	}
	p.lockBusy = true
	a := p.a
	go func() {
		var changed []panelKey
		defer func() {
			if recover() != nil {
				a.logPanic("locks")
			}
			p.results <- func(p *panel) {
				p.lockBusy = false
				for _, k := range changed {
					if r := p.rows[k]; r != nil {
						p.requestLocal(r)
					}
				}
			}
		}()
		for _, x := range rows {
			if slices.ContainsFunc(x.notSent, func(n notSent) bool { return flockHeld(n.path) != n.held }) ||
				slices.ContainsFunc(x.members, func(m memberView) bool {
					role := x.team.role(m.Key)
					return role != nil && x.c.compactionMark(role) != m.Compacting
				}) {
				changed = append(changed, x.k)
			}
		}
	}()
}

func statMark(b *strings.Builder, path string) {
	if fi, err := os.Stat(path); err == nil {
		fmt.Fprintf(b, "%d.%d;", fi.ModTime().UnixNano(), fi.Size())
	} else {
		b.WriteString("-;")
	}
}

// usageMarkPrefix 标记只决定用量是否过期的指纹：它们变化不向宿主问状态。
const usageMarkPrefix = "usage:"

// usageMark 是一个成员全部用量文件的状态；path 是已找到的主记录，可以为空。新出现的文件也让它变化。
func (p *panel) usageMark(id *Ident, path string) string {
	var files []string
	switch id.Kind {
	case "claude":
		if path != "" {
			files = withSubagents([]string{path}, []string{filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents")})
		}
	case "codex":
		files = []string{path}
	case "pi":
		path, _, _ = sessionTranscriptIn(p.globs, id.Kind, id.Session)
		files = []string{path}
	case "agy":
		if db := agyDB(id.Session); db != "" {
			files = []string{db, db + "-wal"}
		}
	}
	var b strings.Builder
	for _, f := range files {
		if f != "" {
			b.WriteString(f + " ")
			statMark(&b, f)
		}
	}
	return b.String()
}

// marks 是成员记录文件的 mtime 与大小：以成员键记 Claude、Codex 的主记录，以 usage: 前缀记用量文件。
func (p *panel) marks(r *panelRow) map[string]string {
	t := r.disk.team
	if t == nil {
		return nil
	}
	out := map[string]string{}
	for _, k := range r.liveMembers() {
		id := t.role(k).Identity
		if id == nil || !readsUsage(id.Kind) || id.Session == "" {
			continue
		}
		if !writesRecord(id.Kind) {
			out[usageMarkPrefix+k] = p.usageMark(id, "")
			continue
		}
		path := ""
		if m := r.member(k); m != nil {
			// 上次采集实际读的那个文件（会话可能已转入后台作业）。
			path = m.reading.path
		}
		if path == "" {
			path, _, _ = sessionTranscriptIn(p.globs, id.Kind, id.Session)
		}
		out[usageMarkPrefix+k] = p.usageMark(id, path)
		if path != "" {
			b := strings.Builder{}
			statMark(&b, path)
			for _, old := range pastRecords(t, k, p.globs) {
				statMark(&b, old)
			}
			out[k] = path + " " + b.String()
		}
	}
	p.crossMarks(r, out)
	return out
}

// crossMarks 记下跨编组待办里收件人的记录文件：用户在对方窗口提交后本组面板要跟着变。
func (p *panel) crossMarks(r *panelRow, out map[string]string) {
	if r.live == nil {
		return
	}
	for _, it := range r.live.attention {
		to := deref(it.Member)
		if !isCross(to) || !it.approve && !it.unsure {
			continue
		}
		team, key := splitCross(to)
		tt, err := p.a.st.sub(r.key.runtime).load(team)
		if err != nil || tt.role(key) == nil {
			continue
		}
		if id := tt.role(key).Identity; id != nil && id.Kind == "claude" && id.Session != "" {
			path, _, _ := sessionTranscriptIn(p.globs, id.Kind, id.Session)
			past := pastRecords(tt, key, p.globs)
			if path != "" || len(past) > 0 {
				b := strings.Builder{}
				for _, record := range append(past, path) {
					statMark(&b, record)
				}
				out[to] = path + " " + b.String()
			}
		}
	}
}

func writesRecord(kind string) bool { return kind == "claude" || kind == "codex" }

func (r *panelRow) member(key string) *memberView {
	if r.live == nil || r.live.view == nil {
		return nil
	}
	for i := range r.live.view.Members {
		if r.live.view.Members[i].Key == key {
			return &r.live.view.Members[i]
		}
	}
	return nil
}

// probe 发现新增、删除和内容变化的编组；只读本地文件，记下要问什么。
func (p *panel) probe() {
	start := time.Now()
	defer func() { p.spent("probe", time.Since(start)) }()
	known := 0
	added := false
	for _, name := range runtimeNames {
		for _, id := range p.a.st.sub(name).list() {
			known++
			added = added || p.rows[panelKey{name, id}] == nil
		}
	}
	p.readNumbers()
	defer p.fillNumbers()
	shared := &sigCache{}
	if added || known != len(p.rows) {
		p.reload(shared)
		p.usageStale = true
	}
	for k, r := range p.rows {
		if sig := p.signatureWith(r, shared); sig != r.sig {
			if r.sig != "" {
				old := r.disk.team
				r.disk = loadPanelDisk(p.a.st.sub(k.runtime), k.id)
				p.rosterChanged(r, old)
				p.recount(k)
				p.usageStale = true
				defer p.watchFeed()
			}
			r.noteSignature(sig)
		}
		if g, _ := r.classify(); g == groupClosed {
			continue
		}
		marks := p.marks(r)
		for key, mark := range marks {
			last, ok := r.marks[key]
			if strings.HasPrefix(key, usageMarkPrefix) {
				p.usageStale = p.usageStale || r.marks != nil && last != mark
				continue
			}
			if ok && last != mark {
				if r.touched == nil {
					r.touched = map[string]bool{}
				}
				r.touched[key], p.usageStale = true, true
				// 对方编组的记录变了，本组没有成员可问，只能本地重算。
				if isCross(key) {
					r.relocal = true
				}
			}
		}
		r.marks = marks
	}
}

// rosterChanged：换成员、重开、重绑后旧 pane 的结果作废。
func (p *panel) rosterChanged(r *panelRow, old *Team) {
	t := r.disk.team
	if old == nil || t == nil {
		return
	}
	where := func(t *Team, key string) string {
		role := t.role(key)
		if role == nil {
			return ""
		}
		if role.Identity == nil {
			return string(role.Pane)
		}
		return string(role.Pane) + "|" + role.Identity.Session
	}
	if !slices.ContainsFunc(append(old.members(), t.members()...), func(key string) bool { return where(old, key) != where(t, key) }) {
		return
	}
	r.bumpRow(t)
	for _, key := range old.members() {
		if where(old, key) != where(t, key) {
			if t.role(key) == nil {
				r.bump(key)
			}
			p.mutate(r, key, func(m *memberView) { m.unproven, m.awaiting, m.maybe = true, false, false })
			r.wantFull("state")
		}
	}
}

// ---- 询问宿主 ----

// liveMembers 是没有收起的成员。
func (r *panelRow) liveMembers() (keys []string) {
	if r.disk.team == nil {
		return nil
	}
	for _, k := range r.disk.team.members() {
		if r.disk.rest[k] == nil {
			keys = append(keys, k)
		}
	}
	return keys
}

// silent：有成员的动静在记录文件里看不到，只能定期问状态。
func (r *panelRow) silent() bool {
	for _, k := range r.liveMembers() {
		id := r.disk.team.role(k).Identity
		if id == nil || !writesRecord(id.Kind) {
			return true
		}
	}
	return false
}

func (r *panelRow) waiting(key string) bool {
	m := r.member(key)
	return m != nil && (m.Status == "working" || m.Status == "blocked" || m.awaiting)
}

// inquire 按每组的情况决定现在问什么。back 表示用户刚回来：不受最短间隔限制，过期的组也查。
func (p *panel) inquire(now time.Time, back bool) {
	if p.relistWant {
		p.checkHosts(now, panelTick, "rex")
	}
	var full []panelKey
	relist := false
	up := p.feedUp && p.feed != nil
	gap := panelAskGap
	if p.feed != nil && !up {
		gap = panelFeedDown
	}
	for _, k := range p.sortedKeys() {
		r := p.rows[k]
		watched := up && k.runtime == "rex"
		// 记录文件动过：订阅有效时状态由事件给出，这里只重读文件，限频。
		if watched && len(r.touched) > 0 && now.Sub(r.derivedAt) >= panelDeriveGap {
			r.touched, r.relocal, r.derivedAt = nil, true, now
		}
		// 正在读取的组也要清零：这次再失败时应当从 1 分钟算起。
		if back {
			r.retries = 0
		}
		// 停滞、闲置随时间变，隔一阵重算。
		if g, _ := r.classify(); g != groupClosed && r.localable() && !r.localAt.IsZero() && now.Sub(r.localAt) >= r.localEvery() {
			r.relocal = true
		}
		// 整组采集读到的可能是变化之前的文件：已有结果的行留着待办，采完在本地补算，不再多采一轮。
		if r.relocal && !(r.inflight && r.derivable()) {
			r.relocal = false
			if !p.requestLocal(r) {
				r.wantFull("ledger")
			}
		}
		if r.inflight || r.lightBusy || !back && now.Sub(r.askedAt) < gap {
			continue
		}
		// 从没采过、也没有缓存结果的行同样要采。
		if first := r.live == nil && r.cached == nil && r.fullAt.IsZero(); r.want || first {
			if first {
				r.wantFull("first")
			}
			full = append(full, k)
			continue
		}
		// 读不到的组没有成员可问，按退避重做完整采集；宿主断开时等它回来。
		if r.live != nil && r.live.err != "" {
			if p.lost && k.runtime == p.hostKind {
				relist = true
			} else if back && watched && now.Sub(r.fullAt) >= panelReturned || now.Sub(r.fullAt) >= retryAfter(r.retries) {
				r.wantFull("retry")
				full = append(full, k)
			}
			continue
		}
		g, _ := r.classify()
		if g == groupClosed || r.live == nil && r.cached == nil || k.runtime == "orca" {
			continue
		}
		if watched {
			// 等授权的低频复核：有些对话框关掉时不发事件。
			for _, key := range r.liveMembers() {
				if m := r.member(key); m != nil && (m.awaiting || m.maybe) && now.Sub(r.checkedAt[key]) >= panelAwaitEvery {
					p.recheckMember(r, key)
				}
			}
			continue
		}
		// 断流时和 Herdr 上的定时查询至少隔一分钟，用户切回来也一样，先显示已有的。
		if now.Sub(r.askedAt) < panelFeedDown {
			continue
		}
		since := r.fullAt
		if r.lightAt.After(since) {
			since = r.lightAt
		}
		quiet := now.Sub(since)
		silent := r.silent()
		var members []string
		for _, key := range r.liveMembers() {
			if r.touched[key] || r.waiting(key) && quiet >= panelBusyEvery || silent && quiet >= panelOtherEvery || back && quiet >= panelReturned {
				members = append(members, key)
			}
		}
		switch {
		case len(members) > 0:
			p.check(r, members, now)
		case !silent && now.Sub(r.fullAt) >= panelFullEvery:
			r.wantFull("timer")
			full = append(full, k)
		}
	}
	p.queue(full...)
	p.checkLocks()
	p.baselines()
	if up {
		p.reconcileDue(now)
	}
	// 全是读不到的行时没有成员可问，断开期间照样隔一阵补列一次宿主。
	if relist {
		p.relist(now)
	}
}

// relist 补列一次宿主，两次至少隔 panelRelistGap。
func (p *panel) relist(now time.Time) {
	if now.Sub(p.relistAt) >= panelRelistGap {
		p.relistAt = now
		p.checkHosts(now, 0, "")
	}
}

// check 只问几个成员的状态；与上次不同才做完整采集。
func (p *panel) check(r *panelRow, keys []string, now time.Time) {
	if r.disk.team == nil {
		return
	}
	var host runtime.Host
	if r.key.runtime == "rex" {
		host = p.snapshot()
	} else {
		host = p.host(r.key.runtime, io.Discard)
	}
	address := map[string]string{}
	seen := map[string]string{}
	p.count("light")
	for _, key := range keys {
		role := r.disk.team.role(key)
		if r.key.runtime == "rex" {
			address[key] = string(role.Pane)
		} else {
			address[key] = role.Name
		}
		if last, ok := r.states[key]; ok {
			seen[key] = last
		} else if m := r.member(key); m != nil && m.Binding == "bound" {
			seen[key] = m.Status
		}
	}
	r.lightAt, r.askedAt, r.lightBusy, r.touched = now, now, true, nil
	observed := r.observed
	a := p.a
	go func() {
		defer a.recordPanic("states")
		states := readStates(a, host, address)
		p.results <- func(p *panel) {
			r.lightBusy = false
			if p.rows[r.key] != r {
				return
			}
			// 有成员问不到：宿主可能断了或 pane 没了，马上列一次；断开期间不反复列。
			if len(states) < len(address) && !p.frozen() {
				p.relist(panelNow())
			}
			// 期间画面换过一份实时结果：这次问到的可能比它旧，记下会让之后的变化比不出来。
			if r.observed != observed {
				return
			}
			changed := false
			if r.states == nil {
				r.states = map[string]string{}
			}
			for key, state := range states {
				if last, ok := seen[key]; ok && last != state {
					changed = true
				}
				r.states[key] = state
			}
			if len(states) > 0 {
				p.updated = panelNow()
			}
			switch {
			case !changed:
			case p.frozen():
				r.wantFull("light")
				p.skipped = true
			default:
				r.wantFull("light")
				p.queue(r.key)
			}
		}
	}()
}

// readStates 读不到的成员不放进结果。
func readStates(a *app, host runtime.Host, address map[string]string) (out map[string]string) {
	out = map[string]string{}
	defer func() {
		if recover() != nil {
			a.logPanic("states")
		}
	}()
	deadline := time.Now().Add(panelDeadline)
	switch h := host.(type) {
	case rex.Runtime:
		var panes []string
		for _, pane := range address {
			panes = append(panes, pane)
		}
		states := h.WithDeadline(deadline).ProgramStates(panes)
		for key, pane := range address {
			if state, ok := states[pane]; ok {
				out[key] = state
			}
		}
	default:
		if h, ok := host.(herdr.Runtime); ok {
			host = h.WithDeadline(deadline)
		}
		for key, name := range address {
			if o, ok := host.Agent(name); ok {
				out[key] = o.Status
			}
		}
	}
	return out
}

// ---- 宿主列表 ----

type panelHostView struct {
	ok     bool
	panes  map[string]bool
	labels map[string]string // block → Rex session 名
}

// rexLayout 是 Rex 的 session 名与各 session 里的 block。装上之后不再改，更新时换一份。
type rexLayout struct {
	names  map[string]string
	blocks map[string][]string
}

// layoutWant 是这次要向 Rex 重列的部分。
type layoutWant struct {
	all, names bool
	sessions   []string
}

// wantLayout 返回这次要列什么；ok=false 表示缓存仍然有效，不用问 Rex。
func (p *panel) wantLayout() (w layoutWant, ok bool) {
	// 订阅断开时缓存没人维护，只能整份列。
	w.all = p.layout == nil || p.layoutAll || !p.feedUp || p.feed == nil
	w.names = p.namesDirty
	for session := range p.layoutDirty {
		w.sessions = append(w.sessions, session)
		w.names = w.names || p.layout != nil && p.layout.names[session] == ""
	}
	return w, w.all || w.names || len(w.sessions) > 0
}

// fetchLayout 在后台按 want 更新布局；任何一处读不到就返回 nil。
func fetchLayout(h rex.Runtime, base *rexLayout, want layoutWant) *rexLayout {
	if want.all || base == nil {
		names, blocks, ok := h.Layout()
		if !ok {
			return nil
		}
		return &rexLayout{names, blocks}
	}
	out := &rexLayout{base.names, maps.Clone(base.blocks)}
	if want.names {
		names, ok := h.Sessions()
		if !ok {
			return nil
		}
		out.names = names
	}
	ask := map[string]bool{}
	for _, session := range want.sessions {
		ask[session] = true
	}
	for session := range out.names {
		if _, known := out.blocks[session]; !known {
			ask[session] = true
		}
	}
	maps.DeleteFunc(out.blocks, func(session string, _ []string) bool { _, ok := out.names[session]; return !ok })
	for session := range ask {
		if _, ok := out.names[session]; !ok {
			continue
		}
		ids, ok := h.SessionBlocks(session)
		if !ok {
			return nil
		}
		out.blocks[session] = ids
	}
	return out
}

func (l *rexLayout) view() (v panelHostView) {
	v.ok, v.labels, v.panes = true, map[string]string{}, map[string]bool{}
	for session, ids := range l.blocks {
		for _, id := range ids {
			v.panes[id], v.labels[id] = true, l.names[session]
		}
	}
	return v
}

// checkHosts 列一次宿主：判断是否断开、发现 pane 增减、取会话名与跳转目标名。各运行时分别限频：
// Rex 订阅有效时只重列事件指到的 session，Herdr 至少隔一分钟。
func (p *panel) checkHosts(now time.Time, every time.Duration, only string) {
	if p.hostBusy {
		return
	}
	kinds := map[string]bool{}
	for k := range p.rows {
		if k.runtime != "orca" && (only == "" || k.runtime == only) {
			kinds[k.runtime] = true
		}
	}
	if p.hostAt == nil {
		p.hostAt = map[string]time.Time{}
	}
	var want layoutWant
	hosts := map[string]runtime.Host{}
	for kind := range kinds {
		gap := every
		if kind == "herdr" {
			gap = max(gap, panelFeedDown)
		}
		if at, listed := p.hostAt[kind]; listed && now.Sub(at) < gap {
			continue
		}
		if kind == "rex" {
			w, ok := p.wantLayout()
			p.relistWant = false
			if !ok {
				p.hostAt[kind] = now
				continue
			}
			want = w
			p.snap = nil
			hosts[kind] = p.snapshot()
			p.layoutAll, p.namesDirty, p.layoutDirty = false, false, nil
		} else {
			hosts[kind] = panelHost(kind, io.Discard)
		}
		p.hostAt[kind] = now
	}
	if len(hosts) == 0 {
		return
	}
	p.hostBusy = true
	p.count("lists")
	a, base := p.a, p.layout
	go func() {
		defer a.recordPanic("hosts")
		views := map[string]panelHostView{}
		var layout *rexLayout
		for kind, host := range hosts {
			if h, ok := host.(rex.Runtime); ok {
				layout = fetchLayout(h.WithDeadline(time.Now().Add(panelDeadline)), base, want)
				views[kind] = panelHostView{}
				if layout != nil {
					views[kind] = layout.view()
				}
				continue
			}
			views[kind] = readHostView(a, host)
		}
		p.results <- func(p *panel) {
			p.hostBusy = false
			if _, asked := views["rex"]; asked {
				p.layout = layout // 读不到时清掉，下次整份列
			}
			p.refreshed("hosts", func(p *panel) { p.applyHosts(views, now) })
		}
	}()
}

func readHostView(a *app, host runtime.Host) (v panelHostView) {
	defer func() {
		if recover() != nil {
			a.logPanic("hosts")
			v = panelHostView{}
		}
	}()
	if h, ok := host.(interface{ Panes() ([]string, bool) }); ok {
		if hr, isHerdr := host.(herdr.Runtime); isHerdr {
			h = hr.WithDeadline(time.Now().Add(panelDeadline))
		}
		ids, listed := h.Panes()
		v.ok, v.panes = listed, map[string]bool{}
		for _, id := range ids {
			v.panes[id] = true
		}
	}
	return v
}

func (p *panel) applyHosts(views map[string]panelHostView, at time.Time) {
	for kind, v := range views {
		if !v.ok {
			if kind == p.hostKind {
				if !p.lost {
					p.a.logFail("host_lost", "")
				}
				p.lost = true
			}
			if kind == "rex" {
				p.snap = nil
			}
			continue
		}
		back := false
		if kind == p.hostKind {
			back, p.lost, p.seenAt = p.lost, false, at
			if back {
				p.a.logEvent("host_back", "")
			}
		}
		p.updated = at
		if kind == "rex" {
			p.sessions = v.labels
		}
		last := p.hostPanes[kind]
		for k, r := range p.rows {
			if k.runtime != kind || r.disk.team == nil {
				continue
			}
			changed, present := false, false
			for _, key := range r.disk.team.members() {
				pane := string(r.disk.team.role(key).Pane)
				present = present || v.panes[pane]
				changed = changed || last != nil && last[pane] != v.panes[pane]
			}
			g, _ := r.classify()
			switch {
			case changed || back && g != groupClosed:
				r.wantFull("hosts")
			case r.live == nil && r.cached != nil && g == groupClosed:
				// 缓存里已关闭的组只看宿主列表：pane 又在了才去采。
				if present {
					r.wantFull("hosts")
				}
				r.confirmed = !present
			}
		}
		p.hostPanes[kind] = v.panes
	}
}

// ---- 节拍 ----

// frozen：这时行的顺序、可见范围和内容都不能变。
func (p *panel) frozen() bool { return p.busy || p.mode != modeList && p.mode != modeHelp }

// panelLater 是冻结期间存下的一条结果；同一来源只留最新的。
type panelLater struct {
	from string
	msg  panelMsg
}

// refreshed 应用一条刷新结果，冻结期间先存着。
func (p *panel) refreshed(from string, msg panelMsg) {
	if !p.frozen() {
		msg(p)
		return
	}
	for i := range p.deferred {
		if p.deferred[i].from == from {
			p.deferred[i].msg = msg
			return
		}
	}
	p.deferred = append(p.deferred, panelLater{from, msg})
}

// flush 在解除冻结后应用存下的结果，并补上跳过的那次刷新。
func (p *panel) flush() {
	if p.frozen() {
		return
	}
	if pending := p.deferred; len(pending) > 0 {
		p.deferred = nil
		for _, x := range pending {
			x.msg(p)
		}
		p.ensureSelection()
		p.dirty = true
	}
	p.drainFeed()
	if p.skipped {
		p.skipped = false
		p.tick(panelNow())
		for k, r := range p.rows {
			if r.again && !r.inflight {
				r.again = false
				p.queue(k)
			}
		}
	}
}

func (p *panel) tick(now time.Time) {
	p.cost.tick(p.a, now, p.takeStats)
	p.followSource()
	p.dirty = true
	p.drainFeed()
	p.noteIdle()
	// 确认框可能开一整晚：冻结时不发起新的采集、宿主检查和用量计算。
	if p.frozen() {
		p.skipped = true
		return
	}
	p.probe()
	// 宿主列表先发起，同一节拍的采集共用它。
	p.checkHosts(now, panelHostEvery, "")
	p.inquire(now, false)
	p.requestUsage(now, panelUsageEvery)
	p.autoRest(now)
	if now.Sub(p.savedAt) >= panelSaveEvery {
		p.saveCache()
		p.savedAt = now
	}
}

// refreshNow 在用户回来时立刻探测并补查过期的内容；不动光标。
func (p *panel) refreshNow() {
	if p.frozen() {
		p.skipped = true
		return
	}
	now := panelNow()
	p.probe()
	every := panelReturned
	if p.feed == nil || !p.feedUp {
		every = panelFeedDown
	}
	p.checkHosts(now, every, "")
	p.inquire(now, true)
	p.usageFails = 0
	if now.Sub(p.usageAt) >= panelReturned {
		p.usageStale = true
	}
	p.requestUsage(now, panelReturned)
	p.dirty = true
}

// followSource：经入口回到面板时立刻补查过期内容。切哪台设备由回车时的 owner 决定。
func (p *panel) followSource() {
	if p.dir == "" {
		return
	}
	var s residentSource
	if p.dir.read("source.json", &s) != nil || s.At <= p.sourceAt {
		return
	}
	p.sourceAt = s.At
	p.shield()
	if s.CWD == "" && p.hostKind == "rex" && s.Pane != p.own {
		p.fillSourceDir(s)
	}
	p.refreshNow()
}

// fillSourceDir 在后台补来源 pane 的目录，按来源版本记，之后换了来源的结果自然用不上。
func (p *panel) fillSourceDir(s residentSource) {
	if s.Pane == "" {
		return
	}
	host, at := p.host(p.hostKind, io.Discard), s.At
	go func() {
		defer p.a.recordPanic("source")
		x, ok := host.Pane(s.Pane)
		p.results <- func(p *panel) {
			// 按来源版本存，旧来源的迟到结果不会被新来源读到。
			if ok && x.CWD != "" {
				if p.sourceCWD == nil {
					p.sourceCWD = map[int64]string{}
				}
				p.sourceCWD[at] = x.CWD
			}
		}
	}()
}

// start 是打开面板时的首批采集：先查上次在工作或等你的，再查其他存活的；上次已关闭的只看宿主列表。
func (p *panel) start() {
	var first, rest []panelKey
	shared := &sigCache{}
	for _, k := range p.sortedKeys() {
		r := p.rows[k]
		// 重载刚记过指纹的行不再扫一遍。
		if r.sig == "" {
			r.sig = p.signatureWith(r, shared)
		}
		g := groupLoading
		if r.cached != nil {
			g = r.cached.Group
		}
		switch {
		case g == groupBusy || g == groupNeedYou || g == groupStalled:
			first = append(first, k)
		case g != groupClosed || k.runtime == "orca":
			rest = append(rest, k)
		}
	}
	p.checkHosts(panelNow(), 0, "")
	p.queue(append(first, rest...)...)
	p.usageHeld = true
}

// ---- 上次结果的缓存 ----

const panelCacheVersion = 2

type panelCached struct {
	Group   panelGroup `json:"group"`
	Text    string     `json:"text"`
	Running int        `json:"running"`
	Chips   []struct {
		Key  string `json:"key"`
		Mark string `json:"mark"`
		Code string `json:"code"`
	} `json:"chips"`
}

type panelCache struct {
	Version int                     `json:"version"`
	Lang    string                  `json:"lang"`
	Rows    map[string]*panelCached `json:"rows"`
}

func (p *panel) cachePath() string { return filepath.Join(p.a.st.base().dir, "panel", "cache.json") }

// loadCache 只用于显示；动作仍先实时复核。损坏或版本不符就当没有。
func (p *panel) loadCache() {
	b, err := os.ReadFile(p.cachePath())
	if err != nil {
		return
	}
	var c panelCache
	if json.Unmarshal(b, &c) != nil || c.Version != panelCacheVersion || c.Lang != lang() {
		return
	}
	for k, r := range p.rows {
		if x := c.Rows[k.runtime+"/"+k.id]; x != nil && x.Group >= groupNeedYou && x.Group < groupLoading {
			r.cached = x
		}
	}
}

func (p *panel) saveCache() {
	c := panelCache{Version: panelCacheVersion, Lang: lang(), Rows: map[string]*panelCached{}}
	for k, r := range p.rows {
		x := r.cached
		if r.live != nil {
			g, text := r.classify()
			// 缓存行不触发“做完了”“停住”。
			switch g {
			case groupDone:
				g = groupIdle
			case groupStalled:
				g = groupBusy
			}
			x = &panelCached{Group: g, Text: text, Running: r.running()}
			for _, chip := range r.chips() {
				x.Chips = append(x.Chips, struct {
					Key  string `json:"key"`
					Mark string `json:"mark"`
					Code string `json:"code"`
				}{chip.key, chip.mark, chip.code})
			}
		}
		if x != nil {
			c.Rows[k.runtime+"/"+k.id] = x
		}
	}
	b, err := json.Marshal(c)
	if err != nil || string(b) == p.saved || mkdirSecure(filepath.Dir(p.cachePath())) != nil {
		return
	}
	if writeAtomic(p.cachePath(), b) == nil {
		p.saved = string(b)
	}
}

// showingCache 报告画面上是否还有没核过的缓存行。
func (p *panel) showingCache() bool {
	for _, r := range p.rows {
		if r.live == nil && r.cached != nil && !r.confirmed {
			return true
		}
	}
	return false
}
