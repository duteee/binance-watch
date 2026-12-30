package market

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

func sampleRadar(t *testing.T) (*Engine, config.BookSubscriptions, *[]model.RadarEvent) {
	t.Helper()
	eng := NewEngine()
	var history []model.RadarEvent
	sc := config.Default().Scanner
	sc.Radar.Enabled, sc.Radar.SpreadEnabled, sc.AlertSpreadPct = true, true, 2
	eng.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: "ETHUSDT"}, {Symbol: "BTCUSDT"}}, "futures", sc, func(e model.RadarEvent) { history = append(history, e) })
	return eng, config.BookSubscriptions{Mode: "balanced", IntervalSec: 5, FollowSelection: true}, &history
}

func TestBalancedBookIsolationExpiryAndRetiredReplies(t *testing.T) {
	e, policy, events := sampleRadar(t)
	const sym = "ETHUSDT"
	now := time.Now()
	e.OnTick(model.Tick{Symbol: sym, Price: 110, VolDelta: 42, TS: now})
	e.OnBook(sym, 109, 110)
	e.OnBook("BTCUSDT", 100, 101)
	ordinary := map[string]bool{sym: true}
	e.SetDisplayBooks(policy, ordinary)
	req, rules := e.sampleRequest(now, time.Time{})
	row := snapshotBookRow{Symbol: sym, Time: now.UnixMilli(), Bid: "90", Ask: "115", BidQty: "2", AskQty: "1"}
	rows := []snapshotBookRow{row, {Symbol: "BTCUSDT", Time: now.UnixMilli(), Bid: "50", Ask: "400", BidQty: "2", AskQty: "1"}}
	e.applyBookSamples(req, rules, rows, now)
	e.applyBookSamples(req, rules, rows, now)
	e.OnBook(sym, 85, 145)
	e.InvalidateBook(sym)
	if len(*events) != 1 || (*events)[0].BookSource != "snapshot" || (*events)[0].Hits[0].Rule != "spread" {
		t.Fatalf("bad radar history %+v", *events)
	}
	if b, a := e.BidAsk(sym); b != 0 || a != 0 {
		t.Fatal("display quote in execution", b, a)
	}
	if b, a := e.BidAsk("BTCUSDT"); b != 100 || a != 101 {
		t.Fatal("protected book changed", b, a)
	}
	s, _ := e.Snapshot(sym, now, 60, nil, 0, nil)
	ev, _ := e.EventSnapshot(sym)
	if ev.HasSpread || s.HasSpread || s.Radar != nil || s.Price != 110 || s.Volume1m != 42 || e.PointCount(sym) != 1 || !e.lastTick.Equal(now) {
		t.Fatal("contaminated strategy clock", s, ev)
	}
	for _, v := range e.LiveSnapshots(now, 60, nil, 0, nil) {
		if v.Symbol == sym && v.HasSpread {
			t.Fatal("sample leaked into export")
		}
	}
	check := func(at time.Time, source string, has bool) {
		t.Helper()
		for _, v := range e.Snapshots(at, 60, nil, 0, nil) {
			if v.Symbol == sym {
				if v.BookSource != source || v.HasSpread != has || (v.Radar != nil) != has || has && v.BookAt != row.Time {
					t.Fatal("wrong scanner state", v)
				}
				return
			}
		}
		t.Fatal("missing scanner symbol")
	}
	check(now, "snapshot", true)
	check(now.Add(10*time.Second), "snapshot", false)
	paused := policy
	paused.Mode = "economy"
	e.SetDisplayBooks(paused, ordinary)
	e.applyBookSamples(req, rules, rows, now)
	check(now, "paused", false)
	e.SetDisplayBooks(policy, ordinary)
	e.applyBookSamples(req, rules, rows, now)
	check(now, "snapshot", false)
	e.SetDisplayBooks(config.DefaultBookSubscriptions(), nil)
	e.OnBook(sym, 90, 115)
	e.applyBookSamples(req, rules, rows, now)
	if b, a := e.BidAsk(sym); b != 90 || a != 115 || len(*events) != 1 {
		t.Fatal("promotion reset signal or discarded live book", b, a, *events)
	}
}

func TestBookSamplesRejectBadRows(t *testing.T) {
	e, policy, _ := sampleRadar(t)
	const sym = "ETHUSDT"
	now := time.Now()
	e.SetDisplayBooks(policy, map[string]bool{sym: true})
	req, rules := e.sampleRequest(now, time.Time{})
	row := snapshotBookRow{Symbol: sym, Time: now.UnixMilli(), Bid: "100", Ask: "101", BidQty: "2", AskQty: "1"}
	for _, edit := range []func(*snapshotBookRow){
		func(r *snapshotBookRow) { r.Ask = "99" }, func(r *snapshotBookRow) { r.BidQty = "0" },
		func(r *snapshotBookRow) { r.Ask = "Inf" }, func(r *snapshotBookRow) { r.Bid = "NaN" },
		func(r *snapshotBookRow) { r.Time -= 11000 }, func(r *snapshotBookRow) { r.Time += 3000 },
		func(r *snapshotBookRow) { r.Product = json.RawMessage("2") }, func(r *snapshotBookRow) { r.Symbol = "OTHER" },
		nil,
	} {
		e.applyBookSamples(req, rules, []snapshotBookRow{row}, now)
		if req.books[sym].at.IsZero() {
			t.Fatal("missing valid book")
		}
		rows := []snapshotBookRow{row}
		if edit == nil {
			rows = append(rows, row)
		} else {
			edit(&rows[0])
		}
		e.applyBookSamples(req, rules, rows, now)
		if !req.books[sym].at.IsZero() {
			t.Fatal("accepted invalid book", rows)
		}
	}
}

