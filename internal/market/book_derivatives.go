package market

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"math"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"binance-trader/internal/model"
	"binance-trader/internal/util"
)

// U 本位与期权的公有流共享 fstream。每组同时限制流数和 URL 长度，
// 给较长的期权合约名、非 ASCII 币种以及反向代理预留余量。
const (
	derivativeMaxStreams = 128
	derivativeQueryBytes = 3500
)

type derivativeGroup struct {
	url     string
	symbols map[string]string // 合约 -> 订阅名，精确核对组合流来源
	book    bool
}

func derivativeGroups(base, universe string, symbols []string) []derivativeGroup {
	syms := make([]string, 0, len(symbols))
	for _, sym := range symbols {
		if sym == "" || len(sym) > 128 || strings.IndexFunc(sym, func(c rune) bool {
			return !unicode.IsLetter(c) && !unicode.IsDigit(c) && !strings.ContainsRune("-_.", c)
		}) >= 0 {
			continue
		}
		syms = append(syms, strings.ToUpper(sym))
	}
	slices.Sort(syms)
	syms = slices.Compact(syms)
	var groups []derivativeGroup
	add := func(prefix, suffix string, book bool) {
		streams := map[string]string{}
		var query strings.Builder
		flush := func() {
			if query.Len() > 0 {
				groups = append(groups, derivativeGroup{base + prefix + "/stream?streams=" + query.String(), streams, book})
				streams = map[string]string{}
				query.Reset()
			}
		}
		for _, sym := range syms {
			lower := strings.ToLower(sym)
			part := url.QueryEscape(lower) + suffix
			if len(streams) == derivativeMaxStreams || query.Len()+1+len(part) > derivativeQueryBytes {
				flush()
			}
			if query.Len() > 0 {
				query.WriteByte('/')
			}
			query.WriteString(part)
			streams[sym] = lower + suffix
		}
		flush()
	}
	add("/public", "@bookTicker", true)
	if universe == "futures" {
		a := adapterFor(universe)
		add(a.wsPrefix, a.tickerSuffix, false)
	}
	return groups
}

type derivativeSocket struct {
	stop   context.CancelFunc
	done   chan struct{}
	state  string
	book   bool
	seen   map[string]int64
	filter *bookFilter
	price  *priceShard
}

type BookDemand struct {
	Changed  <-chan struct{}
	Ordinary func([]string) map[string]bool
	ExitOnly func(string) bool
}

// Keep manual out-of-pool contracts on separate shards. Adding or removing
// one of them must not repartition an active strategy's price and book feeds.
func (d BookDemand) groups(base, universe string, syms []string) []derivativeGroup {
	if universe != "futures" || d.ExitOnly == nil {
		return derivativeGroups(base, universe, syms)
	}
	var pool, held []string
	for _, sym := range syms {
		if d.ExitOnly(sym) {
			held = append(held, sym)
		} else {
			pool = append(pool, sym)
		}
	}
	return append(derivativeGroups(base, universe, pool), derivativeGroups(base, universe, held)...)
}

// RunFuturesWS leaves the price feed intact. Ordinary returns only the
// contracts that may forgo a live best bid/ask, never strategy event topics.
func (f *BinanceFeed) RunFuturesWS(ctx context.Context, onTick func(model.Tick), onBook func(string, float64, float64), symbols func() []string, status func(string), demand BookDemand) {
	f.runDerivativeWS(ctx, onTick, onBook, symbols, status, demand)
}

