package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"binance-trader/internal/api"
	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
)

type mockRunnerBroker struct {
	mu          sync.Mutex
	mode        string
	rejectClose bool
	orders      []string
}

type entryCounter struct {
	strategyManager
	sent int
}

func (c *entryCounter) OpenFromSignalWithSize(context.Context, model.Signal, float64) (*model.Order, error) {
	c.sent++
	return nil, fmt.Errorf("test dispatch")
}

func TestEntryRechecksAccountVersionBeforeDispatch(t *testing.T) {
	db, err := store.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	dir := t.TempDir()
	lib, err := strategyx.NewSQLiteStore(db.SQL(), dir, "first")
	if err != nil {
		t.Fatal(err)
	}
	def := strategyx.DefaultStrategy(config.Default())
	def.Enabled = true
	if err := lib.Create(def); err != nil {
		t.Fatal(err)
	}
	counter := &entryCounter{}
	r := &liveRunner{mgr: counter, stratStore: lib, hub: api.NewHub()}
	dispatch := func(want int) {
		t.Helper()
		sess := &liveSession{inFlightEntry: true}
		r.executeEntry(t.Context(), sess, def, strategyx.Event{}, model.Signal{}, 100, nil)
		if sess.inFlightEntry || counter.sent != want {
			t.Fatalf("sent %d, want %d", counter.sent, want)
		}
	}
	dispatch(1)
	changed := *def
	changed.Enabled = false
	if err := lib.Save(&changed); err != nil {
		t.Fatal(err)
	}
	dispatch(1)
	changed.Enabled = true
	changed.Name += " v2"
	if err := lib.Save(&changed); err != nil {
		t.Fatal(err)
	}
	dispatch(1)
	def = &changed
	dispatch(2)
	r.stratStore, err = strategyx.NewSQLiteStore(db.SQL(), dir, "other")
	if err != nil {
		t.Fatal(err)
	}
	dispatch(2)
	r.stratStore = lib
	if err := lib.Delete(def.ID); err != nil {
		t.Fatal(err)
	}
	dispatch(2)
}

func (b *mockRunnerBroker) Mode() string { return b.mode }
func (b *mockRunnerBroker) MarketOrder(_ context.Context, _, side string, qty, ref float64) (float64, float64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.orders = append(b.orders, side)
	if b.rejectClose && side == "SELL" {
		return 0, 0, fmt.Errorf("mock sell rejected")
	}
	return ref, qty, nil
}
func (b *mockRunnerBroker) getOrders() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, len(b.orders))
	copy(out, b.orders)
	return out
}
func (b *mockRunnerBroker) PlaceTPSL(_ context.Context, _ model.Position) error { return nil }
func (b *mockRunnerBroker) CancelOpenOrders(_ context.Context, _ string) error  { return nil }
func (b *mockRunnerBroker) FetchPositions(_ context.Context) ([]model.ExchangePosition, error) {
	return nil, nil
}
func (b *mockRunnerBroker) BalanceUSDT(_ context.Context) (float64, error) { return 100000, nil }

