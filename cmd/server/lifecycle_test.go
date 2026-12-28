package main

import (
	"context"
	"encoding/json"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/api"
	"binance-trader/internal/execution"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
)

func TestLivePeriodAndTrackingOnly(t *testing.T) {
	br := &mockRunnerBroker{mode: "live"}
	r, eng, mgr, defs := setupTestRunner(t, br)
	const sym = "BTCUSDT"
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, Status: "TRADING", TickSize: .01, StepSize: .01}})
	eng.OnTick(model.Tick{Symbol: sym, Price: 100, TS: time.Now()})
	def := strategyx.DefaultStrategy(r.cfgMgr.Get())
	def.Enabled = true
	def.Scope = strategyx.Scope{Type: "symbol", Symbols: []string{sym}}
	if err := defs.Save(def); err != nil {
		t.Fatal(err)
	}
	r.reload()
	key := def.ID + "|" + sym
	prev := r.sessions[key]
	prev.candles = []model.Candle{{TS: 120}}
	prev.state.Armed = &strategyx.ArmedState{RuleID: "test"}
	def.Timeframe = "5m"
	if err := defs.Save(def); err != nil {
		t.Fatal(err)
	}
	r.reload()
	if s := r.sessions[key]; s == prev || s.state.Armed != nil || len(s.candles) > 0 || s.def.Timeframe != "5m" {
		t.Fatal("reused previous timeframe")
	}
	raw, _ := json.Marshal(def)
	sig := model.Signal{Symbol: sym, Side: "LONG", Price: 100, StrategyID: def.ID, StrategyVersion: def.Version, ExitPolicy: raw}
	if _, err := mgr.OpenFromSignalWithSize(context.Background(), sig, 1000); err != nil {
		t.Fatal(err)
	}
	def.Timeframe = "1m"
	if err := defs.Save(def); err != nil {
		t.Fatal(err)
	}
	feeds := newFeedRunner(r.cfgMgr, eng, mgr, nil)
	metas := feeds.replacePool(nil, r.cfgMgr.Get())
	if len(metas) != 1 || !metas[0].ExitOnly || metas[0].TickSize != .01 {
		t.Fatal(metas)
	}
	eng.SetUniverse(nil)
	cfg := r.cfgMgr.Get()
	cfg.Market.ExcludeSymbols = []string{sym}
	metas = feeds.replacePool([]model.SymbolMeta{{Symbol: sym, TickSize: .01, StepSize: .125, QuoteVolume24h: 500000}}, cfg)
	if len(metas) != 1 || !metas[0].ExitOnly || metas[0].StepSize != .125 {
		t.Fatal("lost trading rules on cold start", metas)
	}
	r.reload()
	if s := r.sessions[key]; s == nil || !s.exitOnly || s.def.Timeframe != "5m" || s.state.Position == nil {
		t.Fatal("frozen position lost")
	}
	if _, _, err := mgr.ClosePosition(context.Background(), sym, "test"); err != nil {
		t.Fatal(err)
	}
	r.reload()
	if len(r.sessions) > 0 {
		t.Fatal("exit-only symbol still eligible")
	}
}

