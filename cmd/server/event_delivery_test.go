package main

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/api"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

func TestBackgroundQuoteEnvironmentIsolation(t *testing.T) {
	g := &accountRunners{}
	runners := map[string]*liveRunner{}
	for _, mode := range []string{"demo", "paper", "live"} {
		r := &liveRunner{accountMode: mode, clocks: newEventInbox()}
		r.clocks.plan.Store(&eventPlan{background: map[backgroundKey]bool{{"futures", "BTCUSDT", "trade"}: true}})
		runners[mode] = r
		g.byID.Store(mode, r)
	}
	for _, demo := range []bool{true, false} {
		source := backgroundSource{"futures", demo}
		if want := source.subscriptions(g); (demo && len(want) != 1) || (!demo && len(want) != 2) {
			t.Fatal(want)
		}
		source.publish(g, market.StrategyQuote{Symbol: "BTCUSDT", Kind: "trade", Price: 99})
		for mode, r := range runners {
			select {
			case <-r.clocks.background:
				if (mode == "demo") != demo {
					t.Fatalf("wrong environment: %s demo=%v", mode, demo)
				}
			default:
				if (mode == "demo") == demo {
					t.Fatalf("missing observation: %s demo=%v", mode, demo)
				}
			}
		}
	}
}

func TestTimerRestartsAfterMissingQuotes(t *testing.T) {
	r, eng, _, lib := setupTestRunner(t, &mockRunnerBroker{mode: "live"})
	def := marketDefinition(`sustained(price > 100, "30s")`)
	def.Sources = nil
	def.EntryRules[0].Trigger = &strategyx.Trigger{Type: "timer", EverySec: 1}
	if err := lib.Save(def); err != nil {
		t.Fatal(err)
	}
	const sym = "BTCUSDT"
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, TickSize: .01, StepSize: .001}})
	r.reload()
	start := time.Now().Truncate(time.Second)
	for _, sec := range []int{0, 16, 40} {
		now := start.Add(time.Duration(sec) * time.Second)
		r.now = func() time.Time { return now }
		if sec != 16 {
			eng.OnTick(model.Tick{Symbol: sym, TS: now, Price: 101})
		}
		r.tickTimers(t.Context())
		r.orders.Wait()
	}
	if len(r.st.LoadRecentSignals(1)) != 0 {
		t.Fatal("stale timer crossed a quote gap")
	}
}

func TestDeferredPrimaryStopBeatsReversal(t *testing.T) {
	const sym = "BTCUSDT"
	br := &mockRunnerBroker{mode: "live"}
	r, eng, mgr, lib := setupTestRunner(t, br)
	d := marketDefinition("true")
	d.Sources = nil
	d.EntryRules[0].Side = strategyx.SideShort
	d.EntryRules[0].Trigger = &strategyx.Trigger{Type: strategyx.TriggerBarClose, Timeframe: "5m"}
	d.Position.ReverseOnOpposite = true
	d.Exits.StopLoss = &strategyx.PriceRule{Mode: "percent", Value: 2}
	if err := lib.Save(d); err != nil {
		t.Fatal(err)
	}
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, TickSize: .01, StepSize: .001}})
	eng.OnTick(model.Tick{TS: time.Now(), Symbol: sym, Price: 100})
	policy, err := strategyx.FreezePolicy(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	sig := model.Signal{StrategyID: d.ID, StrategyVersion: d.Version, Symbol: sym, Side: "LONG", Price: 100, ExitPolicy: policy}
	if _, err := mgr.OpenFromSignalWithSize(t.Context(), sig, 1000); err != nil {
		t.Fatal(err)
	}
	r.reload()
	s := r.sessions[d.ID+"|"+sym]
	boundary := time.Now().Truncate(5 * time.Minute).Add(5 * time.Minute)
	r.now = func() time.Time { return boundary }
	eng.OnTick(model.Tick{TS: boundary, Symbol: sym, Price: 95})
	s.candles = []model.Candle{referenceBar(boundary.Unix()-60, 95)}
	data := &strategyx.MarketData{Series: map[strategyx.SeriesKey][]model.Candle{
		{Symbol: sym, Timeframe: "5m"}: {referenceBar(boundary.Unix()-300, 95)},
	}, QuoteVolume24h: map[string]float64{}}
	s.inFlightExit = true
	r.evaluateCloses(t.Context(), s, boundary.Unix(), data)
	if len(r.clocks.deferred[s]) != 1 {
		t.Fatal("coincident close was lost")
	}
	s.inFlightExit = false // preceding exit was rejected, original entry remains
	r.flushObservations(t.Context())
	r.orders.Wait()
	if !slices.Equal(br.getOrders(), []string{"BUY", "SELL"}) || s.lastEvalTS != s.candles[0].TS || len(r.st.LoadRecentSignals(2)) != 0 {
		t.Fatalf("primary stop lost priority: %v", br.getOrders())
	}
}

