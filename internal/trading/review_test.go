package trading

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/execution"
	"binance-trader/internal/model"
)

func TestTriggerRechecksRiskAndAccount(t *testing.T) {
	for _, scenario := range []string{"capital", "inventory", "exclusions", "valid"} {
		t.Run(scenario, func(t *testing.T) {
			c := tradingConfig(t, Live)
			t.Setenv("BT_ALLOW_BORROW", "1")
			if scenario == "capital" {
				c.Risk.CapitalUSDT = 105
				c.Risk.MaxGrossPct = 100
			}
			c.Risk.MaxOpenPositions = 1
			var px atomic.Int64
			px.Store(100)
			d := fakeDesk(t, &c, t.TempDir(), &px)
			in := ticket(Live, "spot")
			if scenario == "inventory" {
				in = ticket(Live, "margin")
				in.Side = "SHORT"
				in.Borrow = true
			}
			in.Type = "TRAILING_STOP"
			in.Trail = 2
			posts, btc := 0, 0
			d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
				p := signedParams(t, r, Live)
				switch r.URL.Path {
				case "/api/v3/account":
					return reply(200, `{"canTrade":true,"balances":[{"asset":"USDT","free":"1000"}]}`)
				case "/sapi/v1/margin/account":
					return reply(200, fmt.Sprintf(`{"tradeEnabled":true,"userAssets":[{"asset":"USDT","free":"1000"},{"asset":"BTC","free":"%d","locked":"0","borrowed":"0","interest":"0"}]}`, btc))
				default:
					posts++
					return reply(200, fmt.Sprintf(`{"orderId":1,"clientOrderId":"%s","symbol":"BTCUSDT","side":"%s","status":"NEW","executedQty":"0"}`, p.Get("newClientOrderId"), p.Get("side")))
				}
			})
			o := mustPlace(t, d, in)
			if o.Status != "WAITING" {
				t.Fatal(o)
			}
			px.Store(130)
			if scenario == "inventory" {
				btc = 1
				px.Store(90)
			}
			if scenario == "exclusions" {
				c.Market.ExcludeSymbols = []string{"BTC"}
			}
			d.pollOrder(context.Background(), o.ClientID)
			r := d.RiskSnapshot()
			if scenario == "valid" {
				if posts != 1 || math.Abs(r.Reserved-130.13) > 1e-8 || r.Gross != 130 {
					t.Fatalf("incorrect reprice %d %+v", posts, r)
				}
			} else if posts != 0 || len(r.Pending) != 0 || r.Reserved != 0 {
				t.Fatalf("unsafe trigger %d %+v", posts, r)
			}
		})
	}
}

