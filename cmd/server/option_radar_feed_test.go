package main

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"binance-trader/internal/api"
	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
)

// Exercise discovery, seed and both live streams through the actual feed loop.
// No account strategy, chart or browser is subscribed.
func TestOptionRadarFeedWithoutStrategyClock(t *testing.T) {
	testOptionRadarFeed(t, false)
}

func TestOptionRadarFeedRecoversMissingTradesWithoutRetrigger(t *testing.T) {
	testOptionRadarFeed(t, true)
}

func testOptionRadarFeed(t *testing.T, reconnect bool) {
	t.Helper()
	const sym = "BTC-270326-120000-C"
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	releaseTrade := make(chan struct{})
	disconnect := make(chan struct{})
	releaseRecovery := make(chan struct{})
	releaseNext := make(chan struct{})
	var attempts, initialReads, recoveryReads atomic.Int32
	var firstTradeMS atomic.Int64
	minute := time.Now().Truncate(time.Minute)
	start := minute.Add(-66 * time.Minute).UnixMilli()
	baseline := minute.Add(-12 * time.Minute).UnixMilli()
	upgrader := websocket.Upgrader{}
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/eapi/v1/exchangeInfo":
			fmt.Fprintf(w, `{"optionSymbols":[{"symbol":%q,"quoteAsset":"USDT","status":"TRADING"}]}`, sym)
		case "/eapi/v1/ticker":
			fmt.Fprintf(w, `[{"symbol":%q,"lastPrice":"100","quoteVolume":"500000"}]`, sym)
		case "/eapi/v1/klines":
			fmt.Fprintf(w, `[[%d,"100","100","100","100","0",%d,"0",0,"0","0","0"],
				[%d,"100","100","100","100","0.125",%d,"12.5",1,"0","0","0"]]`,
				start, start+59_999, baseline, baseline+59_999)
		case "/eapi/v1/trades":
			if q := r.URL.Query(); q.Get("symbol") != sym || q.Get("limit") != "500" {
				t.Errorf("unexpected recovery request %s", r.URL)
				http.Error(w, "bad parameters", http.StatusBadRequest)
				return
			}
			// Trade 1 is already included in the historical minute above.
			old := fmt.Sprintf(`{"symbol":%q,"tradeId":1,"time":%d,"price":"100","qty":"0.125"}`, sym, baseline+100)
			if attempts.Load() < 2 {
				initialReads.Add(1)
				fmt.Fprintf(w, "[%s]", old)
				return
			}
			recoveryReads.Add(1)
			select {
			case <-ctx.Done():
				return
			case <-releaseRecovery:
			}
			// Trade 2 overlaps the stream, trade 3 only exists in history.
			first := firstTradeMS.Load()
			fmt.Fprintf(w, `[%s,{"symbol":%q,"tradeId":2,"time":%d,"price":"103.5","qty":"0.125"},
				{"symbol":%q,"tradeId":3,"time":%d,"price":"103.5","qty":"0.25"}]`, old, sym, first, sym, first+100)
		case "/public/stream":
			c, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			_ = c.SetReadDeadline(time.Now().Add(18 * time.Second))
			if stream := r.URL.Query().Get("streams"); stream != "" {
				if stream != strings.ToLower(sym)+"@bookTicker" {
					t.Errorf("unexpected book stream %s", stream)
					return
				}
				_ = c.WriteJSON(map[string]any{"stream": stream, "data": map[string]any{
					"e": "bookTicker", "s": sym, "u": 5, "E": time.Now().UnixMilli(), "b": "103.5", "a": "104.5", "B": "2", "A": "9",
				}})
			} else {
				var cmd struct {
					Method string
					Params []string
					ID     int64
				}
				if err := c.ReadJSON(&cmd); err != nil || cmd.Method != "SUBSCRIBE" ||
					!slices.Equal(cmd.Params, []string{"btcusdt@optionTrade"}) {
					t.Errorf("unexpected trade subscription %+v: %v", cmd, err)
					return
				}
				attempt := attempts.Add(1)
				_ = c.WriteJSON(map[string]any{"id": cmd.ID, "result": nil})
				select {
				case <-ctx.Done():
					return
				case <-releaseTrade:
				}
				send := func(id, ts int64) {
					_ = c.WriteJSON(map[string]any{"stream": cmd.Params[0], "data": map[string]any{
						"e": "trade", "s": sym, "S": "SELL", "T": ts, "t": id, "p": "103.5", "q": "0.125",
					}})
				}
				if attempt == 1 {
					firstTradeMS.Store(time.Now().UnixMilli())
				}
				send(2, firstTradeMS.Load())
				if reconnect && attempt == 1 {
					select {
					case <-ctx.Done():
					case <-disconnect:
					}
					return
				}
				if attempt == 2 {
					select {
					case <-ctx.Done():
						return
					case <-releaseNext:
						send(4, time.Now().UnixMilli())
					}
				}
			}
			_, _, _ = c.ReadMessage()
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer host.Close()
	ws := "ws" + strings.TrimPrefix(host.URL, "http")
	t.Setenv("BT_API_BASE", host.URL)
	t.Setenv("BT_WS_BASE", ws)
	r, eng, mgr, _ := setupTestRunner(t, &mockRunnerBroker{mode: "off"})
	if err := r.cfgMgr.SetUniverseRuntime("options"); err != nil {
		t.Fatal(err)
	}
	cfg := r.cfgMgr.Get()
	if cfg.Binance.APIBase != host.URL || cfg.Binance.WSBase != ws {
		t.Fatal("feed must use only the local test endpoints")
	}
	srv := api.NewServer(r.cfgMgr, eng, mgr, r.st, r.hub, &execution.DisabledBroker{})
	feeds := newFeedRunner(r.cfgMgr, eng, mgr, srv)
	feed := market.NewBinanceFeed(cfg)
	feeds.current, feeds.cancel = feed, cancel
	events := make(chan model.RadarEvent, 4)
	feeds.recordRadar = func(ev model.RadarEvent) {
		select {
		case events <- ev:
		case <-ctx.Done():
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		feeds.serve(ctx, feed)
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("feed did not stop on cancellation")
		}
	}()
	waitSnapshot := func(reason string, ready func(model.Snapshot) bool) model.Snapshot {
		t.Helper()
		poll := time.NewTicker(10 * time.Millisecond)
		defer poll.Stop()
		for {
			s, ok := eng.Snapshot(sym, time.Now(), 60, nil, 0, nil)
			if ok && ready(s) {
				return s
			}
			select {
			case <-ctx.Done():
				t.Fatalf("waiting for %s: %+v, attempts=%d, reads=%d/%d", reason, s, attempts.Load(), initialReads.Load(), recoveryReads.Load())
			case <-poll.C:
			}
		}
	}
	for _, rule := range []string{"rise", "volume"} {
		select {
		case ev := <-events:
			if ev.Universe != "options" || ev.Symbol != sym || ev.Price != 104 || len(ev.Hits) != 1 || ev.Hits[0].Rule != rule {
				t.Fatalf("wanted %s from option midpoint: %+v", rule, ev)
			}
			if rule == "rise" {
				waitSnapshot("initial catch-up", func(s model.Snapshot) bool {
					return initialReads.Load() > 0 && s.OptionVolumeStatus == ""
				})
				close(releaseTrade)
			} else if ev.Hits[0].RisePct != 4 || ev.Hits[0].Value < 5 {
				t.Fatalf("wrong volume evidence: %+v", ev)
			}
		case <-ctx.Done():
			t.Fatalf("no %s event without a strategy clock", rule)
		}
	}
	s, ok := eng.Snapshot(sym, time.Now(), 60, nil, 0, nil)
	if !ok || !s.HasSpread || !s.VolumeAlert || s.Price != 104 || s.Volume1m != .125 || math.Abs(s.VolumeRatio-30) > 1e-9 {
		t.Fatalf("live quote and trade mismatch: %+v", s)
	}
	if reconnect {
		close(disconnect)
		pending := waitSnapshot("gap while history is pending", func(s model.Snapshot) bool {
			return recoveryReads.Load() > 0 && s.OptionVolumeStatus != ""
		})
		if pending.VolumeAlert || pending.VolumeRatio != 0 || pending.Volume1m != 0 || pending.Price != 104 {
			t.Fatalf("partial volume exposed or independent midpoint lost during catch-up: %+v", pending)
		}
		close(releaseRecovery)
		restored := waitSnapshot("trade 3 recovered", func(s model.Snapshot) bool {
			return s.OptionVolumeStatus == "" && s.Volume1m == .375
		})
		if !restored.VolumeAlert || math.Abs(restored.VolumeRatio-45) > 1e-9 {
			t.Fatalf("overlap or omitted quantity after reconnect: %+v", restored)
		}
		close(releaseNext)
		live := waitSnapshot("next live trade", func(s model.Snapshot) bool {
			return s.OptionVolumeStatus == "" && s.Volume1m == .5
		})
		if !live.VolumeAlert || math.Abs(live.VolumeRatio-48) > 1e-9 || attempts.Load() != 2 {
			t.Fatalf("ongoing volume alert or quantity lost: %+v", live)
		}
	}
	if err := feeds.switchUniverse("spot"); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-events:
		t.Fatalf("duplicate event for a continuous hit: %+v", ev)
	default:
	}
}

