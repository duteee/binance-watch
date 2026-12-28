package trading

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/model"
	"binance-trader/internal/store"
)

type brokenAdAudit struct {
	store.Store
	store.AuditStore
}

func (brokenAdAudit) AppendAudit(model.AuditEvent) error { return errors.New("audit offline") }

func TestPaperExpiryDoesNotDependOnHistory(t *testing.T) {
	c := tradingConfig(t, Paper)
	d := fakeDesk(t, &c, t.TempDir(), new(atomic.Int64))
	var activity []model.Activity
	recordDeskActivity(t, d, &activity)
	ctx := context.Background()
	place := P2PRequest{Mode: Paper, Action: "PLACE", RequestID: requestID(), Asset: "USDT", Fiat: "CNY", Side: "BUY", Amount: 10, Price: 7.02, ID: "sim-buy"}
	if _, err := d.P2P(ctx, place); err != nil {
		t.Fatal(err)
	}
	d.s.P2P.active().Deadline = time.Now().UnixMilli() - 1
	if _, err := d.P2P(ctx, P2PRequest{Mode: Paper, Action: "HISTORY"}); err != nil || d.s.P2P.active() == nil {
		t.Fatal("read changed escrow", err)
	}
	d.poll(ctx)
	if d.s.P2P.active() != nil || d.s.P2P.Yuan != 1000000 || d.s.P2P.Orders[0].Status != "EXPIRED" {
		t.Fatal("worker failed to release expired escrow")
	}
	d.poll(ctx)
	if len(activity) != 2 || activity[0].Status != "UNPAID" || activity[1].Status != "EXPIRED" || activity[1].Side != "BUY" ||
		activity[1].Symbol != "USDT/CNY" || activity[1].Mode != Paper || activity[1].Kind != "trade.p2p" || activity[1].Qty != place.Amount {
		t.Fatal(activity)
	}
	// A second order may be placed in the same request that expires the first.
	place.RequestID = requestID()
	if _, err := d.P2P(ctx, place); err != nil {
		t.Fatal(err)
	}
	d.s.P2P.active().Deadline = time.Now().UnixMilli() - 1
	place.RequestID = requestID()
	place.Page = 2
	if _, err := d.P2P(ctx, place); err != nil {
		t.Fatal(err)
	}
	if len(activity) != 5 || activity[3].Status != "EXPIRED" || activity[4].Status != "UNPAID" || activity[3].Key == activity[1].Key {
		t.Fatal(activity)
	}
}

