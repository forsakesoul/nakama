package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const transcriptReaders = 4

// memberSessions 是一个成员键用过的全部会话：台账各行的 sender/target 与当前冻结身份；claude 另加转入后台作业的会话。
func memberSessions(t *Team, rows []message, key string) []Ident {
	var out []Ident
	seen := map[[2]string]bool{}
	add := func(id *Ident) {
		if id == nil || id.Session == "" || seen[[2]string{id.Kind, id.Session}] {
			return
		}
		seen[[2]string{id.Kind, id.Session}] = true
		out = append(out, *id)
	}
	for _, m := range rows {
		if m.From == key {
			add(m.Sender)
		}
		if m.To == key {
			add(m.Target)
		}
	}
	if r := t.role(key); r != nil {
		add(r.Identity)
	}
	for _, id := range slices.Clone(out) {
		if id.Kind != "claude" {
			continue
		}
		if bg, ok := claudeBgSession(id.Session); ok {
			add(&Ident{Kind: "claude", Session: bg})
		}
	}
	return out
}

// sessionFiles 返回一个会话的记录文件；main 为假表示主记录缺失（用量只能是下限）。
func sessionFiles(id Ident) (files []string, main bool) {
	if id.Kind != "claude" {
		if path, _, why := sessionTranscript(id.Kind, id.Session); why == "" {
			files, main = []string{path}, true
		}
		return files, main
	}
	if strings.ContainsAny(id.Session, `/\*?[`) {
		return nil, false
	}
	root := os.Getenv("CLAUDE_CONFIG_DIR")
	if root == "" {
		root = filepath.Join(os.Getenv("HOME"), ".claude")
	}
	// 同一会话可能在多个项目目录下都有记录：全部读取，消息按 id 去重。
	files, _ = filepath.Glob(filepath.Join(root, "projects", "*", id.Session+".jsonl"))
	main = len(files) > 0
	dirs, _ := filepath.Glob(filepath.Join(root, "projects", "*", id.Session, "subagents"))
	for _, d := range dirs {
		_ = filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
			if err == nil && !e.IsDir() && strings.HasSuffix(p, ".jsonl") {
				files = append(files, p)
			}
			return nil
		})
	}
	return files, main
}

type transcriptRead struct {
	claude map[string]tokenUsage // message.id → 用量
	codex  tokenUsage
	events int // codex 用量事件数（含时段外）
	bad    int
	failed bool
}

// eachLine 逐行读取，不设行长上限：记录里有十几 MB 的行。
func eachLine(path string, f func([]byte)) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	r := bufio.NewReaderSize(file, 1<<16)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			f(line)
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

type timeRange struct{ from, to time.Time } // [from, to)

func (w timeRange) has(s string) bool {
	ts, err := time.Parse(time.RFC3339Nano, s)
	return err == nil && !ts.Before(w.from) && ts.Before(w.to)
}

func maxUsage(a, b tokenUsage) tokenUsage {
	return tokenUsage{max(a.Input, b.Input), max(a.CacheRead, b.CacheRead), max(a.CacheWrite, b.CacheWrite), max(a.Output, b.Output)}
}

func (u *tokenUsage) add(v tokenUsage) {
	u.Input += v.Input
	u.CacheRead += v.CacheRead
	u.CacheWrite += v.CacheWrite
	u.Output += v.Output
}

