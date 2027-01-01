package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

func restReason(err error) string {
	var r *restRefusal
	if errors.As(err, &r) {
		return r.code
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

func TestShikigamiState(t *testing.T) {
	const session, pane = "0123456789abcdef", "block:p1"
	for _, c := range []struct{ name, body, want string }{
		{"没装", "-", "false "},
		{"开着", `{"on":true,"puts":[]}`, "true "},
		{"同会话", `{"on":false,"puts":[{"id":"0123456789abcdef","block":"x"}]}`, "false shikigami_managed"},
		{"同 block", `{"on":false,"puts":[{"id":"other","block":"block:p1"}]}`, "false shikigami_managed"},
		{"无关", `{"on":false,"puts":[{"id":"other","block":"x"}]}`, "false "},
		{"坏 JSON", `{`, "false shikigami_unreadable"},
		{"null", `null`, "false shikigami_unreadable"},
		{"缺 on", `{"puts":[]}`, "false shikigami_unreadable"},
		{"on 类型", `{"on":1,"puts":[]}`, "false shikigami_unreadable"},
		{"on 为空", `{"on":null,"puts":[]}`, "false shikigami_unreadable"},
		{"缺 puts", `{"on":false}`, "false shikigami_unreadable"},
		{"puts 类型", `{"on":false,"puts":{}}`, "false shikigami_unreadable"},
		{"puts 为空", `{"on":false,"puts":null}`, "false shikigami_unreadable"},
		{"缺 id", `{"on":false,"puts":[{}]}`, "false shikigami_unreadable"},
		{"id 类型", `{"on":false,"puts":[{"id":5}]}`, "false shikigami_unreadable"},
		{"id 为空", `{"on":false,"puts":[{"id":""}]}`, "false shikigami_unreadable"},
		{"block 类型", `{"on":false,"puts":[{"id":"x","block":5}]}`, "false shikigami_unreadable"},
		{"block 为空", `{"on":false,"puts":[{"id":"x","block":null}]}`, "false shikigami_unreadable"},
		{"接管项为 null", `{"on":false,"puts":[null]}`, "false shikigami_unreadable"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("OCS_HOME", root)
			if c.body != "-" {
				os.MkdirAll(filepath.Join(root, "lark"), 0o755)
				writeFile(t, filepath.Join(root, "lark", "put-away.json"), []byte(c.body))
			}
			on, err := shikigami(session, pane)
			eq(t, fmt.Sprint(on, " ", restReason(err)), c.want, c.body)
		})
	}
	root := t.TempDir()
	t.Setenv("OCS_HOME", root)
	os.MkdirAll(filepath.Join(root, "lark"), 0o755)
	lock := filepath.Join(root, "lark", "reopen-claude-01234567.lock")
	writeFile(t, lock, nil)
	_, err := shikigami(session, pane)
	eq(t, restReason(err), "shikigami_waking", "正在拉起")
	old := time.Now().Add(-3 * time.Minute)
	os.Chtimes(lock, old, old)
	_, err = shikigami(session, pane)
	eq(t, restReason(err), "", "陈旧的锁不拦")
}

func TestModelChanged(t *testing.T) {
	since := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	turn := func(at, model, effort, extra string) string {
		return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"effort":%q,"perTurnEffort":%q%s,"message":{"model":%q}}`+"\n", at, effort, effort, extra, model)
	}
	const before, after = "2026-01-01T00:00:00Z", "2026-01-03T00:00:00Z"
	command := func(name, at string) string {
		return fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"<command-name>%s</command-name>"}}`+"\n", at, name)
	}
	ok := turn(after, "m", "low", "")
	for name, c := range map[string]struct{ body, want string }{
		"same":           {ok, ""},
		"older process":  {turn(before, "m", "high", "") + command("/model", before), ""},
		"synthetic":      {ok + turn(after, "<synthetic>", "", ""), ""},
		"sidechain":      {ok + turn(after, "x", "low", `,"isSidechain":true`), ""},
		"no turns":       {"", "latest_model"},
		"older model":    {turn(before, "x", "low", ""), "latest_model"},
		"older no model": {turn(before, "", "low", ""), "latest_model"},
		"model":          {turn(after, "x", "low", ""), "turn"},
		"effort":         {turn(after, "m", "high", ""), "turn"},
		"no effort":      {`{"type":"assistant","timestamp":"` + after + `","message":{"model":"m"}}` + "\n", "turn"},
		"model type":     {`{"type":"assistant","timestamp":"` + after + `","message":{"model":1}}` + "\n", "unreadable"},
		"turn no time":   {`{"type":"assistant","message":{"model":"m"}}` + "\n", "unreadable"},
		"/model":         {ok + command("/model", after), "/model"},
		"/effort":        {ok + command("/effort", after), "/effort"},
		"/config":        {ok + command("/config", after), "/config"},
		"untimed":        {ok + `{"type":"user","message":{"content":"<command-name>/model</command-name>"}}` + "\n", "/model"},
		"not at start":   {ok + `{"type":"system","timestamp":"` + after + `","content":"x <command-name>/model</command-name>"}` + "\n", "/model"},
		"text block":     {ok + `{"type":"user","timestamp":"` + after + `","message":{"content":[{"type":"text","text":"<command-name>/effort</command-name>"}]}}` + "\n", "/effort"},
		"tool output":    {ok + `{"type":"user","timestamp":"` + after + `","message":{"content":[{"type":"tool_result","content":"<command-name>/model</command-name>"}]}}` + "\n", ""},
		"bad line":       {ok + "{\n", "unreadable"},
		"truncated":      {ok + `{"type":"user"}`, "unreadable"},
	} {
		eq(t, modelChanged(strings.NewReader(c.body), since, "m", "low"), c.want, name)
	}
}

