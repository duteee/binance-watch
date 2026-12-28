package main

import (
	"os"
	"path/filepath"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
	"binance-trader/internal/trading"
)

// Keep the CLI and the real bootstrap path under test without starting a feed,
// opening a listener, or allowing a test to use the operator's data directory.
func TestOfflineMigrationAndRestore(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, k := range []string{"BT_CONFIG", "BT_CONTROL_TOKEN", "BT_MASTER_KEY", "BT_EXEC_MODE", "BT_UNIVERSE", "BT_AUTO_TRADE", "BT_WEBHOOK_URL", "BINANCE_API_KEY", "BINANCE_API_SECRET", "BINANCE_DEMO_API_KEY", "BINANCE_DEMO_API_SECRET"} {
		t.Setenv(k, "")
	}
	c := config.Default()
	c.Execution.Mode = trading.Paper
	c.Binance.MultiMarket = true
	c.Risk.CapitalUSDT = 3000
	folder := filepath.Join("data", "trading", "paper")
	lib, err := strategyx.NewFileStore(filepath.Join("configs", "strategies"))
	if err != nil {
		t.Fatal(err)
	}
	if err = store.SaveJSON(filepath.Join("configs", "config.json"), c); err != nil {
		t.Fatal(err)
	}
	def := strategyx.DefaultStrategy(c)
	def.Enabled = true
	if err = lib.Create(def); err != nil {
		t.Fatal(err)
	}
	if _, err = trading.New(func() config.Config { return c }, folder, nil, nil); err != nil {
		t.Fatal(err)
	}
	legacy, err := store.NewFileStore("data")
	if err != nil {
		t.Fatal(err)
	}
	if err = legacy.AppendSignal(model.Signal{ID: 987, Symbol: "BTCUSDT"}); err != nil {
		t.Fatal(err)
	}
	if err = legacy.Close(); err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(folder, "portfolio.json")
	raw, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err = run("-migrate-only"); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(input); err != nil || string(b) != string(raw) {
			t.Fatal("migration changed the input ledger", err)
		}
	}
	paths, err := filepath.Glob(filepath.Join("data", "backups", "trader-*.sqlite3"))
	if err != nil || len(paths) != 2 {
		t.Fatal("backup count", len(paths), err)
	}
	if err = run("-restore-db", paths[0]); err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenSQLite("data")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if rows := db.Account("legacy").LoadRecentSignals(0); len(rows) != 1 || rows[0].ID != 987 {
		t.Fatal("missing or duplicated historical signals")
	}
	if rows := db.Account("default-paper").LoadRecentSignals(0); len(rows) != 0 {
		t.Fatal("legacy journal exposed in paper")
	}
	var selected string
	var cash float64
	var enabled bool
	if err = db.SQL().QueryRow(`SELECT account_id,cash,enabled FROM profile_selection
        JOIN snapshots USING(account_id) JOIN strategy_instances USING(account_id)
        WHERE strategy_id=?`, def.ID).Scan(&selected, &cash, &enabled); err != nil || selected != "default-paper" || cash != 3000 || !enabled {
		t.Fatal("incorrect initial selection or state", err)
	}
	var n int
	if err = db.SQL().QueryRow("SELECT count(*) FROM startup_mode").Scan(&n); err != nil || n != 0 {
		t.Fatal("migration must not be treated as a trading service startup", n, err)
	}
	if err = db.SQL().QueryRow(`SELECT count(*) FROM sqlite_schema WHERE type='table'
        AND name IN ('backtest_runs','universe_history','radar_events','strategy_versions','profiles')`).Scan(&n); err != nil || n != 5 {
		t.Fatal("incomplete CLI backup", err)
	}
}
