package execution

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
)

// channelMu covers routing through settlement. Never hold mu across network calls.
func (m *Manager) finishFlight(sym string) {
	m.mu.Lock()
	delete(m.closing, sym)
	m.mu.Unlock()
}

type entryStore interface {
	SaveStateIf(model.RuntimeState, func(*sql.Tx, string) error) error
	CheckPortfolio(func(*sql.Tx, string) error) error
}

func checkEntry(sig model.Signal) func(*sql.Tx, string) error {
	return func(tx *sql.Tx, accountID string) error {
		return strategyx.CheckEntryActivation(tx, accountID, sig.StrategyID, sig.StrategyVersion, sig.SwitchRevision)
	}
}

func (m *Manager) reserveLocked(in *model.OrderIntent, cfg config.Config) error {
	in.ClientID = newClientID()
	in.TS = time.Now()
	if in.Kind == "OPEN" {
		if err := in.Signal.CheckEntryTime(in.TS); err != nil {
			return err
		}
	}
	in.Universe = cfg.Market.Universe
	in.Mode = m.broker.Mode()
	in.OrderType = cfg.Execution.OrderType
	if in.OrderType == "" {
		in.OrderType = "MARKET"
	}
	if in.OrderType == "LIMIT_IOC" && in.Kind != "OPEN" {
		in.LimitPrice = IOCPrice(in.RefPrice, in.TickSize, cfg.Execution.MaxSlippageBps, in.Side == "BUY")
	}
	m.pending[in.Symbol] = *in
	m.rememberOrder(in.Symbol, in.ClientID, 0)
	m.revision++
	var entry *model.Signal
	if in.Kind == "OPEN" && in.Mode == "live" && in.Signal.StrategyID != "" {
		entry = &in.Signal
	}
	if err := m.persistReportLocked(nil, nil, entry); err != nil {
		delete(m.pending, in.Symbol)
		return fmt.Errorf("委托预留写入失败: %w", err)
	}
	return nil
}

func (m *Manager) submitReserved(ctx context.Context, in model.OrderIntent, metrics map[string]float64, prior ...model.Activity) (*model.Order, float64, error) {
	var o model.Order
	var err error
	if b, ok := m.broker.(*BinanceBroker); ok && in.Kind == "OPEN" && in.Signal.StrategyID != "" {
		if gate, ok := m.st.(entryStore); ok {
			err = gate.CheckPortfolio(checkEntry(in.Signal))
		}
		m.mu.Lock()
		paused := len(m.locks) != 0 || m.draining > 0 || m.accountViewLocked().reason() != ""
		m.mu.Unlock()
		if err == nil && (paused || !b.entryAllowed(true)) {
			err = errors.New("账户已停开，取消未发送的策略委托")
		}
		if err != nil {
			o.Status = "CANCELED"
			return m.settle(ctx, in, o, err, metrics)
		}
	}
	owner := in.Signal
	if in.Kind != "OPEN" {
		m.mu.Lock()
		owner = m.orderOwnerLocked(in)
		m.mu.Unlock()
	}
	submitting := intentActivity(in, owner, model.Order{Status: "SUBMITTING"})
	submitting.Original = new(model.ActivityPublication)
	m.emit("activity", submitting)
	if in.Kind == "OPEN" {
		if err := in.Signal.CheckEntryTime(time.Now()); err != nil {
			o.Status = "CANCELED"
			return m.settle(ctx, in, o, err, metrics, append(prior, submitting)...)
		}
	}
	if b, ok := m.broker.(*BinanceBroker); ok {
		o, err = b.Submit(ctx, in)
	} else if b, ok := m.broker.(SmartBroker); ok {
		o.FilledPx, o.FilledQty, err = b.SmartOrder(ctx, in.Symbol, in.Side, in.Qty, in.RefPrice, in.TickSize)
	} else {
		o.FilledPx, o.FilledQty, err = m.broker.MarketOrder(ctx, in.Symbol, in.Side, in.Qty, in.RefPrice)
	}
	return m.settle(ctx, in, o, err, metrics, append(prior, submitting)...)
}

// PublishStrategyClose runs outside the ledger lock after a committed full
// close. An imported exit or expiry also ends the workflow's holding, without
// generating a tradable fill event.
func PublishStrategyClose(emit func(string, any), p model.Position, at time.Time) {
	if p.StrategyID != "" && len(p.ExitPolicy) != 0 {
		emit("strategyPositionClosed", model.StrategyClose{Position: p.Clone(), At: at})
	}
}

