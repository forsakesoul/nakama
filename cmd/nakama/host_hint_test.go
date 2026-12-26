package main

import (
	"strings"
	"testing"

	"github.com/forsakesoul/nakama/internal/runtime/orca"
	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// #208：打印给人的宿主命令要能直接执行，非 Herdr 编组不出现 herdr 命令。
func TestHostHintsFollowRuntime(t *testing.T) {
	const block = "block:01a2"
	eq(t, rex.Runtime{}.RecentCommand(block, 120), "capture -s block:01a2 -b block:01a2 --unwrap --trim | tail -n 120", "Rex 读屏带会话")

	role := &Role{Name: "p_w1", Pane: block, Inited: true}
	tm := &Team{TeamID: "x", Roles: map[string]*Role{"W1": role}, Pending: &Pending{Role: "W1", Delivery: "UNKNOWN"}}
	for _, c := range []struct {
		runtime string
		app     *app
		want    string
	}{
		{"rex", &app{st: store{runtime: "rex"}, rt: rex.Runtime{}}, "rex capture -s block:01a2 -b block:01a2"},
		{"orca", &app{st: store{runtime: "orca"}, rt: orca.Runtime{}}, "orca terminal read --terminal block:01a2"},
	} {
		var buf syncBuf
		a := c.app
		a.stdout, a.stderr = &buf, &buf
		has(t, a.readHint(role), c.want, c.runtime+" 给出完整命令")
		eq(t, a.readHint(nil), "", "定位不到成员时不拼命令")
		a.teamUpdateHint(tm)
		has(t, buf.String(), c.want, c.runtime+" TEAM_UPDATE 提示")
		hasNot(t, buf.String(), "herdr agent", c.runtime+" 不提示 herdr 命令")
	}

	var buf syncBuf
	herdr := &app{stdout: &buf, stderr: &buf, st: store{}}
	herdr.teamUpdateHint(tm)
	has(t, buf.String(), "先 herdr agent get/read 人工核对", "Herdr 文案不变")
}

// Rex 编组里结果不明的消息，status 给出可直接执行的读屏命令。
func TestRexUnknownResendHint(t *testing.T) {
	const block = "block:01a2"
	worker := &Role{Name: "p_w1", Pane: block, Inited: true}
	tm := &Team{TeamID: "x", Roles: map[string]*Role{"O1": {Name: "p_o1", Pane: "block:00", Inited: true}, "W1": worker}}
	worker.Identity, tm.Roles["O1"].Identity = &Ident{}, &Ident{}
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, st: store{runtime: "rex"}, rt: rex.Runtime{}}
	got := a.resendHint(tm, t.TempDir(), "op/O1-000", message{Req: "op/O1-000", From: "O1", To: "W1", Delivery: "UNKNOWN"})
	has(t, got, "读取 W1 的屏幕核对 op/O1-000", "说明要读屏")
	if !strings.HasSuffix(got, "\n  读屏命令：rex capture -s block:01a2 -b block:01a2 --unwrap --trim | tail -n 120") {
		t.Errorf("命令须单独成行收尾: %q", got)
	}
	hasNot(t, got, "herdr agent", "不提示 herdr 命令")
}
