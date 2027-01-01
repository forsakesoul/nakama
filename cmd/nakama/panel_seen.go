package main

// 看过的完成事件：面板目录的 seen.json。只有从面板打开并确认跳成功才记。

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"time"
)

const panelSeenVersion = 1

type panelSeenFile struct {
	Version int `json:"version"`
	// Since 之前的完成事件都算看过：首次安装不把历史全部标成“做完了”。
	Since string            `json:"since"`
	Seen  map[string]string `json:"seen"` // runtime/id → 事件键
}

type panelSeen struct {
	since time.Time
	seen  map[string]string
	// bad：文件读不出，分不清看没看过，一律当看过。
	bad         bool
	busy, dirty bool
}

type panelOpening struct {
	key  panelKey
	done briefDone
}

// has 表示这个完成事件不需要再提醒。没有接上状态（nil）时当作没看过。
func (s *panelSeen) has(k panelKey, d briefDone) bool {
	if s == nil {
		return false
	}
	return s.bad || !d.at.After(s.since) || s.seen[k.runtime+"/"+k.id] == d.key
}

func (p *panel) seenPath() string { return filepath.Join(p.a.st.base().dir, "panel", "seen.json") }

func readSeen(path string) (f panelSeenFile, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return f, err
	}
	if err = json.Unmarshal(b, &f); err == nil && f.Version != panelSeenVersion {
		err = errors.New("unknown version")
	}
	return f, err
}

// loadSeen 在首屏前读一次；还没有文件时记下首次安装的截止时刻。
func (p *panel) loadSeen() {
	f, err := readSeen(p.seenPath())
	switch {
	case errors.Is(err, fs.ErrNotExist):
		p.viewed.since, p.viewed.seen = panelNow().Truncate(time.Second), map[string]string{}
		p.saveSeen()
	case err != nil:
		p.viewed.bad = true
		p.a.logFail("seen", "%v", err)
	default:
		since, err := time.Parse(time.RFC3339, f.Since)
		p.viewed.since, p.viewed.seen, p.viewed.bad = since, f.Seen, err != nil
	}
	if p.viewed.seen == nil {
		p.viewed.seen = map[string]string{}
	}
}

// noteOpening 记下发起打开时看到的事件；之后新到的完成不算看过。
func (p *panel) noteOpening(k panelKey) {
	p.opening = panelOpening{key: k}
	if r := p.rows[k]; r != nil {
		if b := r.brief(); b != nil && b.completed != nil {
			p.opening.done = *b.completed
		}
	}
}

// acknowledge 在跳转确认成功后调用。
func (p *panel) acknowledge(k panelKey) {
	o := p.opening
	p.opening = panelOpening{}
	if o.key != k || o.done.key == "" || p.viewed.bad {
		return
	}
	if p.viewed.seen == nil {
		p.viewed.seen = map[string]string{}
	}
	p.viewed.seen[k.runtime+"/"+k.id] = o.done.key
	p.dirty = true
	p.saveSeen()
}

// saveSeen 异步、串行写；写失败只记日志，下次启动仍算没看过。
func (p *panel) saveSeen() {
	if p.viewed.busy {
		p.viewed.dirty = true
		return
	}
	p.viewed.busy, p.viewed.dirty = true, false
	path, since, mine := p.seenPath(), p.viewed.since, maps.Clone(p.viewed.seen)
	go func() {
		defer p.a.recordPanic("seen")
		err := writeSeen(path, since, mine)
		p.results <- func(p *panel) {
			p.viewed.busy = false
			if err != nil {
				p.a.logFail("seen", "%v", err)
			}
			if p.viewed.dirty {
				p.saveSeen()
			}
		}
	}()
}

// writeSeen 并上别的面板写过的记录再原子替换；别人记下的截止时刻保持不变。
func writeSeen(path string, since time.Time, mine map[string]string) error {
	f, err := readSeen(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if f.Seen == nil {
		f.Seen = map[string]string{}
	}
	maps.Copy(f.Seen, mine)
	f.Version = panelSeenVersion
	if f.Since == "" {
		f.Since = since.UTC().Format(time.RFC3339)
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeAtomic(path, b)
}
