package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

// 在本进程里跑一条发件编组的命令，收集它实际发出的通知。
func (g *grantEnv) notified(args ...string) (notes []string, out string) {
	g.t.Helper()
	g.as(g.a)
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: g.repoRoot, st: newStore(), notify: func(title, body string) { notes = append(notes, title+" | "+body) }}
	a.rt = herdr.Runtime{Stdout: &buf, Stderr: &buf}
	a.dispatch(args)
	a.flushNotes()
	a.unlockAll()
	return notes, buf.String()
}

// 跨仓消息停在对方对话框上时发件方不发通知：通知发出时授权可能已经撤销。
func TestGrantNoAwaitingNotice(t *testing.T) {
	g := grantSetup(t)
	g.grant(g.a, g.b)
	t.Setenv("FAKE_STATUS", "done")
	t.Setenv("FAKE_COMPOSER", claudeAsk)
	notes, out := g.notified("send", "--team", g.a, "--task", "op", "--to-team", g.b, "--title", "同步：x", "--file", g.body)
	has(t, out, "awaiting_user", "停在对话框")
	eq(t, len(notes), 0, "排队的通知")

	old := awaitingUserCap
	awaitingUserCap = 300 * time.Millisecond
	t.Cleanup(func() { awaitingUserCap = old })
	notes, out = g.notified("send", "--team", g.a, "--resend", "op/O1-000", "--wait-idle", "1m")
	has(t, out, "timeout", "走到等待用户")
	eq(t, len(notes), 0, "等待中的通知")
}

// 取授权锁、落账、复制正文之后期限已过：不提交，两端的在途行收成 NOT_SENT。
func TestGrantDeadlineAfterInbox(t *testing.T) {
	g := grantSetup(t)
	g.grant(g.a, g.b)
	owner := mustLoad(t, g.b).role("O1")
	t.Setenv("FAKE_WORKING_SUFFIX", "_design")
	g.send(g.a, g.b, "op")
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	sent := len(g.prompts(owner.Name))

	var offset time.Duration
	swap(t, &waitNow, func() time.Time { return time.Now().Add(offset) })
	old := inboxWriteHook
	t.Cleanup(func() { inboxWriteHook = old })
	inflight := false
	inboxWriteHook = func(m message) error {
		if m.Delivery == "UNKNOWN" {
			inflight, offset = true, time.Hour
		}
		return nil
	}
	_, out := g.notified("send", "--team", g.a, "--resend", "op/O1-000", "--wait-idle", "1m")
	eq(t, inflight, true, "走到收件箱在途行："+out)
	eq(t, len(g.prompts(owner.Name)), sent, "不提交")
	row := lastRow(filepath.Join(mustLoad(t, g.a).TaskDir, "op"), "op/O1-000")
	eq(t, row.Delivery+" "+row.Note, "NOT_SENT timeout", "发件台账")
	in := g.inbox(g.b)
	eq(t, in[len(in)-1].Delivery, "NOT_SENT", "收件箱")
}

// 输入门里发现用户已按回车，落账前授权被撤销：两端都不记送达。
func TestGrantRevokeBeforePaneRecord(t *testing.T) {
	g := grantSetup(t)
	assignSession(g.tenv, g.b, "O1", "sess-b-owner")
	g.grant(g.a, g.b)
	owner := mustLoad(t, g.b).role("O1")
	record := filepath.Join(g.root, ".claude", "projects", "p", owner.Identity.Session+".jsonl")
	os.MkdirAll(filepath.Dir(record), 0o755)
	os.WriteFile(record, []byte("{}\n"), 0o644)
	t.Setenv("NAKAMA_FAKE_RECORD", record)
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	ok, out := g.send(g.a, g.b, "op")
	eq(t, ok, false, out)
	p := g.prompts(owner.Name)
	t.Setenv("NAKAMA_FAKE_RECORD", "")

	oldGate, oldLock := crossGateHook, crossLockHook
	t.Cleanup(func() { crossGateHook, crossLockHook = oldGate, oldLock })
	pressed, revoked := false, false
	crossGateHook = func() {
		if !pressed {
			pressed = true
			appendRecord(record, "accepted", p[len(p)-1])
		}
	}
	crossLockHook = func() {
		if !revoked {
			revoked = true
			pane := os.Getenv("HERDR_PANE_ID")
			g.revoke(g.a, g.b)
			t.Setenv("HERDR_PANE_ID", pane)
		}
	}
	inbound := len(g.inbox(g.b))
	_, out = g.run("send", "--team", g.a, "--resend", "op/O1-000")
	eq(t, pressed && revoked, true, "走到补记临界区："+out)
	eq(t, len(g.prompts(owner.Name)), len(p), "零投递")
	for _, row := range readLedger(filepath.Join(mustLoad(t, g.a).TaskDir, "op")) {
		eq(t, row.Delivery != "SENT", true, "发件台账不记送达")
	}
	eq(t, len(g.inbox(g.b)), inbound, "收件箱不新增")
}

