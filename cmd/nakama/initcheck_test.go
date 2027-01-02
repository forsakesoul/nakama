package main

import (
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// promptSetup 让 W1 回到待初始化或待收 [TEAM_UPDATE] 的状态；假输入框同补按用例。
func promptSetup(t *testing.T, update bool) (*retryEnv, func() (bool, string)) {
	t.Helper()
	s := retrySetup(t)
	swap(t, &initComposerWait, 500*time.Millisecond)
	s.blocking = false
	tm := s.team()
	if update {
		tm.TeamRev++
		tm.role("W1").TeamUpdate = true
	} else {
		tm.role("W1").Inited = false
	}
	if err := newStore().sub("rex").save(tm); err != nil {
		t.Fatal(err)
	}
	return s, func() (bool, string) { return s.launch("init", "--team", s.id) }
}

// noticeDone 报告 W1 是否已记为初始化过、[TEAM_UPDATE] 是否已投完。
func noticeDone(s *retryEnv, update bool) bool {
	w := s.team().role("W1")
	if update {
		return !w.TeamUpdate
	}
	return w.Inited
}

// recordInstead 让下一次粘贴在记录里留下 line，而不是接收或拒绝本条。
func recordInstead(s *retryEnv, line string) {
	inner := fakeRexOnCall
	fakeRexOnCall = func(a []string) {
		if x := rexArgs(a); x[0] == "send-key" && x[4] == s.pane {
			s.keys++
			if line != "" {
				s.append(line)
			}
			return
		}
		inner(a)
	}
}

func writeTail(t *testing.T, path, text string) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Error(err)
		return
	}
	defer f.Close()
	f.WriteString(text)
}

// 读记录期间（残行等着重读时）发生的停止、换会话、新草稿，都要在提交前拦下。
func TestNoticeLastCheckAfterRecordRead(t *testing.T) {
	for _, update := range []bool{false, true} {
		for name, change := range map[string]func(s *retryEnv, a *app){
			"stop":  func(_ *retryEnv, a *app) { a.stop.Store(true) },
			"swap":  func(s *retryEnv, _ *app) { s.rexSetAgent(s.pane, "other-session") },
			"draft": func(s *retryEnv, _ *app) { s.box = "用户刚敲的草稿" },
		} {
			t.Run(fmt.Sprintf("update=%v/%s", update, name), func(t *testing.T) {
				s, _ := promptSetup(t, update)
				var spawns [][]string
				a := s.spawnApp(&spawns)
				defer a.unlockAll()
				writeTail(t, s.record, `{"type":"system"`)
				changed := false
				swap(t, &rereadHook, func() {
					if !changed {
						changed = true
						change(s, a)
						writeTail(t, s.record, "}\n")
					}
				})
				a.dispatch([]string{"init", "--team", s.id})
				out := a.stdout.(*syncBuf).String()
				if !changed || s.pastes() != 0 || s.keys != 0 || noticeDone(s, update) || s.team().Pending != nil {
					t.Fatalf("changed=%v pastes=%d keys=%d：%s", changed, s.pastes(), s.keys, out)
				}
				hasNot(t, out, "READY:", "不报就绪")
			})
		}
	}
}