func TestMultiStepScaleOutUsesRemainingQuantity(t *testing.T) {
	r, eng, mgr, defs := setupTestRunner(t, &mockRunnerBroker{mode: "live"})
	const sym = "BTCUSDT"
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, TickSize: .01, StepSize: .01}})
	now := time.Now().Truncate(time.Minute)
	eng.OnTick(model.Tick{Symbol: sym, Price: 100, TS: now.Add(-time.Minute)})
	def := strategyx.DefaultStrategy(r.cfgMgr.Get())
	def.Enabled = true
	def.Exits = strategyx.ExitRules{ScaleOut: []strategyx.ScaleOut{{AtPct: 1, Fraction: .5}, {AtPct: 2, Fraction: .5}}}
	if err := defs.Save(def); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(def)
	sig := model.Signal{Symbol: sym, Side: "LONG", Price: 100, StrategyID: def.ID, StrategyVersion: def.Version, ExitPolicy: raw}
	if _, err := mgr.OpenFromSignalWithSize(context.Background(), sig, 1000); err != nil {
		t.Fatal(err)
	}
	eng.SeedCandle(sym, model.Candle{TS: now.Unix() - 60, Open: 100, High: 105, Low: 100, Close: 105})
	r.reload()
	if r.sessions[def.ID+"|"+sym].exitOnly {
		t.Fatal("unchanged definition should still be active")
	}
	r.tickAll(context.Background())
	r.orders.Wait()
	if p := mgr.Positions()[0]; p.Qty != 10 || len(p.ScaleOutSteps) != 0 {
		t.Fatalf("pre-entry bar triggered a sale: qty=%v steps=%v", p.Qty, p.ScaleOutSteps)
	}
	// Restore the same ledger with an entry just before the profitable minute.
	st := r.st.(store.StateStore)
	state, err := st.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	state.Positions[0].EntryTS = now.Add(-time.Minute)
	if err := st.SaveState(*state); err != nil {
		t.Fatal(err)
	}
	mgr = execution.NewManager(r.cfgMgr.Get, eng, &mockRunnerBroker{mode: "live"}, r.st, nil, nil)
	r = newLiveRunner(eng, mgr, r.st, r.hub, nil, r.cfgMgr, defs)
	r.reload()
	r.tickAll(context.Background())
	r.orders.Wait()
	if p := mgr.Positions()[0]; p.Qty != 2.5 || !slices.Equal(p.ScaleOutSteps, []int{1, 2}) {
		t.Fatalf("quantity %v, steps %v", p.Qty, p.ScaleOutSteps)
	}
	if filled := r.sessions[def.ID+"|"+sym].state.Position.ScaleOutFilled; !filled[0] || !filled[1] {
		t.Fatalf("missing actual fills %v", filled)
	}
	delete(r.sessions, def.ID+"|"+sym)
	r.reload()
	done := r.sessions[def.ID+"|"+sym].state.Position.ScaleOutDone
	if !done[0] || !done[1] {
		t.Fatal("did not recover both steps", done)
	}
	if filled := r.sessions[def.ID+"|"+sym].state.Position.ScaleOutFilled; !filled[0] || !filled[1] {
		t.Fatalf("restart lost actual fills %v", filled)
	}
}

func TestTimeStopSurvivesBufferTrimmingAndRestart(t *testing.T) {
	r, eng, _, _ := setupTestRunner(t, &mockRunnerBroker{mode: "live"})
	const sym = "BTCUSDT"
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym}})
	now := time.Now().Truncate(time.Minute).Unix()
	eng.SeedCandle(sym, model.Candle{TS: now - 60, Open: 100, High: 100, Low: 100, Close: 100})
	def := strategyx.DefaultStrategy(r.cfgMgr.Get())
	def.Timeframe = "1m"
	def.Exits = strategyx.ExitRules{TimeStop: &strategyx.TimeStop{Bars: liveBufferMax}}
	cs, err := strategyx.Compile(def)
	if err != nil {
		t.Fatal(err)
	}
	for _, restart := range []bool{false, true} {
		st := strategyx.NewState(sym)
		st.ConfirmEntry("LONG", "rule", 0, now-int64(liveBufferMax*60), 100)
		sess := &liveSession{state: st, def: def, alignEntry: restart}
		if restart {
			st.Position.EntryIdx = -1
		} else {
			adjustStateIndices(st, liveBufferMax)
		}
		r.pollNewBars(sess, sym)
		events := strategyx.NewEngine(cs).Step(st, strategyx.NewEvaluator(sess.candles, nil), 0)
		if len(events) != 1 || events[0].Reason != strategyx.ReasonTimeStop {
			t.Fatalf("restart=%v entry index=%d events=%v", restart, st.Position.EntryIdx, events)
		}
	}
}