func TestP2PEscrowLifecycle(t *testing.T) {
	c := tradingConfig(t, Paper)
	dir := t.TempDir()
	var px atomic.Int64
	d := fakeDesk(t, &c, dir, &px)
	ctx := context.Background()
	cmd := func(action, id string, fail bool) P2PResult {
		t.Helper()
		r, e := d.P2P(ctx, P2PRequest{Mode: Paper, Action: action, ID: id})
		if (e != nil) != fail {
			t.Fatalf("%s %s: %v", action, id, e)
		}
		return r
	}
	if out := cmd("HISTORY", "", false); out.Wallet["CNY"] != 10000 || out.Wallet["USDT"] != 100 {
		t.Fatal(out)
	}
	place := P2PRequest{Mode: Paper, Action: "PLACE", RequestID: requestID(), Asset: "USDT", Fiat: "CNY", Side: "BUY", Amount: 10, Price: 7.02, ID: "sim-buy"}
	buy, err := d.P2P(ctx, place)
	if err != nil || buy.Locked["CNY"] != 70.2 || buy.Wallet["CNY"] != 9929.8 {
		t.Fatal(buy, err)
	}
	cmd("RELEASE", place.RequestID, true)
	cmd("PAY", place.RequestID, false)
	cmd("CANCEL", place.RequestID, true)
	path := d.path
	d.path = filepath.Join(t.TempDir(), "missing", "portfolio.json")
	cmd("RELEASE", place.RequestID, true)
	if d.s.P2P.Coins != 1000000 || d.s.P2P.active() == nil || d.s.P2P.active().Status != "PAID" {
		t.Fatal("released simulated funds after a failed save")
	}
	d.path = path
	d = fakeDesk(t, &c, dir, &px)
	d.expireP2P(time.Now().Add(time.Hour).UnixMilli())
	done := cmd("RELEASE", place.RequestID, false)
	if done.Wallet["USDT"] != 110 || len(done.Locked) > 0 || d.Cash() != c.Risk.CapitalUSDT {
		t.Fatal(done)
	}
	cmd("RELEASE", place.RequestID, true)
	if _, e := d.P2P(ctx, place); e == nil {
		t.Fatal("replayed buy")
	}
	place.Side = "SELL"
	place.ID = "sim-sell"
	place.Price = 6.98
	for _, act := range []string{"CANCEL", "TIMEOUT", "COMPLETE"} {
		place.RequestID = requestID()
		r, e := d.P2P(ctx, place)
		if e != nil || r.Locked["USDT"] != 10 || r.Wallet["USDT"] != 100 {
			t.Fatal(r, e)
		}
		switch act {
		case "CANCEL":
			cmd("CANCEL", place.RequestID, false)
		case "TIMEOUT":
			d.expireP2P(time.Now().Add(time.Hour).UnixMilli())
			cmd("PAY", place.RequestID, true)
		case "COMPLETE":
			cmd("PAY", place.RequestID, false)
			r = cmd("RELEASE", place.RequestID, false)
			if r.Wallet["USDT"] != 100 || r.Wallet["CNY"] != 9999.6 {
				t.Fatal(r)
			}
		}
	}
	if d.Cash() != c.Risk.CapitalUSDT {
		t.Fatal("P2P changed trading capital")
	}
}
func c2cSignature(t *testing.T, r *http.Request) string {
	t.Helper()
	raw, sig, ok := strings.Cut(r.URL.RawQuery, "&signature=")
	mac := hmac.New(sha256.New, []byte("fake-live-secret"))
	mac.Write([]byte(raw))
	if !ok || sig != hex.EncodeToString(mac.Sum(nil)) || r.URL.Host != "api.binance.com" || r.Header.Get("X-MBX-APIKEY") != "fake-live-key" || !strings.Contains(raw, "timestamp=") {
		t.Fatal("invalid C2C signature")
	}
	if r.Method == "GET" {
		return ""
	}
	if r.Header.Get("Content-Type") != "application/json" {
		t.Fatal("missing JSON body")
	}
	b, _ := io.ReadAll(r.Body)
	if !json.Valid(b) {
		t.Fatal("invalid body")
	}
	return string(b)
}
func TestC2CAuthenticatedReadAndMerchant(t *testing.T) {
	c := tradingConfig(t, Live)
	t.Setenv("BT_P2P_AGENT", "1")
	t.Setenv("BT_P2P_MERCHANT", "1")
	dir := t.TempDir()
	var px atomic.Int64
	d := fakeDesk(t, &c, dir, &px)
	var activity []model.Activity
	recordDeskActivity(t, d, &activity)
	posts := 0
	updates := 0
	wire := transport(func(r *http.Request) (*http.Response, error) {
		body := c2cSignature(t, r)
		switch r.URL.Path {
		case "/sapi/v1/c2c/orderMatch/listUserOrderHistory":
			if r.Method != "GET" || r.URL.Query().Get("page") != "1" {
				t.Fatal(r.Method)
			}
			return reply(200, `{"success":true,"code":"000000","data":[{"orderNumber":"99999999999999999999","tradeType":"BUY","asset":"USDT","fiat":"CNY","amount":"10","unitPrice":"7","totalPrice":"70","orderStatus":"COMPLETED","counterPartNickName":"private"}],"total":1}`)
		case c2cAgent + "orderMatch/listOrders":
			return reply(200, `{"code":"000000","data":[{"orderNumber":"234","tradeType":"SELL","amount":10,"asset":"USDT","fiat":"CNY","orderStatus":2,"confirmPayEndTime":1234}]}`)
		case c2cAgent + "orderMatch/getUserOrderDetail":
			return reply(200, `{"code":"000000","data":{"orderNumber":"235","tradeType":"BUY","amount":10,"asset":"USDT","fiatUnit":"CNY","orderStatus":7,"sellerNickname":"private"}}`)
		case c2cAgent + "ads/search":
			if !strings.Contains(body, `"tradeType":"BUY"`) {
				t.Fatal(body)
			}
			return reply(200, `{"code":"000000","data":[{"adv":{"advNo":"565","asset":"USDT","fiatUnit":"CNY","tradeType":"SELL","price":"7","tradeMethods":[{"tradeMethodName":"card"}]},"advertiser":{"nickName":"private"}}]}`)
		case c2cAgent + "ads/getPayMethodByUserId":
			return reply(200, `{"code":"000000","data":[{"payId":887,"identifier":"BANK","tradeMethodName":"Bank","card":"private"}]}`)
		case c2cAgent + "ads/post":
			if !strings.Contains(body, `"payId":887`) || !strings.Contains(body, `"onlineNow":false`) {
				t.Fatal(body)
			}
			posts++
			return reply(503, "{}")
		case c2cAgent + "ads/listWithPagination":
			return reply(200, `{"code":"000000","data":[{"advNo":"567","priceType":1,"advStatus":3,"price":"7","asset":"USDT","tradeType":"SELL","fiatUnit":"CNY","surplusAmount":"10","tradableQuantity":"0","minSingleTransAmount":"1","maxSingleTransAmount":"70","tradeMethods":[{"identifier":"BANK","tradeMethodName":"Bank","payId":1234567890123456789}]}]}`)
		case c2cAgent + "ads/getDetailByNo":
			if r.URL.Query().Get("advNo") != "567" {
				t.Fatal("missing original ad number")
			}
			return reply(200, `{"code":"000000","data":{"advNo":"567","priceType":1,"advStatus":3,"price":"7","asset":"USDT","tradeType":"SELL","fiatUnit":"CNY","initAmount":"10","surplusAmount":"10","minSingleTransAmount":"1","maxSingleTransAmount":"70","tradeMethods":[{"identifier":"BANK","tradeMethodName":"Bank","payId":1234567890123456789}],"remarks":"private"}}`)
		case c2cAgent + "ads/update":
			for _, piece := range []string{`"advStatus":3`, `"price":7.15`, `"payId":1234567890123456789`, `"remarks":"private"`, `"tradeType":"1"`} {
				if !strings.Contains(body, piece) {
					t.Fatal("lost ad field", piece)
				}
			}
			updates++
			return reply(200, `{"code":"000000","data":true}`)
		case c2cAgent + "ads/updateStatus":
			if !strings.Contains(body, `"advStatus":1`) {
				t.Fatal(body)
			}
			return reply(200, `{"code":"000000","data":{"status":true,"failList":[]}}`)
		}
		t.Fatal(r.URL.Path)
		return nil, nil
	})
	d.x.private.Transport = wire
	ctx := context.Background()
	req := P2PRequest{Mode: Live, Side: "BUY", Asset: "USDT", Fiat: "CNY", RequestID: requestID()}
	run := func(action string, fail bool) P2PResult {
		t.Helper()
		req.Action = action
		result, err := d.P2P(ctx, req)
		if (err != nil) != fail {
			t.Fatalf("%s: %v", action, err)
		}
		raw, _ := json.Marshal(result)
		if strings.Contains(string(raw), "private") {
			t.Fatal("private fields exposed")
		}
		return result
	}
	for _, v := range []string{"PLACE", "PAY", "RELEASE", "CANCEL"} {
		run(v, true)
	}
	active := run("ORDERS", false).Orders[0]
	if run("HISTORY", false).Orders[0].ID != "99999999999999999999" || active.Status != "PAID" || active.Deadline != 1234 {
		t.Fatal("incorrect history")
	}
	req.ID = "235"
	if run("DETAIL", false).Orders[0].Status != "SYSTEM_CANCELED" {
		t.Fatal("misread status")
	}
	req.ID = ""
	if run("SEARCH", false).Ads[0].ID != "565" {
		t.Fatal("missing ad")
	}
	req.Side = "SELL"
	req.Method = run("METHODS", false).Methods[0].ID
	req.Amount, req.Price, req.Minimum, req.Maximum = 10, 7, 1, 70
	run("CREATE_AD", true)
	req.Confirm = "live-CREATE_AD"
	run("CREATE_AD", true)
	if !d.Halted() || posts != 1 {
		t.Fatal("ambiguous ad not fenced")
	}
	if len(activity) != 2 || activity[0].Status != "P2P_REQUEST" || activity[1].Status != "UNKNOWN" {
		t.Fatal("unexpected ad action or missing ambiguity", activity)
	}
	d = fakeDesk(t, &c, dir, &px)
	recordDeskActivity(t, d, &activity)
	d.x.private.Transport = wire
	run("CREATE_AD", true)
	req.ID = d.View().P2PUnknown
	req.Confirm = "live-REVIEW"
	run("REVIEW", true)
	run("MY_ADS", false)
	run("REVIEW", false)
	req.Confirm = "live-CREATE_AD"
	run("CREATE_AD", true)
	if posts != 1 || d.Halted() {
		t.Fatal("replayed after restart")
	}
	req.ID = "567"
	req.Confirm = "live-REPRICE"
	req.NewPrice = 7.15
	req.RequestID = requestID()
	run("REPRICE", true)
	req.Methods = []string{"Bank"}
	run("REPRICE", true)
	req.MethodIDs = []string{"DIFFERENT"}
	run("REPRICE", true)
	req.MethodIDs = run("MY_ADS", false).Ads[0].MethodIDs
	run("REPRICE", false)
	run("REPRICE", true)
	if updates != 1 {
		t.Fatal("wrong number of ad edits")
	}
	req.Confirm = "live-ONLINE"
	req.RequestID = requestID()
	req.Price = 6.1
	run("ONLINE", true)
	req.Price = 7
	methodIDs := req.MethodIDs
	req.MethodIDs = []string{"BANK"}
	run("ONLINE", true)
	req.MethodIDs = methodIDs
	run("ONLINE", false)
	d.st = brokenAdAudit{}
	req.RequestID = requestID()
	d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "updateStatus") {
			t.Fatal("attempted to publish with a failed audit log")
		}
		return wire(r)
	})
	run("ONLINE", true)
	if !d.Halted() || d.View().P2PUnknown == "" {
		t.Fatal("lost ad intent after audit failure")
	}
	if len(activity) != 7 || activity[2].Status != "P2P_REVIEW" || activity[3].Status != "P2P_REQUEST" ||
		activity[4].Status != "P2P_RESULT" || activity[4].Price != 7.15 || activity[5].Status != "P2P_REQUEST" || activity[6].Status != "P2P_RESULT" {
		t.Fatal(activity)
	}
	raw, _ := json.Marshal(activity)
	if strings.Contains(string(raw), "private") || strings.Contains(string(raw), "1234567890123456789") || strings.Contains(string(raw), "Bank") {
		t.Fatal("sensitive merchant information in activity")
	}
	t.Setenv("BT_P2P_AGENT", "")
	d = fakeDesk(t, &c, dir, &px)
	run("SEARCH", true)
	run("ONLINE", true)
	c = tradingConfig(t, Demo)
	d = fakeDesk(t, &c, t.TempDir(), &px)
	if err := d.x.get(ctx, "spot", c2cAgent+"ads/search", url.Values{}, nil); err == nil {
		t.Fatal("demo made C2C request")
	}
}
func TestAdNeedsStableMethodIdentity(t *testing.T) {
	q := P2PRequest{ID: "42", Asset: "USDT", Fiat: "CNY", Price: 7, Amount: 10, Minimum: 1, Maximum: 70, Side: "SELL"}
	ad := P2PAd{ID: "42", Asset: q.Asset, Fiat: q.Fiat, Price: 7, Available: 10, Minimum: 1, Maximum: 70, Fixed: true, Status: 3, Side: q.Side}
	if q.matchesOffline(ad) {
		t.Fatal("empty methods accepted")
	}
	q.Methods = []string{"Bank"}
	ad.Methods = q.Methods
	q.MethodIDs = []string{"BANK1"}
	ad.MethodIDs = []string{"BANK2"}
	if q.matchesOffline(ad) {
		t.Fatal("same name but different channel")
	}
	ad.MethodIDs = q.MethodIDs
	if !q.matchesOffline(ad) {
		t.Fatal("identical ad rejected")
	}
}