func TestDurableCronFromEarlierProcess(t *testing.T) {
	line := func(body string) string { return body + "\n" }
	use := func(id, name string) string {
		return line(fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":%q,"name":%q,"input":{}}]}}`, id, name))
	}
	result := func(useID, payload string) string {
		return line(fmt.Sprintf(`{"type":"user","timestamp":"2026-01-01T00:00:00Z","message":{"content":[{"type":"tool_result","tool_use_id":%q}]},"toolUseResult":%s}`, useID, payload))
	}
	since := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	open := func(body string) string {
		got, err := backgroundWork(strings.NewReader(body), since, since)
		if err != nil {
			return "unknown"
		}
		return strings.Join(got, ",")
	}
	create := func(payload string) string { return use("u1", "CronCreate") + result("u1", payload) }
	remove := func(payload string) string { return use("u2", "CronDelete") + result("u2", payload) }
	durable := create(`{"id":"c1","durable":true}`)
	for name, c := range map[string]struct{ body, want string }{
		"持久":         {durable, "CronCreate c1"},
		"会话内":        {create(`{"id":"c1","durable":false}`), ""},
		"缺 durable":  {create(`{"id":"c1"}`), "CronCreate c1"},
		"durable 类型": {create(`{"id":"c1","durable":"no"}`), "CronCreate c1"},
		"缺 id":       {create(`{"durable":true}`), "unknown"},
		"id 类型":      {create(`{"id":1,"durable":true}`), "unknown"},
		"结果读不出":      {create(`"oops"`), "unknown"},
		"删掉了":        {durable + remove(`{"id":"c1"}`), ""},
		"删除缺 id":     {durable + remove(`{}`), "CronCreate c1"},
		"删除结果读不出":    {durable + remove(`"oops"`), "CronCreate c1"},
	} {
		eq(t, open(c.body), c.want, name)
	}
}

func TestLaunchArgs(t *testing.T) {
	for line, want := range map[string]string{
		"claude --model m --effort low":   "m low true",
		"claude --model=m --effort=low":   "m low true",
		"claude":                          "  true",
		"claude --model m --model n":      "  false",
		"claude --effort low --effort=hi": "  false",
		"claude --model":                  "  false",
		"claude --model --effort low":     "  false",
		"claude --model= --effort low":    "  false",
	} {
		model, effort, ok := launchArgs(strings.Fields(line))
		eq(t, fmt.Sprint(model, " ", effort, " ", ok), want, line)
	}
	for _, c := range []struct {
		values []string
		want   string
	}{{nil, "0 true"}, {[]string{"40"}, "40 true"}, {[]string{""}, "0 false"}, {[]string{"x"}, "0 false"}, {[]string{"40", "40"}, "40 false"}} {
		n, ok := launchPct(c.values)
		eq(t, fmt.Sprint(n, " ", ok), c.want, strings.Join(c.values, ","))
	}
}

func TestPasteState(t *testing.T) {
	var p pasteState
	for _, step := range []struct {
		in, out string
		open    bool
	}{
		{"a\x1b[20", "a", false}, {"0~b", "", true}, {"\r", "", true}, {"c\x1b[2", "", true}, {"01~d", "d", false},
		{"\x1b[A", "\x1b[A", false}, {"\x1b[200~x\x1b[201~y", "y", false},
	} {
		eq(t, string(p.feed([]byte(step.in))), step.out, step.in)
		eq(t, p.open, step.open, step.in)
	}
}

// 手动收起也要过的几项。
func TestRestLaunchAndRecoveryAdmission(t *testing.T) {
	e, id := restEnv(t)
	refused := func(want, why string) {
		t.Helper()
		ok, out := e.run("rest", "--team", id, "--member", "W1")
		eq(t, ok, false, why+out)
		has(t, out, want, why)
		eq(t, restPhase(e, id, "W1"), "", why)
	}
	command, env := procCommand, procEnv
	procCommand = func(int) []string { return nil }
	refused("读不到引擎进程的启动参数", "读不到")
	procCommand = func(int) []string { return []string{"vim"} }
	refused("读不到引擎进程的启动参数", "不是引擎程序")
	procCommand = func(int) []string { return []string{"claude", "--model", "a", "--model", "b"} }
	refused("读不到引擎进程的启动参数", "参数出现两次")
	procCommand, procEnv = command, func(int) string { return "claude" }
	refused("native_compact_not_injected", "没带压缩比例")
	procEnv = func(int) string { return "claude CLAUDE_AUTOCOMPACT_PCT_OVERRIDE=999" }
	refused("native_compact_mismatch", "压缩比例不是记录的值")
	procEnv = env

	state := filepath.Join(os.Getenv("OCS_HOME"), "lark", "put-away.json")
	os.MkdirAll(filepath.Dir(state), 0o755)
	writeFile(t, state, []byte(fmt.Sprintf(`{"on":false,"puts":[{"id":%q}]}`, restSession(e, id, "W1"))))
	refused("Shikigami", "式神在管")
	writeFile(t, state, []byte(`{"on":true,"puts":[]}`))

	os.Remove(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "p", restSession(e, id, "W1")+".jsonl"))
	refused("收起后无法恢复", "会话记录没了")
}

