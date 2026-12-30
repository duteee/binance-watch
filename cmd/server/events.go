package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/modelsignal"
	"binance-trader/internal/strategyx"
)

// Publishers only see immutable subscriptions. The account runner alone
// advances the session, for both bar closes and intrabar events.
type eventTopic struct{ symbol, kind string }
type eventTarget struct {
	intrabar   bool
	session    *liveSession
	generation int64
	id         string
	version    int
	revision   int64
}
type eventPlan struct {
	route             strategyRoute
	topics            map[eventTopic][]eventTarget
	books             map[string]bool
	allBooks          bool
	subscriptions     []market.QuoteSubscription
	background        map[backgroundKey]bool
	backgroundProtect map[backgroundKey][]backgroundEntry
}
type eventMessage struct {
	plan   *eventPlan
	input  strategyx.MarketEvent
	signal *modelsignal.Signal
	reset  bool
	ack    chan bool
	epoch  uint64
}
type eventInbox struct {
	overflow           priceOverflow
	closed             settledClosures
	fillsChanged       atomic.Bool
	ready              chan struct{}
	deferred           map[*liveSession][]pendingObservation
	plan               atomic.Pointer[eventPlan]
	in                 chan eventMessage
	lost               atomic.Uint64
	epoch              uint64
	fills              map[string]float64
	background         chan backgroundInput
	backgroundLoss     atomic.Uint64
	backgroundOverflow backgroundPriceOverflow
	backgroundReady    chan struct{}
}

func newEventInbox() eventInbox {
	return eventInbox{ready: make(chan struct{}, 1), deferred: map[*liveSession][]pendingObservation{}, in: make(chan eventMessage, 8192),
		background: make(chan backgroundInput, 1024), backgroundReady: make(chan struct{}, 1), fills: map[string]float64{}}
}

func (r *liveRunner) installClocks(route strategyRoute, desired map[string]*strategyx.Strategy, compiled map[string]*strategyx.Engine) {
	p := &eventPlan{route: route, topics: make(map[eventTopic][]eventTarget), books: make(map[string]bool)}
	// 首次装载可能早于监控池发现。新成分也需在创建会话之前就开始订阅。
	for id, engine := range compiled {
		if !engine.NeedsRealtimeBook() {
			continue
		}
		scope := desired[id].Scope
		if scope.Type == "symbol" {
			for _, sym := range scope.Symbols {
				p.books[strings.ToUpper(strings.TrimSpace(sym))] = true
			}
		} else {
			p.allBooks = true
		}
	}
	for _, sess := range r.sessions {
		def := sess.def
		// 收盘策略与冻结退出也可引用实时价差，不限于显式事件策略。
		if !p.allBooks && sess.engine.NeedsRealtimeBook() {
			p.books[sess.state.Symbol] = true
		}
		if !def.UsesEvents() {
			continue
		}
		sym := sess.state.Symbol
		for _, t := range def.Triggers() {
			key := eventTopic{sym, t.Type}
			if t.Type == strategyx.TriggerBarClose {
				continue
			}
			if slices.ContainsFunc(p.topics[key], func(x eventTarget) bool { return x.session == sess }) {
				continue
			}
			p.topics[key] = append(p.topics[key], eventTarget{def.Exits.Intrabar, sess, sess.eventVersion, def.ID, def.Version, def.SwitchRevision})
			kind := t.Type
			if kind == strategyx.TriggerFunding {
				kind = strategyx.TriggerMark
			}
			if (kind == strategyx.TriggerMark || kind == strategyx.TriggerTrade) && len(p.topics[key]) == 1 {
				p.subscriptions = append(p.subscriptions, market.QuoteSubscription{Symbol: sym, Kind: kind})
			}
		}
	}
	old := r.clocks.plan.Load()
	if old != nil && old.route != route {
		clear(r.clocks.fills)
	}
	if _, ok := r.mgr.(backgroundDesk); ok {
		p.background, p.backgroundProtect = exitSubscriptions(route.universe, r.mgr.Positions())
	}
	r.clocks.plan.Store(p)
	if old == nil || old.route != route || old.allBooks != p.allBooks || !maps.Equal(old.books, p.books) {
		select {
		case r.bookChanges <- struct{}{}:
		default:
		}
	}
}

