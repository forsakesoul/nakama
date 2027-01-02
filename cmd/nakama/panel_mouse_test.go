package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// 解码：事件按原顺序交出；鼠标序列无论怎么切、超时或坏掉，都不会变成 Esc 或文字。
func TestPanelMouseDecode(t *testing.T) {
	now := time.Unix(1000, 0)
	swap(t, &panelNow, func() time.Time { return now })
	press, release := evMouse+"0;12;3M", evMouse+"0;12;3m"
	decode := func(chunks ...string) []string {
		var d mouseDiscard
		var pending []byte
		var out []string
		for _, c := range chunks {
			// 空串是一次读超时。
			keys, rest := splitInput(append(pending, c...), c == "", &d)
			out, pending = append(out, keys...), rest
		}
		return out
	}
	one := "\x1b[<0;12;3M"
	var bytes []string
	for _, c := range []byte(one) {
		bytes = append(bytes, string([]byte{c}))
	}
	for name, c := range map[string]struct {
		in   []string
		want []string
	}{
		"整段":           {[]string{one + "\x1b[<0;12;3m"}, []string{press, release}},
		"逐字节":          {bytes, []string{press}},
		"滚轮":           {[]string{"\x1b[<64;1;1M\x1b[<65;1;1M"}, []string{evMouse + "64;1;1M", evMouse + "65;1;1M"}},
		"和按键同批":        {[]string{"中\x1b[A" + one + "\x1b[Bm"}, []string{"中", "up", press, "down", "m"}},
		"焦点":           {[]string{"\x1b[I\x1b[O"}, []string{evFocusIn, evFocusOut}},
		"SS3 不是焦点":     {[]string{"\x1bOA"}, []string{"up"}},
		"右键":           {[]string{"\x1b[<2;12;3M"}, []string{evBad}},
		"带修饰键":         {[]string{"\x1b[<4;12;3M"}, []string{evBad}},
		"拖动":           {[]string{"\x1b[<32;12;3M"}, []string{evBad}},
		"滚轮松开":         {[]string{"\x1b[<64;1;1m"}, []string{evBad}},
		"坐标为零":         {[]string{"\x1b[<0;0;3M"}, []string{evBad}},
		"字段太多":         {[]string{"\x1b[<0;1;2;3M"}, []string{evBad}},
		"坐标过长":         {[]string{"\x1b[<0;123456;3M"}, []string{evBad}},
		"ESC [ 后超时接按键": {[]string{"\x1b[", "", "q"}, []string{evBad, "q"}},
		"坏字节":          {[]string{"\x1b[<0;x;3Mq"}, []string{evBad, "q"}},
		"坐标里混进确认键":     {[]string{"\x1b[<0;y;3M"}, []string{evBad}},
		"坏字节分几次到":      {[]string{"\x1b[<0;y", "q", ";y", "3M", "y"}, []string{evBad, "y"}},
		"超长":           {[]string{"\x1b[<" + strings.Repeat("1", 60) + "M", "q"}, []string{evBad, "q"}},
		"超长分多段":        {[]string{"\x1b[<", strings.Repeat("1", 30), strings.Repeat(";", 30), strings.Repeat("y", 30), "qMq"}, []string{evBad, "q"}},
		"坏包后接 Esc":     {[]string{"\x1b[<0;1\x1b", ""}, []string{evBad, "esc"}},
		"丢弃中又来好序列":     {[]string{"\x1b[<x", one}, []string{evBad, press}},
		"单独 Esc":       {[]string{"\x1b", ""}, []string{"esc"}},
		"Esc 后的无关输入":   {[]string{"\x1b", "", "q[<"}, []string{"esc", "q", "[", "<"}},
		"Esc 后 [ 接别的":  {[]string{"\x1b", "", "[x[<"}, []string{"esc", "[", "x", "[", "<"}},
		"[ 停过之后接别的":    {[]string{"\x1b", "", "[", "", "x", "<"}, []string{"esc", "[", "x", "<"}},
		"连按 Esc 再方向键":  {[]string{"\x1b\x1b", "", "\x1b", "", "\x1b[A"}, []string{"esc", "esc", "esc", "up"}},
		"丢弃中按 Ctrl-C":  {[]string{"\x1b[<0;y", "y\x03", "q"}, []string{evBad, "ctrl-c", "q"}},
		"收到一半按 Ctrl-C": {[]string{"\x1b[<0;1\x03"}, []string{evBad, "ctrl-c"}},
		"Esc 夹在鼠标前后":   {[]string{"\x1b\x1b[<0;12;3M\x1b", ""}, []string{"esc", press, "esc"}},
		"残尾之后接着正常按键序列": {[]string{"\x1b[<0;1", "", "\x1b[B"}, []string{evBad, "down"}},
	} {
		eq(t, fmt.Sprintf("%q", decode(c.in...)), fmt.Sprintf("%q", c.want), name)
	}
	// Esc 之后隔得久了，[< 就是普通输入。
	var late mouseDiscard
	splitInput([]byte("\x1b"), true, &late)
	now = now.Add(panelMouseQuiet)
	typed, _ := splitInput([]byte("[<"), false, &late)
	eq(t, fmt.Sprint(typed), "[[ <]", "过期后照常")

	// 静默够久就恢复；还在陆续到的残尾每来一次都续上。
	var d mouseDiscard
	splitInput([]byte("\x1b[<0;1"), true, &d)
	for range 3 {
		now = now.Add(panelMouseQuiet - time.Millisecond)
		keys, _ := splitInput([]byte("y"), false, &d)
		eq(t, len(keys), 0, "没静默够")
	}
	now = now.Add(panelMouseQuiet)
	keys, _ := splitInput([]byte("1"), false, &d)
	eq(t, fmt.Sprint(keys), "[1]", "静默过后照常")
}

