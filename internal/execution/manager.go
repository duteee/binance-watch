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
	mu      sync.Mutex
	openMu  sync.Mutex // 串行化开仓全流程，防并发信号绕过持仓上限/现金检查
	cfg     func() config.Config
	mkt     MarketView
	broker  Broker
	st      store.Store
	nt      Notifier
	onEvent func(kind string, v any)

	positions map[string]*model.Position
	closing   map[string]bool // 分批平仓进行中符号（防全平与分批单重叠超卖）
	ledger    *Ledger
	risk      *RiskEngine
	halted    bool
	orderSeq  atomic.Int64
	tradeSeq  atomic.Int64
	auditSeq  atomic.Int64
}

func NewManager(cfg func() config.Config, mkt MarketView, broker Broker, st store.Store, nt Notifier, onEvent func(string, any)) *Manager {
	c := cfg()
	m := &Manager{
		cfg: cfg, mkt: mkt, broker: broker, st: st, nt: nt, onEvent: onEvent,
		positions: map[string]*model.Position{},
		closing:   map[string]bool{},
		ledger:    NewLedger(c.Risk.CapitalUSDT),
		risk:      DefaultRiskEngine(),
	}
	// 订单序号种子：以历史最大订单 ID 起步，避免进程重启后新订单 ID 与
	// JSONL 历史订单重复（前端订单列表按 ID 作 key 会报 duplicate key）。
	if st != nil {
		var maxID int64
		for _, o := range st.LoadRecentOrders(0) {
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
				slog.Warn("load execution runtime state failed", "err", err)
			} else if saved != nil {
				m.restoreState(saved)
			}
		}
	}
	return m
}

func (m *Manager) restoreState(saved *model.RuntimeState) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ledger.Restore(saved.Cash, saved.RealizedToday, saved.RealizedDay, saved.Fees)
	m.halted = saved.Halted
	for i := range saved.Positions {
		p := saved.Positions[i]
		if p.Symbol == "" || p.Qty <= 0 {
			continue
		}
		cp := p
		m.positions[p.Symbol] = &cp
	}
	// 若跨日则立刻复位当日亏损与熔断（并持久化复位结果）
	m.rollDayLocked()
	slog.Info("execution runtime state restored", "positions", len(m.positions), "cash", m.ledger.Cash(), "halted", m.halted, "realizedToday", m.ledger.RealizedToday())
}

// persistStateLocked 须持 m.mu 调用：将持仓、账本、熔断状态原子写入 state.json。
func (m *Manager) persistStateLocked() {
	ss, ok := m.st.(store.StateStore)
	if !ok {
		return
	}
	cash, realizedToday, realizedDay, fees := m.ledger.Snapshot()
	positions := make([]model.Position, 0, len(m.positions))
	for _, p := range m.positions {
		positions = append(positions, *p)
	}
	sort.Slice(positions, func(i, j int) bool { return positions[i].EntryTS.Before(positions[j].EntryTS) })
	st := model.RuntimeState{
		Cash:          cash,
		RealizedToday: realizedToday,
		RealizedDay:   realizedDay,
		Halted:        m.halted,
		Fees:          fees,
		Positions:     positions,
		UpdatedAt:     time.Now(),
	}
	if err := ss.SaveState(st); err != nil {
		slog.Warn("save execution runtime state failed", "err", err)
	}
}

