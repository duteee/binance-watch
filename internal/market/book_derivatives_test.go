package market

import (
	"context"
	"fmt"
	"maps"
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

func TestDerivativeStreamPlans(t *testing.T) {
	base := "wss://example.invalid"
	for _, universe := range []string{"futures", "options"} {
		syms := make([]string, 1027)
		for i := range syms {
			syms[i] = fmt.Sprintf("COIN%dUSDT", i)
			if universe == "options" {
				syms[i] = fmt.Sprintf("BTC-291226-%d-C", 90000+i)
			}
		}
		syms[0] = "测试USDT"
		groups := derivativeGroups(base, universe, append(syms, syms[0], "INVALID/XYZ", ""))
		books, minis := map[string]bool{}, map[string]bool{}
		for _, g := range groups {
			u, err := url.Parse(g.url)
			if err != nil || u.Host != "example.invalid" || len(u.RawQuery) > derivativeQueryBytes+len("streams=") {
				t.Fatal(g.url, err)
			}
			names := strings.Split(u.Query().Get("streams"), "/")
			if len(names) == 0 || len(names) > derivativeMaxStreams || len(names) != len(g.symbols) {
				t.Fatal(len(names), len(g.symbols))
			}
			for _, name := range names {
				sym, kind, _ := strings.Cut(name, "@")
				set := books
				if g.book {
					if u.Path != "/public/stream" || kind != "bookTicker" {
						t.Fatal(g.url)
					}
				} else {
					if u.Path != "/market/stream" || kind != "miniTicker" {
						t.Fatal(g.url)
					}
					set = minis
				}
				key := strings.ToUpper(sym)
				if set[key] || g.symbols[key] != name {
					t.Fatal("wrong stream", name)
				}
				set[key] = true
			}
		}
		if len(books) != len(syms) || universe == "futures" && !maps.Equal(books, minis) || universe == "options" && len(minis) != 0 {
			t.Fatalf("%s subscriptions: %d books, %d mini", universe, len(books), len(minis))
		}
		slices.Reverse(syms)
		for i, g := range derivativeGroups(base, universe, syms) {
			if g.url != groups[i].url {
				t.Fatal("order-only change caused reconnect")
			}
		}
	}
}

func TestDerivativeBookValidityAndSequence(t *testing.T) {
	g := derivativeGroups("", "futures", []string{"ETHUSDT"})[0]
	seen := map[string]int64{}
	var got [][2]float64
	book := func(sym string, bid, ask float64) {
		if sym != "ETHUSDT" {
			t.Fatal(sym)
		}
		got = append(got, [2]float64{bid, ask})
	}
	now := time.Now().UnixMilli()
	send := func(stream string, when int64, id int, fields string) {
		data := fmt.Sprintf(`{"stream":"%s@bookTicker","data":{"e":"bookTicker","E":%d,"u":%d,%s}}`, stream, when, id, fields)
		g.emitBook([]byte(data), "futures", seen, book)
	}
	const valid = `"s":"ETHUSDT","b":"101","B":"0.1","a":"102","A":"0.2"`
	send("ethusdt", now, 1, valid+`,"st":1,"S":"BUY"`)
	send("ethusdt", now, 1, valid)
	send("ethusdt", now, 0, valid)
	send("ethusdt", now, 2, valid+`,"st":2`)
	send("ethusdt", now, 2, `"S":"ETHUSDT","b":"101","a":"102"`)
	send("btcusdt", now, 2, valid)
	send("ethusdt", now-60000, 2, valid)
	send("ethusdt", now+60000, 2, valid)
	send("ethusdt", now, 2, `"s":"ETHUSDT","b":"0","a":"102"`)
	send("ethusdt", now, 3, `"s":"ETHUSDT","b":"100","a":"102","A":"0"`)
	send("ethusdt", now, 4, `"s":"ETHUSDT","b":"100","a":"Inf"`)
	send("ethusdt", now, 5, valid)
	if !slices.Equal(got, [][2]float64{{101, 102}, {}, {}, {}, {101, 102}}) {
		t.Fatalf("book updates: %v", got)
	}
}

func derivativeTestFeed(t *testing.T, universe string, serve func(*websocket.Conn, *url.URL)) *BinanceFeed {
	t.Helper()
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		c.SetReadDeadline(time.Now().Add(10 * time.Second))
		serve(c, r.URL)
	}))
	t.Cleanup(srv.Close)
	cfg := config.Default()
	cfg.Market.Universe = universe
	cfg.Binance.WSBase = "ws" + strings.TrimPrefix(srv.URL, "http")
	return newBinanceFeed(cfg, &http.Transport{})
}

