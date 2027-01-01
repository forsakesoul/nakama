package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// usageBoundary 是续读前核对的边界长度：同一路径被原地改写时靠它发现。
const (
	usageBoundary     = 64
	usageReleaseAfter = 32 << 20
)

// usageFile 缓存一个记录文件里已解析的事件。事件只追加、不改写，读取方拿切片头即可；
// 归属、合并与计价每次从事件重算，从不缓存累计结果。
type usageFile struct {
	mu     sync.Mutex
	parsed *parsedTranscript
	info   os.FileInfo
	offset int64 // 已解析到的最后一个完整行之后
	edge   []byte
	mark   string    // agy：读取时库与 -wal 的状态
	readAt time.Time // agy：上次起 sqlite3 的时间
	// fails 是这个文件内容没变时连续读不成的次数。
	fails     int
	failMark  string
	failRound int64 // 最近一次计入 fails 的汇总：一次汇总会读同一个文件好几遍，只算一次
}

// 读不成的记录请面板稍后再算；内容没变时连续失败这么多次就停到它下次变化。
const usageReadTries = 5

type usageCache struct {
	mu    sync.Mutex
	files map[string]*usageFile
	limit chan struct{}
	read  atomic.Int64 // 上次归还内存以来读过的字节
	// unsettled 数读失败与推迟重读的次数：期间算出的结果不缓存。deferred 是本次汇总有推迟，面板稍后再算。
	unsettled atomic.Int64
	deferred  atomic.Bool
	round     atomic.Int64 // 第几次汇总
	agyEvery  time.Duration
}

// begin 开始一次汇总。
func (c *usageCache) begin() {
	c.deferred.Store(false)
	c.round.Add(1)
}

func newUsageCache() *usageCache {
	return &usageCache{files: map[string]*usageFile{}, limit: make(chan struct{}, transcriptReaders)}
}

func (c *usageCache) entry(path string) *usageFile {
	c.mu.Lock()
	defer c.mu.Unlock()
	f := c.files[path]
	if f == nil {
		f = &usageFile{}
		c.files[path] = f
	}
	return f
}

// load 返回文件当前内容解析出的事件快照。末尾没有换行的半行只用于本次，下次重读。
func (c *usageCache) load(ctx context.Context, kind, path string) (*parsedTranscript, error) {
	select {
	case c.limit <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-c.limit }()
	// 两个分支同时就绪时 select 随机选，且没有新内容时不进读取循环：这里再查一次取消。
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f := c.entry(path)
	f.mu.Lock()
	defer f.mu.Unlock()
	if kind == "agy" {
		return c.loadAgy(ctx, f, path)
	}
	p, err := c.read1(ctx, f, kind, path)
	if errors.Is(err, errRewritten) {
		p, err = c.read1(ctx, f, kind, path)
	}
	// 这次没读成：用它算出的结果不缓存，下次重读。
	if err == nil {
		f.fails = 0
		return p, nil
	}
	mark := ""
	if info, serr := os.Stat(path); serr == nil {
		mark = fmt.Sprint(info.Size(), info.ModTime().UnixNano())
	}
	c.failed(ctx, f, mark)
	return p, err
}

// failed 记一次读不成：结果不缓存，并请面板稍后再算；内容没变时最多连续 usageReadTries 次汇总。
func (c *usageCache) failed(ctx context.Context, f *usageFile, mark string) {
	c.unsettled.Add(1)
	if mark != f.failMark {
		f.fails, f.failMark = 0, mark
	}
	if round := c.round.Load(); f.fails == 0 || f.failRound != round {
		f.fails, f.failRound = f.fails+1, round
	}
	if f.fails < usageReadTries && ctx.Err() == nil {
		c.deferred.Store(true)
	}
}

// errRewritten：读的过程中文件被原地改写，读到的可能新旧混合。
var errRewritten = errors.New("transcript rewritten while reading")

