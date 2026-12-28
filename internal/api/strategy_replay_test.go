package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

func replayResult(t *testing.T, s *Server, req backtestRequest) strategyx.PortfolioResult {
	t.Helper()
	r := historyHTTP(t, s, t.Context(), req, http.StatusOK)
	var result strategyx.PortfolioResult
	if err := json.Unmarshal(r.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestPortfolioGuideAndExportedMembership(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "PORTFOLIO_BACKTEST.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, found := bytes.Cut(doc, []byte("```json"))
	body, _, end := bytes.Cut(rest, []byte("```"))
	if !found || !end {
		t.Fatal("missing portfolio example")
	}
	s, _, _ := newTestServer(t)
	s.SetKlinesFetcher(&historyFeed{series: map[strategyx.SeriesKey][]model.Candle{
		{Symbol: "BTCUSDT", Timeframe: "1h"}: historyCandles(historyMonday-3600, 3600, 100, 101, 102, 103, 104, 105, 106),
		{Symbol: "ETHUSDT", Timeframe: "1h"}: historyCandles(historyMonday-3600, 3600, 100, 110, 120, 130, 140, 150, 160),
		{Symbol: "SOLUSDT", Timeframe: "1h"}: historyCandles(historyMonday-3600, 3600, 100, 200, 300, 400, 500, 600, 700),
	}})
	post := httptest.NewRequest(http.MethodPost, "/api/backtests", bytes.NewReader(body))
	post.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.Echo().ServeHTTP(rec, post)
	var r strategyx.PortfolioResult
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &r) != nil {
		t.Fatalf("guide request failed %d %s", rec.Code, rec.Body)
	}
	if r.Bars != 6 || r.UnknownBars != 1 || len(r.Membership) != 4 || r.Membership[1].Unknown || !r.Membership[2].Unknown ||
		len(r.Trades) != 2 || r.Trades[0].Symbol != "ETHUSDT" || r.Trades[1].Symbol != "SOLUSDT" {
		t.Fatalf("unexpected guide report %+v", r)
	}
	var req backtestRequest
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatal(err)
	}
	req.Membership.Snapshots = r.Membership
	if replay := replayResult(t, s, req); !reflect.DeepEqual(replay, r) {
		t.Fatal("replaying the exported timeline changed the report")
	}
}

func TestPoolBacktestFixedDraftAndSaved(t *testing.T) {
	s, _, store := newTestServer(t)
	s.engine.(*market.Engine).SetUniverse([]model.SymbolMeta{{Symbol: "NOWUSDT"}})
	def := historyStrategy("standing == 1 && btcUp")
	def.Scope = strategyx.Scope{Type: "symbol", Symbols: []string{"ETHUSDT", "SOLUSDT", "BIGGERUSDT"}}
	def.Sources = map[string]strategyx.MarketSource{"btcUp": {Symbol: "BTCUSDT", Timeframe: "1h", Expr: "close > 0"}}
	def.Rankings = map[string]strategyx.Ranking{"standing": {Expr: "changePct(1)"}}
	if err := store.Save(def); err != nil {
		t.Fatal(err)
	}
	for _, saved := range []bool{false, true} {
		f := &historyFeed{series: map[strategyx.SeriesKey][]model.Candle{
			{Symbol: "BTCUSDT", Timeframe: "1h"}: historyCandles(historyMonday-3600, 3600, 50, -1),
			{Symbol: "ETHUSDT", Timeframe: "5m"}: historyCandles(historyMonday-300, 300, 100, 110, 120, 125, 2000),
			{Symbol: "SOLUSDT", Timeframe: "5m"}: historyCandles(historyMonday-300, 300, 100, 101, 102, 103, 2500),
		}}
		s.SetKlinesFetcher(f)
		req := backtestRequest{Strategy: def, StartTime: historyMonday, EndTime: historyMonday + 600, Capital: 1000, FeeRate: -1,
			Portfolio: &strategyx.PortfolioOptions{Symbols: []string{"solusdt", " ETHUSDT "}, MaxPositions: 1}}
		if saved {
			req.Strategy = nil
			req.StrategyID = def.ID
		}
		res := replayResult(t, s, req)
		if res.MembershipMode != "fixed" || res.UnknownBars != 0 || !slices.Equal(res.Symbols, []string{"ETHUSDT", "SOLUSDT"}) || res.Bars != 3 || res.StartTime != historyMonday || res.EndTime != historyMonday+600 {
			t.Fatalf("unexpected fixed replay: %+v", res)
		}
		if len(res.Trades) != 1 || res.Trades[0].Symbol != "ETHUSDT" || res.Trades[0].EntryTime != historyMonday+300 || res.Trades[0].EntryPrice != 120 || res.Trades[0].ExitPrice != 125 {
			t.Fatalf("signals, prices or pre-roll leaked: %+v %v", res.Trades, res.Warnings)
		}
		if len(f.calls) != 3 {
			t.Fatalf("loaded unnecessary scope or current symbols: %v", f.calls)
		}
		for k, calls := range f.calls {
			want := historyMonday + 600
			if k.Timeframe == "1h" {
				want = historyMonday - 3600
			}
			if len(calls) != 1 || calls[0]/1000 != want {
				t.Errorf("expected a single shared request for %v ending %d, got %v", k, want, calls)
			}
		}
	}
}

