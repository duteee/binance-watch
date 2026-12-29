package strategyx

import (
	"encoding/json"
	"math"
	"strings"
	"sync"
	"testing"

	"binance-trader/internal/model"
)

func eventDefinition(trigger Trigger, expr string) *Strategy {
	return &Strategy{
		ID: "events", Name: "事件", Timeframe: "1m",
		EntryRules: []EntryRule{{ID: "open", Side: SideLong, Trigger: &trigger, WhenExpr: expr}},
	}
}

func eventEngine(t *testing.T, d *Strategy) *Engine {
	t.Helper()
	cs, err := Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	return NewEngine(cs)
}

func TestStageTimePredicatesObserveEveryMatchingTick(t *testing.T) {
	for _, stage := range []bool{false, true} {
		d := eventDefinition(Trigger{Type: TriggerTrade, Edge: "level"}, "price > 100")
		d.Variables = map[string]string{"stable": `sustained(price > 100, "30s")`}
		condition := &Condition{All: []Condition{{Expr: "stable"}, {Expr: `!occurred(price <= 100, "30s")`}}}
		if stage {
			d.EntryRules[0].Stages = []EntryStage{{WithinBars: 1, When: condition}}
		} else {
			d.EntryRules[0].Confirm, d.EntryRules[0].ConfirmWithinBars = condition, 1
		}
		e, st := eventEngine(t, d), NewState("A")
		ev := NewEvaluator([]model.Candle{marketBar(60, 100), marketBar(120, 100), marketBar(180, 100), marketBar(240, 100)}, nil)
		tick := func(ms int64, idx int, price float64) []Event {
			return e.StepEvent(st, ev, idx, true, MarketEvent{Type: TriggerTrade, TimeMS: ms, Price: price})
		}
		// During each arming bar the dip must reset the time predicate, even
		// though a second stage cannot advance until the next primary bar.
		for _, sample := range []struct {
			ms    int64
			idx   int
			price float64
		}{
			{120100, 0, 101}, {179000, 0, 90}, {180100, 1, 101},
			{240100, 2, 101}, {299000, 2, 90}, {300100, 3, 101},
		} {
			if out := tick(sample.ms, sample.idx, sample.price); len(out) != 0 {
				t.Fatalf("stage=%v: ignored a dip before %d: %+v", stage, sample.ms, out)
			}
		}
		if out := tick(330101, 3, 101); len(out) != 1 || out[0].Kind != "entry" {
			t.Fatalf("stage=%v: legitimate confirmation lost: %+v", stage, out)
		}
	}
}

func TestFirstPrimaryClosePreservesIntrabarConfirmation(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerTrade, Edge: "level"}, "price == 101")
	d.EntryRules[0].ConfirmExpr, d.EntryRules[0].ConfirmWithinBars = "price > 101", 1
	e, st := eventEngine(t, d), NewState("A")
	ev := NewEvaluator([]model.Candle{marketBar(startEpoch, 101)}, nil)
	e.StepEvent(st, ev, -1, true, MarketEvent{Type: TriggerTrade, TimeMS: startEpoch*1000 + 1, Price: 101})
	e.Step(st, ev, 0)
	if out := e.StepEvent(st, ev, 0, true, MarketEvent{Type: TriggerTrade, TimeMS: (startEpoch+60)*1000 + 1, Price: 102}); len(out) != 1 {
		t.Fatalf("first close falsely treated as gap: %v", ev.Warnings())
	}
}

func TestLiveTriggerMarketsIncludeExitClock(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerTrade}, "price > 100")
	d.Exits = ExitRules{Trigger: &Trigger{Type: TriggerMark}, OnSignalExpr: "price < 90"}
	for _, u := range []string{"spot", "margin", "options", "futures", "coinm"} {
		tr := d.Exits.Trigger
		tr.Type = TriggerMark
		if (d.ValidateLiveTriggers(u) != nil) != (u == "spot" || u == "margin") {
			t.Fatal("mark", u)
		}
		tr.Type = TriggerFunding
		if (d.ValidateLiveTriggers(u) == nil) != (u == "futures" || u == "coinm") {
			t.Fatal("funding", u)
		}
	}
}