// read1 续读一遍记录文件；返回 errRewritten 时缓存已清空。调用方持有 f.mu。
func (c *usageCache) read1(ctx context.Context, f *usageFile, kind, path string) (*parsedTranscript, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !f.continues(file, info, kind) {
		f.parsed = &parsedTranscript{kind: kind, path: path, wantTalks: true}
		f.offset, f.edge = 0, nil
	}
	f.info = info
	// 没有新内容时不分配读取器。
	if info.Size() == f.offset {
		out := *f.parsed
		return &out, nil
	}
	if _, err := file.Seek(f.offset, io.SeekStart); err != nil {
		return nil, err
	}
	r := bufio.NewReaderSize(file, 1<<16)
	// 行缓冲整个文件复用（解析结果不引用它）：逐行另分配时十几 MB 的行让首次读取多分配数 GB。
	var buf, scan []byte
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) && kind == "claude" {
			var long longLine
			if long, scan, err = skimClaude(r, line, scan); err != nil && !errors.Is(err, io.EOF) {
				return nil, err
			}
			c.read.Add(int64(long.size))
			if !long.needed {
				// 不用解析的行只记行数与续读位置；半行下次重读。
				if err != nil {
					if serr := shrunk(file, info); serr != nil {
						f.parsed = nil
						return nil, serr
					}
					out := *f.parsed
					return &out, nil
				}
				f.parsed.lines++
				f.offset += int64(long.size)
				f.edge = keepTail(f.edge, long.tail)
				continue
			}
			buf = slices.Grow(buf[:0], long.size)[:long.size]
			_, rerr := file.ReadAt(buf, f.offset)
			if rerr != nil && !errors.Is(rerr, io.EOF) {
				return nil, rerr
			}
			if rerr != nil || !bytes.HasSuffix(buf, long.tail) || bytes.IndexByte(buf[:len(buf)-1], '\n') >= 0 {
				f.parsed = nil
				return nil, errRewritten
			}
			line = buf
		} else {
			if errors.Is(err, bufio.ErrBufferFull) {
				buf = append(buf[:0], line...)
				for errors.Is(err, bufio.ErrBufferFull) {
					line, err = r.ReadSlice('\n')
					buf = append(buf, line...)
				}
				line = buf
			}
			if err != nil && !errors.Is(err, io.EOF) {
				return nil, err
			}
			c.read.Add(int64(len(line)))
		}
		if err != nil {
			if serr := shrunk(file, info); serr != nil {
				f.parsed = nil
				return nil, serr
			}
			snapshot := *f.parsed
			if len(line) > 0 {
				// 切片可能与缓存共用底层数组：先截断容量，半行的事件才不会写进缓存。
				snapshot.claude = slices.Clip(snapshot.claude)
				snapshot.codex = slices.Clip(snapshot.codex)
				snapshot.talks = slices.Clip(snapshot.talks)
				snapshot.legacyTalks = slices.Clip(snapshot.legacyTalks)
				snapshot.feed(line)
			}
			return &snapshot, nil
		}
		f.parsed.feed(line)
		f.offset += int64(len(line))
		f.edge = keepTail(f.edge, line)
	}
}

// shrunk 在文件比开始读时短了、或读不到现在的大小时返回错误：这次读到的不可信。
func shrunk(file *os.File, before os.FileInfo) error {
	now, err := file.Stat()
	if err == nil && now.Size() < before.Size() {
		return errRewritten
	}
	return err
}

type longLine struct {
	size   int
	needed bool
	tail   []byte // 末尾 usageBoundary 字节
}

// longMarks 与 feed 里各解析入口的预筛条件一一对应。
var longMarks = [...][]byte{[]byte(`"usage"`), []byte(`"assistant"`), []byte(`"queued_command"`), []byte(`"attachment"`), []byte(`"user"`), []byte(`"toolUseResult"`)}

