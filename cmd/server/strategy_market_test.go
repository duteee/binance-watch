package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/api"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

type mockReferences func(symbol, tf string, limit int, endMS int64) ([]model.Candle, error)

func (f mockReferences) Klines(_ context.Context, symbol, tf string, limit int, endMS int64) ([]model.Candle, error) {
	return f(symbol, tf, limit, endMS)
}

func referenceBar(ts int64, price float64) model.Candle {
	return model.Candle{TS: ts, Open: price, High: price, Low: price, Close: price, Vol: 1}
}

func marketDefinition(when string) *strategyx.Strategy {
	return &strategyx.Strategy{
		ID: "linked", Name: "联动", Enabled: true, Timeframe: "1m",
		Scope: strategyx.Scope{Type: "universe"},
		Sources: map[string]strategyx.MarketSource{
			"benchmark": {Symbol: "BTCUSDT", Timeframe: "1h", Expr: "close > ma(32)"},
		},
		EntryRules: []strategyx.EntryRule{{ID: "long", Name: "开多", Side: strategyx.SideLong, WhenExpr: when}},
		Position:   strategyx.PositionConfig{Sizing: strategyx.Sizing{Mode: "fixedUsdt", Value: 1000}},
	}
}

func TestLiveMarketSharedRankAndReadOnlySources(t *testing.T) {
	for _, first := range []string{"ETHUSDT", "SOLUSDT"} {
		t.Run(first, func(t *testing.T) {
			r, eng, mgr, defs := setupTestRunner(t, &mockRunnerBroker{mode: "live"})
			def := marketDefinition("benchmark && higher && strength == 1")
			def.Sources["higher"] = strategyx.MarketSource{Timeframe: "5m", Expr: "close > 0"}
			def.Rankings = map[string]strategyx.Ranking{"strength": {Expr: "close"}}
			if err := defs.Save(def); err != nil {
				t.Fatal(err)
			}
			eng.SetUniverse([]model.SymbolMeta{
				{Symbol: "SOLUSDT", TickSize: .01, StepSize: .01, QuoteVolume24h: 200},
				{Symbol: "DOGEUSDT", ExitOnly: true},
				{Symbol: "ETHUSDT", TickSize: .01, StepSize: .01, HasQuoteVolume24h: true},
			})
			now := time.Now().Truncate(time.Minute)
			for sym, px := range map[string]float64{"ETHUSDT": 100, "SOLUSDT": 120, "DOGEUSDT": 900} {
				for i := int64(10); i >= 1; i-- {
					eng.SeedCandle(sym, referenceBar(now.Unix()-60*i, px))
				}
				// The forming bar would invert the order.
				if sym == "ETHUSDT" {
					px = 130
				}
				eng.OnTick(model.Tick{Symbol: sym, TS: now, Price: px})
			}
			var calls atomic.Int32
			fetch := mockReferences(func(sym, tf string, limit int, endMS int64) ([]model.Candle, error) {
				calls.Add(1)
				end := strategyx.MarketClosedAt(now.Unix(), "1h")
				if sym != "BTCUSDT" || tf != "1h" || limit != 32 || endMS != end*1000-1 {
					t.Errorf("unexpected request %s %s %d %d", sym, tf, limit, endMS)
					return nil, errors.New("unexpected request")
				}
				var bars []model.Candle
				for i := int64(32); i > 0; i-- {
					bars = append(bars, referenceBar(end-i*3600, 200-float64(i)))
				}
				return append(bars, referenceBar(end, 1)), nil
			})
			r.marketSource = func() (strategyRoute, api.KlinesFetcher) {
				return strategyRoute{universe: "futures"}, fetch
			}
			r.reload()
			sessions := []*liveSession{r.sessions["linked|ETHUSDT"], r.sessions["linked|SOLUSDT"]}
			if len(r.sessions) != 2 || sessions[0] == nil || sessions[1] == nil {
				t.Fatal("unexpected session pool", r.sessions)
			}
			if first == "SOLUSDT" {
				slices.Reverse(sessions)
			}
			r.tickSessions(context.Background(), sessions)
			r.orders.Wait()
			r.tickAll(context.Background())
			r.orders.Wait()
			positions := mgr.Positions()
			if len(positions) != 1 || positions[0].Symbol != "SOLUSDT" || calls.Load() != 1 {
				t.Fatalf("positions=%+v calls=%d", positions, calls.Load())
			}
			if _, exists := eng.Meta("BTCUSDT"); exists || len(eng.Candles("BTCUSDT", 1)) != 0 {
				t.Fatal("read-only reference leaked into the trading pool")
			}
			m := r.references.data
			if q, ok := m.QuoteVolume24h["ETHUSDT"]; !ok || q != 0 || m.QuoteVolume24h["SOLUSDT"] != 200 ||
				!slices.Equal(m.Excluded, []string{"DOGEUSDT"}) {
				t.Fatalf("quotes=%v excluded=%v", m.QuoteVolume24h, m.Excluded)
			}
			var policy struct{ MonitorSymbols, MonitorExcluded []string }
			if err := json.Unmarshal(positions[0].ExitPolicy, &policy); err != nil ||
				!slices.Equal(policy.MonitorSymbols, []string{"ETHUSDT", "SOLUSDT"}) ||
				!slices.Equal(policy.MonitorExcluded, []string{"DOGEUSDT"}) {
				t.Fatalf("frozen comparison pool=%v err=%v", policy, err)
			}
		})
	}
}

