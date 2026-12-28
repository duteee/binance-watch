package strategyx

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
)

func TestFormulaVisibleHistory(t *testing.T) {
	candles := flatCandles(8, 100)
	candles[2].Close, candles[3].Close, candles[7].Close = 102, 999, 999
	ev := NewEvaluator(candles, map[string]float64{"idx": 7, "close": 999})
	for _, src := range []string{
		"closeS()[idx+1] > 0", "maS(1)[-1] != 0", "!(volumeS()[idx-3] < 0)",
		"maS(1)[len(maS(1))] > 0", "emaOnS(smaOnS(closeS(),1),1)[idx+1] > 0",
		"maS(1)[idx > 0 ? idx+1 : 0] != 0",
		"!(maS(1)[idx/3] == 0)", "closeS()[int(close/34)] > 0",
	} {
		ce, err := compileExprStr(src)
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		if hit, err := ce.eval(ev, 2); hit || err == nil {
			t.Errorf("unavailable index %q hit=%t err=%v", src, hit, err)
		}
	}
	src := "idx == 2 && close == 102 && len(closeS()) == 3 && first(closeS()) == 100 && last(maS(1)) == 102 && emaOnS(smaOnS(closeS(),1),1)[i-1] == 100"
	ce, err := compileExprStr(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, evaluator := range []*Evaluator{ev, NewEvaluator(candles[:3], nil)} {
		if hit, err := ce.eval(evaluator, 2); !hit || err != nil {
			t.Fatalf("future suffix changed result: hit=%t err=%v", hit, err)
		}
	}
	for _, src := range []string{
		"last(closeS()[0:8]) > 0", "sort(maS(1))[0] > 0", "get(maS(1), idx+1) > 0",
		"let a = maS(1); a[7] > 0", "$env.idx == 7", "any(closeS(), # > 500)", "1 in 0..99999999",
	} {
		if _, err := compileExprStr(src); err == nil {
			t.Errorf("unsafe source accepted %q", src)
		}
	}
}

func TestFormulaMissingIsNotTrue(t *testing.T) {
	ev := NewEvaluator(flatCandles(8, 100), nil)
	for _, src := range []string{
		"!(ma(2) == 1)", "ma(2) != 1", "maS(2)[0] != 1", "!crossUp(maS(1),maS(2))",
		"!crossDown(maS(1),maS(2))", "!(spreadPct >= 1.5)", "quoteVolume24h != 0",
		"prevClose != 0", "emaOn(maS(1),2) != 0", "!(close / 0 < 0)", "0 % 0 != 1",
	} {
		ce, err := compileExprStr(src)
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		if hit, err := ce.eval(ev, 0); hit || err == nil {
			t.Errorf("missing %q hit=%t err=%v", src, hit, err)
		}
	}
	ce, err := compileExprStr("!crossUp(maS(1),maS(2))")
	if err != nil {
		t.Fatal(err)
	}
	if hit, err := ce.eval(ev, 1); hit || err == nil {
		t.Fatalf("cross with missing previous value: %t %v", hit, err)
	}
	if hit, err := ce.eval(ev, 2); !hit || err != nil {
		t.Fatalf("fully warmed negated cross: %t %v", hit, err)
	}
	ce, err = compileExprStr("idx == 0 || spreadPct != 0")
	if err != nil {
		t.Fatal(err)
	}
	if hit, err := ce.eval(ev, 0); !hit || err != nil {
		t.Fatalf("short-circuit failed: %t %v", hit, err)
	}
	for _, value := range []float64{math.Inf(1), math.NaN()} {
		ev.Extra = map[string]float64{"spreadPct": value}
		if hit, err := ce.eval(ev, 1); hit || err == nil {
			t.Fatalf("invalid snapshot %t %v", hit, err)
		}
	}
}

func TestFormulaCompileValidation(t *testing.T) {
	for _, src := range []string{
		"close", "ma(5)", "1 + 1", "maS(5)", "ma(1,2)>0", "ma(1.1)>0", "ma(0)>0", "rsi(1)>0",
		"ma(10001)>0", "ma(true)>0", "ma(idx)>0", "ma($unknown)>0", "crossUp(ma(1), maS(2))",
		"crossDown(maS(1))", "volumeS(3)[idx] > 0", "smaOn(close, 1)>0", "emaOn(closeS(), 1.5)>0",
		"bollUpper(2,0)>0", "pnlPct>0", "1 + true == 1", "closeS()[true] > 0", "spreadPctS()[0] > 0",
		"closeS()[idx > 0 ? true : idx] > 0",
		strings.Repeat("!", maxFormulaBytes) + "true", strings.Repeat("true && ", 160) + "true",
		strings.Repeat("(", 10) + "true" + strings.Repeat(" ?: false)", 10),
	} {
		if _, err := compileExprStr(src); err == nil {
			t.Errorf("invalid source accepted %q", src)
		}
	}
	for _, vars := range []map[string]string{
		{"a": "a"}, {"a": "b", "b": "a"}, {"unused": "missing"}, {"close": "5"}, {"maS": "true"}, {"bad name": "3"}, {"x": "maS(1)"},
	} {
		if _, err := newFormulaScope(&Strategy{Variables: vars}); err == nil {
			t.Errorf("invalid variables accepted %+v", vars)
		}
	}
	for _, value := range []float64{0, 1.5, 1e200, math.Inf(-1), math.NaN()} {
		d := surgeStrategy()
		d.Params = map[string]float64{"period": value}
		d.Variables = map[string]string{"avg": "ma($period)"}
		if _, err := Compile(d); err == nil {
			t.Errorf("formula accepted invalid period %v", value)
		}
		d.Variables = nil
		d.EntryRules[0].When.Atom.Params = map[string]ParamValue{"window": {Ref: "period"}}
		if _, err := Compile(d); err == nil {
			t.Errorf("atom accepted invalid period %v", value)
		}
	}
}

func TestFormulaNamedVariablesAndSharedProgram(t *testing.T) {
	d := surgeStrategy()
	d.Params = map[string]float64{"fast": 2, "offset": 1}
	d.Variables = map[string]string{
		"activeNow": "idx > 0 && momentum && avg > 0", "momentum": "close > avg && avg == maS($fast)[idx]",
		"avg": "ma($fast)", "missing": "spreadPct > 0", "signed": "close - closeS()[idx-$offset]",
	}
	d.EntryRules[0].When = nil
	d.EntryRules[0].WhenExpr = "activeNow && (signed > $offset || missing)"
	cs, err := Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	d.Params["fast"] = 100 // 编译后使用参数快照
	ce := cs.Entry[0].Expr
	var wg sync.WaitGroup
	for j := 0; j < 8; j++ {
		wg.Add(1)
		go func(up bool) {
			defer wg.Done()
			candles := flatCandles(3, 100)
			if up {
				candles[2].Close = 102
			}
			ev := NewEvaluator(candles, nil)
			for i := range candles {
				hit, err := ce.eval(ev, i)
				if hit != (up && i == 2) || err != nil {
					t.Errorf("idx=%d up=%t hit=%t err=%v", i, up, hit, err)
				}
			}
		}(j%2 == 0)
	}
	wg.Wait()
}

func TestFormulaPositionAndConfirmedStages(t *testing.T) {
	d := surgeStrategy()
	d.Exits.ScaleOut = []ScaleOut{{AtPct: 1, Fraction: 0.25}, {AtPct: 2, Fraction: 0.25}}
	d.Variables = map[string]string{"profitable": "pnlPct > 4 && !isLong && isShort", "canExit": "profitable && scaledOut(1) && !scaledOut(2)"}
	d.Exits.OnSignalExpr = "canExit && barsHeld == 2 && entryPrice == 100 && peak == 102 && trough == 94"
	cs, err := Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	ev := NewEvaluator(flatCandles(5, 95), nil)
	if hit, err := cs.ExitExpr.eval(ev, 3); hit || err == nil {
		t.Fatalf("missing position hit=%v err=%v", hit, err)
	}
	ev.position = &PosState{Side: SideShort, EntryIdx: 1, EntryPrice: 100, Peak: 102, Trough: 94, ScaleOutDone: map[int]bool{0: true}, ScaleOutFilled: map[int]bool{}}
	if hit, err := cs.ExitExpr.eval(ev, 3); hit || err != nil {
		t.Fatalf("unfilled intent hit=%v err=%v", hit, err)
	}
	ev.position.ScaleOutFilled[0] = true
	if hit, err := cs.ExitExpr.eval(ev, 3); !hit || err != nil {
		t.Fatalf("confirmed exit hit=%v err=%v", hit, err)
	}
	d.EntryRules[0].When, d.EntryRules[0].WhenExpr = nil, "canExit"
	if _, err := Compile(d); err == nil {
		t.Fatal("entry indirectly accessed position")
	}
	d.EntryRules[0].WhenExpr = "true"
	for _, src := range []string{"scaledOut(0)", "scaledOut(1.5)", "scaledOut(3)"} {
		d.Exits.OnSignalExpr = src
		if _, err := Compile(d); err == nil {
			t.Errorf("undeclared stage accepted %q", src)
		}
	}
}

func TestFormulaIndicatorCatalog(t *testing.T) {
	ev := NewEvaluator(flatCandles(120, 100), map[string]float64{"spreadPct": 1, "quoteVolume24h": 1, "change24hPct": 1})
	for _, d := range ListIndicators() {
		if len(d.Outputs) != len(d.ExprNames) {
			t.Fatalf("%s output names mismatch", d.Name)
		}
		for _, name := range d.ExprNames {
			src := fmt.Sprintf("%s() == %sS()[idx]", name, name)
			if d.LiveOnly {
				src = name + " == 1"
			}
			ce, err := compileExprStr(src)
			if err != nil {
				t.Fatalf("%s: %v", src, err)
			}
			if hit, err := ce.eval(ev, 119); !hit || err != nil {
				t.Errorf("%s: %t %v", src, hit, err)
			}
		}
	}
	src := "SMA(3) == sma(3) && smaS(2)[idx] == ma(2) && volMA(3) == smaOn(volumeS(),3) && atrEma(3,2) == emaOn(atrS(3),2) && drawdownFromPeak(3) == 0"
	ce, err := compileExprStr(src)
	if err != nil {
		t.Fatal(err)
	}
	for idx := 4; idx < 120; idx++ {
		if hit, err := ce.eval(ev, idx); !hit || err != nil {
			t.Fatalf("idx=%d %t %v", idx, hit, err)
		}
	}
}

func TestFormulaNestedCachePreservesOutputAndPeriod(t *testing.T) {
	candles := flatCandles(80, 100)
	for i := range candles {
		candles[i].Close += float64(i)
	}
	ev := NewEvaluator(candles, nil)
	src := "smaOn(bollUpperS(3,2),2) > smaOn(bollLowerS(3,2),2) && smaOn(bollUpperS(3,2),2) > smaOn(bollUpperS(3,2),3)"
	ce, err := compileExprStr(src)
	if err != nil {
		t.Fatal(err)
	}
	for idx := 4; idx < len(candles); idx++ {
		if hit, err := ce.eval(ev, idx); !hit || err != nil {
			t.Fatalf("idx=%d %t %v", idx, hit, err)
		}
	}
	if len(ev.cache) != 1 || len(ev.derived) != 3 {
		t.Fatalf("expected one Bollinger and three SMA cache entries, got %d and %d", len(ev.cache), len(ev.derived))
	}
}

func TestNamedSeriesUseOnlyHistoricalMarketValues(t *testing.T) {
	def := semanticsStrategy()
	def.Params = map[string]float64{"fast": 1, "threshold": 100}
	def.Variables = map[string]string{
		"fastLine": "ma($fast)", "baseline": "ma(2)", "gap": "fastLine - baseline",
		"smoothed": "smaOn(gap,2)", "withBook": "spreadPct", "currentBid": "withBook + 1",
		"cost": "entryPrice", "holding": "cost + 10", "eligible": "close > open",
	}
	bars := flatCandles(7, 100)
	bars[1].Close, bars[2].Close, bars[3].Close = 98, 104, 2
	scope, err := newFormulaScope(def)
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{"crossUp(fastLine,baseline)", "crossUp(fastLine,$threshold)", "crossDown(100,fastLine)", "gap[idx-1] == -1 && gap == 3 && smoothed == 1", "emaOn(gap,2) == 1 && last(gap)==3", "len(gap)==3"} {
		ce, err := scope.compile(src)
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		for _, length := range []int{3, 7} {
			hit, err := ce.eval(NewEvaluator(bars[:length], nil), 2)
			if !hit || err != nil {
				t.Fatalf("length=%d %s: %t, %v", length, src, hit, err)
			}
		}
	}
	for _, src := range []string{"crossUp(1,2)", "crossUp(holding,fastLine)", "currentBid[idx-1]>0", "smaOn(eligible,5)>0", "emaOn(cost,10)>0", "eligible[idx]"} {
		if _, err := scope.compileExit(src); err == nil {
			t.Fatalf("accepted %s", src)
		}
	}
	ce, err := scope.compile("!(gap[idx+1]>0)")
	if err != nil {
		t.Fatal(err)
	}
	if v, err := ce.eval(NewEvaluator(bars, nil), 2); v || err == nil {
		t.Fatal("future value exposed")
	}
	def.Variables = map[string]string{"a": "smaOn(b, 2)", "b": "a[idx]"}
	if _, err := Compile(def); err == nil {
		t.Fatal("cycle via series")
	}
}
