package trading

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"

	"binance-trader/internal/execution"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

// Revalidate under the routing read lock, after any network waits. A replacement,
// an ongoing close or a switch back to the foreground retires this evaluation.
func (d *Desk) backgroundCurrent(h holding) (model.Position, string, bool) {
	p := h.Position
	if d.cfg().Market.Universe == p.Universe {
		return p, "", false
	}
	key := Ticket{Universe: p.Universe, Symbol: p.Symbol, MarginMode: p.MarginMode, Side: p.Side}.key()
	d.mu.Lock()
	defer d.mu.Unlock()
	current, ok := d.s.Open[key]
	if !ok || current.background != h.background || current.Position.EntryClientID != p.EntryClientID ||
		!current.Position.EntryTS.Equal(p.EntryTS) || current.Position.Qty != p.Qty {
		return p, "", false
	}
	var remainder string
	for _, o := range d.s.Pending {
		if o.Ticket.key() != key {
			continue
		}
		if !o.cancellableRemainder(p) {
			return p, "", false
		}
		remainder = o.Order.ClientID
	}
	return current.Position, remainder, true
}

// Explicit streams keep their own deduplication, windows and rule edges. The
// legacy close step intentionally reconstructs its state on a same-bar retry.
func (s *backgroundSession) stepEvent(p model.Position, e strategyx.MarketEvent, priceOnly bool) ([]strategyx.Event, *strategyx.Evaluator, int) {
	ev := s.eval
	if ev == nil {
		ev = strategyx.NewEvaluator(nil, nil)
	}
	if e.TimeMS < s.sampleMS || e.TimeMS-s.sampleMS > 30000 {
		// A late trade cannot see a later order book or a stale snapshot.
		ev = strategyx.NewEvaluator(ev.Candles, nil)
		if s.linked != nil {
			ev.SetMarket(p.Symbol, s.linked)
		}
	}
	tf := s.compiled.Def.Timeframe
	width := int64(strategyx.IntervalMinutes(tf)) * 60
	end := strategyx.MarketClosedAt(e.TimeMS/1000, tf)
	idx := sort.Search(len(ev.Candles), func(i int) bool { return ev.Candles[i].TS >= end }) - 1
	if idx >= 0 && ev.Candles[idx].TS+width != end {
		idx = -1
	}
	held := max(0, int((end-p.EntryTS.Unix()+width-1)/width))
	entryIdx := idx - held
	if s.events == nil {
		s.events = strategyx.NewState(p.Symbol)
		s.events.BindWorkflow(s.compiled.Def)
		s.events.RestorePosition(p, entryIdx)
	} else {
		st := s.events
		st.ShiftArmed(st.Position.EntryIdx - entryIdx)
		st.Position.EntryIdx, st.LastEntryIdx = entryIdx, entryIdx
		st.Position.SyncFills(p)
	}
	if s.def.Exits.Intrabar && e.Type == strategyx.TriggerTrade {
		if s.lastTS+width <= end {
			mergeObservedPrices(s.events.Position, s.state)
		}
		s.lastTradeMS = max(s.lastTradeMS, e.TimeMS)
	}
	engine := strategyx.NewEngine(s.compiled)
	if priceOnly {
		return engine.ProtectTrade(s.events, ev, idx, e), ev, idx
	}
	return engine.StepEvent(s.events, ev, idx, false, e), ev, idx
}

func (s *backgroundSession) clockEvents(p model.Position, price float64, atMS int64) ([]strategyx.Event, error) {
	var issue error
	timer := false
	for _, t := range s.triggers {
		var in strategyx.MarketEvent
		switch t.Type {
		case strategyx.TriggerTimer:
			if timer {
				continue
			}
			timer = true
			in = strategyx.MarketEvent{Type: t.Type, Symbol: p.Symbol, Price: price, TimeMS: atMS}
		case strategyx.TriggerBarClose:
			tf := t.Timeframe
			end := strategyx.MarketClosedAt(atMS/1000, tf)
			if end*1000 <= p.EntryTS.UnixMilli() || end <= s.lastClose[tf] {
				continue
			}
			var bars []model.Candle
			if s.linked != nil {
				bars = s.linked.Series[strategyx.SeriesKey{Symbol: p.Symbol, Timeframe: tf}]
			}
			if len(bars) == 0 && tf == s.def.Timeframe && s.eval != nil {
				bars = s.eval.Candles
			}
			if s.lastClose[tf] == 0 {
				s.lastClose[tf] = end - int64(strategyx.IntervalMinutes(tf))*60
			}
			closes, gap := strategyx.PendingCloses(p.Symbol, tf, s.lastClose[tf], end, bars)
			if gap {
				issue = fmt.Errorf("后台退出策略缺少原市场 %s 收盘线", tf)
			}
			for _, close := range closes {
				s.lastClose[tf] = close.TimeMS / 1000
				if out, _, _ := s.stepEvent(p, close, false); len(out) > 0 {
					return out, issue
				}
			}
			continue
		default:
			continue
		}
		if out, _, _ := s.stepEvent(p, in, false); len(out) > 0 {
			return out, issue
		}
	}
	return nil, issue
}

// StrategyEvent receives only the original market's independently sourced
// observations. Zero time marks a stream break, never a trading opportunity.
func (d *Desk) StrategyEvent(ctx context.Context, universe string, e strategyx.MarketEvent) error {
	if e.TimeMS == 0 && e.Type == strategyx.TriggerExternal {
		return d.backgroundEvent(ctx, universe, "", time.Time{}, e)
	}
	switch e.Type {
	case strategyx.TriggerTrade, strategyx.TriggerMark, strategyx.TriggerFunding, strategyx.TriggerPosition, strategyx.TriggerFill:
		return d.backgroundEvent(ctx, universe, "", time.Time{}, e)
	default:
		return errors.New("不支持此后台事件来源")
	}
}

