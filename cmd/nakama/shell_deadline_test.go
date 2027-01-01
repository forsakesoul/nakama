package main

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

// shellRecipient 让成员停在提示符、只剩后台命令，回车后过 delay 才在记录里接收。
func shellRecipient(e *tenv, id, key string, delay time.Duration) {
	t := e.t
	t.Helper()
	tm, err := newStore().sub("rex").load(id)
	if err != nil {
		t.Fatal(err)
	}
	r := tm.role(key)
	pane, session, pid := string(r.Pane), r.Identity.Session, 0
	e.rexEditState(func(st *fakeRexState) {
		for _, b := range st.Blocks {
			if b.ID == pane {
				b.Prog.State, pid = "working", b.Prog.OwnerPID
			}
		}
	})
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	rec, _ := json.Marshal(map[string]any{"pid": pid, "sessionId": session, "startedAt": 1577836800000,
		"status": "shell", "statusUpdatedAt": time.Now().UnixMilli()})
	writeFile(t, filepath.Join(dir, "sessions", strconv.Itoa(pid)+".json"), rec)
	record := filepath.Join(dir, "projects", "p", session+".jsonl")
	swap(t, &fakeRexBusyEnter, func(b *fakeRexBlock) {
		line := userEvent(b.Input) + "\n"
		time.AfterFunc(delay, func() {
			if f, err := os.OpenFile(record, os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
				f.WriteString(line)
				f.Close()
			}
		})
	})
}

// 提交期限只约束持授权锁的跨仓提交：同仓跨组与同组迟到但确实接收的记 SENT。
func TestShellSubmitDeadlineByRoute(t *testing.T) {
	const delay = 2 * time.Second
	for _, route := range []string{"granted", "same-repo", "same-team"} {
		t.Run(route, func(t *testing.T) {
			var e *tenv
			var a, b, body string
			key := "O1"
			switch route {
			case "granted":
				e, a, b, body, _, _ = rexGrant(t)
			case "same-repo":
				e, a = restEnv(t)
				e.rexEditState(func(st *fakeRexState) {
					st.Blocks = append(st.Blocks, &fakeRexBlock{ID: "B90", CWD: e.proj, Pid: 9000, Fg: "-zsh"})
				})
				e.rexCaller("B90")
				e.mustRun("up")
				b = newStore().sub("rex").findByAnchor("B90")
				e.mustRun("init", "--team", b)
				e.writeRestTranscript(restSession(e, b, "O1"), "")
				e.rexCaller("B91")
				body = filepath.Join(e.root, "x.md")
				writeFile(t, body, []byte("正文"))
			case "same-team":
				e, a = restEnv(t)
				b, key = a, "W1"
				body = filepath.Join(e.root, "x.md")
				writeFile(t, body, []byte("正文"))
			}
			tm, err := newStore().sub("rex").load(a)
			if err != nil {
				t.Fatal(err)
			}
			e.rexCaller(string(tm.role("O1").Pane))
			shellRecipient(e, b, key, delay)
			swap(t, &crossSubmitLimit, crossSubmitReserve+1500*time.Millisecond)
			args := []string{"send", "--team", a, "--task", "op", "--title", "派单", "--file", body, "--reply", "async"}
			if route == "same-team" {
				args = append(args, "--to", key)
			} else {
				args = append(args, "--to-team", b)
			}
			var buf syncBuf
			h := &app{stdout: &buf, stderr: &buf, root: e.repoRoot, st: newStore(), in: bufio.NewReader(strings.NewReader(""))}
			h.rt = herdr.Runtime{Stdout: &buf, Stderr: &buf}
			h.dispatch(args)
			h.unlockAll()
			want, note := "SENT", ""
			if route == "granted" {
				want, note = "UNKNOWN", "submit_timeout"
			}
			load := func(id string) *Team {
				tm, err := newStore().sub("rex").load(id)
				if err != nil {
					t.Fatal(err)
				}
				return tm
			}
			row := lastRow(filepath.Join(load(a).TaskDir, "op"), "op/O1-000")
			if row == nil {
				t.Fatal(buf.String())
			}
			eq(t, row.Delivery+" "+row.Note, want+" "+note, buf.String())
			if route != "same-team" {
				dir, err := inboxDir(load(b), false)
				if err != nil {
					t.Fatal(err)
				}
				in := inboxFind(readLedger(dir), a+":"+row.From, row.Req)
				if in == nil {
					t.Fatalf("收件箱没有记录\n%s", buf.String())
				}
				eq(t, in.Delivery, want, buf.String())
			}
		})
	}
}
