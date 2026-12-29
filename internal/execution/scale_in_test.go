package execution

import (
	"math"
	"slices"
	"testing"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
)

func TestPendingScaleInRestoresAndSettlesOnce(t *testing.T) {
	db, journal, market := executionDB(t)
	c := config.Default()
	c.Market.Universe, c.Execution.OrderType = "spot", "MARKET"
	c.Risk.MaxOrderUSDT, c.Risk.CapitalUSDT = 200, 1000
	lib, err := strategyx.NewSQLiteStore(db.SQL(), t.TempDir(), "legacy")
	if err != nil {
		t.Fatal(err)
	}
	def := strategyx.DefaultStrategy(c)
	def.Enabled, def.Position.AllowPyramid = true, true
	def.Position.ScaleIn = []strategyx.ScaleIn{{AtPct: 5, Fraction: 1}}
	def.Position.Sizing = strategyx.Sizing{Mode: "fixedUsdt", Value: 200}
	if err = lib.Create(def); err != nil {
		t.Fatal(err)
	}
	s := model.Signal{Symbol: "BTCUSDT", Universe: "spot", StrategyID: def.ID, StrategyVersion: def.Version,
		SwitchRevision: def.SwitchRevision, Side: "LONG", Price: 100}
	s.ExitPolicy, _ = strategyx.FreezePolicy(def, nil)
	start := func() *Manager {
		return NewManager(func() config.Config { return c }, market, &fakeBroker{mode: "live"}, journal, nil, nil)
	}
	m := start()
	if _, err = m.OpenFromSignalWithSize(t.Context(), s, 100); err != nil {
		t.Fatal(err)
	}
	p := m.Positions()[0]
	s.Price, s.AddEntryID, s.AddEntryTS, s.AddStep = 110, p.EntryClientID, p.EntryTS, 1
	in, err := m.reserveEntry(RiskContext{Sig: s, Bid: 110, Ask: 110, RefPrice: 110, RequestedUSDT: 55}, 900, 100,
		[]model.ExchangePosition{{Symbol: s.Symbol, Side: "SPOT", Qty: 1}})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := journal.LoadState()
	if err != nil || len(snapshot.Pending) != 1 || len(snapshot.Positions) != 1 {
		t.Fatal("SQLite lost an in-flight addition", err)
	}
	file, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err = file.SaveState(*snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err = file.LoadState(); err != nil {
		t.Fatal("file ledger rejected an in-flight addition", err)
	}
	snapshot.Positions[0].EntryClientID = "replaced"
	if err = file.SaveState(*snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err = file.LoadState(); err == nil {
		t.Fatal("accepted a pending addition bound to another position")
	}
	m = start()
	report := model.Order{FilledQty: .25, FilledPx: 110, BaseFeeQty: .00025, Status: "EXPIRED"}
	if _, _, err = m.settle(t.Context(), m.pending[s.Symbol], report, nil, nil); err != nil {
		t.Fatal(err)
	}
	m = start()
	if _, _, err = m.settle(t.Context(), in, report, nil, nil); err == nil {
		t.Fatal("booked a second terminal fill")
	}
	p = m.Positions()[0]
	if p.Qty != 1.24 || p.EntryClientID != s.AddEntryID || !slices.Equal(p.ScaleInSteps, []int{1}) ||
		math.Abs(m.ledger.OpenFee(s.Symbol)-.1275) > 1e-9 || m.spotDust[s.Symbol].Qty != .00975 ||
		math.Abs(m.ledger.Cash()-872.4) > 1e-9 || len(m.pending) != 0 {
		t.Fatal("recovered addition did not conserve cash, fees and inventory", m.RiskSnapshot())
	}
}

func TestScaleInSharesRiskAndLedger(t *testing.T) {
	c := config.Default()
	c.Market.Universe, c.Execution.OrderType = "futures", "MARKET"
	c.Risk.MaxOpenPositions, c.Risk.CapitalUSDT, c.Risk.MaxOrderUSDT = 1, 1000, 200
	market := newFakeMarket()
	const symbol = "BTCUSDT"
	market.prices[symbol] = 100
	market.metas[symbol] = model.SymbolMeta{Symbol: symbol, TickSize: .01, StepSize: .01, MinNotional: 5}
	b := &fakeBroker{mode: "live"}
	m := NewManager(func() config.Config { return c }, market, b, nil, nil, nil)
	s := model.Signal{Symbol: symbol, Side: "LONG", Universe: "futures", StrategyID: "s", StrategyVersion: 2, SwitchRevision: 3,
		Price: 100, Metrics: map[string]float64{"stop": 4}, ExitPolicy: []byte(`{"id":"s","version":2,"enabled":true,"switchRevision":3,"position":{"allowPyramid":true,"sizing":{"mode":"fixedUsdt","value":200},"scaleIn":[{"atPct":5,"fraction":0.5},{"atPct":8,"fraction":0.5}]}}`)}
	open := func(s model.Signal, amount float64) error {
		_, err := m.OpenFromSignalWithSize(t.Context(), s, amount)
		return err
	}
	if err := open(s, 100); err != nil {
		t.Fatal(err)
	}
	p := m.Positions()[0]
	s.AddStep, s.AddEntryID, s.AddEntryTS, s.Price = 1, p.EntryClientID, p.EntryTS, 110
	s.ExitPolicy, s.Metrics = nil, nil
	market.prices[symbol] = 110
	if err := open(s, 50); err == nil {
		t.Fatal("added without confirming the original exchange position")
	}
	b.remotePos = []model.ExchangePosition{{Symbol: symbol, Side: "LONG", Qty: 1}}
	for _, mutate := range []func(*model.Signal){
		func(s *model.Signal) { s.Side = "SHORT" },
		func(s *model.Signal) { s.StrategyVersion++ },
		func(s *model.Signal) { s.SwitchRevision++ },
		func(s *model.Signal) { s.StrategyID = "another" },
		func(s *model.Signal) { s.AddEntryID = "old" },
		func(s *model.Signal) { s.AddEntryTS = s.AddEntryTS.Add(time.Second) },
		func(s *model.Signal) { s.AddStep = 2 },
		func(s *model.Signal) { s.Price = 102 },
	} {
		stale := s
		mutate(&stale)
		if err := open(stale, 50); err == nil {
			t.Fatalf("stale addition accepted: %+v", stale)
		}
	}
	c.Market.ExcludeSymbols = []string{" btcusdt "}
	if open(s, 50) == nil {
		t.Fatal("addition bypassed exclusion")
	}
	c.Market.ExcludeSymbols = nil
	c.Risk.MaxGrossPct = 15.5
	if open(s, 50) == nil {
		t.Fatal("addition bypassed gross cap")
	}
	c.Risk.MaxGrossPct = 100
	if open(s, 55) == nil || open(s, 3) == nil {
		t.Fatal("addition bypassed step budget or minimum notional")
	}
	if err := open(s, 50); err != nil {
		t.Fatal(err)
	}
	p2 := m.Positions()[0]
	if p2.EntryClientID != p.EntryClientID || !p2.EntryTS.Equal(p.EntryTS) || p2.InitialQty != 1 || p2.InitialNotional != 100 ||
		p2.InitialPrice != 100 || p2.EntryMetrics["stop"] != 4 || p2.Qty != 1.45 || !slices.Equal(p2.ScaleInSteps, []int{1}) ||
		math.Abs(p2.EntryPrice-149.5/1.45) > 1e-10 || math.Abs(m.ledger.OpenFee(symbol)-.1495) > 1e-10 {
		t.Fatalf("wrong position after adding: %+v", p2)
	}
	b.remotePos[0].Qty = p2.Qty
	if open(s, 50) == nil || len(b.orders) != 2 {
		t.Fatal("duplicate step sent")
	}
	_, partial, err := m.ClosePositionFraction(t.Context(), symbol, "manual reduction", .1)
	if err != nil {
		t.Fatal(err)
	}
	s.AddStep, s.Price, market.prices[symbol] = 2, 120, 120
	b.remotePos[0].Qty = m.Positions()[0].Qty
	if open(s, 50) == nil || !m.Positions()[0].Reduced {
		t.Fatal("added after reducing the position")
	}
	_, final, err := m.ClosePosition(t.Context(), symbol, "exit")
	if err != nil || math.Abs(m.ledger.Cash()-1000-partial-final) > 1e-9 || m.ledger.OpenFee(symbol) != 0 {
		t.Fatalf("cash and booked profit disagree: %v", err)
	}
	if open(s, 50) == nil || len(m.Positions()) > 0 {
		t.Fatal("late scale-in reopened the closed position")
	}
}

func TestScaleInCannotWidenOriginalRiskBudget(t *testing.T) {
	p := model.Position{EntryClientID: "entry", EntryTS: time.Now(), Universe: "futures", Symbol: "BTCUSDT", Side: "SHORT",
		StrategyID: "s", StrategyVersion: 1, Qty: 1, InitialQty: 1, EntryPrice: 100, InitialPrice: 100, InitialNotional: 100,
		EntryMetrics: map[string]float64{strategyx.RiskLimitMetric: 4},
		ExitPolicy:   []byte(`{"id":"s","version":1,"enabled":true,"position":{"allowPyramid":true,"sizing":{"mode":"riskPct","value":1,"riskBufferPct":1},"scaleIn":[{"atPct":5,"fraction":1}]}}`)}
	s := model.Signal{AddEntryID: p.EntryClientID, AddEntryTS: p.EntryTS, AddStep: 1, Universe: p.Universe, Symbol: p.Symbol,
		Side: p.Side, StrategyID: p.StrategyID, StrategyVersion: p.StrategyVersion, Price: 95,
		Metrics: map[string]float64{strategyx.RiskLimitMetric: 1}}
	// 750 * 1% / (4% + 1%) leaves 50 after the original 100.
	if CheckScaleIn(s, &p, 50, 750, 95, 100) != nil || CheckScaleIn(s, &p, 50.01, 750, 95, 100) == nil ||
		CheckScaleIn(s, &p, 50, 750, 95, 101) == nil {
		t.Fatal("new signal replaced the original stop distance or ignored the cost buffer")
	}
	for _, market := range []string{"margin", "options"} {
		s.Universe, p.Universe = market, market
		if CheckScaleIn(s, &p, 50, 750, 95, 100) == nil {
			t.Fatal("accepted unsupported short addition in", market)
		}
	}
}