func TestRollingEntryThenFiveMinuteExit(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerTrade}, `changePct("1h") >= 20`)
	d.Exits = ExitRules{Trigger: &Trigger{Type: TriggerBarClose, Timeframe: "5m"}, OnSignalExpr: "crossDown(maS(5),maS(20)) && barsHeld == 3"}
	e, st, ev := eventEngine(t, d), NewState("TEST"), NewEvaluator(nil, nil)
	tick := func(ms int64, price float64) []Event {
		return e.StepEvent(st, ev, -1, true, MarketEvent{Type: TriggerTrade, TimeMS: ms, Price: price})
	}
	if len(tick(2500000, 100)) != 0 || len(tick(6099999, 150)) != 0 || len(tick(6100000, 119)) != 0 {
		t.Fatal("warmup/threshold")
	}
	events := tick(6100001, 120)
	if len(events) != 1 || events[0].Kind != "entry" || events[0].TimeMS != 6100001 || events[0].Price != 120 || events[0].Side != SideLong {
		t.Fatalf("expected a tick entry, got %+v", events)
	}
	if len(tick(6100002, 125)) != 0 {
		t.Fatal("repeated a sustained signal")
	}
	st.ConfirmEntry(SideLong, "open", -1, 6100, 120)
	bars := make([]model.Candle, 22)
	for i := range bars {
		bars[i] = model.Candle{TS: int64(i * 300), Close: 130}
	}
	bars[20].Close, bars[21].Close = 129, 10000
	main := NewEvaluator([]model.Candle{{TS: 6120, Close: 130}, {TS: 6180, Close: 130}, {TS: 6240, Close: 129}}, nil)
	for i := range main.Candles {
		if len(e.Step(st, main, i)) != 0 {
			t.Fatal("explicit clock leaked into primary step")
		}
	}
	clock := MarketEvent{Type: TriggerBarClose, Timeframe: "5m", Candles: bars, TimeMS: 6300000}
	bars[20].FromTicks = true
	if len(e.StepEvent(st, main, 2, false, clock)) > 0 {
		t.Fatal("synthetic candle accepted")
	}
	bars[20].FromTicks = false
	events = e.StepEvent(st, main, 2, false, clock)
	if len(events) != 1 || events[0].Kind != "exit" || events[0].Reason != ReasonSignalExit || events[0].Price != 129 || events[0].Index != 2 {
		t.Fatalf("expected a 5m exit %+v (%v)", events, main.Warnings())
	}
	if len(e.StepEvent(st, main, 2, false, clock)) != 0 {
		t.Fatal("replayed close")
	}
}

func TestEventStreamsAndEdgeEvidence(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerTrade}, `price > 100 && !(eventValue < 0)`)
	e, st, ev := eventEngine(t, d), NewState("TEST"), NewEvaluator(nil, nil)
	step := func(ms, seq int64, p float64, v *float64, allow bool) int {
		return len(e.StepEvent(st, ev, -1, allow, MarketEvent{Type: TriggerTrade, TimeMS: ms, Sequence: seq, Price: p, Value: v}))
	}
	v := 0.
	if step(1000, 1, 120, &v, true) != 0 || step(1001, 1, 90, &v, true) != 0 || step(1001, 2, 105, nil, true) != 0 || step(1001, 3, 110, &v, true) != 0 {
		t.Fatal("unknown or cold start invented an edge")
	}
	step(1002, 1, 90, &v, true)
	if step(1002, 2, 120, &v, true) != 1 || step(1002, 2, 90, &v, true) != 0 || step(1002, 3, 120, &v, true) != 0 {
		t.Fatal("same-ms ordering/replay")
	}
	step(999, 1, 90, &v, true)
	if step(1003, 1, 120, &v, true) != 0 {
		t.Fatal("late tick rearmed trigger")
	}
	step(1004, 1, 90, &v, true)
	st.ResetEventStream(TriggerTrade)
	if step(1005, 1, 120, &v, true) != 0 {
		t.Fatal("reconnected across gap")
	}
	step(1006, 1, 90, &v, true)
	if step(1007, 1, 120, &v, false) != 0 || step(1008, 1, 120, &v, true) != 0 {
		t.Fatal("ineligible edge saved for later")
	}
}

