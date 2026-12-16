package execution

import (
	"context"
	"errors"
	"fmt"
	"time"

	"binance-trader/internal/model"
)

// channelMu covers routing through settlement. Never hold mu across network calls.
func (m *Manager) finishFlight(sym string) {
	m.mu.Lock()
	delete(m.closing, sym)
	m.mu.Unlock()
}

func (m *Manager) execute(ctx context.Context, in model.OrderIntent, metrics map[string]float64) (*model.Order, float64, error) {
	cfg := m.cfg()
	in.ClientID = newClientID()
	in.TS = time.Now()
	in.Universe = cfg.Market.Universe
	in.Mode = m.broker.Mode()
	in.OrderType = cfg.Execution.OrderType
	if in.OrderType == "" {
		in.OrderType = "MARKET"
	}
	m.mu.Lock()
	m.rollDayLocked()
	if in.Kind == "OPEN" {
		m.checkLimitsLocked(cfg)
		if err := m.grossLimitLocked(cfg, in.Qty*in.RefPrice); err != nil {
			m.mu.Unlock()
			return nil, 0, err
		}
		if m.blockedLocked() || m.closing[in.Symbol] || m.positions[in.Symbol] != nil {
			m.mu.Unlock()
			return nil, 0, fmt.Errorf("订单提交前复核未通过")
		}
		m.closing[in.Symbol] = true
		defer m.finishFlight(in.Symbol)
	}
	m.pending[in.Symbol] = in
	m.rememberOrder(in.Symbol, in.ClientID, 0)
	m.revision++
	if err := m.persistStateLocked(); err != nil {
		delete(m.pending, in.Symbol)
		m.mu.Unlock()
		return nil, 0, fmt.Errorf("委托预留写入失败: %w", err)
	}
	m.mu.Unlock()

	var o model.Order
	var err error
	if b, ok := m.broker.(*BinanceBroker); ok {
		o, err = b.Submit(ctx, in)
	} else if b, ok := m.broker.(SmartBroker); ok {
		o.FilledPx, o.FilledQty, err = b.SmartOrder(ctx, in.Symbol, in.Side, in.Qty, in.RefPrice, in.TickSize)
	} else {
		o.FilledPx, o.FilledQty, err = m.broker.MarketOrder(ctx, in.Symbol, in.Side, in.Qty, in.RefPrice)
	}
	return m.settle(ctx, in, o, err, metrics)
}

