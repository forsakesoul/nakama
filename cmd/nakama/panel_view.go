package main

// 面板的文字渲染：按显示宽度截断，去掉状态与标题里的控制字符；没有颜色时靠分组标题和行首记号区分。

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

func utf8FullRune(b []byte) bool          { return utf8.FullRune(b) }
func utf8DecodeRune(b []byte) (rune, int) { return utf8.DecodeRune(b) }

var panelEscapes = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)

// clean 去掉终端控制序列、控制字符与方向控制符。
func clean(s string) string {
	s = panelEscapes.ReplaceAllString(s, "")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			return ' '
		case unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r):
			return -1
		}
		return r
	}, s)
}

// runeWidth 按单个码位算列数：宽字符两列；组合记号、变体选择符、零宽连接符和韩文中声、终声零列。
// 终端对组合序列的画法不一：emoji 连接序列按各部分相加（宁可多算、提前截断），
// 带 FE0F 的 emoji 按基字符算（画成两列的终端上会少算一列）。
func runeWidth(r rune) int {
	switch {
	case unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf), r >= 0x1160 && r <= 0x11ff, r >= 0xd7b0 && r <= 0xd7ff:
		return 0
	case unicode.Is(panelWide, r):
		return 2
	}
	return 1
}

func textWidth(s string) int {
	n := 0
	for _, r := range s {
		n += runeWidth(r)
	}
	return n
}

// fit 把 s 截到不超过 w 列，截断时以 … 结尾。
func fit(s string, w int) string {
	if textWidth(s) <= w {
		return s
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n+runeWidth(r) > w-1 {
			break
		}
		n += runeWidth(r)
		b.WriteRune(r)
	}
	if w > 0 {
		b.WriteRune('…')
	}
	return b.String()
}

func pad(s string, w int) string {
	s = fit(s, w)
	return s + strings.Repeat(" ", max(0, w-textWidth(s)))
}

// memberSummary 按状态数成员。
func (r *panelRow) memberSummary() string {
	t := r.disk.team
	if t == nil {
		return ""
	}
	if r.live == nil || r.live.view == nil || r.live.err != "" {
		return fmt.Sprintf(L("%d 人"), len(t.members()))
	}
	var busy, idle, rested, gone, unknown int
	for _, m := range r.live.view.Members {
		switch {
		case r.disk.rest[m.Key] != nil:
			rested++
		case m.gone():
			gone++
		case m.Status == "working":
			busy++
		case m.Status == "unknown":
			unknown++
		default:
			idle++
		}
	}
	var out []string
	for _, x := range []struct {
		n     int
		label string
	}{{busy, L("忙")}, {idle, L("闲")}, {rested, L("收")}, {gone, L("关")}, {unknown, "?"}} {
		if x.n > 0 {
			out = append(out, fmt.Sprintf("%s%d", x.label, x.n))
		}
	}
	return strings.Join(out, " ")
}

func (r *panelRow) memberLine(key string) string {
	role := r.disk.team.role(key)
	state, pane := L("读取中…"), string(role.Pane)
	switch {
	case r.live != nil && r.live.err != "":
		state = L("未知")
	case r.live != nil && r.live.view != nil:
		for _, m := range r.live.view.Members {
			if m.Key != key {
				continue
			}
			switch {
			case m.gone():
				state = L("已关闭")
			case m.awaiting:
				state = L("等你答复")
			case m.Status == "working":
				state = L("工作中")
			case m.Status == "blocked":
				state = L("受阻")
			case m.Status == "unknown":
				state = L("未知")
			default:
				state = L("空闲")
			}
			if m.Binding != "bound" && !m.gone() {
				state += " (" + m.Binding + ")"
			}
		}
	}
	if x := r.disk.rest[key]; x != nil {
		state = L("已收起")
		if x.Phase != "rested" {
			state = L("收起或恢复未完成")
		}
	}
	if pane == "" {
		pane = "?"
	}
	return fmt.Sprintf("%s %s  %s  %s", pad(key, 3), pad(state, 12), clean(role.Engine), clean(pane))
}

func (a *panelAccept) line() string {
	switch {
	case a == nil || a.loading:
		return L("验收项：读取中…")
	case !a.indexed:
		return L("验收项：没有验收索引")
	}
	return fmt.Sprintf(L("验收项：齐全 %d · 缺证据 %d · 需重新核对 %d"), a.ok, a.missing, a.review)
}

func panelHelp() []string {
	return []string{
		L("↑↓    移动"),
		L("回车  打开：跳到在等你的成员，否则 Owner"),
		L("→ ←   展开 / 收起成员与验收项"),
		L("s     收起编组或选中的成员"),
		L("r     恢复编组或选中的成员"),
		L("a     归档编组（先确认）"),
		L("/     搜索"),
		L("m     当前 pane 的建组或管理"),
		L("q Esc Ctrl-C  退出"),
		"",
		L("按任意键返回"),
	}
}

