package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// 压缩后恢复（只覆盖 cc、ccenv）：启动参数带一个 SessionStart/compact hook，hook 调用只读的 compact-hint。
// Worker 的恢复章节与状态由它直接输出：实测只给提醒时，第二次压缩后角色常凭摘要认为已经读过。
// 逻辑放在子命令里而不是启动参数里：shell 未就绪时 macOS 终端单行上限 1,024 字节，超长的启动命令整条不执行。
const compactHintCommand = "compact-hint"

// withCompactHint 让 cc、ccenv 的启动与恢复命令带上压缩后提醒；其他引擎原样返回。
func (a *app) withCompactHint(g engine, teamID string) engine {
	if g.launcher != "cc" && g.launcher != "ccenv" {
		return g
	}
	type hook struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Timeout int    `json:"timeout"`
	}
	type matcher struct {
		Matcher string `json:"matcher"`
		Hooks   []hook `json:"hooks"`
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false) // 路径里的 <>& 保持原样，命令更短。
	cmd := a.cliPrefix() + " " + compactHintCommand + " --team " + teamID
	_ = enc.Encode(map[string]map[string][]matcher{
		"hooks": {"SessionStart": {{"compact|resume", []hook{{"command", cmd, 10}}}}},
	})
	g.settings = " --settings " + posixQuote(strings.TrimSuffix(b.String(), "\n"))
	return g
}

// 这组文字跟随编组冻结的规则语言，不跟随 hook 进程的环境，所以走 Lin()。
type compactHintText struct {
	// remind 用于规则太长、只能让角色自己重读的情形；all 是规则分段时的补充句。
	remind, all string
	// restore 之后直接跟规则章节与状态；fallback 在状态读不到或放不下时顶替状态正文。
	restore, fallback, more string
	// mine 标在缩减过的状态前面。
	mine string
}

// compactHintTexts 按给定语言取这组文字。
func compactHintTexts(l string) compactHintText {
	return compactHintText{
		remind: Lin(l, `[Nakama] 上下文在 %s 刚刚被压缩，规则原文已经不在上下文里。在写文件、发消息或答复用户之前，先依次运行下面两条命令：
1. %s
2. %s
%s每次压缩后都要重新运行；摘要里写着“已读过”“已运行过”，指的是更早的一次，不算数。
`),
		all:      Lin(l, "规则分段输出时，一直读到最后一段。\n"),
		restore:  Lin(l, "[Nakama] 上下文在 %s 刚刚被压缩。下面是恢复规则和编组当前状态，已由程序读取，不用再运行规则命令和状态命令；摘要与下文不一致时以下文为准。\n"),
		fallback: Lin(l, "状态没有读到或太长，继续之前先运行：%s\n"),
		more:     Lin(l, "缺少其他规则原文时运行（分段时一直读到最后一段）：%s\n"),
		mine:     Lin(l, "任务较多，下面只列与你有关的。\n"),
	}
}

const (
	// Claude Code 把超过 10,000 字符的 hook 输出转存成文件（2.1.354 实测）；按字节取更低的上限。
	compactHintLimit = 8000
)

// hook 总超时 10 秒，状态读取只给其中一半，超时仍要输出规则。
var (
	compactHintStatusTimeout = 5 * time.Second
	compactHintStatus        = (*app).statusText
)

// statusText 是本组的 status 输出（与命令行同一套收集与渲染）。超过 budget 字节时，在收集结果里只留与本成员
// 有关的条目再渲染一次，前面加 note。不探测 long-task：那要执行外部脚本，且只用于 Owner 与 Advisor 行。
func (a *app) statusText(t *Team, key, note string, budget int) string {
	var out bytes.Buffer
	b := &app{stdout: &out, stderr: io.Discard, root: a.root, st: a.st, rt: a.rt, cliRuntime: a.cliRuntime, callerH: a.callerH, callerDone: a.callerDone}
	switch rt := b.rt.(type) {
	case herdr.Runtime:
		b.rt = herdr.Runtime{Stdout: io.Discard, Stderr: io.Discard}
	case rex.Runtime:
		b.rt = rt.ReadOnlySnapshot()
	}
	v := b.collectTeam(t, statusOpts{})
	b.renderTeam(v)
	if out.Len() <= budget {
		return out.String()
	}
	onlyMember(v, key)
	out.Reset()
	out.WriteString(note)
	b.renderTeam(v)
	return out.String()
}

// onlyMember 从视图里去掉发件人和收件人都不是 key 的未结条目。
func onlyMember(v *teamView, key string) {
	for i := range v.Tasks {
		v.Tasks[i].Items = slices.DeleteFunc(v.Tasks[i].Items, func(it reportItem) bool { return it.From != key && it.To != key })
	}
	if in := v.Inbox; in != nil {
		other := func(it inboxItem) bool { return it.From != key && it.To != key }
		in.Open, in.Unreconciled = slices.DeleteFunc(in.Open, other), slices.DeleteFunc(in.Unreconciled, other)
	}
}