func TestProfitFilterUsesCrossingCloseAndConfirmedFill(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerTrade}, "true")
	d.Exits = ExitRules{Trigger: &Trigger{Type: TriggerBarClose, Timeframe: "5m", ProfitOnly: true}, OnSignalExpr: "crossDown(maS(5),maS(20))"}
	e := eventEngine(t, d)
	const closeMS = int64(6300000)
	for _, tc := range []struct {
		entry  float64
		opened int64
		want   bool
	}{
		{120, closeMS - 1, true}, {121, closeMS - 1, false}, {122, closeMS - 1, false},
		{120, closeMS, false}, {120, closeMS + 1, false},
	} {
		st := NewState("A")
		st.ConfirmEntry(SideLong, "open", -1, tc.opened/1000, tc.entry)
		st.Position.EntryTimeMS = tc.opened
		bars := make([]model.Candle, 22)
		for i := range bars {
			bars[i] = marketBar(int64(i*300), 130)
		}
		bars[20] = marketBar(6000, 121)
		bars[21] = marketBar(6300, 125)
		clock := MarketEvent{Type: TriggerBarClose, Symbol: "A", Timeframe: "5m", TimeMS: closeMS, Candles: bars}
		ev := NewEvaluator(nil, nil)
		if events := e.StepEvent(st, ev, -1, false, clock); (len(events) == 1) != tc.want {
			t.Fatalf("entry=%g opened=%d events=%v", tc.entry, tc.opened, events)
		}
		clock.TimeMS += 300000
		if len(e.StepEvent(st, ev, -1, false, clock)) != 0 {
			t.Fatal("later profit caused a missed crossing to fire")
		}
	}
}

func TestEventFormulaWindowsAndTemporalSampling(t *testing.T) {
	e := eventEngine(t, eventDefinition(Trigger{Type: TriggerTrade, Edge: "level"}, `
		changePct("3s") == 20 && highest("2s") == 140 && lowest("2s") == 80 &&
		volumeRatio("1s", 2) == 3 && occurred(price < 90, "2s") &&
		sustained(price >= 100,"1s") && cooldown("5s")`))
	ev, st := NewEvaluator(nil, nil), NewState("TEST")
	for i, p := range []struct {
		ms         int64
		price, vol float64
	}{{1000, 100, 1}, {2000, 100, 2}, {2001, 80, 1}, {2001, 140, 0}, {3000, 110, 1}, {4000, 120, 6}} {
		evt := MarketEvent{Type: TriggerTrade, TimeMS: p.ms, Sequence: int64(i), Price: p.price, Volume: p.vol}
		out := e.StepEvent(st, ev, -1, true, evt)
		if (len(out) == 1) != (i == 5) {
			t.Fatalf("sample %d: %+v (%v)", i, out, ev.Warnings())
		}
	}
	d := eventDefinition(Trigger{Type: TriggerMark, Edge: "level"}, `price > 100 && ok && cooldown("2s")`)
	d.Variables = map[string]string{"ok": `sustained(price >= 100,"2s")`}
	e, st = eventEngine(t, d), NewState("TEST")
	for i, p := range []float64{101, 90, 100, 101, 101, 101, 101} {
		out := e.StepEvent(st, ev, -1, true, MarketEvent{Type: TriggerMark, TimeMS: int64((i + 1) * 1000), Price: p})
		if (len(out) == 1) != (i == 4 || i == 6) {
			t.Fatalf("sample %d: %+v", i, out)
		}
	}
}

func TestExternalEventIsolationAndSourceClock(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerExternal, Model: "alpha"}, `feature("score") > 0.7 && btc == 101 && price == 10`)
	d.Timeframe = "1h"
	d.Sources = map[string]MarketSource{"btc": {Symbol: "BTC", Timeframe: "1m", Expr: "close"}}
	e, st, ev := eventEngine(t, d), NewState("TEST"), NewEvaluator(nil, nil)
	ev.SetMarket("TEST", &MarketData{Series: map[SeriesKey][]model.Candle{{"BTC", "1m"}: {{TS: 60, Close: 101}, {TS: 120, Close: 102}}}})
	in := MarketEvent{Type: TriggerExternal, Symbol: "OTHER", Model: "alpha", ID: "signal1", TimeMS: 123100, Price: 10, Features: map[string]float64{"score": 1}}
	if len(e.StepEvent(st, ev, -1, true, in)) != 0 {
		t.Fatal("wrong symbol")
	}
	in.Symbol, in.Model = "TEST", "another"
	if len(e.StepEvent(st, ev, -1, true, in)) != 0 {
		t.Fatal("wrong model")
	}
	in.Model = "alpha"
	if len(e.StepEvent(st, ev, -1, true, in)) != 1 {
		t.Fatal(ev.Warnings())
	}
	in.TimeMS++
	if len(e.StepEvent(st, ev, -1, true, in)) != 0 {
		t.Fatal("replayed id")
	}
	if len(e.StepEvent(NewState("TEST"), ev, -1, true, in)) != 1 {
		t.Fatal("dedup leaked across sessions")
	}
}

