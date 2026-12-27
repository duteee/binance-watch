package execution

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"binance-trader/internal/model"
	"binance-trader/internal/store"
)

func TestScaleOutLookupAndRestartDoNotRepeatStep(t *testing.T) {
	ctx := context.Background()
	original, broker, market, sig := safetyPrepare()
	var posts, queries atomic.Int32
	var client atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fapi/v1/order":
			if r.Method == http.MethodPost {
				posts.Add(1)
				client.Store(r.FormValue("newClientOrderId"))
				w.WriteHeader(400)
				fmt.Fprint(w, `{"code":-2010}`)
				return
			}
			if id := r.FormValue("origClientOrderId"); id == "" || id != client.Load() {
				t.Error("lookup lost original id")
			}
			queries.Add(1)
			fmt.Fprintf(w, `{"symbol":"REVIEWUSDT","orderId":88,"clientOrderId":%q,"side":"SELL","status":"FILLED","executedQty":"5","avgPrice":"106"}`, client.Load())
		case "/fapi/v2/positionRisk":
			fmt.Fprint(w, `[{"symbol":"REVIEWUSDT","positionAmt":"5","entryPrice":"100"}]`)
		default:
			t.Errorf("unexpected %v", r.URL)
		}
	}))
	defer srv.Close()
	cfg := original.cfg()
	cfg.Binance.APIBase = srv.URL
	channel := &BinanceBroker{cfg: cfg, enabled: true, client: srv.Client()}
	dir := t.TempDir()
	start := func(b Broker) (*Manager, *store.FileStore) {
		st, err := store.NewFileStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		return NewManager(original.cfg, market, b, st, nil, nil), st
	}
	m, st := start(broker)
	safetyOpen(t, m, sig)
	m.SetBroker(channel)
	req := ExitRequest{Symbol: sig.Symbol, Reason: "first", Fraction: .5, ScaleOutStep: 1, EntryClientID: m.Positions()[0].EntryClientID}
	if _, _, err := m.ExitPosition(ctx, req); !errors.Is(err, errUnknown) {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	m, st = start(channel)
	if s := m.RiskSnapshot(); len(s.Pending) != 1 || s.Pending[0].ScaleOutStep != 1 || s.Positions[0].Qty != 10 {
		t.Fatal(s)
	}
	if _, _, err := m.ExitPosition(ctx, req); err == nil {
		t.Fatal("duplicate while pending")
	}
	m.Reconcile(ctx)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	m, st = start(channel)
	defer st.Close()
	if p := m.Positions()[0]; p.Qty != 5 || !slices.Equal(p.ScaleOutSteps, []int{1}) {
		t.Fatal(p)
	}
	if _, _, err := m.ExitPosition(ctx, req); err == nil || posts.Load() != 1 || queries.Load() != 1 {
		t.Fatal("repeated a settled exit")
	}
}

func TestManualAndStrategyOrderIdentity(t *testing.T) {
	ctx := context.Background()
	m, b, market, sig := safetyPrepare()
	for _, u := range []string{"", "spot"} {
		if _, err := m.OpenManual(ctx, u, sig.Symbol, "LONG", 1000); err == nil {
			t.Fatal("accepted wrong or missing market")
		}
	}
	safetyOpen(t, m, sig)
	p := m.Positions()[0]
	old := ExitRequest{Symbol: sig.Symbol, EntryClientID: p.EntryClientID, EntryTS: p.EntryTS, Fraction: 1}
	meta := market.metas[sig.Symbol]
	meta.ExitOnly = true
	market.metas[sig.Symbol] = meta
	if _, _, err := m.ExitPosition(ctx, old); err != nil {
		t.Fatal(err)
	}
	if _, err := m.OpenManual(ctx, "futures", sig.Symbol, "LONG", 1000); err == nil {
		t.Fatal("reopened exit-only symbol")
	}
	if _, err := m.OpenFromSignal(ctx, sig); err == nil {
		t.Fatal("reentered from strategy")
	}
	meta.ExitOnly = false
	market.metas[sig.Symbol] = meta
	safetyOpen(t, m, sig)
	if _, _, err := m.ExitPosition(ctx, old); err == nil || len(b.orders) != 3 {
		t.Fatal("stale close claimed new position")
	}
}

func TestInvalidOrderTypeDoesNotReachTransport(t *testing.T) {
	m, _, _, sig := safetyPrepare()
	tr := safetyResponse(m, "futures", "{}")
	b := m.broker.(*BinanceBroker)
	b.cfg.Execution.OrderType = "LIMIT"
	if _, err := b.Submit(context.Background(), model.OrderIntent{Symbol: sig.Symbol, Side: "BUY", Qty: 1}); err == nil || tr.posts != 0 {
		t.Fatal("invalid type fell back to market")
	}
}

func TestContradictoryReportKeepsIntent(t *testing.T) {
	m, _, _, sig := safetyPrepare()
	safetyResponse(m, "futures", `{"symbol":"REVIEWUSDT","orderId":11,"status":"REJECTED","executedQty":"10","avgPrice":"100"}`)
	_, err := m.OpenFromSignalWithSize(context.Background(), sig, 1000)
	if !errors.Is(err, errUnknown) || len(m.RiskSnapshot().Pending) != 1 || len(m.Positions()) != 0 {
		t.Fatal("contradictory report settled")
	}
}

func TestSignalWriteFailureHaltsEntriesButAllowsExit(t *testing.T) {
	m, _, _, sig := safetyPrepare()
	safetyOpen(t, m, sig)
	fs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m.st = fs
	if err := fs.Close(); err != nil {
		t.Fatal(err)
	}
	if err := m.RecordSignal(sig); err == nil || m.RiskSnapshot().Locks["storage"] == "" {
		t.Fatal("failed signal write didn't engage storage lock")
	}
	if _, _, err := m.ClosePosition(context.Background(), sig.Symbol, "exit"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.OpenFromSignal(context.Background(), sig); err == nil {
		t.Fatal("reopened despite storage lock")
	}
}
