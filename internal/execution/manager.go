package execution

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
)

// MarketView 行情只读视图（避免 execution 直接依赖 market 包实现细节）。
type MarketView interface {
	Price(symbol string) (float64, bool)
	BidAsk(symbol string) (bid, ask float64)
	Metas() []model.SymbolMeta
	Meta(symbol string) (model.SymbolMeta, bool)
}

// Notifier 告警推送抽象（DIP：Manager 不直接依赖 notify 实现细节）。
type Notifier interface {
	SendAsync(title, text string)
}

// Manager 交易编排中枢：信号→下单→TP/SL 监控→平仓闭环（账本委托 Ledger、通道委托 Broker）。
type Manager struct {
	mu        sync.Mutex
	channelMu sync.RWMutex // 通道替换与在途订单隔离
	openMu    sync.Mutex   // 串行化开仓全流程，防并发信号绕过持仓上限/现金检查
	cfg       func() config.Config
	mkt       MarketView
	broker    Broker
	st        store.Store
	nt        Notifier
	onEvent   func(kind string, v any)

	positions      map[string]*model.Position
	closing        map[string]bool // 提交、查单、保护单处理期间独占对应币种
	draining       int             // 紧急退出期间禁止人工恢复
	ledger         *Ledger
	risk           *RiskEngine
	locks          map[string]string
	pending        map[string]model.OrderIntent
	dayStart, peak float64
	accountGuard
	lastReconcile time.Time
	revision      uint64
	unreadable    bool
	orderSeq      atomic.Int64
	tradeSeq      atomic.Int64
	auditSeq      atomic.Int64
}

func NewManager(cfg func() config.Config, mkt MarketView, broker Broker, st store.Store, nt Notifier, onEvent func(string, any)) *Manager {
	c := cfg()
	m := &Manager{
		cfg: cfg, mkt: mkt, broker: broker, st: st, nt: nt, onEvent: onEvent,
		positions: map[string]*model.Position{},
		closing:   map[string]bool{},
		locks:     map[string]string{}, pending: map[string]model.OrderIntent{},
		dayStart: c.Risk.CapitalUSDT, peak: c.Risk.CapitalUSDT,
		ledger: NewLedger(c.Risk.CapitalUSDT),
		risk:   DefaultRiskEngine(),
	}
	// 订单序号种子：以历史最大订单 ID 起步，避免进程重启后新订单 ID 与
	// JSONL 历史订单重复（前端订单列表按 ID 作 key 会报 duplicate key）。
	if st != nil {
		var maxID int64
		for _, o := range st.LoadRecentOrders(0) {
			m.rememberOrder(o.Symbol, o.ClientID, o.ExchangeID)
			if o.ID > maxID {
				maxID = o.ID
			}
		}
		m.orderSeq.Store(maxID)
		if as, ok := st.(store.AuditStore); ok {
			var maxTr, maxAu int64
			for _, tr := range as.LoadRecentTrades(0) {
				if tr.ID > maxTr {
					maxTr = tr.ID
				}
			}
			for _, au := range as.LoadRecentAudits(0) {
				if au.ID > maxAu {
					maxAu = au.ID
				}
			}
			m.tradeSeq.Store(maxTr)
			m.auditSeq.Store(maxAu)
		}
		if ss, ok := st.(store.StateStore); ok {
			if saved, err := ss.LoadState(); err != nil {
				slog.Error("load execution runtime state failed", "err", err)
				m.unreadable = true
				m.locks["storage"] = "状态读取失败，保留原文件并禁止交易"
			} else if saved != nil {
				m.restoreState(saved)
			}
		}
	}
	if b, ok := broker.(*BinanceBroker); ok && b.Enabled() {
		m.locks["reconcile"] = "启动待对账"
	}
	return m
}

