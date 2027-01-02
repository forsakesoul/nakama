package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
)

// 面板一次重算要读同一份台账很多遍：按路径存解析结果，内容没变就省掉解析。只有面板启用，一次性命令每次都读盘。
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
	sum     [sha256.Size]byte
	size    int64
	rows    []message
	problem ledgerProblem
	used    uint64
}

func newLedgerCache() *parsedLedgers { return &parsedLedgers{m: map[string]*parsedLedger{}} }

// ledgerHook 供用例在读的中途改文件。
var ledgerHook = func(stage string) {}

// ledgerOpening 让测试数台账被打开几次。
var ledgerOpening = func(string) {}

// openLedger 非阻塞打开，只认普通文件（跟随链接）：路径是管道时不在打开和读上卡住。
func openLedger(path string) (*os.File, error) {
	ledgerOpening(path)
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("not a regular file")
	}
	if err != nil {
		f.Close()
		// 打开之后的错误不能让调用方当成“台账还没建”，即使它包着 ENOENT。
		return nil, fmt.Errorf("ledger: %v", err)
	}
	return f, nil
}

// read 每次都读一遍内容：时间和大小看不出共享映射的写入，也读不了的文件不能给旧内容。
func (c *parsedLedgers) read(path string) ([]message, ledgerProblem) {
	failed := func(unreadable bool) ([]message, ledgerProblem) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.drop(path)
		return nil, ledgerProblem{Unreadable: unreadable}
	}
	f, err := openLedger(path)
	if err != nil {
		return failed(!errors.Is(err, os.ErrNotExist))
	}
	defer f.Close()
	ledgerHook("opened")
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return failed(true)
	}
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	c.mu.Lock()
	if e := c.m[path]; e != nil && e.sum == sum {
		c.tick++
		e.used = c.tick
		rows, problem := e.rows, e.problem
		c.mu.Unlock()
		return rows, problem
	}
	c.mu.Unlock()
	c.parses.Add(1)
	ledgerHook("hashed")
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return failed(true)
	}
	data, err := readLedgerBytes(f)
	if err != nil {
		return failed(true)
	}
	ledgerHook("read")
	rows, problem := parseRows(data)
	// 多处共用同一份：封住容量，append 不会写进缓存。
	rows = slices.Clip(rows)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drop(path)
	size := int64(len(data))
	if size > ledgerCacheMax {
		return rows, problem
	}
	c.tick++
	// 摘要从这次解析的字节算，两遍之间文件变了也不会张冠李戴。
	c.m[path] = &parsedLedger{sum: sha256.Sum256(data), size: size, rows: rows, problem: problem, used: c.tick}
	c.size += size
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

// cachedOwnedLedger 在缓存已有这份台账、且每一行都属于该任务时返回缓存的行，结果与 readOwnedLedger 一样；
// 缓存里没有的不装进去，免得总量超过上限时来回解析。
func cachedOwnedLedger(path, task string) ([]message, bool) {
	c := ledgerCache.Load()
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	held := c.m[path] != nil
	c.mu.Unlock()
	if !held {
		return nil, false
	}
	rows, problem := c.read(path)
	if problem.Unreadable || problem.BadLines > 0 || slices.ContainsFunc(rows, func(m message) bool { return ledgerRowFault(task, m) != "" }) {
		return nil, false
	}
	return rows, true
}

// drop 要求持有锁。
func (c *parsedLedgers) drop(path string) {
	if e := c.m[path]; e != nil {
		c.size -= e.size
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
