package strategyx

import (
	"fmt"
	"math"
	"sort"
	"unicode"
	"unicode/utf8"

	"binance-trader/internal/model"
)

// ParamDef 指标参数声明（前端据此自动生成参数表单，服务端据此校验）。
type ParamDef struct {
	Name    string   `json:"name"`
	Label   string   `json:"label"`
	Kind    string   `json:"kind"` // int | float
	Default float64  `json:"default"`
	Min     *float64 `json:"min,omitempty"`
	Max     *float64 `json:"max,omitempty"`
}

// IndicatorDef 指标定义：纯序列计算，无 IO。
// Compute 输出与 candles 等长的列序列（每列一个 []float64，预热段填 NaN）；
// 列数与 Outputs 一一对应。LiveOnly 指标不走 Compute，由评估器从 Extra 上下文取值。
type IndicatorDef struct {
	Name      string                                                                  `json:"name"`
	Label     string                                                                  `json:"label"`
	Params    []ParamDef                                                              `json:"params,omitempty"`
	Outputs   []string                                                                `json:"outputs"`
	ExprNames []string                                                                `json:"exprNames,omitempty"` // 与 Outputs 一一对应，历史序列在名称后加 S
	LiveOnly  bool                                                                    `json:"liveOnly,omitempty"`
	Compute   func(candles []model.Candle, p map[string]float64) ([][]float64, error) `json:"-"`
}

var indicatorRegistry = map[string]IndicatorDef{}

const maxIndicatorPeriod = 10000

// RegisterIndicator 注册插件指标（重复注册 panic：属编程错误，需在启动期暴露）。
func RegisterIndicator(d IndicatorDef) {
	if _, dup := indicatorRegistry[d.Name]; dup {
		panic("strategyx: duplicate indicator " + d.Name)
	}
	if len(d.ExprNames) == 0 {
		for _, output := range d.Outputs {
			name := d.Name
			if len(d.Outputs) > 1 {
				head, size := utf8.DecodeRuneInString(output)
				name += string(unicode.ToUpper(head)) + output[size:]
			}
			d.ExprNames = append(d.ExprNames, name)
		}
	}
	if len(d.ExprNames) != len(d.Outputs) {
		panic("strategyx: mismatched formula outputs for " + d.Name)
	}
	for i := range d.Params {
		if d.Params[i].Kind == "int" && d.Params[i].Max == nil {
			d.Params[i].Max = f64p(maxIndicatorPeriod)
		}
	}
	indicatorRegistry[d.Name] = d
}

// ListIndicators 返回已注册指标元数据（按名排序），供前端下拉/表单生成。
func ListIndicators() []IndicatorDef {
	out := make([]IndicatorDef, 0, len(indicatorRegistry))
	for _, d := range indicatorRegistry {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func indicatorDef(name string) (IndicatorDef, bool) {
	d, ok := indicatorRegistry[name]
	return d, ok
}

// resolveParams 以默认值为底合并用户参数并做域校验（编译期调用）。
func (d IndicatorDef) resolveParams(in map[string]ParamValue, stratParams map[string]float64) (map[string]float64, error) {
	out := make(map[string]float64, len(d.Params))
	known := make(map[string]ParamDef, len(d.Params))
	for _, p := range d.Params {
		out[p.Name] = p.Default
		known[p.Name] = p
	}
	for name, pv := range in {
		def, ok := known[name]
		if !ok {
			return nil, fmt.Errorf("indicator %s: unknown param %q", d.Name, name)
		}
		v, err := pv.resolved(stratParams)
		if err != nil {
			return nil, fmt.Errorf("indicator %s param %s: %w", d.Name, name, err)
		}
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, fmt.Errorf("indicator %s param %s must be finite", d.Name, name)
		}
		if def.Kind == "int" && v != math.Trunc(v) {
			return nil, fmt.Errorf("indicator %s param %s must be an integer", d.Name, name)
		}
		if def.Min != nil && v < *def.Min {
			return nil, fmt.Errorf("indicator %s param %s=%v below min %v", d.Name, name, v, *def.Min)
		}
		if def.Max != nil && v > *def.Max {
			return nil, fmt.Errorf("indicator %s param %s=%v above max %v", d.Name, name, v, *def.Max)
		}
		out[name] = v
	}
	return out, nil
}

func outputIndex(d IndicatorDef, output string) (int, error) {
	if output == "" {
		return 0, nil
	}
	for i, o := range d.Outputs {
		if o == output {
			return i, nil
		}
	}
	return 0, fmt.Errorf("indicator %s: unknown output %q (have %v)", d.Name, output, d.Outputs)
}

// ---- 序列工具（与前端 indicators.ts 口径对齐，预热段 NaN） ----

func closesOf(candles []model.Candle) []float64 {
	out := make([]float64, len(candles))
	for i, c := range candles {
		out[i] = c.Close
	}
	return out
}

func nanSeries(n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = math.NaN()
	}
	return out
}

