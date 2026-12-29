package trading

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/execution"
	"binance-trader/internal/model"
)

func TestNativeOCOUsesNetInventory(t *testing.T) {
	for _, u := range []string{"spot", "margin"} {
		t.Run(u, func(t *testing.T) {
			c := tradingConfig(t, Live)
			var price atomic.Int64
			price.Store(100)
			d := fakeDesk(t, &c, t.TempDir(), &price)
			in := ticket(Live, u)
			children := 0
			listID := ""
			d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
				p := signedParams(t, r, Live)
				switch r.URL.Path {
				case "/api/v3/account":
					return reply(200, `{"canTrade":true,"balances":[{"asset":"USDT","free":"5000"},{"asset":"BTC","free":"0.999"}]}`)
				case "/sapi/v1/margin/account":
					return reply(200, `{"tradeEnabled":true,"userAssets":[{"asset":"USDT","free":"5000"},{"asset":"BTC","free":"0.999","locked":"0","borrowed":"0","interest":"0"}]}`)
				case "/api/v3/orderList/oco", "/sapi/v1/margin/order/oco":
					listID = p.Get("listClientOrderId")
					pk, sk := "aboveClientOrderId", "belowClientOrderId"
					if u == "margin" {
						pk, sk = "limitClientOrderId", "stopClientOrderId"
					}
					if r.Method != "POST" || p.Get("quantity") != "0.99" || p.Get(pk) != listID+"P" || p.Get(sk) != listID+"S" {
						t.Fatal("invalid OCO")
					}
					return reply(200, fmt.Sprintf(`{"listClientOrderId":"%s"}`, listID))
				case "/api/v3/order", "/sapi/v1/margin/order":
					if r.Method == "POST" {
						return reply(200, fmt.Sprintf(`{"orderId":100,"clientOrderId":"%s","symbol":"BTCUSDT","side":"BUY","status":"FILLED","executedQty":"1","cummulativeQuoteQty":"100","fills":[{"qty":"1","price":"100","commissionAsset":"BTC","commission":"0.001"}]}`, p.Get("newClientOrderId")))
					}
					id := p.Get("origClientOrderId")
					if listID == "" || r.Method != "GET" || id != listID+"P" && id != listID+"S" {
						t.Fatal("invalid child request")
					}
					children++
					status, qty, quote := "CANCELED", "0", "0"
					if id == listID+"P" {
						status, qty, quote = "FILLED", "0.99", "108.9"
					}
					return reply(200, fmt.Sprintf(`{"orderId":%d,"clientOrderId":"%s","symbol":"BTCUSDT","side":"SELL","status":"%s","executedQty":"%s","cummulativeQuoteQty":"%s"}`, 100+children, id, status, qty, quote))
				}
				t.Fatal(r.URL.Path)
				return nil, nil
			})
			order := mustPlace(t, d, in)
			if order.FilledQty != 1 || d.Positions()[0].Qty != 0.99 {
				t.Fatal("base commission was not deducted")
			}
			in.RequestID = requestID()
			in.Type = "OCO"
			in.Action = "CLOSE"
			in.EntryID = order.ClientID
			in.ExpectedQty = 0.99
			in.Qty = 0.99
			in.Price = 110
			in.Trigger = 90
			got := mustPlace(t, d, in)
			if children != 2 || got.Status != "FILLED" || got.FilledQty != 0.99 || len(d.Positions()) != 0 || len(d.View().Pending) != 0 {
				t.Fatal(got)
			}
		})
	}
}
func TestHaltAndExclusion(t *testing.T) {
	c := tradingConfig(t, Paper)
	c.Market.Universe = "spot"
	var price atomic.Int64
	price.Store(100)
	d := fakeDesk(t, &c, t.TempDir(), &price)
	ctx := context.Background()
	d.SetEligible(func(string) bool { return false })
	if _, err := d.OpenFromSignalWithSize(ctx, model.Signal{StrategyID: "stale", Universe: "spot", Symbol: "BTCUSDT", Side: "LONG"}, 100); err == nil {
		t.Fatal("stale strategy symbol accepted")
	}
	c.Market.ExcludeSymbols = []string{"btc"}
	in := ticket(Paper, "spot")
	if _, err := d.Place(ctx, in); err == nil {
		t.Fatal("excluded asset accepted")
	}
	c.Market.ExcludeSymbols = nil
	in.Type = "STOP"
	in.Trigger = 110
	o := mustPlace(t, d, in)
	d.SetHalted(true, "pause")
	price.Store(115)
	d.pollOrder(ctx, o.ClientID)
	out, err := d.Query(ctx, Paper, o.ClientID)
	if err != nil || out.Status != "REJECTED" || len(d.Positions()) > 0 {
		t.Fatal(err, out)
	}
	d.s.Locks["drawdown"] = "drawdown"
	if d.Resume("resume") == nil {
		t.Fatal("implicit drawdown reset")
	}
	if d.ResetDrawdown() != nil || d.Resume("reviewed") != nil || d.Halted() {
		t.Fatal("reset did not clear lock")
	}
}
func TestStalePartialCloseAndShortLimit(t *testing.T) {
	c := tradingConfig(t, Paper)
	var price atomic.Int64
	price.Store(100)
	d := fakeDesk(t, &c, t.TempDir(), &price)
	in := ticket(Paper, "spot")
	open := mustPlace(t, d, in)
	in.Action = "CLOSE"
	in.EntryID = open.ClientID
	in.ExpectedQty = 1
	in.Qty = 0.25
	in.RequestID = requestID()
	mustPlace(t, d, in)
	in.RequestID = requestID()
	if _, err := d.Place(context.Background(), in); err == nil || d.Positions()[0].Qty != 0.75 {
		t.Fatal("stale close")
	}
	in = ticket(Paper, "futures")
	in.Type = "LIMIT"
	in.Side = "SHORT"
	in.Price = 1
	in.TIF = "GTC"
	c.Risk.MaxOrderUSDT = 50
	if _, err := d.Place(context.Background(), in); err == nil {
		t.Fatal("short limit bypassed notional cap")
	}
}
func TestEmergencyWaitsForSubmission(t *testing.T) {
	c := tradingConfig(t, Demo)
	var price atomic.Int64
	price.Store(100)
	d := fakeDesk(t, &c, t.TempDir(), &price)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	started := make(chan struct{})
	release := make(chan struct{})
	d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/api/v3/account" {
			return reply(200, `{"canTrade":true,"balances":[{"asset":"USDT","free":"5000"},{"asset":"BTC","free":"1"}]}`)
		}
		if err := r.ParseForm(); err != nil {
			return nil, err
		}
		if r.Form.Get("side") == "BUY" {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return reply(200, fmt.Sprintf(`{"orderId":10,"symbol":"BTCUSDT","clientOrderId":"%s","side":"%s","status":"FILLED","executedQty":"1","avgPrice":"100","fills":[{"qty":"1","price":"100","commission":"0"}]}`, r.Form.Get("newClientOrderId"), r.Form.Get("side")))
	})
	done := make(chan error, 1)
	go func() { _, err := d.Place(ctx, ticket(Demo, "spot")); done <- err }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("submit timeout")
	}
	closed := make(chan int, 1)
	go func() { closed <- d.CloseAll(ctx, "emergency") }()
	for d.RiskSnapshot().Locks["emergency"] == "" && ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-closed:
		if n != 1 || len(d.Positions()) != 0 || !d.Halted() {
			t.Fatal(d.View())
		}
	case <-ctx.Done():
		t.Fatal("close-all blocked")
	}
}

