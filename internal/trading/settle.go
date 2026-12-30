package trading

import (
	"errors"
	"maps"
	"math"
	"slices"
	"time"

	"binance-trader/internal/execution"
	"binance-trader/internal/model"
	"binance-trader/internal/orderreport"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
)

func mark(h *holding, price, fx, underlying float64) {
	p := &h.Position
	// The first valuation is the opening fill itself.
	if !h.Updated.IsZero() {
		p.ObservePrice(price)
	}
	p.CurrentPrice = price
	p.HighestPrice = max(price, p.HighestPrice)
	p.LowestPrice = min(price, p.LowestPrice)
	h.FX, h.Underlying, h.Updated = fx, underlying, time.Now()
	p.UnrealizedPnL = h.Info.pnl(p.Qty, p.EntryPrice, price, fx, p.Side == "SHORT")
	p.UnrealizedPct = 100 * p.UnrealizedPnL / h.Info.value(p.Qty, p.EntryPrice, fx)
	h.Exposure = h.Info.value(p.Qty, price, fx)
	if p.Universe == "options" && p.Side == "SHORT" {
		h.Exposure = max(h.Exposure, underlying*p.Qty*h.Info.Unit)
	}
	p.ExposureUSDT = h.Exposure
}
func active(status string) bool {
	switch status {
	case "WAITING", "NEW", "PARTIALLY_FILLED", "TRIGGERED", "UNKNOWN", "SUBMITTING":
		return true
	}
	return false
}

func (d *Desk) publishOrder(o model.Order) {
	if d.portfolioStore == nil && d.st != nil && d.st.AppendOrder(o) != nil {
		d.failLog()
	}
	o.JournalActivities = nil
	d.emit("order", o)
}

// A manual close may target a strategy holding. Read its frozen attribution
// before applying a fill, while the exact entry is still present.
func (d *Desk) orderOwnerLocked(o intent) model.Signal {
	if o.Ticket.Action == "CLOSE" {
		p := d.s.Open[o.Ticket.key()].Position
		if p.EntryClientID == o.Ticket.EntryID {
			return model.Signal{StrategyID: p.StrategyID, StrategyName: p.StrategyName, RuleID: p.RuleID}
		}
	}
	return o.Signal
}

func (d *Desk) emitReservation(o *intent) {
	owner := o.Signal
	if o.Ticket.Action == "CLOSE" {
		d.mu.Lock()
		owner = d.orderOwnerLocked(*o)
		d.mu.Unlock()
	}
	a := o.orderActivity(owner)
	a.Original = new(model.ActivityPublication)
	o.priorActivities = append(o.priorActivities, a)
	d.emit("activity", a)
}

func (o intent) orderActivity(owner model.Signal) model.Activity {
	if o.Order.Price == 0 {
		o.Order.Price = o.Reference
		if !o.Triggered && o.Ticket.Trigger > 0 {
			o.Order.Price = o.Ticket.Trigger
		}
	}
	return execution.OrderActivity(o.Order, o.Ticket.Action, owner)
}

func (d *Desk) uncertainLocked(prev intent) (*model.Order, error) {
	if prev.Order.Status == "UNKNOWN" && prev.Order.Err == unknown.Error() {
		d.mu.Unlock()
		return &prev.Order, unknown
	}
	changed := prev.Order.Status != "UNKNOWN"
	owner := d.orderOwnerLocked(prev)
	prev.Order.Status = "UNKNOWN"
	prev.Order.Err = unknown.Error()
	prev.Order.UpdateTS = time.Now()
	var notices []model.Activity
	if changed {
		notices = []model.Activity{prev.orderActivity(owner)}
	}
	journal := execution.JournalOrder(prev.Order, prev.priorActivities, notices)
	prev.priorActivities = nil
	d.s.Pending[prev.Order.ClientID] = prev
	err := d.commit(&journal, nil)
	d.mu.Unlock()
	if err == nil || d.portfolioStore == nil {
		d.publishOrder(journal)
	}
	for _, a := range notices {
		d.emit("activity", a)
	}
	return &prev.Order, errors.Join(unknown, err)
}

func (h holding) entryValue() float64 {
	if h.EntryNotional > 0 {
		return h.EntryNotional
	}
	return h.Info.value(h.Position.Qty, h.Position.EntryPrice, h.FX)
}

