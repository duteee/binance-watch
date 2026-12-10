package market

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

// WeightTracker 解析币安响应头权重，接近上限时主动降频非核心请求。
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
		w.used = 0
		w.windowStart = time.Now()
	}
	return w.used
}

func (w *WeightTracker) Limit() int { return w.limit }

// Allow 在预留安全边际内是否可发请求（核心 95%，非核心 75%）。
func (w *WeightTracker) Allow(est int, core bool) bool {
	frac := 0.95
	if !core {
		frac = 0.75
	}
	return float64(w.Used()+est) < float64(w.limit)*frac
}

// BinanceFeed 真实行情：exchangeInfo 发现 + 全市场 miniTicker/bookTicker 双连接热备。
type BinanceFeed struct {
	cfgMu  sync.RWMutex // 保护 cfg 热更新与并发读
	cfg    config.Config
	http   *http.Client
	wt     *WeightTracker
	mu     sync.Mutex
	cumVol map[string]float64
}

func NewBinanceFeed(cfg config.Config) *BinanceFeed {
	return &BinanceFeed{
		cfg: cfg, http: &http.Client{Timeout: 15 * time.Second},
		wt: NewWeightTracker(cfg.Binance.WeightLimitPerMin), cumVol: map[string]float64{},
	}
}

func (f *BinanceFeed) Weight() *WeightTracker { return f.wt }

// SetConfig 热更新过滤配置与权重上限。
func (f *BinanceFeed) getCfg() config.Config {
	f.cfgMu.RLock()
	defer f.cfgMu.RUnlock()
	return f.cfg
}

func (f *BinanceFeed) SetConfig(c config.Config) {
	f.cfgMu.Lock()
	f.cfg = c
	f.cfgMu.Unlock()
	f.wt.mu.Lock()
	f.wt.limit = c.Binance.WeightLimitPerMin
	f.wt.mu.Unlock()
}

func (f *BinanceFeed) restPath(p string) string {
	return strings.TrimRight(f.getCfg().Binance.APIBase, "/") + p
}

func (f *BinanceFeed) exchangeInfoPath() string {
	if f.getCfg().Market.Universe == "spot" {
		return "/api/v3/exchangeInfo"
	}
	return "/fapi/v1/exchangeInfo"
}

func (f *BinanceFeed) ticker24Path() string {
	if f.getCfg().Market.Universe == "spot" {
		return "/api/v3/ticker/24hr"
	}
	return "/fapi/v1/ticker/24hr"
}

func (f *BinanceFeed) tickerPricePath() string {
	if f.getCfg().Market.Universe == "spot" {
		return "/api/v3/ticker/price"
	}
	return "/fapi/v1/ticker/price"
}

type exchangeInfoResp struct {
	Symbols []struct {
		Symbol     string `json:"symbol"`
		BaseAsset  string `json:"baseAsset"`
		QuoteAsset string `json:"quoteAsset"`
		Status     string `json:"status"`
		Filters    []struct {
			FilterType string `json:"filterType"`
			TickSize   string `json:"tickSize"`
			StepSize   string `json:"stepSize"`
			Notional   string `json:"notional"`
		} `json:"filters"`
	} `json:"symbols"`
}

type ticker24 struct {
	Symbol             string `json:"symbol"`
	LastPrice          string `json:"lastPrice"`
	PriceChangePercent string `json:"priceChangePercent"`
	QuoteVolume        string `json:"quoteVolume"`
}

func parseF(s string) float64 { v, _ := strconv.ParseFloat(s, 64); return v }

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func trunc(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// Discover 拉取 exchangeInfo + 24h ticker 并按小盘规则过滤。
func (f *BinanceFeed) Discover(ctx context.Context) ([]model.SymbolMeta, error) {
	var ei exchangeInfoResp
	if err := f.getJSON(ctx, f.exchangeInfoPath(), 10, false, &ei); err != nil {
		return nil, fmt.Errorf("exchangeInfo: %w", err)
	}
	var ticks []ticker24
	if err := f.getJSON(ctx, f.ticker24Path(), 80, false, &ticks); err != nil {
		return nil, fmt.Errorf("ticker24hr: %w", err)
	}
	bySym := map[string]ticker24{}
	for _, t := range ticks {
		bySym[t.Symbol] = t
	}
	metas := []model.SymbolMeta{}
	for _, s := range ei.Symbols {
		m := model.SymbolMeta{Symbol: s.Symbol, BaseAsset: s.BaseAsset, QuoteAsset: s.QuoteAsset, Status: s.Status}
		for _, fl := range s.Filters {
			switch fl.FilterType {
			case "PRICE_FILTER":
				m.TickSize = parseF(fl.TickSize)
			case "LOT_SIZE":
				m.StepSize = parseF(fl.StepSize)
			case "MIN_NOTIONAL":
				m.MinNotional = parseF(fl.Notional)
			}
		}
		if t, ok := bySym[s.Symbol]; ok {
			m.QuoteVolume24h = parseF(t.QuoteVolume)
			m.PriceChange24h = parseF(t.PriceChangePercent)
			m.LastPrice = parseF(t.LastPrice)
		}
		metas = append(metas, m)
	}
	return FilterSmallCaps(metas, f.getCfg()), nil
}

func (f *BinanceFeed) getJSON(ctx context.Context, path string, estWeight int, core bool, out any) error {
	if !f.wt.Allow(estWeight, core) {
		return fmt.Errorf("weight budget exceeded (used=%d limit=%d)", f.wt.Used(), f.wt.Limit())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.restPath(path), nil)
	if err != nil {
		return err
	}
	resp, err := f.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	f.wt.Observe(firstNonEmpty(resp.Header.Get("X-MBX-USED-WEIGHT-1M"), resp.Header.Get("X-MBX-USED-WEIGHT")))
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == 418 {
		return fmt.Errorf("binance rate limit %d retry-after=%s body=%s", resp.StatusCode, resp.Header.Get("Retry-After"), trunc(string(body), 200))
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("binance %s -> %d %s", path, resp.StatusCode, trunc(string(body), 300))
	}
	return json.Unmarshal(body, out)
}

// PollPricesOnce WS 断流时的一次低权重补数。
func (f *BinanceFeed) PollPricesOnce(ctx context.Context, symbols []string, onTick func(model.Tick)) {
	if !f.wt.Allow(2, true) {
		return
	}
	var rows []struct {
		Symbol string `json:"symbol"`
		Price  string `json:"price"`
	}
	path := f.tickerPricePath()
	if len(symbols) > 0 && len(symbols) <= 20 {
		b, _ := json.Marshal(symbols)
		path += "?symbols=" + url.QueryEscape(string(b))
	}
	if err := f.getJSON(ctx, path, 2, true, &rows); err != nil {
		slog.Warn("rest price poll failed", "err", err)
		return
	}
	now := time.Now()
	for _, r := range rows {
		if px := parseF(r.Price); px > 0 {
			onTick(model.Tick{Symbol: r.Symbol, Price: px, TS: now})
		}
	}
}
