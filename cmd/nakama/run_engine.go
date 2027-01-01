package main

// 父进程托管引擎（自动收起打开时）：引擎单独一个进程组、占着终端前台；收起时引擎退出后父进程仍在前台，
// 丢掉缓冲的输入就地等待，pane 从不退回裸 shell。展开后的命令只留在本进程内存里，不写状态、日志与台账。

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

const (
	runEngineCommand = "run-engine"
	runUnsupported   = 87 // 不能托管且什么都没启动：shell 见到它才执行原来那一行
	engineRecordV    = 1
)

var envAssign = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// engineRun 是父进程持有的启动参数。
type engineRun struct {
	state, team, member string
	env, argv           []string
}

func parseEngineRun(args, environ []string) (engineRun, bool) {
	r := engineRun{env: environ}
	for len(args) >= 2 && args[0] != "--" {
		switch args[0] {
		case "--state":
			r.state = args[1]
		case "--team":
			r.team = args[1]
		case "--member":
			r.member = args[1]
		default:
			return r, false
		}
		args = args[2:]
	}
	if len(args) == 0 || args[0] != "--" {
		return r, false
	}
	args = args[1:]
	// 别名展开出的前置赋值在这里是普通参数。
	for len(args) > 0 && envAssign.MatchString(args[0]) {
		name, value, _ := strings.Cut(args[0], "=")
		r.setEnv(name, value)
		args = args[1:]
	}
	r.argv = args
	return r, r.state != "" && r.team != "" && r.member != "" && len(args) > 0
}

func (r *engineRun) unsetEnv(name string) {
	r.env = slices.DeleteFunc(slices.Clone(r.env), func(kv string) bool { return strings.HasPrefix(kv, name+"=") })
}

func (r *engineRun) setEnv(name, value string) {
	r.unsetEnv(name)
	r.env = append(r.env, name+"="+value)
}

func (r engineRun) getenv(name string) (value string) {
	for _, kv := range r.env {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			value = v
		}
	}
	return value
}

// hostable：展开后直接启动的须是 claude 本身。没有别名时 cc 是系统的 C 编译器。
func (r engineRun) hostable() (path string, ok bool) {
	if filepath.Base(r.argv[0]) != "claude" {
		return "", false
	}
	if strings.Contains(r.argv[0], "/") {
		path, err := exec.LookPath(r.argv[0])
		return path, err == nil
	}
	// 按引擎实际拿到的 PATH 找，别名里可能改过它。
	for _, dir := range filepath.SplitList(r.getenv("PATH")) {
		if path, err := exec.LookPath(filepath.Join(cmp.Or(dir, "."), r.argv[0])); err == nil {
			return path, true
		}
	}
	return "", false
}

// resumed 把参数里的会话换成 session。
func resumed(argv []string, session string) []string {
	out := make([]string, 0, len(argv)+2)
	for i := 0; i < len(argv); i++ {
		switch v := argv[i]; {
		case v == "--resume" || v == "-r" || v == "--session-id":
			i++
		case strings.HasPrefix(v, "--resume=") || strings.HasPrefix(v, "--session-id="):
		default:
			out = append(out, v)
		}
	}
	return append(out, "--resume", session)
}

// engineRecord 是父进程的登记；持有同名 .lock 期间有效。
type engineRecord struct {
	Version     int    `json:"version"`
	PID         int    `json:"pid"`
	Start       string `json:"start"`
	Team        string `json:"team"`
	Member      string `json:"member"`
	EnginePID   int    `json:"engine_pid"`
	EngineStart string `json:"engine_start"`
	// 父进程实际用的启动参数里，准入要比的三项；读不出留空。
	Model  string `json:"model"`
	Effort string `json:"effort"`
	Pct    string `json:"pct"` // 原生压缩比例；"0" 表示没注入
}

// procInfo 读进程的父进程号与启动时间；测试可替换。
var procInfo = func(pid int) (ppid int, start string, ok bool) {
	out, err := exec.Command("ps", "-o", "ppid=,lstart=", "-p", strconv.Itoa(pid)).Output()
	f := strings.Fields(string(out))
	if err != nil || len(f) < 2 {
		return 0, "", false
	}
	ppid, err = strconv.Atoi(f[0])
	return ppid, strings.Join(f[1:], " "), err == nil
}

func (a *app) engineFile(pane, ext string) string {
	return filepath.Join(a.st.dir, "engines", safeName(pane)+ext)
}