func setupTestRunner(t *testing.T, br execution.Broker) (*liveRunner, *market.Engine, *execution.Manager, strategyx.StrategyStore) {
	t.Helper()
	dir := t.TempDir()
	cfgMgr, err := config.Load(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfgMgr.SetUniverseRuntime("futures"); err != nil {
		t.Fatal(err)
	}

	st, err := store.NewFileStore(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	stratStore, err := strategyx.NewFileStore(filepath.Join(dir, "strategies"))
	if err != nil {
		t.Fatal(err)
	}
	eng := market.NewEngine()
	hub := api.NewHub()
	var runner *liveRunner
	mgr := execution.NewManager(cfgMgr.Get, eng, br, st, nil, func(kind string, v any) {
		if kind == "positionClosed" && runner != nil {
			if sym, ok := v.(string); ok {
				runner.OnPositionClosed(sym)
			}
		}
	})
	runner = newLiveRunner(eng, mgr, st, hub, nil, cfgMgr, stratStore)
	t.Cleanup(runner.orders.Wait)
	return runner, eng, mgr, stratStore
}

// No HTTP server, chart, snapshot publisher or WS listener is running. Removing
// the symbol from the entry pool must still leave a working path to the broker.
func TestHeadlessStrategyStopWithExitOnlyFeed(t *testing.T) {
	for _, radar := range []bool{false, true} {
		t.Run(fmt.Sprintf("radar=%v", radar), func(t *testing.T) {
			ctx := context.Background()
			br := &mockRunnerBroker{mode: "live"}
			r, eng, mgr, _ := setupTestRunner(t, br)
			const sym = "BTCUSDT"
			now := time.Now().Truncate(time.Minute)
			eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, TickSize: .01, StepSize: .01}})
			eng.OnTick(model.Tick{Symbol: sym, Price: 100, TS: now.Add(-6 * time.Minute)})
			def := marketDefinition("close > 200")
			def.Sources = nil
			def.Exits = strategyx.ExitRules{StopLoss: &strategyx.PriceRule{Mode: "percent", Value: 2}}
			raw, err := strategyx.FreezePolicy(def, nil)
			if err != nil {
				t.Fatal(err)
			}
			sig := model.Signal{Symbol: sym, Price: 100, Side: "LONG", StrategyID: def.ID, ExitPolicy: raw}
			if _, err := mgr.OpenFromSignalWithSize(ctx, sig, 1000); err != nil {
				t.Fatal(err)
			}
			cfg := r.cfgMgr.Get()
			cfg.Scanner = config.ScannerConfig{}
			feeds := newFeedRunner(r.cfgMgr, eng, mgr, nil)
			var events []model.RadarEvent
			if radar {
				cfg.Scanner.AlertDrop5mPct = 4
			}
			feeds.recordRadar = func(e model.RadarEvent) { events = append(events, e) }
			if _, err := r.cfgMgr.Update(cfg); err != nil {
				t.Fatal(err)
			}
			if pool := feeds.installPool(nil, cfg, false); len(pool) != 1 || !pool[0].ExitOnly {
				t.Fatal(pool)
			}
			r.reload()
			s := r.sessions[def.ID+"|"+sym]
			if s == nil || s.state.Position == nil {
				t.Fatal("missing exit session")
			}
			// Model a fill that preceded the closed minute without waiting on wall time.
			s.state.Position.EntryTime = now.Add(-2 * time.Minute).Unix()
			source := feeds.target(nil)
			source.OnTick(model.Tick{Symbol: sym, Price: 95, TS: now.Add(-time.Second)})
			source.OnTick(model.Tick{Symbol: sym, Price: 94, TS: now})
			if len(br.getOrders()) != 1 || !radar && len(events) != 0 || radar && (len(events) != 1 || !slices.Equal(events[0].Tags, []string{"5m急跌"})) {
				t.Fatalf("an alert must not dispatch orders: %+v, events=%+v", br.getOrders(), events)
			}
			r.tickAll(ctx)
			r.orders.Wait()
			r.tickAll(ctx)
			r.orders.Wait()
			if !slices.Equal(br.getOrders(), []string{"BUY", "SELL"}) || len(mgr.Positions()) != 0 {
				t.Fatalf("expected one autonomous exit, orders=%v held=%v", br.getOrders(), mgr.Positions())
			}
		})
	}
}

