package main

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// stripPart 去掉首行与末行提示（各自连同相邻换行）。
func stripPart(part string) string {
	body := strings.TrimSuffix(part[strings.IndexByte(part, '\n')+1:], "\n")
	return body[:strings.LastIndexByte(body, '\n')]
}

var partHeadRe = regexp.MustCompile(`^\[Nakama\] (?:规则第 |Rules part )(\d+)(?:/| of )(\d+)`)

// fullRules 按提示逐段读完 rules 并还原正文；未分段时就是原输出。
func fullRules(e *tenv, args ...string) string {
	e.t.Helper()
	out := e.mustRun(append([]string{"rules"}, args...)...)
	m := partHeadRe.FindStringSubmatch(out)
	if m == nil {
		return out
	}
	total, _ := strconv.Atoi(m[2])
	body := stripPart(out)
	for n := 2; n <= total; n++ {
		body += stripPart(e.mustRun(append([]string{"rules", "--part", strconv.Itoa(n)}, args...)...))
	}
	return body
}

func joinParts(t *testing.T, parts []string) string {
	t.Helper()
	var b strings.Builder
	for i, p := range parts {
		if len(p) > rulesPartLimit {
			t.Fatalf("第 %d 段 %d 字节", i+1, len(p))
		}
		if !utf8.ValidString(p) {
			t.Fatalf("第 %d 段不是合法 UTF-8", i+1)
		}
		m := partHeadRe.FindStringSubmatch(p)
		if m == nil || m[1] != strconv.Itoa(i+1) || m[2] != strconv.Itoa(len(parts)) {
			t.Fatalf("第 %d 段段号不对：%v", i+1, m)
		}
		lines := strings.Split(strings.TrimSuffix(p, "\n"), "\n")
		eq(t, lines[len(lines)-1], lines[0], "首尾提示一致")
		next := fmt.Sprintf("run --part %d", i+2)
		eq(t, strings.HasSuffix(lines[0], next), i+1 < len(parts), lines[0])
		b.WriteString(stripPart(p))
	}
	return b.String()
}

func TestRulesPartsBoundaries(t *testing.T) {
	line := strings.Repeat("甲", 33) + "\n" // 100 字节
	fill := func(n int) string {
		return strings.Repeat(line, n/100) + strings.Repeat("x", n%100)
	}
	// 找到仍不分段的最大长度。
	max := rulesPartLimit
	for len(rulesParts(fill(max-1)+"\n", "run")) > 1 {
		max--
	}
	if max < 23000 {
		t.Fatalf("不分段上限过小：%d", max)
	}
	full := fill(max-1) + "\n"
	one := rulesParts(full, "run")
	eq(t, len(one), 1, "刚好等于上限")
	eq(t, one[0], full, "原样输出，没有提示行")
	over := fill(max) + "\n"
	parts := rulesParts(over, "run")
	eq(t, len(parts), 2, "多一个字节即分段")
	eq(t, joinParts(t, parts), over, "拼接等于全文")
	// 超长行按字符边界切开，前后仍有普通行。
	long := "头\n" + strings.Repeat("长行", 20000) + "\n尾\n\n末\n"
	parts = rulesParts(long, "run")
	if len(parts) < 5 {
		t.Fatalf("超长行应切成多段：%d", len(parts))
	}
	eq(t, joinParts(t, parts), long, "超长行拼接等于全文")
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(long)))[:8]
	has(t, parts[0], sum, "带全文校验码")
	hasNot(t, rulesParts(long+"改\n", "run")[0], sum, "内容变化后校验码改变")
}

func TestRulesPartCommand(t *testing.T) {
	for _, lang := range []string{"zh", "en"} {
		t.Run(lang, func(t *testing.T) {
			t.Setenv("NAKAMA_LANG", lang)
			e, id, _ := sendSetup(t, true)
			engines := func(raw string) {
				e.stateSet(func(m map[string]any) {
					for _, r := range m["roles"].(map[string]any) {
						r.(map[string]any)["engine"] = raw
					}
				})
			}
			segmented := 0
			for _, key := range []string{"O1", "W1", "A1"} {
				engines("codex/gpt-6.2-sol")
				full := e.mustRun("rules", "--team", id, "--from", key)
				hasNot(t, full, "[Nakama] ", key+" 其他引擎不分段")
				eq(t, e.mustRun("rules", "--team", id, "--from", key, "--part", "1"), full, key+" 未分段时接受 1")
				engines("cc/haiku")
				// 映射里带引擎写法，换引擎后只有这一处不同。
				eq(t, strings.ReplaceAll(fullRules(e, "--team", id, "--from", key), "cc/haiku", "codex/gpt-6.2-sol"), full, key+" 拼接等于全文")
				first := e.mustRun("rules", "--team", id, "--from", key)
				eq(t, e.mustRun("rules", "--team", id, "--from", key, "--part", "1"), first, key+" 不带 --part 即第 1 段")
				total := 1
				if m := partHeadRe.FindStringSubmatch(first); m != nil {
					segmented++
					total, _ = strconv.Atoi(m[2])
					has(t, first, " rules --team "+id+" --from '"+key+"' --part 2", key+" 下一段命令保留 --from")
				}
				for _, bad := range []string{"0", "-1", "x", strconv.Itoa(total + 1)} {
					out, errb, ok := runSplit(e, "rules", "--team", id, "--from", key, "--part", bad)
					eq(t, ok, false, bad+" 被拒绝")
					eq(t, out, "", bad+" stdout 为空")
					has(t, errb, fmt.Sprintf(map[string]string{"zh": "共 %d 段", "en": "have %d part"}[lang], total), bad+" 写明段数")
				}
			}
			if segmented == 0 {
				t.Fatal("没有任何角色触发分段，本用例失效")
			}
			for _, extra := range [][]string{{"--section", "multi"}, {"--initial"}} {
				out, _, ok := runSplit(e, append([]string{"rules", "--team", id, "--from", "O1", "--part", "1"}, extra...)...)
				eq(t, ok, false, "--part 与 "+extra[0]+" 互斥")
				eq(t, out, "", "stdout 为空")
			}
		})
	}
}