// autoFixture 是一个满足全部自动收起条件的 W1：各项时间都在两小时前。
type autoFixture struct {
	e             *tenv
	id, key, pane string
	session       string
	pid           int
	record        string
	past          time.Time
}

const autoTurn = `{"type":"assistant","timestamp":"2026-01-01T00:00:01Z","effort":"low","perTurnEffort":"low","message":{"model":"m"}}` + "\n"

func newAutoFixture(t *testing.T, member ...string) *autoFixture {
	t.Helper()
	e := newEnv(t)
	e.fakeRexFixture()
	e.rawConfig(`{ "default_profile": { "owner": "cc/m:low", "worker": "cc/m:low", "advisor": "cc/m:low" }, "projects": {} }`)
	e.mustRun("up")
	id, _ := e.rexTeam(t)
	e.mustRun("init", "--team", id)
	key, other := "W1", "O1"
	if len(member) > 0 {
		key, other = member[0], "W1"
	}
	restReady(e, id, key)
	t.Setenv("NAKAMA_FAKE_REX_CLIENTS", "macos,linux")
	t.Setenv("NAKAMA_FAKE_REX_FOCUS", rexPane(e, id, other))
	f := &autoFixture{e: e, id: id, key: key, pane: rexPane(e, id, key), session: restSession(e, id, key), past: time.Now().Add(-25 * time.Hour)}
	f.pid, _ = rex.New().AgentPID(f.pane)
	f.record = filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "sessions", fmt.Sprintf("%d.json", f.pid))
	f.writeRecord(t, "", "")
	f.setUpdated(f.past.Format(time.RFC3339Nano))
	f.transcript(t, autoTurn)
	eq(t, f.app().writeRestAuto(restAuto{Version: 1, Enabled: true, Owner: restOwner24h}), nil, "打开")
	return f
}

func (f *autoFixture) app() *app {
	return &app{stdout: &syncBuf{}, stderr: &syncBuf{}, rt: rex.New(), st: newStore().sub("rex"), root: pluginRoot(), poll: 10 * time.Millisecond, diag: &diagRec{}}
}

// writeRecord 写会话登记；field 非空时把那一项换成 value，"-" 表示删掉。
func (f *autoFixture) writeRecord(t *testing.T, field, value string) {
	ms := fmt.Sprint(f.past.UnixMilli())
	fields := [][2]string{{"pid", fmt.Sprint(f.pid)}, {"sessionId", `"` + f.session + `"`}, {"startedAt", "1577836800000"}, {"statusUpdatedAt", ms}, {"promptedAt", ms}}
	var parts []string
	for _, kv := range fields {
		if kv[0] == field {
			kv[1] = value
		}
		if kv[1] != "-" {
			parts = append(parts, `"`+kv[0]+`":`+kv[1])
		}
	}
	writeFile(t, f.record, []byte("{"+strings.Join(parts, ",")+"}"))
}

func (f *autoFixture) setUpdated(at string) {
	f.e.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.Prog != nil {
				b.Prog.UpdatedAt = at
			}
		}
	})
}

func (f *autoFixture) transcript(t *testing.T, extra string) {
	f.e.writeRestTranscript(f.session, extra)
	path := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "p", f.session+".jsonl")
	if err := os.Chtimes(path, f.past, f.past); err != nil {
		t.Fatal(err)
	}
}

func (f *autoFixture) why(t *testing.T) string {
	a := f.app()
	team, err := a.st.load(f.id)
	if err != nil {
		t.Fatal(err)
	}
	return restReason(a.autoBlocker(team, "W1", time.Now()))
}