func (o intent) matchesAdd(p *model.Position) bool {
	b := o.AddBase
	q := o.Order.FilledQty
	if b == nil || !valid(b.Qty) || !valid(b.Price) || !valid(b.Margin) || !valid(b.Notional) || b.Fee < 0 ||
		!o.Signal.MatchesScaleIn(p, q > 0) {
		return false
	}
	if o.BaseFee > 0 {
		_, q = execution.NetSpotQty(q, o.BaseFee, o.Info.Step, o.Info.MinQty)
	}
	q, px := b.merge(o.Info, q, o.Order.FilledPx)
	return p.Qty == q && samePrice(p.EntryPrice, px)
}

func (b entryBasis) merge(i instrument, q, price float64) (float64, float64) {
	if q == 0 {
		return b.Qty, b.Price
	}
	return execution.RoundDown(b.Qty+q, i.Step), i.avg(b.Qty, b.Price, q, price)
}

func (d *Desk) closeTrade(h holding, qty, exit, fx, fees float64, at time.Time, reason string, metrics map[string]float64) model.TradeRecord {
	p := h.Position
	notional := h.entryValue() * qty / p.Qty
	gross := h.Info.pnl(qty, p.EntryPrice, exit, fx, p.Side == "SHORT")
	tr := model.TradeRecord{ID: d.next(), Universe: p.Universe, Mode: d.x.mode, Symbol: p.Symbol, Side: p.Side, StrategyID: p.StrategyID, StrategyName: p.StrategyName, StrategyVersion: p.StrategyVersion, RuleID: p.RuleID,
		Publication: &model.ActivityPublication{CaptureFirst: true},
		Qty:         qty, EntryPrice: p.EntryPrice, EntryNotionalUSDT: notional, ExitPrice: exit, EntryTS: p.EntryTS, ExitTS: at, HoldSec: int64(at.Sub(p.EntryTS).Seconds()),
		GrossPnL: gross, Fees: fees, NetPnL: gross - fees, PnLPct: 100 * (gross - fees) / notional, EntryReason: p.EntryReason, ExitReason: reason, EntryMetrics: p.EntryMetrics, ExitMetrics: metrics}
	tr.SetExcursions(p.ExcursionRange())
	return tr
}

// Apply only the increment of a cumulative report. An exchange may return
// the same partial fill on every poll and a final cancellation much later.
func (d *Desk) apply(o intent, status string, qty, avg float64, msg string) (*model.Order, error) {
	return d.applyReport(o, status, qty, avg, msg, nil)
}

