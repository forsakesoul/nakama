package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// hookCommand 从启动命令里取出 hook 要执行的命令：由真实 shell 解析引号，cc 换成打印 --settings 取值的函数。
func hookCommand(t *testing.T, shell, launch string) string {
	t.Helper()
	script := `cc() { while [ "$1" != --settings ]; do shift; done; printf %s "$2"; }; ` + launch
	raw, err := exec.Command(shell, "-c", script).Output()
	if err != nil {
		t.Fatalf("%s 解析启动命令失败：%v\n%s", shell, err, launch)
	}
	var s struct {
		Hooks struct {
			SessionStart []struct {
				Matcher string
				Hooks   []struct {
					Type, Command string
					Timeout       int
				}
			}
		}
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("--settings 不是合法 JSON：%v\n%s", err, raw)
	}
	if len(s.Hooks.SessionStart) != 1 || len(s.Hooks.SessionStart[0].Hooks) != 1 {
		t.Fatalf("应只有一个 hook：%s", raw)
	}
	m := s.Hooks.SessionStart[0]
	eq(t, m.Matcher, "compact|resume", "matcher")
	eq(t, m.Hooks[0].Type, "command", "类型")
	eq(t, m.Hooks[0].Timeout, 10, "超时")
	return m.Hooks[0].Command
}

func TestCompactHintHookRunsThroughShells(t *testing.T) {
	e := newEnv(t)
	e.config("ccworker")
	dir := filepath.Join(e.root, "带 空格 it's")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "nakama")
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, body, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERDR_PLUGIN_STATE_DIR", filepath.Join(dir, "state"))
	t.Setenv("NAKAMA_START_POLL_TRIES", "1") // 这里不关心 session，子进程不必按秒等它出现
	up := exec.Command(bin, "--hr-run-main", "up")
	up.Env = append(os.Environ(), "HERDR_PLUGIN_ROOT="+e.repoRoot)
	up.Dir = e.proj
	if out, err := up.CombinedOutput(); err != nil {
		t.Fatalf("up 失败：%v\n%s", err, out)
	}
	pane := e.str("roles", "W1", "pane")
	launch := e.argvOf("pane", "run", pane)[3]
	for _, shell := range []string{"sh", "zsh"} {
		if _, err := exec.LookPath(shell); err != nil {
			continue
		}
		hook := exec.Command(shell, "-c", hookCommand(t, shell, launch))
		hook.Env = append(os.Environ(), "HERDR_PANE_ID="+pane)
		out, err := hook.Output()
		if err != nil {
			t.Fatalf("%s 执行 hook 失败：%v", shell, err)
		}
		has(t, string(out), "刚刚被压缩", shell+" 打印恢复内容")
		has(t, string(out), posixQuote(filepath.Join(dir, "state"))+" ", shell+" 状态目录引号")
		has(t, string(out), " rules --team "+e.teamID(), shell+" 完整规则命令")
	}
}

// shell 未就绪时 macOS 终端单行上限是 1,024 字节，超过则整条启动命令不执行。
func TestLaunchCommandStaysUnderTerminalLineLimit(t *testing.T) {
	home := "/Users/" + strings.Repeat("u", 32)
	a := &app{st: store{dir: home + "/.local/state/herdr/plugins/forsakesoul.nakama/orca"}, cliRuntime: "orca"}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	g, ok := parseEngine("ccenv.company-gateway/claude-opus-5-6")
	eq(t, ok, true, "引擎写法")
	cmd := a.withCompactHint(g, "task_85e64aaf852d").resumeCommand("", home+"/.config/nakama/env/company-gateway.env", 50, "01a2bc6d-c890-742a-83f6-d2ab7abf80f9")
	// 测试二进制的路径换成安装位置的长度。
	cmd = strings.Replace(cmd, exe, home+"/.config/herdr/plugins/github/forsakesoul.nakama-0123456789abcdef/bin/nakama", 1)
	has(t, cmd, " --settings ", "带提醒")
	if len(cmd) >= 1024 {
		t.Fatalf("启动命令 %d 字节：%s", len(cmd), cmd)
	}
}

