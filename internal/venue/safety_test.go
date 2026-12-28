package venue

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSnapshotRejectsStaleOrIndeterminateAccounts(t *testing.T) {
	cases := []struct{ name, path, payload string }{
		{"dual", "/fapi/v1/positionSide/dual", `{"dualSidePosition":true}`},
		{"unknown-assets", "/fapi/v1/multiAssetsMargin", `{}`},
		{"unreadable-contract-account", "/fapi/v3/account", `{"totalMarginBalance":"5","positions":[]}`},
		{"inconsistent-exposure", "/fapi/v3/positionRisk", `[{"symbol":"ABCUSDT","positionSide":"BOTH","positionAmt":"1","liquidationPrice":"1"}]`},
		{"null-orders", "/fapi/v1/openAlgoOrders", "null"},
		{"incomplete-margin", "/sapi/v1/margin/account", `{"accountType":"MARGIN_1","created":true,"tradeEnabled":true,"borrowEnabled":true,"totalNetAssetOfBtc":"0.2","totalLiabilityOfBtc":"0.001","marginLevel":"4.3","userAssets":[{"asset":"USDT","borrowed":"0","free":"1","interest":"0"}]}`},
		{"bad-book", "/api/v3/ticker/bookTicker", `{"symbol":"ABCUSDT","askPrice":"NaN","bidPrice":"1.1","askQty":"1","bidQty":"1"}`},
		{"stale-book", "/fapi/v1/ticker/bookTicker", `{"symbol":"ABCUSDT","askPrice":"102","bidPrice":"101","askQty":"10","bidQty":"10","time":1}`},
		{"wrong-asset", "/api/v3/exchangeInfo", strings.Replace(spotRules, `"baseAsset":"ABC"`, `"baseAsset":"1000ABC"`, 1)},
		{"missing-tick", "/fapi/v1/exchangeInfo", strings.Replace(perpRules, `"tickSize":"0.01"`, `"tickSize":"0"`, 1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := local(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == tc.path {
					fmt.Fprint(w, tc.payload)
					return
				}
				if r.Method != "GET" {
					t.Error("write after failed inspection")
				}
				marketData(w, r, "0", "0", "0", "0")
			})
			ctx := context.Background()
			if _, err := b.Inspect(ctx, testSymbol); err == nil {
				t.Fatal("accepted invalid snapshot")
			}
			if _, err := b.Submit(ctx, request(Borrow, 1, 0)); err == nil {
				t.Fatal("unverified snapshot allowed")
			}
		})
	}
}

func TestOtherLiabilitiesAndPendingOrders(t *testing.T) {
	b := local(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fapi/v3/account":
			fmt.Fprint(w, `{"totalMarginBalance":"100","availableBalance":"100","positions":[{"symbol":"ETHUSDT","positionSide":"BOTH","positionAmt":"-2"}]}`)
		case "/fapi/v3/positionRisk":
			fmt.Fprint(w, `[{"symbol":"ETHUSDT","positionSide":"BOTH","positionAmt":"-2","liquidationPrice":"3000"}]`)
		case "/sapi/v1/margin/account":
			fmt.Fprint(w, `{"accountType":"MARGIN_1","created":true,"tradeEnabled":true,"borrowEnabled":true,"totalNetAssetOfBtc":"0.2","totalLiabilityOfBtc":"0.001","marginLevel":"4.3","userAssets":[{"asset":"USDT","borrowed":"0","free":"1000","interest":"0"},{"asset":"ETH","borrowed":"0.5","free":"0","interest":"0.001"}]}`)
		case "/fapi/v1/openAlgoOrders":
			fmt.Fprint(w, `[{"symbol":"ABCUSDT"},{"symbol":"ETHUSDT"}]`)
		case "/fapi/v1/openOrders":
			fmt.Fprint(w, `[{"symbol":"ABCUSDT"}]`)
		case "/sapi/v1/margin/openOrders":
			fmt.Fprint(w, `[{"symbol":"ABCUSDT"},{"symbol":"BTCUSDT"}]`)
		default:
			marketData(w, r, "0", "0", "0", "0")
		}
	})
	s := inspect(t, b)
	if s.OtherPositions["ETHUSDT"] != -2 || s.OtherDebts["ETH"] != .501 || s.OtherOrderCount != 2 || s.PerpOpenOrders != 2 || s.MarginOpenOrders != 1 {
		t.Fatal(s)
	}
	if _, err := b.Submit(context.Background(), request(Borrow, 1, 0)); err == nil {
		t.Fatal("ignored pending orders")
	}
}

