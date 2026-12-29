package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"binance-trader/internal/execution"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
)

func TestWorkflowEditReplacesSampledHistoryAtSameTimeframe(t *testing.T) {
	r, eng, _, defs := setupTestRunner(t, &mockRunnerBroker{mode: "off"})
	const sym = "BTCUSDT"
	now := time.Now().Truncate(time.Minute)
	r.now = func() time.Time { return now }
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym}})
	eng.OnTick(model.Tick{Symbol: sym, TS: now, Price: 110})
	d := marketDefinition("false")
	d.Sources = nil
	if err := defs.Save(d); err != nil {
		t.Fatal(err)
	}
	r.reload()
	key := d.ID + "|" + sym
	previous := r.sessions[key]
	price := referenceBar(now.Unix()-120, 100)
	price.FromTicks = true
	previous.candles, previous.lastEvalTS = []model.Candle{price}, price.TS
	d.Activation = &strategyx.ActivationConfig{Permanent: true, WhenExpr: "close > ma(2)"}
	if err := defs.Save(d); err != nil {
		t.Fatal(err)
	}
	setMockReferences(r, func(_, _ string, _ int, _ int64) ([]model.Candle, error) {
		return []model.Candle{referenceBar(price.TS, 120), referenceBar(price.TS+60, 110)}, nil
	})
	r.reload()
	r.tickAll(t.Context())
	s := r.sessions[key]
	if len(s.candles) != 2 || s.candles[0].Close != 120 || s.state.Memory.PermanentActive {
		t.Fatalf("sampled close survived edit: %+v %+v", s.candles, s.state.Memory)
	}
}

func TestWorkflowFrozenVersionMismatchCannotOwnSession(t *testing.T) {
	r, eng, mgr, defs := setupTestRunner(t, &mockRunnerBroker{mode: "live"})
	const sym = "BTCUSDT"
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, StepSize: .001, TickSize: .01}})
	eng.OnTick(model.Tick{Symbol: sym, TS: time.Now(), Price: 100})
	d := settledWorkflow("flat")
	if err := defs.Save(d); err != nil {
		t.Fatal(err)
	}
	r.reload()
	frozen := *d
	frozen.Version++
	raw, err := strategyx.FreezePolicy(&frozen, nil)
	if err != nil {
		t.Fatal(err)
	}
	sig := model.Signal{Symbol: sym, Universe: "futures", Side: "LONG", Price: 100, StrategyID: d.ID, StrategyVersion: d.Version, RuleID: "long", ExitPolicy: raw}
	if _, err = mgr.OpenFromSignalWithSize(t.Context(), sig, 100); err != nil {
		t.Fatal(err)
	}
	r.reload()
	if r.sessions[d.ID+"|"+sym] != nil || len(r.memory.cache) != 0 || len(mgr.Positions()) != 1 {
		t.Fatal("inconsistent frozen version acquired a session, polluted memory or changed the ledger")
	}
}

func TestWorkflowWaitsForCoincidentPrimaryAndExplicitClose(t *testing.T) {
	for _, missing := range []string{"1m", "5m"} {
		t.Run(missing, func(t *testing.T) {
			const sym = "BTCUSDT"
			br := &mockRunnerBroker{mode: "live"}
			r, eng, _, defs := setupTestRunner(t, br)
			d := marketDefinition("true")
			d.Sources = nil
			d.EntryRules[0].Side = strategyx.SideShort
			d.EntryRules = append(d.EntryRules, strategyx.EntryRule{ID: "explicit", Side: strategyx.SideLong, Priority: 20,
				Trigger: &strategyx.Trigger{Type: strategyx.TriggerBarClose, Timeframe: "5m"}, WhenExpr: "close > 0"})
			d.Workflow = &strategyx.Workflow{Initial: "ready", States: []string{"ready", "done"},
				Routes: []strategyx.WorkflowRoute{
					{RuleID: d.EntryRules[0].ID, From: []string{"ready"}, To: "done"},
					{RuleID: "explicit", From: []string{"ready"}, To: "done"},
				}}
			if err := defs.Save(d); err != nil {
				t.Fatal(err)
			}
			boundary := time.Now().Truncate(5 * time.Minute).Add(5 * time.Minute)
			now := boundary
			r.now = func() time.Time { return now }
			eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, TickSize: .01, StepSize: .001}})
			eng.OnTick(model.Tick{Symbol: sym, TS: now, Price: 100})
			setMockReferences(r, func(_, tf string, _ int, _ int64) ([]model.Candle, error) {
				if tf == missing && now == boundary {
					return nil, errors.New("not published yet")
				}
				period := int64(strategyx.IntervalMinutes(tf)) * 60
				return []model.Candle{referenceBar(boundary.Unix()-2*period, 100), referenceBar(boundary.Unix()-period, 100)}, nil
			})
			r.reload()
			r.tickAll(t.Context())
			r.orders.Wait()
			if len(br.getOrders()) > 0 {
				t.Fatalf("placed order without %s close: %v", missing, br.getOrders())
			}
			now = now.Add(3 * time.Second)
			r.tickAll(t.Context())
			r.orders.Wait()
			if !slices.Equal(br.getOrders(), []string{"BUY"}) {
				t.Fatalf("expected only higher-priority long, got %v", br.getOrders())
			}
		})
	}
}

