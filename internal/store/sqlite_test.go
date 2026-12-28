package store

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"binance-trader/internal/model"
)

func openTestDB(t *testing.T, dir string) *Database {
	t.Helper()
	db, err := OpenSQLite(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}
func countRows(t *testing.T, db *Database, query string, expected int) {
	t.Helper()
	var got int
	if err := db.SQL().QueryRow(query).Scan(&got); err != nil || got != expected {
		t.Fatalf("%s got %d want %d err=%v", query, got, expected, err)
	}
}

func samplePortfolio(mode string, cash float64) map[string]any {
	return map[string]any{
		"Version": 1, "Account": "account-" + mode, "Mode": mode, "Cash": cash, "Peak": 1000, "DayStart": 1000, "Seq": 42,
		"Open": map[string]any{}, "Pending": map[string]any{}, "Quotes": map[string]any{}, "Assets": map[string]any{},
		"Rates": map[string]any{}, "Locks": map[string]any{},
	}
}
func writeSource(t *testing.T, path string, raw []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}
func TestSQLiteImportsAllAccountsExactlyOnce(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "旧数据 # 100%")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	runtime := model.RuntimeState{Cash: 321, Halted: true, Positions: []model.Position{{Symbol: "BTCUSDT", Qty: 1, EntryPrice: 100, Side: "LONG"}}}
	if err := SaveJSON(filepath.Join(dir, "state.json"), runtime); err != nil {
		t.Fatal(err)
	}
	for i, mode := range []string{"legacy", "paper", "demo", "live"} {
		folder := dir
		if mode != "legacy" {
			folder = filepath.Join(dir, "trading", mode)
			if err := os.MkdirAll(folder, 0700); err != nil {
				t.Fatal(err)
			}
			if err := SaveJSON(filepath.Join(folder, "portfolio.json"), samplePortfolio(mode, float64(100+i))); err != nil {
				t.Fatal(err)
			}
		}
		for _, table := range []string{"orders", "trades", "audit", "signals", "events"} {
			writeSource(t, filepath.Join(folder, table+".jsonl"), []byte(fmt.Sprintf("{\"id\":1}\n{\"id\":%d}\n{\"id\":", i+5)))
		}
	}
	orig := filepath.Join(dir, "trading", "paper", "orders.jsonl")
	initial, err := os.ReadFile(orig)
	if err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 2; pass++ {
		db := openTestDB(t, dir)
		countRows(t, db, "SELECT count(*) FROM import_rejects", 20)
		countRows(t, db, "SELECT count(*) FROM import_sources", 24)
		countRows(t, db, "SELECT count(*) FROM positions", 1)
		countRows(t, db, "SELECT count(*) FROM ledger_entries", 4)
		if st, err := db.Account("legacy").LoadState(); err != nil || st.Cash != 321 || !st.Halted {
			t.Fatalf("legacy %+v %v", st, err)
		}
		if has, err := db.HasExposure("legacy"); err != nil || !has {
			t.Fatal(has, err)
		}
		for i, id := range []string{"legacy", "default-paper", "default-demo", "default-live"} {
			s := db.Account(id)
			if items := s.LoadRecentOrders(0); len(items) != 2 || items[0].ID != int64(i+5) || items[1].ID != 1 {
				t.Fatalf("%s %v", id, items)
			}
			if len(s.LoadRecentSignals(0)) != 2 || len(s.LoadRecentTrades(0)) != 2 || len(s.LoadRecentAudits(0)) != 2 {
				t.Fatal("missing logs", id)
			}
			if id != "legacy" {
				raw, err := s.LoadPortfolio()
				if err != nil || !bytes.Contains(raw, []byte(fmt.Sprintf("\"Cash\": %d", 100+i))) {
					t.Fatal(id, string(raw), err)
				}
				if has, err := db.HasExposure(id); err != nil || has {
					t.Fatal(has, err)
				}
			}
		}
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := os.ReadFile(orig); err != nil || !bytes.Equal(initial, got) {
		t.Fatal("modified original", err)
	}
}

func TestMigrationRejectsOrphanedOrdersAndInvalidRuntime(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, "trading", "live")
	writeSource(t, filepath.Join(folder, "orders.jsonl"), []byte(`{"status":"FIL`))
	if db, err := OpenSQLite(dir); err == nil {
		db.Close()
		t.Fatal("truncated trading journal without snapshot accepted")
	}
	writeSource(t, filepath.Join(folder, "orders.jsonl"), []byte(`{"status":"FILLED","filledQty":1}`))
	if db, err := OpenSQLite(dir); err == nil {
		db.Close()
		t.Fatal("orphaned orders accepted")
	}
	if err := SaveJSON(filepath.Join(folder, "portfolio.json"), samplePortfolio("live", 57)); err != nil {
		t.Fatal(err)
	}
	pos := model.Position{Symbol: "BTCUSDT", Side: "LONG", Qty: 1, EntryPrice: 100}
	for _, positions := range [][]model.Position{{pos, pos}, {{}}, {{Symbol: "BTCUSDT", Side: "LONG", EntryPrice: 100}}} {
		if err := SaveJSON(filepath.Join(dir, "state.json"), model.RuntimeState{Cash: 25, Positions: positions}); err != nil {
			t.Fatal(err)
		}
		if db, err := OpenSQLite(dir); err == nil {
			db.Close()
			t.Fatal("ambiguous positions accepted", positions)
		}
	}
	if err := SaveJSON(filepath.Join(dir, "state.json"), model.RuntimeState{Cash: 25, Positions: []model.Position{pos}}); err != nil {
		t.Fatal(err)
	}
	db := openTestDB(t, dir)
	countRows(t, db, "SELECT count(*) FROM orders", 1)
	countRows(t, db, "SELECT count(*) FROM snapshots", 2)
}

