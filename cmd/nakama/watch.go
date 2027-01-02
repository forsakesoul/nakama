package main

// attention --notify 与 watch：由 launchd 定时跑一次检查，把卡住的事项合成一条系统通知。
// 检查模式只写自己的状态与锁文件，不补投、不恢复、不向任何成员输入内容。

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

const (
	watchLabel    = "com.forsakesoul.nakama.watch"
	watchInterval = 600 // 秒
	seenName      = "attention-seen.json"
	seenLockName  = "attention-seen.lock"
	seenSchema    = 1

	notifyAfter = 5 * time.Minute  // 首次看到后隔这么久仍在才通知
	remindAfter = 24 * time.Hour   // 只再提醒一次
	forgetAfter = 30 * time.Minute // 可读状态下连续缺席这么久才删条目
	staleCheck  = 30 * time.Minute
)

// 测试替换这些变量；TestMain 默认把真实的 launchctl 与 osascript 换掉。
var (
	watchTimeout    = 2 * time.Minute
	watchUnloadWait = 30 * time.Second
	watchNow        = time.Now
	watchGOOS       = runtime.GOOS
	watchExecutable = os.Executable
	osascriptPath   = "osascript"
	launchctlRun    = func(args ...string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return exec.CommandContext(ctx, "/bin/launchctl", args...).Run()
	}
)

// sendOSNotification 固定走 osascript：检查跨运行时，launchd 的环境里也未必找得到宿主 CLI。
func sendOSNotification(title, body string) error {
	argv := notifyArgv(false, "darwin", title, body)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, osascriptPath, argv[1:]...)
	c.WaitDelay = time.Second
	return c.Run()
}

// ownProcessGroup 让本进程自成进程组，返回连同全部子孙一起结束的函数；做不到时返回 nil。
func ownProcessGroup() func() {
	_ = syscall.Setpgid(0, 0)
	if syscall.Getpgrp() != os.Getpid() {
		return nil
	}
	return func() { _ = syscall.Kill(-os.Getpid(), syscall.SIGKILL) }
}

type seenEntry struct {
	First    time.Time `json:"first"`
	Last     time.Time `json:"last"`
	Absent   time.Time `json:"absent_since,omitzero"`
	Notified time.Time `json:"notified,omitzero"`
	Count    int       `json:"count"`
}

type seenState struct {
	Schema  int                   `json:"schema"`
	Checked time.Time             `json:"checked"`
	Items   map[string]*seenEntry `json:"items"`
	// Unreadable 是最近一次检查读不到、没检查的编组（<编组>）与任务（<编组>/<任务>）。
	Unreadable []string `json:"unreadable,omitempty"`
}

// loadSeen：缺失、损坏或版本不认识时按空处理，最多多通知一次。
// 晚于现在的时间改成现在，否则时钟回拨后要等它追上才再提醒。
func loadSeen(path string) seenState {
	var s seenState
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &s) != nil || s.Schema != seenSchema {
		s = seenState{}
	}
	s.Schema = seenSchema
	if s.Items == nil {
		s.Items = map[string]*seenEntry{}
	}
	now := watchNow().UTC()
	clamp := func(t *time.Time) {
		if t.After(now) {
			*t = now
		}
	}
	clamp(&s.Checked)
	for k, e := range s.Items {
		if e == nil {
			delete(s.Items, k)
			continue
		}
		for _, t := range []*time.Time{&e.First, &e.Last, &e.Absent, &e.Notified} {
			clamp(t)
		}
	}
	return s
}

func saveSeen(path string, s seenState) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return writeAtomic(path, b)
}

// seenKey 不含分钟数与原因：同一件事的原因会变。
func seenKey(rt, team, kind, member, req string) string {
	return strings.Join([]string{rt, team, kind, member, req}, " ")
}

// needsApproval：只有等用户选择或授权的事项进面板的“需要你”并通知；其余由 Owner 经 attention、status 处理。
func needsApproval(it attentionItem) bool {
	return it.Kind == "awaiting_user" && (deref(it.Reason) != "host_blocked" || it.maybe)
}