// 已初始化成员这一下读不全身份：不报就绪，但不写 stale，排队的通知照投；确证换了 Agent 仍标 stale。
// 重等后复核通过的，按最新一轮报 READY、正常退出；任务目录这类别的错误仍非零。
func TestInitedUnreadableIdentityIsNotStale(t *testing.T) {
	for _, mode := range []string{"unreadable", "replaced", "restored", "restored-bad-task-dir"} {
		t.Run(mode, func(t *testing.T) {
			stale, restored := mode == "replaced", strings.HasPrefix(mode, "restored")
			e, id, w1, waiter := teamUpdateUp(t)
			owner := *mustLoadRex(t, id).role("O1").Identity
			var skipped time.Duration
			swap(t, &waitNow, func() time.Time { return time.Now().Add(skipped) })
			waited := 0
			swap(t, &restHook, func(stage string) {
				if stage != "update-waited" {
					return
				}
				if waited++; waited == 1 {
					e.rexDraft(w1)
					if restored {
						e.rexSetAgent(owner.PaneID, "") // 首轮复核就读不全
					}
				}
			})
			swap(t, &waitSleep, func(d time.Duration) {
				skipped += max(d, time.Minute)
				if waited != 1 {
					return
				}
				e.rexDraft("")
				switch {
				case restored:
					e.rexSetAgent(owner.PaneID, owner.Session)
				case !stale:
					e.rexSetAgent(owner.PaneID, "") // 会话号读空
				default:
					e.rexEditState(func(st *fakeRexState) {
						for _, b := range st.Blocks {
							if b.ID == owner.PaneID {
								b.Fg, b.Prog.App = "codex", "codex"
							}
						}
					})
				}
			})
			if mode == "restored-bad-task-dir" {
				dir := mustLoadRex(t, id).TaskDir
				if err := os.Rename(dir, dir+".real"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(dir+".real", dir); err != nil {
					t.Fatal(err)
				}
			}
			before := e.rexCount("paste-block " + w1)
			var spawns [][]string
			ok, out := e.runWith(&spawns, waiter...)
			tm := mustLoadRex(t, id)
			eq(t, tm.role("O1").Stale, stale, out)
			eq(t, strings.Contains(out, "READY:"), restored, out)
			eq(t, ok, mode == "restored", out)
			want := before
			if !stale {
				want++
			}
			eq(t, e.rexCount("paste-block "+w1), want, out)
			eq(t, tm.role("W1").TeamUpdate, stale, "读不全时照投")
		})
	}
}

// 初始化和 [TEAM_UPDATE] 同样核对会话记录（#314）。
func TestInitAndTeamUpdateHook(t *testing.T) {
	for _, update := range []bool{false, true} {
		name, pending := "init", "prompt"
		if update {
			name, pending = "team-update", "team_update"
		}
		t.Run(name+"/allowed-later", func(t *testing.T) {
			s, run := promptSetup(t, update)
			s.blocking, s.during = true, s.allow
			ok, out := run()
			if !ok || !noticeDone(s, update) || s.keys != 2 || s.pastes() != 1 || s.team().Pending != nil {
				t.Fatalf("ok=%v keys=%d pastes=%d：%s", ok, s.keys, s.pastes(), out)
			}
		})
		t.Run(name+"/still-blocked", func(t *testing.T) {
			s, run := promptSetup(t, update)
			s.blocking = true
			ok, out := run()
			if ok || noticeDone(s, update) || s.keys != 2 || s.pastes() != 1 || s.team().Pending != nil {
				t.Fatalf("ok=%v keys=%d pending=%+v：%s", ok, s.keys, s.team().Pending, out)
			}
			has(t, out, "UserPromptSubmit hook", "说明原因类别")
			has(t, out, "Ctrl-U", "给出两种处理")
			has(t, out, s.pane, "指出是哪个窗口")
			hasNot(t, out, "READY", "不报就绪")

			// 正文还在框里：重跑不送第二份，并再次说明怎么办。
			// [TEAM_UPDATE] 按忙延后，退出码 0；初始化仍是失败。
			ok, out = run()
			if ok != update || noticeDone(s, update) || s.pastes() != 1 {
				t.Fatalf("ok=%v pastes=%d：%s", ok, s.pastes(), out)
			}
			has(t, out, "Ctrl-U", "重跑时的提示")

			// 用户自己按回车送达：重跑认出已收到。
			s.allow()
			s.enter("")
			ok, out = run()
			if !ok || !noticeDone(s, update) || s.pastes() != 1 {
				t.Fatalf("ok=%v pastes=%d：%s", ok, s.pastes(), out)
			}
			has(t, out, "不重发", "认出已收到")
		})
		t.Run(name+"/unreadable", func(t *testing.T) {
			s, run := promptSetup(t, update)
			recordInstead(s, "{not json")
			ok, out := run()
			p := s.team().Pending
			if ok || noticeDone(s, update) || p == nil || p.Step != pending || p.Delivery != "UNKNOWN" || s.pastes() != 1 {
				t.Fatalf("ok=%v pending=%+v：%s", ok, p, out)
			}
			run()
			if s.pastes() != 1 {
				t.Fatalf("结果不明不得重发：%d", s.pastes())
			}
			s.mustRun("resolve", "--team", s.id, "--delivered")
			if !noticeDone(s, update) {
				t.Fatal("resolve --delivered 应收尾")
			}
		})
		// 第一次查记录只见拒绝，进门读屏时用户自己按了回车：那一行不能被跳过。
		t.Run(name+"/enter-while-rerunning", func(t *testing.T) {
			s, run := promptSetup(t, update)
			s.blocking = true
			run()
			s.allow()
			inner, entered := fakeRexOnCall, false
			fakeRexOnCall = func(a []string) {
				if x := rexArgs(a); x[0] == "capture" && x[4] == s.pane && !entered && s.team().Pending != nil {
					entered = true
					s.enter("")
				}
				inner(a)
			}
			ok, out := run()
			if !ok || !entered || !noticeDone(s, update) || s.pastes() != 1 || s.team().Pending != nil {
				t.Fatalf("ok=%v entered=%v pastes=%d：%s", ok, entered, s.pastes(), out)
			}
			has(t, out, "不重发", "认出已收到")
		})
		// 门外重读认出已接收、读屏那一下会话换了人：不据此收尾，等待用尽与否一样。
		for _, slow := range []time.Duration{0, 550 * time.Millisecond} {
			t.Run(fmt.Sprintf("%s/received-after-gate-swapped/slow=%v", name, slow), func(t *testing.T) {
				s, run := promptSetup(t, update)
				s.blocking = true
				run()
				s.allow()
				s.enter("")
				s.box = "用户的新草稿"
				inner, changed := fakeRexOnCall, false
				fakeRexOnCall = func(a []string) {
					inner(a)
					if x := rexArgs(a); x[0] == "capture" && x[4] == s.pane && !changed && s.team().Pending != nil {
						changed = true
						s.rexSetAgent(s.pane, "other-session")
						time.Sleep(slow)
					}
				}
				_, out := run()
				if !changed || noticeDone(s, update) || s.pastes() != 1 || s.team().Pending != nil {
					t.Fatalf("changed=%v pastes=%d pending=%+v：%s", changed, s.pastes(), s.team().Pending, out)
				}
				hasNot(t, out, "READY:", "不报就绪")
			})
		}
		// 提交前最后一次读屏时按了停止：停止最后查，一个字也不粘。
		t.Run(name+"/stop-at-last-read", func(t *testing.T) {
			s, _ := promptSetup(t, update)
			var spawns [][]string
			a := s.spawnApp(&spawns)
			defer a.unlockAll()
			inner, reads := fakeRexOnCall, 0
			fakeRexOnCall = func(args []string) {
				inner(args)
				if x := rexArgs(args); x[0] == "capture" && x[4] == s.pane && s.team().Pending != nil {
					if reads++; reads == 2 {
						a.stop.Store(true)
					}
				}
			}
			a.dispatch([]string{"init", "--team", s.id})
			out := a.stdout.(*syncBuf).String()
			if reads < 2 || s.pastes() != 0 || s.keys != 0 || noticeDone(s, update) || s.team().Pending != nil {
				t.Fatalf("reads=%d pastes=%d keys=%d：%s", reads, s.pastes(), s.keys, out)
			}
			hasNot(t, out, "READY:", "不报就绪")
		})
		t.Run(name+"/cleared-then-rerun", func(t *testing.T) {
			s, run := promptSetup(t, update)
			s.blocking = true
			run()
			s.residue, s.box = "", ""
			s.allow()
			ok, out := run()
			if !ok || !noticeDone(s, update) || s.pastes() != 2 {
				t.Fatalf("ok=%v pastes=%d：%s", ok, s.pastes(), out)
			}
		})
		// 定位不到记录：只有读得到、确实是空框才算送达。
		for _, box := range []string{"plain-text", "unreadable-screen"} {
			t.Run(name+"/no-record/"+box, func(t *testing.T) {
				s, run := promptSetup(t, update)
				swap(t, &hookProbeWait, 300*time.Millisecond)
				os.Remove(s.record)
				inner, submitted := fakeRexOnCall, false
				fakeRexOnCall = func(a []string) {
					x := rexArgs(a)
					if x[0] == "capture" && x[4] == s.pane && submitted && box == "unreadable-screen" {
						// 让这次抓屏打到不存在的 block 上：宿主返回失败。
						for i := range a {
							if a[i] == s.pane {
								a[i] = "block:gone"
							}
						}
					}
					if x[0] == "send-key" && x[4] == s.pane {
						s.keys, submitted = s.keys+1, true
						if box == "plain-text" {
							s.box = "尚未提交的正文"
						}
						return
					}
					inner(a)
				}
				ok, out := run()
				p := s.team().Pending
				if ok || noticeDone(s, update) || p == nil || p.Delivery != "UNKNOWN" {
					t.Fatalf("ok=%v pending=%+v：%s", ok, p, out)
				}
			})
		}
		// 记录末行没写完时它可能正是那次拒绝：框空也不算送达。
		t.Run(name+"/partial-line-after-submit", func(t *testing.T) {
			s, run := promptSetup(t, update)
			swap(t, &hookProbeWait, 300*time.Millisecond)
			recordInstead(s, "")
			inner := fakeRexOnCall
			fakeRexOnCall = func(a []string) {
				inner(a)
				if x := rexArgs(a); x[0] == "send-key" && x[4] == s.pane {
					writeTail(t, s.record, `{"type":"sys`)
				}
			}
			ok, out := run()
			p := s.team().Pending
			if ok || noticeDone(s, update) || p == nil || p.Delivery != "UNKNOWN" {
				t.Fatalf("ok=%v pending=%+v：%s", ok, p, out)
			}
		})
		// 补按的截止是核对开始时定下的：记录来得晚、剩下放不下补按前的等待就不按。
		t.Run(name+"/late-rejection-no-press", func(t *testing.T) {
			s, run := promptSetup(t, update)
			swap(t, &hookProbeWait, 2*time.Second)
			swap(t, &hookPressDelay, 1500*time.Millisecond)
			var late sync.WaitGroup
			inner := fakeRexOnCall
			fakeRexOnCall = func(a []string) {
				if x := rexArgs(a); x[0] == "send-key" && x[4] == s.pane && s.keys == 0 {
					text := s.input()
					s.keys, s.n = 1, 1
					s.residue, s.box = text, s.folded(text, 1)
					late.Add(1)
					go func() {
						defer late.Done()
						time.Sleep(900 * time.Millisecond)
						writeTail(t, s.record, shellBlocked(text)+"\n")
					}()
					return
				}
				inner(a)
			}
			ok, out := run()
			late.Wait()
			if ok || noticeDone(s, update) || s.keys != 1 {
				t.Fatalf("ok=%v keys=%d：%s", ok, s.keys, out)
			}
			has(t, out, "UserPromptSubmit hook", "仍按被拦处理")
		})
		// 此前收没收过判断不了：不提交。
		for how, spoil := range map[string]func(t *testing.T, s *retryEnv){
			"partial-line": func(t *testing.T, s *retryEnv) { writeTail(t, s.record, `{"type":"us`) },
			"two-records": func(t *testing.T, s *retryEnv) {
				writeFile(t, filepath.Join(filepath.Dir(filepath.Dir(s.record)), "q", filepath.Base(s.record)), []byte("{}\n"))
			},
			"unopenable": func(t *testing.T, s *retryEnv) {
				if err := os.Chmod(s.record, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(s.record, 0o600) })
			},
		} {
			t.Run(name+"/unsure-history/"+how, func(t *testing.T) {
				s, run := promptSetup(t, update)
				spoil(t, s)
				ok, out := run()
				if ok || noticeDone(s, update) || s.pastes() != 0 || s.team().Pending != nil {
					t.Fatalf("ok=%v pastes=%d：%s", ok, s.pastes(), out)
				}
				has(t, out, "未发送", "提示人工核对")
			})
		}
		// 没有 hook 拦过：记录里有接收行，或认不出任何行而收件人已停下。
		for _, line := range []string{"accepted", ""} {
			t.Run(name+"/no-hook/"+line, func(t *testing.T) {
				s, run := promptSetup(t, update)
				if line == "" {
					recordInstead(s, "")
				}
				ok, out := run()
				if !ok || !noticeDone(s, update) || s.keys != 1 || s.pastes() != 1 {
					t.Fatalf("ok=%v keys=%d：%s", ok, s.keys, out)
				}
			})
		}
	}
}

