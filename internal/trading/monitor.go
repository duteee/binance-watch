package trading

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"sync"
	"time"

	"binance-trader/internal/execution"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

func (d *Desk) Run(ctx context.Context) {
	d.RunUntil(ctx, nil)
}

// RunUntil lets a profile switch drain the current polling round without
// aborting an in-flight settlement. Shutdown still cancels the parent context.
func (d *Desk) RunUntil(ctx context.Context, stop <-chan struct{}) {
	// A slow cancellation must not hold up polling positions. Both workers
	// share per-order ownership and drain before the session is retired.
	var workers sync.WaitGroup
	workers.Add(1)
	go func() {
		defer workers.Done()
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case <-d.recheckEntries:
				d.recheckPending(ctx)
			}
		}
	}()
	defer workers.Wait()
	if d.bindIdentity != nil {
		// Identity reads must not delay protective exits or reconciliation.
		verifyCtx, cancel := context.WithCancel(ctx)
		workers.Add(1)
		go func() {
			defer workers.Done()
			d.verifyIdentity(verifyCtx)
		}()
		defer cancel()
	}
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	d.poll(ctx)
	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-t.C:
			d.poll(ctx)
		}
	}
}
func (d *Desk) poll(ctx context.Context) {
	d.mu.Lock()
	var expired P2POrder
	if d.x.mode == Paper {
		expired, _ = d.expireP2P(time.Now().UnixMilli())
	}
	ids, keys, quotes := []string{}, []string{}, []string{}
	for k := range d.s.Pending {
		ids = append(ids, k)
	}
	for k := range d.s.Open {
		keys = append(keys, k)
	}
	for k, q := range d.s.Quotes {
		if q.Status == "PROCESS" || q.Status == "UNKNOWN" {
			quotes = append(quotes, k)
		}
		if q.Status == "QUOTED" && q.Expires < time.Now().UnixMilli() {
			delete(d.s.Quotes, k)
		}
	}
	check := time.Since(d.lastReconcile) >= 20*time.Second
	var assets []string
	if check {
		for asset, q := range d.s.Assets {
			if q > 0 {
				assets = append(assets, asset)
			}
		}
	}
	d.mu.Unlock()
	d.emitPaperP2P(expired)
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	job := func(fn func()) {
		if ctx.Err() != nil {
			return
		}
		sem <- struct{}{}
		wg.Add(1)
		go func() { defer wg.Done(); defer func() { <-sem }(); fn() }()
	}
	if check && d.x.portfolio && d.x.mode == Live {
		job(func() { _, _ = d.x.readPM(ctx) })
	}
	for _, id := range ids {
		job(func() { d.pollOrder(ctx, id) })
	}
	for _, id := range quotes {
		job(func() { d.pollQuote(ctx, id) })
	}
	wg.Wait()
	for _, k := range keys {
		job(func() { d.pollPosition(ctx, k, check) })
	}
	for _, asset := range assets {
		job(func() { d.markAsset(ctx, asset) })
	}
	wg.Wait()
	if ctx.Err() == nil {
		d.mu.Lock()
		if check {
			d.lastReconcile = time.Now()
		}
		_, changed := d.advanceRiskLocked()
		if changed || check && len(keys)+len(ids)+len(assets) > 0 {
			_ = d.save()
		}
		d.mu.Unlock()
	}
}
func (d *Desk) pollOrder(ctx context.Context, id string) {
	d.routeMu.RLock()
	defer d.routeMu.RUnlock()
	o, ok := d.claim(id)
	if !ok {
		return
	}
	defer d.release(id)
	if o.strategyEntry() {
		if stopped, err := d.entryStopped(o); stopped {
			_, _ = d.cancelEntry(ctx, o, err)
			return
		} else {
			d.problem(id, err)
			if err != nil && (d.x.mode == Paper || o.Order.Status == "WAITING") {
				return
			}
		}
	}
	if o.Order.Status == "WAITING" && o.Ticket.Action == "OPEN" && d.identityPending() {
		return
	}
	if o.Info.expired(o.Ticket.Universe, o.Ticket.Symbol, time.Now()) && (d.x.mode == Paper || o.Order.Status == "WAITING") {
		_, _ = d.apply(o, "EXPIRED", o.Order.FilledQty, o.Order.FilledPx, "合约到期")
		return
	}
	if d.x.mode != Paper && o.Order.Status != "WAITING" {
		_, _ = d.entryReport(ctx, o, "GET")
		return
	}
	t := o.Ticket
	b, err := d.x.depth(ctx, t.Universe, t.Symbol, o.Info)
	if err != nil {
		d.problem(id, err)
		return
	}
	d.problem(id, nil)
	// A waiting reservation is denominated at its original conversion rate.
	// Replace price, FX and reserve together once the condition is met.
	if o.Order.Status != "WAITING" {
		o.FX = b.fx
	}
	if o.Order.Status == "WAITING" {
		px := b.price(t.buy())
		hit := false
		switch t.Type {
		case "STOP", "STOP_LIMIT":
			hit = t.buy() && px >= t.Trigger || !t.buy() && px <= t.Trigger
		case "TAKE_PROFIT", "TAKE_PROFIT_LIMIT":
			hit = t.buy() && px <= t.Trigger || !t.buy() && px >= t.Trigger
		case "TRAILING_STOP":
			if t.buy() {
				o.Extreme = min(o.Extreme, px)
				hit = px >= o.Extreme*(1+t.Trail/100)
			} else {
				o.Extreme = max(o.Extreme, px)
				hit = px <= o.Extreme*(1-t.Trail/100)
			}
		case "OCO":
			hit = t.buy() && (px <= t.Price || px >= t.Trigger) || !t.buy() && (px >= t.Price || px <= t.Trigger)
		}
		if !hit {
			_, _ = d.apply(o, "WAITING", 0, 0, "")
			return
		}
		if t.Action == "OPEN" {
			if err = d.validate(t, false); err != nil {
				_, _ = d.apply(o, "REJECTED", 0, 0, err.Error())
				return
			}
		}
		i, err := d.x.instrument(ctx, t.Universe, t.Symbol)
		if err != nil {
			d.problem(id, err)
			return
		}
		a := account{leverage: o.Leverage, hedge: o.Hedge}
		if d.x.mode != Paper {
			a, err = d.x.inspect(ctx, t, i, b)
			if err != nil {
				d.problem(id, err)
				return
			}
		}
		// Replace the old reservation under the same lock as a fresh
		// submission, with all account, strategy and risk checks repeated.
		next := o
		next.Info, next.Triggered, next.Order.Status = i, true, "SUBMITTING"
		if t.limit() {
			px = t.Price
		}
		budget := px
		if t.Action == "OPEN" && t.Side == "SHORT" {
			budget = max(budget, b.price(false))
		}
		if t.Action == "OPEN" && t.Amount > 0 {
			// A gap must not turn a notional request into a larger order.
			// Never increase the original quantity on a favorable move.
			next.Order.Qty = min(next.Order.Qty, i.size(t.Amount, budget, b.fx, !t.limit()))
		}
		if err = next.reprice(a, b, px, budget); err == nil {
			err = d.reserve(&next, a, b)
		}
		if err != nil {
			if t.Action == "CLOSE" {
				d.problem(id, err)
			} else {
				_, _ = d.apply(o, "REJECTED", 0, 0, err.Error())
			}
			return
		}
		_, _ = d.dispatchReserved(ctx, next, b)
		return
	}
	_, _ = d.match(o, b)
}
func (d *Desk) problem(key string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err == nil {
		delete(d.problems, key)
	} else if _, held := d.s.Open[key]; held {
		d.problems[key] = err.Error()
	} else if _, pending := d.s.Pending[key]; pending {
		d.problems[key] = err.Error()
	}
}
func (d *Desk) pollPosition(ctx context.Context, key string, check bool) {
	d.mu.Lock()
	h, ok := d.s.Open[key]
	verify := check || d.problems[key] != ""
	d.mu.Unlock()
	if !ok {
		return
	}
	p := h.Position
	if h.Info.expired(p.Universe, p.Symbol, time.Now()) {
		d.settleExpired(ctx, key, h)
		return
	}
	b, err := d.x.depth(ctx, p.Universe, p.Symbol, h.Info)
	if err != nil {
		h.background.breakTimer()
		d.problem(key, err)
		return
	}
	if d.x.mode != Paper && verify {
		a, e := d.x.inspect(ctx, Ticket{Universe: p.Universe, Symbol: p.Symbol, Side: p.Side, Action: "CLOSE", MarginMode: p.MarginMode}, h.Info, b)
		if e != nil {
			h.background.breakTimer()
			d.problem(key, e)
			return
		}
		if !a.matches(h) {
			h.background.breakTimer()
			d.problem(key, errors.New("交易所持仓与本地不符，请核账"))
			return
		}
	}
	d.mu.Lock()
	current, ok := d.s.Open[key]
	if !ok || current.Position.EntryClientID != p.EntryClientID || current.Position.Qty != p.Qty {
		d.mu.Unlock()
		return
	}
	delete(d.problems, key)
	mark(&current, b.price(p.Side == "SHORT"), b.fx, b.underlying)
	current.syncBackground(d.cfg().Market.Universe)
	d.s.Open[key] = current
	var remainder string
	pending := false
	for _, o := range d.s.Pending {
		if o.Ticket.key() == key {
			if o.cancellableRemainder(p) {
				remainder = o.Order.ClientID
			} else {
				pending = true
			}
		}
	}
	d.mu.Unlock()
	if pending {
		return
	}
	p = current.Position
	req := execution.ExitRequest{Symbol: p.Symbol, EntryClientID: p.EntryClientID, EntryTS: p.EntryTS, Fraction: 1}
	c := d.cfg()
	if p.StrategyID != "" {
		if p.Universe != c.Market.Universe && current.background != nil &&
			(verify || current.background.prepare(p) == nil && current.background.needsPoll()) {
			if err := d.backgroundExit(ctx, current, b, req); err != nil {
				d.problem(key, err)
			}
		}
		return
	}
	r := c.Risk
	giveback := 100 * (p.HighestPrice - p.CurrentPrice) / p.HighestPrice
	if p.Side == "SHORT" {
		giveback = 100 * (p.CurrentPrice - p.LowestPrice) / p.LowestPrice
	}
	switch {
	case r.TakeProfitPct > 0 && p.UnrealizedPct >= r.TakeProfitPct:
		req.Reason = "全局止盈"
	case r.StopLossPct > 0 && p.UnrealizedPct <= -r.StopLossPct:
		req.Reason = "全局止损"
	case r.TrailingStopPct > 0 && giveback >= r.TrailingStopPct:
		req.Reason = "全局跟踪止损"
	default:
		return
	}
	// A resting entry must be canceled and reconciled before selling its fill.
	if remainder != "" {
		cancelled, err := d.Cancel(ctx, d.x.mode, remainder)
		if err != nil || cancelled == nil || active(cancelled.Status) {
			d.problem(key, errors.New("退出前仍有部分成交的开仓挂单，请核对"))
			return
		}
	}
	if _, _, err := d.ExitPosition(ctx, req); err != nil {
		d.problem(key, err)
	}
}

