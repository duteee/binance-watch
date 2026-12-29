package market

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/config"
	"github.com/gorilla/websocket"
)

func TestStrategyStreamProducts(t *testing.T) {
	for _, tc := range []struct {
		market, symbol, kind, stream, path, payload string
		want                                        int
	}{
		{"spot", "ABCUSDT", "trade", "abcusdt@trade", "/stream", `{"e":"trade","E":88,"s":"ABCUSDT","t":12,"T":99,"p":"2","P":"3","q":"4","Q":9}`, 1},
		{"margin", "ABCUSDT", "trade", "abcusdt@trade", "/stream", `{"e":"trade","s":"ABCUSDT","t":12,"T":99,"p":"2","q":"4"}`, 1},
		{"futures", "ABCUSDT", "trade", "abcusdt@aggTrade", "/market/stream", `{"e":"aggTrade","s":"ABCUSDT","a":12,"T":99,"p":"2","q":"4","st":1}`, 1},
		{"coinm", "ABCUSD_PERP", "trade", "abcusd_perp@aggTrade", "/stream", `{"e":"aggTrade","s":"ABCUSD_PERP","a":12,"T":99,"p":"2","q":"4","st":2}`, 1},
		{"futures", "ABCUSDT", "mark", "abcusdt@markPrice@1s", "/market/stream", `{"e":"markPriceUpdate","s":"ABCUSDT","E":99,"p":"2","P":"7","r":"0.001","T":100,"st":1}`, 1},
		{"coinm", "ABCUSD_PERP", "mark", "abcusd_perp@markPrice@1s", "/stream", `{"e":"markPriceUpdate","s":"ABCUSD_PERP","E":99,"p":"2","r":"0.001","T":100,"st":2}`, 1},
		{"options", "BTC-251123-126000-C", "trade", "btcusdt@optionTrade", "/public/stream", `{"e":"trade","s":"BTC-251123-126000-C","S":"BUY","t":12,"T":99,"p":"2","q":"4"}`, 1},
		{"options", "BTC-251123-126000-C", "mark", "btcusdt@optionMarkPrice", "/market/stream", `[{"e":"markPrice","s":"BTC-251123-126000-C","E":99,"mp":"2","P":"0"},{"e":"markPrice","s":"BTC-251123-126000-P","E":99,"mp":"8"}]`, 1},
		{"futures", "ABCUSDT", "trade", "abcusdt@aggTrade", "/market/stream", `{"e":"aggTrade","s":"ABCUSDT","a":12,"T":99,"p":"2","q":"4","st":2}`, 0},
		{"spot", "ABCUSDT", "trade", "abcusdt@trade", "/stream", `{"e":"trade","s":"ABCUSDT","t":12,"T":99,"p":"NaN","q":"4"}`, 0},
		{"spot", "ABCUSDT", "trade", "abcusdt@trade", "/stream", `{"e":"trade","s":"OTHER","t":12,"T":99,"p":"2","q":"4"}`, 0},
	} {
		sub := QuoteSubscription{tc.symbol, tc.kind}
		if sub.stream(tc.market) != tc.stream || strategyPath(tc.market, tc.kind) != tc.path {
			t.Fatalf("wrong path: %+v", tc)
		}
		plan := quotePlan{tc.stream: {sub: true}}
		for _, body := range []string{tc.payload, `{"stream":"` + tc.stream + `","data":` + tc.payload + `}`} {
			var got []StrategyQuote
			_, err := plan.consume([]byte(body), tc.market, func(q StrategyQuote) { got = append(got, q) })
			if err != nil || len(got) != tc.want {
				t.Fatalf("case %+v got %+v err=%v", tc, got, err)
			}
			if tc.want == 0 {
				continue
			}
			q := got[0]
			if q.Symbol != tc.symbol || q.TimeMS != 99 || q.Kind != tc.kind || q.Price != 2 {
				t.Fatalf("case %+v got %+v", tc, q)
			}
			if tc.kind == "trade" && (q.Sequence != 12 || q.Volume != 4) {
				t.Fatal(q)
			}
			if tc.kind == "mark" && tc.market != "options" && (q.FundingPct == nil || *q.FundingPct != 0.1) {
				t.Fatal(q)
			}
		}
	}
	for _, sub := range []QuoteSubscription{{"A/B", "trade"}, {"ABC", "mark"}, {"ABC", "funding"}} {
		if sub.stream("spot") != "" {
			t.Fatal(sub)
		}
	}
}

type testStreamCommand struct {
	Method string          `json:"method"`
	Params []string        `json:"params"`
	ID     json.RawMessage `json:"id"`
}