// hostedEngine 报告成员当前的引擎是不是由在场的父进程托管；任一项读不到都按不是。
func (a *app) hostedEngine(t *Team, key string) (rec engineRecord, ok bool) {
	pane := string(t.role(key).Pane)
	if !flockHeld(a.engineFile(pane, ".lock")) {
		return rec, false
	}
	b, err := os.ReadFile(a.engineFile(pane, ".json"))
	if err != nil || json.Unmarshal(b, &rec) != nil || rec.Version != engineRecordV || rec.Team != t.TeamID || rec.Member != key {
		return rec, false
	}
	host, ok := a.rt.(rex.Runtime)
	if !ok {
		return rec, false
	}
	if pid, ok := host.AgentPID(pane); !ok || pid != rec.EnginePID {
		return rec, false
	}
	return rec, sameProcess(rec)
}

// sameProcess：登记的引擎仍是那个父进程的子进程，两者的启动时间都没变（进程号没有被复用）。
func sameProcess(rec engineRecord) bool {
	ppid, start, ok := procInfo(rec.EnginePID)
	if !ok || ppid != rec.PID || start != rec.EngineStart {
		return false
	}
	_, start, ok = procInfo(rec.PID)
	return ok && start == rec.Start
}

// orphanBlocker：只有可能被父进程托管过的 cc 成员查会话是否还活着；自动收起从没打开时什么都不变。
func (a *app) orphanBlocker(r *Role) string {
	g, _ := parseEngine(r.Engine)
	_, err := os.Stat(a.engineFile(r.Identity.PaneID, ".lock"))
	if g.launcher != "cc" || err != nil && !a.restAutoSettings().Enabled {
		return ""
	}
	return liveBlocker(*r.Identity, false)
}

// restingExit 是父进程在引擎退出时唯一进入等待的依据：成员是 stopping 且这次退出的执行权已被取得。不看退出码。
func (a *app) restingExit(run engineRun) (op string, ok bool) {
	t, err := a.st.load(run.team)
	if err != nil {
		return "", false
	}
	rest := t.resting(run.member)
	if rest == nil || rest.Phase != restStopping {
		return "", false
	}
	_, err = os.Stat(a.restMarker(rest.OpID + ".exit"))
	return rest.OpID, err == nil
}

// hostedLine 给 cc 的启动或恢复命令套上父进程。自动收起没打开、引擎或 shell 不支持时原样返回。
// 别名只展开一次：展开后不是 claude 时父进程以 runUnsupported 返回，shell 再执行原来那一行。
func (a *app) hostedLine(teamID, key, pane, engineRaw, line string) string {
	g, ok := parseEngine(engineRaw)
	if !a.isRex() || !hostingSupported || !ok || g.launcher != "cc" || g.model == "" || g.effort == "" || !a.restAutoSettings().Enabled {
		return line
	}
	i := strings.Index(line, "cc --model ")
	if i < 0 || !a.posixShell(pane) {
		return line
	}
	state := a.st.base().dir
	if abs, err := filepath.Abs(state); err == nil {
		state = abs
	}
	exe, _ := os.Executable()
	alias := fmt.Sprintf("%s %s --state %s --team %s --member %s -- ", posixQuote(exe), runEngineCommand, posixQuote(state), posixQuote(teamID), posixQuote(key))
	hosted := line[:i] + "nk-run " + line[i:]
	return fmt.Sprintf("alias nk-run=%s; eval %s; if [ $? -eq %d ]; then %s; fi; unalias nk-run",
		posixQuote(alias), posixQuote(hosted), runUnsupported, line)
}

const pasteBegin, pasteEnd = "\x1b[200~", "\x1b[201~"

// pasteState 跨批次跟着括号粘贴走；标记拆在两批之间也认得。
type pasteState struct {
	open bool
	held []byte // 可能是半个标记
}

// feed 返回粘贴之外的字节。
func (p *pasteState) feed(in []byte) (outside []byte) {
	data := append(p.held, in...)
	p.held = nil
	for {
		mark := pasteBegin
		if p.open {
			mark = pasteEnd
		}
		before, after, found := bytes.Cut(data, []byte(mark))
		if !found {
			n := min(len(mark)-1, len(data))
			for n > 0 && !strings.HasPrefix(mark, string(data[len(data)-n:])) {
				n--
			}
			before, p.held = data[:len(data)-n], bytes.Clone(data[len(data)-n:])
		}
		if !p.open {
			outside = append(outside, before...)
		}
		if !found {
			return outside
		}
		p.open, data = !p.open, after
	}
}

// aloneEnter：等待界面只认单独一个回车。多行粘贴、带内容的行和括号粘贴都不是。
func aloneEnter(input []byte) bool { return string(input) == "\r" || string(input) == "\n" }
