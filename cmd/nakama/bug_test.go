package main

import (
	"bufio"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

type bugEnv struct {
	a      *app
	st     store
	out    *syncBuf
	opened []string
	repo   string
}

// newBugEnv 造一个编组、一条带私人内容的失败记录和一条 panic。
func newBugEnv(t *testing.T, input string) *bugEnv {
	t.Helper()
	st, dir := diagEnv(t)
	t.Setenv("NAKAMA_RUNTIME", "rex")
	home, _ := os.UserHomeDir()
	e := &bugEnv{st: st, out: &syncBuf{}, repo: home + "/work/secret-client-repo"}
	teams := filepath.Join(dir, "runtimes", "rex", "teams")
	tasks := filepath.Join(t.TempDir(), "tasks")
	os.MkdirAll(teams, 0o700)
	os.MkdirAll(filepath.Join(tasks, "客户甲迁移"), 0o700)
	os.MkdirAll(filepath.Join(tasks, "acme-migration"), 0o700)
	os.WriteFile(filepath.Join(teams, "task_0123456789ab.json"), []byte(`{"cwd":"`+e.repo+`","task_dir":"`+tasks+`"}`), 0o600)
	exit := 1
	// 旧格式与没带标记的路径都整段丢掉。
	appendLog(st, logEntry{Time: "2029-12-31T00:00:00Z", Cmd: "up", Exit: &exit, Diags: []string{"ERROR: " + e.repo + "-acme-migration/a b.md"}}, time.Now())
	appendLog(st, logEntry{Format: diagFormat, Time: "2029-12-31T00:00:01Z", Cmd: "up", Exit: &exit, Diags: []string{"ERROR: " + home + "/elsewhere/x", "ERROR: ⟦p:/var/data/elsewhere"}}, time.Now())
	appendLog(st, logEntry{Time: "2030-01-01T00:00:00Z", Cmd: "send", Flags: []string{"--team", "--task"}, Exit: &exit, Format: diagFormat,
		Diags: []string{
			"ERROR: 编组 task_0123456789ab 任务 " + mark("r", "acme-migration/O1-001") + " 在 " + mark("p", homeShort(e.repo)+"/a.go"),
			"ERROR: <open " + mark("p", "~/elsewhere/file") + ": not exist> " + mark("p", "/var/data/other"),
			"ERROR: Authorization: Bearer abcdef123456",
			"ERROR: push https://user:pw@example.com/x",
			"ERROR: " + secretToken,
			"ERROR: \x1b[31m红色\x1b[0m",
		}}, time.Now())
	appendLog(st, logEntry{Format: diagFormat, Time: "2030-01-01T00:00:01Z", Event: "panic", Diags: []string{"loader"}, Stack: []string{"main.(*app).x send.go:10"}}, time.Now())
	oldOpen, oldHost, oldOS, oldIn, oldOut := openBrowser, hostVersionOf, osVersion, stdinIsTTY, stdoutIsTTY
	t.Cleanup(func() {
		openBrowser, hostVersionOf, osVersion, stdinIsTTY, stdoutIsTTY = oldOpen, oldHost, oldOS, oldIn, oldOut
	})
	openBrowser = func(link string) error { e.opened = append(e.opened, link); return nil }
	hostVersionOf = func(string) string { return "rex 9.9" }
	osVersion = func() string { return "15.0" }
	stdinIsTTY, stdoutIsTTY = func() bool { return true }, func() bool { return true }
	e.a = &app{stdout: e.out, stderr: e.out, st: st, root: repoRootDir(t), in: bufio.NewReader(strings.NewReader(input)), diag: &diagRec{}}
	return e
}

func repoRootDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	return d
}

var bugSecrets = []string{"secret-client-repo", "acme-migration", "客户甲迁移", "task_0123456789ab", "Bearer", "abcdef123456", "user:pw", "example.com", secretToken, "/var/data", "elsewhere", "\x1b"}

func TestBugReportRedacts(t *testing.T) {
	for _, lang := range []string{"zh", "en"} {
		t.Run(lang, func(t *testing.T) {
			e := newBugEnv(t, "y\n")
			t.Setenv("NAKAMA_LANG", lang)
			if err := e.a.cmdBug(nil); err != nil {
				t.Fatal(err)
			}
			eq(t, len(e.opened), 1, "确认后打开一次")
			u, err := url.Parse(e.opened[0])
			if err != nil {
				t.Fatal(err)
			}
			body := u.Query().Get("body")
			home, _ := os.UserHomeDir()
			for _, s := range append(bugSecrets, home) {
				hasNot(t, e.out.String(), s, "显示里没有")
				hasNot(t, body, s, "链接里没有")
			}
			for _, s := range []string{"team-1", "task-", "repo-1/<path>", "<open <path>: not exist>", droppedField, "rex 9.9", "main.(*app).x send.go:10"} {
				has(t, e.out.String(), s, "保留的内容")
			}
			has(t, e.out.String(), body, "提交的就是显示的那一份")
			eq(t, u.Query().Get("title"), "bug: nakama send", "标题固定")
			if lang == "en" {
				has(t, body, "## What happened", "英文")
			} else {
				has(t, body, "## 现象", "中文")
			}
		})
	}
}