// 每一项给缺失、类型不对、为空的输入，都不收。
func TestAutoRestAdmission(t *testing.T) {
	f := newAutoFixture(t)
	eq(t, f.why(t), "", "全部满足")
	view := func(focus string) string {
		return fmt.Sprintf(`{"windows":[{%s"layers":[{"blocks":[{"block_id":%q}]}]}]}`, focus, f.pane)
	}
	env := func(name, value string) func() { return func() { t.Setenv(name, value) } }
	record := func(field, value string) func() { return func() { f.writeRecord(t, field, value) } }
	shiki := func(body string) func() {
		return func() {
			path := filepath.Join(os.Getenv("OCS_HOME"), "lark", "put-away.json")
			os.MkdirAll(filepath.Dir(path), 0o755)
			writeFile(t, path, []byte(body))
		}
	}
	turn := func(body string) func() { return func() { f.transcript(t, body) } }
	const head = `{"type":"assistant","timestamp":"2026-01-01T00:00:01Z","effort":"low","perTurnEffort":"low","message":{`
	future := fmt.Sprint(time.Now().Add(time.Hour).UnixMilli())
	type row struct {
		name, want string
		set        func()
	}
	rows := []row{
		{"焦点缺失", "focus_unknown", env("NAKAMA_FAKE_REX_VIEW", view(""))},
		{"焦点类型", "focus_unknown", env("NAKAMA_FAKE_REX_VIEW", view(`"focused_block_id":1,`))},
		{"焦点为空", "focus_unknown", env("NAKAMA_FAKE_REX_VIEW", view(`"focused_block_id":"",`))},
		{"焦点在窗外", "focus_unknown", env("NAKAMA_FAKE_REX_VIEW", view(`"focused_block_id":"block:zz",`))},
		{"是焦点", "focused", env("NAKAMA_FAKE_REX_FOCUS", f.pane)},
		{"设备缺失", "devices_unknown", env("NAKAMA_FAKE_REX_CLIENTS_RAW", `{}`)},
		{"设备类型", "devices_unknown", env("NAKAMA_FAKE_REX_CLIENTS_RAW", `{"clients":1}`)},
		{"设备为空", "devices_unknown", env("NAKAMA_FAKE_REX_CLIENTS_RAW", `{"clients":null}`)},
		{"ios", "mobile_client", env("NAKAMA_FAKE_REX_CLIENTS", "macos,ios")},
		{"web", "mobile_client", env("NAKAMA_FAKE_REX_CLIENTS", "web")},
		{"平台为空", "mobile_client", env("NAKAMA_FAKE_REX_CLIENTS", "macos,")},
		{"式神为 null", "shikigami_unreadable", shiki(`null`)},
		{"式神缺字段", "shikigami_unreadable", shiki(`{}`)},
		{"式神开着", "shikigami_on", shiki(`{"on":true,"puts":[]}`)},
		{"状态时间缺失", "idle_unknown", func() { f.setUpdated("") }},
		{"状态时间类型", "idle_unknown", func() { f.setUpdated("12") }},
		{"状态时间在 2020 前", "idle_unknown", func() { f.setUpdated("1999-01-01T00:00:00Z") }},
		{"状态刚变过", "not_idle_yet", func() { f.setUpdated(time.Now().Format(time.RFC3339Nano)) }},
		{"刚收到过提示", "not_idle_yet", record("promptedAt", fmt.Sprint(time.Now().UnixMilli()))},
		{"登记刚变过", "not_idle_yet", record("statusUpdatedAt", fmt.Sprint(time.Now().UnixMilli()))},
		{"startedAt 在未来", "idle_unknown", record("startedAt", future)},
		{"statusUpdatedAt 在未来", "idle_unknown", record("statusUpdatedAt", future)},
		{"promptedAt 是 0", "idle_unknown", record("promptedAt", "0")},
		{"没有回复记录", "model_unverified", turn("")},
		{"回复缺模型", "model_unverified", turn(head + `}}` + "\n")},
		{"回复模型类型", "model_unverified", turn(head + `"model":1}}` + "\n")},
		{"回复模型为空", "model_unverified", turn(head + `"model":""}}` + "\n")},
		{"换过模型", "model_unverified", turn(autoTurn + `{"type":"user","message":{"content":"<command-name>/model</command-name>"}}` + "\n")},
		{"屏幕 effort 不同", "model_unverified", func() {
			t.Setenv("NAKAMA_FAKE_REX_SCREEN", f.pane)
			t.Setenv("NAKAMA_FAKE_REX_SCREEN_TEXT", "  ● high · /effort\n")
		}},
		{"开关关着", "auto_off", func() { f.app().writeRestAuto(restAuto{Version: 1, Owner: restOwner24h}) }},
	}
	for _, field := range []string{"pid", "sessionId", "startedAt", "statusUpdatedAt", "promptedAt"} {
		if field != "promptedAt" {
			rows = append(rows, row{field + " 缺失", "idle_unknown", record(field, "-")})
		}
		rows = append(rows, row{field + " 类型", "idle_unknown", record(field, `{}`)}, row{field + " 为空", "idle_unknown", record(field, "null")})
	}
	rows = append(rows, row{"promptedAt 缺失用 startedAt", "", record("promptedAt", "-")})
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			defer func() {
				os.Setenv("NAKAMA_FAKE_REX_VIEW", "")
				os.Setenv("NAKAMA_FAKE_REX_FOCUS", rexPane(f.e, f.id, "O1"))
				os.Setenv("NAKAMA_FAKE_REX_CLIENTS_RAW", "")
				os.Setenv("NAKAMA_FAKE_REX_CLIENTS", "macos,linux")
				os.Setenv("NAKAMA_FAKE_REX_SCREEN", "")
				os.RemoveAll(filepath.Join(os.Getenv("OCS_HOME"), "lark"))
				f.writeRecord(t, "", "")
				f.setUpdated(f.past.Format(time.RFC3339Nano))
				f.transcript(t, autoTurn)
				f.app().writeRestAuto(restAuto{Version: 1, Enabled: true, Owner: restOwner24h})
			}()
			r.set()
			eq(t, f.why(t), r.want, r.name)
		})
	}
	eq(t, f.why(t), "", "恢复原状")
}

