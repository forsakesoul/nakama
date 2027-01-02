package main

// 重启后一次接回：面板入口、接不回的原因、补投中的消息。

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// 两种宽度下的提示页折行位置不同；SCREEN-MARK 用来确认屏幕内容不被输出。
const (
	heldWide   = "  SCREEN-MARK\n  This conversation is open in another app\n\n  Close it there, then retry.\n  r retry   esc exit\n"
	heldNarrow = "SCREEN-MARK\nThis conversa\ntion is open i\nn another ap\np\nPress r to ret\nry\n"
)

func TestRexResumeCodexHeld(t *testing.T) {
	for _, c := range []struct {
		name, screen string
		held         bool
	}{
		{"宽屏", heldWide, true},
		{"窄屏折行", heldNarrow, true},
		{"别的失败页", "SCREEN-MARK\nstream disconnected, retry later\n", false},
		{"只有一半", "SCREEN-MARK\nThis conversation is open in another app\n", false},
		{"读不到内容", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, id := rexUpInit(t)
			w1 := rexPane(e, id, "W1")
			e.rexTeamEdit(id, func(m map[string]any) {
				r := roleMap(m, "W1")
				r["engine"] = "codex/gpt-6-luna:low"
				r["identity"].(map[string]any)["kind"] = "codex"
			})
			e.rexRebooted()
			t.Setenv("NAKAMA_START_WAIT_SECONDS", "1")
			t.Setenv("NAKAMA_FAKE_REX_SCREEN", w1)
			t.Setenv("NAKAMA_FAKE_REX_SCREEN_TEXT", c.screen)
			const want, plain = "对话正被另一个应用打开", "未观测到冻结会话"
			check := func(label, out string) {
				t.Helper()
				if c.held {
					has(t, out, want, label)
					has(t, out, "按 r，再重绑这一组", label)
				} else {
					hasNot(t, out, want, label)
				}
				hasNot(t, out, "SCREEN-MARK", label+"：屏幕内容不输出")
			}
			out := e.mustFail("rebind", "--team", id)
			check("首次等待失败", out)
			if !c.held {
				has(t, out, plain, "保持原提示")
			}
			// codex 的恢复命令是 resume 子命令，rexResumeRuns 数不到。
			eq(t, e.rexCount("-b "+w1+" codex resume "), 1, "恢复命令运行一次")
			sends := rexSendCount(e)
			out = e.mustFail("rebind", "--team", id)
			check("再次对账失败", out)
			check("带未决恢复的预检", e.mustRun("rebind", "--team", id, "--preflight"))
			_, out = e.rexAll("", nil, "--preflight")
			check("一次接回清单", out)
			eq(t, rexSendCount(e), sends, "不重发、不代按键")
			eq(t, e.rexTeamMap(t, id)["pending"].(map[string]any)["step"], "rex_resume", "保留未决记录")
		})
	}
}

func TestRexRebindCWDAndWindow(t *testing.T) {
	// 只有锚点换了目录且被别的程序占着：成员都在原样，仍要列出来并说明两边目录与做法。
	e, id := rexUpInit(t)
	anchorCWD := e.rexTeamMap(t, id)["anchor"].(map[string]any)["cwd"].(string)
	other := t.TempDir()
	setBlock(e, "B0", func(b *fakeRexBlock) { b.Pid, b.CWD, b.Fg = b.Pid+1000, other, "vim" })
	before, state := rexSendCount(e), rexTeamBytes(t, id)
	ok, out := e.rexAll("", nil, "--yes")
	eq(t, ok, true, out)
	for _, want := range []string{"不批量处理", "当前目录是 " + realPath(other), "记录的是 " + anchorCWD, "cd " + posixQuote(anchorCWD), "rebind --team " + id} {
		has(t, out, want, "清单里说明")
	}
	eq(t, rexSendCount(e), before, "零输入")
	eq(t, string(rexTeamBytes(t, id)), string(state), "记录不变")

	// 空着的 shell 锚点不再因目录挡住批量接回（#302）。
	setBlock(e, "B0", func(b *fakeRexBlock) { b.Fg = "-zsh" })
	_, out = e.rexAll("", nil, "--preflight")
	has(t, out, "== 可批量接回：1 组 ==", "进入可接回清单")
	hasNot(t, out, "不批量处理", "可以批量接回")
	hasNot(t, out, "当前目录是", "不再提目录")

	// 成员 pane 目录不同：写两边目录，不让人去 cd。
	w1 := rexPane(e, id, "W1")
	setBlock(e, "B0", func(b *fakeRexBlock) { b.CWD = anchorCWD })
	setBlock(e, w1, func(b *fakeRexBlock) { b.CWD = other })
	out = e.mustFail("rebind", "--team", id, "--preflight")
	has(t, out, "pane "+w1+" 的当前目录是 "+realPath(other), "成员目录")
	has(t, out, "记录的是 "+anchorCWD, "成员目录")
	hasNot(t, out, "运行 cd ", "只对锚点给 cd")

	// 换了窗口是另一句话。
	setBlock(e, w1, func(b *fakeRexBlock) { b.CWD = anchorCWD })
	e.rexTeamEdit(id, func(m map[string]any) { m["anchor"].(map[string]any)["workspace_id"] = "w9" })
	out = e.mustFail("rebind", "--team", id, "--preflight")
	has(t, out, "workspace/tab 与编组记录不一致", "窗口变化")
	hasNot(t, out, "当前目录是", "窗口变化")
}

