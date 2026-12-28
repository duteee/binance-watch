package main

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"binance-trader/internal/api"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

type strategyRoute struct {
	universe string
	epoch    uint64
}

func (r *liveRunner) currentSource() (strategyRoute, api.KlinesFetcher) {
	if r.marketSource != nil {
		return r.marketSource()
	}
	return strategyRoute{universe: r.cfgMgr.Get().Market.Universe}, nil
}

// Only the runner loop owns this cache. Reference candles are never fed to the
// scanner, the session clock, or the position manager.
type liveMarket struct {
	route strategyRoute
	asOf  int64
	data  *strategyx.MarketData
	cache map[strategyx.SeriesKey]referenceHistory
}

type referenceHistory struct {
	used int64
	bars []model.Candle
}

// Poll primary clocks first. Every dependent strategy due on this tick sees
// the same closed reference bars and the same comparison group, even when a
// peer has no strategy session of its own.
func (r *liveRunner) tickSessions(ctx context.Context, sessions []*liveSession) {
	route, source := r.currentSource()
	if route.epoch != r.sessionEpoch {
		return // reload will restore sessions from the new route
	}
	asOf := r.now().Unix() / 60 * 60
	primary := make(map[strategyx.SeriesKey][]model.Candle)
	var pending []*liveSession
	late := make(map[*liveSession]int64)
	for _, sess := range sessions {
		if sess.universe != "" && sess.universe != route.universe {
			continue
		}
		r.pollNewBarsBefore(sess, sess.state.Symbol, asOf, primary)
		sess.mu.Lock()
		due := len(sess.candles) > 0 && sess.candles[len(sess.candles)-1].TS != sess.lastEvalTS
		dependent := len(sess.def.Sources)+len(sess.def.Rankings) > 0
		if due && dependent {
			end := sess.candles[len(sess.candles)-1].TS + int64(strategyx.IntervalMinutes(sess.def.Timeframe))*60
			if end < asOf {
				dependent = sess.state.Position != nil
				if dependent {
					late[sess] = end
				}
			}
		}
		sess.mu.Unlock()
		if !due {
			continue
		}
		if dependent {
			pending = append(pending, sess)
		} else {
			r.evaluateSession(ctx, sess, nil)
		}
	}
	if len(pending) == 0 {
		return
	}

	m := &r.references
	if m.route != route || m.data == nil || m.asOf != asOf {
		m.freeze(route, asOf, r.eng.Metas())
	}
	needs := r.referenceNeeds(pending, late)
	previous := m.data
	if len(needs) > 0 {
		// Keep the previous batch immutable if a late clock needs other keys.
		if len(previous.Series) > 0 {
			m.data = &strategyx.MarketData{
				Series: maps.Clone(previous.Series), Universe: previous.Universe,
				Excluded: previous.Excluded, QuoteVolume24h: previous.QuoteVolume24h,
			}
		}
		r.fillReferences(ctx, source, needs, primary)
	}
	var historical *strategyx.MarketData
	if len(late) > 0 {
		historical = &strategyx.MarketData{
			Series: m.data.Series, Universe: m.data.Universe, Excluded: m.data.Excluded,
		}
		if m.data != previous {
			// Backfill can extend an existing series for an earlier position
			// close. Current ranks keep their original view of that series.
			m.data.Series = maps.Clone(historical.Series)
			maps.Copy(m.data.Series, previous.Series)
		}
	}
	for _, sess := range pending {
		if current, _ := r.currentSource(); current != route || ctx.Err() != nil {
			r.references = liveMarket{}
			return
		}
		data := m.data
		if _, old := late[sess]; old {
			data = historical
		}
		r.evaluateSession(ctx, sess, data)
	}
}

// Expand each comparison group once per compiled engine. Only the keys needed
// now get fetched, but reserve enough history for a late clock in this minute.
// Replacing an already visible series would revise earlier decisions.
func (r *liveRunner) referenceNeeds(pending []*liveSession, late map[*liveSession]int64) map[strategyx.SeriesKey]int {
	m := &r.references
	type group struct {
		engine   *strategyx.Engine
		closedAt int64
	}
	due := make(map[*liveSession]bool, len(pending))
	groups := make(map[group][]string)
	for _, sess := range pending {
		due[sess] = true
		g := group{sess.engine, late[sess]}
		groups[g] = append(groups[g], sess.state.Symbol)
	}
	needs := make(map[strategyx.SeriesKey]int)
	collect := func(extendOnly bool) {
		for g, symbols := range groups {
			for _, key := range g.engine.MarketRequestsFor(symbols, m.data) {
				_, frozen := m.data.Series[key]
				if (frozen && g.closedAt == 0) || (extendOnly && needs[key] == 0) {
					continue
				}
				n := g.engine.LiveMarketHistory(key)
				if _, monitored := slices.BinarySearch(m.data.Universe, key.Symbol); !monitored || g.closedAt != 0 {
					// Read-only peers and historical closes have no live ticker.
					n = g.engine.MarketHistory(key)
				}
				if g.closedAt != 0 {
					age := strategyx.MarketClosedAt(m.asOf, key.Timeframe) - strategyx.MarketClosedAt(g.closedAt, key.Timeframe)
					n = min(n, liveBufferMax) + int(age/(int64(strategyx.IntervalMinutes(key.Timeframe))*60))
				}
				needs[key] = max(needs[key], min(n, liveBufferMax))
			}
		}
	}
	collect(false)
	if len(needs) == 0 {
		return needs
	}
	clear(groups)
	r.mu.Lock()
	for _, sess := range r.sessions {
		foreign := sess.universe != "" && sess.universe != m.route.universe
		if due[sess] || foreign || len(sess.def.Sources)+len(sess.def.Rankings) == 0 {
			continue
		}
		g := group{sess.engine, 0}
		groups[g] = append(groups[g], sess.state.Symbol)
	}
	r.mu.Unlock()
	collect(true)
	return needs
}

