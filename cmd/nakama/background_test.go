package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

// ccWorkerSetup 的 Worker 为 cc：空闲状态可靠，后台补投只对这类引擎派生（test 默认的 pi 不可靠）。
func ccWorkerSetup(t *testing.T) (e *tenv, id, body string) {
	t.Helper()
	e = newEnv(t)
	e.config("ccworker")
	e.mustRun("up")
	id = e.teamID()
	e.mustRun("init", "--team", id)
	body = filepath.Join(e.root, "draft.md")
	os.WriteFile(body, []byte("正文\n"), 0o644)
	return e, id, body
}

// runWith 与 tenv.run 相同，但装上后台派生记录器。
func (e *tenv) runWith(spawns *[][]string, args ...string) (bool, string) {
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore()}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	a.spawn = func(_ string, args []string) error { *spawns = append(*spawns, args); return nil }
	defer a.unlockAll()
	err := a.dispatch(args)
	return err == nil, buf.String()
}

// spawnApp 直接构造 app（不经 CLI），输出丢弃，派生记录到 spawns。
func (e *tenv) spawnApp(spawns *[][]string) *app {
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore()}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	a.spawn = func(_ string, args []string) error { *spawns = append(*spawns, args); return nil }
	return a
}

func TestBusyRecipientSpawnsBackgroundResend(t *testing.T) {
	e, id, body := ccWorkerSetup(t)
	var spawns [][]string
	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	ok, out := e.runWith(&spawns, "send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单：x", "--file", body, "--reply", "async")
	eq(t, ok, false, "忙碌时投递失败")
	has(t, out, "delivery=NOT_SENT", "仍登记未投递")
	has(t, out, "已在后台等待收件人空闲后补投", "追加后台补投说明")
	eq(t, len(spawns), 1, "忙碌派生一个后台补投")
	eq(t, strings.Join(spawns[0], " "), "send --team "+id+" --resend op_x/O1-000 --wait-idle 30m --from O1 --background", "派生参数")
}

func TestSyncSendDoesNotSpawnBackgroundResend(t *testing.T) {
	e, id, body := ccWorkerSetup(t)
	var spawns [][]string
	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	_, out := e.runWith(&spawns, "send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单：x", "--file", body, "--reply", "sync")
	hasNot(t, out, "已在后台等待", "同步答复不派生")
	eq(t, len(spawns), 0, "同步答复不派生")
	_, out = e.runWith(&spawns, "send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单：y", "--file", body, "--no-deliver")
	hasNot(t, out, "已在后台等待", "--no-deliver 不派生")
	eq(t, len(spawns), 0, "--no-deliver 不派生")
}

func TestSpawnResendGuards(t *testing.T) {
	e, id, _ := ccWorkerSetup(t)
	var spawns [][]string
	a := e.spawnApp(&spawns)
	tm, err := a.st.load(id)
	if err != nil {
		t.Fatal(err)
	}
	released := 0
	rel := func() { released++ }
	m := func(waitable bool, delivery string) *message {
		return &message{Req: "op_x/O1-000", From: "O1", To: "W1", Delivery: delivery, waitable: waitable}
	}
	eq(t, a.spawnResend(tm, "O1", m(false, "NOT_SENT"), false, rel), false, "失败类原因不派生")
	eq(t, a.spawnResend(tm, "O1", m(true, "UNKNOWN"), false, rel), false, "UNKNOWN 不派生")
	eq(t, a.spawnResend(tm, "O1", m(true, "NOT_SENT"), true, rel), false, "同步答复不派生")
	eq(t, released, 0, "未派生则不释放尝试锁")

	engine := tm.role("W1").Engine
	tm.role("W1").Engine = "qoder/model-x"
	if g, ok := parseEngine("qoder/model-x"); !ok || g.caps().idle {
		t.Fatal("测试前提：qoder 的空闲状态不可靠")
	}
	eq(t, a.spawnResend(tm, "O1", m(true, "NOT_SENT"), false, rel), false, "空闲不可靠的引擎不派生")
	tm.role("W1").Engine = engine

	eq(t, a.spawnResend(tm, "O1", m(true, "NOT_SENT"), false, rel), true, "忙态 NOT_SENT 派生")
	eq(t, released, 1, "派生前释放尝试锁")
	eq(t, len(spawns), 1, "只派生一次")
}

