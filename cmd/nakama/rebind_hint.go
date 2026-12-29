package main

// Rex 重启后第一次在终端里看到 pick 菜单或 status 时提示一次 rebind --all。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

const (
	rebindHintName     = "rebind-hint"
	rebindHintLockName = "rebind-hint.lock"
)

var (
	outputIsTTY      = fdIsTTY
	outputForeground = fdForeground
	// humanOutput：stdout 与 stderr 都是终端且本进程在前台。重定向、后台作业与被程序读取时都不提示。测试替换。
	humanOutput = func() bool {
		return outputIsTTY(os.Stdout.Fd()) && outputIsTTY(os.Stderr.Fd()) && outputForeground(os.Stderr.Fd())
	}
	// 提示是顺带做的，宿主不响应时放弃，不拖住主命令。测试缩短。
	rebindHintTimeout = 5 * time.Second
)

// rebindHint 只写 stderr 与自己的标记；读不到任何东西时安静返回，也不记标记。
func (a *app) rebindHint() {
	if v := os.Getenv("NAKAMA_RUNTIME"); v != "" && v != "rex" || !humanOutput() || len(a.st.sub("rex").list()) == 0 {
		return
	}
	st, rt, done, h := a.st, a.rt, a.callerDone, a.callerH
	defer func() { a.st, a.rt, a.callerDone, a.callerH = st, rt, done, h }()
	a.useRuntime("rex")
	host, ok := a.rt.(rex.Runtime)
	if !ok {
		return
	}
	host = host.WithDeadline(time.Now().Add(rebindHintTimeout))
	hostID, instance, ok := host.Instance()
	if !ok {
		return
	}
	boot, mark := hostID+" "+instance, filepath.Join(a.st.dir, rebindHintName)
	seen := func() bool {
		b, _ := os.ReadFile(mark)
		return strings.TrimSpace(string(b)) == boot
	}
	if seen() {
		return
	}
	lock, err := os.OpenFile(filepath.Join(a.st.dir, rebindHintLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil || seen() {
		return
	}
	tracked, listFailed := host.TrackListing()
	a.rt = tracked.ReadOnlySnapshot()
	teams, _, err := a.rexTeams()
	if err != nil {
		return
	}
	count := 0
	for _, t := range teams {
		if a.rexRecoveryNeeded(t) {
			count++
		}
	}
	// 超时或列举失败时数目不可信：不提示也不记标记。
	if count == 0 || host.Expired() || listFailed() {
		return
	}
	if _, err := fmt.Fprintf(a.stderr, L("提示：Rex 重启后有 %d 个编组待接回，运行 %s rebind --all 查看并接回。\n"), count, a.cliPrefix()); err != nil {
		return
	}
	_ = writeAtomic(mark, []byte(boot+"\n"))
}
