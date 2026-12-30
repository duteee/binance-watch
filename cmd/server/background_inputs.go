package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
	"binance-trader/internal/trading"
)

// A frozen exit follows its owning desk and market when the scanner changes
// markets. Never feed a background observation into the foreground session.
type backgroundDesk interface {
	StrategyEvent(context.Context, string, strategyx.MarketEvent) error
	ModelExitEvent(context.Context, string, string, strategyx.MarketEvent) error
	ProtectBackgroundTrade(context.Context, string, string, time.Time, strategyx.MarketEvent) error
}
type backgroundKey struct{ universe, symbol, kind string }
type backgroundEntry struct {
	id string
	ts time.Time
}
type backgroundInput struct {
	route   strategyRoute
	key     backgroundKey
	event   strategyx.MarketEvent
	entryID string
	ack     chan error
	epoch   uint64
	protect []backgroundEntry
}

func exitSubscriptions(foreground string, positions []model.Position) (map[backgroundKey]bool, map[backgroundKey][]backgroundEntry) {
	out := map[backgroundKey]bool{}
	protect := map[backgroundKey][]backgroundEntry{}
	for _, p := range positions {
		if p.Universe == foreground || p.StrategyID == "" || !config.ValidUniverse(p.Universe) {
			continue
		}
		var def strategyx.Strategy
		if json.Unmarshal(p.ExitPolicy, &def) != nil || !p.MatchesFrozenStrategy(def.ID, def.Version) {
			continue
		}
		if def.Exits.Intrabar && p.EntryClientID != "" && !p.EntryTS.IsZero() {
			k := backgroundKey{p.Universe, p.Symbol, strategyx.TriggerTrade}
			protect[k] = append(protect[k], backgroundEntry{p.EntryClientID, p.EntryTS.UTC()})
		}
		for _, tr := range def.ExitTriggers() {
			if tr.Type != strategyx.TriggerBarClose && tr.Type != strategyx.TriggerTimer {
				out[backgroundKey{p.Universe, p.Symbol, tr.Type}] = true
			}
		}
	}
	return out, protect
}

// A background position uses its desk's environment for both REST candles
// and streaming prices. Paper desks use public main-market prices.
var demoStreams = map[string]string{
	"spot":    "wss://demo-stream.binance.com",
	"futures": "wss://demo-fstream.binance.com",
	"coinm":   "wss://demo-dstream.binance.com",
	"options": "wss://fstream.binancefuture.com",
}

type backgroundSource struct {
	universe string
	demo     bool
}

func (source backgroundSource) subscriptions(g *accountRunners) []market.QuoteSubscription {
	var want []market.QuoteSubscription
	g.byID.Range(func(_, v any) bool {
		r := v.(*liveRunner)
		p := r.clocks.plan.Load()
		if p == nil || (r.accountMode == trading.Demo) != source.demo {
			return true
		}
		for key := range p.background {
			if key.universe != source.universe {
				continue
			}
			kind := key.kind
			if kind == strategyx.TriggerFunding {
				kind = strategyx.TriggerMark
			}
			if kind == strategyx.TriggerTrade || kind == strategyx.TriggerMark {
				want = append(want, market.QuoteSubscription{Symbol: key.symbol, Kind: kind})
			}
		}
		return true
	})
	return want
}

func (source backgroundSource) publish(g *accountRunners, q market.StrategyQuote) {
	g.routeQuote(q, func(r *liveRunner, p *eventPlan, e strategyx.MarketEvent) {
		if (r.accountMode == trading.Demo) == source.demo {
			r.sendBackground(p, source.universe, e, "", nil)
		}
	})
}

func (g *accountRunners) backgroundFeeds(ctx context.Context, cfg *config.Manager, meter *market.TrafficMeter) {
	var wg sync.WaitGroup
	start := func(source backgroundSource) {
		c := cfg.Get()
		c.Market.Universe = source.universe
		c.Binance.APIBase, c.Binance.WSBase = config.UniverseBases(source.universe)
		if source.demo {
			c.Binance.WSBase = demoStreams[source.universe]
		}
		feed := market.NewMeteredBinanceFeed(c, meter)
		wg.Go(func() {
			feed.RunStrategyWS(ctx, func() []market.QuoteSubscription { return source.subscriptions(g) },
				func(q market.StrategyQuote) { source.publish(g, q) })
		})
	}
	for _, universe := range []string{"spot", "margin", "futures", "coinm", "options"} {
		start(backgroundSource{universe: universe})
		if demoStreams[universe] != "" {
			start(backgroundSource{universe: universe, demo: true})
		}
	}
	wg.Wait()
}

type backgroundPriceTarget struct {
	route strategyRoute
	key   backgroundKey
	entry backgroundEntry
}

// Each account owns its own bounded set of retained quotes. This lock covers
// only queue operations and price summaries, never a desk or broker call.
type backgroundPriceOverflow struct {
	mu     sync.Mutex
	prices map[backgroundPriceTarget]*priceRange
}

