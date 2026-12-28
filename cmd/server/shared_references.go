package main

import (
	"context"
	"slices"
	"sync"
	"time"

	"binance-trader/internal/api"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

// Shared only by the runners of one public market feed. Switching markets or
// reconnecting discards this cache. Never share signed requests or fills.
type sharedReferences struct {
	ctx    context.Context
	source api.KlinesFetcher
	slots  chan struct{}
	mu     sync.Mutex
	pages  map[referenceKey]*sharedPage
}

type referenceKey struct {
	symbol, interval string
	limit            int
	end              int64
}

type sharedPage struct {
	ready   chan struct{}
	rows    []model.Candle
	err     error
	expires time.Time
}

func newSharedReferences(ctx context.Context, source api.KlinesFetcher) *sharedReferences {
	return &sharedReferences{ctx: ctx, source: source, slots: make(chan struct{}, 8), pages: make(map[referenceKey]*sharedPage)}
}

// Limit concurrent reference backfills across all accounts, regardless of the
// number of rankings they use. A departing consumer does not cancel its peers.
func (s *sharedReferences) Klines(ctx context.Context, symbol, interval string, limit int, end int64) ([]model.Candle, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	key := referenceKey{symbol, interval, limit, end}
	s.mu.Lock()
	page := s.pages[key]
	if page == nil || !page.expires.IsZero() && time.Now().After(page.expires) {
		page = &sharedPage{ready: make(chan struct{})}
		s.pages[key] = page
		go s.fetch(key, page)
	}
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	case <-page.ready:
		return slices.Clone(page.rows), page.err
	}
}

func (s *sharedReferences) fetch(key referenceKey, page *sharedPage) {
	ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()
	select {
	case <-ctx.Done():
		page.err = ctx.Err()
	case s.slots <- struct{}{}:
		page.rows, page.err = s.source.Klines(ctx, key.symbol, key.interval, key.limit, key.end)
		<-s.slots
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	defer close(page.ready)
	// A missing boundary candle must remain eligible for the 250ms retry.
	// Do not retain errors, incomplete batches, open bars, or prior minutes.
	now := time.Now()
	period := int64(strategyx.IntervalMinutes(key.interval)) * 60
	if page.err != nil || period <= 0 || len(page.rows) == 0 || len(page.rows) != key.limit || key.end >= now.UnixMilli() ||
		(page.rows[len(page.rows)-1].TS+period)*1000-1 != key.end {
		delete(s.pages, key)
		return
	}
	if len(s.pages) > 256 {
		for k, p := range s.pages {
			if !p.expires.IsZero() && !now.Before(p.expires) {
				delete(s.pages, k)
			}
		}
		if len(s.pages) > 256 {
			delete(s.pages, key)
			return
		}
	}
	page.expires = now.Truncate(time.Minute).Add(time.Minute)
}
