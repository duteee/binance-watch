package execution

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

func TestProtectionRecheckedAndCannotSelfResume(t *testing.T) {
	m, _, _, sig := safetyPrepare()
	safetyOpen(t, m, sig)
	p := m.positions[safetySymbol]
	p.StrategyID = ""
	p.EntryClientID = "owned"
	p.TPPrice = 110
	p.SLPrice = 93
	p.Protection = "submitted"
	var status atomic.Value
	status.Store("NEW")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error(r.Method)
		}
		if r.URL.Path == "/fapi/v2/positionRisk" {
			fmt.Fprint(w, `[{"symbol":"REVIEWUSDT","positionAmt":"10","entryPrice":"100"}]`)
			return
		}
		if r.URL.Path != "/fapi/v1/algoOrder" {
			t.Error(r.URL.Path)
		}
		id := r.URL.Query().Get("clientAlgoId")
		typ, trigger := "STOP_MARKET", "93"
		if id == "owned-0" {
			typ, trigger = "TAKE_PROFIT_MARKET", "110"
		} else if id != "owned-1" {
			t.Error(id)
		}
		fmt.Fprintf(w, `{"symbol":"REVIEWUSDT","clientAlgoId":%q,"algoType":"CONDITIONAL","orderType":%q,"quantity":"10","side":"SELL","positionSide":"BOTH","triggerPrice":%q,"reduceOnly":true,"algoStatus":%q}`, id, typ, trigger, status.Load())
	}))
	defer srv.Close()
	cfg := m.cfg()
	cfg.Binance.APIBase = srv.URL
	m.SetBroker(&BinanceBroker{cfg: cfg, client: srv.Client(), enabled: true})
	m.Reconcile(context.Background())
	if m.Halted() || p.Protection != "verified" {
		t.Fatal(m.RiskSnapshot())
	}
	status.Store("CANCELED")
	m.Reconcile(context.Background())
	if !m.Halted() || p.Protection != "unconfirmed" || m.Resume("unsafe") == nil {
		t.Fatal(m.RiskSnapshot())
	}
	status.Store("NEW")
	m.Reconcile(context.Background())
	if !m.Halted() || p.Protection != "verified" || m.Resume("manual review") != nil {
		t.Fatal(m.RiskSnapshot())
	}
}
func TestSpotOCORequiresBothChildren(t *testing.T) {
	var slQty atomic.Value
	slQty.Store("10")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error(r.Method)
		}
		switch r.URL.Path {
		case "/api/v3/orderList":
			if r.URL.Query().Get("origClientOrderId") != "owned-oco" {
				t.Error("bad id")
			}
			fmt.Fprint(w, `{"symbol":"BARDUSDT","listClientOrderId":"owned-oco","contingencyType":"OCO","listOrderStatus":"EXECUTING","orderListId":22,"orders":[{"symbol":"BARDUSDT","clientOrderId":"tp","orderId":41},{"symbol":"BARDUSDT","clientOrderId":"sl","orderId":42}]}`)
		case "/api/v3/openOrders":
			fmt.Fprintf(w, `[{"symbol":"BARDUSDT","clientOrderId":"tp","type":"LIMIT_MAKER","side":"SELL","origQty":"10","executedQty":"0","price":"115","orderListId":22,"orderId":41,"status":"NEW"},{"symbol":"BARDUSDT","clientOrderId":"sl","type":"STOP_LOSS_LIMIT","side":"SELL","origQty":%q,"executedQty":"0","price":"89.1","stopPrice":"90","orderListId":22,"orderId":42,"status":"NEW"}]`, slQty.Load())
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer srv.Close()
	c := config.Default()
	c.Market.Universe = "spot"
	c.Binance.APIBase = srv.URL
	b := &BinanceBroker{cfg: c, client: srv.Client(), enabled: true}
	pos := model.Position{Symbol: "BARDUSDT", Qty: 10, Side: "LONG", EntryClientID: "owned", TPPrice: 115, SLPrice: 90, TickSize: .1}
	if e := b.verifyProtection(context.Background(), pos); e != nil {
		t.Fatal(e)
	}
	slQty.Store("9")
	if e := b.verifyProtection(context.Background(), pos); e == nil {
		t.Fatal("insufficient coverage")
	}
}

