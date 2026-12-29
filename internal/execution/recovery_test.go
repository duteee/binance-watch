package execution

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
)

// Exercise the real REST parser, journal, reload, lookup and reconciliation
// against a loopback server that loses the first final response.
func TestRestartLooksUpUnknownOrderExactlyOnce(t *testing.T) {
	ctx := context.Background()
	original, _, market, sig := safetyPrepare()
	cfg := original.cfg()
	cfg.Binance.LiveTrading = true
	cfg.Execution.OrderType = "MARKET"
	meta := market.metas[sig.Symbol]
	meta.Status = "TRADING"
	market.metas[sig.Symbol] = meta
	var submits, queries atomic.Int32
	var orderID atomic.Value
	dir := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fapi/v3/account":
			io.WriteString(w, `{"availableBalance":"1500"}`)
		case "/fapi/v1/ticker/bookTicker":
			fmt.Fprintf(w, `{"symbol":"REVIEWUSDT","bidPrice":"100","askPrice":"100","askQty":"100","bidQty":"100","time":%d}`, time.Now().UnixMilli())
		case "/fapi/v2/positionRisk":
			if queries.Load() < 2 {
				io.WriteString(w, "[]")
				return
			}
			io.WriteString(w, `[{"symbol":"REVIEWUSDT","positionAmt":"4","entryPrice":"101"}]`)
		case "/fapi/v1/order":
			if r.Method == http.MethodPost {
				submits.Add(1)
				id := r.FormValue("newClientOrderId")
				if id == "" || r.FormValue("newOrderRespType") != "RESULT" {
					t.Error("missing client id or result request")
				}
				orderID.Store(id)
				fmt.Fprintf(w, `{"symbol":"REVIEWUSDT","side":"BUY","orderId":41,"clientOrderId":%q,"status":"NEW","executedQty":"0"}`, id)
				return
			}
			id := r.FormValue("origClientOrderId")
			if id == "" || orderID.Load() != id {
				t.Error("lookup used a different id")
			}
			if queries.Add(1) == 1 {
				http.Error(w, "timeout", 504)
				return
			}
			fmt.Fprintf(w, `{"symbol":"REVIEWUSDT","side":"BUY","orderId":41,"clientOrderId":%q,"status":"EXPIRED","executedQty":"4","avgPrice":"101"}`, id)
		default:
			t.Errorf("unexpected request %v", r.URL.Path)
			http.Error(w, "bad request", 400)
		}
	}))
	defer srv.Close()
	cfg.Binance.APIBase = srv.URL
	var activity []model.Activity
	start := func() (*Manager, *store.FileStore) {
		st, err := store.NewFileStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		b := &BinanceBroker{cfg: cfg, enabled: true, auto: true, client: srv.Client()}
		return NewManager(func() config.Config { return cfg }, market, b, st, nil, func(kind string, value any) {
			if kind == "activity" {
				activity = append(activity, value.(model.Activity))
			}
		}), st
	}
	m, st := start()
	m.Reconcile(ctx)
	if _, err := m.OpenFromSignalWithSize(ctx, sig, 1000); !errors.Is(err, errUnknown) {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	m, st = start()
	defer st.Close()
	if r := m.RiskSnapshot(); len(r.Pending) != 1 || r.Reserved != 1000 || !r.Halted || len(r.Positions) != 0 {
		t.Fatal(r)
	}
	m.Reconcile(ctx)
	if _, err := m.OpenFromSignalWithSize(ctx, sig, 1000); err == nil {
		t.Fatal("resubmission allowed")
	}
	if m.Resume("while pending") == nil {
		t.Fatal("resumed while pending")
	}
	beforeConfirmation := time.Now()
	m.Reconcile(ctx)
	m.Reconcile(ctx)
	r := m.RiskSnapshot()
	if submits.Load() != 1 || queries.Load() != 2 || len(r.Pending) != 0 || len(r.Positions) != 1 || r.Positions[0].Qty != 4 || r.Positions[0].EntryPrice != 101 || r.Locks["review"] == "" {
		t.Fatal(r, submits.Load(), queries.Load())
	}
	if r.Positions[0].EntryTS.Before(beforeConfirmation) {
		t.Fatal("a reservation started the position clock before its fill was confirmed", r.Positions[0].EntryTS)
	}
	if len(activity) != 4 || activity[0].Kind != "order.submitting" || activity[1].Kind != "order.unknown" ||
		activity[2].Kind != "order.partial" || activity[2].Status != "EXPIRED" || activity[2].FilledQty != 4 ||
		activity[3].Kind != "order.cancelled" || activity[3].Status != "EXPIRED" || activity[3].FilledQty != 4 || activity[2].Key == activity[3].Key ||
		activity[2].Price != 101 || activity[2].ClientID != activity[0].ClientID || activity[2].StrategyID != sig.StrategyID {
		t.Fatal("wrong recovered order activity", activity)
	}
	if math.Abs(r.Equity-(cfg.Risk.CapitalUSDT-.404)) > 1e-7 || len(st.LoadRecentOrders(0)) != 1 {
		t.Fatal("fill was not applied once", r.Equity)
	}
	if err := m.Resume("checked"); err != nil || m.Halted() {
		t.Fatal(err)
	}
}

