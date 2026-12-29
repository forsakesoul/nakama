package main

import (
	"context"
	"encoding/json"
	"github.com/forsakesoul/nakama/internal/runtime/herdr"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// 精简的 models.dev 样本：原厂条目、同名转售价、免费、多分档与带分档的条目。
const priceSample = `{
 "anthropic":{"models":{
  "claude-opus-5-6":{"cost":{"input":4,"output":20,"cache_read":0.2,"cache_write":5}},
  "claude-new-9":{"cost":{"input":1,"output":2,"cache_read":0.1,"cache_write":1.5}},
  "claude-haiku-5-5":{"cost":{"input":0.1,"output":0.5,"cache_read":0.01,"cache_write":0.125,"tiers":[{"input":0.5,"output":2.5,"cache_read":0.05,"cache_write":0.625,"tier":{"type":"context","size":100000}}]}},
  "claude-nocost":{}
 }},
 "openai":{"models":{"gpt-9":{"cost":{"input":1,"output":2}},"gpt-6-sol":{"cost":{"input":2,"output":10}}}},
 "moonshotai":{"models":{"kimi-k3":{"cost":{"input":2,"output":4}}}},
 "alibaba":{"models":{
  "kimi-k3":{"cost":{"input":99,"output":99}},
  "qwen-multi":{"cost":{"input":1,"output":2,"tiers":[{"input":2,"output":3,"tier":{"type":"context","size":1}},{"input":3,"output":4,"tier":{"type":"context","size":2}}]}},
  "qwen-free":{"cost":{"input":0,"output":0}},
  "qwen-half":{"cost":{"input":1}},
  "qwen-odd":{"cost":{"input":1,"output":2,"tiers":[{"input":2,"output":3,"tier":{"type":"batch","size":5}}]}}
 }},
 "reseller":{"models":{"claude-only-resold":{"cost":{"input":9,"output":9}},"vendor/x-1":{"cost":{"input":3,"output":6,"cache_read":0,"cache_write":0}}}}
}`

func sampleCache(t *testing.T, wanted ...string) *priceCache {
	t.Helper()
	models, err := parsePrices([]byte(priceSample), wanted)
	if err != nil {
		t.Fatal(err)
	}
	return &priceCache{Schema: priceSchema, Fetched: "2026-01-02", Checked: "2026-01-02", Models: models}
}

func TestParsePrices(t *testing.T) {
	c := sampleCache(t, "reseller/vendor/x-1")
	var keys []string
	for k := range c.Models {
		keys = append(keys, k)
	}
	eq(t, len(keys), 8, strings.Join(keys, " "))
	for _, skip := range []string{"alibaba/qwen-multi", "alibaba/qwen-free", "alibaba/qwen-half", "alibaba/qwen-odd", "anthropic/claude-nocost", "reseller/claude-only-resold"} {
		if _, ok := c.Models[skip]; ok {
			t.Errorf("不应收录 %s", skip)
		}
	}
	for name, bad := range map[string]string{
		"坏 JSON": `{`,
		"空结果":    `{"anthropic":{"models":{}}}`,
		"负数":     `{"openai":{"models":{"gpt-9":{"cost":{"input":1,"output":-1}}}}}`,
		"过大":     `{"openai":{"models":{"gpt-9":{"cost":{"input":1,"output":2,"cache_read":1e7}}}}}`,
		"溢出":     `{"openai":{"models":{"gpt-9":{"cost":{"input":1e999,"output":2}}}}}`,
		"分档负数":   `{"openai":{"models":{"gpt-9":{"cost":{"input":1,"output":2,"tiers":[{"input":-1,"output":2,"tier":{"type":"context","size":5}}]}}}}}`,
	} {
		if _, err := parsePrices([]byte(bad), nil); err == nil {
			t.Errorf("%s 应整份丢弃", name)
		}
	}
}

func TestPriceBookOrder(t *testing.T) {
	overrides := map[string]string{"x-1": "reseller/vendor/x-1", "claude-new-9": "openai/gpt-9", "gone": "openai/absent", "claude-opus-5-6": "openai/absent"}
	b := priceBook{
		custom:    map[string]tokenRate{"gpt-9-mine": {Input: 7}},
		overrides: overrides,
		cache:     sampleCache(t, "reseller/vendor/x-1", "openai/gpt-9"),
	}
	rec := func(in, read, write int64) []*usageRecord {
		return []*usageRecord{{prompt: in + read + write, u: tokenUsage{Input: in, CacheRead: read, CacheWrite: write}}}
	}
	for _, c := range []struct {
		model, source string
		input         float64
		records       []*usageRecord
	}{
		{"gpt-9-mine-x", sourceCustom, 7, rec(1, 0, 0)},
		{"claude-new-9", sourceModels, 1, rec(1, 1, 1)}, // price_models 指向无缓存价的 openai/gpt-9
		{"x-1", sourceModels, 3, rec(1, 1, 1)},
		{"gpt-9", sourceModels, 1, rec(1, 0, 0)},
		{"gpt-9-20260101[1m]", sourceModels, 1, rec(1, 0, 0)},
		{"kimi-k3", sourceModels, 2, rec(1, 0, 0)}, // 只取原厂
		{"claude-only-resold", "", 0, rec(1, 0, 0)},
		{"mystery-1", "", 0, rec(1, 0, 0)},
		{"gpt-6-sol", sourceModels, 2, rec(1, 0, 0)},
		{"gpt-6-sol", sourceBuiltin, 2, rec(1, 1, 0)}, // 缓存条目缺缓存读价，退回内置
		{"gpt-9", "", 0, rec(1, 1, 0)},
		{"gone", "", 0, rec(1, 0, 0)},
		{"claude-opus-5-6", "", 0, rec(1, 0, 0)}, // 显式指定取不到时不换别的来源
	} {
		if c.model == "claude-new-9" {
			c.records = rec(1, 0, 0)
		}
		got, mapped, ok := b.pick(c.model, c.records)
		eq(t, got.source, c.source, c.model)
		eq(t, ok, c.source != "", c.model)
		if ok {
			eq(t, got.price.base.Input, c.input, c.model)
		}
		_, isMapped := overrides[c.model]
		eq(t, mapped, isMapped, c.model+" mapped")
	}
}

func TestFetchedPriceTiersAndWrites(t *testing.T) {
	b := priceBook{cache: sampleCache(t)}
	p, _, ok := b.pick("claude-haiku-5-5", nil)
	eq(t, ok && p.source == sourceModels, true, "取缓存")
	at := func(prompt int64) float64 { r, _ := p.price.rateFor(usageRecord{prompt: prompt}); return r.Input }
	eq(t, at(100000), 0.1, "等于分界走低档")
	eq(t, at(100001), 0.5, "超过分界走高档")
	eq(t, p.price.base.Write1h, 0.2, "原厂 Claude 的 1 小时档按输入价两倍")
	eq(t, p.price.long.Write1h, 1.0, "高档同样推算")

	gpt := []*usageRecord{{prompt: 1, write1h: 1, u: tokenUsage{CacheWrite: 1}}}
	_, _, ok = priceBook{overrides: map[string]string{"m": "reseller/vendor/x-1"}, cache: sampleCache(t, "reseller/vendor/x-1")}.pick("m", gpt)
	eq(t, ok, false, "其他来源不推 1 小时档")
}

// 内置价与取到的价相同时，同一份记录金额不变。
func TestFetchedPriceMatchesBuiltin(t *testing.T) {
	used := func() (s usageSet) {
		s.add(usageRecord{id: "a", model: "claude-opus-5-6", prompt: 10, write5m: 300, write1h: 400, u: tokenUsage{1000, 2000, 700, 500}})
		s.add(usageRecord{id: "b", model: "claude-haiku-5-5", prompt: 100001, u: tokenUsage{40001, 30000, 30000, 1000}})
		return s
	}
	var before, after reportMember
	before.priceMember(used(), priceBook{})
	sources := after.priceMember(used(), priceBook{cache: sampleCache(t)})
	eq(t, sources[sourceModels] && !sources[sourceBuiltin], true, "用了缓存")
	eq(t, *after.CostUSD, *before.CostUSD, "金额一致")
}

// 同一模型里有一次请求无法计价时，合计与各轮都不给金额。
func TestReportPriceSourcesAndConsistency(t *testing.T) {
	r := newReportEnv(t)
	r.claudeMember("A1", costSession(1), usageRow(0, "a", "claude-new-9", 1000, 0, 0, 0, 1000, ""))
	r.claudeMember("A2", costSession(2), usageRow(0, "b", "claude-opus-5-6", 1000, 0, 0, 0, 1000, ""))
	dir := newStore().dir
	write := func(c *priceCache) {
		b, _ := json.Marshal(c)
		if err := writeAtomic(filepath.Join(dir, priceCacheName), b); err != nil {
			t.Fatal(err)
		}
	}
	// 只用内置表时与以前一样。
	text := r.mustRun("report", "--team", r.id, "--task", "op")
	has(t, text, "（内置单价截至 "+pricesAsOf+"）", "内置原文")
	v, raw := r.report()
	eq(t, v.PriceSources == nil && !strings.Contains(raw, "price_sources") && !strings.Contains(raw, "models_dev_date"), true, "不加字段")

	write(sampleCache(t))
	priceTransport = roundTrip(func(*http.Request) (*http.Response, error) {
		t.Error("report 不应联网")
		return nil, context.Canceled
	})
	t.Cleanup(func() { priceTransport = noNetwork{} })
	text = r.mustRun("report", "--team", r.id, "--task", "op")
	has(t, text, "（models.dev 单价（2026-01-02 获取））", "来源与日期")
	has(t, text, "token 合计 ≥4K，金额合计 ≥$", "token 总数")
	v, _ = r.report()
	eq(t, v.ModelsDevDate+" "+strings.Join(v.PriceSources, ","), "2026-01-02 models.dev", "来源字段")
	eq(t, v.CustomPrices, false, "不是自定义单价")

	// 清理时的历史小结带同样的来源。
	history := func() (e historyEntry) {
		a := &app{stdout: &syncBuf{}, stderr: &syncBuf{}, root: r.repoRoot, st: newStore()}
		a.rt = herdr.Runtime{Stdout: a.stdout, Stderr: a.stderr}
		line, err := a.historyLine(mustLoad(t, r.id), r.sub, "op", nil, false, false, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatal(err)
		}
		return e
	}
	h := history()
	eq(t, h.ModelsDevDate+" "+strings.Join(h.PriceSources, ","), "2026-01-02 models.dev", "历史来源")

	// 混合来源；缺 token 数据时总数标下限。
	r.claudeMember("A3", costSession(3), usageRow(0, "c", "claude-opus-5", 10, 0, 0, 0, 10, ""))
	r.reqTo(0, "O1-009", "W1", "claude", costSession(9))
	text = r.mustRun("report", "--team", r.id, "--task", "op")
	has(t, text, "（内置单价截至 "+pricesAsOf+"；models.dev 单价（2026-01-02 获取））", "混合")

	// price_models 指向没缓存的条目。
	r.rawConfig(`{"default_profile":{"price_models":{"claude-new-9":"openai/absent"}}}`)
	v, _ = r.report()
	a1 := v.member(t, "A1")
	eq(t, a1.CostUSD == nil && strings.Contains(strings.Join(a1.CostReasons, " "), "price_models_unavailable"), true, "无单价并写原因")
	has(t, r.mustRun("report", "--team", r.id, "--task", "op"), "price_models 指定的条目没有缓存到可用单价", "原因")
	for _, bad := range []string{`[]`, `{"m":"openai"}`, `{"m":"/x"}`, `{"m":"openai/"}`, `{"":"a/b"}`, `{"m":1}`} {
		r.rawConfig(`{"default_profile":{"price_models":` + bad + `}}`)
		has(t, r.mustFail("report", "--team", r.id, "--task", "op"), "price_models", bad)
	}

	// 损坏或版本不同的缓存当作没有。
	for _, bad := range []string{`{`, `{"schema":99,"models":{"a/b":{"input":1,"output":1}}}`,
		`{"schema":1,"models":{"anthropic/claude-new-9":{"input":-1,"output":1}}}`,
		`{"schema":1,"models":{"anthropic/claude-new-9":{"input":1,"output":1,"over":5}}}`,
		`{"schema":1,"models":{"openai/gpt-9":{}}}`,
		`{"schema":1,"models":{"openai/gpt-9":null}}`,
		`{"schema":1,"models":{"openai/gpt-9":{"output":2}}}`,
		`{"schema":1,"models":{"openai/gpt-9":{"input":2}}}`,
		`{"schema":1,"models":{"openai/gpt-9":{"input":null,"output":2}}}`,
		`{"schema":1,"models":{"openai/gpt-9":{"input":0,"output":0}}}`,
		`{"schema":1,"models":{"openai/gpt-9":{"input":1,"output":2,"over":5,"long":{"output":3}}}}`,
		`{"schema":1,"models":{"openai/gpt-9":{"input":1,"output":2,"over":5,"long":{}}}}`} {
		os.WriteFile(filepath.Join(dir, priceCacheName), []byte(bad), 0o600)
		eq(t, loadPriceCache(dir) == nil, true, bad)
	}
	os.WriteFile(filepath.Join(dir, priceCacheName), []byte(`{"schema":1,"models":{"openai/gpt-9":{"input":0,"output":2}}}`), 0o600)
	eq(t, loadPriceCache(dir) != nil, true, "单项为 0 合法")
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func reply(status int, body string, header ...string) *http.Response {
	h := http.Header{}
	for i := 0; i+1 < len(header); i += 2 {
		h.Set(header[i], header[i+1])
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}
}

// priceServer 记录请求并按 handle 应答。
type priceServer struct {
	mu   sync.Mutex
	reqs []*http.Request
}

func servePrices(t *testing.T, handle func(*http.Request) (*http.Response, error)) *priceServer {
	s := &priceServer{}
	priceTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
		s.mu.Lock()
		s.reqs = append(s.reqs, r)
		s.mu.Unlock()
		return handle(r)
	})
	t.Cleanup(func() { priceTransport = noNetwork{} })
	return s
}

