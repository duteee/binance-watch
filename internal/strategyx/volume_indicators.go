package strategyx

import (
	"math"

	"binance-trader/internal/model"
)

func init() {
	period := func(n, min float64) ParamDef {
		return ParamDef{Name: "period", Label: "周期", Kind: "int", Default: n, Min: f64p(min)}
	}
	for _, d := range []IndicatorDef{
		{Name: "vwap", Label: "VWAP 滚动成交量加权均价", Params: []ParamDef{period(20, 1)}, Compute: volumeWeighted},
		{Name: "mfi", Label: "MFI 资金流量指数", Params: []ParamDef{period(14, 1)}, Compute: moneyFlow},
		{Name: "obv", Label: "OBV 能量潮（可见历史起点为零）", Compute: onBalanceVolume},
		{Name: "roc", Label: "ROC 价格变动率 %", Params: []ParamDef{period(12, 1)}, Compute: func(c []model.Candle, p map[string]float64) ([][]float64, error) {
			return indicatorRegistry["changePct"].Compute(c, map[string]float64{"window": float64(intParam(p, "period", 12))})
		}},
		{Name: "stddev", Label: "收盘价总体标准差", Params: []ParamDef{period(20, 2)}, Compute: dispersion(false)},
		{Name: "bollWidth", Label: "布林带宽 %", Params: []ParamDef{period(20, 2), {Name: "mult", Label: "标准差倍数", Kind: "float", Default: 2, Min: f64p(.1)}}, Compute: dispersion(true)},
	} {
		d.Outputs = []string{"value"}
		RegisterIndicator(d)
	}
}

func typicalPrice(c model.Candle) float64 {
	if c.High <= 0 || c.Low <= 0 || c.Close <= 0 || c.High < c.Low || !formulaFinite(c.High+c.Low+c.Close) {
		return math.NaN()
	}
	return (c.High + c.Low + c.Close) / 3
}

func volumeWeighted(c []model.Candle, p map[string]float64) ([][]float64, error) {
	n := intParam(p, "period", 20)
	out := nanSeries(len(c))
	var value, volume float64
	var valid, nonzero int
	for i, b := range c {
		price := typicalPrice(b)
		if !formulaFinite(price) || !formulaFinite(b.Vol) || b.Vol < 0 {
			valid, nonzero, value, volume = 0, 0, 0, 0
			continue
		}
		if valid >= n {
			old := c[i-n]
			value -= typicalPrice(old) * old.Vol
			volume -= old.Vol
			if old.Vol > 0 {
				nonzero--
			}
			// Fractional quantities do not necessarily subtract back to zero.
			if nonzero == 0 {
				value, volume = 0, 0
			}
		}
		valid++
		if b.Vol > 0 {
			nonzero++
		}
		value += price * b.Vol
		volume += b.Vol
		if valid >= n && nonzero > 0 && volume > 0 {
			out[i] = value / volume
		}
	}
	return [][]float64{out}, nil
}

func moneyFlow(c []model.Candle, p map[string]float64) ([][]float64, error) {
	n := intParam(p, "period", 14)
	out := nanSeries(len(c))
	var up, down float64
	var valid, nonzero, gains, losses int
	apply := func(i int, price, previous float64, sign int) {
		if c[i].Vol == 0 {
			return
		}
		v := float64(sign) * c[i].Vol
		nonzero += sign
		if price > previous {
			gains += sign
			up += price * v
			if gains == 0 {
				up = 0
			}
		} else if price < previous {
			losses += sign
			down += price * v
			if losses == 0 {
				down = 0
			}
		}
	}
	for i := 1; i < len(c); i++ {
		price, previous := typicalPrice(c[i]), typicalPrice(c[i-1])
		if !formulaFinite(price) || !formulaFinite(previous) || !formulaFinite(c[i].Vol) || c[i].Vol < 0 {
			valid, nonzero, gains, losses = 0, 0, 0, 0
			up, down = 0, 0
			continue
		}
		if valid >= n {
			apply(i-n, typicalPrice(c[i-n]), typicalPrice(c[i-n-1]), -1)
		}
		apply(i, price, previous, 1)
		valid++
		if valid >= n && nonzero > 0 {
			out[i] = 50
			if up+down > 0 {
				out[i] = min(100, max(0, 100*up/(up+down)))
			}
		}
	}
	return [][]float64{out}, nil
}

func onBalanceVolume(c []model.Candle, _ map[string]float64) ([][]float64, error) {
	out := nanSeries(len(c))
	for i, b := range c {
		if b.Close <= 0 || !formulaFinite(b.Close) || b.Vol < 0 || !formulaFinite(b.Vol) {
			continue
		}
		if i == 0 || math.IsNaN(out[i-1]) {
			out[i] = 0
			continue
		}
		out[i] = out[i-1]
		if b.Close > c[i-1].Close {
			out[i] += b.Vol
		} else if b.Close < c[i-1].Close {
			out[i] -= b.Vol
		}
	}
	return [][]float64{out}, nil
}

// 滚动更新均值与离差平方和，避免大价格、小波动时平方差相消。
func dispersion(width bool) func([]model.Candle, map[string]float64) ([][]float64, error) {
	return func(c []model.Candle, p map[string]float64) ([][]float64, error) {
		n := intParam(p, "period", 20)
		mult := p["mult"]
		if mult == 0 {
			mult = 2
		}
		out := nanSeries(len(c))
		var mean, m2 float64
		var count int
		for i, b := range c {
			if b.Close <= 0 || !formulaFinite(b.Close) {
				count, mean, m2 = 0, 0, 0
				continue
			}
			if count == n {
				old := c[i-n].Close
				count--
				d := old - mean
				mean -= d / float64(count)
				m2 -= d * (old - mean)
			}
			count++
			d := b.Close - mean
			mean += d / float64(count)
			m2 += d * (b.Close - mean)
			if count == n {
				out[i] = math.Sqrt(max(0, m2) / float64(n))
				if width {
					out[i] *= 200 * mult / mean
				}
			}
		}
		return [][]float64{out}, nil
	}
}
