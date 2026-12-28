package api

import (
	"context"
	"math"
	"strings"
	"sync"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/model"
	"binance-trader/internal/monitoring"
	"binance-trader/internal/portfolios"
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
	for {
		s.changeMu.Lock()
		src := s.statusSourceLocked()
		s.changeMu.Unlock()
		st, _ := s.statusAndPositions(ctx, src)
		s.changeMu.Lock()
		current := s.sourceCurrentLocked(src)
		s.changeMu.Unlock()
		if current || ctx.Err() != nil {
			return st
		}
	}
}

// Capture the channel together with the configuration. Its balance cache is
// replaced on every broker swap, including swaps without a version bump.
type statusSource struct {
	account       *portfolios.Session
	started       time.Time
	version       int
	limitsVersion uint64
	cfg           config.Config
	channel       brokerBox
}

func (s *Server) statusSourceLocked() statusSource {
	src := statusSource{started: time.Now(), version: s.cfg.Version(), cfg: s.cfg.Get(), channel: s.brokerVal.Load().(brokerBox)}
	if s.accounts != nil {
		src.limitsVersion = s.limitsVersion.Load()
		src.account = s.accounts.Active()
		src.cfg = src.account.Config(src.cfg)
	}
	return src
}

func (s *Server) sourceCurrentLocked(src statusSource) bool {
	return (s.accounts == nil || s.accounts.Active() == src.account && src.limitsVersion == s.limitsVersion.Load()) &&
		src.version == s.cfg.Version() && src.channel.bal == s.brokerVal.Load().(brokerBox).bal
}

// 只读取内存。无前端订阅时也可独立检测，无须调用余额接口或加载策略文件。
func (s *Server) monitoringStatus(cfg config.Config, snapshot execution.RiskSnapshot) model.Status {
	weightUsed, weightLimit := 0, cfg.Binance.WeightLimitPerMin
	if v := s.weightUsed.Load(); v != nil {
		weightUsed = v.(func() int)()
	}
	if v := s.weightLimit.Load(); v != nil {
		weightLimit = v.(func() int)()
	}
	st := model.Status{
		ExecMode: snapshot.Mode,
		Universe: cfg.Market.Universe,
		FeedMode: s.feedMode.Load().(string), FeedStatus: s.feedStatus.Load().(string),
		LastTickAgeMs: s.engine.LastTickAge().Milliseconds(), WeightPerMin: weightUsed, WeightLimit: weightLimit,
		OpenPositions: len(snapshot.Positions), MaxOpenPositions: cfg.Risk.MaxOpenPositions,
		DailyPnL: snapshot.DailyPnL, DailyLossLimit: snapshot.DailyLimit, BudgetWarning: snapshot.BudgetWarning,
	}
	st.Health = monitoring.Evaluate(st)
	_, st.ManuallyPaused = snapshot.Locks["manual"]
	_, st.EmergencyHalted = snapshot.Locks["emergency"]
	st.Halted, st.RiskCause = snapshot.Halted, riskCause(snapshot.Locks)
	return st
}

func riskCause(locks map[string]string) string {
	// SUBMITTING orders temporarily deny entry while they are in flight.
	// Report only actual risk locks here. Uncertain orders have their own event.
	for _, lock := range []struct{ key, label string }{
		{"emergency", "紧急退出"}, {"storage", "账本异常"}, {"daily", "当日亏损限制"},
		{"drawdown", "回撤限制"}, {"account", "账户风险限制"}, {"accountDaily", "交易所账户日亏限制"},
		{"manual", "人工暂停开仓"}, {"reconcile", "账户待核对"}, {"review", "等待人工核对"},
	} {
		if _, present := locks[lock.key]; present {
			return lock.label
		}
	}
	for key := range locks {
		if !strings.HasPrefix(key, "pending:") {
			return "其他停开限制，请核对风险概览"
		}
	}
	return ""
}

func (s *Server) MonitoringStatus() (model.Status, bool) {
	limits := s.limitsVersion.Load()
	version := s.cfg.Version()
	cfg := s.cfg.Get()
	mgr := s.mgr
	var account *portfolios.Session
	if s.accounts != nil {
		account = s.accounts.Active()
		cfg, mgr = account.Config(cfg), account.Desk
	}
	st := s.monitoringStatus(cfg, mgr.RiskSnapshot())
	if account != nil {
		st.AccountID = account.ID
		if s.accounts.Active() != account {
			return st, false
		}
	}
	return st, version == s.cfg.Version() && limits == s.limitsVersion.Load()
}