// smaSeries 简单移动平均；不足 period 或窗口内含 NaN 时对应位置为 NaN（NaN 离开窗口后自动恢复，不永久污染累加器）。
func smaSeries(values []float64, period int) []float64 {
	out := nanSeries(len(values))
	if period <= 0 {
		return out
	}
	sum := 0.0
	nanCount := 0
	for i, v := range values {
		if math.IsNaN(v) {
			nanCount++
		} else {
			sum += v
		}
		if i >= period {
			old := values[i-period]
			if math.IsNaN(old) {
				nanCount--
			} else {
				sum -= old
			}
		}
		if i >= period-1 && nanCount == 0 {
			out[i] = sum / float64(period)
		}
	}
	return out
}

// emaSeries 指数移动平均：以首个连续 period 根有效值的均值播种（跳过前导 NaN，供 MACD DEA 等复用），此前 NaN。
func emaSeries(values []float64, period int) []float64 {
	out := nanSeries(len(values))
	if period <= 0 || len(values) < period {
		return out
	}
	k := 2 / (float64(period) + 1)
	sma := smaSeries(values, period)
	seeded := false
	for i := period - 1; i < len(values); i++ {
		if !seeded {
			if !math.IsNaN(sma[i]) {
				out[i] = sma[i]
				seeded = true
			}
			continue
		}
		if math.IsNaN(values[i]) {
			seeded = false
			continue
		}
		out[i] = values[i]*k + out[i-1]*(1-k)
	}
	return out
}

func intParam(p map[string]float64, name string, def int) int {
	v, ok := p[name]
	if !ok {
		return def
	}
	return int(v)
}

