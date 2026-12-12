package api

import (
	"context"
	"sync"
	"time"

	"binance-trader/internal/execution"
	"binance-trader/internal/model"
)

// balanceCache 实盘余额短周期缓存（避免状态接口每次打交易所账户接口）。
// 取数全程持锁形成 singleflight 式合并：缓存过期瞬间并发的多个 Status 调用
// 只发出一次真实请求，其余等待后直接命中新值（旧实现解锁取数会惊群重复请求）。
type balanceCache struct {
	mu sync.Mutex
	v  float64
	at time.Time
}

func (b *balanceCache) balance(ctx context.Context, broker execution.Broker, fallback func() float64) float64 {
	if broker == nil || broker.Mode() != "live" {
		return fallback()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if time.Since(b.at) < 15*time.Second && b.v > 0 {
		return b.v
	}
	if v, err := broker.BalanceUSDT(ctx); err == nil && v > 0 {
		b.v = v
		b.at = time.Now()
		return v
	}
	return fallback()
}

// Status 组装全局状态投影（前端 Header 与 WS status 消息同源）。
func (s *Server) Status(ctx context.Context) model.Status {
	cfg := s.cfg.Get()
	weightUsed, weightLimit := 0, cfg.Binance.WeightLimitPerMin
	if v := s.weightUsed.Load(); v != nil {
		weightUsed = v.(func() int)()
	}
	if v := s.weightLimit.Load(); v != nil {
		weightLimit = v.(func() int)()
	}
	execMode := cfg.Execution.Mode
	if b := s.CurrentBroker(); b != nil {
		execMode = b.Mode()
	}
	activeStrategies := 0
	if s.stratStore != nil {
		if list, err := s.stratStore.List(); err == nil {
			for _, def := range list {
				if def.Enabled {
					activeStrategies++
				}
			}
		}
	}
	return model.Status{
		Running: true, Halted: s.mgr.Halted(),
		FeedMode: s.feedMode.Load().(string), FeedStatus: s.feedStatus.Load().(string),
		LastTickAgeMs: s.engine.LastTickAge().Milliseconds(), WeightPerMin: weightUsed, WeightLimit: weightLimit,
		BalanceUSDT: s.bal.balance(ctx, s.CurrentBroker(), s.mgr.Cash), EquityUSDT: s.mgr.Equity(),
		DailyPnL: s.mgr.DailyPnL(), DailyLossLimit: cfg.Risk.DailyLossLimitUSDT,
		OpenPositions: len(s.mgr.Positions()), ActiveStrategies: activeStrategies, Monitored: len(s.engine.Metas()),
		Universe: cfg.Market.Universe, ExecMode: execMode,
		ConfigVersion: s.cfg.Version(), TS: time.Now(),
	}
}
