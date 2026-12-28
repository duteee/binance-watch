package venue

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/network"
)

const (
	testSymbol = "ABCUSDT"
	fakeKey    = "unit-test-fake"
	fakeSecret = "not-a-real-key"
	tx         = "9007199254740993"
	spotRules  = `{"symbols":[{"symbol":"ABCUSDT","baseAsset":"ABC","quoteAsset":"USDT","status":"TRADING","isMarginTradingAllowed":true,"orderTypes":["LIMIT"],"baseAssetPrecision":8,"filters":[{"filterType":"LOT_SIZE","minQty":"0.1","maxQty":"99999","stepSize":"0.1"},{"filterType":"NOTIONAL","minNotional":"5","maxNotional":"555555"},{"filterType":"PRICE_FILTER","minPrice":"0.01","maxPrice":"10000","tickSize":"0.01"}]}]}`
	perpRules  = `{"symbols":[{"symbol":"ABCUSDT","baseAsset":"ABC","quoteAsset":"USDT","marginAsset":"USDT","status":"TRADING","contractType":"PERPETUAL","orderTypes":["LIMIT"],"timeInForce":["IOC"],"filters":[{"filterType":"LOT_SIZE","minQty":"0.01","maxQty":"55555","stepSize":"0.01"},{"filterType":"MIN_NOTIONAL","notional":"10"},{"filterType":"PRICE_FILTER","minPrice":"0.01","maxPrice":"10000","tickSize":"0.01"}]}]}`
)

type roundTrip func(*http.Request) (*http.Response, error)

func (r roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return r(req) }

// Only a loopback server ever receives the test request. Verify both the
// destination originally chosen by the adapter and the exact signed bytes.
func local(t *testing.T, handler http.HandlerFunc) *binance {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
			http.Error(w, "invalid", 400)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/sapi/") || r.Form.Has("signature") {
			if r.Header.Get("X-MBX-APIKEY") != fakeKey {
				t.Errorf("missing test key on %s", r.URL.Path)
			}
		} else if r.Header.Get("X-MBX-APIKEY") != "" {
			t.Error("key on public endpoint")
		}
		signed := !strings.Contains(r.URL.Path, "bookTicker") && !strings.Contains(r.URL.Path, "exchangeInfo") && !strings.HasSuffix(r.URL.Path, "allAssets") && !strings.HasSuffix(r.URL.Path, "allPairs")
		if signed {
			values := r.Form
			signature := values.Get("signature")
			values.Del("signature")
			mac := hmac.New(sha256.New, []byte(fakeSecret))
			mac.Write([]byte(values.Encode()))
			if signature != hex.EncodeToString(mac.Sum(nil)) || values.Get("timestamp") == "" || values.Get("recvWindow") != "5000" {
				t.Errorf("incorrect signature on %s", r.URL.Path)
			}
		}
		if r.Method == "POST" && r.URL.RawQuery != "" {
			t.Error("POST parameters in URL")
		}
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	client := srv.Client()
	return newClient(fakeKey, fakeSecret, roundTrip(func(req *http.Request) (*http.Response, error) {
		expected := marginHost
		if strings.HasPrefix(req.URL.Path, "/fapi/") {
			expected = futuresHost
		}
		if req.URL.Scheme+"://"+req.URL.Host != expected {
			t.Error("wrong origin")
		}
		req = req.Clone(req.Context())
		req.URL.Scheme, req.URL.Host = u.Scheme, u.Host
		return client.Transport.RoundTrip(req)
	}))
}

