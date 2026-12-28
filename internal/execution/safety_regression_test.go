// Regression suite from the 43fb6d2 safety review.
// All broker IO is in memory (fakeBroker or synthetic RoundTripper). Failed checks are unmet invariants.
package execution

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

const safetySymbol = "REVIEWUSDT"

type safetyBroker struct {
	*fakeBroker
	sellFraction float64
}

func (b *safetyBroker) MarketOrder(ctx context.Context, sym, side string, q, px float64) (float64, float64, error) {
	if side == "SELL" {
		q *= b.sellFraction
	}
	return b.fakeBroker.MarketOrder(ctx, sym, side, q, px)
}

func safetyPrepare() (*Manager, *safetyBroker, *fakeMarket, model.Signal) {
	cfg := config.Default()
	cfg.Market.Universe = "futures"
	cfg.Risk.CapitalUSDT = 100000
	cfg.Risk.MaxOrderUSDT = 2000
	market := newFakeMarket()
	market.prices[safetySymbol] = 100
	market.metas[safetySymbol] = model.SymbolMeta{Symbol: safetySymbol, StepSize: 0.01, TickSize: 0.01}
	broker := &safetyBroker{fakeBroker: &fakeBroker{mode: "live"}, sellFraction: 1}
	m := NewManager(func() config.Config { return cfg }, market, broker, nil, nil, nil)
	sig := model.Signal{Symbol: safetySymbol, Side: "LONG", Price: 100, StrategyID: "probe"}
	return m, broker, market, sig
}

func safetyOpen(t *testing.T, m *Manager, s model.Signal) {
	t.Helper()
	if _, err := m.OpenFromSignalWithSize(context.Background(), s, 1000); err != nil {
		t.Fatal(err)
	}
	if p := m.Positions(); len(p) != 1 || p[0].Qty != 10 {
		t.Fatalf("unexpected initial position %+v", p)
	}
}

func TestSafetyZeroSizingDoesNotTrade(t *testing.T) {
	m, b, _, s := safetyPrepare()
	def := &strategyx.Strategy{}
	def.Position.Sizing = strategyx.Sizing{Mode: "riskPct", Value: 1}
	def.Exits.StopLoss = &strategyx.PriceRule{Mode: "atr", Value: 2}
	ev := strategyx.NewEvaluator([]model.Candle{{Open: 100, High: 100, Low: 100, Close: 100}}, nil)
	amount := strategyx.SizingNotional(def, ev, 0, m.Equity(), s.Price)
	if amount != 0 {
		t.Fatalf("expected missing ATR, got %g", amount)
	}
	o, err := m.OpenFromSignalWithSize(context.Background(), s, amount)
	if len(b.orders) > 0 || o != nil {
		t.Errorf("ATR unavailable => sizing=0, broker saw %v, error=%v", b.orders, err)
	}
}

func TestSafetyPartialFullCloseKeepsResidual(t *testing.T) {
	m, b, _, s := safetyPrepare()
	safetyOpen(t, m, s)
	b.sellFraction = .4
	_, _, err := m.ClosePosition(context.Background(), safetySymbol, "emergency")
	if err != nil {
		t.Log(err)
	}
	p := m.Positions()
	if len(p) != 1 || p[0].Qty != 6 {
		t.Errorf("expected remaining qty 6, local positions=%v, fills=%v", p, b.orders)
	}
}

func TestSafetyManualHaltSurvivesRollover(t *testing.T) {
	m, _, _, _ := safetyPrepare()
	m.SetHalted(true, "manual stop")
	m.ledger.realizedDay = "2000-01-01"
	m.MonitorTick(context.Background())
	if !m.Halted() {
		t.Error("manual halt cleared on day rollover")
	}
}

func TestSafetyReconcileRemoteOnly(t *testing.T) {
	m, b, _, _ := safetyPrepare()
	b.remotePos = []model.ExchangePosition{{Symbol: safetySymbol, Side: "LONG", Qty: 10, EntryPrice: 100}}
	m.Reconcile(context.Background())
	if len(m.Positions()) == 0 && !m.Halted() {
		t.Error("remote-only long 10, still no local position and entries not halted")
	}
}

func TestSafetySpreadRequiresQuote(t *testing.T) {
	cfg := config.Default()
	cfg.Risk.MaxSpreadPct = 0.2
	rc := &RiskContext{Cfg: cfg, Bid: 0, Ask: 0, RefPrice: 100}
	if err := (SpreadGuardRiskRule{}).Check(rc); err == nil {
		t.Error("spread cap 0.2% with no bid/ask passed spread guard")
	}
}

