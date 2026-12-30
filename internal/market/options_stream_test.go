package market

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/model"
	"github.com/gorilla/websocket"
)

func TestOptionTradesDispatchesOnlyCurrentContracts(t *testing.T) {
	const call, put = "BTC-270326-120000-C", "BTC-270326-120000-P"
	const btc = "btcusdt@optionTrade"
	ts := time.Now().UnixMilli()
	removed := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	f := mockQuoteFeed(t, "options", func(c *websocket.Conn, path string) {
		var cmd testStreamCommand
		if path != "/public/stream" || c.ReadJSON(&cmd) != nil || cmd.Method != "SUBSCRIBE" ||
			!slices.Equal(cmd.Params, []string{btc, "ethusdt@optionTrade"}) || string(cmd.ID) != "1" {
			t.Errorf("unexpected subscription: %s %+v", path, cmd)
			return
		}
		_ = c.WriteJSON(map[string]any{"id": cmd.ID, "result": nil})
		send := func(stream, sym, qty string, id int64) {
			trade := map[string]any{"e": "trade", "s": sym, "S": "SELL", "t": id, "T": ts, "E": ts + 5,
				"q": qty, "Q": 999, "p": "1300.000", "X": "MARKET", "m": false}
			_ = c.WriteJSON(map[string]any{"stream": stream, "data": trade})
		}
		send("ethusdt@optionTrade", call, "0.1", 1)
		send(btc, "BTC-270326-130000-C", "0.1", 2)
		send(btc, call, "NaN", 3)
		send(btc, call, "-0.10", 4)
		send(btc, call, "0.10", 0)
		send(btc, call, "0.10", 5)
		select {
		case <-ctx.Done():
			return
		case <-removed:
		}
		// Removed contracts must stop publishing even before the socket plan is refreshed.
		send(btc, call, "20", 6)
		send(btc, put, "0.025", 5)
		_, _, _ = c.ReadMessage()
	})
	f.SetTrackedSymbols([]model.SymbolMeta{{Symbol: call}, {Symbol: put}})
	var got []OptionTrade
	f.RunOptionTradeStream(ctx, func() []string {
		return []string{call, strings.ToLower(call), put, "ETH-270326-2200-P", "ETHUSDT", "Bad/Inj-P"}
	}, func(tr OptionTrade) {
		got = append(got, tr)
		if len(got) == 1 {
			f.SetTrackedSymbols([]model.SymbolMeta{{Symbol: put}})
			close(removed)
		} else {
			cancel()
		}
	}, nil)
	want := []OptionTrade{
		{Symbol: call, ID: 5, TS: time.UnixMilli(ts), Qty: 0.1, Price: 1300},
		{Symbol: put, ID: 5, TS: time.UnixMilli(ts), Qty: 0.025, Price: 1300},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestOptionTradesReconnectDoesNotPublishResets(t *testing.T) {
	const symbol = "BTC-270326-120000-C"
	var attempts atomic.Int32
	f := mockQuoteFeed(t, "options", func(c *websocket.Conn, _ string) {
		var cmd testStreamCommand
		if c.ReadJSON(&cmd) != nil {
			return
		}
		if attempts.Add(1) == 1 {
			_ = c.WriteJSON(map[string]any{"id": cmd.ID, "code": 2, "msg": "test rejection"})
			return
		}
		_ = c.WriteJSON(map[string]any{"id": cmd.ID, "result": nil})
		_ = c.WriteJSON(map[string]any{"e": "trade", "s": symbol, "t": 99, "T": time.Now().UnixMilli(), "q": "3.125", "p": "40.10"})
		_, _, _ = c.ReadMessage()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
	defer cancel()
	var got []OptionTrade
	f.RunOptionTradeStream(ctx, func() []string { return []string{symbol} }, func(tr OptionTrade) {
		got = append(got, tr)
		cancel()
	}, nil)
	if attempts.Load() != 2 || len(got) != 1 || got[0].ID != 99 || got[0].Qty != 3.125 {
		t.Fatalf("unexpected reconnect: %d attempts, %+v", attempts.Load(), got)
	}
}

func TestOptionTradesSubscriptionLimit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var counts atomic.Int32
	f := mockQuoteFeed(t, "options", func(c *websocket.Conn, _ string) {
		var cmd testStreamCommand
		if c.ReadJSON(&cmd) != nil {
			return
		}
		if n := len(cmd.Params); n == 0 || n > 200 {
			t.Errorf("unexpected options subscription size %d", n)
		}
		if counts.Add(int32(len(cmd.Params))) == 201 {
			cancel()
		}
		_, _, _ = c.ReadMessage()
	})
	f.RunOptionTradeStream(ctx, func() []string {
		var symbols []string
		for i := range 201 {
			symbols = append(symbols, fmt.Sprintf("A%d-270326-2200-C", i))
		}
		return symbols
	}, func(tr OptionTrade) { t.Errorf("unexpected trade: %+v", tr) }, nil)
	if counts.Load() != 201 {
		t.Fatalf("expected 201 subscriptions, got %d", counts.Load())
	}
}

func TestOptionTradesDoesNotSubscribeOtherMarkets(t *testing.T) {
	f := mockQuoteFeed(t, "futures", func(*websocket.Conn, string) { t.Error("unexpected connection") })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	f.RunOptionTradeStream(ctx, func() []string {
		t.Error("non-option subscription")
		return nil
	}, func(tr OptionTrade) { t.Errorf("unexpected trade: %+v", tr) }, nil)
}

func TestOptionTradeStateReconnectsWithoutTrades(t *testing.T) {
	const sym = "BTC-270326-120000-C"
	ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
	defer cancel()
	var unavailable atomic.Bool
	var attempts atomic.Int32
	f := mockQuoteFeed(t, "options", func(c *websocket.Conn, _ string) {
		var cmd testStreamCommand
		if c.ReadJSON(&cmd) != nil {
			return
		}
		if !unavailable.Load() {
			t.Error("subscription sent before the gap was reported")
		}
		attempt := attempts.Add(1)
		if attempt == 1 {
			_ = c.WriteJSON(map[string]any{"id": cmd.ID, "code": 2, "msg": "test rejection"})
			return
		}
		_ = c.WriteJSON(map[string]any{"id": cmd.ID, "result": nil})
		if attempt == 2 {
			// The first successful socket closes without a single trade.
			return
		}
		_, _, _ = c.ReadMessage()
	})
	var states []bool
	var readyCount int
	f.RunOptionTradeStream(ctx, func() []string { return []string{sym} },
		func(OptionTrade) { t.Error("unexpected trade") }, func(symbol string, ready bool) {
			if symbol != sym {
				t.Errorf("unexpected symbol %s", symbol)
			}
			unavailable.Store(!ready)
			states = append(states, ready)
			if ready {
				readyCount++
				if readyCount == 2 {
					cancel()
				}
			}
		})
	if attempts.Load() != 3 || !slices.Equal(states, []bool{false, true, false, true, false}) {
		t.Fatalf("connections=%d states=%v", attempts.Load(), states)
	}
}

func TestOptionTradeStateChangesOnlyAffectedContracts(t *testing.T) {
	const call, put, eth = "BTC-270326-120000-C", "BTC-270326-120000-P", "ETH-270326-2200-C"
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	var switched atomic.Bool
	var attempts atomic.Int32
	f := mockQuoteFeed(t, "options", func(c *websocket.Conn, _ string) {
		attempts.Add(1)
		for i, name := range []string{"btcusdt@optionTrade", "ethusdt@optionTrade"} {
			var cmd testStreamCommand
			if c.ReadJSON(&cmd) != nil {
				return
			}
			if cmd.Method != "SUBSCRIBE" || !slices.Equal(cmd.Params, []string{name}) {
				t.Errorf("command %d: %+v", i, cmd)
				return
			}
			if i == 1 {
				// An unrelated ACK cannot start the catch-up. The new ETH
				// contract may receive a trade before the real ACK.
				_ = c.WriteJSON(map[string]any{"id": 1234, "result": nil})
				_ = c.WriteJSON(map[string]any{"e": "trade", "s": eth, "t": 1, "T": time.Now().UnixMilli(), "p": "4", "q": "2"})
			}
			_ = c.WriteJSON(map[string]any{"id": cmd.ID, "result": nil})
			_ = c.WriteJSON(map[string]any{"id": cmd.ID, "result": nil})
		}
		_, _, _ = c.ReadMessage()
	})
	// All subscriptions fit on one socket. Check callback order, including
	// the already-subscribed underlying whose contract changed locally.
	states := make(map[string][]bool)
	trades := 0
	f.RunOptionTradeStream(ctx, func() []string {
		if switched.Load() {
			return []string{put, eth}
		}
		return []string{call}
	}, func(tr OptionTrade) {
		trades++
		if tr.Symbol != eth || !slices.Equal(states[eth], []bool{false}) || !slices.Equal(states[put], []bool{false, true}) {
			t.Errorf("early trade %+v with states %v", tr, states)
		}
	}, func(symbol string, ready bool) {
		states[symbol] = append(states[symbol], ready)
		if symbol == call && ready {
			switched.Store(true)
		}
		if symbol == eth && ready {
			cancel()
		}
	})
	if attempts.Load() != 1 || trades != 1 {
		t.Fatalf("connections=%d trades=%d states=%v", attempts.Load(), trades, states)
	}
	for _, symbol := range []string{call, put, eth} {
		if !slices.Equal(states[symbol], []bool{false, true, false}) {
			t.Fatalf("%s: %v", symbol, states)
		}
	}
}

func TestOptionTradeAckWhileTemporarilyOutOfPool(t *testing.T) {
	const call, put = "BTC-270326-120000-C", "BTC-270326-120000-P"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	f := mockQuoteFeed(t, "options", func(c *websocket.Conn, _ string) {
		var cmd testStreamCommand
		if c.ReadJSON(&cmd) != nil {
			return
		}
		_ = c.WriteJSON(map[string]any{"id": cmd.ID, "result": nil})
		for i, sym := range []string{call, put, call} {
			_ = c.WriteJSON(map[string]any{"e": "trade", "s": sym, "t": i + 1, "T": time.Now().UnixMilli(), "p": "4", "q": "2"})
		}
		_, _, _ = c.ReadMessage()
	})
	both := []model.SymbolMeta{{Symbol: call}, {Symbol: put}}
	f.SetTrackedSymbols(both)
	var states []bool
	var received []int64
	f.RunOptionTradeStream(ctx, func() []string { return []string{call, put} }, func(tr OptionTrade) {
		received = append(received, tr.ID)
		if tr.Symbol == put {
			// Re-enter without changing the underlying socket plan.
			f.SetTrackedSymbols(both)
		}
		if tr.ID == 3 {
			cancel()
		}
	}, func(symbol string, ready bool) {
		if symbol == call {
			if len(states) == 0 {
				// Leave the pool while the first SUBSCRIBE is pending.
				f.SetTrackedSymbols(both[1:])
			}
			states = append(states, ready)
		}
	})
	if !slices.Equal(states, []bool{false, true, false}) || !slices.Equal(received, []int64{2, 3}) {
		t.Fatalf("lost ACK or published an out-of-pool trade: states=%v trades=%v", states, received)
	}
}