func TestWorkflowIncompleteClosesStillProtectHolding(t *testing.T) {
	const sym = "BTCUSDT"
	br := &mockRunnerBroker{mode: "live"}
	r, eng, mgr, defs := setupTestRunner(t, br)
	d := settledWorkflow("flat")
	d.Position.ReverseOnOpposite = true
	d.Exits.StopLoss = &strategyx.PriceRule{Mode: "percent", Value: 2}
	d.EntryRules = append(d.EntryRules, strategyx.EntryRule{ID: "short", Side: strategyx.SideShort,
		Trigger: &strategyx.Trigger{Type: strategyx.TriggerBarClose, Timeframe: "5m"}, WhenExpr: "close < 100"})
	d.Workflow.Routes = append(d.Workflow.Routes, strategyx.WorkflowRoute{RuleID: "short", From: []string{"bought", "flat"}, To: "waiting"})
	if err := defs.Save(d); err != nil {
		t.Fatal(err)
	}
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, TickSize: .01, StepSize: .001}})
	eng.OnTick(model.Tick{TS: time.Now(), Symbol: sym, Price: 100})
	policy, err := strategyx.FreezePolicy(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	sig := model.Signal{StrategyID: d.ID, StrategyVersion: d.Version, Universe: "futures", RuleID: "long",
		Symbol: sym, Side: "LONG", Price: 100, ExitPolicy: policy}
	if _, err := mgr.OpenFromSignalWithSize(t.Context(), sig, 1000); err != nil {
		t.Fatal(err)
	}
	r.reload()
	boundary := time.Now().Truncate(5 * time.Minute).Add(5 * time.Minute)
	now := boundary
	r.now = func() time.Time { return now }
	eng.OnTick(model.Tick{TS: now, Symbol: sym, Price: 95})
	setMockReferences(r, func(_, tf string, _ int, _ int64) ([]model.Candle, error) {
		if tf == "5m" && now == boundary {
			return nil, errors.New("not published yet")
		}
		width := int64(strategyx.IntervalMinutes(tf)) * 60
		return []model.Candle{referenceBar(boundary.Unix()-2*width, 100), referenceBar(boundary.Unix()-width, 95)}, nil
	})
	for _, delay := range []time.Duration{0, 3 * time.Second} {
		now = boundary.Add(delay)
		r.tickAll(t.Context())
		r.orders.Wait()
		if !slices.Equal(br.getOrders(), []string{"BUY", "SELL"}) || len(mgr.Positions()) != 0 {
			t.Fatalf("at %v expected stop only, got %v", delay, br.getOrders())
		}
	}
}