func (m *Manager) restoreState(saved *model.RuntimeState) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ledger.Restore(saved.Cash, saved.RealizedToday, saved.RealizedDay, saved.Fees)
	m.accountKey, m.accountStart, m.accountPeak, m.imported = saved.AccountKey, saved.AccountStart, saved.AccountPeak, saved.Imported
	if saved.Locks != nil {
		m.locks = saved.Locks
	}
	if saved.Halted && len(m.locks) == 0 {
		m.locks["manual"] = "旧版本熔断，待人工确认"
	}
	if saved.Pending != nil {
		m.pending = saved.Pending
		for _, r := range m.pending {
			m.rememberOrder(r.Symbol, r.ClientID, 0)
		}
	}
	if saved.DayStart > 0 {
		m.dayStart = saved.DayStart
	}
	if saved.Peak > 0 {
		m.peak = saved.Peak
	}
	market := m.cfg().Market.Universe
	mismatch := func(u string) bool { return u != "" && u != market }
	wrongMarket := mismatch(saved.AccountUniverse) && len(saved.Positions)+len(m.pending) > 0
	for _, in := range m.pending {
		wrongMarket = wrongMarket || mismatch(in.Universe)
	}
	for i := range saved.Positions {
		p := saved.Positions[i]
		wrongMarket = wrongMarket || mismatch(p.Universe)
		if p.Symbol == "" || p.Qty <= 0 {
			continue
		}
		cp := p
		m.positions[p.Symbol] = &cp
	}
	if wrongMarket {
		m.unreadable = true // 禁止用当前市场状态覆盖原账户
		m.locks["market"] = "存量风险与当前市场不同，需按原市场恢复"
	}
	if saved.DayStart == 0 {
		m.dayStart = m.equityLocked() - saved.RealizedToday
	}
	m.rollDayLocked()
	slog.Info("execution runtime state restored", "positions", len(m.positions), "cash", m.ledger.Cash(), "halted", m.blockedLocked(), "realizedToday", m.ledger.RealizedToday())
}

// persistStateLocked 须持 m.mu 调用：将持仓、账本、熔断状态原子写入 state.json。
func (m *Manager) persistStateLocked() error {
	if m.unreadable {
		return fmt.Errorf("原始状态不可读")
	}
	ss, ok := m.st.(store.StateStore)
	if !ok {
		return nil
	}
	cash, realizedToday, realizedDay, fees := m.ledger.Snapshot()
	positions := make([]model.Position, 0, len(m.positions))
	for _, p := range m.positions {
		positions = append(positions, *p)
	}
	sort.Slice(positions, func(i, j int) bool { return positions[i].EntryTS.Before(positions[j].EntryTS) })
	st := model.RuntimeState{
		AccountKey: m.accountKey, AccountStart: m.accountStart, AccountPeak: m.accountPeak, Imported: m.imported,
		Cash:          cash,
		RealizedToday: realizedToday,
		RealizedDay:   realizedDay,
		Halted:        len(m.locks) > 0, Locks: m.locks, Pending: m.pending,
		DayStart: m.dayStart, Peak: m.peak, AccountUniverse: m.cfg().Market.Universe,
		Fees:      fees,
		Positions: positions,
		UpdatedAt: time.Now(),
	}
	if err := ss.SaveState(st); err != nil {
		m.locks["storage"] = "状态保存失败，需恢复存储并核对账户"
		slog.Error("save execution runtime state failed", "err", err)
		return err
	}
	return nil
}

func (m *Manager) rollDayLocked() {
	if m.ledger.RollDayIfNeeded() {
		m.dayStart = m.equityLocked()
		m.accountStart = 0
		delete(m.locks, "accountDaily")
		delete(m.locks, "daily")
		m.persistStateLocked()
	}
}

// meta 单币种元数据 O(1) 查表（原实现每次遍历 Metas() 全量拷贝过滤，热路径浪费）。
func (m *Manager) meta(symbol string) (model.SymbolMeta, bool) {
	return m.mkt.Meta(symbol)
}

// RecordAudit 记录一条全链路决策留痕事件并广播给前端（供 runner 与 Manager 共用统一序号）。
func (m *Manager) RecordAudit(ev model.AuditEvent) {
	ev.ID = m.auditSeq.Add(1)
	if ev.TS.IsZero() {
		ev.TS = time.Now()
	}
	if as, ok := m.st.(store.AuditStore); ok {
		if err := as.AppendAudit(ev); err != nil {
			m.storageFailure("审计事件", err)
		}
	}
	m.emit("audit", ev)
}

// Independent of RecordAudit so a failed audit log cannot recursively log itself.
func (m *Manager) storageFailure(item string, err error) {
	slog.Error("交易记录写入失败", "item", item, "err", err)
	m.mu.Lock()
	m.locks["storage"] = item + "写入失败，请核对账本"
	m.persistStateLocked()
	m.mu.Unlock()
}

