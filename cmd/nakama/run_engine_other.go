//go:build !darwin

package main

import "fmt"

const hostingSupported = false

func runEngine([]string) int {
	fmt.Println(L("不支持托管启动。"))
	return 2
}