func TestLiveMissingReferenceBlocksEntryAndPreservesFrozenStop(t *testing.T) {
	for _, held := range []bool{false, true} {
		br := &mockRunnerBroker{mode: "live"}
		r, eng, mgr, defs := setupTestRunner(t, br)
		const sym = "ETHUSDT"
		now := time.Now().Truncate(time.Minute)
		eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, TickSize: .01, StepSize: .01}})
		eng.OnTick(model.Tick{Symbol: sym, TS: now, Price: 100})
		eng.SeedCandle(sym, referenceBar(now.Unix()-60, 95))
		def := marketDefinition("!benchmark")
		def.Exits = strategyx.ExitRules{OnSignalExpr: "benchmark", StopLoss: &strategyx.PriceRule{Mode: "percent", Value: 2}}
		if held {
			policy, err := strategyx.FreezePolicy(def, nil)
			if err != nil {
				t.Fatal(err)
			}
			sig := model.Signal{Symbol: sym, Price: 100, Side: "LONG", StrategyID: def.ID, ExitPolicy: policy}
			if _, err := mgr.OpenFromSignalWithSize(context.Background(), sig, 1000); err != nil {
				t.Fatal(err)
			}
		} else if err := defs.Save(def); err != nil {
			t.Fatal(err)
		}
		r.reload()
		s := r.sessions["linked|ETHUSDT"]
		if s == nil {
			t.Fatal("missing session")
		}
		if held {
			s.state.Position.EntryTime = now.Unix() - 120
		}
		r.tickAll(context.Background())
		r.orders.Wait()
		if len(mgr.Positions()) != 0 || held && !slices.Equal(br.getOrders(), []string{"BUY", "SELL"}) ||
			!held && (len(br.getOrders()) != 0 || s.lastEvalWarning == "") {
			t.Fatalf("held=%v orders=%v warning=%s", held, br.getOrders(), s.lastEvalWarning)
		}
	}
}

