//go:build !darwin

package main

import "time"

// 非 darwin 不探测：直接阻塞读，确认清单不会提前结束。
func stdinReady(time.Duration) bool { return true }