func TestEventTimerAndMixedClocks(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerTimer, EverySec: 5}, "true")
	d.EntryRules = append(d.EntryRules, EntryRule{ID: "old", Side: SideShort, WhenExpr: "true"})
	e, st := eventEngine(t, d), NewState("TEST")
	ev := NewEvaluator([]model.Candle{{TS: 60, Close: 10}}, nil)
	if out := e.Step(st, ev, 0); len(out) != 1 || out[0].RuleID != "old" {
		t.Fatal(out)
	}
	for _, ms := range []int64{120000, 120001, 122000, 124999, 125000} {
		out := e.StepEvent(st, ev, 0, true, MarketEvent{Type: TriggerTimer, TimeMS: ms, Price: 11})
		if (len(out) == 1) != (ms == 120000 || ms == 125000) || len(out) > 0 && out[0].RuleID != "open" {
			t.Fatalf("%d %+v", ms, out)
		}
	}
	if st.LastEvalIdx != 0 {
		t.Fatal(st.LastEvalIdx)
	}
}

func TestEventPositionExitAndReset(t *testing.T) {
	for _, kind := range []string{TriggerFill, TriggerPosition, TriggerFunding} {
		d := eventDefinition(Trigger{Type: TriggerTrade}, "true")
		d.Exits = ExitRules{Trigger: &Trigger{Type: kind, ProfitOnly: true}, OnSignalExpr: `eventValue >= 0 && pnlPct > 0`}
		e, st, ev := eventEngine(t, d), NewState("TEST"), NewEvaluator(nil, nil)
		st.ConfirmEntry(SideLong, "open", -1, 10, 100)
		st.Position.EntryTimeMS = 10500
		for i, ms := range []int64{10400, 10500, 10501, 10502} {
			price := 110.
			value := 1.
			if i == 2 {
				price = 90
				value = 2
			} else if i == 3 && kind == TriggerFill {
				value = 3
			}
			out := e.StepEvent(st, ev, -1, false, MarketEvent{Type: kind, TimeMS: ms, Price: price, Value: &value})
			if (len(out) == 1) != (i == 3 || i == 1 && kind != TriggerFunding) {
				t.Fatalf("%s %d %+v", kind, ms, out)
			}
		}
	}
}

func TestEventChangeStreams(t *testing.T) {
	for _, kind := range []string{TriggerFunding, TriggerPosition} {
		e, st, ev := eventEngine(t, eventDefinition(Trigger{Type: kind}, "true")), NewState("TEST"), NewEvaluator(nil, nil)
		step := func(ms int64, v float64) bool {
			return len(e.StepEvent(st, ev, -1, true, MarketEvent{Type: kind, Price: 100, TimeMS: ms, Value: &v})) > 0
		}
		if step(1000, 1) != (kind == TriggerPosition) || step(1100, 1) || !step(1200, 0) || step(1150, 1) || step(1300, 0) {
			t.Fatalf("%s baseline/replay", kind)
		}
		st.ResetEventStream(kind)
		if step(1400, 1) != (kind == TriggerPosition) || !step(1500, 2) {
			t.Fatalf("%s reconnect", kind)
		}
	}
	d := eventDefinition(Trigger{Type: TriggerTrade}, "false")
	d.Exits = ExitRules{Trigger: &Trigger{Type: TriggerFunding}, OnSignalExpr: "eventValue > 0"}
	e, st, ev := eventEngine(t, d), NewState("TEST"), NewEvaluator(nil, nil)
	step := func(ms int64, v float64) []Event {
		return e.StepEvent(st, ev, -1, false, MarketEvent{Type: TriggerFunding, Price: 100, TimeMS: ms, Value: &v})
	}
	if len(step(1000, 0)) != 0 {
		t.Fatal("baseline triggered")
	}
	st.ConfirmEntry(SideLong, "open", -1, 2, 100)
	if out := step(3000, .01); len(out) != 1 || out[0].Kind != "exit" {
		t.Fatalf("exit-only baseline was not warmed %+v", out)
	}
}

