package market

import (
	"context"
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

func TestAdapterTickerModes(t *testing.T) {
	// U 本位价格和累计量走 @miniTicker，盘口另走 /public 的 @bookTicker；
	// 期权保留 bookmid（盘口中间价派生）；现货/币本位不变。
	if got := adapterFor("futures").tickerMode; got != "combined" {
		t.Fatalf("futures tickerMode = %q, want combined", got)
	}
	if got := adapterFor("futures").tickerSuffix; got != "@miniTicker" {
		t.Fatalf("futures tickerSuffix = %q, want @miniTicker （流量最优且带累计成交量）", got)
	}
	if got := adapterFor("spot").tickerSuffix; got != "@ticker" {
		t.Fatalf("spot tickerSuffix = %q, want @ticker", got)
	}
	if got := adapterFor("options").tickerMode; got != "bookmid" {
		t.Fatalf("options tickerMode = %q, want bookmid", got)
	}
	if got := adapterFor("spot").tickerMode; got != "combined" {
		t.Fatalf("spot tickerMode = %q, want combined", got)
	}
	if got := adapterFor("coinm").tickerMode; got != "arr" {
		t.Fatalf("coinm tickerMode = %q, want arr", got)
	}
}

func TestEmitMiniTickerPayload(t *testing.T) {
	// 期货 @miniTicker 真实 payload 子集（无买卖一）：同一 tickerMsg 解包应给出价格与累计量差分。
	f := NewBinanceFeed(config.Default())
	var ticks []model.Tick
	onTick := func(tk model.Tick) { ticks = append(ticks, tk) }
	f.emitTickerMsgAt([]byte(`{"stream":"btcusdt@miniTicker","data":{"e":"24hrMiniTicker","E":1,"s":"BTCUSDT","c":"100","o":"99","h":"101","l":"98","v":"500","q":"50000"}}`), time.UnixMilli(1), onTick)
	f.emitTickerMsgAt([]byte(`{"stream":"btcusdt@miniTicker","data":{"e":"24hrMiniTicker","E":2,"s":"BTCUSDT","c":"102","o":"99","h":"103","l":"98","v":"650","q":"66300"}}`), time.UnixMilli(2), onTick)
	if len(ticks) != 2 || ticks[1].Price != 102 || ticks[1].VolDelta != 150 {
		t.Fatalf("mini ticks wrong: %+v", ticks)
	}
	if ticks[1].Bid != 0 || ticks[1].Ask != 0 {
		t.Fatalf("mini ticker must have no bid/ask: %+v", ticks[1])
	}
}

func TestEmitTickerFuturesPayload(t *testing.T) {
	f := NewBinanceFeed(config.Default())
	var ticks []model.Tick
	onTick := func(tk model.Tick) { ticks = append(ticks, tk) }
	f.emitTickerMsgAt([]byte(`{"stream":"btcusdt@ticker","data":{"e":"24hrTicker","E":1,"s":"BTCUSDT","c":"100.5","b":"100.4","B":"2","a":"100.6","A":"3","v":"1000"}}`), time.UnixMilli(1), onTick)
	f.emitTickerMsgAt([]byte(`{"stream":"btcusdt@ticker","data":{"e":"24hrTicker","E":2,"s":"BTCUSDT","c":"101","b":"100.9","B":"2","a":"101.1","A":"3","v":"1030"}}`), time.UnixMilli(2), onTick)
	if len(ticks) != 2 {
		t.Fatalf("ticks = %d, want 2", len(ticks))
	}
	if ticks[0].Price != 100.5 || ticks[0].Bid != 100.4 || ticks[0].Ask != 100.6 {
		t.Fatalf("first tick fields wrong: %+v", ticks[0])
	}
	if ticks[1].VolDelta != 30 {
		t.Fatalf("cumVol delta = %v, want 30", ticks[1].VolDelta)
	}
}

func TestVolumeBaselineFollowsTrackedPool(t *testing.T) {
	f := NewBinanceFeed(config.Default())
	a, b := model.SymbolMeta{Symbol: "AAA"}, model.SymbolMeta{Symbol: "BBB"}
	f.SetTrackedSymbols([]model.SymbolMeta{a, b})
	var got []float64
	emit := func(sym, volume string) {
		f.emitTicker(tickerMsg{Symbol: sym, LastPrice: "1", Volume: volume}, time.Now(), func(tick model.Tick) { got = append(got, tick.VolDelta) })
	}
	emit("AAA", "100")
	emit("BBB", "100")
	b.ExitOnly = true
	f.SetTrackedSymbols([]model.SymbolMeta{b})
	emit("AAA", "200") // Late message from the previous subscription.
	f.SetTrackedSymbols([]model.SymbolMeta{a, b})
	emit("AAA", "500")
	emit("AAA", "505")
	emit("BBB", "120")
	if len(got) != 5 || got[2] != 0 || got[3] != 5 || got[4] != 20 {
		t.Fatal(got)
	}
}

func TestTickerReplayAndVolumeGap(t *testing.T) {
	f := NewBinanceFeed(config.Default())
	a, b := model.SymbolMeta{Symbol: "AAA"}, model.SymbolMeta{Symbol: "BBB"}
	f.SetTrackedSymbols([]model.SymbolMeta{a, b})
	now := time.Now()
	var got []model.Tick
	emit := func(symbol string, at time.Time, price, volume string) {
		f.emitTicker(tickerMsg{Symbol: symbol, Event: at.UnixMilli(), LastPrice: price, Volume: volume}, at.Add(time.Second),
			func(tick model.Tick) { got = append(got, tick) })
	}
	emit("AAA", now, "100", "20")
	emit("AAA", now.Add(time.Second), "101", "25")
	f.SetTrackedSymbols([]model.SymbolMeta{a, b})
	emit("AAA", now, "100", "20") // 迟到帧不能回退差分基准
	emit("AAA", now.Add(time.Second), "101", "25")
	emit("AAA", now.Add(2*time.Second), "102", "27")
	emit("BBB", now.Add(119*time.Second), "50", "200")
	emit("AAA", now.Add(2*time.Minute), "103", "1000") // 断线期间的成交不属于最后一分钟
	emit("BBB", now.Add(2*time.Minute), "51", "203")
	emit("AAA", now.Add(121*time.Second), "104", "1001")
	f.SetTrackedSymbols([]model.SymbolMeta{b})
	f.SetTrackedSymbols([]model.SymbolMeta{a, b})
	emit("AAA", now.Add(121*time.Second), "104", "1001")
	var deltas []float64
	for _, tick := range got {
		deltas = append(deltas, tick.VolDelta)
	}
	if !slices.Equal(deltas, []float64{0, 5, 2, 0, 0, 3, 1, 0}) || got[2].Price != 102 || got[2].TS != now.Add(3*time.Second) {
		t.Fatalf("ticker replay, baseline or receipt time changed: %+v", got)
	}
}

func TestSpotTickerRejectsStaleOrFutureFramesBeforeBaseline(t *testing.T) {
	f := NewBinanceFeed(config.Default())
	start := time.Now()
	var got []model.Tick
	send := func(received, event time.Time, volume string) {
		msg := fmt.Sprintf(`{"stream":"ethusdt@ticker","data":{"e":"24hrTicker","E":%d,"s":"ETHUSDT","c":"100","v":"%s"}}`, event.UnixMilli(), volume)
		f.emitTickerMsgAt([]byte(msg), received, func(tick model.Tick) { got = append(got, tick) })
	}
	send(start, start.Add(-time.Minute), "10")
	send(start, start.Add(time.Minute), "1000")
	send(start, start, "100")
	send(start, start, "100")
	end := start.Add(2 * time.Minute)
	send(end, end, "500")
	send(end.Add(time.Second), end.Add(time.Second), "502")
	if len(got) != 3 || got[0].VolDelta != 0 || got[1].VolDelta != 0 || got[2].VolDelta != 2 {
		t.Fatalf("stale or replayed spot ticker reached the scanner: %+v", got)
	}
}

func TestTickerMissingVolumePreservesPriceAndBreaksBaseline(t *testing.T) {
	f := NewBinanceFeed(config.Default())
	var got []model.Tick
	now := time.Now()
	for i, qty := range []string{"10", "", "30", "32"} {
		at := now.Add(time.Duration(i) * time.Second)
		f.emitTicker(tickerMsg{Symbol: "AAA", Event: at.UnixMilli(), LastPrice: "100", Volume: qty}, at, func(tick model.Tick) { got = append(got, tick) })
	}
	if len(got) != 4 || got[1].Price != 100 || got[1].VolDelta != 0 || got[2].VolDelta != 0 || got[3].VolDelta != 2 {
		t.Fatal(got)
	}
}

func TestCoinMStandbyDialFailureKeepsActiveStatus(t *testing.T) {
	var attempts atomic.Int32
	retried := make(chan struct{})
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n := attempts.Add(1); n > 1 {
			if n == 3 {
				close(retried)
			}
			http.Error(w, "standby unavailable", http.StatusServiceUnavailable)
			return
		}
		c, err := up.Upgrade(w, r, nil)
		if err == nil {
			defer c.Close()
			c.ReadMessage()
		}
	}))
	defer srv.Close()
	cfg := config.Default()
	cfg.Market.Universe, cfg.Binance.WSBase = "coinm", "ws"+strings.TrimPrefix(srv.URL, "http")
	f := newBinanceFeed(cfg, &http.Transport{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	states := make(chan string, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.runArrTicker(ctx, func(model.Tick) {}, func(state string) { states <- state })
	}()
	if got := nextStreamValue(t, states); got != "connected" {
		t.Fatal(got)
	}
	nextStreamValue(t, retried)
	cancel()
	nextStreamValue(t, done)
	if len(states) != 0 {
		t.Fatalf("standby failure changed active status to %q", <-states)
	}
}

func TestCoinMStandbyCannotPublishBeforePromotion(t *testing.T) {
	sockets := make(chan *websocket.Conn, 4)
	pong := make(chan string, 1)
	f := derivativeTestFeed(t, "coinm", func(c *websocket.Conn, _ *url.URL) {
		c.SetPongHandler(func(msg string) error { pong <- msg; return nil })
		sockets <- c
		c.ReadMessage()
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ticks := make(chan model.Tick, 8)
	states := make(chan string, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.runArrTicker(ctx, func(tick model.Tick) { ticks <- tick }, func(state string) { states <- state })
	}()
	primary, standby := nextStreamValue(t, sockets), nextStreamValue(t, sockets)
	now := time.Now().UnixMilli()
	send := func(c *websocket.Conn, seq, volume int64) {
		t.Helper()
		frame := fmt.Sprintf(`[{"e":"24hrTicker","E":%d,"s":"BTCUSD_PERP","c":"100","v":"%d"}]`, now+seq, volume)
		if err := c.WriteMessage(websocket.TextMessage, []byte(frame)); err != nil {
			t.Fatal(err)
		}
	}
	send(primary, 1, 10)
	if got := nextStreamValue(t, ticks); got.VolDelta != 0 {
		t.Fatal(got)
	}
	send(standby, 1, 10)
	send(standby, 2, 11)
	// 等待读循环越过前两帧，不能靠 sleep 推断主备处理顺序。
	if err := standby.WriteControl(websocket.PingMessage, []byte("ready"), time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	nextStreamValue(t, pong)
	send(primary, 3, 13)
	if got := nextStreamValue(t, ticks); got.VolDelta != 3 {
		t.Fatalf("standby altered active volume: %+v", got)
	}
	primary.Close()
	nextStreamValue(t, sockets) // 晋升后才会补建新的备用连接
	send(standby, 2, 11)
	send(standby, 3, 13)
	send(standby, 4, 15)
	if got := nextStreamValue(t, ticks); got.VolDelta != 2 {
		t.Fatalf("promoted socket replayed an old tick: %+v", got)
	}
	cancel()
	nextStreamValue(t, done)
	if len(states) != 1 || <-states != "connected" {
		t.Fatal("hot standby promotion interrupted healthy ticker status")
	}
}

func TestDiscoveryPreservesMinimumNotional(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/exchangeInfo":
			fmt.Fprint(w, `{"symbols":[
				{"symbol":"AAA","filters":[{"filterType":"NOTIONAL","minNotional":"5"}]},
				{"symbol":"BBB","filters":[{"filterType":"MIN_NOTIONAL","minNotional":"6"}]},
				{"symbol":"CCC","filters":[{"filterType":"MIN_NOTIONAL","notional":"7"}]}
			]}`)
		case "/api/v3/ticker/24hr":
			fmt.Fprint(w, `[]`)
		default:
			t.Error(r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := config.Default()
	c.Binance.APIBase = srv.URL
	metas, err := NewBinanceFeed(c).DiscoverAll(context.Background())
	if err != nil || len(metas) != 3 {
		t.Fatal(metas, err)
	}
	for i, m := range metas {
		if m.MinNotional != float64(5+i) {
			t.Errorf("wrong minimum for %s: %g", m.Symbol, m.MinNotional)
		}
	}
}
