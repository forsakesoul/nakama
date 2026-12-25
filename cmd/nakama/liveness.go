package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

type liveState int

const (
	sessionDead liveState = iota
	sessionLive
	sessionUnknown
)

type liveness struct {
	state liveState
	pid   int
}

const openFilesTimeout = 20 * time.Second

// 进程与打开文件的探测可替换：测试不得依赖本机真实进程。
var (
	pidAlive = func(pid int) bool {
		if pid <= 0 {
			return false
		}
		err := syscall.Kill(pid, 0)
		return err == nil || errors.Is(err, syscall.EPERM) // EPERM：进程存在，只是属于别的用户
	}
	// userOpenFiles 返回当前用户各进程打开的文件。任何失败（含超时）都返回错误：残缺的列表可能正好漏掉持有者。
	userOpenFiles = func() (map[int][]string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), openFilesTimeout)
		defer cancel()
		out, err := exec.CommandContext(ctx, "lsof", "-n", "-P", "-F", "pn", "-u", strconv.Itoa(os.Getuid())).Output()
		if err != nil {
			return nil, err
		}
		files, pid := map[int][]string{}, 0
		for _, line := range strings.Split(string(out), "\n") {
			if p, ok := strings.CutPrefix(line, "p"); ok {
				pid, _ = strconv.Atoi(p)
			} else if n, ok := strings.CutPrefix(line, "n"); ok {
				files[pid] = append(files[pid], n)
			}
		}
		return files, nil
	}
)

// probeSession 判断会话是否仍被某个进程持有，与宿主无关。证明不了已结束时一律不当作结束。
// pi 没有可查的持有证据，恒为 unknown。
func probeSession(kind, session string) liveness {
	switch kind {
	case "claude":
		return probeClaudeSession(session)
	case "codex", "agy", "qodercli":
		files, err := userOpenFiles()
		if err != nil {
			return liveness{state: sessionUnknown}
		}
		for pid, paths := range files {
			for _, p := range paths {
				if m := rex.SessionPattern(kind).FindStringSubmatch(p); m != nil && m[1] == session {
					return liveness{sessionLive, pid}
				}
			}
		}
		return liveness{state: sessionDead}
	}
	return liveness{state: sessionUnknown}
}

// probeClaudeSession：任一 sessions/<pid>.json 记着该会话且进程在，或它已转入的后台作业进程在，即为 live。
func probeClaudeSession(session string) liveness {
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		dir = filepath.Join(os.Getenv("HOME"), ".claude")
	}
	dir = filepath.Join(dir, "sessions")
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return liveness{state: sessionDead}
	}
	if err != nil {
		return liveness{state: sessionUnknown}
	}
	var recs []claudeSessRec
	unreadable := false
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		var rec claudeSessRec
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			continue // 枚举之后进程退出并删掉了记录
		}
		if err != nil || json.Unmarshal(b, &rec) != nil {
			unreadable = true
			continue
		}
		recs = append(recs, rec)
	}
	pidOf := func(r claudeSessRec) int { n, _ := strconv.Atoi(r.Pid.String()); return n }
	jobs := map[string]bool{}
	for _, r := range recs {
		if r.SessionID != session {
			continue
		}
		if pid := pidOf(r); pidAlive(pid) {
			return liveness{sessionLive, pid}
		}
		if r.ParkedJob != "" {
			jobs[r.ParkedJob] = true
		}
	}
	for _, r := range recs {
		if r.Kind == "bg" && jobs[r.JobID] && pidAlive(pidOf(r)) {
			return liveness{sessionLive, pidOf(r)}
		}
	}
	if unreadable {
		return liveness{state: sessionUnknown}
	}
	return liveness{state: sessionDead}
}