func (o *backgroundPriceOverflow) retain(item backgroundInput) {
	e := item.event
	if len(item.protect) == 0 || e.Type != strategyx.TriggerTrade || e.TimeMS <= 0 || e.TimeMS > time.Now().UnixMilli()+2000 {
		return
	}
	for _, entry := range item.protect {
		if e.TimeMS <= entry.ts.UnixMilli() {
			continue
		}
		if o.prices == nil {
			o.prices = make(map[backgroundPriceTarget]*priceRange)
		}
		target := backgroundPriceTarget{item.route, item.key, entry}
		if o.prices[target] == nil {
			o.prices[target] = new(priceRange)
		}
		o.prices[target].include(e)
	}
}

func (r *liveRunner) sendBackground(p *eventPlan, u string, e strategyx.MarketEvent, id string, ack chan error) bool {
	key := backgroundKey{u, e.Symbol, e.Type}
	if r.stopping.Load() || p == nil || !p.background[key] {
		return false
	}
	o := &r.clocks.backgroundOverflow
	o.mu.Lock()
	defer o.mu.Unlock()
	item := backgroundInput{route: p.route, key: key, event: e, entryID: id, ack: ack, epoch: r.clocks.backgroundLoss.Load(), protect: p.backgroundProtect[key]}
	select {
	case r.clocks.background <- item:
		return true
	default:
		o.retain(item)
		r.clocks.backgroundLoss.Add(1)
		select {
		case r.clocks.backgroundReady <- struct{}{}:
		default:
		}
		return false
	}
}

// Merge the *entire* lost prefix before dispatching any extreme. Otherwise a
// newer recovery trade can arrive before the older quote that crossed a stop.
// Leave the first input of the new epoch for normal delivery.
func (r *liveRunner) recoverBackground(ctx context.Context, desk backgroundDesk, item *backgroundInput, epoch *uint64) {
	o := &r.clocks.backgroundOverflow
	o.mu.Lock()
	*epoch = r.clocks.backgroundLoss.Load()
	var rejected []chan error
	for {
		if item.key.symbol != "" {
			if item.epoch == *epoch {
				break
			}
			o.retain(*item)
			if item.ack != nil {
				rejected = append(rejected, item.ack)
			}
			*item = backgroundInput{}
		}
		if len(r.clocks.background) == 0 {
			break
		}
		*item = <-r.clocks.background
	}
	batch := o.prices
	o.prices = nil
	o.mu.Unlock()
	for _, ack := range rejected {
		ack <- fmt.Errorf("后台退出行情积压，已丢弃该模型事件")
	}
	p := r.clocks.plan.Load()
	if p == nil || ctx.Err() != nil || r.stopping.Load() {
		return
	}
	for k := range p.background {
		_ = desk.StrategyEvent(ctx, k.universe, strategyx.MarketEvent{Type: k.kind, Symbol: k.symbol})
	}
	r.mgr.RecordAudit(model.AuditEvent{Kind: "STRATEGY_WARNING", Universe: p.route.universe, Reason: "后台退出行情积压，重置事件窗口。已启用盘中保护的原持仓仅检查保留的成交价极值与末价"})
	for target, prices := range batch {
		for _, x := range prices.pending(0, target.entry.id) {
			current := r.clocks.plan.Load()
			if current == nil || current.route != target.route || r.stopping.Load() || ctx.Err() != nil ||
				!slices.Contains(current.backgroundProtect[target.key], target.entry) {
				break
			}
			if err := desk.ProtectBackgroundTrade(ctx, target.key.universe, target.entry.id, target.entry.ts, x.input); err != nil {
				slog.Warn("后台价格保护处理失败", "account", r.accountID, "market", target.key.universe, "symbol", target.key.symbol, "err", err)
				break
			}
		}
	}
}

func (r *liveRunner) backgroundLoop(ctx context.Context, desk backgroundDesk) {
	var epoch uint64
	fills := map[string]float64{}
	for {
		var item backgroundInput
		select {
		case <-ctx.Done():
			return
		case <-r.clocks.backgroundReady:
		case item = <-r.clocks.background:
		}
		if r.clocks.backgroundLoss.Load() != epoch {
			r.recoverBackground(ctx, desk, &item, &epoch)
		}
		if item.key.symbol == "" {
			continue
		}
		p := r.clocks.plan.Load()
		key, e := item.key, item.event
		if ctx.Err() != nil || r.stopping.Load() || p == nil || item.route != p.route || !p.background[key] {
			if item.ack != nil {
				item.ack <- fmt.Errorf("后台退出会话已变化或当前不可用")
			}
			continue
		}
		if item.epoch != epoch {
			if item.ack != nil {
				item.ack <- fmt.Errorf("后台退出会话已变化或当前不可用")
			}
			continue
		}
		if item.ack != nil {
			item.ack <- desk.ModelExitEvent(ctx, key.universe, item.entryID, e)
			continue
		}
		if !acceptFill(fills, key.universe, e) {
			continue
		}
		if err := desk.StrategyEvent(ctx, key.universe, e); err != nil {
			slog.Warn("后台退出事件处理失败", "account", r.accountID, "market", key.universe, "symbol", e.Symbol, "err", err)
		}
	}
}