func TestBookSamplerDefersToBudgetAndBackoff(t *testing.T) {
	e, policy, _ := sampleRadar(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != bookSnapshotPath {
			t.Error(r.URL)
		}
		calls.Add(1)
		w.Header().Set("Retry-After", "100")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	cfg := config.Default()
	cfg.Binance.APIBase, cfg.Market.Universe, cfg.Binance.WeightLimitPerMin = srv.URL, "futures", 1200
	f := newBinanceFeed(cfg, &http.Transport{})
	f.wt.Observe("710")
	e.SetDisplayBooks(policy, map[string]bool{"ETHUSDT": true})
	var sampler BookSampler
	ctx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
	defer cancel()
	sampler.Run(ctx, f, e, func(cb func()) { cb() })
	if calls.Load() != 0 {
		t.Fatal("optional snapshot consumed core budget")
	}
	f.wt.Observe("0")
	ctx, stop := context.WithTimeout(context.Background(), 6100*time.Millisecond)
	defer stop()
	sampler.Run(ctx, f, e, func(cb func()) { cb() })
	if calls.Load() != 1 {
		t.Fatal("failed to honor rate limit", calls.Load())
	}
}

func TestFuturesBookChangeLeavesLiveQuotesAndPriceSocketIntact(t *testing.T) {
	type command struct {
		ID     int64
		Method string
		Params []string
	}
	var priceDials, bookDials atomic.Int32
	requests := make(chan command, 8)
	books := make(chan string, 16)
	ticks := make(chan string, 4)
	f := derivativeTestFeed(t, "futures", func(c *websocket.Conn, u *url.URL) {
		stream := u.Query().Get("streams")
		if u.Path == "/market/stream" {
			priceDials.Add(1)
			if stream != "btcusdt@miniTicker/ethusdt@miniTicker" {
				t.Error("price subscription changed", stream)
			}
			_ = c.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"stream":"ethusdt@miniTicker","data":{"e":"24hrMiniTicker","s":"ETHUSDT","E":%d,"c":"98","v":"7"}}`, time.Now().UnixMilli())))
			c.ReadMessage()
			return
		}
		bookDials.Add(1)
		if stream != "btcusdt@bookTicker/ethusdt@bookTicker" {
			t.Error("initial realtime missing", stream)
		}
		send := func(sym string, i int64) {
			data := fmt.Sprintf(`{"stream":"%s@bookTicker","data":{"e":"bookTicker","s":"%s","E":%d,"u":%d,"b":"98","a":"99"}}`, strings.ToLower(sym), sym, time.Now().UnixMilli(), i)
			_ = c.WriteMessage(websocket.TextMessage, []byte(data))
		}
		send("BTCUSDT", 1)
		for {
			var req command
			if c.ReadJSON(&req) != nil {
				return
			}
			requests <- req
			send("BTCUSDT", req.ID+1)
			send("ETHUSDT", req.ID+1)
			if req.ID == 1 {
				// Reject a display-only change. Never redial the retained BTC book.
				if c.WriteJSON(map[string]any{"id": req.ID, "code": 2, "msg": "invalid request"}) != nil {
					return
				}
				continue
			}
			if c.WriteJSON(map[string]any{"id": req.ID, "result": nil}) != nil {
				return
			}
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	var limited atomic.Bool
	changed := make(chan struct{}, 1)
	go func() {
		defer close(done)
		f.RunFuturesWS(ctx, func(tick model.Tick) { ticks <- tick.Symbol }, func(sym string, bid, ask float64) {
			if bid == 0 {
				sym += "-cleared"
			}
			books <- sym
		}, func() []string { return []string{"BTCUSDT", "ETHUSDT"} }, nil, BookDemand{Changed: changed, Ordinary: func([]string) map[string]bool {
			if limited.Load() {
				return map[string]bool{"ETHUSDT": true}
			}
			return nil
		}})
	}()
	if nextStreamValue(t, ticks) != "ETHUSDT" || nextStreamValue(t, books) != "BTCUSDT" {
		t.Fatal("initial quotes missing")
	}
	for _, op := range []string{"UNSUBSCRIBE", "UNSUBSCRIBE", "SUBSCRIBE"} {
		limited.Store(op == "UNSUBSCRIBE")
		changed <- struct{}{}
		req := nextStreamValue(t, requests)
		if req.Method != op || !slices.Equal(req.Params, []string{"ethusdt@bookTicker"}) {
			t.Fatal(req)
		}
		if symbol := nextStreamValue(t, books); symbol != "BTCUSDT" {
			t.Fatal("unexpected late or cleared quote", symbol)
		}
	}
	if symbol := nextStreamValue(t, books); symbol != "ETHUSDT" {
		t.Fatal("promotion did not resume", symbol)
	}
	cancel()
	nextStreamValue(t, done)
	if priceDials.Load() != 1 || bookDials.Load() != 1 {
		t.Fatal("restarted a retained socket", priceDials.Load(), bookDials.Load())
	}
}
