package main

// 接回整组要先新建 session（Herdr 是 workspace），再把它记进编组。两步之间进程中断时，靠 reopen/<编组>.session 里的记录对账，不重复建。

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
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

// panelReopenMark 按行存放；只有首行的是 0.2.27 写下的记录。workspace 与 terminal 只有 Herdr 记。
type panelReopenMark struct{ label, pane, workspace, terminal string }

// pending 返回上次没走完的记录；没有则为零值。
func (i panelReopenIntent) pending() (panelReopenMark, error) {
	b, err := os.ReadFile(i.path)
	if errors.Is(err, fs.ErrNotExist) {
		return panelReopenMark{}, nil
	}
	f := append(strings.Split(string(b), "\n"), "", "", "")
	return panelReopenMark{f[0], f[1], f[2], f[3]}, err
}

func (i panelReopenIntent) record(m panelReopenMark) error {
	return writeAtomic(i.path, []byte(strings.TrimRight(strings.Join([]string{m.label, m.pane, m.workspace, m.terminal}, "\n"), "\n")))
}

// adoptedBy：记录的 pane 已是编组锚点。Herdr 的 pane ID 会复用，workspace 与 terminal 也要一致。
func (m panelReopenMark) adoptedBy(t *Team) bool {
	return m.pane != "" && t.Anchor.PaneID == m.pane &&
		(m.workspace == "" || t.Anchor.WorkspaceID == m.workspace && t.Anchor.TerminalID == m.terminal)
}

func (i panelReopenIntent) clear() error {
	if err := os.Remove(i.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
