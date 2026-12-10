package api

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"binance-trader/internal/execution"
	"binance-trader/internal/model"
)

// balanceCache 实盘余额短周期缓存（避免状态接口每次打交易所账户接口）。
type balanceCache struct {
	mu sync.Mutex
	v  float64
	at time.Time
}

func (b *balanceCache) balance(ctx context.Context, broker execution.Broker, fallback func() float64) float64 {
	if broker != nil && broker.Mode() == "live" {
		b.mu.Lock()
		if time.Since(b.at) < 15*time.Second && b.v > 0 {
			v := b.v
			b.mu.Unlock()
			return v
		}
		b.mu.Unlock()
		if v, err := broker.BalanceUSDT(ctx); err == nil && v > 0 {
			b.mu.Lock()
			b.v = v
			b.at = time.Now()
			b.mu.Unlock()
			return v
		}
	}
	return fallback()
}

// weightUsedVal/weightLimitVal 由组合根经 SetWeightFuncs 注入（原子值，避免并发读写竞态）。
var weightUsedVal atomic.Value  // func() int
var weightLimitVal atomic.Value // func() int

func SetWeightFuncs(used, limit func() int) {
	weightUsedVal.Store(used)
	weightLimitVal.Store(limit)
}

// Status 组装全局状态投影（前端 Header 与 WS status 消息同源）。
func (s *Server) Status(ctx context.Context) model.Status {
	cfg := s.cfg.Get()
	weightUsed, weightLimit := 0, cfg.Binance.WeightLimitPerMin
	if v := weightUsedVal.Load(); v != nil {
		weightUsed = v.(func() int)()
	}
	if v := weightLimitVal.Load(); v != nil {
		weightLimit = v.(func() int)()
	}
	execMode := cfg.Execution.Mode
	if s.broker != nil {
		execMode = s.broker.Mode()
	}
	return model.Status{
		Running: true, Halted: s.mgr.Halted(),
		FeedMode: s.FeedMode.Load().(string), FeedStatus: s.FeedStatus.Load().(string),
		LastTickAgeMs: s.engine.LastTickAge().Milliseconds(), WeightPerMin: weightUsed, WeightLimit: weightLimit,
		BalanceUSDT: s.bal.balance(ctx, s.broker, s.mgr.Cash), EquityUSDT: s.mgr.Equity(),
		DailyPnL: s.mgr.DailyPnL(), DailyLossLimit: cfg.Risk.DailyLossLimitUSDT,
		OpenPositions: len(s.mgr.Positions()), Monitored: len(s.engine.Metas()),
		Universe: cfg.Market.Universe, ExecMode: execMode,
		ConfigVersion: s.cfg.Version(), TS: time.Now(),
	}
}
