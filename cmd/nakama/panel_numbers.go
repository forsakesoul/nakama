package main

// 面板上的编组短编号：随编号表文件的变化重读；还没编号的组在后台补一次。

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

type panelNumbers struct {
	of    map[string]int // 编号表里的 teams
	mark  string         // 读表时的类型、权限、大小、修改时间与文件身份
	bad   bool           // 表读不出：不显示，也不补
	tried map[panelKey]bool
	busy  bool
	// failed 之后不再补，直到表文件变化。
	failed bool
}

func (p *panel) teamNumber(k panelKey) int { return p.numbers.of[numberedTeam{k.runtime, k.id}.key()] }

// readNumbers 只在表文件变了时重读；没了或坏了就清掉旧编号。
func (p *panel) readNumbers() {
	mark := "-"
	// Lstat：换成指回原文件的链接也要算变了。
	if fi, err := os.Lstat(filepath.Join(p.a.st.base().dir, numbersName)); err == nil {
		mark = fmt.Sprintf("%d.%d.%d", fi.Mode(), fi.ModTime().UnixNano(), fi.Size())
		if s, ok := fi.Sys().(*syscall.Stat_t); ok {
			mark += "." + strconv.FormatUint(uint64(s.Ino), 10) // 原子替换可能同大小
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		mark = err.Error()
	}
	n := &p.numbers
	if mark == n.mark {
		return
	}
	n.mark, n.of, n.bad, n.tried, n.failed = mark, nil, false, nil, false
	if t, err := p.a.st.loadNumbers(); err != nil {
		n.bad = true
	} else {
		n.of = t.Teams
	}
	p.dirty = true
}

// fillNumbers 在后台给还没编号的组补号，和 up 走同一个函数，不问宿主。同一个组只试一次。
func (p *panel) fillNumbers() {
	n := &p.numbers
	if n.busy || n.bad || n.failed {
		return
	}
	var missing []panelKey
	fresh := false
	for k := range p.rows {
		if p.teamNumber(k) == 0 {
			missing = append(missing, k)
			fresh = fresh || !n.tried[k]
		}
	}
	if !fresh {
		return
	}
	if n.tried == nil {
		n.tried = map[panelKey]bool{}
	}
	for _, k := range missing {
		n.tried[k] = true
	}
	n.busy = true
	st, mark := p.a.st, n.mark
	go func() {
		defer p.a.recordPanic("numbers")
		err := st.backfillNumbers()
		p.results <- func(p *panel) { p.numbersFilled(mark, err) }
	}()
}

// numbersFilled 收补号结果；mark 是发起时的表标记。
func (p *panel) numbersFilled(mark string, err error) {
	p.numbers.busy = false
	if err == nil {
		// 编号会改搜索命中和列宽：冻结时先存着。
		p.refreshed("numbers", (*panel).readNumbers)
		return
	}
	// 表在这期间变了，这个失败说的是旧表：留给下一次 probe。
	if p.numbers.mark == mark {
		p.numbers.failed = true
		p.a.logNumbers(err)
	}
}

func (a *app) logNumbers(err error) {
	defer func() { _ = recover() }()
	now := time.Now()
	e := a.newEntry(now)
	e.Event, e.Diags = "team_numbers", []string{cleanError(err)}
	appendLog(a.st, e, now)
}

// searchNumber 是纯数字搜索词表示的编号，不是则为 0。
func (p *panel) searchNumber() int {
	if !isTeamNumber(p.search) {
		return 0
	}
	n, err := strconv.Atoi(p.search)
	if err != nil {
		return 0
	}
	return n
}

// searchedNumber 是搜索框里的纯数字精确匹配到的组。
func (p *panel) searchedNumber() (panelKey, bool) {
	n := p.searchNumber()
	if n == 0 {
		return panelKey{}, false
	}
	for k := range p.rows {
		if p.teamNumber(k) == n {
			return k, true
		}
	}
	return panelKey{}, false
}

// selectNumber 让光标跟到按编号搜到的组上，回车打开的就是它。
func (p *panel) selectNumber() {
	if k, ok := p.searchedNumber(); ok {
		p.sel, p.moved = panelSel{key: k}, true
	}
}
