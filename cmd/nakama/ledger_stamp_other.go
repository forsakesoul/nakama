//go:build !darwin && !linux

package main

import "os"

// 取不到 ctime 的平台不复用。
func stampOf(os.FileInfo) (fileStamp, bool) { return fileStamp{}, false }
