package market

import (
	"context"
	"time"
)

// OptionTrade carries exchange trade time and contract quantity. Price must
// not replace the midpoint used by the option price and strategy feeds.
type OptionTrade struct {
	Symbol string
	ID     int64
	TS     time.Time
	Qty    float64
	Price  float64
}

// RunOptionTradeStream reports each contract as unavailable before subscribing
// and ready after its underlying stream has been acknowledged. A disconnect,
// cancellation or removal ends readiness even if no trades have occurred.
// State changes are ordered with trades per contract. Different connections
// may run concurrently. Handlers should enqueue work without waiting for REST.
func (f *BinanceFeed) RunOptionTradeStream(ctx context.Context, getSymbols func() []string, onTrade func(OptionTrade), onState func(symbol string, ready bool)) {
	cfg := f.getCfg()
	if cfg.Market.Universe != "options" || getSymbols == nil || onTrade == nil {
		return
	}
	demand := func() []QuoteSubscription {
		symbols := getSymbols()
		subs := make([]QuoteSubscription, len(symbols))
		for i, sym := range symbols {
			subs[i] = QuoteSubscription{Symbol: sym, Kind: "trade"}
		}
		return subs
	}
	// A pool change takes effect before the next socket reconciliation.
	tracked := func(symbol string) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		_, ok := f.cumVol[symbol]
		return !f.poolSet || ok
	}
	var notify func(QuoteSubscription, bool)
	if onState != nil {
		notify = func(sub QuoteSubscription, ready bool) {
			// Report the actual socket state even if the pool briefly drops
			// a contract. A re-add before reconciliation gets no new ACK.
			// Trades still require membership, as do recovery jobs.
			onState(sub.Symbol, ready)
		}
	}
	f.runQuoteStreams(ctx, cfg, demand, func(q StrategyQuote) {
		if !q.Reset && q.Kind == "trade" && tracked(q.Symbol) {
			onTrade(OptionTrade{Symbol: q.Symbol, ID: q.Sequence, TS: time.UnixMilli(q.TimeMS), Qty: q.Volume, Price: q.Price})
		}
	}, notify)
}