// ModelExitEvent can only reduce a previously identified entry. Neither price
// nor account, market, position identity or routing is chosen by the model.
func (d *Desk) ModelExitEvent(ctx context.Context, universe, entryID string, e strategyx.MarketEvent) error {
	if entryID == "" || e.Type != strategyx.TriggerExternal || e.Model == "" || e.TimeMS <= 0 {
		return errors.New("缺少后台模型退出标识")
	}
	return d.backgroundEvent(ctx, universe, entryID, time.Time{}, e)
}

// ProtectBackgroundTrade consumes only the retained price extremes after an
// inbox overflow. It cannot advance any signal, confirmation or reversal.
func (d *Desk) ProtectBackgroundTrade(ctx context.Context, universe, entryID string, entryTS time.Time, e strategyx.MarketEvent) error {
	if entryID == "" || entryTS.IsZero() || e.Type != strategyx.TriggerTrade || e.TimeMS <= 0 || !valid(e.Price) {
		return errors.New("缺少后台价格保护数据或持仓标识")
	}
	return d.backgroundEvent(ctx, universe, entryID, entryTS, e)
}

// An execution failure can follow a partial fill, a pending cancellation or
// a missing exchange acknowledgement. Never report it as a rejected input.
type uncertainExit struct{ error }

func (err uncertainExit) Unwrap() error { return err.error }
func (uncertainExit) Uncertain() bool   { return true }

func (d *Desk) backgroundEvent(ctx context.Context, universe, entryID string, entryTS time.Time, e strategyx.MarketEvent) error {
	priceOnly := !entryTS.IsZero()
	var targets []holding
	foreground := d.cfg().Market.Universe
	if universe != foreground && e.Symbol != "" {
		d.mu.Lock()
		for key, h := range d.s.Open {
			p := h.Position
			if p.Universe != universe || p.Symbol != e.Symbol || p.StrategyID == "" || entryID != "" && p.EntryClientID != entryID ||
				priceOnly && !entryTS.Equal(p.EntryTS) {
				continue
			}
			h.syncBackground(foreground)
			d.s.Open[key] = h
			targets = append(targets, h)
		}
		d.mu.Unlock()
	}
	if entryID != "" && len(targets) != 1 {
		return errors.New("原后台持仓已变化")
	}
	var issue error
	for _, h := range targets {
		if err := d.receiveBackground(ctx, h, e, priceOnly); err != nil {
			issue = errors.Join(issue, err)
		}
	}
	return issue
}

func (d *Desk) receiveBackground(ctx context.Context, h holding, e strategyx.MarketEvent, priceOnly bool) error {
	s := h.background
	if err := s.prepare(h.Position); err != nil {
		return err
	}
	if priceOnly && !s.def.Exits.Intrabar {
		return nil
	}
	modelEvent := e.Type == strategyx.TriggerExternal
	if !slices.ContainsFunc(s.triggers, func(t strategyx.Trigger) bool { return t.Type == e.Type && (e.TimeMS == 0 || t.Model == e.Model) }) {
		if modelEvent {
			return errors.New("冻结退出规则未订阅该模型")
		}
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.TimeMS == 0 {
		if s.events != nil {
			s.events.ResetInput(e)
		}
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	d.routeMu.RLock()
	defer d.routeMu.RUnlock()
	p, remainder, ok := d.backgroundCurrent(h)
	if !ok {
		if modelEvent {
			return errors.New("原持仓已变化")
		}
		return nil
	}
	if age := time.Now().UnixMilli() - e.TimeMS; !priceOnly && age > model.EventEntryTTL.Milliseconds() || age < -2000 {
		if s.events != nil {
			s.events.ResetInput(e)
		}
		return errors.New("后台策略事件已过期")
	}
	if modelEvent {
		if time.Since(h.Updated) > 5*time.Second || !valid(p.CurrentPrice) {
			if s.events != nil {
				s.events.ResetInput(e)
			}
			return errors.New("后台退出行情已过期")
		}
		e.Price = p.CurrentPrice
	}
	// Retained protective prices may outlive the entry TTL. They must still
	// belong to this exact holding and cannot predate a more recent trade.
	if e.Type == strategyx.TriggerTrade && s.def.Exits.Intrabar && (e.TimeMS <= p.EntryTS.UnixMilli() || e.TimeMS < s.lastTradeMS) {
		return nil
	}
	out, ev, idx := s.stepEvent(p, e, priceOnly)
	if len(out) == 0 {
		return nil
	}
	req := execution.ExitRequest{Symbol: p.Symbol, EntryClientID: p.EntryClientID, EntryTS: p.EntryTS, ExpectedQty: p.Qty}
	err := d.applyBackgroundExits(ctx, s, p, req, remainder, ev, idx, out)
	if modelEvent && err != nil {
		return uncertainExit{err}
	}
	return err
}

// BackgroundMinutes reads only the matching position's original market cache.
// No public or signed network request is made on behalf of a model.
func (d *Desk) BackgroundMinutes(universe, symbol, entryID string) []model.Candle {
	d.mu.Lock()
	var s *backgroundSession
	for _, h := range d.s.Open {
		p := h.Position
		if p.Universe == universe && p.Symbol == symbol && p.EntryClientID == entryID {
			s = h.background
			break
		}
	}
	d.mu.Unlock()
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.eval == nil {
		return nil
	}
	if s.def.Timeframe == "1m" {
		return slices.Clone(s.eval.Candles)
	}
	if s.linked != nil {
		return slices.Clone(s.linked.Series[strategyx.SeriesKey{Symbol: symbol, Timeframe: "1m"}])
	}
	return nil
}
