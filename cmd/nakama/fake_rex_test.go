package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

// 假 rex：NAKAMA_REX_BIN 指向一个脚本，脚本带 NAKAMA_FAKE_REX_MODE 重新执行测试二进制（同假 herdr / 假 orca）。
// 状态存在 <root>/rex.json（每次调用读改写），argv 逐行追加到 <root>/rex.log。只模拟 internal/runtime/rex 实际使用的子命令。
// 引擎 cc 的会话由 $CLAUDE_CONFIG_DIR/sessions/<pid>.json 提供（session.go）。

type fakeRexProg struct {
	App       string `json:"app"`
	State     string `json:"state"`
	UpdatedAt string `json:"updated_at"`
	OwnerPID  int    `json:"owner_pid"`
}

type fakeRexBlock struct {
	ID    string       `json:"id"`
	Label string       `json:"label"`
	CWD   string       `json:"cwd"`
	Pid   int          `json:"pid"`
	Fg    string       `json:"fg"`
	Prog  *fakeRexProg `json:"prog,omitempty"`
	Input string       `json:"input"`
	Typed string       `json:"typed"`
}

type fakeRexState struct {
	Caller string          `json:"caller"`
	Blocks []*fakeRexBlock `json:"blocks"`
	Next   int             `json:"next"`
	Stamp  int             `json:"stamp"`
}

const fakeRexSession = "S1"

