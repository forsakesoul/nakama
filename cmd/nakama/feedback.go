package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
)

const issueNewURL = "https://github.com/forsakesoul/nakama/issues/new"

// 只有人在终端前看到报错时才提示上报；agent 的 shell 工具不是终端，不往它的上下文里添内容。
var feedbackTTY = func(f *os.File) bool { return fdIsTTY(f.Fd()) }

// agentEnv 是成员会话里才有的变量：有的引擎给命令分配伪终端，只看终端认不出来。
var agentEnv = []string{"CLAUDECODE", "CODEX_THREAD_ID", "CODEX_SANDBOX"}

// errTee 原样转发写往 stderr 的内容，并记下写没写过 ERROR 行。
type errTee struct {
	w   io.Writer
	mu  sync.Mutex
	err bool
}

func (t *errTee) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("ERROR: ")) {
		t.mu.Lock()
		t.err = true
		t.mu.Unlock()
	}
	return t.w.Write(p)
}

func (t *errTee) failed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.err
}

// issueHint 在报错后提示一次上报命令；pick 结果页在等待回车前调用，其他命令在退出前调用。
func (a *app) issueHint() {
	if a.tee == nil || a.hinted || !a.ttyOut || !a.tee.failed() || slices.Contains(a.args, "--json") || len(a.args) > 0 && a.args[0] == "bug" {
		return
	}
	if slices.ContainsFunc(agentEnv, func(k string) bool { return os.Getenv(k) != "" }) {
		return
	}
	a.hinted = true
	fmt.Fprintln(a.tee.w, L("可运行 nakama bug 上报（先显示内容，确认后才打开浏览器）。"))
}