// splitRun 按给定断点和间隔把输入交给解码器，假时钟；时刻与事件记在 got 里。
type splitRun struct {
	now     time.Time
	d       mouseDiscard
	pending []byte
	got     []timedKey
	from    time.Time
}

type timedKey struct {
	at  time.Duration
	key string
}

const splitShort = 100 * time.Millisecond // 半截序列的读超时

var splitGaps = []time.Duration{10 * time.Millisecond, 120 * time.Millisecond, 990 * time.Millisecond}

func newSplitRun(t *testing.T) *splitRun {
	r := &splitRun{now: time.Unix(1000, 0)}
	r.from = r.now
	swap(t, &panelNow, func() time.Time { return r.now })
	return r
}

func (r *splitRun) reset() {
	*r = splitRun{now: r.from, from: r.from}
}

func (r *splitRun) feed(b string, flush bool) {
	var keys []string
	keys, r.pending = splitInput(append(r.pending, b...), flush, &r.d)
	for _, k := range keys {
		r.got = append(r.got, timedKey{r.now.Sub(r.from), k})
	}
}

// wait 过 gap：手里有半截序列时，读会在 splitShort 后超时一次。
func (r *splitRun) wait(gap time.Duration) {
	if len(r.pending) > 0 && gap >= splitShort {
		r.now = r.now.Add(splitShort)
		gap -= splitShort
		r.feed("", true)
	}
	r.now = r.now.Add(gap)
}

func (r *splitRun) packet(seq string, cuts []int, after []time.Duration) {
	from := 0
	for i, cut := range cuts {
		r.feed(seq[from:cut], false)
		r.wait(after[i])
		from = cut
	}
	r.feed(seq[from:], false)
}

func (r *splitRun) keys() (out []string) {
	for _, k := range r.got {
		out = append(out, k.key)
	}
	return out
}

// brokenWant 是一个序列按这样断开后应当交出的事件，由第一次超时落在哪里决定。
func brokenWant(seq string, cuts []int, after []time.Duration) []string {
	long := slices.IndexFunc(after, func(g time.Duration) bool { return g >= splitShort })
	switch {
	case long < 0 && !strings.ContainsAny(seq, "qy"):
		return []string{evMouse + seq[3:]} // 没真正断开的好序列是点击
	case long < 0 || cuts[long] > 2:
		return []string{evBad}
	case cuts[long] == 2:
		return []string{evBad, evBad} // 超时的 ESC [ 一个，认出迟到的 < 一个
	}
	// 只发出了 ESC：它照常是 Esc；紧跟着单独停住的 [ 照常还原。
	if long+1 < len(cuts) && cuts[long+1] == 2 && after[long+1] >= splitShort {
		return []string{"esc", "[", evBad}
	}
	return []string{"esc", evBad}
}