// 第一条输入之前没有记录文件：事后定位；记录里的正文带粘贴标记。
func TestInitHookRecordAppearsLater(t *testing.T) {
	s, run := promptSetup(t, false)
	if err := os.Remove(s.record); err != nil {
		t.Fatal(err)
	}
	inner := fakeRexOnCall
	fakeRexOnCall = func(a []string) {
		if x := rexArgs(a); x[0] == "send-key" && x[4] == s.pane && s.keys == 0 {
			text := s.input()
			s.keys, s.n = 1, 1
			s.residue, s.box = text, s.folded(text, 1)
			s.blocking = true
			writeFile(t, s.record, blockedRecord("\n\n<pasted_content id=\"ab12\">\n"+strings.TrimRight(text, "\n")+"\n</pasted_content id=\"ab12\">\n", blockedEnding()))
			return
		}
		inner(a)
	}
	ok, out := run()
	if ok || s.team().role("W1").Inited || s.keys != 2 {
		t.Fatalf("ok=%v keys=%d：%s", ok, s.keys, out)
	}
}

// 宿主报成功、停滞或超时：记录认出本条已接收就按已送达收尾、不重发；读不出接收的仍是结果不明；
// 收下后成员换了会话的，旧会话的记录不算数。
func TestInitAndTeamUpdateAcceptedDespiteHostError(t *testing.T) {
	for _, update := range []bool{false, true} {
		for _, code := range []string{"", "agent_prompt_stalled", "timeout"} {
			for _, record := range []string{"accepted", "partial", "swapped", "unreadable", "late-swap", "early-swap"} {
				if code == "" && record == "partial" {
					continue
				}
				t.Run(fmt.Sprintf("update=%v/%s/%s", update, code, record), func(t *testing.T) {
					h := hookSetup(t)
					tm := mustLoad(t, h.id)
					if update {
						tm.TeamRev++
						tm.role("W1").TeamUpdate = true
					} else {
						tm.role("W1").Inited = false
					}
					emptyStart := record == "late-swap" || record == "early-swap"
					if emptyStart { // 提交前还没有会话号，认收的是提交后补全的那个
						tm.role("W1").Identity.Session = ""
						rows := readRows(h.names())
						for i := range rows {
							if rows[i].key == h.worker {
								rows[i].sess = ""
							}
						}
						writeRows(h.names(), rows)
						t.Setenv("NAKAMA_FAKE_SESSION_ON_PROMPT", "1")
						// 认收的是提交后上报的那个会话；补全与核对两次查过之后才换。
						rec := filepath.Join(filepath.Dir(h.record), "sess-"+h.worker+".jsonl")
						writeFile(t, rec, []byte("{}\n"))
						t.Setenv("NAKAMA_FAKE_RECORD", rec)
						// late 在补全、核对都查过后才换；early 补全后、核对前就换。更新这路提交后多查一次。
						gets := map[string]int{"late-swap": 2, "early-swap": 1}[record]
						if update {
							gets++
						}
						t.Setenv("NAKAMA_FAKE_SWAP_AFTER_GETS", strconv.Itoa(gets))
					}
					if err := newStore().save(tm); err != nil {
						t.Fatal(err)
					}
					t.Setenv("FAKE_PROMPT_ERROR", code)
					t.Setenv("NAKAMA_FAKE_RECORD_ON_ERROR", "1")
					switch record {
					case "swapped", "unreadable", "late-swap", "early-swap":
						t.Setenv("NAKAMA_FAKE_RECORD_MODE", "accepted")
						t.Setenv("NAKAMA_FAKE_SWAP_ON_PROMPT", map[string]string{"swapped": "sess-changed", "unreadable": "-"}[record])
					default:
						t.Setenv("NAKAMA_FAKE_RECORD_MODE", record)
					}
					before := len(h.prompts(h.worker))
					ok, out := h.run("init", "--team", h.id)
					tm = mustLoad(t, h.id)
					w := tm.role("W1")
					done := w.Inited && !w.TeamUpdate
					eq(t, len(h.prompts(h.worker)), before+1, out)
					accepted := "sess-" + h.worker
					// 把假宿主里这个成员的会话改成 sess。
					report := func(sess string) {
						t.Setenv("NAKAMA_FAKE_SWAP_AFTER_GETS", "")
						rows := readRows(h.names())
						for i := range rows {
							if rows[i].key == h.worker {
								rows[i].sess = sess
							}
						}
						writeRows(h.names(), rows)
					}
					if record == "late-swap" {
						if !ok || !done || tm.Pending != nil {
							t.Fatalf("核对时会话未变，应收尾 ok=%v pending=%+v：%s", ok, tm.Pending, out)
						}
						eq(t, w.Identity.Session, accepted, "固定认收的会话")
						report("sess-changed")
						_, out = h.run("init", "--team", h.id)
						hasNot(t, out, "READY:", "换了会话报漂移，不是就绪")
						eq(t, mustLoad(t, h.id).role("W1").Identity.Session, accepted, "不改冻结值")
					} else if record == "accepted" {
						if !ok || !done || tm.Pending != nil {
							t.Fatalf("应按已送达收尾 ok=%v pending=%+v：%s", ok, tm.Pending, out)
						}
						h.mustRun("init", "--team", h.id)
					} else {
						hasNot(t, out, "READY:", "不报就绪")
						if ok || done || tm.Pending == nil || tm.Pending.Delivery != "UNKNOWN" {
							t.Fatalf("应为结果不明 ok=%v pending=%+v：%s", ok, tm.Pending, out)
						}
						if record != "early-swap" {
							h.run("init", "--team", h.id)
						}
					}
					if record == "early-swap" {
						eq(t, w.Identity.Session, accepted, "核不过也固定认收的会话")
						has(t, out, "切回会话 "+accepted, "提示")
						report("sess-changed")
						ok, out = h.run("resolve", "--team", h.id, "--delivered")
						if !update && ok { // init 的认收要过身份核对
							t.Fatalf("换了会话不能认收：%s", out)
						}
						_, out = h.run("init", "--team", h.id)
						hasNot(t, out, "READY:", "换了会话报漂移，不是就绪")
						eq(t, mustLoad(t, h.id).role("W1").Identity.Session, accepted, "不改冻结值")
					}
					if record == "swapped" || record == "unreadable" {
						eq(t, w.Identity.Session, "sess-worker", "核不过也保持认收的会话")
						has(t, out, map[string]string{"swapped": "切回会话 sess-worker", "unreadable": "稍后"}[record], "提示")
						// 提示里的路：回到原会话后 --delivered 收尾。
						t.Setenv("NAKAMA_FAKE_SWAP_ON_PROMPT", "")
						assignSession(h.tenv, h.id, "W1", "sess-worker")
						h.mustRun("resolve", "--team", h.id, "--delivered")
						h.mustRun("init", "--team", h.id)
					}
					eq(t, len(h.prompts(h.worker)), before+1, "不重发")
				})
			}
		}
	}
}

