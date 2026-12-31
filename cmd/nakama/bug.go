package main

// nakama bug：从本地日志和环境拼出 issue 内容，脱敏后给用户过目，确认才打开浏览器。程序不上传任何东西。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

const (
	bugURLMax     = 2000 // 编码后的链接长度；保守预算
	bugLogRead    = 256 << 10
	bugFailures   = 10
	bugEvents     = 3
	bugFilePrefix = "bug-"
)

var openBrowser = func(link string) error {
	name := "open"
	if runtime.GOOS != "darwin" {
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return errors.New("no display")
		}
		name = "xdg-open"
	}
	return exec.Command(name, link).Run()
}

// hostVersionOf 取宿主版本；读不到返回空串。
var hostVersionOf = func(rt string) string {
	bin, arg := "", "--version"
	switch rt {
	case "herdr":
		bin = herdr.Bin()
	case "rex":
		arg = "version" // rex 没有 --version
		bin = os.Getenv("NAKAMA_REX_BIN")
		if d := os.Getenv("REX_BIN_DIR"); bin == "" && d != "" {
			bin = filepath.Join(d, "rex")
		}
		if bin == "" {
			bin = "rex"
		}
	case "orca":
		bin = "orca"
	default:
		return ""
	}
	return firstLine(bin, arg)
}

var osVersion = func() string {
	if runtime.GOOS == "darwin" {
		return firstLine("sw_vers", "-productVersion")
	}
	return firstLine("uname", "-r")
}

func firstLine(name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, name, args...)
	c.WaitDelay = 100 * time.Millisecond
	out, err := c.Output()
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return line
}

func (a *app) cmdBug(args []string) error {
	v, help, err := a.parseArgs(args, L("用法：nakama bug [--show]\n"), nil, []string{"--show"})
	if help || err != nil {
		return err
	}
	_, show := v["--show"]
	now := time.Now()
	r := a.draftBug(now)
	link, cut := r.link()
	a.outf("%s\n\n%s\n%s\n", L("将要提交的内容："), "-------- "+r.title+" --------", r.body())
	a.outf("--------\n")
	if cut {
		a.outf("%s\n", L("链接放不下全部内容：浏览器里只预填前面一部分，全文会存成本地文件。"))
	}
	if show || !stdinIsTTY() || !stdoutIsTTY() {
		a.outf("%s\n", L("仅显示，未打开浏览器。"))
		return nil
	}
	// 进确认框之前敲进来的字符不算回答。
	(&panelTerm{in: os.Stdin}).flush()
	ok, err := a.confirm(L("打开浏览器预填这个 issue 吗？提交由你在网页上点 [y/N] "))
	if err != nil || !ok {
		a.outf("%s\n", L("未打开浏览器。"))
		return nil
	}
	if cut {
		path, err := a.saveReport(now, "# "+r.title+"\n\n"+r.body())
		if err != nil {
			a.outf(L("全文文件写入失败：%v\n"), err)
		} else {
			a.outf(L("全文已存到 %s，需要时自己附到 issue 上。\n"), path)
		}
	}
	if err := openBrowser(link); err != nil {
		a.outf(L("打不开浏览器。请手动打开下面的链接：\n%s\n"), link)
	}
	return nil
}

// saveReport 新建 0600 文件，顺手删掉过期的旧报告。
func (a *app) saveReport(now time.Time, text string) (string, error) {
	dir := a.st.base().dir
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	old, _ := filepath.Glob(filepath.Join(dir, bugFilePrefix+"*.md"))
	for _, p := range old {
		if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() && now.Sub(fi.ModTime()) > diagKeepDays*24*time.Hour {
			os.Remove(p)
		}
	}
	path := filepath.Join(dir, bugFilePrefix+now.UTC().Format("20060102-150405")+fmt.Sprintf("-%d.md", os.Getpid()))
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(text)
	if e := f.Close(); err == nil {
		err = e
	}
	return path, err
}

// ---- 报告 ----

type bugReport struct {
	title string
	head  string   // 现象与环境
	logs  []string // 新的在前
}

const bugFence = "```"

func (r bugReport) render(logs []string, note string) string {
	s := r.head
	if len(logs) > 0 {
		s += "\n## " + L("最近的错误与日志") + "\n\n" + bugFence + "\n" + strings.Join(logs, "\n") + "\n" + bugFence + "\n"
	}
	return s + note
}

func (r bugReport) body() string { return r.render(r.logs, "") }

func issueLink(title, body string) string {
	q := url.Values{"title": {title}, "body": {body}}
	return issueNewURL + "?" + strings.ReplaceAll(q.Encode(), "+", "%20")
}

// link 超长时按整行从旧的一端删日志；cut 表示删过。
func (r bugReport) link() (link string, cut bool) {
	if link = issueLink(r.title, r.body()); len(link) <= bugURLMax {
		return link, false
	}
	note := "\n" + L("链接放不下全部日志，完整内容在本地附加文件里（是否附上由提交人决定）。") + "\n"
	for n := len(r.logs) - 1; ; n-- {
		if link = issueLink(r.title, r.render(r.logs[:max(n, 0)], note)); len(link) <= bugURLMax || n <= 0 {
			return link, true
		}
	}
}

