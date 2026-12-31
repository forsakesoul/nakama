//go:build darwin

package main

import (
	"errors"
	"syscall"
)

// watchDir 在目录内容变化时往 ch 投一个信号。用 kqueue 等事件，空闲时不醒。
func watchDir(a *app, path string, ch chan<- struct{}) (stop func()) {
	fd, err := syscall.Open(path, syscall.O_EVTONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return func() {}
	}
	kq, err := syscall.Kqueue()
	if err != nil {
		syscall.Close(fd)
		return func() {}
	}
	var ev syscall.Kevent_t
	syscall.SetKevent(&ev, fd, syscall.EVFILT_VNODE, syscall.EV_ADD|syscall.EV_CLEAR)
	ev.Fflags = syscall.NOTE_WRITE
	go func() {
		defer a.recordPanic("watch")
		changes := []syscall.Kevent_t{ev}
		got := make([]syscall.Kevent_t, 1)
		for {
			n, err := syscall.Kevent(kq, changes, got, nil)
			changes = nil
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			if err != nil {
				return
			}
			if n > 0 {
				select {
				case ch <- struct{}{}:
				default:
				}
			}
		}
	}()
	return func() { syscall.Close(kq); syscall.Close(fd) }
}