func init() {
	// 原始价量（单列 current）。
	priceField := func(get func(model.Candle) float64) func([]model.Candle, map[string]float64) ([][]float64, error) {
		return func(candles []model.Candle, _ map[string]float64) ([][]float64, error) {
			out := make([]float64, len(candles))
			for i, c := range candles {
				out[i] = get(c)
			}
			return [][]float64{out}, nil
		}
	}
	RegisterIndicator(IndicatorDef{Name: "close", Label: "收盘价", Outputs: []string{"value"}, Compute: priceField(func(c model.Candle) float64 { return c.Close })})
	RegisterIndicator(IndicatorDef{Name: "open", Label: "开盘价", Outputs: []string{"value"}, Compute: priceField(func(c model.Candle) float64 { return c.Open })})
	RegisterIndicator(IndicatorDef{Name: "high", Label: "最高价", Outputs: []string{"value"}, Compute: priceField(func(c model.Candle) float64 { return c.High })})
	RegisterIndicator(IndicatorDef{Name: "low", Label: "最低价", Outputs: []string{"value"}, Compute: priceField(func(c model.Candle) float64 { return c.Low })})
	RegisterIndicator(IndicatorDef{Name: "volume", Label: "成交量", Outputs: []string{"value"}, Compute: priceField(func(c model.Candle) float64 { return c.Vol })})

	RegisterIndicator(IndicatorDef{
		Name: "changePct", Label: "涨跌幅%",
		Params:  []ParamDef{{Name: "window", Label: "窗口(K线数)", Kind: "int", Default: 1, Min: f64p(1)}},
		Outputs: []string{"value"},
		Compute: func(candles []model.Candle, p map[string]float64) ([][]float64, error) {
			w := intParam(p, "window", 1)
			cl := closesOf(candles)
			out := nanSeries(len(cl))
			for i := w; i < len(cl); i++ {
				if cl[i-w] > 0 {
					out[i] = (cl[i] - cl[i-w]) / cl[i-w] * 100
				}
			}
			return [][]float64{out}, nil
		},
	})

	for _, def := range []struct {
		name, label string
		fn          func([]float64, int) []float64
	}{
		{"ma", "MA 简单均线", smaSeries},
		{"ema", "EMA 指数均线", emaSeries},
	} {
		def := def
		RegisterIndicator(IndicatorDef{
			Name: def.name, Label: def.label,
			Params:  []ParamDef{{Name: "period", Label: "周期", Kind: "int", Default: 20, Min: f64p(1)}},
			Outputs: []string{"value"},
			Compute: func(candles []model.Candle, p map[string]float64) ([][]float64, error) {
				return [][]float64{def.fn(closesOf(candles), intParam(p, "period", 20))}, nil
			},
		})
	}

	RegisterIndicator(IndicatorDef{
		Name: "macd", Label: "MACD",
		Params: []ParamDef{
			{Name: "fast", Label: "快线周期", Kind: "int", Default: 12, Min: f64p(1)},
			{Name: "slow", Label: "慢线周期", Kind: "int", Default: 26, Min: f64p(1)},
			{Name: "signal", Label: "信号周期", Kind: "int", Default: 9, Min: f64p(1)},
		},
		Outputs: []string{"dif", "dea", "hist"},
		Compute: func(candles []model.Candle, p map[string]float64) ([][]float64, error) {
			cl := closesOf(candles)
			ef := emaSeries(cl, intParam(p, "fast", 12))
			es := emaSeries(cl, intParam(p, "slow", 26))
			dif := nanSeries(len(cl))
			for i := range cl {
				if !math.IsNaN(ef[i]) && !math.IsNaN(es[i]) {
					dif[i] = ef[i] - es[i]
				}
			}
			dea := emaSeries(dif, intParam(p, "signal", 9))
			hist := nanSeries(len(cl))
			for i := range cl {
				if !math.IsNaN(dif[i]) && !math.IsNaN(dea[i]) {
					hist[i] = (dif[i] - dea[i]) * 2 // 与前端口径一致（主流软件为 *1，此处沿用项目既定口径）
				}
			}
			return [][]float64{dif, dea, hist}, nil
		},
	})

	RegisterIndicator(IndicatorDef{
		Name: "rsi", Label: "RSI 相对强弱",
		Params:  []ParamDef{{Name: "period", Label: "周期", Kind: "int", Default: 14, Min: f64p(2)}},
		Outputs: []string{"value"},
		Compute: func(candles []model.Candle, p map[string]float64) ([][]float64, error) {
			period := intParam(p, "period", 14)
			cl := closesOf(candles)
			out := nanSeries(len(cl))
			if len(cl) <= period {
				return [][]float64{out}, nil
			}
			// Wilder 平滑：首 period 根变化取均值播种，其后递推。
			gain, loss := 0.0, 0.0
			for i := 1; i <= period; i++ {
				d := cl[i] - cl[i-1]
				if d > 0 {
					gain += d
				} else {
					loss -= d
				}
			}
			gain /= float64(period)
			loss /= float64(period)
			calc := func() float64 {
				if gain == 0 && loss == 0 {
					return 50
				}
				if loss == 0 {
					return 100
				}
				return 100 - 100/(1+gain/loss)
			}
			out[period] = calc()
			for i := period + 1; i < len(cl); i++ {
				d := cl[i] - cl[i-1]
				g := math.Max(d, 0)
				l := math.Max(-d, 0)
				gain = (gain*float64(period-1) + g) / float64(period)
				loss = (loss*float64(period-1) + l) / float64(period)
				out[i] = calc()
			}
			return [][]float64{out}, nil
		},
	})

	RegisterIndicator(IndicatorDef{
		Name: "kdj", Label: "KDJ",
		Params:  []ParamDef{{Name: "period", Label: "周期", Kind: "int", Default: 9, Min: f64p(1)}},
		Outputs: []string{"k", "d", "j"},
		Compute: func(candles []model.Candle, p map[string]float64) ([][]float64, error) {
			n := intParam(p, "period", 9)
			k := nanSeries(len(candles))
			d := nanSeries(len(candles))
			j := nanSeries(len(candles))
			kk, dd := 50.0, 50.0
			for i := range candles {
				lo := max(i-n+1, 0)
				hh, ll := candles[lo].High, candles[lo].Low
				for x := lo; x <= i; x++ {
					hh = math.Max(hh, candles[x].High)
					ll = math.Min(ll, candles[x].Low)
				}
				rsv := 50.0
				if hh != ll {
					rsv = (candles[i].Close - ll) / (hh - ll) * 100
				}
				kk = (2*kk + rsv) / 3
				dd = (2*dd + kk) / 3
				if i >= n-1 {
					k[i], d[i], j[i] = kk, dd, 3*kk-2*dd
				}
			}
			return [][]float64{k, d, j}, nil
		},
	})

	RegisterIndicator(IndicatorDef{
		Name: "bollinger", Label: "布林带 BOLL",
		Params: []ParamDef{
			{Name: "period", Label: "周期", Kind: "int", Default: 20, Min: f64p(2)},
			{Name: "mult", Label: "标准差倍数", Kind: "float", Default: 2, Min: f64p(0.1)},
		},
		Outputs:   []string{"upper", "mid", "lower"},
		ExprNames: []string{"bollUpper", "bollMid", "bollLower"},
		Compute: func(candles []model.Candle, p map[string]float64) ([][]float64, error) {
			period := intParam(p, "period", 20)
			mult := p["mult"]
			if mult == 0 {
				mult = 2
			}
			cl := closesOf(candles)
			mid := smaSeries(cl, period)
			upper, lower := nanSeries(len(cl)), nanSeries(len(cl))
			for i := range cl {
				if math.IsNaN(mid[i]) {
					continue
				}
				sumSq := 0.0
				for x := i - period + 1; x <= i; x++ {
					d := cl[x] - mid[i]
					sumSq += d * d
				}
				sd := math.Sqrt(sumSq / float64(period))
				upper[i] = mid[i] + mult*sd
				lower[i] = mid[i] - mult*sd
			}
			return [][]float64{upper, mid, lower}, nil
		},
	})

	RegisterIndicator(IndicatorDef{
		Name: "atr", Label: "ATR 平均真实波幅",
		Params:  []ParamDef{{Name: "period", Label: "周期", Kind: "int", Default: 14, Min: f64p(1)}},
		Outputs: []string{"value"},
		Compute: func(candles []model.Candle, p map[string]float64) ([][]float64, error) {
			period := intParam(p, "period", 14)
			out := nanSeries(len(candles))
			if len(candles) == 0 {
				return [][]float64{out}, nil
			}
			tr := make([]float64, len(candles))
			for i, c := range candles {
				if i == 0 {
					tr[i] = c.High - c.Low
				} else {
					pc := candles[i-1].Close
					tr[i] = math.Max(c.High-c.Low, math.Max(math.Abs(c.High-pc), math.Abs(c.Low-pc)))
				}
			}
			seedEnd := min(period, len(candles))
			sum := 0.0
			for i := 0; i < seedEnd; i++ {
				sum += tr[i]
			}
			cur := sum / float64(seedEnd)
			for i := period - 1; i < len(candles) && i >= 0; i++ {
				if i >= period {
					cur = (cur*float64(period-1) + tr[i]) / float64(period)
				}
				out[i] = cur
			}
			return [][]float64{out}, nil
		},
	})

	RegisterIndicator(IndicatorDef{
		Name: "volatility", Label: "区间波动率%",
		Params:  []ParamDef{{Name: "window", Label: "窗口(K线数)", Kind: "int", Default: 15, Min: f64p(1)}},
		Outputs: []string{"value"},
		Compute: func(candles []model.Candle, p map[string]float64) ([][]float64, error) {
			w := intParam(p, "window", 15)
			out := nanSeries(len(candles))
			for i := range candles {
				if i < w-1 {
					continue
				}
				lo := i - w + 1
				hh, ll := candles[lo].High, candles[lo].Low
				for x := lo; x <= i; x++ {
					hh = math.Max(hh, candles[x].High)
					ll = math.Min(ll, candles[x].Low)
				}
				if first := candles[lo].Close; first > 0 {
					out[i] = (hh - ll) / first * 100
				}
			}
			return [][]float64{out}, nil
		},
	})

	RegisterIndicator(IndicatorDef{
		Name: "volumeRatio", Label: "量比",
		Params:  []ParamDef{{Name: "window", Label: "窗口(K线数)", Kind: "int", Default: 60, Min: f64p(1)}},
		Outputs: []string{"value"},
		Compute: func(candles []model.Candle, p map[string]float64) ([][]float64, error) {
			w := intParam(p, "window", 60)
			out := nanSeries(len(candles))
			for i := range candles {
				lo := max(i-w+1, 0)
				sum := 0.0
				for x := lo; x <= i; x++ {
					sum += candles[x].Vol
				}
				avg := sum / float64(i-lo+1)
				if avg > 0 {
					out[i] = candles[i].Vol / avg
				}
			}
			return [][]float64{out}, nil
		},
	})

	RegisterIndicator(IndicatorDef{
		Name: "highest", Label: "区间最高价",
		Params:  []ParamDef{{Name: "window", Label: "窗口(K线数)", Kind: "int", Default: 20, Min: f64p(1)}},
		Outputs: []string{"value"},
		Compute: windowExtreme(candlesMaxHigh, "window"),
	})
	RegisterIndicator(IndicatorDef{
		Name: "lowest", Label: "区间最低价",
		Params:  []ParamDef{{Name: "window", Label: "窗口(K线数)", Kind: "int", Default: 20, Min: f64p(1)}},
		Outputs: []string{"value"},
		Compute: windowExtreme(candlesMinLow, "window"),
	})
	RegisterIndicator(IndicatorDef{
		Name: "drawdownFromPeak", Label: "距窗口高点回撤%",
		Params:  []ParamDef{{Name: "window", Label: "窗口(K线数)", Kind: "int", Default: 20, Min: f64p(1)}},
		Outputs: []string{"value"},
		Compute: func(candles []model.Candle, p map[string]float64) ([][]float64, error) {
			w := intParam(p, "window", 20)
			out := nanSeries(len(candles))
			for i := range candles {
				lo := max(i-w+1, 0)
				hh := candles[lo].High
				for x := lo; x <= i; x++ {
					hh = math.Max(hh, candles[x].High)
				}
				if hh > 0 {
					out[i] = (candles[i].Close - hh) / hh * 100
				}
			}
			return [][]float64{out}, nil
		},
	})

	RegisterIndicator(IndicatorDef{
		Name: "volMA", Label: "成交量均线",
		Params:  []ParamDef{{Name: "period", Label: "周期", Kind: "int", Default: 20, Min: f64p(1)}},
		Outputs: []string{"value"},
		Compute: func(candles []model.Candle, p map[string]float64) ([][]float64, error) {
			vols := make([]float64, len(candles))
			for i, c := range candles {
				vols[i] = c.Vol
			}
			return [][]float64{smaSeries(vols, intParam(p, "period", 20))}, nil
		},
	})

	RegisterIndicator(IndicatorDef{
		Name: "atrEma", Label: "ATR 指数平滑（嵌套）",
		Params: []ParamDef{
			{Name: "atrPeriod", Label: "ATR周期", Kind: "int", Default: 14, Min: f64p(1)},
			{Name: "emaPeriod", Label: "EMA周期", Kind: "int", Default: 10, Min: f64p(1)},
		},
		Outputs: []string{"value"},
		Compute: func(candles []model.Candle, p map[string]float64) ([][]float64, error) {
			atrDef, _ := indicatorDef("atr")
			atrSer, err := atrDef.Compute(candles, map[string]float64{"period": float64(intParam(p, "atrPeriod", 14))})
			if err != nil || len(atrSer) == 0 {
				return [][]float64{nanSeries(len(candles))}, err
			}
			return [][]float64{emaSeries(atrSer[0], intParam(p, "emaPeriod", 10))}, nil
		},
	})

	// 实时行情快照在模拟和实盘中按可用字段注入。历史回测没有对应值时返回未知。
	RegisterIndicator(IndicatorDef{Name: "spreadPct", Label: "价差%（实时快照）", Outputs: []string{"value"}, LiveOnly: true})
	RegisterIndicator(IndicatorDef{Name: "quoteVolume24h", Label: "24h成交额（实时快照）", Outputs: []string{"value"}, LiveOnly: true})
	RegisterIndicator(IndicatorDef{Name: "change24hPct", Label: "24h涨跌幅%（实时快照）", Outputs: []string{"value"}, LiveOnly: true})
}

func candlesMaxHigh(c []model.Candle) float64 {
	m := c[0].High
	for _, x := range c[1:] {
		m = math.Max(m, x.High)
	}
	return m
}

func candlesMinLow(c []model.Candle) float64 {
	m := c[0].Low
	for _, x := range c[1:] {
		m = math.Min(m, x.Low)
	}
	return m
}

func windowExtreme(agg func([]model.Candle) float64, param string) func([]model.Candle, map[string]float64) ([][]float64, error) {
	return func(candles []model.Candle, p map[string]float64) ([][]float64, error) {
		w := intParam(p, param, 20)
		out := nanSeries(len(candles))
		for i := range candles {
			lo := max(i-w+1, 0)
			out[i] = agg(candles[lo : i+1])
		}
		return [][]float64{out}, nil
	}
}

func f64p(v float64) *float64 { return &v }
