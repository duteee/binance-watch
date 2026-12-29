package strategyx

import (
	"slices"
	"testing"

	"binance-trader/internal/model"
)

func TestCloseClockHistory(t *testing.T) {
	const full = model.MinuteHistoryLimit
	close5 := Trigger{Type: TriggerBarClose, Timeframe: "5m"}
	key := SeriesKey{"A", "5m"}
	for _, tc := range []struct {
		expr string
		want int
	}{
		{"idx >= 5 && close > 0", full},
		{"len(closeS()) > 5", full},
		{"first(closeS()) > 0", full},
		{"obv() > 0", full},
		{"trend > close", 55},
		{"crossDown(trend, maS(10))", 61},
		{"emaOn(closeS(), 5) > 0", 55},
		{"emaOnS(trend, 12)[idx-1] > 0", 137},
		{"maS(5)[idx-3] > 0", 8},
	} {
		t.Run(tc.expr, func(t *testing.T) {
			def := eventDefinition(close5, tc.expr)
			def.Variables = map[string]string{"trend": "fast", "fast": "ema(5)"}
			cs := compileSemantics(t, def)
			if n, live := cs.MarketHistory(key), NewEngine(cs).LiveMarketHistory(key); n != tc.want || live != n {
				t.Fatalf("history = %d, live = %d, want %d", n, live, tc.want)
			}
		})
	}
	def := eventDefinition(close5, "")
	atom := &Atom{Indicator: "close", Op: "gt", RightBarsAgo: 1,
		Value: ValueRef{Indicator: &IndicatorRef{Indicator: "ema", Params: map[string]ParamValue{"period": {Num: 5}}}}}
	def.EntryRules[0].When = &Condition{Atom: atom}
	if n := compileSemantics(t, def).MarketHistory(key); n != 56 {
		t.Fatalf("right EMA history = %d", n)
	}
	atom.Indicator = "obv"
	if n := compileSemantics(t, def).MarketHistory(key); n != full {
		t.Fatalf("left OBV history = %d", n)
	}
}

func TestCloseClockEvaluatesBeyondSeed(t *testing.T) {
	// The last five closes are all 100. A fresh five-bar seed would lose
	// the preceding move and produce 100 for every subsequent close.
	for _, expr := range []string{"idx >= 5", "ema(5) > 100", "prior[0] > 100"} {
		def := eventDefinition(Trigger{Type: TriggerBarClose, Timeframe: "5m"}, expr)
		def.Variables = map[string]string{"prior": "close"}
		cs := compileSemantics(t, def)
		engine := NewEngine(cs)
		key := SeriesKey{"A", "5m"}
		n := engine.LiveMarketHistory(key)
		bars := make([]model.Candle, 6)
		for i := range bars {
			bars[i] = marketBar(int64(i)*300, 100)
		}
		bars[0] = marketBar(0, 150)
		input, ok := CloseInput("A", "5m", 1800, bars[max(0, len(bars)-n):])
		live := engine.StepEvent(NewState("A"), NewEvaluator(nil, nil), -1, true, input)
		if !ok || len(live) != 1 {
			t.Fatalf("%s did not fire with %d requested bars", expr, n)
		}
		main := []model.Candle{marketBar(1740, 100), marketBar(1800, 101)}
		main[1].Open = 101
		opts := BacktestOptions{Market: &MarketData{Series: map[SeriesKey][]model.Candle{key: bars}}}
		replay, err := RunBacktestContext(t.Context(), cs, "A", main, opts)
		if err != nil || len(replay.Trades) != 1 || replay.Trades[0].EntrySignalTimeMS != live[0].TimeMS || replay.Trades[0].EntryPrice != 101 {
			t.Fatalf("%s: live=%v, replay=%+v, err=%v", expr, live, replay, err)
		}
	}
}