func TestProtectionReceiptsMatchOnlySubmittedLegs(t *testing.T) {
	m, _, _, _ := safetyPrepare()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "POST" {
			t.Error(r.Method)
		}
		switch r.FormValue("clientAlgoId") {
		case "owned-0":
			fmt.Fprint(w, `{"clientAlgoId":"owned-0","algoStatus":"NEW"}`)
		case "owned-1":
			http.Error(w, `{"code":-2021,"msg":"private"}`, http.StatusBadRequest)
		default:
			if r.FormValue("listClientOrderId") != "owned-oco" {
				t.Error("wrong protection id")
			}
			fmt.Fprint(w, `{"listClientOrderId":"owned-oco","listOrderStatus":"EXECUTING"}`)
		}
	}))
	defer srv.Close()
	cfg := m.cfg()
	cfg.Binance.APIBase = srv.URL
	m.SetBroker(&BinanceBroker{cfg: cfg, enabled: true, client: srv.Client()})
	p := model.Position{Symbol: safetySymbol, Side: "SHORT", EntryClientID: "owned", TPPrice: 90, SLPrice: 110, Qty: 1}
	got, err := m.placeProtection(t.Context(), p)
	if err == nil || len(got) != 2 || got[0].Kind != "order.accepted" || got[0].ClientID != "owned-0" || got[0].Price != 90 ||
		got[1].Kind != "order.rejected" || got[1].ClientID != "owned-1" || got[1].Price != 110 || got[1].Side != "BUY" || got[1].Reason != "交易所止损保护单" {
		t.Fatal(err, got)
	}
	cfg.Market.Universe = "spot"
	m.SetBroker(&BinanceBroker{cfg: cfg, enabled: true, client: srv.Client()})
	p.Side, p.TPPrice, p.SLPrice = "LONG", 110, 0
	if got, err = m.placeProtection(t.Context(), p); err != nil || len(got) != 0 {
		t.Fatal("local-only protection reported as an exchange order", err, got)
	}
	p.SLPrice = 90
	got, err = m.placeProtection(t.Context(), p)
	if err != nil || len(got) != 1 || got[0].Kind != "order.accepted" || got[0].ClientID != "owned-oco" ||
		got[0].Side != "SELL" || got[0].Universe != "spot" || calls.Load() != 3 {
		t.Fatal(err, got, calls.Load())
	}
}

