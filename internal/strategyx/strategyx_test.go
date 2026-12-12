package strategyx

import (
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

func flatCandles(n int, px float64) []model.Candle {
	out := make([]model.Candle, n)
	for i := range out {
		out[i] = model.Candle{TS: int64(1700000000 + i*60), Open: px, High: px, Low: px, Close: px, Vol: 10}
	}
	return out
}

func constVal(v float64) *float64 { return &v }

func surgeStrategy() *Strategy {
	return &Strategy{
		ID: "test-surge", Name: "测试急涨", Version: 1, Enabled: true, Timeframe: "1m",
		Scope: Scope{Type: "universe"},
		EntryRules: []EntryRule{{
			ID: "surge", Name: "急涨", Side: SideLong, Priority: 10,
			When: &Condition{Atom: &Atom{
				Indicator: "changePct",
				Params:    map[string]ParamValue{"window": {Num: 1}},
				Op:        "ge", Value: ValueRef{Const: constVal(2)},
			}},
		}},
		Exits: ExitRules{
			TakeProfit: &PriceRule{Mode: "percent", Value: 5},
			StopLoss:   &PriceRule{Mode: "percent", Value: 3},
		},
		Position: PositionConfig{Sizing: Sizing{Mode: "fixedUsdt", Value: 10000}},
	}
}

func TestBacktestNoLookaheadAndTakeProfit(t *testing.T) {
	candles := flatCandles(40, 100)
	// 第 30 根收盘跳 +4%（信号根）；次根开盘成交价应为 104（防未来函数）。
	candles[30].Close, candles[30].High = 104, 104
	for i := 31; i < len(candles); i++ {
		candles[i].Open, candles[i].Close, candles[i].High, candles[i].Low = 104, 104, 104, 104
	}
	// 第 32 根收盘 110 ≥ 104*1.05=109.2 → 止盈信号，次根开盘 110 离场。
	candles[32].Close, candles[32].High = 110, 110
	for i := 33; i < len(candles); i++ {
		candles[i].Open, candles[i].Close, candles[i].High, candles[i].Low = 110, 110, 110, 110
	}
	cs, err := Compile(surgeStrategy())
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	res := RunBacktest(cs, "TESTUSDT", candles, BacktestOptions{Capital: 100000, FeeRate: 0, SlippageBps: 0})
	if len(res.Trades) != 1 {
		t.Fatalf("want 1 trade, got %d (%+v)", len(res.Trades), res.Trades)
	}
	tr := res.Trades[0]
	if tr.EntryIndex != 31 || tr.EntryPrice != 104 {
		t.Fatalf("no-lookahead fill wrong: idx=%d price=%v want 31/104", tr.EntryIndex, tr.EntryPrice)
	}
	if tr.ExitReason != ReasonTakeProfit || tr.ExitPrice != 110 {
		t.Fatalf("want takeProfit@110, got %s@%v", tr.ExitReason, tr.ExitPrice)
	}
	if tr.PnL <= 0 || res.Metrics.WinRatePct != 100 {
		t.Fatalf("pnl/winrate wrong: pnl=%v win=%v", tr.PnL, res.Metrics.WinRatePct)
	}
	var entryMarkers, exitMarkers int
	for _, m := range res.Markers {
		switch m.Kind {
		case "entryLong":
			entryMarkers++
		case "exitLong":
			exitMarkers++
		}
	}
	if entryMarkers != 1 || exitMarkers != 1 {
		t.Fatalf("markers entry/exit = %d/%d", entryMarkers, exitMarkers)
	}
}

func TestCrossUpAtom(t *testing.T) {
	def := surgeStrategy()
	def.EntryRules[0].When = &Condition{Atom: &Atom{
		Indicator: "ma", Params: map[string]ParamValue{"period": {Num: 5}}, Op: "crossUp",
		Value: ValueRef{Indicator: &IndicatorRef{Indicator: "ma", Params: map[string]ParamValue{"period": {Num: 20}}}},
	}}
	cs, err := Compile(def)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	// 先跌后涨：制造 MA5 上穿 MA20 的时点。
	candles := flatCandles(60, 100)
	for i := 20; i < 40; i++ {
		px := 100 - float64(i-19)*1.0 // 99..80
		candles[i].Open, candles[i].Close, candles[i].High, candles[i].Low = px, px, px, px
	}
	for i := 40; i < 60; i++ {
		px := 80 + float64(i-39)*2.0 // 82..120
		candles[i].Open, candles[i].Close, candles[i].High, candles[i].Low = px, px, px, px
	}
	ev := NewEvaluator(candles, nil)
	cond := cs.Entry[0].When
	hits := 0
	for i := range candles {
		hit, results := ev.Eval(cond, i)
		if hit {
			hits++
			if len(results) == 0 || !results[0].Valid || !results[0].Hit {
				t.Fatalf("idx %d hit but result %+v", i, results)
			}
		}
	}
	if hits != 1 {
		t.Fatalf("crossUp should hit exactly once, got %d", hits)
	}
}

func TestExprMode(t *testing.T) {
	def := surgeStrategy()
	def.EntryRules[0].When = nil
	def.EntryRules[0].WhenExpr = "changePct(1) >= 2 && close > 101"
	cs, err := Compile(def)
	if err != nil {
		t.Fatalf("compile expr: %v", err)
	}
	candles := flatCandles(35, 100)
	candles[30].Close, candles[30].High = 104, 104
	for i := 31; i < len(candles); i++ {
		candles[i].Open, candles[i].Close, candles[i].High, candles[i].Low = 104, 104, 104, 104
	}
	res := RunBacktest(cs, "TESTUSDT", candles, BacktestOptions{Capital: 100000, FeeRate: 0})
	if len(res.Trades) == 0 {
		t.Fatal("expr strategy produced no trades")
	}
}

func TestParamRefAndValidation(t *testing.T) {
	def := surgeStrategy()
	def.Params = map[string]float64{"fast": 5}
	def.EntryRules[0].When = &Condition{Atom: &Atom{
		Indicator: "ma", Params: map[string]ParamValue{"period": {Ref: "fast"}},
		Op: "gt", Value: ValueRef{Const: constVal(1)},
	}}
	if _, err := Compile(def); err != nil {
		t.Fatalf("param ref compile: %v", err)
	}
	def.Params = nil
	if _, err := Compile(def); err == nil {
		t.Fatal("unknown param ref must fail compile")
	}
	def.Params = map[string]float64{"fast": 5}
	def.EntryRules[0].When.Atom.Indicator = "nope"
	if _, err := Compile(def); err == nil {
		t.Fatal("unknown indicator must fail compile")
	}
}

func TestBuiltinDefaultCompiles(t *testing.T) {
	cfg := config.Default()
	def := DefaultStrategy(cfg)
	cs, err := Compile(def)
	if err != nil {
		t.Fatalf("builtin compile: %v", err)
	}
	if len(cs.Entry) < 4 {
		t.Fatalf("builtin rules = %d, want >=4", len(cs.Entry))
	}
	// 优先级降序：急涨应在首位。
	if cs.Entry[0].Rule.ID != "price-surge" {
		t.Fatalf("first rule = %s", cs.Entry[0].Rule.ID)
	}
}
