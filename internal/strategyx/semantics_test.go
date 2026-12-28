package strategyx

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"binance-trader/internal/model"
)

func semanticsStrategy() *Strategy {
	return &Strategy{
		ID: "semantics", Name: "测试", Timeframe: "1m",
		EntryRules: []EntryRule{{ID: "first", Side: SideLong, WhenExpr: "idx == 0"}},
		Position:   PositionConfig{Sizing: Sizing{Mode: "fixedUsdt", Value: 1000}},
	}
}

func compileSemantics(t *testing.T, def *Strategy) *CompiledStrategy {
	t.Helper()
	cs, err := Compile(def)
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

func TestMixedTreeMissingValues(t *testing.T) {
	unknown := Condition{Atom: &Atom{Indicator: "spreadPct", Op: "lt", Value: ValueRef{Const: constVal(1)}}}
	yes, no := Condition{Expr: "above"}, Condition{Expr: "!above"}
	not := func(c Condition) Condition { return Condition{Not: &c} }
	cases := []struct {
		name       string
		cond       Condition
		hit, valid bool
	}{
		{"missing", not(unknown), false, false},
		{"insufficient-history", not(Condition{Expr: "ma(20) > 0"}), false, false},
		{"or-unknown", not(Condition{Any: []Condition{unknown, no}}), false, false},
		{"and-unknown", not(Condition{All: []Condition{unknown, yes}}), false, false},
		{"any-decisive", Condition{Any: []Condition{unknown, yes}}, true, true},
		{"all-decisive", not(Condition{All: []Condition{unknown, no}}), true, true},
		{"mixed-leaves", Condition{All: []Condition{yes, not(no)}}, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			def := semanticsStrategy()
			def.Params = map[string]float64{"threshold": 98}
			def.Variables = map[string]string{"above": "close > $threshold"}
			def.EntryRules[0].WhenExpr, def.EntryRules[0].When = "", &tc.cond
			tree := compileSemantics(t, def).Entry[0].When
			for _, extra := range []map[string]float64{nil, {"spreadPct": math.NaN()}, {"spreadPct": math.Inf(1)}} {
				ev := NewEvaluator(flatCandles(3, 100), extra)
				hit, valid, details := ev.evalTree(tree, 1)
				if hit != tc.hit || valid != tc.valid || len(details) == 0 {
					t.Fatalf("hit=%v valid=%v details=%+v", hit, valid, details)
				}
				if _, err := json.Marshal(details); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestIndependentOffsetsAndCross(t *testing.T) {
	bars := flatCandles(5, 100)
	bars[0].Close, bars[1].Close, bars[2].Close, bars[3].Close, bars[4].Close = 100, 96, 97, 95, 101
	ev := NewEvaluator(bars, nil)
	compare := Atom{Indicator: "close", Op: "crossUp", RightBarsAgo: 1, Value: ValueRef{Indicator: &IndicatorRef{Indicator: "close"}}}
	atom, err := compileAtom(&compare, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{false, false, true, false, true} {
		got := ev.EvalAtom(atom, i)
		if got.Hit != want || got.Valid != (i >= 2) {
			t.Fatalf("bar %d: %+v", i, got)
		}
	}
	compare.BarsAgo = 1
	atom, err = compileAtom(&compare, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result := ev.EvalAtom(atom, 3); !result.Hit || result.Left != 97 || result.Right != 96 {
		t.Fatalf("combined shift: %+v", result)
	}
	compare.RightBarsAgo, compare.LeftBarsAgo, compare.Op = 0, 1, "gt"
	atom, err = compileAtom(&compare, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result := ev.EvalAtom(atom, 4); !result.Hit || result.Left != 97 || result.Right != 95 {
		t.Fatalf("left shift: %+v", result)
	}
	compare.LeftBarsAgo = 0
	atom, err = compileAtom(&compare, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result := ev.EvalAtom(atom, 4); result.Left != 95 || result.Right != 95 {
		t.Fatalf("legacy shift: %+v", result)
	}
}

func TestEligibilityAndHistoricalVolume(t *testing.T) {
	def := semanticsStrategy()
	def.Scope = Scope{Type: "symbol", Symbols: []string{"btcUSDT", "ethUSDT"}}
	def.Filters.ExcludeSymbols = []string{"ethusdt"}
	def.EntryRules[0].WhenExpr = "true"
	for _, symbol := range []string{"SOLUSDT", "ETHUSDT"} {
		res := RunBacktest(compileSemantics(t, def), symbol, flatCandles(8, 100), BacktestOptions{})
		if len(res.Trades) != 0 || len(res.Warnings) != 1 || res.FinalEquity != res.InitialCapital || len(res.EquityCurve) != 8 {
			t.Fatalf("unrestricted %s: %+v", symbol, res)
		}
	}
	def.Filters.MinQuoteVolume24h = constVal(240)
	def.Timeframe = "1h"
	bars := flatCandlesAt(29, 100, 60)
	for i := range bars {
		bars[i].QuoteVolume = 10
	}
	cs := compileSemantics(t, def)
	res := RunBacktest(cs, "BTCUSDT", bars, BacktestOptions{})
	if len(res.Trades) != 1 || res.Trades[0].EntryIndex != 24 || len(res.Warnings) != 1 {
		t.Fatalf("24h warmup: %+v %v", res.Trades, res.Warnings)
	}
	bars[10].QuoteVolume = 0
	res = RunBacktest(cs, "BTCUSDT", bars, BacktestOptions{})
	if len(res.Trades) != 0 || len(res.Warnings) == 0 {
		t.Fatal("missing amount accepted")
	}
	bars[10].QuoteVolume = 10
	bars[12].TS++
	res = RunBacktest(cs, "BTCUSDT", bars, BacktestOptions{})
	if len(res.Trades) != 0 {
		t.Fatal("volume aggregated over gap")
	}
}

func TestBacktestEntryClockAndGap(t *testing.T) {
	bars := flatCandles(5, 100)
	for _, exits := range []ExitRules{
		{TimeStop: &TimeStop{Bars: 1}},
		{OnSignal: &Condition{Expr: "held && isLong && entryPrice == close"}},
	} {
		def := semanticsStrategy()
		def.Exits = exits
		def.Variables = map[string]string{"held": "barsHeld == 1"}
		cs := compileSemantics(t, def)
		res := RunBacktest(cs, "BTCUSDT", bars, BacktestOptions{})
		if len(res.Trades) != 1 || res.OpenAtEnd {
			t.Fatalf("missing exit %+v", res.Trades)
		}
		tr := res.Trades[0]
		if tr.EntryIndex != 1 || tr.EntryTime != bars[1].TS || tr.ExitIndex != 2 || tr.BarsHeld != 1 {
			t.Fatalf("clock drift: %+v", tr)
		}
		st := NewState("BTCUSDT")
		st.ConfirmEntry(SideLong, "first", 0, bars[1].TS, 100)
		events := NewEngine(cs).StepWithEligibility(st, NewEvaluator(bars[:2], nil), 1, false)
		if len(events) != 1 || events[0].Kind != "exit" || events[0].Reason != tr.ExitReason {
			t.Fatalf("exit-only mismatch: %v", events)
		}
	}
	bars[0].TS -= 60
	// Only the first candle should signal. The candle after the gap is also
	// at index zero in its own freshly warmed window.
	bars[0].Close = 101
	def := semanticsStrategy()
	def.EntryRules[0].WhenExpr = "close > 100"
	res := RunBacktest(compileSemantics(t, def), "BTCUSDT", bars, BacktestOptions{})
	if len(res.Trades) != 0 || len(res.Warnings) == 0 {
		t.Fatal("filled through gap")
	}
}

func TestSingleBacktestDoesNotBridgeMissingCloses(t *testing.T) {
	bars := flatCandles(5, 120)
	bars[0].Close = 100
	def := semanticsStrategy()
	def.EntryRules[0].WhenExpr = "close > prevClose * 1.1"
	cs := compileSemantics(t, def)
	if got := RunBacktest(cs, "BTCUSDT", bars, BacktestOptions{}); len(got.Trades) != 1 {
		t.Fatal("missing contiguous signal", got)
	}
	bars[0].TS -= 60
	if got := RunBacktest(cs, "BTCUSDT", bars, BacktestOptions{}); len(got.Trades) != 0 {
		t.Fatal("prevClose crossed a gap", got.Trades)
	}
}

func TestRuleValidationAndPriorityIndex(t *testing.T) {
	def := semanticsStrategy()
	def.EntryRules = append(def.EntryRules, EntryRule{ID: "urgent", Side: SideShort, Priority: 5, WhenExpr: "true"})
	cs := compileSemantics(t, def)
	if cs.EntryByIdx["urgent"] != 0 || cs.EntryByIdx["first"] != 1 {
		t.Fatal(cs.EntryByIdx)
	}
	def.EntryRules[1].ID = "first"
	if _, err := Compile(def); err == nil {
		t.Fatal("duplicate id")
	}
	for _, scope := range []Scope{{Type: "symbol"}, {Type: "symbol", Symbols: []string{"  "}}, {Type: "invalid"}} {
		def = semanticsStrategy()
		def.Scope = scope
		if _, err := Compile(def); err == nil {
			t.Fatalf("bad scope %+v", scope)
		}
	}
	for _, condition := range []Condition{
		{Expr: "true", All: []Condition{{Expr: "true"}}},
		{Expr: "isLong"},
		{Atom: &Atom{Indicator: "close", Op: "gt", Value: ValueRef{Const: constVal(100)}, RightBarsAgo: 1}},
		{Atom: &Atom{Indicator: "spreadPct", Op: "crossUp", Value: ValueRef{Const: constVal(1)}}},
		{Atom: &Atom{Indicator: "close", Op: "gt", Value: ValueRef{Const: constVal(1)}, LeftBarsAgo: -1}},
	} {
		def = semanticsStrategy()
		def.EntryRules[0].Stages = []EntryStage{{WithinBars: 1, When: &Condition{Any: []Condition{condition}}}}
		if _, err := Compile(def); err == nil || !strings.Contains(err.Error(), "entryRules[0].stages[0].when: any[0]") {
			t.Fatalf("error path: %v", err)
		}
	}
}

func TestRestoreFillsAndFrozenExitFallback(t *testing.T) {
	def := semanticsStrategy()
	def.Params = map[string]float64{"unused-old-name": 3}
	def.Variables = map[string]string{"obsolete": "unknown(5)", "losing": "pnlPct < 0"}
	def.Exits = ExitRules{OnSignalExpr: "losing && scaledOut(1)", ScaleOut: []ScaleOut{{AtPct: 2, Fraction: .5}}}
	if _, err := Compile(def); err == nil {
		t.Fatal("legacy definition enabled")
	}
	cs, err := CompileFrozen(def)
	if err != nil || cs.FrozenWarning == "" || cs.ExitExpr == nil || len(cs.Entry) != 0 || len(def.EntryRules) != 1 {
		t.Fatalf("frozen signal: %+v %v", cs, err)
	}
	st := NewState("BTCUSDT")
	p := model.Position{Side: SideLong, EntryPrice: 90, HighestPrice: 111}
	st.RestorePosition(p, 0)
	st.Position.ScaleOutDone[0] = true
	p.EntryPrice = 105
	st.Position.SyncFills(p)
	ev := NewEvaluator(flatCandles(5, 100), nil)
	eng := NewEngine(cs)
	if got := eng.Step(st, ev, 1); len(got) != 0 {
		t.Fatal("unfilled step fired", got)
	}
	p.ScaleOutSteps = []int{1}
	st.Position.SyncFills(p)
	if st.Position.EntryIdx != 0 || st.Position.Peak != 111 || st.Position.Trough != 90 {
		t.Fatalf("lost fill history: %+v", st.Position)
	}
	if got := eng.Step(st, ev, 2); len(got) != 1 || got[0].Reason != ReasonSignalExit {
		t.Fatalf("frozen exit: %v", got)
	}
	def.Exits = ExitRules{StopLoss: &PriceRule{Mode: "percent", Value: 2}, OnSignalExpr: "ma(8)"}
	cs, err = CompileFrozen(def)
	if err != nil || cs.FrozenWarning == "" || cs.ExitExpr != nil {
		t.Fatalf("hard fallback: %v %+v", err, cs)
	}
	if got := NewEngine(cs).Step(st, ev, 3); len(got) != 1 || got[0].Reason != ReasonStopLoss {
		t.Fatalf("lost hard stop: %v", got)
	}
}

func TestBundledStrategyFilesCompile(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "..", "configs", "strategies", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	examples, err := filepath.Glob(filepath.Join("..", "..", "docs", "examples", "*.json"))
	if err != nil || len(examples) < 2 {
		t.Fatalf("missing bundled examples: %v", err)
	}
	paths = append(paths, examples...)
	for _, path := range paths {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var def Strategy
		if err := json.Unmarshal(body, &def); err != nil {
			t.Fatal(err)
		}
		if _, err := Compile(&def); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
}

func TestFormulaThreeValuedLogic(t *testing.T) {
	for _, tc := range []struct {
		src        string
		hit, valid bool
	}{
		{"spreadPct > 1 || close > 0", true, true},
		{"close > 0 || spreadPct > 1", true, true},
		{"!(spreadPct > 1 && close < 0)", true, true},
		{"!(spreadPct > 1 || close < 0)", false, false},
		{"!(close > 0 && spreadPct != 1)", false, false},
		{"(spreadPct < 0 || false) && false", false, true},
		{"!(spreadPct < 0 && true) || (ma(10) > 0 && false)", false, false},
	} {
		ce, err := compileExprStr(tc.src)
		if err != nil {
			t.Fatalf("%s: %v", tc.src, err)
		}
		hit, valid := NewEvaluator(flatCandles(2, 100), nil).evalExpr(ce, 0)
		if hit != tc.hit || valid != tc.valid {
			t.Errorf("%s got %v,%v", tc.src, hit, valid)
		}
	}
}

func TestLongHistoryWarningsAndCooldownRounding(t *testing.T) {
	def := semanticsStrategy()
	def.Timeframe = "5m"
	def.EntryRules[0].CooldownMin = 6
	def.EntryRules[0].WhenExpr = "close > avg"
	def.Variables = map[string]string{"avg": "emaOnS(maS(1490), 10)[idx-2]"}
	def.Exits.OnSignal = &Condition{Atom: &Atom{Indicator: "ma", Params: map[string]ParamValue{"period": {Num: 499}}, LeftBarsAgo: 1, Op: "gt", Value: ValueRef{Const: constVal(101)}}}
	cs := compileSemantics(t, def)
	if len(cs.Warnings) != 2 || !strings.Contains(cs.Warnings[0], "1501") || !strings.Contains(cs.Warnings[1], "500") {
		t.Fatalf("history: %v", cs.Warnings)
	}
	if got := NewEngine(cs).cooldownBars(def.EntryRules[0]); got != 2 {
		t.Fatalf("cooldown = %d", got)
	}
	def.EntryRules[0].WhenExpr = "close > 100"
	def.Exits.OnSignal = nil
	if notes := compileSemantics(t, def).Warnings; len(notes) != 0 {
		t.Fatalf("unused long history: %v", notes)
	}
}
