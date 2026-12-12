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
	halted    bool
	orderSeq  atomic.Int64
}

func NewManager(cfg func() config.Config, mkt MarketView, broker Broker, st store.Store, nt Notifier, onEvent func(string, any)) *Manager {
	c := cfg()
	m := &Manager{
		cfg: cfg, mkt: mkt, broker: broker, st: st, nt: nt, onEvent: onEvent,
		positions: map[string]*model.Position{},
		closing:   map[string]bool{},
		ledger:    NewLedger(c.Risk.CapitalUSDT),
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
	}
	return m
}

// rollDayLocked 须持 m.mu 调用：账本跨日复位时同步解除熔断，次日自动恢复开仓。
func (m *Manager) rollDayLocked() {
	if m.ledger.RollDayIfNeeded() {
		m.halted = false
		slog.Info("daily risk counters reset", "day", todayKey())
	}
}

// meta 单币种元数据 O(1) 查表（原实现每次遍历 Metas() 全量拷贝过滤，热路径浪费）。
func (m *Manager) meta(symbol string) (model.SymbolMeta, bool) {
	return m.mkt.Meta(symbol)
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

func (m *Manager) openSignal(ctx context.Context, sig model.Signal, usdtOverride float64) (*model.Order, error) {
	m.openMu.Lock()
	defer m.openMu.Unlock()
	cfg := m.cfg()
	m.mu.Lock()
	m.rollDayLocked()
	if m.halted {
		m.mu.Unlock()
		slog.Warn("open rejected: halted by kill switch", "symbol", sig.Symbol, "signal", sig.Type)
		return nil, fmt.Errorf("全局熔断已触发，拒绝新开仓")
	}
	if _, exists := m.positions[sig.Symbol]; exists {
		m.mu.Unlock()
		slog.Warn("open rejected: already positioned", "symbol", sig.Symbol, "signal", sig.Type)
		return nil, fmt.Errorf("该币种已有持仓，跳过重复下单")
	}
	if len(m.positions) >= cfg.Risk.MaxOpenPositions {
		m.mu.Unlock()
		slog.Warn("open rejected: max open positions reached", "symbol", sig.Symbol, "max", cfg.Risk.MaxOpenPositions)
		return nil, fmt.Errorf("已达最大同时持仓数 %d", cfg.Risk.MaxOpenPositions)
	}
	m.mu.Unlock()

	isShort := sig.Side == "SHORT"
	if isShort && (cfg.Market.Universe == "spot" || cfg.Market.Universe == "margin") && m.broker.Mode() == "live" {
		slog.Warn("open rejected: spot short unsupported", "symbol", sig.Symbol)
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
		slog.Warn("open rejected: no usable price", "symbol", sig.Symbol, "signalPrice", sig.Price)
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
		slog.Warn("open rejected: qty zero after step filter", "symbol", sig.Symbol, "usdt", usdt, "ref", ref)
		return nil, fmt.Errorf("数量步长过滤后数量为 0")
	}
	notional := qty * ref
	if hasMeta && meta.MinNotional > 0 && notional < meta.MinNotional {
		slog.Warn("open rejected: below MIN_NOTIONAL", "symbol", sig.Symbol, "notional", notional, "minNotional", meta.MinNotional)
		return nil, fmt.Errorf("名义价值 %.2f < MIN_NOTIONAL %.2f", notional, meta.MinNotional)
	}

	side := orderSideForOpen(sig.Side)
	filledPx, filledQty, err := m.broker.MarketOrder(ctx, sig.Symbol, side, qty, ref)
	if err != nil {
		slog.Warn("market order failed", "symbol", sig.Symbol, "side", side, "qty", qty, "refPrice", ref, "err", err)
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
		StrategyID: sig.StrategyID, StrategyVersion: sig.StrategyVersion, RuleID: sig.RuleID,
	}
	tp := cfg.Risk.TakeProfitPct / 100
	sl := cfg.Risk.StopLossPct / 100
	if isShort {
		pos.TPPrice = RoundPrice(filledPx*(1-tp), meta.TickSize)
		pos.SLPrice = RoundPrice(filledPx*(1+sl), meta.TickSize)
	} else {
		pos.TPPrice = RoundPrice(filledPx*(1+tp), meta.TickSize)
		pos.SLPrice = RoundPrice(filledPx*(1-sl), meta.TickSize)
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

func (m *Manager) recordOrder(o model.Order) model.Order {
	o.ID = m.orderSeq.Add(1)
	o.TS = time.Now()
	o.UpdateTS = o.TS
	return o
}

// ClosePosition 先原子认领持仓（从表中摘除，防监控循环与手动并发重复平仓），
// 通道下单失败时恢复持仓；成功后经账本结算并清理开仓费记录。返回订单与已实现盈亏。
func (m *Manager) ClosePosition(ctx context.Context, symbol, reason string) (*model.Order, float64, error) {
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

// ClosePositionFraction 分批平仓：只平当前持仓的 fraction 比例，剩余仓位保留。
// 与全平互斥经 closing 标记串行化（进行中时全平路径拒绝认领）；账本按比例分摊开仓费。
func (m *Manager) ClosePositionFraction(ctx context.Context, symbol, reason string, fraction float64) (*model.Order, float64, error) {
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
	side, entryPrice, curPrice := pos.Side, pos.EntryPrice, pos.CurrentPrice
	qty := pos.Qty * fraction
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
	closeSide := "SELL"
	if side == "SHORT" {
		closeSide = "BUY"
	}
	filledPx, filledQty, err := m.broker.MarketOrder(ctx, symbol, closeSide, qty, cur)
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
	if live := m.positions[symbol]; live != nil {
		live.Qty -= filledQty
		if live.Qty <= 1e-9 {
			delete(m.positions, symbol)
		}
	}
	m.mu.Unlock()

	if m.st != nil {
		_ = m.st.AppendOrder(order)
	}
	m.emit("order", order)
	m.emit("position", m.Positions())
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

		switch {
		case cfg.Risk.TakeProfitPct > 0 && pnlPct >= cfg.Risk.TakeProfitPct:
			toClose = append(toClose, pendingClose{p.Symbol, "止盈"})
		case cfg.Risk.StopLossPct > 0 && pnlPct <= -cfg.Risk.StopLossPct:
			toClose = append(toClose, pendingClose{p.Symbol, "止损"})
		case cfg.Risk.TrailingStopPct > 0 && trailingTriggered(liveSnap, hi, lo, cfg.Risk.TrailingStopPct):
			toClose = append(toClose, pendingClose{p.Symbol, "移动止损"})
		}
	}
	// 多持仓同时触发 TP/SL 时并发平仓（ClosePosition 原子认领保证幂等）。
	var wg sync.WaitGroup
	for _, c := range toClose {
		wg.Add(1)
		go func(c pendingClose) {
			defer wg.Done()
			if _, _, err := m.ClosePosition(ctx, c.symbol, c.reason); err != nil {
				slog.Warn("auto close failed", "symbol", c.symbol, "reason", c.reason, "err", err)
			}
		}(c)
	}
	wg.Wait()

	// 熔断：当日盈亏触及亏损上限
	if !m.Halted() && cfg.Risk.DailyLossLimitUSDT > 0 && m.DailyPnL() <= -cfg.Risk.DailyLossLimitUSDT {
		m.SetHalted(true, "当日亏损触及上限")
	}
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
