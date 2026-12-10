package execution

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"sync"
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
	ledger    *Ledger
	halted    bool
	orderSeq  int64
}

func NewManager(cfg func() config.Config, mkt MarketView, broker Broker, st store.Store, nt Notifier, onEvent func(string, any)) *Manager {
	c := cfg()
	return &Manager{
		cfg: cfg, mkt: mkt, broker: broker, st: st, nt: nt, onEvent: onEvent,
		positions: map[string]*model.Position{},
		ledger:    NewLedger(c.Risk.CapitalUSDT),
	}
}

func (m *Manager) rollDayLocked() {
	if m.ledger.RollDayIfNeeded() {
		m.halted = false
		slog.Info("daily risk counters reset", "day", todayKey())
	}
}

func (m *Manager) meta(symbol string) (model.SymbolMeta, bool) {
	for _, x := range m.mkt.Metas() {
		if x.Symbol == symbol {
			return x, true
		}
	}
	return model.SymbolMeta{}, false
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

// OpenFromSignal 风控校验后开仓。现货 SHORT 仅记录信号不下单（返回业务错误说明原因）。
func (m *Manager) OpenFromSignal(ctx context.Context, sig model.Signal) (*model.Order, error) {
	return m.openSignal(ctx, sig, 0)
}

func (m *Manager) openSignal(ctx context.Context, sig model.Signal, usdtOverride float64) (*model.Order, error) {
	m.openMu.Lock()
	defer m.openMu.Unlock()
	cfg := m.cfg()
	m.mu.Lock()
	m.rollDayLocked()
	if m.halted {
		m.mu.Unlock()
		return nil, fmt.Errorf("全局熔断已触发，拒绝新开仓")
	}
	if _, exists := m.positions[sig.Symbol]; exists {
		m.mu.Unlock()
		return nil, fmt.Errorf("该币种已有持仓，跳过重复下单")
	}
	if len(m.positions) >= cfg.Risk.MaxOpenPositions {
		m.mu.Unlock()
		return nil, fmt.Errorf("已达最大同时持仓数 %d", cfg.Risk.MaxOpenPositions)
	}
	m.mu.Unlock()

	isShort := sig.Side == "SHORT"
	if isShort && cfg.Market.Universe == "spot" && m.broker.Mode() == "live" {
		return nil, fmt.Errorf("现货模式不支持做空，已仅记录信号")
	}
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
	if ref <= 0 {
		return nil, fmt.Errorf("无可用价格，放弃下单")
	}
	usdt := cfg.Risk.MaxOrderUSDT
	if usdtOverride > 0 && usdtOverride < usdt {
		usdt = usdtOverride
	}
	qty := usdt / ref
	if hasMeta && meta.StepSize > 0 {
		qty = RoundDown(qty, meta.StepSize)
	}
	if qty <= 0 {
		return nil, fmt.Errorf("数量步长过滤后数量为 0")
	}
	notional := qty * ref
	if hasMeta && meta.MinNotional > 0 && notional < meta.MinNotional {
		return nil, fmt.Errorf("名义价值 %.2f < MIN_NOTIONAL %.2f", notional, meta.MinNotional)
	}

	side := orderSideForOpen(sig.Side)
	filledPx, filledQty, err := m.broker.MarketOrder(ctx, sig.Symbol, side, qty, ref)
	if err != nil {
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
		SignalType: string(sig.Type), EntryTS: time.Now(),
	}
	tp := cfg.Risk.TakeProfitPct / 100
	sl := cfg.Risk.StopLossPct / 100
	if isShort {
		pos.TPPrice = RoundPrice(filledPx*(1-tp), metaTick(meta))
		pos.SLPrice = RoundPrice(filledPx*(1+sl), metaTick(meta))
	} else {
		pos.TPPrice = RoundPrice(filledPx*(1+tp), metaTick(meta))
		pos.SLPrice = RoundPrice(filledPx*(1-sl), metaTick(meta))
	}
	m.positions[sig.Symbol] = pos
	m.mu.Unlock()

	_ = m.broker.PlaceTPSL(ctx, *pos)
	if m.st != nil {
		_ = m.st.AppendOrder(order)
	}
	m.emit("order", order)
	m.emit("position", m.Positions())
	slog.Info("position opened", "symbol", sig.Symbol, "side", posSide, "qty", filledQty, "price", filledPx, "signal", sig.Type)
	if m.nt != nil {
		m.nt.SendAsync("开仓成交", fmt.Sprintf("%s %s 数量 %v 成交价 %.6g 信号 %s", sig.Symbol, posSide, filledQty, filledPx, sig.Type))
	}
	return &order, nil
}

func metaTick(m model.SymbolMeta) float64 { return m.TickSize }

func (m *Manager) recordOrder(o model.Order) model.Order {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.orderSeq++
	o.ID = m.orderSeq
	o.TS = time.Now()
	o.UpdateTS = o.TS
	return o
}

// ClosePosition 平仓（止盈/止损/手动/紧急）。返回平仓订单与已实现盈亏。
func (m *Manager) ClosePosition(ctx context.Context, symbol, reason string) (*model.Order, float64, error) {
	// 原子认领：先把持仓从表中摘除，杜绝并发重复平仓（监控循环与手动同时触发）。
	m.mu.Lock()
	pos, ok := m.positions[symbol]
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
	filledPx, filledQty, err := m.broker.MarketOrder(ctx, symbol, closeSide, pos.Qty, cur)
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
	m.mu.Unlock()

	if m.st != nil {
		_ = m.st.AppendOrder(order)
	}
	m.emit("order", order)
	m.emit("position", m.Positions())
	slog.Info("position closed", "symbol", symbol, "reason", reason, "realized", realized)
	if m.nt != nil {
		m.nt.SendAsync("平仓", fmt.Sprintf("%s %s 原因 %s 已实现盈亏 %.2f USDT", symbol, pos.Side, reason, realized))
	}
	return &order, realized, nil
}

// CloseAll 紧急全平。
func (m *Manager) CloseAll(ctx context.Context, reason string) int {
	n := 0
	for _, p := range m.Positions() {
		if _, _, err := m.ClosePosition(ctx, p.Symbol, reason); err == nil {
			n++
		} else {
			slog.Warn("close all failed for symbol", "symbol", p.Symbol, "err", err)
		}
	}
	return n
}

// MonitorTick 周期检查：浮盈更新、TP/SL/移动止损、熔断判定。由主循环定时调用。
func (m *Manager) MonitorTick(ctx context.Context) {
	cfg := m.cfg()
	m.mu.Lock()
	m.rollDayLocked()
	positions := make([]model.Position, 0, len(m.positions))
	for _, p := range m.positions {
		positions = append(positions, *p)
	}
	m.mu.Unlock()

	var toClose []struct {
		symbol string
		reason string
	}
	for _, p := range positions {
		cur, ok := m.mkt.Price(p.Symbol)
		if !ok || cur <= 0 {
			continue
		}
		m.mu.Lock()
		live := m.positions[p.Symbol]
		if live == nil {
			m.mu.Unlock()
			continue
		}
		live.CurrentPrice = cur
		if cur > live.HighestPrice {
			live.HighestPrice = cur
		}
		if live.LowestPrice == 0 || cur < live.LowestPrice {
			live.LowestPrice = cur
		}
		var pnlPct float64
		if live.Side == "SHORT" {
			pnlPct = (live.EntryPrice - cur) / live.EntryPrice * 100
		} else {
			pnlPct = (cur - live.EntryPrice) / live.EntryPrice * 100
		}
		live.UnrealizedPct = pnlPct
		if live.Side == "SHORT" {
			live.UnrealizedPnL = live.Qty * (live.EntryPrice - cur)
		} else {
			live.UnrealizedPnL = live.Qty * (cur - live.EntryPrice)
		}
		hi, lo := live.HighestPrice, live.LowestPrice
		m.mu.Unlock()

		switch {
		case cfg.Risk.TakeProfitPct > 0 && pnlPct >= cfg.Risk.TakeProfitPct:
			toClose = append(toClose, struct {
				symbol string
				reason string
			}{p.Symbol, "止盈"})
		case cfg.Risk.StopLossPct > 0 && pnlPct <= -cfg.Risk.StopLossPct:
			toClose = append(toClose, struct {
				symbol string
				reason string
			}{p.Symbol, "止损"})
		case cfg.Risk.TrailingStopPct > 0 && trailingTriggered(p, hi, lo, cfg.Risk.TrailingStopPct):
			toClose = append(toClose, struct {
				symbol string
				reason string
			}{p.Symbol, "移动止损"})
		}
	}
	for _, c := range toClose {
		if _, _, err := m.ClosePosition(ctx, c.symbol, c.reason); err != nil {
			slog.Warn("auto close failed", "symbol", c.symbol, "reason", c.reason, "err", err)
		}
	}

	// 熔断：当日盈亏触及亏损上限
	if !m.Halted() && cfg.Risk.DailyLossLimitUSDT > 0 && m.DailyPnL() <= -cfg.Risk.DailyLossLimitUSDT {
		m.SetHalted(true, "当日亏损触及上限")
	}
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
			v += p.Qty*p.EntryPrice + p.UnrealizedPnL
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
	m.mu.Unlock()
	if changed {
		slog.Warn("kill switch toggled", "halted", h, "reason", reason)
		if m.st != nil {
			_ = m.st.AppendEvent("killswitch", fmt.Sprintf("halted=%v reason=%s", h, reason))
		}
		if m.nt != nil {
			m.nt.SendAsync("风控熔断状态变更", fmt.Sprintf("halted=%v reason=%s", h, reason))
		}
		m.emit("status", nil)
	}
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