func TestEmergencyCannotBeResumedDuringDrain(t *testing.T) {
	m, _, _, _ := safetyPrepare()
	m.openMu.Lock()
	done := make(chan int, 1)
	go func() { done <- m.CloseAll(context.Background(), "test") }()
	timeout := time.Now().Add(time.Second)
	for m.RiskSnapshot().Locks["emergency"] == "" && time.Now().Before(timeout) {
		time.Sleep(time.Millisecond)
	}
	err := m.Resume("too early")
	m.openMu.Unlock()
	if <-done != 0 || err == nil || !m.Halted() {
		t.Fatal("emergency cleared prematurely")
	}
	if err := m.Resume("confirmed"); err != nil {
		t.Fatal(err)
	}
}

func TestWrongMarketDoesNotRewriteAccount(t *testing.T) {
	m, b, market, sig := safetyPrepare()
	cfg := m.cfg()
	st, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	run := func() *Manager { return NewManager(func() config.Config { return cfg }, market, b, st, nil, nil) }
	safetyOpen(t, run(), sig)
	cfg.Market.Universe = "spot"
	wrong := run()
	wrong.SetHalted(true, "test")
	if wrong.RiskSnapshot().Locks["market"] == "" {
		t.Fatal("no market fence")
	}
	if _, _, err := wrong.ClosePosition(context.Background(), sig.Symbol, "test"); err == nil {
		t.Fatal("wrong-market exit")
	}
	cfg.Market.Universe = "futures"
	if run().Halted() {
		t.Fatal("original account overwritten")
	}
}

func TestInvalidSizingAndTerminalReports(t *testing.T) {
	m, b, _, sig := safetyPrepare()
	for _, amt := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		if _, err := m.OpenManual(context.Background(), m.cfg().Market.Universe, sig.Symbol, "LONG", amt); err == nil {
			t.Fatal("accepted", amt)
		}
	}
	if len(b.orders) != 0 {
		t.Fatal(b.orders)
	}
	for _, payload := range []string{
		`"status":"PARTIALLY_FILLED","executedQty":"1","avgPrice":"1"`,
		`"status":"FILLED","executedQty":"1","avgPrice":"NaN"`,
		`"status":"FILLED","executedQty":"2","avgPrice":"10"`,
	} {
		_, err := parseExecution([]byte(`{"symbol":"REVIEWUSDT","orderId":1,"clientOrderId":"a","side":"BUY",`+payload+`}`), model.OrderIntent{ClientID: "a", Symbol: sig.Symbol, Side: "BUY", Qty: 1})
		if !errors.Is(err, errUnknown) {
			t.Fatalf("accepted malformed or nonfinal response %v", payload)
		}
	}
}
func TestRolloverUsesOpeningMarkedEquity(t *testing.T) {
	m, _, market, sig := safetyPrepare()
	safetyOpen(t, m, sig)
	market.prices[sig.Symbol] = 105
	m.MonitorTick(context.Background())
	prior := m.Equity()
	m.ledger.realizedDay = "2000-01-01"
	m.locks["daily"] = "test"
	market.prices[sig.Symbol] = 102
	m.MonitorTick(context.Background())
	r := m.RiskSnapshot()
	if r.DayStart != prior || r.DailyPnL != -30 || r.Locks["daily"] != "" {
		t.Fatal(r)
	}
}
func TestSignedErrorDoesNotContainSignature(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b := &BinanceBroker{cfg: config.Default(), enabled: true, client: &http.Client{}}
	b.cfg.Binance.APIBase = "http://127.0.0.1:1"
	_, err := b.BalanceUSDT(ctx)
	if err == nil || strings.Contains(err.Error(), "signature") {
		t.Fatal("signed URL in error")
	}
}

