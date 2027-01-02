package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// repoImage 是建好的仓库在内存里的副本：git init 和首次提交是许多用例里最费时的准备，
// 内容固定，每个进程建一次，之后按文件写给各用例。
type repoImage struct {
	once  sync.Once
	files []repoFile
	head  string
}

type repoFile struct {
	path string
	mode fs.FileMode
	data []byte
}

// into 把仓库写进 dst，返回 build 给出的值。
func (r *repoImage) into(t *testing.T, dst string, build func(dir string) string) string {
	t.Helper()
	r.once.Do(func() {
		dir, err := os.MkdirTemp("", "nakama-repo")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		head := build(dir)
		var files []repoFile
		err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || p == dir {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			f := repoFile{path: p[len(dir)+1:], mode: info.Mode()}
			if !d.IsDir() {
				if f.data, err = os.ReadFile(p); err != nil {
					return err
				}
			}
			files = append(files, f)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		r.files, r.head = files, head
	})
	if r.files == nil {
		t.Fatal("模板仓库没建成")
	}
	for _, f := range r.files {
		p := filepath.Join(dst, f.path)
		var err error
		if f.mode.IsDir() {
			err = os.MkdirAll(p, 0o755)
		} else {
			err = os.WriteFile(p, f.data, f.mode.Perm())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return r.head
}