func TestResendWaiterIsSingleFlight(t *testing.T) {
	e, id, _ := ccWorkerSetup(t)
	var spawns [][]string
	a := e.spawnApp(&spawns)
	tm, _ := a.st.load(id)

	rel, ok := a.tryWaiter("resend-op_x/O1-000")
	eq(t, ok, true, "首个等待者取得锁")
	_, again := a.tryWaiter("resend-op_x/O1-000")
	eq(t, again, false, "同一请求第二个等待者被拦下")
	eq(t, a.spawnResend(tm, "O1", &message{Req: "op_x/O1-000", From: "O1", To: "W1", Delivery: "NOT_SENT", waitable: true}, false, func() {}), false, "已有等待者时不派生")
	eq(t, len(spawns), 0, "未派生")

	rel()
	_, free := a.tryWaiter("resend-op_x/O1-000")
	eq(t, free, true, "释放后可再取得")
}

func TestTeamUpdateRetrySpawnGuards(t *testing.T) {
	e, id, _ := ccWorkerSetup(t)
	var spawns [][]string
	a := e.spawnApp(&spawns)
	tm, _ := a.st.load(id)

	eq(t, a.spawnTeamUpdateRetry(tm), false, "没有待投成员不派生")

	tm.role("W1").TeamUpdate = true
	eq(t, a.spawnTeamUpdateRetry(tm), true, "对端忙延后且引擎可靠时派生")
	eq(t, strings.Join(spawns[0], " "), "init --team "+id+" --wait-idle 30m --background --team-rev "+strconv.Itoa(tm.TeamRev), "派生 init --wait-idle，带自动派出的标记和编组代次")
	eq(t, len(spawns), 1, "只派生一次")

	tm2, _ := a.st.load(id)
	tm2.role("W1").TeamUpdate = true
	tm2.setPending("W1", "team_update", "UNKNOWN")
	eq(t, a.spawnTeamUpdateRetry(tm2), false, "结果不明（UNKNOWN）不派生")

	tm3, _ := a.st.load(id)
	tm3.role("W1").TeamUpdate = true
	tm3.role("W1").Engine = "qoder/model-x"
	eq(t, a.spawnTeamUpdateRetry(tm3), false, "空闲不可靠的引擎不派生")
}

func TestWaitTeamUpdatesFailsFastWithoutWaiting(t *testing.T) {
	e, id, _ := ccWorkerSetup(t)
	var spawns [][]string
	a := e.spawnApp(&spawns)

	tm, _ := a.st.load(id)
	tm.role("W1").TeamUpdate = true
	tm.setPending("W1", "team_update", "UNKNOWN")
	a.save(tm)
	eq(t, a.waitTeamUpdates(id, updateWait(0)), "pending", "结果不明立即返回")

	tm, _ = a.st.load(id)
	tm.Pending = nil
	tm.role("W1").TeamUpdate = true
	tm.role("W1").Inited = false
	a.save(tm)
	eq(t, a.waitTeamUpdates(id, updateWait(0)), "member_not_ready", "未初始化成员立即返回")
}

func TestWaitTeamUpdatesReturnsWhenIdleAndTimesOutWhenBusy(t *testing.T) {
	e, id, _ := ccWorkerSetup(t)
	var spawns [][]string
	a := e.spawnApp(&spawns)

	tm, _ := a.st.load(id)
	tm.role("W1").TeamUpdate = true
	a.save(tm)
	eq(t, a.waitTeamUpdates(id, updateWait(time.Second)), "", "空闲成员立即就绪")

	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	eq(t, a.waitTeamUpdates(id, updateWait(50*time.Millisecond)), "timeout", "忙碌成员超时即退出")
}