func cloneMetrics(in map[string]float64) map[string]float64 {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]float64, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func computeMfeMae(pos model.Position) (mfePct, maePct float64) {
	if pos.EntryPrice <= 0 {
		return 0, 0
	}
	hi := pos.HighestPrice
	if hi <= 0 || hi < pos.EntryPrice {
		hi = pos.EntryPrice
	}
	lo := pos.LowestPrice
	if lo <= 0 || lo > pos.EntryPrice {
		lo = pos.EntryPrice
	}
	if pos.Side == "SHORT" {
		mfePct = (pos.EntryPrice - lo) / pos.EntryPrice * 100
		maePct = (pos.EntryPrice - hi) / pos.EntryPrice * 100
	} else {
		mfePct = (hi - pos.EntryPrice) / pos.EntryPrice * 100
		maePct = (lo - pos.EntryPrice) / pos.EntryPrice * 100
	}
	if mfePct < 0 {
		mfePct = 0
	}
	if maePct > 0 {
		maePct = 0
	}
	return mfePct, maePct
}

func (m *Manager) recordTradeAndAudit(pos model.Position, qty, exitPx, realized float64, exitReason, auditKind string, exitMetrics map[string]float64, now time.Time) {
	var gross float64
	if pos.Side == "SHORT" {
		gross = qty * (pos.EntryPrice - exitPx)
	} else {
		gross = qty * (exitPx - pos.EntryPrice)
	}
	fees := gross - realized
	if fees < 0 {
		fees = 0
	}
	notional := qty * pos.EntryPrice
	var pnlPct float64
	if notional > 0 {
		pnlPct = realized / notional * 100
	}
	mfe, mae := computeMfeMae(pos)
	holdSec := int64(now.Sub(pos.EntryTS).Seconds())
	if holdSec < 0 {
		holdSec = 0
	}
	tr := model.TradeRecord{
		ID:              m.tradeSeq.Add(1),
		Symbol:          pos.Symbol,
		Side:            pos.Side,
		StrategyID:      pos.StrategyID,
		StrategyName:    pos.StrategyName,
		StrategyVersion: pos.StrategyVersion,
		RuleID:          pos.RuleID,
		Qty:             qty,
		EntryPrice:      pos.EntryPrice,
		ExitPrice:       exitPx,
		EntryTS:         pos.EntryTS,
		ExitTS:          now,
		HoldSec:         holdSec,
		GrossPnL:        gross,
		Fees:            fees,
		NetPnL:          realized,
		PnLPct:          pnlPct,
		MfePct:          mfe,
		MaePct:          mae,
		EntryReason:     pos.EntryReason,
		ExitReason:      exitReason,
		Mode:            m.broker.Mode(),
		EntryMetrics:    cloneMetrics(pos.EntryMetrics),
		ExitMetrics:     cloneMetrics(exitMetrics),
	}
	if as, ok := m.st.(store.AuditStore); ok {
		if err := as.AppendTrade(tr); err != nil {
			m.storageFailure("平仓记录", err)
		}
	}
	m.emit("trade", tr)
	m.RecordAudit(model.AuditEvent{
		TS:         now,
		Kind:       auditKind,
		Symbol:     pos.Symbol,
		Side:       pos.Side,
		StrategyID: pos.StrategyID,
		RuleID:     pos.RuleID,
		Price:      exitPx,
		Qty:        qty,
		PnL:        realized,
		Reason:     exitReason,
		Detail:     fmt.Sprintf("入场 %.6g → 平仓 %.6g · 净盈亏 %+.2fU (%+.2f%%) · MFE %+.2f%% / MAE %.2f%%", pos.EntryPrice, exitPx, realized, pnlPct, mfe, mae),
		Metrics:    cloneMetrics(exitMetrics),
	})
}

func (m *Manager) emit(kind string, v any) {
	if m.onEvent != nil {
		m.onEvent(kind, v)
	}
}

func orderSideForOpen(sigSide string) string {
	if sigSide == "SHORT" {
		return "SELL"
	}
	return "BUY"
}

