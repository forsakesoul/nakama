package main

// 本地运行日志：每条命令一行 JSON，写在状态根的 logs/ 下。
// 进日志的只有文案模板和认得出的安全参数；标题、正文、对话与宿主输出从不落盘。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
)

const (
	diagShardMax  = 1 << 20
	diagTotalMax  = 10 << 20
	diagLineMax   = 8 << 10
	diagKeepDays  = 7
	diagLockWait  = 30 * time.Millisecond
	diagDiagsMax  = 20
	diagStackMax  = 40
	diagShardName = `^\d{8}-\d{4}\.jsonl$`
	// diagFormat 是记录里路径与名称带标记的版本；上报时不认别的版本的正文。
	diagFormat     = 2
	diagErrorDepth = 3
)

var (
	diagShardRe = regexp.MustCompile(diagShardName)
	// diagOff 供测试进程关掉落盘：直接调用 run 的用例用的是本机真实状态根。
	diagOff = false
	// diagWrite 是追加写入点；测试换成失败或短写。
	diagWrite = func(f *os.File, b []byte) (int, error) { return f.Write(b) }
)

type logEntry struct {
	Format  int      `json:"f,omitempty"`
	Time    string   `json:"t"`
	Version string   `json:"v,omitempty"`
	Runtime string   `json:"rt,omitempty"`
	PID     int      `json:"pid"`
	Cmd     string   `json:"cmd,omitempty"`
	Flags   []string `json:"flags,omitempty"`
	MS      int64    `json:"ms"`
	Exit    *int     `json:"exit,omitempty"`
	Event   string   `json:"event,omitempty"`
	Diags   []string `json:"diag,omitempty"`
	Stack   []string `json:"stack,omitempty"`
}

// diagRec 收集一个进程里的诊断；子 app 共用同一个。
type diagRec struct {
	mu    sync.Mutex
	diags []string
	tasks []string
}

func (d *diagRec) add(level, format string, v []any) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	s := level + ": " + d.render(format, v)
	if len(d.diags) < diagDiagsMax && !slices.Contains(d.diags, s) {
		d.diags = append(d.diags, s)
	}
}

// tmplError 保留拼错误用的模板与参数，日志才能按参数脱敏；文字与 fmt.Errorf 相同。
// 不提供 Unwrap：调用处从不用 %w，errors.Is/As 的结果不因此改变。
type tmplError struct {
	text, format string
	args         []any
}

func (e *tmplError) Error() string { return e.text }

func lerrf(format string, v ...any) error {
	return &tmplError{text: fmt.Sprintf(format, v...), format: format, args: v}
}

// mark 给名称与路径加起止标记，上报时整段处理；内容里的标记字符换掉，断不开。
func mark(kind, s string) string {
	return "⟦" + kind + ":" + markStripper.Replace(s) + "⟧"
}

var markStripper = strings.NewReplacer("⟦", "?", "⟧", "?")

// render 按模板拼出记录文本；模板不是程序里的固定文案时整条只留占位。
func (d *diagRec) render(format string, v []any) string {
	return d.renderDepth(format, v, 0)
}

func (d *diagRec) renderDepth(format string, v []any, depth int) string {
	if !safeFormat(format) {
		format = "<message>" + strings.Repeat(" %v", len(v))
	}
	args := make([]any, len(v))
	for i, x := range v {
		args[i] = safeArg(d.clean(x, depth))
	}
	return homeShort(strings.TrimSpace(fmt.Sprintf(format, args...)))
}

type safeArg string

func (s safeArg) Format(f fmt.State, _ rune) { io.WriteString(f, string(s)) }

var (
	staticOnce sync.Once
	staticSet  map[string]bool
)

// staticText：s 是文案目录里的固定句子。
func staticText(s string) bool {
	staticOnce.Do(func() {
		staticSet = make(map[string]bool, 2*len(catalog))
		for k, v := range catalog {
			staticSet[k], staticSet[v] = true, true
		}
	})
	return staticSet[s]
}

var verbRe = regexp.MustCompile(`%[-+# 0-9.*\[\]]*[a-zA-Z%]`)

func safeFormat(f string) bool {
	// 除占位外只剩标点和空白的格式不带任何内容。
	return staticText(f) || staticText(strings.TrimSuffix(f, "\n")) || !strings.ContainsFunc(verbRe.ReplaceAllString(f, ""), func(r rune) bool {
		return !unicode.IsPunct(r) && !unicode.IsSpace(r) && r != '='
	})
}

