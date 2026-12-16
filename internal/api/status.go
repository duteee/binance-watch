package api

import (
	"context"
	"math"
	"sync"
	"time"

	"binance-trader/internal/execution"
	"binance-trader/internal/model"
)

// balanceCache 实盘余额短周期缓存（避免状态接口每次打交易所账户接口）。
// 取数全程持锁形成 singleflight 式合并：缓存过期瞬间并发的多个 Status 调用
// 只发出一次真实请求，其余等待后直接命中新值（旧实现解锁取数会惊群重复请求）。
type balanceCache struct {
	mu    sync.Mutex
	v     float64
	known bool
	at    time.Time
}

func (b *balanceCache) reset() { b.mu.Lock(); b.known = false; b.at = time.Time{}; b.mu.Unlock() }
func (b *balanceCache) balance(ctx context.Context, broker execution.Broker, fallback func() float64) (float64, string) {
	if broker == nil || broker.Mode() != "live" {
		return fallback(), "shadow"
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if time.Since(b.at) >= 15*time.Second {
		v, err := broker.BalanceUSDT(ctx)
		b.v, b.known, b.at = v, err == nil && v >= 0 && !math.IsInf(v, 0), time.Now()
	}
	if !b.known {
		return 0, "unknown"
	}
	return b.v, "exchange_available"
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
	balance, source := s.bal.balance(ctx, s.CurrentBroker(), s.mgr.Cash)
	snapshot := s.mgr.RiskSnapshot()
	var pairMode string
	if s.pair != nil {
		pairMode = s.pair.Mode()
	}
	return model.Status{BalanceSource: source, PairMode: pairMode,
		Running: true, Halted: snapshot.Halted,
		FeedMode: s.feedMode.Load().(string), FeedStatus: s.feedStatus.Load().(string),
		LastTickAgeMs: s.engine.LastTickAge().Milliseconds(), WeightPerMin: weightUsed, WeightLimit: weightLimit,
		BalanceUSDT: balance, EquityUSDT: snapshot.Equity,
		DailyPnL: snapshot.DailyPnL, DailyLossLimit: snapshot.DailyLimit,
		OpenPositions: len(snapshot.Positions), ActiveStrategies: activeStrategies, Monitored: len(s.engine.Metas()),
		Universe: cfg.Market.Universe, ExecMode: execMode,
		ConfigVersion: s.cfg.Version(), TS: time.Now(),
	}
}