// OpenFromSignal 风控校验后开仓，顺序：熔断状态→同币种重复持仓→持仓数上限→
// 现货做空拒绝→精度与最小名义价值→通道市价下单→本地 TP/SL 价格计算落持仓。
func (m *Manager) OpenFromSignal(ctx context.Context, sig model.Signal) (*model.Order, error) {
	return m.openSignal(ctx, sig, m.cfg().Risk.MaxOrderUSDT)
}

// OpenFromSignalWithSize 同 OpenFromSignal，但单笔金额以 usdtOverride 为准（仍受全局 MaxOrderUSDT 上限约束，
// 由 openSignal 内部钳制）——策略系统按策略仓位规则 sizing 时使用。
func (m *Manager) OpenFromSignalWithSize(ctx context.Context, sig model.Signal, usdtOverride float64) (*model.Order, error) {
	return m.openSignal(ctx, sig, usdtOverride)
}

func (m *Manager) openSignal(ctx context.Context, sig model.Signal, usdtOverride float64) (*model.Order, error) {
	m.openMu.Lock()
	defer m.openMu.Unlock()
	m.channelMu.RLock()
	defer m.channelMu.RUnlock()
	cfg := m.cfg()
	if sig.Universe != "" && sig.Universe != cfg.Market.Universe {
		return nil, fmt.Errorf("信号来源市场已变更")
	}
	isShort := sig.Side == "SHORT"
	meta, hasMeta := m.meta(sig.Symbol)
	bid, ask := m.mkt.BidAsk(sig.Symbol)
	var available, bookQty float64
	if sig.Side != "LONG" && sig.Side != "SHORT" {
		return nil, fmt.Errorf("交易方向无效")
	}
	if m.broker.Mode() == "off" {
		return nil, fmt.Errorf("交易通道未启用")
	}
	if b, ok := m.broker.(*BinanceBroker); ok && b.cfg.Binance.LiveTrading {
		if m.Halted() {
			return nil, fmt.Errorf("账户当前禁止新增风险")
		}
		if !hasMeta || meta.Status != "TRADING" || !positive(meta.StepSize) || !positive(meta.TickSize) {
			return nil, fmt.Errorf("交易规则缺失或不可交易")
		}
		var err error
		available, err = b.BalanceUSDT(ctx)
		if err != nil || !positive(available) {
			return nil, fmt.Errorf("可用余额不足或未知")
		}
		var bidQty, askQty float64
		bid, ask, bidQty, askQty, err = b.entryBook(ctx, sig.Symbol)
		if err != nil {
			return nil, err
		}
		bookQty = askQty
		if isShort {
			bookQty = bidQty
		}
	}
	ref := sig.Price
	if isShort {
		if bid > 0 {
			ref = bid
		}
	} else {
		if ask > 0 {
			ref = ask
		}
	}
	if sig.Price > 0 && ref > 0 && (ref < sig.Price*.9 || ref > sig.Price*1.1) {
		return nil, fmt.Errorf("报价与信号偏差过大")
	}
	if ref <= 0 {
		if p, ok := m.mkt.Price(sig.Symbol); ok {
			ref = p
		}
	}

	m.mu.Lock()
	m.rollDayLocked()
	_, hasSym := m.positions[sig.Symbol]
	openCount := len(m.positions)
	halted := m.blockedLocked()
	cash := m.ledger.Cash()
	if available > 0 {
		cash = min(available, cash)
	}
	equity := m.equityLocked()
	dayStart := m.dayStart
	dailyPnL := equity - dayStart
	m.mu.Unlock()

	rc := RiskContext{
		Cfg:           cfg,
		Sig:           sig,
		BrokerMode:    m.broker.Mode(),
		Halted:        halted,
		OpenPositions: openCount,
		HasSymbol:     hasSym,
		Bid:           bid,
		Ask:           ask,
		RefPrice:      ref,
		Meta:          meta,
		HasMeta:       hasMeta,
		Cash:          cash,
		Equity:        equity,
		DailyPnL:      dailyPnL, DayStart: dayStart,
		RequestedUSDT: usdtOverride,
	}
	if err := m.risk.Evaluate(&rc); err != nil {
		m.RecordAudit(model.AuditEvent{
			Kind:       "ENTRY_REJECTED",
			Symbol:     sig.Symbol,
			Side:       sig.Side,
			StrategyID: sig.StrategyID,
			RuleID:     sig.RuleID,
			Price:      ref,
			Reason:     sig.Reason,
			Detail:     err.Error(),
			Metrics:    cloneMetrics(sig.Metrics),
		})
		return nil, err
	}

	if bookQty > 0 && rc.ResolvedQty > bookQty {
		return nil, fmt.Errorf("买卖一可成交数量不足")
	}
	in := model.OrderIntent{Symbol: sig.Symbol, Kind: "OPEN", Qty: rc.ResolvedQty, RefPrice: ref, TickSize: meta.TickSize, Signal: sig, Side: orderSideForOpen(sig.Side), Reason: string(sig.Type)}
	order, _, err := m.execute(ctx, in, nil)
	return order, err
}

