package strategyx

import (
	"slices"
	"testing"

	"binance-trader/internal/model"
)

func TestPoolEventWindowPreservesValidityAndKnownEmpty(t *testing.T) {
	h := testPool(t,
		PoolSnapshot{At: 0, Symbols: []string{"OLD"}},
		PoolSnapshot{At: 8, Until: 14, Symbols: []string{"A"}, Excluded: []string{"B"}},
		PoolSnapshot{At: 17, Symbols: []string{}},
		PoolSnapshot{At: 20, Symbols: []string{"B"}},
		PoolSnapshot{At: 21, Symbols: []string{"FUTURE"}},
	)
	w := h.EventWindow(10, 20)
	if !slices.Equal(w.all, []string{"A", "B"}) || len(w.rows) != 4 || w.rows[0].At != 10 || w.rows[3].Until != 21 {
		t.Fatal(w)
	}
	if w.HasKnown(14, 16) || !w.HasKnown(17, 19) || w.HasKnown(21, 22) || w.HasKnown(0, 9) {
		t.Fatalf("gap and known empty conflated: %+v", w.rows)
	}
	exported := testPool(t, w.Snapshots()...)
	for ts := int64(10); ts <= 20; ts++ {
		want, before := h.At(ts)
		got, after := exported.At(ts)
		if before != after || !slices.Equal(got.Symbols, want.Symbols) || !slices.Equal(got.Excluded, want.Excluded) {
			t.Fatalf("at %d: %+v vs %+v", ts, got, want)
		}
	}
}

func TestPendingEventOrderNeedsUninterruptedMembership(t *testing.T) {
	def := eventDefinition(Trigger{Type: TriggerTrade, Edge: "level"}, "price == 100")
	def.Position.Sizing = Sizing{Mode: "fixedUsdt", Value: 100}
	cs := compileSemantics(t, def)
	bars := []model.Candle{marketBar(startEpoch, 100), marketBar(startEpoch+60, 101)}
	a := []string{"A"}
	for _, tc := range []struct {
		name      string
		between   []string
		gap, want bool
	}{
		{name: "other members change", between: []string{"A", "B"}, want: true},
		{name: "leaves and returns", between: []string{"B"}},
		{name: "known empty"},
		{name: "expired", gap: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []PoolSnapshot{{At: startEpoch, Until: startEpoch + 5, Symbols: a}, {At: startEpoch + 10, Symbols: a}}
			if !tc.gap {
				rows = append(rows, PoolSnapshot{At: startEpoch + 5, Symbols: tc.between})
			}
			h := testPool(t, rows...)
			if got := h.containsThrough("A", startEpoch+1, startEpoch+10); got != tc.want {
				t.Fatal(got, h.rows)
			}
			for _, nextTrade := range []bool{true, false} {
				p := &EventReplay{Mode: "events", Events: []MarketEvent{
					{Type: TriggerTrade, Symbol: "A", TimeMS: (startEpoch + 1) * 1000, Price: 100},
				}}
				if nextTrade {
					p.Events = append(p.Events, MarketEvent{Type: TriggerTrade, Symbol: "A", TimeMS: (startEpoch + 10) * 1000, Price: 101})
				}
				r, err := RunBacktestContext(t.Context(), cs, "A", bars, BacktestOptions{Market: &MarketData{History: h}, EventReplay: p})
				if err != nil || (len(r.Trades) == 1) != tc.want {
					t.Fatalf("next trade %v: %v %+v", nextTrade, err, r)
				}
			}
		})
	}
}

func TestEventReentryRestartsEntryEvidenceEvenWithNoTicksInGap(t *testing.T) {
	bars := []model.Candle{marketBar(startEpoch, 100), marketBar(startEpoch+60, 160)}
	h := testPool(t,
		PoolSnapshot{At: startEpoch, Until: startEpoch + 5, Symbols: []string{"A"}},
		PoolSnapshot{At: startEpoch + 10, Symbols: []string{"A"}},
	)
	for _, observedGap := range []bool{true, false} {
		p := &EventReplay{Mode: "events"}
		for _, tick := range []struct {
			sec   int64
			price float64
		}{{1, 100}, {7, 100}, {10, 120}, {11, 119}, {12, 122}, {13, 133}, {14, 160}, {15, 160}} {
			if tick.sec == 7 && !observedGap {
				continue
			}
			p.Events = append(p.Events, MarketEvent{Type: TriggerTrade, Symbol: "A", TimeMS: (startEpoch + tick.sec) * 1000, Price: tick.price})
		}
		for _, tc := range []struct {
			expr string
			want int64
		}{
			{"price >= 120", 12},
			{"changePct(\"3s\") >= 20", 14},
		} {
			d := eventDefinition(Trigger{Type: TriggerTrade}, tc.expr)
			d.Position.Sizing = Sizing{Mode: "fixedUsdt", Value: 100}
			r, err := RunBacktestContext(t.Context(), compileSemantics(t, d), "A", bars, BacktestOptions{Market: &MarketData{History: h}, EventReplay: p})
			if err != nil || len(r.Trades) != 1 || r.Trades[0].EntrySignalTimeMS != (startEpoch+tc.want)*1000 {
				t.Fatalf("gap observed %v %s: %v %+v", observedGap, tc.expr, err, r)
			}
		}
	}
}

func TestEventReentryCancelsOldConfirmation(t *testing.T) {
	d := semanticsStrategy()
	d.EntryRules[0].ConfirmExpr = "idx == 1"
	d.EntryRules[0].ConfirmWithinBars = 3
	d.Exits = ExitRules{Trigger: &Trigger{Type: TriggerBarClose, Timeframe: "1m"}, OnSignalExpr: "false"}
	bars := portfolioBars(100, 100, 100, 100)
	h := testPool(t,
		PoolSnapshot{At: portfolioStart, Until: portfolioStart + 72, Symbols: []string{"A"}},
		PoolSnapshot{At: portfolioStart + 74, Symbols: []string{"A"}},
	)
	r, err := RunBacktestContext(t.Context(), compileSemantics(t, d), "A", bars, BacktestOptions{Market: &MarketData{History: h}})
	if err != nil || len(r.Trades) != 0 {
		t.Fatalf("confirmation survived a membership gap: %v %+v", err, r)
	}
}

func TestEventReentryPreservesSharedExitHistoryAndCooldown(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerTrade, Edge: "level"}, "price > 0 && cooldown(\"1m\")")
	d.Exits = ExitRules{Trigger: &Trigger{Type: TriggerTrade, Edge: "level"}, OnSignalExpr: "changePct(\"3s\") <= -5"}
	engine := eventEngine(t, d)
	st, ev := NewState("A"), NewEvaluator(nil, nil)
	tick := func(ms int64, price float64) []Event {
		return engine.StepEvent(st, ev, -1, true, MarketEvent{Type: TriggerTrade, TimeMS: ms, Price: price})
	}
	if got := tick(1000, 100); len(got) != 1 || got[0].Kind != "entry" {
		t.Fatal(got)
	}
	st.ConfirmEntry(SideLong, "open", -1, 1, 100)
	st.RestartEntryObservation()
	if got := tick(4000, 90); len(got) != 1 || got[0].Kind != "exit" {
		t.Fatal("exit lost shared history", got)
	}
	st.ConfirmExit()
	if got := tick(5000, 100); len(got) != 0 {
		t.Fatal("lost signal cooldown", got)
	}
	if got := tick(61000, 100); len(got) != 1 || got[0].Kind != "entry" {
		t.Fatal(got)
	}
}
