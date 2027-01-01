package main

// 假 herdr 同样默认在测试进程里应答。下列情形仍走真实子进程：
//   - 带超时的查询（靠到点杀子进程）和 NAKAMA_FAKE_HANG；
//   - 靠多个进程互相等待或观察重叠的 barrier、overlap（同一进程 pid 相同，会改变语义）；
//   - 用例把 HERDR_BIN_PATH 指到别处；
//   - 设了 NAKAMA_TEST_HERDR_SUBPROCESS（个别用例守住端到端路径；整套设上可比对调用序列）。
// 另起的进程（真实入口 --hr-run-main 等）不装这个钩子，本来就是子进程。

import (
	"fmt"
	"io"
	"os"
	"os/exec"
)

var testExe, _ = os.Executable()

// fakeExit 是假 herdr 的非零退出。
type fakeExit int

func (e fakeExit) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e fakeExit) ExitCode() int { return int(e) }

func runFakeHerdr(args []string, stdout, stderr io.Writer) (code int) {
	defer func() {
		if v := recover(); v != nil {
			c, ok := v.(fakeExit)
			if !ok {
				panic(v)
			}
			code = int(c)
		}
	}()
	fakeHerdr(args, stdout, stderr)
	return 0
}

func inprocHerdrRun(c *exec.Cmd) error {
	if !inprocHerdrUsable(c) {
		return c.Run()
	}
	stdout, stderr := c.Stdout, c.Stderr
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if code := runFakeHerdr(c.Args[1:], stdout, stderr); code != 0 {
		return fakeExit(code)
	}
	return nil
}

func inprocHerdrUsable(c *exec.Cmd) bool {
	if c.Cancel != nil || c.Env != nil || c.Dir != "" || c.Path != testExe || os.Getenv("NAKAMA_FAKE_HERDR_LOG") == "" {
		return false
	}
	for _, k := range []string{"NAKAMA_TEST_HERDR_SUBPROCESS", "NAKAMA_FAKE_HANG", "NAKAMA_FAKE_SPLIT_BARRIER", "NAKAMA_FAKE_GET_BARRIER", "NAKAMA_FAKE_WAIT_BARRIER", "NAKAMA_FAKE_PROMPT_BARRIER", "NAKAMA_FAKE_PROMPT_OVERLAP"} {
		if os.Getenv(k) != "" {
			return false
		}
	}
	return true
}