func marketData(w http.ResponseWriter, r *http.Request, principal, interest, free, qty string) {
	reply := ""
	switch r.URL.Path {
	case "/api/v3/exchangeInfo":
		reply = spotRules
	case "/fapi/v1/exchangeInfo":
		reply = perpRules
	case "/sapi/v1/margin/allAssets":
		reply = `[{"assetName":"ABC","isBorrowable":true,"userMinBorrow":"0.2","userMinRepay":"0"}]`
	case "/sapi/v1/margin/allPairs":
		reply = `[{"symbol":"ABCUSDT","base":"ABC","quote":"USDT","isMarginTrade":true,"isBuyAllowed":true,"isSellAllowed":true}]`
	case "/fapi/v1/commissionRate":
		reply = `{"symbol":"ABCUSDT","takerCommissionRate":"0.0005"}`
	case "/sapi/v1/margin/account":
		liability := "0"
		if principal != "0" {
			liability = "0.001"
		}
		reply = fmt.Sprintf(`{"accountType":"MARGIN_1","created":true,"tradeEnabled":true,"borrowEnabled":true,"totalNetAssetOfBtc":"0.2","totalLiabilityOfBtc":"%s","marginLevel":"4.3","userAssets":[{"asset":"ABC","free":"%s","borrowed":"%s","interest":"%s"},{"asset":"USDT","free":"5000","borrowed":"0","interest":"0"}]}`, liability, free, principal, interest)
	case "/fapi/v3/account":
		reply = fmt.Sprintf(`{"totalMarginBalance":"4800","availableBalance":"3300","positions":[{"symbol":"ABCUSDT","positionSide":"BOTH","positionAmt":"%s"}]}`, qty)
	case "/fapi/v3/positionRisk":
		reply = fmt.Sprintf(`[{"symbol":"ABCUSDT","positionSide":"BOTH","positionAmt":"%s","liquidationPrice":"21.5"}]`, qty)
	case "/fapi/v1/positionSide/dual", "/fapi/v1/multiAssetsMargin":
		reply = `{"dualSidePosition":false,"multiAssetsMargin":false}`
	case "/fapi/v1/openOrders", "/fapi/v1/openAlgoOrders", "/sapi/v1/margin/openOrders":
		reply = "[]"
	case "/api/v3/ticker/bookTicker":
		if r.Form.Get("symbol") == "BTCUSDT" {
			reply = `{"symbol":"BTCUSDT","askPrice":"50001","bidPrice":"50000","askQty":"1","bidQty":"1"}`
		} else {
			reply = `{"symbol":"ABCUSDT","askPrice":"102.01","bidPrice":"102","askQty":"100","bidQty":"101"}`
		}
	case "/fapi/v1/ticker/bookTicker":
		reply = fmt.Sprintf(`{"symbol":"ABCUSDT","askPrice":"100","bidPrice":"99.99","askQty":"80","bidQty":"81","time":%d}`, time.Now().UnixMilli())
	case "/sapi/v1/margin/maxBorrowable":
		reply = `{"amount":"20","borrowLimit":"100"}`
	case "/sapi/v1/margin/next-hourly-interest-rate":
		reply = `[{"asset":"ABC","nextHourlyInterestRate":"0.00001"}]`
	default:
		http.Error(w, "unknown path", 404)
		return
	}
	fmt.Fprint(w, reply)
}

