package main

// 投递当场被 hook 拦下时补按一次回车（#289）：Claude 把被拒的正文折叠留在收件人输入框里，原样未动时
// 按回车就是重新提交。只在原发送进程里做一次，不清空、不重新粘贴；任何一项对不上都不按。

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// 包级变量以便测试缩短或插入现场改动。
var (
	// hookPressDelay 是补按前在门外等的时间：瞬时的拦截这段时间里多半已经过去。
	hookPressDelay = 10 * time.Second
	// hookPressLimit 限定定位、查状态、读屏、按键这一串宿主调用。
	hookPressLimit = 5 * time.Second
	// hookPartialWait 是记录末行写到一半时再读一次前的等待。
	hookPartialWait  = 200 * time.Millisecond
	hookPartialPause = func() { sleepFor(hookPartialWait) }
)

type hookPress struct {
	key      string // 收件人成员键
	base     Ident
	sender   *Ident    // 实际投递人在投递开始时的身份；缺失就不按
	before   hookProbe // 粘贴前的记录位置
	lines    int       // 本次正文的换行数
	deadline time.Time // 墙上时间：睡眠跨过它就不按
}

func (p hookPress) expired() bool { return !time.Now().Round(0).Before(p.deadline) }

// limited 返回一串宿主调用用的副本：最多 hookPressLimit，且不越过截止。
func (p hookPress) limited(rx rex.Runtime) rex.Runtime {
	by := time.Now().Add(hookPressLimit)
	if p.deadline.Before(by) {
		by = p.deadline
	}
	return rx.WithDeadline(by)
}

// settleRejected 是首次拒绝之后唯一的结论出口：能补按就补按一次，按没按都从粘贴前的位置核到记录末尾。
// 调用时台账仍是在途。
func (a *app) settleRejected(t *Team, sub string, m *message, p hookPress) (delivery, note string) {
	return a.settlePress(p, a.pressOnce(t, sub, m, p))
}

// settlePress 按有没有补按过，从粘贴前的位置核记录。
func (a *app) settlePress(p hookPress, pressed bool) (delivery, note string) {
	rejections := 1
	if pressed {
		// 只认按键之后新增的一次拒绝：旧的那次证明不了这一按的结果。
		rejections = 2
		for !a.interrupted() && !p.expired() {
			if accepted, blocked, state := p.before.tally(); accepted || state == recordClean && blocked >= rejections {
				break
			}
			sleepFor(100 * time.Millisecond)
		}
	}
	accepted, blocked, state := p.before.tally()
	if !accepted && state == recordPartial {
		hookPartialPause()
		accepted, blocked, state = p.before.tally()
	}
	switch {
	case accepted:
		return "SENT", ""
	case state != recordClean || blocked < rejections:
		return "UNKNOWN", "evidence_lost"
	}
	return "NOT_SENT", noteHookBlocked
}

// pressOnce 立刻取残留指纹，在门外等过之后进门复核并按键；返回是否按了。
func (a *app) pressOnce(t *Team, sub string, m *message, p hookPress) bool {
	if p.sender == nil {
		return false
	}
	return a.pressResidue(p, func(rx rex.Runtime, row string) bool { return a.pressIfUnchanged(rx, t, sub, m, p, row) })
}

// pressResidue 认出残留、在门外等过之后进门，由 press 复核并按键。只有 Rex 能补按。
func (a *app) pressResidue(p hookPress, verified func(rex.Runtime, string) bool) bool {
	rx, ok := a.rt.(rex.Runtime)
	if !ok {
		return false
	}
	row, ok := residueRow(p.limited(rx), p.base, p.lines)
	// 读屏花掉的时间也算：剩下放不下等待就不按。
	if !ok || time.Until(p.deadline) <= hookPressDelay {
		return false
	}
	a.pause(hookPressDelay)
	stop := func() bool { return a.interrupted() || p.expired() }
	pressed := false
	press := func() {
		if !stop() {
			pressed = verified(rx, row)
		}
	}
	if !stop() && a.withInputGate(p.base, press) == "input_busy" && !stop() {
		a.pause(min(time.Second, time.Until(p.deadline)))
		if !stop() {
			a.withInputGate(p.base, press)
		}
	}
	return pressed
}

