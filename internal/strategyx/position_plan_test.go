package strategyx

import (
	"math"
	"testing"
	"time"

	"binance-trader/internal/model"
)

func TestIntrabarExitsWithoutCandleHistory(t *testing.T) {
	for _, tc := range []struct {
		side   string
		prices []float64
		want   string
	}{
		{SideLong, []float64{99.7001, 99.7}, ReasonStopLoss},
		{SideShort, []float64{100.2999, 100.3}, ReasonStopLoss},
		{SideShort, []float64{96, 95}, ReasonTakeProfit},
		{SideLong, []float64{103, 101.97}, ReasonTrailing},
		{SideShort, []float64{97, 97.97}, ReasonTrailing},
	} {
		def := semanticsStrategy()
		def.Timeframe = "1h"
		def.Exits = ExitRules{Intrabar: true, StopLoss: &PriceRule{Mode: "percent", Value: 0.3},
			TakeProfit: &PriceRule{Mode: "percent", Value: 5}, Trailing: &Trailing{ActivationPct: 2, RetracePct: 1}}
		engine := NewEngine(compileSemantics(t, def))
		if tr := def.ExitTriggers(); len(tr) != 1 || tr[0].Type != TriggerTrade {
			t.Fatal(tr)
		}
		s, ev := NewState("BTCUSDT"), NewEvaluator(nil, nil)
		s.ConfirmEntry(tc.side, "first", -1, 100, 100)
		tick := MarketEvent{Symbol: s.Symbol, Type: TriggerTrade, TimeMS: 100000, Price: 50}
		if got := engine.StepEvent(s, ev, -1, false, tick); len(got) > 0 {
			t.Fatal("pre-entry trade", got)
		}
		for i, price := range tc.prices {
			tick.TimeMS++
			tick.Price = price
			got := engine.StepEvent(s, ev, -1, false, tick)
			if i == 0 && len(got) != 0 || i == 1 && (len(got) != 1 || got[0].Reason != tc.want || got[0].TimeMS != tick.TimeMS || got[0].Price != price) {
				t.Fatalf("%s at %v: %+v", tc.side, price, got)
			}
			if len(engine.StepEvent(s, ev, -1, false, tick)) != 0 {
				t.Fatal("duplicate trade")
			}
		}
	}
}

func TestPositionPlanRiskAndRecovery(t *testing.T) {
	d := semanticsStrategy()
	d.Position.AllowPyramid = true
	d.Position.ScaleIn = []ScaleIn{{2, .5}, {4, .5}}
	p := &d.Position
	if first := SizingNotional(d, nil, 0, 1000, 100); first != 500 || p.AdditionNotional(1, first, 1000, 0, 750) != 250 ||
		p.AdditionNotional(1, first, 1000, 0, 755) != 245 {
		t.Fatal(first)
	}
	d.Exits.StopLoss = &PriceRule{Mode: "percent", Value: 2}
	p.Sizing = Sizing{Mode: "riskPct", Value: 1, RiskBufferPct: .5}
	first := SizingNotional(d, nil, 0, 1000, 100)
	limit := d.RiskLimitPct(1000, first)
	if first != 200 || limit != 2 || p.AdditionNotional(1, first, 850, limit, 300) != 40 || p.AdditionNotional(0, first, 1000, 0, 200) != 0 {
		t.Fatalf("first=%v risk=%v", first, limit)
	}
	d.Exits.Intrabar = true
	d.Exits.StopLoss.Mode = "atr"
	engine := NewEngine(compileSemantics(t, d))
	s := NewState("BTCUSDT")
	s.RestorePosition(model.Position{Side: SideLong, EntryTS: time.Unix(1, 0), EntryPrice: 100, EntryMetrics: map[string]float64{RiskLimitMetric: limit}, ScaleInSteps: []int{1}, Reduced: true}, -1)
	if s.Position.ScaleInCount != 1 || !s.Position.Reduced {
		t.Fatal(s.Position)
	}
	if got := engine.StepEvent(s, NewEvaluator(nil, nil), -1, false, MarketEvent{Type: TriggerTrade, TimeMS: 1001, Price: 98}); len(got) != 1 || got[0].Reason != ReasonStopLoss {
		t.Fatal(got)
	}
}

func TestPositionPlanOnlyAdvancesAfterFill(t *testing.T) {
	d := semanticsStrategy()
	d.Position.AllowPyramid = true
	d.Position.ScaleIn = []ScaleIn{{2, .5}, {4, .5}}
	engine := NewEngine(compileSemantics(t, d))
	s := NewState("BTCUSDT")
	s.ConfirmEntry(SideLong, "first", -1, 0, 100)
	bars := make([]model.Candle, 5)
	for i := range bars {
		bars[i] = model.Candle{TS: int64(i+1) * 60, High: 106, Low: 105, Close: 105}
	}
	ev := NewEvaluator(bars, nil)
	for i, want := range []int{-1, 0, 0, 1, -1} {
		if i == 3 {
			s.Position.ConfirmScaleIn(0)
		}
		if i == 4 {
			s.Position.SyncFills(model.Position{Reduced: true})
		}
		got := engine.StepWithEligibility(s, ev, i, i > 0)
		if want < 0 && len(got) != 0 || want >= 0 && (len(got) != 1 || got[0].Kind != "add" || got[0].ScaleInIdx != want) {
			t.Fatalf("bar %d: %+v", i, got)
		}
	}
	for _, bad := range []ScaleIn{{1, 1}, {2, .1}, {3, 0}, {4, 1.1}, {math.NaN(), 1}} {
		d.Position.ScaleIn[1] = bad
		if _, err := Compile(d); err == nil {
			t.Fatalf("invalid tier accepted %+v", bad)
		}
	}
}
