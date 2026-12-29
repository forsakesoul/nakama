package main

// 公开单价取自 models.dev：新编组建好后在后台获取一次，缓存在状态目录；report、clean 只读缓存，从不联网。
// 任何一步失败都保留旧缓存，不影响发起它的命令。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	priceURL       = "https://models.dev/api.json"
	priceCacheName = "model-prices.json"
	priceLockName  = "model-prices.lock"
	priceSchema    = 1
	priceMaxBytes  = 32 << 20
	priceMaxRate   = 1e6 // 美元/百万 token；超过即视为数据错误
)

var (
	priceTimeout = 10 * time.Second
	// priceTransport 为 nil 时用默认 Transport（沿用代理环境变量）；测试替换它。
	priceTransport http.RoundTripper
)

// 模型家族 → 原厂。只从原厂取价：其他服务商的同名条目可能是转售价。
var priceVendors = []struct {
	provider string
	prefixes []string
}{
	{"anthropic", []string{"claude-"}},
	{"openai", []string{"gpt-", "o1", "o3", "o4"}},
	{"google", []string{"gemini-"}},
	{"deepseek", []string{"deepseek-"}},
	{"alibaba", []string{"qwen"}},
	{"xai", []string{"grok-"}},
	{"moonshotai", []string{"kimi-"}},
	{"zai", []string{"glm-"}},
	{"minimax", []string{"minimax"}},
	{"mistral", []string{"mistral-", "codestral-", "devstral-", "magistral-", "ministral-", "pixtral-", "open-mistral", "open-mixtral"}},
}

func priceVendor(model string) string {
	model = strings.ToLower(model)
	for _, v := range priceVendors {
		for _, p := range v.prefixes {
			if strings.HasPrefix(model, p) {
				return v.provider
			}
		}
	}
	return ""
}

// fetchedRate 保留缺字段与显式 0 的区别。
type fetchedRate struct {
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cache_read,omitempty"`
	CacheWrite *float64 `json:"cache_write,omitempty"`
}

type fetchedModel struct {
	fetchedRate
	Over int64        `json:"over,omitempty"`
	Long *fetchedRate `json:"long,omitempty"`
}

type priceCache struct {
	Schema  int                     `json:"schema"`
	Fetched string                  `json:"fetched"` // 价格下载日期
	Checked string                  `json:"checked"` // 最近一次确认未变的日期
	ETag    string                  `json:"etag,omitempty"`
	Wanted  string                  `json:"wanted"` // price_models 的指纹；变化后旧 ETag 不再适用
	Models  map[string]fetchedModel `json:"models"` // 键为 服务商/模型 id
}

func (f fetchedModel) valid() bool {
	rates := []*fetchedRate{&f.fetchedRate}
	if f.Long != nil {
		rates = append(rates, f.Long)
	}
	for _, r := range rates {
		// 缺失与 0 是两回事：缺输入或输出价、两者同为 0 都不能计价。
		if r.Input == nil || r.Output == nil || *r.Input == 0 && *r.Output == 0 {
			return false
		}
		for _, v := range []*float64{r.Input, r.Output, r.CacheRead, r.CacheWrite} {
			if v != nil && !(*v >= 0 && *v <= priceMaxRate) {
				return false
			}
		}
	}
	return (f.Over > 0) == (f.Long != nil) && f.Over >= 0
}

// loadPriceCache 返回可用的缓存；缺失、损坏或结构版本不同时返回 nil。
func loadPriceCache(dir string) *priceCache {
	file, err := os.Open(filepath.Join(dir, priceCacheName))
	if err != nil {
		return nil
	}
	defer file.Close()
	b, err := io.ReadAll(io.LimitReader(file, priceMaxBytes+1))
	var c priceCache
	if err != nil || len(b) > priceMaxBytes || json.Unmarshal(b, &c) != nil || c.Schema != priceSchema || len(c.Models) == 0 {
		return nil
	}
	for _, m := range c.Models {
		if !m.valid() {
			return nil
		}
	}
	return &c
}

type sourceRate struct {
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cache_read"`
	CacheWrite *float64 `json:"cache_write"`
	Tier       *struct {
		Type string `json:"type"`
		Size int64  `json:"size"`
	} `json:"tier"`
}

func (s sourceRate) rate() (fetchedRate, error) {
	for _, v := range []*float64{s.Input, s.Output, s.CacheRead, s.CacheWrite} {
		if v != nil && !(*v >= 0 && *v <= priceMaxRate && !math.IsNaN(*v)) {
			return fetchedRate{}, errors.New("price out of range")
		}
	}
	return fetchedRate{s.Input, s.Output, s.CacheRead, s.CacheWrite}, nil
}

// usable：输入、输出都给了且不同为 0。
func (s sourceRate) usable() bool {
	return s.Input != nil && s.Output != nil && (*s.Input != 0 || *s.Output != 0)
}

