package main

import "sync"

// ledgerReads 让面板的一次后台显示计算里同一份台账只读一遍，下一次计算换新的重读。
// 投递、授权、跳转复核和自动收起不带它；nil 时每次都直接读。
type ledgerReads struct {
	mu sync.Mutex
	m  map[string]readResult
}

type readResult struct {
	rows    []message
	problem ledgerProblem
}

func newLedgerReads() *ledgerReads { return &ledgerReads{m: map[string]readResult{}} }

func (r *ledgerReads) checked(sub string) ([]message, ledgerProblem) {
	if r == nil {
		return readLedgerChecked(sub)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	got, ok := r.m[sub]
	if !ok {
		got.rows, got.problem = readLedgerChecked(sub)
		r.m[sub] = got
	}
	return got.rows, got.problem
}

func (r *ledgerReads) rows(sub string) []message {
	rows, _ := r.checked(sub)
	return rows
}

// once 让没带读取缓存的调用在一次计算里也只读一遍；返回的函数撤掉它。
func (a *app) once() (done func()) {
	if a.reads != nil {
		return func() {}
	}
	a.reads = newLedgerReads()
	return func() { a.reads = nil }
}

// forget 用于判断依赖读的先后时：之后再取会重新读盘。
func (r *ledgerReads) forget(sub string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.m, sub)
}