func mockQuoteFeed(t *testing.T, universe string, handler func(*websocket.Conn, string)) *BinanceFeed {
	t.Helper()
	up := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		handler(conn, r.URL.Path)
	}))
	t.Cleanup(server.Close)
	cfg := config.Config{}
	cfg.Market.Universe = universe
	cfg.Binance.WSBase = "ws" + strings.TrimPrefix(server.URL, "http")
	return newBinanceFeed(cfg, &http.Transport{})
}

func TestStrategySocketReconcilesSubscriptions(t *testing.T) {
	commands := make(chan testStreamCommand, 8)
	var attempts atomic.Int32
	feed := mockQuoteFeed(t, "spot", func(c *websocket.Conn, path string) {
		attempts.Add(1)
		if path != "/stream" {
			t.Errorf("path %s", path)
			return
		}
		for {
			var cmd testStreamCommand
			if err := c.ReadJSON(&cmd); err != nil {
				return
			}
			commands <- cmd
			if c.WriteJSON(map[string]any{"id": cmd.ID, "result": nil}) != nil {
				return
			}
			for _, symbol := range []string{"ABC", "XYZ", "OLD"} {
				if c.WriteJSON(map[string]any{"e": "trade", "s": symbol, "p": "1", "q": "1", "t": 1, "T": 10}) != nil {
					return
				}
			}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	defer func() {
		if ctx.Err() == context.DeadlineExceeded {
			t.Error("socket did not shut down")
		}
	}()
	done := make(chan struct{})
	out := make(chan StrategyQuote, 20)
	var changed atomic.Bool
	go func() {
		defer close(done)
		feed.RunStrategyWS(ctx, func() []QuoteSubscription {
			if changed.Load() {
				return []QuoteSubscription{{"ABC", "trade"}, {"XYZ", "trade"}}
			}
			return []QuoteSubscription{{"ABC", "trade"}, {"abc", "trade"}, {"OLD", "trade"}}
		}, func(q StrategyQuote) { out <- q })
	}()
	for i, want := range []testStreamCommand{{"SUBSCRIBE", []string{"abc@trade", "old@trade"}, nil}, {"UNSUBSCRIBE", []string{"old@trade"}, nil}, {"SUBSCRIBE", []string{"xyz@trade"}, nil}} {
		select {
		case cmd := <-commands:
			if cmd.Method != want.Method || !slices.Equal(cmd.Params, want.Params) {
				t.Fatalf("step %d got %+v", i, cmd)
			}
			changed.Store(true)
		case <-ctx.Done():
			t.Fatalf("no command %d", i)
		}
	}
	var resetOld bool
	for {
		select {
		case q := <-out:
			if q.Reset {
				if q.Symbol != "OLD" {
					t.Fatalf("unexpected reset %+v", q)
				}
				resetOld = true
				continue
			}
			if q.Symbol == "OLD" && resetOld {
				t.Fatal("late event from removed member")
			}
			if q.Symbol == "XYZ" {
				if !resetOld || attempts.Load() != 1 {
					t.Fatal("unstable membership")
				}
				cancel()
				select {
				case <-done:
					return
				case <-time.After(2 * time.Second):
					t.Fatal("cancellation left reader active")
				}
			}
		case <-ctx.Done():
			t.Fatal("no new member quote")
		}
	}
}

func TestStrategySocketResetsBeforeReconnect(t *testing.T) {
	var attempts atomic.Int32
	feed := mockQuoteFeed(t, "futures", func(c *websocket.Conn, path string) {
		if path != "/market/stream" {
			t.Errorf("path %s", path)
			return
		}
		var cmd testStreamCommand
		if c.ReadJSON(&cmd) != nil {
			return
		}
		if !slices.Equal(cmd.Params, []string{"abc@aggTrade"}) || string(cmd.ID) != "1" {
			t.Errorf("command %+v", cmd)
			return
		}
		if attempts.Add(1) == 1 {
			_ = c.WriteJSON(map[string]any{"id": cmd.ID, "code": 2, "msg": "test rejection"})
			return
		}
		_ = c.WriteJSON(map[string]any{"id": cmd.ID, "result": nil})
		_ = c.WriteMessage(websocket.TextMessage, []byte(`{"stream":"abc@aggTrade","data":{"e":"aggTrade","s":"ABC","a":155,"T":99,"p":"2","q":"4","st":1}}`))
		_, _, _ = c.ReadMessage()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
	defer cancel()
	var got []StrategyQuote
	feed.RunStrategyWS(ctx, func() []QuoteSubscription { return []QuoteSubscription{{"ABC", "trade"}} }, func(q StrategyQuote) {
		got = append(got, q)
		if !q.Reset {
			cancel()
		}
	})
	if len(got) != 2 || !got[0].Reset || got[1].Reset || got[1].Sequence != 155 || attempts.Load() != 2 {
		t.Fatalf("unexpected reconnect %+v", got)
	}
}