func TestBugNeedsConfirmation(t *testing.T) {
	for _, c := range []struct {
		name, input string
		args        []string
		tty         bool
	}{
		{"默认不", "\n", nil, true},
		{"n", "n\n", nil, true},
		{"EOF", "", nil, true},
		{"--show", "y\n", []string{"--show"}, true},
		{"非终端", "y\n", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newBugEnv(t, c.input)
			stdinIsTTY = func() bool { return c.tty }
			if err := e.a.cmdBug(c.args); err != nil {
				t.Fatal(err)
			}
			eq(t, len(e.opened), 0, "不打开浏览器")
			has(t, e.out.String(), "rex 9.9", "照样显示")
		})
	}
}

// 没有任何记录也能用。
func TestBugWithoutErrors(t *testing.T) {
	e := newBugEnv(t, "y\n")
	for _, s := range shards(logDir(e.st)) {
		os.Remove(filepath.Join(logDir(e.st), s.name))
	}
	if err := e.a.cmdBug(nil); err != nil {
		t.Fatal(err)
	}
	eq(t, len(e.opened), 1, "打开")
	hasNot(t, e.out.String(), bugFence, "没有日志段")
}

func TestBugLongReportOverflows(t *testing.T) {
	e := newBugEnv(t, "y\n")
	exit := 1
	for range 8 {
		appendLog(e.st, logEntry{Format: diagFormat, Time: "2030-01-02T00:00:00Z", Cmd: "up", Exit: &exit, Diags: []string{"ERROR: " + strings.Repeat("很长的一行 ", 30)}}, time.Now())
	}
	if err := e.a.cmdBug(nil); err != nil {
		t.Fatal(err)
	}
	eq(t, len(e.opened), 1, "打开")
	eq(t, len(e.opened[0]) <= bugURLMax, true, "链接长度")
	u, _ := url.Parse(e.opened[0])
	body := u.Query().Get("body")
	has(t, body, "完整内容在本地附加文件里", "说明有附加文件")
	eq(t, strings.Count(body, bugFence)%2, 0, "按整行截，代码块闭合")
	files, _ := filepath.Glob(filepath.Join(e.st.dir, bugFilePrefix+"*.md"))
	eq(t, len(files), 1, "写了全文")
	fi, _ := os.Stat(files[0])
	eq(t, fi.Mode().Perm(), os.FileMode(0o600), "权限")
	b, _ := os.ReadFile(files[0])
	has(t, string(b), "main.(*app).x send.go:10", "全文含被截掉的部分")
	for _, s := range bugSecrets {
		hasNot(t, string(b), s, "文件同样脱敏")
	}
	has(t, e.out.String(), files[0], "告诉路径")
}

func TestBugOpenFailurePrintsLink(t *testing.T) {
	e := newBugEnv(t, "y\n")
	openBrowser = func(string) error { return os.ErrNotExist }
	if err := e.a.cmdBug(nil); err != nil {
		t.Fatal(err)
	}
	has(t, e.out.String(), issueNewURL, "打不开时给链接")
}

func TestLooksSecret(t *testing.T) {
	for _, s := range []string{"token=abc", "Cookie: a=b", "-----BEGIN RSA PRIVATE KEY-----", "sk-abcdefgh123", "AKIAABCDEFGHIJKLMNOP",
		"a3f5c2e19b8d4a6c9e0f1a2b3c4d5e6f", "01a2bc6d-cc99-7013-9498-1fa7a4e1edea", "Zx9Kq2LmN8pQr4StU6vWy1Ab", "https://h/x?k=v"} {
		eq(t, looksSecret(s), true, s)
	}
	for _, s := range []string{"ERROR: 编组 task_0123456789ab 没有成员 W1。", "main.(*app).collectMember context.go:12", "https://github.com/forsakesoul/nakama"} {
		eq(t, looksSecret(s), false, s)
	}
}

