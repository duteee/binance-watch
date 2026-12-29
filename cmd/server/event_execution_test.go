package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/modelsignal"
	"binance-trader/internal/strategyx"
)

// The broker may fill at a different price than the triggering tick.
type differentFillBroker struct{ *mockRunnerBroker }

type reversalAccount struct {
	strategyManager
	requested float64
}

func (m *reversalAccount) Equity() float64 {
	if len(m.Positions()) != 0 {
		return 1000
	}
	return 900
}

func (m *reversalAccount) OpenFromSignalWithSize(_ context.Context, _ model.Signal, size float64) (*model.Order, error) {
	m.requested = size
	return nil, nil
}

func TestReversalSizesWithSettledEquity(t *testing.T) {
	const sym = "BTCUSDT"
	r, eng, mgr, lib := setupTestRunner(t, &mockRunnerBroker{mode: "live"})
	def := marketDefinition("price > 0")
	def.Sources = nil
	def.EntryRules[0].Side = strategyx.SideShort
	def.EntryRules[0].Trigger = &strategyx.Trigger{Type: strategyx.TriggerTrade, Edge: "level"}
	def.Position = strategyx.PositionConfig{ReverseOnOpposite: true, Sizing: strategyx.Sizing{Mode: "pctEquity", Value: 10}}
	if err := lib.Save(def); err != nil {
		t.Fatal(err)
	}
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, TickSize: .01, StepSize: .001}})
	eng.OnTick(model.Tick{TS: time.Now(), Symbol: sym, Price: 100})
	policy, err := strategyx.FreezePolicy(def, nil)
	if err != nil {
		t.Fatal(err)
	}
	sig := model.Signal{StrategyID: def.ID, StrategyVersion: def.Version, Symbol: sym, Side: "LONG", Price: 100, ExitPolicy: policy}
	if _, err := mgr.OpenFromSignalWithSize(t.Context(), sig, 1000); err != nil {
		t.Fatal(err)
	}
	account := &reversalAccount{strategyManager: mgr}
	r.mgr = account
	r.reload()
	at := time.Now().Add(time.Millisecond)
	r.now = func() time.Time { return at }
	r.evaluateEvent(t.Context(), r.sessions[def.ID+"|"+sym], strategyx.MarketEvent{Type: "trade", TimeMS: at.UnixMilli(), Symbol: sym, Price: 100}, nil)
	r.orders.Wait()
	if account.requested != 90 || len(mgr.Positions()) != 0 {
		t.Fatalf("expected 10%% of settled equity, requested %g", account.requested)
	}
}

func (b differentFillBroker) MarketOrder(ctx context.Context, sym, side string, qty, ref float64) (float64, float64, error) {
	if side == "BUY" {
		ref = 121
	}
	return b.mockRunnerBroker.MarketOrder(ctx, sym, side, qty, ref)
}

func TestDelayedEventEntryRechecksDeadline(t *testing.T) {
	const symbol = "BTCUSDT"
	def := marketDefinition("true")
	def.Sources = nil
	counter := &entryCounter{}
	at := time.Now()
	r := &liveRunner{mgr: counter, now: func() time.Time { return at.Add(5*time.Second + time.Millisecond) }}
	s := &liveSession{state: strategyx.NewState(symbol)}
	for _, ms := range []int64{at.UnixMilli(), at.UnixMilli() + 1, 0} {
		ev := strategyx.Event{Time: at.Unix(), TimeMS: ms, RuleID: "long", Side: strategyx.SideLong}
		sig := entrySignal(def, s, ev)
		r.executeEntry(t.Context(), s, def, ev, sig, 100, nil)
		if ms == at.UnixMilli() && counter.sent != 0 {
			t.Fatal("stale reversal opened a position after a slow exit")
		}
	}
	if counter.sent != 2 {
		t.Fatal("timely event or legacy bar rejected")
	}
}