func TestHeadlessDeskPollStopsUnmanagedPosition(t *testing.T) {
	c := tradingConfig(t, Paper)
	c.Risk.StopLossPct = 5
	var price atomic.Int64
	price.Store(100)
	d := fakeDesk(t, &c, t.TempDir(), &price)
	mustPlace(t, d, ticket(Paper, "spot"))
	ctx := context.Background()
	d.poll(ctx)
	if len(d.Positions()) != 1 {
		t.Fatal("unexpected exit before the stop")
	}
	price.Store(90)
	d.poll(ctx)
	d.poll(ctx)
	if len(d.Positions()) != 0 || len(d.View().Recent) != 2 || d.View().Recent[0].Side != "SELL" {
		t.Fatalf("expected a single exit using backend quotes: %+v", d.View())
	}
}

func TestStrategyExitCancelsOnlyOwnPartialEntry(t *testing.T) {
	c := tradingConfig(t, Paper)
	var price atomic.Int64
	price.Store(100)
	d := fakeDesk(t, &c, t.TempDir(), &price)
	in := ticket(Paper, "spot")
	in.Type, in.Price, in.TIF, in.Qty = "LIMIT", 100, "GTC", 10
	o, err := d.submit(t.Context(), in, model.Signal{StrategyID: "opening", StrategyVersion: 1}, 0, false)
	if err != nil || o.Status != "PARTIALLY_FILLED" {
		t.Fatal(o, err)
	}
	p := d.s.Open[in.key()].Position
	req := execution.ExitRequest{Symbol: p.Symbol, EntryClientID: o.ClientID, Fraction: 1, TriggerActivity: &model.Activity{}}
	if _, _, err := d.ExitPosition(t.Context(), req); err == nil || len(d.s.Pending) != 1 {
		t.Fatal("stale exit canceled the current entry")
	}
	req.EntryTS = p.EntryTS
	exit, _, err := d.ExitPosition(t.Context(), req)
	if err != nil || exit.FilledQty != o.FilledQty || len(d.s.Open) != 0 || len(d.s.Pending) != 0 {
		t.Fatalf("failed to protect partial entry: %+v %v", exit, err)
	}
}

func TestStopCancelsPartialEntry(t *testing.T) {
	c := tradingConfig(t, Paper)
	c.Risk.StopLossPct = 5
	var price atomic.Int64
	price.Store(100)
	d := fakeDesk(t, &c, t.TempDir(), &price)
	var facts []model.SettledFill
	d.emit = func(kind string, v any) {
		if kind == "settledFill" {
			facts = append(facts, v.(model.SettledFill))
		}
	}
	in := ticket(Paper, "spot")
	in.Type = "LIMIT"
	in.Price = 100
	in.TIF = "GTC"
	in.Qty = 10
	order := mustPlace(t, d, in)
	if order.FilledQty != 2 || order.Status != "PARTIALLY_FILLED" {
		t.Fatal(order)
	}
	price.Store(89)
	d.pollPosition(context.Background(), in.key(), true)
	if len(d.Positions()) != 0 || len(d.View().Pending) != 0 || d.View().Recent[1].Status != "CANCELED" {
		t.Fatal(d.View())
	}
	if len(facts) != 2 || facts[0].Order.ClientID != order.ClientID || facts[0].PositionQty != 2 ||
		!facts[1].PositionChanged || facts[1].PositionQty != 0 || facts[1].Order.ClientID == order.ClientID {
		t.Fatalf("expected only partial entry and protective exit, no fill for cancellation: %+v", facts)
	}
}