func TestWorkflowPrimaryRequiresExchangeClose(t *testing.T) {
	for _, closePrice := range []float64{119, 120} {
		r, eng, _, defs := setupTestRunner(t, &mockRunnerBroker{mode: "off"})
		const symbol = "BTCUSDT"
		now := time.Now().Truncate(time.Minute)
		r.now = func() time.Time { return now }
		eng.SetUniverse([]model.SymbolMeta{{Symbol: symbol}})
		// 采样数据看似上涨 30%，但在官方收盘到达前不应永久激活。
		eng.OnTick(model.Tick{Symbol: symbol, TS: now.Add(-time.Minute), Price: 100})
		eng.OnTick(model.Tick{Symbol: symbol, TS: now.Add(-time.Second), Price: 130})
		eng.OnTick(model.Tick{Symbol: symbol, TS: now, Price: 130})
		d := marketDefinition("false")
		d.Sources = nil
		d.Activation = &strategyx.ActivationConfig{Permanent: true, WhenExpr: "close >= open * 1.2"}
		if err := defs.Save(d); err != nil {
			t.Fatal(err)
		}
		arrived := false
		setMockReferences(r, func(sym, tf string, n int, end int64) ([]model.Candle, error) {
			if !arrived {
				return nil, errors.New("unavailable")
			}
			if sym != symbol || tf != "1m" || n != 2 || end != (now.Unix()/60*60)*1000-1 {
				t.Errorf("unexpected request %s %s %d %d", sym, tf, n, end)
			}
			bar := referenceBar((end+1)/1000-60, 100)
			bar.Close, bar.High = closePrice, closePrice
			return []model.Candle{referenceBar(bar.TS-60, 100), bar, referenceBar(bar.TS+60, 150)}, nil
		})
		r.reload()
		r.tickAll(t.Context())
		s := r.sessions[d.ID+"|"+symbol]
		if s == nil || len(s.candles) != 0 || s.state.Memory.PermanentActive {
			t.Fatal("activated from incomplete price samples")
		}
		arrived = true
		now = now.Add(4 * time.Second)
		r.tickAll(t.Context())
		if len(s.candles) != 2 || s.candles[1].Close != closePrice || s.state.Memory.PermanentActive != (closePrice == 120) {
			t.Fatalf("wrong exchange close %+v %+v", s.candles, s.state.Memory)
		}
	}
}