// pastGrace 把任务里的正文改到新任务宽限期之前。
func pastGrace(t *testing.T, sub string) {
	t.Helper()
	ents, err := os.ReadDir(sub)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * newTaskGrace)
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".md") {
			if err := os.Chtimes(filepath.Join(sub, e.Name()), old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// panelScreen 是从 g 当前所在的 pane 打开面板看到的画面。
func (g *grantEnv) panelScreen() string {
	g.t.Helper()
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: g.repoRoot, st: newStore()}
	a.rt = herdr.Runtime{Stdout: &buf, Stderr: &buf}
	p := newPanel(a)
	p.reload()
	var out []string
	for _, k := range p.sortedKeys() {
		p.rows[k].live = p.collect(k, nil)
		p.sel = panelSel{key: k}
		out = append(out, p.render(160, 40)...)
		p.rows[k].expanded = true
		out = append(out, p.render(160, 40)...)
	}
	return strings.Join(out, "\n")
}

// 台账读不出时判断不了里面有没有跨仓请求：外组观看者看不到任务名。
func TestGrantUnreadTaskHidden(t *testing.T) {
	g := grantSetup(t)
	// 从没授权过的编组没有要隐藏的内容，外组照常看到任务名。
	plain := filepath.Join(mustLoad(t, g.a).TaskDir, "plain")
	writeFile(t, filepath.Join(plain, "O1-000.md"), []byte("x"))
	pastGrace(t, plain)
	has(t, g.as(g.d).mustRun("status", "--team", g.a), "task plain", "未授权时照常")
	if err := os.RemoveAll(plain); err != nil {
		t.Fatal(err)
	}

	g.grant(g.a, g.b)
	ok, out := g.send(g.a, g.b, "secret")
	eq(t, ok, true, out)
	ledger := filepath.Join(mustLoad(t, g.a).TaskDir, "secret", ledgerName)
	if err := os.Remove(ledger); err != nil {
		t.Fatal(err)
	}
	g.revoke(g.a, g.b)
	// 宽限期内还不报读不出，任务名同样不能露给外组。
	for name, body := range map[string]bool{"缺台账": false, "空台账": true} {
		if body {
			writeFile(t, ledger, nil)
		}
		hasNot(t, g.as(g.d).mustRun("status", "--team", g.a), "secret", "宽限内 status："+name)
		hasNot(t, g.as(g.d).mustRun("status", "--repo", "--team", g.a), "secret", "宽限内 --repo："+name)
		g.as(g.d)
		hasNot(t, g.panelScreen(), "secret", "宽限内面板："+name)
		os.Remove(ledger)
	}
	pastGrace(t, filepath.Dir(ledger))
	own := g.as(g.a).mustRun("status", "--team", g.a)
	has(t, own, "task secret", "本组看得到任务名")
	other := g.as(g.d).mustRun("status", "--team", g.a)
	hasNot(t, other, "secret", "外组看不到任务名")
	has(t, other, L("有任务记录读不出来"), "仍提示读不出")

	os.WriteFile(ledger, nil, 0o600)
	has(t, g.as(g.a).mustRun("status", "--repo", "--team", g.a), "task=secret", "本组看得到任务名")
	hasNot(t, g.as(g.d).mustRun("status", "--repo", "--team", g.a), "secret", "空台账同样不露名")
	g.as(g.d)
	hasNot(t, g.panelScreen(), "secret", "过了宽限，面板同样不露名")
}

// 正文还在而台账丢了或没有有效行：收起被拦，attention 给出提示；真正的空任务照旧不拦。
func TestGrantLostLedgerBlocksRest(t *testing.T) {
	g := grantSetup(t)
	team := mustLoad(t, g.a)
	sub := filepath.Join(team.TaskDir, "lost")
	blocked := func() string {
		g.as(g.a)
		a := &app{stdout: io.Discard, stderr: io.Discard, st: newStore()}
		if err := a.restTeamBlocker(mustLoad(t, g.a)); err != nil {
			return restReason(err)
		}
		return ""
	}
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	eq(t, blocked(), "", "没有正文的空任务")
	writeFile(t, filepath.Join(sub, ledgerName), nil)
	eq(t, blocked(), "", "空台账、没有正文")
	writeFile(t, filepath.Join(sub, "O1-001.md"), []byte("x"))
	eq(t, blocked(), "ledger_unreadable", "收起门禁不等宽限期")
	_, fresh := g.as(g.a).run("attention")
	hasNot(t, fresh, "lost", "提示在宽限期内不报")
	pastGrace(t, sub)
	for name, body := range map[string][]byte{"空": nil, "坏行": []byte("x\n"), "缺失": nil} {
		writeFile(t, filepath.Join(sub, ledgerName), body)
		if name == "缺失" {
			os.Remove(filepath.Join(sub, ledgerName))
		}
		eq(t, blocked(), "ledger_unreadable", name)
		_, out := g.as(g.a).run("attention")
		has(t, out, "lost", name+"：attention 给出提示")
	}
}

// 授权目录是链接或不是目录时按做过授权处理。
func TestGrantDirIrregularHidesNames(t *testing.T) {
	g := grantSetup(t)
	team := mustLoad(t, g.a)
	a := &app{st: newStore()}
	eq(t, a.mayHoldCross(team), false, "从没授权过")
	dir := filepath.Join(a.st.sub("herdr").dir, grantsDirName)
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, make := range map[string]func() error{
		"悬空链接":  func() error { return os.Symlink(filepath.Join(t.TempDir(), "gone"), dir) },
		"指向空目录": func() error { return os.Symlink(t.TempDir(), dir) },
		"普通文件":  func() error { return os.WriteFile(dir, nil, 0o600) },
	} {
		os.Remove(dir)
		if err := make(); err != nil {
			t.Fatal(err)
		}
		eq(t, a.mayHoldCross(team), true, name)
	}
}

// 任务目录能进不能列时看不出有没有正文，按读不全处理。
func TestGrantUnlistableTaskBlocksRest(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root 不受目录权限限制")
	}
	g := grantSetup(t)
	sub := filepath.Join(mustLoad(t, g.a).TaskDir, "sealed")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(sub, "O1-001.md"), []byte("x"))
	if err := os.Chmod(sub, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(sub, 0o700) })
	g.as(g.a)
	a := &app{stdout: io.Discard, stderr: io.Discard, st: newStore()}
	team := mustLoad(t, g.a)
	eq(t, restReason(a.restTeamBlocker(team)), "ledger_unreadable", "收起被拦")
	eq(t, strings.Join(a.unreadTasks(team), ","), "sealed", "面板与 status 共用的判断")
	_, out := g.as(g.a).run("attention")
	has(t, out, "sealed", "attention 给出提示")
}

