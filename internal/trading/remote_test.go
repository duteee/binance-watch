package trading

import (
	"binance-trader/internal/model"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSignedMarkets(t *testing.T) {
	for _, u := range []string{"spot", "margin", "coinm", "futures", "options"} {
		t.Run(u, func(t *testing.T) {
			c := tradingConfig(t, Live)
			t.Setenv("BT_ALLOW_BORROW", "1")
			c.Binance.APIBase = "https://untrusted.invalid"
			var q atomic.Int64
			q.Store(100)
			d := fakeDesk(t, &c, t.TempDir(), &q)
			in := ticket(Live, u)
			if u == "margin" {
				in.MarginMode = "isolated"
				in.Side = "SHORT"
				in.Borrow = true
			}
			posts := 0
			d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host != production[u].host {
					t.Fatal(r.URL.Host)
				}
				p := signedParams(t, r, Live)
				switch r.URL.Path {
				case "/api/v3/account":
					return reply(200, `{"canTrade":true,"balances":[{"asset":"USDT","free":"1110"},{"asset":"BTC","free":"1"}]}`)
				case "/api/v3/myTrades":
					return reply(200, `[{"symbol":"BTCUSDT","orderId":1,"qty":"1","commission":"0.001","commissionAsset":"BNB"}]`)
				case "/sapi/v1/margin/isolated/account":
					return reply(200, fmt.Sprintf(`{"assets":[{"symbol":"BTCUSDT","tradeEnabled":true,"quoteAsset":{"asset":"USDT","free":"800"},"baseAsset":{"asset":"BTC","free":"0","locked":"0","borrowed":"%d","interest":"0"}}]}`, posts))
				case "/fapi/v1/positionSide/dual", "/dapi/v1/positionSide/dual":
					return reply(200, `{"dualSidePosition":true}`)
				case "/fapi/v3/account", "/dapi/v1/account":
					return reply(200, fmt.Sprintf(`{"assets":[{"asset":"USDT","availableBalance":"1000"},{"asset":"BTC","availableBalance":"10"}],"positions":[{"symbol":"%s","positionAmt":"%d","positionSide":"LONG","leverage":"2"}]}`, in.Symbol, posts))
				case "/fapi/v1/symbolConfig":
					return reply(200, `[{"symbol":"BTCUSDT","leverage":2}]`)
				case "/eapi/v1/marginAccount":
					return reply(200, `{"asset":[{"asset":"USDT","available":"1000"}]}`)
				case "/eapi/v1/position":
					return reply(200, fmt.Sprintf(`[{"symbol":"%s","side":"LONG","quantity":"%d"}]`, in.Symbol, posts))
				}
				if r.URL.Path != production[u].order || r.Method != "POST" {
					t.Fatal(r.URL.Path)
				}
				id := p.Get("newClientOrderId")
				if futures(u) && (p.Get("positionSide") != "LONG" || p.Has("reduceOnly")) {
					t.Fatalf("hedge mode incorrect")
				}
				if u == "options" {
					id = p.Get("clientOrderId")
					if p.Get("type") != "LIMIT" || p.Get("timeInForce") != "IOC" || posts == 1 && p.Get("reduceOnly") != "true" {
						t.Fatal("incorrect option fields")
					}
				}
				if u == "margin" && (p.Get("isIsolated") != "TRUE" || posts == 0 && p.Get("sideEffectType") != "MARGIN_BUY" || posts == 1 && p.Get("sideEffectType") != "AUTO_REPAY") {
					t.Fatal("incorrect margin flags")
				}
				if id == "" || p.Get("quantity") != "1" {
					t.Fatal("order identity")
				}
				posts++
				return reply(200, fmt.Sprintf(`{"orderId":%d,"side":"%s","symbol":"%s","clientOrderId":"%s","status":"FILLED","origQty":"1","executedQty":"1","avgPrice":"100"}`, posts, p.Get("side"), in.Symbol, id))
			})
			first := mustPlace(t, d, in)
			if first.FilledQty != 1 || len(d.Positions()) != 1 {
				t.Fatal(first)
			}
			in.Action = "CLOSE"
			in.EntryID = first.ClientID
			in.ExpectedQty = first.FilledQty
			in.Borrow = false
			in.RequestID = requestID()
			if o := mustPlace(t, d, in); o.Status != "FILLED" || len(d.Positions()) != 0 || posts != 2 {
				t.Fatal(o)
			}
		})
	}
}
func TestConditionalAndChildIdentity(t *testing.T) {
	for _, u := range []string{"futures", "coinm"} {
		o := intent{Ticket: Ticket{Mode: Live, Universe: u, Symbol: "TEST", Type: "STOP", Trigger: 42, Action: "CLOSE"}, Order: model.Order{Side: "SELL", Symbol: "TEST", Qty: 2, ClientID: "bt-origin"}}
		path, p := o.request(production[u], "POST")
		if path != production[u].prefix+"/algoOrder" || p.Get("type") != "STOP_MARKET" || p.Get("clientAlgoId") != "bt-origin" || p.Get("triggerPrice") != "42" || p.Get("reduceOnly") != "true" {
			t.Fatal(path, p)
		}
		var r report
		if err := json.Unmarshal([]byte(`{"algoId":210,"clientAlgoId":"bt-origin","algoStatus":"FINISHED","actualOrderId":"787","symbol":"TEST","side":"SELL","quantity":"2"}`), &r); err != nil {
			t.Fatal(err)
		}
		if status, _, _, err := o.decode(r); err != nil || status != "TRIGGERED" || o.ChildID != "787" {
			t.Fatal(status, err)
		}
		path, p = o.request(production[u], "GET")
		if path != production[u].order || p.Get("orderId") != "787" {
			t.Fatal(path, p)
		}
		wrong := report{Symbol: "TEST", Side: "SELL", OrderID: "111", ExecutedQty: "2", AvgPrice: "43", Status: "FILLED"}
		if _, _, _, err := o.decode(wrong); err == nil {
			t.Fatal("wrong child accepted")
		}
		wrong.OrderID = "787"
		if _, q, p, err := o.decode(wrong); err != nil || q != 2 || p != 43 {
			t.Fatal(q, p, err)
		}
	}
}
func TestConvertQuoteBindsAndReconciles(t *testing.T) {
	c := tradingConfig(t, Live)
	var price atomic.Int64
	price.Store(100)
	d := fakeDesk(t, &c, t.TempDir(), &price)
	var activity []model.Activity
	recordDeskActivity(t, d, &activity)
	n := 0
	d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
		p := signedParams(t, r, Live)
		if r.URL.Host != "api.binance.com" {
			t.Fatal("domain")
		}
		switch r.URL.Path {
		case "/sapi/v1/convert/getQuote":
			return reply(200, fmt.Sprintf(`{"quoteId":"quote1","fromAmount":"100","toAmount":"1","validTimestamp":%d}`, time.Now().Add(time.Minute).UnixMilli()))
		case "/sapi/v1/convert/acceptQuote":
			n++
			if p.Get("quoteId") != "quote1" {
				t.Fatal("unknown quote")
			}
			return reply(503, "{}")
		case "/sapi/v1/convert/orderStatus":
			if p.Get("quoteId") != "quote1" {
				t.Fatal("wrong query")
			}
			return reply(200, `{"orderId":"943","orderStatus":"SUCCESS","fromAsset":"USDT","toAsset":"BTC","fromAmount":"100","toAmount":"1"}`)
		}
		t.Fatalf("unhandled %s", r.URL.Path)
		return nil, nil
	})
	ctx := context.Background()
	q, err := d.Quote(ctx, Live, "USDT", "BTC", 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.Accept(ctx, Paper, q.ID); err == nil {
		t.Fatal("wrong environment")
	}
	result, err := d.Accept(ctx, Live, q.ID)
	if err != nil || result.Status != "UNKNOWN" || !d.Halted() {
		t.Fatal(result, err)
	}
	if _, err = d.Accept(ctx, Live, q.ID); err == nil {
		t.Fatal("accepted twice")
	}
	d.pollQuote(ctx, q.ID)
	d.pollQuote(ctx, q.ID)
	if d.Cash() != 99900 || d.View().Assets["BTC"] != 1 || d.View().Exposure["convert"] != 100 {
		t.Fatal("missing or duplicate settlement")
	}
	if q := d.View().Quotes[0]; q.Status != "SUCCESS" || d.Halted() || n != 1 {
		t.Fatal(q)
	}
	if len(activity) != 2 || activity[0].Status != "UNKNOWN" || activity[1].Status != "SUCCESS" || activity[0].Key == activity[1].Key {
		t.Fatal("missing or repeated conversion", activity)
	}
	for _, a := range activity {
		if a.Kind != "trade.convert" || a.Mode != Live || a.Universe != "convert" || a.Symbol != "USDT/BTC" || a.Qty != 100 ||
			strings.Contains(fmt.Sprint(a), q.ID) {
			t.Fatal(a)
		}
	}
}
func TestOrderIdentityAndUncertainTerminal(t *testing.T) {
	for _, bad := range []string{
		`"status":"CANCELED","executedQty":"0","cumQuote":"1"`,
		`"status":"FILLED","executedQty":"0.5","avgPrice":"120"`,
		`"status":"NEW","executedQty":"0.5","avgPrice":"120"`,
		`"status":"FILLED","executedQty":"1"`,
	} {
		var r report
		if err := json.Unmarshal([]byte(`{"symbol":"BTCUSDT","clientOrderId":"bt-original","orderId":3,"side":"BUY",`+bad+"}"), &r); err != nil {
			t.Fatal(err)
		}
		o := intent{Order: model.Order{Symbol: "BTCUSDT", ClientID: "bt-original", Qty: 1, Side: "BUY"}, Info: instrument{Unit: 1}}
		if _, _, _, err := o.decode(r); err == nil {
			t.Fatal(bad)
		}
	}
}
func TestNoSecretsInTransportFailure(t *testing.T) {
	c := tradingConfig(t, Live)
	x, err := newExchange(c)
	if err != nil {
		t.Fatal(err)
	}
	x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("network %s %s", r.URL, r.Header.Get("X-MBX-APIKEY"))
	})
	err = x.get(context.Background(), "spot", "/api/v3/account", nil, nil)
	if err == nil || strings.Contains(err.Error(), "signature") || strings.Contains(err.Error(), x.key) {
		t.Fatal("unredacted transport error")
	}
}