// settle is shared by synchronous reports and subsequent lookup by client ID.
// Nonterminal reports retain their reservation. No provisional shadow fills.
func (m *Manager) settle(ctx context.Context, in model.OrderIntent, o model.Order, err error, metrics map[string]float64) (*model.Order, float64, error) {
	sym, sig := in.Symbol, in.Signal
	opening := in.Kind == "OPEN"
	cfg := m.cfg()
	o.Symbol, o.Side, o.Qty, o.Price = sym, in.Side, in.Qty, in.RefPrice
	o.Type, o.Mode, o.ClientID, o.Reason = in.OrderType, in.Mode, in.ClientID, in.Reason
	m.mu.Lock()
	if m.pending[sym].ClientID != in.ClientID {
		m.mu.Unlock()
		return nil, 0, fmt.Errorf("委托已处理或编号不一致")
	}
	m.rollDayLocked()
	pos := m.positions[sym]
	m.revision++
	if err == nil && (!positive(o.FilledPx) || !positive(o.FilledQty) || o.FilledQty > in.Qty || opening != (pos == nil)) {
		err = errUnknown
	}
	if err != nil {
		kind := "ENTRY_REJECTED"
		if !opening {
			kind = "EXIT_FAILED"
		}
		if errors.Is(err, errUnknown) {
			kind = "ORDER_UNKNOWN"
		} else {
			delete(m.pending, sym)
			if !opening && pos != nil && pos.StrategyID == "" && (pos.SLPrice > 0 || pos.TPPrice > 0) {
				pos.Protection = "unconfirmed"
				m.locks["protection:"+sym] = "平仓失败，保护需核对"
			}
			m.persistStateLocked()
		}
		m.mu.Unlock()
		m.RecordAudit(model.AuditEvent{Kind: kind, Symbol: sym, Side: in.Side, StrategyID: sig.StrategyID, RuleID: sig.RuleID, Price: in.RefPrice, Qty: in.Qty, Reason: in.Reason, Detail: in.ClientID + " " + err.Error()})
		return nil, 0, err
	}
	delete(m.pending, sym)
	m.rememberOrder(sym, in.ClientID, o.ExchangeID)
	if in.Kind == "IMPORT" {
		if m.imported == nil {
			m.imported = map[string]bool{}
		}
		m.imported[orderKey(sym, o.ExchangeID)] = true
		m.locks["review"] = "已按交易所成交补记退出，待重新核对"
	}
	px, q := o.FilledPx, o.FilledQty
	o.Status = "FILLED"
	partial := q < in.Qty
	if partial {
		o.Status = "PARTIALLY_FILLED"
	}
	o = m.recordOrder(o)
	var realized float64
	var before model.Position
	if opening {
		short := sig.Side == "SHORT"
		m.ledger.OpenCharge(sym, q, px, short)
		pos = &model.Position{Symbol: sym, Universe: in.Universe, Side: sig.Side, Qty: q, EntryClientID: in.ClientID, EntryPrice: px, CurrentPrice: px, HighestPrice: px, LowestPrice: px, TickSize: in.TickSize, EntryTS: in.TS,
			SignalType: string(sig.Type), EntryReason: sig.Reason, EntryMetrics: cloneMetrics(sig.Metrics), StrategyID: sig.StrategyID,
			StrategyName: sig.StrategyName, StrategyVersion: sig.StrategyVersion, RuleID: sig.RuleID, ExitPolicy: sig.ExitPolicy, Protection: "none"}
		if sig.StrategyID != "" {
			pos.Protection = "strategy"
		} else {
			direction := 1.0
			if short {
				direction = -1
			}
			if tp := cfg.Risk.TakeProfitPct; tp > 0 {
				pos.TPPrice = RoundPrice(px*(1+direction*tp/100), in.TickSize)
			}
			if sl := cfg.Risk.StopLossPct; sl > 0 {
				pos.SLPrice = RoundPrice(px*(1-direction*sl/100), in.TickSize)
			}
		}
		m.positions[sym] = pos
	} else {
		before = *pos
		if q == pos.Qty {
			realized = m.ledger.SettleClose(sym, pos.Side, q, pos.EntryPrice, px)
			delete(m.positions, sym)
			delete(m.locks, "residual:"+sym)
			delete(m.locks, "protection:"+sym)
			pos = nil
		} else {
			realized = m.ledger.SettlePartial(sym, pos.Side, q, pos.EntryPrice, px)
			pos.Qty = remainingQty(pos.Qty, q)
			refreshPosition(pos, pos.CurrentPrice)
			if in.Kind == "CLOSE" {
				m.locks["residual:"+sym] = fmt.Sprintf("全平仍剩 %g，需处理", pos.Qty)
			}
			if pos.StrategyID == "" {
				pos.EntryClientID = in.ClientID
			}
		}
	}
	protect := pos != nil && pos.StrategyID == "" && (pos.TPPrice > 0 || pos.SLPrice > 0)
	var snapshot model.Position
	if protect {
		pos.Protection = "unconfirmed"
		m.locks["protection:"+sym] = "等待保护单确认"
		snapshot = *pos
	}
	m.checkLimitsLocked(cfg)
	saveErr := m.persistStateLocked()
	m.mu.Unlock()
	if protect {
		protectionErr := m.broker.PlaceTPSL(ctx, snapshot)
		m.mu.Lock()
		if protectionErr != nil {
			m.locks["protection:"+sym] = "保护单未确认，请核对"
		} else {
			delete(m.locks, "protection:"+sym)
			pos.Protection = "local"
			if _, ok := m.broker.(*BinanceBroker); ok && (in.Universe == "futures" || snapshot.TPPrice > 0 && snapshot.SLPrice > 0) {
				pos.Protection = "submitted"
			}
		}
		m.persistStateLocked()
		m.mu.Unlock()
		if protectionErr != nil {
			m.auditControl("保护单未确认 " + sym + "，请核对交易所委托")
		}
	}
	if m.st != nil {
		if writeErr := m.st.AppendOrder(o); writeErr != nil {
			m.setLock("storage", "订单记录写入失败")
		}
	}
	m.emit("order", o)
	m.emit("position", m.Positions())
	if opening {
		m.RecordAudit(model.AuditEvent{Kind: "ENTRY_FILLED", Symbol: sym, Side: sig.Side, StrategyID: sig.StrategyID, RuleID: sig.RuleID, Price: px, Qty: q, Reason: sig.Reason, Detail: fmt.Sprintf("%s %s %s @ %g × %g", in.ClientID, in.OrderType, o.Status, px, q), Metrics: cloneMetrics(sig.Metrics)})
	} else {
		kind := "SCALE_OUT"
		if pos == nil {
			kind = "EXIT_FILLED"
			m.emit("positionClosed", sym)
		}
		m.recordTradeAndAudit(before, q, px, realized, in.Reason, kind, metrics, o.TS)
	}
	if m.nt != nil {
		m.nt.SendAsync("委托成交", fmt.Sprintf("%s %s %s %g @ %g", sym, in.Side, o.Status, q, px))
	}
	if saveErr != nil {
		return &o, realized, fmt.Errorf("成交后账本写入失败，需对账: %w", saveErr)
	}
	if partial && in.Kind == "CLOSE" {
		return &o, realized, fmt.Errorf("部分成交 %g / %g，仍有残仓", q, in.Qty)
	}
	return &o, realized, nil
}