// 授权撤销后没答复的跨仓请求不再算进行中：用量上限回到台账末行，不随时间后移。
func TestGrantRevokedStopsAttribution(t *testing.T) {
	g := grantSetup(t)
	g.grant(g.a, g.b)
	ok, out := g.send(g.a, g.b, "op")
	eq(t, ok, true, out)
	team := mustLoad(t, g.a)
	sub := filepath.Join(team.TaskDir, "op")
	rows := readLedger(sub)
	end := rowTimes(rows)[len(rows)]
	app := func() *app { return &app{stdout: io.Discard, stderr: io.Discard, st: newStore(), root: g.repoRoot} }

	x := app().attribute(team, "op", rows, false, end.Add(3*time.Hour))
	eq(t, x.me.running && x.me.until.After(x.me.span.to), true, "撤销前仍在进行")
	g.revoke(g.a, g.b)
	for _, later := range []time.Duration{3 * time.Hour, 30 * time.Hour} {
		x = app().attribute(team, "op", rows, false, end.Add(later))
		eq(t, x.me.running, false, "撤销后不算进行中")
		eq(t, x.me.until, x.me.span.to, "任务用量上限")
		eq(t, x.me.limit, x.me.span.to, "成员用量上限")
		r, _, err := app().collectReport(team, sub, "op", end.Add(later))
		eq(t, err, nil, "出报告")
		eq(t, r.UsageUntil == nil, true, "usage_until 为空")
		eq(t, r.Requests.States[stateRevoked], 1, "请求状态")
	}
}

