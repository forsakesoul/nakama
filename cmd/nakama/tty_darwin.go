//go:build darwin

package main

import (
	"os"
	"syscall"
	"unsafe"
)

// 读 termios 成功才是终端；/dev/null、/dev/zero 之类字符设备会失败。
func realStdinIsTTY() bool { return fdIsTTY(os.Stdin.Fd()) }

// fdForeground：本进程组是该终端的前台进程组；后台作业与非控制终端为 false。
func fdForeground(fd uintptr) bool {
	var pgrp int32
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCGPGRP, uintptr(unsafe.Pointer(&pgrp)))
	return e == 0 && int(pgrp) == syscall.Getpgrp()
}

func fdIsTTY(fd uintptr) bool {
	var t syscall.Termios
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCGETA, uintptr(unsafe.Pointer(&t)))
	return e == 0
}
