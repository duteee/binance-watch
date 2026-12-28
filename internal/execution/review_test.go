package execution

import (
	"context"
	"errors"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

func TestTargetedExitCannotOmitCurrentEntryID(t *testing.T) {
	m, b, _, sig := safetyPrepare()
	sig.StrategyID = ""
	safetyOpen(t, m, sig)
	p := m.Positions()[0]
	req := ExitRequest{Symbol: sig.Symbol, EntryTS: p.EntryTS, EntryClientID: p.EntryClientID, Fraction: 1}
	b.sellFraction = .4
	m.ExitPosition(context.Background(), req)
	left := m.Positions()[0]
	if left.Qty != 6 || !p.EntryTS.Equal(left.EntryTS) || p.EntryClientID == left.EntryClientID {
		t.Fatalf("expected partial exit to change identity: %+v", left)
	}
	b.sellFraction = 1
	for _, id := range []string{p.EntryClientID, ""} {
		req.EntryClientID = id
		if _, _, err := m.ExitPosition(context.Background(), req); err == nil || len(b.orders) != 2 {
			t.Fatalf("stale exit reached broker: id=%q, orders=%v", id, b.orders)
		}
	}
	req.EntryClientID = left.EntryClientID
	if _, _, err := m.ExitPosition(context.Background(), req); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyExitWithoutEntryID(t *testing.T) {
	m, _, _, sig := safetyPrepare()
	safetyOpen(t, m, sig)
	m.positions[sig.Symbol].EntryClientID = ""
	req := ExitRequest{Symbol: sig.Symbol, EntryTS: m.Positions()[0].EntryTS, Fraction: 1}
	if _, _, err := m.ExitPosition(context.Background(), req); err != nil {
		t.Fatal(err)
	}
}

type changingMarket struct {
	*fakeMarket
	onQuote func()
}

func (f changingMarket) BidAsk(s string) (float64, float64) {
	f.onQuote()
	return f.fakeMarket.BidAsk(s)
}

func TestEntryRechecksSizingAfterQuote(t *testing.T) {
	m, _, market, sig := safetyPrepare()
	cfg := m.cfg()
	m.cfg = func() config.Config { return cfg }
	m.mkt = changingMarket{market, func() {
		cfg.Risk.MaxOrderUSDT = 250
		meta := market.metas[sig.Symbol]
		meta.StepSize = 1
		market.metas[sig.Symbol] = meta
	}}
	o, err := m.OpenFromSignalWithSize(context.Background(), sig, 1000)
	if err != nil || o.FilledQty != 2 {
		t.Fatalf("outdated sizing: order=%+v err=%v", o, err)
	}
}

func TestInconsistentReportStaysUnknown(t *testing.T) {
	in := model.OrderIntent{ClientID: "a", Symbol: safetySymbol, Side: "BUY", Qty: 1}
	for _, payload := range []string{
		`"status":"FILLED","executedQty":"1","avgPrice":"10","side":"BUY","clientOrderId":"other"`,
		`"status":"FILLED","executedQty":"1","avgPrice":"100","side":"BUY"`,
		`"status":"FILLED","executedQty":"1","avgPrice":"100","clientOrderId":"a"`,
		`"status":"FILLED","executedQty":"1","avgPrice":"100","origQty":"2","side":"BUY","clientOrderId":"a"`,
		`"status":"FILLED","executedQty":"1","avgPrice":"100","cumQuote":"90","side":"BUY","clientOrderId":"a"`,
		`"status":"FILLED","executedQty":"1","avgPrice":"100","fills":[{"price":"90","qty":"1"}],"side":"BUY","clientOrderId":"a"`,
		`"status":"FILLED","executedQty":"1","avgPrice":"100","fills":[{"price":"100","qty":"0.9"}],"side":"BUY","clientOrderId":"a"`,
		`"status":"CANCELED","executedQty":"0","cumQuote":"100","side":"BUY","clientOrderId":"a"`,
		`"status":"EXPIRED","executedQty":"0","cummulativeQuoteQty":"NaN","side":"BUY","clientOrderId":"a"`,
		`"status":"REJECTED","executedQty":"0","fills":[{"price":"100","qty":"1"}],"side":"BUY","clientOrderId":"a"`,
	} {
		_, err := parseExecution([]byte(`{"symbol":"REVIEWUSDT","orderId":1,`+payload+`}`), in)
		if !errors.Is(err, errUnknown) {
			t.Errorf("accepted %s, err=%v", payload, err)
		}
	}
}

func TestZeroConflictPreservesReservationAcrossLookup(t *testing.T) {
	m, _, _, sig := safetyPrepare()
	tr := safetyResponse(m, "futures", `{"symbol":"REVIEWUSDT","orderId":11,"status":"CANCELED","executedQty":"0","cumQuote":"100"}`)
	if _, err := m.OpenFromSignalWithSize(context.Background(), sig, 1000); !errors.Is(err, errUnknown) {
		t.Fatal(err)
	}
	before := m.RiskSnapshot().Pending
	m.Reconcile(context.Background())
	after := m.RiskSnapshot().Pending
	if len(before) != 1 || len(after) != 1 || before[0].ClientID != after[0].ClientID || tr.posts != 1 {
		t.Fatalf("pending before=%v after=%v submits=%d", before, after, tr.posts)
	}
	tr.body = `{"symbol":"REVIEWUSDT","orderId":11,"status":"CANCELED","executedQty":"0","cumQuote":"0","avgPrice":"0.00"}`
	m.Reconcile(context.Background())
	if len(m.RiskSnapshot().Pending) != 0 || len(m.Positions()) != 0 || tr.posts != 1 {
		t.Fatal("unambiguous cancellation was not settled")
	}
}