// pressIfUnchanged 须在收件人的输入门内调用：全部条件成立才按一次回车。
func (a *app) pressIfUnchanged(rx rex.Runtime, t *Team, sub string, m *message, p hookPress, row string) bool {
	cur, err := a.st.load(t.TeamID)
	if err != nil {
		return false
	}
	r, sender := cur.role(p.key), cur.role(cmp.Or(m.Via, m.From))
	if r == nil || sender == nil || !r.deliverable() || !sender.deliverable() || r.Rest != nil || sender.Rest != nil ||
		r.Identity == nil || sender.Identity == nil || m.Target == nil || !rosterMatches(*m.Target, *r.Identity) ||
		!rosterMatches(*p.sender, *sender.Identity) || m.Via == "" && m.Sender != nil && !rosterMatches(*m.Sender, *sender.Identity) {
		return false
	}
	rows, problem := readLedgerChecked(sub)
	var last *message
	for i := range rows {
		if rows[i].Req == m.Req {
			last = &rows[i]
		}
	}
	if problem != (ledgerProblem{}) || last == nil || last.Delivery != "UNKNOWN" || last.Note != "in-flight" || last.To != m.To ||
		!requestLive(rows, *m) || settledAway(rows, m.Req) || answered(rows, *m) || !readableFile(m.File) {
		return false
	}
	if accepted, blocked, state := p.before.tally(); accepted || state != recordClean || blocked != 1 {
		return false
	}
	// 同一次定位：查到的、读到的和按下的是同一个 block。
	pinned := p.limited(rx).Memoized()
	from, ok := pinned.Agent(a.addr(sender))
	if id := identOf(from); !ok || !id.complete() || id.PaneID != string(sender.Pane) || !sameIdent(id, *p.sender) {
		return false
	}
	return a.pressHeld(pinned, p, r, row, func() bool {
		// 接回后补投的回车也是一次输入：记录、正文和三条身份链按最新状态再核一次。
		if a.queued == nil {
			return true
		}
		why, drop := a.queuedRefusal(sub, *a.queued, m, true)
		if drop {
			a.dropQueued(*a.queued)
		}
		return why == ""
	})
}

// pressHeld 复核收件人和输入框，全部成立才按一次回车。
func (a *app) pressHeld(pinned rex.Runtime, p hookPress, r *Role, row string, last func() bool) bool {
	o, ok := pinned.Agent(p.base.PaneID)
	if !ok {
		return false
	}
	now := identOf(o)
	if !sameIdent(now, p.base) || !acceptsInput(o.Status, shellIdle(r, o, p.base, nil)) {
		return false
	}
	screen, enter, ok := pinned.Hold(p.base.PaneID)
	if !ok {
		return false
	}
	seen, ok := screen()
	if !ok || composerCompare(p.base.Kind, seen, row) != composerSame {
		return false
	}
	if !last() {
		return false
	}
	restHook("press-checked")
	// 紧挨着回车查：复核期间收到停止信号或到期就不按。
	if a.interrupted() || p.expired() {
		return false
	}
	// 回车命令失败也可能已经送到：按记录结算。
	enter()
	return true
}

// recordState 是粘贴前位置之后那段记录能不能拿来下结论。
type recordState int

const (
	recordClean   recordState = iota
	recordPartial             // 只差末行没写完
	recordBroken              // 读不了、被换掉或截短，或混进了别的输入
)

