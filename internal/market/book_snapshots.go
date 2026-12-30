package market

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/util"
)

// Each ordinary contract owns a distinct slot. Removing, protecting or changing
// its mode invalidates in-flight REST replies even on a rapid A → B → A.
type displayBook struct {
	bid, ask float64
	at       time.Time
}
type displayBooks struct {
	interval time.Duration // zero means paused
	books    map[string]*displayBook
}

// SetDisplayBooks is called by the WS reconciler. No entry means live, including
// the default configuration and symbols newly discovered between two polls.
func (e *Engine) SetDisplayBooks(policy config.BookSubscriptions, ordinary map[string]bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if policy.Mode == config.BookRealtime || policy.Validate() != nil || e.radar.rules == nil || e.radar.rules.universe != "futures" {
		ordinary = nil
	}
	if len(ordinary) == 0 && len(e.display.books) == 0 {
		return
	}
	var interval time.Duration
	if policy.Mode == config.BookBalanced {
		interval = time.Duration(policy.IntervalSec) * time.Second
	}
	for symbol := range e.display.books {
		if !ordinary[symbol] || e.display.interval != interval {
			delete(e.display.books, symbol)
			e.invalidateBookLocked(symbol)
		}
	}
	e.display.interval = interval
	if len(ordinary) != 0 && e.display.books == nil {
		e.display.books = make(map[string]*displayBook, len(ordinary))
	}
	for symbol, enabled := range ordinary {
		if enabled && e.series[symbol] != nil && e.display.books[symbol] == nil {
			e.invalidateBookLocked(symbol)
			e.display.books[symbol] = &displayBook{}
		}
	}
}

type snapshotBookRow struct {
	Symbol  string          `json:"symbol"`
	Product json.RawMessage `json:"st"`
	Bid     string          `json:"bidPrice"`
	Ask     string          `json:"askPrice"`
	BidQty  string          `json:"bidQty"`
	AskQty  string          `json:"askQty"`
	Time    int64           `json:"time"`
}

func (m snapshotBookRow) book(now time.Time, interval time.Duration) displayBook {
	bid, ask := util.ParseFloat(m.Bid), util.ParseFloat(m.Ask)
	bq, aq := util.ParseFloat(m.BidQty), util.ParseFloat(m.AskQty)
	at := time.UnixMilli(m.Time)
	if !(bid > 0 && ask >= bid && bq > 0 && aq > 0) || math.IsInf(ask, 0) ||
		math.IsInf(bq, 0) || math.IsInf(aq, 0) || !usdmProduct(m.Product) ||
		at.After(now.Add(2*time.Second)) || now.Sub(at) >= 2*interval {
		return displayBook{}
	}
	return displayBook{bid, ask, at}
}

func (e *Engine) sampleRequest(now, last time.Time) (displayBooks, *radarRules) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if now.Sub(last) < e.display.interval || e.display.interval <= 0 || len(e.display.books) == 0 {
		return displayBooks{}, nil
	}
	return displayBooks{e.display.interval, maps.Clone(e.display.books)}, e.radar.rules
}

// A valid sample only advances the spread detector. It never updates the live
// book, price watchdog, strategy events, volume, candles or the trading clock.
func (e *Engine) applyBookSamples(req displayBooks, rules *radarRules, rows []snapshotBookRow, now time.Time) {
	values := make(map[string]displayBook, len(req.books))
	for _, row := range rows {
		if req.books[row.Symbol] == nil {
			continue
		}
		if _, exists := values[row.Symbol]; exists {
			values[row.Symbol] = displayBook{}
			continue
		}
		values[row.Symbol] = row.book(now, req.interval)
	}
	for sym, slot := range req.books {
		sample := values[sym]
		e.mu.Lock()
		s := e.series[sym]
		if slot != e.display.books[sym] || s == nil {
			e.mu.Unlock()
			continue
		}
		if sample.at.IsZero() {
			if !slot.at.IsZero() {
				*slot = displayBook{}
				e.invalidateBookLocked(sym)
			}
			e.mu.Unlock()
			continue
		}
		if sample.at.Before(slot.at) {
			e.mu.Unlock()
			continue
		}
		*slot = sample
		e.quoteSeq++
		cfg, meta, quote := e.radar, e.metas[sym], radarQuote{e.quoteSeq, sample.bid, sample.ask}
		e.mu.Unlock()
		if rules.criteria[spreadRule].Threshold > 0 && rules.revision[spreadRule] == cfg.rules.revision[spreadRule] {
			s.mu.Lock()
			event := s.updateRadarLocked(rules, meta, now, quote, true)
			if s.radar.quoteSeq == quote.seq {
				s.radar.reading.BookSource = "snapshot"
			}
			if event != nil {
				event.BookSource = "snapshot"
			}
			s.mu.Unlock()
			cfg.emit(event)
		}
	}
}

const bookSnapshotPath = "/fapi/v1/ticker/bookTicker"

// BookSampler 由同一个行情运行器逐轮调用。看门狗重启或切换市场时保留
// 原端点的限流截止时间，不影响其他端点、补价及交易请求。
type BookSampler struct {
	retryUntil map[string]time.Time
}

// Binance assigns weight 5 to an all-symbol query and documents this route's
// used-weight header as unreliable. Budget separately, yield early to other
// traffic, and respect Retry-After across changes of the display policy.
func (s *BookSampler) Run(ctx context.Context, f *BinanceFeed, e *Engine, apply func(func())) {
	if f.getCfg().Market.Universe != "futures" {
		return
	}
	poll := time.NewTicker(500 * time.Millisecond)
	defer poll.Stop()
	var last time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-poll.C:
			endpoint := f.restPath(bookSnapshotPath)
			if now.Before(s.retryUntil[endpoint]) {
				continue
			}
			req, rules := e.sampleRequest(now, last)
			if rules == nil {
				continue
			}
			const weight = 5
			last = now
			reserve := int(time.Minute/req.interval) * weight
			if f.wt.Used()+reserve >= f.wt.Limit()/2 || reserve > f.wt.Limit()/10 {
				continue
			}
			child, cancel := context.WithTimeout(ctx, 4*time.Second)
			var rows []snapshotBookRow
			err := f.getJSON(child, bookSnapshotPath, weight, false, &rows)
			cancel()
			if err != nil {
				var limited *marketRateLimit
				if errors.As(err, &limited) {
					if s.retryUntil == nil {
						s.retryUntil = make(map[string]time.Time)
					}
					s.retryUntil[endpoint] = limited.until
				}
				continue
			}
			if ctx.Err() == nil {
				apply(func() { e.applyBookSamples(req, rules, rows, time.Now()) })
			}
		}
	}
}
