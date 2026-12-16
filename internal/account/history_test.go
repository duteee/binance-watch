package account

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type windowProbe struct {
	fakeREST
	span atomic.Int64
}

func (p *windowProbe) Income(_ context.Context, start, end int64) ([]Event, error) {
	p.span.Store(end - start)
	return nil, nil
}

func TestLongGapKeepsAllReviewReasons(t *testing.T) {
	src := &windowProbe{fakeREST: fakeREST{balances: goodBalances()}}
	dir := t.TempDir()
	m := configured(t, dir, src)
	m.journal.since = time.Now().Add(-8 * 24 * time.Hour)
	m.reviewLocked("上次断线")
	if err := m.process(fillJSON(7, time.Now().UnixMilli())); err != nil {
		t.Fatal(err)
	}
	t.Run("limit", func(t *testing.T) {
		runTestMonitor(t, m)
		eventually(t, func() bool { return !m.Snapshot().LastHistory.IsZero() })
		if src.span.Load() != maxGap.Milliseconds() {
			t.Fatal("unbounded history request", src.span.Load())
		}
	})
	recovered := configured(t, dir, src)
	healthy(recovered)
	s := recovered.Snapshot()
	if !s.Review || !s.Ready || !s.Blocked || len(s.Reasons) != 3 || !strings.Contains(s.Reasons[2], "补录窗口") {
		t.Fatal("pending reviews were overwritten", s)
	}
	if err := recovered.Acknowledge(); err != nil || recovered.Snapshot().Blocked {
		t.Fatal("failed to acknowledge reviewed items", err)
	}
}

func TestLimitsAndAccountIsolation(t *testing.T) {
	cfg := Config{Source: &fakeREST{}, Dir: t.TempDir()}
	if _, err := New(cfg); err == nil {
		t.Fatal("accepted missing account identifier")
	}
	cfg.AccountID = "a"
	a, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if a.Snapshot().Limits != (Limits{MaxMarginPct: 80, MinLiquidationPct: 10, MaxAgeSec: 45}) {
		t.Fatal(a.Snapshot().Limits)
	}
	cfg.AccountID = "b"
	b, err := New(cfg)
	if err != nil || a.journal.path == b.journal.path {
		t.Fatal("accounts share a journal", err)
	}
	for _, limit := range []Limits{{MaxMarginPct: -1}, {MaxMarginPct: 101}, {MaxAgeSec: 9}, {MaxAgeSec: 3601}, {MinLiquidationPct: math.NaN()}} {
		cfg.Limits = limit
		if _, err = New(cfg); err == nil {
			t.Fatal("accepted invalid limits", limit)
		}
	}
}

func TestPendingOwnershipLocksEntries(t *testing.T) {
	m := configured(t, t.TempDir(), &fakeREST{})
	healthy(m)
	m.owns = func(string, string, int64) bool {
		// This callback may need an execution lock. The monitor should block
		// a concurrent new order while resolving ownership without a deadlock.
		if !m.Snapshot().Blocked || m.Acknowledge() == nil {
			t.Error("entry gate open while fill unclassified")
		}
		return true
	}
	if err := m.process(fillJSON(7, time.Now().UnixMilli())); err != nil {
		t.Fatal(err)
	}
	if s := m.Snapshot(); s.Review || !s.Blocked {
		t.Fatal(s)
	}
	m.checked = m.revision
	if m.Snapshot().Blocked {
		t.Fatal("own fill still blocks after a fresh account snapshot")
	}
}

type slowSnapshot struct {
	reconnectSource
	allow            chan struct{}
	checks, btc, eth atomic.Int32
}

func (s *slowSnapshot) Snapshot(ctx context.Context) (Balances, error) {
	select {
	case <-ctx.Done():
		return Balances{}, ctx.Err()
	case <-s.allow:
		return goodBalances(), nil
	}
}

func (s *slowSnapshot) Income(context.Context, int64, int64) ([]Event, error) {
	s.checks.Add(1)
	return nil, nil
}

func (s *slowSnapshot) Trades(_ context.Context, symbol string, _, _ int64) ([]Event, error) {
	switch symbol {
	case "BTCUSDT":
		s.btc.Add(1)
	case "ETHUSDT":
		s.eth.Add(1)
	}
	return nil, nil
}

func runTestMonitor(t *testing.T, m *Monitor) {
	t.Helper()
	m.historyDelay, m.snapshotDelay = 5*time.Millisecond, 5*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("monitor did not stop")
		}
	})
}

func TestInitialCatchupWaitsForOpenPositionSymbols(t *testing.T) {
	src := &slowSnapshot{allow: make(chan struct{})}
	m := configured(t, t.TempDir(), src)
	runTestMonitor(t, m)
	eventually(t, func() bool { return src.checks.Load() > 0 && m.Snapshot().Connected })
	if s := m.Snapshot(); !s.LastHistory.IsZero() || !s.Blocked {
		t.Fatal("advanced history before obtaining open positions", s)
	}
	close(src.allow)
	eventually(t, func() bool { return !m.Snapshot().Blocked })
	if src.btc.Load() == 0 || src.eth.Load() == 0 {
		t.Fatal("entry gate opened without querying all held symbols")
	}
}

func TestRESTWhileOfflineAndHistoryConflicts(t *testing.T) {
	ts := time.Now().Add(-time.Minute).UTC()
	src := &fakeREST{
		balances: goodBalances(),
		trades:   []Event{{Kind: "FILL", TS: ts, Source: "REST", Symbol: "XRPUSDT", OrderID: 55, TradeID: 8, Price: 2.5, Qty: 4, Side: "SELL", Fee: .03, Asset: "USDT"}},
		income:   []Event{{Kind: "COMMISSION", TS: ts, Source: "REST", Symbol: "XRPUSDT", TransactionID: 33, TradeID: 8, Amount: -.03, Asset: "USDT"}},
	}
	dir := t.TempDir()
	m := configured(t, dir, src)
	t.Run("outage", func(t *testing.T) {
		runTestMonitor(t, m)
		eventually(t, func() bool { return !m.Snapshot().LastHistory.IsZero() })
		if s := m.Snapshot(); s.Connected || !s.Review || !s.Blocked || s.Fees["USDT"] != .03 || len(m.Fills("XRPUSDT", 55)) != 1 {
			t.Fatal(s)
		}
	})
	recovered := configured(t, dir, src)
	if s := recovered.Snapshot(); !s.Review || s.LastHistory.IsZero() || s.Fees["USDT"] != .03 {
		t.Fatal(s)
	}
	ms := ts.UnixMilli()
	src.income[0].Amount = -.04
	if err := recovered.backfill(context.Background(), ms-1, ms+1); !errors.Is(err, conflict) {
		t.Fatalf("mismatched income amount accepted: %v", err)
	}
	src.income[0].TradeID = 9
	if err := recovered.backfill(context.Background(), ms-1, ms+1); err == nil {
		t.Error("unmatched income accepted")
	}
	if recovered.Snapshot().Fees["USDT"] != .03 {
		t.Error("cross-check counted income twice")
	}
}
