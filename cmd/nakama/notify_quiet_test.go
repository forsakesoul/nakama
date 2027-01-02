package main

import (
	"context"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

// fakeDesk 是只问 macOS 的两个查询程序。
type fakeDesk struct {
	asn          string
	front, shown string
	fail         string // 这个程序返回错误
	calls        []string
}

func (d *fakeDesk) run(_ context.Context, name string, args ...string) (string, error) {
	d.calls = append(d.calls, name)
	switch {
	case name == d.fail:
		return "", errors.New("failed")
	case name == "osascript":
		return d.shown, nil
	case args[0] == "front":
		return d.asn, nil
	}
	return d.front, nil
}

// rexWindows：Rex 的主窗口（14 号）在普通层最前，前面有悬浮窗和菜单栏层，旁边是它的条状辅助窗口和别的应用。
const rexWindows = `[11,8,27,640,640],[12,7,25,1500,33],[13,100,0,1500,33],[14,100,0,1500,949],[15,7,0,1500,900]`

// shownOutput 是脚本的输出；fields 按名字覆盖“看着”时的值。
func shownOutput(fields ...string) string {
	v := map[string]string{"session": `"APP/session:s1"`, "remote": "false", "front": "100",
		"windows": "[" + rexWindows + "]", "all": "[" + rexWindows + "]", "idle": "0.5"}
	for i := 0; i+1 < len(fields); i += 2 {
		v[fields[i]] = fields[i+1]
	}
	for _, k := range []string{"session", "remote"} { // 默认查询前后一致
		if _, ok := v[k+"After"]; !ok {
			v[k+"After"] = v[k]
		}
	}
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(v)) {
		parts = append(parts, `"`+k+`":`+v[k])
	}
	return "{" + strings.Join(parts, ",") + "}\n"
}

// lookingDesk：最前应用是 pid 100 的本机 Rex，正显示本地会话。
func lookingDesk() *fakeDesk {
	return &fakeDesk{asn: "ASN:0x0-0x1:\n", front: `"pid"=100` + "\n", shown: shownOutput()}
}

const localRexClient = `{"client_id":"c1","info":{"kind":"app","platform":"macos"},"principal":{"transport":"unix","pid":100}}`

func fakeClients(t *testing.T, clients ...string) {
	t.Setenv("NAKAMA_FAKE_REX_CLIENTS_RAW", `{"clients":[`+strings.Join(clients, ",")+`]}`)
}

func quietEnv(t *testing.T) {
	e := newEnv(t)
	e.fakeRexFixture()
	old := quietBudget
	quietBudget = 30 * time.Second // 假 rex 是子进程，忙机器上起得慢
	t.Cleanup(func() { quietBudget = old })
	fakeClients(t, localRexClient)
}

