package main

// 假 rex 默认在测试进程里应答：同一套逻辑，省掉每次调用起进程。下列情形仍走真实子进程：
//   - 设了 NAKAMA_FAKE_REX_SLEEP（靠到点杀子进程超时，进程内杀不掉）；
//   - 用例把 NAKAMA_REX_BIN 指到别处或改了脚本内容（模拟宿主坏掉、挂住或带外行为）；
//   - 用例调了 e.rexSubprocess()（守住“真的起了进程”这条端到端路径）；
//   - 设了 NAKAMA_TEST_REX_SUBPROCESS（整套退回子进程，用来比对调用序列）。
// 另起的进程（真实入口 --hr-run-main、假 shell）自己用默认的 rex.New()，本来就是子进程。

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// 子进程之间本来各自读写状态文件；进程内并发采集时串行，避免读到写了一半的切片。
var fakeRexMu sync.Mutex

const spinCalls = 600

// inprocRex 属于一个用例；用例结束后残留的 goroutine 仍可能持有它，所以创建后不再改写字段。
type inprocRex struct {
	root, path, body string
	warm             sync.Once
	calls            atomic.Int64
}

func useInprocRex(e *tenv, path, body string) {
	e.rex = &inprocRex{root: e.root, path: path, body: body}
	useRex(e.t, e.rex)
}

var curRex atomic.Pointer[inprocRex]

func useRex(t *testing.T, r *inprocRex) {
	old := curRex.Swap(r)
	t.Cleanup(func() { curRex.Store(old) })
}

func inprocNewRex() rex.Runtime {
	r := curRex.Load()
	switch {
	case r == nil:
		return rex.New()
	case !r.usable():
		r.warmScript()
		return rex.New()
	}
	return rex.Runtime{Exec: r.call, PasteDelay: time.Nanosecond}
}

func (r *inprocRex) intact() bool {
	now, err := os.ReadFile(r.path)
	return err == nil && string(now) == r.body
}

func (r *inprocRex) usable() bool {
	return os.Getenv("NAKAMA_TEST_REX_SUBPROCESS") == "" && os.Getenv("NAKAMA_FAKE_REX_SLEEP") == "" &&
		os.Getenv("NAKAMA_REX_BIN") == r.path && r.intact()
}

// 走子进程前先空跑一次脚本：macOS 上新脚本首次 exec 要上百毫秒，靠短超时杀进程的用例会在假 rex 还没记下调用时就把它杀掉。
func (r *inprocRex) warmScript() {
	if os.Getenv("NAKAMA_REX_BIN") != r.path || !r.intact() {
		return
	}
	r.warm.Do(func() {
		c := exec.Command(r.path)
		c.Env = append(os.Environ(), "NAKAMA_FAKE_REX_WARM=1")
		_ = c.Run()
	})
}

// call 应答一次调用：能在进程内就在进程内，否则起 NAKAMA_REX_BIN。
func (r *inprocRex) call(stdin []byte, args ...string) ([]byte, int) {
	if r.usable() {
		// 常规用例只调用几百次。超过这个数基本是按截止时间空转的等待循环，像真实子进程那样耗一点时间。
		if r.calls.Add(1) > spinCalls {
			time.Sleep(3 * time.Millisecond)
		}
		fakeRexMu.Lock()
		defer fakeRexMu.Unlock()
		var out bytes.Buffer
		code := fakeRexRun(r.root, args, bytes.NewReader(stdin), &out)
		return out.Bytes(), code
	}
	r.warmScript()
	c := exec.Command(os.Getenv("NAKAMA_REX_BIN"), args...)
	if stdin != nil {
		c.Stdin = bytes.NewReader(stdin)
	}
	out, err := c.Output()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return out, 0
	case errors.As(err, &ee):
		return out, ee.ExitCode()
	}
	return nil, -1
}

// rexSubprocess 让本用例的 rex 调用全部走真实子进程；在 fakeRexFixture 之后调用。
func (e *tenv) rexSubprocess() {
	useRex(e.t, nil)
}
