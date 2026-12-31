package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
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
}

type usageCache struct {
	mu    sync.Mutex
	files map[string]*usageFile
	limit chan struct{}
	read  atomic.Int64 // 上次归还内存以来读过的字节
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
	var buf []byte
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		buf = buf[:0]
		var line []byte
		for {
			part, err := r.ReadSlice('\n')
			if errors.Is(err, bufio.ErrBufferFull) {
				buf = append(buf, part...)
				continue
			}
			if err != nil && !errors.Is(err, io.EOF) {
				return nil, err
			}
			line = part
			if len(buf) > 0 {
				buf = append(buf, part...)
				line = buf
			}
			c.read.Add(int64(len(line)))
			if err == nil {
				break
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
		if err != nil {
			return transcriptRead{failed: true}
		}
		return p.usage(w)
	}
}

var farFuture = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
