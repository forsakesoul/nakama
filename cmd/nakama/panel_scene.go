package main

import (
	"fmt"
	"slices"
	"strings"
)

// panelScreen 是已经成功写出去的物理帧。lines 为 nil 表示屏幕内容未知，下次整屏重画。
type panelScreen struct {
	lines      []string
	cols, rows int
}

// paint 返回把屏幕改成 lines 要写出的字节，没有要改的返回空串。
// 每一行都不超过 cols-1 列，样式在行内复位。
func (s *panelScreen) paint(lines []string, cols, rows int) string {
	sized := s.lines != nil && s.cols == cols && s.rows == rows
	if sized && slices.Equal(s.lines, lines) {
		return ""
	}
	// 比屏幕高的帧会滚屏，行号对不上，只能整屏写。
	if !sized || len(lines) > rows || len(s.lines) > rows {
		return "\x1b[H" + strings.Join(lines, "\x1b[K\r\n") + "\x1b[K\x1b[J"
	}
	var b strings.Builder
	for i, line := range lines {
		if i >= len(s.lines) || s.lines[i] != line {
			fmt.Fprintf(&b, "\x1b[%d;1H%s\x1b[K", i+1, line)
		}
	}
	if len(lines) < len(s.lines) {
		fmt.Fprintf(&b, "\x1b[%d;1H\x1b[J", len(lines)+1)
	}
	return b.String()
}