func TestEventValidation(t *testing.T) {
	for _, d := range []*Strategy{
		eventDefinition(Trigger{Type: TriggerMark}, `volumeRatio("1m", 3) > 0`),
		eventDefinition(Trigger{Type: TriggerTrade}, `feature("score") > 0`),
		eventDefinition(Trigger{Type: TriggerTimer, EverySec: 1}, `eventValue > 0`),
		eventDefinition(Trigger{Type: TriggerBarClose}, `eventValue > 0`),
	} {
		if _, err := Compile(d); err == nil {
			t.Fatalf("accepted unavailable field in %+v", d.EntryRules[0])
		}
		d.Variables = map[string]string{"conditionA": d.EntryRules[0].WhenExpr, "conditionB": "conditionA"}
		d.EntryRules[0].WhenExpr = "conditionB"
		if _, err := Compile(d); err == nil {
			t.Fatalf("named variable bypassed clock validation %+v", d.Variables)
		}
	}
	for _, tr := range []Trigger{{Type: "unknown"}, {Type: TriggerTrade, Edge: "bad"}, {Type: TriggerExternal, Model: "../abc"}, {Type: TriggerTimer}, {Type: TriggerBarClose, Timeframe: "6y"}, {Type: TriggerFunding, ProfitOnly: true}} {
		if _, err := Compile(eventDefinition(tr, "true")); err == nil {
			t.Fatalf("accepted %+v", tr)
		}
	}
	for _, src := range []string{`price`, `volumeRatio("1h",100)>0`, `changePct("0s")>0`, `feature("")>0`, `sustained(price,"10s")`, `cooldown("0s")`, `occurred(true,123)`} {
		if _, err := Compile(eventDefinition(Trigger{Type: TriggerTrade}, src)); err == nil {
			t.Fatalf("accepted %s", src)
		}
	}
	d := eventDefinition(Trigger{Type: TriggerTimer, EverySec: 1}, `lowest("1h")>10`)
	if _, err := Compile(d); err == nil {
		t.Fatal("timer can't invent a trade history")
	}
	d.EntryRules[0].Trigger = nil
	d.EntryRules[0].WhenExpr = "!live"
	d.Variables = map[string]string{"live": "price > 10"}
	if _, err := Compile(d); err == nil {
		t.Fatal("unbound event variable")
	}
	var tr Trigger
	if err := json.Unmarshal([]byte(`{"type":"trade","edeg":"level"}`), &tr); err == nil {
		t.Fatal("unknown trigger field accepted")
	}
}

func TestVolumeRatioDecimalThresholdAndExpiredHistory(t *testing.T) {
	for _, first := range []float64{1, 0.5, 1e14} {
		var w eventWindow
		plan := windowPlan{ms: 2000, volume: true}
		for i, volume := range []float64{first, 0.1, 0.2, 0.3999999999, 0.7999999998} {
			w.push(MarketEvent{TimeMS: int64(i+1) * 1000, Price: 1, Volume: volume}, plan)
			if i < 2 {
				continue
			}
			ratio, err := w.read("volumeRatio", 1000, 1)
			if err != nil || i == 3 && ratio.(float64) >= 2 || i != 3 && ratio != 2.0 {
				t.Fatalf("base %v at %d: %v, %v", first, i, ratio, err)
			}
		}
	}
}

func TestDenseEventHistoryWarning(t *testing.T) {
	for _, tc := range []struct {
		expr string
		warn bool
	}{
		{`changePct("1h") > 0`, false},
		{`volumeRatio("5m", 20) >= 2`, true},
		{`highest("24h") > price`, true},
	} {
		cs, err := Compile(eventDefinition(Trigger{Type: TriggerTrade}, tc.expr))
		if err != nil || strings.Contains(strings.Join(cs.Warnings, " "), "毫秒样本") != tc.warn {
			t.Fatalf("compile %s: %+v %v", tc.expr, cs, err)
		}
	}
}

func TestVolumeRatioOverflowRestartsVolumeOnly(t *testing.T) {
	var w eventWindow
	plan := windowPlan{ms: 2000, volume: true}
	for i, v := range []float64{1, 1e18, .001, .01, .01} {
		w.push(MarketEvent{TimeMS: int64(i+1) * 1000, Price: 100, Volume: v}, plan)
		if i < 2 {
			continue
		}
		if change, err := w.read("changePct", 2000, 0); err != nil || change != 0.0 {
			t.Fatalf("price history disrupted: %v %v", change, err)
		}
		ratio, err := w.read("volumeRatio", 1000, 1)
		if i < 4 && err == nil || i == 4 && (err != nil || ratio != 1.0) {
			t.Fatalf("volume history at %d: %v %v", i, ratio, err)
		}
	}
	if got := ratioOfVolumes(1<<60, 1<<61, 10); got != 5 {
		t.Fatal(got)
	}
}

