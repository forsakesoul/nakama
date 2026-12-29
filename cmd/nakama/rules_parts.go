package main

import (
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Claude Code 单条命令输出超过约 30,000 字节就转存成文件、只显示开头 2 KB；留出余量给同一条命令里的其他输出。
const rulesPartLimit = 24000

// rulesParts 把完整规则（含结尾换行）分成若干段，每段首尾各带一行提示。放得下就原样返回一段。
// 提示行连同相邻的换行都不属于正文：去掉每段的首行与末行后直接相接，即为 full。
func rulesParts(full, rerun string) []string {
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(full)))[:8]
	line := func(n, total int) string {
		head := fmt.Sprintf(L("[Nakama] 规则第 %d/%d 段，校验码 %s。没读完不要做其他事；每条命令只读一段，不与其他命令合并；校验码与上一段不同就从第 1 段重读。"), n, total, sum)
		if n == total {
			return head + L("这是最后一段。")
		}
		return head + L("下一段：") + rerun + " --part " + strconv.Itoa(n+1)
	}
	// 段数在切分前未知，按三位数预留提示行长度。
	overhead := 2*len(line(998, 999)) + len("\n\n\n")
	if len(full)+overhead <= rulesPartLimit {
		return []string{full}
	}
	budget := rulesPartLimit - overhead
	var chunks []string
	cur := ""
	flush := func() {
		if cur != "" {
			chunks, cur = append(chunks, cur), ""
		}
	}
	for _, l := range strings.SplitAfter(full, "\n") {
		if len(cur)+len(l) > budget {
			flush()
		}
		for len(l) > budget {
			cut := budget
			for !utf8.RuneStart(l[cut]) {
				cut--
			}
			chunks, l = append(chunks, l[:cut]), l[cut:]
		}
		cur += l
	}
	flush()
	for i, c := range chunks {
		h := line(i+1, len(chunks))
		chunks[i] = h + "\n" + c + "\n" + h + "\n"
	}
	return chunks
}
