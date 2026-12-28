package universehistory

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
	_ "modernc.org/sqlite"
)

func historyDB(t *testing.T, root string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(root, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func openTestHistory(t *testing.T, db *sql.DB, root string, clock *testClock) *Store {
	t.Helper()
	s, err := newSQLite(db, root, clock.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func sourceDay(t *testing.T, root, mode, market, body string) string {
	t.Helper()
	if mode != "" {
		root = filepath.Join(root, "trading", mode)
	}
	dir := filepath.Join(root, "universe-history", market)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "1970-01-01.jsonl")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSQLiteHistorySharedMigrationAndRestart(t *testing.T) {
	var clock testClock
	clock.at(100)
	root := t.TempDir()
	db := historyDB(t, root)
	const original = `{"at":0,"until":10,"symbols":["ETHUSDT","BTCUSDT"],"excluded":["SOLUSDT"]}
{"at":10,"until":20,"symbols":null,"repeat":true}`
	path := sourceDay(t, root, "", "spot", original)
	// A duplicate across environments with another ordering, and a matching
	// partial overlap, must not double count or leave a false discontinuity.
	sourceDay(t, root, "paper", "spot", `{"at":0,"until":20,"symbols":["BTCUSDT","ETHUSDT"],"excluded":["SOLUSDT"]}`)
	sourceDay(t, root, "demo", "spot", `{"at":15,"until":30,"symbols":["BTCUSDT","ETHUSDT"],"excluded":["SOLUSDT"]}
{"at":30,"until":40,"symbols":[]}`)
	sourceDay(t, root, "live", "spot", `{"at":45,"until":60,"symbols":["BTCUSDT"]}`)
	sourceDay(t, root, "live", "coinm", `{"at":0,"until":60,"symbols":["BNBUSD_PERP"]}`)
	s := openTestHistory(t, db, root, &clock)
	if raw, err := os.ReadFile(path); err != nil || string(raw) != original {
		t.Fatal("source changed", err)
	}
	var files, records int
	if err := db.QueryRow("SELECT files,records FROM universe_history_import").Scan(&files, &records); err != nil || files != 5 || records != 7 {
		t.Fatal(files, records, err)
	}
	check := func(s *Store) {
		t.Helper()
		got := mustRange(t, s, "spot", 0, 0)
		if len(got) != 3 || got[0].At != 0 || got[0].Until != 30 ||
			!slices.Equal(got[0].Symbols, []string{"BTCUSDT", "ETHUSDT"}) || !slices.Equal(got[0].Excluded, []string{"SOLUSDT"}) ||
			got[1].Symbols == nil || len(got[1].Symbols) != 0 || got[1].At != 30 || got[1].Until != 40 || got[2].At != 45 || got[2].Until != 60 {
			t.Fatalf("unexpected merged intervals %+v", got)
		}
		if first, last, err := s.Info("spot"); err != nil || first != 0 || last != 59 {
			t.Fatal(first, last, err)
		}
		if gap := mustRange(t, s, "spot", 40, 44); len(gap) != 0 {
			t.Fatal("invented coverage", gap)
		}
		if coin := mustRange(t, s, "coinm", 37, 37); len(coin) != 1 || coin[0].Symbols[0] != "BNBUSD_PERP" {
			t.Fatal(coin)
		}
		if rows := mustRange(t, s, "spot", 29, 30); len(rows) != 2 {
			t.Fatal("incorrect edge inclusion", rows)
		}
	}
	check(s)
	s.Close()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	sourceDay(t, root, "", "spot", "not valid anymore")
	db = historyDB(t, root)
	check(openTestHistory(t, db, root, &clock))
}

func TestSQLiteHistoryConflictOrInvalidInputRollsBack(t *testing.T) {
	var clock testClock
	clock.at(100)
	root := t.TempDir()
	db := historyDB(t, root)
	sourceDay(t, root, "paper", "spot", `{"at":15,"until":25,"symbols":["BTCUSDT"]}`)
	for _, bad := range []string{
		`{"at":10,"until":30,"symbols":["ETHUSDT"]}`,
		`{"at":20,"until":21,"symbols":["BTCUSDT"],"excluded":["ETHUSDT"]}`,
		`{"at":10,"until":11,"repeat":true}`,
		`{"at":10,"until":11,"symbols":[],"unknown":true}`,
		`{"at":10,"until":11,"symbols":["BTCUSDT","BTCUSDT"]}`,
		`{"at":10,"until":11,"symbols":["ETHUSDT"],"excluded":["ETHUSDT"]}`,
		`{"at":86399,"until":86401,"symbols":[]}`,
		`{"at":50`,
	} {
		path := sourceDay(t, root, "demo", "spot", bad)
		s, err := NewSQLite(db, root)
		if err == nil {
			s.Close()
			t.Fatalf("accepted %s", bad)
		}
		if !strings.Contains(err.Error(), filepath.Base(path)) {
			t.Fatal("missing source diagnostic", err)
		}
		if raw, err := os.ReadFile(path); err != nil || string(raw) != bad {
			t.Fatal("source changed", err)
		}
		var n int
		if err := db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name LIKE 'universe_history%'").Scan(&n); err != nil || n != 0 {
			t.Fatal("partial migration", n, err)
		}
	}
	sourceDay(t, root, "demo", "spot", `{"at":25,"until":30,"symbols":["ETHUSDT"]}`)
	s := openTestHistory(t, db, root, &clock)
	if got := mustRange(t, s, "spot", 0, 0); len(got) != 2 {
		t.Fatal(got)
	}
	s.Close()
	if _, err := db.Exec("DELETE FROM universe_history_import"); err != nil {
		t.Fatal(err)
	}
	if s, err := NewSQLite(db, root); err == nil {
		s.Close()
		t.Fatal("reimported after marker loss")
	}
}

func TestSQLiteHistoryObserveFlushAndGaps(t *testing.T) {
	root := t.TempDir()
	db := historyDB(t, root)
	var clock testClock
	clock.at(86390)
	s := openTestHistory(t, db, root, &clock)
	cfg := config.MarketConfig{Universe: "spot", RefreshIntervalSec: 10, ProxyURL: "private-proxy"}
	metas := []model.SymbolMeta{{Symbol: "BTCUSDT"}, {Symbol: "BNBUSDT", ExitOnly: true}}
	s.Observe(cfg, metas, true)
	clock.at(86410)
	s.Observe(cfg, metas, true)
	clock.at(86420)
	s.Observe(cfg, nil, false)
	clock.at(86423)
	for range 3 {
		got := mustRange(t, s, "spot", 86390, 0)
		if len(got) != 2 || got[0].At != 86390 || got[0].Until != 86420 || got[0].Symbols[0] != "BTCUSDT" ||
			got[0].Excluded[0] != "BNBUSDT" || got[1].Until != 86424 {
			t.Fatalf("unexpected pending data %+v", got)
		}
		got[0].Symbols[0] = "MUTATED"
	}
	s.Detach()
	clock.at(86460)
	s.Observe(cfg, metas, true)
	clock.at(86700)
	s.Close()
	if _, err := os.Stat(filepath.Join(root, "universe-history")); !os.IsNotExist(err) {
		t.Fatal("unexpected legacy writes", err)
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM universe_history WHERE members NOT LIKE '%private-proxy%'").Scan(&n); err != nil || n != 3 {
		t.Fatal("duplicate segments or private data", n, err)
	}
	s = openTestHistory(t, db, root, &clock)
	if first, last, err := s.Info("spot"); err != nil || first != 86390 || last != 86599 {
		t.Fatal(first, last, err)
	}
	rows := mustRange(t, s, "spot", 0, 0)
	h, err := strategyx.NewPoolHistory(rows)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := h.At(86423); ok {
		t.Fatal("covered offline duration")
	}
	if _, ok := h.At(86600); ok {
		t.Fatal("covered expired pool")
	}
	if err := s.appendInterval(interval{"spot", strategyx.PoolSnapshot{At: 86395, Until: 86401, Symbols: []string{"SOLUSDT"}}}); err == nil {
		t.Fatal("overwrote existing interval")
	}
	if data := mustRange(t, s, "spot", 86400, 86400); len(data) != 1 || data[0].Symbols[0] != "BTCUSDT" {
		t.Fatal("failed write changed history", data)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Range("spot", 0, 0); err == nil {
		t.Fatal("unavailable database treated as empty")
	}
}

func TestSQLiteHistoryPages(t *testing.T) {
	root := t.TempDir()
	db := historyDB(t, root)
	var clock testClock
	const count = 2*pageSize + 1
	clock.at(10000)
	var raw strings.Builder
	for i := range count {
		fmt.Fprintf(&raw, "{\"at\":%d,\"until\":%d,\"symbols\":[\"A%d\"]}\n", i*10, (i+1)*10, i)
	}
	sourceDay(t, root, "demo", "spot", raw.String())
	s := openTestHistory(t, db, root, &clock)
	got := mustRange(t, s, "spot", 5, count*10)
	if len(got) != count || got[pageSize].At != pageSize*10 || got[len(got)-1].Until != count*10 {
		t.Fatal("incorrect pagination", len(got))
	}
	if first, last, err := s.Info("spot"); err != nil || first != 0 || last != count*10-1 {
		t.Fatal(first, last, err)
	}
}
