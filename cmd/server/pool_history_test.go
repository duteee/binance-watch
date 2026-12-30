package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"binance-trader/internal/api"
	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
)

func TestRadarUpdateDoesNotInvalidateDiscoveryOrRestoreOldRules(t *testing.T) {
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/fapi/v1/exchangeInfo":
			io.WriteString(w, `{"symbols":[{"symbol":"ETHUSDT","baseAsset":"ETH","quoteAsset":"USDT","status":"TRADING"}]}`)
		case "/fapi/v1/ticker/24hr":
			io.WriteString(w, `[{"symbol":"ETHUSDT","quoteVolume":"500000"}]`)
		case "/fapi/v1/klines":
			io.WriteString(w, "[]")
		default:
			http.NotFound(w, req)
		}
	}))
	defer host.Close()
	t.Setenv("BT_API_BASE", host.URL)
	r, eng, mgr, _ := setupTestRunner(t, &mockRunnerBroker{mode: "off"})
	srv := api.NewServer(r.cfgMgr, eng, mgr, r.st, r.hub, &execution.DisabledBroker{})
	f := newFeedRunner(r.cfgMgr, eng, mgr, srv)
	stale := r.cfgMgr.Get()
	f.current = market.NewBinanceFeed(stale)
	var events []model.RadarEvent
	f.recordRadar = func(e model.RadarEvent) { events = append(events, e) }
	target := f.target(f.current)
	install := target.apply
	var once sync.Once
	target.apply = func(apply func()) {
		// Settings change after REST starts, just before publishing the results.
		once.Do(func() {
			cfg := r.cfgMgr.Get()
			cfg.Market.IncludeSymbols = []string{}
			cfg.Scanner.AlertChange1mPct = 0.5
			cfg.Scanner.Radar.RiseWindowSec = 120
			if _, err := r.cfgMgr.Update(cfg); err != nil {
				t.Fatal(err)
			}
			f.updateRadar()
		})
		install(apply)
	}
	if !f.discover(t.Context(), f.current, target) || len(f.refresh) != 0 || len(eng.Metas()) != 1 {
		t.Fatal("radar edit discarded discovery or requested another one")
	}
	// An installer that was waiting for the ledger must also read the latest rules.
	f.replacePool(eng.Metas(), stale)
	now := time.Now()
	eng.SeedPoint("ETHUSDT", model.Point{TS: now.Add(-3 * time.Minute), Price: 100})
	eng.OnTick(model.Tick{Symbol: "ETHUSDT", Price: 101, TS: now})
	if len(events) != 1 || !slices.Equal(events[0].Tags, []string{"2m急涨"}) {
		t.Fatalf("old rules won or recorder lost: %+v", events)
	}
}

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
