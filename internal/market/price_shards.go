package market

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"binance-trader/internal/model"
)

// A shard keeps its last real tick across dial failures and reconnects.
// Only the current socket's silence timer restarts on a successful dial.
type priceShard struct {
	group    derivativeGroup
	lastWS   atomic.Int64
	lastREST map[string]time.Time // only touched by the shard owner on delivery
}

func newPriceShard(group derivativeGroup) *priceShard {
	p := &priceShard{group: group}
	p.lastWS.Store(time.Now().UnixMilli())
	return p
}

func (p *priceShard) watch(cancel context.CancelFunc, emit func(model.Tick)) (func(model.Tick), func()) {
	const maxSilence = 90 * time.Second
	idle := time.AfterFunc(maxSilence, cancel)
	return func(t model.Tick) {
		p.lastWS.Store(t.TS.UnixMilli())
		idle.Reset(maxSilence)
		emit(t)
	}, func() { idle.Stop() }
}

// The shard owner alone schedules and applies REST results. One all-symbol
// request covers all silent price shards, including those in dial backoff.
type priceFallback struct {
	pending <-chan []model.Tick
	targets map[string]*priceShard
	cutoff  int64
}

func (p *priceFallback) poll(ctx context.Context, now time.Time, active map[string]*derivativeSocket, f *BinanceFeed, workers *sync.WaitGroup) {
	if p.pending != nil || ctx.Err() != nil {
		return
	}
	// Check every 5s and leave up to 5s for HTTP before a timer strategy's
	// 15s price validity window closes. REST never extends the WS heartbeat.
	p.cutoff = now.Add(-5 * time.Second).UnixMilli()
	for _, socket := range active {
		shard := socket.price
		if shard == nil || shard.lastWS.Load() >= p.cutoff {
			continue
		}
		if p.targets == nil {
			p.targets = make(map[string]*priceShard)
		}
		for sym := range shard.group.symbols {
			p.targets[sym] = shard
		}
	}
	if len(p.targets) == 0 {
		return
	}
	done := make(chan []model.Tick, 1)
	p.pending = done
	workers.Go(func() {
		child, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var ticks []model.Tick
		f.PollPricesOnce(child, nil, func(t model.Tick) {
			if p.targets[t.Symbol] != nil {
				ticks = append(ticks, t)
			}
		})
		done <- ticks
	})
}

func (p *priceFallback) deliver(active map[string]*derivativeSocket, ticks []model.Tick, emit func(model.Tick)) {
	for _, tick := range ticks {
		shard := p.targets[tick.Symbol]
		if shard == nil {
			continue
		}
		delete(p.targets, tick.Symbol)
		// A new shard may own the same URL after pool changes. A recovered
		// shard must not receive an older REST price even for another member.
		s := active[shard.group.url]
		if s != nil && s.price == shard && shard.lastWS.Load() < p.cutoff && tick.TS.After(shard.lastREST[tick.Symbol]) {
			if shard.lastREST == nil {
				shard.lastREST = make(map[string]time.Time)
			}
			shard.lastREST[tick.Symbol] = tick.TS
			emit(tick)
		}
	}
	clear(p.targets)
	p.pending = nil
}