func TestRunnerCoincidentCloseArbitration(t *testing.T) {
	for _, held := range []bool{false, true} {
		name := "entry"
		if held {
			name = "exit over reversal"
		}
		t.Run(name, func(t *testing.T) {
			const sym = "BTCUSDT"
			br := &mockRunnerBroker{mode: "live"}
			r, eng, mgr, lib := setupTestRunner(t, br)
			def := marketDefinition("true")
			def.Sources = nil
			def.EntryRules[0].Side = strategyx.SideShort
			def.EntryRules[0].ID = "implicit"
			trigger := &strategyx.Trigger{Type: strategyx.TriggerBarClose, Timeframe: "5m"}
			if held {
				def.Position.ReverseOnOpposite = true
				def.Exits = strategyx.ExitRules{Trigger: trigger, OnSignalExpr: "close == 100"}
			} else {
				def.EntryRules = append(def.EntryRules, strategyx.EntryRule{
					ID: "explicit", Side: strategyx.SideLong, Trigger: trigger, Priority: 5, WhenExpr: "close == 100",
				})
			}
			if err := lib.Save(def); err != nil {
				t.Fatal(err)
			}
			boundary := time.Now().Truncate(5 * time.Minute).Add(5 * time.Minute)
			r.now = func() time.Time { return boundary }
			eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, TickSize: .01, StepSize: .001}})
			for i := int64(10); i > 0; i-- {
				eng.SeedCandle(sym, referenceBar(boundary.Unix()-60*i, 100))
			}
			eng.OnTick(model.Tick{TS: boundary, Symbol: sym, Price: 100})
			if held {
				policy, err := strategyx.FreezePolicy(def, nil)
				if err != nil {
					t.Fatal(err)
				}
				sig := model.Signal{StrategyID: def.ID, StrategyVersion: def.Version, Symbol: sym, Side: "LONG", Price: 100, ExitPolicy: policy}
				if _, err := mgr.OpenFromSignalWithSize(t.Context(), sig, 1000); err != nil {
					t.Fatal(err)
				}
			}
			r.reload()
			for range 2 {
				r.tickAll(t.Context())
				r.orders.Wait()
			}
			signals := r.st.LoadRecentSignals(3)
			if held {
				if len(mgr.Positions()) != 0 || len(signals) != 0 || !slices.Equal(br.getOrders(), []string{"BUY", "SELL"}) {
					t.Fatalf("signal exit should not reverse: orders=%v signals=%v", br.getOrders(), signals)
				}
			} else if len(signals) != 1 || signals[0].RuleID != "explicit" || signals[0].Metrics["eventTimeMs"] != float64(boundary.UnixMilli()) || !slices.Equal(br.getOrders(), []string{"BUY"}) {
				t.Fatalf("wrong winning close or repeated order: orders=%v signals=%v", br.getOrders(), signals)
			}
		})
	}
}

func TestRunnerRetriesLateFiveMinuteCloseWithinSameMinute(t *testing.T) {
	t.Run("unavailable", func(t *testing.T) { testLateFiveMinuteClose(t, 1, 2*time.Second) })
	t.Run("next boundary", func(t *testing.T) { testLateFiveMinuteClose(t, 1, 5*time.Minute) })
	// A 200 response missing the final bar gets one immediate retry
	// inside backfill. Keep both responses stale until the next poll.
	t.Run("stale", func(t *testing.T) { testLateFiveMinuteClose(t, 2, 2*time.Second) })
}

