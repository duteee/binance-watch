package execution

import (
	"errors"
	"testing"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
)

func executionDB(t *testing.T) (*store.Database, *store.SQLiteStore, *fakeMarket) {
	t.Helper()
	db, err := store.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	mkt := newFakeMarket()
	mkt.prices["BTCUSDT"] = 100
	mkt.metas["BTCUSDT"] = model.SymbolMeta{Symbol: "BTCUSDT", TickSize: 0.01, StepSize: 0.01}
	return db, db.Account("legacy"), mkt
}

func TestPartialExitExcursionsSurviveRestart(t *testing.T) {
	_, journal, mkt := executionDB(t)
	c := config.Default()
	c.Market.Universe, c.Execution.OrderType = "futures", "MARKET"
	start := func() *Manager {
		return NewManager(func() config.Config { return c }, mkt, &fakeBroker{mode: "paper"}, journal, nil, nil)
	}
	m := start()
	s := model.Signal{Symbol: "BTCUSDT", Side: "SHORT", Price: 100, StrategyID: "probe"}
	if _, err := m.OpenFromSignalWithSize(t.Context(), s, 100); err != nil {
		t.Fatal(err)
	}
	mkt.prices[s.Symbol] = 90
	if _, _, err := m.ClosePositionFraction(t.Context(), s.Symbol, "partial", .5); err != nil {
		t.Fatal(err)
	}
	m = start()
	if p := m.Positions()[0]; p.HighestPrice != 100 || p.LowestPrice != 100 || p.CurrentPrice != 100 {
		t.Fatal("a review-only sample changed the risk marks", p)
	}
	mkt.prices[s.Symbol] = 110
	if _, _, err := m.ClosePosition(t.Context(), s.Symbol, "final"); err != nil {
		t.Fatal(err)
	}
	trades := journal.LoadRecentTrades(2)
	if len(trades) != 2 || trades[1].ExcursionSource != "endpoints" || trades[1].MfePct != 10 || trades[1].MaePct != 0 ||
		trades[0].ExcursionSource != "tracked" || trades[0].MfePct != 10 || trades[0].MaePct != -10 {
		t.Fatal("partial or terminal fill lost", trades)
	}
}

type fillNotifications int

func (n *fillNotifications) SendAsync(title, text string) {
	if title == "委托成交" {
		*n++
	}
}

func TestSQLiteSettlementAndRestart(t *testing.T) {
	_, st, mkt := executionDB(t)
	cfg := config.Default()
	b := &fakeBroker{mode: "paper"}
	var sent fillNotifications
	events := map[string]int{}
	m := NewManager(func() config.Config { return cfg }, mkt, b, st, &sent, func(kind string, v any) {
		events[kind]++
		if kind == "order" && (len(st.LoadRecentOrders(20)) != events["order"] || len(st.LoadRecentTrades(20)) != events["order"]-1) {
			t.Fatal("order event observed incomplete settlement")
		}
	})
	sig := model.Signal{Symbol: "BTCUSDT", Side: "LONG", Price: 100, StrategyID: "s1", Metrics: map[string]float64{"entry": 100}}
	if _, err := m.OpenFromSignalWithSize(t.Context(), sig, 1000); err != nil {
		t.Fatal(err)
	}
	mkt.prices[sig.Symbol] = 105
	if _, _, err := m.ExitPosition(t.Context(), ExitRequest{Symbol: sig.Symbol, Fraction: .5, Reason: "scale", ScaleOutStep: 1, Metrics: map[string]float64{"exit": 105}}); err != nil {
		t.Fatal(err)
	}
	state, err := st.LoadState()
	if err != nil || state == nil || len(state.Positions) != 1 || state.Positions[0].Qty != 5 || len(state.Positions[0].ScaleOutSteps) != 1 || state.Peak != m.Equity() {
		t.Fatal("partial close and peak were not saved", state, err)
	}
	if _, _, err := m.ClosePosition(t.Context(), sig.Symbol, "done"); err != nil {
		t.Fatal(err)
	}
	if sent != 3 || events["order"] != 3 || events["trade"] != 2 || events["positionClosed"] != 1 || events["audit"] != 3 {
		t.Fatal("wrong notifications", sent, events)
	}
	trades := st.LoadRecentTrades(20)
	if len(trades) != 2 || trades[1].EntryMetrics["entry"] != 100 || trades[1].ExitMetrics["exit"] != 105 || trades[0].ExitReason != "done" {
		t.Fatal("unexpected trade records", trades)
	}
	if audit := st.LoadRecentAudits(20); len(audit) != 3 || audit[0].Kind != "EXIT_FILLED" || audit[1].Kind != "SCALE_OUT" || audit[2].Kind != "ENTRY_FILLED" {
		t.Fatal("unexpected audits", audit)
	}
	restored := NewManager(func() config.Config { return cfg }, mkt, b, st, nil, nil)
	if restored.Cash() != m.Cash() || len(restored.Positions()) != 0 || restored.Halted() {
		t.Fatal("settlement was not restored")
	}
}