func (m *Manager) recordOrder(o model.Order) model.Order {
	o.ID = m.orderSeq.Add(1)
	if o.TS.IsZero() {
		o.TS = time.Now()
	}
	o.UpdateTS = time.Now()
	return o
}

// Keep a closing position visible and reserved until the last confirmed fill.
func (m *Manager) ClosePosition(ctx context.Context, symbol, reason string) (*model.Order, float64, error) {
	return m.ClosePositionWithMetrics(ctx, symbol, reason, nil)
}
func (m *Manager) ClosePositionWithMetrics(ctx context.Context, symbol, reason string, metrics map[string]float64) (*model.Order, float64, error) {
	return m.ClosePositionFractionWithMetrics(ctx, symbol, reason, 1, metrics)
}
func (m *Manager) ClosePositionFraction(ctx context.Context, symbol, reason string, fraction float64) (*model.Order, float64, error) {
	return m.ClosePositionFractionWithMetrics(ctx, symbol, reason, fraction, nil)
}
func (m *Manager) ClosePositionFractionWithMetrics(ctx context.Context, symbol, reason string, fraction float64, metrics map[string]float64) (*model.Order, float64, error) {
	if !positive(fraction) || fraction > 1 {
		return nil, 0, fmt.Errorf("fraction must be in (0,1]")
	}
	m.channelMu.RLock()
	defer m.channelMu.RUnlock()
	if m.broker.Mode() == "off" {
		return nil, 0, fmt.Errorf("交易通道未启用")
	}
	m.mu.Lock()
	p := m.positions[symbol]
	if p == nil {
		m.mu.Unlock()
		return nil, 0, fmt.Errorf("no open position for %s", symbol)
	}
	if m.closing[symbol] || m.pending[symbol].ClientID != "" || m.locks["market"] != "" || m.locks["discrepancy:"+symbol] != "" {
		m.mu.Unlock()
		return nil, 0, fmt.Errorf("%s 有未决订单或账户差异，先核对", symbol)
	}
	pos := *p
	m.closing[symbol] = true
	m.revision++
	m.mu.Unlock()
	defer m.finishFlight(symbol)
	cur, ok := m.mkt.Price(symbol)
	if !ok || !positive(cur) {
		cur = pos.CurrentPrice
	}
	qty, kind := pos.Qty, "CLOSE"
	if fraction < 1 {
		kind = "SCALE"
		meta, _ := m.meta(symbol)
		qty = RoundDown(pos.Qty*fraction, meta.StepSize)
		if !positive(qty) || qty*cur < meta.MinNotional {
			return nil, 0, fmt.Errorf("分批平仓未达到数量或名义额下限")
		}
	}
	side := "SELL"
	if pos.Side == "SHORT" {
		side = "BUY"
	}
	if b, ok := m.broker.(*BinanceBroker); ok {
		if pos.TPPrice > 0 || pos.SLPrice > 0 {
			// A crash between cancelling protection and submitting the exit must
			// never restore an apparently protected position.
			m.mu.Lock()
			p.Protection = "unconfirmed"
			m.locks["protection:"+symbol] = "平仓中，保护需重新核实"
			err := m.persistStateLocked()
			m.mu.Unlock()
			if err != nil {
				return nil, 0, err
			}
		}
		if err := b.cancelProtection(ctx, pos); err != nil {
			m.setLock("protection:"+symbol, "撤销保护单未确认，需立即核对")
			return nil, 0, err
		}
	} else if err := m.broker.CancelOpenOrders(ctx, symbol); err != nil {
		return nil, 0, err
	}
	in := model.OrderIntent{Symbol: symbol, Kind: kind, Qty: qty, RefPrice: cur, TickSize: pos.TickSize, Side: side, Reason: reason}
	return m.execute(ctx, in, metrics)
}