// tally 读提交前位置到记录末尾：本条是否已被接收、被拒了几次、记录是否可信。
func (p hookProbe) tally() (accepted bool, blocked int, state recordState) {
	f, err := os.Open(p.path)
	if err != nil {
		return false, 0, recordBroken
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !os.SameFile(p.info, st) || st.Size() < p.off {
		return false, 0, recordBroken
	}
	in := bufio.NewReaderSize(io.NewSectionReader(f, p.off, st.Size()-p.off), 64<<10)
	for {
		line, n, err := readRecordLine(in)
		if err != nil {
			switch {
			case !errors.Is(err, io.EOF):
				state = recordBroken
			case n > 0 && state == recordClean:
				state = recordPartial
			}
			return accepted, blocked, state
		}
		switch mine, refused, other := p.own(line); {
		case mine && refused:
			blocked++
		case mine:
			accepted = true
		case other || otherInput(line):
			state = recordBroken
		}
	}
}

// otherInput 认记录里本条以外的一次输入：被 hook 拒绝的别的文字，或带任何非工具结果内容的用户行。
// 解析不了的行按认不出处理；元信息与子代理内部的行不算。
func otherInput(line []byte) bool {
	var v struct {
		Type      string `json:"type"`
		Meta      bool   `json:"isMeta"`
		Sidechain bool   `json:"isSidechain"`
		Ending    *struct {
			Ending *struct {
				Kind string `json:"kind"`
			} `json:"ending"`
		} `json:"promptSubmitEnding"`
		Message *struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &v) != nil {
		return true
	}
	switch {
	case v.Meta || v.Sidechain:
		return false
	case v.Type == "system":
		return v.Ending != nil && v.Ending.Ending != nil && v.Ending.Ending.Kind == "blocked_by_hook"
	case v.Type != "user" || v.Message == nil:
		return false
	}
	var parts []struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(v.Message.Content, &parts) != nil {
		return true // 字符串内容是键入的文字
	}
	return slices.ContainsFunc(parts, func(x struct {
		Type string `json:"type"`
	}) bool {
		return x.Type != "tool_result"
	})
}

var residueRe = regexp.MustCompile("^❯\u00a0\\[Pasted text #[0-9]+ \\+([0-9]+) lines\\] $")

// composerState 是输入框相对指纹的状态。
type composerState int

const (
	composerUnreadable composerState = iota // 这一刻判断不了：滚动、对话框、读不到
	composerSame
	composerDiffers
)

// residueRow 认出“整个输入框就是一个折叠占位符、光标在末尾”的那一行；lines 是本次正文的换行数。
func residueRow(host runtime.Host, id Ident, lines int) (string, bool) {
	screen, ok := host.Screen(id.PaneID, true)
	if !ok {
		return "", false
	}
	for _, row := range strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n") {
		x := residueRe.FindStringSubmatch(composerSGR.ReplaceAllString(row, ""))
		if x != nil && x[1] == strconv.Itoa(lines) && composerCompare(id.Kind, screen, row) == composerSame {
			return row, true
		}
	}
	return "", false
}

// composerCompare 把指纹行换成空输入行后须通过空输入框判定，借此限定边框、单行与状态栏。
func composerCompare(kind, screen, want string) composerState {
	rows := strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n")
	plain := func(i int) string { return composerSGR.ReplaceAllString(rows[i], "") }
	if awaitingUser(kind, screen) {
		return composerUnreadable
	}
	for i := len(rows) - 2; i >= 1; i-- {
		border := editorBorder.MatchString(plain(i-1)) || claudeNamedBorder.MatchString(plain(i-1))
		if !border || !strings.HasPrefix(plain(i), "❯\u00a0") {
			continue
		}
		if rows[i] != want {
			return composerDiffers
		}
		if !strings.HasSuffix(want, "\x1b[7m \x1b[0m") {
			return composerUnreadable
		}
		rows[i] = "❯\u00a0"
		switch {
		case emptyComposer(kind, strings.Join(rows, "\n")):
			return composerSame
		case editorBorder.MatchString(plain(i + 1)):
			return composerUnreadable
		}
		return composerDiffers // 下面还有输入行
	}
	return composerUnreadable
}