func TestLiveWeeklyHistoryReusesClosedCandlesAcrossTicks(t *testing.T) {
	r, _, _, _ := setupTestRunner(t, &mockRunnerBroker{mode: "off"})
	monday := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC).Unix()
	const week = 7 * 86400
	key := strategyx.SeriesKey{Symbol: "ETHUSDT", Timeframe: "1w"}
	needs := map[strategyx.SeriesKey]int{key: 3}
	route := strategyRoute{universe: "futures"}
	var requests []int
	fetch := mockReferences(func(sym, tf string, n int, endMS int64) ([]model.Candle, error) {
		requests = append(requests, n)
		end := (endMS + 1) / 1000
		if sym != key.Symbol || tf != key.Timeframe || (end-monday)%week != 0 {
			t.Errorf("wrong request %s %s end=%d", sym, tf, end)
		}
		var bars []model.Candle
		for i := int64(n); i > 0; i-- {
			bars = append(bars, referenceBar(end-i*week, 100))
		}
		return append(bars, referenceBar(end, 999)), nil
	})
	for _, offset := range []int64{0, 3600, week - 60, week} {
		r.references.freeze(route, monday+offset, nil)
		r.fillReferences(context.Background(), fetch, needs, nil)
		bars := r.references.data.Series[key]
		if len(bars) != 3 || bars[2].TS != monday+(offset/week-1)*week || bars[2].Close != 100 {
			t.Fatalf("offset=%d weekly=%v", offset, bars)
		}
	}
	// Switching away and back to the same named market also invalidates history.
	route.epoch++
	r.references.freeze(route, monday+week, nil)
	r.fillReferences(context.Background(), fetch, needs, nil)
	if !slices.Equal(requests, []int{3, 1, 3}) {
		t.Fatalf("expected initial warmup, one new bar, route reset, got %v", requests)
	}
}

func TestLiveReferenceCannotBridgeGapOrBorrowStaleBar(t *testing.T) {
	r, eng, _, _ := setupTestRunner(t, &mockRunnerBroker{mode: "off"})
	const sym = "ETHUSDT"
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym}})
	end := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC).Unix()
	for i := int64(15); i >= 0; i-- {
		if i != 8 {
			eng.SeedCandle(sym, referenceBar(end-i*60, 100))
		}
	}
	key := strategyx.SeriesKey{Symbol: sym, Timeframe: "5m"}
	needs := map[strategyx.SeriesKey]int{key: 3}
	route := strategyRoute{universe: "futures"}
	r.references.freeze(route, end, eng.Metas())
	r.fillReferences(context.Background(), nil, needs, nil)
	if bars := r.references.data.Series[key]; len(bars) != 2 || bars[0].TS != end-900 || bars[1].TS != end-300 {
		t.Fatalf("incomplete bucket was joined: %v", bars)
	}
	r.references.freeze(route, end+300, eng.Metas())
	fetch := mockReferences(func(_, _ string, _ int, _ int64) ([]model.Candle, error) {
		return []model.Candle{referenceBar(end-300, 100), referenceBar(end+300, 999)}, nil
	})
	r.fillReferences(context.Background(), fetch, needs, nil)
	if bars := r.references.data.Series[key]; len(bars) != 1 || bars[0].TS != end-300 {
		t.Fatalf("borrowed stale or forming candle: %v", bars)
	}
}

func setMockReferences(r *liveRunner, f mockReferences) {
	r.marketSource = func() (strategyRoute, api.KlinesFetcher) {
		return strategyRoute{universe: "futures"}, f
	}
}

func TestLiveLatePeerSharesFullReferenceWindow(t *testing.T) {
	r, eng, _, defs := setupTestRunner(t, &mockRunnerBroker{mode: "off"})
	metas := []model.SymbolMeta{{Symbol: "ETHUSDT"}, {Symbol: "SOLUSDT"}}
	eng.SetUniverse(metas)
	for i, meta := range metas {
		d := marketDefinition("benchmark")
		d.ID = []string{"early", "late"}[i]
		d.Scope = strategyx.Scope{Type: "symbol", Symbols: []string{meta.Symbol}}
		d.Sources["benchmark"] = strategyx.MarketSource{
			Symbol: "BTCUSDT", Expr: []string{"close > 0", "close > ma(20)"}[i],
		}
		d.EntryRules[0].ConfirmExpr, d.EntryRules[0].ConfirmWithinBars = "false", 2
		if err := defs.Save(d); err != nil {
			t.Fatal(err)
		}
	}
	var calls atomic.Int32
	setMockReferences(r, func(_, _ string, n int, end int64) ([]model.Candle, error) {
		calls.Add(1)
		if n != 20 {
			t.Errorf("warmup=%d, want 20", n)
		}
		var bars []model.Candle
		for i := int64(n); i > 0; i-- {
			bars = append(bars, referenceBar((end+1)/1000-i*60, 200-float64(i)))
		}
		return bars, nil
	})
	r.reload()
	now := time.Now().Truncate(time.Minute)
	for i, meta := range metas {
		if i == 1 {
			eng.SetUniverse(append(metas, model.SymbolMeta{Symbol: "ADAUSDT"}))
		}
		eng.SeedCandle(meta.Symbol, referenceBar(now.Unix()-60, 100))
		eng.OnTick(model.Tick{Symbol: meta.Symbol, TS: now, Price: 100})
		r.tickAll(context.Background())
	}
	if calls.Load() != 1 || len(r.references.data.Universe) != 2 ||
		r.sessions["early|ETHUSDT"].state.Armed == nil || r.sessions["late|SOLUSDT"].state.Armed == nil {
		t.Fatalf("late peer lost history or revised the group, calls=%d universe=%v", calls.Load(), r.references.data.Universe)
	}
}

