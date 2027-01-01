package main

// #286：Claude 停在提示符、后台还有命令时（会话登记 shell，Rex 仍报 working）也能投递。

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime"
)

type shellEnv struct {
	*tenv
	t                                            *testing.T
	id, pane, session, record, sessionFile, body string
	pid, initPastes                              int
}

func shellSetup(t *testing.T, up ...string) *shellEnv {
	t.Helper()
	// 等待用假时钟：忙时的有界等待不占真实时间。
	clock := time.Now()
	swap(t, &waitNow, func() time.Time { return clock })
	swap(t, &waitSleep, func(d time.Duration) { clock = clock.Add(d) })
	e := newEnv(t)
	e.fakeRexFixture()
	e.rawConfig(`{ "default_profile": { "owner": "cc/haiku:low", "worker": "cc/haiku:low", "advisor": "none" }, "projects": {} }`)
	e.mustRun(append([]string{"up"}, up...)...)
	id, _ := e.rexTeam(t)
	e.mustRun("init", "--team", id)
	s := &shellEnv{tenv: e, t: t, id: id, body: filepath.Join(e.root, "draft.md")}
	e.rexCaller(string(s.team().role("O1").Pane))
	w := s.team().role("W1")
	s.pane, s.session = string(w.Pane), w.Identity.Session
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	s.record = filepath.Join(dir, "projects", "p", s.session+".jsonl")
	writeFile(t, s.record, []byte("{}\n"))
	writeFile(t, s.body, []byte("正文\n"))
	e.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == s.pane {
				b.Prog.State, s.pid = "working", b.Prog.OwnerPID
			}
		}
	})
	s.sessionFile = filepath.Join(dir, "sessions", strconv.Itoa(s.pid)+".json")
	s.status("shell", nil)
	s.onEnter(func(text string) { s.append(userEvent(text)) })
	s.initPastes = s.allPastes()
	return s
}

func (s *shellEnv) team() *Team {
	tm, err := newStore().sub("rex").load(s.id)
	if err != nil {
		s.t.Fatal(err)
	}
	return tm
}

// status 改写会话登记；change 可再改任意字段。
func (s *shellEnv) status(status string, change func(map[string]any)) {
	now := time.Now().UnixMilli()
	o := map[string]any{"pid": s.pid, "sessionId": s.session, "startedAt": 1577836800000, "status": status, "statusUpdatedAt": now}
	if change != nil {
		change(o)
	}
	b, _ := json.Marshal(o)
	writeFile(s.t, s.sessionFile, b)
}

func (s *shellEnv) onEnter(f func(text string)) {
	swap(s.t, &fakeRexBusyEnter, func(b *fakeRexBlock) { f(b.Input) })
}

func (s *shellEnv) append(line string) {
	f, err := os.OpenFile(s.record, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		s.t.Error(err)
		return
	}
	defer f.Close()
	fmt.Fprintln(f, line)
}

func userEvent(text string) string {
	b, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}})
	return string(b)
}

func shellBlocked(text string) string {
	b, _ := json.Marshal(map[string]any{"type": "system", "subtype": "informational", "content": "blocked\nOriginal prompt: " + text,
		"promptSubmitEnding": map[string]any{"ending": map[string]any{"kind": "blocked_by_hook"}, "promptKept": false}})
	return string(b)
}

func (s *shellEnv) send(extra ...string) (bool, string) {
	return s.run(append([]string{"send", "--team", s.id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "派单", "--file", s.body, "--reply", "async"}, extra...)...)
}

func (s *shellEnv) last() message {
	rows := readLedger(filepath.Join(s.team().TaskDir, "op"))
	if len(rows) == 0 {
		s.t.Fatal("台账为空")
	}
	return rows[len(rows)-1]
}

// pastes 不算建组时的初始化输入。
func (s *shellEnv) pastes() int { return s.allPastes() - s.initPastes }

func (s *shellEnv) allPastes() int {
	return strings.Count(strings.Join(s.rexCalls(), "\n"), "paste-block "+s.pane)
}

