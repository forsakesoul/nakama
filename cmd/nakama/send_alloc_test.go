package main

import (
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func allocSetup(t *testing.T) (e *tenv, sub string, send func() (bool, string)) {
	t.Helper()
	e, id, body := sendSetup(t, false)
	repo, base := snapRepo(t)
	index := filepath.Join(e.root, "index.md")
	os.WriteFile(index, []byte("```nakama-acceptance\n"+indexLine("gate", "local", repo, base)+"\n```\n"), 0o644)
	e.mustRun("send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "派单", "--file", index, "--reply", "async", "--set", "handoff=h1")
	sub = filepath.Join(realPath(e.proj), ".nakama", id, "op")
	send = func() (bool, string) {
		return e.run("send", "--team", id, "--from", "O1", "--task", "op", "--to", "W1", "--title", "补充", "--file", body)
	}
	return e, sub, send
}

// 最大号的正文被删后不能复用请求号：否则台账里原交接那一行被覆盖，验收要求跟着消失。
func TestSendNeverReusesDeletedNumber(t *testing.T) {
	e, sub, send := allocSetup(t)
	if ok, out := send(); !ok {
		t.Fatal(out)
	} else {
		has(t, out, "req=op/O1-001", "正常取号不变")
	}
	os.Remove(filepath.Join(sub, "O1-000.md"))
	os.Remove(filepath.Join(sub, "O1-001.md"))
	ok, out := send()
	if !ok {
		t.Fatal(out)
	}
	has(t, out, "req=op/O1-002", "取台账里用过的号之后")
	_, report := e.run("accept", "--team", e.teamID(), "--task", "op", "--strict")
	has(t, report, "body_unreadable", "丢失的正文照旧报缺口")
}

func TestSendAllocationSources(t *testing.T) {
	for name, tc := range map[string]struct {
		lines []string
		want  string
	}{
		"只登记没送达":    {[]string{`{"req":"op/O1-007","from":"O1","to":"W1","delivery":"NOT_SENT"}`}, "req=op/O1-008"},
		"坏行里认得出的号":  {[]string{`{"req":"op/O1-012","from":"O1","to":`}, "req=op/O1-013"},
		"坏行里认不出的忽略": {[]string{`{"req":"op/O1-0`, `garbage`}, "req=op/O1-001"},
		"别的实例与别的任务": {[]string{`{"req":"op/W1-030"}`, `{"req":"other/O1-040"}`, `xx op/O11-050`}, "req=op/O1-001"},
		"好行里提到的号不算": {[]string{`{"req":"op/W1-000","title":"见 op/O1-099","fields":{"responds_to":"op/O1-098"}}`}, "req=op/O1-001"},
	} {
		t.Run(name, func(t *testing.T) {
			_, sub, send := allocSetup(t)
			f, err := os.OpenFile(filepath.Join(sub, ledgerName), os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range tc.lines {
				f.WriteString(line + "\n")
			}
			f.Close()
			ok, out := send()
			if !ok {
				t.Fatal(out)
			}
			has(t, out, tc.want, name)
		})
	}
}

func TestSendRefusesWhenNumbersUnknown(t *testing.T) {
	bodies := func(sub string) int {
		m, _ := filepath.Glob(filepath.Join(sub, "*.md"))
		return len(m)
	}
	t.Run("台账读不出", func(t *testing.T) {
		_, sub, send := allocSetup(t)
		path := filepath.Join(sub, ledgerName)
		os.Chmod(path, 0o200)
		t.Cleanup(func() { os.Chmod(path, 0o600) })
		if _, err := os.ReadFile(path); err == nil {
			t.Skip("当前用户不受文件权限限制")
		}
		ok, out := send()
		if ok {
			t.Fatal("应拒绝：" + out)
		}
		has(t, out, "台账读取失败，未分配请求号", "原因")
		eq(t, bodies(sub), 1, "不写消息文件")
	})
	t.Run("目录读不出", func(t *testing.T) {
		_, sub, send := allocSetup(t)
		os.Chmod(sub, 0o300)
		t.Cleanup(func() { os.Chmod(sub, 0o700) })
		if _, err := os.ReadDir(sub); err == nil {
			t.Skip("当前用户不受目录权限限制")
		}
		ok, out := send()
		os.Chmod(sub, 0o700)
		if ok {
			t.Fatal("应拒绝：" + out)
		}
		has(t, out, "任务目录读取失败，未分配请求号", "原因")
		eq(t, bodies(sub), 1, "不写消息文件")
	})
}

// 序号逼近 int 上限时拒绝，不回绕成非法请求号。
func TestSendRefusesAtSequenceLimit(t *testing.T) {
	last := math.MaxInt - seqRetries
	for name, tc := range map[string]struct {
		seq  string
		want string // 空表示拒绝
	}{
		"上限内":     {strconv.Itoa(last), "req=op/O1-" + strconv.Itoa(last+1)},
		"越过上限":    {strconv.Itoa(last + 1), ""},
		"int 最大值": {strconv.Itoa(math.MaxInt), ""},
		"解析溢出":    {"99999999999999999999", ""},
	} {
		for _, where := range []string{"台账", "目录"} {
			t.Run(where+name, func(t *testing.T) {
				_, sub, send := allocSetup(t)
				if where == "目录" {
					os.WriteFile(filepath.Join(sub, "O1-"+tc.seq+".md"), []byte("x"), 0o600)
				} else {
					f, err := os.OpenFile(filepath.Join(sub, ledgerName), os.O_APPEND|os.O_WRONLY, 0o600)
					if err != nil {
						t.Fatal(err)
					}
					f.WriteString(`{"req":"op/O1-` + tc.seq + `","from":"O1","to":"W1","delivery":"NOT_SENT"}` + "\n")
					f.Close()
				}
				before, _ := filepath.Glob(filepath.Join(sub, "*.md"))
				ok, out := send()
				if tc.want != "" {
					if !ok {
						t.Fatal(out)
					}
					has(t, out, tc.want, "分配")
					return
				}
				if ok {
					t.Fatal("应拒绝：" + out)
				}
				has(t, out, "请求序号已到上限", "原因")
				after, _ := filepath.Glob(filepath.Join(sub, "*.md"))
				eq(t, len(after), len(before), "不写文件")
			})
		}
	}
}

func TestCrossTeamSendNeverReusesDeletedNumber(t *testing.T) {
	e, a, b, body := crossSetup(t)
	t.Setenv("HERDR_PANE_ID", ownerPane(t, a))
	send := func() (bool, string) {
		return e.run("send", "--team", a, "--task", "op", "--to-team", b, "--title", "同步", "--file", body)
	}
	ok, out := send()
	if !ok {
		t.Fatal(out)
	}
	sub := filepath.Join(mustLoad(t, a).TaskDir, "op")
	os.Remove(filepath.Join(sub, "O1-000.md"))
	_, out = send()
	has(t, out, "req=op/O1-001", "跨编组同样不复用")
	path := filepath.Join(sub, ledgerName)
	os.Chmod(path, 0o200)
	t.Cleanup(func() { os.Chmod(path, 0o600) })
	if _, err := os.ReadFile(path); err == nil {
		return
	}
	ok, out = send()
	if ok {
		t.Fatal("应拒绝：" + out)
	}
	has(t, out, "台账读取失败", "跨编组同样拒绝")
}