// 鼠标序列在任意一处或相邻两处断开：事件逐个对得上，包尾之后马上按的键和静默过后的键都照常。
func TestPanelMouseBrokenAnywhere(t *testing.T) {
	r := newSplitRun(t)
	check := func(seq string, cuts []int, after []time.Duration) {
		t.Helper()
		name := fmt.Sprintf("%q 断在 %v 隔 %v", seq, cuts, after)
		want := append(brokenWant(seq, cuts, after), "q")
		r.reset()
		r.packet(seq, cuts, after)
		r.feed("q", false)
		eq(t, fmt.Sprintf("%q", r.keys()), fmt.Sprintf("%q", want), name)
		r.got = nil
		r.wait(2 * panelMouseQuiet)
		r.feed("q", false)
		eq(t, fmt.Sprintf("%q", r.keys()), `["q"]`, name+"，静默过后")
	}
	for _, seq := range []string{"\x1b[<0;12;3M", "\x1b[<0;12;3m", "\x1b[<0;q;3M", "\x1b[<0;y;3M"} {
		for i := 1; i < len(seq); i++ {
			for _, a := range splitGaps {
				check(seq, []int{i}, []time.Duration{a})
				if i+1 < len(seq) {
					for _, b := range splitGaps {
						check(seq, []int{i, i + 1}, []time.Duration{a, b})
					}
				}
			}
		}
	}
}

// 一次单击的按下、松开两个包各自任意断开：一路走到 Esc 到期也不退出、不执行动作。
func TestPanelBrokenClickNeverQuits(t *testing.T) {
	// 点在标题行行首，那里没有可点目标。
	const press, release = "\x1b[<0;1;1M", "\x1b[<0;1;1m"
	type split struct {
		cuts  []int
		after []time.Duration
	}
	splits := []split{{}}
	for i := 1; i < len(press); i++ {
		for _, a := range splitGaps {
			splits = append(splits, split{[]int{i}, []time.Duration{a}})
		}
	}
	// 事件与时刻相同的只在面板上跑一次。
	traces := map[string][]timedKey{}
	r := newSplitRun(t)
	for _, a := range splits {
		for _, b := range splits {
			for _, between := range append([]time.Duration{0}, splitGaps...) {
				r.reset()
				r.packet(press, a.cuts, a.after)
				r.wait(between)
				r.packet(release, b.cuts, b.after)
				traces[fmt.Sprint(r.got)] = r.got
			}
		}
	}
	modes := map[string]struct {
		open    []string
		allowed []panelMode
	}{
		"列表":    {nil, []panelMode{modeList}},
		"搜索":    {[]string{"/", "r"}, []panelMode{modeSearch, modeList}},
		"归档确认":  {[]string{"a"}, []panelMode{modeConfirm, modeList}},
		"按过管理后": {[]string{"m"}, []panelMode{modeList}},
	}
	for mode, c := range modes {
		twice := 0
		for name, trace := range traces {
			m := newMousePanel(t, 120, 40)
			if mode == "按过管理后" {
				m.dir = residentDir(t.TempDir())
			}
			for _, k := range c.open {
				m.key(k)
			}
			// 确认搜索框、确认框真的打开了，回放才有意义。
			eq(t, m.mode, c.allowed[0], mode)
			m.frame()
			m.now = m.now.Add(panelSettle)
			base := m.now
			expire := func(until time.Time) {
				if at := m.escDeadline(); !at.IsZero() && !until.Before(at) {
					m.now = at
					m.expireEsc()
				}
			}
			escs := 0
			for _, e := range trace {
				expire(base.Add(e.at))
				m.now = base.Add(e.at)
				if strings.HasPrefix(e.key, "\x00") {
					m.pointer(e.key)
				} else {
					if e.key == "esc" {
						escs++
					}
					m.key(e.key)
				}
			}
			for range 3 {
				expire(m.now.Add(time.Hour))
			}
			if escs == 2 {
				twice++
			}
			if m.quit || m.busy || m.mouse.fired || !slices.Contains(c.allowed, m.mode) {
				t.Errorf("%s %s：quit=%v busy=%v fired=%v mode=%v", mode, name, m.quit, m.busy, m.mouse.fired, m.mode)
			}
		}
		if twice == 0 {
			t.Errorf("%s：没有覆盖到两次 Esc", mode)
		}
	}
	// 真按两次 Esc 仍然退出。
	m := newMousePanel(t, 120, 40)
	m.key("esc")
	m.now = m.now.Add(panelEscMerge)
	m.key("esc")
	m.now = m.now.Add(panelEscSettle)
	m.expireEsc()
	eq(t, m.quit, true, "双 Esc 退出不变")
}

// 第一个 ESC 后断开的鼠标序列：Esc 照常生效，后面的部分不退出、不按任何键。
func TestPanelSplitMouseAfterEsc(t *testing.T) {
	for _, tail := range []string{"[<0;12;3m", "[<0;q;3M", "[<0;y;3M", "[<0;1;1a"} {
		m := newMousePanel(t, 120, 40)
		m.key("a")
		m.frame()
		m.now = m.now.Add(panelSettle)
		var got []string
		var pending []byte
		for _, c := range []string{"\x1b", "", tail} {
			var keys []string
			keys, pending = splitInput(append(pending, c...), c == "", &m.discard)
			got = append(got, keys...)
		}
		eq(t, fmt.Sprintf("%q", got), fmt.Sprintf("%q", []string{"esc", evBad}), tail)
		for _, k := range got {
			if strings.HasPrefix(k, "\x00") {
				m.pointer(k)
			} else {
				m.key(k)
			}
		}
		eq(t, m.mode, modeList, "Esc 取消确认框 "+tail)
		eq(t, m.busy || m.quit, false, "没有执行 "+tail)
	}
}