func TestFeedSwitchDiscardsLateUpdates(t *testing.T) {
	r, eng, mgr, _ := setupTestRunner(t, &mockRunnerBroker{mode: "off"})
	srv := api.NewServer(r.cfgMgr, eng, mgr, r.st, r.hub, &execution.DisabledBroker{})
	feeds := newFeedRunner(r.cfgMgr, eng, mgr, srv)
	feeds.current = market.NewBinanceFeed(r.cfgMgr.Get())
	old := feeds.target(feeds.current)
	const sym = "BTCUSDT"
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym}})
	old.OnTick(model.Tick{Symbol: sym, Price: 100, TS: time.Now()})
	if err := feeds.switchUniverse("spot"); err != nil {
		t.Fatal(err)
	}
	eng.OnTick(model.Tick{Symbol: "OTHER", Price: 12, TS: time.Now()})
	if len(eng.Metas()) != 0 {
		t.Fatal("empty pool accepted ticker")
	}
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym}})
	old.OnTick(model.Tick{Symbol: sym, Price: 111, TS: time.Now()})
	old.SeedCandle(sym, model.Candle{TS: 60, Close: 100})
	old.bookHandler(true)(sym, 98, 99)
	old.apply(func() { t.Fatal("stale callback ran") })
	if _, ok := eng.Price(sym); ok || len(eng.Candles(sym, 10)) != 0 {
		t.Fatal("cross-market price")
	}
	feeds.requestRefresh()
	feeds.requestRefresh()
	if len(feeds.refresh) != 1 {
		t.Fatal("refresh not coalesced")
	}
}

func TestFilterChangeTakesEffectBeforeDiscovery(t *testing.T) {
	r, eng, mgr, _ := setupTestRunner(t, &mockRunnerBroker{mode: "live"})
	feeds := newFeedRunner(r.cfgMgr, eng, mgr, nil)
	const sym = "BTCUSDT"
	meta := model.SymbolMeta{Symbol: sym, BaseAsset: "BTC", Status: "TRADING", QuoteVolume24h: 500000, TickSize: .01, StepSize: .01}
	eng.SetUniverse([]model.SymbolMeta{meta})
	eng.OnTick(model.Tick{Symbol: sym, Price: 100, TS: time.Now()})
	cfg := r.cfgMgr.Get()
	cfg.Market.ExcludeSymbols = []string{"BTC"}
	if _, err := r.cfgMgr.Update(cfg); err != nil {
		t.Fatal(err)
	}
	feeds.requestRefresh()
	if _, ok := eng.Meta(sym); ok {
		t.Fatal("blacklisted symbol still eligible")
	}
	if _, err := mgr.OpenManual(context.Background(), "futures", sym, "LONG", 100); err == nil {
		t.Fatal("manual entry before discovery")
	}
}

func TestWatchFeedDoesNotConfuseRESTWithWebsocketActivity(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := time.Now().Truncate(time.Second)
	last := &atomic.Int64{}
	last.Store(start.UnixMilli())
	ticks := make(chan time.Time, 3)
	ticks <- start.Add(20 * time.Second)
	ticks <- start.Add(30 * time.Second)
	ticks <- start.Add(95 * time.Second)
	done := make(chan int, 1)
	go func() {
		polls := 0
		watchFeed(ctx, ticks, last, func(ctx context.Context) {
			if _, ok := ctx.Deadline(); !ok {
				t.Error("fallback lacks deadline")
			}
			polls++
		})
		done <- polls
	}()
	select {
	case n := <-done:
		if n != 1 {
			t.Fatalf("polls=%d", n)
		}
	case <-time.After(time.Second):
		t.Fatal("did not restart stale feed")
	}
	cancel()
	watchFeed(ctx, nil, last, func(context.Context) { t.Fatal("poll after stop") })
}