func TestRiskSizingRequiresLatestPrimaryClose(t *testing.T) {
	const sym = "BTCUSDT"
	r, eng, _, lib := setupTestRunner(t, &mockRunnerBroker{mode: "live"})
	def := marketDefinition("price > 90")
	def.Sources = nil
	def.EntryRules[0].Trigger = &strategyx.Trigger{Type: strategyx.TriggerTrade, Edge: "level"}
	def.Position.Sizing = strategyx.Sizing{Mode: "riskPct", Value: 1}
	def.Exits.StopLoss = &strategyx.PriceRule{Mode: "atr", Value: 2}
	if err := lib.Save(def); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	r.now = func() time.Time { return now }
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, StepSize: .001, TickSize: .01}})
	eng.OnTick(model.Tick{TS: now, Symbol: sym, Price: 100})
	r.reload()
	s := r.sessions[def.ID+"|"+sym]
	for i := 20; i >= 1; i-- {
		c := referenceBar(now.Truncate(time.Minute).Unix()-60*int64(i), 100)
		c.High, c.Low = 101, 99
		if i == 1 {
			r.evaluateEvent(t.Context(), s, strategyx.MarketEvent{Type: "trade", TimeMS: now.UnixMilli(), Symbol: sym, Price: 100}, nil)
			r.orders.Wait()
			if len(r.st.LoadRecentSignals(1)) != 0 {
				t.Fatal("new exposure sized from stale ATR")
			}
			s.eventCache = nil
		}
		s.candles = append(s.candles, c)
	}
	r.evaluateEvent(t.Context(), s, strategyx.MarketEvent{Type: "trade", TimeMS: now.UnixMilli() + 1, Symbol: sym, Price: 100}, nil)
	r.orders.Wait()
	if len(r.st.LoadRecentSignals(1)) == 0 {
		t.Fatal("timely ATR was not used")
	}
}

func TestHeadlessIntrabarToFrozenFiveMinuteClose(t *testing.T) {
	for _, only := range []bool{false, true} {
		t.Run(fmt.Sprint(only), func(t *testing.T) {
			br := &mockRunnerBroker{mode: "live"}
			r, eng, mgr, lib := setupTestRunner(t, differentFillBroker{br})
			raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "examples", "rolling-ma.json"))
			if err != nil {
				t.Fatal(err)
			}
			def := new(strategyx.Strategy)
			if err := json.Unmarshal(raw, def); err != nil {
				t.Fatal(err)
			}
			def.Enabled = true
			def.Exits.Trigger.ProfitOnly = only
			if err := lib.Save(def); err != nil {
				t.Fatal(err)
			}
			const sym = "BTCUSDT"
			now := time.Now().UTC().Truncate(time.Millisecond)
			start := now.Add(-time.Hour - time.Second)
			r.now = func() time.Time { return now }
			eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, StepSize: .001, TickSize: .01}})
			g := &accountRunners{}
			g.byID.Store("legacy", r)
			route, _ := r.currentSource()
			r.reload()
			tick := func(at time.Time, px float64) {
				now = at
				eng.OnTick(model.Tick{TS: at, Symbol: sym, Price: px})
				g.publishQuote(route, market.StrategyQuote{Symbol: sym, Kind: "trade", TimeMS: at.UnixMilli(), Price: px, Volume: 1})
				select {
				case input := <-r.clocks.in:
					r.receive(t.Context(), input)
				default:
					t.Fatal("missing trade")
				}
				r.orders.Wait()
			}
			tick(start, 100)
			tick(start.Add(time.Hour), 119)
			r.reload()
			at := start.Add(time.Hour + time.Millisecond)
			tick(at, 120)
			tick(at.Add(time.Millisecond), 121)
			if !slices.Equal(br.getOrders(), []string{"BUY"}) || len(mgr.Positions()) != 1 {
				t.Fatalf("entry %v", br.getOrders())
			}
			p := mgr.Positions()[0]
			pos := r.sessions[def.ID+"|"+sym].state.Position
			if pos == nil || pos.EntryPrice != 121 || pos.EntryTimeMS != p.EntryTS.UnixMilli() || pos.EntryTimeMS <= at.UnixMilli() {
				t.Fatalf("runner used signal price or time as fill: %+v vs %+v", pos, p)
			}
			signals := r.st.LoadRecentSignals(2)
			if len(signals) != 1 || !signals[0].TS.Equal(at) || signals[0].Price != 120 {
				t.Fatalf("lost event time: %+v", signals)
			}
			if err := lib.Delete(def.ID); err != nil {
				t.Fatal(err)
			}
			r.reload()
			s := r.sessions[def.ID+"|"+sym]
			if !s.exitOnly || s.state.Position == nil {
				t.Fatal("missing frozen event exit")
			}
			boundary := time.Now().Truncate(5 * time.Minute).Add(5 * time.Minute)
			for i := 21; i > 0; i-- {
				price := 100.
				if i == 1 {
					price = 99
				}
				stamp := boundary.Add(-time.Duration(i) * 5 * time.Minute)
				for j := 0; j < 5; j++ {
					eng.SeedCandle(sym, model.Candle{TS: stamp.Add(time.Duration(j) * time.Minute).Unix(), Open: price, Close: price, High: price, Low: price, Vol: 1})
				}
			}
			now = boundary
			eng.OnTick(model.Tick{TS: now, Symbol: sym, Price: 99})
			r.tickAll(t.Context())
			r.tickAll(t.Context())
			r.orders.Wait()
			if only {
				if len(mgr.Positions()) != 1 || len(br.getOrders()) != 1 {
					t.Fatalf("profit gate ignored: %v", br.getOrders())
				}
			} else if len(mgr.Positions()) != 0 || !slices.Equal(br.getOrders(), []string{"BUY", "SELL"}) {
				t.Fatalf("missing exit: %v / %v, need=%d", br.getOrders(), s.clockWarnings, len(r.references.data.Series[strategyx.SeriesKey{Symbol: sym, Timeframe: "5m"}]))
			}
		})
	}
}

