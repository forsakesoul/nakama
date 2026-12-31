package main

// 面板常驻、反复汇总：目录列表与解析过的小文件按文件状态复用，状态没变就只做一次 stat。

import (
	"os"
	"time"
)

// statSettle：修改时间离读取时刻太近的内容下次仍重读，时间戳粒度粗的文件系统上同一刻内的第二次写不会漏掉。
const statSettle = 2 * time.Second

type statEntry[V any] struct {
	info  os.FileInfo
	at    time.Time // 读取时刻
	value V
}

// statMemo 按路径缓存从文件或目录读出的值。由持有者串行使用。
type statMemo[V any] map[string]statEntry[V]

// get 返回 path 当前内容对应的值与它是否是新读的；path 不存在时返回 stat 的错误。
func (m statMemo[V]) get(path string, read func() V) (value V, fresh bool, err error) {
	info, err := os.Stat(path)
	if err != nil {
		delete(m, path)
		return value, true, err
	}
	old, ok := m[path]
	if ok && os.SameFile(old.info, info) && old.info.Size() == info.Size() && old.info.ModTime().Equal(info.ModTime()) &&
		old.at.Sub(info.ModTime()) > statSettle {
		return old.value, false, nil
	}
	at := time.Now()
	value = read()
	m[path] = statEntry[V]{info, at, value}
	return value, true, nil
}