// host 让 W1 看起来由一个在场的父进程托管；返回发过信号的进程号。
func (f *autoFixture) host(t *testing.T, triple string) *[]int {
	t.Helper()
	a := f.app()
	if err := mkdirSecure(a.engineFile("", "")); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(a.engineFile(f.pane, ".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil || syscall.Flock(int(lock.Fd()), syscall.LOCK_EX) != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lock.Close() })
	writeFile(t, a.engineFile(f.pane, ".json"), []byte(fmt.Sprintf(`{"version":1,"pid":4000000,"start":"s","team":%q,"member":%q,"engine_pid":%d,"engine_start":"s"%s}`, f.id, f.key, f.pid, triple)))
	info, kill, wait := procInfo, killEngine, restExitWait
	t.Cleanup(func() { procInfo, killEngine, restExitWait = info, kill, wait })
	procInfo = func(pid int) (int, string, bool) { return 4000000, "s", true }
	killed := &[]int{}
	killEngine = func(pid int) error { *killed = append(*killed, pid); return nil }
	restExitWait = 100 * time.Millisecond
	return killed
}

// 父进程登记的三项和记录逐项比较。
func TestAutoRestRegistry(t *testing.T) {
	f := newAutoFixture(t)
	pct := fmt.Sprint(int(restRole(f.e, f.id, "W1")["native_compact_pct"].(float64)))
	good := map[string]string{"model": `"m"`, "effort": `"low"`, "pct": `"` + pct + `"`}
	triple := func(field, value string) (s string) {
		for _, k := range []string{"model", "effort", "pct"} {
			v := good[k]
			if k == field {
				v = value
			}
			if v != "-" {
				s += fmt.Sprintf(`,"%s":%s`, k, v)
			}
		}
		return s
	}
	killed := f.host(t, triple("", ""))
	procCommand = func(int) []string { return nil } // 托管成员不读 ps
	try := func() string { return restReason(f.app().restMemberAs(f.id, "W1", true)) }
	for _, field := range []string{"model", "effort", "pct"} {
		for _, value := range []string{"-", `""`, `7`} {
			writeFile(t, f.app().engineFile(f.pane, ".json"), []byte(fmt.Sprintf(`{"version":1,"pid":4000000,"start":"s","team":%q,"member":"W1","engine_pid":%d,"engine_start":"s"%s}`, f.id, f.pid, triple(field, value))))
			// 类型不对时整条登记读不出，按没有托管去读 ps，这里同样读不到。
			eq(t, try(), "launch_unreadable", field+"="+value)
			eq(t, len(*killed), 0, field+value)
			eq(t, restPhase(f.e, f.id, "W1"), "", field+value)
		}
	}
}

// 复核通过后才写 stopping；发信号前在设置锁里重读开关、角色和焦点。
func TestAutoRestSignal(t *testing.T) {
	f := newAutoFixture(t)
	pct := fmt.Sprint(int(restRole(f.e, f.id, "W1")["native_compact_pct"].(float64)))
	killed := f.host(t, `,"model":"m","effort":"low","pct":"`+pct+`"`)
	try := func() string { return restReason(f.app().restMemberAs(f.id, "W1", true)) }

	for name, c := range map[string]struct {
		want string
		race func()
	}{
		"off 与动手交错": {"auto_off", func() { f.app().writeRestAuto(restAuto{Version: 1, Owner: restOwner24h}) }},
		"切成焦点":      {"focused", func() { os.Setenv("NAKAMA_FAKE_REX_FOCUS", f.pane) }},
	} {
		restSetHook(t, "exit-typing", func() {
			eq(t, restPhase(f.e, f.id, "W1"), "stopping", "此时已写 stopping")
			c.race()
		})
		eq(t, try(), c.want, name)
		eq(t, len(*killed), 0, name)
		eq(t, restPhase(f.e, f.id, "W1"), "", name)
		os.Setenv("NAKAMA_FAKE_REX_FOCUS", rexPane(f.e, f.id, "O1"))
		eq(t, f.app().writeRestAuto(restAuto{Version: 1, Enabled: true, Owner: restOwner24h}), nil, name)
	}
	restSetHook(t, "exit-typing", func() {})
	eq(t, try(), "exit_timeout", "假引擎不退出")
	eq(t, fmt.Sprint(*killed), fmt.Sprint([]int{f.pid}), "只发一次")
}

// 两次读到的登记不一致，或父进程在场却核不清：撤回，不向 pane 键入。
func TestRestHostingUnclear(t *testing.T) {
	f := newAutoFixture(t)
	f.host(t, "")
	for _, c := range []struct {
		name, want string
		fails      int
	}{{"门外读不到", "state_changed", 2}, {"一直核不清", "hosting_unknown", 1 << 30}} {
		calls := 0
		fails := c.fails
		procInfo = func(int) (int, string, bool) {
			calls++
			return 4000000, "s", calls > fails
		}
		procEnv = func(int) string {
			return "claude CLAUDE_AUTOCOMPACT_PCT_OVERRIDE=" + fmt.Sprint(int(restRole(f.e, f.id, "W1")["native_compact_pct"].(float64)))
		}
		if c.fails == 2 {
			writeFile(t, f.app().engineFile(f.pane, ".json"), []byte(fmt.Sprintf(`{"version":1,"pid":4000000,"start":"s","team":%q,"member":"W1","engine_pid":%d,"engine_start":"s","model":"m","effort":"low","pct":"40"}`, f.id, f.pid)))
		}
		before := restExitInputs(f.e, f.pane)
		eq(t, restReason(f.app().restMemberAs(f.id, "W1", false)), c.want, c.name)
		eq(t, restExitInputs(f.e, f.pane), before, c.name)
		eq(t, restPhase(f.e, f.id, "W1"), "", c.name)
	}
}

// 默认关闭时 rebind 不多查任何成员；打开过之后也只查 cc。
func TestOrphanBlocker(t *testing.T) {
	f := newAutoFixture(t)
	a := f.app()
	live := &Role{Engine: "cc/m:low", Identity: &Ident{Kind: "claude", Session: f.session, PaneID: f.pane}}
	// 本测试进程充当还活着的引擎。
	writeFile(t, filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "sessions", fmt.Sprintf("%d.json", os.Getpid())),
		[]byte(fmt.Sprintf(`{"pid":%d,"sessionId":%q}`, os.Getpid(), f.session)))
	eq(t, a.orphanBlocker(live) != "", true, "打开着且会话还活着")
	pi := &Role{Engine: "pi/m", Identity: &Ident{Kind: "pi", Session: "s", PaneID: f.pane}}
	eq(t, a.orphanBlocker(pi), "", "Pi 照旧")
	eq(t, a.writeRestAuto(restAuto{Version: 1, Owner: restOwner24h}), nil, "关闭")
	eq(t, a.orphanBlocker(live), "", "从没托管过")
	mkdirSecure(a.engineFile("", ""))
	writeFile(t, a.engineFile(f.pane, ".lock"), nil)
	eq(t, a.orphanBlocker(live) != "", true, "关掉前托管过")
}

func TestRestAutoSwitch(t *testing.T) {
	e := newEnv(t)
	_ = e
	a := &app{stdout: &syncBuf{}, stderr: &syncBuf{}, st: newStore()}
	eq(t, a.cmdRestAuto([]string{"on"}) != nil, true, "不支持的宿主拒绝")
	_, err := os.Stat(a.restAutoPath())
	eq(t, errors.Is(err, os.ErrNotExist), true, "不写设置")
	a.st = newStore().sub("rex")
	eq(t, a.writeRestAuto(restAuto{Version: 1, Owner: restOwner24h, Asked: true}), nil, "用命令关掉过")
	if hostingSupported {
		a.rt = rex.New()
		eq(t, a.answerRestAutoPrompt(true), nil, "迟到的答复")
		eq(t, a.restAutoSettings().Enabled, false, "不盖掉更新的 off")
	}
}

// 面板每分钟的检查：没有候选时不问宿主；只提醒没有登记的成员；关着时提示一次。
func TestAutoRestCheck(t *testing.T) {
	f := newAutoFixture(t)
	e, id, a := f.e, f.id, f.app()
	eq(t, a.writeRestAuto(restAuto{Version: 1, Owner: restOwner24h}), nil, "关闭")
	now := time.Now()
	check := func(members ...idleMember) autoRestResult { return a.autoRestCheck(members, now) }
	long := idleMember{id, "W1", now.Add(-2 * time.Hour)}
	short := idleMember{id, "W1", now.Add(-time.Minute)}
	owner := idleMember{id, "O1", now.Add(-2 * time.Hour)}
	zero := idleMember{id, "W1", time.Time{}}
	calls := e.rexCount("")
	eq(t, check(short, owner, zero).Prompt, false, "没有满阈值的")
	eq(t, check(long).Prompt, true, "关着且没问过")
	if !hostingSupported {
		return
	}
	eq(t, a.answerRestAutoPrompt(false), nil, "不再提示")
	eq(t, check(long).Prompt, false, "问过了")
	eq(t, a.writeRestAuto(restAuto{Version: 1, Enabled: true, Owner: restOwner24h}), nil, "打开")
	got := check(long, short, owner, zero)
	eq(t, len(got.Reminders), 1, "只提醒")
	eq(t, got.Tried == nil, true, "没有登记的不收")
	eq(t, e.rexCount(""), calls, "以上都不问宿主")

	mkdirSecure(a.engineFile("", ""))
	writeFile(t, a.engineFile(f.pane, ".json"), []byte("{}"))
	began := time.Now()
	got = check(long)
	eq(t, got.Tried != nil, true, "尝试收起")
	eq(t, got.Err != nil, true, "登记认不出，收不成")
	eq(t, a.autoFailed[id+"/W1"].After(now), true, "冷却从失败那一刻算")
	eq(t, a.autoFailed[id+"/W1"].Sub(now) <= time.Since(began), true, "只差这次尝试的耗时")
	eq(t, check(long).Tried == nil, true, "1 小时内不再试")
	now = now.Add(autoRetryAfter + time.Minute)
	eq(t, check(long).Tried != nil, true, "过后再试")
}

// 信号发出前重读“Owner 不收”。
func TestAutoRestOwnerNever(t *testing.T) {
	f := newAutoFixture(t, "O1")
	pct := int(restRole(f.e, f.id, "O1")["native_compact_pct"].(float64))
	killed := f.host(t, fmt.Sprintf(`,"model":"m","effort":"low","pct":"%d"`, pct))
	restSetHook(t, "exit-typing", func() { f.app().writeRestAuto(restAuto{Version: 1, Enabled: true, Owner: restOwnerKeep}) })
	eq(t, restReason(f.app().restMemberAs(f.id, "O1", true)), "auto_off", "Owner 改成不收")
	eq(t, len(*killed), 0, "没发信号")
}

// 等设置锁期间成员开始工作或输入框有了内容，不发信号。
func TestAutoRestRecheckIdle(t *testing.T) {
	f := newAutoFixture(t)
	pct := int(restRole(f.e, f.id, "W1")["native_compact_pct"].(float64))
	killed := f.host(t, fmt.Sprintf(`,"model":"m","effort":"low","pct":"%d"`, pct))
	for want, change := range map[string]func(state string){
		"busy": func(state string) {
			f.e.rexEditState(func(st *fakeRexState) {
				for _, b := range st.Blocks {
					if b.ID == f.pane {
						b.Prog.State = state
					}
				}
			})
		},
		"input_draft": func(state string) {
			screen := ""
			if state == "working" {
				screen = f.pane
			}
			os.Setenv("NAKAMA_FAKE_REX_SCREEN", screen)
			os.Setenv("NAKAMA_FAKE_REX_SCREEN_TEXT", "────\n❯ draft\n────\n")
		},
	} {
		restSetHook(t, "exit-typing", func() { change("working") })
		if got := restReason(f.app().restMemberAs(f.id, "W1", true)); !strings.HasPrefix(got, want) {
			t.Errorf("%s: got %s", want, got)
		}
		eq(t, len(*killed), 0, want)
		change("idle")
	}
}

// restBehindTeamLock 让手动收起过完准入、确实停在编组锁上，这时执行 change 再放锁。
func restBehindTeamLock(t *testing.T, e *tenv, id string, change func()) string {
	t.Helper()
	restLockWait = 30 * time.Second
	release, err := (&app{st: newStore().sub("rex")}).restLocks("test", "team-"+id)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() {
		_, out := e.run("rest", "--team", id, "--member", "W1")
		done <- out
	}()
	buf := make([]byte, 1<<20)
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(string(buf[:goruntime.Stack(buf, true)]), "(*app).withRestTeam("); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			release()
			t.Fatalf("没有停到编组锁上：%s", <-done)
		}
	}
	change()
	release()
	return <-done
}

