// nakama：Owner/Worker/Advisor 编组的 Herdr 原生插件（up / init / status / rebind / pick / add / drop / swap / clean / send / down）。
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type app struct {
	cliRuntime string    // 非空时建议命令带上 NAKAMA_RUNTIME（编组 ID 在多个运行时重名）
	background bool      // 本进程是派生出来的后台补投
	submitBy   time.Time // 非零时到点不再提交
	// updateBlocked：本次 init 有 [TEAM_UPDATE] 被 hook 拦下，不报 READY。
	updateBlocked bool
	quietAwait    bool // 另一个进程已是本请求的等待者：等待用户时不再重复通知
	// autoFailed 记自动收起没成的成员和时间，只在常驻面板进程里有意义。
	autoFailed map[string]time.Time

	stdout, stderr io.Writer
	rt             runtime.Host // 宿主终端复用器
	root           string       // 插件根：prompts/ 所在目录
	st             store
	locks          lockSet
	stop           atomic.Bool   // 收到信号后置位
	poll           time.Duration // 轮询间隔；测试置 0
	in             *bufio.Reader // pick 的交互输入
	prices         *priceRefresh // up 后台获取单价，放锁后收尾
	// transcripts 读一个会话记录在时段内的用量；nil 为整读，usage 换成增量缓存。
	transcripts func(kind, path string, w timeRange) transcriptRead
	parsed      func(kind, path string) (*parsedTranscript, error) // 含真人对话的解析；nil 每次整读
	sessions    func(Ident) ([]string, bool)                       // 会话记录文件的查找；nil 逐次匹配
	bgSession   func(session string) (string, bool)                // claude 后台作业会话的查找；nil 为 claudeBgSession
	// 归属用的历史小结与台账读取；nil 为每次重读，usage 按文件状态复用。
	historyEntries func() ([]historyEntry, int, error)
	ownedLedger    func(path, task string) ([]message, []string, string)
	beforeUnlock   func()                                    // 测试钩子：pick 在释放锁前调用
	grantHeld      bool                                      // 本进程已持有跨仓授权锁
	gitFacts       map[string]gitFact                        // 授权临界区进锁前查好的 git 结果
	viewers        map[string]viewer                         // 本次命令对各编组判过的查看者归属
	scan           *ownerScan                                // 面板一次加载里共用的 pane 归属扫描
	pinned         map[string]string                         // 按短编号指明的编组 → 它所属的运行时
	numbers        *numberTable                              // 本次命令读过的编号表（只用于显示）
	quietRetire    bool                                      // 按短编号发送：不打授权失效写回的告警
	hiddenNoted    bool                                      // 已提示过有内容因认不出归属而未显示
	driftChecked   bool                                      // 二进制过期告警每进程最多一次
	globs          *globCache                                // 只有常驻面板的定期采集设置
	reads          *ledgerReads                              // 只有面板的一次后台显示计算设置
	spawn          func(runtime string, args []string) error // 后台派生本程序的子命令（独立会话）；nil 不派生
	notify         func(title, body string)                  // 系统通知；nil 不通知
	notes          []notification                            // 待锁释放后发送的通知
	// 定时检查专用：发通知并返回成败（nil 表示通知关闭）；让本进程自成进程组（nil 不做）。
	osNotify func(title, body string) error
	ownGroup func() func()
	// desktop 查询最前应用与 Rex 正在显示的会话；nil 时不判断用户是否在看。
	desktop func(ctx context.Context, name string, args ...string) (string, error)

	authNow func() time.Time // 测试中按授权观测进度推进时间

	// 测试钩子（nil 时无作用）：rebind 在对应检查点调用，用于注入漂移、中断与 Bridge 竞争。
	hookBeforeRename func(role string)
	hookAfterRename  func(role string)
	hookBeforeCommit func()
	// hookAfterProbe 让测试在发送锁探测与台账重读之间改台账。
	hookAfterProbe func()
	// 测试钩子：rebind --all 列出完毕、确认之前调用，用于注入列出后的变化。
	hookBatchListed func()
	// 测试钩子：split 结果（pane ID）已落盘但尚未核验时调用；返回 true 模拟在该窗口中断。
	hookAfterSplitPersist func(pane string) bool

	// 单次命令的上下文
	anchor     Anchor
	anchorGone bool // checkAnchorServer 确认锚点已关闭并放行
	piProvider string
	ccEnvFile  string
	ccEnvFiles map[string]any
	cc         *ccProbe // 本次命令查过的 cc 指向

	// Orca 调用者（Caller 读回）按进程缓存：status 逐角色比对 pane 时不重复调用 CLI。
	callerH    string
	callerDone bool

	// 报错反馈：tee 截取 stderr，ttyOut 表示有人在终端前看，hinted 保证只打印一次。
	// 本次 rebind 中由 Nakama 自己用原参数接回的 Rex 成员 → 实际注入的原生压缩比例。
	resumedPct map[string]int
	// 带排队记录的后台补投：queued 是本进程认的那一代，submitGuard 在重派的 TEAM_UPDATE 每次输入前核对。
	queued *queuedRecord
	// queuedUnread：等待中读不出自己的记录，见 queuedCheck。
	queuedUnread bool
	// readFailed：本进程有过读台账、状态或观测成员失败；不拦输入，只让收尾别删记录。
	readFailed bool
	// keepQueued：超时后最后一眼发现收件人已经可以投递，记录留给现有的补投机制。
	keepQueued  bool
	submitGuard func() string

	tee    *errTee
	ttyOut bool
	hinted bool
	args   []string
	diag   *diagRec // 写进本地日志的诊断；nil 不收集
}

