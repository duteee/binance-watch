package execution

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
)

func recordLegacyJournal(t *testing.T, db *store.Database, m *Manager, saved, live *[]model.Activity) {
	t.Helper()
	db.SetJournalAnnotator(func(account string, record any) []byte {
		var facts *[]model.Activity
		switch v := record.(type) {
		case model.Order:
			facts = v.JournalActivities
		case model.AuditEvent:
			facts = v.JournalActivities
		}
		if facts != nil {
			for _, a := range *facts {
				if a.Original == nil {
					t.Error("missing publication binding", a.Key)
					continue
				}
				if a.Original.CaptureFirst && a.Original.Snapshot.Load() == nil {
					a.Original.Snapshot.Store(a.Key)
				}
				if a.Original.Snapshot.Load() != a.Key {
					t.Error("journal lost original publication", a.Key)
				}
			}
			*saved = append(*saved, (*facts)...)
			raw, err := json.Marshal(facts)
			if err != nil {
				t.Error(err)
			}
			return raw
		}
		return nil
	})
	m.onEvent = func(kind string, value any) {
		switch kind {
		case "activity":
			a := value.(model.Activity)
			if a.Original != nil && !a.Original.CaptureFirst {
				a.Original.Snapshot.Store(a.Key)
			} else if a.Original == nil || a.Original.Snapshot.Load() != a.Key {
				t.Error("publication lost journal binding", a.Key)
			}
			*live = append(*live, a)
		case "order":
			if value.(model.Order).JournalActivities != nil {
				t.Fatal("journal data exposed on order callback")
			}
		case "audit":
			if value.(model.AuditEvent).JournalActivities != nil {
				t.Fatal("journal data exposed on audit callback")
			}
		}
	}
}

func TestJournalRetriesOriginalNoticesWithFailedSettlement(t *testing.T) {
	db, st, mkt := executionDB(t)
	b := &fakeBroker{mode: "paper"}
	m := NewManager(config.Default, mkt, b, st, nil, nil)
	var projected, live []model.Activity
	recordLegacyJournal(t, db, m, &projected, &live)
	if _, err := db.SQL().Exec(`CREATE TRIGGER fail_notice BEFORE INSERT ON orders BEGIN SELECT RAISE(ABORT,'test'); END`); err != nil {
		t.Fatal(err)
	}
	sig := model.Signal{Symbol: "BTCUSDT", Side: "LONG", Price: 100, StrategyID: "strat"}
	order, err := m.OpenFromSignalWithSize(t.Context(), sig, 100)
	if err == nil || order == nil || order.JournalActivities != nil || len(st.LoadRecentOrders(10)) != 0 {
		t.Fatal("settlement did not roll back", order, err)
	}
	if _, err := db.SQL().Exec("DROP TRIGGER fail_notice"); err != nil {
		t.Fatal(err)
	}
	m.nextSaveRetry = time.Time{}
	m.MonitorTick(t.Context())
	var committed string
	if err := db.SQL().QueryRow(`SELECT json_extract(body,'$._notice') FROM orders WHERE client_id=?`, order.ClientID).Scan(&committed); err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(live)
	if err != nil || len(live) != 2 || len(b.orders) != 1 || len(st.LoadRecentOrders(10)) != 1 || committed != string(want) {
		t.Fatal("retry changed or duplicated the execution", b.orders, committed, live)
	}
}

func TestJournalMatchesSubmittedFilledAndRejectedExit(t *testing.T) {
	db, st, mkt := executionDB(t)
	b := &fakeBroker{mode: "paper"}
	m := NewManager(config.Default, mkt, b, st, nil, nil)
	var saved, live []model.Activity
	recordLegacyJournal(t, db, m, &saved, &live)
	sig := model.Signal{Symbol: "BTCUSDT", Side: "LONG", Price: 100, StrategyID: "strat", StrategyName: "test", RuleID: "entry"}
	entry, err := m.OpenFromSignalWithSize(t.Context(), sig, 100)
	if err != nil || entry.JournalActivities != nil {
		t.Fatal(entry, err)
	}
	p := m.Positions()[0]
	trigger := StrategyExitActivity(p, strategyx.Event{Kind: "exit", RuleID: "exit", Price: 100, Time: 1}, false)
	trigger.Mode = b.mode
	trigger.Original = new(model.ActivityPublication)
	m.emit("activity", trigger)
	b.failClose = true
	if _, _, err = m.ExitPosition(t.Context(), ExitRequest{Symbol: sig.Symbol, Fraction: 1, TriggerActivity: &trigger, Reason: "private"}); err == nil {
		t.Fatal("missing rejection")
	}
	if len(saved) != 5 || saved[0].Original.CaptureFirst || !saved[1].Original.CaptureFirst || saved[4].Original.CaptureFirst ||
		saved[2].RuleID != "exit" || saved[4].Kind != "order.rejected" ||
		saved[4].StrategyID != sig.StrategyID || saved[4].Reason != "" || !slices.Equal(saved, live) {
		t.Fatal("replay mismatch", saved, live)
	}
	if orders := st.LoadRecentOrders(10); len(orders) != 1 || orders[0].JournalActivities != nil {
		t.Fatal("failed order entered the journal or metadata leaked", orders)
	}
}