func (a *app) draftBug(now time.Time) bugReport {
	red := a.newRedactor()
	var failures, events []logEntry
	entries := readLog(a.st, bugLogRead, now)
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		switch {
		case e.Event == "panic" || e.Exit != nil && *e.Exit != 0 || slices.ContainsFunc(e.Diags, func(s string) bool { return strings.HasPrefix(s, "ERROR") }):
			if len(failures) < bugFailures {
				failures = append(failures, e)
			}
		case e.Event != "" && len(events) < bugEvents:
			events = append(events, e)
		}
	}
	title := "bug: nakama"
	for _, e := range failures {
		if e.Cmd != "" && knownCommand(e.Cmd) {
			title += " " + e.Cmd
			break
		}
	}
	rt := a.logRuntime()
	rev := "unknown"
	if st := currentBuild(); st.ok {
		rev = short(st.revision)
	}
	unknown := func(s string) string {
		if s == "" {
			return "unknown"
		}
		return s
	}
	r := bugReport{title: title, head: fmt.Sprintf(L("## 现象\n\n<!-- 当时想做什么、实际发生了什么 -->\n\n## 环境\n\n- nakama %s（%s）\n- %s/%s %s\n- 宿主 %s %s\n"),
		unknown(version(a.localVersion())), rev, runtime.GOOS, runtime.GOARCH, unknown(version(osVersion())), unknown(rt), unknown(version(hostVersionOf(rt))))}
	for _, e := range append(failures, events...) {
		r.logs = append(r.logs, red.entry(e)...)
	}
	return r
}

// ---- 脱敏 ----

const droppedField = "<omitted>"

type redactor struct {
	paths []string // 仓库路径，长的在前
	repos map[string]string
	tasks map[string]string // 任务名 → 代号
	teams map[string]string
}

func (a *app) newRedactor() *redactor {
	r := &redactor{repos: map[string]string{}, tasks: map[string]string{}, teams: map[string]string{}}
	for _, rt := range runtimeNames {
		s := a.st.sub(rt)
		for _, id := range s.list() {
			b, err := os.ReadFile(s.file(id))
			var t struct {
				Cwd string `json:"cwd"`
			}
			if err != nil || json.Unmarshal(b, &t) != nil {
				continue
			}
			r.addRepo(t.Cwd)
		}
	}
	if cwd, err := os.Getwd(); err == nil {
		if top := gitOut(cwd, "rev-parse", "--show-toplevel"); top != "" {
			r.addRepo(top)
		}
		r.addRepo(cwd)
	}
	return r
}

func (r *redactor) addRepo(path string) {
	if len(path) < 2 {
		return
	}
	home, _ := os.UserHomeDir()
	if path == home {
		return
	}
	code := r.repos[path]
	if code == "" {
		code = fmt.Sprintf("repo-%d", len(r.repos)+1)
	}
	for _, p := range []string{path, realPath(path), homeShort(path)} {
		if p != "" && r.repos[p] == "" {
			r.repos[p] = code
			r.paths = append(r.paths, p)
		}
	}
	sort.Slice(r.paths, func(i, j int) bool { return len(r.paths[i]) > len(r.paths[j]) })
}

// taskCode 给同一个任务名固定的代号。
func (r *redactor) taskCode(name string) string {
	if r.tasks[name] == "" {
		r.tasks[name] = fmt.Sprintf("task-%d", len(r.tasks)+1)
	}
	return r.tasks[name]
}

// repoPath 把标记出的路径换掉：仓库内只留仓库代号，其余整段隐藏。
func (r *redactor) repoPath(path string) string {
	for _, p := range r.paths {
		if path == p {
			return r.repos[p]
		}
		if strings.HasPrefix(path, strings.TrimSuffix(p, "/")+"/") {
			return r.repos[p] + "/<path>"
		}
	}
	return "<path>"
}

var (
	ansiRe        = regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]`)
	secretRe      = regexp.MustCompile(`(?i)(authorization|cookie)\s*[:=]|bearer\s+\S{6,}|-----BEGIN|(password|passwd|secret|api[_-]?key|access[_-]?key|token)\s*[:=]|[a-z][a-z0-9+.-]*://\S*[@?]`)
	tokenPrefixRe = regexp.MustCompile(`(gh[pousr]_|github_pat_|sk-|xox[abposr]-|AKIA|AIza|glpat-|npm_)[A-Za-z0-9_-]{6,}|eyJ[A-Za-z0-9_-]{8,}\.`)
	longRe        = regexp.MustCompile(`[A-Za-z0-9+=_-]{24,}`)
	hexRe         = regexp.MustCompile(`(?i)[0-9a-f]{32,}|[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}`)
	teamRe        = regexp.MustCompile(`task_[0-9a-f]{12}`)
	markRe        = regexp.MustCompile(`⟦([ptr]):([^⟦⟧]*)⟧`)
	bareRequestRe = regexp.MustCompile(`([A-Za-z0-9._-]+)/([OWA][0-9]{1,2}-[0-9]{3})`)
	// barePathRe：没带标记却像路径的内容。
	barePathRe = regexp.MustCompile(`(^|[\s"'=(<\[:]|[^\x00-\x{7f}])~?/[^\s"'<>()\[\]]`)
	versionRe  = regexp.MustCompile(`[0-9]+(\.[0-9]+)+`)
)

