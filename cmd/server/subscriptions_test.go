package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"binance-trader/internal/api"
	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/portfolios"
	"binance-trader/internal/profiles"
	"binance-trader/internal/trading"
)

func TestBookExposureWakeupRefreshesOnlyExitSymbols(t *testing.T) {
	worker, eng, mgr, _ := setupTestRunner(t, &mockRunnerBroker{mode: "off"})
	f := newFeedRunner(worker.cfgMgr, eng, mgr, nil)
	cfg := worker.cfgMgr.Get()
	cfg.Execution.Mode = trading.Paper
	desk, err := trading.New(func() config.Config { return cfg }, t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &portfolios.Session{Profile: profiles.Profile{ID: "bg"}, Desk: desk}
	f.running = func() []*portfolios.Session { return []*portfolios.Session{s} }
	f.clocks = &accountRunners{exposureChanges: make(chan struct{}, 1)}
	f.current = market.NewBinanceFeed(cfg)
	eng.SetUniverse([]model.SymbolMeta{{Symbol: "ETHUSDT"}, {Symbol: "XXXUSDT", ExitOnly: true}})
	eng.OnBook("ETHUSDT", 100, 101)
	// Coalesce bursts, including paper waiting orders without an order event.
	for range 20 {
		f.clocks.emit("bg", "activity", nil)
	}
	f.syncTrackedBooks(t.Context(), f.current)
	if _, ok := eng.Meta("XXXUSDT"); !ok {
		t.Fatal("a superseded snapshot removed a contract")
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.watchTrackedBooks(ctx, f.current) }()
	defer func() { cancel(); <-done }()
	select {
	case <-f.bookChanges:
	case <-time.After(2 * time.Second):
		t.Fatal("book refresh waited for discovery")
	}
	if _, ok := eng.Meta("XXXUSDT"); ok || len(f.refresh) > 0 {
		t.Fatal("stale contract retained or discovery restarted")
	}
	if b, a := eng.BidAsk("ETHUSDT"); b != 100 || a != 101 {
		t.Fatal("active book interrupted", b, a)
	}
}

func TestSubscriptionProjectionMatchesProtectedLiveBooksAndIndependentTradeClock(t *testing.T) {
	worker, eng, mgr, _ := setupTestRunner(t, &mockRunnerBroker{mode: "off"})
	cfg := worker.cfgMgr.Get()
	srv := api.NewServer(worker.cfgMgr, eng, mgr, worker.st, worker.hub, &execution.DisabledBroker{})
	f := newFeedRunner(worker.cfgMgr, eng, mgr, srv)
	f.current = market.NewBinanceFeed(cfg)
	f.clocks = &accountRunners{}
	c := config.Default()
	c.Execution.Mode = trading.Paper
	desk, err := trading.New(func() config.Config { return c }, t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	session := &portfolios.Session{Profile: profiles.Profile{ID: "focus"}, Desk: desk}
	f.running = func() []*portfolios.Session { return []*portfolios.Session{session} }
	f.clocks.byID.Store("focus", worker)
	route := strategyRoute{universe: "futures"}
	p := &eventPlan{route: route, books: map[string]bool{"ETHUSDT": true}, subscriptions: []market.QuoteSubscription{
		{Symbol: "BTCUSDT", Kind: "trade"}, {Symbol: "BTCUSDT", Kind: "mark"},
	}}
	worker.clocks.plan.Store(p)
	syms := []string{"ETHUSDT", "BTCUSDT"}
	eng.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: syms[0]}, {Symbol: syms[1]}}, "futures", cfg.Scanner, nil)
	for _, sym := range syms {
		eng.OnBook(sym, 100, 101)
	}
	for i, mode := range []string{"realtime", "balanced", "economy", "realtime"} {
		cfg.Scanner.Subscriptions.Mode = mode
		if _, err := worker.cfgMgr.Update(cfg); err != nil {
			t.Fatal(err)
		}
		ordinary := f.selectBooks(syms, f.target(f.current))
		s := f.subscriptionStatus("focus")
		if s.Total != 2 || s.Protected != 1 || s.Mode != mode || s.Items[0].Book != []string{"realtime", "snapshot", "paused", "realtime"}[i] ||
			s.Items[1].Book != "realtime" || !slices.Contains(s.Items[1].Reasons, "strategy") || !s.Items[0].Trade || !s.Items[0].Mark ||
			ordinary["ETHUSDT"] || ordinary["BTCUSDT"] != (mode != "realtime") {
			t.Fatal(mode, ordinary, s)
		}
		if b, a := eng.BidAsk("ETHUSDT"); b != 100 || a != 101 {
			t.Fatal("protected quote interrupted", mode, b, a)
		}
		if i > 0 {
			if b, a := eng.BidAsk("BTCUSDT"); b != 0 || a != 0 {
				t.Fatal("stale ordinary quote reused", mode, b, a)
			}
		}
		eng.OnTick(model.Tick{Symbol: "BTCUSDT", Price: 100, TS: time.Now()})
		if eng.PointCount("BTCUSDT") != i+1 || len(f.refresh) > 0 || f.epoch != route.epoch ||
			!slices.Equal(f.clocks.subscriptions(route), p.subscriptions) {
			t.Fatal("strategy or price clock changed")
		}
	}
	view := f.subscriptionStatus("other")
	if view.Items[0].Trade || view.Items[0].Mark || slices.Contains(view.Items[1].Reasons, "strategy") {
		t.Fatal("cross-account reasons", view)
	}
}