// errExit：信息已在产生处输出，调用方只需转成非零退出码。
var errExit = errors.New("exit")

func (a *app) fail(format string, v ...any) error {
	a.diag.add("ERROR", format, v)
	fmt.Fprintf(a.stderr, "ERROR: "+format+"\n", v...)
	return errExit
}
func (a *app) errf(format string, v ...any) {
	a.diag.add("ERROR", format, v)
	fmt.Fprintf(a.stderr, "ERROR: "+format+"\n", v...)
}
func (a *app) warnf(format string, v ...any) {
	a.diag.add("WARN", format, v)
	fmt.Fprintf(a.stderr, "WARN: "+format+"\n", v...)
}

// 每个副作用（split/pane run/start/rename/prompt）开始前调用。
func (a *app) interrupted() bool {
	if a.stop.Load() {
		a.errf(L("被信号中断；不再开始新的副作用。"))
		return true
	}
	return false
}
func (a *app) outf(format string, v ...any) { fmt.Fprintf(a.stdout, format, v...) }

// 插件根：二进制位于 <root>/bin/ 下；否则回落 Herdr 注入的 HERDR_PLUGIN_ROOT。
func pluginRoot() string {
	if exe, err := os.Executable(); err == nil {
		if r, err := filepath.EvalSymlinks(exe); err == nil {
			root := filepath.Dir(filepath.Dir(r))
			if _, err := os.Stat(filepath.Join(root, "prompts", "en", "protocol.md")); err == nil {
				return root
			}
		}
	}
	return os.Getenv("HERDR_PLUGIN_ROOT")
}

