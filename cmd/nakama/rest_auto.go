package main

// 自动收起的开关。默认关闭；设置单独存一个文件，读不懂按关闭处理。

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

const (
	restAutoName  = "rest-auto.json"
	restOwner24h  = "24h"
	restOwnerKeep = "never"
)

type restAuto struct {
	Version int    `json:"version"`
	Enabled bool   `json:"enabled"`
	Owner   string `json:"owner"` // Owner 空闲多久收起：24h 或 never
	Asked   bool   `json:"asked"` // 面板已经问过要不要打开，或用户自己改过开关
}

func (a *app) restAutoPath() string { return filepath.Join(a.st.sub("rex").dir, restAutoName) }

// readRestAuto：没有文件是默认值；读不出或认不出返回错误，调用方按关闭处理。
func (a *app) readRestAuto() (restAuto, error) {
	def := restAuto{Version: 1, Owner: restOwner24h}
	b, err := os.ReadFile(a.restAutoPath())
	if errors.Is(err, fs.ErrNotExist) {
		return def, nil
	}
	if err != nil {
		return def, err
	}
	var s restAuto
	if err := json.Unmarshal(b, &s); err != nil || s.Version != 1 || s.Owner != restOwner24h && s.Owner != restOwnerKeep {
		return def, lerrf(L("自动收起的设置认不出：%s"), a.restAutoPath())
	}
	return s, nil
}

// 读不懂按关闭。
func (a *app) restAutoSettings() restAuto {
	s, err := a.readRestAuto()
	if err != nil {
		s.Enabled = false
	}
	return s
}

func (a *app) writeRestAuto(s restAuto) error {
	if err := mkdirSecure(filepath.Dir(a.restAutoPath())); err != nil {
		return err
	}
	b, _ := json.Marshal(s) // 只有字符串、整数和布尔，不会失败
	return writeAtomic(a.restAutoPath(), append(b, '\n'))
}

// restAutoNotice 是打开时与面板提示里都要写明的代价。
func restAutoNotice() string {
	return L("打开后，新启动、唤醒、重开、重绑出来的 cc/<模型>:<effort> 成员由 Nakama 父进程启动。代价：重启 Rex 后它们不会自动拉起，要运行 rebind --all 或在面板按 R 接回。其他成员只提醒；手动收起再唤醒一次后支持。\n")
}

func (a *app) answerRestAutoPrompt(enable bool) error {
	if err := a.restAutoSupported(); enable && err != nil {
		return err
	}
	release, err := a.restLocks("rest-auto", restAutoLock)
	if err != nil {
		return err
	}
	defer release()
	// 锁内重读：提示挂着的时候用户可能已经用命令做过选择。
	s, err := a.readRestAuto()
	if err != nil || s.Asked {
		return err
	}
	s.Enabled, s.Asked = enable, true
	return a.writeRestAuto(s)
}

func (a *app) restAutoSupported() error {
	if !hostingSupported || !a.isRex() {
		return lerrf("%s", L("自动收起只支持 macOS 上的 Rex：请在 Rex 的窗格里运行。"))
	}
	return nil
}

func (a *app) cmdRestAuto(args []string) error {
	usage := L("用法：nakama rest auto on|off|status [--owner 24h|never]\n")
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		a.outf("%s", usage)
		return nil
	}
	verb := args[0]
	v, help, err := a.parseArgs(args[1:], usage, []string{"--owner"}, nil)
	if help || err != nil {
		return err
	}
	owner := first(v["--owner"])
	if verb != "on" && verb != "off" && verb != "status" || owner != "" && owner != restOwner24h && owner != restOwnerKeep {
		return a.fail("%s", usage)
	}
	if verb == "on" {
		// 不带 --team，没有别处替它选运行时。
		if err := a.selectHost(); err != nil {
			return err
		}
		if err := a.restAutoSupported(); err != nil {
			return a.fail("%v", err)
		}
	}
	s, err := a.readRestAuto()
	if err != nil {
		a.warnf(L("%v；按关闭处理。"), err)
		if verb == "status" {
			return errExit
		}
	}
	if verb != "status" {
		a.st = a.st.sub("rex") // 锁要和收起时的同一把；off 可能在任何终端里运行
		s.Enabled, s.Asked = verb == "on", true
		if owner != "" {
			s.Owner = owner
		}
		// 与收起动手前的重读同一把锁：off 返回后不会再有新的退出。
		release, err := a.restLocks("rest-auto", restAutoLock)
		if err != nil {
			return a.fail("%v", err)
		}
		defer release()
		if err := a.writeRestAuto(s); err != nil {
			return a.fail("%v", err)
		}
	}
	state := L("关闭")
	if s.Enabled {
		state = L("打开")
	}
	a.outf(L("自动收起：%s（Worker、Advisor 空闲 1 小时；Owner %s）\n"), state, s.Owner)
	if verb == "on" {
		a.outf("%s", restAutoNotice())
	}
	return nil
}

const restAutoLock = "rest-auto"

// posixShell：父进程的启动行用到别名与 eval，只认 zsh、bash。
func (a *app) posixShell(pane string) bool {
	host, ok := a.rt.(rex.Runtime)
	if !ok {
		return false
	}
	// 刚拆出来的 pane 前台可能还是 login，等它换成 shell。
	for deadline := time.Now().Add(2 * time.Second); ; sleepFor(100 * time.Millisecond) {
		name, ok := host.Shell(pane)
		switch {
		case ok && (name == "zsh" || name == "bash"):
			return true
		case ok && name != "login" || time.Now().After(deadline):
			return false
		}
	}
}