// 坏序列在确认框和搜索框打开时也不确认、不退出、不变成文字。
func TestPanelBadMouseIsNeverAKey(t *testing.T) {
	bad := [][]string{
		{"\x1b[<0;y;3M"}, {"\x1b[<0;q;3M"}, {"\x1b[<0;1", "", "2;yM"}, {"\x1b[", "", "<0;y;3M"},
		{"\x1b[<" + strings.Repeat("1", 60), "yqM"},
	}
	feed := func(m *mousePanel, chunks []string) {
		var pending []byte
		for _, c := range chunks {
			var keys []string
			keys, pending = splitInput(append(pending, c...), c == "", &m.discard)
			for _, k := range keys {
				if strings.HasPrefix(k, "\x00") {
					m.pointer(k)
				} else {
					m.key(k)
				}
			}
		}
	}
	for _, chunks := range bad {
		name := fmt.Sprintf("%q", chunks)
		m := newMousePanel(t, 120, 40)
		m.key("a")
		m.frame()
		m.now = m.now.Add(panelSettle)
		feed(m, chunks)
		eq(t, m.mode, modeConfirm, "确认框还在 "+name)
		eq(t, m.busy || m.quit, false, "没有执行 "+name)

		m = newMousePanel(t, 120, 40)
		m.key("/")
		m.key("r")
		m.frame()
		feed(m, chunks)
		eq(t, m.mode, modeSearch, "还在搜索 "+name)
		eq(t, m.search, "r", "没有变成文字 "+name)
	}
}

// mousePanel 是打开了鼠标的 detailPanel，frame 当作画面已经写到终端。
type mousePanel struct {
	*panel
	t            *testing.T
	cols, height int
	lines        []string
	now          time.Time
}

func newMousePanel(t *testing.T, cols, rows int) *mousePanel {
	p, _, _ := detailPanel(t)
	m := &mousePanel{panel: p, t: t, cols: cols, height: rows, now: panelNow()}
	swap(t, &panelNow, func() time.Time { return m.now })
	p.mouse.on = true
	m.frame()
	return m
}

func (m *mousePanel) frame() {
	m.mouse.targets, m.mouse.nums = m.mouse.targets[:0], m.mouse.nums[:0]
	lines, zones, seen := m.mouse.resolve(m.render(m.cols, m.height))
	m.lines = lines
	m.mouse.commit(zones, seen)
}

func (m *mousePanel) plain() string {
	return panelEscapes.ReplaceAllString(strings.Join(m.lines, "\n"), "")
}

// find 返回第一处 text 的屏幕坐标（从 1 起），只在含 line 的行里找。
func (m *mousePanel) find(line, text string) (x, y int) {
	m.t.Helper()
	for i, l := range m.lines {
		l = panelEscapes.ReplaceAllString(l, "")
		if before, _, ok := strings.Cut(l, text); ok && strings.Contains(l, line) {
			return textWidth(before) + 1, i + 1
		}
	}
	m.t.Fatalf("画面里没有 %q / %q：\n%s", line, text, m.plain())
	return 0, 0
}

func (m *mousePanel) send(button, x, y int, final string) {
	m.mouse.fired = false
	m.pointer(fmt.Sprintf("%s%d;%d;%d%s", evMouse, button, x, y, final))
}

func (m *mousePanel) click(line, text string) {
	x, y := m.find(line, text)
	m.send(0, x, y, "M")
	m.send(0, x, y, "m")
}

func (m *mousePanel) targetAt(line, text string) hitTarget {
	m.t.Helper()
	x, y := m.find(line, text)
	if t := m.mouse.at(x-1, y-1); t != nil {
		return t.target
	}
	return hitTarget{}
}

// below 是含 line 的那一行的下一行里 text 的坐标：两行一项的成员在第二行。
func (m *mousePanel) below(line, text string) (x, y int) {
	m.t.Helper()
	_, y = m.find(line, line)
	if before, _, ok := strings.Cut(panelEscapes.ReplaceAllString(m.lines[y], ""), text); ok {
		return textWidth(before) + 1, y + 1
	}
	m.t.Fatalf("%q 的下一行没有 %q：\n%s", line, text, m.plain())
	return 0, 0
}