const usageText = `nakama — 角色化多智能体编排（Owner / Worker / Advisor），运行于 Herdr、Rex 与 Orca（预览）

用法：
  nakama                        # 交互终端里打开编组面板：列出本机所有编组，回车跳到对应终端（Rex 与 Herdr）
  ` + projectUsage + `
  nakama up [--related] [--owner E] [--worker E] [--workers N] [--advisor E|none] [--advisors N] [--roles ow|oaw|…] [--preset NAME] [--handoff FILE|-] [--pane P] [--cwd C]
  nakama pick                   # 交互选择引擎与人数并建组；已有编组时为管理菜单（overlay 内运行，经 pick action 打开）
  nakama init --team <id> [--pane P] [--cwd C]
  nakama status [--team <id>] [--repo [--peers]] [--json]     # 只读查看编组；--json 输出机读对象
  nakama attention [--json]                                   # 只读：汇总所有编组里需要人处理的事项
  nakama attention --notify                                   # 检查一次，把新出现的卡住事项合成一条系统通知（只写自己的检查状态）
  nakama watch install [--yes] | uninstall | status           # 用 launchd 每 10 分钟运行上一条（仅 macOS，默认不安装）
  nakama report --team <id> --task <task_id> [--json]                         # 只读：任务小结（交接轮次、审查结论、各成员耗时与 token 用量、严格验收缺口）
  nakama report --team <id> --task <task_id> --findings [--json]              # 只读：问题清单（未通过的结果、受阻、后续交接、重复回报、被 send 拒绝的写法）
  nakama report --history [--team <id>] [--repo] [--json]                     # 只读：已清理任务的历史小结（--repo 只看当前仓库）
  nakama usage [--json]                                                       # 只读：各编组当前任务与今天合计的交接、对话、token、费用
  nakama accept --team <id> --task <task_id> [--strict]                       # 只读：按交接包索引与回报证据逐项报告有效性（最终裁决由 Owner 作出）；--strict 有缺口时退出 1
  nakama rebind --team <id> [--preflight | --discard-pending]
                       [--confirm-session <成员键 O1|W1|A1|anchor>=<session>]...
                       [--confirm-anchor <terminal>]   # 电脑/Herdr 重启后显式重绑，见 README
                       [--retire <成员键 W2|A1>]...   # 重启后无法找回的 Worker/Advisor 一并停用（pane 保留）
  nakama rebind --all [--preflight] [--yes]   # 仅 Rex：Rex 重启后逐组接回；不需要额外确认的编组才会处理
  nakama reopen <编组 id | 角色名> [--member <成员键>]... [--all] [--yes]  # 找回已关闭的角色并续接原会话；不带 --member/--all 只读列出
  nakama rest --team <id> [--member <成员键>]...   # 仅 Rex 上的 Claude：收起空闲成员，引擎退出、pane 与对话保留
  nakama wake --team <id> [--member <成员键>]...   # 在原 pane 恢复收起的成员（按回车或给它发消息也可以）
  nakama resolve --team <id> --delivered | --not-delivered                   # 人工核对后处理结果不明的投递
  nakama add --team <id> [--role worker|advisor] [--engine E]          # 中途加入 Worker 或 Advisor
  nakama drop --team <id> [--role worker|advisor] [--instance N]       # 移除 Worker 或 Advisor
  nakama swap --team <id> --role worker|advisor [--instance N] [--engine E]  # 替换角色实例（旧 pane 保留）
  nakama send --team <id> --task <task_id> --to <成员键> --title <标题> --file <正文文件> [...]  # 成员间投递消息（由各角色调用，见 send --help）
  nakama rules --team <id> [--from <成员键>] [--section <章节> | --initial | --part N]  # 只读重读本角色规则（压缩或会话恢复后）；--section 只取所列章节，--part 读分段输出的第 N 段，--initial 为 Qoder 首次初始化的完整规则
  ` + restoreRulesUsage + `
  nakama snapshot --repo <路径> --base <rev> (--paths p1,p2 | --all)        # 只读：输出代码快照指纹（JSON 一行）
  nakama evidence --id <id> --result pass|fail|blocked|not_run --check <说明> --env local|ci:<run>|browser[:x]|manual[:x]|review[:x] [--repo <路径> --base <rev> (--paths p1,p2 | --all)] [--artifact <路径>]  # 只读：生成一行合规证据 JSON，输出前按投递校验自检（可直接放入 nakama-evidence 块）
  nakama down --team <id> [--yes]                                            # 解散编组（状态归档，不关闭 pane）
  nakama clean [--team <id>] [--task <task_id>]... [--all] [--yes] [--force]  # 列出 / 清理任务目录（删除前严格验收；--force 先报缺口再删并跳过空闲检查，仍确认、加锁、查真实目录、复核台账；强制删除不代表验收通过）
  nakama bug [--show]                                                        # 汇总最近的报错生成 issue 内容，确认后打开浏览器；--show 只显示
  nakama version [--check]                                                   # 显示版本；--check 同时查询最新发布
  nakama update [--check] [--yes]                                            # 升级到最新发布

引擎写法：<launcher>/<model>[:effort]，或 config.local.json 中 default_profile.engine_map 的简写。
配置：$HERDR_PLUGIN_CONFIG_DIR/config.local.json，或 ${XDG_CONFIG_HOME:-$HOME/.config}/nakama/config.local.json
`

func (a *app) dispatch(args []string) error {
	defer a.flushNotes()
	a.viewers, a.hiddenNoted = nil, false
	cmd := ""
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	// 帮助输出与空命令不检查；其余每条命令最多告警一次，不改变退出码。
	switch cmd {
	case "", "-h", "--help", "help", "bug", compactHintCommand: // compact-hint 的输出进入模型上下文，只能有提醒本身。
	default:
		a.checkBinaryDrift()
	}
	switch cmd {
	case "project":
		return a.cmdProject(args)
	case "up":
		return a.cmdUp(args, nil)
	case "init":
		return a.cmdInit(args)
	case "status":
		return a.cmdStatus(args)
	case "attention":
		return a.cmdAttention(args)
	case "watch":
		return a.cmdWatch(args)
	case "rebind":
		return a.cmdRebind(args)
	case "reopen":
		return a.cmdReopen(args)
	case "rest":
		return a.cmdRest(args)
	case "wake":
		return a.cmdWake(args)
	case "rest-wait":
		return a.cmdRestWait(args)
	case "open-picker":
		return a.cmdOpenPicker(args)
	case "pick":
		return a.cmdPick(args)
	case "open-panel":
		return a.cmdOpenPanel(args)
	case residentCommand:
		return a.cmdResidentPanel(args)
	case "add":
		return a.cmdAdd(args)
	case "drop":
		return a.cmdDrop(args)
	case "swap":
		return a.cmdSwap(args)
	case "clean":
		return a.cmdClean(args)
	case "send":
		return a.cmdSend(args)
	case "report":
		return a.cmdReport(args)
	case "usage":
		return a.cmdUsage(args)
	case "snapshot":
		return a.cmdSnapshot(args)
	case "evidence":
		return a.cmdEvidence(args)
	case "accept":
		return a.cmdAccept(args)
	case "restore-rules":
		return a.cmdRestoreRules(args)
	case "rules":
		return a.cmdRules(args)
	case compactHintCommand:
		return a.cmdCompactHint(args)
	case "down":
		return a.cmdDown(args)
	case "resolve":
		return a.cmdResolve(args)
	case "version", "--version":
		return a.cmdVersion(args)
	case "bug":
		return a.cmdBug(args)
	case "update":
		return a.cmdUpdate(args)
	case "", "-h", "--help", "help":
		io.WriteString(a.stdout, L(usageText))
		return nil
	}
	io.WriteString(a.stderr, L(usageText))
	return a.fail(L("未知子命令：%s"), cmd)
}

