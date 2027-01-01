package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fakeClock(t *testing.T) *time.Time {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	swap(t, &panelNow, func() time.Time { return now })
	return &now
}

func TestPanelDoubleEsc(t *testing.T) {
	const ms = time.Millisecond
	type step struct {
		after time.Duration
		key   string // 空串只走时间
	}
	for name, c := range map[string]struct {
		steps  []step
		quit   bool
		prompt bool
	}{
		"第一下提示":           {[]step{{0, "esc"}}, false, true},
		"两下退出":            {[]step{{0, "esc"}, {300 * ms, "esc"}, {200 * ms, ""}}, true, false},
		"静默期内还不退":         {[]step{{0, "esc"}, {300 * ms, "esc"}, {100 * ms, ""}}, false, true},
		"跨过一秒半重新计":        {[]step{{0, "esc"}, {1600 * ms, "esc"}, {time.Second, ""}}, false, true},
		"超时提示消失":          {[]step{{0, "esc"}, {1500 * ms, ""}}, false, false},
		"同一次读到的两个算一次":     {[]step{{0, "esc"}, {0, "esc"}, {time.Second, ""}}, false, true},
		"中间按了别的键":         {[]step{{0, "esc"}, {100 * ms, "down"}, {100 * ms, "esc"}, {time.Second, ""}}, false, true},
		"按住：默认连发间隔":       {[]step{{0, "esc"}, {500 * ms, "esc"}, {90 * ms, "esc"}, {90 * ms, "esc"}, {90 * ms, "esc"}, {90 * ms, "esc"}, {90 * ms, "esc"}, {time.Second, ""}}, false, false},
		"按住：快速连发":         {[]step{{0, "esc"}, {500 * ms, "esc"}, {30 * ms, "esc"}, {30 * ms, "esc"}, {90 * ms, "esc"}, {30 * ms, "esc"}, {time.Second, ""}}, false, false},
		"松手后重新两下":         {[]step{{0, "esc"}, {500 * ms, "esc"}, {90 * ms, "esc"}, {time.Second, "esc"}, {300 * ms, "esc"}, {200 * ms, ""}}, true, false},
		"确认框里那一下不算":       {[]step{{0, "a"}, {time.Second, "esc"}, {300 * ms, "esc"}, {300 * ms, "esc"}, {time.Second, ""}}, false, true},
		"帮助页关掉的那一下不算":     {[]step{{0, "?"}, {time.Second, "esc"}, {300 * ms, "esc"}, {time.Second, ""}}, false, true},
		"q 一下就退":          {[]step{{0, "q"}}, true, false},
		"ctrl-c 在提示后一下就退": {[]step{{0, "esc"}, {100 * ms, "ctrl-c"}}, true, false},
	} {
		for _, narrow := range []bool{false, true} {
			if narrow && (name == "确认框里那一下不算" || name == "帮助页关掉的那一下不算") {
				continue
			}
			clock := fakeClock(t)
			p := lookPanel(t)
			swap(t, &panelNow, func() time.Time { return *clock })
			p.ensureSelection()
			p.narrow = narrow
			for _, s := range c.steps {
				*clock = clock.Add(s.after)
				p.expireEsc()
				if s.key != "" {
					p.key(s.key)
				}
			}
			p.expireEsc()
			at := name
			if narrow {
				at += "（窄屏）"
			}
			eq(t, p.quit, c.quit, at+" 退出")
			if !c.quit {
				eq(t, p.escPrompted(), c.prompt, at+" 提示")
			}
		}
	}
}

func TestPanelFrozenDoesNotPileUp(t *testing.T) {
	_, f, p, _ := panelRexEnv(t)
	clock := fakeClock(t)
	k := p.sel.key
	p.press(t, "a")
	eq(t, p.mode, modeConfirm, "确认框开着")
	calls := len(f.logged())
	for range 3600 {
		*clock = clock.Add(time.Second)
		p.tick(*clock)
	}
	eq(t, len(p.jobs) == 0 && !p.hostBusy && !p.usageBusy && len(f.logged()) == calls, true, "冻结期间不发起")
	r := p.rows[k]
	for range 100 {
		p.apply(p.collected(panelJob{row: r, key: k, gen: r.gen}, newResult(), true))
		p.refreshed("hosts", func(*panel) {})
		p.refreshed("usage", func(*panel) {})
	}
	eq(t, len(p.deferred), 3, "每个来源只留最新一条")
	p.key("x")
	eq(t, p.mode, modeList, "关掉确认框")
	eq(t, len(p.deferred) == 0 && r.live.err == "new-result", true, "解除后应用")
	eq(t, len(p.jobs), 1, "立刻补一次")
}

func TestPanelCurrentTaskPrefersOpen(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	team := p.rows[p.sel.key].disk.team
	write := func(task, lines string) {
		path := filepath.Join(team.TaskDir, task, ledgerName)
		os.MkdirAll(filepath.Dir(path), 0o700)
		writeFile(t, path, []byte(lines))
	}
	request := func(req, at string) string {
		return `{"req":"` + req + `","at":"` + at + `","from":"O1","to":"W1","title":"t","delivery":"SENT","fields":{"reply":"async"}}` + "\n"
	}
	done := func(req, at string) string {
		return `{"req":"d` + req + `","at":"` + at + `","from":"W1","to":"O1","delivery":"SENT","fields":{"responds_to":"` + req + `","status":"DONE"}}` + "\n"
	}
	main := request("main/1", "2026-01-01T00:00:00Z")
	write("main", main)
	write("side", request("side/1", "2026-02-01T00:00:00Z"))
	eq(t, (&app{}).currentTask(team), "side", "都在等：取最近发出新请求的")
	write("side", request("side/1", "2026-02-01T00:00:00Z")+done("side/1", "2026-02-02T00:00:00Z"))
	eq(t, (&app{}).currentTask(team), "main", "旁支做完回到主任务")
	write("main", main+done("main/1", "2026-03-01T00:00:00Z"))
	eq(t, (&app{}).currentTask(team), "side", "都做完：取最近发出新请求的")
	// 开始得早、仍在接新请求的任务，胜过开始得晚、早已做完的旁支（都答复了也不跳走）。
	newer := main + done("main/1", "2026-01-02T00:00:00Z") + request("main/2", "2026-04-01T00:00:00Z") + done("main/2", "2026-04-02T00:00:00Z")
	write("main", newer)
	eq(t, (&app{}).currentTask(team), "main", "按最近的新请求")
	// 旧请求的补投与回报时间不算。
	write("side", request("side/1", "2026-02-01T00:00:00Z")+request("side/1", "2026-05-01T00:00:00Z")+done("side/1", "2026-06-01T00:00:00Z"))
	eq(t, (&app{}).currentTask(team), "main", "补投与回报不切换任务")
	// 第一行是忙时的 NOT_SENT，时间仍按它算。
	write("side", strings.Replace(request("side/9", "2026-07-01T00:00:00Z"), "SENT", "NOT_SENT", 1)+request("side/9", "2026-07-02T00:00:00Z")+done("side/9", "2026-07-03T00:00:00Z"))
	eq(t, (&app{}).currentTask(team), "side", "新请求首行未送达")
}
