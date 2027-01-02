package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// 假 herdr：测试二进制自身在 TestMain 识别 NAKAMA_FAKE_HERDR_LOG 后充当 HERDR_BIN_PATH，
// 记录 argv（JSON 行）、按环境变量注入错误、用 barrier 文件做并发编排（不用固定 sleep）。
func TestMain(m *testing.M) {
	os.Setenv("NAKAMA_LANG", "zh")         // 既有断言按中文源文案编写；其他语言由 i18n_test 覆盖
	priceTransport = noNetwork{}           // 建组会后台取单价：测试（含子进程入口）默认不联网
	ccCheckOn = false                      // 建组前的 cc 检查会跑运行测试者的 shell
	hookProbeWait = 200 * time.Millisecond // 假宿主多数不写结论行，别按真实上限等
	// 测试（含以本二进制充当入口的子进程）从不碰真实的 launchd 与系统通知。
	osascriptPath = filepath.Join(os.TempDir(), "nakama-test-no-osascript")
	launchctlRun = func(...string) error { return errors.New("launchctl is disabled in tests") }
	if d, err := time.ParseDuration(os.Getenv("NAKAMA_TEST_WATCH_TIMEOUT")); err == nil {
		watchTimeout, watchGOOS = d, "darwin"
	}
	if len(os.Args) > 1 && os.Args[1] == "--hr-run-main" { // 以测试二进制充当真实入口
		stdinIsTTY = func() bool { return os.Getenv("NAKAMA_TEST_TTY") != "" } // 子进程 stdin 是管道，按测试声明视作终端
		if os.Getenv("NAKAMA_TEST_NO_TTY_GRAB") != "" {
			breakTerminalGrab()
		}
		if os.Getenv("NAKAMA_TEST_STOP_DELAY") != "" { // 把“查完还没停住”的窗口拉长
			restHook = func(stage string) {
				if stage == "before-stop" {
					time.Sleep(1500 * time.Millisecond)
				}
			}
		}
		// 子进程按生产间隔轮询，单步可睡到 10 秒；用例经环境变量给每次睡眠设上限。
		if limit, err := time.ParseDuration(os.Getenv("NAKAMA_TEST_WAIT_CAP")); err == nil {
			waitSleep = func(d time.Duration) { sleepFor(min(d, limit)) }
		}
		os.Exit(run(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == runEngineCommand { // 启动行里的父进程直接调用本二进制
		os.Exit(run(os.Args[1:]))
	}
	if filepath.Base(os.Args[0]) == "claude" { // 父进程托管用例里的假引擎
		fakeEngine()
		return
	}
	if len(os.Args) > 1 && os.Args[1] == compactHintCommand { // 启动命令里的 hook 直接调用本二进制
		os.Exit(run(os.Args[1:]))
	}
	if block := os.Getenv("NAKAMA_FAKE_SHELL_BLOCK"); block != "" { // 假 rex 里的 shell 在等待恢复
		fakeShell(block, os.Getenv("NAKAMA_FAKE_SHELL_LINE"))
		os.Exit(0)
	}
	if os.Getenv("NAKAMA_FAKE_REX_MODE") != "" { // fake rex 脚本 exec 测试二进制时设置
		fakeRex(os.Args[1:])
		os.Exit(0)
	}
	if os.Getenv("NAKAMA_FAKE_ORCA_MODE") != "" { // fake orca 脚本 exec 测试二进制时设置
		fakeOrca(os.Args[1:])
		return
	}
	if os.Getenv("NAKAMA_FAKE_HERDR_LOG") != "" {
		os.Exit(runFakeHerdr(os.Args[1:], os.Stdout, os.Stderr))
	}
	// 测试从不连接运行测试者所在的真实 Rex：清掉 Rex 注入的上下文，未显式注入假 rex 的调用一律失败。
	for _, k := range []string{"REX_BLOCK", "REX_SESSION", "REX_SERVER", "REX_BIN_DIR"} {
		os.Unsetenv(k)
	}
	os.Setenv("NAKAMA_REX_BIN", filepath.Join(os.TempDir(), "nakama-test-no-rex"))
	os.Setenv("NAKAMA_NO_NOTIFY", "1") // 经真实入口的子进程不得弹真实系统通知
	diagOff = true                     // 直接调用 run 的用例用的是本机状态根
	// 只装一次、用例只切原子指针：用例结束后残留的 goroutine 读不到被改写的全局。
	newRex, herdr.Run = inprocNewRex, inprocHerdrRun
	installPanelHost()
	os.Exit(runIsolated(m))
}

// runIsolated 让没自设状态目录的用例落在临时目录，碰不到本机的真实编组。
// 再次进到这里的子进程沿用父用例给的环境，不改。
func runIsolated(m *testing.M) int {
	const mark = "NAKAMA_TEST_STATE_ISOLATED"
	if os.Getenv(mark) != "" {
		return m.Run()
	}
	dir, err := os.MkdirTemp("", "nakama-test-state-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	os.Setenv(mark, "1")
	os.Setenv("HERDR_PLUGIN_STATE_DIR", dir)
	return m.Run()
}

type noNetwork struct{}

func (noNetwork) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("network is disabled in tests")
}

type nameRow struct{ key, pane, term, kind, sess string }

func readRows(file string) []nameRow {
	b, _ := os.ReadFile(file)
	var rows []nameRow
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if l == "" {
			continue
		}
		f := append(strings.SplitN(l, "|", 5), "", "", "", "", "")
		rows = append(rows, nameRow{f[0], f[1], f[2], f[3], f[4]})
	}
	return rows
}

func writeRows(file string, rows []nameRow) {
	var sb strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&sb, "%s|%s|%s|%s|%s\n", r.key, r.pane, r.term, r.kind, r.sess)
	}
	os.WriteFile(file, []byte(sb.String()), 0o644)
}