// boundedStatus 在上限内取状态；超时或出错返回空串。
func (a *app) boundedStatus(t *Team, key, note string, budget int) string {
	done, read := make(chan string, 1), compactHintStatus
	go func() {
		defer func() {
			if recover() != nil {
				done <- ""
			}
		}()
		done <- read(a, t, key, note, budget)
	}()
	select {
	case s := <-done:
		return s
	case <-time.After(compactHintStatusTimeout):
		return ""
	}
}

// hookSource 取 SessionStart hook 从 stdin 给出的 source；读不到按压缩处理（原行为）。
func (a *app) hookSource() string {
	if a.in == nil || stdinIsTTY() {
		return ""
	}
	var v struct {
		Source string `json:"source"`
	}
	_ = json.NewDecoder(io.LimitReader(a.in, 1<<20)).Decode(&v)
	return v.Source
}

// restFacts 输出离开多久、期间的新提交与规则命令；跟随编组冻结的规则语言。
func (a *app) restFacts(out io.Writer, t *Team, rest *Rest) {
	frozen := lang()
	if files, err := a.rulesFor(t, "owner"); err == nil {
		frozen = protocolLang(files["protocol"])
	}
	commits := Lin(frozen, "未知")
	if rest.Head != "" && exec.Command("git", "-C", t.CWD, "merge-base", "--is-ancestor", rest.Head, "HEAD").Run() == nil {
		if n, err := exec.Command("git", "-C", t.CWD, "rev-list", "--count", rest.Head+"..HEAD").Output(); err == nil {
			commits = strings.TrimSpace(string(n))
		}
	}
	fmt.Fprintf(out, Lin(frozen, "[Nakama] 本成员收起后刚刚恢复。离开时长：%s；自收起以来当前分支新增提交数：%s；规则命令：%s\n"),
		ageText(restAge(rest)), commits, a.cliPrefix()+" rules --team "+t.TeamID)
}

// protocolLang 按冻结的协议文本判断语言。
func protocolLang(protocol string) string {
	if strings.ContainsFunc(protocol, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
		return "zh"
	}
	return "en"
}

// cmdCompactHint 由 Claude Code 的 hook 调用：只读，任何不确定的情况都不输出并以 0 退出。
func (a *app) cmdCompactHint(args []string) error {
	out := a.stdout
	a.stdout, a.stderr = io.Discard, io.Discard
	if len(args) != 2 || args[0] != "--team" {
		return nil
	}
	id := args[1]
	if id == "" || safeName(id) != id || a.bindTeam(id) != nil {
		return nil
	}
	t, err := a.st.load(id)
	if err != nil {
		return nil
	}
	pane, key := a.callerPane(), ""
	for _, k := range t.members() {
		if pane != "" && string(t.role(k).Pane) == pane {
			key = k
		}
	}
	if key == "" {
		return nil
	}
	kind := kindOf(key)
	// 恢复会话时只告诉收起后回来的 Owner 几条事实；普通的 resume 与其他角色不输出。
	if a.hookSource() == "resume" {
		if rest := t.resting(key); rest != nil && kind == "owner" {
			a.restFacts(out, t, rest)
		}
		return nil
	}
	now := time.Now().Format("2006-01-02 15:04:05")
	rules, status := a.cliPrefix()+" rules --team "+id, a.cliPrefix()+" status --team "+id
	files, err := a.rulesFor(t, kind)
	if err != nil {
		// 在册成员读不出规则时仍要提醒：它运行 rules 会看到明确报错。冻结语言无从得知，跟随环境。
		text := compactHintTexts(lang())
		fmt.Fprintf(out, text.remind, now, rules, status, text.all)
		return nil
	}
	frozen := protocolLang(files["protocol"])
	text := compactHintTexts(frozen)
	if kind == "worker" && slices.Contains(protocolSections(files["protocol"]), "worker-recovery") {
		head := fmt.Sprintf(text.restore, now) + "\n" + sectionText(files["protocol"], kind, "worker-recovery") + "\n\n"
		tail := fmt.Sprintf(text.more, rules)
		budget := compactHintLimit - len(head) - len("\n") - len(tail)
		body := a.boundedStatus(t, key, text.mine, budget)
		// 放不下时舍状态、不截断规则。
		if body == "" || len(body) > budget {
			body = fmt.Sprintf(text.fallback, status)
		}
		fmt.Fprint(out, head, body, "\n", tail)
		return nil
	}
	fmt.Fprintf(out, text.remind, now, rules, status, text.all)
	return nil
}