func (g *accountRunners) subscriptions(route strategyRoute) []market.QuoteSubscription {
	var out []market.QuoteSubscription
	g.byID.Range(func(_, v any) bool {
		if p := v.(*liveRunner).clocks.plan.Load(); p != nil && p.route == route {
			out = append(out, p.subscriptions...)
		}
		return true
	})
	return out
}

// Do not block the exchange reader, position manager, or a different account
// behind a slow strategy. A queue overrun invalidates continuity before use.
func (r *liveRunner) enqueue(m eventMessage) bool {
	if r.stopping.Load() || m.plan == nil || len(m.plan.topics[eventTopic{m.input.Symbol, m.input.Type}]) == 0 {
		return false
	}
	m.epoch = r.clocks.lost.Load()
	select {
	case r.clocks.in <- m:
		return true
	default:
		if m.signal == nil {
			r.retainPrice(m)
			if r.clocks.lost.Add(1) == 1 {
				slog.Error("策略事件积压，重置滚动窗口", "account", r.accountID)
			}
			select {
			case r.clocks.ready <- struct{}{}:
			default:
			}
		}
		return false
	}
}

func (g *accountRunners) publishQuote(route strategyRoute, q market.StrategyQuote) {
	g.routeQuote(q, func(r *liveRunner, p *eventPlan, e strategyx.MarketEvent) {
		if p.route == route {
			r.enqueue(eventMessage{plan: p, input: e, reset: q.Reset})
		}
	})
}

// Foreground and background consumers share the exchange's value convention.
// A mark-stream reset also invalidates the funding baseline.
func (g *accountRunners) routeQuote(q market.StrategyQuote, send func(*liveRunner, *eventPlan, strategyx.MarketEvent)) {
	if q.Reset {
		q.TimeMS = 0
	}
	e := strategyx.MarketEvent{Symbol: q.Symbol, Type: q.Kind, TimeMS: q.TimeMS, Sequence: q.Sequence, Price: q.Price, Volume: q.Volume, Value: &q.Price}
	if q.Kind == strategyx.TriggerTrade {
		e.Value = &q.Volume
	}
	g.byID.Range(func(_, v any) bool {
		r := v.(*liveRunner)
		p := r.clocks.plan.Load()
		if p == nil {
			return true
		}
		send(r, p, e)
		if q.Kind == strategyx.TriggerMark && (q.FundingPct != nil || q.Reset) {
			rate := e
			rate.Type, rate.Value = strategyx.TriggerFunding, q.FundingPct
			send(r, p, rate)
		}
		return true
	})
}

func (g *accountRunners) resetQuotes(route strategyRoute) {
	g.byID.Range(func(_, v any) bool {
		r := v.(*liveRunner)
		p := r.clocks.plan.Load()
		if p != nil && p.route == route {
			for key := range p.topics {
				switch key.kind {
				case strategyx.TriggerTrade, strategyx.TriggerMark, strategyx.TriggerFunding, strategyx.TriggerTimer:
					r.enqueue(eventMessage{plan: p, input: strategyx.MarketEvent{Type: key.kind, Symbol: key.symbol}, reset: true})
				}
			}
		}
		return true
	})
}

