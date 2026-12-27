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
	From    string   `json:"from"`
	To      string   `json:"to"`
	Kinds   []string `json:"kinds"`
	Version string   `json:"nakama_version"`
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

// noteRejection 尽力追加一行：任何失败都忽略，不改变 send 的输出与结果。跨编组不记。
func (a *app) noteRejection(t *Team, task, from, to string, kinds []string) {
	if len(kinds) == 0 || isCross(to) || !taskNameRe.MatchString(task) {
		return
	}
	p := a.rejectionsFile()
	// 管道之类会让打开阻塞。
	if st, err := os.Lstat(p); err == nil && !st.Mode().IsRegular() {
		return
	}
	line, _ := json.Marshal(rejection{At: time.Now().UTC().Format(time.RFC3339), Runtime: a.runtimeName(), Team: t.TeamID,
		Task: task, From: from, To: to, Kinds: kinds, Version: a.localVersion()})
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	f.Write(append(line, '\n'))
	f.Close()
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
	// 清理过的同名任务是另一件事：只算最近一次清理之后的拒绝。时间同为 UTC RFC3339，可按字符串比较。
	cleaned := ""
	entries, _, err := readHistory(a.historyFile())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		unreadable()
		return
	}
	for _, e := range entries {
		if e.Runtime == a.runtimeName() && e.Team == f.Team && e.Task == task {
			cleaned = max(cleaned, e.CleanedAt)
		}
	}
	count := map[[2]string]int{}
	err = eachLine(p, func(line []byte) {
		var r rejection
		if json.Unmarshal(line, &r) != nil || r.Runtime != a.runtimeName() || r.Team != f.Team || r.Task != task || r.At < cleaned {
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
