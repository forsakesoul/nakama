package main

import (
	"errors"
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
	// noBase、noLong 标出各档里来源没给的缓存单价。
	noBase, noLong missingRate
}

type missingRate struct{ read, write5m, write1h bool }

const (
	claudeHaikuOver = 100_000
	codexLongOver   = 272_000
)

func flatPrice(in, read, w5, w1, out float64) modelPrice {
	return modelPrice{base: tokenRate{in, read, w5, w1, out}}
}

func codexPrice(in, read, write, out, longIn, longRead, longWrite, longOut float64) modelPrice {
	return modelPrice{base: tokenRate{in, read, write, write, out}, over: codexLongOver, long: tokenRate{longIn, longRead, longWrite, longWrite, longOut}}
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
	set(modelPrice{base: tokenRate{0.10, 0.01, 0.125, 0.20, 0.50}, over: claudeHaikuOver, long: tokenRate{0.50, 0.05, 0.625, 1, 2.50}}, "claude-haiku-5-5")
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

// geminiTierRe 是 agy 模型名上的思考档位后缀，价目按不带档位的型号。
var geminiTierRe = regexp.MustCompile(`-(minimal|low|medium|high|h|m|l)$`)

// 单价来源。
const (
	sourceCustom  = "custom"
	sourceModels  = "models.dev"
	sourceBuiltin = "builtin"
)

type pricedBy struct {
	price  modelPrice
	source string
}

// priceBook 是一次 report 用到的全部单价来源。
type priceBook struct {
	custom    map[string]tokenRate
	overrides map[string]string // 模型名 → 服务商/模型 id
	cache     *priceCache
}

// candidates 按优先级列出模型可用的单价。token_prices 与 price_models 是用户的指定，不再换别的来源；
// mapped 为真表示走的是 price_models。
func (b priceBook) candidates(model string) (out []pricedBy, mapped bool) {
	best := ""
	for prefix := range b.custom {
		if strings.HasPrefix(model, prefix) && len(prefix) > len(best) {
			best = prefix
		}
	}
	if best != "" {
		return []pricedBy{{modelPrice{base: b.custom[best]}, sourceCustom}}, false
	}
	bare := modelSuffixRe.ReplaceAllString(model, "")
	if strings.HasPrefix(model, "gemini-") {
		bare = geminiTierRe.ReplaceAllString(bare, "")
	}
	fetched := func(key string) {
		if b.cache == nil {
			return
		}
		if m, ok := b.cache.Models[key]; ok {
			provider, _, _ := strings.Cut(key, "/")
			out = append(out, pricedBy{m.price(provider == "anthropic"), sourceModels})
		}
	}
	for _, name := range []string{model, bare} {
		if key, ok := b.overrides[name]; ok {
			fetched(key)
			return out, true
		}
	}
	if vendor := priceVendor(model); vendor != "" && b.cache != nil {
		key := vendor + "/" + model
		if _, ok := b.cache.Models[key]; !ok {
			key = vendor + "/" + bare
		}
		fetched(key)
	}
	if p, ok := builtinPrices[bare]; ok {
		out = append(out, pricedBy{p, sourceBuiltin})
	}
	return out, false
}

// price 把缓存条目换成计价表。cache_write 是 5 分钟档；1 小时档只对原厂 Claude 按输入价 2 倍推出。
func (m fetchedModel) price(claude bool) modelPrice {
	rate := func(r fetchedRate) (out tokenRate, missing missingRate) {
		out = tokenRate{Input: *r.Input, Output: *r.Output}
		if r.CacheRead != nil {
			out.CacheRead = *r.CacheRead
		} else {
			missing.read = true
		}
		if r.CacheWrite != nil {
			out.Write5m = *r.CacheWrite
		} else {
			missing.write5m = true
		}
		if claude {
			out.Write1h = 2 * *r.Input
		} else {
			missing.write1h = true
		}
		return out, missing
	}
	var p modelPrice
	p.base, p.noBase = rate(m.fetchedRate)
	if m.Long != nil {
		p.over = m.Over
		p.long, p.noLong = rate(*m.Long)
	}
	return p
}

// pick 为一个成员的一个模型选单价：要能给它实际用到的每一档、每一项计价。
func (b priceBook) pick(model string, records []*usageRecord) (chosen pricedBy, mapped, ok bool) {
	candidates, mapped := b.candidates(model)
next:
	for _, c := range candidates {
		for _, r := range records {
			if !c.price.covers(*r) {
				continue next
			}
		}
		return c, mapped, true
	}
	return pricedBy{}, mapped, false
}

// rateFor 按这一次请求的提示长度选档。
func (p modelPrice) rateFor(r usageRecord) (tokenRate, missingRate) {
	if p.over > 0 && r.prompt > p.over {
		return p.long, p.noLong
	}
	return p.base, p.noBase
}

// writes 返回缓存写按 5 分钟档与 1 小时档计的量；分项和小于总数时差额按 5 分钟档计。
func (r usageRecord) writes() (w5, w1 int64) {
	return max(r.u.CacheWrite-r.write1h, r.write5m), r.write1h
}

func (p modelPrice) covers(r usageRecord) bool {
	_, no := p.rateFor(r)
	w5, w1 := r.writes()
	return !(no.read && r.u.CacheRead > 0 || no.write5m && w5 > 0 || no.write1h && w1 > 0)
}

// cost 返回这一次请求的美元金额。
func (p modelPrice) cost(r usageRecord) float64 {
	rate, _ := p.rateFor(r)
	w5, w1 := r.writes()
	return (float64(r.u.Input)*rate.Input + float64(r.u.CacheRead)*rate.CacheRead + float64(w5)*rate.Write5m +
		float64(w1)*rate.Write1h + float64(r.u.Output)*rate.Output) / 1e6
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
			return nil, lerrf(L("default_profile.token_prices[%q] 不合法：键须为非空的模型名前缀，值须恰好包含 input、cache_read、cache_write_5m、cache_write_1h、output 五个非负数"), prefix)
		}
		out[prefix] = rate
	}
	return out, nil
}

// priceFetch：default_profile.price_fetch=false 关闭联网取价。
func (c *config) priceFetch() bool {
	b, ok := asMap(c.root["default_profile"])["price_fetch"].(bool)
	return b || !ok
}

// default_profile.price_models：模型名 → "服务商/模型 id"（models.dev），按第一个 / 分割。
func (c *config) priceModels() (map[string]string, error) {
	raw, ok := asMap(c.root["default_profile"])["price_models"]
	if !ok {
		return nil, nil
	}
	obj, isMap := raw.(map[string]any)
	if !isMap {
		return nil, errors.New(L("default_profile.price_models 须为对象，键为模型名"))
	}
	out := map[string]string{}
	for model, v := range obj {
		target := asStr(v)
		provider, id, found := strings.Cut(target, "/")
		if model == "" || !found || provider == "" || id == "" {
			return nil, lerrf(L("default_profile.price_models[%q] 不合法：值须为“服务商/模型 id”"), model)
		}
		out[model] = target
	}
	return out, nil
}
