package main

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"binance-trader/internal/api"
	"binance-trader/internal/config"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/portfolios"
	"binance-trader/internal/trading"
)

type poolRecorder interface {
	Observe(cfg config.MarketConfig, metas []model.SymbolMeta, discovered bool)
	Detach()
}

// feedRunner owns one discovery / seed / subscription cycle at a time.
// Callbacks from a canceled cycle must pass the same identity check as ticks.
type feedRunner struct {
	cfg         *config.Manager
	engine      *market.Engine
	mgr         strategyManager
	running     func() []*portfolios.Session
	srv         *api.Server
	history     poolRecorder
	recordRadar func(model.RadarEvent)
	refresh     chan struct{}
	mu          sync.RWMutex
	radarMu     sync.Mutex // 仅串行化雷达规则安装，不等待发现、回填或持仓锁
	current     *market.BinanceFeed
	references  *sharedReferences
	clocks      *accountRunners
	traffic     *market.TrafficMeter
	bookSampler market.BookSampler
	bookChanges chan struct{}
	epoch       uint64 // Even A → B → A invalidates in-flight strategy data.
	cancel      context.CancelFunc
}

func newFeedRunner(cfg *config.Manager, engine *market.Engine, mgr strategyManager, srv *api.Server) *feedRunner {
	engine.EnableOptionRecovery()
	return &feedRunner{cfg: cfg, engine: engine, mgr: mgr, srv: srv, refresh: make(chan struct{}, 1), traffic: market.NewTrafficMeter(), bookChanges: make(chan struct{}, 1)}
}

func (r *feedRunner) updateRadar() {
	r.radarMu.Lock()
	defer r.radarMu.Unlock()
	r.engine.UpdateRadar(r.cfg.Get().Scanner)
}

func (r *feedRunner) requestRefresh() {
	// Narrow immediately, even if the next exchange discovery is slow or
	// unavailable. Only a fresh discovery may expand entry eligibility.
	r.mu.Lock()
	eligible := make([]model.SymbolMeta, 0)
	for _, meta := range r.engine.Metas() {
		if !meta.ExitOnly {
			eligible = append(eligible, meta)
		}
	}
	r.installPool(eligible, r.cfg.Get(), false)
	r.mu.Unlock()
	select {
	case r.refresh <- struct{}{}:
	default:
	}
}

func (r *feedRunner) switchUniverse(u string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.cfg.SetUniverseRuntime(u); err != nil {
		return err
	}
	r.epoch++
	r.detach()
	r.engine.SetUniverse(nil)
	r.srv.SetFeed("binance", "connecting")
	return nil
}

// Capture the route and its public K-line adapter together. Never hold the
// routing lock while reading history over the network.
func (r *feedRunner) strategySource() (strategyRoute, api.KlinesFetcher) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	route := strategyRoute{universe: r.cfg.Get().Market.Universe, epoch: r.epoch}
	if r.current == nil {
		return route, nil
	}
	if r.references != nil {
		return route, r.references
	}
	return route, r.current
}

// Caller holds mu. Invalidate the source before releasing the lock.
func (r *feedRunner) detach() {
	if r.history != nil {
		r.history.Detach()
	}
	if r.cancel != nil {
		r.cancel()
	}
	r.current, r.cancel, r.references = nil, nil, nil
	r.srv.SetKlinesFetcher(nil)
	r.srv.SetWeightFuncs(func() int { return 0 }, func() int { return r.cfg.Get().Binance.WeightLimitPerMin })
}

func (r *feedRunner) target(feed *market.BinanceFeed) activeFeed {
	return activeFeed{Engine: r.engine, apply: func(f func()) {
		r.mu.RLock()
		defer r.mu.RUnlock()
		if r.current == feed {
			f()
		}
	}}
}

func (r *feedRunner) run(ctx context.Context) {
	for ctx.Err() == nil {
		r.mu.Lock()
		child, cancel := context.WithCancel(ctx)
		feed := market.NewMeteredBinanceFeed(r.cfg.Get(), r.traffic)
		r.current, r.cancel = feed, cancel
		r.references = newSharedReferences(child, feed)
		r.mu.Unlock()
		r.serve(child, feed)
		cancel()
		r.mu.Lock()
		if r.current == feed {
			r.detach()
			r.srv.SetFeed("binance", "reconnecting")
		}
		r.mu.Unlock()
	}
}

