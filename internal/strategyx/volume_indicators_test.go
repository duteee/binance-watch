package strategyx

import (
	"math"
	"testing"
)

func TestVolumeIndicatorsAndWarmup(t *testing.T) {
	bars := flatCandles(5, 10)
	for i, x := range []float64{10, 12, 10, 14, 14} {
		bars[i].High, bars[i].Low, bars[i].Close, bars[i].Vol = x+1, x-1, x, float64(i+1)
	}
	ev := NewEvaluator(bars, nil)
	for _, tc := range []struct {
		name   string
		warmup int
		want   float64
	}{
		{"vwap", 1, 54. / 5}, {"roc", 2, 0}, {"stddev", 1, 1}, {"bollWidth", 1, 400. / 11},
		{"obv", 0, -1}, {"mfi", 2, 100 * 24. / 54},
	} {
		p := map[string]float64{"period": 2}
		if tc.name == "obv" {
			p = nil
		}
		if tc.warmup > 0 {
			if _, ok := ev.valueAt(tc.name, p, 0, tc.warmup-1); ok {
				t.Errorf("%s insufficient history", tc.name)
			}
		}
		got, ok := ev.valueAt(tc.name, p, 0, 2)
		if !ok || math.Abs(got-tc.want) > 1e-8 {
			t.Errorf("%s got %v want %v", tc.name, got, tc.want)
		}
	}
	expr, err := compileExprStr("mfi(2) > 40 && vwap(2) > close && roc(2) == changePct(2) && stddev(2) == 1 && obv == -1 && bollWidth(2,2) > 30")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := expr.eval(ev, 2); !ok || err != nil {
		t.Fatal(err)
	}
	d := surgeStrategy()
	d.Variables = map[string]string{"obv": "1", "price": "2"}
	d.EntryRules[0].When = nil
	d.EntryRules[0].WhenExpr = "obv==1 && obv()==-1 && price==2"
	compiled, err := Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := compiled.Entry[0].Expr.eval(ev, 2); !ok || err != nil {
		t.Fatal("old name collision", err)
	}
}

func TestVolumeIndicatorsMissingInputs(t *testing.T) {
	bars := flatCandles(5, 10)
	for i := range bars {
		bars[i].Vol = 0
	}
	ev := NewEvaluator(bars, nil)
	for _, src := range []string{"!(vwap(2)>0)", "mfi(2)!=0"} {
		expr, err := compileExprStr(src)
		if err != nil {
			t.Fatal(err)
		}
		if hit, err := expr.eval(ev, 3); hit || err == nil {
			t.Fatal(src)
		}
	}
}

func TestVolumeWindowsForgetExpiredFractions(t *testing.T) {
	bars := flatCandles(6, 10)
	for i, vol := range []float64{0, .1, .2, 0, 0, .25} {
		bars[i].Vol = vol
	}
	ev := NewEvaluator(bars, nil)
	for name, want := range map[string]float64{"vwap": 10, "mfi": 50} {
		params := map[string]float64{"period": 2}
		if got, ok := ev.valueAt(name, params, 0, 4); ok {
			t.Errorf("%s reported %v for a zero-volume window", name, got)
		}
		if got, ok := ev.valueAt(name, params, 0, 5); !ok || math.Abs(got-want) > 1e-12 {
			t.Errorf("%s failed to recover after a zero-volume window: %v", name, got)
		}
	}
}