func (r *liveRunner) queueFill(fill model.SettledFill) {
	o := fill.Order
	p := r.clocks.plan.Load()
	if p == nil || o.FilledQty <= 0 || fill.Price <= 0 {
		return
	}
	// A limit order or a later reconciliation can open a position long
	// after executeEntry returned. Its next quote must see the actual fill
	// even if this strategy does not subscribe to fill or position events.
	background := o.Universe != "" && p.route.universe != o.Universe
	if !background {
		r.clocks.fillsChanged.Store(true)
		select {
		case r.clocks.ready <- struct{}{}:
		default:
		}
	}
	id := o.ClientID
	if id == "" {
		id = fmt.Sprintf("%d-%d", o.ID, o.ExchangeID)
	}
	at := o.UpdateTS
	if at.IsZero() {
		at = r.now()
	}
	send := func(e strategyx.MarketEvent) {
		if background {
			r.sendBackground(p, o.Universe, e, "", nil)
		} else {
			r.enqueue(eventMessage{plan: p, input: e})
		}
	}
	e := strategyx.MarketEvent{Type: strategyx.TriggerFill, Symbol: o.Symbol, Price: fill.Price, TimeMS: at.UnixMilli(), Value: &o.FilledQty, ID: fmt.Sprintf("%s/%.17g", id, o.FilledQty)}
	send(e)
	if fill.PositionChanged {
		e.Type, e.Value = strategyx.TriggerPosition, &fill.PositionQty
		send(e)
	}
}

func (g *accountRunners) modelSignal(s modelsignal.Signal) error {
	denied := errors.New("策略会话不可用、授权已变更或行情已过期")
	v, ok := g.byID.Load(s.AccountID)
	if !ok {
		return denied
	}
	r := v.(*liveRunner)
	p := r.clocks.plan.Load()
	if p == nil || r.stopping.Load() {
		return denied
	}
	e := strategyx.MarketEvent{Type: strategyx.TriggerExternal, Symbol: s.Symbol, Model: s.Model, TimeMS: s.TimeMS, ID: s.ID, Features: s.Values}
	if p.route.universe != s.Universe {
		ack := make(chan error, 1)
		if s.ExitEntryID == "" || !r.sendBackground(p, s.Universe, e, s.ExitEntryID, ack) {
			return denied
		}
		select {
		case err := <-ack:
			var uncertain interface{ Uncertain() bool }
			if errors.As(err, &uncertain) && uncertain.Uncertain() {
				return modelsignal.ErrUncertain
			}
			return err
		case <-time.After(6 * time.Second):
			return modelsignal.ErrUncertain
		}
	}
	ack := make(chan bool, 1)
	if !r.enqueue(eventMessage{plan: p, input: e, signal: &s, ack: ack}) {
		return denied
	}
	select {
	case ok := <-ack:
		if ok {
			return nil
		}
	case <-time.After(6 * time.Second):
		return modelsignal.ErrUncertain
	}
	return denied
}

func (r *liveRunner) receive(ctx context.Context, m eventMessage) {
	accepted := false
	if m.ack != nil {
		defer func() { m.ack <- accepted }()
	}
	p := r.clocks.plan.Load()
	if r.stopping.Load() || p == nil || m.plan == nil || m.plan.route != p.route || ctx.Err() != nil {
		return
	}
	route, _ := r.currentSource()
	if p.route != route {
		return
	}
	e := m.input
	r.attachRecentFills()
	r.resetLostInputs(p)
	if m.epoch != r.clocks.epoch {
		r.retainPrice(m)
		if len(r.clocks.in) == 0 {
			r.drainPrices(p)
			r.flushObservations(ctx)
		}
		return
	}
	if r.clocks.epoch > 0 {
		r.drainPrices(p)
	}
	if len(r.clocks.deferred) != 0 {
		r.flushObservations(ctx)
	}
	now := r.now()
	if age := now.UnixMilli() - e.TimeMS; age > model.EventEntryTTL.Milliseconds() || age < -2000 {
		m.reset = true
	}
	if m.signal != nil {
		s := m.signal
		if s.Universe != route.universe || s.AccountID != r.accountID && !(s.AccountID == "legacy" && r.accountID == "") {
			return
		}
		px, ok := r.eng.RecentPrice(e.Symbol, now, 15*time.Second)
		m.reset = m.reset || !ok
		e.Price = px
	}
	if !m.reset && !acceptFill(r.clocks.fills, route.universe, e) {
		return
	}
	key := eventTopic{e.Symbol, e.Type}
	for _, target := range m.plan.topics[key] {
		if !slices.Contains(p.topics[key], target) {
			continue
		}
		sess := target.session
		if s := m.signal; s != nil {
			if target.id != s.StrategyID || target.version != s.Version || s.ExitEntryID == "" && target.revision != s.SwitchRevision {
				continue
			}
			if s.ExitEntryID != "" {
				sess.mu.Lock()
				owned := sess.entryID == s.ExitEntryID && sess.state.Position != nil
				sess.mu.Unlock()
				if !owned {
					continue
				}
			}
			if !slices.ContainsFunc(sess.def.Triggers(), func(t strategyx.Trigger) bool { return t.Type == e.Type && t.Model == e.Model }) {
				continue
			}
		}
		if m.reset {
			r.resetInput(sess, e)
			continue
		}
		if r.applyInput(ctx, sess, e, r.clocksData(route), m.signal, false) {
			accepted = true
		}
	}
}