type replayArchive func(string, int64, int64) ([]strategyx.PoolSnapshot, error)

func (a replayArchive) Range(market string, from, to int64) ([]strategyx.PoolSnapshot, error) {
	return a(market, from, to)
}

func TestPoolBacktestInlineAndRecordedTurnover(t *testing.T) {
	s, cfg, _ := newTestServer(t)
	s.engine.(*market.Engine).SetUniverse([]model.SymbolMeta{{Symbol: "NOWUSDT"}, {Symbol: "ETHUSDT", ExitOnly: true}})
	def := historyStrategy("standing == 1")
	// Scores do not change at 00:10, but the monitor constituents change.
	def.Rankings = map[string]strategyx.Ranking{"standing": {Timeframe: "1h", Expr: "close"}}
	snapshots := []strategyx.PoolSnapshot{
		{At: historyMonday - 3600, Symbols: []string{"OLDUSDT"}},
		{At: historyMonday - 60, Symbols: []string{"BTCUSDT"}},
		{At: historyMonday + 360, Symbols: []string{"BRIEFUSDT"}},
		{At: historyMonday + 600, Until: historyMonday + 900, Symbols: []string{"ethusdt"}, Excluded: []string{"BTCUSDT"}},
		{At: historyMonday + 1200, Symbols: []string{}},
		{At: historyMonday + 1501, Symbols: []string{"FUTUREUSDT"}},
	}
	s.SetPoolHistory(replayArchive(func(universe string, from, to int64) ([]strategyx.PoolSnapshot, error) {
		if universe != cfg.Get().Market.Universe || from != historyMonday+300 || to != historyMonday+1500 {
			t.Fatalf("recorded range: %q %d %d", universe, from, to)
		}
		return snapshots, nil
	}))
	for _, mode := range []string{"inline", "recorded"} {
		m := &membershipRequest{Mode: mode}
		if mode == "inline" {
			m.Snapshots = snapshots
		}
		f := &historyFeed{series: map[strategyx.SeriesKey][]model.Candle{
			{Symbol: "BTCUSDT", Timeframe: "1h"}: historyCandles(historyMonday-3600, 3600, 900),
			{Symbol: "ETHUSDT", Timeframe: "1h"}: historyCandles(historyMonday-3600, 3600, 50),
			{Symbol: "BTCUSDT", Timeframe: "5m"}: historyCandles(historyMonday, 300, 100, 110, 120, 130, 140),
			{Symbol: "ETHUSDT", Timeframe: "5m"}: historyCandles(historyMonday, 300, 100, 101, 102, 103, 104),
		}}
		s.SetKlinesFetcher(f)
		req := backtestRequest{Strategy: def, StartTime: historyMonday, EndTime: historyMonday + 1200, Capital: 1000, FeeRate: -1,
			Membership: m, Portfolio: &strategyx.PortfolioOptions{MaxPositionPct: 25}}
		res := replayResult(t, s, req)
		if res.MembershipMode != mode || res.UnknownBars != 1 || len(res.Membership) != 4 || !res.Membership[2].Unknown || res.Membership[3].Unknown || len(res.Membership[3].Symbols) > 0 {
			t.Fatalf("gap and known empty should remain distinct: %+v warnings=%v", res.Membership, res.Warnings)
		}
		if !slices.Equal(res.Symbols, []string{"BTCUSDT", "ETHUSDT"}) || len(f.calls) != 4 {
			t.Fatalf("unrelated members entered replay: %+v calls=%v", res.Symbols, f.calls)
		}
		entries := map[string]int64{}
		for _, trade := range res.Trades {
			entries[trade.Symbol] = trade.EntryTime
		}
		if entries["BTCUSDT"] != historyMonday+300 || entries["ETHUSDT"] != historyMonday+600 {
			t.Fatalf("wrong pool replay: trades=%+v warnings=%v", res.Trades, res.Warnings)
		}
		// An explicit tradable subset keeps the full contemporary comparison group.
		req.Portfolio.Symbols = []string{"ETHUSDT"}
		res = replayResult(t, s, req)
		if len(res.Trades) != 1 || res.Trades[0].Symbol != "ETHUSDT" || res.Trades[0].EntryTime != historyMonday+600 {
			t.Errorf("subset: %+v", res.Trades)
		}
		req.Portfolio = nil
		req.Symbol = "ethusdt"
		req.IncludeCandles = true
		single := historyResult(t, s, req)
		if single.MembershipMode != mode || single.UnknownBars != 1 || len(single.Candles) != 5 || len(single.Trades) != 1 || single.Trades[0].EntryTime != historyMonday+600 || strings.Contains(strings.Join(single.Warnings, " "), "幸存者偏差") {
			t.Fatalf("single replay: %+v", single)
		}
	}
}