// parsePrices 只取用得到的条目。单条不可用（缺价、多个分档）跳过；数值越界说明整份数据不可信。
func parsePrices(b []byte, wanted []string) (map[string]fetchedModel, error) {
	var providers map[string]struct {
		Models map[string]struct {
			Cost *struct {
				sourceRate
				Tiers []sourceRate `json:"tiers"`
			} `json:"cost"`
		} `json:"models"`
	}
	if err := json.Unmarshal(b, &providers); err != nil {
		return nil, err
	}
	out := map[string]fetchedModel{}
	for name, p := range providers {
		vendor := slices.ContainsFunc(priceVendors, func(v struct {
			provider string
			prefixes []string
		}) bool {
			return v.provider == name
		})
		for id, m := range p.Models {
			key := name + "/" + id
			if m.Cost == nil || !vendor && !slices.Contains(wanted, key) {
				continue
			}
			base, err := m.Cost.rate()
			if err != nil {
				return nil, fmt.Errorf("%s: %w", key, err)
			}
			entry, ok := fetchedModel{fetchedRate: base}, m.Cost.usable() && len(m.Cost.Tiers) <= 1
			for _, t := range m.Cost.Tiers {
				long, err := t.rate()
				if err != nil {
					return nil, fmt.Errorf("%s: %w", key, err)
				}
				if t.Tier == nil || t.Tier.Type != "context" || t.Tier.Size <= 0 || !t.usable() {
					ok = false
					continue
				}
				entry.Over, entry.Long = t.Tier.Size, &long
			}
			if ok {
				out[key] = entry
			}
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no usable price")
	}
	return out, nil
}

func wantedPrices(overrides map[string]string) (keys []string, sum string) {
	for _, v := range overrides {
		keys = append(keys, v)
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	h := sha256.Sum256([]byte(strings.Join(keys, "\n")))
	return keys, hex.EncodeToString(h[:8])
}

// fetchPrices 返回应写入的缓存。只读网络与参数，不碰任何状态。
func fetchPrices(ctx context.Context, transport http.RoundTripper, old *priceCache, wanted []string, sum, today string) (*priceCache, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, priceURL, nil)
	if err != nil {
		return nil, err
	}
	conditional := old != nil && old.ETag != "" && old.Wanted == sum
	if conditional {
		req.Header.Set("If-None-Match", old.ETag)
	}
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotModified && conditional:
		next := *old
		next.Checked = today
		return &next, nil
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, priceMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > priceMaxBytes {
		return nil, errors.New("price list too large")
	}
	models, err := parsePrices(b, wanted)
	if err != nil {
		return nil, err
	}
	return &priceCache{Schema: priceSchema, Fetched: today, Checked: today, ETag: resp.Header.Get("ETag"), Wanted: sum, Models: models}, nil
}

// priceRefresh 是一次后台获取；刷新锁持有到写完缓存，旧响应盖不掉新缓存。
type priceRefresh struct {
	dir    string
	lock   *os.File
	cancel context.CancelFunc
	ctx    context.Context
	done   chan *priceCache
}

// startPriceRefresh 在后台获取单价；关闭了获取、或另一个进程正在获取时什么都不做。
func (a *app) startPriceRefresh(cfg *config) {
	if a.prices != nil || !cfg.priceFetch() {
		return
	}
	dir := a.st.base().dir
	lock, err := os.OpenFile(filepath.Join(dir, priceLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return
	}
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		lock.Close()
		return
	}
	// 配置写错时照常取原厂价；报错留给 report。
	overrides, _ := cfg.priceModels()
	wanted, sum := wantedPrices(overrides)
	old := loadPriceCache(dir)
	ctx, cancel := context.WithTimeout(context.Background(), priceTimeout)
	done := make(chan *priceCache, 1)
	today := time.Now().UTC().Format("2006-01-02")
	transport := priceTransport // 在起 goroutine 前取好
	go func() {
		c, err := fetchPrices(ctx, transport, old, wanted, sum, today)
		if err != nil {
			c = nil
		}
		done <- c
	}()
	a.prices = &priceRefresh{dir: dir, lock: lock, cancel: cancel, ctx: ctx, done: done}
}

// finishPriceRefresh 在释放锁之后调用：成功的命令最多等到获取超时，失败或被中断就放弃。
func (a *app) finishPriceRefresh(failed bool) {
	p := a.prices
	if p == nil {
		return
	}
	a.prices = nil
	defer p.lock.Close()
	defer p.cancel()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for !failed && !a.stop.Load() {
		select {
		case c := <-p.done:
			if c != nil {
				if b, err := json.Marshal(c); err == nil {
					_ = writeAtomic(filepath.Join(p.dir, priceCacheName), b)
				}
			}
			return
		case <-p.ctx.Done():
			// 超时与结果同时到达时仍优先取结果。
			if len(p.done) == 0 {
				return
			}
		case <-tick.C:
		}
	}
}