func TestLiveRunnerOnPositionClosedPreventsGhostReverse(t *testing.T) {
	br := &mockRunnerBroker{mode: "live"}
	runner, eng, mgr, stratStore := setupTestRunner(t, br)

	def := &strategyx.Strategy{
		ID: "rev-test", Name: "反手测试", Enabled: true, Timeframe: "1m",
		Scope: strategyx.Scope{Type: "symbol", Symbols: []string{"BTCUSDT"}},
		EntryRules: []strategyx.EntryRule{
			{
				ID: "go-long", Name: "开多", Side: strategyx.SideLong, Priority: 10,
				When: &strategyx.Condition{Atom: &strategyx.Atom{
					Indicator: "changePct", Params: map[string]strategyx.ParamValue{"window": {Num: 1}},
					Op: "ge", Value: strategyx.ValueRef{Const: func() *float64 { v := 2.0; return &v }()},
				}},
			},
			{
				ID: "go-short", Name: "开空", Side: strategyx.SideShort, Priority: 5,
				When: &strategyx.Condition{Atom: &strategyx.Atom{
					Indicator: "changePct", Params: map[string]strategyx.ParamValue{"window": {Num: 1}},
					Op: "le", Value: strategyx.ValueRef{Const: func() *float64 { v := -2.0; return &v }()},
				}},
			},
		},
		Position: strategyx.PositionConfig{
			Sizing:            strategyx.Sizing{Mode: "fixedUsdt", Value: 1000},
			ReverseOnOpposite: true,
		},
	}
	if err := stratStore.Save(def); err != nil {
		t.Fatal(err)
	}
	eng.SetUniverse([]model.SymbolMeta{{Symbol: "BTCUSDT", TickSize: 0.01, StepSize: 0.001}})

	nowMin := time.Now().Unix() / 60 * 60
	eng.SeedCandle("BTCUSDT", model.Candle{TS: nowMin - 120, Open: 100, High: 100, Low: 100, Close: 100, Vol: 10})
	eng.SeedCandle("BTCUSDT", model.Candle{TS: nowMin - 60, Open: 100, High: 103, Low: 100, Close: 103, Vol: 10})
	eng.OnTick(model.Tick{Symbol: "BTCUSDT", Price: 103, TS: time.Unix(nowMin, 0)})

	runner.reload()
	sess := runner.sessions["rev-test|BTCUSDT"]
	if sess == nil {
		t.Fatal("session not created")
	}
	runner.tickSession(context.Background(), sess)

	// A visible position can still be awaiting protection and durable audit.
	runner.orders.Wait()
	if len(mgr.Positions()) != 1 {
		t.Fatal("expected initial LONG position opened")
	}
	// 手动平仓 -> OnPositionClosed 同步清掉 sess.state.Position
	if _, _, err := mgr.ClosePosition(context.Background(), "BTCUSDT", "手动平仓"); err != nil {
		t.Fatal(err)
	}
	sess.mu.Lock()
	posAfterManual := sess.state.Position
	sess.mu.Unlock()
	if posAfterManual != nil {
		t.Fatalf("expected sess.state.Position cleared after manual close, got %+v", posAfterManual)
	}
}

func TestLiveRunnerDelayedCloseKeepsReopenedPosition(t *testing.T) {
	r, eng, mgr, defs := setupTestRunner(t, &mockRunnerBroker{mode: "live"})
	const sym = "BTCUSDT"
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, TickSize: .01, StepSize: .01}})
	eng.OnTick(model.Tick{Symbol: sym, Price: 100, TS: time.Now()})
	def := marketDefinition("close > 200")
	if err := defs.Save(def); err != nil {
		t.Fatal(err)
	}
	open := func() string {
		t.Helper()
		sig := model.Signal{Symbol: sym, Price: 100, Side: "LONG", StrategyID: def.ID}
		order, err := mgr.OpenFromSignalWithSize(t.Context(), sig, 1000)
		if err != nil {
			t.Fatal(err)
		}
		return order.ClientID
	}
	oldID := open()
	if _, _, err := mgr.ClosePosition(t.Context(), sym, "手动平仓"); err != nil {
		t.Fatal(err)
	}
	newID := open()
	r.reload()
	sess := r.sessions[def.ID+"|"+sym]
	if newID == "" || newID == oldID || sess == nil || sess.entryID != newID || sess.state.Position == nil {
		t.Fatal("reopened position was not attached to the session")
	}
	// A symbol-only notification can arrive after reconciliation attached the next fill.
	reopened := sess.state.Position
	r.OnPositionClosed(sym)
	if sess.state.Position != reopened || sess.entryID != newID {
		t.Fatal("late close removed the new position's strategy protection")
	}
	if _, _, err := mgr.ClosePosition(t.Context(), sym, "手动平仓"); err != nil {
		t.Fatal(err)
	}
	if sess.state.Position != nil {
		t.Fatal("the actual close of the reopened position was ignored")
	}
}