// Fetch only the optional 24-hour fields referenced by this position's
// frozen rules. Spread comes from the same book used to mark the position.
func (x *exchange) exitMetrics(ctx context.Context, p model.Position, i instrument, b book) (map[string]float64, error) {
	out := map[string]float64{}
	var spreadErr error
	if len(b.bids) > 0 && len(b.asks) > 0 {
		bid, ask, mid := b.price(false), b.price(true), b.mid()
		if valid(bid) && valid(ask) && bid <= ask && valid(mid) {
			out["spreadPct"] = (ask - bid) / mid * 100
		}
	}
	if _, ok := out["spreadPct"]; !ok && bytes.Contains(p.ExitPolicy, []byte("spreadPct")) {
		spreadErr = errors.New("后台退出策略缺少原市场的有效盘口")
	}
	volume := bytes.Contains(p.ExitPolicy, []byte("quoteVolume24h"))
	change := bytes.Contains(p.ExitPolicy, []byte("change24hPct"))
	if !volume && !change {
		return out, spreadErr
	}
	r, err := x.route(p.Universe)
	if err != nil {
		return out, err
	}
	type ticker struct {
		Symbol                                          string
		QuoteVolume, Volume, Amount, PriceChangePercent json.Number
	}
	var row ticker
	path := r.prefix + "/ticker/24hr"
	if p.Universe == "options" {
		path = r.prefix + "/ticker"
	}
	if p.Universe == "options" || p.Universe == "coinm" {
		var rows []ticker
		if err = x.call(ctx, p.Universe, "GET", path, params(p.Symbol), false, &rows); err != nil {
			return out, err
		}
		for _, v := range rows {
			if v.Symbol == p.Symbol {
				row = v
				break
			}
		}
	} else if err = x.call(ctx, p.Universe, "GET", path, params(p.Symbol), false, &row); err != nil {
		return out, err
	}
	missing := errors.New("后台退出策略缺少原市场的 24 小时行情")
	if row.Symbol != p.Symbol {
		return out, missing
	}
	if volume {
		raw, multiplier := row.QuoteVolume, 1.0
		if i.Inverse {
			raw, multiplier = row.Volume, i.Unit
		}
		if p.Universe == "options" && raw == "" {
			raw = row.Amount
		}
		if v, e := raw.Float64(); e == nil && v >= 0 && valid(multiplier) && !math.IsInf(v*multiplier, 0) {
			out["quoteVolume24h"] = v * multiplier
		} else {
			err = missing
		}
	}
	if change {
		if v, e := row.PriceChangePercent.Float64(); e == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
			out["change24hPct"] = v
		} else {
			err = missing
		}
	}
	return out, errors.Join(spreadErr, err)
}

