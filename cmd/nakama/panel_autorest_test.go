package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// autoPanel 是常驻面板：时钟可调，成员状态直接给。
func autoPanel(t *testing.T, a *app, team string, now *time.Time) (*panel, *panelRow) {
	t.Helper()
	swap(t, &panelNow, func() time.Time { return *now })
	p := newPanel(a)
	p.dir = residentDir(t.TempDir())
	k := panelKey{"rex", team}
	r := &panelRow{key: k, disk: panelDisk{project: "proj", rest: map[string]*Rest{}}}
	p.rows[k] = r
	p.sel = panelSel{key: k}
	return p, r
}

func (p *panel) sees(r *panelRow, status ...string) {
	v := &teamView{}
	for i := 0; i < len(status); i += 2 {
		v.Members = append(v.Members, memberView{Key: status[i], Status: status[i+1]})
	}
	r.live = &panelLive{view: v}
	p.noteIdle()
}

// autoRound 发起一次检查并把结果交回面板。
func autoRound(t *testing.T, p *panel) {
	t.Helper()
	p.autoRest(panelNow())
	if !p.autorest.busy {
		t.Fatal("没有发起检查")
	}
	eq(t, p.busy, false, "不占动作位")
	takeResult(t, p)
}

func takeResult(t *testing.T, p *panel) {
	t.Helper()
	select {
	case msg := <-p.results:
		p.apply(msg)
	case <-time.After(30 * time.Second):
		t.Fatal("后台没有交回结果")
	}
}

func TestPanelIdleSince(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	start := now
	p, r := autoPanel(t, &app{stdout: &syncBuf{}, stderr: &syncBuf{}, st: newStore()}, "b1", &now)

	p.sees(r, "W1", "idle", "A1", "working")
	eq(t, len(r.idle), 1, "只记空闲的")
	now = now.Add(time.Minute)
	p.sees(r, "W1", "done", "A1", "idle")
	eq(t, r.idle["W1"], start, "idle 到 done 不重置")
	eq(t, r.idle["A1"], now, "刚空闲")

	r.live = nil
	p.noteIdle()
	eq(t, r.idle["W1"], start, "结果作废不算换状态")

	p.sees(r, "W1", "working", "A1", "idle")
	now = now.Add(time.Minute)
	p.sees(r, "W1", "idle", "A1", "idle")
	eq(t, r.idle["W1"], now, "工作过就重新计")

	r.live = &panelLive{view: r.live.view, err: "读不到"}
	p.noteIdle()
	eq(t, len(r.idle), 0, "读不到不沿用起点")

	p.dir = ""
	p.sees(r, "W1", "idle")
	eq(t, len(r.idle), 0, "不是常驻面板不记")
}

func TestPanelAutoRestPrompt(t *testing.T) {
	if !hostingSupported {
		t.Skip("自动收起只支持 macOS")
	}
	for _, c := range []struct {
		key     string
		enabled bool
	}{{"z", true}, {"x", false}} {
		t.Run(c.key, func(t *testing.T) {
			f := newAutoFixture(t)
			a := f.app()
			eq(t, a.writeRestAuto(restAuto{Version: 1, Owner: restOwner24h}), nil, "关闭")
			now := time.Now()
			p, r := autoPanel(t, a, f.id, &now)
			p.sees(r, "W1", "idle")

			calls := f.e.rexCount("")
			autoRound(t, p)
			eq(t, p.autorest.prompt, false, "空闲还不够久")
			now = now.Add(2 * time.Hour)
			autoRound(t, p)
			eq(t, p.autorest.prompt, true, "关着且没问过")
			eq(t, f.e.rexCount(""), calls, "关着时不问宿主")
			screen := drawn(p, 100, 30)
			has(t, screen, "按 z 打开，按 x 不再提示", "提示")
			has(t, screen, "重启 Rex 后不会自动拉起，要按 R 接回", "代价")

			p.key(c.key)
			eq(t, p.busy, false, "刚画出来时的按键不作数")
			now = now.Add(panelSettle)
			p.key(c.key)
			takeResult(t, p)
			s, err := a.readRestAuto()
			eq(t, err, nil, "读设置")
			eq(t, s.Enabled, c.enabled, "开关")
			eq(t, s.Asked, true, "不再问")
			eq(t, p.autorest.prompt, false, "提示撤掉")
			has(t, drawn(p, 100, 30), "nakama rest auto", "说明怎么改")
		})
	}
}