func TestOfflineAdNoticeUsesAccountAdOnly(t *testing.T) {
	c := tradingConfig(t, Live)
	t.Setenv("BT_P2P_AGENT", "1")
	t.Setenv("BT_P2P_MERCHANT", "1")
	d := fakeDesk(t, &c, t.TempDir(), new(atomic.Int64))
	var got []model.Activity
	recordDeskActivity(t, d, &got)
	d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
		c2cSignature(t, r)
		switch r.URL.Path {
		case c2cAgent + "ads/listWithPagination":
			return reply(200, `{"code":"000000","data":[{"advNo":"567","advStatus":1,"asset":"USDT","fiatUnit":"CNY","price":"7","tradeType":"BUY","surplusAmount":"10"}]}`)
		case c2cAgent + "ads/updateStatus":
			return reply(200, `{"code":"000000","data":{"status":true,"failList":[]}}`)
		}
		t.Fatal(r.URL.Path)
		return nil, nil
	})
	q := P2PRequest{Mode: Live, Action: "OFFLINE", Confirm: "live-OFFLINE", RequestID: requestID(), ID: "567",
		Side: "SELL", Asset: "private", Fiat: "private", Price: 999, Amount: 222}
	if _, err := d.P2P(t.Context(), q); err != nil || len(got) != 2 {
		t.Fatal(err, got)
	}
	for _, a := range got {
		if a.Symbol != "USDT/CNY" || a.Qty != 10 || a.Price != 7 || a.Side != "BUY" || a.Mode != Live || a.Universe != "p2p" {
			t.Fatal(a)
		}
	}
}
