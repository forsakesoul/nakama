package main

import (
	"bufio"
	"fmt"
	"os"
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

// 读不到的组按退避自己重读；宿主断开时不逐组重试。
func TestPanelRetriesUnreadableTeam(t *testing.T) {
	now := time.Now()
	swap(t, &panelNow, func() time.Time { return now })
	_, f, p, _ := panelRexEnv(t)
	k := p.sel.key
	r := p.rows[k]
	// step 过 d，逐个节拍询问，返回发起采集的时刻。
	step := func(d time.Duration, back bool) (at []time.Duration) {
		for start := now; now.Sub(start) < d; {
			now = now.Add(panelTick)
			p.inquire(now, back)
			for len(p.jobs) > 0 {
				at = append(at, now.Sub(start))
				p.apply(p.runJob(<-p.jobs))
			}
		}
		return at
	}
	f.failList = true
	p.queue(k)
	p.apply(p.runJob(<-p.jobs))
	eq(t, r.live.err != "", true, "列举失败")
	f.failList = false
	eq(t, fmt.Sprint(step(2*time.Minute, false)), "[1m0s]", "一分钟后自动重读")
	eq(t, r.live.err, "", "恢复")

	f.failList = true
	p.queue(k)
	p.apply(p.runJob(<-p.jobs))
	eq(t, fmt.Sprint(step(46*time.Minute, false)), "[1m0s 3m0s 7m0s 15m0s 30m0s 45m0s]", "退避")

	p.lost, p.hostKind = true, "rex"
	eq(t, len(step(30*time.Minute, false)), 0, "断开期间不逐组重试")
	p.lost = false

	now = now.Add(panelReturned)
	p.inquire(now, true)
	eq(t, len(p.jobs), 1, "回到面板立即补查")
	p.apply(p.runJob(<-p.jobs))
	eq(t, fmt.Sprint(step(90*time.Second, false)), "[1m0s]", "间隔从头计")
}

func TestPanelLateClientName(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	p.client, p.clientName, p.hostAt = "client:local", "", time.Time{}
	p.checkHosts(panelNow(), 0)
	msg := <-p.results
	p.client, p.clientName = "client:b", "B"
	p.apply(msg)
	eq(t, p.client+" "+p.clientName, "client:b B", "迟到的名称不覆盖新选择")

	p.client, p.clientName = "", ""
	p.checkHosts(panelNow(), 0)
	p.apply(<-p.results)
	eq(t, p.clientName != "", true, "没选过时照旧推定")
}

func TestPanelHostLostSurvivesLaterEvents(t *testing.T) {
	p, _, _ := panelDiagEnv(t)
	p.a.logFail("host_lost", "")
	for range bugEvents + 2 {
		p.a.logEvent("host_back", "")
	}
	has(t, p.a.draftBug(time.Now()).body(), "host_lost", "失败事件不被普通事件挤掉")
}

// siblingID 换掉末位得到第 i 个（1 至 15）副本编号：跳过原末位，编号仍是十六进制。
func siblingID(id string, i int) string {
	digits := strings.Replace("0123456789abcdef", id[len(id)-1:], "", 1)
	return id[:len(id)-1] + digits[i-1:i]
}

func TestSiblingID(t *testing.T) {
	for _, last := range []string{"0", "1", "2", "f"} {
		id := "task_0123456789a" + last
		seen := map[string]bool{id: true}
		for i := 1; i <= 15; i++ {
			next := siblingID(id, i)
			eq(t, teamRe.FindString(next) == next && !seen[next], true, id+" → "+next)
			seen[next] = true
		}
	}
}

// sharedEnv 造 n 个共用一次列举的 Rex 编组，状态文件时间调旧，免得触发重新列举。
func sharedEnv(t *testing.T, n int, now *time.Time) (*panelFake, *panel, *int) {
	t.Helper()
	swap(t, &panelNow, func() time.Time { return *now })
	_, f, p, _ := panelRexEnv(t)
	first := p.sel.key
	for i := 1; i < n; i++ {
		copyTeam(t, first, siblingID(first.id, i))
	}
	old := time.Now().Add(-time.Hour)
	p.reload()
	for k := range p.rows {
		if err := os.Chtimes(newStore().sub(k.runtime).file(k.id), old, old); err != nil {
			t.Fatal(err)
		}
	}
	eq(t, len(p.rows), n, "编组数")
	lists := new(int)
	f.hook = func(line string, _ []string) ([]byte, int, bool) {
		if line == "api call session.list" {
			*lists++
		}
		return nil, 0, false
	}
	return f, p, lists
}

// runQueued 执行排队的采集，返回组数。
func runQueued(p *panel) (n int) {
	var jobs []panelJob
	for len(p.jobs) > 0 {
		jobs = append(jobs, <-p.jobs)
	}
	for _, j := range jobs {
		p.apply(p.runJob(j))
	}
	return len(jobs)
}

func TestPanelRetriesEveryTeamSharingAListing(t *testing.T) {
	now := time.Now()
	f, p, lists := sharedEnv(t, 3, &now)
	step := func(d time.Duration) (rounds []string) {
		for start := now; now.Sub(start) < d; {
			now = now.Add(panelTick)
			before := *lists
			p.inquire(now, false)
			if n := runQueued(p); n > 0 {
				rounds = append(rounds, fmt.Sprintf("%v:%d组%d次", now.Sub(start), n, *lists-before))
			}
		}
		return rounds
	}
	f.failList = true
	p.queue(p.sortedKeys()...)
	runQueued(p)
	for k, r := range p.rows {
		eq(t, r.live.err != "", true, k.id+" 读不到")
	}
	eq(t, fmt.Sprint(step(4*time.Minute)), "[1m0s:3组1次 3m0s:3组1次]", "持续失败：每轮只列举一次")
	f.failList = false
	eq(t, fmt.Sprint(step(5*time.Minute)), "[3m0s:3组1次]", "恢复后一起重读")
	for k, r := range p.rows {
		eq(t, r.live.err, "", k.id+" 恢复")
	}
}

func TestPanelRetriesWhenHostCheckListsFirst(t *testing.T) {
	now := time.Now()
	f, p, _ := sharedEnv(t, 1, &now)
	p.hostKind = "herdr" // 面板不在 Rex 里：列举失败不算宿主断开
	f.failList = true
	p.checkHosts(now, 0)
	msg := <-p.results
	p.queue(p.sel.key)
	runQueued(p)
	p.apply(msg)
	r := p.rows[p.sel.key]
	eq(t, r.live.err != "" && r.retries == 1, true, "记为读不到："+r.live.err)
}

func TestPanelPartialListingKeepsFoundTeams(t *testing.T) {
	now := time.Now()
	f, p, _ := sharedEnv(t, 2, &now)
	f.sessions = []string{"broken"}
	f.hook = func(line string, _ []string) ([]byte, int, bool) {
		return nil, 1, line == "api call -s S9 session.list_blocks"
	}
	p.hostKind = "herdr"
	p.checkHosts(now, 0) // 列举由宿主检查做掉，各组只是共用
	msg := <-p.results
	p.queue(p.sortedKeys()...)
	runQueued(p)
	p.apply(msg)
	for k, r := range p.rows {
		eq(t, r.live.err, "", k.id+" 找得到就不受别的 session 牵连")
	}
}

func TestPanelReturnDuringReadResetsBackoff(t *testing.T) {
	now := time.Now()
	_, p, _ := sharedEnv(t, 1, &now)
	r := p.rows[p.sel.key]
	r.retries, r.inflight = 5, true
	p.inquire(now, true)
	eq(t, r.retries, 0, "正在读取时回到面板也从头计")
}

// 断开时不逐组重试，但全是失败行也要照 60 秒的间隔补列宿主。
func TestPanelLostWithOnlyFailedRowsRelists(t *testing.T) {
	now := time.Now()
	f, p, _ := sharedEnv(t, 2, &now)
	p.hostKind = "rex"
	f.failList = true
	p.queue(p.sortedKeys()...)
	runQueued(p)
	p.lost, p.hostAt, p.relistAt = true, now, now
	f.failList = false
	var at []string
	for start := now; now.Sub(start) < 2*time.Minute; {
		now = now.Add(panelTick)
		p.inquire(now, false)
		if p.hostBusy {
			p.apply(<-p.results)
		}
		if n := runQueued(p); n > 0 {
			at = append(at, fmt.Sprintf("%v:%d", now.Sub(start), n))
		}
	}
	eq(t, fmt.Sprint(at), "[1m5s:2]", "一分钟后补列，恢复后重采")
	eq(t, p.lost, false, "已恢复")
}