var (
	plainIDRe = regexp.MustCompile(`^(task_[0-9a-f]{12}|[OWA][0-9]{1,2}|anchor)$`)
	teamIDRe  = regexp.MustCompile(`^task_[0-9a-f]{12}$`)
	requestRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}/[OWA][0-9]{1,2}-[0-9]{3}$`)
)

func (d *diagRec) clean(x any, depth int) string {
	switch v := x.(type) {
	case nil:
		return "<nil>"
	case error:
		return d.cleanErr(v, depth)
	case time.Duration:
		return v.String()
	}
	switch r := reflect.ValueOf(x); r.Kind() {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return fmt.Sprint(x)
	case reflect.String:
		s := r.String()
		// 名称先认：任务名恰好与某句文案相同时也要带标记。
		switch {
		case requestRe.MatchString(s):
			return mark("r", s)
		case slices.Contains(d.tasks, s):
			return mark("t", s)
		case plainIDRe.MatchString(s), slices.Contains(diagValued, s), slices.Contains(diagSwitches, s), staticText(s):
			return s
		}
		return "<string>"
	}
	return fmt.Sprintf("<%T>", x)
}

func cleanError(err error) string { return (&diagRec{}).cleanErr(err, 0) }

func (d *diagRec) cleanErr(err error, depth int) string {
	var te *tmplError
	var pe *fs.PathError
	var le *os.LinkError
	var ee *exec.ExitError
	switch {
	case errors.As(err, &te):
		if depth >= diagErrorDepth {
			return "<error>"
		}
		return d.renderDepth(te.format, te.args, depth+1)
	case errors.As(err, &pe):
		return fmt.Sprintf("<%s %s: %s>", pe.Op, mark("p", homeShort(pe.Path)), errorClass(pe.Err))
	case errors.As(err, &le):
		return fmt.Sprintf("<%s %s: %s>", le.Op, mark("p", homeShort(le.New)), errorClass(le.Err))
	case errors.As(err, &ee):
		return fmt.Sprintf("<exit %d>", ee.ExitCode())
	}
	if c := errorClass(err); !strings.HasPrefix(c, "*") {
		return "<" + c + ">"
	}
	if s := err.Error(); staticText(s) {
		return s
	}
	return fmt.Sprintf("<%T>", err)
}

// errorClass 给出系统错误的固定类别；认不出时返回类型名（以 * 开头）。
func errorClass(err error) string {
	var en syscall.Errno
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded):
		return "timeout"
	case errors.Is(err, fs.ErrNotExist):
		return "not exist"
	case errors.Is(err, fs.ErrPermission):
		return "permission denied"
	case errors.As(err, &en):
		return en.Error()
	}
	return "*" + fmt.Sprintf("%T", err)
}

func homeShort(s string) string {
	home, _ := os.UserHomeDir()
	if len(home) < 2 {
		return s
	}
	if r := realPath(home); r != home && len(r) > 1 {
		s = strings.ReplaceAll(s, r, "~")
	}
	return strings.ReplaceAll(s, home, "~")
}

// ---- 参数名 ----

var diagCommands = []string{"project", "up", "init", "status", "attention", "watch", "rebind", "reopen", "rest", "wake", "rest-wait",
	"open-picker", "pick", "open-panel", residentCommand, "add", "drop", "swap", "clean", "send", "report", "usage", "snapshot",
	"evidence", "accept", "restore-rules", "rules", compactHintCommand, "down", "resolve", "version", "update", "bug", "help"}

var diagValued = []string{"--advisor", "--advisors", "--artifact", "--base", "--check", "--confirm-anchor", "--confirm-session", "--cwd",
	"--engine", "--env", "--file", "--from", "--gen", "--handoff", "--id", "--instance", "--member", "--op", "--owner", "--pane",
	"--part", "--paths", "--preset", "--repo", "--resend", "--responds-to", "--reply", "--result", "--retire", "--role", "--roles",
	"--section", "--set", "--status", "--task", "--team", "--team-rev", "--title", "--to", "--to-team", "--wait-idle", "--worker", "--workers"}

var diagSwitches = []string{"--all", "--background", "--delivered", "--discard-pending", "--findings", "--force", "--help", "-h", "--history",
	"--initial", "--json", "--no-deliver", "--not-delivered", "--notify", "--panel", "--preflight", "--rebind", "--related", "--show", "--strict", "--yes", "--version"}

var diagTaskRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// commandShape 只取认得的子命令和参数名；取值按参数个数跳过，从不记录。
func commandShape(args []string) (cmd string, flags, tasks []string) {
	if len(args) == 0 {
		return "", nil, nil
	}
	cmd, args = args[0], args[1:]
	if cmd == "--version" {
		cmd = "version"
	}
	if cmd == "--help" || cmd == "-h" {
		cmd = "help"
	}
	if !slices.Contains(diagCommands, cmd) {
		return "?", nil, nil
	}
	if (cmd == "project" || cmd == "watch") && len(args) > 0 && slices.Contains([]string{"init", "unlink", "install", "uninstall", "status"}, args[0]) {
		cmd, args = cmd+" "+args[0], args[1:]
	}
	// --check 在 version、update 里是开关。
	switchCheck := cmd == "version" || cmd == "update"
	for i := 0; i < len(args); i++ {
		name, value, joined := strings.Cut(args[i], "=")
		if name == "--" {
			flags = append(flags, name)
			break
		}
		if !strings.HasPrefix(name, "-") {
			continue
		}
		valued := slices.Contains(diagValued, name) && !(switchCheck && name == "--check")
		switch {
		case valued:
			if !joined && i+1 < len(args) {
				i++
				value = args[i]
			}
			if name == "--task" && diagTaskRe.MatchString(value) && !looksSecret(value) {
				tasks = append(tasks, value)
			}
		case !slices.Contains(diagSwitches, name) && name != "--check":
			name = "--?"
		}
		flags = append(flags, name)
	}
	return cmd, flags, tasks
}

// quietCommands 成功时不记：高频且不写任何状态。表里没有的命令都记。
var quietCommands = map[string]func(flags []string) bool{
	"status":           always,
	"attention":        func(f []string) bool { return !slices.Contains(f, "--notify") },
	"rules":            always,
	"report":           always,
	"usage":            always,
	"accept":           always,
	"snapshot":         always,
	"evidence":         always,
	"version":          always,
	"help":             always,
	compactHintCommand: always,
	"watch status":     always,
	"rebind":           func(f []string) bool { return slices.Contains(f, "--preflight") },
	"bug":              always,
}

func always([]string) bool { return true }

// ---- 落盘 ----

func logDir(st store) string { return filepath.Join(st.base().dir, "logs") }

// openRegular 不跟随符号链接，也不在 FIFO 上阻塞；打开后确认是普通文件并收紧权限。
func openRegular(path string, flag int) (*os.File, error) {
	f, err := os.OpenFile(path, flag|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = errors.New("not a regular file")
	}
	if err == nil && fi.Mode().Perm()&0o077 != 0 {
		err = f.Chmod(0o600)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// lockLogs 打开并锁住日志目录；限时拿不到就放弃。
func lockLogs(dir string, create bool) (func(), bool) {
	if create {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, false
		}
	}
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() {
		return nil, false
	}
	if fi.Mode().Perm() != 0o700 && os.Chmod(dir, 0o700) != nil {
		return nil, false
	}
	f, err := openRegular(filepath.Join(dir, "lock"), os.O_RDWR|os.O_CREATE)
	if err != nil {
		return nil, false
	}
	for end := time.Now().Add(diagLockWait); ; time.Sleep(time.Millisecond) {
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, true
		}
		if time.Now().After(end) {
			f.Close()
			return nil, false
		}
	}
}

type logShard struct {
	name string
	size int64
}

// shards 按名字（即时间）从旧到新列出日志片。
func shards(dir string) []logShard {
	ents, _ := os.ReadDir(dir)
	var out []logShard
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && diagShardRe.MatchString(e.Name()) && fi.Mode().IsRegular() {
			out = append(out, logShard{e.Name(), fi.Size()})
		}
	}
	return out
}

// expire 删掉过期的片，返回剩下的。
func expire(dir string, list []logShard, now time.Time) []logShard {
	oldest := now.UTC().AddDate(0, 0, 1-diagKeepDays).Format("20060102")
	return slices.DeleteFunc(list, func(s logShard) bool {
		return s.name[:8] < oldest && os.Remove(filepath.Join(dir, s.name)) == nil
	})
}

// appendLog 写一行；任何失败都静默放弃。
func appendLog(st store, e logEntry, now time.Time) {
	if diagOff {
		return
	}
	line, ok := encodeEntry(e)
	if !ok {
		return
	}
	dir := logDir(st)
	unlock, ok := lockLogs(dir, true)
	if !ok {
		return
	}
	defer unlock()
	list := expire(dir, shards(dir), now)
	var total int64
	for _, s := range list {
		total += s.size
	}
	for len(list) > 0 && total+int64(len(line))+1 > diagTotalMax {
		if os.Remove(filepath.Join(dir, list[0].name)) != nil {
			return
		}
		total -= list[0].size
		list = list[1:]
	}
	day, seq := now.UTC().Format("20060102"), 0
	if n := len(list); n > 0 && list[n-1].name[:8] == day {
		fmt.Sscanf(list[n-1].name[9:13], "%d", &seq)
		if list[n-1].size+int64(len(line))+1 > diagShardMax {
			seq++
		}
	}
	f, err := openRegular(filepath.Join(dir, fmt.Sprintf("%s-%04d.jsonl", day, seq)), os.O_RDWR|os.O_CREATE|os.O_APPEND)
	if err != nil {
		return
	}
	defer f.Close()
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return
	}
	last := make([]byte, 1)
	if size > 0 {
		if _, err := f.ReadAt(last, size-1); err != nil {
			return
		}
		if last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}
	if n, err := diagWrite(f, append(line, '\n')); err != nil || n != len(line)+1 {
		_ = f.Truncate(size)
	}
}

// encodeEntry 超过单行上限时先丢调用栈，再丢诊断。
func encodeEntry(e logEntry) ([]byte, bool) {
	for {
		b, err := json.Marshal(e)
		switch {
		case err != nil:
			return nil, false
		case len(b) < diagLineMax:
			return b, true
		case len(e.Stack) > 0:
			e.Stack = e.Stack[:len(e.Stack)/2]
		case len(e.Diags) > 0:
			e.Diags = e.Diags[:len(e.Diags)-1]
		case len(e.Flags) > 0:
			e.Flags = e.Flags[:len(e.Flags)/2]
		default:
			return nil, false
		}
	}
}

// readLog 返回最近的记录（旧在前），最多读 limit 字节；坏行跳过。持锁只够读完这一次。
func readLog(st store, limit int64, now time.Time) []logEntry {
	dir := logDir(st)
	unlock, ok := lockLogs(dir, false)
	if !ok {
		return nil
	}
	var chunks [][]byte
	list := expire(dir, shards(dir), now)
	for i := len(list) - 1; i >= 0 && limit > 0; i-- {
		f, err := openRegular(filepath.Join(dir, list[i].name), os.O_RDONLY)
		if err != nil {
			continue
		}
		off := max(0, list[i].size-limit)
		b, _ := io.ReadAll(io.NewSectionReader(f, off, limit))
		f.Close()
		limit -= int64(len(b))
		chunks = append(chunks, b)
	}
	unlock()
	var out []logEntry
	for i := len(chunks) - 1; i >= 0; i-- {
		for _, line := range strings.Split(string(chunks[i]), "\n") {
			var e logEntry
			if json.Unmarshal([]byte(line), &e) == nil && e.Time != "" {
				out = append(out, e)
			}
		}
	}
	return out
}

// ---- 一条命令的记录 ----

// stackFrames 只留函数名、文件基名和行号：不带参数、绝对路径和 panic 值。
func stackFrames() []string {
	pc := make([]uintptr, diagStackMax)
	frames := runtime.CallersFrames(pc[:runtime.Callers(3, pc)])
	var out []string
	for {
		f, more := frames.Next()
		if f.Function != "" {
			out = append(out, fmt.Sprintf("%s %s:%d", f.Function[strings.LastIndexByte(f.Function, '/')+1:], filepath.Base(f.File), f.Line))
		}
		if !more {
			return out
		}
	}
}

func (a *app) logRuntime() string {
	switch {
	case a.st.runtime != "":
		return a.st.runtime
	case os.Getenv("NAKAMA_RUNTIME") != "":
		if v := os.Getenv("NAKAMA_RUNTIME"); slices.Contains(runtimeNames, v) {
			return v
		}
		return "?"
	case os.Getenv("HERDR_PANE_ID") != "" || os.Getenv("HERDR_PLUGIN_CONTEXT_JSON") != "":
		return "herdr"
	case os.Getenv("ORCA_TERMINAL_HANDLE") != "":
		return "orca"
	case os.Getenv("REX_BLOCK") != "":
		return "rex"
	}
	return ""
}

func (a *app) newEntry(now time.Time) logEntry {
	return logEntry{Format: diagFormat, Time: now.UTC().Format(time.RFC3339), Version: a.localVersion(), Runtime: a.logRuntime(), PID: os.Getpid()}
}

// logCommand 在命令收尾时写一行。panicking 时 exit 记 2（Go 的 panic 退出码）。
func (a *app) logCommand(args []string, start time.Time, exit int, panicking bool) {
	defer func() { _ = recover() }()
	cmd, flags, _ := commandShape(args)
	if cmd == "bug" {
		return
	}
	if cmd == "" {
		cmd = "panel"
	}
	a.diag.mu.Lock()
	diags := slices.Clone(a.diag.diags)
	a.diag.mu.Unlock()
	if quiet := quietCommands[cmd]; exit == 0 && !panicking && quiet != nil && quiet(flags) {
		return
	}
	now := time.Now()
	e := a.newEntry(now)
	e.Cmd, e.Flags, e.Diags, e.MS = cmd, flags, diags, now.Sub(start).Milliseconds()
	if panicking {
		exit, e.Event, e.Stack = 2, "panic", stackFrames()
	}
	e.Exit = &exit
	appendLog(a.st, e, now)
}