func nextStreamValue[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case x := <-ch:
		return x
	case <-time.After(6 * time.Second):
		t.Fatal("timed out waiting for mock stream")
		var zero T
		return zero
	}
}

func TestDerivativeRunWSSeparatesBookAndPriceReconnect(t *testing.T) {
	var books, ticks atomic.Int32
	sent := make(chan struct{})
	f := derivativeTestFeed(t, "futures", func(c *websocket.Conn, u *url.URL) {
		stream := u.Query().Get("streams")
		if u.Path == "/market/stream" && stream == "ethusdt@miniTicker" {
			ticks.Add(1)
			now := time.Now().UnixMilli()
			for i, product := range []int{1, 2, 1} {
				raw := fmt.Sprintf(`{"stream":"ethusdt@miniTicker","data":{"e":"24hrMiniTicker","s":"ETHUSDT","E":%d,"c":"103","v":"%d","st":%d}}`, now+int64(i), 20+i, product)
				if c.WriteMessage(websocket.TextMessage, []byte(raw)) != nil {
					return
				}
			}
		} else if u.Path == "/public/stream" && stream == "ethusdt@bookTicker" {
			attempt := books.Add(1)
			select {
			case <-sent:
			case <-time.After(5 * time.Second):
				return
			}
			for id := int32(1); id <= attempt; id++ {
				raw := fmt.Sprintf(`{"stream":"ethusdt@bookTicker","data":{"e":"bookTicker","s":"ETHUSDT","E":%d,"u":%d,"b":"%d","a":"105","st":1}}`, time.Now().UnixMilli(), id, 100+id)
				if c.WriteMessage(websocket.TextMessage, []byte(raw)) != nil {
					return
				}
			}
			if attempt == 1 {
				return
			}
		} else {
			t.Errorf("incorrect WS route %s", u)
			return
		}
		c.ReadMessage()
	})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan struct{})
	prices := make(chan model.Tick, 10)
	quotes := make(chan [2]float64, 10)
	go func() {
		defer close(done)
		f.RunWS(ctx, func(tick model.Tick) { prices <- tick }, func(sym string, bid, ask float64) { quotes <- [2]float64{bid, ask} }, func() []string { return []string{"ETHUSDT"} }, nil)
	}()
	for _, delta := range []float64{0, 2} {
		tick := nextStreamValue(t, prices)
		if tick.Symbol != "ETHUSDT" || tick.Price != 103 || tick.Bid != 0 || tick.Ask != 0 || tick.VolDelta != delta {
			t.Fatalf("unexpected ticker %+v", tick)
		}
	}
	close(sent)
	for _, want := range [][2]float64{{101, 105}, {}, {102, 105}} {
		if got := nextStreamValue(t, quotes); got != want {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	stop()
	nextStreamValue(t, done)
	if ticks.Load() != 1 || len(prices) != 0 || books.Load() != 2 {
		t.Fatal("book reconnect affected price stream", ticks.Load(), len(prices), books.Load())
	}
}

func TestMiniTickerVolumeGap(t *testing.T) {
	f := NewBinanceFeed(config.Default())
	now := time.Now()
	previous := now.Add(-2 * time.Minute)
	f.emitTicker(tickerMsg{Symbol: "ETHUSDT", Event: previous.UnixMilli(), LastPrice: "100", Volume: "20"}, previous, func(model.Tick) {})
	streams := map[string]string{"ETHUSDT": "ethusdt@miniTicker"}
	seen := map[string]int64{"ETHUSDT": previous.UnixMilli()}
	var got []float64
	for i, qty := range []int{1000, 1003} {
		packet := fmt.Sprintf(`{"stream":"ethusdt@miniTicker","data":{"e":"24hrMiniTicker","s":"ETHUSDT","E":%d,"c":"102","v":"%d"}}`, now.UnixMilli()+int64(i), qty)
		f.emitMini([]byte(packet), streams, seen, func(tick model.Tick) { got = append(got, tick.VolDelta) })
	}
	if !slices.Equal(got, []float64{0, 3}) {
		t.Fatalf("miniTicker counted the disconnected interval: %v", got)
	}
}

func TestDerivativeOptionsBookPoolChange(t *testing.T) {
	const first, second = "BTC-291226-100000-C", "ETH-291226-3000-P"
	var replaced atomic.Bool
	f := derivativeTestFeed(t, "options", func(c *websocket.Conn, u *url.URL) {
		name := u.Query().Get("streams")
		sym := strings.ToUpper(strings.TrimSuffix(name, "@bookTicker"))
		if u.Path != "/public/stream" || sym != first && sym != second {
			t.Errorf("wrong route %s", u)
			return
		}
		raw := fmt.Sprintf(`{"stream":"%s","data":{"e":"bookTicker","s":"%s","E":%d,"u":1,"b":"30","a":"34"}}`, name, sym, time.Now().UnixMilli())
		if c.WriteMessage(websocket.TextMessage, []byte(raw)) == nil {
			c.ReadMessage()
		}
	})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	updates := make(chan string, 10)
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.RunWS(ctx, func(model.Tick) { t.Error("option book became price tick") }, func(sym string, bid, ask float64) {
			if bid == 0 && ask == 0 {
				sym += "-cleared"
			}
			updates <- sym
		}, func() []string {
			if replaced.Load() {
				return []string{second}
			}
			return []string{first}
		}, nil)
	}()
	if got := nextStreamValue(t, updates); got != first {
		t.Fatal(got)
	}
	replaced.Store(true)
	for _, want := range []string{first + "-cleared", second} {
		if got := nextStreamValue(t, updates); got != want {
			t.Fatal(got, want)
		}
	}
	stop()
	nextStreamValue(t, done)
}