func TestPoolBacktestRebuildHistoricalVolume(t *testing.T) {
	s, cfg, _ := newTestServer(t)
	c := cfg.Get()
	c.Market.MaxSymbols, c.Market.MinQuoteVolume24h, c.Market.MaxQuoteVolume24h = 1, 0, 0
	if _, err := cfg.Update(c); err != nil {
		t.Fatal(err)
	}
	def := historyStrategy("standing == 1")
	def.Timeframe = "1h"
	def.Rankings = map[string]strategyx.Ranking{"standing": {Expr: "changePct(1)"}}
	series := map[strategyx.SeriesKey][]model.Candle{}
	for _, sym := range []string{"ETHUSDT", "BTCUSDT", "SOLUSDT"} {
		bars := historyCandles(historyMonday-23*3600, 3600, make([]float64, 27)...)
		for i := range bars {
			bars[i].Open, bars[i].Close, bars[i].Low, bars[i].High = 100, 100, 100, 100
			bars[i].QuoteVolume = map[string]float64{"ETHUSDT": 10, "BTCUSDT": 20, "SOLUSDT": 1}[sym]
		}
		if sym == "ETHUSDT" {
			bars[24].QuoteVolume = 1000
		}
		// SOL has never ranked first. Missing SOL data still makes the final close unknown.
		if sym == "SOLUSDT" {
			bars = bars[:26]
		}
		series[strategyx.SeriesKey{Symbol: sym, Timeframe: "1h"}] = bars
	}
	var once sync.Once
	f := &historyFeed{series: series, hook: func(key strategyx.SeriesKey) error {
		once.Do(func() {
			c.Market.MaxSymbols = 3
			if _, err := cfg.Update(c); err != nil {
				t.Error(err)
			}
			s.SetKlinesFetcher(stubKlines{})
		})
		return nil
	}}
	s.SetKlinesFetcher(f)
	req := backtestRequest{Strategy: def, StartTime: historyMonday, EndTime: historyMonday + 3*3600, Capital: 1000, FeeRate: -1,
		Portfolio:  &strategyx.PortfolioOptions{MaxPositionPct: 20},
		Membership: &membershipRequest{Mode: "rebuild", Candidates: []string{"SOLUSDT", "ETHUSDT", "BTCUSDT"}}}
	res := replayResult(t, s, req)
	if res.MembershipMode != "rebuild" || len(res.Membership) != 3 || !slices.Equal(res.Membership[0].Symbols, []string{"BTCUSDT"}) || !slices.Equal(res.Membership[1].Symbols, []string{"ETHUSDT"}) || res.UnknownBars != 1 {
		t.Fatalf("historical membership: %+v, warnings=%v", res.Membership, res.Warnings)
	}
	if len(f.calls) != 3 || len(res.Symbols) != 2 || res.Bars != 4 || !strings.Contains(strings.Join(res.Warnings, " "), "估算") {
		t.Fatalf("symbols=%v bars=%d calls=%v warnings=%v", res.Symbols, res.Bars, f.calls, res.Warnings)
	}
	for k, calls := range f.calls {
		if len(calls) != 1 {
			t.Fatalf("main and rebuild requested %s twice: %v", k.Symbol, calls)
		}
	}
}