func TestRexRebindAllReportsEachGroup(t *testing.T) {
	e, first := rexUpInit(t)
	second := rexSecondTeam(t, e, first)
	e.rexCaller("B0")
	e.rexRebooted()
	// 第一组（按列出顺序）里一个成员的回车失败：结果未知；另一组照常接回。
	ids := []string{first, second}
	if second < first {
		ids = []string{second, first}
	}
	bad := rexPane(e, ids[0], "W1")
	t.Setenv("NAKAMA_FAKE_REX_ENTER_FAIL", bad)
	ok, out := e.rexAll("", nil, "--yes")
	eq(t, ok, false, out)
	for _, want := range []string{"第 1/2 组：接回编组 " + ids[0], "第 2/2 组：接回编组 " + ids[1], "已恢复：" + ids[1], "未确认：" + ids[0],
		"编组 " + ids[0] + "：未确认\n  原因：无法在 block " + bad, "下一步：到对应 block 核对后运行"} {
		has(t, out, want, "逐组结果")
	}
	eq(t, rexResumeRuns(e, bad), 1, "未知结果不重发")
}

func TestPanelRebindAll(t *testing.T) {
	setup := func(t *testing.T) (*tenv, *panel, *syncBuf, []string) {
		t.Helper()
		e, _, p, out := panelRexEnv(t)
		first := p.sel.key.id
		t.Setenv("NAKAMA_RUNTIME", "rex")
		second := rexSecondTeam(t, e, first)
		t.Setenv("NAKAMA_RUNTIME", "")
		e.rexRebooted()
		p.reload()
		p.load()
		withTTY(t, false) // 面板自己持有终端，不看标准输入
		return e, p, out, []string{first, second}
	}
	t.Run("确认一次全部接回", func(t *testing.T) {
		e, p, out, ids := setup(t)
		for _, cols := range []int{80, 120, 160} {
			has(t, p.screen(cols), "重启后有 2 组等待接回，按 R 查看", "顶部提示")
		}
		answer(p, "y\n")
		diagOff = false
		defer func() { diagOff = true }()
		p.press(t, "R")
		logged := logText(t, p.a.st)
		for _, id := range ids {
			eq(t, strings.Count(logged, "team="+id+" result=done"), 1, "每组一行结果")
		}
		has(t, out.String(), "接回以上 2 组？", "只问一次")
		eq(t, strings.Count(out.String(), "[y/N]"), 1, out.String())
		has(t, out.String(), "第 2/2 组", "进度")
		for _, id := range ids {
			eq(t, rexResumeRuns(e, rexPane(e, id, "W1")), 1, id+" 接回一次")
		}
		eq(t, p.quit, false, "留在面板")
		p.load()
		hasNot(t, p.screen(120), "组等待接回", out.String())
	})
	unchanged := func(t *testing.T, in func(p *panel), want string) {
		t.Helper()
		e, p, out, ids := setup(t)
		sends := rexSendCount(e)
		var states []string
		for _, id := range ids {
			states = append(states, string(rexTeamBytes(t, id)))
		}
		in(p)
		p.press(t, "R")
		has(t, out.String(), want, "结果")
		eq(t, rexSendCount(e), sends, "零输入："+out.String())
		for i, id := range ids {
			eq(t, string(rexTeamBytes(t, id)), states[i], "记录不变")
		}
	}
	for name, in := range map[string]string{"n": "n\n", "空回车": "\n", "终端断开": ""} {
		t.Run("取消："+name, func(t *testing.T) {
			unchanged(t, func(p *panel) { answer(p, in) }, "已取消")
		})
	}
	for name, sig := range map[string]syscall.Signal{"Ctrl-C": syscall.SIGINT, "终端挂断": syscall.SIGHUP} {
		t.Run(name, func(t *testing.T) {
			unchanged(t, func(p *panel) {
				p.a.in = bufio.NewReader(&signalThen{sig: sig, r: strings.NewReader("y\n")})
			}, "已取消")
		})
	}
}

// signalThen 在读到回答之前先给本进程发信号。
type signalThen struct {
	sig  syscall.Signal
	r    io.Reader
	sent bool
}

func (s *signalThen) Read(b []byte) (int, error) {
	if !s.sent {
		s.sent = true
		syscall.Kill(os.Getpid(), s.sig)
		time.Sleep(200 * time.Millisecond)
	}
	return s.r.Read(b)
}