func TestDerivativeShrinkRecoversFailedShard(t *testing.T) {
	// 一个完整组保持连接。单独订阅的尾组握手失败，随后被移出监控池。
	syms := make([]string, derivativeMaxStreams+1)
	for i := range syms {
		syms[i] = fmt.Sprintf("ASSET%03d", i)
	}
	var healthy, removed atomic.Bool
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Query().Get("streams"), "/") {
			http.Error(w, "shard unavailable", http.StatusServiceUnavailable)
			return
		}
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		if healthy.Swap(true) {
			t.Error("unrelated shard reconnected")
		}
		conn.SetReadDeadline(time.Now().Add(8 * time.Second))
		conn.ReadMessage()
	}))
	defer srv.Close()
	cfg := config.Default()
	cfg.Market.Universe = "options"
	cfg.Binance.WSBase = "ws" + strings.TrimPrefix(srv.URL, "http")
	f := newBinanceFeed(cfg, &http.Transport{})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan struct{})
	states := make(chan string, 5)
	go func() {
		defer close(done)
		f.RunWS(ctx, nil, nil, func() []string {
			if removed.Load() {
				return syms[:len(syms)-1]
			}
			return syms
		}, func(state string) { states <- state })
	}()
	if state := nextStreamValue(t, states); state != "reconnecting" {
		t.Fatal(state)
	}
	removed.Store(true)
	if state := nextStreamValue(t, states); state != "connected" {
		t.Fatal(state)
	}
	stop()
	nextStreamValue(t, done)
}