func TestLiveExternalRankUsesClosedDayForQuoteFilter(t *testing.T) {
	r, eng, _, defs := setupTestRunner(t, &mockRunnerBroker{mode: "off"})
	const sym = "ETHUSDT"
	now := time.Now().Truncate(time.Minute)
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, QuoteVolume24h: 5000}})
	eng.SeedCandle(sym, referenceBar(now.Unix()-60, 100))
	eng.OnTick(model.Tick{Symbol: sym, TS: now, Price: 100})
	d := marketDefinition("strength == 2")
	d.Sources = nil
	d.Rankings = map[string]strategyx.Ranking{"strength": {Expr: "close", Symbols: []string{sym, "BTCUSDT"}}}
	minQuote := 2000.0
	d.Filters.MinQuoteVolume24h = &minQuote
	d.EntryRules[0].ConfirmExpr, d.EntryRules[0].ConfirmWithinBars = "false", 2
	if err := defs.Save(d); err != nil {
		t.Fatal(err)
	}
	var pages []int
	setMockReferences(r, func(symbol, tf string, n int, end int64) ([]model.Candle, error) {
		if symbol != "BTCUSDT" || tf != "1m" {
			t.Errorf("unexpected historical quote request %s %s", symbol, tf)
			return nil, errors.New("unexpected request")
		}
		pages = append(pages, n)
		var bars []model.Candle
		for i := int64(n); i > 0; i-- {
			bar := referenceBar((end+1)/1000-i*60, 150)
			bar.QuoteVolume = 2
			bars = append(bars, bar)
		}
		return bars, nil
	})
	r.reload()
	r.tickAll(context.Background())
	s := r.sessions["linked|ETHUSDT"]
	if s.state.Armed == nil || !slices.Equal(pages, []int{1000, 440}) {
		t.Fatalf("pages=%v warning=%q", pages, s.lastEvalWarning)
	}
}

func TestLiveReferenceVolumeRejectsSampledMinutes(t *testing.T) {
	r, eng, _, defs := setupTestRunner(t, &mockRunnerBroker{mode: "off"})
	const sym = "ETHUSDT"
	now := time.Now().Truncate(time.Minute)
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym}})
	eng.OnTick(model.Tick{Symbol: sym, TS: now.Add(-time.Minute), Price: 100, VolDelta: 1})
	eng.OnTick(model.Tick{Symbol: sym, TS: now, Price: 101})
	d := marketDefinition("benchmark")
	d.Sources["benchmark"] = strategyx.MarketSource{Expr: "volume > 10"}
	d.EntryRules[0].ConfirmExpr, d.EntryRules[0].ConfirmWithinBars = "false", 2
	if err := defs.Save(d); err != nil {
		t.Fatal(err)
	}
	setMockReferences(r, func(_, _ string, _ int, end int64) ([]model.Candle, error) {
		bar := referenceBar((end+1)/1000-60, 100)
		bar.Vol = 12
		return []model.Candle{bar}, nil
	})
	r.reload()
	r.tickAll(context.Background())
	s := r.sessions["linked|ETHUSDT"]
	if s.state.Armed == nil || s.candles[0].Vol != 1 {
		t.Fatalf("sampled volume leaked into the reference or changed the main clock: %s", s.lastEvalWarning)
	}
}