func TestJournalKeepsTerminalPartialAndLateProtectionReceipts(t *testing.T) {
	db, st, mkt := executionDB(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/fapi/v1/algoOrder" {
			t.Error("unexpected order submission", r.URL.Path)
		}
		fmt.Fprintf(w, `{"clientAlgoId":%q,"algoStatus":"NEW"}`, r.FormValue("clientAlgoId"))
	}))
	defer srv.Close()
	cfg := config.Default()
	cfg.Binance.APIBase, cfg.Market.Universe = srv.URL, "futures"
	cfg.Risk.TakeProfitPct, cfg.Risk.StopLossPct = 5, 2
	b := &BinanceBroker{cfg: cfg, client: srv.Client(), enabled: true}
	m := NewManager(func() config.Config { return cfg }, mkt, b, st, nil, nil)
	var saved, live []model.Activity
	recordLegacyJournal(t, db, m, &saved, &live)
	// A lookup after restart has no proof of the original dispatch time.
	in := model.OrderIntent{ClientID: "owned", Symbol: "BTCUSDT", Mode: "live", Universe: "futures", Side: "BUY",
		Kind: "OPEN", OrderType: "LIMIT_IOC", Qty: 2, TickSize: .1, RefPrice: 100, Signal: model.Signal{Side: "LONG"}, TS: time.Now()}
	m.pending[in.Symbol] = in
	o, _, err := m.settle(t.Context(), in, model.Order{Status: "EXPIRED", FilledQty: 1, FilledPx: 100}, nil, nil)
	if err != nil || o.Status != "PARTIALLY_FILLED" || o.JournalActivities != nil {
		t.Fatal(o, err)
	}
	if len(saved) != 4 || saved[2].Original.CaptureFirst || saved[3].Original.CaptureFirst ||
		saved[0].Key != "owned/PARTIALLY_FILLED/1" || saved[1].Key != "owned/EXPIRED/1" ||
		saved[2].ClientID != "owned-0" || saved[3].ClientID != "owned-1" || !slices.Equal(saved, live) {
		t.Fatal("replay mismatch", saved, live)
	}
}

func TestLegacyOrderActivityPreservesStrategyAndDirection(t *testing.T) {
	m, b, _, sig := safetyPrepare()
	sig.Side, sig.StrategyName, sig.RuleID = "SHORT", "test", "short"
	var got []model.Activity
	var trades []model.TradeRecord
	m.onEvent = func(kind string, data any) {
		if kind == "trade" {
			trades = append(trades, data.(model.TradeRecord))
		}
		if kind != "activity" {
			return
		}
		if !m.mu.TryLock() {
			t.Fatal("activity callback ran under the ledger lock")
		}
		m.mu.Unlock()
		a := data.(model.Activity)
		if a.Kind == "order.submitting" && (len(m.RiskSnapshot().Pending) != 1 || len(b.orders)*2 != len(got)) {
			t.Fatal("submission must follow reservation and precede the broker", a)
		}
		got = append(got, a)
	}
	safetyOpen(t, m, sig)
	if _, _, err := m.ClosePositionFraction(t.Context(), sig.Symbol, "策略分批止盈:private", .5); err != nil {
		t.Fatal(err)
	}
	if n := m.CloseAll(t.Context(), "紧急全平"); n != 1 {
		t.Fatal(n)
	}
	if len(got) != 6 || got[3].Reason != "策略分批止盈" || got[5].Reason != "紧急全平" {
		t.Fatal(got)
	}
	if len(trades) != 2 || trades[0].Universe != "futures" || trades[1].Universe != "futures" || trades[1].StrategyID != sig.StrategyID {
		t.Fatal("incomplete trade attribution", trades)
	}
	for i, a := range got {
		kind, side, action := "order.submitting", "SELL", "OPEN"
		if i%2 == 1 {
			kind = "order.filled"
			if a.FilledQty != a.Qty || a.ClientID != got[i-1].ClientID || a.Key == got[i-1].Key {
				t.Fatal("invalid fill", a)
			}
		}
		if i >= 2 {
			side, action = "BUY", "CLOSE"
		}
		if a.Kind != kind || a.Symbol != sig.Symbol || a.Universe != "futures" || a.Mode != "live" || a.Side != side || a.Action != action ||
			a.StrategyID != sig.StrategyID || a.StrategyName != sig.StrategyName || a.RuleID != sig.RuleID || a.TS.IsZero() || strings.Contains(a.Reason, "private") {
			t.Fatalf("wrong attribution at %d: %+v", i, a)
		}
	}
}

func TestLegacyDrawdownResetEmitsOnSuccessOnly(t *testing.T) {
	m, _, _, _ := safetyPrepare()
	var got []model.Activity
	m.onEvent = func(kind string, data any) {
		if kind == "activity" {
			if !m.mu.TryLock() {
				t.Fatal("reset activity ran under the ledger lock")
			}
			m.mu.Unlock()
			got = append(got, data.(model.Activity))
		}
	}
	m.locks["drawdown"] = "drawdown"
	if m.ResetDrawdown() == nil || len(got) != 0 {
		t.Fatal("failed reset was announced", got)
	}
	m.locks["manual"] = "manual"
	if err := m.ResetDrawdown(); err != nil || len(got) != 1 || got[0].Kind != "risk.reset" || got[0].Key == "" || got[0].Mode != "live" {
		t.Fatal(err, got)
	}
}

func TestLegacyRejectedExitActivityDoesNotDiscloseError(t *testing.T) {
	m, b, _, sig := safetyPrepare()
	safetyOpen(t, m, sig)
	b.failClose = true
	var got []model.Activity
	m.onEvent = func(kind string, data any) {
		if kind == "activity" {
			got = append(got, data.(model.Activity))
		}
	}
	if _, _, err := m.ClosePosition(t.Context(), sig.Symbol, "private"); err == nil {
		t.Fatal("expected a rejected close")
	}
	if len(got) != 2 || got[0].Kind != "order.submitting" || got[1].Kind != "order.rejected" || got[1].Reason != "" ||
		got[1].FilledQty != 0 || got[1].ClientID != got[0].ClientID || got[1].StrategyID != sig.StrategyID {
		t.Fatal(got)
	}
}