func TestCloseClockContinuousHistory(t *testing.T) {
	// Missing 600 splits the history. The 1500 open is still in the
	// future at the 1500 close and must not affect either index or MA.
	bars := []model.Candle{
		marketBar(0, 110), marketBar(300, 115),
		marketBar(900, 120), marketBar(1200, 130), marketBar(1500, 50),
	}
	def := eventDefinition(Trigger{Type: TriggerBarClose, Timeframe: "5m"},
		"idx == 1 && first(closeS()) == 120 && len(closeS()) == 2 && ma(2) == 125")
	cs := compileSemantics(t, def)
	e, st, ev := NewEngine(cs), NewState("A"), NewEvaluator(nil, nil)
	for _, at := range []int64{1200, 1500} {
		in, ok := CloseInput("A", "5m", at, bars)
		out := e.StepEvent(st, ev, -1, true, in)
		if !ok || (len(out) == 1) != (at == 1500) {
			t.Fatalf("unexpected signal after gap at %d: %+v", at, out)
		}
	}
	main := make([]model.Candle, 7)
	for i := range main {
		main[i] = marketBar(1140+int64(i)*60, 100)
	}
	opts := BacktestOptions{Market: &MarketData{Series: map[SeriesKey][]model.Candle{{"A", "5m"}: bars}}}
	replay, err := RunBacktestContext(t.Context(), cs, "A", main, opts)
	if err != nil || len(replay.Trades) != 1 || replay.Trades[0].EntrySignalTimeMS != 1500000 {
		t.Fatalf("replay read outside the continuous visible window: %+v, err=%v", replay, err)
	}
}

func TestCloseClockUsesAuxiliaryHistoryLimit(t *testing.T) {
	def := eventDefinition(Trigger{Type: TriggerTrade}, "price > 0")
	def.Exits = ExitRules{Trigger: &Trigger{Type: TriggerBarClose}, OnSignalExpr: "ma(600) < close"}
	if warnings := compileSemantics(t, def).Warnings; len(warnings) != 0 {
		t.Fatalf("unexpected primary limit on independent close: %v", warnings)
	}
	def.Exits.OnSignalExpr = "ma(1501) < close"
	cs := compileSemantics(t, def)
	if len(cs.Warnings) != 1 || cs.MarketHistory(SeriesKey{"A", def.Timeframe}) != 1501 {
		t.Fatalf("lost long backtest window or live warning: %v", cs.Warnings)
	}
}

func TestExitMarketPlanFiltersEntryClocks(t *testing.T) {
	def := eventDefinition(Trigger{Type: TriggerBarClose, Timeframe: "1h"}, "ema(5) > close")
	def.EntryRules = append(def.EntryRules, EntryRule{ID: "reverse", Side: SideShort,
		Trigger: &Trigger{Type: TriggerBarClose, Timeframe: "5m"}, WhenExpr: "obv() < 0"})
	def.Exits = ExitRules{Trigger: &Trigger{Type: TriggerBarClose, Timeframe: "5m"}, OnSignalExpr: "crossDown(maS(5),maS(20))"}
	five, hour := SeriesKey{"A", "5m"}, SeriesKey{"A", "1h"}
	for _, reverse := range []bool{false, true} {
		def.Position.ReverseOnOpposite = reverse
		cs := compileSemantics(t, def)
		exit := cs.ExitMarketPlan()
		if len(cs.MarketRequests("A", nil)) != 2 || cs.MarketHistory(five) != model.MinuteHistoryLimit || cs.MarketHistory(hour) != 55 {
			t.Fatalf("unexpected complete plan: %v, 5m=%d, 1h=%d", cs.MarketRequests("A", nil), cs.MarketHistory(five), cs.MarketHistory(hour))
		}
		want, bars := []SeriesKey{five}, 21
		if reverse {
			want, bars = []SeriesKey{hour, five}, model.MinuteHistoryLimit
		}
		if keys := exit.MarketRequests("A", nil); !slices.Equal(keys, want) || exit.MarketHistory(five) != bars {
			t.Fatalf("reverse=%v, exit plan = %v, 5m=%d", reverse, keys, exit.MarketHistory(five))
		}
	}
	def.Position.ReverseOnOpposite = false
	def.Exits.Trigger = nil
	if got := compileSemantics(t, def).ExitMarketPlan().MarketRequests("A", nil); len(got) != 0 {
		t.Fatalf("primary close requested entry clocks %v", got)
	}
}