func TestCompactHintOnlyForClaude(t *testing.T) {
	a := &app{st: store{dir: "/s"}}
	for raw, want := range map[string]bool{"cc": true, "ccenv/m": true, "codex/m": false, "qoder/m": false, "agy/m": false, "pi/m": false} {
		g, ok := parseEngine(raw)
		eq(t, ok, true, raw)
		for _, cmd := range []string{a.withCompactHint(g, "t").paneCommand("p", "/e", 0), a.withCompactHint(g, "t").resumeCommand("p", "/e", 0, "s")} {
			eq(t, strings.Contains(cmd, compactHintCommand), want, raw+": "+cmd)
		}
	}
}

func treeDigest(t *testing.T, dir string) string {
	t.Helper()
	h := sha256.New()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s %v %d\n", p, info.Mode(), info.ModTime().UnixNano())
		if d.Type().IsRegular() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			h.Write(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

// hintFrom 在 pane 里运行 compact-hint；任何情况下都要成功退出、stderr 为空且状态目录不变。
func hintFrom(t *testing.T, e *tenv, pane string, args ...string) string {
	t.Helper()
	t.Setenv("HERDR_PANE_ID", pane)
	defer t.Setenv("HERDR_PANE_ID", "")
	state := os.Getenv("HERDR_PLUGIN_STATE_DIR")
	before := treeDigest(t, state)
	out, errb, ok := runSplit(e, append([]string{compactHintCommand}, args...)...)
	eq(t, ok, true, "退出码 0")
	eq(t, errb, "", "stderr 为空")
	eq(t, treeDigest(t, state), before, "状态目录逐字节不变")
	return out
}

var hintTimeRe = regexp.MustCompile(`\d{4}-\d\d-\d\d \d\d:\d\d:\d\d`)

// recoverySection 取冻结快照里 worker-recovery 章节的原文行，不经过被测的取文代码。
func recoverySection(t *testing.T, id string) string {
	t.Helper()
	st := newStore()
	team, err := st.load(id)
	if err != nil {
		t.Fatal(err)
	}
	files, err := st.readRules(team)
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(files["protocol"], "<!-- section:worker-recovery -->\n")
	body, _, closed := strings.Cut(rest, "<!-- /section -->")
	eq(t, ok && closed && strings.TrimSpace(body) != "", true, "快照含章节")
	var lines []string
	for _, l := range strings.Split(body, "\n") {
		if !strings.HasPrefix(l, "<!--") {
			lines = append(lines, l)
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func TestCompactHintByRole(t *testing.T) {
	for _, tc := range []struct{ lang, head, restore, all, again, dropped string }{
		{"zh", "刚刚被压缩", "不用再运行规则命令和状态命令", "一直读到最后一段", "每次压缩后都要重新运行", "才不用重复"},
		{"en", "context was just compacted", "do not need to run the rules or status command", "read on until the last part", "Run them again after every compaction", "You only skip"},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			t.Setenv("NAKAMA_LANG", tc.lang)
			e, id, _ := sendSetup(t, true)
			section := recoverySection(t, id)
			// 状态读取的真实上限在 -race 或慢机器上可能不够。
			defer func(d time.Duration) { compactHintStatusTimeout = d }(compactHintStatusTimeout)
			compactHintStatusTimeout = time.Minute
			// 文字跟随冻结规则的语言，与 hook 进程的环境无关。
			t.Setenv("NAKAMA_LANG", map[string]string{"zh": "en", "en": "zh"}[tc.lang])
			for _, key := range []string{"O1", "W1"} {
				out := hintFrom(t, e, e.str("roles", key, "pane"), "--team", id)
				has(t, out, tc.head, key+" 语言")
				eq(t, hintTimeRe.MatchString(out), true, key+" 带压缩时间")
				has(t, out, " rules --team "+id+"\n", key+" 完整规则命令")
				has(t, out, tc.all, key+" 分段提示")
				if key == "W1" {
					has(t, out, tc.restore, "直接给出恢复内容")
					has(t, out, section, "章节全文")
					has(t, out, " worker  W1 ", "本组状态")
					hasNot(t, out, " status --team "+id+"\n", "状态已读到，不再让它去跑")
					continue
				}
				has(t, out, " status --team "+id+"\n", key+" 状态命令")
				has(t, out, tc.again, key+" 每次都要重读")
				hasNot(t, out, tc.dropped, key+" 不留跳过的口子")
				hasNot(t, out, section, key+" 不给 Worker 章节")
			}
		})
	}
}

func TestCompactHintWithoutStatus(t *testing.T) {
	e, id, _ := sendSetup(t, true)
	pane, section := e.str("roles", "W1", "pane"), recoverySection(t, id)
	read, limit := compactHintStatus, compactHintStatusTimeout
	defer func() { compactHintStatus, compactHintStatusTimeout = read, limit }()
	release := make(chan struct{})
	defer close(release)
	for name, stub := range map[string]func(*app, *Team, string, string, int) string{
		"超时": func(*app, *Team, string, string, int) string { <-release; return "迟到的状态" },
		"失败": func(*app, *Team, string, string, int) string { panic("状态读取出错") },
		"超限": func(*app, *Team, string, string, int) string { return strings.Repeat("x", compactHintLimit) },
	} {
		compactHintStatus, compactHintStatusTimeout = stub, time.Minute
		if name == "超时" {
			compactHintStatusTimeout = 50 * time.Millisecond
		}
		start := time.Now()
		out := hintFrom(t, e, pane, "--team", id)
		if d := time.Since(start); d > 20*time.Second {
			t.Fatalf("%s：耗时 %v", name, d)
		}
		has(t, out, section, name+"：规则完整")
		has(t, out, "状态没有读到或太长", name+"：改为命令")
		has(t, out, " status --team "+id+"\n", name+"：状态命令")
		if len(out) > compactHintLimit {
			t.Fatalf("%s：输出 %d 字节", name, len(out))
		}
	}
}

func TestCompactHintSilentWhenUncertain(t *testing.T) {
	e, id, _ := sendSetup(t, true)
	pane := e.str("roles", "W1", "pane")
	has(t, hintFrom(t, e, pane, "--team", id), "[Nakama]", "对照：正常时有输出")
	eq(t, hintFrom(t, e, "w9:p9", "--team", id), "", "非成员 pane")
	eq(t, hintFrom(t, e, "", "--team", id), "", "没有 pane")
	eq(t, hintFrom(t, e, pane, "--team", "task_000000000000"), "", "未知编组")
	eq(t, hintFrom(t, e, pane), "", "缺参数")
	eq(t, hintFrom(t, e, pane, "--team", id, "--x"), "", "多余参数")
	// 空格会被 safeName 换成下划线、加载到同一个编组，并原样拼进命令。
	eq(t, hintFrom(t, e, pane, "--team", strings.Replace(id, "_", " ", 1)), "", "非法编组名")
	state := e.stateFile()
	body, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(state, []byte("{"), 0o600)
	eq(t, hintFrom(t, e, pane, "--team", id), "", "状态损坏")
	os.WriteFile(state, body, 0o600)
	e.mustRun("down", "--team", id, "--yes")
	eq(t, hintFrom(t, e, pane, "--team", id), "", "编组已 down")
}

// 在册成员读不出规则时给提醒，语言跟随环境；它照做会从 rules 看到报错。
func TestCompactHintWhenRulesUnreadable(t *testing.T) {
	for name, breakRules := range map[string]func(t *testing.T, e *tenv, id string){
		"快照损坏": func(t *testing.T, e *tenv, id string) {
			if err := os.WriteFile(newStore().ruleFile(id), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"旧编组没有快照且语言不一致": func(t *testing.T, e *tenv, id string) {
			if err := os.Remove(newStore().ruleFile(id)); err != nil {
				t.Fatal(err)
			}
			e.stateSet(func(m map[string]any) { delete(m, "rules_sha256") })
			t.Setenv("NAKAMA_LANG", "en")
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, id, _ := sendSetup(t, true)
			pane := e.str("roles", "W1", "pane")
			breakRules(t, e, id)
			out := hintFrom(t, e, pane, "--team", id)
			has(t, out, map[string]string{"zh": "先依次运行下面两条命令", "en": "run these two commands in order"}[lang()], "提醒")
			has(t, out, " rules --team "+id+"\n", "完整规则命令")
			has(t, out, " status --team "+id+"\n", "状态命令")
			t.Setenv("HERDR_PANE_ID", pane)
			_, errb, ok := runSplit(e, "rules", "--team", id)
			eq(t, ok, false, "rules 明确失败")
			has(t, errb, "restore-rules", "给出恢复办法")
			eq(t, hintFrom(t, e, "w9:p9", "--team", id), "", "非成员仍静默")
		})
	}
}

func TestCompactHintLongStatus(t *testing.T) {
	e, id, body := sendSetup(t, true)
	pane, section := e.str("roles", "W1", "pane"), recoverySection(t, id)
	defer func(d time.Duration) { compactHintStatusTimeout = d }(compactHintStatusTimeout)
	compactHintStatusTimeout = time.Minute
	owner := e.str("roles", "O1", "pane")
	send := func(to, title string) {
		t.Helper()
		t.Setenv("HERDR_PANE_ID", owner)
		e.run("send", "--team", id, "--from", "O1", "--task", "op_x", "--to", to, "--title", title, "--file", body, "--reply", "async")
		t.Setenv("HERDR_PANE_ID", "")
	}
	send("W1", "本人的请求")
	short := hintFrom(t, e, pane, "--team", id)
	has(t, short, "本人的请求", "状态含未结请求")
	hasNot(t, short, "任务较多", "放得下时不缩减")
	long := strings.Repeat("长", 80)
	for i := 0; i < 30; i++ {
		send("A1", "别人的请求"+long)
	}
	t.Setenv("HERDR_PANE_ID", owner)
	full := e.mustRun("status", "--team", id)
	if len(full) <= compactHintLimit {
		t.Fatalf("状态只有 %d 字节，本用例失效", len(full))
	}
	out := hintFrom(t, e, pane, "--team", id)
	has(t, out, "任务较多，下面只列与你有关的", "说明句")
	has(t, out, "本人的请求", "保留本人条目")
	hasNot(t, out, "别人的请求", "去掉别人的条目")
	hasNot(t, out, "状态没有读到", "不退回命令")
	has(t, out, section, "规则完整")
	if len(out) > compactHintLimit {
		t.Fatalf("输出 %d 字节", len(out))
	}
	for i := 0; i < 30; i++ {
		send("W1", "本人的长请求"+long)
	}
	out = hintFrom(t, e, pane, "--team", id)
	has(t, out, "状态没有读到或太长", "本人条目也放不下时退回命令")
	has(t, out, " status --team "+id+"\n", "状态命令")
	hasNot(t, out, "本人的长请求", "不截取状态")
	has(t, out, section, "规则完整")
}

func TestCompactHintOldSnapshotWithoutWorkerRecovery(t *testing.T) {
	e, id, _ := sendSetup(t, true)
	st := newStore()
	team, err := st.load(id)
	if err != nil {
		t.Fatal(err)
	}
	files, err := st.readRules(team)
	if err != nil {
		t.Fatal(err)
	}
	files["protocol"] = strings.Replace(files["protocol"], "<!-- section:worker-recovery -->", "<!-- section:other -->", 1)
	if err := st.saveRules(id, files); err != nil {
		t.Fatal(err)
	}
	e.stateSet(func(m map[string]any) {
		m["protocol_version"], m["rules_sha256"] = files.protocolSHA(), files.digest()
	})
	out := hintFrom(t, e, e.str("roles", "W1", "pane"), "--team", id)
	has(t, out, "先依次运行下面两条命令", "退回提醒")
	has(t, out, " rules --team "+id+"\n", "退回完整规则")
	has(t, out, " status --team "+id+"\n", "状态命令")
	has(t, out, "一直读到最后一段", "分段提示")
	hasNot(t, out, "不用再运行", "没有章节就不能说不用运行")
	hasNot(t, out, "worker-recovery", "没有该章节")
}
