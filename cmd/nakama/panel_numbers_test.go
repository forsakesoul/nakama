package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// numberedLook 给样例面板编号：三位数、两位数与没有编号的行都有。
func numberedLook(t *testing.T, on bool) *panel {
	p := lookPanel(t)
	p.noColor = true
	p.mouse.on = true
	if on {
		p.numbers.of = map[string]int{"rex/n1": 123, "rex/n2": 7, "rex/b1": 45, "rex/idle00": 3, "rex/idle01": 12}
	}
	return p
}

// listRows 取列表里提到 project 的行（详情标题之前的第一处）。
func listRow(lines []string, project string) string {
	for _, l := range lines {
		if strings.Contains(l, project) {
			return l
		}
	}
	return ""
}

func TestPanelNumberColumn(t *testing.T) {
	for _, lang := range []string{"zh", "en"} {
		t.Setenv("NAKAMA_LANG", lang)
		head, title, project, cost := "号", "123 号 · harbor-ui", "项目", "费用"
		if lang == "en" {
			head, title, project, cost = "No.", "No. 123 · harbor-ui", "project", "cost"
		}
		for cols := 21; cols <= 130; cols++ {
			bare, numbered := lookScreen(numberedLook(t, false), cols, 46), lookScreen(numberedLook(t, true), cols, 46)
			for _, l := range numbered {
				if textWidth(plainLine(l)) > cols-1 {
					t.Fatalf("%s %d 列超宽：%q", lang, cols, l)
				}
			}
			// 中档宽度下编号列也要让位，否则行末的费用列被挤出画面。
			if h := plainLine(listRow(bare, project)); cols >= panelMidWidth && strings.Contains(h, cost) {
				has(t, plainLine(listRow(numbered, project)), cost, fmt.Sprintf("%s %d 列费用列", lang, cols))
			}
			// 编号列不能让状态或组名多被截掉：没有编号时完整的，有编号时也完整。
			p := numberedLook(t, false)
			for _, r := range p.rows {
				_, status := r.describe()
				was := plainLine(listRow(bare, r.disk.project))
				now := plainLine(listRow(numbered, r.disk.project))
				for _, s := range []string{status, r.disk.project} {
					if strings.Contains(was, s) && !strings.Contains(now, s) {
						t.Fatalf("%s %d 列：编号挤掉了 %q\n%s\n%s", lang, cols, s, was, now)
					}
				}
			}
			if cols != 80 && cols != 120 {
				continue
			}
			screen := plainLine(strings.Join(numbered, "\n"))
			for _, want := range []string{title, " " + head + "  ", "123  harbor-ui", "  7  ledger-api"} {
				has(t, screen, want, lang+" 编号列")
			}
			// 表头和各行的项目名起点一致：三位数也放得进编号列。
			at := func(name string) int {
				l := plainLine(listRow(numbered, name))
				return textWidth(l[:max(0, strings.Index(l, name))])
			}
			for _, name := range []string{"harbor-ui", "ledger-api", "mobile-app"} {
				eq(t, at(name), at(project), fmt.Sprintf("%s %d 列 %s 对齐", lang, cols, name))
			}
			hasNot(t, screen, "#", "不写 #")
			hasNot(t, plainLine(strings.Join(bare, "\n")), " "+head+"  ", "一个有号的都没有时不占列")
		}
	}
}

func plainLine(s string) string { return panelEscapes.ReplaceAllString(s, "") }

func TestPanelNumberSearch(t *testing.T) {
	p := numberedLook(t, true)
	lookScreen(p, 120, 46)
	p.mode = modeSearch
	// "12" 文字上能匹配 idle 组里带 12 的项，编号精确匹配的排最前，光标跟过去。
	p.rows[panelKey{"rex", "n1"}].disk.title = "第 12 次对账"
	p.key("1")
	p.key("2")
	want := panelKey{"rex", "idle01"}
	var first panelKey
	for _, e := range p.entries() {
		if e.header == 0 {
			first = e.sel.key
			break
		}
	}
	if first != want || p.sel.key != want {
		t.Fatalf("精确匹配应排最前并选中：first=%v sel=%v", first, p.sel.key)
	}
	if !p.visible(panelKey{"rex", "n1"}) {
		t.Fatal("原有的文字匹配应照旧")
	}
}

// 方向键和回车不把光标拉回编号匹配：打开的是用户下移后选中的组。
func TestPanelNumberSearchKeepsChoice(t *testing.T) {
	_, f, p, out := panelRexEnv(t)
	real := p.sel.key
	pane := memberPane(t, p, "O1")
	p.rows[real].disk.title = "对账 012"
	ghost := panelKey{"rex", "ghost"}
	p.rows[ghost] = &panelRow{key: ghost}
	p.numbers.of = map[string]int{"rex/ghost": 12}
	p.press(t, "/", "0", "1", "2")
	eq(t, p.sel.key, ghost, "前置：编号匹配被选中")
	p.press(t, "down")
	eq(t, p.sel.key, real, "下移")
	p.press(t, "enter")
	eq(t, p.mode, modeList, "退出搜索")
	eq(t, p.sel.key, real, "退出搜索保留选中")
	p.press(t, "enter")
	eq(t, p.jumps > 0, true, "打开："+p.noticeText()+out.String())
	has(t, f.log(), pane, "打开的是下移后选中的组")
}