func TestViewedOnlyWhenEveryFactConfirmed(t *testing.T) {
	// 脚本在这里按 pid 筛，pid 读不出的行就到不了下面的校验。
	has(t, shownSessionScript, "all = list(0);", "全部列表整份交出")
	quietEnv(t)
	view := func(window, extra, layers string) string {
		return `{"active_window_id":"W1","windows":[{"window_id":"` + window + `"` + extra + `,"layers":[` + layers + `]}]}`
	}
	tiled := `{"kind":"tiled","blocks":[{"block_id":"B1"},{"block_id":"B2"}]}`
	float := func(state string) string {
		return `,{"kind":"floating","state":"` + state + `","blocks":[{"block_id":"B9"}]}`
	}
	phone := `{"client_id":"c2","info":{"kind":"app","platform":"ios"},"principal":{"transport":"tailscale","pid":0}}`
	says := func(fields ...string) func(*fakeDesk) {
		return func(d *fakeDesk) { d.shown = shownOutput(fields...) }
	}
	windows := func(list string) func(*fakeDesk) { return says("windows", "["+list+"]") }
	client := func(old, changed string) string { return strings.Replace(localRexClient, old, changed, 1) }
	for name, c := range map[string]struct {
		desk    func(d *fakeDesk)
		clients []string
		view    string
		want    bool
	}{
		"全部对上":                {want: true},
		"另有手机连着":              {clients: []string{phone, localRexClient}, want: true},
		"浮动层已最小化":             {view: view("W1", "", tiled+float("minimized")), want: true},
		"放大的正是它":              {view: view("W1", `,"zoomed_block_id":"B1","tiled_zoomed_block_id":"B1"`, tiled), want: true},
		"lsappinfo 失败":        {desk: func(d *fakeDesk) { d.fail = "lsappinfo" }},
		"没有最前应用":              {desk: func(d *fakeDesk) { d.front = "[ NULL ]" }},
		"front 为空":            {desk: func(d *fakeDesk) { d.asn = "\n" }},
		"最前是别的应用":             {desk: func(d *fakeDesk) { d.front = "  pid = 7 !cgsConnection" }},
		"只有手机":                {clients: []string{phone}},
		"客户端在异机":              {clients: []string{client("unix", "tailscale")}},
		"不是 macOS":            {clients: []string{client("macos", "linux")}},
		"命令行客户端":              {clients: []string{client(`"app"`, `"cli"`)}},
		"客户端已失联":              {clients: []string{client(`"c1"`, `"c1","connection_state":"lost"`)}},
		"客户端读不到":              {clients: []string{`[`}},
		"osascript 失败或超时":     {desk: func(d *fakeDesk) { d.fail = "osascript" }},
		"锁屏或休眠":               {desk: func(d *fakeDesk) { d.shown = "away\n" }},
		"没有自动化授权":             {desk: func(d *fakeDesk) { d.shown = "denied\n" }},
		"pid 后面带别的字":          {desk: func(d *fakeDesk) { d.front = `"pid"=100x` }},
		"两个 pid":              {desk: func(d *fakeDesk) { d.front = `"pid"=100 "pid"=7` }},
		"远端会话":                {desk: says("remote", "true")},
		"不知道是否远端":             {desk: says("remote", "null")},
		"没有当前会话":              {desk: says("session", `"missing value"`)},
		"查询途中切到别的会话":          {desk: says("sessionAfter", `"APP/session:s2"`)},
		"查询途中会话变远端":           {desk: says("remoteAfter", "true")},
		"第二次读不到是否远端":          {desk: says("remoteAfter", "null")},
		"查询途中切走":              {desk: says("front", "7")},
		"没有在屏窗口":              {desk: windows("[21,7,0,1500,900]")},
		"只剩条状辅助窗口":            {desk: windows("[22,100,0,1500,33],[23,7,0,1500,900]")},
		"两个普通窗口":              {desk: windows("[14,100,0,1500,949],[24,100,0,600,400]")},
		"别的窗口在它前面":            {desk: windows("[25,7,0,600,400],[14,100,0,1500,949]")},
		"别家小窗在它前面":            {desk: windows("[26,7,0,600,99],[14,100,0,1500,949]")},
		"别家小窗在辅助条与主窗之间":       {desk: windows("[27,100,0,1500,33],[28,7,0,10,10],[14,100,0,1500,949]")},
		"主窗最小化只剩设置窗":          {desk: says("windows", "[[30,100,0,700,500]]", "all", "[[30,100,0,700,500],[14,100,0,1500,949]]")},
		"两次取样之间设置窗关了":         {desk: says("windows", "[[30,100,0,700,500]]", "all", "[[14,100,0,1500,949]]")},
		"隐藏窗口的 pid 读不到":       {desk: says("all", "[[14,100,0,1500,949],[30,null,0,700,500]]")},
		"窗口号读不到":              {desk: windows("[null,100,0,1500,949]")},
		"全部窗口读不到":             {desk: says("all", "[]")},
		"层级为 null":            {desk: windows("[31,100,null,1500,949]")},
		"别家窗口宽为 null":         {desk: windows("[32,7,0,null,800],[14,100,0,1500,949]")},
		"窗口缺字段":               {desk: windows("[33,100,0,1500]")},
		"窗口字段类型不对":            {desk: windows(`[14,"100",0,1500,949]`)},
		"窗口 pid 不是正整数":        {desk: windows("[34,0,3,1,1],[14,100,0,1500,949]")},
		"窗口层级不是整数":            {desk: windows("[14,100,0,1500,949],[35,7,0.5,600,400]")},
		"窗口大小为负":              {desk: windows("[36,100,0,-1,949],[14,100,0,1500,949]")},
		"窗口高为负":               {desk: windows("[37,100,0,949,-1],[14,100,0,1500,949]")},
		"窗口 pid 有小数":          {desk: windows("[38,100.5,3,1,1],[14,100,0,1500,949]")},
		"全部窗口里字段为 null":       {desk: says("all", "[[14,100,0,1500,949],[39,100,0,null,900]]")},
		"空闲 119 秒":            {desk: says("idle", "119"), want: true},
		"空闲 120 秒":            {desk: says("idle", "120")},
		"空闲读数为负":              {desk: says("idle", "-1")},
		"空闲读数非有限":             {desk: says("idle", "null")},
		"pane 不在当前窗口":         {view: `{"active_window_id":"W2","windows":[{"window_id":"W1","layers":[` + tiled + `]},{"window_id":"W2","layers":[]}]}`},
		"放大了别的 pane":          {view: view("W1", `,"zoomed_block_id":"B2","tiled_zoomed_block_id":"B2"`, tiled)},
		"平铺层放大着别的、焦点不在它":      {view: view("W1", `,"tiled_zoomed_block_id":"B2"`, tiled)},
		"放大的浮动 pane 盖住上层的它":   {view: view("W1", `,"zoomed_block_id":"B9"`, tiled+float("")+`,{"kind":"floating","blocks":[{"block_id":"B1"}]}`)},
		"浮动层盖着":               {view: view("W1", "", tiled+float(""))},
		"session.view 读不到":    {view: `{`},
		"session.view 没有当前窗口": {view: `{"windows":[]}`},
		"放大目标但缺 layers":       {view: `{"active_window_id":"W1","windows":[{"window_id":"W1","zoomed_block_id":"B1"}]}`},
		"放大目标在最小化层":           {view: view("W1", `,"zoomed_block_id":"B1"`, `{"kind":"floating","state":"minimized","blocks":[{"block_id":"B1"}]}`)},
		"平铺层的 block 说是浮动放大":   {view: view("W1", `,"zoomed_block_id":"B1"`, tiled)},
		"平铺放大的目标不在平铺层":        {view: view("W1", `,"tiled_zoomed_block_id":"B1"`, `{"kind":"floating","blocks":[{"block_id":"B1"}]}`)},
		"上层缺 blocks":          {view: view("W1", "", tiled+`,{"kind":"floating"}`)},
		"层缺 kind":             {view: view("W1", "", `{"blocks":[{"block_id":"B1"}]}`)},
		"不认识的层状态":             {view: view("W1", "", `{"kind":"tiled","state":"?","blocks":[{"block_id":"B1"}]}`)},
	} {
		t.Run(name, func(t *testing.T) {
			d := lookingDesk()
			if c.desk != nil {
				c.desk(d)
			}
			if c.clients != nil {
				fakeClients(t, c.clients...)
			}
			if c.view == "" {
				c.view = view("W1", "", tiled)
			}
			t.Setenv("NAKAMA_FAKE_REX_VIEW", c.view)
			a := &app{desktop: d.run}
			eq(t, a.viewed([]string{"B1"})["B1"], c.want, strings.Join(d.calls, " "))
		})
	}
}