func TestShellRecipientGetsMessage(t *testing.T) {
	for name, enter := range map[string]func(s *shellEnv) func(string){
		"记录立即写入": func(s *shellEnv) func(string) { return func(text string) { s.append(userEvent(text)) } },
		"记录稍后写入": func(s *shellEnv) func(string) {
			return func(text string) { time.AfterFunc(300*time.Millisecond, func() { s.append(userEvent(text)) }) }
		},
		"先出现无关输入": func(s *shellEnv) func(string) {
			return func(text string) {
				s.append(userEvent("hello"))
				s.append(userEvent(strings.Replace(text, "to=W1", "to=W9", 1)))
				s.append(userEvent(text))
			}
		},
		"后台命令随后结束": func(s *shellEnv) func(string) {
			return func(text string) { s.append(userEvent(text)); s.status("idle", nil) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := shellSetup(t)
			s.onEnter(enter(s))
			ok, out := s.send()
			eq(t, ok, true, out)
			has(t, out, "delivery=SENT", name)
			eq(t, s.pastes(), 1, "只输入一次")
		})
	}
}

func TestShellSubmitNeedsRecordEvidence(t *testing.T) {
	s := shellSetup(t)
	s.onEnter(func(text string) { s.append(shellBlocked(text)) })
	ok, out := s.send()
	eq(t, ok, false, out)
	eq(t, s.last().Delivery, "NOT_SENT", out)
	eq(t, s.last().Note, noteHookBlocked, "被拦下且没有保留")

	s = shellSetup(t)
	s.onEnter(func(string) {
		os.Rename(s.record, s.record+".old")
		writeFile(t, s.record, []byte("{}\n"))
	})
	s.send()
	eq(t, s.last().Delivery, "UNKNOWN", "记录文件换掉")
	eq(t, s.last().Note, "evidence_lost", "记录文件换掉")
	eq(t, s.pastes(), 1, "不重发")
}

// 判断不清一律按忙：什么都不输入。
func TestShellAdmissionRefusals(t *testing.T) {
	for name, spoil := range map[string]func(s *shellEnv){
		"正在处理一轮": func(s *shellEnv) { s.status("busy", nil) },
		"pid 不符": func(s *shellEnv) { s.status("shell", func(o map[string]any) { o["pid"] = s.pid + 1 }) },
		"会话不符":   func(s *shellEnv) { s.status("shell", func(o map[string]any) { o["sessionId"] = "other" }) },
		"登记缺失":   func(s *shellEnv) { os.Remove(s.sessionFile) },
		"登记读不懂":  func(s *shellEnv) { writeFile(s.t, s.sessionFile, []byte("{")) },
		"状态之后又有提示": func(s *shellEnv) {
			s.status("shell", func(o map[string]any) { o["promptedAt"] = time.Now().Add(30 * time.Second).UnixMilli() })
		},
		"状态早于启动": func(s *shellEnv) {
			s.status("shell", func(o map[string]any) {
				o["startedAt"], o["statusUpdatedAt"] = time.Now().UnixMilli(), time.Now().Add(-time.Hour).UnixMilli()
			})
		},
		"没有会话记录可取证": func(s *shellEnv) { os.Remove(s.record) },
		"停在确认框": func(s *shellEnv) {
			s.t.Setenv("NAKAMA_FAKE_REX_DIALOG", s.pane)
		},
		"输入框有草稿": func(s *shellEnv) {
			s.t.Setenv("NAKAMA_FAKE_REX_SCREEN", s.pane)
			s.t.Setenv("NAKAMA_FAKE_REX_SCREEN_TEXT", "────────────────────\n❯ 写了一半\n────────────────────\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := shellSetup(t)
			spoil(s)
			ok, out := s.send()
			eq(t, ok, false, out)
			eq(t, s.last().Delivery, "NOT_SENT", out)
			eq(t, s.pastes(), 0, "零输入")
			// 准入阶段就按忙处理，而不是放进输入门再拒：否则后台补投会原地重试。
			eq(t, s.last().Note == "record_unavailable", false, s.last().Note)
		})
	}
}