func request(leg Leg, qty, limit float64) Request {
	return Request{ID: "hp-123", Symbol: testSymbol, Leg: leg, Qty: qty, Limit: limit, TimeMS: time.Now().UnixMilli()}
}
func inspect(t *testing.T, b *binance) Snapshot {
	t.Helper()
	s, err := b.Inspect(context.Background(), testSymbol)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPairVenuePrivateProxy(t *testing.T) {
	t.Setenv("BT_PROXY_SCOPE", "all")
	t.Setenv("no_proxy", ".corp.example")
	env := network.ReadEnvironment()
	const address = "socks5://127.0.0.1:1080"
	v, err := NewBinance(fakeKey, fakeSecret, env.Resolve(address, nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, origin := range []string{marginHost, futuresHost} {
		req, _ := http.NewRequest("GET", origin, nil)
		u, err := v.(*binance).client.Transport.(*http.Transport).Proxy(req)
		if err != nil || u == nil || u.String() != address {
			t.Fatalf("pair proxy for %s: %v, %v", origin, u, err)
		}
	}
	if _, err := NewBinance(fakeKey, fakeSecret, env.Resolve(address, []string{".binance.com"})); err == nil {
		t.Fatal("accepted direct connection for pair exit")
	}
}

func TestInspectAndBorrowInAccountUnits(t *testing.T) {
	if _, err := NewBinance("", fakeSecret, network.Policy{}); err == nil {
		t.Fatal("empty key accepted")
	}
	if _, err := NewBinance(fakeKey, fakeSecret, network.Policy{}); err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int32
	b := local(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != debtPath {
			marketData(w, r, "0", "0", "0", "0")
			return
		}
		if r.Form.Get("type") != "BORROW" || r.Form.Get("asset") != "ABC" {
			t.Error("incorrect asset")
		}
		if r.Method == "POST" {
			writes.Add(1)
			if r.Form.Get("isIsolated") != "FALSE" || r.Form.Get("amount") != "2" {
				t.Error("loan format")
			}
			fmt.Fprintf(w, `{"tranId":%s}`, tx)
			return
		}
		if r.Form.Get("txId") != tx {
			t.Error("transaction rounded")
		}
		fmt.Fprintf(w, `{"total":1,"rows":[{"txId":%s,"asset":"ABC","amount":"2.0000","type":"MANUAL","status":"CONFIRMED","timestamp":%d}]}`, tx, time.Now().UnixMilli())
	})
	x := inspect(t, b)
	if x.Debt != 0 || x.PerpQty != 0 || x.Borrowable != 20 || x.BorrowMin != .2 || x.PerpTakerRate == nil || *x.PerpTakerRate != .0005 || x.NextHourlyRate == nil || *x.NextHourlyRate != .00001 ||
		x.SpotStep != .1 || x.SpotMin != 5 || x.PerpMin != 10 || x.AvailableMargin != 5000 || x.AvailablePerp != 3300 || x.MarginEquity != 10000 || x.PerpEquity != 4800 || x.MarginLevel != 0 {
		t.Fatalf("snapshot %+v", x)
	}
	req := request(Borrow, 2, 0)
	f, err := b.Submit(context.Background(), req)
	if err != nil || f.ID != tx || f.Qty != 2 {
		t.Fatal(err, f)
	}
	if _, err = b.Submit(context.Background(), req); err == nil || writes.Load() != 1 {
		t.Fatal("snapshot accepted twice")
	}
}

func TestDebtAndRepaymentRequireConfirmedTransaction(t *testing.T) {
	var queries atomic.Int32
	b := local(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != debtPath {
			marketData(w, r, "0.2", "0.1", "0.3", "0")
			return
		}
		if r.Method == "POST" {
			if r.Form.Get("amount") != "0.3" || r.Form.Get("type") != "REPAY" {
				t.Error("repay quantity changed")
			}
			fmt.Fprint(w, `{"tranId":88}`)
			return
		}
		phase := queries.Add(1)
		status := "CONFIRMED"
		if phase == 1 {
			status = "PENDING"
		}
		amount := "0.3"
		if phase == 2 {
			amount = "0.2"
		}
		fmt.Fprintf(w, `{"total":1,"rows":[{"txId":88,"asset":"ABC","amount":"%s","type":"MANUAL","status":"%s","timestamp":%d}]}`, amount, status, time.Now().UnixMilli())
	})
	x := inspect(t, b)
	if x.Debt != .3 || x.DebtPrincipal != .2 || x.MarginLevel != 4.3 || x.FreeBase != .3 {
		t.Fatal(x)
	}
	r := request(Repay, .3, 0)
	ctx := context.Background()
	f, err := b.Submit(ctx, r)
	if !errors.Is(err, ErrUnknown) || f.ID != "88" || f.Qty != 0 {
		t.Fatal(err, f)
	}
	if _, err = b.Query(ctx, r); !errors.Is(err, ErrUnknown) || queries.Load() != 1 {
		t.Fatal("guessed transfer by balance")
	}
	r.TxID = f.ID
	if _, err = b.Query(ctx, r); !errors.Is(err, ErrUnknown) {
		t.Fatal("accepted different amount")
	}
	f, err = b.Query(ctx, r)
	if err != nil || f.Qty != .3 {
		t.Fatal(f, err)
	}
}

func TestTerminalPartialFuturesAndFeesByAsset(t *testing.T) {
	var posts atomic.Int32
	b := local(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fapi/v1/order":
			if r.Method == "POST" {
				posts.Add(1)
				if r.Form.Get("reduceOnly") != "true" || r.Form.Get("side") != "SELL" || r.Form.Get("positionSide") != "BOTH" || r.Form.Get("newOrderRespType") != "RESULT" || r.Form.Get("timeInForce") != "IOC" {
					t.Error("unsafe close")
				}
				fmt.Fprint(w, `{"status":"NEW","executedQty":"0"}`)
				return
			}
			if r.Form.Get("origClientOrderId") != "hp-123" {
				t.Error("lookup changed id")
			}
			fmt.Fprint(w, `{"orderId":27,"symbol":"ABCUSDT","clientOrderId":"hp-123","positionSide":"BOTH","type":"LIMIT","side":"SELL","reduceOnly":true,"timeInForce":"IOC","price":"99","origQty":"2","status":"EXPIRED","executedQty":"0.5","cumQuote":"49.80"}`)
		case "/fapi/v1/userTrades":
			if r.Form.Get("orderId") != "27" {
				t.Error("not a scoped fee lookup")
			}
			fmt.Fprint(w, `[{"id":1,"symbol":"ABCUSDT","orderId":27,"price":"99","qty":"0.2","commission":"0.01","commissionAsset":"USDT"},{"id":2,"symbol":"ABCUSDT","orderId":27,"price":"100","qty":"0.3","commission":"0.002","commissionAsset":"BNB"}]`)
		default:
			marketData(w, r, "2", "0.001", "0", "2")
		}
	})
	s := inspect(t, b)
	if s.LiquidationPrice != 21.5 || s.PerpQty != 2 {
		t.Fatal(s)
	}
	r := request(PerpSell, 2, 99)
	ctx := context.Background()
	if _, err := b.Submit(ctx, r); !errors.Is(err, ErrUnknown) {
		t.Fatal(err)
	}
	f, err := b.Query(ctx, r)
	if err != nil || f.Qty != .5 || f.Price != 99.6 || f.Fees["USDT"] != .01 || f.Fees["BNB"] != .002 || f.FeeAsset != "" || !f.FeesKnown || posts.Load() != 1 {
		t.Fatal(f, err)
	}
}