// Keep the frozen exit policy running after the scanner changes market.
// It may only reduce the exact entry, never create a reverse position.
func (d *Desk) backgroundExit(ctx context.Context, h holding, b book, req execution.ExitRequest) error {
	p := h.Position
	session := h.background
	session.pollMu.Lock()
	defer session.pollMu.Unlock()
	if err := session.prepare(p); err != nil {
		return err
	}
	def, compiled := &session.def, session.compiled
	r, err := d.x.route(p.Universe)
	if err != nil {
		return err
	}
	args := params(p.Symbol)
	args.Set("interval", def.Timeframe)
	args.Set("limit", strconv.Itoa(strategyx.BackgroundHistoryLimit))
	// 请求期间可能刚好换柱，按发起请求时已经收盘的区间截取。
	sampled := time.Now()
	now := sampled.Unix()
	boundary := strategyx.MarketClosedAt(now, def.Timeframe)
	args.Set("endTime", strconv.FormatInt(boundary*1000-1, 10))
	seconds := int64(strategyx.IntervalMinutes(def.Timeframe)) * 60
	bars := session.primary
	var primaryErr error
	if len(bars) == 0 || bars[len(bars)-1].TS+seconds != boundary {
		var rows [][]any
		if err = d.x.call(ctx, p.Universe, "GET", r.prefix+"/klines", args, false, &rows); err != nil {
			primaryErr, bars = err, nil
		} else if p.Universe == "coinm" {
			bars = market.ParseInverseKlineRows(rows, h.Info.Unit)
		} else {
			bars = market.ParseKlineRows(rows)
		}
	}
	for len(bars) > 0 && bars[len(bars)-1].TS+seconds > now {
		bars = bars[:len(bars)-1]
	}
	if primaryErr == nil {
		if len(bars) == 0 || seconds <= 0 {
			primaryErr = errors.New("后台退出策略缺少已收盘 K 线")
		} else if now-bars[len(bars)-1].TS >= 2*seconds {
			primaryErr = errors.New("后台退出策略原市场 K 线已过期")
		}
	}
	if primaryErr != nil {
		if !session.needsPoll() {
			return primaryErr
		}
		// Keep independent clocks alive without exposing obsolete primary bars.
		bars = nil
	}
	// As on the foreground chart, a missing close breaks indicator history.
	for i := len(bars) - 1; i > 0; i-- {
		if bars[i].TS != bars[i-1].TS+seconds {
			bars = bars[i:]
			break
		}
	}
	idx := len(bars) - 1
	var end int64
	if idx >= 0 {
		end = bars[idx].TS + seconds
	}
	session.primary = bars
	if end <= p.EntryTS.Unix() && len(session.triggers) == 0 && !session.needsPoll() {
		return nil
	}
	extra, metricErr := d.x.exitMetrics(ctx, p, h.Info, b)
	metricErr = errors.Join(primaryErr, metricErr)
	asOf := end
	if len(session.triggers) > 0 {
		asOf = now
	}
	linked := session.exitMarket(ctx, d.x, r, p, compiled.ExitMarketPlan(), def, bars, asOf)
	if compiled.FrozenWarning != "" {
		metricErr = errors.Join(metricErr, errors.New(compiled.FrozenWarning))
	}
	// 取行情期间可能已切回前台、更换持仓或发生部分成交。
	session.mu.Lock()
	defer session.mu.Unlock()
	d.routeMu.RLock()
	defer d.routeMu.RUnlock()
	p, remainder, ok := d.backgroundCurrent(h)
	if !ok {
		return nil
	}
	eval := strategyx.NewEvaluator(bars, extra)
	if linked != nil {
		eval.SetMarket(p.Symbol, linked)
	}
	session.eval, session.linked, session.sampleMS = eval, linked, sampled.UnixMilli()
	var events []strategyx.Event
	if idx >= 0 && end > p.EntryTS.Unix() {
		events = session.step(compiled, p, eval)
	}
	if session.unsent != nil && (len(events) == 0 || events[0].Kind != "exit") {
		events = []strategyx.Event{*session.unsent}
	}
	if len(events) == 0 || events[0].Kind != "exit" {
		triggered, clockErr := session.clockEvents(p, b.price(p.Side == "SHORT"), sampled.UnixMilli())
		metricErr = errors.Join(metricErr, clockErr)
		if len(triggered) > 0 {
			events = triggered
		}
	}
	if linked != nil {
		if warnings := eval.Warnings(); len(warnings) > 0 {
			metricErr = errors.Join(metricErr, errors.New(warnings[0]))
		}
	}
	return errors.Join(metricErr, d.applyBackgroundExits(ctx, session, p, req, remainder, eval, idx, events))
}

