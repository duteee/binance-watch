package store_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/store"
	"binance-trader/internal/trading"
)

// Go through the real desk rather than serializing a test copy of its private
// state. Neither a migration nor a restart should strand a paper escrow.
func TestSQLitePaperEscrowRoundTrip(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "trading", "paper")
	cfg := config.Default()
	cfg.Execution.Mode = trading.Paper
	cfg.Binance.MultiMarket = true
	cfg.Binance.LiveTrading = false
	desk := func(s store.Store) *trading.Desk {
		t.Helper()
		d, err := trading.New(func() config.Config { return cfg }, dir, s, nil)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	request := trading.P2PRequest{Mode: trading.Paper, Action: "PLACE", RequestID: "paper-escrow-001", Side: "BUY", Amount: 10, Price: 7.02, Fiat: "CNY", Asset: "USDT", ID: "sim-buy"}
	if _, err := desk(nil).P2P(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(dir, "portfolio.json")
	before, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}

	for _, locked := range []float64{70.2, 0} {
		db, err := store.OpenSQLite(root)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		d := desk(db.Account("default-paper"))
		history, err := d.P2P(t.Context(), trading.P2PRequest{Mode: trading.Paper, Action: "HISTORY"})
		if err != nil || history.Locked["CNY"] != locked {
			t.Fatalf("expected CNY %v locked, got %v (%v)", locked, history.Locked, err)
		}
		if active, err := db.HasExposure("default-paper"); err != nil || active != (locked > 0) {
			t.Fatalf("expected active escrow=%v, got %v (%v)", locked > 0, active, err)
		}
		if locked > 0 {
			if _, err = d.P2P(t.Context(), trading.P2PRequest{Mode: trading.Paper, Action: "CANCEL", ID: request.RequestID}); err != nil {
				t.Fatal(err)
			}
		}
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if after, err := os.ReadFile(source); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("source portfolio changed after migration: %v", err)
	}
}
