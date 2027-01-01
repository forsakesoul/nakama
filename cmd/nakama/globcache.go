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
	now func() time.Time
}

type globStore struct {
	mu      sync.Mutex
	entries map[string]globEntry
	looks   int // 测试观察实际查了几次磁盘
}

type globEntry struct {
	at    time.Time
	files []string
}

func newGlobCache() *globCache {
	return &globCache{&globStore{entries: map[string]globEntry{}}, func() time.Time { return panelNow() }}
}

// at 是固定在发起时刻的同一份缓存，给后台协程用：时钟只在界面协程读。
func (c *globCache) at(now time.Time) *globCache {
	if c == nil {
		return nil
	}
	return &globCache{c.globStore, func() time.Time { return now }}
}

// find 返回与 filepath.Glob(pattern) 相同的结果（可能旧一分钟以内）；c 为 nil 时就是它。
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
		if len(e.files) > 0 && allExist(e.files) {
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
