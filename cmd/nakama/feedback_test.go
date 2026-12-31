package main

import (
	"bufio"
	"io"
	"os"
	"strings"
	"testing"
)

const bugHint = "nakama bug"

func asTerminal(t *testing.T) {
	t.Helper()
	old := feedbackTTY
	feedbackTTY = func(*os.File) bool { return true }
	t.Cleanup(func() { feedbackTTY = old })
	for _, k := range agentEnv {
		t.Setenv(k, "")
	}
}

func TestIssueHintOnlyForPeople(t *testing.T) {
	for name, c := range map[string]struct {
		tty, fail bool
		args      []string
		env       string
		want      bool
	}{
		"终端里报错": {tty: true, fail: true, args: []string{"init"}, want: true},
		"不是终端":  {fail: true, args: []string{"init"}},
		"只有提醒":  {tty: true, args: []string{"init"}},
		"JSON":  {tty: true, fail: true, args: []string{"report", "--json"}},
		"成员会话":  {tty: true, fail: true, args: []string{"send"}, env: "CLAUDECODE"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, k := range agentEnv {
				t.Setenv(k, "")
			}
			if c.env != "" {
				t.Setenv(c.env, "1")
			}
			var buf syncBuf
			a := &app{stdout: &buf, root: t.TempDir(), tee: &errTee{w: &buf}, ttyOut: c.tty, args: c.args}
			a.stderr = a.tee
			if c.fail {
				_ = a.fail("坏了")
			} else {
				a.warnf("提醒")
			}
			a.issueHint()
			a.issueHint()
			want := 0
			if c.want {
				want = 1
			}
			eq(t, strings.Count(buf.String(), bugHint), want, "提示次数")
			hasNot(t, buf.String(), issueNewURL, "不再打印链接")
		})
	}
}

// pick 结果页：提示要在「按回车关闭」之前出现，否则 overlay 关掉后就看不到了。
func TestPickResultPageShowsIssueHintBeforeEnter(t *testing.T) {
	for _, k := range agentEnv {
		t.Setenv(k, "")
	}
	var buf syncBuf
	a := &app{stdout: &buf, root: t.TempDir(), tee: &errTee{w: &buf}, ttyOut: true, args: []string{"pick"}, in: bufio.NewReader(strings.NewReader("\n"))}
	a.stderr = a.tee
	_ = a.pickReject("失败")
	out := buf.String()
	if i, j := strings.Index(out, bugHint), strings.Index(out, "按回车关闭"); i < 0 || j < i {
		t.Fatalf("提示应在等待回车之前：\n%s", out)
	}
}

// run() 接线：真实入口在终端里报错时打印提示。
func TestRunPrintsIssueHintOnFailure(t *testing.T) {
	asTerminal(t)
	r, w, _ := os.Pipe()
	stderr := os.Stderr
	os.Stderr = w
	code := run([]string{"no-such-command"})
	os.Stderr = stderr
	w.Close()
	b, _ := io.ReadAll(r)
	eq(t, code, 1, "未知子命令非零")
	has(t, string(b), bugHint, "提示上报命令")
}
