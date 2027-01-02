//go:build darwin

package main

import (
	"errors"
	"syscall"
	"time"
)

// stdinReady 最多等 d，报告标准输入是否可读；终端是行模式，可读即已经敲了回车或结束。
func stdinReady(d time.Duration) bool {
	var set syscall.FdSet
	set.Bits[0] |= 1
	tv := syscall.NsecToTimeval(d.Nanoseconds())
	if err := syscall.Select(1, &set, nil, nil, &tv); err != nil {
		if !errors.Is(err, syscall.EINTR) {
			return true // 探测不了就照常阻塞读
		}
		return false
	}
	return set.Bits[0]&1 != 0
}
