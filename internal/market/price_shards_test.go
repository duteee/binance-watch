package market

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

type priceTransport func(*http.Request) (*http.Response, error)

func (fn priceTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func priceTestFeed(transport priceTransport) *BinanceFeed {
	cfg := config.Default()
	cfg.Market.Universe = "futures"
	f := newBinanceFeed(cfg, &http.Transport{})
	f.http.Transport = transport
	return f
}

func priceTestSocket(sym string) *derivativeSocket {
	g := derivativeGroups("", "futures", []string{sym})[1]
	return &derivativeSocket{price: newPriceShard(g)}
}

func TestPriceFallbackCannotRefreshStaleOrForeignQuotes(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	f := priceTestFeed(func(*http.Request) (*http.Response, error) {
		rows := fmt.Sprintf(`[{"symbol":"FRESH","price":"9","time":%[1]d,"st":1},
			{"symbol":"FOREIGN","price":"10","time":%[1]d,"st":2},
			{"symbol":"OLD","price":"11","time":%[2]d},
			{"symbol":"MISSING","price":"12"},
			{"symbol":"INF","price":"Infinity","time":%[1]d}]`, now.Add(-3*time.Second).UnixMilli(), now.Add(-time.Minute).UnixMilli())
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(rows))}, nil
	})
	var got []model.Tick
	f.PollPricesOnce(t.Context(), nil, func(tick model.Tick) { got = append(got, tick) })
	if len(got) != 1 || got[0].Symbol != "FRESH" || !got[0].TS.Equal(now.Add(-3*time.Second)) {
		t.Fatal(got)
	}
}

func TestPriceFallbackBacksOffAndDoesNotReplayLastTrade(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		socket := priceTestSocket("A")
		active := map[string]*derivativeSocket{socket.price.group.url: socket}
		calls := 0
		var traded int64
		f := priceTestFeed(func(*http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"20"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
			}
			if traded == 0 {
				traded = time.Now().UnixMilli()
			}
			rows := fmt.Sprintf(`[{"symbol":"A","price":"10","time":%d}]`, traded)
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(rows))}, nil
		})
		var fallback priceFallback
		var workers sync.WaitGroup
		got := 0
		for i, expected := range []int{1, 1, 1, 1, 2, 3} {
			time.Sleep(5 * time.Second)
			fallback.poll(t.Context(), time.Now().Add(time.Millisecond), active, f, &workers)
			fallback.deliver(active, <-fallback.pending, func(model.Tick) { got++ })
			if calls != expected {
				t.Fatalf("poll %d: %d requests, want %d", i, calls, expected)
			}
		}
		workers.Wait()
		if got != 1 {
			t.Fatal("replayed price from the same transaction", got)
		}
	})
}

func TestPriceShardFallbackFiltersHealthyRecoveredAndReplaced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		active := map[string]*derivativeSocket{"book": {book: true}}
		shards := make(map[string]*priceShard)
		for _, sym := range []string{"HEALTHY", "SILENT", "RECOVER", "RETIRED"} {
			s := priceTestSocket(sym)
			active[s.price.group.url] = s
			shards[sym] = s.price
		}
		arrived, release := make(chan struct{}, 1), make(chan struct{})
		calls := 0
		f := priceTestFeed(func(r *http.Request) (*http.Response, error) {
			calls++
			if _, ok := r.Context().Deadline(); !ok || r.URL.RequestURI() != "/fapi/v2/ticker/price" {
				t.Errorf("unexpected fallback request %v", r.URL)
			}
			arrived <- struct{}{}
			<-release
			rows := fmt.Sprintf(`[{"symbol":"HEALTHY","price":"99","time":%[1]d},{"symbol":"SILENT","price":"100","time":%[1]d},
				{"symbol":"SILENT","price":"101","time":%[1]d},{"symbol":"RECOVER","price":"102","time":%[1]d},
				{"symbol":"RETIRED","price":"103","time":%[1]d},{"symbol":"OUTSIDE","price":"104","time":%[1]d}]`, time.Now().UnixMilli())
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(rows))}, nil
		})
		var workers sync.WaitGroup
		var fallback priceFallback
		poll := func() { fallback.poll(t.Context(), time.Now(), active, f, &workers) }
		time.Sleep(5 * time.Second)
		poll()
		if fallback.pending != nil {
			t.Fatal("polled a fresh pool")
		}
		var got []model.Tick
		emit := func(tick model.Tick) { got = append(got, tick) }
		push := func(sym string) {
			p := shards[sym]
			receive, stop := p.watch(func() {}, emit)
			defer stop()
			raw := fmt.Sprintf(`{"stream":"%s","data":{"e":"24hrMiniTicker","s":"%s","E":%d,"c":"200","v":"7"}}`, p.group.symbols[sym], sym, time.Now().UnixMilli())
			f.emitMini([]byte(raw), p.group.symbols, map[string]int64{}, receive)
		}
		push("HEALTHY")
		time.Sleep(5 * time.Second)
		poll()
		<-arrived
		started := time.Now()
		poll()
		time.Sleep(time.Second)
		push("RECOVER")
		replacement := priceTestSocket("RETIRED")
		active[replacement.price.group.url] = replacement
		close(release)
		fallback.deliver(active, <-fallback.pending, emit)
		workers.Wait()
		if calls != 1 || len(got) != 3 || got[0].Symbol != "HEALTHY" || got[1].Symbol != "RECOVER" ||
			got[2].Symbol != "SILENT" || got[2].Price != 100 || !got[2].TS.Equal(started) {
			t.Fatalf("calls=%d ticks=%+v", calls, got)
		}
	})
}