// 等编组锁期间成员开始工作：不键入、不写状态。
func TestRestRecheckAfterTeamLock(t *testing.T) {
	e, id := restEnv(t)
	pane := rexPane(e, id, "W1")
	out := restBehindTeamLock(t, e, id, func() {
		e.rexEditState(func(st *fakeRexState) {
			for _, b := range st.Blocks {
				if b.ID == pane {
					b.Prog.State = "working"
				}
			}
		})
	})
	has(t, out, "busy", "拒绝原因")
	eq(t, restExitInputs(e, pane), 0, "没有键入")
	eq(t, restPhase(e, id, "W1"), "", "没有写 stopping")
}

// 等编组锁期间那个 pane 换了会话：托管与否都不能收，否则恢复的是旧会话。
func TestRestRecheckSessionSwap(t *testing.T) {
	for _, hosted := range []bool{false, true} {
		t.Run(fmt.Sprintf("hosted=%t", hosted), func(t *testing.T) {
			f := newAutoFixture(t)
			killed := &[]int{}
			if hosted {
				pct := int(restRole(f.e, f.id, "W1")["native_compact_pct"].(float64))
				killed = f.host(t, fmt.Sprintf(`,"model":"m","effort":"low","pct":"%d"`, pct))
			}
			out := restBehindTeamLock(t, f.e, f.id, func() {
				f.session = "11111111-2222-3333-4444-555555555555"
				f.writeRecord(t, "", "")
			})
			has(t, out, "binding=", "按身份拒绝")
			eq(t, restExitInputs(f.e, f.pane), 0, "没有键入")
			eq(t, len(*killed), 0, "没有发信号")
			eq(t, restPhase(f.e, f.id, "W1"), "", "没有写 stopping")
		})
	}
}

