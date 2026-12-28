package control

import (
	"bytes"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/store"
)

func TestFirstPasswordSingleWinnerAndDurability(t *testing.T) {
	t.Setenv("BT_CONTROL_TOKEN", "")
	t.Setenv("BT_AUTO_TRADE", "")
	db, err := store.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, err := Open(db.SQL())
	if err != nil {
		t.Fatal(err)
	}
	if s.Configured() || s.Valid("") {
		t.Fatal("unexpected defaults")
	}
	var group sync.WaitGroup
	var successes atomic.Int32
	const secret = "test-password-from-ui"
	for range 8 {
		group.Go(func() {
			if _, err := s.Password(0, "", secret); err == nil {
				successes.Add(1)
			} else if !errors.Is(err, ErrDenied) {
				t.Error(err)
			}
		})
	}
	group.Wait()
	if successes.Load() != 1 {
		t.Fatal("multiple anonymous writers")
	}
	token, err := s.Unlock(secret)
	if err != nil {
		t.Fatal(err)
	}
	var b []byte
	if err := db.SQL().QueryRow("SELECT value FROM terminal_control WHERE id=1").Scan(&b); err != nil || bytes.Contains(b, []byte(secret)) || bytes.Contains(b, []byte(token)) {
		t.Fatal("unexpected control record")
	}
	if _, err := db.SQL().Exec(`CREATE TRIGGER reject_permission BEFORE UPDATE ON terminal_control BEGIN SELECT RAISE(ABORT,'storage offline'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPermissions(1, token, "a", "live", config.Permissions{AutoTrade: true}); !errors.Is(err, ErrWrite) {
		t.Fatal(err)
	}
	if s.Version() != 1 || s.Permissions("a").AutoTrade {
		t.Fatal("published rejected settings")
	}
}

func TestLegacyAuthorizationAndAccountOverrides(t *testing.T) {
	t.Setenv("BT_CONTROL_TOKEN", "legacy-controller")
	t.Setenv("BT_AUTO_TRADE", "1")
	db, err := store.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, err := Open(db.SQL())
	if err != nil {
		t.Fatal(err)
	}
	if !s.Valid("legacy-controller") || !s.Permissions("b").AutoTrade {
		t.Fatal("compatibility")
	}
	if err := s.SetPermissions(0, "legacy-controller", "a", "demo", config.Permissions{}); err != nil {
		t.Fatal(err)
	}
	if s.Permissions("a").AutoTrade || !s.Permissions("b").AutoTrade {
		t.Fatal("account isolation")
	}
	token, err := s.Password(1, "legacy-controller", "replacement-controller")
	if err != nil || !s.Valid(token) || s.Valid("legacy-controller") {
		t.Fatal("legacy credential survived rotation")
	}
	if err := s.SetLive(2, token, true, "http://127.0.0.1:9999"); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Binance.MultiMarket = true
	cfg.Market.ProxyURL = "http://127.0.0.1:9998"
	s.Apply(&cfg)
	if cfg.Network().Validate(true) == nil {
		t.Fatal("unapproved proxy allowed")
	}
	cfg.Market.ProxyURL = "http://127.0.0.1:9999"
	s.Apply(&cfg)
	if !cfg.Binance.LiveTrading || cfg.Network().Validate(true) != nil {
		t.Fatal("proxy approval ignored")
	}
}