// Caller holds session.mu and has revalidated the original entry under routeMu.
func (d *Desk) applyBackgroundExits(ctx context.Context, session *backgroundSession, p model.Position, req execution.ExitRequest, remainder string, eval *strategyx.Evaluator, idx int, events []strategyx.Event) error {
	for _, ev := range events {
		if ev.Kind != "exit" && ev.Kind != "scaleOut" {
			continue
		}
		trigger := execution.StrategyExitActivity(p, ev, false)
		trigger.Mode = d.x.mode
		trigger.Original = new(model.ActivityPublication)
		req.TriggerActivity = &trigger
		d.emit("activity", trigger)
		if remainder != "" {
			if err := d.cancelEntryRemainder(ctx, remainder); err != nil {
				if ev.Kind == "exit" && ev.TimeMS > 0 {
					session.unsent = &ev
				}
				d.emit("activity", execution.StrategyExitActivity(p, ev, true))
				return err
			}
			remainder = ""
			if ev.Kind == "exit" {
				// Cancellation may have confirmed more fills. Re-read the full
				// size under the original entry ID and timestamp in exitPosition.
				req.ExpectedQty = 0
			}
		}
		req.Metrics = eval.SnapshotMetrics(idx)
		req.Fraction, req.ScaleOutStep = 1, 0
		req.Reason = "后台策略退出 " + ev.Detail
		if ev.Kind == "scaleOut" {
			req.Fraction = ev.Fraction
			req.ScaleOutStep = ev.ScaleOutIdx + 1
		}
		// From this point the outcome can be unknown. Never replay the
		// saved edge once an exit may have reached the exchange.
		session.unsent = nil
		if _, _, err := d.exitPosition(ctx, req); err != nil || ev.Kind == "exit" {
			if err != nil {
				d.emit("activity", execution.StrategyExitActivity(p, ev, true))
			}
			return err
		}
	}
	return nil
}