func TestPanelRedeliveringIsNotNeedYou(t *testing.T) {
	e, _, p, _ := panelRexEnv(t)
	k := p.sel.key
	t.Setenv("NAKAMA_RUNTIME", "rex")
	// 收件人输入框里有草稿：不投递；比让它一直忙着快。
	t.Setenv("NAKAMA_FAKE_REX_SCREEN", rexPane(e, k.id, "W1"))
	t.Setenv("NAKAMA_FAKE_REX_SCREEN_TEXT", "────────────────────\n❯ 草稿\n────────────────────\n")
	body := filepath.Join(t.TempDir(), "body.md")
	os.WriteFile(body, []byte("正文"), 0o644)
	e.rexCaller(rexPane(e, k.id, "O1"))
	_, out := e.run("send", "--team", k.id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "派单", "--file", body)
	has(t, out, "delivery=NOT_SENT", "没有送达")
	_, req, _ := strings.Cut(out, "req=")
	req, _, _ = strings.Cut(req, " ")
	a := &app{st: newStore().sub("rex")}
	p.reload()
	p.load()
	r := p.rows[k]
	g, text := r.classify()
	eq(t, g, groupIdle, text)
	eq(t, text, "有消息没送到，到 O1 处理", "没有后台补投：发件人自己能办")

	// 别的编组的同号请求占着锁：本组这条仍要人办，面板也不因此一轮轮重算。
	other := holdResend(t, a, req, "task_other")
	p.auto = true
	inquire := func() {
		r.want, r.askedAt = false, time.Time{}
		p.inquire(panelNow(), false)
		(&costEnv{p: p}).quiesce(t)
	}
	inquire()
	inquire()
	local := p.stats["local"]
	inquire()
	g, text = r.classify()
	eq(t, text, "有消息没送到，到 O1 处理", "别组的补投不算数")
	eq(t, p.stats["local"], local, "别组占锁不触发重算")
	other()

	release, ok := a.tryWaiter("resend-" + req)
	eq(t, ok, true, "取锁")
	a.markWaiter(req, k.id)
	recollect := func(label string) {
		t.Helper()
		r.want, r.askedAt = false, time.Time{}
		local := p.stats["local"]
		p.inquire(panelNow(), false)
		(&costEnv{p: p}).quiesce(t)
		eq(t, p.stats["local"] > local, true, label+"：锁状态变化后本地重算")
	}
	recollect("开始补投")
	g, text = r.classify()
	eq(t, g, groupBusy, text)
	eq(t, text, "等 W1 空下来后自动送达", "说明")
	eq(t, len(r.needs()), 0, "不算需要你")

	release()
	recollect("补投停止")
	g, text = r.classify()
	eq(t, text, "有消息没送到，到 O1 处理", "补投停止")
}

func TestPanelOldResidentWarns(t *testing.T) {
	_, f, child, a, out := residentRex(t)
	exe := t.TempDir() + "/nakama"
	os.WriteFile(exe, []byte("new"), 0o755)
	swap(t, &residentExe, func() (string, error) { return exe, nil })
	open := func() string {
		t.Helper()
		before := len(out.String())
		if handled, err := a.openResident(nil); !handled || err != nil {
			t.Fatal(handled, err, out.String())
		}
		return out.String()[before:]
	}
	const want = "面板还是旧版本，按 q 关掉再打开"
	hasNot(t, open(), want, "新建的面板")
	var rec residentRecord
	child.d.read("record.json", &rec)
	ready := func(version, program string) {
		child.d.write("ready.json", residentRecord{Gen: rec.Gen, Version: version, Program: program})
	}
	// 旧版本的就绪记录没有这两项。
	has(t, open(), want, "缺字段")
	ready(a.localVersion(), programIdentity())
	hasNot(t, open(), want, "同一程序")
	os.WriteFile(exe, []byte("newer build"), 0o755)
	has(t, open(), want, "同一路径换了程序")
	ready("0.0.1", programIdentity())
	has(t, open(), want, "版本不同")

	// 通知在切换之后、start.lock 放开后发。
	var sent, focused int
	a.notify = func(string, string) {
		sent++
		release, free, err := child.d.lock("start.lock", 0)
		eq(t, free && err == nil, true, "发通知时不持 start.lock")
		if free {
			release()
		}
		eq(t, countCalls(f, "focus "), focused+1, "切换已经做完："+f.log())
	}
	focused = countCalls(f, "focus ")
	open()
	eq(t, sent, 1, "发一次")

	// 经 Rex 动作进来时调用方在等本命令返回：先交出目标，通知不等它发完。
	var order []string
	swap(t, &detachNotifier, func([]string) { order = append(order, "notify") })
	a.notify = func(string, string) { t.Error("不能同步等通知") }
	if handled, err := a.openResident(func(residentRecord) { order = append(order, "report") }); !handled || err != nil {
		t.Fatal(handled, err)
	}
	eq(t, strings.Join(order, ","), "report,notify", "顺序")
}