// looksSecret 宁可错杀：认不准的整字段丢掉。
func looksSecret(s string) bool {
	if secretRe.MatchString(s) || tokenPrefixRe.MatchString(s) || hexRe.MatchString(s) {
		return true
	}
	for _, t := range longRe.FindAllString(s, -1) {
		if strings.ContainsFunc(t, unicode.IsUpper) && strings.ContainsFunc(t, unicode.IsLower) && strings.ContainsFunc(t, unicode.IsDigit) {
			return true
		}
	}
	return false
}

// field 处理一段记录文字：控制字符、带标记的路径与名称、疑似凭据、编组编号。认不准的整段丢掉。
func (r *redactor) field(s string) string {
	s = ansiRe.ReplaceAllString(s, "")
	s = strings.Map(func(c rune) rune {
		if unicode.IsControl(c) || c == '`' {
			return ' '
		}
		return c
	}, s)
	s = markRe.ReplaceAllStringFunc(s, func(m string) string {
		p := markRe.FindStringSubmatch(m)
		switch p[1] {
		case "p":
			return r.repoPath(p[2])
		case "t":
			return r.taskCode(p[2])
		}
		name, req, ok := strings.Cut(p[2], "/")
		if !ok || !requestRe.MatchString(p[2]) {
			return droppedField
		}
		return r.taskCode(name) + "/" + req
	})
	if strings.ContainsAny(s, "⟦⟧") || looksSecret(s) || barePathRe.MatchString(s) {
		return droppedField
	}
	// 请求号按结构认：没带标记的也换掉名称。
	s = bareRequestRe.ReplaceAllStringFunc(s, func(m string) string {
		name, req, _ := strings.Cut(m, "/")
		if taskCodeRe.MatchString(name) {
			return m
		}
		return r.taskCode(name) + "/" + req
	})
	return teamRe.ReplaceAllStringFunc(s, func(id string) string {
		if r.teams[id] == "" {
			r.teams[id] = fmt.Sprintf("team-%d", len(r.teams)+1)
		}
		return r.teams[id]
	})
}

var (
	taskCodeRe  = regexp.MustCompile(`^task-[0-9]+$`)
	eventRe     = regexp.MustCompile(`^[a-z_]{1,32}$`)
	logTimeRe   = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z$`)
	subcommands = []string{"init", "unlink", "install", "uninstall", "status"}
)

// knownCommand 只认 commandShape 能写出的命令名。
func knownCommand(cmd string) bool {
	head, sub, two := strings.Cut(cmd, " ")
	if cmd == "panel" || cmd == "?" {
		return true
	}
	return slices.Contains(diagCommands, head) && (!two || slices.Contains(subcommands, sub))
}

// version 只取版本号本身：外部命令的输出可能带路径或名称。
func version(s string) string { return versionRe.FindString(s) }

// entry 把一条记录排成几行。表头每一项都只认程序自己能写出的值；正文只认带标记的版本。
func (r *redactor) entry(e logEntry) []string {
	var head []string
	if logTimeRe.MatchString(e.Time) {
		head = append(head, e.Time)
	}
	if slices.Contains(runtimeNames, e.Runtime) {
		head = append(head, e.Runtime)
	}
	if knownCommand(e.Cmd) {
		head = append(head, e.Cmd)
	}
	if len(e.Flags) > 0 {
		flags := slices.Clone(e.Flags)
		for i, f := range flags {
			if f != "--" && f != "--check" && !slices.Contains(diagValued, f) && !slices.Contains(diagSwitches, f) {
				flags[i] = "--?"
			}
		}
		head = append(head, "["+strings.Join(flags, " ")+"]")
	}
	if eventRe.MatchString(e.Event) {
		head = append(head, e.Event)
	}
	if e.Exit != nil {
		head = append(head, fmt.Sprintf("exit=%d %dms", *e.Exit, e.MS))
	}
	out := []string{strings.Join(head, " ")}
	if e.Format != diagFormat {
		if len(e.Diags)+len(e.Stack) > 0 {
			out = append(out, "  "+droppedField)
		}
		return out
	}
	for _, d := range e.Diags {
		out = append(out, "  "+r.field(d))
	}
	for _, f := range e.Stack {
		out = append(out, "    "+r.field(f))
	}
	return out
}
