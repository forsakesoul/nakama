//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// buildNakama 编出真二进制：派生点在 run() 里，进程内的 app 走不到。须在 newEnv 改掉 HOME 之前调用。
func buildNakama(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "nakama")
	if out, err := exec.Command("go", "build", "-trimpath", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v %s", err, out)
	}
	return bin
}

// procsOf 返回命令行以 bin 开头的进程：bin 在本用例的临时目录里，只有它起的进程如此。按原文比对，不用正则。
func procsOf(bin string) (map[int]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-axww", "-o", "pid=,command=").Output()
	if err != nil {
		return nil, err
	}
	found := map[int]string{}
	for _, line := range strings.Split(string(out), "\n") {
		id, command, _ := strings.Cut(strings.TrimSpace(line), " ")
		if pid, err := strconv.Atoi(id); err == nil && strings.HasPrefix(strings.TrimSpace(command), bin+" ") {
			found[pid] = strings.TrimSpace(command)
		}
	}
	return found, nil
}

func mustProcs(t *testing.T, bin string) map[int]string {
	t.Helper()
	found, err := procsOf(bin)
	if err != nil {
		t.Fatal("查进程失败：", err)
	}
	return found
}

// killable 挑出可以结束的进程：当场查到、命令以 want 开头。查不了就一个也不动。
func killable(found map[int]string, probeErr error, want string) []int {
	if probeErr != nil {
		return nil
	}
	var pids []int
	for pid, command := range found {
		if strings.HasPrefix(command, want) {
			pids = append(pids, pid)
		}
	}
	return pids
}

func TestKillableWaiter(t *testing.T) {
	const want = "/tmp/x/nakama send --team T --resend op/O1-000 --wait-idle "
	for _, c := range []struct {
		name  string
		found map[int]string
		err   error
		pids  []int
	}{
		{"命令一致", map[int]string{7: want + "30m --from O1 --background"}, nil, []int{7}},
		{"PID 还在但命令已换", map[int]string{7: "/usr/bin/vim notes"}, nil, nil},
		{"同一二进制的别的请求", map[int]string{7: "/tmp/x/nakama send --team T --resend op/O1-001 --wait-idle 30m"}, nil, nil},
		{"探测失败", map[int]string{7: want + "30m"}, errors.New("ps"), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			eq(t, fmt.Sprint(killable(c.found, c.err, want)), fmt.Sprint(c.pids), "可结束的进程")
		})
	}
}

// reapWaiter 让等待进程按正常路径自己退出；到时还在的，只结束当场核对无误的。
func reapWaiter(t *testing.T, bin, want, status, lock string) {
	t.Helper()
	if err := os.WriteFile(status, []byte("idle"), 0o644); err != nil {
		t.Error("写状态文件失败：", err)
	}
	gone := func() (map[int]string, error) {
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			found, err := procsOf(bin)
			if err == nil && len(found) == 0 && !flockHeld(lock) || time.Now().After(deadline) {
				return found, err
			}
		}
	}
	found, err := gone()
	if pids := killable(found, err, want); len(pids) > 0 {
		for _, pid := range pids {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		found, err = gone()
	}
	if err != nil || len(found) > 0 || flockHeld(lock) {
		t.Errorf("补投进程清理失败：查进程 %v，残留 %v，锁 %s", err, found, lock)
	}
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("没有等到：" + what)
		}
	}
}

// 真实入口：收件人忙时派生后台等待者，空闲后同一请求只提交一次，进程退出、锁放开。
func TestBackgroundResendThroughRealEntry(t *testing.T) {
	bin := buildNakama(t)
	for _, disabled := range []bool{false, true} {
		name := "补投打开"
		if disabled {
			name = "补投关闭"
		}
		t.Run(name, func(t *testing.T) {
			e, id, body := ccWorkerSetup(t)
			status := filepath.Join(e.root, "status")
			os.WriteFile(status, []byte("working"), 0o644)
			t.Setenv("NAKAMA_FAKE_STATUS_FILE", status)
			t.Setenv("HERDR_PLUGIN_ROOT", e.repoRoot)
			t.Setenv("NAKAMA_NO_NOTIFY", "1")
			t.Setenv("NAKAMA_NO_AUTO_RESEND", "")
			if disabled {
				t.Setenv("NAKAMA_NO_AUTO_RESEND", "1")
			}
			// 失败时派生进程会等满 30 分钟，一定要收掉。
			const req = "op_x/O1-000"
			lock := (&app{st: newStore()}).waiterLockPath("resend-" + req)
			t.Cleanup(func() { reapWaiter(t, bin, bin+" send --team "+id+" --resend "+req+" --wait-idle ", status, lock) })
			prompts := func() int { return e.count("agent", "prompt") }
			before := prompts()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bin, "send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单：x", "--file", body, "--reply", "async")
			cmd.WaitDelay = time.Second
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), "delivery=NOT_SENT") {
				t.Fatal("忙时应未投递：", err, string(out))
			}
			if disabled {
				time.Sleep(500 * time.Millisecond)
				os.WriteFile(status, []byte("idle"), 0o644)
				time.Sleep(1500 * time.Millisecond)
				eq(t, flockHeld(lock), false, "没有等待者")
				eq(t, len(mustProcs(t, bin)), 0, "没有派生进程")
				eq(t, prompts(), before, "没有提交")
				return
			}
			has(t, string(out), "已在后台等待收件人空闲后补投", "派生说明")
			waitUntil(t, "派生进程持有等待锁", func() bool { return flockHeld(lock) })
			waiters := mustProcs(t, bin)
			eq(t, len(waiters), 1, fmt.Sprint("只有一个等待者：", waiters))
			for _, command := range waiters {
				has(t, command, "send --team "+id+" --resend "+req+" --wait-idle ", "持锁的是这个请求的补投")
			}
			eq(t, prompts(), before, "忙时不提交")
			os.WriteFile(status, []byte("idle"), 0o644)
			waitUntil(t, "派生进程退出", func() bool { return len(mustProcs(t, bin)) == 0 })
			eq(t, flockHeld(lock), false, "锁已放开")
			eq(t, prompts(), before+1, "只提交一次")
			tm, err := newStore().load(id)
			if err != nil {
				t.Fatal(err)
			}
			ledger, err := os.ReadFile(filepath.Join(tm.TaskDir, "op_x", ledgerName))
			if err != nil {
				t.Fatal(err)
			}
			var last string
			for _, line := range strings.Split(string(ledger), "\n") {
				if strings.Contains(line, req) && strings.Contains(line, `"delivery"`) {
					last = line
				}
			}
			has(t, last, `"delivery":"SENT"`, "终态："+string(ledger))
		})
	}
}
