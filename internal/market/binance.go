package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
	"binance-trader/internal/util"
)

// WeightTracker 以响应头 X-MBX-USED-WEIGHT-1M 为准记录当前分钟窗口已用权重。
// 无观测超过 60 秒视为窗口翻转并归零（近似值，仅用于主动降频判断）。
type WeightTracker struct {
	mu          sync.Mutex
	used        int
	limit       int
	windowStart time.Time
}

func NewWeightTracker(limit int) *WeightTracker {
	if limit <= 0 {
		limit = 1200
	}
	return &WeightTracker{limit: limit, windowStart: time.Now()}
}

// Observe 在每次 REST 响应后调用，以响应头权重更新已用值与窗口起点。
func (w *WeightTracker) Observe(header string) {
	if header == "" {
		return
	}
	n, err := strconv.Atoi(strings.TrimSpace(header))
	if err != nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.used = n
	w.windowStart = time.Now()
}

func (w *WeightTracker) Used() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if time.Since(w.windowStart) > time.Minute {
		return 0
	}
	return w.used
}

func (w *WeightTracker) Limit() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.limit
}

// Allow 按预留边际判断是否可发请求：核心请求保留到 95%，非核心到 75% 即停发，
// 给突发流量与重试留额度，避免触发 429/418。
func (w *WeightTracker) Allow(est int, core bool) bool {
	return WeightAllowed(w.Used()+est, w.Limit(), core)
}

// WeightAllowed 与后台权重告警共用预算边界。
func WeightAllowed(used, limit int, core bool) bool {
	frac := 0.95
	if !core {
		frac = 0.75
	}
	return float64(used) < float64(limit)*frac
}

// BinanceFeed 真实行情：exchangeInfo 发现 + 全市场完整 ticker/bookTicker 双连接热备。
type BinanceFeed struct {
	cfgMu           sync.RWMutex // 保护 cfg 热更新与并发读
	cfg             config.Config
	contractSizes   map[string]float64 // COIN-M 每张合约的美元面值，随交易规则整体更新
	http            *http.Client
	proxy           func(*http.Request) (*url.URL, error)
	wt              *WeightTracker
	traffic         *TrafficMeter
	mu              sync.Mutex
	cumVol          map[string]float64
	tickerTime      map[string]int64 // 各合约已接收的最新 ticker 事件时间（毫秒）
	poolSet         bool
	priceRetryUntil atomic.Int64 // U 本位补价限流只暂停该请求，不阻塞行情或交易
	// ws 压缩协商结果只打一次日志（进程级），避免重连风暴刷屏。
	wsCompLogged atomic.Bool
	wsCompWarned atomic.Bool
}

func NewBinanceFeed(cfg config.Config) *BinanceFeed {
	return NewMeteredBinanceFeed(cfg, nil)
}

// NewMeteredBinanceFeed 保留原有传输策略和连接复用，计量器可跨行情重连或市场切换共享。
func NewMeteredBinanceFeed(cfg config.Config, meter *TrafficMeter) *BinanceFeed {
	return newMeteredFeed(cfg, cfg.PublicTransport(), meter)
}

func newMeteredFeed(cfg config.Config, tr *http.Transport, meter *TrafficMeter) *BinanceFeed {
	if meter != nil {
		tr.DialContext = meter.dial(trafficREST, tr.DialContext)
	}
	f := newBinanceFeed(cfg, tr)
	f.traffic = meter
	return f
}

func newBinanceFeed(cfg config.Config, transport *http.Transport) *BinanceFeed {
	return &BinanceFeed{
		cfg: cfg, http: &http.Client{Transport: transport, Timeout: 15 * time.Second},
		proxy: transport.Proxy,
		wt:    NewWeightTracker(cfg.Binance.WeightLimitPerMin), cumVol: map[string]float64{},
	}
}

func (f *BinanceFeed) Weight() *WeightTracker { return f.wt }

// Proxy connection errors can contain the proxy's private host and port.
// Do not forward them into the public log stream.
func (f *BinanceFeed) connectionError(ctx context.Context, protocol string, err error) error {
	if f.proxy == nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("行情 %s 连接失败，请检查网络和代理", protocol)
}