func (r *liveRunner) resetInput(s *liveSession, e strategyx.MarketEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if queue := r.clocks.deferred[s]; len(queue) != 0 {
		var prices priceRange
		r.clocks.deferred[s] = slices.DeleteFunc(queue, func(x pendingObservation) bool {
			match := x.input.Type == e.Type && x.input.Model == e.Model
			if match && s.def.Exits.Intrabar && x.version == s.eventVersion && (x.entryID == "" || x.entryID == s.entryID) {
				prices.include(x.input)
			}
			return match
		})
		if prices.last.TimeMS > 0 {
			r.clocks.deferred[s] = append(r.clocks.deferred[s], prices.pending(s.eventVersion, s.entryID)...)
		}
	}
	s.state.ResetInput(e)
}

func (r *liveRunner) resetLostInputs(p *eventPlan) {
	if lost := r.clocks.lost.Load(); lost != r.clocks.epoch {
		r.clocks.epoch = lost
		for sess := range r.clocks.deferred {
			r.keepPrices(sess, &priceRange{})
		}
		for topic, targets := range p.topics {
			for _, t := range targets {
				t.session.mu.Lock()
				t.session.state.ResetEventStream(topic.kind)
				t.session.mu.Unlock()
			}
		}
		r.mgr.RecordAudit(model.AuditEvent{Kind: "STRATEGY_WARNING", Universe: p.route.universe, Reason: "事件缓冲区已满，跳过积压行情，重新预热时间窗口"})
	}
}

func (r *liveRunner) clocksData(route strategyRoute) *strategyx.MarketData {
	if r.references.route == route {
		return r.references.data
	}
	return nil
}
func (r *liveRunner) tickTimers(ctx context.Context) {
	p := r.clocks.plan.Load()
	if p == nil {
		return
	}
	route, _ := r.currentSource()
	if route != p.route {
		return
	}
	now := r.now()
	for key, targets := range p.topics {
		if key.kind != strategyx.TriggerTimer {
			continue
		}
		px, ok := r.eng.RecentPrice(key.symbol, now, 15*time.Second)
		if !ok {
			for _, t := range targets {
				r.resetInput(t.session, strategyx.MarketEvent{Type: key.kind})
			}
			continue
		}
		for _, t := range targets {
			r.evaluateEvent(ctx, t.session, strategyx.MarketEvent{Symbol: key.symbol, Type: key.kind, Price: px, TimeMS: now.Unix() * 1000}, r.clocksData(route))
		}
	}
}

// A terminal report may repeat the last partial fill. Keep cumulative watermarks
// per original order, including full client IDs containing a slash.
func acceptFill(fills map[string]float64, universe string, e strategyx.MarketEvent) bool {
	if e.Type != strategyx.TriggerFill {
		return true
	}
	if e.Value == nil {
		return false
	}
	client := e.ID
	if i := strings.LastIndexByte(client, '/'); i >= 0 {
		client = client[:i]
	}
	key := universe + "|" + e.Symbol + "|" + client
	if *e.Value <= fills[key] {
		return false
	}
	if len(fills) >= 8192 {
		for k := range fills {
			delete(fills, k)
			break
		}
	}
	fills[key] = *e.Value
	return true
}
