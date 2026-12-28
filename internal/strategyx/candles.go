package strategyx

import (
	"fmt"

	"binance-trader/internal/model"
)

// ValidateLiveTimeframe applies only to enabled definitions. Historical backtests
// use exchange candles directly and do not share the minute ring's limit.
func (s *Strategy) ValidateLiveTimeframe() error {
	if s.Enabled && IntervalMinutes(s.Timeframe) > model.MinuteHistoryLimit {
		return fmt.Errorf("%s 仅支持回测，实时行情最多保留 %d 根分钟线", s.Timeframe, model.MinuteHistoryLimit)
	}
	return nil
}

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

// ResampleClosedBefore only emits complete, contiguous buckets. Elapsed time
// alone does not prove that all source minutes reached this process.
func ResampleClosedBefore(candles []model.Candle, targetTf string, nowSec int64) []model.Candle {
	mins := IntervalMinutes(targetTf)
	if mins <= 0 {
		return nil
	}
	bucket := int64(mins) * 60
	out := make([]model.Candle, 0, len(candles)/mins)
	for i := 0; i < len(candles); {
		ts := MarketClosedAt(candles[i].TS, targetTf)
		j := i + 1
		for j < len(candles) && candles[j].TS < ts+bucket {
			j++
		}
		if j-i == mins && (nowSec <= 0 || ts+bucket <= nowSec) {
			bar := candles[i]
			complete := bar.TS == ts
			for k := i + 1; k < j; k++ {
				c := candles[k]
				if c.TS != ts+int64(k-i)*60 {
					complete = false
					break
				}
				bar.High = max(bar.High, c.High)
				bar.Low = min(bar.Low, c.Low)
				bar.Close = c.Close
				bar.Vol += c.Vol
				bar.FromTicks = bar.FromTicks || c.FromTicks
				bar.QuoteVolume += c.QuoteVolume
			}
			if complete {
				out = append(out, bar)
			}
		}
		i = j
	}
	return out
}
