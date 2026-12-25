package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

// status 文本输出是对外约定：stdout、stderr 与两者交错顺序逐字固定。更新须有意为之：NAKAMA_UPDATE_GOLDEN=1。
var (
	goldenHex = regexp.MustCompile(`\b[0-9a-f]{64}\b`)
	// 任务目录字节数随临时目录路径长度变化（台账里记绝对路径）。
	goldenSize = regexp.MustCompile(`size=[0-9.]+[BKMG]`)
)

func goldenRun(e *tenv, stdout, stderr *syncBuf, args ...string) {
	a := &app{stdout: stdout, stderr: stderr, root: e.repoRoot, st: newStore()}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	defer a.unlockAll()
	if err := a.dispatch(args); err != nil {
		a.errf("%s", "exit=1")
	}
}

func golden(t *testing.T, e *tenv, name string, ids []string, args ...string) {
	t.Helper()
	exe, _ := os.Executable()
	real, _ := filepath.EvalSymlinks(e.root)
	exeReal, _ := filepath.EvalSymlinks(exe)
	pairs := []string{exeReal, "$EXE", exe, "$EXE", real, "$ROOT", e.root, "$ROOT", e.repoRoot, "$REPO"}
	for i, id := range ids {
		pairs = append(pairs, id, "$TEAM"+string(rune('A'+i)))
	}
	norm := func(s string) string {
		s = goldenSize.ReplaceAllString(strings.NewReplacer(pairs...).Replace(s), "size=$$SIZE")
		return goldenHex.ReplaceAllString(s, "$$SHA")
	}
	var out, errb, merged syncBuf
	freshTranscripts(t, e)
	goldenRun(e, &out, &errb, args...)
	freshTranscripts(t, e)
	goldenRun(e, &merged, &merged, args...)
	for ext, got := range map[string]string{"out": out.String(), "err": errb.String(), "merged": merged.String()} {
		p := filepath.Join("testdata", "status", name+"."+ext)
		got = norm(got)
		if os.Getenv("NAKAMA_UPDATE_GOLDEN") != "" {
			os.MkdirAll(filepath.Dir(p), 0o755)
			if err := os.WriteFile(p, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Fatalf("%s.%s 与 golden 不一致\n--- got ---\n%s\n--- want ---\n%s", name, ext, got, want)
		}
	}
}

// freshTranscripts 让 idle=0m、stalled=0m 不随测试本身跑了多久而变：两者都从记录的修改时间起算。
func freshTranscripts(t *testing.T, e *tenv) {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(e.root, ".claude/projects/*/*.jsonl"))
	more, _ := filepath.Glob(filepath.Join(e.root, "claude/projects/*/*.jsonl"))
	files = append(files, more...)
	now := time.Now()
	for _, p := range files {
		if err := os.Chtimes(p, now, now); err != nil {
			t.Fatal(err)
		}
	}
}

func goldenSession(t *testing.T, e *tenv, rn, sess string) {
	t.Helper()
	p := e.str("roles", rn, "pane")
	e.rowDel("@" + p)
	e.rowSet(e.str("roles", rn, "name"), p, e.str("roles", rn, "identity", "terminal_id"), "claude", sess)
	e.stateSet(func(m map[string]any) {
		m["roles"].(map[string]any)[rn].(map[string]any)["identity"].(map[string]any)["session"] = sess
	})
	writeFile(t, filepath.Join(e.root, ".claude/projects/-proj", sess+".jsonl"), lines(claudeUsage))
}

func TestStatusGoldenEmpty(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	golden(t, e, "empty", nil, "status")
}

func TestStatusGolden(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	old := stallThreshold
	stallThreshold = 0
	t.Cleanup(func() { stallThreshold = old })
	e.mustRun("up", "--worker", "cc", "--advisor", "cc")
	id := e.teamID()
	ids := []string{id}
	e.mustRun("init", "--team", id)
	golden(t, e, "healthy", ids, "status", "--team", id)
	golden(t, e, "healthy_all", ids, "status")
	golden(t, e, "repo", ids, "status", "--repo", "--team", id)

	goldenSession(t, e, "A1", "sess-a1")
	goldenSession(t, e, "W1", "sess-w1")
	t.Setenv("HERDR_PANE_ID", e.str("roles", "A1", "pane"))
	golden(t, e, "own_over", ids, "status", "--team", id)
	t.Setenv("HERDR_PANE_ID", "")

	row := func(task string, m message) { writeLedgerRow(t, e, id, task, m) }
	at := stallAt(0)
	async := map[string]string{"reply": "async", "handoff": "h1"}
	row("op", message{At: at, Req: "op/O1-000", From: "O1", To: "A1", Title: "派单：停滞", Delivery: "SENT", Fields: async})
	row("op", message{At: at, Req: "op/O1-001", From: "O1", To: "W1", Title: "派单：阻塞", Delivery: "SENT", Fields: async})
	row("op", message{At: at, Req: "op/W1-000", From: "W1", To: "O1", Title: "阻塞：环境", Delivery: "SENT",
		Fields: map[string]string{"status": "BLOCKED", "responds_to": "op/O1-001", "handoff": "h1"}})
	row("op", message{At: at, Req: "op/O1-002", From: "O1", To: "W1", Title: "派单：未送达", Delivery: "NOT_SENT", Fields: async})
	row("op", message{At: at, Req: "op/O1-003", From: "O1", To: "W1", Title: "派单：不明", Delivery: "UNKNOWN", Fields: async})
	golden(t, e, "items", ids, "status", "--team", id)
	golden(t, e, "items_repo", ids, "status", "--repo", "--team", id)

	mark := filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "handoffs", id+".pending.json")
	writeFile(t, mark, []byte(`{"sha256":"x","bytes":1,"team_rev":1}`))
	e.stateSet(func(m map[string]any) {
		m["pending"] = map[string]any{"op_id": "1", "role": "W1", "step": "prompt", "delivery": "UNKNOWN"}
		m["retired"] = []any{map[string]any{"role": "worker", "name": "gone", "pane": "w0:p77", "engine": "cc", "instance": 2, "at": at, "op": "drop"}}
	})
	golden(t, e, "pending", ids, "status", "--team", id)
	os.Remove(mark)

	tm, err := newStore().load(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(tm.TaskDir); err != nil {
		t.Fatal(err)
	}
	golden(t, e, "missing_dir", ids, "status", "--team", id)

	p := e.str("roles", "W1", "pane")
	e.rowSet(e.str("roles", "W1", "name"), p, "term_other", "claude", "sess-w1")
	golden(t, e, "candidate", ids, "status", "--team", id)

	// 损坏的状态文件只报该项。
	writeFile(t, newStore().file("zzz-broken"), []byte("{broken"))
	golden(t, e, "corrupt", ids, "status")
}

func TestStatusGoldenInbox(t *testing.T) {
	e, a, b, body := crossSetup(t)
	ids := []string{a, b}
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	e.mustRun("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步：进度", "--file", body)
	t.Setenv("HERDR_PANE_ID", "")
	golden(t, e, "cross_from", ids, "status", "--team", a)
	golden(t, e, "cross_to", ids, "status", "--team", b)
}

func TestStatusGoldenRexResumable(t *testing.T) {
	e, id := rexUpInit(t)
	e.rexRestart()
	golden(t, e, "rex_resumable", []string{id}, "status", "--team", id)
}