func (s *priceServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.reqs)
}

func TestPriceRefresh(t *testing.T) {
	dir := t.TempDir()
	run := func(cfg string, failed bool) *priceCache {
		t.Helper()
		a := &app{st: store{dir: dir}}
		var root map[string]any
		if err := json.Unmarshal([]byte(cfg), &root); err != nil {
			t.Fatal(err)
		}
		a.startPriceRefresh(&config{root: root})
		a.finishPriceRefresh(failed)
		return loadPriceCache(dir)
	}
	s := servePrices(t, func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("If-None-Match") == `"v1"` {
			return reply(304, ""), nil
		}
		return reply(200, priceSample, "ETag", `"v1"`), nil
	})
	c := run(`{}`, false)
	eq(t, c != nil && c.ETag == `"v1"`, true, "首次写缓存")
	eq(t, s.reqs[0].URL.String(), priceURL, "固定地址，不带参数")
	eq(t, len(s.reqs[0].Header), 0, "不带任何本机信息")
	info, _ := os.Stat(filepath.Join(dir, priceCacheName))
	eq(t, info.Mode().Perm(), os.FileMode(0o600), "权限")

	c.Fetched, c.Checked = "2000-01-01", "2000-01-01"
	b, _ := json.Marshal(c)
	writeAtomic(filepath.Join(dir, priceCacheName), b)
	c = run(`{}`, false)
	eq(t, c.Fetched, "2000-01-01", "304 不改价格日期")
	eq(t, c.Checked != "2000-01-01", true, "只更新核对日期")
	run(`{"default_profile":{"price_models":{"m":"reseller/vendor/x-1"}}}`, false)
	eq(t, s.reqs[2].Header.Get("If-None-Match"), "", "price_models 变化后不带旧 ETag")
	eq(t, len(loadPriceCache(dir).Models), 8, "收录指定条目")

	before, _ := os.ReadFile(filepath.Join(dir, priceCacheName))
	n := s.count()
	run(`{"default_profile":{"price_fetch":false}}`, false)
	eq(t, s.count(), n, "关闭后不联网")

	lock, _ := os.OpenFile(filepath.Join(dir, priceLockName), os.O_RDWR, 0o600)
	eq(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB), nil, "刷新结束后锁已放开")
	run(`{}`, false)
	eq(t, s.count(), n, "别的进程在刷新时跳过")
	lock.Close()

	// 缓存已损坏时不带旧 ETag，收到 304 也不沿用它。
	broken := strings.Replace(string(before), `"input":2,`, "", 1)
	eq(t, broken != string(before), true, "样本确有该字段")
	os.WriteFile(filepath.Join(dir, priceCacheName), []byte(broken), 0o600)
	stale := servePrices(t, func(*http.Request) (*http.Response, error) { return reply(304, ""), nil })
	eq(t, run(`{}`, false) == nil, true, "坏缓存不沿用")
	eq(t, stale.reqs[0].Header.Get("If-None-Match"), "", "不带 ETag")
	after, _ := os.ReadFile(filepath.Join(dir, priceCacheName))
	eq(t, string(after), broken, "304 不改写")
	os.WriteFile(filepath.Join(dir, priceCacheName), before, 0o600)

	for name, handle := range map[string]func(*http.Request) (*http.Response, error){
		"500": func(*http.Request) (*http.Response, error) { return reply(500, priceSample), nil },
		"重定向": func(*http.Request) (*http.Response, error) {
			return reply(302, "", "Location", "https://elsewhere.invalid/x"), nil
		},
		"坏内容": func(*http.Request) (*http.Response, error) { return reply(200, "<html>"), nil },
		"超限": func(*http.Request) (*http.Response, error) {
			return reply(200, priceSample+strings.Repeat(" ", priceMaxBytes)), nil
		},
		"连接失败": func(*http.Request) (*http.Response, error) { return nil, io.ErrUnexpectedEOF },
	} {
		s := servePrices(t, handle)
		run(`{"default_profile":{"price_models":{"m":"openai/gpt-9"}}}`, false)
		after, _ := os.ReadFile(filepath.Join(dir, priceCacheName))
		eq(t, string(after), string(before), name+"：保留旧缓存")
		eq(t, s.count(), 1, name+"：只请求一次，不跟随跳转")
	}

	// 超时、命令失败、中断都不再等。
	hang := func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	servePrices(t, hang)
	old := priceTimeout
	t.Cleanup(func() { priceTimeout = old })
	priceTimeout = 200 * time.Millisecond
	start := time.Now()
	run(`{}`, false)
	eq(t, time.Since(start) >= 200*time.Millisecond && time.Since(start) < 5*time.Second, true, "等到超时为止")
	priceTimeout = time.Minute
	start = time.Now()
	run(`{}`, true)
	a := &app{st: store{dir: dir}}
	a.startPriceRefresh(&config{root: map[string]any{}})
	time.AfterFunc(100*time.Millisecond, func() { a.stop.Store(true) })
	a.finishPriceRefresh(false)
	eq(t, time.Since(start) < 5*time.Second, true, "失败与中断立即返回")
}

