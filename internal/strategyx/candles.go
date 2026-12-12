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

// Resample 把 1m K 线按目标周期重采样。
// 若输入末尾的桶尚未走完一个完整目标周期（即末根 1m 桶不是该目标周期的最后一分钟），
// 则丢弃该未收盘尾桶；若末根 1m 桶恰好收满该目标周期，则予以保留，避免实盘无谓延迟 1 分钟。
func Resample(candles []model.Candle, targetTf string) []model.Candle {
	return ResampleClosedBefore(candles, targetTf, 0)
}

// ResampleClosedBefore 把 1m K 线按目标周期重采样，只保留已收盘的桶：
// 若 nowSec > 0（实盘当前时刻），凡 bucketTS + bucketSec <= nowSec 的桶均视为已收盘；
// 否则按末根源 K 线判断：仅当 (lastSrcTS + 60) % bucketSec == 0 时认为末桶已收满。
func ResampleClosedBefore(candles []model.Candle, targetTf string, nowSec int64) []model.Candle {
	mins := IntervalMinutes(targetTf)
	if mins <= 1 || mins == 0 || len(candles) == 0 {
		return candles
	}
	bucketSec := int64(mins) * 60
	out := make([]model.Candle, 0, len(candles)/mins+1)
	var lastSrcTS int64
	for _, c := range candles {
		lastSrcTS = c.TS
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
	if len(out) > 0 {
		lastBucket := out[len(out)-1].TS
		closed := false
		if nowSec > 0 {
			closed = lastBucket+bucketSec <= nowSec
		} else {
			closed = (lastSrcTS+60)%bucketSec == 0
		}
		if !closed {
			out = out[:len(out)-1]
		}
	}
	return out
}
