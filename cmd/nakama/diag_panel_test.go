package main

import (
	"bufio"
	"strconv"
	"strings"
	"testing"
	"time"
)

// panelDiagEnv 在面板夹具上打开落盘，并把浏览器换成记录。
func panelDiagEnv(t *testing.T) (*panel, *syncBuf, *[]string) {
	t.Helper()
	_, _, p, out := panelRexEnv(t)
	diagOff = false
	t.Cleanup(func() { diagOff = true })
	var opened []string
	swap(t, &openBrowser, func(link string) error { opened = append(opened, link); return nil })
	swap(t, &hostVersionOf, func(string) string { return "rex 9.9" })
	return p, out, &opened
}

func logLines(t *testing.T, p *panel, event string) []string {
	t.Helper()
	var out []string
	for _, line := range strings.Split(logText(t, p.a.st), "\n") {
		if strings.Contains(line, `"event":"`+event+`"`) {
			out = append(out, line)
		}
	}
	return out
}

func TestPanelBugKey(t *testing.T) {
	for _, c := range []struct {
		name, input string
		opened      int
	}{{"取消", "n\n\n", 0}, {"确认", "y\n\n", 1}} {
		t.Run(c.name, func(t *testing.T) {
			p, out, opened := panelDiagEnv(t)
			withTTY(t, true)
			swap(t, &stdoutIsTTY, func() bool { return true })
			p.a.in = bufio.NewReader(strings.NewReader(c.input))
			p.press(t, "b")
			has(t, out.String(), "[y/N]", "先显示再问")
			eq(t, len(*opened), c.opened, "打开次数")
			eq(t, p.quit, false, "留在面板")
		})
	}
}

func TestPanelBugKeyIsTextInInputs(t *testing.T) {
	p, out, opened := panelDiagEnv(t)
	p.press(t, "/", "b")
	eq(t, p.search, "b", "搜索框里是普通字符")
	p.press(t, "esc")
	p.mode, p.rename = modeRename, panelRename{ready: true}
	p.press(t, "b")
	eq(t, string(p.rename.input), "b", "改名框里是普通字符")
	eq(t, len(*opened), 0, "不上报")
	hasNot(t, out.String(), "[y/N]", "不进上报流程")
}

func TestPanelFailuresAreLoggedAsTheyHappen(t *testing.T) {
	p, _, _ := panelDiagEnv(t)
	for i := range 35 {
		p.external("wake", p.sel.key, func(c *app) error {
			return c.fail(L("编组 %s 没有成员 %s。"), p.sel.key.id, "W"+strconv.Itoa(i))
		})
	}
	lines := logLines(t, p, "wake")
	eq(t, len(lines), 35, "每次一行，长驻也不封顶")
	has(t, lines[34], "W34", "后来的错误仍记得下")
	hasNot(t, lines[34], "W33", "不带上次动作的诊断")
	p.external("rest", p.sel.key, func(*app) error { return errExit })
	eq(t, len(logLines(t, p, "rest")), 0, "取消不记")
}

func TestPanelCollectFailureLoggedOnce(t *testing.T) {
	p, _, _ := panelDiagEnv(t)
	r := p.rows[p.sel.key]
	collected := func(err string) {
		p.collected(panelJob{row: r, key: r.key, gen: r.gen}, &panelLive{err: err}, true)(p)
	}
	for range 3 {
		collected(L("读不到 Rex 的状态"))
	}
	eq(t, len(logLines(t, p, "collect")), 1, "持续失败只记开始")
	collected("")
	collected(L("读不到 Rex 的状态"))
	eq(t, len(logLines(t, p, "collect")), 2, "恢复后再失败是新的一次")
}

func TestPanelHostLostAndSampling(t *testing.T) {
	p, _, _ := panelDiagEnv(t)
	p.hostKind = "rex"
	now := time.Now()
	for range 2 {
		p.applyHosts(map[string]panelHostView{"rex": {}}, now)
	}
	p.applyHosts(map[string]panelHostView{"rex": {ok: true}}, now)
	eq(t, len(logLines(t, p, "host_lost")), 1, "断开记一次")
	eq(t, len(logLines(t, p, "host_back")), 1, "恢复记一次")

	swap(t, &residentKB, func() (int64, bool) { return 1, true })
	p.mode = modeConfirm // 冻结时节拍不查宿主，只看采样
	calls := hostCalls()
	for i := range 11 {
		p.tick(now.Add(time.Duration(i) * time.Minute))
	}
	for p.cost.busy.Load() {
		time.Sleep(time.Millisecond)
	}
	eq(t, len(logLines(t, p, "cost")), 1, "十分钟采一次")
	eq(t, hostCalls(), calls, "采样不增加宿主调用")
}

func TestPanelGoroutinePanicLogged(t *testing.T) {
	p, _, _ := panelDiagEnv(t)
	p.background(func() panelMsg { panic(secretToken) })
	p.settle(t)
	has(t, p.noticeText(), secretToken, "画面照原样报告")
	lines := logLines(t, p, "panic")
	eq(t, len(lines), 1, "一行")
	hasNot(t, lines[0], secretToken, "不落 panic 值")
}