func TestUpFetchesPricesOnlyForNewTeam(t *testing.T) {
	locks := func() int {
		m, _ := filepath.Glob(filepath.Join(os.Getenv("HERDR_PLUGIN_STATE_DIR"), "locks", "*.lock"))
		return len(m)
	}
	// 应答要等命令放掉全部锁：收尾若发生在放锁之前，就拿不到结果。
	waitUnlocked := func(r *http.Request) (*http.Response, error) {
		for locks() > 0 {
			select {
			case <-r.Context().Done():
				return nil, r.Context().Err()
			case <-time.After(10 * time.Millisecond):
			}
		}
		return reply(200, priceSample), nil
	}
	cached := func() bool { return loadPriceCache(os.Getenv("HERDR_PLUGIN_STATE_DIR")) != nil }

	// 超时放宽：-race 下建组本身就可能超过默认的 10 秒。
	old := priceTimeout
	t.Cleanup(func() { priceTimeout = old })
	priceTimeout = time.Minute

	e := newEnv(t)
	e.config("normal")
	s := servePrices(t, waitUnlocked)
	e.mustRun("up", "--help")
	e.mustFail("up", "--bogus")
	e.mustFail("up", "--preset", "nope")
	eq(t, s.count(), 0, "帮助与参数错误不联网")
	e.mustRun("up")
	eq(t, s.count(), 1, "新组取一次")
	eq(t, cached(), true, "放锁后写缓存")
	e.mustRun("up")
	eq(t, s.count(), 1, "复用已有组不联网")

	// pick 建组同样在放锁后收尾。
	e = newEnv(t)
	e.config("normal")
	s = servePrices(t, waitUnlocked)
	e.anchorEnv(t)
	withTTY(t, true)
	e.pick("n\n")
	eq(t, s.count(), 0, "取消不联网")
	ok, out := e.pick("\n\n\n\ny\n\n")
	eq(t, ok, true, out)
	eq(t, s.count(), 1, "pick 新组")
	eq(t, cached(), true, "pick 写缓存")

	// 建组失败：退出码与输出不因取价改变，也不等它。
	e = newEnv(t)
	e.config("normal")
	servePrices(t, func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	t.Setenv("NAKAMA_FAKE_SPLIT_FAIL_AT", "1")
	start := time.Now()
	e.mustFail("up")
	eq(t, time.Since(start) < priceTimeout, true, "失败时不等")
	eq(t, cached(), false, "没有缓存")
}

func TestVersionDate(t *testing.T) {
	old := readBuildInfo
	t.Cleanup(func() { readBuildInfo = old })
	e := newEnv(t)
	version := func(stamp string) string {
		readBuildInfo = func() (*debug.BuildInfo, bool) {
			return &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs.time", Value: stamp}}}, true
		}
		out := e.mustRun("version")
		return strings.SplitN(out, "\n", 2)[0]
	}
	cur := (&app{root: e.repoRoot}).localVersion()
	eq(t, version("2026-12-28T23:30:00-05:00"), "nakama "+cur+"（2026-12-29）", "UTC 日期")
	eq(t, version(""), "nakama "+cur, "读不到不显示")
	eq(t, version("yesterday"), "nakama "+cur, "格式不对不显示")
	t.Setenv("NAKAMA_LANG", "en")
	eq(t, version("2026-12-28T00:00:00Z"), "nakama "+cur+" (2026-12-28)", "英文")
}

func TestTaskTokens(t *testing.T) {
	r := &taskSummary{Members: []reportMember{{Key: "O1"}}}
	eq(t, taskTokens(r), "不可用", "没有数据")
	r.Members = append(r.Members, reportMember{Tokens: &tokenUsage{1000, 0, 0, 500}}, reportMember{Tokens: &tokenUsage{CacheRead: 500}})
	eq(t, taskTokens(r), "2K", "各成员合计")
	r.tokensLowerBound = true
	eq(t, taskTokens(r), "≥2K", "缺一部分")
}

// 同一成员同一模型跨两轮：第二轮缺缓存价又没有内置价时，成员、任务和两轮都不计金额，token 照记。
func TestReportUnpricedModelAcrossRounds(t *testing.T) {
	r := roundEnv(t)
	r.send(10, "O1-001", "W1", sessA)
	r.add(r.row(20, "W1-001", "O1", "SENT", "responds_to=~O1-001", "status=DONE", "handoff=h-secret"))
	r.send(30, "O1-002", "W1", sessA)
	r.add(r.row(40, "W1-002", "O1", "SENT", "responds_to=~O1-002", "status=DONE", "handoff=h-secret"))
	r.claude(sessA, claudeRow(15, "a", "gpt-9", 1000, 0, 0, 0, ""), claudeRow(35, "b", "gpt-9", 100, 50, 0, 0, ""))
	b, _ := json.Marshal(sampleCache(t))
	if err := writeAtomic(filepath.Join(newStore().dir, priceCacheName), b); err != nil {
		t.Fatal(err)
	}
	v, _ := r.report()
	w1 := v.member(t, "W1")
	eq(t, w1.CostUSD == nil && len(w1.Models) == 1 && w1.Models[0].Cost == nil, true, "成员不计")
	eq(t, strings.Join(w1.UnpricedModels, ","), "gpt-9", "无单价")
	eq(t, v.CostUSD == nil, true, "任务不计")
	eq(t, rowsByReq(v), "O1-001[W1:1000] O1-002[W1:100]", "两轮 token 保留")
	for _, h := range v.Handoffs.Items {
		eq(t, h.Usage.CostUSD == nil, true, h.Req+" 不计")
	}
}