func TestScaleOutReplayAndMetrics(t *testing.T) {
	c := tradingConfig(t, Paper)
	var px atomic.Int64
	px.Store(100)
	d := fakeDesk(t, &c, t.TempDir(), &px)
	var trades []model.TradeRecord
	d.emit = func(kind string, v any) {
		if kind == "trade" {
			trades = append(trades, v.(model.TradeRecord))
		}
	}
	in := ticket(Paper, "futures")
	in.Qty = 2
	ctx := context.Background()
	if _, err := d.submit(ctx, in, model.Signal{Metrics: map[string]float64{"entry": 10}}, 0, false); err != nil {
		t.Fatal(err)
	}
	p := d.Positions()[0]
	req := execution.ExitRequest{Symbol: p.Symbol, EntryTS: p.EntryTS, EntryClientID: p.EntryClientID, Fraction: .5, ScaleOutStep: 1, Metrics: map[string]float64{"exit": 15}}
	if _, _, err := d.ExitPosition(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.ExitPosition(ctx, req); err == nil || d.Positions()[0].Qty != 1 {
		t.Fatal("scale-out executed twice")
	}
	if len(trades) != 1 || trades[0].EntryNotionalUSDT != 100 || trades[0].EntryMetrics["entry"] != 10 || trades[0].ExitMetrics["exit"] != 15 {
		t.Fatal(trades)
	}
}

func TestCloseAllBeatsQueuedResume(t *testing.T) {
	c := tradingConfig(t, Paper)
	d := fakeDesk(t, &c, t.TempDir(), new(atomic.Int64))
	d.SetHalted(true, "manual")
	d.routeMu.RLock()
	resumed := make(chan error, 1)
	go func() { resumed <- d.Resume("earlier") }()
	deadline := time.Now().Add(4 * time.Second)
	for d.routeMu.TryRLock() {
		d.routeMu.RUnlock()
		if time.Now().After(deadline) {
			d.routeMu.RUnlock()
			t.Fatal("resume not queued")
		}
		runtime.Gosched()
	}
	done := make(chan int, 1)
	go func() { done <- d.CloseAll(context.Background(), "stop") }()
	for d.RiskSnapshot().Locks["emergency"] == "" {
		if time.Now().After(deadline) {
			d.routeMu.RUnlock()
			t.Fatal("emergency not set")
		}
		runtime.Gosched()
	}
	d.routeMu.RUnlock()
	if err := <-resumed; err == nil {
		t.Fatal("resume was accepted after the emergency halt")
	}
	<-done
	if d.RiskSnapshot().Locks["emergency"] != "stop" {
		t.Fatal("lost emergency lock")
	}
}

func TestRejectContradictoryConvertReceipt(t *testing.T) {
	c := tradingConfig(t, Live)
	d := fakeDesk(t, &c, t.TempDir(), new(atomic.Int64))
	d.s.Quotes["id1"] = Quote{ID: "id1", Amount: 20, Value: 20, Receive: 0.2, From: "USDT", To: "BTC", Expires: 4000000000000, Status: "QUOTED"}
	d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
		signedParams(t, r, Live)
		return reply(200, `{"orderStatus":"SUCCESS","orderId":"654","quoteId":"different","toAsset":"ETH","fromAsset":"USDT","fromAmount":"120","toAmount":"777"}`)
	})
	q, _ := d.Accept(context.Background(), Live, "id1")
	if q.Status != "UNKNOWN" || !d.Halted() || len(d.s.Assets) != 0 || d.s.Cash != c.Risk.CapitalUSDT {
		t.Fatal(q, d.s.Cash)
	}
}

func TestContradictoryExecutionEvidence(t *testing.T) {
	o := intent{Ticket: ticket(Live, "futures"), Info: instrument{Unit: 1, Step: .01, Tick: .1}, Order: model.Order{Symbol: "BTCUSDT", ClientID: "test", Side: "BUY", Qty: 1}}
	r := report{Symbol: "BTCUSDT", Side: "BUY", ClientOrderID: "test", OrderID: "2", Status: "FILLED", ExecutedQty: "1", AvgPrice: "100"}
	badQuote, badPrice, badQty, duplicate := r, r, r, r
	badQuote.CumQuote = "90"
	badPrice.Fills = []fill{{Qty: "1", Price: "110"}}
	badQty.Fills = []fill{{Qty: "0.5", Price: "100"}}
	duplicate.Fills = []fill{{Qty: "0.5", Price: "100", TradeID: "45"}, {Qty: "0.5", Price: "100", TradeID: "45"}}
	for _, bad := range []report{badQuote, badPrice, badQty, duplicate} {
		if _, _, _, err := o.decode(bad); err == nil {
			t.Fatal(bad)
		}
	}
	o.Ticket.Type = "STOP"
	if _, _, _, err := o.decode(report{Symbol: "BTCUSDT", Side: "BUY", ClientAlgoID: "test", AlgoID: "8", AlgoStatus: "CANCELED", Quantity: "1", ExecutedQty: "0.3"}); err == nil {
		t.Fatal("lost algo fill")
	}
}

