package main

// 台账删掉后，换下成员的旧会话号无处可查，编组累计会变少。清理与移除成员前在状态根记一份本机清单。

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	memberSessionsName   = "member-sessions.jsonl"
	memberSessionsSchema = 1
)

type memberSessionLine struct {
	Schema  int    `json:"schema"`
	Runtime string `json:"runtime"`
	Team    string `json:"team"`
	Member  string `json:"member"`
	Kind    string `json:"kind"`
	Session string `json:"session"`
}

func (a *app) memberSessionsFile() string {
	return filepath.Join(a.st.base().dir, memberSessionsName)
}

// recordedSessions 返回编组各成员记过的会话；读不出时为空，坏行跳过。
func (a *app) recordedSessions(team string) map[string][]Ident {
	out := map[string][]Ident{}
	path := a.memberSessionsFile()
	if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() {
		return out
	}
	_ = eachLine(path, func(line []byte) {
		var x memberSessionLine
		if json.Unmarshal(line, &x) != nil || x.Schema != memberSessionsSchema || x.Runtime != a.runtimeName() || x.Team != team || x.Session == "" {
			return
		}
		id := Ident{Kind: x.Kind, Session: x.Session}
		if !slices.Contains(out[x.Member], id) {
			out[x.Member] = append(out[x.Member], id)
		}
	})
	return out
}

// recordSessions 记下这些成员在台账与当前身份里的会话号，已记过的不重复写。
func (a *app) recordSessions(t *Team, rows []message, keys []string) (err error) {
	seen := a.recordedSessions(t.TeamID)
	var add strings.Builder
	for _, key := range keys {
		for _, id := range a.memberSessions(t, rows, key) {
			id = Ident{Kind: id.Kind, Session: id.Session}
			if slices.Contains(seen[key], id) {
				continue
			}
			seen[key] = append(seen[key], id)
			b, err := json.Marshal(memberSessionLine{memberSessionsSchema, a.runtimeName(), t.TeamID, key, id.Kind, id.Session})
			if err != nil {
				return err
			}
			// 以换行开头：别人写坏的半行不连累本行。
			add.WriteString("\n" + string(b) + "\n")
		}
	}
	if add.Len() == 0 {
		return nil
	}
	path := a.memberSessionsFile()
	switch st, err := os.Lstat(path); {
	case err == nil && !st.Mode().IsRegular():
		return errors.New(L("成员会话清单不是普通文件；拒绝写入"))
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	if _, err := f.WriteString(add.String()); err != nil {
		return err
	}
	return f.Sync()
}

// recordTaskSessions 在删除任务目录前记下其中收发过的成员的会话号。
func (a *app) recordTaskSessions(t *Team, dir, task string) error {
	rows, _, _ := a.ledgerOf(filepath.Join(dir, ledgerName), task)
	var keys []string
	for _, m := range rows {
		keys = append(keys, m.From)
		if !isCross(m.To) {
			keys = append(keys, m.To)
		}
	}
	slices.Sort(keys)
	return a.recordSessions(t, rows, slices.Compact(keys))
}

// recordLeaving 在成员移出状态前记下其会话号；写不了只告警，不挡变更。
func (a *app) recordLeaving(t *Team, key string) {
	var rows []message
	if taskDirUsable(t) {
		dirs, _ := readDir(t.TaskDir)
		for _, d := range dirs {
			if d.IsDir() && taskNameRe.MatchString(d.Name()) {
				more, _, _ := a.ledgerOf(filepath.Join(t.TaskDir, d.Name(), ledgerName), d.Name())
				rows = append(rows, more...)
			}
		}
	}
	if err := a.recordSessions(t, rows, []string{key}); err != nil {
		a.warnf(L("记录 %s 的会话号失败，编组累计以后可能缺少它的用量：%v"), key, err)
	}
}