// Discovery and refresh are serialized. Config changes coalesce while REST
// requests are outstanding. A stale discovery cannot replace a newer pool.
func (r *feedRunner) discover(ctx context.Context, feed *market.BinanceFeed, target activeFeed) bool {
	cfg := r.cfg.Get()
	if ctx.Err() != nil {
		return false
	}
	feed.SetConfig(cfg)
	discovery, cancel := context.WithTimeout(ctx, 15*time.Second)
	metas, err := feed.DiscoverAll(discovery)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("binance discover failed", "err", err)
		}
		return false
	}
	var symbols []string
	target.apply(func() {
		// 仅过滤或回填参数变化时才等待下一轮发现。独立的雷达修改不丢弃有效结果。
		latest := r.cfg.Get()
		if cfg.Market.Universe != latest.Market.Universe || cfg.FeedSettingsChanged(latest) {
			return
		}
		symbols = symbolsOf(r.replacePool(metas, latest))
		r.srv.SetKlinesFetcher(feed)
		r.srv.SetWeightFuncs(feed.Weight().Used, feed.Weight().Limit)
	})
	if len(symbols) == 0 {
		return false
	}
	seed, done := context.WithTimeout(ctx, 90*time.Second)
	feed.SeedHistory(seed, target, symbols)
	done()
	return ctx.Err() == nil
}

func (r *feedRunner) serve(ctx context.Context, feed *market.BinanceFeed) {
	target := r.target(feed)
	for !r.discover(ctx, feed, target) {
		if ctx.Err() != nil {
			return
		}
		target.apply(func() { r.srv.SetFeed("binance", "reconnecting") })
		select {
		case <-ctx.Done():
			return
		case <-r.refresh:
		case <-time.After(5 * time.Second):
		}
	}
	target.apply(func() { r.srv.SetFeed("binance", "connecting") })
	ctx, cancel := context.WithCancel(ctx)
	stream := target
	stream.lastWS = &atomic.Int64{}
	stream.lastWS.Store(time.Now().UnixMilli())
	if r.clocks != nil {
		route, _ := r.strategySource()
		done := make(chan struct{})
		go func() {
			defer close(done)
			feed.RunStrategyWS(ctx, func() []market.QuoteSubscription { return r.clocks.subscriptions(route) }, func(q market.StrategyQuote) {
				target.apply(func() { r.clocks.publishQuote(route, q) })
			})
		}()
		defer func() {
			// The main feed watchdog can retire even a healthy strategy socket.
			// Send the gap after its final quote and before its replacement starts.
			<-done
			r.clocks.resetQuotes(route)
		}()
	}
	universe := r.cfg.Get().Market.Universe
	options := universe == "options"
	symbols := func() []string { return symbolsOf(r.engine.Metas()) }
	if universe == "futures" {
		if r.running != nil && r.clocks != nil {
			trackedDone := make(chan struct{})
			go func() {
				defer close(trackedDone)
				r.watchTrackedBooks(ctx, feed)
			}()
			defer func() { <-trackedDone }()
		}
		// HTTP snapshots are optional work. Neither the WS reader nor the
		// strategy clock waits for them or treats them as a heartbeat.
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.bookSampler.Run(ctx, feed, r.engine, target.apply)
		}()
		defer func() { <-done }()
	}
	if options {
		done := make(chan struct{})
		go func() {
			defer close(done)
			feed.RunOptionVolume(ctx, r.engine, symbols, stream.apply)
		}()
		defer func() { <-done }()
	}
	quotesDone := make(chan struct{})
	go func() {
		defer close(quotesDone)
		if universe == "futures" {
			// 价格分片各自记录有效推送，合并的 REST 补价只写行情引擎。
			feed.RunFuturesWS(ctx, target.OnTick, target.bookHandler(false), symbols,
				func(s string) { target.apply(func() { r.srv.SetFeed("binance", s) }) },
				market.BookDemand{Changed: r.bookChanges, Ordinary: func(syms []string) map[string]bool { return r.selectBooks(syms, target) },
					ExitOnly: func(sym string) bool { meta, _ := r.engine.Meta(sym); return meta.ExitOnly }})
			return
		}
		feed.RunWS(ctx, stream.OnTick, stream.bookHandler(options), symbols,
			func(s string) { target.apply(func() { r.srv.SetFeed("binance", s) }) })
	}()

	// Discovery and backfill may take longer than the disconnect deadline.
	// Keep them serialized in a separate worker and join it on cancellation.
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.refreshPool(ctx, feed, target)
	}()
	if universe == "futures" {
		// 静默的价格连接独立轮换，保留健康的盘口和策略事件流。
		<-quotesDone
	} else {
		watchdog := time.NewTicker(5 * time.Second)
		defer watchdog.Stop()
		watchFeed(ctx, watchdog.C, stream.lastWS, func(ctx context.Context) {
			feed.PollPricesOnce(ctx, nil, target.OnTick)
		})
	}
	cancel()
	if options {
		// 让旧分片在源身份失效之前撤回报价，再开始同市场的下一次发现。
		<-quotesDone
	}
	<-done
}

func watchFeed(ctx context.Context, ticks <-chan time.Time, lastWS *atomic.Int64, poll func(context.Context)) {
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticks:
			age := now.Sub(time.UnixMilli(lastWS.Load()))
			if age > 90*time.Second {
				slog.Warn("restarting stale binance feed")
				return
			}
			if age > 25*time.Second {
				fallback, cancel := context.WithTimeout(ctx, 5*time.Second)
				poll(fallback)
				cancel()
			}
		}
	}
}