// 没有会话记录可查的引擎（check 为 nil）：停滞仍是结果不明。
func TestInitStalledWithoutRecordStaysUnknown(t *testing.T) {
	e := newEnv(t)
	e.config("codex")
	e.mustRun("up")
	t.Setenv("FAKE_PROMPT_ERROR", "agent_prompt_stalled")
	e.mustFail("init", "--team", e.teamID())
	eq(t, e.str("roles", "O1", "inited"), "false", "不记为已初始化")
	has(t, e.str("pending"), "UNKNOWN", "结果不明")
}

// Herdr 上被拦后用户刚按回车、hook 还没结论：成员在工作，重跑不粘第二份。
func TestInitHookWorkingAfterBlock(t *testing.T) {
	h := hookSetup(t)
	tm := mustLoad(t, h.id)
	tm.role("W1").Inited = false
	if err := newStore().save(tm); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
	h.mustFail("init", "--team", h.id)
	sent := len(h.prompts(h.worker))
	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	out := h.mustFail("init", "--team", h.id)
	has(t, out, "仍在处理上一轮", "说明原因")
	eq(t, len(h.prompts(h.worker)), sent, "不粘第二份")
}

// 普通消息补投：查以往拦截时重读记录的这段时间换了会话，同样在提交前拦下。
func TestResendRechecksIdentityAfterRecordRead(t *testing.T) {
	s := retrySetup(t)
	s.post()
	eq(t, s.state(), "NOT_SENT hook_blocked", "前置")
	s.residue, s.box = "", ""
	s.allow()
	// 半行在进门之后才出现：门外的读取看到的是完整记录。
	partial, changed := false, false
	inner := fakeRexOnCall
	fakeRexOnCall = func(a []string) {
		buf := make([]byte, 1<<16)
		if !partial && strings.Contains(string(buf[:goruntime.Stack(buf, false)]), ").withInputGate(") {
			partial = true
			writeTail(t, s.record, `{"type":"system"`)
		}
		inner(a)
	}
	swap(t, &rereadHook, func() {
		if !changed {
			changed = true
			s.rexSetAgent(s.pane, "other-session")
			writeTail(t, s.record, "}\n")
		}
	})
	before := s.pastes()
	_, out := s.resend()
	if !changed || s.pastes() != before || !strings.HasPrefix(s.state(), "NOT_SENT") {
		t.Fatalf("changed=%v pastes=%d state=%s：%s", changed, s.pastes()-before, s.state(), out)
	}
}

