package trading

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPortfolioAccountRoutes(t *testing.T) {
	for _, u := range []string{"futures", "coinm", "margin"} {
		t.Run(u, func(t *testing.T) {
			var px atomic.Int64
			px.Store(100)
			c := tradingConfig(t, Live)
			c.Binance.PortfolioMargin = true
			dir := t.TempDir()
			d := fakeDesk(t, &c, dir, &px)
			in := ticket(Live, u)
			ctx := context.Background()
			if _, err := d.Place(ctx, in); err == nil {
				t.Fatal("accepted stale account mode")
			}
			in.Portfolio = true
			// At the 100 ask this USD-M buy meets the minimum exactly.
			// The 99 bid then puts its reduce-only close below the minimum.
			if u == "futures" {
				in.Qty = .01
			}
			prefix := "/papi/v1/" + map[string]string{"futures": "um", "coinm": "cm", "margin": "margin"}[u]
			posts := 0
			status, avail := "NORMAL", "0"
			d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host != "papi.binance.com" {
					t.Fatal("unexpected private destination")
				}
				p := signedParams(t, r, Live)
				switch r.URL.Path {
				case "/papi/v1/account":
					return reply(200, fmt.Sprintf(`{"accountEquity":"850","accountInitialMargin":"100","accountMaintMargin":"40","uniMMR":"21.25","accountStatus":"%s","totalAvailableBalance":"%s","totalMarginOpenLoss":""}`, status, avail))
				case "/papi/v1/balance":
					return reply(200, `[{"asset":"USDT","crossMarginFree":"700"},{"asset":"BTC","crossMarginFree":"1","crossMarginLocked":"0","crossMarginBorrowed":"0","crossMarginInterest":"0"}]`)
				case prefix + "/positionSide/dual":
					return reply(200, `{"dualSidePosition":false}`)
				case prefix + "/positionRisk":
					if u == "coinm" && p.Get("pair") != "BTCUSD" || u == "futures" && p.Get("symbol") != "BTCUSDT" {
						t.Fatal("wrong product")
					}
					return reply(200, fmt.Sprintf(`[{"symbol":"%s","positionAmt":"%s","positionSide":"BOTH","leverage":"5"}]`, in.Symbol, num(float64(posts)*in.Qty)))
				case prefix + "/order":
					if r.Method != "POST" || p.Has("isIsolated") || futures(u) && posts == 1 && p.Get("reduceOnly") != "true" {
						t.Fatal("bad private order")
					}
					posts++
					return reply(200, fmt.Sprintf(`{"symbol":"%s","clientOrderId":"%s","orderId":%d,"side":"%s","status":"FILLED","avgPrice":"100","executedQty":"%s","fills":[{"price":"100","qty":"%s","commission":"0"}]}`, in.Symbol, p.Get("newClientOrderId"), posts, p.Get("side"), p.Get("quantity"), p.Get("quantity")))
				}
				t.Fatal(r.URL.Path)
				return nil, nil
			})
			if _, err := d.Place(ctx, in); err == nil || posts != 0 {
				t.Fatal("zero collateral ignored")
			}
			status, avail = "MARGIN_CALL", "400"
			if _, err := d.Place(ctx, in); err == nil || posts != 0 {
				t.Fatal("margin call ignored")
			}
			status, avail = "NORMAL", ""
			entry := mustPlace(t, d, in)
			pm := d.View().Portfolio
			if pm == nil || pm.Available != 750 || !pm.Estimated || pm.Status != "NORMAL" {
				t.Fatal(pm)
			}
			if err := d.save(); err != nil {
				t.Fatal(err)
			}
			if futures(u) {
				rt, _ := d.x.orderRoute(u)
				o := intent{Ticket: in, Order: entry}
				o.Ticket.Type = "STOP"
				for method, want := range map[string]string{"GET": "algoOrder", "POST": "order", "DELETE": "order"} {
					path, p := o.request(rt, method)
					if path != prefix+"/algo/"+want || p.Get("clientAlgoId") != entry.ClientID {
						t.Fatal(path)
					}
				}
			} else {
				o := intent{Ticket: in, Order: entry}
				path, _ := o.listRequest("POST")
				if !strings.HasPrefix(path, "/papi/v1/margin/order/oco") {
					t.Fatal(path)
				}
			}
			status = "REDUCE_ONLY"
			in.RequestID = requestID()
			in.Action = "CLOSE"
			in.ExpectedQty = in.Qty
			in.EntryID = entry.ClientID
			mustPlace(t, d, in)
			if len(d.Positions()) != 0 || posts != 2 {
				t.Fatal("did not reduce")
			}
		})
	}
}

func TestPaperPortfolioLossConsumesCollateral(t *testing.T) {
	c := tradingConfig(t, Paper)
	c.Binance.PortfolioMargin = true
	c.Risk.CapitalUSDT = 205
	c.Risk.MaxGrossPct = 0
	c.Risk.MaxDrawdownPct = 0
	c.Risk.DailyLossLimitPct = 0
	c.Risk.DailyLossLimitUSDT = 0
	var px atomic.Int64
	px.Store(100)
	d := fakeDesk(t, &c, t.TempDir(), &px)
	in := ticket(Paper, "futures")
	in.Portfolio = true
	mustPlace(t, d, in)
	px.Store(90)
	d.poll(context.Background())
	r := d.View()
	if r.Risk.Halted || r.Risk.Cash < 100 || r.Portfolio.Available >= 100 {
		t.Fatal(r.Risk, r.Portfolio)
	}
	other := ticket(Paper, "coinm")
	other.Portfolio = true
	if _, err := d.Place(context.Background(), other); err == nil || !strings.Contains(err.Error(), "浮亏") {
		t.Fatal("loss on UM did not constrain CM", err)
	}
}

func TestPaperPortfolioProfileGuard(t *testing.T) {
	c := tradingConfig(t, Paper)
	dir := t.TempDir()
	var px atomic.Int64
	px.Store(100)
	c.Binance.PortfolioMargin = true
	d := fakeDesk(t, &c, dir, &px)
	for _, u := range []string{"coinm", "futures", "margin"} {
		in := ticket(Paper, u)
		in.Portfolio = true
		mustPlace(t, d, in)
	}
	if v := d.View().Portfolio; v.Initial != 300 || v.Status != "PAPER" {
		t.Fatal(v)
	}
	in := ticket(Paper, "margin")
	in.Portfolio = true
	in.MarginMode = "isolated"
	if _, err := d.Place(context.Background(), in); err == nil {
		t.Fatal("isolated leaked into PM")
	}
	c.Binance.PortfolioMargin = false
	if _, err := New(d.cfg, dir, nil, nil); err == nil {
		t.Fatal("changed profile while holding assets")
	}
	c.Binance.PortfolioMargin = true
	c.Execution.Mode = Demo
	if _, err := newExchange(c); err == nil {
		t.Fatal("demo sent to production")
	}
}