// [TEAM_UPDATE] 的自动补投同样不把成员在忙的时间算进期限；人工给时长的到时就停。
func TestTeamUpdateWaiterOutlivesBusy(t *testing.T) {
	for _, auto := range []bool{true, false} {
		t.Run(fmt.Sprint("自动派出=", auto), func(t *testing.T) {
			e, id, _ := ccWorkerSetup(t)
			tm := mustLoad(t, id)
			tm.role("W1").TeamUpdate = true
			if err := newStore().save(tm); err != nil {
				t.Fatal(err)
			}
			prompts := len(e.prompts(tm.role("W1").Name))
			t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
			start := time.Now()
			now := start
			advance := func(d time.Duration) {
				if now = now.Add(d); now.Sub(start) > 45*time.Minute {
					t.Setenv("FAKE_WORKING_SUFFIX", "")
				}
			}
			swap(t, &waitNow, func() time.Time { advance(2 * time.Second); return now })
			swap(t, &waitSleep, func(d time.Duration) { advance(max(d, 2*time.Second)) })
			args, more := []string{"init", "--team", id, "--wait-idle", "30m"}, 0
			if auto {
				args, more = append(args, "--background", "--team-rev", strconv.Itoa(mustLoad(t, id).TeamRev)), 1
			}
			_, out := e.run(args...)
			eq(t, len(e.prompts(tm.role("W1").Name)), prompts+more, out)
			eq(t, mustLoad(t, id).role("W1").TeamUpdate, !auto, out)
		})
	}
}

func TestInitRejectsBadWaitIdle(t *testing.T) {
	e, id, _ := ccWorkerSetup(t)
	has(t, e.mustFail("init", "--team", id, "--wait-idle", "bogus"), "--wait-idle 时长须为 1s–60m", "非法时长被拒绝")
	has(t, e.mustFail("init", "--team", id, "--background"), "--background 只能与 --wait-idle 同用", "不当普通 init 跑")
}

func TestWaitableVetoIsBusyOnly(t *testing.T) {
	for reason, want := range map[string]bool{
		"awaiting_user":          true,
		"codex_active":           true,
		"input_draft_or_unknown": true,
		"pane_unreadable":        false,
		"identity_changed":       false,
		"":                       false,
	} {
		eq(t, waitableVeto(reason), want, "可等待判定："+reason)
	}
}

// 自动派生的子进程持有请求锁：另一个自动等待者已在等待时，本进程静默退出、不提交。
func TestBackgroundWaiterYieldsToHolder(t *testing.T) {
	e, id, body := ccWorkerSetup(t)
	var spawns [][]string
	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	e.runWith(&spawns, "send", "--team", id, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单：x", "--file", body, "--reply", "async")
	worker := id + "_execute"
	before := len(e.prompts(worker))
	t.Setenv("FAKE_WORKING_SUFFIX", "")

	a := e.spawnApp(&spawns)
	rel, ok := a.tryWaiter("resend-op_x/O1-000")
	eq(t, ok, true, "第一个自动等待者取得请求锁")
	defer rel()
	ok2, out := e.runWith(&spawns, "send", "--team", id, "--from", "O1", "--resend", "op_x/O1-000", "--wait-idle", "30m", "--background")
	eq(t, ok2, true, "已有持有者时后台进程静默退出")
	eq(t, out, "", "静默退出不输出")
	eq(t, len(e.prompts(worker)), before, "不重复提交")
}

// 两个运行时有同名编组时按短编号发送：后台进程得带着父进程定下的运行时，否则分不清是哪个组。
func TestBackgroundResendKeepsRuntimeForSameNamedTeams(t *testing.T) {
	e, id, body := ccWorkerSetup(t)
	number := herdrNumber(t, id)
	state, err := os.ReadFile(e.stateFile())
	if err != nil {
		t.Fatal(err)
	}
	twin := filepath.Join(newStore().sub("rex").dir, "teams")
	os.MkdirAll(twin, 0o700)
	if err := os.WriteFile(filepath.Join(twin, id+".json"), state, 0o600); err != nil {
		t.Fatal(err)
	}
	var runtimes []string
	var spawns [][]string
	var buf syncBuf
	a := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore()}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	a.spawn = func(runtime string, args []string) error {
		runtimes, spawns = append(runtimes, runtime), append(spawns, args)
		return nil
	}
	t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
	a.dispatch([]string{"send", "--team", number, "--from", "O1", "--task", "op_x", "--to", "W1", "--title", "派单", "--file", body, "--reply", "async"})
	a.unlockAll()
	if len(spawns) != 1 {
		t.Fatalf("应派生一个后台补投：%s", buf.String())
	}
	t.Setenv("FAKE_WORKING_SUFFIX", "")
	has(t, e.mustFail(spawns[0]...), "同时存在于多个运行时", "只拿长编号分不清")
	cmd := backgroundCommand("nakama", runtimes[0], spawns[0])
	eq(t, cmd.Env[len(cmd.Env)-1], "NAKAMA_RUNTIME=herdr", "子进程环境")
	t.Setenv("NAKAMA_RUNTIME", runtimes[0])
	has(t, e.mustRun(spawns[0]...), "delivery=SENT", "带上运行时即送达")

	// init 的后台重试走同一入口。
	t.Setenv("NAKAMA_RUNTIME", "")
	tm := mustLoad(t, id)
	tm.role("W1").TeamUpdate = true
	a.st = newStore().sub("rex")
	eq(t, a.spawnTeamUpdateRetry(tm), true, "派生 init 重试")
	eq(t, runtimes[len(runtimes)-1], "rex", "带上当前运行时")
}