func fakeRex(args []string) {
	root := os.Getenv("NAKAMA_FAKE_REX_ROOT")
	if f, err := os.OpenFile(filepath.Join(root, "rex.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		fmt.Fprintln(f, strings.Join(args, " "))
		f.Close()
	}
	// NAKAMA_FAKE_REX_SLEEP=<参数片段>=<时长>：匹配的调用先睡眠，模拟无响应。
	if sub, d, ok := strings.Cut(os.Getenv("NAKAMA_FAKE_REX_SLEEP"), "="); ok && strings.Contains(strings.Join(args, " "), sub) {
		wait, _ := time.ParseDuration(d)
		time.Sleep(wait)
	}
	// NAKAMA_FAKE_REX_LIST_FAIL=session|blocks|partial：列举失败；partial 多出一个列不出的 session。
	if v, joined := os.Getenv("NAKAMA_FAKE_REX_LIST_FAIL"), strings.Join(args, " "); v == "session" && strings.Contains(joined, "session.list") && !strings.Contains(joined, "session.list_blocks") || v == "blocks" && strings.Contains(joined, "session.list_blocks") || v == "partial" && strings.Contains(joined, "-s S2 session.list_blocks") {
		os.Exit(1)
	}
	stFile := filepath.Join(root, "rex.json")
	var st fakeRexState
	if b, err := os.ReadFile(stFile); err == nil {
		json.Unmarshal(b, &st)
	}
	// 只读调用不写盘：否则会用读到的旧状态盖掉别的进程（假 shell 启动引擎）刚写入的内容。
	loaded, _ := json.Marshal(st)
	defer func() {
		if now, _ := json.Marshal(st); !bytes.Equal(now, loaded) {
			saveFakeRex(stFile, st)
		}
	}()
	fail := func(code int) { os.Exit(code) }
	out := func(v any) {
		b, _ := json.Marshal(v)
		os.Stdout.Write(append(b, '\n'))
	}
	find := func(id string) *fakeRexBlock {
		for _, b := range st.Blocks {
			if b.ID == id {
				return b
			}
		}
		return nil
	}
	if len(args) > 0 && args[0] == "--autostart=false" {
		args = args[1:]
	}
	// 所有调用都经 -s S -b B 寻址的 block 子命令，统一先取出 block。
	block := func(id string) *fakeRexBlock {
		b := find(id)
		if b == nil {
			fail(3) // exitNotFound
		}
		return b
	}
	switch {
	case len(args) == 1 && args[0] == "version":
		fmt.Println("rex 1.0.1\ncommit 0123abc\nbuilt go1.99.0")
	case len(args) >= 2 && args[0] == "skill" && args[1] == "status":
		// NAKAMA_FAKE_REX_SKILL 是原样输出；不设模拟读不到。
		v := os.Getenv("NAKAMA_FAKE_REX_SKILL")
		if v == "" {
			fail(1)
		}
		fmt.Fprintln(os.Stdout, v)
	case len(args) >= 1 && args[0] == "whoami":
		// host_id / instance_id 标识这一次 Rex 运行；NAKAMA_FAKE_REX_INSTANCE 模拟 server 换实例，"-" 模拟读不到。
		who := map[string]string{"block_id": st.Caller}
		if v := os.Getenv("NAKAMA_FAKE_REX_INSTANCE"); v != "-" {
			if v == "" {
				v = "I1"
			}
			who["host_id"], who["instance_id"] = "H1", v
		}
		out(who)
	case len(args) >= 2 && args[0] == "api" && args[1] == "call" && len(args) >= 3 && args[2] == "session.list":
		sessions := []map[string]string{{"session_id": fakeRexSession}}
		if os.Getenv("NAKAMA_FAKE_REX_LIST_FAIL") == "partial" {
			sessions = append(sessions, map[string]string{"session_id": "S2"})
		}
		out(map[string]any{"sessions": sessions})
	case len(args) >= 5 && args[0] == "api" && args[2] == "-s" && args[4] == "session.list_blocks":
		var rows []map[string]string
		for _, b := range st.Blocks {
			rows = append(rows, map[string]string{"block_id": b.ID, "label": b.Label, "window_id": "W1"})
		}
		out(map[string]any{"blocks": rows})
	case len(args) >= 5 && args[0] == "api" && args[2] == "-s" && args[4] == "block.event":
		var ev struct {
			Block string `json:"block_id"`
			Event struct {
				Type    string `json:"type"`
				Payload struct {
					Text string `json:"text"`
				} `json:"payload"`
			} `json:"event"`
		}
		in, _ := io.ReadAll(os.Stdin)
		if json.Unmarshal(in, &ev) != nil || ev.Event.Type != "paste" {
			fail(1)
		}
		block(ev.Block).Input = ev.Event.Payload.Text
		if f, err := os.OpenFile(filepath.Join(root, "rex.log"), os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			fmt.Fprintf(f, "paste-block %s\n", ev.Block)
			f.Close()
		}
		out(map[string]string{})
	case len(args) >= 7 && args[0] == "block" && args[1] == "call" && args[2] == "-s" && args[4] == "-b":
		b := block(args[5])
		switch args[6] {
		case "process":
			fg := map[string]any{"pid": b.Pid + 1, "name": b.Fg, "cwd": b.CWD}
			out(map[string]any{"child": map[string]any{"pid": b.Pid, "name": "login", "cwd": b.CWD}, "foreground": fg})
		case "pwd":
			out(map[string]string{"pwd": "file://" + b.CWD})
		case "size":
			out(map[string]int{"rows": 24})
		case "program_status":
			recs := []any{}
			if b.Prog != nil {
				recs = append(recs, map[string]any{"app": b.Prog.App, "state": b.Prog.State, "updated_at": b.Prog.UpdatedAt, "owner": map[string]int{"pid": b.Prog.OwnerPID}})
			}
			out(map[string]any{"records": recs})
			// NAKAMA_FAKE_REX_EXIT_AFTER_STATUS=<block>：该 block 的 agent 在这次读取之后退出，回到空闲 shell。
			if os.Getenv("NAKAMA_FAKE_REX_EXIT_AFTER_STATUS") == b.ID {
				b.Prog, b.Fg = nil, "-zsh"
			}
		case "program_resume_records":
			// NAKAMA_FAKE_REX_TRUSTED=<block>：有受信任的恢复记录；NAKAMA_FAKE_REX_RECORDS_FAIL=<block>：读不出。
			if os.Getenv("NAKAMA_FAKE_REX_RECORDS_FAIL") == b.ID {
				fail(1)
			}
			recs := []any{}
			if os.Getenv("NAKAMA_FAKE_REX_TRUSTED") == b.ID {
				recs = append(recs, map[string]any{"chosen": true, "trusted": true, "rule": "nakama-codex"})
			}
			out(map[string]any{"records": recs})
		default:
			fail(2)
		}
	case len(args) >= 6 && args[0] == "block" && args[1] == "rename":
		if os.Getenv("NAKAMA_FAKE_REX_RENAME_FAIL") != "" {
			fail(1)
		}
		block(args[4]).Label = args[5]
	case len(args) >= 6 && args[0] == "send" && args[1] == "-s" && args[3] == "-b":
		// 只把命令键入 shell；回车才真正执行（见 send-key）。
		block(args[4]).Typed = args[5]
	case len(args) >= 6 && args[0] == "send-key" && args[1] == "-s" && args[3] == "-b":
		b := block(args[4])
		// NAKAMA_FAKE_REX_ENTER_FAIL=1|<block>：回车失败且无效果；NAKAMA_FAKE_REX_ENTER_LOST：回车已生效但返回失败（确认丢失）。
		if v := os.Getenv("NAKAMA_FAKE_REX_ENTER_FAIL"); v == "1" || v == b.ID {
			fail(1)
		}
		if b.Typed == "/exit" && b.Prog != nil {
			// NAKAMA_FAKE_REX_EXIT_IGNORE=<block>：/exit 没有生效（停在对话框）。
			if os.Getenv("NAKAMA_FAKE_REX_EXIT_IGNORE") != b.ID {
				os.Remove(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "sessions", fmt.Sprintf("%d.json", b.Prog.OwnerPID)))
				b.Prog, b.Fg = nil, "-zsh"
			}
			b.Typed = ""
		} else if strings.Contains(b.Typed, " rest-wait ") {
			startFakeShell(root, b)
			b.Typed = ""
		} else if b.Typed != "" {
			fakeRexLaunch(b, b.Typed)
			b.Typed = ""
			// NAKAMA_FAKE_REX_OCCUPY_ON_LAUNCH=<block>：启动后该 block 被前台程序占用（非 shell，无 agent 上报）。
			if other := os.Getenv("NAKAMA_FAKE_REX_OCCUPY_ON_LAUNCH"); other != "" {
				for _, blk := range st.Blocks {
					if blk.ID == other {
						blk.Fg = "vim"
					}
				}
			}
			if os.Getenv("NAKAMA_FAKE_REX_ENTER_LOST") != "" {
				saveFakeRex(stFile, st)
				fail(1)
			}
		} else if b.Input != "" && b.Prog != nil {
			// 回车提交已粘贴的输入：程序开始处理并在同一次调用中完成，updated_at 前进。
			st.Stamp++
			b.Prog.State, b.Prog.UpdatedAt = "done", fmt.Sprintf("u%d", st.Stamp)
			b.Input = ""
		}
	case len(args) >= 5 && args[0] == "capture" && args[1] == "-s" && args[3] == "-b":
		// 空输入框：分隔线、提示行、分隔线，符合 claude 的空 composer 判定。
		block(args[4])
		// NAKAMA_FAKE_REX_SCREEN=<block>：该 block 的屏幕是 NAKAMA_FAKE_REX_SCREEN_TEXT。
		if os.Getenv("NAKAMA_FAKE_REX_SCREEN") == args[4] {
			fmt.Fprint(os.Stdout, os.Getenv("NAKAMA_FAKE_REX_SCREEN_TEXT"))
			break
		}
		if os.Getenv("NAKAMA_FAKE_REX_DIALOG") == args[4] {
			fmt.Fprint(os.Stdout, "Resume from summary?\nenter confirm · esc cancel\n")
			break
		}
		fmt.Fprint(os.Stdout, "────────────────────\n❯ \n────────────────────\n")
	case len(args) >= 5 && args[0] == "split" && args[1] == "-s" && args[3] == "-b":
		parent := block(args[4])
		st.Next++
		nb := &fakeRexBlock{ID: fmt.Sprintf("B%d", st.Next+1), CWD: parent.CWD, Pid: fakeRexPidBase + 100*(st.Next+1), Fg: "-zsh"}
		for i, a := range args {
			if a == "-c" && i+1 < len(args) {
				nb.CWD = args[i+1]
			}
		}
		st.Blocks = append(st.Blocks, nb)
		out(map[string]any{"block_ids": []string{nb.ID}})
	default:
		fail(2)
	}
}