func TestMissingSubmissionRecovery(t *testing.T) {
	for _, v := range []string{"clean", "uncertain", "found", "trade", "acknowledged", "wrong-confirm", "too-soon"} {
		t.Run(v, func(t *testing.T) {
			c := tradingConfig(t, Live)
			var px atomic.Int64
			px.Store(100)
			dir := t.TempDir()
			d := fakeDesk(t, &c, dir, &px)
			in := ticket(Live, "spot")
			id := "bt-" + in.RequestID
			at := time.Now().Add(-2 * time.Minute)
			if v == "too-soon" {
				at = time.Now()
			}
			d.s.Pending[id] = intent{Ticket: in, Order: model.Order{ID: 1, ClientID: id, Mode: Live, Status: "SUBMITTING", Qty: 1, Symbol: in.Symbol, Side: "BUY", Type: in.Type, Universe: "spot", TS: at, UpdateTS: at}, SubmittedAt: at, Acknowledged: v == "acknowledged", Info: instrument{Step: .01, Unit: 1}, FX: 1, Leverage: 1, Reserve: 100.1, Exposure: 100}
			if err := d.save(); err != nil {
				t.Fatal(err)
			}
			d = fakeDesk(t, &c, dir, &px)
			var activity []model.Activity
			recordDeskActivity(t, d, &activity)
			probes := 0
			d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
				p := signedParams(t, r, Live)
				if r.Method != "GET" || p.Get("symbol") != in.Symbol {
					t.Fatal("unexpected write or market")
				}
				if r.URL.Path == "/api/v3/order" {
					probes++
					if p.Get("origClientOrderId") != id {
						t.Fatal("lost id")
					}
					if v == "uncertain" && probes > 1 {
						return reply(503, `{"code":-2013}`)
					}
					return reply(400, `{"code":-2013}`)
				}
				if p.Get("startTime") == "" || p.Get("endTime") == "" {
					t.Fatal("unbounded lookup")
				}
				switch r.URL.Path {
				case "/api/v3/allOrders":
					if v == "found" {
						return reply(200, `[{"orderId":23}]`)
					}
				case "/api/v3/myTrades":
					if v == "trade" {
						return reply(200, `[{"qty":"1"}]`)
					}
				default:
					t.Fatal(r.URL.Path)
				}
				return reply(200, "[]")
			})
			ctx := context.Background()
			d.pollOrder(ctx, id)
			if !d.Halted() || len(d.View().Pending) != 1 {
				t.Fatal("one negative query released order")
			}
			confirm := Live + "-MISSING-" + id
			if v == "wrong-confirm" {
				confirm = "confirm"
			}
			order, err := d.ReconcileMissing(ctx, Live, id, confirm)
			d = fakeDesk(t, &c, dir, &px)
			view := d.View()
			if v != "clean" {
				if err == nil || !view.Risk.Halted || len(view.Pending) != 1 || view.Risk.Reserved != 100.1 || len(activity) != 1 || activity[0].Kind != "order.unknown" {
					t.Fatal(order, err, activity)
				}
				return
			}
			if err != nil || order == nil || order.Status != "EXPIRED" || probes != 3 || len(view.Pending) > 0 || view.Risk.Reserved != 0 || view.Risk.Locks["manual"] == "" {
				t.Fatal(order, err, probes)
			}
			if len(activity) != 3 || activity[1].Kind != "order.cancelled" || activity[2].Kind != "order.reconciled" || activity[2].ClientID != id ||
				activity[2].Side != "BUY" || activity[2].Action != "OPEN" || activity[2].Universe != "spot" || activity[2].Symbol != in.Symbol || activity[2].Mode != Live {
				t.Fatal(activity)
			}
			if err = d.Resume("checked"); err != nil || d.Halted() {
				t.Fatal(err)
			}
		})
	}
}

