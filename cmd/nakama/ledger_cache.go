package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
)

// 面板一次重算要读同一份台账很多遍：按路径存解析结果，文件没变就复用。只有面板启用，一次性命令每次都读盘。
// 返回的行各处共用：要改某一行先复制整行，经指针改 Target、Sender、Fields 也要先复制。
var ledgerCache atomic.Pointer[parsedLedgers]

// ledgerCacheMax 是缓存里原始台账的总字节上限。
const ledgerCacheMax = 8 << 20

type parsedLedgers struct {
	mu     sync.Mutex
	m      map[string]*parsedLedger
	size   int64
	tick   uint64
	parses atomic.Int64
}

type parsedLedger struct {
	stamp   fileStamp
	rows    []message
	problem ledgerProblem
	used    uint64
}

// fileStamp 全部相同才认为文件没变。ctime 不能由用户改回，等长重写后改回 mtime 也看得出。
type fileStamp struct {
	dev, ino           uint64
	size, mtime, ctime int64
}

func newLedgerCache() *parsedLedgers { return &parsedLedgers{m: map[string]*parsedLedger{}} }

// ledgerHook 供用例在读的两端换文件。
var ledgerHook = func(stage string) {}

// read 每次都真的打开文件：读不了就不能给旧内容。前后两次 Stat 与读取用同一个描述符。
func (c *parsedLedgers) read(path string) ([]message, ledgerProblem) {
	// O_NONBLOCK：路径被换成管道时不在打开上卡住。
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		c.forget(path)
		return nil, ledgerProblem{Unreadable: !errors.Is(err, os.ErrNotExist)}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		c.forget(path)
		return parseLedger(path)
	}
	before, usable := stampOf(info)
	c.mu.Lock()
	if e := c.m[path]; usable && e != nil && e.stamp == before {
		c.tick++
		e.used = c.tick
		rows, problem := e.rows, e.problem
		c.mu.Unlock()
		return rows, problem
	}
	c.mu.Unlock()
	c.parses.Add(1)
	ledgerHook("opened")
	data, err := io.ReadAll(f)
	ledgerHook("read")
	rows, problem := parseRows(data)
	problem.Unreadable = err != nil
	// 多处共用同一份：封住容量，append 不会写进缓存。
	rows = slices.Clip(rows)
	var after fileStamp
	if info, err = f.Stat(); err == nil {
		after, _ = stampOf(info)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drop(path)
	// 读的前后不一致，这次的结果只用不存。
	if !usable || err != nil || problem.Unreadable || before != after || after.size > ledgerCacheMax {
		return rows, problem
	}
	c.tick++
	c.m[path] = &parsedLedger{stamp: after, rows: rows, problem: problem, used: c.tick}
	c.size += after.size
	for c.size > ledgerCacheMax {
		oldest := ""
		for p, e := range c.m {
			if oldest == "" || e.used < c.m[oldest].used {
				oldest = p
			}
		}
		c.drop(oldest)
	}
	return rows, problem
}

func (c *parsedLedgers) forget(path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drop(path)
}

// drop 要求持有锁。
func (c *parsedLedgers) drop(path string) {
	if e := c.m[path]; e != nil {
		c.size -= e.stamp.size
		delete(c.m, path)
	}
}

// keep 丢掉不在这些任务目录下、或文件已经没了的台账。
func (c *parsedLedgers) keep(taskDirs map[string]bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for path := range c.m {
		if _, err := os.Stat(path); err != nil || !taskDirs[filepath.Dir(filepath.Dir(path))] {
			c.drop(path)
		}
	}
}