// 点到的是画面上那一处：项目名、成员、行内其他地方、底色块、行末打开块。
func TestPanelClickTargets(t *testing.T) {
	m := newMousePanel(t, 120, 40)
	relay := panelKey{"rex", "b1"}
	eq(t, m.targetAt("relay", "relay").kind, hitTeam, "项目名")
	x, y := m.below("relay", "W1")
	eq(t, m.mouse.at(x-1, y-1).target.sel, panelSel{key: relay, member: "W1"}, "第二行的成员编号")
	eq(t, m.targetAt("relay", "面板支持").kind, hitRow, "任务列只选中")
	x, y = m.below("relay", "回车 打开")
	eq(t, m.mouse.at(x-1, y-1).target, hitTarget{kind: hitKey, sel: m.sel, key: "enter", seen: m.rows[relay].printFor("enter", m.sel)}, "第二行末的打开块")
	eq(t, m.targetAt("q 退出", "q 退出").key, "q", "底部按键")
	eq(t, m.targetAt("a 归档", "→ 成员").key, "right", "方向键")
	eq(t, m.targetAt("Nakama", "/ 搜索").key, "/", "搜索")
	eq(t, m.targetAt("你发给它", "你发给它").kind, hitKind(0), "表头不能点")

	var other panelSel
	for _, s := range m.selectable() {
		if s.key != relay && !s.more {
			other = s
			break
		}
	}
	name := clean(m.rows[other.key].disk.project)
	_, y = m.find(name, name)
	m.send(0, 119, y, "M")
	m.send(0, 119, y, "m")
	eq(t, m.sel, other, "点行内空白只选中")
	eq(t, m.mouse.fired || m.busy, false, "没有执行动作")
	m.frame()

	m.click("relay", "面板支持")
	eq(t, m.sel, panelSel{key: relay}, "点回来")
	m.frame()
	// 假面板没有宿主：占着 busy，回车走到 act 为止。
	m.busy = true
	x, y = m.below("relay", "W1")
	m.send(0, x, y, "M")
	m.send(0, x, y, "m")
	eq(t, m.sel, panelSel{key: relay, member: "W1"}, "选中成员")
	eq(t, m.rows[relay].expanded && m.mouse.fired, true, "进成员视图并按回车前往")

	m = newMousePanel(t, 120, 40)
	m.click("q 退出", "? 帮助")
	eq(t, m.mode, modeHelp, "底色块等于按键")
	m = newMousePanel(t, 120, 40)
	m.click("a 归档", "a 归档")
	eq(t, m.mode, modeConfirm, "归档仍要确认")
	m.frame()
	eq(t, len(m.mouse.zones), 0, "确认框里没有可点的东西")
}