type watchTeam struct {
	closed     bool // 成员全部关闭：旧账不通知
	dark       bool // 没关的成员全都读不到
	unreadable map[string]bool
	panes      map[string]string // Rex 成员的 pane，判断用户是否正看着
}

type watchScan struct {
	items  []attentionItem
	teams  map[string]watchTeam // 键为 "运行时 编组"
	failed map[string]bool      // 读取报错的编组
	tasks  map[string]bool      // 台账读不到的任务，键为 "运行时 编组/任务"
	blind  bool                 // 有归不到编组的读取错误：缺席一律不算数
}

func (a *app) scanAttention() (watchScan, error) {
	out := watchScan{teams: map[string]watchTeam{}, failed: map[string]bool{}, tasks: map[string]bool{}}
	v := &viewRun{a: a, strict: true}
	err := v.teams("", false, func(t *Team) {
		if a.idInOtherRuntime(t.TeamID) {
			a.cliRuntime = a.runtimeName()
			defer func() { a.cliRuntime = "" }()
		}
		view := a.collectTeam(t, statusOpts{screens: true})
		team := watchTeam{unreadable: map[string]bool{}, panes: map[string]string{}}
		if view.Runtime == "rex" {
			for _, key := range t.members() {
				team.panes[key] = string(t.role(key).Pane)
			}
		}
		closed := 0
		for _, m := range view.Members {
			if m.gone() {
				closed++
			}
			if m.Status == "unknown" && m.PaneClosed == nil {
				team.unreadable[m.Key] = true
			}
		}
		open := len(view.Members) - closed
		team.closed, team.dark = closed > 0 && open == 0, open > 0 && len(team.unreadable) == open
		tasks, err := a.ledgerErrors(t)
		if err != nil {
			out.failed[t.TeamID] = true
		}
		for _, task := range tasks {
			out.tasks[view.Runtime+" "+t.TeamID+"/"+task] = true
		}
		out.teams[view.Runtime+" "+view.TeamID] = team
		out.items = append(out.items, a.attentionFor(view)...)
	})
	for _, e := range v.errors {
		if e.TeamID == "" {
			out.blind = true
		} else {
			out.failed[e.TeamID] = true
		}
	}
	return out, err
}