// CloseAll freezes entries before draining outstanding submissions.
func (m *Manager) CloseAll(ctx context.Context, reason string) int {
	m.mu.Lock()
	m.draining++
	m.mu.Unlock()
	defer func() { m.mu.Lock(); m.draining--; m.mu.Unlock() }()
	m.setLock("emergency", reason)
	m.openMu.Lock()
	defer m.openMu.Unlock()
	positions := m.Positions()
	var closed atomic.Int32
	var wg sync.WaitGroup
	for _, p := range positions {
		wg.Add(1)
		go func(symbol string) {
			defer wg.Done()
			if _, _, err := m.ClosePosition(ctx, symbol, reason); err == nil {
				closed.Add(1)
			} else {
				slog.Warn("close all failed for symbol", "symbol", symbol, "err", err)
			}
		}(p.Symbol)
	}
	wg.Wait()
	return int(closed.Load())
}

// refreshPosition 须持 m.mu 调用：以最新价刷新持仓的现价/峰谷/浮盈，
// 返回浮盈% 与刷新后的峰谷价（供 trailing 判定用同一时刻快照）。
func refreshPosition(live *model.Position, cur float64) (pnlPct, hi, lo float64) {
	live.CurrentPrice = cur
	if cur > live.HighestPrice {
		live.HighestPrice = cur
	}
	if live.LowestPrice == 0 || cur < live.LowestPrice {
		live.LowestPrice = cur
	}
	if live.Side == "SHORT" {
		pnlPct = (live.EntryPrice - cur) / live.EntryPrice * 100
		live.UnrealizedPnL = live.Qty * (live.EntryPrice - cur)
	} else {
		pnlPct = (cur - live.EntryPrice) / live.EntryPrice * 100
		live.UnrealizedPnL = live.Qty * (cur - live.EntryPrice)
	}
	live.UnrealizedPct = pnlPct
	return pnlPct, live.HighestPrice, live.LowestPrice
}

// MonitorTick 周期检查（主循环 300ms 调用）：刷新浮盈与峰值，依次判定
// 止盈（浮盈%≥阈值）、止损（浮盈%≤-阈值）、移动止损（峰值浮盈达阈值后回撤达阈值），
// 命中即平仓；最后检查当日盈亏是否触及熔断线。
func (m *Manager) MonitorTick(ctx context.Context) {
	cfg := m.cfg()
	m.mu.Lock()
	m.rollDayLocked()
	positions := make([]model.Position, 0, len(m.positions))
	for _, p := range m.positions {
		positions = append(positions, *p)
	}
	m.mu.Unlock()

	type pendingClose struct {
		symbol string
		reason string
	}
	var toClose []pendingClose
	for _, p := range positions {
		cur, ok := m.mkt.Price(p.Symbol)
		if !ok || cur <= 0 {
			continue
		}
		m.mu.Lock()
		if m.closing[p.Symbol] {
			m.mu.Unlock()
			continue
		}
		live := m.positions[p.Symbol]
		if live == nil {
			m.mu.Unlock()
			continue
		}
		pnlPct, hi, lo := refreshPosition(live, cur)
		// trailing 判定须用锁内同一时刻的新鲜快照（原代码误用循环外旧副本 p.CurrentPrice）。
		liveSnap := *live
		m.mu.Unlock()

		// 策略仓位（StrategyID 非空）由其策略退出规则负责离场，全局 TP/SL 不再干预，
		// 避免两套退出逻辑同 bar 双触发；无策略仓位（手动单/旧单）仍走全局风控。
		if liveSnap.StrategyID != "" {
			continue
		}

		sideZh := "多"
		if liveSnap.Side == "SHORT" {
			sideZh = "空"
		}
		switch {
		case cfg.Risk.TakeProfitPct > 0 && pnlPct >= cfg.Risk.TakeProfitPct:
			toClose = append(toClose, pendingClose{p.Symbol, fmt.Sprintf("全局止盈平%s（浮盈 %.2f%% ≥ %.2f%%）", sideZh, pnlPct, cfg.Risk.TakeProfitPct)})
		case cfg.Risk.StopLossPct > 0 && pnlPct <= -cfg.Risk.StopLossPct:
			toClose = append(toClose, pendingClose{p.Symbol, fmt.Sprintf("全局止损平%s（浮亏 %.2f%% ≤ -%.2f%%）", sideZh, pnlPct, cfg.Risk.StopLossPct)})
		case cfg.Risk.TrailingStopPct > 0 && trailingTriggered(liveSnap, hi, lo, cfg.Risk.TrailingStopPct):
			toClose = append(toClose, pendingClose{p.Symbol, fmt.Sprintf("全局移动止损平%s（自极值回撤 ≥ %.2f%%）", sideZh, cfg.Risk.TrailingStopPct)})
		}
	}
	// 多持仓同时触发 TP/SL 时并发平仓（ClosePosition 原子认领保证幂等），限定单轮超时避免慢请求长期卡死 300ms 监控循环。
	if len(toClose) > 0 {
		closeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		var wg sync.WaitGroup
		for _, c := range toClose {
			wg.Add(1)
			go func(c pendingClose) {
				defer wg.Done()
				if _, _, err := m.ClosePosition(closeCtx, c.symbol, c.reason); err != nil {
					slog.Warn("auto close failed", "symbol", c.symbol, "reason", c.reason, "err", err)
				}
			}(c)
		}
		wg.Wait()
		cancel()
	}

	m.mu.Lock()
	m.checkLimitsLocked(cfg)
	m.mu.Unlock()
}