// 准入之后、粘贴之前转忙：提交选项里的复核拒绝。“答完”和准入时的状态版本比。
func TestShellAdmitRechecksBeforePaste(t *testing.T) {
	s := shellSetup(t)
	at := func(status string, when time.Time) {
		s.status(status, func(o map[string]any) { o["statusUpdatedAt"] = when.UnixMilli() })
	}
	ahead := time.Now().Add(30 * time.Second)
	at("shell", ahead)
	bg := backgroundSubmit(s.team().role("W1"), s.session, s.pid, &hookProbe{})
	eq(t, bg.Admit(), true, "仍停在提示符")
	eq(t, bg.Done(), false, "状态没变过，即使它比现在还新")
	at("busy", ahead.Add(time.Second))
	eq(t, bg.Done(), false, "忙着不算答完")
	eq(t, bg.Admit(), false, "已转忙")
	at("shell", ahead.Add(2*time.Second))
	eq(t, bg.Done(), true, "这一轮结束")
}

// 派生的准入与宿主报的状态词无关：原样报来的 shell 不放行。
func TestHostReportedShellStatusIsNotAdmitted(t *testing.T) {
	h := hookSetup(t)
	t.Setenv("FAKE_STATUS", "shell")
	eq(t, acceptsInput("shell", false), false, "未知状态")
	ok, out := h.send()
	eq(t, ok, false, out)
	eq(t, h.rows()[len(h.rows())-1].Delivery, "NOT_SENT", out)
}

func TestCrossSubmitPastLimit(t *testing.T) {
	past, ahead := time.Now().Add(-time.Second), time.Now().Add(time.Minute)
	sent, late := runtime.SubmitOutcome{Kind: runtime.SubmitSent}, runtime.SubmitOutcome{Kind: runtime.SubmitSent, Code: "late"}
	eq(t, pastLimit(past, late), true, "到点后才读到")
	eq(t, pastLimit(past, sent), false, "到点前读到")
	eq(t, pastLimit(past, runtime.SubmitOutcome{Kind: runtime.SubmitBlocked}), true, "被结束的子进程")
	eq(t, pastLimit(ahead, late), false, "跨编组期限未到")
	eq(t, pastLimit(time.Time{}, late), false, "同编组照记送达")
}

// ccenv 独立配置目录里的会话登记不读：仍按忙处理，与没有放开 shell 时一样。
func TestShellCCEnvOwnConfigDir(t *testing.T) {
	s := shellSetup(t)
	own := filepath.Join(s.root, "ccenv-claude")
	env := filepath.Join(s.root, "cc.env")
	writeFile(t, env, []byte("export CLAUDE_CONFIG_DIR="+own+"\n"))
	s.rawConfig(`{ "default_profile": { "owner": "cc/haiku:low", "worker": "cc/haiku:low", "advisor": "none", "cc_env_file": ` + strconv.Quote(env) + ` }, "projects": {} }`)
	s.rexTeamEdit(s.id, func(m map[string]any) {
		for _, r := range m["roles"].(map[string]any) {
			if r := r.(map[string]any); r["pane"] == s.pane {
				r["engine"] = "ccenv/haiku"
			}
		}
	})
	shared := s.sessionFile
	s.sessionFile = filepath.Join(own, "sessions", filepath.Base(shared))
	os.Remove(s.record)
	s.record = filepath.Join(own, "projects", "p", s.session+".jsonl")
	writeFile(t, s.record, []byte("{}\n"))
	os.Remove(shared)
	s.status("busy", nil)
	ok, out := s.send()
	eq(t, ok, false, out)
	s.status("shell", nil)
	hasNot(t, s.mustRun("status", "--team", s.id), "后台还有命令", "不显示")
	ok, out = s.send()
	eq(t, ok, false, out)
	eq(t, s.allPastes(), s.initPastes, "零输入")
}