// MonitoringAccounts is independent of browser subscriptions and of the
// foreground selector. Reading a desk snapshot never issues exchange requests.
func (s *Server) MonitoringAccounts() ([]model.Status, bool) {
	if s.accounts == nil {
		st, ok := s.MonitoringStatus()
		return []model.Status{st}, ok
	}
	limits, version := s.limitsVersion.Load(), s.cfg.Version()
	cfg := s.cfg.Get()
	sessions := s.accounts.Running()
	out := make([]model.Status, 0, len(sessions))
	for _, session := range sessions {
		st := s.monitoringStatus(session.Config(cfg), session.Desk.RiskSnapshot())
		st.AccountID, st.AccountName, st.ExecMode = session.ID, session.Name, session.Mode
		out = append(out, st)
	}
	return out, version == s.cfg.Version() && limits == s.limitsVersion.Load()
}

func (s *Server) statusAndPositions(ctx context.Context, src statusSource) (model.Status, []model.Position) {
	cfg, channel := src.cfg, src.channel
	execMode := cfg.Execution.Mode
	if channel.broker != nil {
		execMode = channel.broker.Mode()
	}
	activeStrategies := 0
	mgr, strategies := s.mgr, s.stratStore
	if src.account != nil {
		mgr, strategies = src.account.Desk, src.account.Strategies
	}
	if strategies != nil {
		list, _ := strategies.List()
		for _, def := range list {
			if def.Enabled && def.ValidateLiveTimeframe() == nil {
				activeStrategies++
			}
		}
	}
	balance, source := channel.bal.balance(ctx, channel.broker, mgr.Cash)
	snapshot := mgr.RiskSnapshot()
	_, multi := s.tradingDesk()
	if multi {
		execMode = snapshot.Mode
		balance = snapshot.Cash - snapshot.Reserved
		source = "shadow"
		if execMode == "paper" {
			source = "paper"
		}
	}
	var pairMode string
	if s.pair != nil {
		pairMode = s.pair.Mode()
	}
	st := s.monitoringStatus(cfg, snapshot)
	if src.account != nil {
		st.AccountID, st.AccountName, st.AccountRevision = src.account.ID, src.account.Name, src.account.Revision
	}
	st.BalanceSource, st.PairMode, st.MultiMarket = source, pairMode, multi
	st.Running = true
	st.BalanceUSDT, st.EquityUSDT = balance, snapshot.Equity
	st.ActiveStrategies, st.Monitored = activeStrategies, len(s.engine.Metas())
	st.ExecMode, st.ConfigVersion, st.TS = execMode, src.version, src.started
	return st, snapshot.Positions
}

type terminalFrame struct {
	Symbols   []model.Snapshot `json:"symbols"`
	Status    model.Status     `json:"status"`
	Positions []model.Position `json:"positions"`
}

// Discard a frame if its market changed during collection.
func (s *Server) terminalSnapshot(ctx context.Context) (terminalFrame, bool) {
	if !s.changeMu.TryLock() {
		return terminalFrame{}, false
	}
	src := s.statusSourceLocked()
	s.changeMu.Unlock()
	status, positions := s.statusAndPositions(ctx, src)
	cfg := src.cfg
	held := make(map[string]bool, len(positions))
	for _, p := range positions {
		if p.Universe != "" && p.Universe != cfg.Market.Universe {
			continue
		}
		held[p.Symbol] = true
	}
	now := time.Now()
	symbols := s.engine.Snapshots(now, cfg.Scanner.VolumeSurgeWindowMin, cfg.ScannerWindows(), cfg.VolatilityWindow(), held)
	if src.account != nil {
		src.account.Signals.Apply(symbols, cfg.Market.Universe, now)
	}
	if !s.changeMu.TryLock() {
		return terminalFrame{}, false
	}
	defer s.changeMu.Unlock()
	if !s.sourceCurrentLocked(src) {
		return terminalFrame{}, false
	}
	return terminalFrame{Symbols: symbols, Status: status, Positions: positions}, true
}
