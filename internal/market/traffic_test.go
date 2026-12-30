package market

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"binance-trader/internal/config"
)

func TestTrafficWindowsAndMidnight(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 2, 0, time.FixedZone("local", 8*3600))
	m := NewTrafficMeter()
	m.since = now.Add(-2 * time.Hour)
	book := &m.sources[trafficBook]
	for _, age := range []int{0, 1, 2, 3, 5, 6, 59, 60, 3599, 3600} {
		// The buckets also work without UI polling; use a separate source
		// for the sample exactly an hour ago (same ring slot as the present).
		s := book
		if age == 3600 {
			s = &m.sources[trafficMark]
		}
		s.record(now.Add(-time.Duration(age)*time.Second), 100, 10)
	}
	m.sources[trafficREST].record(now, 50, 5)
	got := m.snapshotAt(now)
	if got.RxBps != 80 || got.TxBps != 8 || got.RxMinute != 750 || got.TxMinute != 75 ||
		got.RxHour != 950 || got.TxHour != 95 || got.RxToday != 350 || got.TxToday != 35 || len(got.Sources) != 2 {
		t.Fatalf("window mismatch: %+v", got)
	}
	book.record(now.Add(time.Hour), 15, 8)
	if got := m.snapshotAt(now.Add(time.Hour)); got.RxMinute != 15 || got.RxHour != 15 || got.RxToday != 365 {
		t.Fatalf("idle buckets leaked: %+v", got)
	}
	if got := m.snapshotAt(now.Add(24 * time.Hour)); got.TrafficStats != (TrafficStats{}) || len(got.Sources) != 0 {
		t.Fatalf("idle midnight did not clear counters: %+v", got)
	}
}

func TestTrafficKeepsHTTPReuseAndIgnoresBookWeight(t *testing.T) {
	var newConnections atomic.Int32
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fapi/v1/ticker/bookTicker" || r.URL.Path == "/fapi/v2/ticker/price" {
			w.Header().Set("X-MBX-USED-WEIGHT-1M", "99999")
		} else {
			w.Header().Set("X-MBX-USED-WEIGHT-1M", "42")
		}
		fmt.Fprintln(w, "{}")
	}))
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConnections.Add(1)
		}
	}
	s.Start()
	defer s.Close()
	c := config.Default()
	c.Binance.APIBase = s.URL
	m := NewTrafficMeter()
	f := NewMeteredBinanceFeed(c, m)
	defer f.http.CloseIdleConnections()
	for _, path := range []string{"/fapi/v1/klines?symbol=A", "/eapi/v1/trades?symbol=B", "/fapi/v2/ticker/price", "/fapi/v1/ticker/bookTicker"} {
		if err := f.getJSON(t.Context(), path, 1, false, &struct{}{}); err != nil {
			t.Fatal(err)
		}
	}
	if f.wt.Used() != 42 {
		t.Errorf("unexpected weight %d", f.wt.Used())
	}
	got := m.Snapshot()
	if newConnections.Load() != 1 || got.Connections != 1 || got.RxMinute <= 12 || got.TxMinute == 0 || len(got.Sources) != 1 ||
		got.Sources[0].Source != "rest" || got.Sources[0].TrafficStats != got.TrafficStats ||
		got.RESTRequests != (RESTRequests{Book: 1, History: 2, Other: 1}) {
		t.Fatalf("REST reuse/counters: %+v", got)
	}
	f.http.CloseIdleConnections()
	if m.Snapshot().Connections != 0 {
		t.Fatal("idle HTTP connection still counted")
	}
}

func TestTrafficMeasuresCompressedFramesAndReconnects(t *testing.T) {
	msg := bytes.Repeat([]byte("subscriber payload"), 20000)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up := websocket.Upgrader{EnableCompression: true}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		if err := c.WriteMessage(websocket.TextMessage, msg); err != nil {
			t.Error(err)
		}
	}))
	defer s.Close()
	m := NewTrafficMeter()
	var previous int64
	for i := 0; i < 2; i++ {
		feed := NewMeteredBinanceFeed(config.Default(), m)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		conn, err := feed.dialWS(ctx, "ws"+strings.TrimPrefix(s.URL, "http")+"/public/stream?streams=private_test_symbol@bookTicker")
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		_, data, err := conn.ReadMessage()
		if err != nil || !bytes.Equal(msg, data) {
			cancel()
			t.Fatalf("frame decode: %v", err)
		}
		now := m.Snapshot()
		if n := now.RxMinute - previous; n <= 0 || n > int64(len(msg)/10) || now.TxMinute == 0 ||
			now.Connections != 1 || len(now.Sources) != 1 || now.Sources[0].Source != "bookTicker" {
			t.Fatalf("did not meter compressed TCP bytes exactly once: %+v", now)
		}
		public, _ := json.Marshal(now)
		if bytes.Contains(public, []byte("private_test_symbol")) {
			t.Fatal("raw URL in statistics")
		}
		previous = now.RxMinute
		_ = conn.Close()
		_ = conn.Close()
		cancel()
		if m.Snapshot().Connections != 0 {
			t.Fatal("close did not balance dial")
		}
	}
}

