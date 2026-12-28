package execution

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/account"
	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

type recordedAccount struct {
	state     account.Snapshot
	events    []account.Event
	beforeAck func()
}

func (r *recordedAccount) Snapshot() account.Snapshot { return r.state }
func (r *recordedAccount) Acknowledge() error {
	r.state.Blocked = false
	r.state.Review = false
	r.state.Reasons = nil
	if r.beforeAck != nil {
		r.beforeAck()
	}
	return nil
}
func (r *recordedAccount) Fills(string, int64) []account.Event { return r.events }
func testAccount() *recordedAccount {
	return &recordedAccount{state: account.Snapshot{Balances: account.Balances{Equity: 100000, AsOf: time.Now()}, Ready: true, Connected: true, LastHistory: time.Now()}}
}
func TestExchangeRiskGateAndReset(t *testing.T) {
	m, b, _, s := safetyPrepare()
	cfg := m.cfg()
	cfg.Risk.MaxDrawdownPct = 5
	cfg.Risk.DailyLossLimitUSDT = 1000
	cfg.Risk.DailyLossLimitPct = 2
	cfg.Risk.MaxGrossPct = 2
	m.cfg = func() config.Config { return cfg }
	a := testAccount()
	a.state.Blocked = true
	a.state.Review = true
	a.state.Reasons = []string{"external trade"}
	m.SetAccount(a, "test-key", "")
	try := func() {
		t.Helper()
		if o, err := m.OpenFromSignalWithSize(context.Background(), s, 1000); err == nil || o != nil || len(b.orders) != 0 {
			t.Fatal("risk gate escaped")
		}
	}
	try()
	a.beforeAck = func() {
		if !m.Halted() {
			t.Fatal("premature unlock during acknowledgement")
		}
	}
	if err := m.AcknowledgeAccount(); err != nil || !m.Halted() {
		t.Fatal(err)
	}
	if err := m.Resume("approved"); err != nil {
		t.Fatal(err)
	}
	a.state.Gross = 1100
	try()
	a.state.Gross = 0
	p := m.RiskSnapshot()
	if p.AccountStart != 100000 || p.AccountPeak != 100000 || p.Halted {
		t.Fatal(p)
	}
	a.state.Equity = 94000
	try()
	p = m.RiskSnapshot()
	if p.Locks["drawdown"] == "" || p.Locks["accountDaily"] == "" || p.Equity != 100000 {
		t.Fatal(p)
	}
	if m.Resume("risk") == nil || m.ResetDrawdown() == nil {
		t.Fatal("unsafe reset")
	}
	m.SetHalted(true, "review")
	if err := m.ResetDrawdown(); err != nil {
		t.Fatal(err)
	}
	if p = m.RiskSnapshot(); p.AccountPeak != 94000 || p.Locks["drawdown"] != "" || p.Locks["accountDaily"] == "" || !p.Halted {
		t.Fatal(p)
	}
}
func TestExchangeExitIsReadOnlyAndIdempotent(t *testing.T) {
	m, _, _, s := safetyPrepare()
	safetyOpen(t, m, s)
	var got []model.Activity
	m.onEvent = func(kind string, v any) {
		if kind == "activity" {
			got = append(got, v.(model.Activity))
		}
	}
	p := m.Positions()[0]
	a := testAccount()
	at := p.EntryTS.Add(time.Millisecond)
	a.state.LastHistory = at.Add(time.Millisecond)
	a.state.Blocked = true
	a.state.Review = true
	fill := account.Event{External: true, Kind: "FILL", TS: at, Symbol: safetySymbol, OrderID: 2026, Side: "SELL", TradeID: 13, Qty: 4, Price: 110}
	rest := fill
	rest.TradeID++
	rest.Qty = 6
	a.events = []account.Event{fill, rest}
	var remote atomic.Bool
	var leftover atomic.Bool
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != "GET" || r.URL.Query().Get("signature") == "" {
			t.Error("unexpected request", r.Method)
		}
		switch r.URL.Path {
		case "/fapi/v1/openAlgoOrders":
			if leftover.Load() {
				fmt.Fprintf(w, `[{"symbol":"REVIEWUSDT","clientAlgoId":%q}]`, p.EntryClientID+"-1")
			} else {
				fmt.Fprint(w, "[]")
			}
		case "/fapi/v2/positionRisk":
			if remote.Load() {
				fmt.Fprint(w, `[{"symbol":"REVIEWUSDT","positionAmt":"10","entryPrice":"100","positionSide":"BOTH"}]`)
			} else {
				fmt.Fprint(w, "[]")
			}
		case "/fapi/v1/order":
			if r.URL.Query().Get("orderId") != "2026" || r.URL.Query().Get("symbol") != safetySymbol {
				t.Error("wrong lookup")
			}
			fmt.Fprint(w, `{"symbol":"REVIEWUSDT","status":"FILLED","orderId":2026,"side":"SELL","avgPrice":"110","executedQty":"10"}`)
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer srv.Close()
	cfg := m.cfg()
	cfg.Binance.APIBase = srv.URL
	m.SetBroker(&BinanceBroker{cfg: cfg, client: srv.Client(), enabled: true})
	m.SetAccount(a, "unit-test", "")
	ctx := context.Background()
	if n := m.Reconcile(ctx); n != 1 || !m.Halted() || m.AcknowledgeAccount() == nil {
		t.Fatal("missing discrepancy", n, m.RiskSnapshot())
	}
	for _, change := range []func(*account.Event){
		func(f *account.Event) { f.TradeID = fill.TradeID }, func(f *account.Event) { f.Side = "BUY" }, func(f *account.Event) { f.External = false }, func(f *account.Event) { f.TS = p.EntryTS.Add(-time.Second) }, func(f *account.Event) { f.Qty-- }, func(f *account.Event) { f.TS = a.state.LastHistory.Add(time.Hour) }, func(f *account.Event) { f.OrderID++ },
	} {
		bad := rest
		change(&bad)
		a.events[1] = bad
		if err := m.ImportExit(ctx, safetySymbol, 2026); err == nil || len(m.Positions()) != 1 {
			t.Fatal("invalid fill accepted", bad)
		}
	}
	a.events[1] = rest
	remote.Store(true)
	if err := m.ImportExit(ctx, safetySymbol, 2026); err == nil || len(m.Positions()) != 1 {
		t.Fatal("unmatched live position")
	}
	remote.Store(false)
	m.positions[safetySymbol].StrategyID = ""
	m.positions[safetySymbol].SLPrice = 95
	leftover.Store(true)
	if err := m.ImportExit(ctx, safetySymbol, 2026); err == nil || len(m.Positions()) != 1 {
		t.Fatal("import removed a position with an outstanding protection order")
	}
	leftover.Store(false)
	if err := m.ImportExit(ctx, safetySymbol, 2026); err != nil {
		t.Fatal(err)
	}
	n := requests.Load()
	if m.ImportExit(ctx, safetySymbol, 2026) == nil || requests.Load() != n || len(m.Positions()) != 0 || !m.imported[orderKey(safetySymbol, 2026)] || m.Equity() <= 100000 {
		t.Fatal("double credit or missing record")
	}
	if len(got) != 1 || got[0].Kind != "order.filled" || got[0].ClientID != "external-2026" || got[0].Side != "SELL" ||
		got[0].Action != "CLOSE" || !got[0].TS.Equal(at) || got[0].Universe != "futures" || got[0].FilledQty != p.Qty {
		t.Fatal("import must only report the verified external fill", got)
	}
	if m.Reconcile(ctx) != 0 || !m.Halted() {
		t.Fatal("expected review gate")
	}
	if err := m.AcknowledgeAccount(); err != nil {
		t.Fatal(err)
	}
	if !m.Halted() || m.Resume("unit test") != nil {
		t.Fatal(m.RiskSnapshot())
	}
}
func TestGuardBindsToAccount(t *testing.T) {
	m, _, _, s := safetyPrepare()
	a := testAccount()
	m.SetAccount(a, "account-A", "")
	safetyOpen(t, m, s)
	m.SetAccount(a, "account-B", "")
	if !m.unreadable || !m.Halted() || m.RiskSnapshot().Locks["market"] == "" {
		t.Fatal("account change with existing risk")
	}
}