func readClaudeUsage(path string, w timeRange) transcriptRead {
	out := transcriptRead{claude: map[string]tokenUsage{}}
	n := 0
	err := eachLine(path, func(line []byte) {
		n++
		if !bytes.Contains(line, []byte(`"usage"`)) || !bytes.Contains(line, []byte(`"assistant"`)) {
			return
		}
		var row struct {
			Type      string `json:"type"`
			Timestamp string `json:"timestamp"`
			Message   struct {
				ID    string `json:"id"`
				Model string `json:"model"`
				Usage *struct {
					Input  int64 `json:"input_tokens"`
					Read   int64 `json:"cache_read_input_tokens"`
					Create int64 `json:"cache_creation_input_tokens"`
					Output int64 `json:"output_tokens"`
				} `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &row) != nil {
			out.bad++
			return
		}
		u := row.Message.Usage
		if row.Type != "assistant" || u == nil || row.Message.Model == "<synthetic>" || !w.has(row.Timestamp) {
			return
		}
		key := row.Message.ID
		if key == "" {
			key = fmt.Sprintf("%s:%d", path, n)
		}
		out.claude[key] = maxUsage(out.claude[key], tokenUsage{u.Input, u.Read, u.Create, u.Output})
	})
	out.failed = err != nil
	return out
}

type codexTotals struct {
	Input  int64 `json:"input_tokens"`
	Cached int64 `json:"cached_input_tokens"`
	Write  int64 `json:"cache_write_input_tokens"`
	Output int64 `json:"output_tokens"`
}

func (c codexTotals) less(p codexTotals) bool {
	return c.Input < p.Input || c.Cached < p.Cached || c.Write < p.Write || c.Output < p.Output
}

// 累计值相邻求差；文件里没有更早的事件（含继承累计值的分叉会话）或累计值回退时，用该事件自己的 last_token_usage。
func readCodexUsage(path string, w timeRange) transcriptRead {
	var out transcriptRead
	var prev *codexTotals
	err := eachLine(path, func(line []byte) {
		if !bytes.Contains(line, []byte(`"token_count"`)) {
			return
		}
		var row struct {
			Type      string `json:"type"`
			Timestamp string `json:"timestamp"`
			Payload   struct {
				Type string `json:"type"`
				Info *struct {
					Total *codexTotals `json:"total_token_usage"`
					Last  codexTotals  `json:"last_token_usage"`
				} `json:"info"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &row) != nil {
			out.bad++
			return
		}
		info := row.Payload.Info
		if row.Type != "event_msg" || row.Payload.Type != "token_count" || info == nil || info.Total == nil {
			return
		}
		out.events++
		total := *info.Total
		if w.has(row.Timestamp) {
			d := info.Last
			if prev != nil && !total.less(*prev) {
				d = codexTotals{total.Input - prev.Input, total.Cached - prev.Cached, total.Write - prev.Write, total.Output - prev.Output}
			}
			out.codex.add(tokenUsage{Input: max(d.Input-d.Cached, 0), CacheRead: max(d.Cached, 0), CacheWrite: max(d.Write, 0), Output: max(d.Output, 0)})
		}
		prev = &total
	})
	out.failed = err != nil
	return out
}

// reportTokens 填各成员的用量；证明不了的给 null 与稳定原因码，只缺一部分时给下限。
func (a *app) reportTokens(t *Team, rows []message, keys []string, members map[string]*reportMember, start, end time.Time, r *taskSummary) {
	w := timeRange{start, end.Add(time.Second)} // 台账时间截断到秒
	type job struct {
		key, kind, path string
		res             transcriptRead
	}
	var jobs []*job
	missing := map[string]string{} // 成员 → 缺口原因
	unavailable := func(key, why string) {
		if missing[key] == "" {
			missing[key] = why
		}
	}
	for _, key := range keys {
		m := members[key]
		switch {
		case a.isOrca():
			unavailable(key, "orca_unsupported")
			continue
		case start.IsZero():
			unavailable(key, "no_period")
			continue
		}
		ids := memberSessions(t, rows, key)
		if len(ids) == 0 {
			why := "no_session"
			if m.Engine != nil {
				if g, ok := parseEngine(*m.Engine); ok && g.kind() != "claude" && g.kind() != "codex" {
					why = "unsupported_engine"
				}
			}
			unavailable(key, why)
		}
		for _, id := range ids {
			if id.Kind != "claude" && id.Kind != "codex" {
				unavailable(key, "unsupported_engine")
				continue
			}
			files, main := sessionFiles(id)
			if !main {
				unavailable(key, "transcript_missing")
			}
			for _, f := range files {
				jobs = append(jobs, &job{key: key, kind: id.Kind, path: f})
			}
		}
	}

	limit := make(chan struct{}, transcriptReaders)
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		limit <- struct{}{}
		go func() {
			defer func() { <-limit; wg.Done() }()
			if j.kind == "codex" {
				j.res = readCodexUsage(j.path, w)
			} else {
				j.res = readClaudeUsage(j.path, w)
			}
		}()
	}
	wg.Wait()

	for _, key := range keys {
		m := members[key]
		var total tokenUsage
		messages := map[string]tokenUsage{}
		read, bad := 0, 0
		for _, j := range jobs {
			if j.key != key {
				continue
			}
			bad += j.res.bad
			switch {
			case j.res.failed:
				unavailable(key, "transcript_unreadable")
				r.Errors = append(r.Errors, reportError{Code: "transcript_unreadable", Detail: key})
				continue
			case j.kind == "codex" && j.res.events == 0:
				unavailable(key, "no_token_events")
				continue
			}
			read++
			total.add(j.res.codex)
			for id, u := range j.res.claude {
				messages[id] = maxUsage(messages[id], u)
			}
		}
		for _, u := range messages {
			total.add(u)
		}
		if bad > 0 {
			r.Errors = append(r.Errors, reportError{Code: "transcript_bad_lines", Detail: fmt.Sprintf("%s: %d", key, bad)})
		}
		if why := missing[key]; why != "" {
			m.TokensReason = &why
			m.LowerBound = read > 0
		}
		if read > 0 {
			m.Tokens = &total
		}
	}
}
