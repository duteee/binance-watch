package main

import (
	"slices"
	"testing"

	"binance-trader/internal/api"
	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
)

type trackedPool struct {
	strategyManager
	locked bool
}

func (m *trackedPool) WithTrackedSymbols(apply func(map[string]float64)) {
	m.locked = true
	defer func() { m.locked = false }()
	apply(map[string]float64{"OLDUSDT": 0.01})
}

type historyObserver struct {
	check    func(config.MarketConfig, []model.SymbolMeta, bool)
	detached bool
}

func (o *historyObserver) Observe(cfg config.MarketConfig, pool []model.SymbolMeta, full bool) {
	o.check(cfg, pool, full)
}
func (o *historyObserver) Detach() { o.detached = true }

func TestPoolHistoryUsesInstalledMembersAndRejectsStaleCallbacks(t *testing.T) {
	r, eng, mgr, _ := setupTestRunner(t, &mockRunnerBroker{mode: "off"})
	srv := api.NewServer(r.cfgMgr, eng, mgr, r.st, r.hub, &execution.DisabledBroker{})
	m := &trackedPool{strategyManager: mgr}
	f := newFeedRunner(r.cfgMgr, eng, m, srv)
	cfg := r.cfgMgr.Get()
	f.current = market.NewBinanceFeed(cfg)
	old := f.target(f.current)
	calls := 0
	archive := &historyObserver{check: func(mc config.MarketConfig, pool []model.SymbolMeta, full bool) {
		calls++
		if mc.Universe != "futures" || m.locked {
			t.Fatalf("invalid callback %s locked=%v", mc.Universe, m.locked)
		}
		if full != (calls == 1) {
			t.Fatalf("initial discovery and filter refresh not distinguished at call %d", calls)
		}
		var names, excluded []string
		for _, meta := range pool {
			actual, ok := eng.Meta(meta.Symbol)
			if !ok || meta.ExitOnly != actual.ExitOnly {
				t.Fatalf("recorded before installation: %+v", pool)
			}
			if meta.ExitOnly {
				excluded = append(excluded, meta.Symbol)
			} else {
				names = append(names, meta.Symbol)
			}
		}
		if !slices.Equal(excluded, []string{"OLDUSDT"}) || full && !slices.Equal(names, []string{"ETHUSDT"}) || !full && len(names) != 0 {
			t.Fatalf("history input names=%v exclusions=%v", names, excluded)
		}
	}}
	f.history = archive
	f.replacePool([]model.SymbolMeta{
		{Symbol: "ETHUSDT", BaseAsset: "ETH", QuoteAsset: "USDT", QuoteVolume24h: 500000},
		{Symbol: "SOLUSDT", BaseAsset: "SOL", QuoteAsset: "USDT", QuoteVolume24h: 1},
	}, cfg)
	cfg.Market.ExcludeSymbols = []string{"ETH"}
	if _, err := r.cfgMgr.Update(cfg); err != nil {
		t.Fatal(err)
	}
	f.requestRefresh()
	if err := f.switchUniverse("spot"); err != nil {
		t.Fatal(err)
	}
	old.apply(func() { f.replacePool(nil, cfg) })
	if calls != 2 || !archive.detached {
		t.Fatalf("calls=%d detached=%v", calls, archive.detached)
	}
}