func TestWorkflowMemoryRestartsWithoutReplayingSignal(t *testing.T) {
	db, err := store.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	lib, err := strategyx.NewSQLiteStore(db.SQL(), t.TempDir(), "sim")
	if err != nil {
		t.Fatal(err)
	}
	base, eng, mgr, _ := setupTestRunner(t, &mockRunnerBroker{mode: "live"})
	const sym = "BTCUSDT"
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, TickSize: 0.01, StepSize: 0.001}})
	d := &strategyx.Strategy{
		ID: "memory", Name: "循环", Enabled: true, Timeframe: "1m", Scope: strategyx.Scope{Type: "universe"},
		Activation: &strategyx.ActivationConfig{Permanent: true, FirstSide: strategyx.SideLong, WhenExpr: "close >= open * 1.2"},
		EntryRules: []strategyx.EntryRule{
			{ID: "long", Name: "多", Side: strategyx.SideLong, WhenExpr: "close > 0"},
			{ID: "short", Name: "空", Side: strategyx.SideShort, WhenExpr: "close < 0"},
		},
		Workflow: &strategyx.Workflow{Initial: "idle", States: []string{"idle", "ready", "long", "short"}, OnExit: "idle",
			Moves: []strategyx.WorkflowMove{{From: "idle", Action: "move", To: "ready", WhenExpr: "close > 0"}},
			Routes: []strategyx.WorkflowRoute{
				{RuleID: "long", From: []string{"ready", "short"}, To: "long"},
				{RuleID: "short", From: []string{"ready", "long"}, To: "short"},
			}},
		Position: strategyx.PositionConfig{Sizing: strategyx.Sizing{Mode: "fixedUsdt", Value: 100}, ReverseOnOpposite: true},
	}
	if err := lib.Create(d); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Minute)
	reject := &entryCounter{strategyManager: mgr}
	build := func(manager strategyManager) (*liveRunner, *liveSession) {
		t.Helper()
		r := newLiveRunner(eng, manager, base.st, nil, nil, base.cfgMgr, lib)
		r.now = func() time.Time { return now }
		r.reload()
		s := r.sessions[d.ID+"|"+sym]
		if s == nil {
			t.Fatal("session missing")
		}
		return r, s
	}
	bar := func(r *liveRunner, s *liveSession, opening float64) {
		t.Helper()
		eng.OnTick(model.Tick{Symbol: sym, Price: 120, TS: now})
		s.candles = []model.Candle{{TS: now.Unix() - 60, Open: opening, High: 120, Low: opening, Close: 120, Vol: 10}}
		r.evaluateSession(t.Context(), s, nil)
		r.orders.Wait()
		if err := r.memory.flush(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	check := func(r *liveRunner, state string, filled bool) {
		t.Helper()
		got := r.ActiveTargets()
		if len(got) != 1 || !got[0].PermanentActive || got[0].FirstFilled != filled || got[0].WorkflowState != state || got[0].RemainBars != 0 || !got[0].ExpiresAt.IsZero() {
			t.Fatalf("want permanent %q first=%t, got %+v", state, filled, got)
		}
	}
	r, s := build(reject)
	bar(r, s, 100)
	check(r, "ready", false)
	r, s = build(reject)
	check(r, "ready", false)
	bar(r, s, 100)
	if reject.sent != 0 {
		t.Fatal("replayed the same primary close after restart")
	}
	now = now.Add(time.Minute)
	bar(r, s, 120)
	if reject.sent != 1 {
		t.Fatalf("want one attempted order, got %d", reject.sent)
	}
	check(r, "ready", false)
	r, s = build(mgr)
	now = now.Add(time.Minute)
	bar(r, s, 120)
	check(r, "long", true)
	r, s = build(mgr)
	check(r, "long", true)
	if s.state.Position == nil || s.state.Position.RuleID != "long" {
		t.Fatal("lost real ledger position")
	}
	// Simulate a fill that closed the position while its market was in the background.
	flat, _, _, _ := setupTestRunner(t, &mockRunnerBroker{mode: "off"})
	r, _ = build(flat.mgr)
	check(r, "idle", true)
	if err := r.memory.flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	r, s = build(flat.mgr)
	check(r, "idle", true)
	if s.state.Position != nil {
		t.Fatal("snapshot resurrected a closed holding")
	}
	// An edited definition must neither replace a held position's policy nor
	// reuse its activation when the new strategy is allowed to run.
	r, s = build(mgr)
	before := s.state.Memory
	d.Name = "新版本"
	d.Workflow.Routes[0].To = "ready"
	if err := lib.Save(d); err != nil {
		t.Fatal(err)
	}
	r.reload()
	s = r.sessions[d.ID+"|"+sym]
	if !s.exitOnly || s.state.Memory != before || s.def.Version == d.Version {
		t.Fatal("new strategy replaced the frozen policy or unlocked entries")
	}
	r.mgr = flat.mgr
	r.reload()
	s = r.sessions[d.ID+"|"+sym]
	if s.exitOnly || s.def.Version != d.Version || s.state.Memory != (strategyx.WorkflowMemory{}) || s.state.Position != nil {
		t.Fatal("new strategy inherited the old position or workflow")
	}
}

type reversalTestDesk struct {
	strategyManager
	openings   int
	afterClose func()
}

func (d *reversalTestDesk) OpenFromSignalWithSize(ctx context.Context, s model.Signal, amount float64) (*model.Order, error) {
	d.openings++
	return d.strategyManager.OpenFromSignalWithSize(ctx, s, amount)
}

func (d *reversalTestDesk) ExitPosition(ctx context.Context, req execution.ExitRequest) (*model.Order, float64, error) {
	if d.afterClose != nil {
		o, pnl, err := d.strategyManager.ExitPosition(ctx, req)
		d.afterClose()
		return o, pnl, err
	}
	// Acknowledgement with positive quantity, but the ledger is not flat.
	return &model.Order{FilledQty: 0.01}, 0, nil
}

func TestWorkflowRunnerConfirmedReversalsMatchBacktest(t *testing.T) {
	raw, err := os.ReadFile("../../docs/examples/permanent-reversal.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"reverse", "residual", "market-switch"} {
		var d strategyx.Strategy
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatal(err)
		}
		d.Enabled = true
		br := &mockRunnerBroker{mode: "live"}
		r, eng, mgr, defs := setupTestRunner(t, br)
		desk := &reversalTestDesk{strategyManager: mgr}
		if scenario == "market-switch" {
			desk.afterClose = func() {
				if err := r.cfgMgr.SetUniverseRuntime("spot"); err != nil {
					t.Error(err)
				}
			}
		}
		if scenario != "reverse" {
			r.mgr = desk
		}
		if err := defs.Save(&d); err != nil {
			t.Fatal(err)
		}
		const sym = "BTCUSDT"
		eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, TickSize: .01, StepSize: .001}})
		r.reload()
		s := r.sessions[d.ID+"|"+sym]
		if s == nil {
			t.Fatal("missing workflow session")
		}
		price := 100.0
		base := time.Now().Truncate(5 * time.Minute)
		var bars []model.Candle
		var liveSides []string
		var boundaries []int64
		var previousID string
		// Start the runner at the activation close. It must request enough
		// official history to detect the crossover on its very first tick.
		setMockReferences(r, func(symbol, tf string, n int, end int64) ([]model.Candle, error) {
			if symbol != sym || tf != "5m" || end != (bars[len(bars)-1].TS+300)*1000-1 {
				t.Errorf("unexpected primary history request %s %s %d %d", symbol, tf, n, end)
			}
			return bars[max(0, len(bars)-n):], nil
		})
		for i := 0; i < 102; i++ {
			open := price
			switch i {
			case 30:
				price = 120
			case 86:
				price = 109
			case 93:
				price = 126
			}
			closed := base.Add(time.Duration(i+1) * 5 * time.Minute)
			r.now = func() time.Time { return closed }
			bars = append(bars, model.Candle{TS: closed.Unix() - 300, Open: open, High: max(open, price), Low: min(open, price), Close: price, Vol: 100})
			if i < 30 {
				continue
			}
			eng.OnTick(model.Tick{Symbol: sym, Price: price, TS: closed})
			r.tickAll(t.Context())
			r.orders.Wait()
			if s.state.Position != nil && previousID != s.entryID {
				liveSides = append(liveSides, s.state.Position.Side)
				boundaries = append(boundaries, closed.Unix())
				previousID = s.entryID
			}
		}
		if scenario == "market-switch" {
			if desk.openings != 1 || len(mgr.Positions()) != 0 || !slices.Equal(br.getOrders(), []string{"BUY", "SELL"}) {
				t.Fatalf("old market sent a reversal into the new market: %+v", br.getOrders())
			}
			continue
		}
		if scenario == "residual" {
			if desk.openings != 1 || !slices.Equal(liveSides, []string{"LONG"}) || s.state.Memory.Current != "等待死叉" {
				t.Fatalf("residual unlocked new exposure: openings %d, sides %v, state %+v", desk.openings, liveSides, s.state.Memory)
			}
			continue
		}
		cs, err := strategyx.Compile(&d)
		if err != nil {
			t.Fatal(err)
		}
		bt, err := strategyx.RunBacktestContext(t.Context(), cs, sym, bars, strategyx.BacktestOptions{Capital: 10000})
		if err != nil {
			t.Fatal(err)
		}
		if len(bt.Trades) != 3 || len(liveSides) != len(bt.Trades) || !slices.Equal(br.getOrders(), []string{"BUY", "SELL", "SELL", "BUY", "BUY"}) {
			t.Fatalf("backtest trades %d, runner sides %v, mock orders %v", len(bt.Trades), liveSides, br.getOrders())
		}
		for i, trade := range bt.Trades {
			if trade.Side != liveSides[i] || trade.EntryTime != boundaries[i] {
				t.Fatalf("entry %d: backtest %s at %d, runner %s at %d", i, trade.Side, trade.EntryTime, liveSides[i], boundaries[i])
			}
		}
	}
}