func TestOptionTradeCannotAdvancePriceWatchdogOrCrossFeeds(t *testing.T) {
	const sym = "BTC-270326-120000-C"
	eng := market.NewEngine()
	feeds := &feedRunner{engine: eng}
	install := func(universe string) activeFeed {
		eng.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: sym}}, universe, config.Default().Scanner, nil)
		feeds.current = &market.BinanceFeed{}
		stream := feeds.target(feeds.current)
		stream.lastWS = &atomic.Int64{}
		return stream
	}
	old := install("options")
	old.bookHandler(true)(sym, 99, 101)
	if old.lastWS.Load() == 0 {
		t.Fatal("fresh option midpoint did not advance watchdog")
	}
	old.lastWS.Store(1)
	trade := market.OptionTrade{Symbol: sym, ID: 7, Price: 99, Qty: 1, TS: time.Now()}
	old.apply(func() { eng.OnOptionTrade(trade) })
	s, _ := eng.Snapshot(sym, time.Now(), 60, nil, 0, nil)
	if old.lastWS.Load() != 1 || s.Volume1m != 1 || s.Price != 100 {
		t.Fatalf("trade affected midpoint or watchdog: %+v", s)
	}
	wrong := install("futures")
	wrong.apply(func() { eng.OnOptionTrade(trade) })
	s, _ = eng.Snapshot(sym, time.Now(), 60, nil, 0, nil)
	if wrong.lastWS.Load() != 0 || s.Volume1m != 0 || s.Price != 0 {
		t.Fatalf("option trade leaked into futures: %+v", s)
	}
	// A → B → A with the very same symbol must invalidate the first A's callbacks.
	current := install("options")
	old.bookHandler(true)(sym, 102, 104)
	old.apply(func() { eng.OnOptionTrade(trade) })
	current.bookHandler(true)(sym, 119, 121)
	current.apply(func() { eng.OnOptionTrade(market.OptionTrade{Symbol: sym, ID: 8, Qty: 2, TS: time.Now(), Price: 121}) })
	s, _ = eng.Snapshot(sym, time.Now(), 60, nil, 0, nil)
	if old.lastWS.Load() != 1 || current.lastWS.Load() == 0 || s.Price != 120 || s.Volume1m != 2 {
		t.Fatalf("retired feed callback reached the active series: %+v", s)
	}
}