func TestLiveRunnerReloadRemovesShrunkScopeSessions(t *testing.T) {
	br := &mockRunnerBroker{mode: "live"}
	runner, eng, _, stratStore := setupTestRunner(t, br)
	eng.SetUniverse([]model.SymbolMeta{
		{Symbol: "BTCUSDT", Status: "TRADING"},
		{Symbol: "ETHUSDT", Status: "TRADING"},
	})
	def := strategyx.DefaultStrategy(config.Default())
	def.ID = "scope-test"
	def.Enabled = true
	def.Scope = strategyx.Scope{Type: "universe"}
	if err := stratStore.Save(def); err != nil {
		t.Fatal(err)
	}
	runner.reload()
	if len(runner.sessions) != 2 {
		t.Fatalf("want 2 sessions for universe, got %d", len(runner.sessions))
	}
	// 缩小作用域为仅 BTCUSDT
	def.Scope = strategyx.Scope{Type: "symbol", Symbols: []string{"BTCUSDT"}}
	if err := stratStore.Save(def); err != nil {
		t.Fatal(err)
	}
	runner.reload()
	if len(runner.sessions) != 1 || runner.sessions["scope-test|BTCUSDT"] == nil {
		t.Fatalf("expected stale ETHUSDT session removed, got %v", runner.sessions)
	}
}

func TestLiveRunnerScaleOutFailureRollsBackDone(t *testing.T) {
	br := &mockRunnerBroker{mode: "live", rejectClose: true}
	runner, eng, mgr, stratStore := setupTestRunner(t, br)
	eng.SetUniverse([]model.SymbolMeta{{Symbol: "BTCUSDT", TickSize: 0.01, StepSize: 0.01}})
	eng.OnTick(model.Tick{Symbol: "BTCUSDT", Price: 100, TS: time.Now()})

	def := strategyx.DefaultStrategy(config.Default())
	def.ID = "so-test"
	def.Enabled = true
	def.Exits.ScaleOut = []strategyx.ScaleOut{{AtPct: 5, Fraction: 0.5}}
	if err := stratStore.Save(def); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.OpenFromSignalWithSize(context.Background(), model.Signal{
		Symbol: "BTCUSDT", Side: "LONG", Price: 100, StrategyID: "so-test",
	}, 1000); err != nil {
		t.Fatal(err)
	}
	runner.reload()
	sess := runner.sessions["so-test|BTCUSDT"]
	sess.state.ConfirmEntry(strategyx.SideLong, "rule-1", 0, time.Now().Unix(), 100)
	sess.state.Position.ScaleOutDone[0] = true

	runner.executeScaleOuts(context.Background(), sess, def, sess.entryID, []strategyx.Event{{
		Kind: "scaleOut", AtPct: 5, Fraction: 0.5, ScaleOutIdx: 0,
	}}, nil)
	sess.mu.Lock()
	done := sess.state.Position.ScaleOutDone[0]
	sess.mu.Unlock()
	if done {
		t.Fatal("failed scaleOut must clear ScaleOutDone so next bar can retry")
	}
}

