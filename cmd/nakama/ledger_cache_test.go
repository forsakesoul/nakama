package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func useLedgerCache(t *testing.T) *parsedLedgers {
	c := newLedgerCache()
	ledgerCache.Store(c)
	t.Cleanup(func() { ledgerCache.Store(nil) })
	return c
}

func ledgerLine(req, title string) string {
	return fmt.Sprintf(`{"req":%q,"from":"O1","to":"W1","title":%q,"delivery":"SENT"}`+"\n", req, title)
}

// 每个场景只让一项比对不同（大小、修改时间、文件号），下一次读都要看到新内容。
func TestLedgerCacheSeesEveryChange(t *testing.T) {
	c := useLedgerCache(t)
	sub := t.TempDir()
	path := filepath.Join(sub, ledgerName)
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	write := func(p, data string, mod time.Time) {
		writeFile(t, p, []byte(data))
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	titles := func() string {
		var out []string
		for _, m := range readLedger(sub) {
			out = append(out, m.Title)
		}
		return strings.Join(out, ",")
	}
	parses := func(want int64, what string) {
		t.Helper()
		eq(t, c.parses.Load(), want, what)
	}
	first := ledgerLine("op/O1-001", "aa")
	write(path, first, at)
	eq(t, titles(), "aa", "首次读")
	eq(t, titles(), "aa", "没变")
	parses(1, "没变不重读")

	write(path, first+ledgerLine("op/O1-002", "bb"), at)
	eq(t, titles(), "aa,bb", "只有大小变了")
	write(path, first+ledgerLine("op/O1-002", "cc"), at.Add(time.Second))
	eq(t, titles(), "aa,cc", "只有修改时间变了")
	next := filepath.Join(sub, "next")
	write(next, first+ledgerLine("op/O1-002", "dd"), at.Add(time.Second))
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
	eq(t, titles(), "aa,dd", "只有文件号变了")

	other := filepath.Join(sub, "other")
	write(other, first+ledgerLine("op/O1-002", "ee"), at.Add(time.Second))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	eq(t, titles(), "", "删除后")
	if err := os.Symlink(other, path); err != nil {
		t.Fatal(err)
	}
	eq(t, titles(), "aa,ee", "换成符号链接")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	write(path, first, at)
	eq(t, titles(), "aa", "删除后重建")
}

// 大小、mtime 都没变的重写，不可读，和读到一半路径换走又换回，都不能给出旧内容。
func TestLedgerCacheNeverServesStale(t *testing.T) {
	useLedgerCache(t)
	sub := t.TempDir()
	path := filepath.Join(sub, ledgerName)
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	write := func(p, title string) {
		writeFile(t, p, []byte(ledgerLine("op/O1-001", title)))
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	title := func() string {
		rows, problem := readLedgerChecked(sub)
		if problem.Unreadable {
			return "读不出"
		}
		return rows[0].Title
	}
	write(path, "aa")
	eq(t, title(), "aa", "首次读")
	time.Sleep(20 * time.Millisecond) // Linux 的 ctime 按时钟滴答走
	write(path, "bb")
	eq(t, title(), "bb", "等长重写并改回 mtime")

	if os.Getuid() != 0 {
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		eq(t, title(), "读不出", "chmod 000")
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatal(err)
		}
		eq(t, title(), "bb", "恢复后")
	}

	a, b := filepath.Join(sub, "a"), filepath.Join(sub, "b")
	write(a, "cc")
	write(b, "dd")
	point := func(target string) {
		os.Remove(path)
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
	point(a)
	swap(t, &ledgerHook, func(stage string) {
		if stage == "opened" {
			point(b)
		} else {
			point(a)
		}
	})
	eq(t, title(), "cc", "读的是打开的那一个")
	ledgerHook = func(string) {}
	eq(t, title(), "cc", "别的内容没有记到它名下")

	write(path+".new", "ee")
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	ledgerHook = func(stage string) {
		if stage == "read" {
			ledgerHook = func(string) {}
			writeFile(t, path, []byte(ledgerLine("op/O1-001", "ff")))
		}
	}
	eq(t, title(), "ee", "读到的是写之前的")
	eq(t, title(), "ff", "读的过程中变了，上一次的结果没有存")
}

func TestFileStampComparesEveryField(t *testing.T) {
	base := fileStamp{1, 2, 3, 4, 5}
	for name, other := range map[string]fileStamp{"dev": {9, 2, 3, 4, 5}, "ino": {1, 9, 3, 4, 5}, "size": {1, 2, 9, 4, 5}, "mtime": {1, 2, 3, 9, 5}, "ctime": {1, 2, 3, 4, 9}} {
		eq(t, base == other, false, name)
	}
	path := filepath.Join(t.TempDir(), "f")
	writeFile(t, path, []byte("abc"))
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := stampOf(info)
	eq(t, ok && got.ino != 0 && got.size == 3 && got.mtime != 0 && got.ctime != 0, true, "各项都取到了")
}

// 收起判定走同一个读台账入口，开关缓存结论一致。
func TestRestBlockerSameWithLedgerCache(t *testing.T) {
	h := hookSetup(t)
	h.send()
	team := mustLoad(t, h.id)
	path := filepath.Join(team.TaskDir, "op", ledgerName)
	a := (&unsureEnv{hookEnv: h}).spawnApp(&[][]string{})
	verdict := func() string {
		if err := a.restTeamBlocker(team); err != nil {
			return err.Error()
		}
		return "可收起"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	states := []func(){
		func() {},
		func() { writeFile(t, path, []byte(strings.Repeat(" ", len(data)-1)+"\n")) },
		func() { writeFile(t, path, data) },
		func() {
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
		},
		func() {
			if err := os.Chmod(path, 0o600); err != nil {
				t.Fatal(err)
			}
		},
	}
	var plain []string
	for _, change := range states {
		change()
		plain = append(plain, verdict())
	}
	useLedgerCache(t)
	verdict()
	for i, change := range states {
		change()
		eq(t, verdict(), plain[i], fmt.Sprint("第几步 ", i))
		eq(t, verdict(), plain[i], fmt.Sprint("再读一次 ", i))
	}
}

func TestLedgerCacheSharedRowsAndBounds(t *testing.T) {
	c := useLedgerCache(t)
	root := t.TempDir()
	sub := func(i, size int) string {
		dir := filepath.Join(root, fmt.Sprint("team", i), "op")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, ledgerName), []byte(ledgerLine("op/O1-001", strings.Repeat("x", size))))
		return dir
	}
	small := sub(0, 1)
	writeFile(t, filepath.Join(small, ledgerName), []byte(strings.Repeat(ledgerLine("op/O1-001", "x"), 3)))
	readLedger(small)
	mine := append(readLedger(small), message{Req: "mine"})
	_ = append(readLedger(small), message{Req: "theirs"})
	eq(t, mine[3].Req, "mine", "各自 append 互不覆盖")

	a, b, d := sub(1, 3<<20), sub(2, 3<<20), sub(3, 3<<20)
	readLedger(a)
	readLedger(b)
	readLedger(a)
	readLedger(d)
	eq(t, c.size <= ledgerCacheMax, true, "不超过上限")
	has := func(dir string) bool { return c.m[filepath.Join(dir, ledgerName)] != nil }
	eq(t, has(a) && !has(b) && has(d), true, "淘汰最久没用的")

	c.keep(map[string]bool{filepath.Dir(a): true})
	eq(t, has(a) && !has(d) && !has(small), true, "编组不在了就丢掉")
	eq(t, c.size, c.m[filepath.Join(a, ledgerName)].stamp.size, "大小跟着减")
}

func TestLedgerCacheConcurrent(t *testing.T) {
	useLedgerCache(t)
	sub := t.TempDir()
	a := &app{stderr: &syncBuf{}}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 50 {
				rows := readLedger(sub)
				_ = slices.Clone(rows)
				if i%10 == 0 {
					if err := a.appendLedger(sub, message{Req: "op/O1-001"}); err != nil {
						t.Error(err)
					}
				}
			}
		}()
	}
	wg.Wait()
	eq(t, len(readLedger(sub)), 20, "写完都看得到")
}

// 台账没变时，面板重算一次不解析台账。
func TestPanelRecomputeReusesLedgers(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	c := useLedgerCache(t)
	p.load()
	r := p.rows[p.sel.key]
	again := func() {
		computeLocal(p.localApp(r.key.runtime), r.key.id, *r.live, slices.Clone(r.live.view.Members))
	}
	again()
	before := c.parses.Load()
	again()
	eq(t, c.parses.Load()-before, int64(0), "解析次数")
}