// 名称与路径写入时带标记，报告整段处理：任务目录在不在、路径里有什么字符都不影响。
func TestBugReportNamesAndPaths(t *testing.T) {
	e := newBugEnv(t, "y\n")
	for _, s := range shards(logDir(e.st)) {
		os.Remove(filepath.Join(logDir(e.st), s.name))
	}
	home, _ := os.UserHomeDir()
	paths := []string{
		home + "/Documents/My acme-layoff plan.md",
		e.repo + "-acme-layoff/plan.md",
		"drafts/acme-layoff-plan.md",
		"草稿/裁员计划 acme-layoff.md",
		"/tmp/a \"acme-layoff\" <b>: c\nacme-layoff'⟧ acme-layoff⟦p:.md",
	}
	for _, p := range paths {
		a := &app{stderr: io.Discard, st: e.st, root: t.TempDir(), diag: &diagRec{}}
		a.errf("%v", &fs.PathError{Op: "open", Path: p, Err: syscall.ENOENT})
		a.logCommand([]string{"send"}, time.Now(), 1, false)
	}
	a := &app{stderr: io.Discard, st: e.st, root: t.TempDir(), diag: &diagRec{tasks: []string{"acme-layoff"}}}
	a.errf(L("编组 %s 没有成员 %s。"), "acme-layoff/O1-003", "acme-layoff")
	a.errf(L("编组 %s 没有成员 %s。"), "task_0123456789ab", "--acme-layoff")
	a.errf("%v", lerrf(L("编组 %s 没有成员 %s。"), "acme-layoff/O1-004", &fs.PathError{Op: "open", Path: e.repo, Err: syscall.EACCES}))
	a.logCommand([]string{"send"}, time.Now(), 1, false)
	hasNot(t, logText(t, e.st), "--acme-layoff", "不认识的参数不落盘")

	// 多写几条撑超链接长度，三处一起查。
	for range 8 {
		appendLog(e.st, logEntry{Format: diagFormat, Time: "2030-01-02T00:00:00Z", Cmd: "up", Diags: []string{"ERROR: " + strings.Repeat("很长的一行 ", 30)}}, time.Now())
	}
	if err := e.a.cmdBug(nil); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(e.opened[0])
	files, _ := filepath.Glob(filepath.Join(e.st.dir, bugFilePrefix+"*.md"))
	full, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	for where, text := range map[string]string{"显示": e.out.String(), "链接": u.Query().Get("body"), "附件": string(full)} {
		for _, s := range []string{"acme", "layoff", "plan", "裁员", "drafts", "Documents", "secret-client", home} {
			if where == "显示" && s == "secret-client" {
				s = "secret-client-repo"
			}
			hasNot(t, strings.ReplaceAll(text, files[0], ""), s, where)
		}
	}
	for _, s := range []string{"<open <path>: not exist>", "task-1/O1-003", "task-1/O1-004", "task-1", "<open repo-1: permission denied>"} {
		has(t, string(full), s, "保留结构")
	}
}

// 真实补投失败写下的请求号，清掉任务目录后报告里仍是代号。
func TestBugReportAfterResendAndClean(t *testing.T) {
	e, id, body := sendSetup(t, false)
	diagOff = false
	t.Cleanup(func() { diagOff = true })
	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	e.mustFail("send", "--team", id, "--from", "O1", "--task", "acme-layoff", "--to", "W1", "--title", "派单：x", "--file", body, "--reply", "async")
	quiet(t, func() {
		eq(t, run([]string{"send", "--team", id, "--from", "O1", "--resend", "acme-layoff/O1-000"}), 1, "补投失败")
	})
	has(t, logText(t, newStore()), "⟦r:acme-layoff/O1-000⟧", "本地日志带标记，人能看懂")
	if err := os.RemoveAll(filepath.Join(realPath(e.proj), ".nakama", id, "acme-layoff")); err != nil {
		t.Fatal(err)
	}
	a := &app{st: newStore(), root: e.repoRoot}
	r := a.draftBug(time.Now())
	link, _ := r.link()
	decoded, _ := url.QueryUnescape(link)
	for _, text := range []string{r.body(), decoded, r.title} {
		hasNot(t, text, "acme", "不带任务名")
		hasNot(t, text, id, "不带编组编号")
	}
	has(t, r.body(), "task-1/O1-000", "请求号换代号")
}

// 常见失败在日志里看得出原因，不带外部文字。
func TestDiagErrorTemplates(t *testing.T) {
	st, _ := diagEnv(t)
	a := &app{stderr: io.Discard, st: st, diag: &diagRec{}, root: t.TempDir()}
	_, missing := st.load("task_0123456789ab")
	a.errf("%v", missing)
	_, _, roles := parseRoles("acme-layoff")
	a.errf("%v", roles)
	_, snap := takeSnapshot(t.TempDir(), "acme-layoff", nil)
	a.errf("%v", snap)
	got := strings.Join(a.diag.diags, "\n")
	for _, s := range []string{"编组不存在：task_0123456789ab", "--roles 只接受 o、w、a", "不是 Git 工作树"} {
		has(t, got, s, "看得出原因")
	}
	for _, s := range []string{"errorString", "acme", "layoff"} {
		hasNot(t, got, s, "不留类型名占位与外部文字")
	}
}

// rex 只认 version：走真实的 hostVersionOf。
func TestBugRexHostVersion(t *testing.T) {
	e := newEnv(t)
	e.fakeRexFixture()
	t.Setenv("NAKAMA_RUNTIME", "rex")
	eq(t, hostVersionOf("rex"), "rex 1.0.1", "取首行")
	a := &app{st: newStore().sub("rex"), root: e.repoRoot}
	has(t, a.draftBug(time.Now()).head, "rex 1.0.1", "报告里的宿主版本")
}
