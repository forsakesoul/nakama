package main

// 新版式接到面板上的那一层：结论行、海面、两栏、筛选、图标动画和设置。

import (
	"fmt"
	"strconv"
	"strings"
)

// 正文不足这么多行时不画海面，把行留给列表。
const panelSeaRoom = 12

// loadSettings 在首屏前读一次配置；读不出或写错时用默认值并提示。
func (p *panel) loadSettings() {
	cfg, err := loadConfig()
	if err != nil {
		p.notice = []string{err.Error()}
		return
	}
	s, warn := cfg.panelSettings()
	p.settings, p.scene.motion = s, s.motion
	if len(warn) > 0 {
		p.notice = warn
	}
}

func (p *panel) sceneTheme() sceneTheme {
	switch p.settings.icons {
	case iconsAnimals:
		return themePet
	case iconsNone:
		return themeNone
	}
	return themeSea
}

// sea 是第二行海面：进行中和停住的编组各一条船。
func (p *panel) sea(row, w int) string {
	spec := seaSpec{width: w, theme: p.sceneTheme()}
	for _, k := range p.sortedKeys() {
		g, _ := p.rows[k].classify()
		n := p.teamNumber(k)
		switch {
		case n == 0:
		case g == groupBusy:
			spec.ships = append(spec.ships, n)
		case g == groupStalled:
			spec.stopped = append(spec.stopped, n)
		}
	}
	// NO_COLOR 下画一帧静止的纯文本。
	if p.noColor {
		return stripSGR(encodeCells(p.scene.seaCells(spec)))
	}
	return p.scene.sea(row, 0, spec)
}

// noteDone 发现某组刚变成“做完了”就放彩带。只比较两次实时读到的分组：缓存、读取中和读不到都不算。
func (p *panel) noteDone() {
	if p.groups == nil {
		p.groups = map[panelKey]panelGroup{}
	}
	for k, r := range p.rows {
		if r.live == nil || r.live.err != "" || r.live.view == nil {
			continue
		}
		g, _ := r.classify()
		old, ok := p.groups[k]
		p.groups[k] = g
		if ok && g == groupDone && old != groupDone && p.animating() {
			p.celebrate()
			p.party = k
		}
	}
}

// headLine 是第一行：平时是结论，放彩带时报是哪一组做完了。
func (p *panel) headLine(w int) string {
	if r := p.rows[p.party]; r != nil && p.scene.party > 0 {
		name := clean(r.disk.project)
		if n := p.teamNumber(p.party); n > 0 {
			name = numberText(n) + " · " + name
		}
		return p.line(w, span{p.emoji("🎉") + fmt.Sprintf(L("%s 做完了！"), name), styleRunning + ";1"})
	}
	return boardHeader(p, w, p.boardTop(w))
}

// toggleFilter 只看某一类；再点一次取消。
func (p *panel) toggleFilter(g panelGroup) {
	p.filtered = !p.filtered || p.filter != g
	p.filter = g
	p.leaveMembers()
	p.allRounds, p.roundScroll, p.offset = false, 0, 0
	p.ensureSelection()
}

// ---- 图标动画 ----

// boardAnim 是一个会动的图标；animSlot 是它在画面上的位置。
type boardAnim struct {
	frames []string
	style  string
}

type animSlot struct{ line, col, anim int }

func (p *panel) moveIcon(frames []string, style string) string {
	p.anims = append(p.anims, boardAnim{frames, style})
	return "a" + strconv.Itoa(len(p.anims)-1)
}

// iconCells 是图标此刻该画的两格；停表时固定第一帧。
func (p *panel) iconCells(a boardAnim) []sceneCell {
	f := a.frames[0]
	if p.animating() {
		f = a.frames[p.scene.tick%len(a.frames)]
		p.iconsMoved = p.iconsMoved || f != a.frames[0]
	}
	return []sceneCell{{f, a.style}, {"", a.style}}
}

// iconSegment 是 segment 画会动图标的那一支：内容和动画帧同一种写法，换帧时才对得上。
func (p *panel) iconSegment(tag string) string {
	n, err := strconv.Atoi(strings.TrimPrefix(tag, "a"))
	if err != nil || n >= len(p.anims) {
		return ""
	}
	return openMark(tag) + encodeCells(p.iconCells(p.anims[n])) + openMark("/")
}

// addIcons 把这一帧里的图标交给动画节拍，和海面同一个定时器。
func (p *panel) addIcons() {
	for _, s := range p.mouse.slots {
		a := p.anims[s.anim]
		r := &sceneRegion{row: s.line, col: s.col, draw: func() [][]sceneCell { return [][]sceneCell{p.iconCells(a)} }}
		r.cells = r.draw()
		p.scene.regions = append(p.scene.regions, r)
	}
}

// settleIcons：停表时画面上还停在第二帧就重画回第一帧。
func (p *panel) settleIcons() {
	if p.iconsMoved && !p.animating() {
		p.iconsMoved, p.dirty = false, true
	}
}
