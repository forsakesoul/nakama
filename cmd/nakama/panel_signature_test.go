package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/herdr"
)

// 只有带本组 ID 的授权记录进指纹：别的编组改授权不重读，也不查询。
func TestPanelIgnoresUnrelatedGrants(t *testing.T) {
	c := newCostEnv(t)
	p := c.p
	k := p.sel.key
	r := p.rows[k]
	c.settle(t)
	dir := filepath.Join(p.a.st.sub(k.runtime).dir, grantsDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p.probe()
	before, id := p.signature(r), safeName(k.id)
	replace := func(name, data string) {
		tmp := filepath.Join(dir, "tmp")
		writeFile(t, tmp, []byte(data))
		if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"other1__other2.json", "other1__other2.json", "other__x" + id + ".json", id + "x__other.json"} {
		replace(name, "{}"+name)
		p.probe()
		eq(t, p.signature(r), before, "无关授权 "+name)
		eq(t, r.relocal || r.want, false, "没有待办 "+name)
	}
	p.inquire(panelNow(), false)
	eq(t, c.total(), 0, "查询数")

	for _, name := range []string{id + "__zz.json", "aa__" + id + ".json"} {
		old := p.signature(r)
		replace(name, "{}")
		created := p.signature(r)
		eq(t, created != old, true, "本组授权新建 "+name)
		replace(name, `{"v":1}`)
		eq(t, p.signature(r) != created, true, "本组授权替换 "+name)
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
		eq(t, p.signature(r), old, "删掉后指纹跟着变回 "+name)
	}
}

// 整组采集进行中遇到本地变化：不追加整组采集，采完在本地补算；状态文件变化仍整组采集。
func TestPanelLocalChangeDuringCollect(t *testing.T) {
	for name, settle := range map[string]func(g *grantEnv){
		"收件箱收到 DONE": func(g *grantEnv) {
			g.as(g.b).mustRun("send", "--team", g.b, "--task", "tb", "--to-team", g.a, "--responds-to", "old/O1-000", "--status", "DONE", "--title", "完成：x", "--file", g.body)
		},
		"授权撤销": func(g *grantEnv) { g.revoke(g.a, g.b) },
	} {
		t.Run(name, func(t *testing.T) {
			g := grantSetup(t)
			g.grant(g.a, g.b)
			ok, out := g.send(g.a, g.b, "old")
			eq(t, ok, true, out)
			team := mustLoad(t, g.a)
			rows := readLedger(filepath.Join(team.TaskDir, "old"))
			later, err := json.Marshal(message{Req: "new/O1-000", From: ownerKey, To: "W1", Delivery: "SENT",
				At: rowTimes(rows)[len(rows)].Add(time.Minute).Format(time.RFC3339), Fields: map[string]string{}})
			eq(t, err, nil, "台账行")
			writeFile(t, filepath.Join(team.TaskDir, "new", ledgerName), append(later, '\n'))
			g.as(g.a)
			a := &app{stdout: io.Discard, stderr: io.Discard, st: newStore(), root: g.repoRoot}
			a.rt = herdr.Runtime{Stdout: io.Discard, Stderr: io.Discard}
			p := newPanel(a)
			p.reload()
			k := panelKey{"herdr", g.a}
			r := p.rows[k]
			p.sel = panelSel{key: k}
			p.load()
			p.probe()
			// 别的组先采完，之后队列里只会是本组的。
			p.inquire(panelNow(), false)
			(&costEnv{p: p}).quiesce(t)
			waiting := func() bool {
				for _, task := range r.live.view.Tasks {
					for _, it := range task.Items {
						if it.Req == "old/O1-000" && it.State == "WAITING" {
							return true
						}
					}
				}
				return false
			}
			eq(t, waiting(), true, "前置：还在等对方")

			p.queue(k)
			collected := p.runJob(<-p.jobs) // 在变化之前读完，结果还没交回
			settle(g)
			g.as(g.a)
			p.probe()
			p.takeStats()
			p.inquire(panelNow(), false)
			eq(t, r.want, false, "不升级成整组采集")
			p.apply(collected)
			p.inquire(panelNow().Add(time.Minute), false)
			eq(t, len(p.jobs), 0, "没有追加查询")
			(&costEnv{p: p}).quiesce(t)
			eq(t, waiting(), false, "本地补算跟上")
			eq(t, r.disk.task, "new", "当前任务跟上")

			p.queue(k)
			collected = p.runJob(<-p.jobs)
			writeFile(t, newStore().file(g.a), append(mustRead(t, newStore().file(g.a)), '\n'))
			p.probe()
			eq(t, r.want && r.why == "state", true, "状态文件变了仍整组采集")
			p.apply(collected)
		})
	}
}

// 还没采到过结果的行，行为不变。
func TestPanelLocalChangeDuringFirstCollect(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	r := p.rows[p.sel.key]
	r.live, r.inflight, r.relocal = nil, true, true
	defer func() { r.inflight = false }() // 手工设的采集没有结果可等，收尾不用等它
	p.inquire(panelNow(), false)
	eq(t, r.want && r.why == "ledger" && !r.relocal, true, "照旧排整组采集")
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// 面板主线程读编组不起 git；撤销只看授权记录也换得走。
func TestPanelDiskLoadRunsNoGit(t *testing.T) {
	g := grantSetup(t)
	g.grant(g.a, g.b)
	ok, out := g.send(g.a, g.b, "old")
	eq(t, ok, true, out)
	team := mustLoad(t, g.a)
	rows := readLedger(filepath.Join(team.TaskDir, "old"))
	later, err := json.Marshal(message{Req: "new/O1-000", From: ownerKey, To: "W1", Delivery: "SENT",
		At: rowTimes(rows)[len(rows)].Add(time.Minute).Format(time.RFC3339), Fields: map[string]string{}})
	eq(t, err, nil, "台账行")
	writeFile(t, filepath.Join(team.TaskDir, "new", ledgerName), append(later, '\n'))

	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	writeFile(t, filepath.Join(bin, "git"), []byte("#!/bin/sh\necho \"$@\" >> '"+calls+"'\nexit 1\n"))
	if err := os.Chmod(filepath.Join(bin, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	// 命令行读得到 git，结果应与面板一致；它在换掉 PATH 之前跑。
	want := "old"
	load := func() (task string) {
		eq(t, (&app{st: newStore(), stdout: io.Discard, stderr: io.Discard}).currentTask(mustLoad(t, g.a)), want, "命令行")
		path := os.Getenv("PATH")
		t.Setenv("PATH", bin+string(os.PathListSeparator)+path)
		defer t.Setenv("PATH", path)
		d := loadPanelDisk(newStore(), g.a)
		_, err := os.Stat(calls)
		eq(t, os.IsNotExist(err), true, "没有起 git")
		return d.task
	}
	eq(t, load(), "old", "还在等对方")
	g.revoke(g.a, g.b)
	want = "new"
	eq(t, load(), "new", "撤销后换走")
	g.grant(g.a, g.b)
	eq(t, load(), "new", "撤销后重新授权，旧请求不复活")

	ok, out = g.send(g.a, g.b, "old")
	eq(t, ok, true, out)
	want = "old"
	eq(t, load(), "old", "新授权下的请求还在等")
	g.mustRun("project", "unlink", g.proj, g.dirs[g.b])
	want = "new"
	eq(t, load(), "new", "unlink 后换走")
}

// 解除关联只改 unlinks.json，不改授权记录；读不出与恢复也算变化。
func TestPanelSignatureSeesUnlink(t *testing.T) {
	g := grantSetup(t)
	g.grant(g.a, g.b)
	p := &panel{a: &app{st: newStore()}}
	r := &panelRow{key: panelKey{"herdr", g.a}, disk: panelDisk{team: mustLoad(t, g.a)}}
	before := p.signature(r)
	g.mustRun("project", "unlink", g.proj, g.dirs[g.b])
	unlinked := p.signature(r)
	eq(t, unlinked != before, true, "unlink")
	path := filepath.Join(projectsDir(), unlinksName)
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	unreadable := p.signature(r)
	eq(t, unreadable != unlinked, true, "读不出")
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	eq(t, p.signature(r), unlinked, "恢复")
}
