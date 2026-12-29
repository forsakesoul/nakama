package main

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

// 用真实 pty 核对：会话里的前台进程组为 true，另起进程组（等同后台作业）为 false。
func TestFdForegroundOnPty(t *testing.T) {
	if role := os.Getenv("NAKAMA_FG_HELPER"); role != "" {
		os.Stdout.WriteString(role + "=" + map[bool]string{true: "fg", false: "bg"}[fdForeground(0)] + "\n")
		if role == "leader" {
			c := exec.Command(os.Args[0], "-test.run=^TestFdForegroundOnPty$")
			c.Env = append(os.Environ(), "NAKAMA_FG_HELPER=job")
			c.Stdin, c.Stdout = os.Stdin, os.Stdout
			c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			c.Run()
		}
		return
	}
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skip("无法打开 pty：", err)
	}
	defer master.Close()
	var name [128]byte
	for _, req := range []struct{ req, arg uintptr }{{syscall.TIOCPTYGRANT, 0}, {syscall.TIOCPTYUNLK, 0}, {syscall.TIOCPTYGNAME, uintptr(unsafe.Pointer(&name[0]))}} {
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), req.req, req.arg); e != 0 {
			t.Skip("无法配置 pty：", e)
		}
	}
	path, _, _ := strings.Cut(string(name[:]), "\x00")
	slave, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer slave.Close()
	c := exec.Command(os.Args[0], "-test.run=^TestFdForegroundOnPty$")
	c.Env = append(os.Environ(), "NAKAMA_FG_HELPER=leader")
	c.Stdin = slave
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	out, err := c.Output()
	if err != nil {
		t.Fatal(err)
	}
	has(t, string(out), "leader=fg", "前台")
	has(t, string(out), "job=bg", "另起进程组视作后台")
}