// ledgerErrors：readLedger 忽略读取错误，读不到会让事项像是解决了。任务台账读不到只跳过该任务；
// 任务目录列不出来、收件箱台账读不到（影响跨编组请求的状态）时返回错误，整组不检查。
func (a *app) ledgerErrors(t *Team) (tasks []string, err error) {
	list, err := a.listTasksChecked(t)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if !taskDirUsable(t) {
		return nil, nil
	}
	read := func(name string) error {
		if _, err := os.ReadFile(filepath.Join(t.TaskDir, name, ledgerName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	for _, k := range list {
		if read(k.name) != nil {
			tasks = append(tasks, k.name)
		}
	}
	return tasks, read(inboxDirName)
}

// unreadable 列出本轮读不到的编组与任务（不分运行时）；整组读不到时不再逐个列任务。
func (s watchScan) unreadable() []string {
	out := sortedKeys(s.failed)
	for key, team := range s.teams {
		if _, id, _ := strings.Cut(key, " "); team.dark {
			out = append(out, id)
		}
	}
	for key := range s.tasks {
		runtime, name, _ := strings.Cut(key, " ")
		if team, _, _ := strings.Cut(name, "/"); !s.failed[team] && !s.teams[runtime+" "+team].dark {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// skips 报告请求号是否属于读不到的任务。
func (s watchScan) skips(runtime, team, req string) bool {
	task, _, ok := strings.Cut(req, "/")
	return ok && s.tasks[runtime+" "+team+"/"+task]
}

// readable：没有归不到编组的错误，且没有编组或至少读到一个。
func (s watchScan) readable() bool {
	if s.blind {
		return false
	}
	for key, team := range s.teams {
		if _, id, _ := strings.Cut(key, " "); !team.dark && !s.failed[id] {
			return true
		}
	}
	return len(s.teams) == 0 && len(s.failed) == 0
}

// advance 按本轮观测推进状态，返回本轮应通知的键。读不到不等于已解决。
func (s *seenState) advance(scan watchScan, now time.Time) []string {
	present, held := map[string]bool{}, map[string]bool{}
	for _, it := range scan.items {
		team := scan.teams[it.Runtime+" "+it.TeamID]
		member := deref(it.Member)
		// 读取失败的编组本轮只看到一部分，不登记也不通知；已有条目走缺席分支保留。
		if !needsApproval(it) || scan.failed[it.TeamID] || scan.skips(it.Runtime, it.TeamID, deref(it.Req)) || team.dark || team.unreadable[member] {
			continue
		}
		key := seenKey(it.Runtime, it.TeamID, it.Kind, member, deref(it.Req))
		e := s.Items[key]
		if team.closed {
			// 关闭不是解决：保留已有条目，重新打开后不算新事项。
			if e != nil {
				held[key] = true
				e.Last, e.Absent = now, time.Time{}
			}
			continue
		}
		present[key] = true
		if e == nil {
			e = &seenEntry{First: now}
			s.Items[key] = e
		}
		e.Last, e.Absent = now, time.Time{}
	}
	var due []string
	for key, e := range s.Items {
		if held[key] {
			continue
		}
		if present[key] {
			if e.Count == 0 && now.Sub(e.First) >= notifyAfter || e.Count == 1 && now.Sub(e.Notified) >= remindAfter {
				due = append(due, key)
			}
			continue
		}
		f := strings.Split(key, " ")
		if len(f) != 5 {
			delete(s.Items, key)
			continue
		}
		team := scan.teams[f[0]+" "+f[1]]
		switch {
		case scan.blind || scan.failed[f[1]] || scan.skips(f[0], f[1], f[4]) || team.closed || team.dark || team.unreadable[f[3]]:
			e.Absent = time.Time{} // 读不到与关闭的时间不算进连续缺席
		case e.Absent.IsZero():
			e.Absent = now
		case now.Sub(e.Absent) >= forgetAfter:
			delete(s.Items, key)
		}
	}
	slices.Sort(due)
	return due
}

func watchKindLabel(kind string) string {
	switch kind {
	case "awaiting_user":
		return L("等待答复")
	case "stalled":
		return L("停滞")
	case "blocked":
		return L("回报受阻")
	case "undelivered":
		return L("未送达")
	case "rebind_needed":
		return L("待接回")
	}
	return L("投递结果不明")
}

// watchMessage 只含编组、成员、类别与数量，按编组归并，最多列 3 个编组。
func watchMessage(keys []string) notification {
	type group struct {
		count   map[string]int
		members map[string][]string
	}
	var order []string
	groups := map[string]*group{}
	for _, key := range keys {
		f := strings.Split(key, " ")
		team, kind, member := f[1], f[2], f[3]
		g := groups[team]
		if g == nil {
			g = &group{map[string]int{}, map[string][]string{}}
			groups[team] = g
			order = append(order, team)
		}
		g.count[kind]++
		if member != "" && !slices.Contains(g.members[kind], member) {
			g.members[kind] = append(g.members[kind], member)
		}
	}
	slices.Sort(order)
	var lines []string
	for i, team := range order {
		if i == 3 {
			if rest := len(order) - i; rest == 1 {
				lines = append(lines, L("另有 1 个编组"))
			} else {
				lines = append(lines, fmt.Sprintf(L("另有 %d 个编组"), rest))
			}
			break
		}
		var parts []string
		for _, kind := range sortedKeys(groups[team].count) {
			members := groups[team].members[kind]
			slices.Sort(members)
			parts = append(parts, fmt.Sprintf(L("%s %d（%s）"), watchKindLabel(kind), groups[team].count[kind], strings.Join(members, L("、"))))
		}
		lines = append(lines, fmt.Sprintf(L("编组 %s：%s"), team, strings.Join(parts, L("；"))))
	}
	return notification{title: "Nakama", body: strings.Join(lines, "\n")}
}

// attentionNotify 是 attention --notify：新事项通知一次，没有就安静退出。
func (a *app) attentionNotify() error {
	// 关闭通知期间连状态也不记，否则这段时间的事项会被当成已通知。
	if a.osNotify == nil || !notifyEnabled() {
		return nil
	}
	if watchGOOS != "darwin" {
		return a.fail(L("定时检查与通知只支持 macOS。"))
	}
	var kill func()
	if a.ownGroup != nil {
		kill = a.ownGroup()
	}
	dir := a.st.base().dir
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return a.fail("%v", err)
	}
	lock, err := os.OpenFile(filepath.Join(dir, seenLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return a.fail("%v", err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil // 另一次检查正在进行
		}
		return a.fail("%v", err)
	}

	// 信号可能早于这里到达（只置了 a.stop），两处都要看。
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(stop)
	abort := func(format string, v ...any) error {
		a.errf(format, v...)
		if kill != nil {
			kill()
		}
		return errExit
	}
	interrupted := func() error { return abort(L("检查被信号中断；本次不写状态、不通知。")) }
	if a.stop.Load() {
		return interrupted()
	}

	type result struct {
		scan watchScan
		err  error
	}
	done := make(chan result, 1)
	go func() {
		scan, err := a.scanAttention()
		done <- result{scan, err}
	}()
	var scan watchScan
	select {
	case r := <-done:
		if r.err != nil {
			return r.err
		}
		scan = r.scan
	case <-time.After(watchTimeout):
		return abort(L("检查超过 %s 仍未完成；本次不写状态、不通知。"), watchTimeout)
	case <-stop:
		return interrupted()
	}
	if a.stop.Load() || len(stop) > 0 {
		return interrupted()
	}

	path := filepath.Join(dir, seenName)
	state := loadSeen(path)
	now := watchNow().UTC()
	// 正看着的成员本次不弹，也不消耗提醒次数。
	due := a.unwatched(scan, state.advance(scan, now))
	before := map[string]seenEntry{}
	for _, key := range due {
		e := state.Items[key]
		before[key] = *e
		e.Count, e.Notified = e.Count+1, now
	}
	state.Unreadable = scan.unreadable()
	if scan.readable() {
		state.Checked = now
	}
	// 先落盘再通知：写不进时若照常通知，会每次检查都弹一遍。
	if err := saveSeen(path, state); err != nil {
		return a.fail(L("检查状态写入失败，本次不通知：%v"), err)
	}
	if len(due) == 0 {
		return nil
	}
	n := watchMessage(due)
	if err := a.osNotify(n.title, n.body); err != nil {
		for key, old := range before {
			*state.Items[key] = old
		}
		if serr := saveSeen(path, state); serr != nil {
			a.errf("%v", serr)
		}
		return a.fail(L("通知发送失败，下次检查再试：%v"), err)
	}
	return nil
}

// unwatched 从到期事项里去掉成员 pane 此刻正被看着的。
func (a *app) unwatched(scan watchScan, due []string) []string {
	panes := map[string]string{}
	for _, key := range due {
		f := strings.Split(key, " ")
		panes[key] = scan.teams[f[0]+" "+f[1]].panes[f[3]]
	}
	seen := a.viewed(slices.Collect(maps.Values(panes)))
	return slices.DeleteFunc(due, func(key string) bool { return seen[panes[key]] })
}

// ---- watch install | uninstall | status ----

func watchUsage() string {
	return L("用法：nakama watch install [--yes] | uninstall | status\n")
}

func (a *app) cmdWatch(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		a.outf("%s", watchUsage())
		return nil
	}
	sub, rest := args[0], args[1:]
	yes := sub == "install" && len(rest) == 1 && rest[0] == "--yes"
	if yes {
		rest = nil
	}
	if len(rest) > 0 || sub != "install" && sub != "uninstall" && sub != "status" {
		return a.fail(L("未知参数：%s"), strings.Join(args, " "))
	}
	if watchGOOS != "darwin" {
		return a.fail(L("定时检查与通知只支持 macOS。"))
	}
	home := os.Getenv("HOME")
	if !filepath.IsAbs(home) {
		return a.fail(L("HOME 未设置或不是绝对路径。"))
	}
	plist := filepath.Join(home, "Library", "LaunchAgents", watchLabel+".plist")
	switch sub {
	case "install":
		return a.watchInstall(plist, yes)
	case "uninstall":
		return a.watchUninstall(plist)
	}
	return a.watchStatus()
}

func watchDomain() string { return fmt.Sprintf("gui/%d", os.Getuid()) }
func watchTarget() string { return watchDomain() + "/" + watchLabel }
func watchLoaded() bool   { return launchctlRun("print", watchTarget()) == nil }

// bootout 卸下任务并等它确实消失：紧接着 bootstrap 可能失败。
// 退出码不作准（进行中也返回非零），只看 print 是否还在。
func watchBootout() error {
	berr := launchctlRun("bootout", watchTarget())
	for deadline := time.Now().Add(watchUnloadWait); watchLoaded(); {
		if time.Now().After(deadline) {
			if berr != nil {
				return lerrf(L("任务仍在加载中（bootout：%v）"), berr)
			}
			return errors.New(L("任务卸下后仍在加载中"))
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}

var temporaryRoots = []string{os.TempDir(), "/tmp", "/private/tmp", "/var/folders", "/private/var/folders"}

// temporaryProgram 报告程序（或链接的目标）是否位于会被清掉的临时目录或 go run 缓存。
func temporaryProgram(exe string) bool {
	paths := []string{exe}
	if target, err := filepath.EvalSymlinks(exe); err == nil {
		paths = append(paths, target)
	}
	return slices.ContainsFunc(paths, func(p string) bool {
		for _, root := range temporaryRoots {
			if strings.HasPrefix(p, filepath.Clean(root)+string(filepath.Separator)) {
				return true
			}
		}
		return strings.Contains(p, string(filepath.Separator)+"go-build")
	})
}

// watchEnv 只带定位状态、配置、会话记录与宿主 CLI 所需的变量，不整体复制环境（plist 是明文文件）。
func watchEnv() [][2]string {
	path := filepath.SplitList(os.Getenv("PATH"))
	for _, bin := range []string{herdr.Bin(), os.Getenv("NAKAMA_REX_BIN"), "rex"} {
		if bin == "" {
			continue
		}
		if found, err := exec.LookPath(bin); err == nil {
			if abs, err := filepath.Abs(found); err == nil && !slices.Contains(path, filepath.Dir(abs)) {
				path = append(path, filepath.Dir(abs))
			}
		}
	}
	path = slices.DeleteFunc(path, func(p string) bool { return !filepath.IsAbs(p) })
	env := [][2]string{{"PATH", strings.Join(path, string(os.PathListSeparator))}, {"NAKAMA_LANG", lang()}}
	// launchd 的工作目录是 /，相对路径须先固定下来。目录类变量一律按路径处理；
	// 二进制变量允许裸命令名，仍由 PATH 查找。
	add := func(dir bool, keys ...string) {
		for _, k := range keys {
			v := os.Getenv(k)
			if v == "" {
				continue
			}
			if dir || strings.ContainsRune(v, filepath.Separator) {
				if abs, err := filepath.Abs(v); err == nil {
					v = abs
				}
			}
			env = append(env, [2]string{k, v})
		}
	}
	add(true, "HERDR_PLUGIN_STATE_DIR", "HERDR_PLUGIN_CONFIG_DIR", "XDG_STATE_HOME", "XDG_CONFIG_HOME",
		"CLAUDE_CONFIG_DIR", "CODEX_HOME", "REX_BIN_DIR", "ORCA_CLI_BIN_DIR")
	add(false, "HERDR_BIN_PATH", "NAKAMA_REX_BIN", "NAKAMA_ORCA_BIN")
	return env
}

func watchPlist(exe string, env [][2]string) []byte {
	var b bytes.Buffer
	str := func(s string) {
		b.WriteString("<string>")
		_ = xml.EscapeText(&b, []byte(s))
		b.WriteString("</string>\n")
	}
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
<key>Label</key>
`)
	str(watchLabel)
	b.WriteString("<key>ProgramArguments</key>\n<array>\n")
	for _, arg := range []string{exe, "attention", "--notify"} {
		str(arg)
	}
	fmt.Fprintf(&b, "</array>\n<key>StartInterval</key>\n<integer>%d</integer>\n<key>ProcessType</key>\n", watchInterval)
	str("Background")
	b.WriteString("<key>EnvironmentVariables</key>\n<dict>\n")
	for _, kv := range env {
		b.WriteString("<key>" + kv[0] + "</key>\n")
		str(kv[1])
	}
	b.WriteString("</dict>\n</dict>\n</plist>\n")
	return b.Bytes()
}

var (
	ownLabelRe = regexp.MustCompile(`<key>Label</key>\s*<string>` + regexp.QuoteMeta(watchLabel) + `</string>`)
	ownArgsRe  = regexp.MustCompile(`<key>ProgramArguments</key>\s*<array>\s*<string>[^<]*</string>\s*<string>attention</string>\s*<string>--notify</string>\s*</array>`)
)

// readOwnPlist 返回已装的 plist；不存在返回 nil。不是本工具写的一律拒绝处理。
func readOwnPlist(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if fi.Mode().IsRegular() {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if ownLabelRe.Match(b) && ownArgsRe.Match(b) {
			return b, nil
		}
	}
	return nil, lerrf(L("%s 不是本工具写的，不做改动"), path)
}

// stagePlist 把内容写进同目录的临时文件，改名前不影响原文件。
func stagePlist(path string, b []byte) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp.*")
	if err != nil {
		return "", err
	}
	_, werr := f.Write(b)
	werr = errors.Join(werr, f.Close())
	if werr == nil {
		werr = os.Chmod(f.Name(), 0o644)
	}
	if werr != nil {
		os.Remove(f.Name())
		return "", werr
	}
	return f.Name(), nil
}

func writePlist(path string, b []byte) error {
	tmp, err := stagePlist(path, b)
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func (a *app) watchInstall(plist string, yes bool) error {
	exe, err := watchExecutable()
	if err != nil {
		return a.fail("%v", err)
	}
	if !filepath.IsAbs(exe) || temporaryProgram(exe) {
		return a.fail(L("当前程序在临时目录里（%s），定时任务会指向一个将消失的文件；请用安装好的 nakama 运行。"), exe)
	}
	if os.Getenv("NAKAMA_NO_NOTIFY") == "1" || !notifyEnabled() {
		return a.fail("%s", L("系统通知已关闭（NAKAMA_NO_NOTIFY=1 或配置 notify=false），定时检查装了也不会通知；未安装。"))
	}
	a.outf(L("将安装定时检查：每 10 分钟运行一次 %s attention --notify，发现卡住的事项时发系统通知。\n写入文件：%s\n卸载：nakama watch uninstall\n"), exe, plist)
	if !yes {
		if !stdinIsTTY() {
			return a.fail(L("非交互环境需要 --yes 确认；未安装。"))
		}
		ok, err := a.confirm(L("安装？[y/N] "))
		if err != nil || !ok {
			a.outf("%s\n", L("未安装。"))
			return nil
		}
	}
	if err := launchctlRun("print", watchDomain()); err != nil {
		return a.fail(L("没有图形会话（%s 不可用），无法安装：%v"), watchDomain(), err)
	}
	old, err := readOwnPlist(plist)
	if err != nil {
		return a.fail("%v", err)
	}
	if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
		return a.fail("%v", err)
	}
	// 新文件先写好，写不进时旧任务原样不动。
	tmp, err := stagePlist(plist, watchPlist(exe, watchEnv()))
	if err != nil {
		return a.fail(L("写不进新的定时任务文件，未做改动：%v"), err)
	}
	defer os.Remove(tmp)
	loaded, replaced := watchLoaded(), false
	if loaded {
		if berr := watchBootout(); berr != nil {
			err = lerrf(L("卸下旧任务失败：%v"), berr)
		}
	}
	if err == nil {
		err = os.Rename(tmp, plist)
		replaced = err == nil
	}
	if err == nil {
		_ = launchctlRun("enable", watchTarget()) // 失败时下一步会报出来
		err = launchctlRun("bootstrap", watchDomain(), plist)
	}
	if err != nil {
		a.errf(L("安装失败：%v"), err)
		a.watchRestore(plist, old, loaded, replaced)
		return errExit
	}
	a.outf("%s\n", L("已安装。用 nakama watch status 查看。"))
	return nil
}

// watchRestore 在安装失败后放回旧 plist；原来已加载而现在不在时重新加载。
func (a *app) watchRestore(plist string, old []byte, loaded, replaced bool) {
	restored := old != nil
	if replaced {
		if old == nil {
			os.Remove(plist)
		} else if err := writePlist(plist, old); err != nil {
			a.errf(L("恢复旧的 %s 失败：%v"), plist, err)
			restored = false
		}
	}
	if !loaded {
		return
	}
	if watchLoaded() {
		a.errf(L("旧任务目前仍在加载；稍后用 nakama watch status 查看，显示未加载时重新运行 nakama watch install。"))
		return
	}
	if restored {
		err := launchctlRun("bootstrap", watchDomain(), plist)
		if err == nil {
			a.errf(L("旧任务已重新加载。"))
			return
		}
		a.errf(L("重新加载旧任务失败：%v"), err)
	}
	a.errf(L("旧任务已停；排除上面的问题后重新运行 nakama watch install。"))
}

func (a *app) watchUninstall(plist string) error {
	old, err := readOwnPlist(plist)
	if err != nil {
		return a.fail("%v", err)
	}
	// 没有图形会话时 print 一律失败，不能据此认定任务没在加载。
	if err := launchctlRun("print", watchDomain()); err != nil && old != nil {
		return a.fail(L("没有图形会话（%s 不可用），无法确认任务已卸下，未做改动：%v"), watchDomain(), err)
	}
	loaded := watchLoaded()
	if loaded {
		if err := watchBootout(); err != nil {
			return a.fail(L("卸下任务失败，保留 %s：%v"), plist, err)
		}
	}
	dir := a.st.base().dir
	// 锁文件保留：手动检查可能正持有它，删掉会让下一次检查与之并发。
	for _, path := range []string{plist, filepath.Join(dir, seenName)} {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return a.fail("%v", err)
		}
	}
	if old == nil && !loaded {
		a.outf("%s\n", L("未安装定时检查。"))
	} else {
		a.outf("%s\n", L("已卸载定时检查。"))
	}
	return nil
}

func (a *app) watchStatus() error {
	loaded := watchLoaded()
	if loaded {
		a.outf("%s\n", L("定时检查：已加载"))
	} else {
		a.outf("%s\n", L("定时检查：未加载"))
	}
	state := loadSeen(filepath.Join(a.st.base().dir, seenName))
	checked := state.Checked
	if checked.IsZero() {
		a.outf("%s\n", L("上次成功检查：无"))
	} else {
		a.outf(L("上次成功检查：%s\n"), checked.Local().Format(time.RFC3339))
	}
	if list := state.Unreadable; len(list) > 0 {
		text := strings.Join(list[:min(len(list), 3)], L("、"))
		if len(list) > 3 {
			text += fmt.Sprintf(L("，另有 %d 个"), len(list)-3)
		}
		a.outf(L("读不到、未检查：%s\n"), strings.Map(printable, text))
	}
	if loaded && watchNow().Sub(checked) > staleCheck {
		a.outf("%s\n", L("超过 30 分钟没有成功检查：可能刚安装、刚唤醒，检查一直失败，或宿主没有运行。"))
	}
	return nil
}
