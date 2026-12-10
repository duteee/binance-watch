package market

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"binance-trader/internal/model"
)

// SeedHistory 用币安真实 1m K 线回填最近 65 分钟点位，使 5m/15m 涨跌幅与量比
// 在启动后立即基于真实历史计算，而不是等实时窗口自然长满。已有实时点位的币种跳过。
// 并发上限 8 且受权重追踪器约束（每币种约权重 1-2）。
func (f *BinanceFeed) SeedHistory(ctx context.Context, engine *Engine, symbols []string) int {
	path := "/api/v3/klines"
	if f.getCfg().Market.Universe == "futures" {
		path = "/fapi/v1/klines"
	}
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	var mu sync.Mutex
	seeded := 0
	for _, sym := range symbols {
		if engine.PointCount(sym) > 0 {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(sym string) {
			defer wg.Done()
			defer func() { <-sem }()
			for i := 0; i < 24 && ctx.Err() == nil; i++ {
				if f.wt.Allow(2, true) {
					break
				}
				time.Sleep(500 * time.Millisecond)
			}
			reqPath := fmt.Sprintf("%s?symbol=%s&interval=1m&limit=65", path, sym)
			var rows [][]any
			if err := f.getJSON(ctx, reqPath, 2, true, &rows); err != nil {
				slog.Debug("seed klines failed", "symbol", sym, "err", err)
				return
			}
			n := 0
			for _, row := range rows {
				if len(row) < 6 {
					continue
				}
				otF, ok1 := row[0].(float64)
				closeS, ok2 := row[4].(string)
				volS, ok3 := row[5].(string)
				if !ok1 || !ok2 || !ok3 {
					continue
				}
				px := parseF(closeS)
				if px <= 0 {
					continue
				}
				ts := time.UnixMilli(int64(otF)).Add(time.Minute)
				if ts.After(time.Now()) {
					continue // 未走完的当前分钟不回填，避免未来时间戳点位
				}
				engine.SeedPoint(sym, model.Point{TS: ts, Price: px, Vol: parseF(volS)})
				n++
			}
			if n > 0 {
				mu.Lock()
				seeded++
				mu.Unlock()
			}
		}(sym)
	}
	wg.Wait()
	slog.Info("seed history done", "seededSymbols", seeded, "requested", len(symbols))
	return seeded
}