func TestPoolBacktestWeeklyRebuildUsesDailyHistory(t *testing.T) {
	s, _, _ := newTestServer(t)
	def := historyStrategy("close>0")
	def.Timeframe = "1w"
	threshold := 200000.
	def.Filters.MinQuoteVolume24h = &threshold
	const day = 86400
	week := strategyx.SeriesKey{Symbol: "BTCUSDT", Timeframe: "1w"}
	daily := strategyx.SeriesKey{Symbol: "BTCUSDT", Timeframe: "1d"}
	f := &historyFeed{series: map[strategyx.SeriesKey][]model.Candle{
		week:  historyCandles(historyMonday, day*7, 100, 101),
		daily: historyCandles(historyMonday+6*day, day, 250000, 250000, 250000, 250000, 250000, 250000, 250000, 250000),
	}}
	s.SetKlinesFetcher(f)
	req := backtestRequest{Strategy: def, StartTime: historyMonday, EndTime: historyMonday + 7*day, Portfolio: &strategyx.PortfolioOptions{},
		Membership: &membershipRequest{Mode: "rebuild", Candidates: []string{"BTCUSDT"}}}
	res := replayResult(t, s, req)
	if res.Bars != 2 || res.UnknownBars != 0 || len(res.Trades) != 1 || len(f.calls[daily]) != 1 || f.calls[daily][0]/1000 != historyMonday+13*day {
		t.Fatalf("result=%+v calls=%v", res, f.calls)
	}
	// Neither fixed mode nor a single-asset replay can rely on rebuild to fetch the volume.
	req.Membership = &membershipRequest{Mode: "fixed"}
	req.Portfolio.Symbols = []string{"BTCUSDT"}
	if got := replayResult(t, s, req); len(got.Trades) != 1 || len(f.calls[daily]) != 2 {
		t.Fatalf("no daily volume in fixed portfolio: %+v", got)
	}
	req.Portfolio, req.Symbol = nil, "BTCUSDT"
	if got := historyResult(t, s, req); len(got.Trades) != 1 || len(f.calls[daily]) != 3 {
		t.Fatalf("no daily volume in single replay: %+v", got)
	}
}

