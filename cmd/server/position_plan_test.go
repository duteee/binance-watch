package main

import (
	"slices"
	"testing"
	"time"

	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

func TestRunnerAddThenIntrabarStop(t *testing.T) {
	for _, mode := range []string{"direct", "overflow", "deferred", "reset"} {
		t.Run(mode, func(t *testing.T) { testRunnerAddThenIntrabarStop(t, mode) })
	}
}

func testRunnerAddThenIntrabarStop(t *testing.T, mode string) {
	const sym = "BTCUSDT"
	br := &mockRunnerBroker{mode: "paper"}
	r, eng, mgr, lib := setupTestRunner(t, br)
	def := marketDefinition("close > 0")
	def.Sources = nil
	def.Position.AllowPyramid = true
	def.Position.ScaleIn = []strategyx.ScaleIn{{AtPct: 2, Fraction: .5}}
	def.Position.Sizing = strategyx.Sizing{Mode: "riskPct", Value: .03, RiskBufferPct: .5}
	def.Exits = strategyx.ExitRules{Intrabar: true, StopLoss: &strategyx.PriceRule{Mode: "percent", Value: 2}}
	if err := lib.Save(def); err != nil {
		t.Fatal(err)
	}
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, TickSize: .01, StepSize: .001}})
	now := time.Now()
	r.now = func() time.Time { return now }
	quote := func(price float64) {
		eng.OnTick(model.Tick{TS: now, Symbol: sym, Price: price})
		eng.OnBook(sym, price-.01, price+.01)
	}
	quote(100)
	r.reload()
	key := def.ID + "|" + sym
	s := r.sessions[key]
	if s == nil {
		t.Fatal("missing session")
	}
	closeBar := func(price float64) {
		s.candles = append(s.candles, model.Candle{TS: now.Unix() - 60, Open: price, High: price, Low: price, Close: price})
		r.evaluateSession(t.Context(), s, nil)
		r.orders.Wait()
	}
	closeBar(100)
	if len(mgr.Positions()) != 1 || s.state.Position == nil || s.state.Position.RiskLimitPct < 1.9999 {
		t.Fatalf("first fill %+v, orders %v", s.state.Position, br.getOrders())
	}
	id := s.entryID
	// Use a fresh real clock at the next close so the ledger's TTL and
	// strategy's clock share a deadline without sleeping through a bar.
	now = time.Now().Add(time.Second)
	quote(104)
	closeBar(104)
	if p := mgr.Positions()[0]; s.entryID != id || p.EntryClientID != id || !slices.Equal(p.ScaleInSteps, []int{1}) ||
		s.state.Position.ScaleInCount != 1 || s.state.Position.EntryPrice != p.EntryPrice || p.Qty <= p.InitialQty {
		t.Fatalf("add not linked %+v (%v)", s.state.Position, br.getOrders())
	}
	r.reload()
	s = r.sessions[key]
	if s.state.Position.ScaleInCount != 1 || s.state.Position.RiskLimitPct < 1.9999 {
		t.Fatal(s.state.Position)
	}
	now = now.Add(time.Second)
	quote(95)
	tick := strategyx.MarketEvent{Symbol: sym, Type: strategyx.TriggerTrade, TimeMS: now.UnixMilli(), Price: 95}
	switch mode {
	case "overflow":
		r.clocks.in = make(chan eventMessage, 1)
		p := r.clocks.plan.Load()
		for i, v := range []float64{102, 95, 103} {
			tick.TimeMS++
			tick.Price = v
			if r.enqueue(eventMessage{plan: p, input: tick}) != (i == 0) {
				t.Fatal("expected a full inbox")
			}
		}
		r.receive(t.Context(), <-r.clocks.in)
	case "deferred", "reset":
		s.inFlightEntry = true
		r.evaluateEvent(t.Context(), s, tick, nil)
		if mode == "reset" {
			r.resetInput(s, tick)
		} else {
			for i := range 2048 {
				tick.TimeMS++
				tick.Price = 103 + float64(i%2)
				r.evaluateEvent(t.Context(), s, tick, nil)
			}
		}
		if len(r.clocks.deferred[s]) > 3 {
			t.Fatal("unbounded retained prices")
		}
		s.inFlightEntry = false
		r.flushObservations(t.Context())
	default:
		r.evaluateEvent(t.Context(), s, tick, nil)
	}
	r.orders.Wait()
	if len(mgr.Positions()) != 0 || !slices.Equal(br.getOrders(), []string{"BUY", "BUY", "SELL"}) {
		t.Fatal(br.getOrders())
	}
}