func TestMarginOrderNoAutomaticLoanAndWeightedAverage(t *testing.T) {
	for _, leg := range []Leg{MarginSell, MarginBuy} {
		t.Run(string(leg), func(t *testing.T) {
			b := local(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/sapi/v1/margin/order" {
					marketData(w, r, "2", "0", "2", "0")
					return
				}
				if r.Method != "POST" || r.Form.Get("isIsolated") != "FALSE" || r.Form.Get("newOrderRespType") != "FULL" || r.Form.Get("sideEffectType") != "NO_SIDE_EFFECT" || r.Form.Get("autoRepayAtCancel") != "false" ||
					r.Form.Get("timeInForce") != "IOC" || r.Form.Get("type") != "LIMIT" || r.Form.Get("side") != side(leg) {
					t.Error("wrong margin order parameters")
				}
				fmt.Fprintf(w, `{"orderId":290,"symbol":"ABCUSDT","clientOrderId":"hp-123","type":"LIMIT","side":"%s","timeInForce":"IOC","price":"%s","origQty":"2","status":"FILLED","executedQty":"2","fills":[{"price":"102","qty":"0.5","commission":"0.001","commissionAsset":"ABC"},{"price":"102.1","qty":"1.5","commission":"0.003","commissionAsset":"ABC"}]}`, side(leg), r.Form.Get("price"))
			})
			inspect(t, b)
			l := 101.99
			if leg == MarginBuy {
				l = 102.1
			}
			f, err := b.Submit(context.Background(), request(leg, 2, l))
			if err != nil || !same(f.Price, 102.075) || f.Fee != .004 || f.FeeAsset != "ABC" || !f.FeesKnown {
				t.Fatal(f, err)
			}
		})
	}
}
