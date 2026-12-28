package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

const historyMonday int64 = 1704067200 // UTC 2024-01-01 00:00

type historyFeed struct {
	series map[strategyx.SeriesKey][]model.Candle
	mu     sync.Mutex
	calls  map[strategyx.SeriesKey][]int64
	hook   func(strategyx.SeriesKey) error
}

func (f *historyFeed) Klines(ctx context.Context, symbol, interval string, limit int, endMS int64) ([]model.Candle, error) {
	k := strategyx.SeriesKey{Symbol: symbol, Timeframe: interval}
	f.mu.Lock()
	if f.calls == nil {
		f.calls = make(map[strategyx.SeriesKey][]int64)
	}
	f.calls[k] = append(f.calls[k], endMS)
	f.mu.Unlock()
	if f.hook != nil {
		if err := f.hook(k); err != nil {
			return nil, err
		}
	}
	return rangeKlinesStub{candles: f.series[k]}.Klines(ctx, symbol, interval, limit, endMS)
}

func historyCandles(start, step int64, prices ...float64) []model.Candle {
	out := make([]model.Candle, len(prices))
	for i, px := range prices {
		out[i] = model.Candle{TS: start + step*int64(i), Open: px, Close: px, High: px, Low: px, Vol: 1, QuoteVolume: px}
	}
	return out
}

func historyStrategy(expr string) *strategyx.Strategy {
	return &strategyx.Strategy{
		ID: "market-history", Name: "联动历史回测", Version: 1, Timeframe: "5m",
		Scope:      strategyx.Scope{Type: "universe"},
		EntryRules: []strategyx.EntryRule{{ID: "entry", Name: "联动入场", Side: strategyx.SideLong, Priority: 1, WhenExpr: expr}},
		Position:   strategyx.PositionConfig{Sizing: strategyx.Sizing{Mode: "fixedUsdt", Value: 1000}},
	}
}

func historyHTTP(t *testing.T, srv *Server, ctx context.Context, req backtestRequest, status int) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	post := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/backtests", bytes.NewReader(body))
	post.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Echo().ServeHTTP(rec, post)
	if rec.Code != status {
		t.Fatalf("got %d, want %d: %s", rec.Code, status, rec.Body)
	}
	return rec
}

func historyResult(t *testing.T, srv *Server, req backtestRequest) strategyx.BacktestResult {
	t.Helper()
	rec := historyHTTP(t, srv, context.Background(), req, http.StatusOK)
	var res strategyx.BacktestResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	return res
}

func TestBacktestMarketInlineAndSaved(t *testing.T) {
	srv, _, store := newTestServer(t)
	def := historyStrategy("btcUp && minuteClose == 11 && strengthRank == 1")
	def.Sources = map[string]strategyx.MarketSource{
		"btcUp":       {Symbol: "btcusdt", Timeframe: "1h", Expr: "close > ma(2)"},
		"minuteClose": {Timeframe: "1m", Expr: "close"},
	}
	def.Rankings = map[string]strategyx.Ranking{"strengthRank": {Symbols: []string{"SOLUSDT", "ETHUSDT"}, Expr: "changePct(1)"}}
	if err := store.Save(def); err != nil {
		t.Fatal(err)
	}
	start := historyMonday + 50*60
	end := start + 15*60
	main := strategyx.SeriesKey{Symbol: "ETHUSDT", Timeframe: "5m"}
	peer := strategyx.SeriesKey{Symbol: "SOLUSDT", Timeframe: "5m"}
	hour := strategyx.SeriesKey{Symbol: "BTCUSDT", Timeframe: "1h"}
	minute := strategyx.SeriesKey{Symbol: "ETHUSDT", Timeframe: "1m"}
	series := map[strategyx.SeriesKey][]model.Candle{
		main:   historyCandles(start-300, 300, 100, 101, 102, 103, 104, 105),
		peer:   historyCandles(start-300, 300, 100, 101, 102, 103, 104, 105),
		hour:   historyCandles(historyMonday-7200, 3600, 100, 90, 110, 1),
		minute: historyCandles(start+240, 60, 11, 11, 11, 11, 11, 11, 11, 11, 11, 11, 11, 11, 11, 11, 11, 11, 1),
	}
	for _, mode := range []string{"inline", "saved"} {
		t.Run(mode, func(t *testing.T) {
			feed := &historyFeed{series: series}
			srv.SetKlinesFetcher(feed)
			req := backtestRequest{Symbol: "ethusdt", StartTime: start, EndTime: end, IncludeCandles: true}
			if mode == "inline" {
				req.Strategy = def
			} else {
				req.StrategyID = def.ID
			}
			res := historyResult(t, srv, req)
			if res.Bars != 4 || len(res.Candles) != 4 || res.StartTime != start || res.EndTime != end {
				t.Fatalf("warm-up leaked into chart: %+v", res.Candles)
			}
			// 00:55 不能看见 01:00 才收盘的上涨小时线。01:00 信号在下一根开盘成交。
			if len(res.Trades) != 1 || res.Trades[0].EntryIndex != 2 || res.Trades[0].EntryTime != historyMonday+3600 {
				t.Fatalf("trades=%+v warnings=%v", res.Trades, res.Warnings)
			}
			snap := res.MarketSnapshot
			if snap == nil || snap.AsOf != end+300 || len(snap.Sources) != 2 || len(snap.Rankings) != 1 {
				t.Fatalf("market snapshot=%+v", snap)
			}
			if snap.Sources[0].ClosedAt != historyMonday+3600 || snap.Sources[0].Value != true || snap.Sources[1].Value != float64(11) {
				t.Fatalf("source cutoff=%+v", snap.Sources)
			}
			if rows := snap.Rankings[0].Rows; len(rows) != 2 || rows[0].Symbol != "ETHUSDT" || rows[0].Rank != 1 || rows[1].Symbol != "SOLUSDT" || rows[1].Rank != 2 {
				t.Fatalf("tie order=%+v", snap.Rankings)
			}
			if len(feed.calls) != 4 {
				t.Fatalf("calls=%v", feed.calls)
			}
			for k, want := range map[strategyx.SeriesKey]int64{main: end, peer: end, hour: historyMonday, minute: end + 240} {
				if c := feed.calls[k]; len(c) != 1 || c[0]/1000 != want {
					t.Errorf("%+v requests %v, want one ending %d", k, c, want)
				}
			}
			if strings.Contains(strings.Join(res.Warnings, " "), "幸存者偏差") {
				t.Fatalf("explicit basket: %v", res.Warnings)
			}
		})
	}
}

