package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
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

// 追加、改写、替换、删除重建、换成链接，下一次读都要看到新内容。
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

// 大小、mtime 都没变的重写，不可读，和读到一半文件变了，都不能给出旧内容。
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
	during := func(at, title string) {
		ledgerHook = func(stage string) {
			if stage == at {
				ledgerHook = func(string) {}
				writeFile(t, path, []byte(ledgerLine("op/O1-001", title)))
			}
		}
	}
	during("read", "ff")
	eq(t, title(), "ee", "读到的是写之前的")
	eq(t, title(), "ff", "读完才写的，下一次看得到")
	writeFile(t, path, []byte(ledgerLine("op/O1-001", "gg")))
	during("hashed", "hh")
	eq(t, title(), "hh", "两遍之间写的")
	writeFile(t, path, []byte(ledgerLine("op/O1-001", "gg")))
	eq(t, title(), "gg", "存的摘要对应实际解析的内容")
}

// 共享映射写入时大小和时间都可能不变。
func TestLedgerCacheSeesSharedMapping(t *testing.T) {
	h := hookSetup(t)
	team := mustLoad(t, h.id)
	sub := filepath.Join(team.TaskDir, "op")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	const size = 400
	f, err := os.OpenFile(filepath.Join(sub, ledgerName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Repeat(" ", size-1) + "\n"); err != nil {
		t.Fatal(err)
	}
	data, err := syscall.Mmap(int(f.Fd()), 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Munmap(data)
	put := func(row string) { copy(data, row+strings.Repeat(" ", size-1-len(row))+"\n") }
	put("") // 先写一次，时间在建缓存之前就更新过
	c := useLedgerCache(t)
	a := (&unsureEnv{hookEnv: h}).spawnApp(&[][]string{})
	eq(t, a.restTeamBlocker(team), nil, "没有待办")
	put(`{"req":"op/O1-000","from":"O1","to":"W1","delivery":"SENT","fields":{"reply":"async"}}`)
	eq(t, len(readLedger(sub)), 1, "马上读到新内容")
	err = a.restTeamBlocker(team)
	eq(t, err != nil && strings.Contains(err.Error(), "op/O1-000"), true, fmt.Sprint("拒绝收起：", err))
	eq(t, c.parses.Load(), int64(2), "内容变了才重新解析")
}

func TestLedgerPipeDoesNotBlock(t *testing.T) {
	dir := t.TempDir()
	pipe := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	direct, linked := filepath.Join(dir, "direct"), filepath.Join(dir, "linked")
	for _, d := range []string{direct, linked} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(direct, ledgerName), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(pipe, filepath.Join(linked, ledgerName)); err != nil {
		t.Fatal(err)
	}
	read := func(what, sub string) {
		done := make(chan ledgerProblem, 1)
		go func() {
			_, p := readLedgerChecked(sub)
			done <- p
		}()
		select {
		case p := <-done:
			eq(t, p.Unreadable, true, what)
		case <-time.After(5 * time.Second):
			t.Fatal(what + "：卡住了")
		}
	}
	for _, cached := range []bool{false, true} {
		if cached {
			useLedgerCache(t)
		}
		read(fmt.Sprint("管道 缓存=", cached), direct)
		read(fmt.Sprint("指向管道的链接 缓存=", cached), linked)
	}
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
	eq(t, c.size, c.m[filepath.Join(a, ledgerName)].size, "大小跟着减")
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

// 台账没变时，面板重算一次不解析台账，每份只读一遍；下一次计算重新读。
func TestPanelRecomputeReusesLedgers(t *testing.T) {
	_, _, p, _ := panelRexEnv(t)
	// 不带需要先探锁的消息：那种会在看完锁之后再读一遍。
	for _, task := range []string{"op", "op2"} {
		sub := filepath.Join(p.rows[p.sel.key].live.view.team.TaskDir, task)
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		writeLedgerRowTo(t, sub, message{Req: task + "/O1-001", From: "O1", To: "W1", Title: "x", Delivery: "SENT", At: stallAt(0), Fields: map[string]string{"reply": "async"}})
	}
	c := useLedgerCache(t)
	p.load()
	r := p.rows[p.sel.key]
	again := func() {
		computeLocal(p.localApp(r.key.runtime), r.key.id, *r.live, slices.Clone(r.live.view.Members))
	}
	again()
	eq(t, len(c.m), 2, "前置：读到的台账")
	before, opened := c.parses.Load(), 0
	swap(t, &ledgerHook, func(stage string) {
		if stage == "opened" {
			opened++
		}
	})
	again()
	eq(t, c.parses.Load()-before, int64(0), "解析次数")
	eq(t, opened, len(c.m), "每份台账读一遍")
	again()
	eq(t, opened, 2*len(c.m), "下一次计算重新读")
	eq(t, c.parses.Load(), int64(len(c.m)), "每份台账只解析一次")
}
