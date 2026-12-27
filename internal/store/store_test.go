package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"binance-trader/internal/model"
)

func testStore(t *testing.T, dir string) *FileStore {
	t.Helper()
	fs, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := fs.Close(); err != nil {
			t.Error(err)
		}
	})
	return fs
}

func TestRecentHistorySurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	fs := testStore(t, dir)
	for i := int64(1); i <= maxRecent+1; i++ {
		if err := fs.AppendOrder(model.Order{ID: i}); err != nil {
			t.Fatal(err)
		}
	}
	for _, err := range []error{fs.AppendTrade(model.TradeRecord{ID: 3}), fs.AppendAudit(model.AuditEvent{ID: 4}), fs.AppendSignal(model.Signal{ID: 5})} {
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(fs *FileStore) {
		t.Helper()
		orders := fs.LoadRecentOrders(0)
		if len(orders) != maxRecent || orders[0].ID != maxRecent+1 || orders[maxRecent-1].ID != 2 || fs.LoadRecentOrders(2)[1].ID != maxRecent {
			t.Fatal("recent orders lost, unbounded or out of order")
		}
		if fs.LoadRecentTrades(1)[0].ID != 3 || fs.LoadRecentAudits(1)[0].ID != 4 || fs.LoadRecentSignals(1)[0].ID != 5 {
			t.Fatal("wrong log")
		}
	}
	check(fs)
	if err := fs.Close(); err != nil {
		t.Fatal(err)
	}
	check(testStore(t, dir))
}

func TestFailedAppendIsNotCached(t *testing.T) {
	fs := testStore(t, t.TempDir())
	if err := fs.files["orders"].Close(); err != nil {
		t.Fatal(err)
	}
	if err := fs.AppendOrder(model.Order{ID: 1}); err == nil || len(fs.LoadRecentOrders(0)) != 0 {
		t.Fatal("phantom order")
	}
	if err := fs.Close(); err == nil {
		t.Fatal("missing close error")
	}
	if err := fs.AppendSignal(model.Signal{ID: 1}); !errors.Is(err, os.ErrClosed) || len(fs.LoadRecentSignals(0)) != 0 {
		t.Fatal("closed store accepted signal")
	}
}

func TestTruncatedLineDoesNotSwallowNextRecord(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "signals.jsonl"), []byte("{\"id\":4}\n{\"id\":"), 0600); err != nil {
		t.Fatal(err)
	}
	fs := testStore(t, dir)
	if rows := fs.LoadRecentSignals(0); len(rows) != 1 || rows[0].ID != 4 {
		t.Fatalf("first recovery missed history: %+v", rows)
	}
	if err := fs.AppendSignal(model.Signal{ID: 5}); err != nil {
		t.Fatal(err)
	}
	if err := fs.Close(); err != nil {
		t.Fatal(err)
	}
	if rows := testStore(t, dir).LoadRecentSignals(0); len(rows) != 2 || rows[0].ID != 5 || rows[1].ID != 4 {
		t.Fatalf("lost record: %+v", rows)
	}
}