func TestTrafficProxyStillRejectsFailedHandshake(t *testing.T) {
	var tunnels atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			tunnels.Add(1)
		}
		http.Error(w, "test refusal", http.StatusForbidden)
	}))
	defer proxy.Close()
	cfg := config.Default()
	cfg.Market.ProxyURL = proxy.URL
	cfg.Binance.APIBase = "https://public.invalid"
	m := NewTrafficMeter()
	f := NewMeteredBinanceFeed(cfg, m)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	if err := f.getJSON(ctx, "/example", 1, false, &struct{}{}); err == nil {
		t.Fatal("proxy refusal bypassed for HTTP")
	}
	if conn, err := f.dialWS(ctx, "wss://stream.invalid/stream?streams=abc@miniTicker"); err == nil {
		conn.Close()
		t.Fatal("proxy refusal bypassed for WS")
	}
	got := m.Snapshot()
	if tunnels.Load() != 2 || got.Connections != 0 || len(got.Sources) != 2 ||
		got.Sources[0].Source != "miniTicker" || got.Sources[0].RxMinute == 0 ||
		got.Sources[1].Source != "rest" || got.Sources[1].TxMinute == 0 {
		t.Fatalf("refused tunnels left an active connection or unmetered bytes: %+v", got)
	}
}

func TestTrafficConcurrentAggregationAndStrategyRouting(t *testing.T) {
	for _, tc := range []struct {
		plan quotePlan
		want trafficSource
	}{
		{quotePlan{"eth@trade": {}}, trafficTrade},
		{quotePlan{"btc@aggTrade": {}}, trafficTrade},
		{quotePlan{"btc@markPrice@1s": {}}, trafficMark},
		{quotePlan{"btc@optionTrade": {}}, trafficOptionTrade},
		{quotePlan{"btc@optionMarkPrice": {}}, trafficMark},
		{quotePlan{"btc@aggTrade": {}, "btc@markPrice@1s": {}}, trafficStrategy},
	} {
		if got := quoteTrafficSource(tc.plan); got != tc.want {
			t.Errorf("%v: source %d", tc.plan, got)
		}
	}
	m := NewTrafficMeter()
	fail := errors.New("dial failure")
	dial := m.dial(trafficMark, func(context.Context, string, string) (net.Conn, error) { return nil, fail })
	if _, err := dial(t.Context(), "tcp", ""); err != fail || m.Snapshot().Connections != 0 {
		t.Fatal("failed dial counted")
	}
	src, peer := net.Pipe()
	defer peer.Close()
	dial = m.dial(trafficTrade, func(context.Context, string, string) (net.Conn, error) { return src, nil })
	c, err := dial(t.Context(), "tcp", "")
	if err != nil {
		t.Fatal(err)
	}
	reclassifyQuoteTraffic(c, quotePlan{"btc@aggTrade": {}, "btc@markPrice@1s": {}})
	if got := m.Snapshot(); got.Connections != 1 || len(got.Sources) != 1 || got.Sources[0].Source != "strategy" {
		t.Fatal(got)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	reclassifyQuoteTraffic(c, quotePlan{"btc@aggTrade": {}})
	now := time.Now()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 2000 {
				m.sources[trafficTrade].record(now, 3, 4)
			}
		})
	}
	for range 5 {
		_ = m.snapshotAt(now)
	}
	wg.Wait()
	got := m.snapshotAt(now)
	if got.Connections != 0 || got.RxMinute != 48000 || got.TxMinute != 64000 || got.RxToday != 48000 || got.TxToday != 64000 {
		t.Fatal(got)
	}
}

func BenchmarkTrafficReceive(b *testing.B) {
	m := NewTrafficMeter()
	b.ReportAllocs()
	for b.Loop() {
		m.sources[trafficBook].record(time.Now(), 4096, 0)
	}
}
