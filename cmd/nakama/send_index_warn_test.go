package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

const indexWarn = "没有 nakama-acceptance 索引块"

// sendSplit 分开收 stdout 与 stderr。
func (e *tenv) sendSplit(args ...string) (stdout, stderr string, ok bool) {
	var out, errb syncBuf
	a := &app{stdout: &out, stderr: &errb, root: e.repoRoot, st: newStore()}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	defer a.unlockAll()
	err := a.dispatch(args)
	return out.String(), errb.String(), err == nil
}

func (x *fixEnv) sendSplit(from, to, text string, args ...string) (req, stderr string, ok bool) {
	x.t.Helper()
	if err := os.WriteFile(x.file, []byte(text), 0o644); err != nil {
		x.t.Fatal(err)
	}
	out, stderr, ok := x.e.sendSplit(append([]string{"send", "--team", x.id, "--from", from, "--task", x.task, "--to", to, "--title", "x", "--file", x.file}, args...)...)
	if m := fixSent.FindStringSubmatch(out); m != nil {
		req = m[1]
	}
	hasNot(x.t, out, indexWarn, "提醒不进 stdout")
	return req, stderr, ok
}

func warnLines(stderr string) int { return strings.Count(stderr, indexWarn) }

func noRejections(t *testing.T) {
	t.Helper()
	if _, err := os.Stat((&app{st: newStore()}).rejectionsFile()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("不应有拒绝记录：%v", err)
	}
}

func TestSendWarnsMissingIndex(t *testing.T) {
	x := newFixEnv(t, 1)
	exec := []string{"--reply", "async", "--set", "handoff=h1"}
	warned := func(name, text string) string {
		t.Helper()
		req, stderr, ok := x.sendSplit("O1", "W1", text, exec...)
		eq(t, ok && req != "", true, name+"：照常投递")
		eq(t, warnLines(stderr), 1, name+"：提醒一行")
		has(t, stderr, "执行交接 "+req+" ", name+"：带请求号")
		has(t, stderr, "--set backfills="+req+" ", name+"：补录写法")
		eq(t, strings.Count(strings.TrimSpace(stderr), "\n"), 0, name+"：stderr 只有一行")
		row := lastRow(filepath.Join(mustLoad(t, x.id).TaskDir, x.task), req)
		eq(t, row != nil && row.Delivery == "SENT", true, name+"：台账 SENT")
		return req
	}
	warned("首次无块交接", "正文\n")
	silent := func(name, from, to, text string, args ...string) string {
		t.Helper()
		req, stderr, ok := x.sendSplit(from, to, text, args...)
		eq(t, ok && req != "", true, name+"："+stderr)
		eq(t, warnLines(stderr), 0, name)
		return req
	}
	h := silent("带索引块", "O1", "W1", blockOf(x.item("g1", "local", "")), "--reply", "async", "--set", "handoff=h2")
	x.version[h] = "h2"
	warned("已有带块交接之后的无块交接", "正文\n")

	silent("预读", "O1", "W2", "正文\n", "--reply", "async")
	silent("审查请求", "O1", "A1", "正文\n", "--reply", "async", "--set", "reviews="+h)
	silent("声明", "O1", "W1", declOf(changeLine(h, "g1", h)))
	stop := silent("回报", "W1", "O1", "正文\n", "--responds-to", h, "--status", "BLOCKED", "--set", "handoff=h2")
	silent("恢复控制", "O1", "W1", "正文\n", "--reply", "async", "--set", "handoff=h2", "--set", "execution_request="+h, "--set", "resumes="+stop)
	silent("带 execution_request 的控制", "O1", "W1", "正文\n", "--reply", "async", "--set", "handoff=h2", "--set", "execution_request="+h)
	noRejections(t)

	// 照提醒的做法补录后，该请求的缺口消失。
	missing := warned("待补录", "正文\n")
	blockless := func() bool {
		return slices.ContainsFunc(x.gaps(), func(g acceptGap) bool { return g.Code == "handoff_without_block" && g.Req == missing })
	}
	eq(t, blockless(), true, "补录前有这条缺口")
	_, stderr, ok := x.sendSplit("O1", "W1", blockOf(x.item("g1", "local", "")), "--reply", "async", "--set", "handoff=h3", "--set", "backfills="+missing)
	eq(t, ok && warnLines(stderr) == 0, true, "补录交接："+stderr)
	eq(t, blockless(), false, "补录后缺口消失")
}

func TestSendMissingIndexBadBodyKeepsOwnError(t *testing.T) {
	x := newFixEnv(t, 0)
	for _, c := range []struct{ name, text, set, want string }{
		{"空块", "```nakama-acceptance\n```\n", "", "索引块没有任何有效项"},
		{"错误行", blockOf("{bad"), "", "nakama-acceptance"},
		{"无块带 backfills", "正文\n", "backfills=k/O1-000", "backfills 不成立"},
	} {
		args := []string{"--reply", "async", "--set", "handoff=h1"}
		if c.set != "" {
			args = append(args, "--set", c.set)
		}
		req, stderr, ok := x.sendSplit("O1", "W1", c.text, args...)
		eq(t, ok || req != "", false, c.name+"：拒绝")
		has(t, stderr, c.want, c.name)
		eq(t, warnLines(stderr), 0, c.name+"：只报原错误")
	}
}

func TestSendWarnsMissingIndexOnlyOnceAcrossResend(t *testing.T) {
	e, id, body := sendSetup(t, false)
	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	out, stderr, ok := e.sendSplit("send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单：x", "--file", body, "--reply", "async", "--set", "handoff=h1")
	eq(t, ok, false, "忙碌时不投递")
	has(t, out, "delivery=NOT_SENT", "未送达")
	eq(t, warnLines(stderr), 1, "未送达也提醒一次")
	has(t, stderr, "送达后若不补录", "写明送达前提")
	has(t, stderr, "请等它送达", "先送达再补录")

	repo, base := snapRepo(t)
	indexed := filepath.Join(e.root, "indexed.md")
	os.WriteFile(indexed, []byte(blockOf(fmt.Sprintf(`{"id":"g1","required":true,"via":"local","scope":{"repo":%q,"base":%q,"paths":"*"}}`, repo, base))), 0o644)
	backfill := []string{"send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单：补录", "--file", indexed,
		"--reply", "async", "--set", "handoff=h2", "--set", "backfills=op_x/O1-000"}
	_, stderr, ok = e.sendSplit(backfill...)
	eq(t, ok, false, "未送达时不能补录")
	has(t, stderr, "backfills 不成立", "拒绝原因")
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	out, stderr, ok = e.sendSplit("send", "--team", id, "--from", "O1", "--resend", "op_x/O1-000")
	eq(t, ok, true, stderr)
	has(t, out, "delivery=SENT", "补投")
	eq(t, warnLines(out+stderr), 0, "补投不再提醒")
	out, stderr, ok = e.sendSplit(backfill...)
	eq(t, ok, true, "送达后同样的补录成功："+stderr)
	has(t, out, "delivery=SENT", "补录交接")
}