// 对不上就不动作：保护期、失焦、按下和松开不在一处、画面换了、状态变了、改名与选设备、搜索。
func TestPanelClickGuards(t *testing.T) {
	quit := func(m *mousePanel) (x, y int) { return m.find("q 退出", "q 退出") }
	press := func(m *mousePanel, x, y int) { m.send(0, x, y, "M") }
	release := func(m *mousePanel, x, y int) { m.send(0, x, y, "m") }
	for name, run := range map[string]func(m *mousePanel){
		"刚得到焦点": func(m *mousePanel) {
			x, y := quit(m)
			m.pointer(evFocusIn)
			m.now = m.now.Add(panelClickGuard - time.Millisecond)
			press(m, x, y)
			release(m, x, y)
		},
		"保护期里按下、过后松开": func(m *mousePanel) {
			x, y := quit(m)
			m.shield()
			press(m, x, y)
			m.now = m.now.Add(time.Second)
			release(m, x, y)
		},
		"按住时失焦": func(m *mousePanel) {
			x, y := quit(m)
			press(m, x, y)
			m.pointer(evFocusOut)
			release(m, x, y)
		},
		"按住时来了坏序列": func(m *mousePanel) {
			x, y := quit(m)
			press(m, x, y)
			m.pointer(evBad)
			release(m, x, y)
		},
		"按住时按了键": func(m *mousePanel) {
			x, y := quit(m)
			press(m, x, y)
			m.key("down")
			release(m, x, y)
		},
		"行末打开块按下、底栏打开块松开": func(m *mousePanel) {
			x, y := m.below("relay", "回车 打开")
			press(m, x, y)
			x, y = m.find("a 归档", "回车 打开")
			release(m, x, y)
		},
		"列表里的成员按下、详情里同一成员松开": func(m *mousePanel) {
			x, y := m.below("relay", "W1")
			press(m, x, y)
			x, y = m.find("W1  Claude", "W1  Claude")
			eq(t, m.mouse.at(x-1, y-1).target.sel, panelSel{key: panelKey{"rex", "b1"}, member: "W1"}, "同一目标")
			release(m, x, y)
		},
		"换成同组另一个成员，底部动作不落到它身上": func(m *mousePanel) {
			x, y := m.find("a 归档", "a 归档")
			press(m, x, y)
			m.sel = panelSel{key: panelKey{"rex", "b1"}, member: "W1"}
			release(m, x, y)
		},
		"拖到别处松开": func(m *mousePanel) {
			x, y := quit(m)
			press(m, x, y)
			release(m, 1, 1)
		},
		"只有松开": func(m *mousePanel) {
			x, y := quit(m)
			release(m, x, y)
		},
		"按住时画面换了": func(m *mousePanel) {
			x, y := quit(m)
			press(m, x, y)
			m.cols = 100
			m.frame()
			release(m, x, y)
		},
		"改名中": func(m *mousePanel) {
			x, y := quit(m)
			m.mode = modeRename
			press(m, x, y)
			release(m, x, y)
		},
		"选设备中": func(m *mousePanel) {
			x, y := quit(m)
			m.mode = modeClient
			press(m, x, y)
			release(m, x, y)
		},
		"选中项换了，底部动作不落到别处": func(m *mousePanel) {
			x, y := m.find("a 归档", "a 归档")
			press(m, x, y)
			m.sel = m.selectable()[0]
			release(m, x, y)
		},
		"编组状态变了": func(m *mousePanel) {
			x, y := m.find("relay", "relay")
			press(m, x, y)
			team := *m.rows[panelKey{"rex", "b1"}].disk.team
			team.TeamRev++
			m.rows[panelKey{"rex", "b1"}].disk.team = &team
			release(m, x, y)
		},
		"编组被过滤掉": func(m *mousePanel) {
			x, y := m.find("relay", "relay")
			press(m, x, y)
			m.search = "没有这个编组"
			release(m, x, y)
		},
	} {
		m := newMousePanel(t, 120, 40)
		run(m)
		eq(t, m.quit || m.busy || m.mouse.fired || m.mode == modeConfirm, false, name)
	}
	m := newMousePanel(t, 120, 40)
	m.shield()
	m.now = m.now.Add(panelClickGuard)
	m.click("q 退出", "q 退出")
	eq(t, m.quit, true, "保护期过后照常")

	// 滚轮等于上下键；保护期里丢掉。
	m = newMousePanel(t, 120, 40)
	all := m.selectable()
	i := slices.Index(all, m.sel)
	m.send(65, 1, 1, "M")
	eq(t, m.sel, all[min(i+1, len(all)-1)], "滚轮向下")
	m.send(64, 1, 1, "M")
	eq(t, m.sel, all[i], "滚轮向上")
	m.shield()
	m.send(65, 1, 1, "M")
	eq(t, m.sel, all[i], "保护期里不滚")

	// 搜索时只有行能点，点了结束输入。
	m = newMousePanel(t, 120, 40)
	m.key("/")
	m.key("r")
	m.frame()
	eq(t, slices.ContainsFunc(m.mouse.zones, func(z hitZone) bool { return z.target.kind == hitKey }), false, "搜索时没有按键块")
	x, y := m.find("relay", "面板支持")
	press(m, x, y)
	release(m, x, y)
	eq(t, m.mode, modeList, "点行结束输入")
	eq(t, m.search, "r", "过滤保留，鼠标没有变成文字")

	// 一批输入里执行过一次点击，其余丢掉。成员点完仍在列表，滚轮不丢的话光标会动。
	m = newMousePanel(t, 120, 40)
	m.busy = true
	x, y = m.below("relay", "W1")
	press(m, x, y)
	m.pointer(fmt.Sprintf("%s0;%d;%dm", evMouse, x, y))
	clicked := m.sel
	m.pointer(evMouse + "65;1;1M")
	eq(t, m.sel, clicked, "后续滚轮不生效")
	eq(t, clicked.member, "W1", "点到了成员")

	// 按下就撤掉“再按一次 Esc”。
	m = newMousePanel(t, 120, 40)
	m.key("esc")
	for m.escape.first.IsZero() {
		m.now = m.now.Add(time.Second)
		m.key("esc")
	}
	press(m, 1, 1)
	eq(t, m.escape.first.IsZero(), true, "撤掉待退")
}