func (d *Desk) applyReport(o intent, status string, qty, avg float64, msg string, reconciled *model.Activity) (*model.Order, error) {
	d.mu.Lock()
	id, t := o.Order.ClientID, o.Ticket
	prev, ok := d.s.Pending[id]
	if !ok {
		d.mu.Unlock()
		return nil, unknown
	}
	// Only the first report may carry pre-report facts. A local stop can
	// expire or be cancelled without ever reaching a submission attempt.
	if prev.Order.Status == "SUBMITTING" && len(o.priorActivities) != 0 {
		prev.priorActivities = o.priorActivities
	}
	if status != "WAITING" {
		o.priorActivities = nil
	}
	if qty < prev.Order.FilledQty || qty > prev.Order.Qty || math.IsNaN(qty) || qty > 0 && !valid(avg) || qty == prev.Order.FilledQty && qty > 0 && !samePrice(avg, prev.Order.FilledPx) {
		return d.uncertainLocked(prev)
	}
	delta := qty - prev.Order.FilledQty
	owner := d.orderOwnerLocked(prev)
	paperEntry := d.x.mode == Paper && prev.strategyEntry() && delta > 0
	if paperEntry && d.entryPausedLocked() {
		status, qty, avg, delta, msg = "CANCELED", prev.Order.FilledQty, prev.Order.FilledPx, 0, errEntryPaused.Error()
	}
	// Keep the last durable reservation if SQLite cannot publish the fill.
	// A subsequent original-ID query can then book the same delta exactly once.
	prior := d.s
	if d.portfolioStore != nil {
		d.s.Pending = maps.Clone(prior.Pending)
		d.s.Open = maps.Clone(prior.Open)
		d.s.Dust = maps.Clone(prior.Dust)
		d.s.Locks = maps.Clone(prior.Locks)
	}
	var closed *model.Position
	var trade *model.TradeRecord
	var fill model.SettledFill
	if delta > 0 {
		px := avg
		if prev.Order.FilledQty > 0 {
			if o.Info.Inverse {
				px = delta / (qty/avg - prev.Order.FilledQty/prev.Order.FilledPx)
			} else {
				px = (qty*avg - prev.Order.FilledQty*prev.Order.FilledPx) / delta
			}
		}
		if !valid(px) || t.limit() && !orderreport.WithinLimit(o.Order.Side, px, t.Price) {
			return d.uncertainLocked(prev)
		}
		h, exists := d.s.Open[t.key()]
		beforeQty := h.Position.Qty
		fill.Price = px
		fee := o.Info.value(delta, px, o.FX) * feeRate
		if t.Action == "OPEN" {
			if prev.Signal.IsAdd() || prev.AddBase != nil {
				if !exists || !prev.matchesAdd(&h.Position) {
					return d.uncertainLocked(prev)
				}
			} else if exists && h.Position.EntryClientID != id {
				return d.uncertainLocked(prev)
			}
			if !exists {
				s := o.Signal
				h = holding{Info: o.Info, Hedge: o.Hedge, Borrow: t.Borrow, Position: model.Position{EntryClientID: id, EntryTS: time.Now(), Symbol: t.Symbol, Universe: t.Universe, Side: t.Side, TickSize: o.Info.Tick,
					MarginMode: t.MarginMode, Leverage: o.Leverage, HighestPrice: px, LowestPrice: px, StrategyID: s.StrategyID, RuleID: s.RuleID, StrategyName: s.StrategyName, StrategyVersion: s.StrategyVersion, ExitPolicy: slices.Clone(s.ExitPolicy),
					EntryReason: s.Reason, EntryMetrics: maps.Clone(s.Metrics), Protection: "local"}}
			}
			p := &h.Position
			notional := o.Info.value(delta, px, o.FX)
			cost := notional
			if t.Universe == "options" && t.Side == "SHORT" {
				cost = max(cost, delta*o.Underlying*o.Info.Unit)
			}
			cost /= float64(o.Leverage)
			if prev.AddBase != nil {
				h.EntryNotional = prev.EntryCost * float64(o.Leverage)
			} else if exists {
				h.EntryNotional = h.entryValue()
			}
			h.EntryNotional += notional
			// Keep the cumulative debits on the intent even when a first
			// fill is too small for a position. An old pending order may
			// only have the previously booked amounts on the holding.
			if prev.EntryCost == 0 && exists && prev.AddBase == nil {
				prev.EntryCost, prev.OtherFees = h.Margin, h.Fee
			}
			if o.BaseFee > prev.BaseFee {
				fee = 0
			}
			o.EntryCost, o.OtherFees = prev.EntryCost+cost, prev.OtherFees+fee
			h.Margin, h.Fee = o.EntryCost, o.OtherFees
			p.Qty, p.EntryPrice = qty, avg
			if o.BaseFee > 0 {
				// The exchange has already taken this fee from the coins.
				// Split cumulative cost again after each partial fill, since
				// prior dust may become a tradable lot with the next fill.
				net, sellable := execution.NetSpotQty(qty, o.BaseFee, o.Info.Step, o.Info.MinQty)
				if !valid(net) || o.BaseFee < prev.BaseFee {
					return d.uncertainLocked(prev)
				}
				p.Qty = sellable
				total := o.EntryCost
				h.Fee += total * o.BaseFee / qty
				h.Margin = total * p.Qty / qty
				h.EntryNotional = h.Margin
				delete(d.s.Dust, id)
				if rest := net - p.Qty; rest > o.Info.Step*1e-8 {
					d.s.Dust[id] = Residual{Universe: t.Universe, Symbol: t.Symbol, Asset: o.Info.Base, MarginMode: t.MarginMode, Qty: rest, Cost: total * rest / qty, Borrow: t.Borrow}
				}
			}
			if base := prev.AddBase; base != nil {
				h.Margin += base.Margin
				h.Fee += base.Fee
				h.EntryNotional += base.Notional
				p.Qty, p.EntryPrice = base.merge(o.Info, p.Qty, p.EntryPrice)
				if prev.Order.FilledQty == 0 {
					p.ScaleInSteps = append(slices.Clone(p.ScaleInSteps), prev.Signal.AddStep)
				}
			} else {
				p.InitialQty, p.InitialPrice, p.InitialNotional = p.Qty, p.EntryPrice, h.EntryNotional
			}
			d.s.Cash -= cost + fee
			if p.Qty > 0 {
				mark(&h, px, o.FX, o.Underlying)
				d.s.Open[t.key()] = h
			} else {
				delete(d.s.Open, t.key())
				delete(d.problems, t.key())
			}
		} else {
			p := h.Position
			if !exists || p.EntryClientID != t.EntryID || delta > p.Qty+o.Info.Step*1e-7 {
				return d.uncertainLocked(prev)
			}
			fraction := min(delta/p.Qty, 1)
			record := d.closeTrade(h, delta, px, o.FX, fraction*h.Fee+fee, time.Now(), o.Order.Reason, o.Signal.Metrics)
			trade = &record
			d.s.Cash += fraction*h.Margin + trade.GrossPnL - fee
			if p.Qty-delta < o.Info.Step*1e-7 {
				delete(d.s.Open, t.key())
				delete(d.problems, t.key())
				closed = &p
			} else {
				h.EntryNotional = h.entryValue() * (1 - fraction)
				h.Position.Qty = execution.RoundDown(math.Round((p.Qty-delta)/o.Info.Step)*o.Info.Step, o.Info.Step)
				h.Position.Reduced = true
				h.Margin *= 1 - fraction
				h.Fee *= 1 - fraction
				if o.Scale > 0 && !slices.Contains(p.ScaleOutSteps, o.Scale) {
					h.Position.ScaleOutSteps = append(slices.Clone(p.ScaleOutSteps), o.Scale)
				}
				mark(&h, px, o.FX, o.Underlying)
				d.s.Open[t.key()] = h
			}
		}
		fill.PositionChanged = d.s.Open[t.key()].Position.Qty != beforeQty
		for _, held := range d.s.Open {
			if p := held.Position; p.Symbol == t.Symbol && p.Universe == t.Universe {
				fill.PositionQty += p.Qty
			}
		}
		if t.Action == "OPEN" {
			rem := (o.Order.Qty - qty) / (o.Order.Qty - prev.Order.FilledQty)
			o.Reserve = prev.Reserve * rem
			o.Exposure = prev.Exposure * rem
		}
	}
	changed := prev.Acknowledged != o.Acknowledged || prev.Order.Status != status || delta > 0 || prev.Order.Err != msg || prev.ChildID != o.ChildID || prev.AlgoID != o.AlgoID || prev.Order.ExchangeID != o.Order.ExchangeID
	o.Order.Status = status
	o.Order.FilledQty = qty
	o.Order.FilledPx = avg
	o.Order.Err = msg
	if changed {
		o.Order.UpdateTS = time.Now()
	}
	if active(status) {
		d.s.Pending[id] = o
	} else {
		delete(d.s.Pending, id)
		delete(d.problems, id)
		d.s.Recent = append(d.s.Recent, o.Order)
		if len(d.s.Recent) > 2000 {
			d.s.Recent = d.s.Recent[1:]
		}
	}
	var err error
	if delta > 0 {
		d.advanceRiskLocked()
	}
	var order *model.Order
	var notices []model.Activity
	if changed || o.Extreme != prev.Extreme || o.Triggered != prev.Triggered {
		if changed {
			// A changed error, child ID or acknowledgement alone is no
			// additional fill. Polls report cumulative quantities.
			if delta > 0 || prev.Order.Status != status && status != "PARTIALLY_FILLED" {
				notices = execution.OrderActivities(o.orderActivity(owner), prev.Order.FilledQty)
			}
			if reconciled != nil {
				reconciled.TS = o.Order.UpdateTS
				notices = append(notices, *reconciled)
			}
			journal := execution.JournalOrder(o.Order, prev.priorActivities, notices)
			if reconciled != nil {
				// Its live callback follows the operator's audit, retaining the
				// binding captured with this cancellation transaction.
				last := len(notices) - 1
				*reconciled = notices[last]
				notices = notices[:last]
			}
			order = &journal
		}
		// Only simulated fills can be suppressed. A signed fill is always
		// booked, even if the stop arrived before the exchange reply.
		if paperEntry && delta > 0 && d.portfolioStore != nil {
			err = d.portfolioStore.SavePortfolioIf(d.s, order, prev.checkStrategy)
			if errors.Is(err, strategyx.ErrInactiveStrategy) {
				d.s = prior
				d.mu.Unlock()
				return d.cancelUnsent(prev, err)
			}
		} else {
			err = d.commit(order, trade)
		}
		if err != nil && d.portfolioStore != nil {
			d.s = prior
			d.s.Locks["storage"] = "委托状态落盘失败，请核账"
			d.mu.Unlock()
			return &prev.Order, errors.New("委托状态落盘失败，已暂停开仓，请核账")
		}
	}
	d.mu.Unlock()
	if err == nil && closed != nil {
		execution.PublishStrategyClose(d.emit, *closed, o.Order.UpdateTS)
	}
	if err == nil && delta > 0 {
		fill.Order = o.Order
		d.emit("settledFill", fill)
	}
	if order != nil {
		d.publishOrder(*order)
		for _, a := range notices {
			d.emit("activity", a)
		}
	}
	if trade != nil {
		if st, ok := d.st.(store.AuditStore); d.portfolioStore == nil && ok && st.AppendTrade(*trade) != nil {
			d.failLog()
		}
		d.emit("trade", *trade)
	}
	if closed != nil && d.cfg().Market.Universe == t.Universe {
		d.emit("positionClosed", t.Symbol)
	}
	if err != nil {
		return &o.Order, errors.New("委托状态落盘失败，已暂停开仓，请核账")
	}
	return &o.Order, nil
}