// 启动、重载与随后的探测里，授权目录每轮只列一次。
func TestPanelListsGrantsOncePerRound(t *testing.T) {
	g := grantSetup(t)
	g.grant(g.a, g.b)
	real, listed := readDir, 0
	t.Cleanup(func() { readDir = real })
	readDir = func(dir string) ([]fs.DirEntry, error) {
		if filepath.Base(dir) == grantsDirName {
			listed++
		}
		return real(dir)
	}
	p := newPanel(&app{stdout: io.Discard, stderr: io.Discard, st: newStore()})
	// start 与 probe 起的宿主查询还在写临时目录，收完再清理。
	p.drainOnCleanup(t)
	round := func(name string, want int, f func()) {
		t.Helper()
		listed = 0
		f()
		eq(t, listed, want, name)
	}
	eq(t, len(newStore().list()) > 1, true, "前置：同一运行时有多个编组")
	round("启动时重载", 1, func() { p.reload() })
	round("随后的首批采集", 0, func() { p.start() })
	round("增删组触发重载的那一轮", 1, func() {
		for k := range p.rows {
			delete(p.rows, k)
			break
		}
		p.probe()
	})
}

func TestShellResendWakesWhenTurnEnds(t *testing.T) {
	s := shellSetup(t)
	s.status("busy", nil)
	ok, out := s.send()
	eq(t, ok, false, out)
	eq(t, s.pastes(), 0, "忙时零输入")

	now := waitNow()
	sleep := waitSleep
	flip := now.Add(20 * time.Second)
	swap(t, &waitSleep, func(d time.Duration) {
		sleep(d)
		if !flip.IsZero() && !waitNow().Before(flip) {
			flip = time.Time{}
			s.status("shell", nil)
		}
	})
	out = s.mustRun("send", "--team", s.id, "--from", "O1", "--resend", "op/O1-000", "--wait-idle", "10m")
	has(t, out, "delivery=SENT", "补投")
	if waited := waitNow().Sub(now); waited > 30*time.Second {
		t.Fatalf("转为停在提示符 10 秒内应送达，共等了 %s", waited)
	}
}

// 初始化与 TEAM_UPDATE 走的等待不放开，也不空转。
func TestShellWaitOnlyForStandardSend(t *testing.T) {
	s := shellSetup(t)
	a := &app{stdout: io.Discard, stderr: io.Discard, st: newStore().sub("rex")}
	a.rt = inprocNewRex()
	w := s.team().role("W1")
	wait := func(shell bool) string {
		return a.waitRecipient(w, *w.Identity, &waitState{deadline: waitNow().Add(30 * time.Second), shell: shell})
	}
	eq(t, wait(false), "timeout", "其他入口")
	eq(t, wait(true), "", "标准 send")
}

func TestShellShownInStatusAndPanel(t *testing.T) {
	s := shellSetup(t)
	has(t, s.mustRun("status", "--team", s.id), "后台还有命令", "文本")
	has(t, s.mustRun("status", "--team", s.id, "--json"), `"background":true`, "JSON")
	a := &app{stdout: io.Discard, stderr: io.Discard, st: newStore().sub("rex")}
	a.rt = inprocNewRex()
	m := memberView{Key: "W1", Status: "working", Binding: "bound", observed: runtime.Agent{Kind: "claude", Session: s.session, OwnerPID: s.pid}}
	row := &panelRow{key: panelKey{"rex", s.id}, disk: panelDisk{team: s.team()}, live: &panelLive{view: &teamView{Members: []memberView{m}}}}
	derive := func() {
		a.deriveMember(s.team(), "W1", &row.live.view.Members[0])
	}
	p := &panel{a: &app{st: newStore()}}
	derive()
	eq(t, row.memberState("W1"), "在等回复 · 后台还有命令", "面板")
	a.globs = newGlobCache()
	r, o := s.team().role("W1"), m.observed
	o.Status = "working"
	eq(t, a.rexShellIdle(r, o, *r.Identity) && a.globs.looks > 0, true, "面板重算用查找缓存")
	shell := p.signature(row)
	s.status("busy", nil)
	derive()
	eq(t, row.memberState("W1"), "工作中", "转忙清掉")
	eq(t, p.signature(row) != shell, true, "互换触发本地补算")
	s.status("shell", nil)
	eq(t, p.signature(row), shell, "换回")
	// 探测只看会话登记，不遍历记录目录：记录不在了指纹也不变。
	if err := os.Remove(s.record); err != nil {
		t.Fatal(err)
	}
	eq(t, p.signature(row), shell, "不查记录文件")
}