// 各宽度、语言、颜色下：不超宽，目标落在画出来的字上，无颜色用方括号，哑终端纯文本。
func TestPanelClickLayouts(t *testing.T) {
	for _, lang := range []string{"zh", "en"} {
		for _, cols := range []int{120, 80, 44} {
			for _, style := range []string{"color", "nocolor", "dumb"} {
				name := fmt.Sprintf("%s-%d-%s", lang, cols, style)
				t.Run(name, func(t *testing.T) {
					t.Setenv("NAKAMA_LANG", lang)
					m := newMousePanel(t, cols, 30)
					m.noColor, m.dumb = style != "color", style == "dumb"
					m.frame()
					screen := strings.Join(m.lines, "\n")
					if len(m.mouse.zones) == 0 {
						t.Fatal("没有可点目标")
					}
					for _, l := range m.lines {
						if w := textWidth(panelEscapes.ReplaceAllString(l, "")); w > cols-1 {
							t.Errorf("超宽 %d：%q", w, l)
						}
					}
					eq(t, strings.Contains(screen, markStart), false, "记号不写到终端")
					switch style {
					case "color":
						has(t, screen, styleButton, "底色块")
						has(t, screen, ";4m", "下划线")
					case "nocolor":
						has(t, screen, "\x1b[4m", "下划线保留")
						has(t, screen, "[", "方括号")
						eq(t, strings.Contains(screen, "38;5"), false, "没有颜色")
					case "dumb":
						eq(t, strings.Contains(screen, "\x1b["), false, "纯文本")
					}
					x, y := m.find("", "relay")
					eq(t, m.mouse.at(x-1, y-1).target.kind, hitTeam, "项目名")
				})
			}
		}
	}
	// 1 轮用单数。
	t.Setenv("NAKAMA_LANG", "en")
	one := 1
	eq(t, fmt.Sprintf(roundsFormat(UsageCount{N: &one}), "1"), "1 round", "单数")
	eq(t, fmt.Sprintf(roundsFormat(UsageCount{N: &one, LowerBound: true}), "≥1"), "≥1 rounds", "下限仍用复数")
}

// 数值变了才闪约一秒；首帧、换宽度、画面静止都不闪，闪完没有定时器。
func TestPanelNumberFlash(t *testing.T) {
	m := newMousePanel(t, 120, 40)
	m.noColor = false
	m.frame()
	flashing := func() bool { return strings.Contains(strings.Join(m.lines, "\n"), styleFlash) }
	eq(t, flashing() || !m.mouse.flashDue.IsZero(), false, "首帧")
	m.frame()
	eq(t, flashing(), false, "没变化")
	m.cols = 100
	m.frame()
	eq(t, flashing(), false, "换宽度")

	// 用时走表：画面上的字变了，但不闪、不加定时器。
	before := m.plain()
	m.now = m.now.Add(time.Minute)
	m.frame()
	eq(t, m.plain() != before, true, "用时走了")
	eq(t, flashing() || !m.mouse.flashDue.IsZero(), false, "用时不闪")

	r := m.rows[panelKey{"rex", "b1"}]
	u := *r.usage
	cost := 99.5
	u.CostUSD = &cost
	r.usage = &u
	m.frame()
	eq(t, flashing(), true, "费用变了")
	eq(t, m.mouse.flashDue, m.now.Add(panelFlashFor), "一秒后补画")
	m.now = m.now.Add(panelFlashFor)
	m.frame()
	eq(t, flashing() || !m.mouse.flashDue.IsZero(), false, "闪完")
}

// 工作中的数值加亮、变了闪绿；一结束就停，没闪完的也停。
func TestPanelFlashStopsWhenDone(t *testing.T) {
	relay := panelKey{"rex", "b1"}
	m := newMousePanel(t, 120, 40)
	m.noColor = false
	m.frame()
	r := m.rows[relay]
	u := *r.usage
	u.Members = slices.Clone(u.Members)
	i := slices.IndexFunc(u.Members, func(x MemberUsage) bool { return x.Key == "W1" })
	n := 41
	u.Members[i].Talks = UsageCount{N: &n}
	r.usage = &u
	m.frame()
	has(t, strings.Join(m.lines, "\n"), "\x1b["+styleFlash+"m41", "工作中成员的条数变了就闪")

	// 编组和成员都停下。
	live := *r.live
	view := *live.view
	view.Members = slices.Clone(view.Members)
	for j := range view.Members {
		view.Members[j].Status = "idle"
	}
	live.view = &view
	r.live = &live
	m.frame()
	eq(t, strings.Contains(strings.Join(m.lines, "\n"), "\x1b["+styleFlash+"mW"), false, "")
	eq(t, strings.Contains(strings.Join(m.lines, "\n"), "\x1b["+styleFlash+"m41"), false, "结束后不再闪")
}

