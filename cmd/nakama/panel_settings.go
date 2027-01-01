package main

// 面板设置：配置文件里的 panel.icons 与 panel.motion。

import "fmt"

const (
	iconsVoyage  = "voyage"
	iconsAnimals = "animals"
	iconsNone    = "none"
)

type panelSettings struct {
	icons  string
	motion bool
}

// panelSettings 读不认识的值时用默认值，并把要提示的话一起返回。
func (c *config) panelSettings() (s panelSettings, warn []string) {
	s = panelSettings{icons: iconsVoyage, motion: true}
	raw, ok := c.root["panel"]
	if !ok {
		return s, nil
	}
	obj, isMap := raw.(map[string]any)
	if !isMap {
		return s, []string{L("配置里的 panel 须为对象，已用默认值")}
	}
	if v, ok := obj["icons"]; ok {
		switch x := asStr(v); x {
		case iconsVoyage, iconsAnimals, iconsNone:
			s.icons = x
		default:
			warn = append(warn, fmt.Sprintf(L("panel.icons 只能是 voyage、animals、none，已用 %s"), s.icons))
		}
	}
	if v, ok := obj["motion"]; ok {
		switch asStr(v) {
		case "on":
		case "off":
			s.motion = false
		default:
			warn = append(warn, L("panel.motion 只能是 on、off，已用 on"))
		}
	}
	return s, warn
}