// SetConfig 热更新过滤配置与权重上限。
func (f *BinanceFeed) getCfg() config.Config {
	f.cfgMu.RLock()
	defer f.cfgMu.RUnlock()
	return f.cfg
}

func (f *BinanceFeed) SetConfig(c config.Config) {
	f.cfgMu.Lock()
	if f.cfg.Market.Universe != c.Market.Universe || f.cfg.Binance.APIBase != c.Binance.APIBase {
		f.contractSizes = nil
	}
	f.cfg = c
	f.cfgMu.Unlock()
	f.wt.mu.Lock()
	f.wt.limit = c.Binance.WeightLimitPerMin
	f.wt.mu.Unlock()
}

func (f *BinanceFeed) restPath(p string) string {
	return strings.TrimRight(f.getCfg().Binance.APIBase, "/") + p
}

func (f *BinanceFeed) exchangeInfoPath() string { return f.adapter().exchangeInfoPath }

func (f *BinanceFeed) ticker24Path() string { return f.adapter().tickerPath }

func (f *BinanceFeed) tickerPricePath() string { return f.adapter().pricePath }

func (f *BinanceFeed) klinesPath() string { return f.adapter().klinesPath }

type exchangeInfoResp struct {
	Symbols []struct {
		Symbol       string   `json:"symbol"`
		BaseAsset    string   `json:"baseAsset"`
		QuoteAsset   string   `json:"quoteAsset"`
		ContractSize any      `json:"contractSize"`
		ContractType string   `json:"contractType"`
		Status       string   `json:"status"`
		Permissions  []string `json:"permissions"`
		Filters      []struct {
			FilterType  string `json:"filterType"`
			TickSize    string `json:"tickSize"`
			StepSize    string `json:"stepSize"`
			Notional    string `json:"notional"`
			MinNotional string `json:"minNotional"`
		} `json:"filters"`
	} `json:"symbols"`
}