func (m *liveMarket) freeze(route strategyRoute, asOf int64, metas []model.SymbolMeta) {
	if m.cache == nil || m.route != route {
		m.cache = make(map[strategyx.SeriesKey]referenceHistory)
	}
	for key, history := range m.cache {
		// Retain the next close for both daily primary clocks and weekly references.
		retain := max(86400, int64(strategyx.IntervalMinutes(key.Timeframe))*60)
		if history.used < asOf-retain {
			delete(m.cache, key)
		}
	}
	m.route, m.asOf = route, asOf
	m.data = &strategyx.MarketData{
		Series:         make(map[strategyx.SeriesKey][]model.Candle),
		QuoteVolume24h: make(map[string]float64),
	}
	for _, meta := range metas {
		if meta.ExitOnly {
			m.data.Excluded = append(m.data.Excluded, meta.Symbol)
			continue
		}
		m.data.Universe = append(m.data.Universe, meta.Symbol)
		if meta.HasQuoteVolume24h || meta.QuoteVolume24h > 0 {
			m.data.QuoteVolume24h[meta.Symbol] = meta.QuoteVolume24h
		}
	}
	slices.Sort(m.data.Universe)
	slices.Sort(m.data.Excluded)
}

// The window has one slot per expected timestamp. A sparse local minute ring
// cannot silently turn an older bar into the one that just closed.
type referenceWindow struct {
	key           strategyx.SeriesKey
	start, period int64
	bars          []model.Candle
}

func (w *referenceWindow) add(bars []model.Candle) {
	for _, b := range bars {
		// Sampled ticker deltas are not comparable to full exchange volume.
		delta := b.TS - w.start
		if b.FromTicks || delta < 0 || delta%w.period != 0 || delta/w.period >= int64(len(w.bars)) {
			continue
		}
		idx := delta / w.period
		if w.bars[idx].TS == 0 {
			w.bars[idx] = b
		}
	}
}

func (r *liveRunner) fillReferences(ctx context.Context, source api.KlinesFetcher, needs map[strategyx.SeriesKey]int, primary map[strategyx.SeriesKey][]model.Candle) {
	m := &r.references
	keys := slices.SortedFunc(maps.Keys(needs), func(a, b strategyx.SeriesKey) int {
		if a.Symbol != b.Symbol {
			return strings.Compare(a.Symbol, b.Symbol)
		}
		return strings.Compare(a.Timeframe, b.Timeframe)
	})
	windows := make([]referenceWindow, 0, len(keys))
	var symbol string
	var local []model.Candle
	for _, key := range keys {
		period := int64(strategyx.IntervalMinutes(key.Timeframe)) * 60
		end := strategyx.MarketClosedAt(m.asOf, key.Timeframe)
		cached := m.cache[key].bars
		n := min(liveBufferMax, max(1, needs[key], len(cached)))
		if len(cached) == n && cached[n-1].TS+period == end && cached[0].TS+int64(n)*period == end {
			m.data.Series[key] = cached
			m.cache[key] = referenceHistory{used: m.asOf, bars: cached}
			continue
		}
		w := referenceWindow{key: key, start: end - int64(n)*period, period: period, bars: make([]model.Candle, n)}
		w.add(cached)
		if bars, ok := primary[key]; ok {
			w.add(bars)
		} else if period <= liveBufferMax*60 {
			if symbol != key.Symbol {
				symbol, local = key.Symbol, r.eng.Candles(key.Symbol, liveBufferMax)
			}
			w.add(strategyx.ResampleClosedBefore(local, key.Timeframe, m.asOf))
		}
		windows = append(windows, w)
	}

	// Bound the wait for public history. Missing values remain unknown and
	// cannot prevent the position engine from running its hard exits.
	if source != nil && len(windows) > 0 {
		fetch, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		work := make(chan *referenceWindow)
		var wg sync.WaitGroup
		for range min(8, len(windows)) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for w := range work {
					w.backfill(fetch, source)
				}
			}()
		}
		for i := range windows {
			work <- &windows[i]
		}
		close(work)
		wg.Wait()
	}
	for _, w := range windows {
		// Keep older complete bars available to delayed exits. The evaluator
		// splits runs on gaps and requires an exact close for every lookup.
		bars := slices.DeleteFunc(w.bars, func(b model.Candle) bool { return b.TS == 0 })
		if len(bars) < cap(bars) {
			bars = slices.Clone(bars)
		}
		m.data.Series[w.key] = bars
		m.cache[w.key] = referenceHistory{used: m.asOf, bars: bars}
	}
}

func (w *referenceWindow) backfill(ctx context.Context, source api.KlinesFetcher) {
	first := slices.IndexFunc(w.bars, func(bar model.Candle) bool { return bar.TS == 0 })
	if first < 0 {
		return
	}
	retried := false
	for last := len(w.bars) - 1; last >= first && ctx.Err() == nil; {
		if w.bars[last].TS != 0 {
			last--
			continue
		}
		// endTime is an inclusive open time, in milliseconds.
		end := (w.start+int64(last+1)*w.period)*1000 - 1
		n := min(1000, last-first+1)
		page, err := source.Klines(ctx, w.key.Symbol, w.key.Timeframe, n, end)
		if err != nil {
			return
		}
		w.add(page)
		if w.bars[last].TS == 0 {
			// The first REST response at a boundary can lag one candle.
			if retried || last != len(w.bars)-1 {
				return
			}
			retried = true
			select {
			case <-time.After(250 * time.Millisecond):
			case <-ctx.Done():
				return
			}
			continue
		}
		last -= n
	}
}