func TestModelSignalUsesBoundRunnerAndRechecksVersion(t *testing.T) {
	g := &accountRunners{}
	var brokers []*mockRunnerBroker
	var now = time.Now()
	sig := modelsignal.Signal{AccountID: "B", StrategyID: "linked", Universe: "futures", Symbol: "BTCUSDT", Model: "momentum", ID: "abc", TimeMS: now.UnixMilli(), Values: map[string]float64{"score": 0.9}}
	for _, id := range []string{"A", "B"} {
		br := &mockRunnerBroker{mode: "live"}
		brokers = append(brokers, br)
		r, eng, _, lib := setupTestRunner(t, br)
		r.accountID = id
		r.now = func() time.Time { return now }
		def := marketDefinition(`feature("score") >= 0.8`)
		def.Sources = nil
		def.EntryRules[0].Trigger = &strategyx.Trigger{Type: "external", Model: "momentum"}
		if err := lib.Save(def); err != nil {
			t.Fatal(err)
		}
		eng.SetUniverse([]model.SymbolMeta{{Symbol: sig.Symbol, StepSize: .01, TickSize: .01}})
		eng.OnTick(model.Tick{Symbol: sig.Symbol, TS: now, Price: 100})
		r.reload()
		sig.Version, sig.SwitchRevision = def.Version, def.SwitchRevision
		g.byID.Store(id, r)
	}
	v, _ := g.byID.Load("B")
	r := v.(*liveRunner)
	send := func(s modelsignal.Signal) error {
		ch := make(chan error, 1)
		go func() { ch <- g.modelSignal(s) }()
		select {
		case err := <-ch:
			return err
		case m := <-r.clocks.in:
			r.receive(context.Background(), m)
		}
		r.orders.Wait()
		return <-ch
	}
	for _, change := range []func(*modelsignal.Signal){
		func(s *modelsignal.Signal) { s.SwitchRevision++ },
		func(s *modelsignal.Signal) { s.Version++ },
		func(s *modelsignal.Signal) { s.ExitEntryID = "not-owned" },
		func(s *modelsignal.Signal) { s.Universe = "spot" },
		func(s *modelsignal.Signal) { s.Model = "other" },
		func(s *modelsignal.Signal) { s.TimeMS -= 50000 },
	} {
		bad := sig
		change(&bad)
		if err := send(bad); err == nil {
			t.Fatal("accepted invalid scope")
		}
	}
	if err := send(sig); err != nil {
		t.Fatal(err)
	}
	if len(brokers[0].getOrders()) != 0 || !slices.Equal(brokers[1].getOrders(), []string{"BUY"}) {
		t.Fatalf("cross-account order %v %v", brokers[0].getOrders(), brokers[1].getOrders())
	}
	r.stopping.Store(true)
	if err := send(sig); err == nil {
		t.Fatal("model submission accepted while stopping")
	}
}