func appendRow(file string, r nameRow) { writeRows(file, append(readRows(file), r)) }

func fakeHerdr(args []string, stdout, stderr io.Writer) {
	log := os.Getenv("NAKAMA_FAKE_HERDR_LOG")
	names := log + ".names"
	line, _ := json.Marshal(map[string]any{"argv": args})
	f, _ := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	f.Write(append(line, '\n'))
	f.Close()
	get := func(i int) string {
		if i < len(args) {
			return args[i]
		}
		return ""
	}
	env := func(k, d string) string {
		if v := os.Getenv(k); v != "" {
			return v
		}
		return d
	}
	lookup := func(t string) (nameRow, bool) {
		for _, r := range readRows(names) {
			if r.key == t {
				return r, true
			}
		}
		return nameRow{}, false
	}
	lookupPane := func(t string) (nameRow, bool) {
		for _, r := range readRows(names) {
			if r.pane == t {
				return r, true
			}
		}
		return nameRow{}, false
	}
	errOut := func(code string) {
		fmt.Fprintf(stderr, `{"error":{"code":"%s"}}`+"\n", code)
		panic(fakeExit(1))
	}
	counter := func(file string) int {
		b, _ := os.ReadFile(file)
		n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		n++
		os.WriteFile(file, []byte(strconv.Itoa(n)), 0o644)
		return n
	}
	if os.Getenv("NAKAMA_FAKE_HANG") != "" && (get(1) == "get") && (get(0) == "pane" || get(0) == "agent") {
		time.Sleep(time.Minute)
	}
	switch get(0) + " " + get(1) {
	case "pane current", "pane get":
		if os.Getenv("NAKAMA_FAKE_PANE_GET_FAIL") != "" {
			errOut("server_unavailable")
		}
		pane := env("FAKE_ANCHOR_PANE", "w0:p1")
		if get(1) == "get" && get(2) != "" {
			pane = get(2)
		}
		if strings.Contains(","+os.Getenv("FAKE_CLOSED_PANES")+",", ","+pane+",") {
			errOut("pane_not_found") // 真实 Herdr 0.9.5：已关闭的 pane 在 stderr 报 pane_not_found
		}
		cwd := env("FAKE_ANCHOR_CWD", "/tmp")
		tab := "w0:t1"
		if other := os.Getenv("FAKE_OTHER_TAB_PANE"); other != "" && pane == other {
			tab = "w0:t9" // 模拟新 pane 落在锚点以外的 tab
		}
		if os.Getenv("FAKE_ANCHOR_CWD_EMPTY") != "" {
			cwd = ""
		}
		term := "term_" + pane
		if r, ok := lookupPane(pane); ok {
			term = r.term
		} else if at := os.Getenv("FAKE_ANCHOR_TERM"); at != "" && pane == env("FAKE_ANCHOR_PANE", "w0:p1") {
			// 模拟重启后 shell 锚点的 terminal 变化（锚点无 agent 行，无法经 agent get 观测）。
			term = at
		}
		// 逐 pane 覆盖（按 "pane=value;..." 解析）：用于构造“同 pane ID 被复用到另一终端/目录”的现场。
		if v, ok := paneOverride("FAKE_PANE_TERM", pane); ok {
			term = v
		}
		if v, ok := paneOverride("FAKE_PANE_CWD", pane); ok {
			cwd = v
		}
		if _, ok := paneOverride("FAKE_PANE_QUERY_FAIL", pane); ok {
			errOut("server_unavailable")
		}
		fmt.Fprintf(stdout, `{"id":"cli:pane:%s","result":{"pane":{"pane_id":"%s","cwd":"%s","workspace_id":"w0","scroll":{"offset_from_bottom":0},"tab_id":"%s","terminal_id":"%s","agent_status":"unknown"}}}`+"\n", get(1), pane, cwd, tab, term)
	case "pane process-info":
		// FAKE_PROC_ARGV="pane=arg1 arg2|arg1 ...;..."：该 pane 前台进程组（| 分隔进程，空格分隔 argv）。
		argv, ok := paneOverride("FAKE_PROC_ARGV", get(3))
		if !ok {
			errOut("pane_not_found")
		}
		var procs []map[string]any
		for i, p := range strings.Split(argv, "|") {
			procs = append(procs, map[string]any{"argv": strings.Fields(p), "pid": 4242 + i})
		}
		b, _ := json.Marshal(procs)
		fmt.Fprintf(stdout, `{"result":{"process_info":{"foreground_processes":%s}}}`+"\n", b)
	case "pane rename":
		if os.Getenv("NAKAMA_FAKE_PANE_RENAME_FAIL") != "" {
			errOut("server_unavailable")
		}
		fmt.Fprintln(stdout, `{"result":{"ok":true}}`)
	case "pane split":
		if dir := os.Getenv("NAKAMA_FAKE_SPLIT_BARRIER"); dir != "" {
			if _, err := os.Stat(filepath.Join(dir, "ready")); err != nil {
				os.WriteFile(filepath.Join(dir, "ready"), nil, 0o644)
				for i := 0; i < 400; i++ {
					if _, err := os.Stat(filepath.Join(dir, "release")); err == nil {
						break
					}
					time.Sleep(50 * time.Millisecond)
				}
			}
		}
		b, _ := os.ReadFile(log + ".split")
		n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		n++
		if failAt := os.Getenv("NAKAMA_FAKE_SPLIT_FAIL_AT"); failAt != "" && failAt == strconv.Itoa(n) {
			errOut("pane_split_failed")
		}
		os.WriteFile(log+".split", []byte(strconv.Itoa(n)), 0o644)
		fmt.Fprintf(stdout, `{"result":{"pane":{"pane_id":"w0:p%d"}}}`+"\n", 9+n)
	case "pane run":
		kind := "shell"
		switch cmd := get(3); {
		case strings.Contains(cmd, "pi --approve"):
			kind = "pi"
		case strings.Contains(cmd, "agy --model"):
			kind = "agy"
		case strings.Contains(cmd, "cc"):
			kind = "claude"
		}
		sess := ""
		if os.Getenv("NAKAMA_FAKE_RUN_SESSION") != "" { // 启动即带会话；--resume 给出的会话即其会话
			sess = "sess-" + get(2)
			if _, after, ok := strings.Cut(get(3), "--resume "); ok {
				sess = env("NAKAMA_FAKE_RESUME_SESSION", strings.Trim(after, "'"))
			}
		}
		appendRow(names, nameRow{env("NAKAMA_FAKE_MANUAL_NAME", "@"+get(2)), get(2), "term_" + get(2), kind, sess})
		fmt.Fprintln(stdout, `{"result":{"ok":true}}`)
	case "agent start":
		name, kind, pane := get(2), "", ""
		for i := 3; i < len(args); i++ {
			switch args[i] {
			case "--kind":
				i++
				kind = get(i)
			case "--pane":
				i++
				pane = get(i)
			}
		}
		if os.Getenv("FAKE_STRICT_NAME") != "" && !regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`).MatchString(name) {
			fmt.Fprintln(stderr, `{"error":{"code":"invalid_agent_name","message":"agent name must start with a lowercase letter (1-32 characters)"}}`)
			panic(fakeExit(1))
		}
		if n, _ := strconv.Atoi(os.Getenv("FAKE_BUSY_ATTEMPTS")); n > 0 && counter(log+".busy") <= n {
			errOut("agent_pane_busy")
		}
		if sfx := os.Getenv("NAKAMA_FAKE_START_FAIL_SUFFIX"); sfx != "" && strings.HasSuffix(name, sfx) {
			errOut("server_unavailable") // 仅让名称后缀匹配的成员启动失败（多成员失败注入）
		}
		appendRow(names, nameRow{name, pane, "term_" + pane, kind, ""})
		if os.Getenv("NAKAMA_FAKE_START_NOT_READY") != "" {
			// 真实 Herdr：启动时卡在对话框，名字保留但返回 agent_not_ready。
			errOut("agent_not_ready")
		}
		fmt.Fprintln(stdout, `{"result":{"ok":true}}`)
	case "agent rename":
		pane, name := get(2), get(3)
		if os.Getenv("NAKAMA_FAKE_RENAME_INPLACE") != "" {
			// 模拟真实 Herdr：就地改名（同一 pane 只保留一行）。FAIL_AT=n：第 n 次不生效并失败；APPLY_ERR_AT=n：生效后返回错误。
			n := strconv.Itoa(counter(log + ".rename"))
			if n == os.Getenv("NAKAMA_FAKE_RENAME_FAIL_AT") {
				errOut("agent_rename_failed")
			}
			term, kind, sess := "term_"+pane, "claude", ""
			if r, ok := lookupPane(pane); ok {
				term, kind, sess = r.term, r.kind, r.sess
			}
			kept := []nameRow{}
			for _, r := range readRows(names) {
				if r.pane != pane {
					kept = append(kept, r)
				}
			}
			writeRows(names, append(kept, nameRow{name, pane, term, kind, sess}))
			if n == os.Getenv("NAKAMA_FAKE_RENAME_APPLY_ERR_AT") {
				errOut("agent_rename_timeout")
			}
			fmt.Fprintln(stdout, `{"result":{"ok":true}}`)
			return
		}
		term, kind := "term_"+pane, "claude"
		if r, ok := lookupPane(pane); ok {
			term, kind = r.term, r.kind
		}
		appendRow(names, nameRow{name, pane, term, kind, os.Getenv("NAKAMA_FAKE_RENAME_SESSION")})
		fmt.Fprintln(stdout, `{"result":{"ok":true}}`)
	case "agent get":
		if dir := os.Getenv("NAKAMA_FAKE_GET_BARRIER"); dir != "" && counter(filepath.Join(dir, "gets")) > getBarrierSkip() {
			if _, err := os.Stat(filepath.Join(dir, "ready")); err != nil {
				os.WriteFile(filepath.Join(dir, "ready"), nil, 0o644)
				for i := 0; i < 400; i++ {
					if _, err := os.Stat(filepath.Join(dir, "release")); err == nil {
						break
					}
					time.Sleep(50 * time.Millisecond)
				}
			}
		}
		if n, _ := strconv.Atoi(os.Getenv("NAKAMA_FAKE_GET_DELAY_N")); n > 0 && counter(log+".getcount") <= n {
			errOut("agent_not_found")
		}
		if c := os.Getenv("NAKAMA_FAKE_GET_ERROR"); c != "" {
			errOut(c)
		}
		if os.Getenv("NAKAMA_FAKE_GET_FAIL") != "" {
			errOut("agent_not_found")
		}
		r, ok := lookup(get(2))
		if !ok {
			r, ok = lookupPane(get(2))
		}
		if !ok {
			errOut("agent_not_found")
		}
		name := r.key
		if strings.HasPrefix(name, "@") {
			name = ""
		}
		sess := "null"
		if r.sess != "" {
			sess = `{"value":"` + r.sess + `"}`
		}
		if n, _ := strconv.Atoi(os.Getenv("NAKAMA_FAKE_SESSION_AFTER")); n > 0 && sess == "null" && counter(log+".sessget."+r.pane) > n {
			sess = `{"value":"sess-late"}`
		}
		// 提交后第 N 次查到这个成员起换成另一个会话：核对过了才换。
		if n, _ := strconv.Atoi(os.Getenv("NAKAMA_FAKE_SWAP_AFTER_GETS")); n > 0 {
			if b, _ := os.ReadFile(log + ".prompted"); string(b) == r.key && counter(log+".aftergets") > n {
				sess = `{"value":"sess-changed"}`
			}
		}
		status := env("FAKE_STATUS", "idle")
		if f := os.Getenv("NAKAMA_FAKE_STATUS_FILE"); f != "" { // 跨进程可改的状态：文件内容即 agent_status
			if b, err := os.ReadFile(f); err == nil {
				status = strings.TrimSpace(string(b))
			}
		}
		if slices.Contains(strings.Split(os.Getenv("FAKE_BLOCKED_PANES"), ","), r.pane) {
			status = "blocked"
		}
		if seq := os.Getenv("NAKAMA_FAKE_STATUS_SEQ"); seq != "" {
			// 按 get 的次序逐个给出状态，末项重复，miss 为一次读取失败；blocked/unknown 时无 session，进入 idle 等稳定状态后才上报 NAKAMA_FAKE_LATE_SESSION。
			states := strings.Split(seq, ",")
			status = states[min(counter(log+".statusget"), len(states))-1]
			if status == "miss" { // 一次读取失败
				errOut("agent_not_found")
			}
			if status == "blocked" || status == "unknown" {
				sess = "null"
			} else if late := os.Getenv("NAKAMA_FAKE_LATE_SESSION"); late != "" && sess == "null" {
				sess = `{"value":"` + late + `"}`
			}
		}
		if busyUnderLock(log, name) {
			if os.Getenv("NAKAMA_FAKE_BUSY_ON_GET") != "" { // 不经 agent wait 就忙起来：查状态时用户已提交
				prompt, _ := os.ReadFile(os.Getenv("NAKAMA_FAKE_BUSY_PROMPT"))
				appendRecord(os.Getenv("NAKAMA_FAKE_RECORD"), "accepted", string(prompt))
			}
			status = "working"
		}
		if sfx := os.Getenv("FAKE_WORKING_SUFFIX"); sfx != "" && name != "" && strings.HasSuffix(name, sfx) {
			status = "working"
		}
		fmt.Fprintf(stdout, `{"result":{"agent":{"name":"%s","pane_id":"%s","terminal_id":"%s","agent":"%s","agent_session":%s,"agent_status":"%s"}}}`+"\n", name, r.pane, r.term, r.kind, sess, status)
	case "agent wait":
		time.Sleep(10 * time.Millisecond)                           // 真实 herdr 阻塞到状态变化或超时；立即返回会让等待循环空转
		if busyUnderLock(log, os.Getenv("NAKAMA_FAKE_BUSY_NAME")) { // 等待期间用户在收件人 pane 里提交
			prompt, _ := os.ReadFile(os.Getenv("NAKAMA_FAKE_BUSY_PROMPT"))
			appendRecord(os.Getenv("NAKAMA_FAKE_RECORD"), "accepted", string(prompt))
			os.WriteFile(log+".busydone", nil, 0o644)
		}
		if os.Getenv("NAKAMA_FAKE_WAIT_NO_UNTIL") != "" && strings.Contains(strings.Join(args, " "), "--until") {
			errOut("invalid_argument") // 模拟不认 --until 的旧 herdr
		}
		if to := os.Getenv("NAKAMA_FAKE_WAIT_UNTIL_SET"); to != "" && strings.Contains(strings.Join(args, " "), "--until") {
			os.WriteFile(os.Getenv("NAKAMA_FAKE_STATUS_FILE"), []byte(to), 0o644) // 带 --until 的等待期间状态变化
		}
		if d := os.Getenv("NAKAMA_FAKE_WAIT_MKDIR"); d != "" { // 等待期间 long-task 建压缩锁，角色随即 idle
			os.MkdirAll(d, 0o700)
			if f := os.Getenv("NAKAMA_FAKE_STATUS_FILE"); f != "" {
				os.WriteFile(f, []byte("idle"), 0o644)
			}
		}
		if dir := os.Getenv("NAKAMA_FAKE_WAIT_BARRIER"); dir != "" {
			os.WriteFile(filepath.Join(dir, fmt.Sprintf("ready.%d", os.Getpid())), nil, 0o644)
			for i := 0; i < 400; i++ {
				if _, err := os.Stat(filepath.Join(dir, "release")); err == nil {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
		}
		fmt.Fprintln(stdout, `{"result":{"ok":true}}`)
	case "agent prompt":
		if dir := os.Getenv("NAKAMA_FAKE_PROMPT_OVERLAP"); dir != "" { // 检测同一收件人的提交区是否重叠
			marker := filepath.Join(dir, "inflight."+get(2))
			if f, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644); err == nil {
				f.Close()
				time.Sleep(150 * time.Millisecond)
				os.Remove(marker)
			} else {
				os.WriteFile(filepath.Join(dir, "overlap"), nil, 0o644)
			}
		}
		if dir := os.Getenv("NAKAMA_FAKE_PROMPT_BARRIER"); dir != "" && get(2) == os.Getenv("NAKAMA_FAKE_PROMPT_BARRIER_NAME") {
			// 带上 pid：杀掉调用方的用例要靠它收掉本进程。改名落位，读的一方不会看到半截。
			tmp := filepath.Join(dir, "ready.tmp")
			os.WriteFile(tmp, []byte(strconv.Itoa(os.Getpid())), 0o644)
			os.Rename(tmp, filepath.Join(dir, "ready"))
			for i := 0; i < 400; i++ {
				if _, err := os.Stat(filepath.Join(dir, "release")); err == nil {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
		}
		if code := os.Getenv("NAKAMA_FAKE_PROMPT_ERROR_THEN_HANG"); code != "" { // 报了错却不退出，等调用方到点结束
			fmt.Fprintf(os.Stderr, `{"error":{"code":"%s"}}`+"\n", code)
			time.Sleep(20 * time.Second)
			os.Exit(1)
		}
		os.WriteFile(log+".prompted", []byte(get(2)), 0o644)
		if sess := os.Getenv("NAKAMA_FAKE_SWAP_ON_PROMPT"); sess != "" { // 收下这条之后、宿主返回之前，成员换了会话
			rows := readRows(names)
			for i := range rows {
				if rows[i].key == get(2) {
					rows[i].sess = strings.TrimPrefix(sess, "-") // "-" 表示读不到会话号
				}
			}
			writeRows(names, rows)
		}
		// codex/agy：首条输入送达后才有 session。
		reportSession := func() {
			if os.Getenv("NAKAMA_FAKE_SESSION_ON_PROMPT") == "" {
				return
			}
			rows := readRows(names)
			for i := range rows {
				if rows[i].key == get(2) && rows[i].sess == "" {
					rows[i].sess = "sess-" + rows[i].key
				}
			}
			writeRows(names, rows)
		}
		if code := os.Getenv("FAKE_PROMPT_ERROR"); code != "" {
			if p := os.Getenv("NAKAMA_FAKE_RECORD"); p != "" && os.Getenv("NAKAMA_FAKE_RECORD_ON_ERROR") != "" { // 收件人已经收下，宿主才报错
				appendRecord(p, os.Getenv("NAKAMA_FAKE_RECORD_MODE"), get(3))
				reportSession()
			}
			errOut(code)
		}
		if p := os.Getenv("NAKAMA_FAKE_RECORD"); p != "" { // 收件人的会话记录在提交后追加
			appendRecord(p, os.Getenv("NAKAMA_FAKE_RECORD_MODE"), get(3))
		}
		reportSession()
		fmt.Fprintln(stdout, `{"result":{"ok":true}}`)
	case "plugin update":
		if os.Getenv("FAKE_PLUGIN_UPDATE_FAIL") != "" {
			fmt.Fprintln(stderr, "error: unrecognized subcommand 'update'")
			panic(fakeExit(2))
		}
		fmt.Fprintln(stdout, `{"result":{"ok":true}}`)
	case "plugin list":
		fmt.Fprintf(stdout, `{"result":{"plugins":[{"source":{"kind":"%s"}}]}}`+"\n", env("FAKE_PLUGIN_SOURCE", "local"))
	case "plugin pane":
		if os.Getenv("NAKAMA_FAKE_PLUGIN_OPEN_FAIL") != "" {
			errOut("plugin_pane_open_failed")
		}
		fmt.Fprintln(stdout, `{"result":{"ok":true}}`)
	case "pane read":
		if os.Getenv("FAKE_PANE_READ_FAIL") != "" {
			errOut("server_unavailable")
		}
		if get(6) == "ansi" {
			screen := os.Getenv("FAKE_COMPOSER")
			if path := os.Getenv("FAKE_COMPOSER_FILE"); path != "" {
				b, _ := os.ReadFile(path) // 用例可在运行中改写这个文件来模拟对话框消失；缺失或为空时用默认屏
				screen = string(b)
			}
			if first := os.Getenv("FAKE_COMPOSER_FIRST"); first != "" && counter(log+".composerreads") == 1 {
				screen = first // 只有第一次读屏返回瞬时草稿，之后读到的是空输入框（模拟启动期刷新）
			}
			if screen != "" {
				fmt.Fprintln(stdout, screen)
				break
			}
			r, _ := lookupPane(get(2))
			marker := map[string]string{"claude": "❯\u00a0", "pi": "\x1b[0m\x1b[7m \x1b[0m", "agy": ">", "qodercli": " > \x1b[48;2;1;2;3m \x1b[0m\x1b[38;2;3;2;1m Type your message or @path/to/file"}[r.kind]
			if r.kind == "codex" {
				fmt.Fprint(stdout, "\n\x1b[48;5;8m       \x1b[0m\n\x1b[1m›\x1b[0m \x1b[2mAsk anything\x1b[0m\n\x1b[48;5;8m       \x1b[0m\n")
			} else {
				fmt.Fprintf(stdout, "────────\n%s\n────────\n", marker)
			}
		} else if path := os.Getenv("FAKE_PANE_TEXT_FILE"); path != "" {
			b, err := os.ReadFile(path)
			if err != nil {
				errOut("read_failed")
			}
			counter(path + ".reads")
			fmt.Fprint(stdout, string(b))
		} else {
			fmt.Fprintln(stdout, os.Getenv("FAKE_PANE_TEXT"))
		}
	case "agent read":
		if os.Getenv("FAKE_AGENT_READ_FAIL") != "" {
			errOut("agent_not_found")
		}
		if s := os.Getenv("FAKE_AGENT_READ_TEXT"); s != "" {
			fmt.Fprint(stdout, s)
		} else {
			fmt.Fprintln(stdout, "recent output")
		}
	case "agent list":
		fmt.Fprintln(stdout, `{"result":{"agents":[]}}`)
	default:
		fmt.Fprintln(stdout, `{"result":{"ok":true}}`)
	}
}

// ---- 测试环境 ----
type tenv struct {
	t         *testing.T
	root      string // 临时根
	proj      string
	ctx       string
	log       string
	repoRoot  string // 插件根（prompts/）
	ccEnvPath string
	rex       *inprocRex // fakeRexFixture 之后非空
}

// envRepo 是每个用例项目目录里那个没有提交的仓库。
var envRepo repoImage

func newEnv(t *testing.T) *tenv {
	t.Helper()
	root := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	repo, _ := filepath.Abs("../..")
	e := &tenv{t: t, root: root, proj: filepath.Join(root, "proj"), ctx: filepath.Join(root, "ctx.md"), log: filepath.Join(root, "herdr.log"), repoRoot: repo}
	for k, v := range map[string]string{
		"HOME": root, "TMPDIR": root, "HERDR_BIN_PATH": exe,
		"HERDR_PLUGIN_STATE_DIR": filepath.Join(root, "state"), "HERDR_PLUGIN_CONFIG_DIR": filepath.Join(root, "config"),
		"NAKAMA_FAKE_HERDR_LOG": e.log, "FAKE_ANCHOR_PANE": "w0:p1", "FAKE_ANCHOR_CWD": e.proj,
		"HERDR_PANE_ID": "", "HERDR_PLUGIN_CONTEXT_JSON": "",
		// 经真实入口的子进程不派生脱离的后台补投：它比用例活得久，还在往临时目录写。
		"NAKAMA_NO_AUTO_RESEND": "1",
		// 自动压缩判定读取的宿主变量：不继承运行测试者的 Orca 上下文与引擎配置目录，由用例显式设置。
		"ORCA_TERMINAL_HANDLE": "", "NAKAMA_RUNTIME": "", "CLAUDE_CONFIG_DIR": "", "CODEX_HOME": "", "PI_CODING_AGENT_DIR": "", "NAKAMA_LONG_TASK_DIR": "", "CODEX_THREAD_ID": "",
	} {
		t.Setenv(k, v)
	}
	isolateAdminSkillRoots(t, filepath.Join(root, "admin"))
	os.MkdirAll(e.proj, 0o755)
	envRepo.into(t, e.proj, func(dir string) string {
		for _, c := range [][]string{{"init", "-q", "--template="}, {"remote", "add", "origin", "git@example.invalid:acme/demo-repo.git"}} {
			if out, err := exec.Command("git", append([]string{"-C", dir}, c...)...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", c, err, out)
			}
		}
		return ""
	})
	os.WriteFile(e.ctx, []byte("项目上下文：只读参考。\n"), 0o644)
	os.WriteFile(e.log, nil, 0o644)
	os.WriteFile(e.log+".names", nil, 0o644)
	return e
}

func (e *tenv) config(kind string) {
	e.t.Helper()
	proj := fmt.Sprintf(`{ "demo-repo": { "prefix": "dm", "context_file": %q, "trigger": ";dm.ctx" } }`, e.ctx)
	cfg := map[string]string{
		"normal": `{ "default_profile": { "owner": "sol", "worker": "ds", "advisor": "none", "pi_provider": "demo-provider",
  "engine_map": { "sol": "codex/gpt-6.2-sol:high", "ds": { "owner": "pi/model-x:low", "worker": "pi/model-x:low", "advisor": "pi/model-x:high" }, "cc": "cc" } },
  "projects": ` + proj + ` }`,
		"codex":     `{ "default_profile": { "owner": "codex/gpt-6.2-sol:high", "worker": "codex/gpt-6.1-luna:medium", "advisor": "none" }, "projects": {} }`,
		"ccworker":  `{ "default_profile": { "owner": "codex/gpt-6.2-sol:high", "worker": "cc/haiku:low", "advisor": "none" }, "projects": ` + proj + ` }`,
		"noproj":    `{ "default_profile": { "owner": "codex/gpt-6.2-sol:high", "worker": "codex/gpt-6.2-sol:medium", "advisor": "none" }, "projects": {} }`,
		"badctx":    fmt.Sprintf(`{ "default_profile": { "owner": "codex/gpt-6.2-sol:high", "worker": "codex/gpt-6.2-sol:medium", "advisor": "none" }, "projects": { "demo-repo": { "prefix": "dm", "context_file": %q, "trigger": ";dm.ctx" } } }`, filepath.Join(e.root, "missing.md")),
		"badprefix": fmt.Sprintf(`{ "default_profile": { "owner": "codex/gpt-6.2-sol:high", "worker": "codex/gpt-6.2-sol:medium", "advisor": "none" }, "projects": { "demo-repo": { "prefix": "Bad_Name", "context_file": %q, "trigger": ";dm.ctx" } } }`, e.ctx),
		"ccenv":     fmt.Sprintf(`{ "default_profile": { "owner": "ccenv/model-x", "worker": "cc", "advisor": "none", "cc_env_file": %q }, "projects": %s }`, e.ccEnvPath, proj),
		"piowner":   `{ "default_profile": { "owner": "pi/model-x:low", "worker": "codex/gpt-6.1-luna:medium", "advisor": "none", "pi_provider": "demo-provider" }, "projects": {} }`,
	}[kind]
	e.rawConfig(cfg)
}

func (e *tenv) rawConfig(s string) {
	e.t.Helper()
	dir := os.Getenv("HERDR_PLUGIN_CONFIG_DIR")
	os.MkdirAll(dir, 0o755)
	if err := os.WriteFile(filepath.Join(dir, "config.local.json"), []byte(s), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

// run 在进程内执行一次命令（假 herdr 仍是独立子进程）；返回是否成功与合并输出。
func (e *tenv) run(args ...string) (bool, string) {
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore()} // poll 零值=不等待
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	defer a.unlockAll()
	err := a.dispatch(args)
	return err == nil, buf.String()
}

func (e *tenv) mustRun(args ...string) string {
	e.t.Helper()
	ok, out := e.run(args...)
	if !ok {
		e.t.Fatalf("%v 应成功：\n%s", args, out)
	}
	return out
}

func (e *tenv) mustFail(args ...string) string {
	e.t.Helper()
	ok, out := e.run(args...)
	if ok {
		e.t.Fatalf("%v 应非零：\n%s", args, out)
	}
	return out
}

func (e *tenv) argvs() [][]string {
	b, _ := os.ReadFile(e.log)
	var all [][]string
	for _, l := range strings.Split(string(b), "\n") {
		var r struct{ Argv []string }
		if json.Unmarshal([]byte(l), &r) == nil && r.Argv != nil {
			all = append(all, r.Argv)
		}
	}
	return all
}

// 只统计真正消费状态序列的查询，忽略启动前对不存在的 agent 的探测。
func (e *tenv) statusReads() int {
	e.t.Helper()
	b, err := os.ReadFile(e.log + ".statusget")
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		e.t.Fatal(err)
	}
	n, err := strconv.Atoi(string(b))
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *tenv) count(a, b string) int {
	n := 0
	for _, v := range e.argvs() {
		if len(v) > 1 && v[0] == a && v[1] == b {
			n++
		}
	}
	return n
}

func (e *tenv) argvOf(a, b, third string) []string {
	for _, v := range e.argvs() {
		if len(v) > 2 && v[0] == a && v[1] == b && v[2] == third {
			return v
		}
	}
	return nil
}

func (e *tenv) prompts(name string) []string {
	var out []string
	for _, v := range e.argvs() {
		if len(v) > 3 && v[0] == "agent" && v[1] == "prompt" && v[2] == name {
			out = append(out, v[3])
		}
	}
	return out
}

func (e *tenv) teamID() string {
	ents, _ := os.ReadDir(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "teams"))
	if len(ents) == 0 {
		e.t.Fatal("没有编组状态")
	}
	return strings.TrimSuffix(ents[0].Name(), ".json")
}

func (e *tenv) stateFile() string {
	return filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "teams", e.teamID()+".json")
}

// state 返回解析后的状态（类 jq 取值用 dig）。
func (e *tenv) state() map[string]any {
	var m map[string]any
	b, err := os.ReadFile(e.stateFile())
	if err != nil {
		e.t.Fatal(err)
	}
	if err := json.Unmarshal(b, &m); err != nil {
		e.t.Fatal(err)
	}
	return m
}

func dig(m map[string]any, path ...string) any {
	var cur any = m
	for _, p := range path {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[p]
	}
	return cur
}

func (e *tenv) str(path ...string) string {
	if s, ok := dig(e.state(), path...).(string); ok {
		return s
	}
	return fmt.Sprint(dig(e.state(), path...))
}

// stateSet 就地改状态文件，模拟旧测试里的 jq 篡改。
func (e *tenv) stateSet(f func(m map[string]any)) {
	m := e.state()
	f(m)
	b, _ := json.Marshal(m)
	os.WriteFile(e.stateFile(), b, 0o600)
}

func (e *tenv) names() string { return e.log + ".names" }
func (e *tenv) rowSet(key, pane, term, kind, sess string) {
	rows := readRows(e.names())
	kept := rows[:0]
	for _, r := range rows {
		if r.key != key {
			kept = append(kept, r)
		}
	}
	writeRows(e.names(), append(kept, nameRow{key, pane, term, kind, sess}))
}
func (e *tenv) rowDel(key string) {
	rows := readRows(e.names())
	kept := rows[:0]
	for _, r := range rows {
		if r.key != key {
			kept = append(kept, r)
		}
	}
	writeRows(e.names(), kept)
}
func (e *tenv) paneRowSet(pane, term, kind, sess string) { e.rowSet("@"+pane, pane, term, kind, sess) }

func has(t *testing.T, out, sub, msg string) {
	t.Helper()
	if !strings.Contains(out, sub) {
		t.Fatalf("%s：缺少 %q\n--- 输出 ---\n%s", msg, sub, out)
	}
}
func hasNot(t *testing.T, out, sub, msg string) {
	t.Helper()
	if strings.Contains(out, sub) {
		t.Fatalf("%s：不应包含 %q\n--- 输出 ---\n%s", msg, sub, out)
	}
}
func eq[T comparable](t *testing.T, got, want T, msg string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s：got=%v want=%v", msg, got, want)
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func commandIn(name string, args []string, extraEnv ...string) *exec.Cmd {
	c := exec.Command(name, args...)
	c.Env = append(os.Environ(), extraEnv...)
	return c
}

func regexpMust(p string) *regexp.Regexp { return regexp.MustCompile(p) }

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// getBarrierSkip：NAKAMA_FAKE_GET_BARRIER 前 N 次 agent get 不阻塞（用于把屏障落在特定那一次 get 上）。
func getBarrierSkip() int {
	n, _ := strconv.Atoi(os.Getenv("NAKAMA_FAKE_GET_BARRIER_SKIP"))
	return n
}

// paneOverride 解析 "pane=value;pane=value"，返回指定 pane 的覆盖值（值可为空）。未设置或未列出时 ok=false。
func paneOverride(env, pane string) (string, bool) {
	for _, item := range strings.Split(os.Getenv(env), ";") {
		k, v, found := strings.Cut(item, "=")
		if found && k == pane {
			return v, true
		}
		if !found && item == pane { // FAKE_PANE_QUERY_FAIL 只列 pane
			return "", true
		}
	}
	return "", false
}

// busyUnderLock：请求的尝试锁被持有时（补记检查之后、提交之前）收件人在忙，直到一次 agent wait。
func busyUnderLock(log, name string) bool {
	lock := os.Getenv("NAKAMA_FAKE_BUSY_LOCK")
	if lock == "" || name != os.Getenv("NAKAMA_FAKE_BUSY_NAME") {
		return false
	}
	_, err := os.Stat(log + ".busydone")
	return err != nil && flockHeld(lock)
}