func TestPoolBacktestWeeklyRankingUsesLastClosedWeekVolume(t *testing.T) {
	s, _, _ := newTestServer(t)
	def := historyStrategy("idx == 0 && standing == 1")
	def.Timeframe = "1m"
	threshold := 50000.
	def.Filters.MinQuoteVolume24h = &threshold
	def.Rankings = map[string]strategyx.Ranking{"standing": {Timeframe: "1w", Expr: "close", Symbols: []string{"BTCUSDT", "SOLUSDT"}}}
	// This Sunday evening, the last confirmed weekly volume filter needs the previous Sunday.
	const day = 86400
	start := historyMonday + 7*day - 3600
	bars := historyCandles(start-1439*60, 60, make([]float64, 1442)...)
	for i := range bars {
		bars[i].Open, bars[i].High, bars[i].Low, bars[i].Close, bars[i].QuoteVolume = 100, 100, 100, 100, 100
	}
	series := map[strategyx.SeriesKey][]model.Candle{
		{Symbol: "BTCUSDT", Timeframe: "1m"}: bars,
		{Symbol: "BTCUSDT", Timeframe: "1w"}: historyCandles(historyMonday-7*day, 7*day, 120),
		{Symbol: "SOLUSDT", Timeframe: "1w"}: historyCandles(historyMonday-7*day, 7*day, 300),
		{Symbol: "BTCUSDT", Timeframe: "1d"}: historyCandles(historyMonday-day, day, 60000, 1, 1, 1, 1, 1, 1),
		{Symbol: "SOLUSDT", Timeframe: "1d"}: historyCandles(historyMonday-day, day, 1, 60000, 60000, 60000, 60000, 60000, 60000),
	}
	f := &historyFeed{series: series}
	s.SetKlinesFetcher(f)
	req := backtestRequest{Strategy: def, StartTime: start, EndTime: start + 120, Portfolio: &strategyx.PortfolioOptions{Symbols: []string{"BTCUSDT"}}}
	got := replayResult(t, s, req)
	if len(f.calls) != 5 || len(got.Trades) != 1 || got.Trades[0].EntryTime != start+60 {
		t.Fatalf("weekly ranking used stale volume: %+v calls=%v", got, f.calls)
	}
}

func TestPoolBacktestLimitsInvalidInputsAndUnknownHistory(t *testing.T) {
	s, _, _ := newTestServer(t)
	f := &historyFeed{}
	s.SetKlinesFetcher(f)
	req := backtestRequest{Strategy: historyStrategy("true"), StartTime: historyMonday, EndTime: historyMonday + 600, Portfolio: &strategyx.PortfolioOptions{Symbols: []string{"BTCUSDT"}}}
	check := func(in backtestRequest, part string) {
		t.Helper()
		rec := historyHTTP(t, s, t.Context(), in, http.StatusBadRequest)
		if !strings.Contains(rec.Body.String(), part) {
			t.Fatalf("expected %q: %s", part, rec.Body)
		}
	}
	for _, m := range []*membershipRequest{
		{Mode: "unknown"}, {Mode: "inline"}, {Mode: "rebuild"},
		{Mode: "fixed", Candidates: []string{"BTCUSDT"}},
		{Mode: "rebuild", Candidates: []string{"BTCUSDT", "btcusdt"}},
	} {
		req.Membership = m
		check(req, "membership")
	}
	req.Membership = &membershipRequest{Mode: "inline", Snapshots: []strategyx.PoolSnapshot{{At: historyMonday + 900 + 1, Symbols: []string{"BTCUSDT"}}}}
	check(req, "没有可用")
	req.Membership = &membershipRequest{Mode: "recorded"}
	check(req, "未启用")
	s.SetPoolHistory(replayArchive(func(string, int64, int64) ([]strategyx.PoolSnapshot, error) { return nil, nil }))
	check(req, "没有可用")
	s.SetPoolHistory(replayArchive(func(string, int64, int64) ([]strategyx.PoolSnapshot, error) { return nil, errors.New("read failure") }))
	historyHTTP(t, s, t.Context(), req, http.StatusInternalServerError)
	req.Membership = nil
	req.Portfolio.Symbols = []string{"ETHUSDT", "ethusdt"}
	check(req, "重复")
	req.Portfolio.Symbols = []string{"BTCUSDT"}
	req.Portfolio.Allocation = "weights"
	check(req, "weights")
	req.Portfolio.Allocation = "equal"
	req.IncludeCandles = true
	check(req, "includeCandles")
	req.IncludeCandles = false
	req.SlippageBps = 10000
	check(req, "slippageBps")
	req.SlippageBps = 0
	req.EndTime = historyMonday + 15000*300
	check(req, "15000")
	req.EndTime -= 300
	for i := 0; i < 35; i++ {
		req.Portfolio.Symbols = append(req.Portfolio.Symbols, fmt.Sprintf("ASSET%dUSDT", i))
	}
	check(req, "512")
	if len(f.calls) != 0 {
		t.Fatalf("preflight touched market: %v", f.calls)
	}
	req.Portfolio.Symbols = []string{"BTCUSDT", "ETHUSDT"}
	req.EndTime = historyMonday + 300
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.hook = func(strategyx.SeriesKey) error { cancel(); return nil }
	historyHTTP(t, s, ctx, req, http.StatusRequestTimeout)
	f.hook = func(strategyx.SeriesKey) error { return errors.New("upstream offline") }
	historyHTTP(t, s, t.Context(), req, http.StatusBadGateway)
}