// rollDayLocked 须持 m.mu 调用：账本跨日复位时同步解除熔断，次日自动恢复开仓。
func (m *Manager) rollDayLocked() {
	if m.ledger.RollDayIfNeeded() {
		m.halted = false
		m.persistStateLocked()
		slog.Info("daily risk counters reset", "day", todayKey())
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
		_ = as.AppendAudit(ev)
	}
	m.emit("audit", ev)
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

func (m *Manager) recordTradeAndAudit(pos model.Position, qty, exitPx, realized float64, exitReason, auditKind string, exitMetrics map[string]float64) {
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
	now := time.Now()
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
		_ = as.AppendTrade(tr)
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
	return m.openSignal(ctx, sig, 0)
}

// OpenFromSignalWithSize 同 OpenFromSignal，但单笔金额以 usdtOverride 为准（仍受全局 MaxOrderUSDT 上限约束，
// 由 openSignal 内部钳制）——策略系统按策略仓位规则 sizing 时使用。
func (m *Manager) OpenFromSignalWithSize(ctx context.Context, sig model.Signal, usdtOverride float64) (*model.Order, error) {
	return m.openSignal(ctx, sig, usdtOverride)
}

func (m *Manager) submitOrder(ctx context.Context, symbol, side string, qty, refPrice, tickSize float64) (float64, float64, error) {
	if sb, ok := m.broker.(SmartBroker); ok {
		return sb.SmartOrder(ctx, symbol, side, qty, refPrice, tickSize)
	}
	return m.broker.MarketOrder(ctx, symbol, side, qty, refPrice)
}

func (m *Manager) openSignal(ctx context.Context, sig model.Signal, usdtOverride float64) (*model.Order, error) {
	m.openMu.Lock()
	defer m.openMu.Unlock()
	cfg := m.cfg()
	isShort := sig.Side == "SHORT"
	meta, hasMeta := m.meta(sig.Symbol)
	bid, ask := m.mkt.BidAsk(sig.Symbol)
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
	// 取价合理性钳制：盘口价与信号价偏离超 10% 视为错位数据，回退信号价。
	if sig.Price > 0 && (ref < sig.Price*0.9 || ref > sig.Price*1.1) {
		ref = sig.Price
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
	halted := m.halted
	cash := m.ledger.Cash()
	dailyPnL := m.ledger.RealizedToday()
	equity := cash
	for _, p := range m.positions {
		dailyPnL += p.UnrealizedPnL
		if p.Side == "SHORT" {
			equity += p.Qty*p.EntryPrice + p.UnrealizedPnL - m.ledger.OpenFee(p.Symbol)
		} else {
			cur := p.CurrentPrice
			if cur <= 0 {
				cur = p.EntryPrice
			}
			equity += p.Qty * cur
		}
	}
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
		DailyPnL:      dailyPnL,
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

	qty := rc.ResolvedQty
	side := orderSideForOpen(sig.Side)
	filledPx, filledQty, err := m.submitOrder(ctx, sig.Symbol, side, qty, ref, meta.TickSize)
	if err != nil {
		slog.Warn("market order failed", "symbol", sig.Symbol, "side", side, "qty", qty, "refPrice", ref, "err", err)
		m.RecordAudit(model.AuditEvent{
			Kind:       "ENTRY_REJECTED",
			Symbol:     sig.Symbol,
			Side:       sig.Side,
			StrategyID: sig.StrategyID,
			RuleID:     sig.RuleID,
			Price:      ref,
			Qty:        qty,
			Reason:     sig.Reason,
			Detail:     err.Error(),
			Metrics:    cloneMetrics(sig.Metrics),
		})
		return nil, err
	}
	if filledQty <= 0 {
		filledQty = qty
	}
	if filledPx <= 0 {
		filledPx = ref
	}
	order := m.recordOrder(model.Order{
		Symbol: sig.Symbol, Side: side, Type: "MARKET", Qty: filledQty,
		FilledQty: filledQty, FilledPx: filledPx, Status: "FILLED",
		Mode: m.broker.Mode(), Reason: string(sig.Type),
	})

	m.mu.Lock()
	m.ledger.OpenCharge(sig.Symbol, filledQty, filledPx, isShort)
	posSide := "LONG"
	if isShort {
		posSide = "SHORT"
	}
	pos := &model.Position{
		Symbol: sig.Symbol, Side: posSide, Qty: filledQty,
		EntryPrice: filledPx, CurrentPrice: filledPx,
		HighestPrice: filledPx, LowestPrice: filledPx,
		TickSize:   meta.TickSize,
		SignalType: string(sig.Type), EntryReason: sig.Reason,
		EntryMetrics: cloneMetrics(sig.Metrics), EntryTS: time.Now(),
		StrategyID: sig.StrategyID, StrategyName: sig.StrategyName,
		StrategyVersion: sig.StrategyVersion, RuleID: sig.RuleID,
	}
	// 仅非策略仓位（手动单等）使用全局 Risk TP/SL 并挂交易所条件单；
	// 策略仓位由策略自身 exits 规则（含 ATR/移动/时间/分批止盈）全权负责离场，避免两套退出规则冲突。
	if sig.StrategyID == "" {
		tp := cfg.Risk.TakeProfitPct / 100
		sl := cfg.Risk.StopLossPct / 100
		if tp > 0 {
			if isShort {
				pos.TPPrice = RoundPrice(filledPx*(1-tp), meta.TickSize)
			} else {
				pos.TPPrice = RoundPrice(filledPx*(1+tp), meta.TickSize)
			}
		}
		if sl > 0 {
			if isShort {
				pos.SLPrice = RoundPrice(filledPx*(1+sl), meta.TickSize)
			} else {
				pos.SLPrice = RoundPrice(filledPx*(1-sl), meta.TickSize)
			}
		}
	}
	m.positions[sig.Symbol] = pos
	m.persistStateLocked()
	m.mu.Unlock()

	if sig.StrategyID == "" {
		_ = m.broker.PlaceTPSL(ctx, *pos)
	}
	if m.st != nil {
		_ = m.st.AppendOrder(order)
	}
	m.emit("order", order)
	m.emit("position", m.Positions())
	m.RecordAudit(model.AuditEvent{
		Kind:       "ENTRY_FILLED",
		Symbol:     sig.Symbol,
		Side:       posSide,
		StrategyID: sig.StrategyID,
		RuleID:     sig.RuleID,
		Price:      filledPx,
		Qty:        filledQty,
		Reason:     sig.Reason,
		Detail:     fmt.Sprintf("开仓成交 %.6g × %v (%.2f USDT)", filledPx, filledQty, filledPx*filledQty),
		Metrics:    cloneMetrics(sig.Metrics),
	})
	slog.Info("position opened", "symbol", sig.Symbol, "side", posSide, "qty", filledQty, "price", filledPx, "signal", sig.Type)
	if m.nt != nil {
		m.nt.SendAsync("开仓成交", fmt.Sprintf("%s %s 数量 %v 成交价 %.6g 信号 %s", sig.Symbol, posSide, filledQty, filledPx, sig.Type))
	}
	return &order, nil
}

func (m *Manager) recordOrder(o model.Order) model.Order {
	o.ID = m.orderSeq.Add(1)
	o.TS = time.Now()
	o.UpdateTS = o.TS
	return o
}

// ClosePosition 先原子认领持仓（从表中摘除，防监控循环与手动并发重复平仓），
// 通道下单失败时恢复持仓；成功后经账本结算并清理开仓费记录。返回订单与已实现盈亏。
func (m *Manager) ClosePosition(ctx context.Context, symbol, reason string) (*model.Order, float64, error) {
	return m.ClosePositionWithMetrics(ctx, symbol, reason, nil)
}

// ClosePositionWithMetrics 同 ClosePosition，并把离场瞬间策略指标快照写入复盘台账与决策留痕。
func (m *Manager) ClosePositionWithMetrics(ctx context.Context, symbol, reason string, exitMetrics map[string]float64) (*model.Order, float64, error) {
	// 原子认领：先把持仓从表中摘除，杜绝并发重复平仓（监控循环与手动同时触发）。
	m.mu.Lock()
	pos, ok := m.positions[symbol]
	if ok && m.closing[symbol] {
		m.mu.Unlock()
		return nil, 0, fmt.Errorf("position %s is closing (partial), retry shortly", symbol)
	}
	if ok {
		delete(m.positions, symbol)
	}
	m.mu.Unlock()
	if !ok {
		return nil, 0, fmt.Errorf("no open position for %s", symbol)
	}
	restore := func() {
		m.mu.Lock()
		m.positions[symbol] = pos
		m.mu.Unlock()
	}
	cur, has := m.mkt.Price(symbol)
	if !has || cur <= 0 {
		cur = pos.CurrentPrice
	}
	closeSide := "SELL"
	if pos.Side == "SHORT" {
		closeSide = "BUY"
	}
	if err := m.broker.CancelOpenOrders(ctx, symbol); err != nil {
		slog.Warn("cancel open orders before close failed", "symbol", symbol, "err", err)
	}
	filledPx, filledQty, err := m.submitOrder(ctx, symbol, closeSide, pos.Qty, cur, pos.TickSize)
	if err != nil {
		restore()
		return nil, 0, err
	}
	if filledQty <= 0 {
		filledQty = pos.Qty
	}
	if filledPx <= 0 {
		filledPx = cur
	}
	order := m.recordOrder(model.Order{
		Symbol: symbol, Side: closeSide, Type: "MARKET", Qty: filledQty,
		FilledQty: filledQty, FilledPx: filledPx, Status: "FILLED",
		Mode: m.broker.Mode(), Reason: reason,
	})

	m.mu.Lock()
	realized := m.ledger.SettleClose(symbol, pos.Side, filledQty, pos.EntryPrice, filledPx)
	m.persistStateLocked()
	m.mu.Unlock()

	if m.st != nil {
		_ = m.st.AppendOrder(order)
	}
	m.emit("order", order)
	m.emit("position", m.Positions())
	m.emit("positionClosed", symbol)
	m.recordTradeAndAudit(*pos, filledQty, filledPx, realized, reason, "EXIT_FILLED", exitMetrics)
	slog.Info("position closed", "symbol", symbol, "reason", reason, "realized", realized)
	if m.nt != nil {
		m.nt.SendAsync("平仓", fmt.Sprintf("%s %s 原因 %s 已实现盈亏 %.2f USDT", symbol, pos.Side, reason, realized))
	}
	return &order, realized, nil
}

// ClosePositionFraction 分批平仓：只平当前持仓的 fraction 比例，剩余仓位保留。
// 与全平互斥经 closing 标记串行化（进行中时全平路径拒绝认领）；账本按比例分摊开仓费。
func (m *Manager) ClosePositionFraction(ctx context.Context, symbol, reason string, fraction float64) (*model.Order, float64, error) {
	return m.ClosePositionFractionWithMetrics(ctx, symbol, reason, fraction, nil)
}

func (m *Manager) ClosePositionFractionWithMetrics(ctx context.Context, symbol, reason string, fraction float64, exitMetrics map[string]float64) (*model.Order, float64, error) {
	if fraction <= 0 || fraction > 1 {
		return nil, 0, fmt.Errorf("fraction must be in (0,1]")
	}
	m.mu.Lock()
	pos, ok := m.positions[symbol]
	if !ok {
		m.mu.Unlock()
		return nil, 0, fmt.Errorf("no open position for %s", symbol)
	}
	if m.closing[symbol] {
		m.mu.Unlock()
		return nil, 0, fmt.Errorf("position %s is closing, retry shortly", symbol)
	}
	m.closing[symbol] = true
	side, entryPrice, curPrice, totalQty := pos.Side, pos.EntryPrice, pos.CurrentPrice, pos.Qty
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.closing, symbol)
		m.mu.Unlock()
	}()

	cur, has := m.mkt.Price(symbol)
	if !has || cur <= 0 {
		cur = curPrice
	}
	meta, hasMeta := m.meta(symbol)
	qty := totalQty * fraction
	if hasMeta && meta.StepSize > 0 {
		qty = RoundDown(qty, meta.StepSize)
		// 剩余数量不足最小步长时直接并入本次全平，避免残留不可平仓的碎股
		if rem := totalQty - qty; rem > 0 && rem < meta.StepSize {
			qty = RoundDown(totalQty, meta.StepSize)
		}
	}
	if qty <= 0 {
		return nil, 0, fmt.Errorf("分批平仓数量步长过滤后为 0")
	}
	if hasMeta && meta.MinNotional > 0 && qty*cur < meta.MinNotional {
		return nil, 0, fmt.Errorf("分批平仓名义价值 %.2f < MIN_NOTIONAL %.2f", qty*cur, meta.MinNotional)
	}
	closeSide := "SELL"
	if side == "SHORT" {
		closeSide = "BUY"
	}
	if err := m.broker.CancelOpenOrders(ctx, symbol); err != nil {
		slog.Warn("cancel open orders before partial close failed", "symbol", symbol, "err", err)
	}
	filledPx, filledQty, err := m.submitOrder(ctx, symbol, closeSide, qty, cur, meta.TickSize)
	if err != nil {
		return nil, 0, err
	}
	if filledQty <= 0 {
		filledQty = qty
	}
	if filledPx <= 0 {
		filledPx = cur
	}
	order := m.recordOrder(model.Order{
		Symbol: symbol, Side: closeSide, Type: "MARKET", Qty: filledQty,
		FilledQty: filledQty, FilledPx: filledPx, Status: "FILLED",
		Mode: m.broker.Mode(), Reason: reason,
	})

	m.mu.Lock()
	realized := m.ledger.SettlePartial(symbol, side, filledQty, entryPrice, filledPx)
	var closedSnap model.Position
	closedAll := false
	if live := m.positions[symbol]; live != nil {
		closedSnap = *live
		live.Qty -= filledQty
		if live.Qty <= 1e-9 || (hasMeta && meta.StepSize > 0 && live.Qty < meta.StepSize) {
			delete(m.positions, symbol)
			closedAll = true
		}
	}
	m.persistStateLocked()
	m.mu.Unlock()

	if m.st != nil {
		_ = m.st.AppendOrder(order)
	}
	m.emit("order", order)
	m.emit("position", m.Positions())
	if closedSnap.Symbol != "" {
		m.recordTradeAndAudit(closedSnap, filledQty, filledPx, realized, reason, "SCALE_OUT", exitMetrics)
	}
	if closedAll {
		m.emit("positionClosed", symbol)
	}
	slog.Info("position partially closed", "symbol", symbol, "reason", reason, "fraction", fraction, "realized", realized)
	if m.nt != nil {
		m.nt.SendAsync("分批平仓", fmt.Sprintf("%s %s 原因 %s 已实现盈亏 %.2f USDT", symbol, side, reason, realized))
	}
	return &order, realized, nil
}