func TestBaseFeeResidualAcrossPartialFills(t *testing.T) {
	c := tradingConfig(t, Live)
	var px atomic.Int64
	px.Store(100)
	dir := t.TempDir()
	d := fakeDesk(t, &c, dir, &px)
	in := ticket(Live, "spot")
	in.Qty = .02
	d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
		p := signedParams(t, r, Live)
		if r.URL.Path == "/api/v3/account" {
			return reply(200, `{"canTrade":true,"balances":[{"asset":"USDT","free":"20"}]}`)
		}
		if r.Method == "POST" {
			return reply(200, fmt.Sprintf(`{"symbol":"BTCUSDT","clientOrderId":"%s","orderId":34,"side":"BUY","status":"PARTIALLY_FILLED","executedQty":"0.01","avgPrice":"100","fills":[{"qty":"0.01","price":"100","commission":"0.00001","commissionAsset":"BTC"}]}`, p.Get("newClientOrderId")))
		}
		return reply(200, fmt.Sprintf(`{"symbol":"BTCUSDT","clientOrderId":"%s","orderId":34,"side":"BUY","status":"FILLED","executedQty":"0.02","avgPrice":"100","fills":[{"qty":"0.02","price":"100","commission":"0.00002","commissionAsset":"BTC"}]}`, p.Get("origClientOrderId")))
	})
	o := mustPlace(t, d, in)
	if len(d.Positions()) != 0 || math.Abs(d.View().Dust[o.ClientID].Qty-.00999) > 1e-12 || d.Cash() != 99999 {
		t.Fatal(d.View())
	}
	wire := d.x.private.Transport
	d = fakeDesk(t, &c, dir, &px)
	d.x.private.Transport = wire
	d.pollOrder(context.Background(), o.ClientID)
	if len(d.Positions()) != 1 || d.Positions()[0].Qty != .01 || math.Abs(d.View().Dust[o.ClientID].Cost-.998) > 1e-12 || math.Abs(d.RiskSnapshot().Equity-99999.998) > 1e-8 {
		t.Fatal(d.View())
	}
}

func TestSpotCannotRespendManagedAsset(t *testing.T) {
	for _, source := range []string{"holding", "convert", "pending", "free"} {
		t.Run(source, func(t *testing.T) {
			c := tradingConfig(t, Live)
			var px atomic.Int64
			px.Store(100)
			d := fakeDesk(t, &c, t.TempDir(), &px)
			in := ticket(Live, "spot")
			switch source {
			case "holding":
				d.s.Open[in.key()] = holding{Info: instrument{Base: "BTC", Step: .01, Unit: 1}, Updated: time.Now(), Position: model.Position{Symbol: in.Symbol, Universe: "spot", Side: "LONG", EntryClientID: "held", Qty: 1}}
			case "convert":
				d.s.Assets["BTC"] = 1
				d.s.Rates["BTC"] = 100
			case "pending":
				d.s.Pending["other"] = intent{Ticket: in, Info: instrument{Quote: "BTC"}, Order: model.Order{ClientID: "other", Status: "WAITING"}, FX: 100, Reserve: 100}
			}
			in.Symbol = "ETHBTC"
			o := intent{Ticket: in, Order: model.Order{ClientID: "bt-" + in.RequestID, Qty: 1, Status: "SUBMITTING"}, Info: instrument{Base: "ETH", Quote: "BTC", Step: .01, Unit: 1}, FX: 100, Exposure: 50, Reserve: 50.05}
			err := d.reserve(&o, account{available: 100}, book{bids: []level{{.499, 10}}, asks: []level{{.5, 10}}, fx: 100, at: time.Now()})
			if (source == "free") != (err == nil) {
				t.Fatal(err)
			}
		})
	}
}

func TestInvalidIncrementsRemainUnknown(t *testing.T) {
	for _, q := range []float64{.5, .6} {
		c := tradingConfig(t, Paper)
		var px atomic.Int64
		px.Store(100)
		dir := t.TempDir()
		d := fakeDesk(t, &c, dir, &px)
		in := ticket(Paper, "futures")
		in.Price = 80
		in.Type = "LIMIT"
		in.TIF = "GTC"
		ord := mustPlace(t, d, in)
		o := d.s.Pending[ord.ClientID]
		if _, err := d.apply(o, "PARTIALLY_FILLED", .5, 80, ""); err != nil {
			t.Fatal(err)
		}
		prev := d.s.Pending[ord.ClientID]
		before := d.Cash()
		if _, err := d.apply(prev, "CANCELED", q, 50, ""); err == nil {
			t.Fatal("accepted invalid cumulative average")
		}
		d = fakeDesk(t, &c, dir, &px)
		item := d.s.Pending[ord.ClientID]
		if item.Order.Status != "UNKNOWN" || item.Order.FilledQty != .5 || item.Order.FilledPx != 80 || !d.Halted() || d.Cash() != before {
			t.Fatal(item.Order)
		}
	}
}