func TestFrozenExitSurvivesStrategyRemoval(t *testing.T) {
	r, eng, mgr, defs := setupTestRunner(t, &mockRunnerBroker{mode: "live"})
	eng.SetUniverse([]model.SymbolMeta{{Symbol: "BTCUSDT", TickSize: .01, StepSize: .01}})
	eng.OnTick(model.Tick{Symbol: "BTCUSDT", Price: 100, TS: time.Now()})
	def := strategyx.DefaultStrategy(r.cfgMgr.Get())
	def.ID = "frozen"
	def.Enabled = true
	def.Scope = strategyx.Scope{Type: "symbol", Symbols: []string{"BTCUSDT"}}
	if err := defs.Save(def); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	sig := model.Signal{Symbol: "BTCUSDT", Side: "LONG", Price: 100, StrategyID: def.ID, StrategyVersion: def.Version, ExitPolicy: raw}
	if _, err := mgr.OpenFromSignalWithSize(context.Background(), sig, 1000); err != nil {
		t.Fatal(err)
	}
	if err := defs.Delete(def.ID); err != nil {
		t.Fatal(err)
	}
	// Recovery with neither an existing session nor a stored definition.
	r.reload()
	sess := r.sessions["frozen|BTCUSDT"]
	if sess == nil || !sess.exitOnly || sess.state.Position == nil || sess.def.Version != def.Version {
		t.Fatal("orphaned strategy position")
	}
	replacement := *def
	replacement.Position.ReverseOnOpposite = !def.Position.ReverseOnOpposite
	if err := defs.Save(&replacement); err != nil {
		t.Fatal(err)
	}
	r.reload()
	if s := r.sessions["frozen|BTCUSDT"]; replacement.Version != def.Version || !s.exitOnly || s.def.Position.ReverseOnOpposite != def.Position.ReverseOnOpposite {
		t.Fatal("a replacement with the same version inherited the right to reverse")
	}
	if err := defs.Delete(def.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := mgr.ClosePosition(context.Background(), "BTCUSDT", "test"); err != nil {
		t.Fatal(err)
	}
	r.reload()
	if len(r.sessions) != 0 {
		t.Fatal("deleted definition reactivated")
	}
}

func TestLiveRunnerRestoresPositionOnRestart(t *testing.T) {
	dir := t.TempDir()
	cfgMgr, err := config.Load(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	st1, err := store.NewFileStore(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	stratStore, err := strategyx.NewFileStore(filepath.Join(dir, "strategies"))
	if err != nil {
		t.Fatal(err)
	}
	def := strategyx.DefaultStrategy(cfgMgr.Get())
	def.ID = "restart-strat"
	def.Enabled = true
	def.Scope = strategyx.Scope{Type: "symbol", Symbols: []string{"BTCUSDT"}}
	if err := stratStore.Save(def); err != nil {
		t.Fatal(err)
	}

	eng1 := market.NewEngine()
	eng1.SetUniverse([]model.SymbolMeta{{Symbol: "BTCUSDT", TickSize: 0.01, StepSize: 0.01}})
	eng1.OnTick(model.Tick{Symbol: "BTCUSDT", Price: 100, TS: time.Now()})
	br := &mockRunnerBroker{mode: "live"}
	mgr1 := execution.NewManager(cfgMgr.Get, eng1, br, st1, nil, nil)
	if _, err := mgr1.OpenFromSignalWithSize(context.Background(), model.Signal{
		Symbol: "BTCUSDT", Side: "LONG", Price: 100, StrategyID: "restart-strat", RuleID: "price-surge",
	}, 1000); err != nil {
		t.Fatal(err)
	}
	_ = st1.Close()

	// 模拟重启：新 FileStore + 新 Manager + 新 liveRunner
	st2, err := store.NewFileStore(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	eng2 := market.NewEngine()
	eng2.SetUniverse([]model.SymbolMeta{{Symbol: "BTCUSDT", TickSize: 0.01, StepSize: 0.01}})
	nowMin := time.Now().Unix() / 60 * 60
	for i := 5; i >= 1; i-- {
		eng2.SeedCandle("BTCUSDT", model.Candle{
			TS: nowMin - int64(i*60), Open: 100, High: 100, Low: 100, Close: 100, Vol: 10,
		})
	}
	mgr2 := execution.NewManager(cfgMgr.Get, eng2, br, st2, nil, nil)
	runner2 := newLiveRunner(eng2, mgr2, st2, api.NewHub(), nil, cfgMgr, stratStore)
	runner2.reload()
	sess := runner2.sessions["restart-strat|BTCUSDT"]
	if sess == nil || sess.state.Position == nil {
		t.Fatalf("expected restored strategy position in liveSession, got sess=%v", sess)
	}
	runner2.pollNewBars(sess, "BTCUSDT")
	sess.mu.Lock()
	entryIdx := sess.state.Position.EntryIdx
	sess.mu.Unlock()
	if entryIdx < 0 {
		t.Fatalf("expected EntryIdx aligned >= 0 after pollNewBars, got %d", entryIdx)
	}
}

func TestLiveRunnerActivationPoolAndActiveTargets(t *testing.T) {
	br := &mockRunnerBroker{mode: "live"}
	runner, eng, _, stratStore := setupTestRunner(t, br)
	eng.SetUniverse([]model.SymbolMeta{
		{Symbol: "BTCUSDT", TickSize: 0.01, StepSize: 0.001},
		{Symbol: "FLATUSDT", TickSize: 0.01, StepSize: 0.001},
	})

	constVal := func(v float64) *float64 { return &v }
	def := &strategyx.Strategy{
		ID: "act-pool", Name: "活跃池测试", Enabled: true, Timeframe: "1m",
		Scope: strategyx.Scope{Type: "universe"},
		Activation: &strategyx.ActivationConfig{
			HoldBars: 10,
			When: &strategyx.Condition{Atom: &strategyx.Atom{
				Indicator: "changePct", Params: map[string]strategyx.ParamValue{"window": {Num: 1}},
				Op: "ge", Value: strategyx.ValueRef{Const: constVal(3)},
			}},
		},
		EntryRules: []strategyx.EntryRule{{
			ID: "r1", Name: "金叉", Side: strategyx.SideLong, Priority: 10,
			When: &strategyx.Condition{Atom: &strategyx.Atom{
				Indicator: "ma", Params: map[string]strategyx.ParamValue{"period": {Num: 20}},
				Op: "lt", Value: strategyx.ValueRef{Const: constVal(1)}, // 故意不触发入场，仅测试进入 ACTIVE 池
			}},
		}},
		Position: strategyx.PositionConfig{Sizing: strategyx.Sizing{Mode: "fixedUsdt", Value: 1000}},
	}
	if err := stratStore.Save(def); err != nil {
		t.Fatal(err)
	}

	nowMin := time.Now().Unix() / 60 * 60
	// BTCUSDT 暴拉 +5%，FLATUSDT 横盘 0%
	eng.SeedCandle("BTCUSDT", model.Candle{TS: nowMin - 120, Open: 100, High: 100, Low: 100, Close: 100, Vol: 10})
	eng.SeedCandle("BTCUSDT", model.Candle{TS: nowMin - 60, Open: 100, High: 105, Low: 100, Close: 105, Vol: 10})
	eng.OnTick(model.Tick{Symbol: "BTCUSDT", Price: 105, TS: time.Unix(nowMin, 0)})

	eng.SeedCandle("FLATUSDT", model.Candle{TS: nowMin - 120, Open: 100, High: 100, Low: 100, Close: 100, Vol: 10})
	eng.SeedCandle("FLATUSDT", model.Candle{TS: nowMin - 60, Open: 100, High: 100, Low: 100, Close: 100, Vol: 10})
	eng.OnTick(model.Tick{Symbol: "FLATUSDT", Price: 100, TS: time.Unix(nowMin, 0)})

	runner.reload()
	runner.tickAll(context.Background())

	targets := runner.ActiveTargets()
	if len(targets) != 1 || targets[0].Symbol != "BTCUSDT" || targets[0].Phase != "ACTIVE" || targets[0].RemainBars != 10 {
		t.Fatalf("expected only BTCUSDT ACTIVE(remain=10), got %+v", targets)
	}
	if as, ok := runner.st.(store.AuditStore); ok {
		audits := as.LoadRecentAudits(10)
		if len(audits) == 0 || audits[0].Kind != "ACTIVATED" || audits[0].Symbol != "BTCUSDT" {
			t.Fatalf("expected ACTIVATED audit event for BTCUSDT, got %+v", audits)
		}
	}
}

func TestLiveRunnerActivationImmediateShortEntry(t *testing.T) {
	br := &mockRunnerBroker{mode: "live"}
	runner, eng, _, stratStore := setupTestRunner(t, br)
	if err := runner.cfgMgr.SetUniverseRuntime("futures"); err != nil {
		t.Fatal(err)
	}
	eng.SetUniverse([]model.SymbolMeta{{Symbol: "BTCUSDT", TickSize: 0.01, StepSize: 0.001}})

	constVal := func(v float64) *float64 { return &v }
	def := &strategyx.Strategy{
		ID: "act-imm-short", Name: "入池直接做空", Enabled: true, Timeframe: "1m",
		Scope: strategyx.Scope{Type: "universe"},
		Activation: &strategyx.ActivationConfig{
			HoldBars:  8,
			EntrySide: strategyx.ActivationEntryShort,
			When: &strategyx.Condition{Atom: &strategyx.Atom{
				Indicator: "changePct", Params: map[string]strategyx.ParamValue{"window": {Num: 1}},
				Op: "ge", Value: strategyx.ValueRef{Const: constVal(3)},
			}},
		},
		Exits:    strategyx.ExitRules{StopLoss: &strategyx.PriceRule{Mode: "percent", Value: 3}},
		Position: strategyx.PositionConfig{Sizing: strategyx.Sizing{Mode: "fixedUsdt", Value: 1000}},
	}
	if err := stratStore.Save(def); err != nil {
		t.Fatal(err)
	}

	nowMin := time.Now().Unix() / 60 * 60
	eng.SeedCandle("BTCUSDT", model.Candle{TS: nowMin - 120, Open: 100, High: 100, Low: 100, Close: 100, Vol: 10})
	eng.SeedCandle("BTCUSDT", model.Candle{TS: nowMin - 60, Open: 100, High: 105, Low: 100, Close: 105, Vol: 10})
	eng.OnTick(model.Tick{Symbol: "BTCUSDT", Price: 105, TS: time.Unix(nowMin, 0)})

	runner.reload()
	runner.tickAll(context.Background())

	runner.orders.Wait()
	orders := br.getOrders()
	if len(orders) != 1 || orders[0] != "SELL" {
		t.Fatalf("expected immediate SELL market order on pool activation, got %+v", orders)
	}
	sigs := runner.st.LoadRecentSignals(10)
	if len(sigs) == 0 || sigs[0].Side != "SHORT" || !strings.Contains(sigs[0].Reason, "入池当场开空") {
		t.Fatalf("expected signal with 入池当场开空 reason, got %+v", sigs)
	}
	targets := runner.ActiveTargets()
	if len(targets) != 1 || targets[0].Phase != "IN_POSITION" || targets[0].PositionSide != "SHORT" {
		t.Fatalf("expected ActiveTargets IN_POSITION SHORT after immediate entry, got %+v", targets)
	}
}

func TestActiveTargetsDoesNotLeakOtherStrategyPosition(t *testing.T) {
	br := &mockRunnerBroker{mode: "paper"}
	runner, eng, _, stratStore := setupTestRunner(t, br)
	eng.SetUniverse([]model.SymbolMeta{{Symbol: "BTCUSDT", TickSize: 0.01, StepSize: 0.001}})

	constVal := func(v float64) *float64 { return &v }
	stratA := &strategyx.Strategy{
		ID: "strat-a", Name: "策略A", Enabled: true, Timeframe: "1m",
		Scope: strategyx.Scope{Type: "universe"},
		Activation: &strategyx.ActivationConfig{
			HoldBars: 5,
			When: &strategyx.Condition{Atom: &strategyx.Atom{
				Indicator: "changePct", Params: map[string]strategyx.ParamValue{"window": {Num: 1}},
				Op: "ge", Value: strategyx.ValueRef{Const: constVal(3)},
			}},
		},
		EntryRules: []strategyx.EntryRule{{
			ID: "r1", Name: "多", Side: strategyx.SideLong, Priority: 1,
			When: &strategyx.Condition{Atom: &strategyx.Atom{
				Indicator: "close", Op: "lt", Value: strategyx.ValueRef{Const: constVal(1)},
			}},
		}},
		Position: strategyx.PositionConfig{Sizing: strategyx.Sizing{Mode: "fixedUsdt", Value: 500}},
	}
	if err := stratStore.Save(stratA); err != nil {
		t.Fatal(err)
	}

	nowMin := time.Now().Unix() / 60 * 60
	eng.SeedCandle("BTCUSDT", model.Candle{TS: nowMin - 120, Open: 100, High: 100, Low: 100, Close: 100, Vol: 10})
	eng.SeedCandle("BTCUSDT", model.Candle{TS: nowMin - 60, Open: 100, High: 105, Low: 100, Close: 105, Vol: 10})
	eng.OnTick(model.Tick{Symbol: "BTCUSDT", Price: 105, TS: time.Unix(nowMin, 0)})

	// 另一策略 B 持有 BTCUSDT 持仓，不得串扰到策略 A 的 ACTIVE 行。
	if _, err := runner.mgr.OpenFromSignalWithSize(context.Background(), model.Signal{
		Symbol: "BTCUSDT", Side: "SHORT", Price: 105,
		StrategyID: "strat-b", StrategyName: "策略B", Reason: "B开空",
	}, 500); err != nil {
		t.Fatal(err)
	}

	runner.reload()
	runner.tickAll(context.Background())

	targets := runner.ActiveTargets()
	if len(targets) != 1 || targets[0].StrategyID != "strat-a" || targets[0].Phase != "ACTIVE" {
		t.Fatalf("expected 1 ACTIVE target for strat-a, got %+v", targets)
	}
	if targets[0].PositionSide != "" || targets[0].PositionPnLPct != 0 {
		t.Fatalf("expected strat-a ACTIVE target not to inherit strat-b position, got %+v", targets[0])
	}
}