func TestSQLiteMigrationFailureRollsBackAllSources(t *testing.T) {
	dir := t.TempDir()
	writeSource(t, filepath.Join(dir, "orders.jsonl"), []byte("{\"id\":27}\n"))
	bad := filepath.Join(dir, "trading", "live", "portfolio.json")
	writeSource(t, bad, []byte("{"))
	if db, err := OpenSQLite(dir); err == nil {
		db.Close()
		t.Fatal("corrupt book accepted")
	}
	if err := SaveJSON(bad, samplePortfolio("live", 100)); err != nil {
		t.Fatal(err)
	}
	db := openTestDB(t, dir)
	if orders := db.Account("legacy").LoadRecentOrders(0); len(orders) != 1 || orders[0].ID != 27 {
		t.Fatal(orders)
	}
}

func TestSQLitePortfolioCommitAndIsolation(t *testing.T) {
	db := openTestDB(t, t.TempDir())
	var mode string
	if err := db.SQL().QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatal(mode, err)
	}
	countRows(t, db, "PRAGMA synchronous", 2)
	countRows(t, db, "PRAGMA foreign_keys", 1)
	a, b := db.Account("paper-a"), db.Account("paper-b")
	if _, err := a.LoadPortfolio(); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	p := samplePortfolio("paper", 1000)
	p["Pending"] = map[string]any{"bt-1": struct{}{}}
	for _, s := range []*SQLiteStore{a, b} {
		if err := s.SavePortfolio(p, nil, nil); err != nil {
			t.Fatal(err)
		}
		if yes, err := s.HasClientOrder("bt-1"); err != nil || !yes {
			t.Fatal(yes, err)
		}
	}
	o := model.Order{ID: 1, ClientID: "bt-1", Symbol: "ETHUSDT", FilledQty: 2, Status: "PARTIALLY_FILLED"}
	p["Cash"] = 900.
	if err := a.SavePortfolio(p, &o, nil); err != nil {
		t.Fatal(err)
	}
	o.Status = "FILLED"
	o.FilledQty = 4
	p["Pending"] = map[string]any{}
	p["Cash"] = 1100.
	tr := model.TradeRecord{ID: 9, NetPnL: 100}
	if _, err := db.SQL().Exec("CREATE TRIGGER fail_trade BEFORE INSERT ON trades BEGIN SELECT RAISE(ABORT,'test'); END"); err != nil {
		t.Fatal(err)
	}
	if err := a.SavePortfolio(p, &o, &tr); err == nil {
		t.Fatal("commit accepted missing trade")
	}
	countRows(t, db, "SELECT count(*) FROM order_intents", 2)
	countRows(t, db, "SELECT count(*) FROM orders", 1)
	countRows(t, db, "SELECT count(*) FROM fills", 1)
	countRows(t, db, "SELECT sum(delta) FROM ledger_entries", -100)
	countRows(t, db, "SELECT cash FROM snapshots WHERE account_id='paper-a'", 900)
	if _, err := db.SQL().Exec("DROP TRIGGER fail_trade"); err != nil {
		t.Fatal(err)
	}
	if err := a.SavePortfolio(p, &o, &tr); err != nil {
		t.Fatal(err)
	}
	if err := a.AppendOrder(o); err != nil {
		t.Fatal(err)
	}
	countRows(t, db, "SELECT count(*) FROM fills", 2)
	countRows(t, db, "SELECT sum(qty) FROM fills", 4)
	countRows(t, db, "SELECT sum(delta) FROM ledger_entries", 100)
	if len(a.LoadRecentTrades(0)) != 1 || len(b.LoadRecentOrders(0)) != 0 || len(b.LoadRecentTrades(0)) != 0 {
		t.Fatal("account leak")
	}
	p["Pending"] = map[string]any{"bt-1": struct{}{}}
	if err := a.SavePortfolio(p, nil, nil); err == nil {
		t.Fatal("recycled client ID")
	}
	if err := a.SavePortfolio(samplePortfolio("live", 1000), nil, nil); err == nil {
		t.Fatal("mixed modes")
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if err := a.AppendEvent("test", "test"); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
	if err := b.AppendSignal(model.Signal{ID: 1}); err != nil {
		t.Fatal(err)
	}
	if err := b.AppendAudit(model.AuditEvent{ID: 2}); err != nil {
		t.Fatal(err)
	}
	if err := b.AppendEvent("saved", "ok"); err != nil {
		t.Fatal(err)
	}
}