// 跨组请求已答复或授权已撤销，当前任务让给后开的任务；开着的面板也跟上。
func TestGrantCurrentTaskAfterCross(t *testing.T) {
	for name, settle := range map[string]func(g *grantEnv){
		"对方已 DONE": func(g *grantEnv) {
			g.as(g.b).mustRun("send", "--team", g.b, "--task", "tb", "--to-team", g.a, "--responds-to", "old/O1-000", "--status", "DONE", "--title", "完成：x", "--file", g.body)
		},
		"授权已撤销": func(g *grantEnv) { g.revoke(g.a, g.b) },
	} {
		t.Run(name, func(t *testing.T) {
			g := grantSetup(t)
			g.grant(g.a, g.b)
			ok, out := g.send(g.a, g.b, "old")
			eq(t, ok, true, out)
			team := mustLoad(t, g.a)
			rows := readLedger(filepath.Join(team.TaskDir, "old"))
			later, err := json.Marshal(message{Req: "new/O1-000", From: ownerKey, To: "W1", Delivery: "SENT",
				At: rowTimes(rows)[len(rows)].Add(time.Minute).Format(time.RFC3339), Fields: map[string]string{}})
			eq(t, err, nil, "台账行")
			writeFile(t, filepath.Join(team.TaskDir, "new", ledgerName), append(later, '\n'))

			g.as(g.a)
			a := &app{stdout: io.Discard, stderr: io.Discard, st: newStore(), root: g.repoRoot}
			a.rt = herdr.Runtime{Stdout: io.Discard, Stderr: io.Discard}
			p := newPanel(a)
			p.reload()
			r := p.rows[panelKey{"herdr", g.a}]
			r.sig = p.signature(r)
			eq(t, r.disk.task, "old", "还在等对方")

			settle(g)
			g.as(g.a)
			eq(t, a.currentTask(mustLoad(t, g.a)), "new", "让给后开的任务")
			p.probe()
			eq(t, r.disk.task, "new", "开着的面板跟上")
		})
	}
}

// 面板各组共用的归属扫描与逐组扫描结果相同；有编组状态读不出时照样隐藏。
func TestGrantSharedOwnerScan(t *testing.T) {
	panelTeams(t, 3)
	s := newStore()
	ids, err := s.listChecked()
	eq(t, err, nil, "列编组")
	var teams []*Team
	for i, id := range ids {
		b, err := os.ReadFile(s.file(id))
		eq(t, err, nil, id)
		writeFile(t, s.file(id), bytes.ReplaceAll(b, []byte("w0:"), fmt.Appendf(nil, "w%d:", i)))
		team, err := s.load(id)
		eq(t, err, nil, id)
		teams = append(teams, team)
	}
	mine := string(teams[0].Roles["W1"].Pane)
	check := func(want map[viewer]int) {
		t.Helper()
		got := map[viewer]int{}
		for _, pane := range []string{mine, teams[1].Anchor.PaneID, "stranger"} {
			t.Setenv("HERDR_PANE_ID", pane)
			shared := &app{st: s, scan: &ownerScan{}}
			for _, team := range teams {
				v := shared.judgeViewer(team)
				eq(t, v, (&app{st: s}).judgeViewer(team), pane+" "+team.TeamID)
				got[v]++
			}
		}
		eq(t, fmt.Sprint(got), fmt.Sprint(want), "判定分布")
	}
	// 本组成员和认不出归属的 pane 可见，别组的 pane 隐藏。
	check(map[viewer]int{{}: 5, {hide: true}: 4})
	writeFile(t, s.file("broken"), []byte("{"))
	check(map[viewer]int{{}: 1, {hide: true}: 4, {hide: true, unsure: true}: 4})
}