func testLateFiveMinuteClose(t *testing.T, initialRequests int32, wait time.Duration) {
	br := &mockRunnerBroker{mode: "live"}
	r, eng, mgr, lib := setupTestRunner(t, br)
	const sym = "BTCUSDT"
	def := marketDefinition("false")
	def.Timeframe = "15m"
	def.Sources = nil
	def.Exits = strategyx.ExitRules{
		Trigger:      &strategyx.Trigger{Type: strategyx.TriggerBarClose, Timeframe: "5m"},
		OnSignalExpr: "close < 95",
	}
	if err := lib.Save(def); err != nil {
		t.Fatal(err)
	}
	policy, err := strategyx.FreezePolicy(def, nil)
	if err != nil {
		t.Fatal(err)
	}
	eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, TickSize: .01, StepSize: .001}})
	started := time.Now()
	eng.OnTick(model.Tick{TS: started, Symbol: sym, Price: 100})
	sig := model.Signal{StrategyID: def.ID, StrategyVersion: def.Version, Symbol: sym, Side: "LONG", Price: 100, ExitPolicy: policy}
	if _, err := mgr.OpenFromSignalWithSize(t.Context(), sig, 1000); err != nil {
		t.Fatal(err)
	}
	// This is a 5m boundary strictly between two primary 15m boundaries.
	boundary := started.UTC().Truncate(15 * time.Minute).Add(20 * time.Minute)
	now := boundary
	r.now = func() time.Time { return now }
	eng.OnTick(model.Tick{TS: boundary, Symbol: sym, Price: 110})
	var requests atomic.Int32
	fetch := mockReferences(func(symbol, tf string, limit int, endMS int64) ([]model.Candle, error) {
		if symbol != sym || tf != "5m" || limit < 1 || endMS != now.Truncate(5*time.Minute).UnixMilli()-1 {
			t.Errorf("unexpected request %s %s n=%d end=%d", symbol, tf, limit, endMS)
			return nil, errors.New("unexpected request")
		}
		if requests.Add(1) <= initialRequests {
			if initialRequests == 1 {
				return nil, errors.New("close not published yet")
			}
			return []model.Candle{referenceBar(boundary.Unix()-600, 90)}, nil
		}
		// A still-forming, nonmatching bar must not displace the late close.
		return []model.Candle{referenceBar(boundary.Unix()-300, 90), referenceBar(boundary.Unix(), 110)}, nil
	})
	r.marketSource = func() (strategyRoute, api.KlinesFetcher) { return strategyRoute{universe: "futures"}, fetch }
	r.reload()
	s := r.sessions[def.ID+"|"+sym]
	if s == nil || s.state.Position == nil {
		t.Fatal("missing frozen position")
	}
	poll := func(after time.Duration) {
		now = boundary.Add(after)
		r.tickSessions(t.Context(), []*liveSession{s})
		r.orders.Wait()
	}
	poll(0)
	poll(time.Second)
	if requests.Load() != initialRequests || s.closeThrough["5m"] != 0 || len(mgr.Positions()) != 1 || s.retryClockAt == 0 {
		t.Fatalf("consumed or retried too early: calls=%d through=%v retry=%d", requests.Load(), s.closeThrough, s.retryClockAt)
	}
	poll(wait)
	if requests.Load() != initialRequests+1 || s.closeThrough["5m"] != now.Truncate(5*time.Minute).Unix() || s.retryClockAt != 0 || len(mgr.Positions()) != 0 {
		t.Fatalf("late close not evaluated: calls=%d through=%v retry=%d orders=%v", requests.Load(), s.closeThrough, s.retryClockAt, br.getOrders())
	}
	poll(wait + time.Second)
	poll(wait + 55*time.Second)
	if requests.Load() != initialRequests+1 || !slices.Equal(br.getOrders(), []string{"BUY", "SELL"}) {
		t.Fatalf("duplicate request or exit: calls=%d orders=%v", requests.Load(), br.getOrders())
	}
}

