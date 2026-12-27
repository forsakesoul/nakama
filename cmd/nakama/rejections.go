package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// send 拒绝记录：只存时间、编组、任务、收发成员键、种类与版本，供 report --findings 与历史小结在本机读。
const rejectionsName = "rejections.jsonl"

type rejection struct {
	At      string   `json:"at"`
	Runtime string   `json:"runtime"`
	Team    string   `json:"team"`
	Task    string   `json:"task"`
	From    string   `json:"from,omitempty"`
	To      string   `json:"to,omitempty"`
	Kinds   []string `json:"kinds,omitempty"`
	Cleaned bool     `json:"cleaned,omitempty"` // 任务目录在此删除：之前的拒绝不再属于同名任务
	Version string   `json:"nakama_version,omitempty"`
}

func (a *app) rejectionsFile() string { return filepath.Join(a.st.base().dir, rejectionsName) }

// blockKinds 从 checkSendBlocks 各条的固定前缀得出种类。
func blockKinds(errs []string) []string {
	var out []string
	for _, e := range errs {
		for _, k := range []string{"evidence", "acceptance", "declaration"} {
			if strings.HasPrefix(e, "[nakama-"+k+"]") && !slices.Contains(out, k) {
				out = append(out, k)
			}
		}
	}
	return out
}

// appendRejection 追加一行。非普通文件不写：管道之类会让打开阻塞。
func (a *app) appendRejection(r rejection, flag int) error {
	p := a.rejectionsFile()
	switch st, err := os.Lstat(p); {
	case err == nil && !st.Mode().IsRegular():
		return nil
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return err
	}
	r.At, r.Runtime = time.Now().UTC().Format(time.RFC3339), a.runtimeName()
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if r.Cleaned {
		line = append([]byte{'\n'}, line...) // 上次没写完的半行不能连累分界
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY|flag, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(append(line, '\n'))
	return errors.Join(werr, f.Close())
}

// noteRejection 尽力追加一行：任何失败都忽略，不改变 send 的输出与结果。跨编组不记。
func (a *app) noteRejection(t *Team, task, from, to string, kinds []string) {
	if len(kinds) == 0 || isCross(to) || !taskNameRe.MatchString(task) {
		return
	}
	_ = a.appendRejection(rejection{Team: t.TeamID, Task: task, From: from, To: to, Kinds: kinds, Version: a.localVersion()}, os.O_CREATE)
}

// noteCleaned 在任务目录删除后留下分界；从没记过拒绝时不建文件。
func (a *app) noteCleaned(t *Team, task string) {
	if err := a.appendRejection(rejection{Team: t.TeamID, Task: task, Cleaned: true}, 0); err != nil && !errors.Is(err, fs.ErrNotExist) {
		a.warnf(L("清理标记写入失败，同名新任务的问题清单可能带上旧的拒绝记录：%v"), err)
	}
}

func (f *taskFindings) readRejections(a *app, task string) {
	p := a.rejectionsFile()
	st, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	// 读不到与“没有记录”分开：历史行里写 null。
	unreadable := func() {
		f.rejected = nil
		f.Errors = append(f.Errors, reportError{Code: "rejections_unreadable"})
	}
	if err != nil || !st.Mode().IsRegular() {
		unreadable()
		return
	}
	count := map[[2]string]int{}
	err = eachLine(p, func(line []byte) {
		var r rejection
		if json.Unmarshal(line, &r) != nil || r.Runtime != a.runtimeName() || r.Team != f.Team || r.Task != task {
			return
		}
		// 按文件顺序：清理标记之前的属于已删除的同名任务。
		if r.Cleaned {
			clear(f.rejected)
			clear(count)
			return
		}
		for _, k := range r.Kinds {
			f.rejected[k]++
			count[[2]string{r.From, k}]++
		}
	})
	if err != nil {
		unreadable()
		return
	}
	for key, n := range count {
		if n >= 2 {
			f.Rejections = append(f.Rejections, findingRejection{Member: key[0], Kind: key[1], Count: n})
		}
	}
	slices.SortFunc(f.Rejections, func(x, y findingRejection) int {
		return strings.Compare(x.Member+"\x00"+x.Kind, y.Member+"\x00"+y.Kind)
	})
}
