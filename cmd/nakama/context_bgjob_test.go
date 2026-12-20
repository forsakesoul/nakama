package main

import (
	"encoding/json"
	"github.com/forsakesoul/nakama/internal/runtime"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// claudeFrozen 是冻结 session（转入后台前）的记录：读数远小于作业会话，用来证明读数确实跟随了作业。
const claudeFrozen = `{"type":"assistant","message":{"model":"claude-haiku-5-5","usage":{"input_tokens":4,"cache_read_input_tokens":1000,"cache_creation_input_tokens":0}}}`

type bgRec struct {
	file string
	rec  map[string]any
}

// bgBase 模拟转入后台作业：pane 进程（interactive）保留 s1 并带 parkedJobId，作业（bg）用新的 bg1。
func bgBase() []bgRec {
	return []bgRec{
		{"36456.json", map[string]any{"pid": 36456, "sessionId": "s1", "kind": "interactive", "parkedJobId": "j1"}},
		{"90104.json", map[string]any{"pid": 90104, "sessionId": "bg1", "kind": "bg", "jobId": "j1"}},
	}
}

// setupBgFixture 把 CLAUDE_CONFIG_DIR 指向临时目录，写入会话记录与两份 transcript。
func setupBgFixture(t *testing.T, recs []bgRec) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	t.Setenv("HOME", t.TempDir())
	for _, r := range recs {
		b, err := json.Marshal(r.rec)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, "sessions", r.file), b)
	}
	writeFile(t, filepath.Join(dir, "projects", "-proj", "s1.jsonl"), lines(claudeFrozen))
	writeFile(t, filepath.Join(dir, "projects", "-proj", "bg1.jsonl"), lines(claudeUsage))
	return dir
}

func bgRole() *Role {
	return &Role{Name: "dm_x_owner", Engine: "cc/haiku", Identity: &Ident{TerminalID: "term1", PaneID: "w0:p2", Kind: "claude", Session: "s1"}}
}

func TestClaudeBgSessionReadsParkedJob(t *testing.T) {
	setupBgFixture(t, bgBase())
	got, ok := claudeBgSession("s1")
	eq(t, ok, true, "转入后台作业：解析到唯一候选")
	eq(t, got, "bg1", "作业会话 id")

	a := &app{}
	a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
	r := a.contextUsage(bgRole(), runtime.Agent{})
	eq(t, r.used, 412004, "读数来自作业会话的 transcript")
	eq(t, r.bgJob, true, "读数标记 bgJob")
	eq(t, r.why, "", "无错误")
}

func TestClaudeBgSessionFallsBackWithoutUniqueEvidence(t *testing.T) {
	type tc struct {
		name string
		edit func([]bgRec) []bgRec
	}
	cases := []tc{
		{"交互记录无 parkedJobId", func(rs []bgRec) []bgRec {
			delete(rs[0].rec, "parkedJobId")
			return rs
		}},
		{"没有作业记录", func(rs []bgRec) []bgRec { return rs[:1] }},
		{"两个作业候选", func(rs []bgRec) []bgRec {
			return append(rs, bgRec{"91000.json", map[string]any{"pid": 91000, "sessionId": "bg2", "kind": "bg", "jobId": "j1"}})
		}},
		{"两个 sessionId 为 s1 的交互记录", func(rs []bgRec) []bgRec {
			return append(rs, bgRec{"36457.json", map[string]any{"pid": 36457, "sessionId": "s1", "kind": "interactive", "parkedJobId": "j2"}})
		}},
		{"交互记录 pid 与文件名不符", func(rs []bgRec) []bgRec {
			rs[0].file = "36999.json"
			return rs
		}},
		{"作业记录 pid 与文件名不符", func(rs []bgRec) []bgRec {
			rs[1].file = "90105.json"
			return rs
		}},
		{"作业 sessionId 含通配字符", func(rs []bgRec) []bgRec {
			rs[1].rec["sessionId"] = "bg*1"
			return rs
		}},
		{"作业 sessionId 为空", func(rs []bgRec) []bgRec {
			rs[1].rec["sessionId"] = ""
			return rs
		}},
		{"作业 sessionId 等于冻结 session", func(rs []bgRec) []bgRec {
			rs[1].rec["sessionId"] = "s1"
			return rs
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			recs := c.edit(bgBase())
			setupBgFixture(t, recs)
			if _, ok := claudeBgSession("s1"); ok {
				t.Fatalf("证据不唯一时不应解析作业会话")
			}
			a := &app{}
			a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
			r := a.contextUsage(bgRole(), runtime.Agent{})
			eq(t, r.used, 1004, "回退：按冻结 session 读取（input 4 + cache_read 1000）")
			eq(t, r.bgJob, false, "回退：不标记 bgJob")
		})
	}
}

// 读不到或解析不了的记录也可能是唯一的作业候选：不能跳过它，只能整体回退冻结 session。
// 目录名为 .json 的条目可以稳定地让 ReadFile 失败（不依赖权限位，root 下同样成立）。
func TestClaudeBgSessionFailsClosedOnBadRecord(t *testing.T) {
	bad := map[string]func(t *testing.T, dir string){
		"记录不可读": func(t *testing.T, dir string) {
			if err := os.MkdirAll(filepath.Join(dir, "sessions", "91001.json"), 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"记录 JSON 损坏": func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "sessions", "91002.json"), []byte("{not json"))
		},
	}
	for name, mk := range bad {
		t.Run(name, func(t *testing.T) {
			dir := setupBgFixture(t, bgBase())
			mk(t, dir)
			if _, ok := claudeBgSession("s1"); ok {
				t.Fatalf("存在读不到或损坏的记录时不应解析作业会话")
			}
			a := &app{}
			a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
			r := a.contextUsage(bgRole(), runtime.Agent{})
			eq(t, r.used, 1004, "整体回退：按冻结 session 读取")
			eq(t, r.bgJob, false, "整体回退：不标记 bgJob")
		})
	}
}

func TestAutoCompactDisabledForClaudeBgJob(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("NAKAMA_LONG_TASK_DIR", "")
	cwd := t.TempDir()

	got, dirs := autoCompactState(&Role{Engine: "cc/haiku"}, "owner", cwd, "herdr", true, true)
	eq(t, got, " auto_compact=disabled(claude_bg_job)", "作业会话：disabled 并注明原因")
	eq(t, len(dirs), 0, "作业会话不展开候选集")

	got, _ = autoCompactState(&Role{Engine: "cc/haiku"}, "owner", cwd, "herdr", false, true)
	eq(t, got, " auto_compact=disabled(other_terminal)", "其他终端仍优先于 bgJob")

	got, _ = autoCompactState(&Role{Engine: "cc/haiku"}, "owner", cwd, "herdr", true, false)
	if strings.Contains(got, "claude_bg_job") {
		t.Fatalf("未转入后台作业时不应标 claude_bg_job：%s", got)
	}
}