func TestEventHistoryLimitAndWrap(t *testing.T) {
	var w eventWindow
	for i := 1; i <= maxEventPoints+513; i++ {
		w.push(MarketEvent{TimeMS: int64(i), Price: float64(i), Volume: 1}, windowPlan{ms: maxEventPoints + 1000})
	}
	if _, err := w.read("changePct", 3600000, 0); err != nil || w.blocks[0].volumes != nil || w.blocks[0].ranges != nil {
		t.Fatal("dense price-only hour", err)
	}
	if got, err := w.read("changePct", maxEventPoints, 0); err != nil || got != eventChangePct(maxEventPoints+513, 513) {
		t.Fatalf("archived boundary: %v %v", got, err)
	}
	w = eventWindow{}
	for i := 1; i <= 11011; i++ {
		w.push(MarketEvent{TimeMS: int64(i), Price: float64(i), Volume: 1}, windowPlan{ms: 5000, volume: true, extremes: true})
	}
	for name, want := range map[string]float64{"highest": 11011, "lowest": 6012, "volumeRatio": 1} {
		width, n := int64(5000), 0
		if name == "volumeRatio" {
			width, n = 1000, 4
		}
		got, err := w.read(name, width, n)
		if err != nil || math.Abs(got.(float64)-want) > 1e-8 {
			t.Fatalf("%s: %v %v", name, got, err)
		}
	}
}

func TestEventConfirmAndElapsedCooldown(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerTrade, Edge: "level"}, "price > 100")
	d.EntryRules[0].CooldownMin = 1
	d.EntryRules[0].ConfirmWithinBars = 2
	d.EntryRules[0].ConfirmExpr = "price > 101"
	e, st := eventEngine(t, d), NewState("TEST")
	ev := NewEvaluator([]model.Candle{{TS: 60, Close: 100}, {TS: 120, Close: 100}, {TS: 180, Close: 100}}, nil)
	tick := func(i int, ms int64) int {
		return len(e.StepEvent(st, ev, i, true, MarketEvent{Type: TriggerTrade, TimeMS: ms, Price: 102}))
	}
	e.Step(st, ev, 0)
	if tick(0, 120100) != 0 || tick(0, 120200) != 0 || st.Armed == nil {
		t.Fatal("unexpected initial confirmation")
	}
	if len(e.Step(st, ev, 1)) != 0 || st.Armed == nil || tick(1, 180300) != 1 {
		t.Fatal("primary clock consumed event confirmation")
	}
	e.Step(st, ev, 2)
	if tick(2, 240299) != 0 || st.Armed != nil {
		t.Fatal("bar rollover ended cooldown early")
	}
	if tick(2, 240300) != 0 || st.Armed == nil {
		t.Fatal("cooldown expired without rearming")
	}
	st.ResetEventStream(TriggerTrade)
	if st.Armed != nil {
		t.Fatal("gate survived broken stream")
	}
}

func TestEventConcurrentSessionsAndReload(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerMark, Edge: "level"}, `sustained(price > 100,"1s")`)
	first, second := eventEngine(t, d), eventEngine(t, d)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, ev := NewState("TEST"), NewEvaluator(nil, nil)
			in := MarketEvent{Type: TriggerMark, TimeMS: 1000, Price: 100 + float64(i%2)}
			first.StepEvent(st, ev, -1, true, in)
			in.TimeMS += 1000
			if got := len(second.StepEvent(st, ev, -1, true, in)); got != i%2 {
				t.Errorf("session %d got %d events", i, got)
			}
			st.ResetEventState()
			if len(second.StepEvent(st, ev, -1, true, in)) != 0 {
				t.Error("definition change retained observations")
			}
		}()
	}
	wg.Wait()
}