func TestReplayBounds(t *testing.T) {
	now := historyMonday + 782
	got, err := replayBounds(backtestRequest{StartTime: historyMonday + 1, EndTime: historyMonday + 1800}, "5m", now)
	if err != nil || got.first != historyMonday+300 || got.last != got.first {
		t.Fatal(got, err)
	}
	got, err = replayBounds(backtestRequest{}, "1m", now)
	if err != nil || got.to() != now/60*60 || (got.last-got.first)/60+1 != defaultReplayBars {
		t.Fatal(got, err)
	}
	const week = 7 * 86400
	got, err = replayBounds(backtestRequest{StartTime: historyMonday + 1, EndTime: historyMonday + 3*week - 1}, "1w", historyMonday+4*week)
	if err != nil || got.first != historyMonday+week || got.last != historyMonday+2*week || got.to() != historyMonday+3*week {
		t.Fatal(got, err)
	}
}

func TestReplayJobBudgetBoundaries(t *testing.T) {
	cs, err := strategyx.Compile(historyStrategy("true"))
	if err != nil {
		t.Fatal(err)
	}
	targets := make([]string, 128)
	for i := range targets {
		targets[i] = fmt.Sprintf("ASSET%03dUSDT", i)
	}
	w := replayWindow{first: historyMonday, last: historyMonday + 3999*300, period: 300}
	// 128 series with 4000 opens each use exactly the available 512 pages.
	jobs, err := replayJobs(cs, nil, w, targets, nil)
	if err != nil || len(jobs) != 128 {
		t.Fatalf("at limit: %d jobs, err=%v", len(jobs), err)
	}
	for _, job := range jobs {
		if job.start != w.first || job.end != w.last || job.bars != 4000 {
			t.Fatalf("wrong range: %+v", job)
		}
	}
	w.last += 300
	if _, err := replayJobs(cs, nil, w, targets, nil); err == nil || !strings.Contains(err.Error(), "512") {
		t.Fatalf("page limit: %v", err)
	}
	w.last = w.first + 300
	if _, err := replayJobs(cs, nil, w, targets, []string{"ANOTHERUSDT"}); err == nil || !strings.Contains(err.Error(), "128") {
		t.Fatalf("series limit: %v", err)
	}
}

func TestReplayRejectsHistoryBeforeFirstBar(t *testing.T) {
	s, _, _ := newTestServer(t)
	s.SetKlinesFetcher(rangeKlinesStub{candles: historyCandles(historyMonday+300, 300, 100, 105)})
	req := backtestRequest{Strategy: historyStrategy("true"), StartTime: historyMonday, EndTime: historyMonday + 600, Symbol: "BTCUSDT",
		Membership: &membershipRequest{Mode: "inline", Snapshots: []strategyx.PoolSnapshot{
			{At: historyMonday, Until: historyMonday + 600, Symbols: []string{"BTCUSDT"}},
		}}}
	r := historyHTTP(t, s, t.Context(), req, http.StatusBadRequest)
	if !strings.Contains(r.Body.String(), "没有重叠") {
		t.Fatal(r.Body.String())
	}
}