// 默认关闭时启动、唤醒键入的命令不带父进程；打开后才套上。四处入口都只经 hostedLine。
func TestHostedOnlyWhenEnabled(t *testing.T) {
	e := newEnv(t)
	e.fakeRexFixture()
	e.rawConfig(`{ "default_profile": { "owner": "cc/m:low", "worker": "cc/m:low", "advisor": "cc/m:low" }, "projects": {} }`)
	e.mustRun("up")
	id, _ := e.rexTeam(t)
	e.mustRun("init", "--team", id)
	restReady(e, id, "W1")
	e.mustRun("rest", "--team", id, "--member", "W1")
	e.mustRun("wake", "--team", id, "--member", "W1")
	for _, c := range e.rexCalls() {
		if strings.Contains(c, runEngineCommand) || strings.Contains(c, "nk-run") {
			t.Fatalf("默认关闭时不应托管：%s", c)
		}
	}
	a := &app{st: newStore().sub("rex"), rt: rex.New()}
	line := "cc --model m --effort low"
	eq(t, a.hostedLine(id, "W1", rexPane(e, id, "W1"), "cc/m:low", line), line, "关闭")
	// 走命令行打开：这条命令不带 --team，运行时只能从上下文认。
	if !hostingSupported {
		return
	}
	t.Setenv("NAKAMA_RUNTIME", "")
	e.mustRun("rest", "auto", "on")
	eq(t, a.restAutoSettings().Enabled, true, "打开")
	got := a.hostedLine(id, "W1", "B0", "cc/m:low", line)
	eq(t, strings.Contains(got, runEngineCommand), true, got)
}