// 一批只查一次；没有可判断的 pane 时一次都不查；超出时限照弹。
func TestNotifyBatchAsksOnce(t *testing.T) {
	quietEnv(t)
	d := lookingDesk()
	var got []string
	a := &app{desktop: d.run, notify: func(title, _ string) { got = append(got, title) }}
	a.notifyNow(notification{title: "没有 pane"})
	eq(t, len(d.calls), 0, "没有 pane 时不查")
	shown := func(role, runtime string) notification {
		n := notificationFor(&Team{TeamID: "看着", Runtime: runtime, Roles: map[string]*Role{"W1": {Pane: NullStr(role)}}}, "W1", "", "r")
		n.title = role + runtime
		return n
	}
	t.Setenv("NAKAMA_FAKE_REX_VIEW", `{"active_window_id":"W1","windows":[{"window_id":"W1","layers":[{"kind":"tiled","blocks":[{"block_id":"B1"}]}]}]}`)
	got = nil
	a.notifyNow(shown("B1", "rex"), shown("B2", "rex"), shown("B1", "orca"), shown("B1", ""))
	eq(t, strings.Join(got, ","), "B2rex,B1orca,B1", "只去掉确证看着的 Rex 成员")
	eq(t, strings.Join(d.calls, " "), "lsappinfo lsappinfo osascript", "整批查一次")

	// 结果到手时已过截止：不用。
	t.Cleanup(func() { quietNow = time.Now })
	calls := 0
	quietNow = func() time.Time {
		if calls++; calls == 1 {
			return time.Now()
		}
		return time.Now().Add(time.Hour)
	}
	eq(t, len(a.viewed([]string{"B1"})), 0, "迟到结果不用")
	quietNow = time.Now
	eq(t, len(a.viewed([]string{"B1"})), 1, "按时的结果照用")

	// 超时的查询协程可能还在读 app，之后各用新的。
	quietBudget = 20 * time.Millisecond
	a = &app{notify: a.notify, desktop: func(ctx context.Context, _ string, _ ...string) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}}
	got = nil
	start := time.Now()
	a.notifyNow(shown("B1", "rex"))
	eq(t, len(got), 1, "超时照弹")
	eq(t, time.Since(start) < 10*time.Second, true, "按时限返回")

	// 查询程序不理会取消时，也到点返回。
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	a = &app{desktop: func(context.Context, string, ...string) (string, error) {
		<-release
		return "", errors.New("late")
	}}
	returned := make(chan map[string]bool)
	go func() { returned <- a.viewed([]string{"B1"}) }()
	select {
	case v := <-returned:
		eq(t, len(v), 0, "超时不算看着")
	case <-time.After(10 * time.Second):
		t.Fatal("没有按时限返回")
	}
}

