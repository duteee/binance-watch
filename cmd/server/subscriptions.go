package main

import (
	"context"
	"maps"
	"slices"

	"binance-trader/internal/config"
	"binance-trader/internal/market"
)

// Only refresh the exit-only overlay. A manual order may target a symbol
// outside discovery filters. Never broaden entry eligibility or reset history.
func (r *feedRunner) watchTrackedBooks(ctx context.Context, feed *market.BinanceFeed) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.clocks.exposureChanges:
			r.syncTrackedBooks(ctx, feed)
		}
	}
}

func (r *feedRunner) syncTrackedBooks(ctx context.Context, feed *market.BinanceFeed) {
	sessions := r.running()
	tracked := map[string]float64{}
	for _, s := range sessions {
		if ctx.Err() != nil || s == nil || s.Desk == nil {
			return
		}
		// Never hold the route lock or another account's lock while waiting.
		s.Desk.WithTrackedSymbols(func(symbols map[string]float64) { maps.Copy(tracked, symbols) })
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if ctx.Err() != nil || r.current != feed || !slices.EqualFunc(sessions, r.running(), sameBookDesk) {
		return
	}
	// A newer ledger event invalidates the snapshot. Its queued wake-up
	// will re-read all accounts before removing any exit-only contract.
	if len(r.clocks.exposureChanges) != 0 {
		return
	}
	if metas, changed := r.engine.SyncExitOnly(tracked); changed {
		feed.SetTrackedSymbols(metas)
	}
	r.requestBookUpdate()
}

type subscriptionItem struct {
	Symbol  string   `json:"symbol"`
	Book    string   `json:"book"`
	Reasons []string `json:"reasons"`
	Trade   bool     `json:"trade"`
	Mark    bool     `json:"mark"`
}

type subscriptionStatus struct {
	config.BookSubscriptions
	Universe  string                 `json:"universe"`
	Total     int                    `json:"total"`
	Realtime  int                    `json:"realtime"`
	Protected int                    `json:"protected"`
	Items     []subscriptionItem     `json:"items"`
	Traffic   market.TrafficSnapshot `json:"traffic"`
}

func (r *feedRunner) requestBookUpdate() {
	select {
	case r.bookChanges <- struct{}{}:
	default:
	}
}

// Derive both the runtime policy and the terminal explanation from the same
// decision. All markets except U-margined futures keep the original streams.
func bookSource(policy config.BookSubscriptions, universe string, protected, viewed bool) string {
	if universe == "futures" && !protected && !(policy.FollowSelection && viewed) {
		switch policy.Mode {
		case config.BookBalanced:
			return "snapshot"
		case config.BookEconomy:
			return "paused"
		}
	}
	return config.BookRealtime
}

// A nil selection means all symbols. Realtime mode does no account lookup on
// the feed path. Optional views can only add to the union of protected demand.
func (r *feedRunner) selectBooks(syms []string, target activeFeed) map[string]bool {
	policy := r.cfg.Get().Scanner.Subscriptions
	var ordinary map[string]bool
	if policy.Mode == config.BookBalanced || policy.Mode == config.BookEconomy {
		protected := r.protectedBookSymbols("futures", syms)
		views := r.srv.ViewedSymbols()
		ordinary = make(map[string]bool)
		for _, sym := range syms {
			if bookSource(policy, "futures", len(protected[sym]) != 0, views[sym]) != config.BookRealtime {
				ordinary[sym] = true
			}
		}
	}
	target.apply(func() {
		// A plan may have been waiting for an account while a newer mode was saved.
		// Keep live demand until the queued refresh can recompute the newer policy.
		if policy != r.cfg.Get().Scanner.Subscriptions {
			ordinary = nil
			r.requestBookUpdate()
		}
		r.engine.SetDisplayBooks(policy, ordinary)
	})
	return ordinary
}

func (r *feedRunner) subscriptionStatus(activeID string) subscriptionStatus {
	r.mu.RLock()
	cfg := r.cfg.Get()
	route := strategyRoute{universe: cfg.Market.Universe, epoch: r.epoch}
	symbols := symbolsOf(r.engine.Metas())
	r.mu.RUnlock()
	slices.Sort(symbols)
	result := subscriptionStatus{BookSubscriptions: cfg.Scanner.Subscriptions, Universe: route.universe,
		Total: len(symbols), Items: make([]subscriptionItem, 0, len(symbols)), Traffic: r.traffic.Snapshot()}
	visible := r.visibleBookProtection(route.universe, symbols, activeID)
	views := r.srv.ViewedSymbols()
	events := make(map[market.QuoteSubscription]bool)
	if r.clocks != nil {
		if runner, ok := r.clocks.byID.Load(activeID); ok {
			if p := runner.(*liveRunner).clocks.plan.Load(); p != nil && p.route == route {
				for _, sub := range p.subscriptions {
					events[sub] = true
				}
			}
		}
	}
	sc := cfg.Scanner
	for _, sym := range symbols {
		reasons := append([]string{}, visible[sym]...)
		book := bookSource(result.BookSubscriptions, route.universe, len(reasons) > 0, views[sym])
		if len(reasons) > 0 {
			result.Protected++
		}
		if result.FollowSelection && views[sym] && route.universe == "futures" {
			reasons = append(reasons, "view")
		}
		if route.universe != "futures" || result.Mode == config.BookRealtime {
			reasons = append(reasons, "all")
			if sc.Radar.Enabled && sc.Radar.SpreadEnabled && sc.AlertSpreadPct > 0 {
				reasons = append(reasons, "radar")
			}
		}
		if book == config.BookRealtime {
			result.Realtime++
		}
		result.Items = append(result.Items, subscriptionItem{Symbol: sym, Book: book, Reasons: reasons,
			Trade: events[market.QuoteSubscription{Symbol: sym, Kind: "trade"}],
			Mark:  events[market.QuoteSubscription{Symbol: sym, Kind: "mark"}]})
	}
	return result
}