func TestOnceOnlyAndNoImplicitSizeChange(t *testing.T) {
	var posts atomic.Int32
	b := local(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fapi/v1/order":
			if r.Method == "POST" {
				posts.Add(1)
				if r.Form.Get("reduceOnly") != "" || r.Form.Get("side") != "BUY" || r.Form.Get("quantity") != "0.3" {
					t.Error("invalid hedge")
				}
			}
			fmt.Fprint(w, `{"symbol":"ABCUSDT","clientOrderId":"hp-123","orderId":42,"origQty":"0.3","executedQty":"0.3","type":"LIMIT","timeInForce":"IOC","side":"BUY","avgPrice":"100","price":"100","reduceOnly":false,"status":"FILLED"}`)
		case "/fapi/v1/userTrades":
			http.Error(w, "fee endpoint unavailable", 500)
		default:
			marketData(w, r, "0.3", "0", "0", "0")
		}
	})
	ctx := context.Background()
	for _, r := range []Request{request(PerpBuy, 0.3, 100.001), request(PerpBuy, 0.31, 100), request(PerpBuy, 0.3, 99.99), request(PerpBuy, math.NaN(), 100), request(Repay, .3, 0)} {
		inspect(t, b)
		if _, err := b.Submit(ctx, r); err == nil || errors.Is(err, ErrUnknown) {
			t.Fatal("expected presubmit rejection")
		}
	}
	if posts.Load() != 0 {
		t.Fatal("invalid request dispatched")
	}
	inspect(t, b)
	r := request(PerpBuy, .3, 100)
	var wg sync.WaitGroup
	var confirms atomic.Int32
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f, err := b.Submit(ctx, r)
			if err == nil {
				confirms.Add(1)
				if f.FeesKnown || f.Qty != .3 || f.Price != 100 {
					t.Error("incorrect treatment of missing fees", f)
				}
			}
		}()
	}
	wg.Wait()
	if posts.Load() != 1 || confirms.Load() != 1 {
		t.Fatal("preflight reused")
	}
}

func TestInvalidResponseNeverUnlocksUnknown(t *testing.T) {
	ctx := context.Background()
	r := request(PerpBuy, .3, 100)
	b := local(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "not found", 404) })
	for _, o := range []order{
		{ClientOrderID: "other"},
		{Status: "PARTIALLY_FILLED"},
		{Status: "FILLED", ExecutedQty: "0.30001"},
		{Status: "FILLED", ExecutedQty: ".3", AvgPrice: "101"},
		{Status: "FILLED", ExecutedQty: ".3", AvgPrice: "100", CumQuote: "27"},
		{Status: "FILLED", ExecutedQty: ".3", AvgPrice: "100", Fills: []fill{{Qty: ".3", Price: "99"}}},
		{Status: "FILLED", ExecutedQty: ".3", AvgPrice: "100", Fills: []fill{{Qty: ".2", Price: "100"}}},
		{Status: "FILLED", ExecutedQty: "0"},
		{Status: "EXPIRED", ExecutedQty: "0", CumQuote: "10"},
		{Status: "CANCELED", ExecutedQty: "0", Fills: []fill{{Price: "99", Qty: "0.1"}}},
	} {
		if o.ClientOrderID == "" {
			o.ClientOrderID = r.ID
		}
		o.Symbol = r.Symbol
		o.OrderID = "1"
		o.Side = "BUY"
		o.TimeInForce = "IOC"
		o.Type = "LIMIT"
		o.ReduceOnly = new(bool)
		o.OrigQty = "0.3"
		o.Price = "100"
		if _, e := b.settlement(ctx, r, o); !errors.Is(e, ErrUnknown) {
			t.Fatalf("accepted %+v", o)
		}
	}
	if _, e := b.Query(ctx, r); !errors.Is(e, ErrUnknown) {
		t.Fatal("lookup failure treated as rejection")
	}
	r.ID = "unsafe&symbol=BTCUSDT"
	if _, e := b.Query(ctx, r); !errors.Is(e, ErrUnknown) {
		t.Fatal("invalid lookup resolved")
	}
}