// 定时检查：正看着的成员不弹、不消耗次数，移开视线后照常提醒；混合批只去掉看得见的。
func TestWatchSkipsViewedMember(t *testing.T) {
	e, pane, _, argv := rexAwaitingEnv(t)
	old := quietBudget
	quietBudget = 30 * time.Second
	t.Cleanup(func() { quietBudget = old })
	fakeClients(t, localRexClient)
	d := lookingDesk()
	w := newWatchRun(t, e)
	var a *app
	check := func(after time.Duration) int {
		w.now = w.now.Add(after)
		var buf syncBuf
		a = &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore(), osNotify: sendOSNotification, desktop: d.run}
		a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
		if err := a.dispatch([]string{"attention", "--notify"}); err != nil {
			t.Fatal(buf.String())
		}
		b, _ := os.ReadFile(argv)
		return strings.Count(string(b), "display notification")
	}
	eq(t, check(0), 0, "看着时不弹")
	eq(t, check(6*time.Minute), 0, "仍看着")
	eq(t, slices.Contains(d.calls, "osascript"), true, "确实查过")
	d.front = `"pid"=7`
	eq(t, check(time.Minute), 1, "移开视线后弹")

	// 从磁盘读出的 Rex 编组带得上成员 pane。
	id, _ := e.rexTeam(t)
	team, err := newStore().sub("rex").load(id)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, notificationFor(team, "W1", "", "r").pane, pane, "结构化目标")

	scan := watchScan{teams: map[string]watchTeam{"rex t": {panes: map[string]string{"W1": pane, "W2": "elsewhere"}}}}
	d.front = `"pid"=100`
	due := []string{seenKey("rex", "t", "awaiting_user", "W1", ""), seenKey("rex", "t", "awaiting_user", "W2", "")}
	eq(t, strings.Join(a.unwatched(scan, due), ","), seenKey("rex", "t", "awaiting_user", "W2", ""), "混合批")
}