// A confirmed order can be published while its caller is still waiting for
// the manager to return. Pause just this return, leaving the real mock ledger
// and the runner's asynchronous attachment path intact.
type delayedEntryReturn struct {
	strategyManager
	published chan model.Order
	release   chan struct{}
}

func (d *delayedEntryReturn) OpenFromSignalWithSize(ctx context.Context, sig model.Signal, size float64) (*model.Order, error) {
	order, err := d.strategyManager.OpenFromSignalWithSize(ctx, sig, size)
	if err == nil && order != nil {
		d.published <- *order
		select {
		case <-d.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return order, err
}

func TestRunnerDefersEarlyExecutionFactsUntilEntryAttached(t *testing.T) {
	for _, kind := range []string{strategyx.TriggerFill, strategyx.TriggerPosition} {
		t.Run(kind, func(t *testing.T) {
			br := &mockRunnerBroker{mode: "live"}
			r, eng, mgr, lib := setupTestRunner(t, br)
			const sym = "BTCUSDT"
			def := marketDefinition("price > 90")
			def.Sources = nil
			def.EntryRules[0].Trigger = &strategyx.Trigger{Type: strategyx.TriggerTrade, Edge: "level"}
			def.Exits = strategyx.ExitRules{Trigger: &strategyx.Trigger{Type: kind}, OnSignalExpr: "eventValue > 0"}
			if err := lib.Save(def); err != nil {
				t.Fatal(err)
			}
			eng.SetUniverse([]model.SymbolMeta{{Symbol: sym, TickSize: .01, StepSize: .001}})
			now := time.Now()
			eng.OnTick(model.Tick{TS: now, Symbol: sym, Price: 100})
			gate := &delayedEntryReturn{strategyManager: mgr, published: make(chan model.Order, 1), release: make(chan struct{})}
			r.mgr = gate
			release := sync.OnceFunc(func() { close(gate.release) })
			defer release()
			r.reload()
			s := r.sessions[def.ID+"|"+sym]
			if s == nil {
				t.Fatal("missing strategy session")
			}
			r.evaluateEvent(t.Context(), s, strategyx.MarketEvent{Type: strategyx.TriggerTrade, Symbol: sym, Price: 100, TimeMS: now.UnixMilli()}, nil)
			var order model.Order
			select {
			case order = <-gate.published:
			case <-time.After(3 * time.Second):
				t.Fatalf("no confirmed entry: %v", br.getOrders())
			}
			fill := model.SettledFill{Order: order, Price: order.FilledPx, PositionQty: order.FilledQty, PositionChanged: true}
			r.queueFill(fill)
			select {
			case msg := <-r.clocks.in:
				if msg.input.Type != kind || msg.input.Value == nil || *msg.input.Value != order.FilledQty {
					t.Fatalf("wrong %s observation: %+v", kind, msg.input)
				}
				r.receive(t.Context(), msg)
			default:
				t.Fatal("missing execution observation")
			}
			r.flushObservations(t.Context())
			if len(r.clocks.deferred[s]) != 1 || !s.inFlightEntry || s.state.Position != nil || len(mgr.Positions()) != 1 || !slices.Equal(br.getOrders(), []string{"BUY"}) {
				t.Fatalf("premature or lost observation: queue=%d orders=%v", len(r.clocks.deferred[s]), br.getOrders())
			}
			release()
			r.orders.Wait()
			if s.state.Position == nil || s.entryID != order.ClientID {
				t.Fatal("entry not attached")
			}
			select {
			case <-r.clocks.ready:
			default:
				t.Fatal("entry completion did not wake the runner")
			}
			r.flushObservations(t.Context())
			r.orders.Wait()
			r.flushObservations(t.Context())
			r.queueFill(fill)
			for len(r.clocks.in) > 0 {
				r.receive(t.Context(), <-r.clocks.in)
			}
			r.orders.Wait()
			if len(r.clocks.deferred[s]) != 0 || len(mgr.Positions()) != 0 || s.state.Position != nil || !slices.Equal(br.getOrders(), []string{"BUY", "SELL"}) {
				t.Fatalf("expected exactly one exit: queue=%d orders=%v warning=%v", len(r.clocks.deferred[s]), br.getOrders(), s.clockWarnings)
			}
		})
	}
}