func TestIntrabarContinuityAfterResetOrBacklog(t *testing.T) {
	for _, why := range []string{"watchdog", "backlog", "stale"} {
		t.Run(why, func(t *testing.T) {
			br := &mockRunnerBroker{mode: "live"}
			r, eng, _, lib := setupTestRunner(t, br)
			d := marketDefinition(`changePct("1h") >= 20`)
			d.Sources = nil
			d.EntryRules[0].Trigger = &strategyx.Trigger{Type: strategyx.TriggerTrade}
			if err := lib.Save(d); err != nil {
				t.Fatal(err)
			}
			const sym = "BTCUSDT"
			eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, TickSize: .01, StepSize: .001}})
			r.reload()
			r.clocks.in = make(chan eventMessage, 1)
			g := &accountRunners{}
			g.byID.Store("legacy", r)
			now := time.Now().Add(-time.Hour)
			r.now = func() time.Time { return now }
			route, _ := r.currentSource()
			push := func(at time.Time, price float64) {
				g.publishQuote(route, market.StrategyQuote{Symbol: sym, Kind: "trade", TimeMS: at.UnixMilli(), Price: price, Volume: 1})
			}
			read := func() {
				select {
				case m := <-r.clocks.in:
					r.receive(t.Context(), m)
				default:
					t.Fatal("missing quotation")
				}
				r.orders.Wait()
			}
			push(now, 100)
			read()
			now = now.Add(time.Hour)
			eng.OnTick(model.Tick{Symbol: sym, Price: 120, TS: now})
			push(now, 119)
			read()
			switch why {
			case "watchdog":
				g.resetQuotes(route)
			case "backlog":
				push(now.Add(time.Millisecond), 120)
				push(now.Add(2*time.Millisecond), 121)
			case "stale":
				push(now.Add(-10*time.Second), 120)
			}
			read()
			now = now.Add(3 * time.Millisecond)
			push(now, 120)
			read()
			if len(br.getOrders()) != 0 || len(r.st.LoadRecentSignals(10)) != 0 {
				t.Fatal("stale evidence generated an entry", br.getOrders())
			}
		})
	}
}

func TestFirstTradeAfterDelayedFillCanExitWithoutPeriodicReload(t *testing.T) {
	br := &mockRunnerBroker{mode: "live"}
	r, eng, mgr, lib := setupTestRunner(t, br)
	const sym = "BTCUSDT"
	d := marketDefinition("false")
	d.Sources = nil
	d.Exits = strategyx.ExitRules{Trigger: &strategyx.Trigger{Type: strategyx.TriggerTrade, Edge: "level"}, OnSignalExpr: "price < 90"}
	if err := lib.Save(d); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	r.now = func() time.Time { return now }
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, StepSize: .001, TickSize: .01}})
	eng.OnTick(model.Tick{Symbol: sym, Price: 100, TS: now})
	r.reload()
	s := r.sessions[d.ID+"|"+sym]
	policy, err := strategyx.FreezePolicy(s.def, nil)
	if err != nil {
		t.Fatal(err)
	}
	o, err := mgr.OpenFromSignalWithSize(t.Context(), model.Signal{StrategyID: d.ID, StrategyVersion: s.def.Version, Symbol: sym, Universe: s.universe, Side: "LONG", Price: 100, ExitPolicy: policy}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	r.queueFill(model.SettledFill{Order: *o, Price: o.FilledPx, PositionQty: o.FilledQty, PositionChanged: true})
	if s.state.Position != nil || len(r.clocks.in) != 0 {
		t.Fatal("order publisher evaluated the strategy")
	}
	now = o.UpdateTS.Add(time.Millisecond)
	eng.OnTick(model.Tick{Symbol: sym, Price: 89, TS: now})
	r.receive(t.Context(), eventMessage{plan: r.clocks.plan.Load(), input: strategyx.MarketEvent{Type: "trade", TimeMS: now.UnixMilli(), Symbol: sym, Price: 89}})
	r.orders.Wait()
	if !slices.Equal(br.getOrders(), []string{"BUY", "SELL"}) || len(mgr.Positions()) != 0 {
		t.Fatal("exit missed between a late fill and the next reload", br.getOrders())
	}
}
