package account

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeREST struct {
	balances       Balances
	trades, income []Event
	requested      []string
}

func (f *fakeREST) Snapshot(context.Context) (Balances, error)            { return f.balances, nil }
func (f *fakeREST) Income(context.Context, int64, int64) ([]Event, error) { return f.income, nil }
func (f *fakeREST) Trades(_ context.Context, symbol string, _, _ int64) ([]Event, error) {
	f.requested = append(f.requested, symbol)
	var out []Event
	for _, e := range f.trades {
		if e.Symbol == symbol {
			out = append(out, e)
		}
	}
	return out, nil
}
func (f *fakeREST) Subscribe(context.Context) (Stream, error) {
	return nil, errors.New("stream disabled")
}

func configured(t *testing.T, dir string, f Source) *Monitor {
	t.Helper()
	m, err := New(Config{Source: f, AccountID: "test", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func goodBalances() Balances {
	return Balances{AsOf: time.Now().UTC(), Equity: 1000, Wallet: 950, Available: 800, InitialMargin: 200, MaintenanceMargin: 10,
		Positions: []Position{
			{Symbol: "BTCUSDT", Side: "LONG", Qty: 2, EntryPrice: 90, MarkPrice: 100, LiquidationPrice: 50, Unrealized: 20},
			{Symbol: "ETHUSDT", Side: "SHORT", Qty: 3, EntryPrice: 110, MarkPrice: 100, LiquidationPrice: 125, Unrealized: 30},
		}}
}

func healthy(m *Monitor) {
	m.connected = true
	m.historySession = 1
	m.session = 1
	m.journal.cursor = time.Now().UTC()
	m.balances = goodBalances()
	_ = normalize(&m.balances)
	m.checked = m.revision
}

func TestDirectionalLiquidationAndDynamicGate(t *testing.T) {
	m := configured(t, t.TempDir(), &fakeREST{})
	if r := m.Snapshot(); !r.Blocked || r.Ready || m.Acknowledge() == nil {
		t.Fatal(r)
	}
	healthy(m)
	s := m.Snapshot()
	if s.Blocked || s.Gross != 500 || s.MarginPct != 20 || s.MinLiquidationPct != 25 || s.Positions[0].LiquidationPct != 50 {
		t.Fatal(s)
	}
	s.Positions[0].MarkPrice = 0
	s.Fees["BNB"] = 1
	if m.Snapshot().Positions[0].MarkPrice != 100 || len(m.Snapshot().Fees) != 0 {
		t.Fatal("snapshot leaked mutable state")
	}
	for _, mutate := range []func(*Monitor){
		func(m *Monitor) { m.connected = false },
		func(m *Monitor) { m.balances.AsOf = time.Now().Add(-time.Minute) },
		func(m *Monitor) { m.balances.AsOf = time.Now().Add(time.Minute) },
		func(m *Monitor) { m.balances.Available = 0 },
		func(m *Monitor) { m.balances.InitialMargin = 800 },
		func(m *Monitor) { m.balances.MaintenanceMargin = 1000 },
		func(m *Monitor) { m.balances.Positions[0].LiquidationPrice = 91 },
		func(m *Monitor) { m.balances.Positions[1].LiquidationPrice = 110 },
		func(m *Monitor) { m.balances.Positions[1].LiquidationPrice = 99 },
		func(m *Monitor) { m.balances.Positions[1].LiquidationPrice = 0 },
		func(m *Monitor) { m.session++ },
		func(m *Monitor) { m.revision++ },
		func(m *Monitor) { m.journal.cursor = time.Now().Add(-10 * time.Minute) },
	} {
		healthy(m)
		mutate(m)
		if err := normalize(&m.balances); err != nil {
			t.Fatal(err)
		}
		if s := m.Snapshot(); s.Ready || !s.Blocked || m.Acknowledge() == nil {
			t.Fatal(s)
		}
	}
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		x := goodBalances()
		x.Positions[0].LiquidationPrice = v
		if normalize(&x) == nil {
			t.Error(v)
		}
	}
}

func fillJSON(id, ts int64) []byte {
	return []byte(fmt.Sprintf(`{"e":"ORDER_TRADE_UPDATE","E":%d,"T":%d,"o":{"x":"TRADE","X":"PARTIALLY_FILLED","ps":"BOTH","s":"BTCUSDT","S":"BUY","l":"0.25","z":"1","L":"100","ap":"112","n":"0.012","N":"BNB","rp":"0","t":%d,"i":101,"c":"client1","T":%d}}`, ts+3, ts, id, ts))
}

func TestJournalOverlapAccountingAndRecovery(t *testing.T) {
	dir := t.TempDir()
	source := &fakeREST{}
	m := configured(t, dir, source)
	m.symbols = func() []string { return []string{"ETHUSDT", "ETHUSDT"} }
	ms := time.Now().Add(-time.Minute).UnixMilli()
	m.owns = func(symbol, cl string, id int64) bool { return symbol == "BTCUSDT" && cl == "client1" && id == 101 }
	for _, id := range []int64{7, 6, 7} {
		if err := m.process(fillJSON(id, ms)); err != nil {
			t.Fatal(err)
		}
	}
	if s := m.Snapshot(); s.Fees["BNB"] != .024 || s.Review || len(s.Recent) != 2 {
		t.Fatal(s)
	}
	got := m.Fills("BTCUSDT", 101)
	if len(got) != 2 || got[0].Qty != .25 || got[0].Price != 100 || got[0].TradeID != 6 || got[1].TradeID != 7 || got[0].Side != "BUY" {
		t.Fatal(got)
	}
	got[0].ClientID = ""
	if m.Fills("BTCUSDT", 101)[0].ClientID == "" {
		t.Error("mutable journal")
	}
	if err := m.process([]byte(fmt.Sprintf(`{"e":"ACCOUNT_UPDATE","T":%d,"a":{"m":"FUNDING_FEE","B":[{"a":"USDT","bc":"-0.3"}]}}`, ms))); err != nil {
		t.Fatal(err)
	}
	if len(m.Snapshot().Funding) != 0 {
		t.Error("booked non-authoritative funding notice")
	}
	ts := time.UnixMilli(ms).UTC()
	source.income = []Event{
		{Kind: "FUNDING_FEE", Source: "REST", TS: ts, TransactionID: 1, Asset: "USDT", Amount: -.3, Symbol: "BTCUSDT"},
		{Kind: "COMMISSION", Source: "REST", TS: ts, TransactionID: 1, TradeID: 6, Asset: "BNB", Amount: -.012, Symbol: "BTCUSDT"},
		{Kind: "REALIZED_PNL", Source: "REST", TS: ts, TransactionID: 2, TradeID: 6, Asset: "USDT", Amount: 1, Symbol: "XRPUSDT"},
	}
	source.trades = []Event{got[0], {Kind: "FILL", Symbol: "XRPUSDT", Source: "REST", OrderID: 102, TS: ts, TradeID: 6, Price: 1.5, Qty: 5, Fee: .01, Asset: "USDT", Side: "SELL", Realized: 1}}
	source.trades[0].Source = "REST"
	for i := 0; i < 2; i++ {
		source.requested = nil
		if err := m.backfill(context.Background(), ms-1, ms+1); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(source.requested, []string{"BTCUSDT", "ETHUSDT", "XRPUSDT"}) {
			t.Fatal(source.requested)
		}
	}
	restarted := configured(t, dir, source)
	s := restarted.Snapshot()
	if s.Fees["BNB"] != .024 || s.Fees["USDT"] != .01 || s.Funding["USDT"] != -.3 || !s.Review || len(s.Recent) != 5 {
		t.Fatal(s)
	}
	if restarted.Acknowledge() == nil {
		t.Fatal("resumed before reconciled")
	}
	healthy(restarted)
	if err := restarted.Acknowledge(); err != nil {
		t.Fatal(err)
	}
	reopened := configured(t, dir, source)
	if reopened.Snapshot().Review {
		t.Fatal("review returned after persisted acknowledgement")
	}
	if err := reopened.backfill(context.Background(), ms-1, ms+1); err != nil || reopened.Snapshot().Review {
		t.Fatal("same external fill reactivated review", err)
	}
	if err := reopened.process(fillJSON(6, ms)); err != nil || reopened.Snapshot().Fees["BNB"] != .024 {
		t.Fatal("duplicate WS fill", err)
	}
}

func TestConflictAndMalformedJournalFailClosed(t *testing.T) {
	dir := t.TempDir()
	m := configured(t, dir, &fakeREST{})
	m.owns = func(string, string, int64) bool { return true }
	ms := time.Now().UnixMilli()
	if err := m.process(fillJSON(8, ms)); err != nil {
		t.Fatal(err)
	}
	duplicate := m.Fills("BTCUSDT", 101)[0]
	duplicate.Fee = 3
	if err := m.record(duplicate); err == nil {
		t.Fatal("inconsistent fee accepted")
	}
	healthy(m)
	if s := m.Snapshot(); s.Ready || s.Fees["BNB"] != .012 || m.Acknowledge() == nil {
		t.Fatal(s)
	}
	if s := configured(t, dir, &fakeREST{}).Snapshot(); !s.Review || s.Fees["BNB"] != .012 {
		t.Fatal("conflicting trade did not survive restart as a pending review")
	}
	f, err := os.OpenFile(m.journal.path, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"partial":`)
	f.Close()
	if _, err = New(Config{Source: &fakeREST{}, Dir: dir, AccountID: "test"}); err == nil {
		t.Fatal("journal tail silently dropped")
	}
}

func TestAccountWarningsAndIncompleteFills(t *testing.T) {
	m := configured(t, t.TempDir(), &fakeREST{})
	if err := m.process([]byte(`{"e":"TRADE_LITE","T":1,"o":"some-other-schema"}`)); err != nil || len(m.Snapshot().Recent) > 0 {
		t.Fatal("incomplete trade notice was treated as a fill", err)
	}
	for _, raw := range []string{`{}`, `{"e":"listenKeyExpired"}`, `{"e":"ORDER_TRADE_UPDATE","T":1,"o":{"x":"TRADE"}}`} {
		if err := m.process([]byte(raw)); err == nil {
			t.Error("invalid event accepted", raw)
		}
	}
	for _, kind := range []string{"MARGIN_CALL", "ACCOUNT_CONFIG_UPDATE", "CONDITIONAL_ORDER_TRIGGER_REJECT"} {
		healthy(m)
		if err := m.process([]byte(fmt.Sprintf(`{"e":%q,"E":123}`, kind))); err != nil {
			t.Fatal(err)
		}
		if r := m.Snapshot(); !r.Review || r.Ready || m.Acknowledge() == nil {
			t.Fatal(r)
		}
		m.checked = m.revision
		if err := m.Acknowledge(); err != nil {
			t.Fatal(err)
		}
	}
}

type cancelStream struct {
	once      sync.Once
	stop      chan struct{}
	data      chan []byte
	failRenew atomic.Bool
}

func (s *cancelStream) Close() error { s.once.Do(func() { close(s.stop) }); return nil }
func (s *cancelStream) Read() ([]byte, error) {
	select {
	case data := <-s.data:
		return data, nil
	case <-s.stop:
		return nil, errors.New("closed")
	}
}
func (s *cancelStream) Renew(ctx context.Context) error {
	if s.failRenew.Load() {
		return errors.New("no lease")
	}
	return nil
}

type reconnectSource struct {
	mu         sync.Mutex
	streams    []*cancelStream
	badHistory atomic.Bool
}

func (r *reconnectSource) Snapshot(context.Context) (Balances, error) { return goodBalances(), nil }
func (r *reconnectSource) Income(context.Context, int64, int64) ([]Event, error) {
	if r.badHistory.Load() {
		return nil, errors.New("private error SECRET")
	}
	return []Event{}, nil
}
func (r *reconnectSource) Trades(context.Context, string, int64, int64) ([]Event, error) {
	return []Event{}, nil
}
func (r *reconnectSource) Subscribe(context.Context) (Stream, error) {
	s := &cancelStream{stop: make(chan struct{}), data: make(chan []byte, 1)}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.streams = append(r.streams, s)
	return s, nil
}
func (r *reconnectSource) stream(i int) *cancelStream {
	r.mu.Lock()
	defer r.mu.Unlock()
	if i >= len(r.streams) {
		return nil
	}
	return r.streams[i]
}
func eventually(t *testing.T, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if f() {
			return
		}
		time.Sleep(time.Millisecond * 5)
	}
	t.Fatal("deadline on monitor transition")
}
func TestLeaseFailureDisconnectAndRecovery(t *testing.T) {
	r := &reconnectSource{}
	m := configured(t, t.TempDir(), r)
	m.historyDelay, m.snapshotDelay, m.renew, m.reconnect = 5*time.Millisecond, 5*time.Millisecond, 20*time.Millisecond, 50*time.Millisecond
	m.onChange = func() { _ = m.Snapshot() }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); m.Run(ctx) }()
	eventually(t, func() bool { return !m.Snapshot().Blocked })
	r.badHistory.Store(true)
	r.stream(0).failRenew.Store(true)
	eventually(t, func() bool { return m.Snapshot().Review })
	eventually(t, func() bool {
		return r.stream(1) != nil && strings.Contains(strings.Join(m.Snapshot().Reasons, ""), "补录失败")
	})
	if s := m.Snapshot(); !s.Blocked || m.Acknowledge() == nil || strings.Contains(strings.Join(s.Reasons, ""), "SECRET") {
		t.Fatal(s)
	}
	r.badHistory.Store(false)
	wake(m.catchup)
	eventually(t, func() bool { return m.Snapshot().Ready })
	if !m.Snapshot().Blocked {
		t.Fatal("reconnect bypassed review")
	}
	if err := m.Acknowledge(); err != nil || m.Snapshot().Blocked {
		t.Fatal(err)
	}
	r.stream(1).data <- []byte(`{"e":"listenKeyExpired","E":11}`)
	eventually(t, func() bool { return r.stream(2) != nil && m.Snapshot().Review })
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("read loop survived cancellation")
	}
	if s := m.Snapshot(); !s.Blocked || s.Connected {
		t.Fatal(s)
	}
}
