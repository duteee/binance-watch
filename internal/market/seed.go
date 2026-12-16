package market

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"binance-trader/internal/model"
)

// SeedHistory 用币安真实 1m K 线回填最近 65 分钟点位，使 5m/15m 涨跌幅与量比
// 在启动后立即基于真实历史计算。历史跨度超过 55 分钟的币种视为已回填而跳过；
// 新入池或序列被重建的币种必回填。并发上限 8，单币种权重等待见下。
// 行解析直接复用 Klines（同一端点同一形态），回填点取 K 线收盘价、时间戳为分钟末。
func (f *BinanceFeed) SeedHistory(ctx context.Context, engine interface {
	HistorySpanSeconds(string) int64
	SeedCandle(string, model.Candle)
	SeedPoint(string, model.Point)
}, symbols []string) int {
	const seedWorkers = 8
	// 长窗口（>70min 且非 24h 整窗）需 1m K 线缓冲回填（24h 窗走 ticker 元数据，不依赖缓冲）。
	needLong := f.getCfg().VolatilityWindow() > longWindowThreshold
	for _, w := range f.getCfg().ScannerWindows() {
		if w > longWindowThreshold && w != 24*time.Hour {
			needLong = true
		}
	}
	sem := make(chan struct{}, seedWorkers)
	var wg sync.WaitGroup
	var seeded atomic.Int64
	for _, sym := range symbols {
		if engine.HistorySpanSeconds(sym) > 55*60 {
			continue
		}
		select {
		case <-ctx.Done():
			wg.Wait()
			slog.Info("seed history done", "seededSymbols", seeded.Load(), "requested", len(symbols))
			return int(seeded.Load())
		case sem <- struct{}{}:
		}
		wg.Add(1)
		go func(sym string) {
			defer wg.Done()
			defer func() { <-sem }()
			waitWeight := func() bool {
				for i := 0; i < 24 && ctx.Err() == nil; i++ {
					if f.wt.Allow(2, true) {
						return true
					}
					select {
					case <-ctx.Done():
						return false
					case <-time.After(500 * time.Millisecond):
					}
				}
				return f.wt.Allow(2, true)
			}
			// 权重预算不足时短暂等待（ctx 可取消），避免即刻被拒后直接放弃该币种。
			waitWeight()
			candles, err := f.Klines(ctx, sym, "1m", 500, 0)
			if err != nil {
				slog.Debug("seed klines failed", "symbol", sym, "err", err)
				return
			}
			now := time.Now()
			cutoff := now.Add(-70 * time.Minute)
			n := 0
			for _, c := range candles {
				// Klines 的 TS 是分钟开盘时间；回填点落在分钟末，与实时采样语义一致。
				ts := time.Unix(c.TS, 0).Add(time.Minute)
				if c.Close <= 0 || ts.After(now) {
					continue // 未走完的当前分钟不回填，避免未来时间戳点位
				}
				engine.SeedCandle(sym, c)
				if !ts.Before(cutoff) {
					engine.SeedPoint(sym, model.Point{TS: ts, Price: c.Close, Vol: c.Vol})
					n++
				}
			}
			if n > 0 {
				seeded.Add(1)
			}
			// 长窗口回填：拉最近 1500 根 1m K 线灌入 barRing（分页：1000 + 更早 500）。
			if needLong && ctx.Err() == nil && waitWeight() {
				if page1, err := f.Klines(ctx, sym, "1m", 1000, 0); err == nil {
					if len(page1) == 1000 && waitWeight() {
						if page2, err2 := f.Klines(ctx, sym, "1m", 500, page1[0].TS*1000-1); err2 == nil {
							for _, c := range page2 {
								engine.SeedCandle(sym, c)
							}
						}
					}
					for _, c := range page1 {
						engine.SeedCandle(sym, c)
					}
				} else {
					slog.Debug("seed long bars failed", "symbol", sym, "err", err)
				}
			}
		}(sym)
	}
	wg.Wait()
	slog.Info("seed history done", "seededSymbols", seeded.Load(), "requested", len(symbols))
	return int(seeded.Load())
}
