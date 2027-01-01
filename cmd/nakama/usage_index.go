package main

// 一次汇总要查几百个会话，逐个匹配项目目录与后台作业记录太慢（目录可达数千个）：
// 按目录和文件的状态缓存，结果与 sessionFiles、claudeBgSession 一致。

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type sessionIndex struct {
	listings statMemo[[]fs.DirEntry]

	claudeSeen, codexSeen, bgSeen bool // 本次汇总已核对过

	projects []string            // 上次建索引时的项目目录
	mains    map[string][]string // 会话 → 主记录
	dirs     map[string][]string // 会话 → 同名目录
	rollouts []string

	records statMemo[bgRecord] // 后台作业记录里影响查找结果的字段
	bgState string
	bg      map[string]string
	parked  map[string]bool

	// 解析过的状态文件；读取方只读不改。
	teams     statMemo[loaded[*Team]]
	ledgers   statMemo[ledgerRead]
	histories statMemo[historyRead]
}

type bgRecord struct {
	fields string // claudeBgSession 读的全部字段
	parked string // 可能查到后台会话的会话：interactive 且带 parkedJob
}

type loaded[V any] struct {
	value V
	err   error
}

type ledgerRead struct {
	rows  []message
	diags []string
	why   string
}

type historyRead struct {
	entries []historyEntry
	bad     int
	err     error
}

func newSessionIndex() *sessionIndex {
	return &sessionIndex{listings: statMemo[[]fs.DirEntry]{}, records: statMemo[bgRecord]{},
		teams: statMemo[loaded[*Team]]{}, ledgers: statMemo[ledgerRead]{}, histories: statMemo[historyRead]{}}
}

// next 开始一次汇总：各项在首次使用时重新核对。
func (x *sessionIndex) next() { x.claudeSeen, x.codexSeen, x.bgSeen = false, false, false }

func (x *sessionIndex) list(dir string) ([]fs.DirEntry, bool) {
	ents, fresh, _ := x.listings.get(dir, func() []fs.DirEntry {
		ents, err := os.ReadDir(dir)
		if err != nil {
			return nil
		}
		return ents
	})
	return ents, fresh
}

func (x *sessionIndex) team(s store, path, id string) (*Team, error) {
	v, _, err := x.teams.get(path, func() loaded[*Team] {
		t, err := s.loadFrom(path, id)
		return loaded[*Team]{t, err}
	})
	if err != nil {
		return nil, err
	}
	return v.value, v.err
}

// ledger 复用整个台账的解析结果。stat 不到时照常去读，让缺失与错误的结论和 readOwnedLedger 一样。
func (x *sessionIndex) ledger(path, task string) ([]message, []string, string) {
	// 面板的台账缓存里已有且没有要报的行时共用那一份，不另存。
	if rows, ok := cachedOwnedLedger(path, task); ok {
		delete(x.ledgers, path)
		return rows, nil, ""
	}
	read := func() ledgerRead {
		rows, diags, why := readOwnedLedger(path, task)
		return ledgerRead{rows, diags, why}
	}
	v, _, err := x.ledgers.get(path, read)
	if err != nil {
		v = read()
	}
	// 调用方会往切片后追加：截掉容量，写不到缓存里。
	return slices.Clip(v.rows), slices.Clip(v.diags), v.why
}

func (x *sessionIndex) history(path string) ([]historyEntry, int, error) {
	read := func() historyRead {
		entries, bad, err := readHistory(path)
		return historyRead{entries, bad, err}
	}
	v, _, err := x.histories.get(path, read)
	if err != nil {
		v = read()
	}
	return slices.Clip(v.entries), v.bad, v.err
}

// subagents 同 withSubagents（WalkDir 的字典序深度优先），目录列表按状态复用。
func (x *sessionIndex) subagents(files []string, dir string) []string {
	ents, _ := x.list(dir)
	for _, e := range ents {
		path := filepath.Join(dir, e.Name())
		if e.IsDir() {
			files = x.subagents(files, path)
		} else if strings.HasSuffix(path, ".jsonl") {
			files = append(files, path)
		}
	}
	return files
}

func (x *sessionIndex) scanClaude() {
	root := claudeProjects()
	entries, changed := x.list(root)
	var projects []string
	listed := make([][]fs.DirEntry, len(entries))
	for i, p := range entries {
		dir := filepath.Join(root, p.Name())
		ents, fresh := x.list(dir)
		projects, listed[i] = append(projects, dir), ents
		changed = changed || fresh
	}
	if x.mains != nil && !changed && slices.Equal(projects, x.projects) {
		return
	}
	x.projects, x.mains, x.dirs = projects, map[string][]string{}, map[string][]string{}
	for i, dir := range projects {
		for _, e := range listed[i] {
			path := filepath.Join(dir, e.Name())
			if id, ok := strings.CutSuffix(e.Name(), ".jsonl"); ok {
				x.mains[id] = append(x.mains[id], path)
			} else {
				x.dirs[e.Name()] = append(x.dirs[e.Name()], path)
			}
		}
	}
}