func TestSQLiteExposureCases(t *testing.T) {
	db := openTestDB(t, t.TempDir())
	s := db.Account("x")
	for _, tc := range []struct {
		field, raw string
		blocked    bool
	}{
		{"Open", `{"BTCUSDT":{"Position":{"symbol":"BTCUSDT"}}}`, true},
		{"Pending", `{"bt-2":{}}`, true},
		{"P2P", `{"Orders":[{"status":"UNPAID"}]}`, true},
		{"P2P", `{"Orders":[{"status":"PAID"}]}`, true},
		{"P2P", `{"Orders":[{"status":"COMPLETED"}]}`, false},
		{"P2P", `{"Unknown":"ad"}`, true},
		{"Quotes", `{"q":{"status":"UNKNOWN"}}`, true},
		{"Quotes", `{"q":{"status":"PROCESS"}}`, true},
		{"Quotes", `{"q":{"status":"SUCCESS"}}`, false},
		{"Assets", `{"BTC":1}`, true},
		{"Assets", `{"BTC":0}`, false},
	} {
		p := samplePortfolio("paper", 1)
		p[tc.field] = json.RawMessage(tc.raw)
		if err := s.SavePortfolio(p, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got, err := db.HasExposure("x"); err != nil || got != tc.blocked {
			t.Fatal(tc, got, err)
		}
	}
}

func TestSQLiteBackupRestoreAndLock(t *testing.T) {
	dir := t.TempDir()
	db := openTestDB(t, dir)
	s := db.Account("legacy")
	if err := s.SaveState(model.RuntimeState{Cash: 17}); err != nil {
		t.Fatal(err)
	}
	path, err := db.Backup()
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SaveState(model.RuntimeState{Cash: 88}); err != nil {
		t.Fatal(err)
	}
	lock, err := LockWriter(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = RestoreSQLite(dir, path); err == nil {
		t.Fatal("restored during writer activity")
	}
	if err = lock.Close(); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	wrong := filepath.Join(t.TempDir(), "bad.sqlite3")
	writeSource(t, wrong, []byte("corrupt"))
	if err = RestoreSQLite(dir, wrong); err == nil {
		t.Fatal("restored corrupt database")
	}
	if err = RestoreSQLite(dir, path); err != nil {
		t.Fatal(err)
	}
	db = openTestDB(t, dir)
	st, err := db.Account("legacy").LoadState()
	if err != nil || st.Cash != 17 {
		t.Fatal(st, err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "backups", "before-restore*.sqlite3"))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	old, err := openConnection(files[0], imageReader)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	var cash float64
	if err = old.QueryRow("SELECT cash FROM snapshots WHERE account_id='legacy'").Scan(&cash); err != nil || cash != 88 {
		t.Fatal(cash, err)
	}
}

func TestSQLiteDoesNotClaimUnrelatedDatabase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, databaseName)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("CREATE TABLE other(id TEXT)"); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := OpenSQLite(dir); err == nil || !strings.Contains(err.Error(), "无法识别") {
		if got != nil {
			got.Close()
		}
		t.Fatal(err)
	}
}

func TestSQLiteLostDatabaseCannotReplayOldFiles(t *testing.T) {
	dir := t.TempDir()
	writeSource(t, filepath.Join(dir, "state.json"), []byte(`{"cash":100}`))
	db := openTestDB(t, dir)
	if err := db.Account("legacy").SaveState(model.RuntimeState{Cash: 777}); err != nil {
		t.Fatal(err)
	}
	backup, err := db.Backup()
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, databaseName)
	if err = os.Rename(target, target+".lost"); err != nil {
		t.Fatal(err)
	}
	if got, err := OpenSQLite(dir); err == nil {
		got.Close()
		t.Fatal("lost database was silently reconstructed from stale originals")
	}
	if err = RestoreSQLite(dir, backup); err != nil {
		t.Fatal(err)
	}
	db = openTestDB(t, dir)
	if st, err := db.Account("legacy").LoadState(); err != nil || st.Cash != 777 {
		t.Fatal(st, err)
	}
}