func TestResidualPrecisionAndRoutingFence(t *testing.T) {
	m, _, _, sig := safetyPrepare()
	ctx := context.Background()
	if _, err := m.OpenFromSignalWithSize(ctx, sig, 30); err != nil {
		t.Fatal(err)
	}
	if m.WithRoutingChange(func() (Broker, error) { t.Fatal("changed with open position"); return nil, nil }) == nil {
		t.Fatal("missing fence")
	}
	if _, _, err := m.ClosePositionFraction(ctx, sig.Symbol, "trim", 1.0/3); err != nil {
		t.Fatal(err)
	}
	if q := m.Positions()[0].Qty; q != .2 {
		t.Fatalf("remaining %.18g", q)
	}
	if q := remainingQty(1000000, 999999.99999999); q != 1e-8 {
		t.Fatal("small remainder lost", q)
	}
	if _, _, err := m.ClosePosition(ctx, sig.Symbol, "close"); err != nil {
		t.Fatal(err)
	}
	if err := m.WithRoutingChange(func() (Broker, error) { return &DisabledBroker{}, nil }); err != nil {
		t.Fatal(err)
	}
	if m.RiskSnapshot().Mode != "off" {
		t.Fatal("stale execution mode")
	}
}

func TestUnknownCloseRetainsPositionAndReduceOnly(t *testing.T) {
	m, _, _, sig := safetyPrepare()
	safetyOpen(t, m, sig)
	ctx := context.Background()
	var submissions atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		submissions.Add(1)
		if r.URL.Path != "/fapi/v1/order" || r.Method != http.MethodPost || r.FormValue("reduceOnly") != "true" || r.FormValue("side") != "SELL" {
			t.Error("not a scoped reduce-only close")
		}
		http.Error(w, "unavailable", 503)
	}))
	defer srv.Close()
	cfg := m.cfg()
	cfg.Binance.APIBase = srv.URL
	m.SetBroker(&BinanceBroker{cfg: cfg, enabled: true, client: srv.Client()})
	if _, _, err := m.ClosePosition(ctx, sig.Symbol, "test"); !errors.Is(err, errUnknown) {
		t.Fatal(err)
	}
	m.CloseAll(ctx, "freeze")
	r := m.RiskSnapshot()
	if len(r.Pending) != 1 || len(r.Positions) != 1 || r.Positions[0].Qty != 10 || submissions.Load() != 1 || !r.Halted {
		t.Fatalf("lost exposure or duplicated submission %+v", r)
	}
}

func TestProtectionFailureKeepsExposureAndBlocksEntries(t *testing.T) {
	m, _, _, sig := safetyPrepare()
	var got []model.Activity
	m.onEvent = func(kind string, data any) {
		if kind == "activity" {
			got = append(got, data.(model.Activity))
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fapi/v1/order":
			fmt.Fprintf(w, `{"symbol":"REVIEWUSDT","side":"BUY","clientOrderId":%q,"orderId":7,"status":"FILLED","executedQty":"10","avgPrice":"100"}`, r.FormValue("newClientOrderId"))
		case "/fapi/v1/algoOrder":
			if r.FormValue("reduceOnly") != "true" || r.FormValue("clientAlgoId") == "" || r.FormValue("triggerPrice") == "" {
				t.Error("incorrect protection parameters")
			}
			io.WriteString(w, "{}")
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer srv.Close()
	cfg := m.cfg()
	cfg.Binance.APIBase = srv.URL
	m.SetBroker(&BinanceBroker{cfg: cfg, enabled: true, client: srv.Client()})
	if o, err := m.OpenManual(t.Context(), cfg.Market.Universe, sig.Symbol, "LONG", 1000); err != nil || o.FilledQty != 10 {
		t.Fatal(o, err)
	}
	if r := m.RiskSnapshot(); !r.Halted || r.Positions[0].Protection != "unconfirmed" || m.Resume("early") == nil {
		t.Fatal(r)
	}
	if len(got) != 3 || got[0].Kind != "order.submitting" || got[1].Kind != "order.filled" || got[2].Kind != "order.unknown" || got[1].TS.After(got[2].TS) ||
		!strings.HasPrefix(got[2].ClientID, got[1].ClientID+"-") || !strings.Contains(got[2].Reason, "保护单") {
		t.Fatal("unverified protection reported as an exit", got)
	}
}