func TestBackgroundExitUsesOriginalLiveMetrics(t *testing.T) {
	c := tradingConfig(t, Paper)
	c.Market.Universe = "spot"
	var px atomic.Int64
	px.Store(100)
	d := fakeDesk(t, &c, t.TempDir(), &px)
	frozen := []byte(`{"id":"orig","name":"original","timeframe":"1m","entryRules":[{"id":"buy","side":"LONG","whenExpr":"true"}],"exits":{"onSignalExpr":"spreadPct > 0.8 && quoteVolume24h > 500 && change24hPct < -1"}}`)
	in := ticket(Paper, "spot")
	ctx := context.Background()
	if _, err := d.submit(ctx, in, model.Signal{StrategyID: "orig", RuleID: "buy", ExitPolicy: frozen}, 0, false); err != nil {
		t.Fatal(err)
	}
	h := d.s.Open[in.key()]
	h.Position.EntryTS = time.Now().Add(-3 * time.Minute)
	d.s.Open[in.key()] = h
	c.Market.Universe = "futures"
	wire := d.x.public.Transport
	d.x.public.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "data-api.binance.vision" || r.Header.Get("X-MBX-APIKEY") != "" {
			t.Fatal("wrong original market")
		}
		switch r.URL.Path {
		case "/api/v3/klines":
			return reply(200, fmt.Sprintf(`[[%d,"100","100","100","100","1"]]`, time.Now().Add(-time.Minute).UnixMilli()))
		case "/api/v3/ticker/24hr":
			if r.URL.Query().Get("symbol") != "BTCUSDT" {
				t.Fatal("wrong symbol")
			}
			return reply(200, `{"symbol":"BTCUSDT","priceChangePercent":"-2","quoteVolume":"501"}`)
		}
		return wire.RoundTrip(r)
	})
	var trade model.TradeRecord
	d.emit = func(kind string, v any) {
		if kind == "trade" {
			trade = v.(model.TradeRecord)
		}
	}
	d.pollPosition(ctx, in.key(), true)
	if len(d.Positions()) != 0 || trade.ExitMetrics["change24hPct"] != -2 || trade.ExitMetrics["quoteVolume24h"] != 501 || trade.ExitMetrics["spreadPct"] < .8 {
		t.Fatal(d.RiskSnapshot().Locks, trade)
	}
}

func TestReduceOnlyBelowNotional(t *testing.T) {
	for _, pm := range []bool{true, false} {
		tk := ticket(Live, "futures")
		tk.Portfolio = pm
		o := intent{Ticket: tk, Order: model.Order{Qty: .01}, Info: instrument{Step: .01, MinQty: .01, MinValue: 1, Unit: 1}}
		b := book{fx: 1}
		a := account{leverage: 5}
		if o.reprice(a, b, 90, 90) == nil {
			t.Fatal("entry exemption")
		}
		o.Ticket.Action = "CLOSE"
		if err := o.reprice(a, b, 90, 90); err != nil {
			t.Fatal(err)
		}
		r, _ := (&exchange{mode: Live, portfolio: pm}).orderRoute("futures")
		_, p := o.request(r, "POST")
		if p.Get("reduceOnly") != "true" {
			t.Fatal(p)
		}
		a.hedge = true
		if o.reprice(a, b, 90, 90) == nil {
			t.Fatal("non-reduce-only hedge exemption")
		}
		a.hedge = false
		o.Order.Qty = .005
		if o.reprice(a, b, 90, 90) == nil {
			t.Fatal("ignored lot size")
		}
	}
}

