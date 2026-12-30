package trading

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/model"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func reply(status int, v string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(v))}, nil
}
func tradingConfig(t *testing.T, mode string) config.Config {
	t.Helper()
	c := config.Default()
	c.Execution.Mode = mode
	c.Binance.MultiMarket = true
	c.Binance.LiveTrading = mode == Live
	c.Risk.MaxOpenPositions = 10
	c.Risk.MaxOrderUSDT = 10000
	c.Risk.CapitalUSDT = 100000
	c.Risk.TakeProfitPct = 0
	c.Risk.StopLossPct = 0
	c.Risk.TrailingStopPct = 0
	t.Setenv("BINANCE_API_KEY", "fake-live-key")
	t.Setenv("BINANCE_API_SECRET", "fake-live-secret")
	t.Setenv("BINANCE_DEMO_API_KEY", "fake-demo-key")
	t.Setenv("BINANCE_DEMO_API_SECRET", "fake-demo-secret")
	t.Setenv("BT_CONTROL_TOKEN", "control")
	t.Setenv("BT_AUTO_TRADE", "")
	t.Setenv("BT_ALLOW_BORROW", "")
	t.Setenv("BT_ALLOW_LEVERAGE", "")
	t.Setenv("BT_ALLOW_OPTION_SHORT", "")
	t.Setenv("BT_P2P_AGENT", "")
	t.Setenv("BT_P2P_MERCHANT", "")
	return c
}
func fakeDesk(t *testing.T, c *config.Config, dir string, quotes *atomic.Int64) *Desk {
	t.Helper()
	d, err := New(func() config.Config { return *c }, dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
		t.Errorf("unexpected private request %s", r.URL.Path)
		return reply(400, "{}")
	})
	d.x.public.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.Header.Get("X-MBX-APIKEY") != "" || r.URL.Query().Has("signature") {
			t.Error("public data carried credentials")
		}
		if c.Execution.Mode == Demo && !strings.HasPrefix(r.URL.Host, "demo-") && r.URL.Host != "testnet.binancefuture.com" {
			t.Error("wrong demo destination")
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/exchangeInfo"):
			field, symbol, quote := "symbols", "BTCUSDT", "USDT"
			if strings.HasPrefix(r.URL.Path, "/dapi") {
				symbol = "BTCUSD_PERP"
				quote = "USD"
			}
			if strings.HasPrefix(r.URL.Path, "/eapi") {
				field = "optionSymbols"
				symbol = "BTC-301231-100-C"
			}
			return reply(200, fmt.Sprintf(`{"%s":[{"symbol":"%s","underlying":"BTCUSDT","contractSize":100,"unit":0.1,"status":"TRADING","baseAsset":"BTC","quoteAsset":"%s","filters":[{"filterType":"PRICE_FILTER","tickSize":"0.1"},{"filterType":"LOT_SIZE","stepSize":"0.01","minQty":"0.01"},{"filterType":"MIN_NOTIONAL","minNotional":"1"}]}]}`, field, symbol, quote))
		case strings.HasSuffix(r.URL.Path, "/depth"):
			ask := quotes.Load()
			return reply(200, fmt.Sprintf(`{"bids":[["%d","20"]],"asks":[["%d","2"],["%d","3"]]}`, ask-1, ask, ask+1))
		case strings.HasSuffix(r.URL.Path, "/ticker/price"):
			return reply(200, `{"price":"100"}`)
		}
		t.Errorf("unexpected %s", r.URL.Path)
		return reply(400, "{}")
	})
	return d
}
func ticket(mode, u string) Ticket {
	t := Ticket{Mode: mode, RequestID: requestID(), Universe: u, Symbol: "BTCUSDT", Type: "MARKET", Side: "LONG", Qty: 1, Action: "OPEN"}
	switch u {
	case "margin":
		t.MarginMode = "cross"
	case "options":
		t.Symbol = "BTC-301231-100-C"
		t.Type = "LIMIT"
		t.Price = 100
		t.TIF = "IOC"
	case "coinm":
		t.Symbol = "BTCUSD_PERP"
	}
	return t
}
func mustPlace(t *testing.T, d *Desk, in Ticket) model.Order {
	t.Helper()
	o, err := d.Place(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	return *o
}

func TestTradeReviewUsesObservedPricesAndActualExit(t *testing.T) {
	for _, tc := range []struct {
		name, market, side string
		quotes             []int64
		partial, exit      int64
		source             string
		mfe, mae           float64
	}{
		{"unobserved", "spot", "LONG", nil, 0, 101, "endpoints", 0, 0},
		{"observed flat", "spot", "LONG", []int64{101}, 0, 101, "tracked", 0, 0},
		{"new high on exit", "spot", "LONG", []int64{109, 96}, 0, 115, "tracked", 14, -5},
		{"observed short", "futures", "SHORT", []int64{112, 92}, 0, 95, "tracked", 8, -12},
		{"partial before loss", "spot", "LONG", nil, 111, 96, "tracked", 10, -5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := tradingConfig(t, Paper)
			c.Execution.OrderType, c.Market.Universe = "MARKET", tc.market
			var price atomic.Int64
			price.Store(100)
			if tc.side == "SHORT" {
				price.Store(101)
			}
			d := fakeDesk(t, &c, t.TempDir(), &price)
			var trade model.TradeRecord
			d.emit = func(kind string, v any) {
				if kind == "trade" {
					trade = v.(model.TradeRecord)
				}
			}
			in := ticket(Paper, tc.market)
			in.Side = tc.side
			mustPlace(t, d, in)
			for _, ask := range tc.quotes {
				price.Store(ask)
				d.pollPosition(t.Context(), in.key(), false)
			}
			p := d.Positions()[0]
			req := execution.ExitRequest{Symbol: p.Symbol, EntryClientID: p.EntryClientID, EntryTS: p.EntryTS}
			if tc.partial > 0 {
				price.Store(tc.partial)
				req.Fraction = .5
				if _, _, err := d.ExitPosition(t.Context(), req); err != nil || trade.ExcursionSource != "endpoints" ||
					trade.MfePct != 10 || trade.MaePct != 0 {
					t.Fatal("incorrect partial sale", trade, err)
				}
			}
			price.Store(tc.exit)
			req.Fraction = 1
			if _, _, err := d.ExitPosition(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			if trade.ExcursionSource != tc.source || math.Abs(trade.MfePct-tc.mfe) > 1e-9 || math.Abs(trade.MaePct-tc.mae) > 1e-9 {
				t.Fatal("incorrect recorded excursions", trade)
			}
		})
	}
}

func TestPaperPortfolio(t *testing.T) {
	c := tradingConfig(t, Paper)
	ctx := context.Background()
	dir := t.TempDir()
	var q atomic.Int64
	q.Store(100)
	d := fakeDesk(t, &c, dir, &q)
	for _, u := range []string{"spot", "margin", "futures", "coinm", "options"} {
		in := ticket(Paper, u)
		if o := mustPlace(t, d, in); o.Status != "FILLED" || o.FilledQty != 1 || o.FilledPx != 100 {
			t.Fatal(o)
		}
		if _, err := d.Place(ctx, in); err == nil {
			t.Fatal("duplicate order accepted")
		}
	}
	in := ticket(Paper, "futures")
	in.Side = "SHORT"
	mustPlace(t, d, in)
	in = ticket(Paper, "margin")
	in.MarginMode = "isolated"
	in.Side = "SHORT"
	in.Borrow = true
	mustPlace(t, d, in)
	// Four contracts at 100 plus the option premium of 10 and two shorts at the bid of 99.
	if r := d.RiskSnapshot(); len(r.Positions) != 7 || r.Gross != 608 {
		t.Fatalf("cross-market risk %#v", r)
	}
	if d.x.key != "" || d.x.secret != "" {
		t.Fatal("paper loaded keys")
	}
	d = fakeDesk(t, &c, dir, &q)
	if !d.Halted() {
		t.Fatal("restored positions must reconcile first")
	}
	q.Store(111)
	d.poll(ctx)
	if d.Halted() {
		t.Fatal(d.RiskSnapshot().Locks)
	}
	for _, p := range d.Positions() {
		if p.Universe == "coinm" && math.Abs(p.UnrealizedPnL-10) > 1e-8 {
			t.Fatal(p)
		}
		if p.Universe == "options" && math.Abs(p.UnrealizedPnL-1) > 1e-8 {
			t.Fatal(p)
		}
	}
	if _, _, err := d.ExitPosition(ctx, execution.ExitRequest{Symbol: "BTCUSDT", EntryTS: time.Now(), EntryClientID: "old", Fraction: 1}); err == nil {
		t.Fatal("stale close")
	}
	if n := d.CloseAll(ctx, "test"); n != 7 || len(d.Positions()) != 0 || !d.Halted() {
		t.Fatalf("close all %d %#v", n, d.RiskSnapshot())
	}
	if err := d.Resume("checked"); err != nil {
		t.Fatal(err)
	}
}
func TestPaperLimitsAndTriggers(t *testing.T) {
	c := tradingConfig(t, Paper)
	var q atomic.Int64
	q.Store(100)
	for _, test := range []struct {
		kind, tif        string
		price, qty, want float64
		state            string
	}{
		{"MARKET", "", 0, 3, 3, "FILLED"}, {"LIMIT", "FOK", 100, 3, 0, "EXPIRED"}, {"LIMIT", "IOC", 100, 3, 2, "EXPIRED"},
		{"LIMIT", "GTC", 100, 3, 2, "PARTIALLY_FILLED"}, {"LIMIT", "GTC", 90, 1, 0, "NEW"},
	} {
		d := fakeDesk(t, &c, t.TempDir(), &q)
		in := ticket(Paper, "spot")
		in.Type = test.kind
		in.TIF = test.tif
		in.Price = test.price
		in.Qty = test.qty
		o := mustPlace(t, d, in)
		if o.Status != test.state || o.FilledQty != test.want {
			t.Fatal(o)
		}
		if test.kind == "MARKET" && math.Abs(o.FilledPx-301.0/3) > 1e-9 {
			t.Fatal(o)
		}
		if active(o.Status) {
			if d.RiskSnapshot().Reserved <= 0 {
				t.Fatal("unreserved order")
			}
			if _, err := d.Cancel(context.Background(), Paper, o.ClientID); err != nil {
				t.Fatal(err)
			}
			if len(d.s.Pending) != 0 || d.RiskSnapshot().Reserved != 0 {
				t.Fatal("reservation leak")
			}
			if o.FilledQty > 0 && d.Positions()[0].Qty != o.FilledQty {
				t.Fatal("partial fill lost")
			}
		}
	}
	for _, kind := range []string{"OCO", "STOP", "STOP_LIMIT", "TAKE_PROFIT", "TAKE_PROFIT_LIMIT", "TRAILING_STOP"} {
		q.Store(100)
		d := fakeDesk(t, &c, t.TempDir(), &q)
		in := ticket(Paper, "spot")
		o := mustPlace(t, d, in)
		in.Action = "CLOSE"
		in.RequestID = requestID()
		in.EntryID = o.ClientID
		in.ExpectedQty = o.FilledQty
		in.Type = kind
		in.Trigger = 95
		if strings.HasPrefix(kind, "TAKE") {
			in.Trigger = 106
		}
		if in.limit() {
			in.Price = 89
			in.TIF = "GTC"
		}
		if kind == "TRAILING_STOP" {
			in.Trigger = 0
			in.Trail = 2
		}
		if kind == "OCO" {
			in.Price = 106
		}
		out := mustPlace(t, d, in)
		if out.Status != "WAITING" {
			t.Fatal(out)
		}
		q.Store(93)
		if strings.HasPrefix(kind, "TAKE") {
			q.Store(110)
		}
		d.pollOrder(context.Background(), out.ClientID)
		if len(d.Positions()) != 0 || len(d.s.Pending) != 0 {
			t.Fatalf("unfilled trigger %s %+v", kind, d.View())
		}
	}
}
func TestPaperConvertAndLimits(t *testing.T) {
	c := tradingConfig(t, Paper)
	ctx := context.Background()
	var q atomic.Int64
	q.Store(100)
	d := fakeDesk(t, &c, t.TempDir(), &q)
	quote, err := d.Quote(ctx, Paper, "USDT", "BTC", 50)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.Accept(ctx, Paper, quote.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = d.Accept(ctx, Paper, quote.ID); err == nil {
		t.Fatal("replayed quote")
	}
	if d.s.Assets["BTC"] != 0.4995 || math.Abs(d.Equity()-99999.95) > 1e-6 {
		t.Fatal(d.View())
	}
	d.SetHalted(true, "pause")
	if _, err = d.Quote(ctx, Paper, "USDT", "BTC", 50); err == nil {
		t.Fatal("new risk while paused")
	}
	reverse, err := d.Quote(ctx, Paper, "BTC", "USDT", 0.4995)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.Accept(ctx, Paper, reverse.ID); err != nil || d.s.Assets["BTC"] != 0 {
		t.Fatal(err)
	}
	if err = d.Resume("checked"); err != nil {
		t.Fatal(err)
	}
	in := ticket(Paper, "spot")
	in.Side = "SHORT"
	if _, err = d.Place(ctx, in); err == nil {
		t.Error("short spot")
	}
	in = ticket(Paper, "futures")
	in.Qty = 0.123
	if _, err = d.Place(ctx, in); err == nil {
		t.Error("step size")
	}
	c.Risk.MaxOpenPositions = 1
	var wg sync.WaitGroup
	var count atomic.Int64
	for _, u := range []string{"spot", "margin", "coinm", "futures", "options"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := d.Place(ctx, ticket(Paper, u)); err == nil {
				count.Add(1)
			}
		}()
	}
	wg.Wait()
	if count.Load() != 1 {
		t.Fatal(count.Load())
	}
}
func TestIsolationAndCredentials(t *testing.T) {
	c := tradingConfig(t, Demo)
	ctx := context.Background()
	var q atomic.Int64
	q.Store(100)
	dir := t.TempDir()
	d := fakeDesk(t, &c, dir, &q)
	for _, u := range []string{"spot", "futures", "coinm", "options"} {
		if _, err := d.Book(ctx, u, ticket(Demo, u).Symbol); err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range []string{"margin", "convert"} {
		if _, err := d.x.route(u); err == nil {
			t.Fatal("production fallback")
		}
	}
	if _, err := d.Place(ctx, ticket(Live, "spot")); err == nil {
		t.Fatal("cross-environment request")
	}
	if _, err := d.OpenFromSignalWithSize(ctx, model.Signal{}, 100); err == nil {
		t.Fatal("automatic trading without authorization")
	}
	t.Setenv("BINANCE_DEMO_API_KEY", "rotated")
	if _, err := New(func() config.Config { return c }, dir, nil, nil); err == nil {
		t.Fatal("mismatched account")
	}
	c.Execution.Mode = Live
	c.Binance.LiveTrading = false
	if _, err := newExchange(c); err == nil {
		t.Fatal("no live switch")
	}
	c.Binance.LiveTrading = true
	t.Setenv("BT_CONTROL_TOKEN", "")
	if _, err := newExchange(c); err == nil {
		t.Fatal("no control token")
	}
	c.Execution.Mode = Paper
	c.Binance.LiveTrading = false
	if _, err := New(func() config.Config { return c }, dir, nil, nil); err == nil {
		t.Fatal("mode not pinned")
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "portfolio.json"))
	if strings.Contains(string(raw), "fake-") {
		t.Fatal("credential leak")
	}
}
func TestStartupHonorsExistingLedgers(t *testing.T) {
	root := t.TempDir()
	c := tradingConfig(t, Paper)
	if err := CheckStartup(root, c, true); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(root, "state.json")
	for _, raw := range []string{`{"positions":[{}]}`, `{"pending":{"id":{}}}`, `{"locks":{"manual":"hold"}}`, `{"halted":true}`, `!`} {
		if err := os.WriteFile(oldPath, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if err := CheckStartup(root, c, true); err == nil {
			t.Fatalf("ignored legacy state %s", raw)
		}
	}
	if err := os.WriteFile(oldPath, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "trading", Live)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{"Version":1,"Mode":"live","Open":{"id":{}}}`, `{"Version":1,"Mode":"live","Pending":{"id":{}}}`, `{"Version":1,"Mode":"live","Quotes":{"id":{"status":"UNKNOWN"}}}`} {
		if err := os.WriteFile(filepath.Join(dir, "portfolio.json"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if err := CheckStartup(root, c, true); err == nil {
			t.Fatal("ignored unsettled live book")
		}
	}
}

func TestModeGatesAndKeySeparation(t *testing.T) {
	c := tradingConfig(t, Live)
	if !Enabled(c) {
		t.Fatal("missing live route")
	}
	x, err := newExchange(c)
	if err != nil || x.mode != Live {
		t.Fatal(err)
	}
	t.Setenv("BINANCE_DEMO_API_KEY", "fake-live-key")
	if _, err = newExchange(c); err == nil {
		t.Fatal("shared demo key accepted for live")
	}
	c.Binance.MultiMarket = false
	if Enabled(c) {
		t.Fatal("hijacked legacy account")
	}
	c.Execution.Mode = Demo
	c.Binance.LiveTrading = false
	if _, err = newExchange(c); err == nil {
		t.Fatal("shared live key accepted for demo")
	}
	c.Execution.Mode = Paper
	c.Binance.LiveTrading = true
	if _, err = newExchange(c); err == nil {
		t.Fatal("conflicting live switch")
	}
	c.Execution.Mode = "off"
	if Enabled(c) {
		t.Fatal("off started a trading desk")
	}
}
func signedParams(t *testing.T, r *http.Request, mode string) url.Values {
	t.Helper()
	if r.URL.Scheme != "https" || r.Header.Get("X-MBX-APIKEY") != "fake-"+mode+"-key" {
		t.Error("wrong signing identity")
	}
	if err := r.ParseForm(); err != nil {
		t.Fatal(err)
	}
	p := r.Form
	sig := p.Get("signature")
	p.Del("signature")
	mac := hmac.New(sha256.New, []byte("fake-"+mode+"-secret"))
	mac.Write([]byte(p.Encode()))
	if hex.EncodeToString(mac.Sum(nil)) != sig || p.Get("timestamp") == "" {
		t.Error("invalid signature")
	}
	return p
}
func TestAmbiguousSubmitUsesOriginalIDAfterRestart(t *testing.T) {
	c := tradingConfig(t, Demo)
	ctx := context.Background()
	var q atomic.Int64
	q.Store(100)
	dir := t.TempDir()
	d := fakeDesk(t, &c, dir, &q)
	var activity []model.Activity
	recordDeskActivity(t, d, &activity)
	in := ticket(Demo, "spot")
	id := "bt-" + in.RequestID
	posts := 0
	lookups := 0
	wire := transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "demo-api.binance.com" {
			t.Fatal(r.URL.Host)
		}
		p := signedParams(t, r, Demo)
		if r.URL.Path == "/api/v3/account" {
			return reply(200, `{"canTrade":true,"balances":[{"asset":"USDT","free":"1000"}]}`)
		}
		if r.URL.Path == "/api/v3/myTrades" {
			if p.Get("orderId") != "23" {
				t.Fatal("unexpected trade filter")
			}
			qty := "0.4"
			if lookups >= 4 {
				qty = "0.6"
			}
			return reply(200, fmt.Sprintf(`[{"symbol":"BTCUSDT","orderId":23,"qty":"%s","commission":"0.01","commissionAsset":"BNB"}]`, qty))
		}
		if r.URL.Path != "/api/v3/order" {
			t.Fatal(r.URL.Path)
		}
		if r.Method == "POST" {
			posts++
			if len(activity) != 1 || activity[0].Kind != "order.submitting" || activity[0].ClientID != id {
				t.Fatal("submission was not announced before POST", activity)
			}
			if p.Get("newClientOrderId") != id {
				t.Fatal("missing client id")
			}
			var s state
			raw, _ := os.ReadFile(d.path)
			if json.Unmarshal(raw, &s) != nil || s.Pending[id].Order.Status != "SUBMITTING" {
				t.Fatal("intent not durable")
			}
			return reply(503, "{}")
		}
		lookups++
		if p.Get("origClientOrderId") != id {
			t.Fatal("wrong client id")
		}
		if lookups == 1 {
			return reply(400, `{"code":-2013}`)
		}
		status, amt := "PARTIALLY_FILLED", "0.4"
		if lookups >= 4 {
			status, amt = "CANCELED", "0.6"
		}
		return reply(200, fmt.Sprintf(`{"orderId":23,"symbol":"BTCUSDT","clientOrderId":"%s","side":"BUY","origQty":"1","executedQty":"%s","avgPrice":"100","status":"%s"}`, id, amt, status))
	})
	d.x.private.Transport = wire
	if o, err := d.Place(ctx, in); err == nil || o.Status != "UNKNOWN" || !d.Halted() {
		t.Fatal(o, err)
	}
	d = fakeDesk(t, &c, dir, &q)
	recordDeskActivity(t, d, &activity)
	d.x.private.Transport = wire
	for range 3 {
		if _, err := d.Query(ctx, Demo, id); err != nil {
			t.Fatal(err)
		}
	}
	if posts != 1 || len(d.s.Pending) != 0 || d.Positions()[0].Qty != 0.6 || math.Abs(d.s.Cash-99939.94) > 1e-6 {
		t.Fatal(d.View())
	}
	if _, err := d.Place(ctx, in); err == nil || posts != 1 {
		t.Fatal("submitted duplicate")
	}
	if len(activity) != 5 || activity[1].Kind != "order.unknown" || activity[2].Kind != "order.partial" || activity[2].FilledQty != .4 ||
		activity[3].Kind != "order.partial" || activity[3].FilledQty != .6 || activity[3].Status != "CANCELED" || activity[3].Key == activity[2].Key ||
		activity[4].Kind != "order.cancelled" || activity[4].ClientID != id || activity[4].FilledQty != .6 {
		t.Fatal("recovery repeated or lost a transition", activity)
	}
}