// settle is shared by synchronous reports and subsequent lookup by client ID.
// Nonterminal reports retain their reservation. No provisional shadow fills.
func (m *Manager) settle(ctx context.Context, in model.OrderIntent, o model.Order, err error, metrics map[string]float64, prior ...model.Activity) (*model.Order, float64, error) {
	sym, sig := in.Symbol, in.Signal
	opening := in.Kind == "OPEN"
	cfg := m.cfg()
	o.Symbol, o.Side, o.Qty, o.Price = sym, in.Side, in.Qty, in.RefPrice
	o.Universe = in.Universe
	o.Type, o.Mode, o.ClientID, o.Reason = in.OrderType, in.Mode, in.ClientID, in.Reason
	m.mu.Lock()
	// ImportExit already owns the symbol. A verified external fill must never
	// appear in a concurrently saved snapshot as a queryable local order.
	if in.Kind == "IMPORT" {
		if !m.closing[sym] || m.pending[sym].ClientID != "" || m.imported[orderKey(sym, o.ExchangeID)] {
			m.mu.Unlock()
			return nil, 0, errors.New("补记退出状态已变化，请重新核对")
		}
	} else if m.pending[sym].ClientID != in.ClientID {
		m.mu.Unlock()
		return nil, 0, fmt.Errorf("委托已处理或编号不一致")
	}
	m.rollDayLocked()
	pos := m.positions[sym]
	owner := m.orderOwnerLocked(in)
	m.revision++
	adding := opening && sig.IsAdd()
	if err == nil && (!positive(o.FilledPx) || !positive(o.FilledQty) || o.FilledQty > in.Qty ||
		(opening && !adding) != (pos == nil) || adding && !sig.MatchesScaleIn(pos, false)) {
		err = errUnknown
	}
	if err == nil && o.BaseFeeQty > 0 {
		if !positive(in.StepSize) {
			meta, _ := m.meta(sym)
			in.StepSize = meta.StepSize
		}
		if !opening || in.Universe != "spot" || sig.Side != "LONG" || !positive(in.StepSize) || o.BaseFeeQty >= o.FilledQty {
			err = errUnknown
		}
	}
	if err != nil {
		kind := "ENTRY_REJECTED"
		status := "REJECTED"
		if !opening {
			kind = "EXIT_FAILED"
		}
		if errors.Is(err, errUnknown) {
			kind = "ORDER_UNKNOWN"
			status = "UNKNOWN"
		} else {
			switch o.Status {
			case "CANCELED", "EXPIRED", "EXPIRED_IN_MATCH":
				status = o.Status
			}
			delete(m.pending, sym)
			if !opening && pos != nil && pos.StrategyID == "" && (pos.SLPrice > 0 || pos.TPPrice > 0) {
				pos.Protection = "unconfirmed"
				m.locks["protection:"+sym] = "平仓失败，保护需核对"
			}
			m.persistStateLocked()
		}
		m.mu.Unlock()
		// A failed execution has an audit row but no order journal row.
		failure := intentActivity(in, owner, model.Order{Status: status})
		failure.Original = new(model.ActivityPublication)
		m.emit("activity", failure)
		m.recordAudit(model.AuditEvent{Kind: kind, Symbol: sym, Side: in.Side, StrategyID: sig.StrategyID, RuleID: sig.RuleID, Price: in.RefPrice, Qty: in.Qty, Reason: in.Reason, Detail: in.ClientID + " " + err.Error()}, append(prior, failure))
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
	// The legacy journal normalizes terminal partials. Keep the original
	// exchange status for the activity so an expired remainder stays visible.
	terminal := o.Status
	o.Status = "FILLED"
	partial := q < in.Qty
	if partial {
		o.Status = "PARTIALLY_FILLED"
	}
	o = m.recordOrder(o)
	var realized float64
	var trade *model.TradeRecord
	var closed *model.Position
	if opening {
		short := sig.Side == "SHORT"
		if o.BaseFeeQty > 0 {
			q = m.chargeSpotBuy(sym, q, o.BaseFeeQty, px, in.StepSize)
		} else {
			m.ledger.OpenCharge(sym, q, px, short)
		}
		if adding {
			total := addQty(pos.Qty, q)
			pos.EntryPrice = (pos.Qty*pos.EntryPrice + q*px) / total
			pos.Qty = total
			pos.ScaleInSteps = append(slices.Clone(pos.ScaleInSteps), sig.AddStep)
			refreshPosition(pos, px)
		} else {
			// An order reservation can precede confirmation by multiple closes.
			// Start position clocks at the ledger's fill observation, not reservation.
			pos = &model.Position{Symbol: sym, Universe: in.Universe, Side: sig.Side, Qty: q, EntryClientID: in.ClientID, EntryPrice: px, CurrentPrice: px, HighestPrice: px, LowestPrice: px, TickSize: in.TickSize, EntryTS: o.UpdateTS,
				InitialQty: q, InitialPrice: px, InitialNotional: q * px,
				SignalType: string(sig.Type), EntryReason: sig.Reason, EntryMetrics: cloneMetrics(sig.Metrics), StrategyID: sig.StrategyID,
				StrategyName: sig.StrategyName, StrategyVersion: sig.StrategyVersion, RuleID: sig.RuleID, ExitPolicy: slices.Clone(sig.ExitPolicy), Protection: "none"}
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
			if q > 0 {
				m.positions[sym] = pos
			} else {
				pos = nil
			}
		}
	} else {
		before := *pos
		if q == pos.Qty {
			closed = &before
			realized = m.ledger.SettleClose(sym, pos.Side, q, pos.EntryPrice, px)
			delete(m.positions, sym)
			delete(m.locks, "residual:"+sym)
			delete(m.locks, "protection:"+sym)
			pos = nil
		} else {
			realized = m.ledger.SettlePartial(sym, pos.Side, q, pos.EntryPrice, px)
			pos.Qty = remainingQty(pos.Qty, q)
			pos.Reduced = true
			// The reduction is also an observed price for the remaining lots.
			// Keep the existing trailing-stop and valuation inputs unchanged.
			pos.ObservePrice(px)
			if in.ScaleOutStep > 0 {
				// Publish a fresh slice: Positions and RiskSnapshot hand out value copies.
				pos.ScaleOutSteps = append(slices.Clone(pos.ScaleOutSteps), in.ScaleOutStep)
			}
			refreshPosition(pos, pos.CurrentPrice)
			if in.Kind == "CLOSE" {
				m.locks["residual:"+sym] = fmt.Sprintf("全平仍剩 %g，需处理", pos.Qty)
			}
			if pos.StrategyID == "" {
				pos.EntryClientID = in.ClientID
			}
		}
		trade = m.buildTrade(before, q, px, realized, in.Reason, metrics, o.TS)
		trade.Universe = in.Universe
		if in.Kind == "IMPORT" {
			// Local observations may postdate this externally executed exit.
			trade.SetExcursions(0, 0)
		}
	}
	protect := pos != nil && pos.StrategyID == "" && (pos.TPPrice > 0 || pos.SLPrice > 0)
	var snapshot model.Position
	if protect {
		pos.Protection = "unconfirmed"
		m.locks["protection:"+sym] = "等待保护单确认"
		snapshot = *pos
	}
	m.applyLimitsLocked(cfg)
	_, atomicReport := m.st.(store.StateReportStore)
	report := o
	if terminal != "" {
		report.Status = terminal
	}
	notices := OrderActivities(intentActivity(in, owner, report), 0)
	journal := JournalOrder(o, prior, notices)
	saveErr := m.persistReportLocked(&journal, trade, nil)
	fill := model.SettledFill{Order: o, Price: px, PositionChanged: !opening || q > 0}
	if pos != nil {
		fill.PositionQty = pos.Qty
	}
	m.mu.Unlock()
	if saveErr == nil && closed != nil {
		PublishStrategyClose(m.emit, *closed, o.UpdateTS)
	}
	if saveErr == nil && in.Kind != "IMPORT" {
		m.emit("settledFill", fill)
	}
	var protection []model.Activity
	if protect {
		var protectionErr error
		protection, protectionErr = m.placeProtection(ctx, snapshot)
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
	if !atomicReport && m.st != nil {
		if writeErr := m.st.AppendOrder(journal); writeErr != nil {
			m.storageFailure("订单记录", writeErr)
		}
		if as, ok := m.st.(store.AuditStore); ok && trade != nil {
			if writeErr := as.AppendTrade(*trade); writeErr != nil {
				m.storageFailure("平仓记录", writeErr)
			}
		}
	}
	for _, notice := range notices {
		m.emit("activity", notice)
	}
	for i := range protection {
		protection[i].Original = new(model.ActivityPublication)
		m.emit("activity", protection[i])
	}
	m.emit("order", o)
	m.emit("position", m.Positions())
	// Protection receipts arrive after the original fill transaction.
	// Preserve them with the existing entry or close audit.
	if opening {
		m.recordAudit(model.AuditEvent{Kind: "ENTRY_FILLED", Symbol: sym, Side: sig.Side, StrategyID: sig.StrategyID, RuleID: sig.RuleID, Price: px, Qty: q, Reason: sig.Reason, Detail: fmt.Sprintf("%s %s %s @ %g × %g", in.ClientID, in.OrderType, o.Status, px, q), Metrics: cloneMetrics(sig.Metrics)}, protection)
	} else {
		kind := "SCALE_OUT"
		if pos == nil {
			kind = "EXIT_FILLED"
			m.emit("positionClosed", sym)
		}
		m.publishTrade(*trade, kind, protection)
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