func updateWait(d time.Duration) *waitState {
	return &waitState{deadline: waitNow().Add(d), slow: true}
}

// 没有排队记录的那条路（Herdr）同样回去等。
func TestTeamUpdateRetryWaitsAgainWithoutRecord(t *testing.T) {
	e, id, _ := ccWorkerSetup(t)
	tm := mustLoad(t, id)
	tm.role("W1").TeamUpdate = true
	if err := newStore().save(tm); err != nil {
		t.Fatal(err)
	}
	worker := tm.role("W1").Name
	prompts := len(e.prompts(worker))
	var skipped time.Duration
	swap(t, &waitNow, func() time.Time { return time.Now().Add(skipped) })
	swap(t, &waitSleep, func(d time.Duration) {
		skipped += max(d, time.Second)
		t.Setenv("FAKE_WORKING_SUFFIX", "")
	})
	waited := 0
	swap(t, &restHook, func(stage string) {
		if stage == "update-waited" {
			if waited++; waited == 1 {
				t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
			}
		}
	})
	e.mustRun("init", "--team", id, "--wait-idle", "30m", "--background", "--team-rev", strconv.Itoa(tm.TeamRev))
	eq(t, len(e.prompts(worker)), prompts+1, "空下来后投一次")
	eq(t, mustLoad(t, id).role("W1").TeamUpdate, false, "标记清掉")
}

// 重等后重新取锁：不在待投名单里的成员这期间换了会话，不能照旧报 READY。
func TestTeamUpdateRetryRechecksIdentityAfterRewait(t *testing.T) {
	e, id, _ := ccWorkerSetup(t)
	tm := mustLoad(t, id)
	tm.role("W1").TeamUpdate = true
	if err := newStore().save(tm); err != nil {
		t.Fatal(err)
	}
	var skipped time.Duration
	swap(t, &waitNow, func() time.Time { return time.Now().Add(skipped) })
	swap(t, &waitSleep, func(d time.Duration) {
		skipped += max(d, time.Second)
		if os.Getenv("FAKE_WORKING_SUFFIX") == "" {
			return
		}
		t.Setenv("FAKE_WORKING_SUFFIX", "")
		tm := mustLoad(t, id)
		tm.role("O1").Identity.Session = "gone"
		eq(t, newStore().save(tm), nil, "回去等时不占编组锁")
	})
	waited := 0
	swap(t, &restHook, func(stage string) {
		if stage == "update-waited" {
			if waited++; waited == 1 {
				t.Setenv("FAKE_WORKING_SUFFIX", "_execute")
			}
		}
	})
	ok, out := e.run("init", "--team", id, "--wait-idle", "30m", "--background", "--team-rev", strconv.Itoa(tm.TeamRev))
	eq(t, ok, false, out)
	hasNot(t, out, "READY:", "复核不过不报就绪")
}