// 别处用命令选过之后撤掉提示；只是暂时没人空闲够久不撤。
func TestPanelAutoRestPromptWithdrawn(t *testing.T) {
	if !hostingSupported {
		t.Skip("自动收起只支持 macOS")
	}
	f := newAutoFixture(t)
	a := f.app()
	eq(t, a.writeRestAuto(restAuto{Version: 1, Owner: restOwner24h}), nil, "关闭")
	now := time.Now()
	p, r := autoPanel(t, a, f.id, &now)
	p.sees(r, "W1", "idle")
	now = now.Add(2 * time.Hour)
	autoRound(t, p)
	p.sees(r, "W1", "working")
	p.sees(r, "W1", "idle")
	now = now.Add(panelAutoEvery)
	autoRound(t, p)
	eq(t, p.autorest.prompt, true, "刚忙过，提示还在")
	eq(t, a.writeRestAuto(restAuto{Version: 1, Owner: restOwner24h, Asked: true}), nil, "命令关掉")
	now = now.Add(panelAutoEvery)
	autoRound(t, p)
	eq(t, p.autorest.prompt, false, "撤掉")
}

func TestPanelAutoRestRemindsOnce(t *testing.T) {
	if !hostingSupported {
		t.Skip("自动收起只支持 macOS")
	}
	f := newAutoFixture(t)
	now := time.Now()
	p, r := autoPanel(t, f.app(), f.id, &now)
	p.sees(r, "W1", "idle")
	now = now.Add(2 * time.Hour)

	p.say("%s", "别的话")
	autoRound(t, p)
	eq(t, p.notice[0], "别的话", "不盖掉画面上的话")
	p.notice = nil

	p.autoRest(now.Add(time.Second))
	eq(t, p.autorest.busy, false, "一分钟内不重复查")
	now = now.Add(panelAutoEvery)
	autoRound(t, p)
	has(t, fmt.Sprint(p.notice), "proj W1 空闲很久了", "提醒")
	p.notice = nil
	now = now.Add(panelAutoEvery)
	autoRound(t, p)
	eq(t, len(p.notice), 0, "只提醒一次")
}

// 父进程启动的成员由面板收起；收不成的冷却时间跨检查保留。
func TestPanelAutoRestRests(t *testing.T) {
	if !hostingSupported {
		t.Skip("自动收起只支持 macOS")
	}
	f := newAutoFixture(t)
	pct := int(restRole(f.e, f.id, "W1")["native_compact_pct"].(float64))
	killed := f.host(t, fmt.Sprintf(`,"model":"m","effort":"low","pct":"%d"`, pct))
	now := time.Now()
	p, r := autoPanel(t, f.app(), f.id, &now)
	p.sees(r, "W1", "idle")
	now = now.Add(2 * time.Hour)

	t.Setenv("NAKAMA_FAKE_REX_CLIENTS", "macos,ios")
	autoRound(t, p)
	eq(t, len(*killed), 0, "手机连着不收")
	eq(t, len(p.autorest.failed), 1, "记下冷却")
	t.Setenv("NAKAMA_FAKE_REX_CLIENTS", "macos")
	now = now.Add(panelAutoEvery)
	autoRound(t, p)
	eq(t, len(*killed), 0, "冷却中不再试")
	now = now.Add(autoRetryAfter)
	autoRound(t, p)
	eq(t, len(*killed), 1, "发了一次信号")
	eq(t, restPhase(f.e, f.id, "W1"), restStopping, "等父进程回报")
}

// 结果装入时记空闲起点，定时节拍发起检查。
func TestPanelAutoRestWired(t *testing.T) {
	if !hostingSupported {
		t.Skip("自动收起只支持 macOS")
	}
	f := newAutoFixture(t)
	a := f.app()
	eq(t, a.writeRestAuto(restAuto{Version: 1, Owner: restOwner24h}), nil, "关闭")
	now := time.Now()
	p, r := autoPanel(t, a, f.id, &now)
	p.apply(func(*panel) {
		r.live = &panelLive{view: &teamView{Members: []memberView{{Key: "W1", Status: "idle"}}}}
	})
	eq(t, r.idle["W1"], now, "装入时记下")
	now = now.Add(2 * time.Hour)
	p.tick(now)
	eq(t, p.autorest.busy, true, "节拍发起")
	for p.autorest.busy {
		takeResult(t, p)
	}
	eq(t, p.autorest.prompt, true, "提示")
}

