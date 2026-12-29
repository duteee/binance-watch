package main

import (
	"cmp"
	"context"
	"math"
	"slices"
	"sync"

	"binance-trader/internal/strategyx"
)

// Quote readers never wait on a strategy or broker. In a discontinuity keep
// price extremes and the latest trade, without treating them as continuous
// evidence for formulas, confirmation, or reversal.
type priceOverflow struct {
	mu       sync.Mutex
	byTarget map[eventTarget]*priceRange
}

type priceRange struct{ low, high, last strategyx.MarketEvent }

func (p *priceRange) include(e strategyx.MarketEvent) {
	if e.Type != strategyx.TriggerTrade || e.TimeMS <= 0 || !(e.Price > 0) || math.IsInf(e.Price, 0) {
		return
	}
	if p.low.TimeMS == 0 || e.Price < p.low.Price {
		p.low = e
	}
	if e.Price > p.high.Price {
		p.high = e
	}
	if e.TimeMS > p.last.TimeMS || e.TimeMS == p.last.TimeMS && e.Sequence >= p.last.Sequence {
		p.last = e
	}
}

func (p *priceRange) pending(version int64, id string) []pendingObservation {
	if p.last.TimeMS == 0 {
		return nil
	}
	events := []strategyx.MarketEvent{p.low, p.high, p.last}
	slices.SortStableFunc(events, func(a, b strategyx.MarketEvent) int {
		return cmp.Or(cmp.Compare(a.TimeMS, b.TimeMS), cmp.Compare(a.Sequence, b.Sequence))
	})
	var out []pendingObservation
	for i, e := range events {
		if i > 0 && e.Price == events[i-1].Price && e.TimeMS == events[i-1].TimeMS {
			continue
		}
		out = append(out, pendingObservation{input: e, version: version, entryID: id, protection: true, priceOnly: true})
	}
	return out
}

func (r *liveRunner) retainPrice(m eventMessage) {
	if m.reset || m.input.Type != strategyx.TriggerTrade || m.input.TimeMS > r.now().UnixMilli()+2000 {
		return
	}
	p := &r.clocks.overflow
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, t := range m.plan.topics[eventTopic{m.input.Symbol, m.input.Type}] {
		if !t.intrabar {
			continue
		}
		if p.byTarget == nil {
			p.byTarget = make(map[eventTarget]*priceRange)
		}
		if p.byTarget[t] == nil {
			p.byTarget[t] = &priceRange{}
		}
		p.byTarget[t].include(m.input)
	}
}

func (r *liveRunner) drainPrices(plan *eventPlan) {
	p := &r.clocks.overflow
	p.mu.Lock()
	batch := p.byTarget
	p.byTarget = nil
	p.mu.Unlock()
	for t, prices := range batch {
		if slices.Contains(plan.topics[eventTopic{prices.last.Symbol, strategyx.TriggerTrade}], t) {
			r.keepPrices(t.session, prices)
		}
	}
}

// Called on the runner only. Discard all ordinary observations on a reset.
func (r *liveRunner) keepPrices(s *liveSession, prices *priceRange) {
	queue := r.clocks.deferred[s]
	delete(r.clocks.deferred, s)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.def.Exits.Intrabar || s.state.Position == nil && !s.inFlightEntry {
		return
	}
	for _, x := range queue {
		if x.version == s.eventVersion && (x.entryID == "" || x.entryID == s.entryID) {
			prices.include(x.input)
		}
	}
	if pending := prices.pending(s.eventVersion, s.entryID); len(pending) > 0 {
		r.clocks.deferred[s] = pending
	}
}

func (r *liveRunner) protectPrice(ctx context.Context, s *liveSession, x pendingObservation) {
	if route, _ := r.currentSource(); route.epoch != r.sessionEpoch || route.universe != s.universe {
		return
	}
	s.mu.Lock()
	if s.state.Position == nil || x.entryID != "" && x.entryID != s.entryID {
		s.mu.Unlock()
		return
	}
	if s.inFlightExit || s.inFlightEntry {
		r.clocks.deferred[s] = append(r.clocks.deferred[s], x)
		s.mu.Unlock()
		return
	}
	ev := strategyx.NewEvaluator(s.candles, nil)
	events := s.engine.ProtectTrade(s.state, ev, len(s.candles)-1, x.input)
	d := s.decision(r.now(), true)
	def := s.def
	s.mu.Unlock()
	if len(events) > 0 {
		d.metrics = eventMetrics(nil, x.input)
		r.submitEvents(ctx, s, def, ev, events, d, nil)
	}
}