// 托管登记、锁、引擎进程三项缺一项都按没有托管；版本不认识同样。
func TestHostedEngineChecks(t *testing.T) {
	f := newAutoFixture(t)
	record := func(version, pid int) {
		writeFile(t, f.app().engineFile(f.pane, ".json"), []byte(fmt.Sprintf(`{"version":%d,"pid":4000000,"start":"s","team":%q,"member":"W1","engine_pid":%d,"engine_start":"s"}`, version, f.id, pid)))
	}
	hosted := func() bool {
		a := f.app()
		tm, err := a.st.load(f.id)
		if err != nil {
			t.Fatal(err)
		}
		_, ok := a.hostedEngine(tm, "W1")
		return ok
	}
	eq(t, mkdirSecure(f.app().engineFile("", "")), nil, "目录")
	record(engineRecordV, f.pid)
	eq(t, hosted(), false, "没有父进程持锁")
	f.host(t, "")
	eq(t, hosted(), true, "三项齐全")
	record(engineRecordV+1, f.pid)
	eq(t, hosted(), false, "版本不认识")
	record(engineRecordV, f.pid+1)
	eq(t, hosted(), false, "引擎进程不是上报状态的那个")
	record(engineRecordV, f.pid)
	for name, info := range map[string]func(int) (int, string, bool){
		"父进程号不符":  func(int) (int, string, bool) { return 1, "s", true },
		"启动时间变了":  func(int) (int, string, bool) { return 4000000, "later", true },
		"读不到进程信息": func(int) (int, string, bool) { return 0, "", false },
	} {
		procInfo = info
		eq(t, hosted(), false, name)
	}
}

// 模型写别名的成员不自动收起，开关打开时状态里写明原因。
func TestAutoRestAliasModel(t *testing.T) {
	eq(t, autoEngine("cc/haiku:low"), false, "别名")
	eq(t, autoEngine("cc/claude-haiku-5-5:low"), true, "全名")
	e := newEnv(t)
	e.fakeRexFixture()
	e.rawConfig(`{ "default_profile": { "owner": "cc/haiku:low", "worker": "cc/claude-x:low", "advisor": "cc/claude-x:low" }, "projects": {} }`)
	e.mustRun("up")
	id, _ := e.rexTeam(t)
	why := aliasReason("cc/haiku:low")
	eq(t, strings.Count(e.mustRun("status", "--team", id), why), 0, "关闭时不提")
	a := &app{st: newStore().sub("rex")}
	eq(t, a.writeRestAuto(restAuto{Version: 1, Enabled: true, Owner: restOwner24h}), nil, "打开")
	eq(t, strings.Count(e.mustRun("status", "--team", id), why), 1, "只有别名成员")
}

// off 和收起动手前的重读用同一把锁，在任何终端里运行都一样。
func TestRestAutoOffWaitsForExit(t *testing.T) {
	e := newEnv(t)
	restLock := restLockWait
	t.Cleanup(func() { restLockWait = restLock })
	restLockWait = 30 * time.Second
	release, err := (&app{st: newStore().sub("rex")}).restLocks("rest-auto", restAutoLock)
	eq(t, err, nil, "占住收起用的锁")
	done := make(chan bool, 1)
	go func() {
		ok, _ := e.run("rest", "auto", "off")
		done <- ok
	}()
	select {
	case <-done:
		release()
		t.Fatal("off 没有等收起用的那把锁")
	case <-time.After(time.Second):
	}
	release()
	eq(t, <-done, true, "放锁后完成")
}

// 在普通终端里打开：说明要在 Rex 的窗格里运行。
func TestRestAutoOnOutsideRex(t *testing.T) {
	e := newEnv(t)
	has(t, e.mustFail("rest", "auto", "on"), "请在 Rex 的窗格里运行", "提示去处")
}
