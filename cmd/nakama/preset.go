package main

// up --preset：命名的角色组合与引擎。内置模板只定角色，引擎取配置默认值；default_profile.presets 可增改。

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

var builtinPresets = map[string]string{"solo": "ow", "review": "oaw", "team": "owwaa"}

// presetPlan 是校验通过的模板：owner/worker/advisor 是交给 up 的引擎写法（空表示用默认值），
// *Engine 是解析结果，供确认摘要显示。
type presetPlan struct {
	workers, advisors                        int
	owner, worker, advisor                   string
	ownerEngine, workerEngine, advisorEngine string
}

func (c *config) customPresets() (map[string]any, error) {
	raw, ok := asMap(c.root["default_profile"])["presets"]
	if !ok {
		return nil, nil
	}
	obj, isMap := raw.(map[string]any)
	if !isMap {
		return nil, errors.New(L("default_profile.presets 须为对象，如 {\"pair\": {\"roles\": \"oaw\"}}"))
	}
	return obj, nil
}

func presetNames(custom map[string]any) []string {
	var names []string
	for n := range builtinPresets {
		names = append(names, n)
	}
	for n := range custom {
		names = append(names, n)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// resolvePreset 合并命令行与模板并完整校验（含解析引擎）；优先级：命令行 > 模板 > default_profile。
func (c *config) resolvePreset(name, cliOwner, cliWorker, cliAdvisor string) (p presetPlan, err error) {
	custom, err := c.customPresets()
	if err != nil {
		return p, err
	}
	roles := builtinPresets[name]
	entry := map[string]string{}
	if raw, ok := custom[name]; ok {
		obj, isMap := raw.(map[string]any)
		if !isMap {
			return p, fmt.Errorf(L("预设 %s 不合法：须为对象"), name)
		}
		for k, v := range obj {
			s, isStr := v.(string)
			if k != "roles" && k != "owner" && k != "worker" && k != "advisor" || !isStr || s == "" {
				return p, fmt.Errorf(L("预设 %s 不合法：%s（键只能是 roles、owner、worker、advisor，值为非空字符串）"), name, k)
			}
			entry[k] = s
		}
		roles = entry["roles"]
	} else if roles == "" {
		return p, fmt.Errorf(L("没有名为 %s 的预设；可用：%s"), name, strings.Join(presetNames(custom), ", "))
	}
	if p.workers, p.advisors, err = parseRoles(roles); err != nil {
		return p, fmt.Errorf(L("预设 %s：%v"), name, err)
	}
	if p.advisors == 0 && entry["advisor"] != "" {
		return p, fmt.Errorf(L("预设 %s 的 roles 不含 a，不能指定 advisor 引擎"), name)
	}
	if p.advisors > 0 && cliAdvisor == "none" {
		return p, fmt.Errorf(L("预设 %s 含 a，不能使用 --advisor none。"), name)
	}
	if p.advisors == 0 && cliAdvisor != "" && cliAdvisor != "none" {
		return p, fmt.Errorf(L("预设 %s 不含 a，不能指定 --advisor %s。"), name, cliAdvisor)
	}
	resolve := func(role, cli string) (input, engine string, err error) {
		if input = cli; input == "" {
			input = entry[role]
		}
		if role == "advisor" && (input == "" && c.profileStr(role) == "" || input == "none" || input == "" && c.profileStr(role) == "none") {
			return "", "", fmt.Errorf(L("预设 %s 含 a，但没有配置 Advisor 引擎：请设置 default_profile.advisor，或用 --advisor 指定。"), name)
		}
		if engine, err = c.pickEngine(role, input); err != nil {
			return "", "", fmt.Errorf(L("预设 %s：%v"), name, err)
		}
		if _, ok := parseEngine(engine); !ok || engine == "none" {
			return "", "", fmt.Errorf(L("预设 %s 的 %s 引擎无法识别：%s"), name, role, engine)
		}
		return input, engine, nil
	}
	if p.owner, p.ownerEngine, err = resolve("owner", cliOwner); err != nil {
		return p, err
	}
	if p.worker, p.workerEngine, err = resolve("worker", cliWorker); err != nil {
		return p, err
	}
	if p.advisors > 0 {
		if p.advisor, p.advisorEngine, err = resolve("advisor", cliAdvisor); err != nil {
			return p, err
		}
	} else {
		p.advisor, p.advisorEngine = "none", "none"
	}
	return p, nil
}

// askPreset 只在配置了自定义模板时提问；回车返回空名，走原来的逐项选择。
func (a *app) askPreset(cfg *config, custom map[string]any) (string, presetPlan, error) {
	a.outf("%s", L("\n可用预设：\n"))
	for _, n := range presetNames(custom) {
		roles := builtinPresets[n]
		if obj := asMap(custom[n]); obj != nil {
			roles = asStr(obj["roles"])
		}
		a.outf("  %s → %s\n", n, roles)
	}
	for {
		a.outf("%s", L("预设名称 [直接回车逐项选择]: "))
		in, err := a.readLine()
		if err != nil {
			return "", presetPlan{}, a.fail(L("输入结束，已取消（未创建任何内容）。"))
		}
		if in == "" {
			return "", presetPlan{}, nil
		}
		p, err := cfg.resolvePreset(in, "", "", "")
		if err != nil {
			a.outf("%v\n", err)
			continue
		}
		return in, p, nil
	}
}