func TestSQLiteSettlementFailureCannotBeBypassedByRiskOrProtection(t *testing.T) {
	for _, table := range []string{"orders", "trades"} {
		t.Run(table, func(t *testing.T) {
			db, st, mkt := executionDB(t)
			cfg := config.Default()
			cfg.Risk.DailyLossLimitUSDT = .01 // opening fee trips daily risk
			b := &fakeBroker{mode: "paper"}
			m := NewManager(func() config.Config { return cfg }, mkt, b, st, nil, nil)
			inject := func() {
				t.Helper()
				if _, err := db.SQL().Exec("CREATE TRIGGER fail_report BEFORE INSERT ON " + table + " BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
					t.Fatal(err)
				}
			}
			wantOrders, wantPositions := 0, 0
			if table == "orders" {
				inject()
			}
			cash := m.Cash()
			order, err := m.OpenManual(t.Context(), cfg.Market.Universe, "BTCUSDT", "LONG", 1000)
			if table == "trades" {
				if err != nil {
					t.Fatal(err)
				}
				cash, wantOrders, wantPositions = m.Cash(), 1, 1
				inject()
				mkt.prices["BTCUSDT"] = 110 // close advances the peak
				order, _, err = m.ClosePosition(t.Context(), "BTCUSDT", "done")
			}
			if err == nil || order == nil || m.RiskSnapshot().Locks["storage"] == "" || len(b.tpslCalls) != 1 {
				t.Fatal("report failure was not surfaced or protection suppressed", order, err)
			}
			m.SetHalted(true, "later risk write")
			state, err := st.LoadState()
			if err != nil || state == nil || state.Pending["BTCUSDT"].ClientID != order.ClientID || len(state.Positions) != wantPositions || state.Cash != cash {
				t.Fatal("a bare snapshot displaced the durable reservation", state, err)
			}
			if len(st.LoadRecentOrders(10)) != wantOrders || len(st.LoadRecentTrades(10)) != 0 {
				t.Fatal("journal was partially committed")
			}
			if _, err := db.SQL().Exec("DROP TRIGGER fail_report"); err != nil {
				t.Fatal(err)
			}
			m.nextSaveRetry = time.Time{}
			m.MonitorTick(t.Context())
			if len(m.unsaved) != 0 {
				t.Fatal("backend monitor failed to retry after storage recovered")
			}
			m.SetHalted(true, "check for duplicate reports")
			state, err = st.LoadState()
			if err != nil || state == nil || len(state.Pending) != 0 || len(state.Positions) != 1-wantPositions || state.Cash != m.Cash() || state.Locks["storage"] == "" || state.Locks["daily"] == "" {
				t.Fatal("deferred settlement missing", state, err)
			}
			if len(st.LoadRecentOrders(10)) != wantOrders+1 || len(st.LoadRecentTrades(10)) != wantOrders || len(b.orders) != wantOrders+1 {
				t.Fatal("duplicate order, trade or broker submission")
			}
		})
	}
}

type lostCommitAck struct{ *store.SQLiteStore }

func (s lostCommitAck) SaveStateWithReport(st model.RuntimeState, order *model.Order, trade *model.TradeRecord) error {
	if err := s.SQLiteStore.SaveStateWithReport(st, order, trade); err != nil {
		return err
	}
	return errors.New("lost database acknowledgement")
}

func TestSQLiteAmbiguousCommitDoesNotDuplicateReports(t *testing.T) {
	_, st, mkt := executionDB(t)
	cfg := config.Default()
	m := NewManager(func() config.Config { return cfg }, mkt, &fakeBroker{mode: "paper"}, lostCommitAck{st}, nil, nil)
	if _, err := m.OpenManual(t.Context(), cfg.Market.Universe, "BTCUSDT", "LONG", 1000); err == nil {
		t.Fatal("missing storage error")
	}
	m.SetHalted(true, "review")
	if len(st.LoadRecentOrders(10)) != 1 || len(m.unsaved) != 0 {
		t.Fatal("duplicate report after lost acknowledgement")
	}
}