// 每个分片独立退避。先回收旧分片再启动替代者，确保迟到的旧连接
// 不会覆盖新盘口，也不会在新连接已推送后发出旧的失效通知。
func (f *BinanceFeed) runDerivativeWS(ctx context.Context, onTick func(model.Tick), onBook func(string, float64, float64), getSymbols func() []string, onStatus func(string), demand BookDemand) {
	cfg := f.getCfg()
	universe, base := cfg.Market.Universe, strings.TrimRight(cfg.Binance.WSBase, "/")
	current := func() bool {
		f.cfgMu.RLock()
		defer f.cfgMu.RUnlock()
		return f.cfg.Market.Universe == universe && strings.TrimRight(f.cfg.Binance.WSBase, "/") == base
	}
	active := map[string]*derivativeSocket{}
	var workers sync.WaitGroup
	ctx, cancel := context.WithCancel(ctx)
	defer workers.Wait()
	defer cancel()
	var statusMu sync.Mutex
	var summary string
	// 缩容移除故障分片时，即使没有新连接，也要恢复状态。
	reportLocked := func() {
		if len(active) == 0 {
			return
		}
		next := "connected"
		for _, other := range active {
			if other.state == "reconnecting" {
				next = "reconnecting"
				break
			}
			if other.state == "" {
				next = ""
			}
		}
		if next != "" && next != summary && onStatus != nil && ctx.Err() == nil && current() {
			summary = next
			onStatus(next)
		}
	}
	poll := time.NewTicker(2 * time.Second)
	defer poll.Stop()
	var fallback priceFallback
	var checkPrices <-chan time.Time
	if universe == "futures" && onTick != nil {
		check := time.NewTicker(5 * time.Second)
		defer check.Stop()
		checkPrices = check.C
	}
	var anchor string
	var shards []derivativeGroup
	var previous map[string]bool
	// A whole shard may be paused and later restored without leaving the
	// monitored pool. Keep its last update IDs until the symbols leave.
	paused := map[string]int64{}
	dynamic := universe == "futures" && demand.Ordinary != nil
	for ctx.Err() == nil && current() {
		var syms []string
		if getSymbols != nil {
			syms = getSymbols()
		}
		var ordinary map[string]bool
		if dynamic {
			ordinary = demand.Ordinary(syms)
		}
		if key := symHash(syms); key != anchor || !maps.Equal(previous, ordinary) {
			if key != anchor {
				shards = demand.groups(base, universe, syms)
				anchor = key
			}
			previous = ordinary
			plans := slices.Clone(shards)
			// The full-pool URL is a stable shard key. Browser selection,
			// trading demand and mode changes never repartition live sockets.
			selected := make(map[string]*derivativeGroup)
			if dynamic {
				plans = slices.DeleteFunc(plans, func(g derivativeGroup) bool {
					if !g.book {
						return false
					}
					part := g.selectBooks(ordinary)
					selected[g.url] = part
					return part == nil
				})
			}
			next := map[string]*derivativeSocket{}
			for _, g := range plans {
				next[g.url] = active[g.url]
				if s := active[g.url]; s != nil && s.filter != nil {
					s.filter.update(selected[g.url])
				}
			}
			// 重新分片后连续在池的标的仍要拒绝重复或迟到帧。价格、盘口使用各自的序号。
			retired := map[bool]map[string]int64{true: paused, false: {}}
			for key, s := range active {
				if next[key] == nil {
					s.stop()
					<-s.done
					maps.Copy(retired[s.book], s.seen)
				}
			}
			paused = make(map[string]int64)
			for _, symbol := range syms {
				if ordinary[symbol] && retired[true][symbol] > 0 {
					paused[symbol] = retired[true][symbol]
				}
			}
			statusMu.Lock()
			active = next
			for _, g := range plans {
				if active[g.url] != nil {
					continue
				}
				child, stop := context.WithCancel(ctx)
				s := &derivativeSocket{stop: stop, done: make(chan struct{}), book: g.book, seen: make(map[string]int64, len(g.symbols))}
				if part := selected[g.url]; part != nil {
					s.filter = newBookFilter(part)
				}
				if !g.book && onTick != nil {
					s.price = newPriceShard(g)
				}
				for sym := range g.symbols {
					s.seen[sym] = retired[g.book][sym]
				}
				active[g.url] = s
				workers.Go(func() {
					defer close(s.done)
					f.runDerivativeGroup(child, g, s, universe, current, onTick, onBook, func(state string) {
						statusMu.Lock()
						defer statusMu.Unlock()
						s.state = state
						reportLocked()
					})
				})
			}
			reportLocked()
			statusMu.Unlock()
		}
	wait:
		for {
			select {
			case <-ctx.Done():
				return
			case <-poll.C:
				break wait
			case <-demand.Changed:
				break wait
			case now := <-checkPrices:
				fallback.poll(ctx, now, active, f, &workers)
			case ticks := <-fallback.pending:
				if ctx.Err() != nil || !current() {
					return
				}
				fallback.deliver(active, ticks, onTick)
			}
		}
	}
}

// Pongs and command receipts can keep a broken connection open indefinitely.
// Rotate this socket only when every live quote in the shard has expired.
func watchFuturesBook(cancel context.CancelFunc, emit func(string, float64, float64)) (func(string, float64, float64), func()) {
	idle := time.AfterFunc(derivativeBookTTL, cancel)
	return func(sym string, bid, ask float64) {
		if bid > 0 && ask >= bid {
			idle.Reset(derivativeBookTTL)
		}
		emit(sym, bid, ask)
	}, func() { idle.Stop() }
}