func TestReplayWarnsAboutAllPrimaryGaps(t *testing.T) {
	s, _, _ := newTestServer(t)
	s.SetKlinesFetcher(rangeKlinesStub{candles: historyCandles(historyMonday+300, 600, 100, 105)})
	req := backtestRequest{Strategy: historyStrategy("false"), StartTime: historyMonday, EndTime: historyMonday + 1200, Symbol: "BTCUSDT", Membership: &membershipRequest{Mode: "fixed"}}
	single := historyResult(t, s, req)
	req.Portfolio = &strategyx.PortfolioOptions{Symbols: []string{"BTCUSDT"}}
	book := replayResult(t, s, req)
	for _, warnings := range [][]string{single.Warnings, book.Warnings} {
		msg := strings.Join(warnings, " ")
		for _, want := range []string{"BTCUSDT 5m", "起始段", "缺口", "尾段"} {
			if !strings.Contains(msg, want) {
				t.Errorf("%q did not identify %q", msg, want)
			}
		}
	}
}

func TestReplayExcludesConflictingHistory(t *testing.T) {
	base := historyCandles(historyMonday, 300, 90, 100, 110)
	other := base[1]
	other.QuoteVolume++
	for _, middle := range [][]model.Candle{{base[1], other}, {other, base[1], base[1]}} {
		bars := append([]model.Candle{base[0], base[0]}, middle...)
		bars = append(bars, base[2])
		got, err := fetchBacktestCandles(t.Context(), rangeKlinesStub{candles: bars}, strategyx.SeriesKey{Symbol: "BTCUSDT", Timeframe: "5m"}, historyMonday, historyMonday+600, 10)
		if err != nil || !slices.Equal(got, []model.Candle{base[0], base[2]}) {
			t.Fatalf("ambiguous volume or duplicate close: %+v, err=%v", got, err)
		}
	}
}

func TestReplayStrictSnapshotDecoding(t *testing.T) {
	for _, row := range []string{
		`{"symbols":["BTCUSDT"]}`,
		`{"at":123}`,
		`{"at":123,"symbols":[],"exclude":["BTCUSDT"]}`,
		`{"at":null,"symbols":[]}`,
	} {
		var m membershipRequest
		if err := json.Unmarshal([]byte(`{"mode":"inline","snapshots":[`+row+`]}`), &m); err == nil {
			t.Fatalf("accepted ambiguous snapshot %s", row)
		}
	}
	var m membershipRequest
	if err := json.Unmarshal([]byte(`{"mode":"inline","snapshots":[{"at":0,"symbols":[]},{"at":123,"unknown":true}]}`), &m); err != nil || len(m.Snapshots) != 2 || m.Snapshots[0].Unknown || !m.Snapshots[1].Unknown || m.Snapshots[1].At != 123 {
		t.Fatalf("known and unknown intervals parsed incorrectly: %+v err=%v", m, err)
	}
}

func TestPoolBacktestWeightedSharedCapital(t *testing.T) {
	s, _, _ := newTestServer(t)
	def := historyStrategy("idx == 0")
	def.Scope = strategyx.Scope{Type: "symbol", Symbols: []string{"SOLUSDT", "ETHUSDT"}}
	f := &historyFeed{series: map[strategyx.SeriesKey][]model.Candle{
		{Symbol: "ETHUSDT", Timeframe: "5m"}: historyCandles(historyMonday, 300, 10, 10, 11),
		{Symbol: "SOLUSDT", Timeframe: "5m"}: historyCandles(historyMonday, 300, 100, 100, 90),
	}}
	s.SetKlinesFetcher(f)
	req := backtestRequest{Strategy: def, StartTime: historyMonday, EndTime: historyMonday + 600, Capital: 1000, FeeRate: -1,
		Portfolio: &strategyx.PortfolioOptions{Allocation: "weights", Weights: map[string]float64{"solusdt": 1, "ETHUSDT": 3}, ReservePct: 20}}
	r := replayResult(t, s, req)
	if len(r.Allocations) != 2 || r.Allocations[0].Symbol != "ETHUSDT" || r.Allocations[0].Allocated != 600 || r.Allocations[1].Allocated != 200 || len(r.EquityCurve) != 3 || r.EquityCurve[1].Cash != 200 || r.FinalEquity != 1040 || r.Metrics.TotalPnL != 40 {
		t.Fatalf("capital or weights were not applied consistently: %+v", r)
	}
}