// 信号只置停止标记：在途 herdr 子进程照常 Wait 并把结果落盘，下一个副作用开始前才检查标记。
// 全程唯一 os.Exit 在 main()，持锁路径一律经 run() 的 defer 释放；SIGKILL 不可处理，
// 遗留锁按「不自动接管」fail-closed。
func run(args []string) (code int) {
	// 父进程的参数里可能带密钥（别名展开的环境变量）：不进命令记录、不做问题上报。
	if len(args) > 0 && args[0] == runEngineCommand {
		return runEngine(args[1:])
	}
	start := time.Now()
	a := &app{stdout: os.Stdout, stderr: os.Stderr, root: pluginRoot(), st: newStore(), poll: time.Second, in: bufio.NewReader(os.Stdin), diag: &diagRec{}}
	_, _, a.diag.tasks = commandShape(args)
	// 最先登记、最后执行：业务锁已经放开。没走到正常返回就是 panic，记完照常抛出。
	returned := false
	defer func() { a.logCommand(args, start, code, !returned) }()
	if os.Getenv("NAKAMA_NO_AUTO_RESEND") != "1" {
		a.spawn = spawnDetached
	}
	if os.Getenv("NAKAMA_NO_NOTIFY") != "1" {
		a.notify = a.systemNotify
		a.osNotify = sendOSNotification
		a.desktop = platformDesktop()
	}
	// pick 在 overlay 里运行，没有程序读它的 stderr：错误（含 herdr 子进程的）一律写到用户看得到的 stdout（#89）。
	out := os.Stderr
	if len(args) > 0 && args[0] == "pick" {
		a.stderr, out = a.stdout, os.Stdout
	}
	a.ownGroup = ownProcessGroup
	a.tee, a.ttyOut, a.args = &errTee{w: a.stderr}, feedbackTTY(out), args
	a.stderr = a.tee
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	defer a.unlockAll()
	// 交互终端里的无参数调用打开面板；信号由面板自己处理。
	panel := len(args) == 0 && stdinIsTTY() && stdoutIsTTY()
	resident := len(args) > 0 && args[0] == residentCommand
	// pick 与 up 的输入阶段不持锁、无副作用，保持默认信号处理；执行阶段由 pick 或 cmdUp 自行接管。
	if !panel && !resident && (len(args) == 0 || (args[0] != "pick" && args[0] != "up")) {
		defer a.watchSignals()()
	}
	var err error
	if panel {
		err = a.cmdPanel()
	} else {
		err = a.dispatch(args)
	}
	returned = true
	if err != nil {
		a.issueHint()
		return 1
	}
	// 最后一个副作用恰在信号后完成：结果已落盘不回滚，但命令按被中断处理。
	if a.stop.Load() {
		a.errf(L("被信号中断：已完成的结果已落盘。"))
		return 1
	}
	return 0
}

// 信号只置停止标记；返回的函数恢复默认信号处理（幂等），并同步消费已排队的信号，
// 所以返回后读 a.stop 不会漏掉停止前到达的信号。
func (a *app) watchSignals() func() {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
	done, exited := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(exited)
		select {
		case <-sig:
			a.stop.Store(true)
		case <-done:
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			signal.Stop(sig)
			close(done)
			<-exited
			select {
			case <-sig:
				a.stop.Store(true)
			default:
			}
		})
	}
}

func main() { os.Exit(run(os.Args[1:])) }
