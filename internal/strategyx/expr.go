package strategyx

import (
	"fmt"
	"math"

	"github.com/expr-lang/expr"
)

// 表达式模式：条件写成字符串，例：
//
//	crossUp(maS(5), maS(20)) && changePct(1) >= 3 && volumeRatio(60) > 2
//
// 变量：idx/i（当前bar下标）、close/open/high/low/volume、prevClose，外加 Extra 快照
// 变量（spreadPct 等实盘上下文）。指标函数默认返回当前 bar 的标量值（ma(5)）；
// 带 S 后缀的变体（maS(5)）返回整列序列，供 crossUp/crossDown 与 [idx] 索引使用。
// 无 IO/无反射面，编译期校验函数名。
type exprHolder struct {
	ev  *Evaluator
	idx int
}

func defaultExprEnv() map[string]any {
	return map[string]any{
		"idx": 0, "i": 0,
		"open": 0.0, "high": 0.0, "low": 0.0, "close": 0.0, "volume": 0.0,
		"prevClose": 0.0,
		"spreadPct": 0.0, "quoteVolume24h": 0.0, "change24hPct": 0.0,
	}
}

func compileExprStr(src string) (*compiledExpr, error) {
	h := &exprHolder{}
	opts := append([]expr.Option{expr.Env(defaultExprEnv())}, h.options()...)
	prog, err := expr.Compile(src, opts...)
	if err != nil {
		return nil, err
	}
	return &compiledExpr{prog: prog, holder: h, src: src}, nil
}

func (ce *compiledExpr) eval(ev *Evaluator, idx int) (bool, error) {
	ce.mu.Lock()
	defer ce.mu.Unlock()
	ce.holder.ev = ev
	ce.holder.idx = idx
	if idx < 0 || idx >= len(ev.Candles) {
		return false, nil
	}
	c := ev.Candles[idx]
	env := map[string]any{
		"idx": idx, "i": idx,
		"open": c.Open, "high": c.High, "low": c.Low, "close": c.Close, "volume": c.Vol,
		"prevClose": c.Open,
		"spreadPct": math.NaN(), "quoteVolume24h": math.NaN(), "change24hPct": math.NaN(),
	}
	if idx > 0 {
		env["prevClose"] = ev.Candles[idx-1].Close
	}
	for k, v := range ev.Extra {
		env[k] = v
	}
	out, err := expr.Run(ce.prog, env)
	if err != nil {
		return false, err
	}
	b, ok := out.(bool)
	if !ok {
		return false, fmt.Errorf("expression must return bool, got %T", out)
	}
	return b, nil
}

// ---- 闭包函数集（经持有器读当前评估器） ----

func (h *exprHolder) seriesFunc(indicator string, paramNames []string, outIdx int) func(...any) (any, error) {
	return func(args ...any) (any, error) {
		if h.ev == nil {
			return nil, fmt.Errorf("expr evaluator not bound")
		}
		params := map[string]float64{}
		for i, name := range paramNames {
			if i < len(args) {
				v, err := toFloat(args[i])
				if err != nil {
					return nil, err
				}
				params[name] = v
			}
		}
		ser, _, err := h.ev.series(indicator, withDefaults(indicator, params))
		if err != nil {
			return nil, err
		}
		if outIdx >= len(ser) {
			return nil, fmt.Errorf("indicator %s output %d unavailable", indicator, outIdx)
		}
		return ser[outIdx], nil
	}
}

func withDefaults(indicator string, params map[string]float64) map[string]float64 {
	def, ok := indicatorDef(indicator)
	if !ok {
		return params
	}
	out := make(map[string]float64, len(def.Params))
	for _, p := range def.Params {
		out[p.Name] = p.Default
	}
	for k, v := range params {
		out[k] = v
	}
	return out
}

func toFloat(v any) (float64, error) {
	switch t := v.(type) {
	case float64:
		return t, nil
	case int:
		return float64(t), nil
	case int64:
		return float64(t), nil
	}
	return 0, fmt.Errorf("expected number, got %T", v)
}