func (r *feedRunner) refreshPool(ctx context.Context, feed *market.BinanceFeed, target activeFeed) {
	interval := func() time.Duration {
		sec := r.cfg.Get().Market.RefreshIntervalSec
		if sec <= 0 {
			sec = 300
		}
		return time.Duration(sec) * time.Second
	}
	refresh := time.NewTimer(interval())
	defer refresh.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-refresh.C:
		case <-r.refresh:
		}
		r.discover(ctx, feed, target)
		refresh.Reset(interval())
	}
}

func (a activeFeed) bookHandler(options bool) func(string, float64, float64) {
	var mu sync.Mutex
	last := map[string]time.Time{}
	return func(sym string, bid, ask float64) {
		a.apply(func() {
			if bid == 0 && ask == 0 {
				a.Engine.InvalidateBook(sym)
				mu.Lock()
				delete(last, sym)
				mu.Unlock()
				return
			}
			a.Engine.OnBook(sym, bid, ask)
			if !options || bid <= 0 || ask < bid {
				return
			}
			// Options have no independent ticker. Sample the midpoint at most once per 900 ms.
			now := time.Now()
			mu.Lock()
			defer mu.Unlock()
			if now.Sub(last[sym]) < 900*time.Millisecond {
				return
			}
			last[sym] = now
			a.acceptTick(model.Tick{Symbol: sym, Price: (bid + ask) / 2, Bid: bid, Ask: ask, TS: now})
		})
	}
}

type activeFeed struct {
	*market.Engine
	apply  func(func())
	lastWS *atomic.Int64 // only set on the WS target; REST fallback must not reset the watchdog
}

func (a activeFeed) SeedCandle(sym string, c model.Candle) {
	a.apply(func() { a.Engine.SeedCandle(sym, c) })
}
func (a activeFeed) SeedPoint(sym string, p model.Point) {
	a.apply(func() { a.Engine.SeedPoint(sym, p) })
}
func (a activeFeed) OnTick(t model.Tick) { a.apply(func() { a.acceptTick(t) }) }

func (a activeFeed) acceptTick(t model.Tick) {
	if a.lastWS != nil {
		a.lastWS.Store(time.Now().UnixMilli())
	}
	a.Engine.OnTick(t)
}

// symbolsOf 提取元数据列表的币种代码（启动/刷新/订阅指纹共用，原三处手写循环）。
func symbolsOf(metas []model.SymbolMeta) []string {
	out := make([]string, len(metas))
	for i, m := range metas {
		out[i] = m.Symbol
	}
	return out
}

// A new entry must see the new pool or already have an intent that keeps
// its symbol subscribed. The ledger lock covers only this in-memory change.
func (r *feedRunner) replacePool(all []model.SymbolMeta, cfg config.Config) []model.SymbolMeta {
	return r.installPool(all, cfg, true)
}

func (r *feedRunner) installPool(all []model.SymbolMeta, cfg config.Config, discovered bool) []model.SymbolMeta {
	eligible := market.FilterSmallCaps(all, cfg)
	var withTracked func(func(map[string]float64))
	if r.running == nil {
		withTracked = r.mgr.WithTrackedSymbols
	} else {
		sessions := r.running()
		desks := make([]*trading.Desk, 0, len(sessions))
		for _, session := range sessions {
			desks = append(desks, session.Desk)
		}
		withTracked = func(apply func(map[string]float64)) { trading.WithTrackedDesks(desks, apply) }
	}
	withTracked(func(ticks map[string]float64) {
		for _, meta := range eligible {
			delete(ticks, meta.Symbol)
		}
		// Prefer fresh exchange rules, including on a cold start with no cached metadata.
		for _, meta := range all {
			if len(ticks) == 0 {
				break
			}
			if _, keep := ticks[meta.Symbol]; keep {
				meta.ExitOnly = true
				eligible = append(eligible, meta)
				delete(ticks, meta.Symbol)
			}
		}
		for sym, tick := range ticks {
			meta, ok := r.engine.Meta(sym)
			if !ok {
				meta = model.SymbolMeta{Symbol: sym, TickSize: tick}
			}
			meta.ExitOnly = true
			eligible = append(eligible, meta)
		}
		if r.current != nil {
			r.current.SetTrackedSymbols(eligible)
		}
		// 发现完成到持仓锁就绪之间可能已热改雷达。与独立更新按同一顺序读取、安装。
		r.radarMu.Lock()
		defer r.radarMu.Unlock()
		r.engine.SetMonitoredUniverse(eligible, cfg.Market.Universe, r.cfg.Get().Scanner, r.recordRadar)
	})
	// 完整成员替换已生效，记录时不持有账本锁。归档落盘由独立线程处理。
	if r.running != nil {
		portfolios.RetainSignals(r.running(), eligible, cfg.Market.Universe)
	}
	if r.history != nil {
		r.history.Observe(cfg.Market, eligible, discovered)
	}
	return eligible
}
