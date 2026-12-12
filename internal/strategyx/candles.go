package strategyx

import "binance-trader/internal/model"

// IntervalMinutes 时间周期对应的分钟数（不支持返回 0）。
func IntervalMinutes(tf string) int {
	switch tf {
	case "1m":
		return 1
	case "3m":
		return 3
	case "5m":
		return 5
	case "15m":
		return 15
	case "30m":
		return 30
	case "1h":
		return 60
	case "2h":
		return 120
	case "4h":
		return 240
	case "6h":
		return 360
	case "12h":
		return 720
	case "1d":
		return 1440
	case "1w":
		return 10080
	}
	return 0
}

// Resample 把 1m K 线按目标周期重采样（不足一个完整桶的尾桶丢弃，调用方以此获得
// 仅含已收盘 bar 的序列）。源周期非 1m 或目标 ≤ 源周期时原样返回，
// 目标为 1m 的倍数关系最常见（5m/15m/1h）。
func Resample(candles []model.Candle, targetTf string) []model.Candle {
	mins := IntervalMinutes(targetTf)
	if mins <= 1 || mins == 0 {
		return candles
	}
	bucketSec := int64(mins) * 60
	out := make([]model.Candle, 0, len(candles)/mins+1)
	for _, c := range candles {
		ts := c.TS / bucketSec * bucketSec
		if len(out) == 0 || out[len(out)-1].TS != ts {
			out = append(out, model.Candle{TS: ts, Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Vol: c.Vol})
			continue
		}
		last := &out[len(out)-1]
		last.Close = c.Close
		if c.High > last.High {
			last.High = c.High
		}
		if c.Low < last.Low {
			last.Low = c.Low
		}
		last.Vol += c.Vol
	}
	// 丢弃尾桶：是否为完整桶看它与上一根源 bar 的间隔——源序列尾根为当前进行中桶，
	// 该桶未收盘不可用于判定。保守丢弃最后一个桶（实盘语义；回测使用完整历史
	// 数据时该桶实际已收盘，丢一根尾巴的影响可忽略，由调用方决定传参）。
	if len(out) > 0 {
		out = out[:len(out)-1]
	}
	return out
}
