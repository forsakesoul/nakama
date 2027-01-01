package main

// rest-wait 在收起成员的 pane 前台等待。只有编组状态变成同一 op 的 waking 时以 0 退出，
// shell 随即运行恢复命令；其他任何退出都非 0，恢复命令不执行。

import (
	"errors"
	"io/fs"
	"os"
	"time"
)

var restWaitPoll = 400 * time.Millisecond

func (a *app) cmdRestWait(args []string) error {
	v, help, err := a.parseArgs(args, L("用法：nakama rest-wait --team <id> --member <成员键> --op <op_id>\n"), []string{"--team", "--member", "--op"}, nil)
	if help || err != nil {
		return err
	}
	id, key, op := first(v["--team"]), first(v["--member"]), first(v["--op"])
	if id == "" || key == "" || op == "" {
		return a.fail("%s", L("rest-wait 需要 --team、--member 和 --op。"))
	}
	if err := a.bindTeam(id); err != nil {
		return err
	}
	release, ok := a.tryWaiter(restWaiterKey(op))
	if !ok {
		return a.fail("%s", L("这次收起已有等待进程。"))
	}
	defer release()
	a.outf(L("\n[Nakama] %s 已收起，对话保留。\n按回车恢复；也可以用面板或 %s wake --team %s --member %s。\nCtrl-C 退出等待（之后仍可用 wake 恢复）。\n"), key, a.cliPrefix(), id, key)

	enter := make(chan struct{})
	if a.in != nil {
		go func() {
			for {
				if _, err := a.in.ReadString('\n'); err != nil {
					return
				}
				enter <- struct{}{}
			}
		}()
	}
	var seen os.FileInfo
	for {
		if a.stop.Load() {
			return errExit
		}
		info, err := os.Stat(a.st.file(id))
		if errors.Is(err, fs.ErrNotExist) {
			return a.fail("%s", L("编组已解散，不恢复。"))
		}
		if err == nil && (seen == nil || !os.SameFile(seen, info) || !info.ModTime().Equal(seen.ModTime())) {
			// 读失败继续等：seen 不更新，下一轮重读。
			if t, err := a.st.load(id); err == nil {
				seen = info
				switch rest := t.resting(key); {
				case rest == nil || rest.OpID != op:
					return a.fail("%s", L("这次收起已不再有效（成员已移除或状态已变），不恢复。"))
				case rest.Phase == restWaking:
					return nil
				}
			}
		}
		select {
		case <-enter:
			if a.wakeByEnter(id, key, op) {
				return nil
			}
		case <-time.After(restWaitPoll):
		}
	}
}

// wakeByEnter 把 rested 改成 waking 并派生一个脱离终端的 wake 负责观测与收尾；返回 true 即以 0 退出。
func (a *app) wakeByEnter(id, key, op string) bool {
	woke := false
	err := a.updateRest(id, key, op, func(_ *Team, r *Role) error {
		if r.Rest.Phase != restRested {
			return refuse(r.Rest.Phase, "%s", L("收起还没有完成确认；用 wake 恢复。"))
		}
		if msg := liveBlocker(*r.Identity, false); msg != "" {
			return refuse("session_live", "%s", msg)
		}
		if _, err := shikigami(r.Identity.Session, r.Identity.PaneID); err != nil {
			return err
		}
		r.Rest.enter(restWaking)
		woke = true
		return nil
	})
	if err != nil || !woke {
		a.outf(L("未恢复（%s），继续等待。\n"), err)
		return false
	}
	if a.spawn != nil {
		if err := a.spawn(a.runtimeName(), []string{"wake", "--team", id, "--member", key}); err != nil {
			a.warnf(L("无法派生确认进程：%v；恢复后运行 %s wake --team %s --member %s 收尾。"), err, a.cliPrefix(), id, key)
		}
	}
	return true
}