func TestPanelNumbersFill(t *testing.T) {
	e, a, b, _ := crossSetup(t)
	os.Remove(numbersFile())
	p := newPanel(&app{stdout: io.Discard, stderr: io.Discard, st: newStore(), root: e.repoRoot})
	p.reload()
	ka, kb := panelKey{"herdr", a}, panelKey{"herdr", b}
	eq(t, p.teamNumber(ka), 0, "表没了就没有编号")
	// 不等宿主结果就能补：按状态文件从新到旧。
	old := time.Now().Add(-time.Hour)
	os.Chtimes(newStore().file(a), old, old)
	p.fillNumbers()
	eq(t, p.numbers.busy, true, "后台补号")
	p.apply(<-p.results)
	eq(t, p.teamNumber(kb), 1, "最近改动的在前")
	eq(t, p.teamNumber(ka), 2, "旧的在后")
	p.fillNumbers()
	eq(t, p.numbers.busy, false, "都有号了不再补")
	// 首屏就带编号，不等 probe。
	first := newPanel(&app{stdout: io.Discard, stderr: io.Discard, st: newStore(), root: e.repoRoot})
	first.reload()
	eq(t, first.teamNumber(ka), 2, "首屏编号")

	// 搜索、输入期间回来的结果先存着；busy 照常放开，之后能再发起。
	os.Remove(numbersFile())
	p.readNumbers()
	p.mode = modeSearch
	p.fillNumbers()
	p.apply(<-p.results)
	eq(t, p.teamNumber(ka), 0, "冻结时画面不变")
	eq(t, p.numbers.busy, false, "busy 已放开")
	p.rows[panelKey{"herdr", "new"}] = &panelRow{key: panelKey{"herdr", "new"}}
	p.fillNumbers()
	eq(t, p.numbers.busy, true, "期间能再次发起")
	p.apply(<-p.results)
	delete(p.rows, panelKey{"herdr", "new"})
	p.mode = modeList
	p.flush()
	eq(t, p.teamNumber(ka) > 0, true, "退出搜索后出现编号")

	// 补不上号的行只触发一次，之后的刷新不再起。
	ghost := panelKey{"herdr", "ghost"}
	p.rows[ghost] = &panelRow{key: ghost}
	p.fillNumbers()
	if p.numbers.busy {
		p.apply(<-p.results)
	}
	p.fillNumbers()
	eq(t, p.numbers.busy, false, "试过的不再试")
	delete(p.rows, ghost)

	// 表变了（同大小的原子替换也算）由 probe 重读；坏了清掉旧号，不补。
	tb, _ := newStore().loadNumbers()
	tb.Teams["herdr/"+a], tb.Teams["herdr/"+b] = 1, 2
	swapped, _ := encodeNumbers(tb)
	was, err := os.Stat(numbersFile())
	if err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(numbersFile(), swapped); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(numbersFile(), was.ModTime(), was.ModTime()) // 只剩文件身份不同
	p.probe()
	eq(t, p.teamNumber(ka), 1, "probe 重读")
	os.WriteFile(numbersFile(), []byte("{broken"), 0o600)
	p.probe()
	eq(t, p.teamNumber(ka), 0, "坏表清空")
	eq(t, p.numbers.busy, false, "坏表不补")

	// 换成指回原文件的链接：大小、时间都跟着原文件，也要清掉旧号。
	os.WriteFile(numbersFile(), swapped, 0o600)
	p.probe()
	eq(t, p.teamNumber(ka), 1, "前置")
	kept := numbersFile() + ".kept"
	if err := os.Rename(numbersFile(), kept); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(kept, numbersFile()); err != nil {
		t.Fatal(err)
	}
	p.probe()
	eq(t, p.teamNumber(ka), 0, "链接清掉旧号")
	// 悬空链接移除后恢复补号。
	os.Remove(kept)
	p.probe()
	eq(t, p.numbers.busy, false, "悬空链接不补")
	os.Remove(numbersFile())
	p.probe()
	eq(t, p.numbers.busy, true, "移除后补号")
	p.apply(<-p.results)
	eq(t, p.teamNumber(ka) > 0, true, "补上了")

	// 补号失败只试一次、只记一次。
	diagOff = false
	t.Cleanup(func() { diagOff = true })
	os.Remove(numbersFile())
	lock := filepath.Join(newStore().base().dir, numbersLockName)
	os.Remove(lock)
	if err := os.Mkdir(lock, 0o700); err != nil {
		t.Fatal(err)
	}
	p.readNumbers()
	// 发起时的表已经不是现在这张：旧的失败只释放 busy。
	p.numbers.busy = true
	p.results <- func(p *panel) { p.numbersFilled("old", errors.New("stale")) }
	p.apply(<-p.results)
	eq(t, p.numbers.busy, false, "旧结果释放 busy")
	eq(t, p.numbers.failed, false, "旧结果不置 failed")
	p.fillNumbers()
	p.apply(<-p.results)
	p.fillNumbers()
	eq(t, p.numbers.busy, false, "失败后不再试")
	// 失败之后新出现的组也不重试，直到表变化。
	late := panelKey{"herdr", "late"}
	p.rows[late] = &panelRow{key: late}
	p.fillNumbers()
	eq(t, p.numbers.busy, false, "新行也不重试")
	delete(p.rows, late)
	var log []byte
	files, _ := filepath.Glob(filepath.Join(logDir(newStore()), "*"))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		log = append(log, b...)
	}
	if n := strings.Count(string(log), `"team_numbers"`); n != 1 {
		t.Fatalf("应记一次：%d\n%s", n, log)
	}
	if _, err := os.Stat(numbersFile()); err == nil {
		t.Fatal("失败时不应写表")
	}
}
