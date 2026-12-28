package trading

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/model"
)

func permissionDesk(t *testing.T, mode string, p *config.Permissions) *Desk {
	t.Helper()
	c := tradingConfig(t, mode)
	c.Risk.MaxSpreadPct = 2
	c.AccountID = "signed-desk"
	c.Permissions = func(id string) config.Permissions {
		if id != "signed-desk" {
			t.Fatalf("requested permissions for %q", id)
		}
		return *p
	}
	var price atomic.Int64
	price.Store(100)
	return fakeDesk(t, &c, t.TempDir(), &price)
}

func TestRuntimeRevocationBeforeAndAfterDispatch(t *testing.T) {
	perm := config.Permissions{Controlled: true}
	d := permissionDesk(t, Demo, &perm)
	sig := model.Signal{Universe: "spot", Symbol: "BTCUSDT", Side: "LONG", StrategyID: "one"}
	open := func() (*model.Order, error) { return d.OpenFromSignalWithSize(t.Context(), sig, 100) }
	if _, err := open(); err == nil || d.View().Auto {
		t.Fatal("missing strategy permission allowed an entry")
	}
	// Simulate revocation at successively later points. No actual exchange is used.
	var phase string
	var id string
	posts, deletes := 0, 0
	d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
		params := signedParams(t, r, Demo)
		if r.Method == "GET" && r.URL.Path == "/api/v3/account" {
			if phase == "lookup" {
				perm.AutoTrade = false
			}
			return reply(200, `{"canTrade":true,"balances":[{"asset":"USDT","free":"1000"},{"asset":"BTC","free":"1"}]}`)
		}
		if r.URL.Path != "/api/v3/order" {
			t.Fatal(r.URL.Path)
		}
		switch r.Method {
		case "POST":
			posts++
			id = params.Get("newClientOrderId")
			if params.Get("side") == "SELL" {
				return reply(200, fmt.Sprintf(`{"orderId":24,"symbol":"BTCUSDT","clientOrderId":%q,"side":"SELL","executedQty":"0.4","avgPrice":"99","status":"FILLED"}`, id))
			}
			perm.AutoTrade = false
			return reply(200, fmt.Sprintf(`{"orderId":23,"symbol":"BTCUSDT","clientOrderId":%q,"side":"BUY","executedQty":"0","status":"NEW"}`, id))
		case "DELETE":
			deletes++
			if id == "" || params.Get("origClientOrderId") != id {
				t.Fatal("wrong cancellation target")
			}
			return reply(200, fmt.Sprintf(`{"orderId":23,"symbol":"BTCUSDT","clientOrderId":%q,"side":"BUY","executedQty":"0.4","status":"CANCELED","fills":[{"qty":"0.4","price":"100","commission":"0"}]}`, id))
		}
		t.Fatal(r.Method)
		return nil, nil
	})
	d.emit = func(kind string, value any) {
		if a, ok := value.(model.Activity); ok && a.Status == "SUBMITTING" && phase == "reserved" {
			perm.AutoTrade = false
		}
	}
	for _, phase = range []string{"lookup", "reserved"} {
		perm.AutoTrade = true
		_, err := open()
		if err == nil || perm.AutoTrade || posts != 0 || len(d.s.Pending) != 0 || d.Halted() {
			t.Fatal("revoked order reached dispatch or left a lock", phase, err, d.RiskSnapshot())
		}
	}
	phase = "in-flight"
	perm.AutoTrade = true
	o, err := open()
	if err != nil || o.Status != "CANCELED" || o.FilledQty != 0.4 || posts != 1 || deletes != 1 || len(d.Positions()) != 1 {
		t.Fatal("revocation lost a partial fill or left a remainder", o, err)
	}
	if d.View().Auto || d.validate(ticket(Demo, "spot"), false) != nil {
		t.Fatal("strategy revocation affected manual orders")
	}
	pos := d.Positions()[0]
	_, _, err = d.ExitPosition(t.Context(), execution.ExitRequest{Symbol: pos.Symbol, EntryClientID: pos.EntryClientID, EntryTS: pos.EntryTS, Fraction: 1})
	if err != nil || len(d.Positions()) != 0 || posts != 2 {
		t.Fatal("revocation blocked a strategy exit", err)
	}
}

func TestRuntimeSignedPermissions(t *testing.T) {
	perm := config.Permissions{Controlled: true, P2PMerchant: true}
	d := permissionDesk(t, Live, &perm)
	margin, option := ticket(Live, "margin"), ticket(Live, "options")
	margin.Side, margin.Borrow, option.Side = "SHORT", true, "SHORT"
	if d.validate(margin, false) == nil || d.validate(option, false) == nil || d.View().P2PMerchant {
		t.Fatal("missing risk permissions were accepted")
	}
	perm.Borrow, perm.OptionShort, perm.Leverage, perm.P2PAgent = true, true, true, true
	if v := d.View(); !v.Borrow || !v.OptionShort || !v.Leverage || !v.P2PAgent || !v.P2PMerchant ||
		d.validate(margin, false) != nil || d.validate(option, false) != nil {
		t.Fatal("running desk ignored changed permissions")
	}
	perm.Borrow, perm.OptionShort = false, false
	if d.entryPermission(margin, false) == nil || d.entryPermission(option, false) == nil {
		t.Fatal("revoked permission survived to submission")
	}
	margin.Action, option.Action = "CLOSE", "CLOSE"
	if d.entryPermission(margin, true) != nil || d.entryPermission(option, true) != nil {
		t.Fatal("borrow repayment or option close blocked")
	}
	late := false
	d.x.private.Transport = transport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/fapi/v1/positionSide/dual":
			return reply(200, `{"dualSidePosition":false}`)
		case "/fapi/v3/account":
			return reply(200, `{"canTrade":true,"positions":[]}`)
		case "/fapi/v1/symbolConfig":
			perm.Leverage = false
			return reply(200, `[{"symbol":"BTCUSDT","leverage":1}]`)
		case c2cAgent + "ads/listWithPagination":
			if !late {
				perm.P2PAgent = false
			}
			return reply(200, `{"code":"000000","data":[{"advNo":"567","advStatus":1,"asset":"USDT","fiatUnit":"CNY","price":"7","tradeType":"BUY","surplusAmount":"10"}]}`)
		}
		t.Fatal("unexpected request after authorization change", r.URL.Path)
		return nil, nil
	})
	if err := d.Leverage(t.Context(), Live, "futures", "BTCUSDT", 2); err == nil || !strings.Contains(err.Error(), "授权已关闭") || d.Halted() {
		t.Fatal("incorrect leverage revocation", err)
	}
	q := P2PRequest{Mode: Live, Action: "OFFLINE", Confirm: "live-OFFLINE", RequestID: requestID(), ID: "567"}
	if _, err := d.P2P(t.Context(), q); err == nil || !strings.Contains(err.Error(), "授权已关闭") || d.View().P2PUnknown != "" {
		t.Fatal("incorrect merchant revocation", err)
	}
	late, perm.P2PAgent = true, true
	var last string
	d.emit = func(kind string, value any) {
		if a, ok := value.(model.Activity); ok {
			last = a.Status
			if last == "P2P_REQUEST" {
				perm.P2PMerchant = false
			}
		}
	}
	if _, err := d.P2P(t.Context(), q); err == nil || last != "CANCELED" || d.View().P2PUnknown != "" || d.Halted() {
		t.Fatal("late merchant revocation left an unresolved request", last, err)
	}
	perm.Controlled = false
	if _, err := newExchange(d.cfg()); err == nil {
		t.Fatal("environment token overrode the configured authorization source")
	}
}
