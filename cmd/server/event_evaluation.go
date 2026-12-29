package main

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"binance-trader/internal/model"
	"binance-trader/internal/modelsignal"
	"binance-trader/internal/strategyx"
)

// Called on the runner goroutine. No need to fetch a separate 5m candle for
// every flat symbol in a wide pool when only an existing holding uses it.
func (s *liveSession) needsClose(tf string, end int64) bool {
	if end <= s.closeThrough[tf] || (s.memory != nil && s.state.Position == nil && end <= s.memory.saved.LastClose) {
		return false
	}
	return s.def.NeedsCloseInput(tf, end, s.state.Position)
}

func (s *liveSession) catchUpAfter(tf string) int64 {
	if first := s.missingClose[tf]; first > 0 {
		return first - int64(strategyx.IntervalMinutes(tf))*60
	}
	return s.closeThrough[tf]
}

// Collect confirmed closes before making a decision. Coincident timeframes
// compete by rule priority, independent of their subscription order.
func (r *liveRunner) closeInputs(sess *liveSession, asOf int64, data *strategyx.MarketData) []strategyx.MarketEvent {
	sym := sess.state.Symbol
	sess.retryClockAt = 0
	var clocks []strategyx.MarketEvent
	for _, t := range sess.def.Triggers() {
		if t.Type != strategyx.TriggerBarClose {
			continue
		}
		end := strategyx.MarketClosedAt(asOf, t.Timeframe)
		sess.mu.Lock()
		held := sess.state.Position != nil
		needed := sess.needsClose(t.Timeframe, end) && (end == asOf || held)
		sess.mu.Unlock()
		if !needed {
			continue
		}
		key := strategyx.SeriesKey{Symbol: sym, Timeframe: t.Timeframe}
		if sess.closeThrough == nil {
			sess.closeThrough = make(map[string]int64)
		}
		var after int64
		if held {
			after = sess.catchUpAfter(t.Timeframe)
		}
		inputs, gap := strategyx.PendingCloses(sym, t.Timeframe, after, end, data.Series[key])
		if gap {
			r.clockWarning(sess, "missing/"+t.Timeframe, "缺少 "+t.Timeframe+" 确认收盘行情，请核对退出信号")
		} else {
			r.clockWarning(sess, "missing/"+t.Timeframe, "")
		}
		if len(inputs) == 0 || inputs[len(inputs)-1].TimeMS != end*1000 {
			sess.retryClockAt = r.now().Unix() + 2
			if held && after == 0 {
				if sess.missingClose == nil {
					sess.missingClose = make(map[string]int64)
				}
				sess.missingClose[t.Timeframe] = end
			}
		}
		for _, input := range inputs {
			delete(sess.missingClose, t.Timeframe)
			sess.closeThrough[t.Timeframe] = input.TimeMS / 1000
			clocks = append(clocks, input)
		}
	}
	slices.SortFunc(clocks, func(a, b strategyx.MarketEvent) int { return cmp.Compare(a.TimeMS, b.TimeMS) })
	return clocks
}

