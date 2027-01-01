// Package runtime 定义协议层对宿主终端复用器的全部依赖：方法按协议需要的操作命名，不暴露宿主 CLI 参数。
// 实现必须无状态，不写任何文件。
package runtime

import (
	"io"
	"time"
)

type Host interface {
	// Agent：单次 agent get；失败或无 agent 对象返回 false。
	Agent(target string) (Agent, bool)
	// Occupancy：pane 占用 idle/occupied/unknown，code 为原始分类。
	Occupancy(pane string) (state, code string)
	// NameOwner：任务名归属 free/taken/unknown；taken 时返回占用 pane。
	NameOwner(name string) (pane, state string)
	// Pane / CurrentPane：ok 仅表示命令成功，字段是否齐全由调用方判定。
	Pane(id string) (Pane, bool)
	// PaneGone：宿主明确报告 pane 不存在才为 true；其他失败（含无法判断）一律 false。
	PaneGone(id string) bool
	CurrentPane() (Pane, bool)
	// Screen：当前可见屏幕；ansi 保留样式。ok=false 表示读不到。
	Screen(pane string, ansi bool) (string, bool)
	Split(base, dir, cwd string) (Pane, bool)
	Run(pane, command string) bool
	Rename(pane, name string) bool
	// Label：pane 的显示标签，Nakama 不读它；宿主没有标签概念时视为成功。
	Label(pane, label string) bool
	StartOnce(name, kind, pane string, extra []string) StartOutcome
	Submit(name, text string, o SubmitOpts) SubmitOutcome
	// Wait：等待 agent 状态变化（until 非空时等到其一）或超时；ok=false 为超时或命令失败。
	Wait(name string, timeout time.Duration, until ...string) bool
	Refresh()
	// Recent：把最近输出写入 stdout；RecentCommand 给出用户可手工运行的等价参数。
	Recent(name string, lines int, stdout, stderr io.Writer)
	RecentCommand(name string, lines int) string
}

// Agent 是宿主对一个 agent 的观测；Session 为空表示宿主尚未上报。
type Agent struct {
	Name, PaneID, TerminalID string
	Kind, Session, Status    string
	// OwnerPID 是生效状态记录的上报进程；宿主不给时为 0。
	OwnerPID int
}

// Pane 是宿主对一个 pane 的观测；ScrollOffset 为 nil 表示宿主未给出滚动位置。
type Pane struct {
	PaneID, CWD, WorkspaceID, TabID, TerminalID string
	ScrollOffset                                *int
}

type StartOutcome int

const (
	StartStarted StartOutcome = iota // 已启动，或名字已保留但卡在授权对话框
	StartBusy                        // 目标 shell 暂不可用，可有界重试
	StartFailed
)

type SubmitKind int

const (
	SubmitSent     SubmitKind = iota
	SubmitBlocked             // 在对话框前被拒，确证未发出任何输入
	SubmitTimeout             // 已提交，--wait 内未取得完成
	SubmitStalled             // 已提交，对端停滞
	SubmitFailed              // 其余错误：是否已送达不明
	SubmitRejected            // 收件人的记录表明输入被拒且没有保留
)

// SubmitOutcome.Code 是宿主给出的原始分类，只进入给人看的说明。
type SubmitOutcome struct {
	Kind SubmitKind
	Code string
}

type SubmitOpts struct {
	Wait        time.Duration // >0：同步等待完成的上限
	Passthrough bool          // 宿主标准输出直通用户终端
	// Background 非空：收件人停在提示符、后台还有命令，宿主仍报 working。只有 Rex 认。
	Background *Background
	// BeforeEnter 在正文粘贴完、按回车之前调用，供调用方读一次输入框。只有 Rex 认。
	BeforeEnter func()
}

// Background：宿主状态证明不了本轮开始时，由调用方提供准入复核与送达证据。
type Background struct {
	PID      int             // 准入时的引擎进程；粘贴前须仍是它
	Admit    func() bool     // 粘贴前复核该进程的同一会话仍停在提示符
	Evidence func() Evidence // 提交后的唯一送达依据
	Done     func() bool     // 同步等待：本条的这一轮结束
}

type Evidence int

const (
	EvidencePending Evidence = iota
	EvidenceAccepted
	EvidenceRejected
	EvidenceLost // 基准失效，不会再有结论
)
