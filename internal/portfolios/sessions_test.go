package portfolios

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
	"binance-trader/internal/trading"
)

func backgroundFixture(t *testing.T) (*Manager, string, func() (*Manager, error)) {
	t.Helper()
	_, _, boot := portfolioFixture(t)
	m, err := boot()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Create("second", "paper", 777, "", ""); err != nil {
		t.Fatal(err)
	}
	d, err := m.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range d.Accounts {
		if p.Name == "second" {
			return m, p.ID, boot
		}
	}
	t.Fatal("missing account")
	return nil, "", nil
}

func directoryRow(t *testing.T, m *Manager, id string) AccountInfo {
	t.Helper()
	d, err := m.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range d.Accounts {
		if a.ID == id {
			return a
		}
	}
	t.Fatal("account not listed")
	return AccountInfo{}
}

func runningDesk(t *testing.T, m *Manager, id string) *Session {
	t.Helper()
	for _, s := range m.Running() {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("missing desk %q", id)
	return nil
}

func backgroundPaper(t *testing.T, m *Manager, id string, enabled bool) {
	t.Helper()
	confirm := "background-on-paper"
	if !enabled {
		confirm = "background-off-paper"
	}
	if err := m.SetBackground(t.Context(), id, m.Active().Revision, confirm, enabled); err != nil {
		t.Fatal(err)
	}
}

func TestBackgroundHandoverReusesDeskAndRoutesCallbacks(t *testing.T) {
	m, b, _ := backgroundFixture(t)
	a := m.Active()
	var prepared, started, stopped, events []string
	m.Prepare = func(id string) error { prepared = append(prepared, id); return nil }
	m.SetEmitter(func(id, kind string, v any) {
		if kind != "audit" || v.(model.AuditEvent).Reason != id {
			t.Error("crossed audit event")
		}
		events = append(events, id)
		// This callback re-enters the manager during both start and drain.
		if m.Active() == nil || len(m.Running()) == 0 {
			t.Error("missing published session")
		}
		if _, err := m.List(); err != nil {
			t.Error(err)
		}
	})
	m.Start(func(s *Session) func() {
		started = append(started, s.ID)
		s.Desk.RecordAudit(model.AuditEvent{Reason: s.ID})
		return func() {
			s.Desk.RecordAudit(model.AuditEvent{Reason: s.ID})
			stopped = append(stopped, s.ID)
		}
	})
	m.Start(func(*Session) func() { t.Fatal("duplicate Start"); return nil })
	backgroundPaper(t, m, b, true)
	backgroundPaper(t, m, b, true)
	backgroundPaper(t, m, a.ID, true)
	if len(prepared) != 0 || len(stopped) != 0 || !slices.Equal(started, []string{a.ID, b}) {
		t.Fatal(prepared, started, stopped)
	}
	ordered := m.Running()
	if len(ordered) != 2 || ordered[0].ID >= ordered[1].ID {
		t.Fatal("expected stable ordering")
	}
	ordered[0] = nil
	second := runningDesk(t, m, b)
	if second.Desk.Cash() != 777 || a.Desk == second.Desk {
		t.Fatal("account balances or desk shared")
	}
	if err := second.Journal.AppendSignal(model.Signal{Symbol: "SECOND"}); err != nil {
		t.Fatal(err)
	}
	if len(a.Journal.LoadRecentSignals(10)) != 0 || len(second.Journal.LoadRecentSignals(10)) != 1 {
		t.Fatal("cross-account history")
	}
	if err := m.Rename(b, "second-renamed"); err != nil {
		t.Fatal(err)
	}
	if runningDesk(t, m, b).Name != "second-renamed" {
		t.Fatal("stale running snapshot")
	}
	if err := m.Activate(t.Context(), b, a.Revision, "activate-paper"); err != nil {
		t.Fatal(err)
	}
	active := m.Active()
	if active.Desk != second.Desk || active.Journal != second.Journal || active.Strategies != second.Strategies || active.Limits != second.Limits ||
		active.Revision == second.Revision || active.Revision == a.Revision {
		t.Fatal("handover rebuilt a desk or reused revision")
	}
	if err := m.Activate(t.Context(), a.ID, active.Revision, "activate-paper"); err != nil {
		t.Fatal(err)
	}
	if m.Active().Desk != a.Desk || m.Active().Revision == a.Revision || !slices.Equal(prepared, []string{b, a.ID}) || len(started) != 2 || len(stopped) != 0 {
		t.Fatal("switch restarted a running worker")
	}
	backgroundPaper(t, m, a.ID, false)
	if len(stopped) != 0 || m.Active().Background {
		t.Fatal("disabling selected background stopped foreground")
	}
	backgroundPaper(t, m, b, false)
	backgroundPaper(t, m, b, false)
	if !slices.Equal(stopped, []string{b}) || len(m.Running()) != 1 {
		t.Fatal("wrong drain", stopped)
	}
	m.Close()
	m.Close()
	if !slices.Equal(stopped, []string{b, a.ID}) || len(m.Running()) != 0 || !slices.Equal(events, []string{a.ID, b, b, a.ID}) {
		t.Fatal("unexpected callback sequence", events, stopped)
	}
	if err := m.SetBackground(t.Context(), b, m.Active().Revision, "background-on-paper", true); err == nil {
		t.Fatal("reopened after shutdown")
	}
}

func TestBackgroundExposureSurvivesRestart(t *testing.T) {
	m, b, boot := backgroundFixture(t)
	a := m.Active()
	req := trading.P2PRequest{Mode: "paper", Action: "PLACE", RequestID: "escrow-running-001", Side: "BUY", Amount: 10, Price: 7.02, Fiat: "CNY", Asset: "USDT", ID: "sim-buy"}
	if _, err := a.Desk.P2P(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if err := m.Activate(t.Context(), b, a.Revision, "activate-paper"); err == nil {
		t.Fatal("switched away without background opt-in")
	}
	backgroundPaper(t, m, a.ID, true)
	if err := m.Activate(t.Context(), b, a.Revision, "activate-paper"); err != nil {
		t.Fatal(err)
	}
	m.Close()
	m, err := boot()
	if err != nil {
		t.Fatal(err)
	}
	started := 0
	m.Start(func(*Session) func() { started++; return func() {} })
	if m.Active().ID != b || len(m.Running()) != 2 || started != 2 {
		t.Fatal("failed to recover workers")
	}
	if err := m.SetBackground(t.Context(), a.ID, m.Active().Revision, "background-off-paper", false); err == nil {
		t.Fatal("stopped unresolved exposure")
	}
	if err := m.Activate(t.Context(), a.ID, m.Active().Revision, "activate-paper"); err != nil {
		t.Fatal(err)
	}
	backgroundPaper(t, m, a.ID, false)
	if err := m.Activate(t.Context(), b, m.Active().Revision, "activate-paper"); err == nil {
		t.Fatal("left escrow unattended")
	}
	if _, err := m.Active().Desk.P2P(t.Context(), trading.P2PRequest{Mode: "paper", Action: "CANCEL", ID: req.RequestID}); err != nil {
		t.Fatal(err)
	}
	if err := m.Activate(t.Context(), b, m.Active().Revision, "activate-paper"); err != nil {
		t.Fatal(err)
	}
	if len(m.Running()) != 1 {
		t.Fatal("disabled worker retained")
	}
}

func TestBackgroundStartupModeChangeKeepsExistingSupervision(t *testing.T) {
	cfg, _, boot := portfolioFixture(t)
	t.Setenv("BT_CONTROL_TOKEN", "fixture-controller")
	t.Setenv("BINANCE_DEMO_API_KEY", "fixture-demo-key")
	t.Setenv("BINANCE_DEMO_API_SECRET", "fixture-demo-secret")
	m, err := boot()
	if err != nil {
		t.Fatal(err)
	}
	old := m.Active()
	backgroundPaper(t, m, old.ID, true)
	req := trading.P2PRequest{Mode: "paper", Action: "PLACE", RequestID: "escrow-startup-001", Side: "BUY", Amount: 10, Price: 7.02, Fiat: "CNY", Asset: "USDT", ID: "sim-buy"}
	if _, err := old.Desk.P2P(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	m.Close()
	cfg.Execution.Mode = trading.Demo
	m, err = boot()
	if err != nil {
		t.Fatal(err)
	}
	if m.Active().ID != "default-demo" || len(m.Running()) != 2 || runningDesk(t, m, old.ID).Desk.SwitchReady() == nil {
		t.Fatal("startup mode change dropped prior escrow")
	}
	m.Close()
	cfg.Execution.Mode = "off"
	if _, err := boot(); err == nil {
		t.Fatal("background preference overrode explicit off")
	}
}

func TestBackgroundPreflightPrecedesStrategyImport(t *testing.T) {
	_, db, boot := portfolioFixture(t)
	live := map[string]any{"Version": 1, "Mode": "live", "Account": "existing", "Cash": 100,
		"Open": map[string]any{"held": struct{}{}}, "Pending": map[string]any{}}
	if err := db.Account("default-live").SavePortfolio(live, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := boot(); err == nil {
		t.Fatal("unmanaged live exposure accepted")
	}
	var n int
	if err := db.SQL().QueryRow("SELECT count(*) FROM sqlite_schema WHERE name='strategy_import'").Scan(&n); err != nil || n != 0 {
		t.Fatal("failed startup claimed strategy ownership", n, err)
	}
}

func TestBackgroundDrainAndPersistenceFailureRollback(t *testing.T) {
	m, b, _ := backgroundFixture(t)
	rev := m.Active().Revision
	if err := m.SetBackground(t.Context(), b, "stale", "background-on-paper", true); err == nil {
		t.Fatal("accepted stale revision")
	}
	if err := m.SetBackground(t.Context(), b, rev, "background-on-live", true); err == nil {
		t.Fatal("accepted wrong environment")
	}
	var onDrain func(*Session)
	starts, stops := 0, 0
	m.Start(func(s *Session) func() {
		if s.ID != b {
			return func() {}
		}
		starts++
		return func() {
			stops++
			if onDrain != nil {
				onDrain(s)
			}
		}
	})
	if _, err := m.SQL().Exec(`CREATE TRIGGER reject_start BEFORE INSERT ON profile_background
		BEGIN SELECT RAISE(ABORT,'offline'); END`); err != nil {
		t.Fatal(err)
	}
	if err := m.SetBackground(t.Context(), b, rev, "background-on-paper", true); err == nil || starts != 0 || len(m.Running()) != 1 {
		t.Fatal("started without durable opt-in")
	}
	if _, err := m.SQL().Exec("DROP TRIGGER reject_start"); err != nil {
		t.Fatal(err)
	}
	backgroundPaper(t, m, b, true)
	second := runningDesk(t, m, b)
	m.Prepare = func(string) error { return errors.New("offline") }
	if err := m.Activate(t.Context(), b, rev, "activate-paper"); err == nil || stops != 0 || m.Active().Revision != rev {
		t.Fatal("unprepared handover")
	}
	request := trading.P2PRequest{Mode: "paper", Action: "PLACE", RequestID: "escrow-during-drain", Side: "BUY", Amount: 10, Price: 7.02, Fiat: "CNY", Asset: "USDT", ID: "sim-buy"}
	onDrain = func(s *Session) {
		if _, err := s.Desk.P2P(t.Context(), request); err != nil {
			t.Fatal(err)
		}
	}
	fail := func(ctx context.Context, want int) {
		t.Helper()
		if err := m.SetBackground(ctx, b, rev, "background-off-paper", false); err == nil {
			t.Fatal("stop should fail")
		}
		if starts != want+1 || stops != want || runningDesk(t, m, b).Desk != second.Desk || !directoryRow(t, m, b).Background {
			t.Fatal("did not resume old worker", starts, stops)
		}
	}
	fail(t.Context(), 1)
	onDrain = nil
	fail(t.Context(), 1)
	if _, err := second.Desk.P2P(t.Context(), trading.P2PRequest{Mode: "paper", Action: "CANCEL", ID: request.RequestID}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	onDrain = func(*Session) { cancel() }
	fail(ctx, 2)
	onDrain = nil
	if _, err := m.SQL().Exec(`CREATE TRIGGER reject_stop BEFORE DELETE ON profile_background
		BEGIN SELECT RAISE(ABORT,'offline'); END`); err != nil {
		t.Fatal(err)
	}
	fail(t.Context(), 3)
	if _, err := m.SQL().Exec("DROP TRIGGER reject_stop"); err != nil {
		t.Fatal(err)
	}
	backgroundPaper(t, m, b, false)
	if starts != 4 || stops != 4 || directoryRow(t, m, b).Running {
		t.Fatal(starts, stops)
	}
}

func TestBackgroundConcurrentOptInAndStrategyCounts(t *testing.T) {
	m, b, _ := backgroundFixture(t)
	rev := m.Active().Revision
	starts := 0
	m.Start(func(s *Session) func() { starts++; return func() {} })
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if err := m.SetBackground(t.Context(), b, rev, "background-on-paper", true); err != nil {
				t.Error(err)
			}
			if len(m.Running()) != 2 {
				t.Error("inconsistent running snapshot")
			}
		})
	}
	wg.Wait()
	if starts != 2 {
		t.Fatal("duplicate worker", starts)
	}
	if err := m.Archive(b); err == nil {
		t.Fatal("archived running account")
	}
	second := runningDesk(t, m, b)
	def := strategyx.DefaultStrategy(config.Default())
	def.Enabled = true
	if err := second.Strategies.Create(def); err != nil {
		t.Fatal(err)
	}
	if err := second.Desk.PauseEntries("testing"); err != nil {
		t.Fatal(err)
	}
	if v := directoryRow(t, m, b); !v.Halted || !v.Running || !v.Background || v.ActiveStrategies != 1 {
		t.Fatal(v)
	}
	if v := directoryRow(t, m, m.Active().ID); v.ActiveStrategies != 0 || v.Halted {
		t.Fatal("cross-account status", v)
	}
	backgroundPaper(t, m, b, false)
	if m.Archive(b) == nil {
		t.Fatal("archived account with an enabled strategy")
	}
	def.Enabled = false
	if err := second.Strategies.Save(def); err != nil {
		t.Fatal(err)
	}
	if err := m.Archive(b); err != nil {
		t.Fatal(err)
	}
	if m.SetBackground(t.Context(), b, rev, "background-on-paper", true) == nil {
		t.Fatal("enabled archived account")
	}
}

// No exchange operations are invoked. A persisted converted asset is sufficient
// to verify that a live ledger cannot be abandoned during startup or handover.
func liveAsset(t *testing.T, db *store.Database, id string) {
	t.Helper()
	s := db.Account(id)
	raw, err := s.LoadPortfolio()
	if err != nil {
		t.Fatal(err)
	}
	var image map[string]any
	if err = json.Unmarshal(raw, &image); err != nil {
		t.Fatal(err)
	}
	image["Assets"], image["Rates"] = map[string]float64{"ETH": 1}, map[string]float64{"ETH": 100}
	if err = s.SavePortfolio(image, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestBackgroundLiveRecoveryAndMissingDemo(t *testing.T) {
	for _, selectedDemo := range []bool{false, true} {
		name := "inactive"
		if selectedDemo {
			name = "selected"
		}
		t.Run(name, func(t *testing.T) {
			c, db, boot := portfolioFixture(t)
			c.Binance.LiveTrading = true
			t.Setenv("BT_CONTROL_TOKEN", "fixture-controller")
			t.Setenv("BT_AUTO_TRADE", "1")
			t.Setenv("BINANCE_API_KEY", "fixture-key")
			t.Setenv("BINANCE_API_SECRET", "fixture-secret")
			t.Setenv("BINANCE_DEMO_API_KEY", "fixture-demo-key")
			t.Setenv("BINANCE_DEMO_API_SECRET", "fixture-demo-secret")
			m, err := boot()
			if err != nil {
				t.Fatal(err)
			}
			if d, err := m.List(); err != nil || !d.AutoTrade || len(m.Running()) != 1 {
				t.Fatal("implicit signed activation", err)
			}
			for _, mode := range []string{"live", "demo"} {
				if err := m.SetBackground(t.Context(), "default-"+mode, m.Active().Revision, "background-on-"+mode, true); err != nil {
					t.Fatal(err)
				}
			}
			if selectedDemo {
				if err := m.Activate(t.Context(), "default-demo", m.Active().Revision, "activate-demo"); err != nil {
					t.Fatal(err)
				}
			}
			m.Close()
			liveAsset(t, db, "default-live")
			if CheckOtherLive(db, "") == nil {
				t.Fatal("legacy startup bypassed live exposure")
			}
			t.Setenv("BINANCE_DEMO_API_SECRET", "")
			m, err = boot()
			if err != nil {
				t.Fatal(err)
			}
			if m.Active().ID != "default-paper" || len(m.Running()) != 2 {
				t.Fatal("lost live supervision or promoted unrelated live account")
			}
			if v := directoryRow(t, m, "default-demo"); v.Available || v.Running || !v.Background || v.Reason == "" {
				t.Fatal(v)
			}
			if v := directoryRow(t, m, "default-live"); !v.Available || !v.Running || !v.Background {
				t.Fatal(v)
			}
			if err := m.SetBackground(t.Context(), "default-live", m.Active().Revision, "background-off-live", false); err == nil {
				t.Fatal("abandoned live assets")
			}
			if err := m.SetBackground(t.Context(), "default-demo", m.Active().Revision, "background-off-demo", false); err != nil {
				t.Fatal(err)
			}
			m.Close()
			c.Binance.LiveTrading = false
			if _, err := boot(); err == nil {
				t.Fatal("live recovery bypassed authorization")
			}
			c.Binance.LiveTrading = true
			t.Setenv("BINANCE_API_KEY", "fixture-replaced")
			if _, err := boot(); err == nil {
				t.Fatal("replaced live key accepted")
			}
			t.Setenv("BINANCE_API_KEY", "fixture-key")
			t.Setenv("BT_CONTROL_TOKEN", "")
			if _, err := boot(); err == nil {
				t.Fatal("restored signed exposure without control token")
			}
		})
	}
}