// 没看到代价不能打开：两行没完整画出来过，z、x 不生效。
func TestPanelAutoRestPromptMustBeSeen(t *testing.T) {
	if !hostingSupported {
		t.Skip("自动收起只支持 macOS")
	}
	f := newAutoFixture(t)
	a := f.app()
	eq(t, a.writeRestAuto(restAuto{Version: 1, Owner: restOwner24h}), nil, "关闭")
	now := time.Now()
	p, _ := autoPanel(t, a, f.id, &now)
	p.autorest.prompt = true
	later := func() { now = now.Add(time.Hour) }
	ignored := func(what string) {
		t.Helper()
		for _, k := range []string{"z", "x"} {
			p.key(k)
			eq(t, p.busy, false, what+"："+k)
		}
	}
	hidden := func(what string, cols, rows int) {
		t.Helper()
		screen := drawn(p, cols, rows)
		hasNot(t, screen, "按 z 打开", what+"：不画半截")
		hasNot(t, screen, "代价", what+"：不画半截")
		later()
		ignored(what)
	}

	ignored("还没画过")
	hidden("矮窗口", 80, 3)
	p.key("/")
	hidden("搜索中", 100, 30)
	later()
	p.key("esc")
	eq(t, p.mode, modeList, "退回列表")
	ignored("退回后还没重画")
	has(t, drawn(p, 100, 30), "按 z 打开", "退回后画出")
	ignored("刚画出来")

	later()
	p.allRounds = true
	hidden("全部轮次", 100, 30)
	p.allRounds = false
	drawn(p, 100, 30)
	later()
	p.mode = modeConfirm
	hidden("确认框", 100, 30)
	p.mode = modeList
	drawn(p, 100, 30)
	later()
	hidden("画好后窗口变矮", 80, 3)
	hidden("太窄", 10, 30)

	drawn(p, 100, 30)
	ignored("重新画全后重新计时")
	now = now.Add(panelSettle)
	p.key("z")
	eq(t, p.busy, true, "看过代价后生效")
	takeResult(t, p)
	eq(t, a.restAutoSettings().Enabled, true, "打开")
}

// 面板退出时取消后台收起：信号没发就撤回；手动收起不受影响。
func TestPanelAutoRestCancelled(t *testing.T) {
	if !hostingSupported {
		t.Skip("自动收起只支持 macOS")
	}
	f := newAutoFixture(t)
	pct := int(restRole(f.e, f.id, "W1")["native_compact_pct"].(float64))
	killed := f.host(t, fmt.Sprintf(`,"model":"m","effort":"low","pct":"%d"`, pct))
	now := time.Now()
	p, r := autoPanel(t, f.app(), f.id, &now)
	p.sees(r, "W1", "idle")
	now = now.Add(2 * time.Hour)
	var phase string
	restSetHook(t, "exit-typing", func() {
		phase = restPhase(f.e, f.id, "W1")
		p.autorest.cancel.stop.Store(true)
	})
	autoRound(t, p)
	eq(t, phase, restStopping, "取消发生在写下 stopping 之后")
	eq(t, len(*killed), 0, "没发信号")
	eq(t, restPhase(f.e, f.id, "W1"), "", "撤回")

	manual := f.app()
	restSetHook(t, "exit-typing", func() { manual.stop.Store(true) })
	manual.restMemberAs(f.id, "W1", false)
	eq(t, len(*killed), 1, "手动收起照旧发出")
}