func TestRESTErrorClassificationAndRedaction(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		status  int
		body    string
		unknown bool
	}{
		{400, `{"code":-3045}`, false},
		{400, `{"code":-2010}`, true},
		{400, `{"code":-1007}`, true},
		{503, `{"code":-2019}`, true},
		{200, `{"tranId":`, true},
		{302, "moved", true},
		{429, `{"code":-1003}`, true},
	} {
		var hits atomic.Int32
		b := local(t, func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Location", "https://elsewhere.invalid/")
			w.WriteHeader(tc.status)
			fmt.Fprint(w, tc.body)
		})
		err := b.post(ctx, debtPath, url.Values{}, new(any))
		if err == nil || errors.Is(err, ErrUnknown) != tc.unknown || hits.Load() != 1 {
			t.Fatal(tc, err, hits.Load())
		}
		if tc.status == 429 {
			_ = b.get(ctx, debtPath, nil, new(any))
			if hits.Load() != 1 {
				t.Fatal("no cooldown")
			}
		}
	}
	b := newClient(fakeKey, fakeSecret, roundTrip(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("%v %s %s", r.URL, fakeKey, fakeSecret)
	}))
	err := b.get(ctx, debtPath, nil, new(any))
	if err == nil || strings.Contains(err.Error(), "signature") || strings.Contains(err.Error(), fakeKey) || strings.Contains(err.Error(), fakeSecret) {
		t.Fatal("credential exposure")
	}
}

func TestAccountSweepCannotReuseApproval(t *testing.T) {
	var reads atomic.Int32
	b := local(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("write after expiry")
		}
		if r.URL.Path == "/fapi/v3/account" {
			reads.Add(1)
		}
		marketData(w, r, "0", "0", "0", "0")
	})
	ctx := context.Background()
	inspect(t, b)
	first := b.batch
	first.started = time.Now()
	next, err := b.accounts(ctx, "OTHERUSDT")
	if err != nil || first != next || reads.Load() != 1 {
		t.Fatal("global reads not coalesced")
	}
	inspect(t, b)
	if b.batch == first || reads.Load() != 2 {
		t.Fatal("same symbol served stale account data")
	}
	b.check.checked = time.Now().Add(-10 * time.Second)
	if _, err := b.Submit(ctx, request(Borrow, 1, 0)); err == nil || b.batch != nil {
		t.Fatal("stale preflight permitted")
	}
	inspect(t, b)
	if _, err := b.Query(ctx, request(Borrow, 1, 0)); !errors.Is(err, ErrUnknown) || b.batch != nil || b.check.snap.Symbol != "" {
		t.Fatal("lookup did not revoke approval")
	}
}

func TestLostLoanAckAndMissingRates(t *testing.T) {
	var noRate atomic.Bool
	var posts atomic.Int32
	b := local(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/sapi/v1/margin/next-hourly-interest-rate" && noRate.Load() {
			http.Error(w, "no lending info", 503)
			return
		}
		if r.Method == "POST" {
			posts.Add(1)
			http.Error(w, "unknown", 504)
			return
		}
		if r.URL.Path == debtPath {
			t.Error("no query without exchange id")
		}
		marketData(w, r, "0", "0", "0", "0")
	})
	ctx := context.Background()
	inspect(t, b)
	r := request(Borrow, 1, 0)
	if _, err := b.Submit(ctx, r); !errors.Is(err, ErrUnknown) {
		t.Fatal("lost loan not locked", err)
	}
	if _, err := b.Query(ctx, r); !errors.Is(err, ErrUnknown) {
		t.Fatal("guessed loan", err)
	}
	noRate.Store(true)
	x := inspect(t, b)
	if x.BorrowIssue == "" || x.Borrowable > 0 {
		t.Fatal("missing lending rate accepted")
	}
	if _, err := b.Submit(ctx, request(Borrow, 1, 0)); err == nil || posts.Load() != 1 {
		t.Fatal("borrowed with unknown rates")
	}
	if _, err := b.Inspect(ctx, "abcUSDT"); err == nil {
		t.Fatal("invalid symbol")
	}
	if !signedFresh(time.Now().UnixMilli()) || signedFresh(time.Now().Add(-time.Minute).UnixMilli()) {
		t.Fatal("freshness fence")
	}
}