func (x *sessionIndex) scanCodex() {
	root := os.Getenv("CODEX_HOME")
	if root == "" {
		root = filepath.Join(os.Getenv("HOME"), ".codex")
	}
	// sessions/年/月/日/rollout-*.jsonl
	level := []string{filepath.Join(root, "sessions")}
	for range 3 {
		var next []string
		for _, dir := range level {
			ents, _ := x.list(dir)
			for _, e := range ents {
				next = append(next, filepath.Join(dir, e.Name()))
			}
		}
		level = next
	}
	x.rollouts = x.rollouts[:0]
	for _, dir := range level {
		ents, _ := x.list(dir)
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), "rollout-") && strings.HasSuffix(e.Name(), ".jsonl") {
				x.rollouts = append(x.rollouts, filepath.Join(dir, e.Name()))
			}
		}
	}
}

func (x *sessionIndex) files(id Ident) ([]string, bool) {
	if id.Session == "" || strings.ContainsAny(id.Session, `/\*?[`) {
		return sessionFiles(id)
	}
	switch id.Kind {
	case "claude":
		if !x.claudeSeen {
			x.scanClaude()
			x.claudeSeen = true
		}
		mains := x.mains[id.Session]
		files := slices.Clone(mains)
		for _, d := range x.dirs[id.Session] {
			// 与 WalkDir 一样不跟随作为根的符号链接。
			p := filepath.Join(d, "subagents")
			if info, err := os.Lstat(p); err == nil && info.IsDir() {
				files = x.subagents(files, p)
			}
		}
		return files, len(mains) > 0
	case "codex":
		if !x.codexSeen {
			x.scanCodex()
			x.codexSeen = true
		}
		var found []string
		for _, p := range x.rollouts {
			if strings.HasSuffix(filepath.Base(p)[len("rollout"):], "-"+id.Session+".jsonl") {
				found = append(found, p)
			}
		}
		if len(found) != 1 {
			return nil, false
		}
		return found, true
	case "pi":
		// 与 sessionTranscript 的 sessions/<目录>/*_<会话>.jsonl 同义；Glob 每次都打开全部目录。
		root := os.Getenv("PI_CODING_AGENT_DIR")
		if root == "" {
			root = filepath.Join(os.Getenv("HOME"), ".pi", "agent")
		}
		root = filepath.Join(root, "sessions")
		var found []string
		dirs, _ := x.list(root)
		for _, d := range dirs {
			dir := filepath.Join(root, d.Name())
			ents, _ := x.list(dir)
			for _, e := range ents {
				if strings.HasSuffix(e.Name(), "_"+id.Session+".jsonl") {
					found = append(found, filepath.Join(dir, e.Name()))
				}
			}
		}
		if len(found) != 1 {
			return nil, false
		}
		return found, true
	}
	return sessionFiles(id)
}

// bgSession 记住 claudeBgSession 的结果。记录文件常被改写（状态、时间），只有它用到的字段变了才作废。
// 没有任何记录让某会话停在后台作业上时它必然查不到，不必调用（每次调用都要读全部记录）。
func (x *sessionIndex) bgSession(session string) (string, bool) {
	if !x.bgSeen {
		dir := filepath.Join(filepath.Dir(claudeProjects()), "sessions")
		ents, _ := x.list(dir)
		var state strings.Builder
		parked := map[string]bool{}
		for _, e := range ents {
			if !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			path := filepath.Join(dir, e.Name())
			used, _, err := x.records.get(path, func() bgRecord {
				b, err := os.ReadFile(path)
				var rec claudeSessRec
				if err != nil || json.Unmarshal(b, &rec) != nil {
					return bgRecord{fields: "unreadable"}
				}
				out := bgRecord{fields: fmt.Sprintf("%q %q %q %q %q", rec.SessionID, rec.Kind, rec.ParkedJob, rec.JobID, rec.Pid)}
				if rec.Kind == "interactive" && rec.ParkedJob != "" {
					out.parked = rec.SessionID
				}
				return out
			})
			if err != nil {
				used = bgRecord{fields: "unreadable"}
			}
			parked[used.parked] = true
			fmt.Fprintf(&state, "%s %s\n", e.Name(), used.fields)
		}
		if state.String() != x.bgState || x.bg == nil {
			x.bgState, x.bg = state.String(), map[string]string{}
		}
		x.parked, x.bgSeen = parked, true
	}
	if session == "" || !x.parked[session] {
		return "", false
	}
	bg, ok := x.bg[session]
	if !ok {
		bg, _ = claudeBgSession(session)
		x.bg[session] = bg
	}
	return bg, bg != ""
}
