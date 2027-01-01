package main

import (
	"math"
	"strconv"
)

// 小景的像素画法。颜色是 256 色号。

type scenePixels struct {
	w, h int
	c    []uint8
}

func (g *scenePixels) set(x, y int, c uint8) {
	if x >= 0 && x < g.w && y >= 0 && y < g.h {
		g.c[y*g.w+x] = c
	}
}

// sprite 把字符画贴到 (x, y)；pal 里没有的字符透明。
func (g *scenePixels) sprite(x, y int, art []string, pal map[byte]uint8) {
	for j, line := range art {
		for i := range len(line) {
			if c, ok := pal[line[i]]; ok {
				g.set(x+i, y+j, c)
			}
		}
	}
}

var (
	sceneBoat = []string{".....m.....", ".....mw....", ".....mww...", ".....mwww..", ".....mwwww.", ".....m.....", "bbbbbbbbbbb", ".ddddddddd."}
	sceneFurl = []string{".....m.....", ".....m.....", ".....mw....", ".....mw....", ".....mw....", ".....m.....", "bbbbbbbbbbb", ".ddddddddd."}
	sceneHull = map[byte]uint8{'w': 230, 'r': 167, 'm': 58, 'b': 130, 'd': 94, 'f': 208, 'p': 223, 'k': 235}
)

func (s *panelScene) viewCells(spec sceneSpec) [][]sceneCell {
	w, h := spec.width, spec.height*2
	g := &scenePixels{w, h, make([]uint8, w*h)}
	t := sceneStill
	bob := 0
	if s.motion {
		t = s.tick
		bob = t % 2
	}
	state := spec.state
	night := state == sceneIdle || state == sceneClosed
	sky, sea, crest := uint8(153), uint8(31), uint8(116)
	switch {
	case night:
		sky, sea, crest = 17, 23, 24
	case state == sceneStop:
		sky, sea, crest = 109, 66, 67
	case state == sceneYou:
		sky = 216
	}
	horizon := h - 5
	for y := range h {
		for x := range w {
			if y < horizon {
				g.set(x, y, sky)
			} else {
				g.set(x, y, sea)
			}
		}
	}
	switch {
	case night:
		g.sprite(w-9, 2, []string{".mm", "mmm", "mm.", ".mm"}, map[byte]uint8{'m': 229})
		for i, p := range [][2]int{{4, 2}, {12, 4}, {20, 1}, {29, 5}, {38, 3}, {7, 7}} {
			if (i+t)%3 != 0 {
				g.set(p[0], p[1], 189)
			}
		}
	default:
		if state != sceneStop {
			sun := uint8(222)
			if state == sceneYou {
				sun = 166
			}
			g.sprite(w-8, 1, []string{".ss.", "ssss", "ssss", ".ss."}, map[byte]uint8{'s': sun})
		}
		cloud := uint8(231)
		if state == sceneStop {
			cloud = 66
		}
		for _, p := range [][2]int{{3, 2}, {22, 3}} {
			g.sprite((p[0]+t/2)%(w+8)-4, p[1], []string{".ccc..", "cccccc"}, map[byte]uint8{'c': cloud})
		}
	}
	x := w/2 - 6
	switch {
	case state == sceneOn:
		x = (t*2)%(w+12) - 11
	case night:
		x = 10
	}
	y := horizon - 7
	if state != sceneStop {
		y += bob
	}
	if night || state == sceneNew {
		g.sprite(w-15, horizon-7, []string{".g.g.g..", "gggggg..", ".gtgg...", "...t....", "...t....", "..ttyy..", "yyyyyyyy"},
			map[byte]uint8{'g': 71, 't': 94, 'y': 186})
	}
	if state != sceneClosed {
		art := sceneBoat
		if state == sceneStop || night {
			art = sceneFurl
		}
		g.sprite(x, y, art, sceneHull)
		if state == sceneYou {
			flag := []string{"ff.", "fff"}
			if t%2 == 1 {
				flag = []string{"fff", "fff"}
			}
			g.sprite(x+5, y-3, flag, sceneHull)
			g.sprite(x+15, y-2, []string{"f", "f", "f", ".", "f"}, sceneHull)
		}
		g.sprite(x+1, y+3, []string{"p", "k", "k"}, sceneHull)
		if night {
			g.set(x-1, y+4, 254)
			for j := y + 5; j < h-1; j++ {
				g.set(x-2, j, 252)
			}
		}
		if state == sceneStop {
			for j := y + 8; j < h-2; j++ {
				g.set(x+1, j, 253)
			}
			g.sprite(x, h-2, []string{"k.k", ".k."}, sceneHull)
		}
	}
	waves := 0
	if s.motion {
		waves = t
	}
	for X := range w {
		for j := range 3 {
			if (X+j*3+waves/2)%7 < 2 {
				g.set(X, horizon+j*2, crest)
			}
		}
	}
	if state == sceneNew {
		colors := []uint8{204, 221, 114}
		for i, p := range [][2]int{{8, 3}, {20, 2}, {31, 5}} {
			r := float64((t+i)%3 + 1)
			for _, d := range [][2]float64{{1, 0}, {-1, 0}, {0, 1}, {0, -1}, {.7, .7}, {-.7, .7}, {.7, -.7}, {-.7, -.7}} {
				g.set(int(math.Round(float64(p[0])+d[0]*r*1.4)), int(math.Round(float64(p[1])+d[1]*r)), colors[i])
			}
		}
	}
	// 两行像素合成一行字：上半块用前景色，下半块用背景色。
	out := make([][]sceneCell, spec.height)
	// 同一种上下配色只拼一次样式串。
	cells := map[[2]uint8]sceneCell{}
	for row := range out {
		out[row] = make([]sceneCell, w)
		for col := range w {
			top, bottom := g.c[2*row*w+col], g.c[(2*row+1)*w+col]
			cell, ok := cells[[2]uint8{top, bottom}]
			if !ok {
				cell = sceneCell{" ", "48;5;" + strconv.Itoa(int(bottom))}
				if top != bottom {
					cell = sceneCell{"▀", "38;5;" + strconv.Itoa(int(top)) + ";48;5;" + strconv.Itoa(int(bottom))}
				}
				cells[[2]uint8{top, bottom}] = cell
			}
			out[row][col] = cell
		}
	}
	return out
}