func TestBacktestRankingMembershipAndMissingPeer(t *testing.T) {
	for _, tc := range []struct {
		name           string
		scope          []string
		empty, missing bool
		warn           string
	}{
		{name: "snapshot", warn: "幸存者偏差"},
		{name: "scope", scope: []string{"ETHUSDT", "SOLUSDT"}},
		{name: "empty", empty: true, warn: "监控池为空"},
		{name: "missing", missing: true, warn: "SOLUSDT 5m 历史行情拉取失败"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _, _ := newTestServer(t)
			engine := srv.engine.(*market.Engine)
			if !tc.empty {
				engine.SetUniverse([]model.SymbolMeta{{Symbol: "ETHUSDT"}, {Symbol: "SOLUSDT"}, {Symbol: "EXITUSDT", ExitOnly: true}, {Symbol: "OUTUSDT"}})
			}
			def := historyStrategy("strengthRank == 1")
			if tc.scope != nil {
				def.Scope = strategyx.Scope{Type: "symbol", Symbols: tc.scope}
			}
			def.Filters.ExcludeSymbols = []string{"OUTUSDT"}
			def.Rankings = map[string]strategyx.Ranking{"strengthRank": {Expr: "changePct(1)"}}
			start := historyMonday + 300
			feed := &historyFeed{series: map[strategyx.SeriesKey][]model.Candle{
				{Symbol: "ETHUSDT", Timeframe: "5m"}: historyCandles(start-300, 300, 100, 120, 90, 80),
				{Symbol: "SOLUSDT", Timeframe: "5m"}: historyCandles(start-300, 300, 100, 110, 120, 130),
			}, hook: func(k strategyx.SeriesKey) error {
				if k.Symbol == "ETHUSDT" {
					engine.SetUniverse(nil)
					srv.SetKlinesFetcher(stubKlines{})
				}
				if tc.missing && k.Symbol == "SOLUSDT" {
					return errors.New("offline")
				}
				return nil
			}}
			srv.SetKlinesFetcher(feed)
			res := historyResult(t, srv, backtestRequest{Strategy: def, Symbol: "ETHUSDT", StartTime: start, EndTime: start + 600})
			warnings := strings.Join(res.Warnings, " ")
			if !strings.Contains(warnings, tc.warn) || tc.scope != nil && strings.Contains(warnings, "幸存者偏差") {
				t.Errorf("warnings=%v", res.Warnings)
			}
			if tc.empty || tc.missing {
				if len(res.Trades) != 0 {
					t.Fatalf("absent members changed rank: %+v", res.Trades)
				}
			} else if len(res.Trades) != 1 || res.Trades[0].EntryIndex != 1 {
				t.Fatalf("first rank requires pre-window candles for both members: trades=%+v warnings=%v", res.Trades, res.Warnings)
			}
			want := 2
			if tc.empty {
				want = 1
			}
			if len(feed.calls) != want {
				t.Errorf("calls=%v", feed.calls)
			}
		})
	}
}