func TestSQLiteImportKeepsMoreThanDisplayWindow(t *testing.T) {
	dir := t.TempDir()
	var orders strings.Builder
	for i := 1; i <= maxRecent+1; i++ {
		fmt.Fprintf(&orders, "{\"id\":%d,\"clientOrderId\":\"bt-%d\"}\n", i, i)
	}
	writeSource(t, filepath.Join(dir, "trading", "paper", "orders.jsonl"), []byte(orders.String()))
	db := openTestDB(t, dir)
	s := db.Account("default-paper")
	rows := s.LoadRecentOrders(0)
	if len(rows) != maxRecent || rows[0].ID != maxRecent+1 || rows[len(rows)-1].ID != 2 {
		t.Fatalf("recent=%d", len(rows))
	}
	countRows(t, db, "SELECT count(*) FROM orders", maxRecent+1)
	if found, err := s.HasClientOrder("bt-1"); err != nil || !found {
		t.Fatal(found, err)
	}
	if found, err := db.Account("default-live").HasClientOrder("bt-1"); err != nil || found {
		t.Fatal(found, err)
	}
}

func TestSQLiteMissingSchemaFailsClosed(t *testing.T) {
	dir := t.TempDir()
	db := openTestDB(t, dir)
	if _, err := db.SQL().Exec("DROP TABLE trades"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := OpenSQLite(dir); err == nil {
		got.Close()
		t.Fatal("silently reopened an incomplete schema")
	}
}

func TestSQLiteDailyRetentionAndOfflineRestore(t *testing.T) {
	dir := t.TempDir()
	db := openTestDB(t, dir)
	manual, err := db.Backup()
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 10, 1, 1, 0, 0, 0, time.FixedZone("test", 8*3600))
	last := start.AddDate(0, 0, dailyBackupsKept)
	s := db.Account("legacy")
	for i := 0; i <= dailyBackupsKept; i++ {
		if err = s.SaveState(model.RuntimeState{Cash: float64(i)}); err != nil {
			t.Fatal(err)
		}
		if err = db.backupDailyAt(start.AddDate(0, 0, i)); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.SaveState(model.RuntimeState{Cash: 999}); err != nil {
		t.Fatal(err)
	}
	if err = db.backupDailyAt(last); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(manual); err != nil {
		t.Fatal("manual backup removed", err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "backups", "daily-*.sqlite3"))
	if err != nil || len(files) != dailyBackupsKept || filepath.Base(files[0]) != "daily-2026-10-01.sqlite3" {
		t.Fatal(files, err)
	}
	if err = RestoreSQLite(dir, files[len(files)-1]); err != nil {
		t.Fatal(err)
	}
	db = openTestDB(t, dir)
	st, err := db.Account("legacy").LoadState()
	if err != nil || st.Cash != dailyBackupsKept {
		t.Fatal(st, err)
	}
}

func TestLegacySQLiteReportsShareStateTransaction(t *testing.T) {
	db := openTestDB(t, t.TempDir())
	s := db.Account("legacy")
	if err := s.SaveState(model.RuntimeState{Cash: 25}); err != nil {
		t.Fatal(err)
	}
	order := &model.Order{ID: 1, ClientID: "client", FilledQty: 2}
	trade := &model.TradeRecord{ID: 2}
	end := model.RuntimeState{Cash: 50}
	if _, err := db.SQL().Exec("CREATE TRIGGER fail_order BEFORE INSERT ON orders BEGIN SELECT RAISE(ABORT,'test'); END"); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveStateWithReport(end, order, trade); err == nil {
		t.Fatal("missing report did not rollback")
	}
	if st, err := s.LoadState(); err != nil || st.Cash != 25 {
		t.Fatal(st, err)
	}
	countRows(t, db, "SELECT count(*) FROM ledger_entries", 1)
	countRows(t, db, "SELECT count(*) FROM trades", 0)
	if _, err := db.SQL().Exec("DROP TRIGGER fail_order"); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveStateWithReport(end, order, trade); err != nil {
		t.Fatal(err)
	}
	if st, err := s.LoadState(); err != nil || st.Cash != 50 {
		t.Fatal(st, err)
	}
	countRows(t, db, "SELECT count(*) FROM ledger_entries", 2)
	countRows(t, db, "SELECT count(*) FROM orders", 1)
	countRows(t, db, "SELECT count(*) FROM trades", 1)
}