func saveFakeRex(path string, st fakeRexState) {
	b, _ := json.Marshal(st)
	// 成员并发采集会同时起多个假 rex：纯读取不写文件，写入经临时文件改名，读者看不到半个状态。
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, b) {
		return
	}
	tmp := fmt.Sprintf("%s.%d", path, os.Getpid())
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, path)
	}
}

// 假进程号要大于任何系统能分配的值（Linux pid_max 上限 4194304），否则撞上真实进程时会话永远判不出结束。
const fakeRexPidBase = 5_000_000

// fakeRexLaunch 模拟 shell 里运行 cc：前台变成 claude，程序上报 idle，会话文件按 pid 反查；--resume 给出的会话即其会话。
func fakeRexLaunch(b *fakeRexBlock, cmd string) {
	if b.Prog != nil || !hasWord(cmd, "cc") {
		return
	}
	sess := "sess-" + b.ID
	fields := strings.Fields(cmd)
	for i, f := range fields {
		if f == "--resume" && i+1 < len(fields) {
			sess = strings.Trim(fields[i+1], "'")
		}
	}
	if over := os.Getenv("NAKAMA_FAKE_REX_RESUME_SESSION"); over != "" {
		sess = over
	}
	pid := b.Pid + 2 // 每个 block 一个进程，会话文件按 pid 反查
	b.Fg = "claude"
	b.Prog = &fakeRexProg{App: "claude-code", State: "idle", UpdatedAt: "u0", OwnerPID: pid}
	dir := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "sessions")
	os.MkdirAll(dir, 0o755)
	body, _ := json.Marshal(map[string]any{"pid": pid, "sessionId": sess, "startedAt": 1})
	os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", pid)), body, 0o644)
}