// A single close can include a primary move and one or more competing
// explicit rules. Do not consume an entry clock just because it arrived first.
// Held positions still get protective exits from whatever data is available.
func (s *liveSession) workflowCloseStatus(asOf int64, data *strategyx.MarketData) (wait, protect bool) {
	if !s.def.UsesMemory() {
		return false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.protectCloseAt == asOf {
		return false, true
	}
	missing := func(tf string) bool {
		if strategyx.MarketClosedAt(asOf, tf) != asOf {
			return false
		}
		key := strategyx.SeriesKey{Symbol: s.state.Symbol, Timeframe: tf}
		_, ok := strategyx.CloseInput(key.Symbol, tf, asOf, data.Series[key])
		return !ok
	}
	incomplete := missing(s.def.Timeframe)
	for _, tr := range s.def.Triggers() {
		if tr.Type == strategyx.TriggerBarClose && s.needsClose(tr.Timeframe, asOf) && missing(tr.Timeframe) {
			incomplete = true
			break
		}
	}
	if !incomplete {
		return false, false
	}
	if s.state.Position == nil {
		return true, false
	}
	// Once any part has been evaluated for protection, a late sibling
	// cannot retroactively turn that exit into a new position.
	s.protectCloseAt = asOf
	return false, true
}

func (r *liveRunner) evaluateCloses(ctx context.Context, sess *liveSession, asOf int64, data *strategyx.MarketData) {
	wait, protect := sess.workflowCloseStatus(asOf, data)
	if wait {
		sess.retryClockAt = r.now().Unix() + 2
		r.clockWarning(sess, "workflow/close", "同一时刻的编排收盘行情未齐，等待补取后再判断入场")
		return
	}
	r.clockWarning(sess, "workflow/close", "")
	clocks := r.closeInputs(sess, asOf, data)
	var primaryMS int64
	sess.mu.Lock()
	if n := len(sess.candles); n > 0 && sess.lastEvalTS < sess.candles[n-1].TS {
		primaryMS = (sess.candles[n-1].TS + int64(strategyx.IntervalMinutes(sess.def.Timeframe))*60) * 1000
	}
	sess.mu.Unlock()
	// An earlier boundary must not borrow the current ticker, including
	// its 24h filter for cross-sectional ranks. Reuse one historical view.
	var historical *strategyx.MarketData
	atBoundary := func(ms int64) *strategyx.MarketData {
		if ms >= asOf*1000 || data == nil || data.QuoteVolume24h == nil {
			return data
		}
		if historical == nil {
			historical = &strategyx.MarketData{History: data.History, Series: data.Series, Universe: data.Universe, Excluded: data.Excluded}
		}
		return historical
	}
	// An in-flight order needs the existing deferred-observation path.
	// Late closes and independent shorter clocks keep their own boundaries.
	for len(clocks) > 0 {
		n := simultaneousCloses(clocks)
		group := clocks[:n]
		clocks = clocks[n:]
		at := group[0].TimeMS
		if primaryMS != 0 && primaryMS < at {
			r.evaluatePrimary(ctx, sess, atBoundary(primaryMS), protect, nil)
			primaryMS = 0
		}
		if at == primaryMS {
			primaryMS = 0
		}
		r.applyInput(ctx, sess, group[0], atBoundary(at), nil, protect || at < asOf*1000, group[1:]...)
	}
	if primaryMS != 0 {
		r.evaluatePrimary(ctx, sess, atBoundary(primaryMS), protect, nil)
	}
}

func simultaneousCloses(clocks []strategyx.MarketEvent) int {
	n := 1
	for n < len(clocks) && clocks[n].TimeMS == clocks[0].TimeMS {
		n++
	}
	return n
}

func (r *liveRunner) clockWarning(s *liveSession, source, warning string) {
	if warning == s.clockWarnings[source] {
		return
	}
	if warning == "" {
		delete(s.clockWarnings, source)
		return
	}
	if s.clockWarnings == nil {
		s.clockWarnings = make(map[string]string)
	}
	s.clockWarnings[source] = warning
	r.mgr.RecordAudit(model.AuditEvent{Kind: "STRATEGY_WARNING", Universe: s.universe, Symbol: s.state.Symbol, StrategyID: s.def.ID, Reason: warning})
}

// The same submitEvents path records, sizes, freezes and executes all orders.
// StepEvent never submits; only a confirmed broker fill establishes a position.
func (r *liveRunner) evaluateEvent(ctx context.Context, s *liveSession, in strategyx.MarketEvent, data *strategyx.MarketData) {
	r.applyInput(ctx, s, in, data, nil, false)
}

// Called under the session lock. An old edge cannot trigger a new entry
// after the symbol leaves and rejoins. Held exits keep their own history.
func (s *liveSession) observePool(member bool) {
	if s.outsidePool && member {
		s.state.RestartEntryObservation()
	}
	s.outsidePool = !member
}

func (r *liveRunner) applyInput(ctx context.Context, s *liveSession, in strategyx.MarketEvent, data *strategyx.MarketData, signal *modelsignal.Signal, protection bool, simultaneous ...strategyx.MarketEvent) bool {
	if ctx.Err() != nil || r.stopping.Load() {
		return false
	}
	now := r.now()
	sym := s.state.Symbol
	snap, ok := r.eng.EventSnapshot(sym)
	var quote *float64
	if snap.HasQuoteVolume24h {
		quote = &snap.QuoteVolume24h
	}
	s.mu.Lock()
	def, st := s.def, s.state
	eligible := ok && !snap.ExitOnly && def.SupportsContract(snap.ContractType)
	s.observePool(eligible)
	if signal != nil && signal.ExitEntryID != "" && (st.Position == nil || signal.ExitEntryID != s.entryID) {
		s.mu.Unlock()
		return false
	}
	busy := s.inFlightEntry || s.inFlightExit
	if busy && signal != nil {
		s.mu.Unlock()
		return false
	}
	fact := in.Type == strategyx.TriggerFill || in.Type == strategyx.TriggerPosition || in.Type == strategyx.TriggerBarClose
	// While the ledger is attaching an entry or applying a reduction, the
	// next tick may already cross an exit threshold. Keep that input in
	// order, but never let the backlog create a new entry on a failed fill.
	protect := def.Position.ReverseOnOpposite || def.Exits.Intrabar && in.Type == strategyx.TriggerTrade || def.Exits.Trigger != nil && def.Exits.Trigger.Type == in.Type
	if busy && (fact || protect) {
		pending := pendingObservation{version: s.eventVersion, input: in, data: data,
			protection: protection || !fact || in.Type == strategyx.TriggerBarClose, simultaneous: simultaneous}
		if pending.protection && s.state.Position != nil && !(s.inFlightExit && s.inFlightEntry) {
			pending.entryID = s.entryID
		}
		s.mu.Unlock()
		if len(r.clocks.deferred[s]) >= 2048 {
			s.mu.Lock()
			for _, x := range r.clocks.deferred[s] {
				s.state.ResetEventStream(x.input.Type)
			}
			s.state.ResetEventStream(in.Type)
			s.mu.Unlock()
			var prices priceRange
			prices.include(in)
			r.keepPrices(s, &prices)
			r.clockWarning(s, "backlog", "在途委托的待核对事件积压，请核对持仓")
			return false
		}
		r.clocks.deferred[s] = append(r.clocks.deferred[s], pending)
		return true
	}
	// Only the most recent completed primary bar is visible, even when a
	// WebSocket message has been queued across a primary close.
	idx := len(s.candles) - 1
	width := int64(strategyx.IntervalMinutes(def.Timeframe)) * 60
	// Merge on consumption, including when a preceding order delayed this
	// whole group. Primary hard exits must still precede any reversal.
	if in.Type == strategyx.TriggerBarClose && idx >= 0 && s.lastEvalTS < s.candles[idx].TS &&
		(s.candles[idx].TS+width)*1000 == in.TimeMS {
		s.mu.Unlock()
		r.evaluatePrimary(ctx, s, data, protection, append([]strategyx.MarketEvent{in}, simultaneous...))
		return true
	}
	for idx >= 0 && (s.candles[idx].TS+width)*1000 > in.TimeMS {
		idx--
	}
	if s.eventCache == nil {
		s.eventCache = strategyx.NewEvaluator(s.candles, nil)
	}
	ev := s.eventCache
	ev.ClearWarnings()
	ev.Extra = strategyExtras(snap)
	if in.Type == strategyx.TriggerBarClose && data != nil && data.QuoteVolume24h == nil {
		ev.Extra = nil
	}
	ev.SetMarket(sym, data)
	exitOnly := protection || s.exitOnly || signal != nil && signal.ExitEntryID != "" || !eligible || def.EntryRestriction(sym, quote) != "" || now.UnixMilli()-in.TimeMS > model.EventEntryTTL.Milliseconds()
	// A tick can be timely while the primary close used for sizing is
	// missing. Do not size new exposure with a stale volatility estimate.
	if def.Position.Sizing.Mode == "riskPct" && def.Exits.StopLoss != nil && def.Exits.StopLoss.Mode == "atr" &&
		(idx < 0 || s.candles[idx].TS+width != strategyx.MarketClosedAt(in.TimeMS/1000, def.Timeframe)) {
		exitOnly = true
	}
	decision := s.decision(now, exitOnly)
	events := s.engine.StepEvent(st, ev, idx, !exitOnly && !busy, in, simultaneous...)
	var closeAt int64
	if in.Type == strategyx.TriggerBarClose {
		closeAt = in.TimeMS / 1000
	}
	s.checkpoint(closeAt, len(events) > 0)
	s.mu.Unlock()
	r.clockWarning(s, in.Type+in.Timeframe+in.Model, strings.Join(ev.Warnings(), "，"))
	if len(events) == 0 || busy {
		return !busy
	}
	if route, _ := r.currentSource(); route.epoch != r.sessionEpoch || route.universe != s.universe {
		return false
	}
	if in.Type == strategyx.TriggerBarClose {
		for _, next := range simultaneous {
			if next.Timeframe == events[0].TriggerTimeframe {
				in = next
				break
			}
		}
	}
	decision.metrics = eventMetrics(ev.SnapshotMetrics(idx), in)
	cfg := r.cfgMgr.Get()
	decision.snap, decision.hasSnap = r.eng.Snapshot(sym, now, cfg.Scanner.VolumeSurgeWindowMin, cfg.ScannerWindows(), cfg.VolatilityWindow(), nil)
	r.submitEvents(ctx, s, def, ev, events, decision, data)
	return true
}

func eventMetrics(metrics map[string]float64, in strategyx.MarketEvent) map[string]float64 {
	if in.Type == strategyx.TriggerBarClose {
		metrics = strategyx.NewEvaluator(in.Candles, nil).SnapshotMetrics(len(in.Candles) - 1)
	}
	if metrics == nil {
		metrics = make(map[string]float64)
	}
	metrics["eventTimeMs"] = float64(in.TimeMS)
	metrics["eventPrice"] = in.Price
	if in.Value != nil {
		metrics["eventValue"] = *in.Value
	}
	return metrics
}

// The order journal may publish a fill before the asynchronous order call
// returns. Consume these facts only after the exact entry has been attached.
type pendingObservation struct {
	priceOnly    bool
	entryID      string
	version      int64
	input        strategyx.MarketEvent
	data         *strategyx.MarketData
	protection   bool
	simultaneous []strategyx.MarketEvent
}

func (r *liveRunner) flushObservations(ctx context.Context) {
	r.attachRecentFills()
	if len(r.clocks.in) == 0 && r.clocks.lost.Load() != r.clocks.epoch {
		if plan := r.clocks.plan.Load(); plan != nil {
			r.resetLostInputs(plan)
			r.drainPrices(plan)
		}
	}
	for sess, queue := range r.clocks.deferred {
		sess.mu.Lock()
		busy := sess.inFlightEntry || sess.inFlightExit
		sess.mu.Unlock()
		if busy {
			continue
		}
		delete(r.clocks.deferred, sess)
		r.mu.Lock()
		current := r.sessions[sess.def.ID+"|"+sess.state.Symbol]
		r.mu.Unlock()
		if current != sess {
			continue
		}
		for _, x := range queue {
			if x.version != sess.eventVersion {
				continue
			}
			if x.protection {
				sess.mu.Lock()
				held := sess.state.Position != nil && (x.entryID == "" || x.entryID == sess.entryID)
				sess.mu.Unlock()
				if !held {
					continue
				}
			}
			if x.priceOnly {
				r.protectPrice(ctx, sess, x)
			} else {
				r.applyInput(ctx, sess, x.input, x.data, nil, x.protection, x.simultaneous...)
			}
		}
	}
}