func TestPriceShardShutdownJoinsInFlightPollWithoutConsumer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		socket := priceTestSocket("A")
		active := map[string]*derivativeSocket{socket.price.group.url: socket}
		arrived := make(chan struct{})
		f := priceTestFeed(func(r *http.Request) (*http.Response, error) {
			close(arrived)
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		var fallback priceFallback
		var workers sync.WaitGroup
		time.Sleep(30 * time.Second)
		fallback.poll(ctx, time.Now(), active, f, &workers)
		<-arrived
		stopped := time.Now()
		cancel()
		// runDerivativeWS no longer drains results during shutdown.
		workers.Wait()
		if time.Since(stopped) != 0 {
			t.Fatal("shutdown waited for the HTTP deadline")
		}
	})
}

func TestPriceShardSilenceRotatesOnlyFailedSocketAndContinuesPolling(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := priceTestSocket("A").price, priceTestSocket("B").price
		active := map[string]*derivativeSocket{a.group.url: {price: a}, b.group.url: {price: b}}
		aCtx, endA := context.WithCancel(t.Context())
		bCtx, endB := context.WithCancel(t.Context())
		defer endA()
		defer endB()
		push, stopA := a.watch(endA, func(model.Tick) {})
		defer stopA()
		_, stopB := b.watch(endB, func(model.Tick) {})
		defer stopB()
		var calls int
		f := priceTestFeed(func(*http.Request) (*http.Response, error) {
			calls++
			body := strings.NewReader(fmt.Sprintf(`[{"symbol":"A","price":"1","time":%[1]d},{"symbol":"B","price":"2","time":%[1]d}]`, time.Now().UnixMilli()))
			return &http.Response{StatusCode: 200, Body: io.NopCloser(body)}, nil
		})
		var fallback priceFallback
		var workers sync.WaitGroup
		poll := func(want ...string) {
			t.Helper()
			fallback.poll(t.Context(), time.Now(), active, f, &workers)
			if fallback.pending == nil {
				t.Fatal("REST refreshed a websocket heartbeat")
			}
			var got []string
			fallback.deliver(active, <-fallback.pending, func(tick model.Tick) { got = append(got, tick.Symbol) })
			if !slices.Equal(got, want) {
				t.Fatalf("got %v want %v", got, want)
			}
		}
		time.Sleep(30 * time.Second)
		poll("A", "B")
		time.Sleep(40 * time.Second)
		push(model.Tick{Symbol: "A", Price: 1, TS: time.Now()})
		time.Sleep(21 * time.Second)
		synctest.Wait()
		if aCtx.Err() != nil || bCtx.Err() == nil {
			t.Fatal("incorrect socket rotation")
		}
		poll("A", "B")
		// A reconnect with only Pong must not postpone REST polling.
		retry, rotate := context.WithCancel(t.Context())
		defer rotate()
		_, stopRetry := b.watch(rotate, func(model.Tick) {})
		defer stopRetry()
		time.Sleep(5 * time.Second)
		poll("A", "B")
		time.Sleep(86 * time.Second)
		synctest.Wait()
		if aCtx.Err() == nil || retry.Err() == nil {
			t.Fatal("a silent connection survived its deadline")
		}
		poll("A", "B")
		workers.Wait()
		if calls != 4 {
			t.Fatalf("expected one REST poll per round, got %d", calls)
		}
	})
}