func TestLiveLateExitUsesHistoricalRankAndVolume(t *testing.T) {
	r, eng, mgr, _ := setupTestRunner(t, &mockRunnerBroker{mode: "live"})
	const sym = "ETHUSDT"
	now := time.Now().Truncate(time.Minute)
	// ETH was eligible at the decision time but is below the threshold today.
	eng.SetUniverse([]model.SymbolMeta{
		{Symbol: sym, TickSize: .01, StepSize: .01, QuoteVolume24h: 1},
		{Symbol: "BTCUSDT", QuoteVolume24h: 5000},
	})
	bar := referenceBar(now.Unix()-120, 100)
	bar.QuoteVolume = 2
	eng.SeedCandle(sym, bar)
	eng.OnTick(model.Tick{Symbol: sym, TS: now, Price: 100})
	d := marketDefinition("false")
	d.Sources = nil
	d.Rankings = map[string]strategyx.Ranking{"strength": {Expr: "close"}}
	d.Exits.OnSignalExpr = "strength == 1"
	minQuote := 2000.0
	d.Filters.MinQuoteVolume24h = &minQuote
	policy, err := strategyx.FreezePolicy(d, &strategyx.MarketData{Universe: []string{sym, "BTCUSDT"}})
	if err != nil {
		t.Fatal(err)
	}
	sig := model.Signal{Symbol: sym, Price: 100, Side: "LONG", StrategyID: d.ID, ExitPolicy: policy}
	if _, err := mgr.OpenFromSignalWithSize(context.Background(), sig, 1000); err != nil {
		t.Fatal(err)
	}
	setMockReferences(r, func(symbol, _ string, n int, end int64) ([]model.Candle, error) {
		var bars []model.Candle
		for i := int64(n); i > 0; i-- {
			ts := (end+1)/1000 - i*60
			c := referenceBar(ts, 100)
			if symbol == "BTCUSDT" {
				c = referenceBar(ts, 90)
				if ts == now.Unix()-60 {
					c = referenceBar(ts, 120) // BTC took the lead after the exit decision.
				}
			}
			c.QuoteVolume = 2
			bars = append(bars, c)
		}
		return bars, nil
	})
	r.reload()
	s := r.sessions["linked|ETHUSDT"]
	s.state.Position.EntryTime = now.Unix() - 180
	r.tickAll(context.Background())
	r.orders.Wait()
	if len(mgr.Positions()) != 0 {
		t.Fatalf("late exit observed the arrival minute: %s", s.lastEvalWarning)
	}
}

func TestLiveMarketDiscardedIfRouteChangesWhileReading(t *testing.T) {
	r, eng, mgr, defs := setupTestRunner(t, &mockRunnerBroker{mode: "live"})
	const sym = "ETHUSDT"
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, TickSize: .01, StepSize: .01}})
	now := time.Now().Truncate(time.Minute)
	eng.OnTick(model.Tick{Symbol: sym, TS: now, Price: 100})
	eng.SeedCandle(sym, referenceBar(now.Unix()-60, 100))
	def := marketDefinition("benchmark")
	def.Sources["benchmark"] = strategyx.MarketSource{Symbol: "BTCUSDT", Expr: "close > 0"}
	if err := defs.Save(def); err != nil {
		t.Fatal(err)
	}
	var epoch atomic.Uint64
	r.marketSource = func() (strategyRoute, api.KlinesFetcher) {
		return strategyRoute{universe: "futures", epoch: epoch.Load()}, mockReferences(func(_, _ string, _ int, end int64) ([]model.Candle, error) {
			epoch.Add(1)
			return []model.Candle{referenceBar((end+1)/1000-60, 100)}, nil
		})
	}
	r.reload()
	r.tickAll(context.Background())
	r.orders.Wait()
	if epoch.Load() != 1 || len(mgr.Positions()) != 0 || r.references.data != nil ||
		r.sessions["linked|ETHUSDT"].lastEvalTS != 0 {
		t.Fatal("late reference crossed a market boundary")
	}
	previous := r.sessions["linked|ETHUSDT"]
	r.reload()
	if s := r.sessions["linked|ETHUSDT"]; s == nil || s == previous || len(s.candles) != 0 {
		t.Fatal("a rapid round-trip through another market reused a primary clock")
	}
}