// 选中行的状态色块保持本色，成员状态前仍有绿点；工作中成员的状态在 120 列成员表里放得下。
func TestPanelLiveMarks(t *testing.T) {
	for _, lang := range []string{"zh", "en"} {
		t.Setenv("NAKAMA_LANG", lang)
		m := newMousePanel(t, 120, 40)
		m.noColor = false
		m.frame()
		eq(t, m.sel.key, panelKey{"rex", "b1"}, "前置：选中 relay")
		_, y := m.find("relay", "relay")
		has(t, m.lines[y-1], "\x1b["+stateStyle[stateBusy]+"m", "选中行色块 "+lang)
		has(t, m.plain(), "● "+L("工作中"), "状态完整 "+lang)
	}
}

// 搜索时存下的刷新在单击收尾时才应用：那一行变了就只选中，不执行动作。
func TestPanelClickRechecksAfterDeferredRefresh(t *testing.T) {
	relay := panelKey{"rex", "b1"}
	for name, changed := range map[string]bool{"行变了": true, "没有变化": false} {
		t.Run(name, func(t *testing.T) {
			m := newMousePanel(t, 120, 40)
			m.key("/")
			m.frame()
			m.refreshed("t", func(p *panel) {
				if changed {
					p.rows[relay].disk.team.TeamRev++
				}
				// 假面板没有宿主：应用刷新时占住 busy，回车走到 act 为止。先占的话刷新不会应用。
				p.busy = true
			})
			x, y := m.below("relay", "W1")
			m.send(0, x, y, "M")
			m.send(0, x, y, "m")
			eq(t, m.sel, panelSel{key: relay, member: "W1"}, "选中")
			eq(t, m.mouse.fired, !changed, "是否执行")
		})
	}
}

// 搜索中点项目名，收尾刷新恰好移除了那一行：不能顺手打开旁边的组。
func TestPanelClickOnRemovedRowDoesNothing(t *testing.T) {
	relay := panelKey{"rex", "b1"}
	m := newMousePanel(t, 120, 40)
	m.key("/")
	m.frame()
	m.refreshed("t", func(p *panel) {
		delete(p.rows, relay)
		// 假面板没有宿主：回车走到 act 为止。先占的话刷新不会应用。
		p.busy = true
	})
	m.click("relay", "relay")
	eq(t, m.mouse.fired, false, "不执行")

	// 行已移除、光标还没挪走时，对它的按键同样不放行。
	m = newMousePanel(t, 120, 40)
	m.sel = panelSel{key: relay}
	delete(m.rows, relay)
	m.panel.click(hitTarget{kind: hitKey, key: "enter", sel: m.sel})
	eq(t, m.mouse.fired, false, "行没了")
}

// 回车去哪个成员由实时结果决定：画面画出来之后去处变了，旧画面上的这一下不跳；确认框不受它影响。
func TestPanelClickAfterTargetMoved(t *testing.T) {
	m := newMousePanel(t, 120, 40)
	relay := panelKey{"rex", "b1"}
	r := m.rows[relay]
	req := "op/O1-000"
	// 两种去处：补投者（selfResend）和要用户处理的那条。
	self := true
	unsent := func(from string) {
		r.live.attention = []attentionItem{{Kind: "undelivered", Req: &req, selfResend: self, from: from}}
	}
	unsent("W1")
	m.frame()
	eq(t, r.target(""), "W1", "前置")
	m.busy = true // 假面板没有宿主：回车走到 act 为止
	// 末尾的打开块和项目名是两条点击路径。
	for name, at := range map[string]func() (int, int){
		"打开块": func() (int, int) { return m.below("relay", "回车 打开") },
		"项目名": func() (int, int) { return m.find("relay", "relay") },
	} {
		click := func(x, y int) bool {
			m.send(0, x, y, "M")
			m.send(0, x, y, "m")
			return m.mouse.fired
		}
		unsent("W1")
		m.notice = nil
		m.frame()
		x, y := at()
		confirm := r.fingerprint()
		unsent("O1")
		eq(t, click(x, y), false, name+"：去处变了，旧画面上的点击不跳")
		has(t, strings.Join(m.notice, "\n"), "画面已刷新", name+"：说明画面变了")
		eq(t, stale(confirm, r.fingerprint()), false, "确认框冻结的画面不因去处变化作废")
		m.notice = nil
		m.frame()
		x, y = at()
		eq(t, click(x, y), true, name+"：没变照常跳")

		self = false
		unsent("W1")
		m.notice = nil
		m.frame()
		x, y = at()
		unsent("O1")
		eq(t, click(x, y), false, name+"：要处理的人变了，旧画面上的点击不跳")
		self = true
	}
}