func trailingTriggered(p model.Position, hi, lo, trailPct float64) bool {
	if p.Side == "SHORT" {
		if lo <= 0 || p.EntryPrice <= 0 {
			return false
		}
		gainFromLow := (p.EntryPrice - lo) / p.EntryPrice * 100
		rebound := (p.CurrentPrice - lo) / lo * 100
		return gainFromLow >= trailPct && rebound >= trailPct
	}
	if hi <= 0 || p.EntryPrice <= 0 {
		return false
	}
	gainPeak := (hi - p.EntryPrice) / p.EntryPrice * 100
	pullback := (hi - p.CurrentPrice) / hi * 100
	return gainPeak >= trailPct && pullback >= trailPct
}

func (m *Manager) Positions() []model.Position {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]model.Position, 0, len(m.positions))
	for _, p := range m.positions {
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].EntryTS.Before(out[j].EntryTS) })
	return out
}

func (m *Manager) HasPositionMap() map[string]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]bool{}
	for s := range m.positions {
		out[s] = true
	}
	return out
}

func (m *Manager) DailyPnL() float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rollDayLocked()
	return m.equityLocked() - m.dayStart
}
func (m *Manager) Cash() float64   { m.mu.Lock(); defer m.mu.Unlock(); return m.ledger.Cash() }
func (m *Manager) Equity() float64 { m.mu.Lock(); defer m.mu.Unlock(); return m.equityLocked() }
func (m *Manager) equityLocked() float64 {
	value := m.ledger.Cash()
	for _, p := range m.positions {
		value += p.Qty*p.EntryPrice + p.UnrealizedPnL
		if p.Side == "SHORT" {
			value -= m.ledger.OpenFee(p.Symbol)
		}
	}
	return value
}

// OpenManual 手动做多/做空（UI 使用），构造等价信号走同一风控与账本。
func (m *Manager) OpenManual(ctx context.Context, symbol, side string, usdt float64) (*model.Order, error) {
	if !positive(usdt) {
		return nil, fmt.Errorf("手动下单金额须大于零")
	}
	if side != "LONG" && side != "SHORT" && side != "SELL" && side != "BUY" {
		return nil, fmt.Errorf("手动下单方向无效")
	}
	sigSide := "LONG"
	if side == "SHORT" || side == "SELL" {
		sigSide = "SHORT"
	}
	px, ok := m.mkt.Price(symbol)
	if !ok {
		return nil, fmt.Errorf("unknown symbol %s", symbol)
	}
	sig := model.Signal{Symbol: symbol, Type: model.SignalManual, Side: sigSide, Price: px, Reason: "手动下单"}
	// 手动金额经 usdtOverride 传入（内部仍受 MaxOrderUSDT 上限约束）。
	return m.openSignal(ctx, sig, usdt)
}
