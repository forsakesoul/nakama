package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// 以下探测只读、不建文件、不阻塞：attention 不能干扰正在投递或持锁的命令。

func (a *app) attemptLockPath(teamID, req string) string {
	task, inst, _ := strings.Cut(req, "/")
	return filepath.Join(a.st.dir, "attempts", teamID, task, inst+".lock")
}

func (a *app) waiterLockPath(key string) string {
	return filepath.Join(a.st.dir, "waiters", safeName(key)+".lock")
}

// flockHeld：文件不存在即无人持有。共享锁取到立即释放。
func flockHeld(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		return errors.Is(err, syscall.EWOULDBLOCK)
	}
	syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// resendHeld 报告本组的 req 确实有后台进程在补投：等待锁里写着本组编组号，或者本组排队记录这一代的续送锁有人持有
// （自己的进程正排在别组后面）。只有锁被占、认不出是谁（旧版本持有）时按没有，不替人藏掉手工命令。
// 锁没人持有时不读任何文件。
func (a *app) resendHeld(teamID, req string) bool {
	path := a.waiterLockPath("resend-" + req)
	if !flockHeld(path) {
		return false
	}
	if b, err := os.ReadFile(path); err == nil && string(b) == teamID {
		return true
	}
	q, ok := a.readQueued(teamID, req)
	return ok && flockHeld(a.waiterLockPath(recoverWaiterKey(teamID, req, q.Generation)))
}

// shareLock 在已存在的锁文件上取非阻塞共享锁，让读取与判断期间不会插进一次投递。
// 被独占持有时返回 false；没有锁文件时照常读取，不创建。
func shareLock(path string) (release func(), ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return func() {}, true
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); errors.Is(err, syscall.EWOULDBLOCK) {
		f.Close()
		return nil, false
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, true
}

// teamLockHeld：编组锁是 mkdir 锁，崩溃会遗留目录；记录的进程已不在时按无人持有处理。
func (a *app) teamLockHeld(id string) bool {
	d := filepath.Join(a.st.locksDir(), safeName("team-"+id)+".lock")
	if _, err := os.Stat(d); err != nil {
		return false
	}
	b, err := os.ReadFile(filepath.Join(d, "owner"))
	if err != nil {
		return true // 刚建目录、尚未写入持有者
	}
	head, _, _ := strings.Cut(string(b), " ")
	pid, err := strconv.Atoi(head)
	return err != nil || !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}