func TestBacktestMarketHistoricalVolumeWarmup(t *testing.T) {
	srv, _, _ := newTestServer(t)
	srv.engine.(*market.Engine).SetUniverse([]model.SymbolMeta{{Symbol: "EXITUSDT", ExitOnly: true}})
	def := historyStrategy("strengthRank == 1")
	def.Timeframe = "1h"
	threshold := 100.0
	def.Filters.MinQuoteVolume24h = &threshold
	def.Rankings = map[string]strategyx.Ranking{"strengthRank": {Symbols: []string{"ETHUSDT", "SOLUSDT", "EXITUSDT"}, Timeframe: "2h", Expr: "close"}}
	// 1h 主图和 2h 排名各自需要 24 小时成交额。SOL 价格较高但历史成交额不足。
	bars := func(count int, period int64, price, volume float64) []model.Candle {
		values := make([]float64, count)
		for i := range values {
			values[i] = price
		}
		out := historyCandles(historyMonday-86400, period, values...)
		for i := range out {
			out[i].QuoteVolume = volume
		}
		return out
	}
	feed := &historyFeed{series: map[strategyx.SeriesKey][]model.Candle{
		{Symbol: "ETHUSDT", Timeframe: "1h"}: bars(26, 3600, 11, 11),
		{Symbol: "ETHUSDT", Timeframe: "2h"}: bars(13, 7200, 11, 11),
		{Symbol: "SOLUSDT", Timeframe: "2h"}: bars(13, 7200, 21, 1),
	}}
	srv.SetKlinesFetcher(feed)
	res := historyResult(t, srv, backtestRequest{Strategy: def, Symbol: "ETHUSDT", StartTime: historyMonday - 3600, EndTime: historyMonday + 3600})
	if res.Bars != 3 || len(res.Trades) != 1 || res.Trades[0].EntryIndex != 1 {
		t.Fatalf("first bar volume: trades=%+v warnings=%v", res.Trades, res.Warnings)
	}
	if len(feed.calls) != 3 || res.MarketSnapshot == nil || len(res.MarketSnapshot.Rankings) != 1 {
		t.Fatalf("calls=%v snapshot=%+v", feed.calls, res.MarketSnapshot)
	}
	rank := res.MarketSnapshot.Rankings[0]
	if len(rank.Rows) != 1 || rank.Rows[0].Symbol != "ETHUSDT" || strings.Join(rank.Excluded, ",") != "EXITUSDT,SOLUSDT" || len(rank.Missing) != 0 {
		t.Fatalf("volume filtering=%+v", rank)
	}
}

func TestBacktestMarketMissingAndGap(t *testing.T) {
	srv, _, _ := newTestServer(t)
	def := historyStrategy("!(btcPrice < 80)")
	def.Sources = map[string]strategyx.MarketSource{"btcPrice": {Symbol: "BTCUSDT", Expr: "close"}}
	main := strategyx.SeriesKey{Symbol: "ETHUSDT", Timeframe: "5m"}
	btc := strategyx.SeriesKey{Symbol: "BTCUSDT", Timeframe: "5m"}
	start := historyMonday
	feed := &historyFeed{series: map[strategyx.SeriesKey][]model.Candle{main: historyCandles(start, 300, 100, 100, 100, 100)}}
	srv.SetKlinesFetcher(feed)
	req := backtestRequest{Strategy: def, Symbol: main.Symbol, StartTime: start, EndTime: start + 900}
	res := historyResult(t, srv, req)
	if len(res.Trades) != 0 || !strings.Contains(strings.Join(res.Warnings, " "), "BTCUSDT 5m 缺少历史行情") {
		t.Fatalf("missing source: trades=%+v warnings=%v", res.Trades, res.Warnings)
	}
	// 只在第二根检查。前一根行情不能填补第二根缺口。
	def.EntryRules[0].WhenExpr = "idx == 1 && btcPrice > 80"
	feed.series[btc] = append(historyCandles(start, 300, 100), historyCandles(start+600, 300, 100, 100)...)
	res = historyResult(t, srv, req)
	if len(res.Trades) != 0 || !strings.Contains(strings.Join(res.Warnings, " "), "缺口") {
		t.Fatalf("gap: trades=%+v warnings=%v", res.Trades, res.Warnings)
	}
}

