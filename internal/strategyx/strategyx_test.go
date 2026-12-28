package strategyx

import (
	"math"
	"strings"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

func flatCandles(n int, px float64) []model.Candle {
	return flatCandlesAt(n, px, 1)
}

func flatCandlesAt(n int, px float64, minutes int) []model.Candle {
	out := make([]model.Candle, n)
	for i := range out {
		out[i] = model.Candle{TS: int64(1700000000 + i*60*minutes), Open: px, High: px, Low: px, Close: px, Vol: 10}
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

func TestExprArithmeticDiffAndAtrMultiplier(t *testing.T) {
	def := surgeStrategy()
	def.EntryRules[0].When = nil
	def.EntryRules[0].WhenExpr = "ma(5) - ma(10) > 0.3 * atr(14)"
	cs, err := Compile(def)
	if err != nil {
		t.Fatalf("compile expr failed: %v", err)
	}
	// 先平盘 20 根，再连续走高使 MA5 > MA10 且差值大于 0.3 * ATR(14)
	candles := flatCandles(35, 100)
	for i := 20; i < 35; i++ {
		px := 100.0 + float64(i-19)*2.0
		candles[i] = model.Candle{TS: candles[i].TS, Open: px - 0.5, High: px + 0.5, Low: px - 0.5, Close: px, Vol: 100}
	}
	res := RunBacktest(cs, "TESTUSDT", candles, BacktestOptions{Capital: 100000, FeeRate: 0})
	if len(res.Trades) == 0 {
		t.Fatal("arithmetic expr strategy produced no trades")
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

func TestMACDDeaAndHistNotNaN(t *testing.T) {
	candles := make([]model.Candle, 60)
	for i := range candles {
		px := 100 + float64(i)*0.5
		if i > 35 {
			px += float64(i-35) * 1.5
		}
		candles[i] = model.Candle{TS: int64(1700000000 + i*60), Open: px, High: px, Low: px, Close: px, Vol: 100}
	}
	ev := NewEvaluator(candles, nil)
	ser, _, err := ev.series("macd", map[string]float64{"fast": 12, "slow": 26, "signal": 9})
	if err != nil {
		t.Fatalf("macd series: %v", err)
	}
	if len(ser) != 3 {
		t.Fatalf("want 3 macd outputs, got %d", len(ser))
	}
	// slow=26, signal=9 -> 首个有效 dea/hist 在 index = 25 + 9 - 1 = 33
	for i := 33; i < len(candles); i++ {
		if math.IsNaN(ser[0][i]) || math.IsNaN(ser[1][i]) || math.IsNaN(ser[2][i]) {
			t.Fatalf("macd nan at idx %d: dif=%v dea=%v hist=%v", i, ser[0][i], ser[1][i], ser[2][i])
		}
	}
}

func TestRSIFlatReturns50(t *testing.T) {
	candles := flatCandles(25, 100)
	ev := NewEvaluator(candles, nil)
	v, ok := ev.valueAt("rsi", map[string]float64{"period": 14}, 0, 20)
	if !ok || v != 50 {
		t.Fatalf("flat rsi got %v (ok=%v), want 50", v, ok)
	}
}

func TestResampleClosedBefore(t *testing.T) {
	// 12:00:00 对齐时间基准（整 5 分钟边界）
	base := int64(1700000100) // 1700000100 % 300 == 0
	make1m := func(n int) []model.Candle {
		out := make([]model.Candle, n)
		for i := 0; i < n; i++ {
			out[i] = model.Candle{TS: base + int64(i*60), Open: 10, High: 11, Low: 9, Close: 10 + float64(i), Vol: 1}
		}
		return out
	}
	// 5 根 1m (00..04) 恰好收满一个 5m 桶，不应丢弃
	b5 := Resample(make1m(5), "5m")
	if len(b5) != 1 || b5[0].TS != base || b5[0].Close != 14 {
		t.Fatalf("completed 5m bucket should be kept, got %+v", b5)
	}
	// 4 根 1m (00..03) 未满 5m 桶，应丢弃
	b4 := Resample(make1m(4), "5m")
	if len(b4) != 0 {
		t.Fatalf("incomplete 5m bucket should be dropped, got %+v", b4)
	}
	// 缺失分钟不可仅因时钟越界而视为有效收盘。
	bGap := ResampleClosedBefore(make1m(4), "5m", base+300)
	if len(bGap) != 0 {
		t.Fatalf("incomplete bucket must be rejected, got %+v", bGap)
	}
}

func TestScaleOutRemainingSemanticsAndBacktestNoNegativeCash(t *testing.T) {
	def := surgeStrategy()
	def.Position.Sizing = Sizing{Mode: "pctEquity", Value: 100}
	def.Exits.TakeProfit = &PriceRule{Mode: "percent", Value: 30}
	// 第一档平 50%，第二档平剩余全部（100%，总和 1.5 > 1 也必须允许编译）
	def.Exits.ScaleOut = []ScaleOut{
		{AtPct: 5, Fraction: 0.5},
		{AtPct: 10, Fraction: 1.0},
	}
	cs, err := Compile(def)
	if err != nil {
		t.Fatalf("multi-tier scaleOut compile failed: %v", err)
	}
	candles := flatCandles(40, 100)
	candles[10].Close, candles[10].High = 104, 104 // 入场信号
	for i := 11; i < len(candles); i++ {
		candles[i].Open, candles[i].Close, candles[i].High, candles[i].Low = 104, 104, 104, 104
	}
	candles[12].Close, candles[12].High = 110, 110 // +5.77% -> 触发第一档 50%
	candles[13].Open, candles[13].Close, candles[13].High, candles[13].Low = 110, 110, 110, 110
	candles[14].Close, candles[14].High = 116, 116 // +11.5% -> 触发第二档 100% 剩余
	for i := 15; i < len(candles); i++ {
		candles[i].Open, candles[i].Close, candles[i].High, candles[i].Low = 116, 116, 116, 116
	}
	res := RunBacktest(cs, "TESTUSDT", candles, BacktestOptions{Capital: 10000, FeeRate: 0.001, SlippageBps: 0})
	if len(res.Trades) != 2 {
		t.Fatalf("want 2 scaleOut trades, got %d (%+v)", len(res.Trades), res.Trades)
	}
	for _, eq := range res.EquityCurve {
		if eq.Equity < 0 {
			t.Fatalf("equity became negative: %v", eq.Equity)
		}
	}
	if res.FinalEquity <= 10000 {
		t.Fatalf("expected profitable backtest, got finalEquity=%v", res.FinalEquity)
	}
}

func TestExprRejectsUndefinedVariableAndEvaluatesLiveOnlyInBacktest(t *testing.T) {
	def := surgeStrategy()
	def.EntryRules[0].When = nil
	def.EntryRules[0].WhenExpr = "clsoe > 100" // 拼写错误变量
	if _, err := Compile(def); err == nil {
		t.Fatal("typo variable in expr must fail compile")
	}
	def.EntryRules[0].WhenExpr = "spreadPct >= 1.5"
	cs, err := Compile(def)
	if err != nil {
		t.Fatalf("valid liveOnly expr should compile: %v", err)
	}
	candles := flatCandles(5, 100)
	res := RunBacktest(cs, "TESTUSDT", candles, BacktestOptions{Capital: 10000})
	if len(res.Trades) != 0 {
		t.Fatalf("spreadPct in backtest should evaluate false, got %d trades", len(res.Trades))
	}
}

func TestAllowPyramidRejected(t *testing.T) {
	def := surgeStrategy()
	def.Position.AllowPyramid = true
	if _, err := Compile(def); err == nil {
		t.Fatal("allowPyramid=true must fail Compile until pyramiding is implemented")
	}
}

func TestFSMTwoPhaseArmedConfirmAndExpire(t *testing.T) {
	def := surgeStrategy()
	def.EntryRules[0].ConfirmWithinBars = 2
	def.EntryRules[0].Confirm = &Condition{Atom: &Atom{
		Indicator: "close", Op: "gt", Value: ValueRef{Const: constVal(105)},
	}}
	cs, err := Compile(def)
	if err != nil {
		t.Fatalf("compile two-phase rule: %v", err)
	}
	eng := NewEngine(cs)

	// 场景 1：bar 2 命中 Setup -> 进入 ARMED；bar 3 未确认保持 ARMED；bar 4 close=106 确认入场
	candles := flatCandles(6, 100)
	candles[2].Close, candles[2].High = 104, 104 // +4% Setup
	candles[3].Open, candles[3].Close, candles[3].High, candles[3].Low = 104, 104, 104, 104
	candles[4].Open, candles[4].Close, candles[4].High, candles[4].Low = 104, 106, 106, 104
	ev := NewEvaluator(candles, nil)
	st := NewState("BTCUSDT")

	if evs := eng.Step(st, ev, 2); len(evs) != 0 || st.Phase() != "ARMED" {
		t.Fatalf("expected ARMED after setup, got phase=%s evs=%+v", st.Phase(), evs)
	}
	if evs := eng.Step(st, ev, 3); len(evs) != 0 || st.Phase() != "ARMED" {
		t.Fatalf("expected stay ARMED on bar 3, got phase=%s evs=%+v", st.Phase(), evs)
	}
	evs := eng.Step(st, ev, 4)
	if len(evs) != 1 || evs[0].Kind != "entry" {
		t.Fatalf("expected confirmed entry on bar 4, got %+v", evs)
	}
	st.ConfirmEntry(evs[0].Side, evs[0].RuleID, 4, candles[4].TS, 106)
	if st.Phase() != "IN_POSITION" {
		t.Fatalf("expected IN_POSITION, got %s", st.Phase())
	}

	// 场景 2：观察窗过期自动解除 ARMED 回到 IDLE
	candles2 := flatCandles(7, 100)
	candles2[2].Close, candles2[2].High = 104, 104
	for i := 3; i < 7; i++ {
		candles2[i].Open, candles2[i].Close, candles2[i].High, candles2[i].Low = 104, 104, 104, 104
	}
	ev2 := NewEvaluator(candles2, nil)
	st2 := NewState("BTCUSDT")
	eng.Step(st2, ev2, 2) // ArmedIdx=2, ExpireIdx=4
	eng.Step(st2, ev2, 4) // 还在窗内未确认
	if st2.Phase() != "ARMED" {
		t.Fatalf("expected still ARMED at ExpireIdx=4, got %s", st2.Phase())
	}
	eng.Step(st2, ev2, 5) // idx > ExpireIdx -> 退回 IDLE
	if st2.Phase() != "IDLE" {
		t.Fatalf("expected IDLE after confirm window expired, got %s", st2.Phase())
	}
}

func TestRiskPctSizingBacktest(t *testing.T) {
	def := surgeStrategy()
	// 1% 风险预算 / 2% 固定止损 -> 名义仓位 = 50% 权益（100,000 -> 50,000 USDT）
	def.Position.Sizing = Sizing{Mode: "riskPct", Value: 1}
	def.Exits.StopLoss = &PriceRule{Mode: "percent", Value: 2}
	cs, err := Compile(def)
	if err != nil {
		t.Fatalf("compile riskPct: %v", err)
	}
	candles := flatCandles(20, 100)
	candles[5].Close, candles[5].High = 104, 104
	for i := 6; i < 20; i++ {
		candles[i].Open, candles[i].Close, candles[i].High, candles[i].Low = 104, 104, 104, 104
	}
	candles[8].Close, candles[8].Low = 100, 100 // 触发 2% 止损
	for i := 9; i < 20; i++ {
		candles[i].Open, candles[i].Close, candles[i].High, candles[i].Low = 100, 100, 100, 100
	}
	res := RunBacktest(cs, "TESTUSDT", candles, BacktestOptions{Capital: 100000, FeeRate: 0, SlippageBps: 0})
	if len(res.Trades) != 1 {
		t.Fatalf("want 1 trade, got %d", len(res.Trades))
	}
	notional := res.Trades[0].Qty * res.Trades[0].EntryPrice
	if math.Abs(notional-50000) > 1e-6 {
		t.Fatalf("riskPct notional got %v want 50000", notional)
	}
}

func TestNestedIndicatorsAndExprComposition(t *testing.T) {
	candles := make([]model.Candle, 40)
	for i := range candles {
		px := 100 + float64(i)*0.5
		candles[i] = model.Candle{TS: int64(1700000000 + i*60), Open: px, High: px + 2, Low: px - 1, Close: px, Vol: float64(10 + i)}
	}
	ev := NewEvaluator(candles, nil)
	v, ok := ev.valueAt("atrEma", map[string]float64{"atrPeriod": 14, "emaPeriod": 5}, 0, 35)
	if !ok || v <= 0 {
		t.Fatalf("atrEma expected positive value, got %v (ok=%v)", v, ok)
	}

	def := surgeStrategy()
	def.EntryRules[0].When = nil
	def.EntryRules[0].WhenExpr = "emaOn(atrS(14), 5) > 0 && smaOn(volumeS(), 3) > 0"
	cs, err := Compile(def)
	if err != nil {
		t.Fatalf("compile nested expr: %v", err)
	}
	res := RunBacktest(cs, "TESTUSDT", candles, BacktestOptions{Capital: 10000})
	if len(res.Trades) == 0 {
		t.Fatal("nested indicator expr should trigger entry")
	}
}

func TestActivationHotPoolDormantAndReverse(t *testing.T) {
	// 场景：平日横盘出现金叉/死叉全部忽略；仅当涨幅 >= 4% 激活后 5 根内才允许 MA5/MA10 金叉做多并死叉反手做空；过期后只平不开新反向仓。
	def := &Strategy{
		ID: "hotpool-ma", Name: "异动激活双均线", Version: 1, Enabled: true, Timeframe: "5m",
		Scope: Scope{Type: "universe"},
		Activation: &ActivationConfig{
			HoldBars: 5,
			When: &Condition{Atom: &Atom{
				Indicator: "changePct", Params: map[string]ParamValue{"window": {Num: 1}},
				Op: "ge", Value: ValueRef{Const: constVal(4)},
			}},
		},
		EntryRules: []EntryRule{
			{
				ID: "gc", Name: "金叉", Side: SideLong, Priority: 10, CooldownMin: 0,
				When: &Condition{Atom: &Atom{
					Indicator: "ma", Params: map[string]ParamValue{"period": {Num: 3}}, Op: "crossUp",
					Value: ValueRef{Indicator: &IndicatorRef{Indicator: "ma", Params: map[string]ParamValue{"period": {Num: 6}}}},
				}},
			},
			{
				ID: "dc", Name: "死叉", Side: SideShort, Priority: 10, CooldownMin: 0,
				When: &Condition{Atom: &Atom{
					Indicator: "ma", Params: map[string]ParamValue{"period": {Num: 3}}, Op: "crossDown",
					Value: ValueRef{Indicator: &IndicatorRef{Indicator: "ma", Params: map[string]ParamValue{"period": {Num: 6}}}},
				}},
			},
		},
		Position: PositionConfig{
			Sizing:            Sizing{Mode: "fixedUsdt", Value: 1000},
			ReverseOnOpposite: true,
		},
	}
	cs, err := Compile(def)
	if err != nil {
		t.Fatalf("compile activation strategy: %v", err)
	}

	// 1) 前 20 根在 100~102 小幅震荡（制造普通 MA3/MA6 交叉但涨幅远 <4%）：不得激活、不得开仓
	candles := make([]model.Candle, 35)
	for i := 0; i < 20; i++ {
		px := 100.0
		if i%4 == 2 || i%4 == 3 {
			px = 101.5
		}
		candles[i] = model.Candle{TS: int64(1700000000 + i*300), Open: px, High: px, Low: px, Close: px, Vol: 10}
	}
	// 2) 第 20 根暴拉 +6% 触发激活（101.5 -> 108），之后第 21 根形成 MA3 上穿 MA6 做多，第 23 根跌回 102 死叉反手做空
	pricesAfter := []float64{108, 110, 106, 98, 97, 99, 100, 101, 102, 103, 104, 105, 106, 107, 108}
	for j, px := range pricesAfter {
		i := 20 + j
		candles[i] = model.Candle{TS: int64(1700000000 + i*300), Open: px, High: px, Low: px, Close: px, Vol: 10}
	}

	eng := NewEngine(cs)
	ev := NewEvaluator(candles, nil)
	st := NewState("TESTUSDT")
	for i := 0; i < 20; i++ {
		if evs := eng.Step(st, ev, i); len(evs) != 0 {
			t.Fatalf("dormant bar %d must not emit events, got %+v", i, evs)
		}
		if st.Phase() != "IDLE" {
			t.Fatalf("expected IDLE during sideways, got %s at %d", st.Phase(), i)
		}
	}

	res := RunBacktest(cs, "TESTUSDT", candles, BacktestOptions{Capital: 10000, FeeRate: 0, SlippageBps: 0})
	if len(res.Trades) == 0 {
		t.Fatal("expected trades after activation spike")
	}
	if res.Trades[0].EntryIndex < 20 {
		t.Fatalf("first entry must occur only after activation bar 20, got idx=%d", res.Trades[0].EntryIndex)
	}
	if len(res.Activations) == 0 || res.Activations[0].Time != candles[20].TS || res.Activations[0].HoldBars != 5 {
		t.Fatalf("expected activation record at bar 20 (holdBars=5), got %+v", res.Activations)
	}
	if res.Activations[0].TradesDuring < 1 {
		t.Fatalf("expected tradesDuring >= 1 inside activation, got %+v", res.Activations[0])
	}
	var gotAct, gotRevShort int
	tradeMarkerTimes := map[int64]int{}
	for _, m := range res.Markers {
		switch m.Kind {
		case "activated":
			gotAct++
		case "reverseShort":
			gotRevShort++
			tradeMarkerTimes[m.Time]++
		case "entryLong", "entryShort", "exitLong", "exitShort", "reverseLong":
			tradeMarkerTimes[m.Time]++
		}
	}
	if gotAct == 0 || gotRevShort == 0 {
		t.Fatalf("expected activated (%d) and merged reverseShort (%d) markers, got markers=%+v", gotAct, gotRevShort, res.Markers)
	}
	for ts, cnt := range tradeMarkerTimes {
		if cnt > 1 {
			t.Fatalf("duplicate trade markers stacked at ts=%d (%d): %+v", ts, cnt, res.Markers)
		}
	}
}

func TestBacktestArmedMarkerAndTwoPhaseFlow(t *testing.T) {
	def := surgeStrategy()
	def.EntryRules[0].ConfirmWithinBars = 3
	def.EntryRules[0].Confirm = &Condition{Atom: &Atom{
		Indicator: "close", Op: "gt", Value: ValueRef{Const: constVal(105)},
	}}
	cs, err := Compile(def)
	if err != nil {
		t.Fatal(err)
	}
	candles := flatCandles(8, 100)
	candles[2].Close, candles[2].High = 104, 104
	candles[3].Open, candles[3].Close, candles[3].High, candles[3].Low = 104, 104, 104, 104
	candles[4].Open, candles[4].Close, candles[4].High, candles[4].Low = 104, 106, 106, 104
	for i := 5; i < 8; i++ {
		candles[i].Open, candles[i].Close, candles[i].High, candles[i].Low = 106, 106, 106, 106
	}
	res := RunBacktest(cs, "BTCUSDT", candles, BacktestOptions{Capital: 10000})
	var armedCount, entryCount int
	for _, m := range res.Markers {
		if m.Kind == "armed" && m.Time == candles[2].TS {
			armedCount++
		}
		if m.Kind == "entryLong" && m.Time == candles[5].TS {
			entryCount++
		}
	}
	if armedCount != 1 || entryCount != 1 {
		t.Fatalf("expected armed@bar2 and entryLong@bar5, got markers=%+v", res.Markers)
	}
}

func TestActivationImmediateEntryLongShortAutoAndValidation(t *testing.T) {
	// 1) 无入场规则时，EntrySide="LONG" 和 "SHORT" 必须编译通过；"NONE"/非法枚举必须被拒
	baseAct := func(side string) *Strategy {
		return &Strategy{
			ID: "act-imm-" + side, Name: "入池即开", Version: 1, Timeframe: "5m",
			Scope: Scope{Type: "universe"},
			Activation: &ActivationConfig{
				HoldBars:  6,
				EntrySide: side,
				When: &Condition{Atom: &Atom{
					Indicator: "changePct", Params: map[string]ParamValue{"window": {Num: 1}},
					Op: "ge", Value: ValueRef{Const: constVal(4)},
				}},
			},
			Exits:    ExitRules{TakeProfit: &PriceRule{Mode: "percent", Value: 5}, StopLoss: &PriceRule{Mode: "percent", Value: 2}},
			Position: PositionConfig{Sizing: Sizing{Mode: "fixedUsdt", Value: 1000}},
		}
	}
	if _, err := Compile(baseAct(ActivationEntryNone)); err == nil {
		t.Fatal("expected NONE with empty entryRules to be rejected")
	}
	if _, err := Compile(baseAct("BOGUS")); err == nil {
		t.Fatal("expected invalid entrySide to be rejected")
	}

	// 2) 当场开多 LONG（无任何额外入场规则）：bar 3 拉升 >=4% 触发入池，bar 4 开盘立即开多，续期内 bar 5 再次暴涨不得重复开仓
	candlesUp := flatCandlesAt(10, 100, 5)
	candlesUp[3] = model.Candle{TS: candlesUp[3].TS, Open: 100, High: 106, Low: 100, Close: 105, Vol: 100}
	candlesUp[4] = model.Candle{TS: candlesUp[4].TS, Open: 105, High: 106, Low: 105, Close: 106, Vol: 100}
	candlesUp[5] = model.Candle{TS: candlesUp[5].TS, Open: 106, High: 112, Low: 106, Close: 112, Vol: 100} // +5.66% 触发止盈 (>5%)
	for i := 6; i < 10; i++ {
		candlesUp[i] = model.Candle{TS: candlesUp[i].TS, Open: 112, High: 112, Low: 112, Close: 112, Vol: 10}
	}
	csLong, err := Compile(baseAct(ActivationEntryLong))
	if err != nil {
		t.Fatalf("compile LONG activation: %v", err)
	}
	resLong := RunBacktest(csLong, "BTCUSDT", candlesUp, BacktestOptions{Capital: 10000, FeeRate: 0, SlippageBps: 0})
	if len(resLong.Trades) != 1 {
		t.Fatalf("expected exactly 1 LONG trade, got %+v", resLong.Trades)
	}
	if tr := resLong.Trades[0]; tr.Side != SideLong || tr.EntryIndex != 4 || tr.EntryReason != ReasonActivation {
		t.Fatalf("expected LONG trade entered at bar 4 with reason=activation, got %+v", tr)
	}

	// 3) 当场开空 SHORT：触发入池即在次根开空
	csShort, err := Compile(baseAct(ActivationEntryShort))
	if err != nil {
		t.Fatalf("compile SHORT activation: %v", err)
	}
	resShort := RunBacktest(csShort, "BTCUSDT", candlesUp, BacktestOptions{Capital: 10000, FeeRate: 0, SlippageBps: 0})
	if len(resShort.Trades) == 0 || resShort.Trades[0].Side != SideShort || resShort.Trades[0].EntryIndex != 4 {
		t.Fatalf("expected SHORT trade entered at bar 4, got %+v", resShort.Trades)
	}

	// 4) 顺势开仓 AUTO：急跌阴线触发入池即当场开空（且不与后续额外入场规则冲突）
	autoDef := &Strategy{
		ID: "act-auto", Name: "入池顺势", Version: 1, Timeframe: "5m",
		Scope: Scope{Type: "universe"},
		Activation: &ActivationConfig{
			HoldBars:  6,
			EntrySide: ActivationEntryAuto,
			WhenExpr:  "changePct(1) >= 4 || changePct(1) <= -4",
		},
		Exits:    ExitRules{StopLoss: &PriceRule{Mode: "percent", Value: 3}},
		Position: PositionConfig{Sizing: Sizing{Mode: "fixedUsdt", Value: 1000}},
	}
	candlesDown := flatCandlesAt(8, 100, 5)
	candlesDown[3] = model.Candle{TS: candlesDown[3].TS, Open: 100, High: 100, Low: 94, Close: 94, Vol: 100}
	for i := 4; i < 8; i++ {
		candlesDown[i] = model.Candle{TS: candlesDown[i].TS, Open: 94, High: 94, Low: 92, Close: 92, Vol: 100}
	}
	csAuto, err := Compile(autoDef)
	if err != nil {
		t.Fatalf("compile AUTO activation: %v", err)
	}
	resAuto := RunBacktest(csAuto, "BTCUSDT", candlesDown, BacktestOptions{Capital: 10000, FeeRate: 0, SlippageBps: 0})
	if len(resAuto.Trades) != 1 || resAuto.Trades[0].Side != SideShort || resAuto.Trades[0].EntryIndex != 4 || resAuto.Trades[0].EntryReason != ReasonActivation {
		t.Fatalf("expected AUTO on dump candle to open SHORT at bar 4 with reason=activation, got %+v", resAuto.Trades)
	}
}

func TestActivationSplitLongShortConditionsAndValidation(t *testing.T) {
	// 1) 互斥与合法性校验
	badMixed := &Strategy{
		ID: "bad-mixed", Name: "互斥", Version: 1, Timeframe: "5m", Scope: Scope{Type: "universe"},
		Activation: &ActivationConfig{HoldBars: 3, WhenExpr: "changePct(1) >= 3", LongWhenExpr: "changePct(1) >= 4"},
	}
	if _, err := Compile(badMixed); err == nil {
		t.Fatal("expected error mixing unified when with longWhen")
	}
	badForceSide := &Strategy{
		ID: "bad-side", Name: "强制单向", Version: 1, Timeframe: "5m", Scope: Scope{Type: "universe"},
		Activation: &ActivationConfig{HoldBars: 3, EntrySide: ActivationEntryLong, LongWhenExpr: "changePct(1) >= 4"},
	}
	if _, err := Compile(badForceSide); err == nil {
		t.Fatal("expected error forcing LONG with split longWhen/shortWhen")
	}
	badNoneEmpty := &Strategy{
		ID: "bad-empty", Name: "分条件仅入池但无规则", Version: 1, Timeframe: "5m", Scope: Scope{Type: "universe"},
		Activation: &ActivationConfig{HoldBars: 3, EntrySide: ActivationEntryNone, LongWhenExpr: "changePct(1) >= 4"},
	}
	if _, err := Compile(badNoneEmpty); err == nil {
		t.Fatal("expected error when split NONE has empty entryRules")
	}

	// 2) 非对称多空独立入池条件：开多阈值 +6%，开空阈值 -3%（+4% 不入池，-3.5% 入池即开空，之后过期重新 +7% 入池即开多）
	splitDef := &Strategy{
		ID: "split-act", Name: "分多空入池即开", Version: 1, Timeframe: "5m",
		Scope: Scope{Type: "universe"},
		Activation: &ActivationConfig{
			HoldBars:  3,
			EntrySide: ActivationEntryAuto,
			LongWhen: &Condition{Atom: &Atom{
				Indicator: "changePct", Params: map[string]ParamValue{"window": {Num: 1}},
				Op: "ge", Value: ValueRef{Const: constVal(6)},
			}},
			ShortWhenExpr: "changePct(1) <= -3",
		},
		Exits: ExitRules{
			TimeStop: &TimeStop{Bars: 2},
		},
		Position: PositionConfig{Sizing: Sizing{Mode: "fixedUsdt", Value: 1000}},
	}
	cs, err := Compile(splitDef)
	if err != nil {
		t.Fatalf("compile split activation: %v", err)
	}

	candles := flatCandlesAt(16, 100, 5)
	// bar 2 涨幅 +4%（< 6%，不得开多也不得入池）
	candles[2] = model.Candle{TS: candles[2].TS, Open: 100, High: 104, Low: 100, Close: 104, Vol: 10}
	// bar 3 跌回 100（-3.85% <= -3%，命中 ShortWhen -> 入池并在 bar 4 开空，持仓 2 根到 bar 6 平空）
	for i := 3; i < 16; i++ {
		candles[i] = model.Candle{TS: candles[i].TS, Open: 100, High: 100, Low: 100, Close: 100, Vol: 10}
	}
	// 到 bar 8 时（3+3=6）已出池归为 IDLE；bar 9 暴涨 +7%（命中 LongWhen >= 6% -> bar 10 开多）
	for i := 9; i < 16; i++ {
		candles[i] = model.Candle{TS: candles[i].TS, Open: 107, High: 107, Low: 107, Close: 107, Vol: 10}
	}

	res := RunBacktest(cs, "BTCUSDT", candles, BacktestOptions{Capital: 10000, FeeRate: 0, SlippageBps: 0})
	if len(res.Trades) != 2 {
		t.Fatalf("expected 2 trades (SHORT then LONG), got %+v", res.Trades)
	}
	if tr0 := res.Trades[0]; tr0.Side != SideShort || tr0.EntryIndex != 4 || tr0.EntryReason != ReasonActivation {
		t.Fatalf("expected first trade SHORT at bar 4, got %+v", tr0)
	}
	if tr1 := res.Trades[1]; tr1.Side != SideLong || tr1.EntryIndex != 10 || tr1.EntryReason != ReasonActivation {
		t.Fatalf("expected second trade LONG at bar 10, got %+v", tr1)
	}
	if len(res.Activations) != 2 {
		t.Fatalf("expected 2 pool activations, got %+v", res.Activations)
	}
}

func TestActivationNoReentryWhilePositionOpen(t *testing.T) {
	// 场景：持仓未完全平仓前（pos != nil），即使 HoldBars 已过期且行情再次剧烈波动，
	// 状态机不得在持单途中反复发出「入池」事件；仅当平仓回到空仓后下一次异动才能再次入池。
	def := &Strategy{
		ID: "no-reentry", Name: "持仓期间不重复入池", Version: 1, Timeframe: "5m",
		Scope: Scope{Type: "universe"},
		Activation: &ActivationConfig{
			HoldBars:  3,
			EntrySide: ActivationEntryLong,
			WhenExpr:  "volatility(3) >= 4",
		},
		EntryRules: []EntryRule{{
			ID: "dc", Name: "MA5下穿MA10平多反空", Side: SideShort, Priority: 10,
			When: &Condition{Atom: &Atom{
				Indicator: "ma", Params: map[string]ParamValue{"period": {Num: 5}}, Op: "crossDown",
				Value: ValueRef{Indicator: &IndicatorRef{Indicator: "ma", Params: map[string]ParamValue{"period": {Num: 10}}}},
			}},
		}},
		Position: PositionConfig{
			Sizing:            Sizing{Mode: "fixedUsdt", Value: 1000},
			ReverseOnOpposite: true,
		},
	}
	cs, err := Compile(def)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}

	// 0..11 横盘 100；
	// 12 暴涨至 106 (vol3 >= 4) -> 入池 #1，13 开盘开多；
	// 14..18 横盘在 106（HoldBars=3 在 bar 15 后已过期，MA5 仍 >= MA10 保持持多）；
	// 20 再次剧烈波动上冲到 112（此时仍持有 bar 13 的多单，绝对不能二次入池）；
	// 21..25 横盘 112（HoldBars 再次到期，仍在持多）；
	// 26..34 持续跌至 90 使 MA5 下穿 MA10 -> 平多（因 !isActive 返回 IDLE）；
	// 36 空仓状态下暴涨到 100 -> 平仓后才允许再次入池 #2。
	prices := []float64{
		100, 100, 100, 100, 100, 100, 100, 100, 100, 100, 100, 100, // 0..11
		106, 106, 106, 106, 106, 106, 106, 106, // 12..19 (入池 #1 @ 12)
		112, 112, 112, 112, 112, 112, // 20..25 (持仓期间再次波动，禁止二次入池)
		104, 100, 96, 92, 90, 90, 90, 90, 90, // 26..34 (MA5 下穿 MA10 平仓离场)
		90, 100, 100, 100, // 35..38 (空仓后新异动 @ 36 -> 入池 #2)
	}
	candles := make([]model.Candle, len(prices))
	for i, px := range prices {
		hi, lo := px, px
		if i == 12 {
			lo = 100
		} else if i == 20 {
			lo = 106
		} else if i == 36 {
			lo = 90
		}
		candles[i] = model.Candle{TS: int64(1700000000 + i*300), Open: px, High: hi, Low: lo, Close: px, Vol: 100}
	}

	res := RunBacktest(cs, "BTCUSDT", candles, BacktestOptions{Capital: 10000, FeeRate: 0, SlippageBps: 0})
	if len(res.Trades) < 2 {
		t.Fatalf("expected at least 2 trades (exit first LONG then re-activate), got %+v", res.Trades)
	}
	firstExit := res.Trades[0].ExitIndex
	if firstExit <= 20 {
		t.Fatalf("expected first trade to hold past bar 20 spike, exited at %d", firstExit)
	}
	if len(res.Activations) < 2 {
		t.Fatalf("expected at least 2 activations, got %d: %+v", len(res.Activations), res.Activations)
	}
	if res.Activations[0].Index != 12 {
		t.Fatalf("expected 1st activation at bar 12, got %+v", res.Activations[0])
	}
	// 核心断言：在第一笔未平仓前（bar 13 .. firstExit-1），哪怕 bar 20 再次剧烈波动也不得发生第二次入池；
	// 仅在 firstExit 开盘彻底平仓回到空仓后，才允许后续第二次入池。
	if res.Activations[1].Index < firstExit {
		t.Fatalf("2nd activation(%d) must not occur while 1st position still open before bar %d", res.Activations[1].Index, firstExit)
	}
	actMarkers := 0
	for _, m := range res.Markers {
		if m.Kind == "activated" {
			actMarkers++
		}
	}
	if actMarkers != len(res.Activations) {
		t.Fatalf("expected activated marker count %d == activations %d", actMarkers, len(res.Activations))
	}
}

func TestExprConsecutiveMA10Decline(t *testing.T) {
	def := surgeStrategy()
	def.EntryRules[0].When = nil
	def.EntryRules[0].WhenExpr = "idx >= 3 && maS(10)[idx] < maS(10)[idx-1] && maS(10)[idx-1] < maS(10)[idx-2] && maS(10)[idx-2] < maS(10)[idx-3]"
	cs, err := Compile(def)
	if err != nil {
		t.Fatalf("compile consecutive decline expr failed: %v", err)
	}
	candles := flatCandles(25, 100)
	for i := 15; i < 25; i++ {
		px := 100.0 - float64(i-14)*1.5
		candles[i] = model.Candle{TS: candles[i].TS, Open: px + 0.2, High: px + 0.3, Low: px - 0.3, Close: px, Vol: 100}
	}
	res := RunBacktest(cs, "TESTUSDT", candles, BacktestOptions{Capital: 100000, FeeRate: 0})
	if len(res.Trades) == 0 {
		t.Fatal("consecutive decline expr strategy produced no trades")
	}
}

func TestTradeNotionalAndDetailedReasons(t *testing.T) {
	def := &Strategy{
		ID: "detail-reasons", Name: "开平仓详情测试", Version: 1, Timeframe: "5m",
		Scope: Scope{Type: "universe"},
		Activation: &ActivationConfig{
			HoldBars:  20,
			EntrySide: ActivationEntryLong,
			WhenExpr:  "volatility(3) >= 4",
		},
		EntryRules: []EntryRule{{
			ID: "dc", Name: "MA5下穿MA10做空", Side: SideShort, Priority: 10,
			When: &Condition{Atom: &Atom{
				Indicator: "ma", Params: map[string]ParamValue{"period": {Num: 5}}, Op: "crossDown",
				Value: ValueRef{Indicator: &IndicatorRef{Indicator: "ma", Params: map[string]ParamValue{"period": {Num: 10}}}},
			}},
		}},
		Position: PositionConfig{
			Sizing:            Sizing{Mode: "fixedUsdt", Value: 500},
			ReverseOnOpposite: true,
		},
	}
	cs, err := Compile(def)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	// 0..11 平盘 -> 12 异动入池并触发当场开多（bar 13 开盘成交 500U）
	// 14..22 下跌引发 MA5 下穿 MA10 -> 平多反手做空（bar 20 之前完成反手）-> 最后持空到数据末尾强制平空
	prices := []float64{
		100, 100, 100, 100, 100, 100, 100, 100, 100, 100, 100, 100,
		106, 106, 106,
		100, 96, 92, 90, 89, 88, 88, 88,
	}
	candles := make([]model.Candle, len(prices))
	for i, px := range prices {
		lo := px
		if i == 12 {
			lo = 100
		}
		candles[i] = model.Candle{TS: int64(1700000000 + i*300), Open: px, High: px, Low: lo, Close: px, Vol: 100}
	}
	res := RunBacktest(cs, "ETHUSDT", candles, BacktestOptions{Capital: 10000, FeeRate: 0, SlippageBps: 0})
	if len(res.Trades) != 2 {
		t.Fatalf("expected 2 trades (LONG reversed->SHORT, SHORT endOfData), got %+v", res.Trades)
	}
	longTr, shortTr := res.Trades[0], res.Trades[1]
	if math.Abs(longTr.EntryNotional-500) > 1e-6 || math.Abs(longTr.EntryNotional-longTr.Qty*longTr.EntryPrice) > 1e-6 {
		t.Fatalf("unexpected LONG EntryNotional=%v (qty=%v entryPx=%v)", longTr.EntryNotional, longTr.Qty, longTr.EntryPrice)
	}
	if !strings.Contains(longTr.EntryDetail, "入池异动触发当场开多") {
		t.Fatalf("expected activation entry detail, got %q", longTr.EntryDetail)
	}
	if !strings.Contains(longTr.ExitDetail, "MA5下穿MA10做空") || !strings.Contains(longTr.ExitDetail, "平多") {
		t.Fatalf("expected reverse exit detail naming rule & 平多, got %q", longTr.ExitDetail)
	}
	if math.Abs(shortTr.EntryNotional-500) > 1e-6 {
		t.Fatalf("unexpected SHORT EntryNotional=%v", shortTr.EntryNotional)
	}
	if !strings.Contains(shortTr.EntryDetail, "MA5下穿MA10做空") {
		t.Fatalf("expected reverse entry detail naming rule, got %q", shortTr.EntryDetail)
	}
	if !strings.Contains(shortTr.ExitDetail, "强制平空") {
		t.Fatalf("expected endOfData exit detail with 平空, got %q", shortTr.ExitDetail)
	}
}