func TestTradeEntryValueIsFrozen(t *testing.T) {
	c := tradingConfig(t, Paper)
	d := fakeDesk(t, &c, t.TempDir(), new(atomic.Int64))
	for _, item := range []struct {
		u               string
		i               instrument
		price, fx, want float64
	}{
		{"coinm", instrument{Unit: 100, Inverse: true}, 70000, 1, 100},
		{"options", instrument{Unit: .1}, 500, 1, 50},
		{"spot", instrument{Unit: 1}, .02, 70000, 1400},
	} {
		h := holding{Position: model.Position{Universe: item.u, Qty: 2, Side: "LONG", EntryPrice: item.price, EntryTS: time.Now()}, Info: item.i, FX: item.fx, EntryNotional: item.i.value(2, item.price, item.fx)}
		mark(&h, item.price, item.fx*2, 1)
		trade := d.closeTrade(h, 1, item.price, h.FX, 0, time.Now(), "exit", nil)
		if math.Abs(trade.EntryNotionalUSDT-item.want) > 1e-8 {
			t.Fatal(trade)
		}
	}
}

func TestLegacySubLotIsRestoredSeparately(t *testing.T) {
	c := tradingConfig(t, Live)
	dir := t.TempDir()
	d := fakeDesk(t, &c, dir, new(atomic.Int64))
	in := ticket(Live, "spot")
	id := "bt-" + in.RequestID
	d.s.Open[in.key()] = holding{Position: model.Position{Symbol: in.Symbol, EntryClientID: id, Universe: "spot", Side: "LONG", Qty: .00999, EntryPrice: 100, EntryTS: time.Now()}, Info: instrument{Step: .01, Unit: 1, Base: "BTC", Quote: "USDT"}, Margin: 1, FX: 1}
	d.s.Cash -= 1
	if err := d.save(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		d = fakeDesk(t, &c, dir, new(atomic.Int64))
		v := d.View()
		if len(v.Risk.Positions) != 0 || v.Dust[id].Qty != .00999 || v.Risk.Cash != 99999 || v.Risk.Equity != 100000 || !d.known(id) {
			t.Fatal(v)
		}
		if err := d.save(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestShortConvertReceiptNeedsBoundOrderStatus(t *testing.T) {
	c := tradingConfig(t, Live)
	d := fakeDesk(t, &c, t.TempDir(), new(atomic.Int64))
	d.s.Quotes["test"] = Quote{ID: "test", Amount: 20, Value: 20, Receive: 0.2, From: "USDT", To: "BTC", Expires: time.Now().Add(time.Minute).UnixMilli(), Status: "QUOTED"}
	posts := 0
	remoteID := 456
	d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
		p := signedParams(t, r, Live)
		if p.Get("quoteId") != "test" {
			t.Fatal("wrong quote")
		}
		if r.Method == "POST" {
			posts++
			return reply(200, `{"orderStatus":"SUCCESS","orderId":"123"}`)
		}
		return reply(200, fmt.Sprintf(`{"orderStatus":"SUCCESS","orderId":"%d","fromAsset":"USDT","toAsset":"BTC","fromAmount":"20","toAmount":"0.2"}`, remoteID))
	})
	ctx := context.Background()
	q, err := d.Accept(ctx, Live, "test")
	if err != nil || q.Status != "PROCESS" || d.Cash() != 100000 || !d.Halted() {
		t.Fatal(q, err)
	}
	d.pollQuote(ctx, q.ID)
	if d.Cash() != 100000 || !d.Halted() {
		t.Fatal("unrelated convert receipt accepted")
	}
	remoteID = 123
	d.pollQuote(ctx, q.ID)
	d.pollQuote(ctx, q.ID)
	if d.Cash() != 99980 || d.s.Assets["BTC"] != .2 || d.Halted() || posts != 1 {
		t.Fatal(d.View())
	}
}
