package main

// 常驻面板的记录文件查找缓存。filepath.Glob 会读遍几千个项目目录里的全部条目；文件名确定时只列出目录再逐个 stat，
// 找到的记住，找不到的一分钟后再找。只给定期刷新用；动作前的复核仍走完整查找。

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const globRetry = time.Minute

type globCache struct {
	*globStore
	now    func() time.Time
	maxAge time.Duration // 非零：找到的结果最多用这么久
}

type globStore struct {
	mu      sync.Mutex
	entries map[string]globEntry
	looks   int // 测试观察实际查了几次磁盘

	sessMu sync.Mutex
	sess   map[string]sessSeen
}

// sessSeen 是一份会话登记上次读到的内容。
type sessSeen struct {
	stat os.FileInfo
	rec  claudeSessRec
}

type globEntry struct {
	at    time.Time
	files []string
}

func newGlobCache() *globCache {
	return &globCache{globStore: &globStore{entries: map[string]globEntry{}}, now: func() time.Time { return panelNow() }}
}

// at 是固定在发起时刻的同一份缓存，给后台协程用：时钟只在界面协程读。
func (c *globCache) at(now time.Time) *globCache {
	if c == nil {
		return nil
	}
	return &globCache{c.globStore, func() time.Time { return now }, c.maxAge}
}

// within 是同一份缓存，但找到的结果超过 d 就重查：认得出后来出现的同名文件。
func (c *globCache) within(d time.Duration) *globCache {
	if c == nil {
		return nil
	}
	return &globCache{c.globStore, c.now, d}
}

// bgSession 与 claudeBgSession 相同；面板用时，大小、修改时间和文件都没变的登记不再读。
// c 为 nil（投递、登记、补投等动作）时每次读盘。
func (c *globCache) bgSession(s string) (string, bool) {
	if c == nil {
		return claudeBgSession(s)
	}
	c.sessMu.Lock()
	defer c.sessMu.Unlock()
	return claudeBgSessionWith(s, func(path string) (claudeSessRec, bool) {
		// 先取状态再读：读的途中又改写时，下次对不上，重读。
		st, err := os.Stat(path)
		if err != nil {
			return claudeSessRec{}, false
		}
		if e, ok := c.sess[path]; ok && e.stat.Size() == st.Size() && e.stat.ModTime().Equal(st.ModTime()) && os.SameFile(e.stat, st) {
			return e.rec, true
		}
		rec, ok := readClaudeSessRec(path)
		if !ok {
			delete(c.sess, path)
			return rec, false
		}
		if c.sess == nil || len(c.sess) >= tailCacheMax*4 {
			c.sess = map[string]sessSeen{}
		}
		c.sess[path] = sessSeen{st, rec}
		return rec, true
	})
}

// find 返回与 filepath.Glob(pattern) 相同的结果，c 为 nil 时就是它。缓存的结果可能是旧的：找到的文件还在就一直沿用
// （后来出现的同名文件要用 within 才认得出），找不到的一分钟后再找。
func (c *globCache) find(pattern string) []string {
	if c == nil {
		files, _ := filepath.Glob(pattern)
		return files
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if e, ok := c.entries[pattern]; ok {
		if len(e.files) == 0 && now.Sub(e.at) < globRetry {
			return nil
		}
		if len(e.files) > 0 && (c.maxAge == 0 || now.Sub(e.at) < c.maxAge) && allExist(e.files) {
			return e.files
		}
	}
	c.looks++
	files := lookFiles(pattern)
	c.entries[pattern] = globEntry{now, files}
	return files
}

func lookFiles(pattern string) (out []string) {
	dir, base := filepath.Split(pattern)
	if strings.ContainsAny(base, "*?[") {
		out, _ = filepath.Glob(pattern)
		return out
	}
	dirs, _ := filepath.Glob(filepath.Clean(dir))
	for _, d := range dirs {
		if path := filepath.Join(d, base); allExist([]string{path}) {
			out = append(out, path)
		}
	}
	return out
}

func allExist(paths []string) bool {
	for _, p := range paths {
		if _, err := os.Lstat(p); err != nil {
			return false
		}
	}
	return true
}