func (p *panel) style(line, code string) string {
	if p.noColor || code == "" {
		return line
	}
	return "\x1b[" + code + "m" + line + "\x1b[0m"
}

// 窄于此列数时画不出能辨认的列表。
const panelMinWidth = 20

// render 返回不超过 rows 行、每行不超过 cols-1 列的画面。
func (p *panel) render(cols, rows int) []string {
	w := max(cols-1, 0)
	p.narrow = w < panelMinWidth
	if p.narrow {
		return []string{fit(L("太窄，按 q 退出"), w)}
	}
	head := fmt.Sprintf(L("Nakama 编组（%d）"), len(p.rows))
	if p.mode == modeSearch || p.search != "" {
		head += "  /" + clean(p.search)
		if p.mode == modeSearch {
			head += "_"
		}
	}
	out := []string{p.style(fit(head, w), "1")}

	var foot []string
	for _, n := range p.notice {
		foot = append(foot, wrapText(clean(n), w)...)
	}
	switch {
	case p.mode == modeClient:
		for i, c := range p.clients {
			label := clean(c.Label)
			if label == "" {
				label = c.ID
			}
			foot = append(foot, fit(fmt.Sprintf("  %d  %s (%s, %s)", i+1, label, c.Platform, c.Transport), w))
		}
	}
	hint := L("↑↓移动 回车打开 →←展开 s收起 r恢复 a归档 /搜索 m管理 ?帮助 q退出")
	if textWidth(hint) > w {
		hint = L("回车 打开  →← 展开  / 搜索  m 管理  ? 帮助  q 退出")
	}
	foot = append(foot, p.style(fit(hint, w), "2"))

	room := max(rows-len(out)-len(foot), 1)
	if p.mode == modeHelp {
		for _, l := range panelHelp() {
			out = append(out, fit(l, w))
		}
		return clip(append(out, foot...), rows)
	}

	body, at := p.body(w)
	p.offset = min(p.offset, max(0, len(body)-room))
	// 选中行上方的分组标题尽量一起露出来。
	if at >= 0 && at-1 < p.offset {
		p.offset = max(0, at-1)
	}
	if at >= p.offset+room {
		p.offset = at - room + 1
	}
	out = append(out, body[p.offset:min(len(body), p.offset+room)]...)
	for len(out) < rows-len(foot) {
		out = append(out, "")
	}
	return clip(append(out, foot...), rows)
}

func clip(lines []string, n int) []string { return lines[:min(len(lines), max(n, 1))] }

func wrapText(s string, w int) []string {
	var out []string
	line, n := "", 0
	for _, r := range s {
		if n+runeWidth(r) > w {
			out, line, n = append(out, line), "", 0
		}
		line, n = line+string(r), n+runeWidth(r)
	}
	return append(out, line)
}

// body 返回列表行与选中行的下标。
func (p *panel) body(w int) (lines []string, at int) {
	at = -1
	keys := p.sortedKeys()
	count := map[panelGroup]int{}
	for _, k := range keys {
		if r := p.rows[k]; p.matches(r) {
			g, _ := r.classify()
			count[g]++
		}
	}
	if len(count) == 0 {
		if len(p.rows) == 0 {
			return []string{fit(L("（暂无编组）按 m 在当前 pane 建组"), w)}, at
		}
		return []string{fit(L("（没有匹配的编组）"), w)}, at
	}
	nameW, stateW, memberW := 16, 18, 14
	if w < 72 {
		nameW, stateW, memberW = 10, 14, 10
	}
	titleW := max(4, w-2-nameW-1-stateW-1-memberW)
	row := func(selected bool, text string) {
		mark, code := "  ", ""
		if selected {
			mark, code, at = "> ", "7", len(lines)
		}
		lines = append(lines, p.style(fit(mark+text, w), code))
	}
	last := panelGroup(-1)
	for _, k := range keys {
		r := p.rows[k]
		if !p.matches(r) {
			continue
		}
		g, state := r.classify()
		if g != last {
			last = g
			lines = append(lines, p.style(fit(fmt.Sprintf("── %s (%d)", groupName(g), count[g]), w), "1"))
		}
		text := pad(clean(r.disk.project), nameW) + " " + pad(clean(r.disk.title), titleW) + " " + pad(clean(state), stateW)
		text += " " + r.memberSummary()
		row(p.sel == panelSel{key: k}, text)
		if !r.expanded || r.disk.team == nil {
			continue
		}
		detail := "    " + clean(k.id) + "  " + k.runtime
		lines = append(lines, fit(detail, w))
		for _, m := range r.disk.team.members() {
			row(p.sel == panelSel{k, m}, "  "+r.memberLine(m))
		}
		lines = append(lines, fit("    "+r.accept.line(), w))
	}
	return lines, at
}
