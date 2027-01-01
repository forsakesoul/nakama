package main

// 看过的完成事件：面板目录的 seen.json。只有从面板打开并确认跳成功才记，写成功才算。

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const panelSeenVersion = 1

// panelSeenFlush 是退出时等未写完记录的上限；超时就算没看过。
var panelSeenFlush = time.Second

type panelSeenEntry struct {
	Key string    `json:"key"`
	At  time.Time `json:"at"` // 完成时间：旧事件的确认不能盖掉新的
}

type panelSeenFile struct {
	Version int `json:"version"`
	// Since 之前的完成事件都算看过：首次安装不把历史全部标成“做完了”。
	Since string                    `json:"since"`
	Seen  map[string]panelSeenEntry `json:"seen"` // runtime/id
}

type panelSeen struct {
	since time.Time
	seen  map[string]panelSeenEntry // 只放已经写进文件的
	// bad：文件读不出，分不清看没看过，一律当看过。
	bad     bool
	pending int
	writes  sync.WaitGroup
}

type panelOpening struct {
	key  panelKey
	done briefDone
}

// covers 表示 e 这条确认已经包含了完成事件 d：更晚的事件，或同一代同一秒且请求号全在里面。
func (e panelSeenEntry) covers(d panelSeenEntry) bool {
	if e.Key == d.Key || e.At.After(d.At) {
		return true
	}
	gen, mine, _ := strings.Cut(e.Key, "/")
	other, theirs, _ := strings.Cut(d.Key, "/")
	if !e.At.Equal(d.At) || gen != other {
		return false
	}
	have := strings.Split(mine, ",")
	return !slices.ContainsFunc(strings.Split(theirs, ","), func(req string) bool { return !slices.Contains(have, req) })
}

// merge 把新确认并进旧的，结果与先后顺序无关：同一代同一秒取请求号并集，时间更晚的取代。
func (e panelSeenEntry) merge(d panelSeenEntry) panelSeenEntry {
	if e.At.After(d.At) {
		return e
	}
	gen, mine, _ := strings.Cut(e.Key, "/")
	other, theirs, _ := strings.Cut(d.Key, "/")
	if !e.At.Equal(d.At) || gen != other {
		return d
	}
	all := append(strings.Split(mine, ","), strings.Split(theirs, ",")...)
	slices.Sort(all)
	return panelSeenEntry{gen + "/" + strings.Join(slices.Compact(all), ","), e.At}
}

// has 表示这个完成事件不需要再提醒。没有接上状态（nil）时当作没看过。
func (s *panelSeen) has(k panelKey, d briefDone) bool {
	if s == nil {
		return false
	}
	e, ok := s.seen[k.runtime+"/"+k.id]
	return s.bad || !d.at.After(s.since) || ok && e.covers(panelSeenEntry{d.key, d.at})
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
		p.viewed.since = panelNow().Truncate(time.Second)
		p.saveSeen("", panelSeenEntry{})
	case err != nil:
		p.viewed.bad = true
		p.a.logFail("seen", "%v", err)
	default:
		since, err := time.Parse(time.RFC3339, f.Since)
		p.viewed.since, p.viewed.seen, p.viewed.bad = since, f.Seen, err != nil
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
	p.saveSeen(k.runtime+"/"+k.id, panelSeenEntry{o.done.key, o.done.at})
}

// saveSeen 在后台写这一条；写成功才记进内存，失败的不留着等下次。
func (p *panel) saveSeen(row string, entry panelSeenEntry) {
	p.viewed.pending++
	p.viewed.writes.Add(1)
	path, since := p.seenPath(), p.viewed.since
	go func() {
		defer p.a.recordPanic("seen")
		f, err := writeSeen(path, since, row, entry)
		p.viewed.writes.Done()
		p.results <- func(p *panel) {
			p.viewed.pending--
			if err != nil {
				p.a.logFail("seen", "%v", err)
				return
			}
			if s, err := time.Parse(time.RFC3339, f.Since); err == nil {
				p.viewed.since = s
			}
			// 只并入这一条：回调先后不定，整表替换会被迟到的旧表盖回去。
			if row != "" {
				if p.viewed.seen == nil {
					p.viewed.seen = map[string]panelSeenEntry{}
				}
				p.viewed.seen[row] = p.viewed.seen[row].merge(entry)
			}
			p.dirty = true
		}
	}()
}

// flushSeen 在退出前给还没写完的记录一点时间。
func (p *panel) flushSeen() {
	done := make(chan struct{})
	go func() {
		p.viewed.writes.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(panelSeenFlush):
	}
}

// writeSeen 拿跨进程锁后重读，只并入这一条，再原子替换；返回写进去的内容。row 为空时只建文件。
func writeSeen(path string, since time.Time, row string, entry panelSeenEntry) (f panelSeenFile, err error) {
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return f, err
	}
	lock, err := openPlain(path+".lock", os.O_CREATE|os.O_RDWR)
	if err != nil {
		return f, err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return f, err
	}
	f, err = readSeen(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return f, err
	}
	if f.Seen == nil {
		f.Seen = map[string]panelSeenEntry{}
	}
	f.Version = panelSeenVersion
	if f.Since == "" {
		f.Since = since.UTC().Format(time.RFC3339)
	}
	if row != "" {
		f.Seen[row] = f.Seen[row].merge(entry)
	}
	b, err := json.Marshal(f)
	if err != nil {
		return f, err
	}
	return f, writeAtomic(path, b)
}