func TestBacktestHistoryClosedCutoffAndLowerTimeframePagination(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	def := historyStrategy("minuteClose > 0 && weeklyClose > 0")
	def.Timeframe = "1d"
	def.Sources = map[string]strategyx.MarketSource{
		"minuteClose": {Timeframe: "1m", Expr: "close"},
		"weeklyClose": {Timeframe: "1w", Expr: "close"},
	}
	cs, err := strategyx.Compile(def)
	if err != nil {
		t.Fatal(err)
	}
	const day = 86400
	main := strategyx.SeriesKey{Symbol: "ETHUSDT", Timeframe: "1d"}
	minute := strategyx.SeriesKey{Symbol: "ETHUSDT", Timeframe: "1m"}
	week := strategyx.SeriesKey{Symbol: "ETHUSDT", Timeframe: "1w"}
	feed := &historyFeed{series: map[strategyx.SeriesKey][]model.Candle{
		main:   historyCandles(historyMonday, day, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 99),
		minute: historyCandles(historyMonday, 60, make([]float64, 13*1440)...),
		week:   historyCandles(historyMonday-7*day, 7*day, 1, 2, 99),
	}}
	req := backtestRequest{Symbol: main.Symbol, Universe: cfg.Get().Market.Universe}
	lastClose := historyMonday + 12*day
	h, err := srv.backtestHistory(context.Background(), feed, cs, req, lastClose+3600)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.candles) != 12 || h.candles[11].TS != lastClose-day {
		t.Fatalf("main bars=%d", len(h.candles))
	}
	if rows := h.market.Series[minute]; len(rows) != 11*1440+1 || rows[0].TS != historyMonday+day-60 || rows[len(rows)-1].TS != lastClose-60 {
		t.Fatalf("lower timeframe bars=%d calls=%v", len(rows), feed.calls[minute])
	}
	if rows := h.market.Series[week]; len(rows) != 2 || rows[0].Close != 1 || rows[1].Close != 2 {
		t.Fatalf("weekly candles=%v", rows)
	}
	if h.market.QuoteVolume24h != nil || len(h.warnings) != 0 {
		t.Fatalf("volume=%v warnings=%v", h.market.QuoteVolume24h, h.warnings)
	}
}

func TestBacktestHistoryLimitsAndCancellation(t *testing.T) {
	srv, _, _ := newTestServer(t)
	metas := []model.SymbolMeta{{Symbol: "ETHUSDT"}}
	for i := 0; i < maxBacktestSeries; i++ {
		metas = append(metas, model.SymbolMeta{Symbol: fmt.Sprintf("ASSET%dUSDT", i)})
	}
	srv.engine.(*market.Engine).SetUniverse(metas)
	feed := &historyFeed{}
	srv.SetKlinesFetcher(feed)
	def := historyStrategy("strengthRank == 1")
	def.Rankings = map[string]strategyx.Ranking{"strengthRank": {Expr: "close"}}
	req := backtestRequest{Strategy: def, Symbol: "ETHUSDT"}
	rec := historyHTTP(t, srv, context.Background(), req, http.StatusBadRequest)
	if len(feed.calls) != 0 || !strings.Contains(rec.Body.String(), "缩小排名") {
		t.Fatalf("calls=%v msg=%s", feed.calls, rec.Body)
	}

	req.Strategy = historyStrategy("minutePrice > 0")
	req.Strategy.Timeframe = "1d"
	req.Strategy.Sources = map[string]strategyx.MarketSource{"minutePrice": {Expr: "close", Timeframe: "1m"}}
	daily := strategyx.SeriesKey{Symbol: "ETHUSDT", Timeframe: "1d"}
	feed.series = map[strategyx.SeriesKey][]model.Candle{daily: historyCandles(historyMonday, 86400, make([]float64, 365)...)}
	rec = historyHTTP(t, srv, context.Background(), req, http.StatusBadRequest)
	if len(feed.calls) != 1 || !strings.Contains(rec.Body.String(), "缩短回测") {
		t.Fatalf("calls=%v msg=%s", feed.calls, rec.Body)
	}

	feed.series[daily] = feed.series[daily][:3]
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	feed.hook = func(key strategyx.SeriesKey) error {
		if key.Timeframe == "1m" {
			cancel()
		}
		return nil
	}
	historyHTTP(t, srv, ctx, req, http.StatusRequestTimeout)
}