// skimClaude 分块扫过一个超过读缓冲的行，不攒整行：这类行多是用不到的工具结果与请求存档。
// first 是已读到的开头；scan 供下次复用。
func skimClaude(r *bufio.Reader, first, scan []byte) (longLine, []byte, error) {
	const overlap = 32 // 不短于最长的标记
	blob := bytes.HasPrefix(first, requestBlob)
	marks := longMarks[:]
	if blob {
		marks = marks[:2] // 只扫 usage 与 assistant
	}
	var seen [len(longMarks)]bool
	var long longLine
	scan = scan[:0]
	part, err := first, error(bufio.ErrBufferFull)
	for {
		long.size += len(part)
		long.tail = keepTail(long.tail, part)
		scan = append(scan, part...)
		for i, mark := range marks {
			seen[i] = seen[i] || bytes.Contains(scan, mark)
		}
		scan = scan[:copy(scan, scan[max(len(scan)-overlap, 0):])]
		if !errors.Is(err, bufio.ErrBufferFull) {
			break
		}
		part, err = r.ReadSlice('\n')
	}
	usage, assistant, queued, attachment, user, result := seen[0], seen[1], seen[2], seen[3], seen[4], seen[5]
	if blob {
		// 命中两个标记的照常解析：写到一半的请求存档后面可能接着下一行。
		long.needed = usage && assistant || !bytes.HasSuffix(bytes.TrimRight(long.tail, "\r\n"), []byte("}"))
	} else {
		long.needed = usage && assistant || queued && attachment || user && !result
	}
	return long, scan, err
}

// loadAgy 在库与 -wal 都没变时复用上次结果，否则整库重读：回退、替换与序号缺口都不必另行判断。
// 读失败时返回上次读到的内容（没有则 nil）和原因。agyEvery 非零时限制一直在变的库的重读频率。
func (c *usageCache) loadAgy(ctx context.Context, f *usageFile, path string) (*parsedTranscript, error) {
	mark := agyState(path)
	if f.parsed != nil && f.parsed.kind != "agy" {
		f.parsed = nil
	}
	var err error
	switch {
	case f.parsed != nil && f.mark == mark:
	case f.parsed != nil && c.agyEvery > 0 && !agyIdle(path) && panelNow().Sub(f.readAt) < c.agyEvery:
		c.deferred.Store(true)
		c.unsettled.Add(1)
	default:
		var p *parsedTranscript
		f.readAt = panelNow()
		if p, err = readAgy(ctx, path); err == nil {
			f.parsed, f.mark, f.fails = p, mark, 0
		} else {
			c.failed(ctx, f, mark)
		}
	}
	if f.parsed == nil {
		return nil, err
	}
	out := *f.parsed
	return &out, err
}

// release 在读过大量记录（首次汇总）后把空闲内存还给系统：面板整天常驻，解析时的峰值不该一直占着。
func (c *usageCache) release() {
	if c.read.Load() > usageReleaseAfter {
		c.read.Store(0)
		debug.FreeOSMemory()
	}
}

// keepTail 返回 edge+line 的末尾 usageBoundary 字节。只拷贝末尾：整行追加会让缓冲按最长的行（可达十几 MB）一直占着。
func keepTail(edge, line []byte) []byte {
	if len(line) >= usageBoundary {
		return append(edge[:0], line[len(line)-usageBoundary:]...)
	}
	if drop := len(edge) + len(line) - usageBoundary; drop > 0 {
		edge = edge[:copy(edge, edge[drop:])]
	}
	return append(edge, line...)
}

// continues：仍是同一个文件、没有变短、已解析部分的末尾没变。
func (f *usageFile) continues(file *os.File, info os.FileInfo, kind string) bool {
	if f.parsed == nil || f.parsed.kind != kind || !os.SameFile(f.info, info) || info.Size() < f.offset {
		return false
	}
	// 大小没变而修改时间变了：可能整篇改写，末尾却碰巧相同。
	if info.Size() == f.info.Size() && !info.ModTime().Equal(f.info.ModTime()) {
		return false
	}
	have := make([]byte, len(f.edge))
	_, err := file.ReadAt(have, f.offset-int64(len(f.edge)))
	return err == nil && bytes.Equal(have, f.edge)
}

// reader 是给 report 归并路径用的读取函数。
func (c *usageCache) reader(ctx context.Context) func(string, string, timeRange) transcriptRead {
	return func(kind, path string, w timeRange) transcriptRead {
		p, err := c.load(ctx, kind, path)
		if p == nil {
			return transcriptRead{failed: true, why: usageWhy(err)}
		}
		out := p.usage(w)
		if err != nil {
			out.why = usageWhy(err)
		}
		return out
	}
}

var farFuture = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
