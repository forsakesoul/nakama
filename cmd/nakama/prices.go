package main

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
)

// 公开单价，美元/百万 token，截至 pricesAsOf。
// Claude：https://platform.claude.com/docs/en/about-claude/pricing
// Codex：https://developers.openai.com/api/docs/pricing（Standard；缓存写取 30 分钟档）
const pricesAsOf = "2026-12-26"

type tokenRate struct {
	Input, CacheRead, Write5m, Write1h, Output float64
}

type modelPrice struct {
	base tokenRate
	// long 适用于提示长度大于 over 的请求；over 为 0 表示不分档。
	over int64
	long tokenRate
}

const (
	claudeHaikuOver = 100_000
	codexLongOver   = 272_000
)

func flatPrice(in, read, w5, w1, out float64) modelPrice {
	return modelPrice{base: tokenRate{in, read, w5, w1, out}}
}

func codexPrice(in, read, write, out, longIn, longRead, longWrite, longOut float64) modelPrice {
	return modelPrice{tokenRate{in, read, write, write, out}, codexLongOver, tokenRate{longIn, longRead, longWrite, longWrite, longOut}}
}

var builtinPrices = func() map[string]modelPrice {
	m := map[string]modelPrice{}
	set := func(p modelPrice, names ...string) {
		for _, n := range names {
			m[n] = p
		}
	}
	set(flatPrice(8, 0.20, 10, 16, 40), "claude-fable-5-2", "claude-mythos-5-2")
	set(flatPrice(10, 0.25, 12.50, 20, 50), "claude-fable-5-1", "claude-mythos-5-1")
	set(flatPrice(10, 1, 12.50, 20, 50), "claude-fable-5", "claude-mythos-5")
	set(flatPrice(4, 0.20, 5, 8, 20), "claude-opus-5-6", "claude-opus-5-5")
	set(flatPrice(5, 0.50, 6.25, 10, 25), "claude-opus-5")
	set(flatPrice(2, 0.10, 2.50, 4, 10), "claude-sonnet-5-6", "claude-sonnet-5-5")
	set(flatPrice(2, 0.20, 2.50, 4, 10), "claude-sonnet-5")
	set(modelPrice{tokenRate{0.10, 0.01, 0.125, 0.20, 0.50}, claudeHaikuOver, tokenRate{0.50, 0.05, 0.625, 1, 2.50}}, "claude-haiku-5-5")
	set(codexPrice(8, 0.40, 10, 40, 16, 0.80, 20, 60), "gpt-6.3-astra", "gpt-6.2-astra")
	set(codexPrice(10, 1, 12.50, 50, 20, 2, 25, 75), "gpt-6-astra")
	set(codexPrice(2, 0.10, 2.50, 10, 4, 0.20, 5, 15), "gpt-6.2-sol", "gpt-6.1-sol")
	set(codexPrice(2, 0.20, 2.50, 10, 4, 0.40, 5, 15), "gpt-6-sol")
	set(codexPrice(1, 0.05, 1.25, 5, 2, 0.10, 2.50, 7.50), "gpt-6.1-terra")
	set(codexPrice(0.10, 0.01, 0.125, 0.50, 0.20, 0.02, 0.25, 0.75), "gpt-6-luna")
	return m
}()

// 只去掉日期与方括号后缀：按前缀匹配会给没收录的型号套上别的型号的价格。
var modelSuffixRe = regexp.MustCompile(`(\[[^\]]*\]|-\d{8})+$`)

// priceFor 返回模型单价；custom 为真表示来自配置。
func priceFor(model string, custom map[string]tokenRate) (p modelPrice, isCustom, ok bool) {
	best := ""
	for prefix := range custom {
		if strings.HasPrefix(model, prefix) && len(prefix) > len(best) {
			best = prefix
		}
	}
	if best != "" {
		return modelPrice{base: custom[best]}, true, true
	}
	p, ok = builtinPrices[modelSuffixRe.ReplaceAllString(model, "")]
	return p, false, ok
}

// cost 按这一次请求的提示长度选档，返回美元。
func (p modelPrice) cost(r usageRecord) float64 {
	rate := p.base
	if p.over > 0 && r.prompt > p.over {
		rate = p.long
	}
	// 分项和小于总数时差额按 5 分钟档计。
	w5 := max(r.u.CacheWrite-r.write1h, r.write5m)
	return (float64(r.u.Input)*rate.Input + float64(r.u.CacheRead)*rate.CacheRead + float64(w5)*rate.Write5m +
		float64(r.write1h)*rate.Write1h + float64(r.u.Output)*rate.Output) / 1e6
}

func roundUSD(v float64) float64 { return math.Round(v*1e6) / 1e6 }

// default_profile.token_prices：模型名前缀 → 五个单价（美元/百万 token），优先于内置表，不分档。
func (c *config) tokenPrices() (map[string]tokenRate, error) {
	raw, ok := asMap(c.root["default_profile"])["token_prices"]
	if !ok {
		return nil, nil
	}
	obj, isMap := raw.(map[string]any)
	if !isMap {
		return nil, errors.New(L("default_profile.token_prices 须为对象，键为模型名前缀"))
	}
	out := map[string]tokenRate{}
	for prefix, v := range obj {
		entry, _ := v.(map[string]any)
		var rate tokenRate
		fields := map[string]*float64{"input": &rate.Input, "cache_read": &rate.CacheRead,
			"cache_write_5m": &rate.Write5m, "cache_write_1h": &rate.Write1h, "output": &rate.Output}
		valid := prefix != "" && len(entry) == len(fields)
		for k, dst := range fields {
			n, isNum := entry[k].(float64)
			valid = valid && isNum && n >= 0
			*dst = n
		}
		if !valid {
			return nil, fmt.Errorf(L("default_profile.token_prices[%q] 不合法：键须为非空的模型名前缀，值须恰好包含 input、cache_read、cache_write_5m、cache_write_1h、output 五个非负数"), prefix)
		}
		out[prefix] = rate
	}
	return out, nil
}
