package main

// 接回整组要先新建 session，再把它记进编组。两步之间进程中断时，靠 reopen/<编组>.session 里记下的名字对账，不重复建。

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// lockPanelReopen 独占一个编组的接回过程；ok 为 false 表示另一处正持有。
// 锁单独放固定文件：意图文件经改名原子写入，会换掉 inode。
func lockPanelReopen(dir, id string) (release func(), ok bool, err error) {
	d := filepath.Join(dir, "reopen")
	if err := mkdirSecure(d); err != nil {
		return nil, false, err
	}
	f, err := os.OpenFile(filepath.Join(d, safeName(id)+".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, false, err
	}
	if !flockWithin(f, 0) {
		f.Close()
		return nil, false, nil
	}
	return func() { f.Close() }, true, nil
}

type panelReopenIntent struct{ path string }

func newPanelReopenIntent(dir, id string) panelReopenIntent {
	return panelReopenIntent{filepath.Join(dir, "reopen", safeName(id)+".session")}
}

// pending 返回上次没走完的 session 名；没有则为空。
func (i panelReopenIntent) pending() (string, error) {
	b, err := os.ReadFile(i.path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return string(b), err
}

func (i panelReopenIntent) record(label string) error { return writeAtomic(i.path, []byte(label)) }

func (i panelReopenIntent) clear() error {
	if err := os.Remove(i.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