func (h *exprHolder) options() []expr.Option {
	cross := func(up bool) func(...any) (any, error) {
		return func(args ...any) (any, error) {
			if len(args) != 2 {
				return nil, fmt.Errorf("crossUp/crossDown expect 2 series args")
			}
			a, ok1 := args[0].([]float64)
			b, ok2 := args[1].([]float64)
			if !ok1 || !ok2 || h.idx <= 0 || h.idx >= len(a) || h.idx >= len(b) {
				return false, nil
			}
			if up {
				return a[h.idx-1] <= b[h.idx-1] && a[h.idx] > b[h.idx], nil
			}
			return a[h.idx-1] >= b[h.idx-1] && a[h.idx] < b[h.idx], nil
		}
	}
	// 标量版（默认，取当前 bar 值）+ S 后缀序列版（供 crossUp 与索引）成对注册。
	type indSpec struct {
		name, indicator string
		params          []string
		outIdx          int
	}
	specs := []indSpec{
		{"ma", "ma", []string{"period"}, 0},
		{"ema", "ema", []string{"period"}, 0},
		{"rsi", "rsi", []string{"period"}, 0},
		{"atr", "atr", []string{"period"}, 0},
		{"macdDif", "macd", []string{"fast", "slow", "signal"}, 0},
		{"macdDea", "macd", []string{"fast", "slow", "signal"}, 1},
		{"macdHist", "macd", []string{"fast", "slow", "signal"}, 2},
		{"kdjK", "kdj", []string{"period"}, 0},
		{"kdjD", "kdj", []string{"period"}, 1},
		{"kdjJ", "kdj", []string{"period"}, 2},
		{"bollUpper", "bollinger", []string{"period", "mult"}, 0},
		{"bollMid", "bollinger", []string{"period", "mult"}, 1},
		{"bollLower", "bollinger", []string{"period", "mult"}, 2},
		{"changePct", "changePct", []string{"window"}, 0},
		{"highest", "highest", []string{"window"}, 0},
		{"lowest", "lowest", []string{"window"}, 0},
		{"volatility", "volatility", []string{"window"}, 0},
		{"volumeRatio", "volumeRatio", []string{"window"}, 0},
	}
	opts := make([]expr.Option, 0, len(specs)*2+9)
	for _, sp := range specs {
		seriesFn := h.seriesFunc(sp.indicator, sp.params, sp.outIdx)
		opts = append(opts,
			expr.Function(sp.name, h.scalarOf(seriesFn)),
			expr.Function(sp.name+"S", seriesFn),
		)
	}
	volSeries := h.seriesFunc("volume", nil, 0)
	volMASeries := func(args ...any) (any, error) {
		period := 20
		if len(args) > 0 {
			v, err := toFloat(args[0])
			if err != nil {
				return nil, err
			}
			period = int(v)
		}
		if h.ev == nil {
			return nil, fmt.Errorf("expr evaluator not bound")
		}
		ser, _, err := h.ev.series("volume", nil)
		if err != nil {
			return nil, err
		}
		if len(ser) == 0 {
			return nil, fmt.Errorf("empty volume series")
		}
		return smaSeries(ser[0], period), nil
	}
	nestedSeries := func(fn func([]float64, int) []float64) func(...any) (any, error) {
		return func(args ...any) (any, error) {
			if len(args) != 2 {
				return nil, fmt.Errorf("smaOn/emaOn expect (series, period)")
			}
			ser, ok := args[0].([]float64)
			if !ok {
				return nil, fmt.Errorf("first arg must be series ([]float64), got %T", args[0])
			}
			p, err := toFloat(args[1])
			if err != nil || int(p) < 1 {
				return nil, fmt.Errorf("period must be >= 1")
			}
			return fn(ser, int(p)), nil
		}
	}
	opts = append(opts,
		expr.Function("sma", h.scalarOf(h.seriesFunc("ma", []string{"period"}, 0))),
		expr.Function("volumeS", volSeries),
		expr.Function("volMA", h.scalarOf(volMASeries)),
		expr.Function("volMAS", volMASeries),
		expr.Function("smaOn", h.scalarOf(nestedSeries(smaSeries))),
		expr.Function("smaOnS", nestedSeries(smaSeries)),
		expr.Function("emaOn", h.scalarOf(nestedSeries(emaSeries))),
		expr.Function("emaOnS", nestedSeries(emaSeries)),
		expr.Function("crossUp", cross(true)),
		expr.Function("crossDown", cross(false)),
	)
	return opts
}

// scalarOf 将序列函数包装为「当前 bar 标量」函数（越界/预热 NaN 透传，比较自然为假）。
func (h *exprHolder) scalarOf(seriesFn func(...any) (any, error)) func(...any) (any, error) {
	return func(args ...any) (any, error) {
		v, err := seriesFn(args...)
		if err != nil {
			return nil, err
		}
		ser, ok := v.([]float64)
		if !ok || h.idx < 0 || h.idx >= len(ser) {
			return math.NaN(), nil
		}
		return ser[h.idx], nil
	}
}