func TestPanelAutoRestStopWaits(t *testing.T) {
	swap(t, &panelAutoStopWait, 300*time.Millisecond)
	p := newPanel(&app{stdout: &syncBuf{}, stderr: &syncBuf{}, st: newStore()})
	start := func() {
		p.autorest = panelAutoRest{busy: true, cancel: &app{}, done: make(chan struct{})}
	}
	start()
	var finished atomic.Bool
	done := p.autorest.done
	go func() {
		time.Sleep(50 * time.Millisecond)
		finished.Store(true)
		close(done)
	}()
	p.cancelAutoRest()
	p.waitAutoRest()
	eq(t, p.autorest.cancel.stop.Load(), true, "置上取消")
	eq(t, finished.Load(), true, "等后台收尾")

	start()
	began := time.Now()
	p.cancelAutoRest()
	p.waitAutoRest()
	eq(t, time.Since(began) >= panelAutoStopWait && time.Since(began) < 5*time.Second, true, "到点照常退出")
}

// 模型写别名的成员不进提醒、也不尝试收起。
func TestAutoRestSkipsAlias(t *testing.T) {
	f := newAutoFixture(t)
	a := f.app()
	team, err := a.st.load(f.id)
	eq(t, err, nil, "读编组")
	team.role("W1").Engine = "cc/haiku:low"
	eq(t, a.save(team), nil, "改成别名")
	mkdirSecure(a.engineFile("", ""))
	writeFile(t, a.engineFile(f.pane, ".json"), []byte("{}"))
	now := time.Now()
	got := a.autoRestCheck([]idleMember{{f.id, "W1", now.Add(-2 * time.Hour)}}, now)
	eq(t, len(got.Reminders), 0, "不提醒")
	eq(t, got.Tried == nil, true, "不尝试")
}

// 自动收起打开时，成员详情写明别名成员为什么不收；放不下就省略，状态照画。
func TestPanelDetailAliasReason(t *testing.T) {
	newEnv(t)
	p, r, _ := detailPanel(t)
	p.a = &app{stdout: &syncBuf{}, stderr: &syncBuf{}, st: newStore()}
	r.disk.team.role("W1").Engine = "cc/haiku:low"
	p.sel.member, p.moved, r.expanded = "W1", true, true
	why := aliasReason("cc/haiku:low")
	hasNot(t, drawn(p, 120, 40), why, "开关关着")
	eq(t, p.a.writeRestAuto(restAuto{Version: 1, Enabled: true, Owner: restOwner24h}), nil, "打开")
	hasNot(t, drawn(p, 120, 40), why, "排版不读盘")
	q := &panel{a: p.a, rows: map[panelKey]*panelRow{}}
	q.probe()
	eq(t, q.autoRestOn, true, "别处打开的设置由 probe 读进内存")
	p.autoRestOn = q.autoRestOn
	has(t, detailOf(t, p, 120, 40), why, "成员详情")
	has(t, strings.Join(p.detail(100, 3), "\n"), why, "矮窗口的单行")
	narrow := strings.Join(p.detail(44, 3), "\n")
	hasNot(t, narrow, why, "窄屏省略")
	has(t, narrow, r.memberState("W1")[:3], "状态还在")
	p.sel.member = "O1"
	hasNot(t, drawn(p, 120, 40), why, "别的成员")
}

// 等锁时取消：马上返回，手里的锁放掉，别人的锁不动；锁空着时取消后仍取得到。
func TestRestLocksStopWaitingWhenCancelled(t *testing.T) {
	st := newStore()
	st.dir = t.TempDir()
	a := &app{stdout: &syncBuf{}, stderr: &syncBuf{}, st: st}
	lock := func(key string) string { return filepath.Join(st.locksDir(), key+".lock") }
	theirs, err := a.restLocks("other", "team-x")
	eq(t, err, nil, "别人持锁")
	defer theirs()
	time.AfterFunc(200*time.Millisecond, func() { a.stop.Store(true) })
	began := time.Now()
	_, err = a.restLocks("rest", "anchor-x", "team-x")
	eq(t, err, errExit, "按取消返回")
	eq(t, time.Since(began) < 3*time.Second, true, "不等满")
	_, statErr := os.Stat(lock("anchor-x"))
	eq(t, os.IsNotExist(statErr), true, "手里的锁已放掉")
	_, statErr = os.Stat(lock("team-x"))
	eq(t, statErr, nil, "别人的锁还在")
	release, err := a.restLocks("rest", "anchor-x")
	eq(t, err, nil, "锁空着照常取")
	release()
}