func TestProtectedExitCanRetryAfterOneLegMissingAndIOCExpires(t *testing.T) {
	m, _, _, sig := safetyPrepare()
	sig.StrategyID = ""
	safetyOpen(t, m, sig)
	p := m.positions[sig.Symbol]
	p.TPPrice, p.SLPrice, p.EntryClientID = 110, 90, "owned"
	var cancels, posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /fapi/v1/openAlgoOrders":
			if r.FormValue("symbol") != sig.Symbol {
				t.Error("unscoped query")
			}
			if cancels.Load() == 0 {
				fmt.Fprint(w, `[{"symbol":"REVIEWUSDT","clientAlgoId":"owned-0"},{"symbol":"REVIEWUSDT","clientAlgoId":"unrelated"}]`)
			} else {
				fmt.Fprint(w, `[{"symbol":"REVIEWUSDT","clientAlgoId":"unrelated"}]`)
			}
		case "DELETE /fapi/v1/algoOrder":
			if r.FormValue("clientAlgoId") != "owned-0" || cancels.Add(1) != 1 {
				http.Error(w, `{"code":-2011}`, 400)
				return
			}
			fmt.Fprint(w, `{"clientAlgoId":"owned-0","code":"200","msg":"success"}`)
		case "GET /fapi/v2/positionRisk":
			fmt.Fprint(w, `[{"symbol":"REVIEWUSDT","positionAmt":"10"}]`)
		case "POST /fapi/v1/order":
			if r.FormValue("reduceOnly") != "true" || r.FormValue("timeInForce") != "IOC" {
				t.Error("not a reduce-only IOC")
			}
			status, qty, avg := "EXPIRED", "0", "0"
			if posts.Add(1) == 2 {
				status, qty, avg = "FILLED", "10", "100"
			}
			fmt.Fprintf(w, `{"symbol":"REVIEWUSDT","clientOrderId":%q,"orderId":1,"side":"SELL","status":%q,"executedQty":%q,"avgPrice":%q}`, r.FormValue("newClientOrderId"), status, qty, avg)
		default:
			t.Error(r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	cfg := m.cfg()
	cfg.Binance.APIBase = srv.URL
	cfg.Execution.OrderType, cfg.Execution.MaxSlippageBps = "LIMIT_IOC", 20
	m.cfg = func() config.Config { return cfg }
	m.SetBroker(&BinanceBroker{cfg: cfg, enabled: true, client: srv.Client()})
	var notices []model.Activity
	m.onEvent = func(kind string, data any) {
		if kind == "activity" {
			notices = append(notices, data.(model.Activity))
		}
	}
	if _, _, err := m.ClosePosition(t.Context(), sig.Symbol, "first"); err == nil || !m.Halted() || posts.Load() != 1 {
		t.Fatal("expected an expired exit and a protection lock", err, posts.Load())
	}
	if n := m.CloseAll(t.Context(), "retry"); n != 1 || cancels.Load() != 1 || posts.Load() != 2 || len(m.Positions()) != 0 {
		t.Fatal("failed to retry exit", n, cancels.Load(), posts.Load(), m.RiskSnapshot())
	}
	if len(notices) != 5 || notices[0].ClientID != "owned-0" || notices[0].Kind != "order.cancelled" || notices[0].Reason != "交易所止盈保护单" ||
		notices[1].Kind != "order.submitting" || notices[2].Status != "EXPIRED" || notices[3].Kind != "order.submitting" || notices[4].Kind != "order.filled" {
		t.Fatal("unexpected or unowned activity", notices)
	}
}

func TestSpotExitRequiresConfirmedCancellationAndUnchangedInventory(t *testing.T) {
	var lists, balances atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v3/openOrderList":
			fmt.Fprint(w, lists.Load())
		case "DELETE /api/v3/orderList":
			if r.FormValue("listClientOrderId") != "owned-oco" {
				t.Error("wrong list")
			}
			fmt.Fprint(w, "{}")
		case "GET /api/v3/account":
			fmt.Fprint(w, balances.Load())
		default:
			t.Error(r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	cfg := config.Default()
	cfg.Market.Universe, cfg.Binance.APIBase = "spot", srv.URL
	b := &BinanceBroker{cfg: cfg, client: srv.Client(), enabled: true}
	pos := model.Position{Symbol: safetySymbol, Side: "LONG", Qty: 10, EntryClientID: "owned", TPPrice: 110, SLPrice: 90}
	balances.Store(`{"balances":[{"asset":"REVIEW","free":"10","locked":"0"}]}`)
	unexpected := func(id string) { t.Fatal("unconfirmed cancellation", id) }
	for _, raw := range []string{"null", "[{}]", `[{"symbol":"REVIEWUSDT","listClientOrderId":"owned-oco"}]`} {
		lists.Store(raw)
		if err := b.cancelProtection(t.Context(), pos, 0, unexpected); err == nil {
			t.Fatal("unverified cancellation", raw)
		}
	}
	lists.Store("[]")
	if err := b.cancelProtection(t.Context(), pos, 0, unexpected); err != nil {
		t.Fatal(err)
	}
	balances.Store(`{"balances":[{"asset":"REVIEW","free":"9","locked":"0"}]}`)
	if err := b.cancelProtection(t.Context(), pos, 0, unexpected); err == nil {
		t.Fatal("ignored a partial fill")
	}
}
