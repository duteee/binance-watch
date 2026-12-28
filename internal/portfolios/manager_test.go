package portfolios

import (
	"path/filepath"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
	"binance-trader/internal/trading"
)

func portfolioFixture(t *testing.T) (*config.Config, *store.Database, func() (*Manager, error)) {
	t.Helper()
	for _, k := range []string{"BT_MASTER_KEY", "BT_CONTROL_TOKEN", "BT_EXEC_MODE", "BT_AUTO_TRADE", "BINANCE_API_KEY", "BINANCE_API_SECRET", "BINANCE_DEMO_API_KEY", "BINANCE_DEMO_API_SECRET"} {
		t.Setenv(k, "")
	}
	dir := t.TempDir()
	db, err := store.OpenSQLite(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	c := config.Default()
	c.Binance.MultiMarket = true
	c.Execution.Mode = trading.Paper
	return &c, db, func() (*Manager, error) {
		m, err := Open(db, dir, filepath.Join(dir, "strategies"), func() config.Config { return c }, nil, nil)
		if err == nil {
			t.Cleanup(m.Close)
		}
		return m, err
	}
}

func TestInterruptedFirstBootAcceptsCorrectedMode(t *testing.T) {
	c, _, boot := portfolioFixture(t)
	c.Execution.Mode = trading.Demo
	if _, err := boot(); err == nil {
		t.Fatal("demo without a controller accepted")
	}
	c.Execution.Mode = trading.Paper
	m, err := boot()
	if err != nil {
		t.Fatal(err)
	}
	if m.Active().ID != "default-paper" {
		t.Fatal("unexpected fallback account")
	}
	if err = m.Create("forbidden", "demo", 0, "fake-key", "fake-secret"); err == nil {
		t.Fatal("signed credentials accepted without controller")
	}
	if err = m.Create("ignored", "paper", 100, "fake-key", "fake-secret"); err == nil {
		t.Fatal("paper credentials accepted")
	}
}

func TestStartupCannotAbandonLegacyOrLiveExposure(t *testing.T) {
	_, db, boot := portfolioFixture(t)
	old := db.Account("legacy")
	if err := old.SaveState(model.RuntimeState{Halted: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := boot(); err == nil {
		t.Fatal("bypassed legacy lock")
	}
	if err := old.SaveState(model.RuntimeState{}); err != nil {
		t.Fatal(err)
	}
	live := map[string]any{"Version": 1, "Mode": "live", "Account": "fixture", "Cash": 100,
		"Open": map[string]any{"held": struct{}{}}, "Pending": map[string]any{}}
	if err := db.Account("default-live").SavePortfolio(live, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := CheckOtherLive(db, ""); err == nil {
		t.Fatal("legacy bypassed live exposure")
	}
	if _, err := boot(); err == nil {
		t.Fatal("new paper account orphaned a live holding")
	}
	if err := CheckOtherLive(db, "default-live"); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyStartupResetsEnvironmentButRetainsBackground(t *testing.T) {
	for _, tc := range []struct {
		name       string
		background bool
	}{
		{"selected-only", false},
		{"background", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, db, boot := portfolioFixture(t)
			c.Binance.LiveTrading = true
			t.Setenv("BT_EXEC_MODE", "paper")
			t.Setenv("BT_CONTROL_TOKEN", "fixture-controller")
			t.Setenv("BINANCE_API_KEY", "fixture-key")
			t.Setenv("BINANCE_API_SECRET", "fixture-secret")
			m, err := boot()
			if err != nil {
				t.Fatal(err)
			}
			if err := m.Activate(t.Context(), "default-live", m.Active().Revision, "activate-live"); err != nil {
				t.Fatal(err)
			}
			if tc.background {
				if err := m.SetBackground(t.Context(), "default-live", m.Active().Revision, "background-on-live", true); err != nil {
					t.Fatal(err)
				}
			}
			m.Close()
			// An unchanged startup setting preserves an explicit selection.
			m, err = boot()
			if err != nil {
				t.Fatal(err)
			}
			if m.Active().ID != "default-live" {
				t.Fatal("same-mode restart lost the selected account")
			}
			m.Close()

			if err := CheckOtherLive(db, ""); err != nil {
				t.Fatal(err)
			}
			if err := RecordLegacyStartup(db); err != nil {
				t.Fatal(err)
			}
			if id, err := m.reg.Selected(); err != nil || id != "default-live" {
				t.Fatal("legacy run changed selection", id, err)
			}
			m, err = boot()
			if err != nil {
				t.Fatal(err)
			}
			if m.Active().ID != "default-paper" {
				t.Fatal("paper startup after legacy run selected live")
			}
			if live := directoryRow(t, m, "default-live"); live.Running != tc.background || live.Background != tc.background {
				t.Fatal("legacy run lost background choice or implicitly started live", live)
			}
		})
	}
}

func TestFirstStartupWithSelectedCustomLiveAccount(t *testing.T) {
	c, db, boot := portfolioFixture(t)
	c.Binance.LiveTrading = true
	t.Setenv("BT_CONTROL_TOKEN", "fixture-controller")
	m, err := boot()
	if err != nil {
		t.Fatal(err)
	}
	p, err := m.reg.Create("live fixture", "live", 0, "fixture-key", "fixture-secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Activate(t.Context(), p.ID, m.Active().Revision, "activate-live"); err != nil {
		t.Fatal(err)
	}
	if row := directoryRow(t, m, p.ID); !row.Halted || row.IdentityIssue == "" || row.ManuallyPaused || !row.Available {
		t.Fatal("a signed profile was allowed to open before identity verification", row)
	}
	m.Close()
	// Simulate an older database with a selection but no startup history.
	if _, err := db.SQL().Exec("DROP TABLE startup_mode"); err != nil {
		t.Fatal(err)
	}
	m, err = boot()
	if err != nil {
		t.Fatal(err)
	}
	if m.Active().ID != "default-paper" || len(m.Running()) != 1 {
		t.Fatal("paper startup implicitly selected a custom live account")
	}
	m.Close()

	// A startup override must still refuse to abandon live assets.
	if err := m.reg.Select(p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec("DELETE FROM startup_mode"); err != nil {
		t.Fatal(err)
	}
	liveAsset(t, db, p.ID)
	if _, err := boot(); err == nil {
		t.Fatal("first startup left a live asset unsupervised")
	}
	if id, err := m.reg.Selected(); err != nil || id != p.ID {
		t.Fatal("failed startup changed selection", id, err)
	}
	if mode, err := m.reg.StartupMode(); err != nil || mode != "" {
		t.Fatal("failed startup recorded a mode", mode, err)
	}
}

func TestChangedStartupModeRequiresFlatAccount(t *testing.T) {
	c, _, boot := portfolioFixture(t)
	t.Setenv("BT_CONTROL_TOKEN", "controller")
	t.Setenv("BINANCE_DEMO_API_KEY", "demo-key")
	t.Setenv("BINANCE_DEMO_API_SECRET", "demo-secret")
	m, err := boot()
	if err != nil {
		t.Fatal(err)
	}
	pending := trading.P2PRequest{Mode: "paper", Action: "PLACE", RequestID: "escrow-before-boot", Side: "BUY", Amount: 10, Price: 7.02, Fiat: "CNY", Asset: "USDT", ID: "sim-buy"}
	if _, err = m.Active().Desk.P2P(t.Context(), pending); err != nil {
		t.Fatal(err)
	}
	m.Close()
	c.Execution.Mode = trading.Demo
	if _, err = boot(); err == nil {
		t.Fatal("startup ignored pending escrow")
	}
	c.Execution.Mode = trading.Paper
	m, err = boot()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Active().Desk.P2P(t.Context(), trading.P2PRequest{Mode: "paper", Action: "CANCEL", ID: pending.RequestID}); err != nil {
		t.Fatal(err)
	}
	m.Close()
	c.Execution.Mode = trading.Demo
	m, err = boot()
	if err != nil {
		t.Fatal(err)
	}
	if m.Active().ID != "default-demo" {
		t.Fatal("explicit mode change ignored")
	}
	m.Close()
	t.Setenv("BINANCE_DEMO_API_KEY", "different-demo-key")
	if _, err = boot(); err == nil {
		t.Fatal("changed default credentials reused original book")
	}
}