func TestSafetyEmergencyCloseFreezesEntries(t *testing.T) {
	m, _, _, s := safetyPrepare()
	safetyOpen(t, m, s)
	count := m.CloseAll(context.Background(), "emergency")
	if count != 1 {
		t.Fatalf("expected one close, got %d", count)
	}
	if !m.Halted() {
		t.Error("emergency close completed, new entries still allowed")
	}
}

func TestSafetyControlHaltRejectsEntries(t *testing.T) {
	m, b, _, s := safetyPrepare()
	m.SetHalted(true, "manual stop")
	_, err := m.OpenFromSignalWithSize(context.Background(), s, 1000)
	if err == nil || len(b.orders) != 0 {
		t.Error("halted account traded")
	}
}

func TestSafetyControlPartialExit(t *testing.T) {
	m, _, _, s := safetyPrepare()
	safetyOpen(t, m, s)
	if _, _, err := m.ClosePositionFraction(context.Background(), safetySymbol, "scale out", 0.4); err != nil {
		t.Fatal(err)
	}
	if p := m.Positions(); len(p) != 1 || p[0].Qty != 6 {
		t.Fatalf("intentional scale-out left unexpected positions %+v", p)
	}
}

// This transport has no network implementation. Only synthetic data is used.
type safetyTransport struct {
	body  string
	posts int
}

func (r *safetyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	if req.Method == http.MethodPost {
		r.posts++
	}
	body := r.body
	id := req.FormValue("newClientOrderId")
	if id == "" {
		id = req.FormValue("origClientOrderId")
	}
	if id != "" {
		body = strings.Replace(body, `{"symbol":`, `{"clientOrderId":"`+id+`","side":"BUY","symbol":`, 1)
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: req}, nil
}

func safetyResponse(m *Manager, universe, body string) *safetyTransport {
	r := &safetyTransport{body: body}
	c := m.cfg()
	c.Binance.APIBase = "https://offline.invalid"
	c.Market.Universe = universe
	m.cfg = func() config.Config { return c }
	m.SetBroker(&BinanceBroker{cfg: c, enabled: true, auto: true, client: &http.Client{Transport: r}})
	return r
}

func TestSafetyNoResubmitOnAck(t *testing.T) {
	m, _, _, s := safetyPrepare()
	r := safetyResponse(m, "futures", `{"symbol":"REVIEWUSDT","orderId":1,"status":"NEW","executedQty":"0","avgPrice":"0"}`)
	_, first := m.OpenFromSignalWithSize(context.Background(), s, 1000)
	_, second := m.OpenFromSignalWithSize(context.Background(), s, 1000)
	if r.posts > 1 {
		t.Errorf("two identical intents resulted in %d posts without terminal execution reports: first=%v, second=%v", r.posts, first, second)
	}
}

func TestSafetySpotFillPrice(t *testing.T) {
	m, _, _, s := safetyPrepare()
	safetyResponse(m, "spot", `{"symbol":"REVIEWUSDT","orderId":1,"status":"FILLED","executedQty":"10","cummulativeQuoteQty":"1010","fills":[{"price":"101","qty":"10","commission":"0"}]}`)
	o, err := m.OpenFromSignalWithSize(context.Background(), s, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if o.FilledPx != 101 {
		t.Errorf("exchange average 101 but local filled price %g", o.FilledPx)
	}
}

func TestSafetyControlFuturesFillPrice(t *testing.T) {
	m, _, _, s := safetyPrepare()
	safetyResponse(m, "futures", `{"symbol":"REVIEWUSDT","orderId":1,"status":"FILLED","executedQty":"10","avgPrice":"101","cumQuote":"1010"}`)
	o, err := m.OpenFromSignalWithSize(context.Background(), s, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if o.FilledPx != 101 {
		t.Errorf("exchange average 101 but local filled price %g", o.FilledPx)
	}
}

func TestSafetyMissingMinute(t *testing.T) {
	var src []model.Candle
	for _, ts := range []int64{300, 360, 480, 540} {
		src = append(src, model.Candle{TS: ts, Open: 100, High: 100, Low: 100, Close: 100, Vol: 1})
	}
	out := strategyx.ResampleClosedBefore(src, "5m", 600)
	if len(out) != 0 {
		t.Errorf("only 4 of 5 source minutes: returned %d closed bars without a completeness flag", len(out))
	}
}