// Sweep displayed depth once. Limit orders never cross their limit, IOC
// cancels the remainder and FOK cannot execute partially.
func (d *Desk) match(o intent, b book) (*model.Order, error) {
	t := o.Ticket
	if o.Info.expired(t.Universe, t.Symbol, time.Now()) {
		return d.apply(o, "EXPIRED", o.Order.FilledQty, o.Order.FilledPx, "合约到期")
	}
	qty, avg := o.Order.FilledQty, o.Order.FilledPx
	rows := b.bids
	if t.buy() {
		rows = b.asks
	}
	for _, l := range rows {
		if t.limit() && (t.buy() && l.price > t.Price || !t.buy() && l.price < t.Price) {
			break
		}
		delta := min(o.Order.Qty-qty, l.qty)
		if t.Action == "OPEN" && t.Amount > 0 {
			left := t.Amount - o.Info.value(qty, avg, b.fx)
			delta = min(delta, o.Info.size(left, l.price, b.fx, !t.limit()))
		}
		if delta <= 0 {
			break
		}
		avg = o.Info.avg(qty, avg, delta, l.price)
		qty += delta
	}
	status := "NEW"
	switch {
	case qty >= o.Order.Qty-o.Info.Step*1e-7:
		qty = o.Order.Qty
		status = "FILLED"
	case t.TIF == "FOK":
		status = "EXPIRED"
		qty = 0
		avg = 0
	case !t.limit() || t.TIF == "IOC":
		status = "EXPIRED"
	case qty > 0:
		status = "PARTIALLY_FILLED"
	}
	if qty > 0 && t.Action == "OPEN" {
		cost := o.Info.value(qty, avg, b.fx)
		r := d.RiskSnapshot()
		extra := o.Info.value(qty-o.Order.FilledQty, avg, b.fx)*(1/float64(o.Leverage)+feeRate) - o.Reserve
		available := r.Cash - r.Reserved
		if t.Portfolio {
			available = d.paperCollateral(r)
		}
		if cost > d.cfg().Risk.MaxOrderUSDT+1e-9 || t.Amount > 0 && cost > t.Amount+1e-9 || extra > available+1e-8 {
			status = "EXPIRED"
			qty = o.Order.FilledQty
			avg = o.Order.FilledPx
		}
	}
	return d.apply(o, status, qty, avg, "")
}