func TestEventExactDecimalThreshold(t *testing.T) {
	e := eventEngine(t, eventDefinition(Trigger{Type: TriggerTrade}, `changePct("1h") >= 20`))
	for _, pair := range [][2]float64{{0.10, 0.12}, {0.00011, 0.000132}, {99.99, 119.988}} {
		base, price := pair[0], pair[1]
		st, ev := NewState("TEST"), NewEvaluator(nil, nil)
		for i, p := range []float64{base, price * .999, math.Nextafter(price, 0), price, price * 1.01} {
			ms := int64(i + 3600000)
			if i == 0 {
				ms = 1
			}
			out := e.StepEvent(st, ev, -1, true, MarketEvent{TimeMS: ms, Type: TriggerTrade, Price: p})
			if (len(out) == 1) != (i == 3) {
				t.Fatalf("base=%v price=%v pct=%.17g hit=%v", base, p, eventChangePct(p, base), out)
			}
		}
	}
}

func TestIntrabarEntryIgnoresEarlierExtremes(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerTrade}, "false")
	d.Exits.Trailing = &Trailing{ActivationPct: 10, RetracePct: 3}
	e := eventEngine(t, d)
	for _, side := range []string{SideLong, SideShort} {
		st := NewState("TEST")
		st.ConfirmEntry(side, "open", -1, 60, 100)
		st.Position.EntryTimeMS = 60001
		ev := NewEvaluator([]model.Candle{{TS: 60, High: 150, Low: 50, Close: 100}, {TS: 120, High: 120, Low: 80, Close: 100}}, nil)
		e.StepEvent(st, ev, -1, true, MarketEvent{TimeMS: 60002, Type: TriggerTrade, Price: 103})
		e.StepEvent(st, ev, -1, true, MarketEvent{TimeMS: 60003, Type: TriggerTrade, Price: 95})
		if got := e.Step(st, ev, 0); len(got) > 0 || st.Position.Peak != 103 || st.Position.Trough != 95 {
			t.Fatalf("entry candle: %+v %+v", got, st.Position)
		}
		if got := e.Step(st, ev, 1); len(got) != 1 || got[0].Reason != ReasonTrailing {
			t.Fatalf("next candle: %+v", got)
		}
	}
}

func TestNestedEventFormulasAndUnboundEvaluation(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerTrade, Edge: "level"}, `price > 115 && sustained(recent,"1s") && occurred(occurred(spike,"1s"),"1s")`)
	d.Variables = map[string]string{"spike": `changePct("1s")>=10`, "recent": `occurred(spike,"2s")`}
	e, st, ev := eventEngine(t, d), NewState("TEST"), NewEvaluator(flatCandles(2, 100), nil)
	ce := e.cs.Entry[0].Expr
	if hit, err := ce.eval(ev, 1); hit || err == nil {
		t.Fatal("unbound event formula")
	}
	for i, p := range []float64{100, 111, 120} {
		ev.ClearWarnings()
		out := e.StepEvent(st, ev, -1, true, MarketEvent{TimeMS: int64((i + 1) * 1000), Type: TriggerTrade, Price: p})
		if (len(out) == 1) != (i == 2) {
			t.Fatalf("%d: %+v %v", i, out, ev.Warnings())
		}
		if ce.holder.frame != nil {
			t.Fatal("retained evaluator after execution")
		}
	}
	if len(ev.Warnings()) != 0 {
		t.Fatal(ev.Warnings())
	}
	d.EntryRules[0].Trigger = nil
	if _, err := Compile(d); err == nil {
		t.Fatal("accepted nested events on a primary clock")
	}
	d.EntryRules[0].WhenExpr = "crossUp(spike,0)"
	if _, err := Compile(d); err == nil {
		t.Fatal("accepted mixed snapshot history")
	}
}

func TestEventCooldownRollback(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerTrade, Edge: "level"}, `cooldown("1m")`)
	d.Position.ReverseOnOpposite = true
	e, st, ev := eventEngine(t, d), NewState("TEST"), NewEvaluator(nil, nil)
	st.ConfirmEntry(SideShort, "short", -1, 1, 100)
	reverse := func(ms int64) []Event {
		return e.StepEvent(st, ev, -1, true, MarketEvent{TimeMS: ms, Price: 110, Type: TriggerTrade})
	}
	old := reverse(2000)
	if len(old) != 2 || len(reverse(3000)) != 0 {
		t.Fatal("cooldown")
	}
	next := reverse(62000)
	if len(next) != 2 {
		t.Fatal(next)
	}
	st.RollbackEventCooldown(old[1])
	if len(reverse(63000)) != 0 {
		t.Fatal("old rollback invalidated newer cooldown")
	}
	st.RollbackEventCooldown(next[1])
	if len(reverse(64000)) != 2 {
		t.Fatal("failed reverse left suppression")
	}
}