type suspendedMemoryStore struct {
	observed chan strategyx.MemoryCheckpoint
	release  chan struct{}
}

func (m *suspendedMemoryStore) LoadStrategyMemory() (map[strategyx.MemoryKey]strategyx.MemoryCheckpoint, error) {
	return make(map[strategyx.MemoryKey]strategyx.MemoryCheckpoint), nil
}

func (m *suspendedMemoryStore) SaveStrategyMemory(ctx context.Context, batch map[strategyx.MemoryKey]strategyx.MemoryCheckpoint) error {
	m.observed <- batch[strategyx.MemoryKey{}]
	select {
	case <-m.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestWorkflowCheckpointDoesNotBlockNewDecisions(t *testing.T) {
	db := &suspendedMemoryStore{make(chan strategyx.MemoryCheckpoint, 3), make(chan struct{})}
	j := &memoryJournal{store: db, wake: make(chan struct{}, 1)}
	if err := j.load(); err != nil {
		t.Fatal(err)
	}
	stop := j.start("test")
	defer stop()
	write := func(n int64) { j.update(strategyx.MemoryKey{}, strategyx.MemoryCheckpoint{LastBar: n}) }
	write(1)
	if got := (<-db.observed).LastBar; got != 1 {
		t.Fatal(got)
	}
	done := make(chan struct{})
	go func() {
		for n := int64(2); n <= 500; n++ {
			write(n)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		close(db.release)
		t.Fatal("SQLite blocked the decision loop")
	}
	close(db.release)
	select {
	case c := <-db.observed:
		if c.LastBar != 500 {
			t.Fatalf("stale flush overwrote newest snapshot: %+v", c)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("new checkpoint lost")
	}
}