// CloseAll 紧急全平：各持仓互不依赖（ClosePosition 原子认领防重复），
// 并发下单各币种平仓单，总耗时从串行求和变为最慢一单（紧急路径尤其关键）。
func (m *Manager) CloseAll(ctx context.Context, reason string) int {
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

	// 熔断：当日盈亏触及亏损金额上限或权益回撤比例上限
	if !m.Halted() {
		pnl := m.DailyPnL()
		if cfg.Risk.DailyLossLimitUSDT > 0 && pnl <= -cfg.Risk.DailyLossLimitUSDT {
			m.SetHalted(true, "当日亏损触及上限")
		} else if cfg.Risk.DailyLossLimitPct > 0 {
			if eq := m.Equity(); eq > 0 && pnl <= -eq*cfg.Risk.DailyLossLimitPct/100 {
				m.SetHalted(true, fmt.Sprintf("当日回撤触及权益上限 %.2f%%", cfg.Risk.DailyLossLimitPct))
			}
		}
	}
}

// Reconcile 持仓对账：将本地内存持仓与交易所 REST 真实持仓核对，
// 清理已在交易所侧成交（OCO 止盈止损、手动在 App 平仓或强平）的本地幽灵持仓并同步通知策略状态机。
func (m *Manager) Reconcile(ctx context.Context) int {
	if m.broker == nil || m.broker.Mode() != "live" {
		return 0
	}
	exPos, err := m.broker.FetchPositions(ctx)
	if err != nil {
		slog.Warn("position reconcile fetch failed", "err", err)
		return 0
	}
	remote := make(map[string]model.ExchangePosition, len(exPos))
	for _, ep := range exPos {
		remote[ep.Symbol] = ep
	}

	now := time.Now()
	var ghost []struct {
		pos      model.Position
		exitPx   float64
		realized float64
	}
	m.mu.Lock()
	for sym, p := range m.positions {
		if m.closing[sym] || now.Sub(p.EntryTS) < 5*time.Second {
			continue
		}
		ep, ok := remote[sym]
		if !ok || ep.Qty <= 1e-9 {
			cur := p.CurrentPrice
			if cur <= 0 {
				cur = p.EntryPrice
			}
			realized := m.ledger.SettleClose(sym, p.Side, p.Qty, p.EntryPrice, cur)
			ghost = append(ghost, struct {
				pos      model.Position
				exitPx   float64
				realized float64
			}{*p, cur, realized})
			delete(m.positions, sym)
		}
	}
	if len(ghost) > 0 {
		m.persistStateLocked()
	}
	m.mu.Unlock()

	for _, g := range ghost {
		p := g.pos
		slog.Warn("reconcile removed ghost position closed on exchange", "symbol", p.Symbol, "side", p.Side, "qty", p.Qty)
		if m.st != nil {
			_ = m.st.AppendEvent("reconcile", fmt.Sprintf("cleared ghost position %s %s qty=%v", p.Symbol, p.Side, p.Qty))
		}
		if m.nt != nil {
			m.nt.SendAsync("持仓对账清理", fmt.Sprintf("%s %s 在交易所已无持仓，已同步清理本地状态", p.Symbol, p.Side))
		}
		m.recordTradeAndAudit(p, p.Qty, g.exitPx, g.realized, "交易所对账平仓", "RECONCILE", nil)
		m.emit("positionClosed", p.Symbol)
	}
	if len(ghost) > 0 {
		m.emit("position", m.Positions())
	}
	return len(ghost)
}