// 换了会话时提示里“切不回”的三条路各走一遍。
func TestReceiptHintExits(t *testing.T) {
	for _, c := range []struct {
		name, role, cmd string
		update          bool
		by              string // 非空：由 drop 这个角色触发投递，而不是 init
	}{
		{"init-sole-worker", "W1", "down", false, ""},
		{"init-advisor", "A1", "drop", false, ""},
		{"update-worker", "W1", "swap", true, ""},
		// 有成员没初始化时 swap 会被拒绝。
		{"update-owner-uninit-worker", "W1", "down", true, "advisor"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := hookSetupWith(t, func(e *tenv) {
				e.rawConfig(`{ "default_profile": { "owner": "codex/gpt-6.2-sol:high", "worker": "cc/haiku:low", "advisor": "cc/haiku:low" }, "projects": {} }`)
			})
			if c.role != "W1" {
				assignSession(h.tenv, h.id, c.role, "sess-other")
				h.record = filepath.Join(filepath.Dir(h.record), "sess-other.jsonl")
				writeFile(t, h.record, []byte("{}\n"))
				t.Setenv("NAKAMA_FAKE_RECORD", h.record)
			}
			tm := mustLoad(t, h.id)
			if c.update {
				tm.TeamRev++
				tm.role(c.role).TeamUpdate = c.by == ""
				if strings.HasPrefix(c.name, "update-owner-uninit") {
					tm.role("O1").Inited, tm.Phase = false, "launched"
				}
			} else {
				tm.role(c.role).Inited, tm.Phase = false, "launched"
			}
			if err := newStore().save(tm); err != nil {
				t.Fatal(err)
			}
			t.Setenv("NAKAMA_FAKE_RECORD_MODE", "accepted")
			t.Setenv("NAKAMA_FAKE_SWAP_ON_PROMPT", "sess-changed")
			args := []string{"init", "--team", h.id}
			if c.by != "" {
				args = []string{"drop", "--team", h.id, "--role", c.by, "--instance", "1"}
			}
			_, out := h.run(args...)
			has(t, out, " "+c.cmd+" --team "+h.id, "给出走得通的命令")
			t.Setenv("NAKAMA_FAKE_SWAP_ON_PROMPT", "")
			h.mustRun("resolve", "--team", h.id, "--not-delivered")
			if c.by != "" {
				ok, out := h.run("swap", "--team", h.id, "--role", "worker", "--instance", "1")
				if ok {
					t.Fatalf("部分初始化时 swap 应被拒绝：%s", out)
				}
				has(t, out, "先 init 再变更", "swap 走不通")
			}
			switch c.cmd {
			case "down":
				h.mustRun("down", "--team", h.id, "--yes")
				return
			case "drop":
				h.mustRun("drop", "--team", h.id, "--role", "advisor", "--instance", "1")
			case "swap":
				h.mustRun("swap", "--team", h.id, "--role", "worker", "--instance", "1")
			}
			has(t, h.mustRun("init", "--team", h.id), "READY:", "走通")
		})
	}
}