type ticker24 struct {
	Symbol             string `json:"symbol"`
	LastPrice          string `json:"lastPrice"`
	PriceChangePercent string `json:"priceChangePercent"`
	QuoteVolume        string `json:"quoteVolume"`
	Volume             any    `json:"volume"`
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// parallel2 并发执行两个互不依赖的拉取并分别回收结果/错误（无 errgroup 依赖的轻量版）。
func parallel2[A, B any](fa func() (A, error), fb func() (B, error)) (A, B, error, error) {
	type resA struct {
		v   A
		err error
	}
	type resB struct {
		v   B
		err error
	}
	chA := make(chan resA, 1)
	chB := make(chan resB, 1)
	go func() { v, err := fa(); chA <- resA{v, err} }()
	go func() { v, err := fb(); chB <- resB{v, err} }()
	ra, rb := <-chA, <-chB
	return ra.v, rb.v, ra.err, rb.err
}

// DiscoverAll 合并 exchangeInfo（状态与精度过滤器）与 24h ticker（成交额/涨跌幅），
// 返回完整交易规则，便于在过滤开仓范围后仍能恢复存量仓位的数量步长。
func (f *BinanceFeed) DiscoverAll(ctx context.Context) ([]model.SymbolMeta, error) {
	cfg := f.getCfg()
	if cfg.Market.Universe == "options" {
		return f.discoverOptions(ctx)
	}
	ei, ticks, errEI, errTicker := parallel2(
		func() (exchangeInfoResp, error) {
			var v exchangeInfoResp
			return v, f.getJSON(ctx, f.exchangeInfoPath(), 10, false, &v)
		},
		func() ([]ticker24, error) {
			var v []ticker24
			return v, f.getJSON(ctx, f.ticker24Path(), 80, false, &v)
		})
	if errEI != nil {
		return nil, fmt.Errorf("exchangeInfo: %w", errEI)
	}
	if errTicker != nil {
		return nil, fmt.Errorf("ticker24hr: %w", errTicker)
	}
	bySym := map[string]ticker24{}
	for _, t := range ticks {
		bySym[t.Symbol] = t
	}
	metas := []model.SymbolMeta{}
	var sizes map[string]float64
	if cfg.Market.Universe == "coinm" {
		sizes = make(map[string]float64, len(ei.Symbols))
	}
	for _, s := range ei.Symbols {
		m := model.SymbolMeta{Symbol: s.Symbol, BaseAsset: s.BaseAsset, QuoteAsset: s.QuoteAsset, Status: s.Status, Permissions: s.Permissions, ContractType: s.ContractType}
		for _, fl := range s.Filters {
			switch fl.FilterType {
			case "PRICE_FILTER":
				m.TickSize = util.ParseFloat(fl.TickSize)
			case "LOT_SIZE":
				m.StepSize = util.ParseFloat(fl.StepSize)
			case "MIN_NOTIONAL", "NOTIONAL":
				m.MinNotional = max(m.MinNotional, util.ParseFloat(firstNonEmpty(fl.MinNotional, fl.Notional)))
			}
		}
		if sizes != nil {
			if size, ok := contractNumber(s.ContractSize); ok && size > 0 {
				sizes[s.Symbol] = size
			}
		}
		if t, ok := bySym[s.Symbol]; ok {
			if sizes != nil {
				if count, valid := contractNumber(t.Volume); valid {
					m.QuoteVolume24h, m.HasQuoteVolume24h = contractAmount(count, sizes[s.Symbol])
				}
			} else {
				m.QuoteVolume24h, m.HasQuoteVolume24h = tickerNumber(t.QuoteVolume)
			}
			m.PriceChange24h, m.HasChange24h = tickerNumber(t.PriceChangePercent)
			m.LastPrice = util.ParseFloat(t.LastPrice)
		}
		metas = append(metas, m)
	}
	if sizes != nil {
		f.cfgMu.Lock()
		if f.cfg.Market.Universe == cfg.Market.Universe && f.cfg.Binance.APIBase == cfg.Binance.APIBase {
			f.contractSizes = sizes
		}
		f.cfgMu.Unlock()
	}
	return metas, nil
}

// 合约面值和张数可能以 JSON 数字或字符串返回。缺项与真实零成交分开处理。
func contractNumber(raw any) (float64, bool) {
	switch n := raw.(type) {
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case string:
		return tickerNumber(n)
	}
	return 0, false
}

func contractAmount(count, size float64) (float64, bool) {
	amount := count * size
	if count < 0 || size <= 0 || math.IsNaN(amount) || math.IsInf(amount, 0) {
		return 0, false
	}
	return amount, true
}

func tickerNumber(raw string) (float64, bool) {
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
		return 0, false
	}
	return v, true
}

// SetTrackedSymbols preserves volume baselines only across continuous
// subscriptions, including positions kept solely for exits.
func (f *BinanceFeed) SetTrackedSymbols(metas []model.SymbolMeta) {
	next := make(map[string]float64, len(metas))
	times := make(map[string]int64, len(metas))
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range metas {
		next[m.Symbol] = f.cumVol[m.Symbol]
		times[m.Symbol] = f.tickerTime[m.Symbol]
	}
	f.cumVol, f.tickerTime, f.poolSet = next, times, true
}

// 权重拦截/限流日志节流（30s）：轮询类调用失败时避免刷爆日志缓冲与 stdout。
var lastWeightBlockLog atomic.Int64
var lastRateLimitLog atomic.Int64

func logThrottled(last *atomic.Int64, window time.Duration) bool {
	now := time.Now().UnixNano()
	prev := last.Load()
	if prev != 0 && now-prev < int64(window) {
		return false
	}
	return last.CompareAndSwap(prev, now)
}

type marketRateLimit struct {
	error
	until time.Time
}

