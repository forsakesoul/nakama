package main

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestConfirm(t *testing.T) {
	for _, c := range []struct {
		in        string
		yes, fail bool
	}{
		{"y\n", true, false}, {"YES\n", true, false},
		{"n\n", false, false}, {"No\n", false, false}, {"\n", false, false},
		{"x\ny\n", true, false}, {"x\n", false, true}, {"y", false, true},
	} {
		var out syncBuf
		a := &app{stdout: &out, in: bufio.NewReader(strings.NewReader(c.in))}
		yes, err := a.confirm("? ")
		if yes != c.yes || (err != nil) != c.fail {
			t.Errorf("%q: yes=%v err=%v", c.in, yes, err)
		}
	}
}

func TestPickAskInstanceReprompts(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	e.mustRun("add", "--team", id, "--role", "worker", "--engine", "cc")
	e.mustRun("init", "--team", id)
	e.anchorEnv(t)
	withTTY(t, true)
	ok, out := e.pick("r\n\nW9\nw2\ny\n\n")
	if !ok {
		t.Fatalf("应重问后完成移除：\n%s", out)
	}
	eq(t, strings.Count(out, "无效输入，请选择实例"), 2, "空回车与未知实例都重问")
	eq(t, e.str("roles", "W2"), "<nil>", "移除的是 W2")
	if e.str("roles", "W1") == "<nil>" {
		t.Fatal("W1 应保留")
	}
}

func TestPickConfirmReprompts(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	peer := filepath.Join(e.root, "peer")
	if out, err := exec.Command("git", "init", "-q", peer).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	e.mustRun("project", "init", e.proj, peer)
	e.anchorEnv(t)
	withTTY(t, true)
	ok, out := e.pick("x\ny\n\n\n\n\nx\ny\n\n")
	if !ok {
		t.Fatalf("重问后应建组成功：\n%s", out)
	}
	eq(t, strings.Count(out, "请输入 y 或 n"), 2, "两处各重问一次")
	has(t, out[strings.Index(out, "本次建组使用的仓库"):], realPath(peer), "重问后 y 加载关联仓库")
	e.teamID()
}

// 提示期间的 Ctrl-C 要立即取消，且不得执行、不得遗留锁。stdin 保持打开。
func TestPromptSignalCancels(t *testing.T) {
	for _, c := range []struct{ name, prompt, send string }{
		{"down", "确认？[y/N]", ""},
		{"clean", "输入要清理的编号", ""},
		{"pick", "输入要清理的编号", "c\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.config("normal")
			e.mustRun("up")
			id := e.teamID()
			e.mustRun("init", "--team", id)
			task := filepath.Join(e.str("task_dir"), "op_1")
			os.MkdirAll(task, 0o700)
			e.anchorEnv(t)
			args := []string{"--hr-run-main", c.name}
			if c.name != "pick" {
				args = append(args, "--team", id)
			}
			sigintAtPrompt(t, e, args, c.send, c.prompt, nil)
			for _, p := range []string{e.stateFile(), task} {
				if _, err := os.Stat(p); err != nil {
					t.Fatalf("不得执行解散或删除：%v", err)
				}
			}
			locks, _ := filepath.Glob(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "locks", "*.lock"))
			eq(t, len(locks), 0, "无遗留锁")
		})
	}
}

// 以子进程跑真实入口，等到提示后发 SIGINT，要求限时非零退出。stdin 保持打开。
func sigintAtPrompt(t *testing.T, e *tenv, args []string, send, prompt string, atPrompt func()) {
	t.Helper()
	exe, _ := os.Executable()
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), "HERDR_PLUGIN_ROOT="+e.repoRoot, "NAKAMA_TEST_TTY=1")
	in, _ := cmd.StdinPipe()
	defer in.Close()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	io.WriteString(in, send)
	seen, done := make(chan struct{}), make(chan error, 1)
	go func() {
		var all strings.Builder
		buf, found := make([]byte, 4096), false
		for {
			n, err := stdout.Read(buf)
			all.Write(buf[:n])
			if !found && strings.Contains(all.String(), prompt) {
				found = true
				close(seen)
			}
			if err != nil {
				break
			}
		}
		done <- cmd.Wait()
	}()
	select {
	case <-seen:
	case <-time.After(10 * time.Second):
		t.Fatal("未见提示")
	}
	if atPrompt != nil {
		atPrompt()
	}
	cmd.Process.Signal(syscall.SIGINT)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("应非零退出")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("提示期间收到信号应立即退出")
	}
}

// #173：遗留编组解散失败后停在结果页，此时锁必须已释放，Ctrl-C 也不得遗留锁。
func TestPickLeftoverDownFailureReleasesLocks(t *testing.T) {
	e, id, _ := leftoverScene(t, vShell)
	os.MkdirAll(newStore().archiveDir(), 0o700)
	os.WriteFile(filepath.Join(newStore().archiveDir(), safeName(id)+".json"), []byte("{}"), 0o600)
	noLocks := func() {
		locks, _ := filepath.Glob(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "locks", "*.lock"))
		eq(t, len(locks), 0, "无遗留锁")
	}
	sigintAtPrompt(t, e, []string{"--hr-run-main", "pick"}, "y\n", "按回车关闭", noLocks)
	noLocks()
}
