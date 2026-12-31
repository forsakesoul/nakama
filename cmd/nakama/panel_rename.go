package main

// 按 n 给 Owner 当前所在的标签页（Rex 的 window、Herdr 的 tab）改名。只在用户确认时写，不动 agent 名字。

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/forsakesoul/nakama/internal/runtime"
)

type panelTabHost interface {
	TabOf(pane string) (container, id, label string, err error)
	RenameTab(container, id, label string) error
}

// 测试可替换。
var panelTabsOf = func(rt runtime.Host) (panelTabHost, bool) {
	h, ok := rt.(panelTabHost)
	return h, ok
}

// Rex 拒绝更长的 window 名。
const rexLabelMax = 128

type panelTab struct{ container, id, label string }

type panelRename struct {
	key     panelKey
	project string
	tab     panelTab
	input   []rune
	ready   bool // 现名已读到
	serial  int  // 丢弃取消之后才返回的读取结果
}

// ownerTab 核对 Owner 仍是记录的那个 agent，再查它所在的标签页。
func (p *panel) ownerTab(k panelKey) (panelTabHost, panelTab, string) {
	c := p.child(k.runtime, io.Discard)
	t, err := c.st.load(k.id)
	if err != nil || t.role(ownerKey) == nil {
		p.a.logFail("rename", "%s %v", L("状态文件读不出"), err)
		return nil, panelTab{}, L("状态文件读不出")
	}
	r := t.role(ownerKey)
	binding, _ := c.rebindRoleBinding(r)
	if binding == "bound" && k.runtime == "herdr" {
		if o, ok := c.rt.Agent(r.Name); !ok || o.PaneID != string(r.Pane) || r.Identity == nil || !sameIdent(identOf(o), *r.Identity) {
			binding = "unverified"
		}
	}
	if binding != "bound" {
		p.a.logFail("rename", L("核对不到 Owner（%s），不改名。"), binding)
		return nil, panelTab{}, fmt.Sprintf(L("核对不到 Owner（%s），不改名。"), binding)
	}
	h, ok := panelTabsOf(c.rt)
	if !ok {
		p.a.logFail("rename", "%s", L("当前宿主不支持改名。"))
		return nil, panelTab{}, L("当前宿主不支持改名。")
	}
	var tab panelTab
	if tab.container, tab.id, tab.label, err = h.TabOf(string(r.Pane)); err != nil {
		p.a.logFail("rename", "%s %v", L("读不到 Owner 所在的标签页："), err)
		return nil, panelTab{}, L("读不到 Owner 所在的标签页：") + clean(err.Error())
	}
	return h, tab, ""
}

func (p *panel) startRename() {
	r := p.rows[p.sel.key]
	if r == nil || p.busy {
		return
	}
	if r.key.runtime == "orca" {
		p.say("%s", L("当前宿主不支持改名。"))
		return
	}
	// 读现名期间就进入改名模式，先敲的字不会被当成命令。
	p.mode, p.rename = modeRename, panelRename{key: r.key, project: r.disk.project, serial: p.rename.serial + 1}
	serial := p.rename.serial
	p.say("%s", L("正在读取当前名字…"))
	p.background(func() panelMsg {
		_, tab, why := p.ownerTab(r.key)
		return func(p *panel) {
			if p.mode != modeRename || p.rename.serial != serial {
				return
			}
			p.notice = nil
			if why != "" {
				p.mode = modeList
				p.say("%s", why)
				return
			}
			p.rename.tab, p.rename.input, p.rename.ready = tab, []rune(tab.label), true
		}
	})
}

func (p *panel) renameKey(k string) {
	switch {
	case k == "esc":
		p.mode = modeList
		p.say("%s", L("已取消。"))
	case !p.rename.ready:
	case k == "enter":
		p.confirmRename()
	case k == "ctrl-u":
		p.rename.input, p.notice = nil, nil
	case k == "ctrl-w":
		in := p.rename.input
		n := len(in)
		for n > 0 && unicode.IsSpace(in[n-1]) {
			n--
		}
		for n > 0 && !unicode.IsSpace(in[n-1]) {
			n--
		}
		p.rename.input, p.notice = in[:n], nil
	case k == "backspace":
		if n := len(p.rename.input); n > 0 {
			p.rename.input, p.notice = p.rename.input[:n-1], nil
		}
	case utf8.RuneCountInString(k) == 1: // 方向键等按键名不止一个字符
		p.rename.input, p.notice = append(p.rename.input, []rune(k)...), nil
	}
}

func (p *panel) confirmRename() {
	name, was := strings.TrimSpace(string(p.rename.input)), p.rename.tab
	switch {
	case name == "" || name == was.label:
		p.mode = modeList
		p.say("%s", L("名字没有变化，未改名。"))
		return
	case slices.ContainsFunc([]rune(name), unicode.IsControl):
		p.say("%s", L("名字不能含控制字符。"))
		return
	case p.rename.key.runtime == "rex" && utf8.RuneCountInString(name) > rexLabelMax:
		p.say(L("名字最多 %d 个字符。"), rexLabelMax)
		return
	}
	if p.busy {
		p.say("%s", L("上一个动作还没结束，未改名；稍后再按回车。"))
		return
	}
	k := p.rename.key
	p.mode = modeList
	p.say("%s", L("正在改名…"))
	p.background(func() panelMsg {
		h, now, why := p.ownerTab(k)
		switch {
		case why != "":
		case now != was:
			why = L("标签页或它的名字已变化，未改名；请重新按 n。")
			p.a.logFail("rename", "%s", why)
		default:
			if err := h.RenameTab(now.container, now.id, name); err != nil {
				why = L("改名结果不确定，不重试：") + clean(err.Error())
				p.a.logFail("rename", "%s %v", L("改名结果不确定，不重试："), err)
			} else {
				why = fmt.Sprintf(L("已改名为 %s。"), clean(name))
			}
		}
		return func(p *panel) {
			if p.undisturbed() {
				p.notice = nil
			}
			p.report(why)
		}
	})
}

// renameLines 是改名时的输入行。
func (p *panel) renameLines(w int) []string {
	if !p.rename.ready {
		return nil
	}
	head := fmt.Sprintf(L("编组 %s（%s）的新名字（回车确认，Esc 取消，Ctrl-U 清空）："), p.rename.project, p.rename.key.id)
	return wrapText(clean(head)+clean(string(p.rename.input))+"_", w)
}