// trailingTriggered 移动止损触发：峰值浮盈先达到阈值，回撤再达到阈值才离场（空头镜像）。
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
	v := m.ledger.RealizedToday()
	for _, p := range m.positions {
		v += p.UnrealizedPnL
	}
	return v
}

func (m *Manager) Cash() float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ledger.Cash()
}

// Equity 现金 + 持仓市值/保证金与浮盈（空头保证金在开仓时已从现金扣除）。
func (m *Manager) Equity() float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	v := m.ledger.Cash()
	for _, p := range m.positions {
		if p.Side == "SHORT" {
			v += p.Qty*p.EntryPrice + p.UnrealizedPnL - m.ledger.OpenFee(p.Symbol)
		} else {
			cur := p.CurrentPrice
			if cur <= 0 {
				cur = p.EntryPrice
			}
			v += p.Qty * cur
		}
	}
	return v
}

func (m *Manager) Halted() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.halted
}

func (m *Manager) SetHalted(h bool, reason string) {
	m.mu.Lock()
	changed := m.halted != h
	m.halted = h
	if changed {
		m.persistStateLocked()
	}
	m.mu.Unlock()
	if changed {
		slog.Warn("kill switch toggled", "halted", h, "reason", reason)
		if m.st != nil {
			_ = m.st.AppendEvent("killswitch", fmt.Sprintf("halted=%v reason=%s", h, reason))
		}
		m.RecordAudit(model.AuditEvent{
			Kind:   "HALT",
			Symbol: "SYSTEM",
			Reason: reason,
			Detail: fmt.Sprintf("halted=%v", h),
		})
		if m.nt != nil {
			m.nt.SendAsync("风控熔断状态变更", fmt.Sprintf("halted=%v reason=%s", h, reason))
		}
		m.emit("status", nil)
	}
}

// SetBroker 运行时替换执行通道（市场切换时按新市场重建通道）；与在途开仓通过 openMu 串行。
func (m *Manager) SetBroker(b Broker) {
	m.openMu.Lock()
	defer m.openMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.broker = b
}

// OpenManual 手动做多/做空（UI 使用），构造等价信号走同一风控与账本。
func (m *Manager) OpenManual(ctx context.Context, symbol, side string, usdt float64) (*model.Order, error) {
	cfg := m.cfg()
	if usdt <= 0 {
		usdt = cfg.Risk.MaxOrderUSDT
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