func (f *BinanceFeed) runDerivativeGroup(ctx context.Context, g derivativeGroup, socket *derivativeSocket, universe string, current func() bool, onTick func(model.Tick), onBook func(string, float64, float64), status func(string)) {
	filter, seen := socket.filter, socket.seen
	backoff := time.Second
	book := func(symbol string, bid, ask float64) {
		f.mu.Lock()
		_, tracked := f.cumVol[symbol]
		removed := f.poolSet && !tracked
		f.mu.Unlock()
		if !removed && onBook != nil {
			onBook(symbol, bid, ask)
		}
	}
	for ctx.Err() == nil && current() {
		child, cancel := context.WithTimeout(ctx, 23*time.Hour+50*time.Minute)
		initial := &g
		if filter != nil {
			initial = filter.want.Load()
		}
		c, err := f.dialWS(child, initial.url)
		start := time.Now()
		if err == nil {
			c.SetReadLimit(1 << 20)
			stopClose := context.AfterFunc(child, func() { closeQuiet(c) })
			var priceTick func(model.Tick)
			var stopWatch func()
			receiveBook := book
			if socket.price != nil {
				priceTick, stopWatch = socket.price.watch(cancel, onTick)
			} else if g.book && universe == "futures" {
				receiveBook, stopWatch = watchFuturesBook(cancel, book)
			}
			var writer sync.WaitGroup
			var session *bookSession
			if filter != nil {
				session = newBookSession(initial)
				writer.Go(func() { filter.reconcile(child, c, session) })
			}
			status("connected")
			for child.Err() == nil {
				_, data, readErr := c.ReadMessage()
				if readErr != nil || child.Err() != nil || !current() {
					break
				}
				if g.book {
					part := initial
					if filter != nil {
						part = filter.want.Load()
					}
					if ack := part.readBook(data, universe, seen, receiveBook, session); ack.ID > 0 && session != nil {
						session.confirm(ack, time.Now())
					}
				} else if priceTick != nil {
					f.emitMini(data, g.symbols, seen, priceTick)
				}
			}
			if stopWatch != nil {
				stopWatch()
			}
			stopClose()
			cancel()
			closeQuiet(c)
			writer.Wait()
			if g.book && current() {
				for sym := range g.symbols {
					book(sym, 0, 0)
				}
			}
		}
		cancel()
		if ctx.Err() != nil || !current() {
			return
		}
		status("reconnecting")
		if time.Since(start) > time.Minute {
			backoff = time.Second
		}
		slog.Warn("行情分片断开，正在重连", "market", universe, "book", g.book, "streams", len(g.symbols))
		if !waitBackoff(ctx, backoff) {
			return
		}
		backoff = backoffStep(backoff)
	}
}

// 显式声明大小写冲突字段，避免 encoding/json 将数量或方向当作价格和合约代码。
type derivativeBookMsg struct {
	bookTickerMsg
	Side    string          `json:"S"`
	Event   string          `json:"e"`
	Time    int64           `json:"E"`
	Update  int64           `json:"u"`
	Upper   int64           `json:"U"`
	Product json.RawMessage `json:"st"`
}

func (g derivativeGroup) emitBook(data []byte, universe string, books map[string]int64, onBook func(string, float64, float64)) (receipt bookReceipt) {
	return g.readBook(data, universe, books, onBook, nil)
}

func (g derivativeGroup) readBook(data []byte, universe string, books map[string]int64, onBook func(string, float64, float64), session *bookSession) (receipt bookReceipt) {
	var packet struct {
		bookReceipt
		Stream string            `json:"stream"`
		Data   derivativeBookMsg `json:"data"`
	}
	if json.Unmarshal(data, &packet) != nil {
		return
	}
	if packet.ID > 0 {
		return packet.bookReceipt
	}
	m := packet.Data
	if m.Event != "bookTicker" || packet.Stream == "" || g.symbols[m.Symbol] != packet.Stream ||
		m.Update <= books[m.Symbol] || universe == "futures" && !usdmProduct(m.Product) || session != nil && !session.accepts(packet.Stream) {
		return
	}
	if staleMarketTime(m.Time, time.Now()) {
		return
	}
	bid, ask := util.ParseFloat(m.Bid), util.ParseFloat(m.Ask)
	if !(bid > 0 && ask >= bid) || math.IsInf(ask, 0) ||
		m.BidQty != "" && !(util.ParseFloat(m.BidQty) > 0) || m.AskQty != "" && !(util.ParseFloat(m.AskQty) > 0) {
		bid, ask = 0, 0
	}
	books[m.Symbol] = m.Update
	onBook(m.Symbol, bid, ask)
	return
}

func usdmProduct(st json.RawMessage) bool {
	return st == nil || string(st) == "1" || string(st) == `"1"`
}

func staleMarketTime(ms int64, now time.Time) bool {
	const maxAge = 15 * time.Second
	return ms < now.Add(-maxAge).UnixMilli() || ms > now.Add(maxAge).UnixMilli()
}

func (f *BinanceFeed) emitMini(data []byte, symbols map[string]string, seen map[string]int64, onTick func(model.Tick)) {
	var packet struct {
		Stream string `json:"stream"`
		Data   struct {
			tickerMsg
			Side    string          `json:"S"`
			Product json.RawMessage `json:"st"`
		} `json:"data"`
	}
	if json.Unmarshal(data, &packet) != nil {
		return
	}
	m := packet.Data
	now := time.Now()
	if m.EventName != "24hrMiniTicker" || packet.Stream == "" || symbols[m.Symbol] != packet.Stream ||
		!usdmProduct(m.Product) || staleMarketTime(m.Event, now) || m.Event <= seen[m.Symbol] {
		return
	}
	px, volume := util.ParseFloat(m.LastPrice), util.ParseFloat(m.Volume)
	if !(px > 0 && volume >= 0) || math.IsInf(px, 0) || math.IsInf(volume, 0) {
		return
	}
	seen[m.Symbol] = m.Event
	f.emitTicker(tickerMsg{Symbol: m.Symbol, Event: m.Event, LastPrice: m.LastPrice, Volume: m.Volume}, now, onTick)
}