// getJSON 统一 REST GET：发送前检查权重预算，响应后回填权重观测；
// 429/418 视为限流错误返回交易所原文，调用方各自退避或重试。
func (f *BinanceFeed) getJSON(ctx context.Context, path string, estWeight int, core bool, out any) error {
	if !f.wt.Allow(estWeight, core) {
		if logThrottled(&lastWeightBlockLog, 30*time.Second) {
			slog.Warn("weight budget exceeded, request blocked by local protection", "path", path, "estWeight", estWeight, "core", core, "used", f.wt.Used(), "limit", f.wt.Limit())
		}
		return fmt.Errorf("weight budget exceeded (used=%d limit=%d)", f.wt.Used(), f.wt.Limit())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.restPath(path), nil)
	if err != nil {
		return err
	}
	f.traffic.observeREST(req.URL.Path)
	resp, err := f.http.Do(req)
	if err != nil {
		return f.connectionError(ctx, "REST", err)
	}
	defer resp.Body.Close()
	// U 本位 bookTicker 和 price v2 的权重响应头不可靠，不能覆盖其他请求的观测。
	if req.URL.Path != bookSnapshotPath && req.URL.Path != futuresPricePath {
		f.wt.Observe(firstNonEmpty(resp.Header.Get("X-MBX-USED-WEIGHT-1M"), resp.Header.Get("X-MBX-USED-WEIGHT")))
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == 418 {
			if logThrottled(&lastRateLimitLog, 30*time.Second) {
				slog.Warn("binance rate limited by exchange", "path", path, "status", resp.StatusCode, "retryAfter", resp.Header.Get("Retry-After"))
			}
			header := resp.Header.Get("Retry-After")
			until, err := http.ParseTime(header)
			if err != nil || !until.After(time.Now()) {
				seconds, err := strconv.ParseInt(header, 10, 32)
				if err != nil || seconds < 1 {
					seconds = 60
				}
				until = time.Now().Add(time.Duration(seconds) * time.Second)
			}
			return &marketRateLimit{fmt.Errorf("binance rate limit %d retry-after=%s body=%s", resp.StatusCode, header, util.Trunc(string(body), 200)), until}
		}
		return fmt.Errorf("binance %s -> %d %s", path, resp.StatusCode, util.Trunc(string(body), 300))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// PollPricesOnce WS 断流兜底的一次性全量最新价补数（权重约 2）：
// symbols 非空且不超过 20 个时只拉指定集；权重不足直接跳过本轮。
func (f *BinanceFeed) PollPricesOnce(ctx context.Context, symbols []string, onTick func(model.Tick)) {
	if !f.wt.Allow(2, true) {
		return
	}
	universe := f.getCfg().Market.Universe
	if universe == "futures" && time.Now().UnixNano() < f.priceRetryUntil.Load() {
		return
	}
	if universe == "options" {
		f.pollOptionsOnce(ctx, onTick)
		return
	}
	var rows []struct {
		Symbol  string          `json:"symbol"`
		Price   string          `json:"price"`
		Time    int64           `json:"time"`
		Product json.RawMessage `json:"st"`
	}
	path := f.tickerPricePath()
	started := time.Now() // 请求期间若 WS 已恢复，响应不得覆盖更新的实时价
	if universe != "futures" && len(symbols) > 0 && len(symbols) <= 20 {
		b, _ := json.Marshal(symbols)
		path += "?symbols=" + url.QueryEscape(string(b))
	}
	if err := f.getJSON(ctx, path, 2, true, &rows); err != nil {
		var limited *marketRateLimit
		if universe == "futures" && errors.As(err, &limited) {
			f.priceRetryUntil.Store(limited.until.UnixNano())
		}
		slog.Warn("rest price poll failed", "err", err)
		return
	}
	now := time.Now()
	for _, r := range rows {
		ts := started
		if universe == "futures" {
			// The transaction time is a price observation, not a heartbeat.
			// Never make an old trade look fresh to a timer-based strategy.
			if !usdmProduct(r.Product) || r.Time <= 0 || staleMarketTime(r.Time, now) || r.Time > now.Add(2*time.Second).UnixMilli() {
				continue
			}
			if len(symbols) > 0 && !slices.Contains(symbols, r.Symbol) {
				continue
			}
			if traded := time.UnixMilli(r.Time); traded.Before(ts) {
				ts = traded
			}
		}
		if px := util.ParseFloat(r.Price); px > 0 && !math.IsInf(px, 0) {
			onTick(model.Tick{Symbol: r.Symbol, Price: px, TS: ts})
		}
	}
}