// startFakeShell 模拟 shell 执行 `rest-wait ... && { 恢复命令; }`：脱离进程里运行真实的 rest-wait，退出 0 后才启动引擎。
// NAKAMA_FAKE_REX_NO_WAITER=<block>：这一行没有跑起来。
func startFakeShell(root string, b *fakeRexBlock) {
	if os.Getenv("NAKAMA_FAKE_REX_NO_WAITER") == b.ID {
		return
	}
	b.Fg = "nakama"
	exe, _ := os.Executable()
	c := exec.Command(exe)
	c.Env = append(os.Environ(), "NAKAMA_FAKE_REX_MODE=", "NAKAMA_FAKE_SHELL_BLOCK="+b.ID, "NAKAMA_FAKE_SHELL_LINE="+b.Typed)
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if c.Start() == nil {
		if f, err := os.OpenFile(filepath.Join(root, "shell-pids"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			fmt.Fprintln(f, c.Process.Pid)
			f.Close()
		}
	}
}

// stopFakeShells 让脱离的假 shell 退出并等它们走完：否则它们还在往用例的临时目录里写。
func stopFakeShells(root string) {
	os.WriteFile(filepath.Join(root, "stop-shells"), nil, 0o644)
	b, _ := os.ReadFile(filepath.Join(root, "shell-pids"))
	deadline := time.Now().Add(10 * time.Second)
	for _, f := range strings.Fields(string(b)) {
		pid, err := strconv.Atoi(f)
		for err == nil && syscall.Kill(pid, 0) == nil && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// fakeShell 是上面那个进程。<root>/enter-<block> 出现即视为用户按了回车，<root>/ctrlc-<block> 出现即中断等待。
// rest-wait 派生的 wake 只记到 <root>/spawned，由用例自己运行。
func fakeShell(block, line string) {
	root := os.Getenv("NAKAMA_FAKE_REX_ROOT")
	restWaitPoll = 10 * time.Millisecond
	wait, resume, _ := strings.Cut(line, " && { ")
	resume = strings.TrimSuffix(resume, "; }")
	fields := strings.Fields(wait)
	for len(fields) > 0 && fields[0] != "rest-wait" {
		fields = fields[1:]
	}
	in, enter := io.Pipe()
	logf, _ := os.OpenFile(filepath.Join(root, "shell-"+block+".log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	a := &app{stdout: logf, stderr: logf, st: newStore(), in: bufio.NewReader(in)}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	a.spawn = func(args []string) error {
		return os.WriteFile(filepath.Join(root, "spawned"), []byte(strings.Join(args, " ")), 0o644)
	}
	interrupt := filepath.Join(root, "ctrlc-"+block)
	go func() {
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(5 * time.Millisecond) {
			if os.Remove(filepath.Join(root, "enter-"+block)) == nil {
				enter.Write([]byte("\n"))
			}
			_, stop := os.Stat(filepath.Join(root, "stop-shells"))
			if _, err := os.Stat(interrupt); err == nil || stop == nil || time.Now().After(deadline) {
				a.stop.Store(true)
				return
			}
		}
	}()
	err := a.dispatch(fields)
	stFile := filepath.Join(root, "rex.json")
	var st fakeRexState
	body, _ := os.ReadFile(stFile)
	if json.Unmarshal(body, &st) != nil {
		return
	}
	for _, b := range st.Blocks {
		if b.ID == block {
			b.Fg = "-zsh"
			if err == nil {
				if f, ferr := os.OpenFile(filepath.Join(root, "rex.log"), os.O_APPEND|os.O_WRONLY, 0o644); ferr == nil {
					fmt.Fprintf(f, "shell-resume %s %s\n", block, resume)
					f.Close()
				}
				fakeRexLaunch(b, resume)
			}
		}
	}
	saveFakeRex(stFile, st)
	// rest-wait 在 dispatch 返回时已经释放锁。等 shell 写回后再确认中断，避免旧快照覆盖模拟重启后的 PID。
	os.Remove(interrupt)
}

// hasWord 判断命令行里是否有独立的词（cc 启动命令的 env 前缀之后仍可识别）。
func hasWord(cmd, w string) bool {
	for _, f := range strings.Fields(cmd) {
		if f == w {
			return true
		}
	}
	return false
}

// fakeRexFixture 安装假 rex 并以 B0 为锚点（调用者 REX_BLOCK），运行时选 rex。
func (e *tenv) fakeRexFixture() {
	e.t.Helper()
	e.t.Cleanup(func() { stopFakeShells(e.root) })
	exe, _ := os.Executable()
	script := filepath.Join(e.root, "rex")
	body := "#!/bin/sh\nNAKAMA_FAKE_REX_MODE=1 NAKAMA_FAKE_REX_ROOT=" + e.root + " exec " + exe + " \"$@\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		e.t.Fatal(err)
	}
	st := fakeRexState{Caller: "B0", Blocks: []*fakeRexBlock{{ID: "B0", CWD: e.proj, Pid: fakeRexPidBase + 100, Fg: "-zsh"}}}
	b, _ := json.Marshal(st)
	os.WriteFile(filepath.Join(e.root, "rex.json"), b, 0o644)
	os.WriteFile(filepath.Join(e.root, "rex.log"), nil, 0o644)
	e.t.Setenv("NAKAMA_REX_BIN", script)
	e.t.Setenv("NAKAMA_RUNTIME", "rex")
	e.t.Setenv("REX_BLOCK", "B0")
	e.t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(e.root, "claude"))
}

// rexCalls 返回假 rex 收到的全部调用（每行一条）。
func (e *tenv) rexCalls() []string {
	b, _ := os.ReadFile(filepath.Join(e.root, "rex.log"))
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

// rexCaller 让假 rex 报告调用者位于 block（whoami 读回），即在该成员 pane 里运行 nakama。
func (e *tenv) rexCaller(block string) {
	e.t.Helper()
	path := filepath.Join(e.root, "rex.json")
	var st fakeRexState
	b, _ := os.ReadFile(path)
	json.Unmarshal(b, &st)
	st.Caller = block
	b, _ = json.Marshal(st)
	os.WriteFile(path, b, 0o644)
	e.t.Setenv("REX_BLOCK", block)
}
