package universehistory

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

type testClock struct{ nanos atomic.Int64 }

func (c *testClock) at(sec int64)   { c.nanos.Store(sec * int64(time.Second)) }
func (c *testClock) now() time.Time { return time.Unix(0, c.nanos.Load()) }

func mustRange(t *testing.T, s *Store, market string, from, to int64) []strategyx.PoolSnapshot {
	t.Helper()
	rows, err := s.Range(market, from, to)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestArchiveTracksTrueMembershipAcrossMidnightAndRestart(t *testing.T) {
	var clock testClock
	const midnight = 1700006400
	clock.at(midnight - 10)
	dir := t.TempDir()
	s := newStore(dir, clock.now)
	t.Cleanup(s.Close)
	cfg := config.MarketConfig{Universe: "spot", RefreshIntervalSec: 300, ProxyURL: "do-not-store"}
	first := []model.SymbolMeta{{Symbol: "SOLUSDT", ExitOnly: true}, {Symbol: "ETHUSDT", QuoteVolume24h: 456789}, {Symbol: "BTCUSDT"}}
	s.Observe(cfg, first, false)
	clock.at(midnight - 8)
	if got := mustRange(t, s, "spot", 0, 0); len(got) != 0 {
		t.Fatalf("refresh before discovery leaked pool: %+v", got)
	}
	// A discovery arriving at xx:xx:52.001 can first be used at xx:xx:53.
	clock.nanos.Add(int64(time.Millisecond))
	s.Observe(cfg, first, true)
	if got := mustRange(t, s, "spot", 0, 0); len(got) != 0 {
		t.Fatalf("subsecond lookahead: %+v", got)
	}
	clock.at(midnight - 2)
	s.Observe(cfg, first, true)
	first[1].Symbol = "MUTATED"
	clock.at(midnight + 5)
	s.Observe(cfg, []model.SymbolMeta{{Symbol: "BTCUSDT"}}, false)
	clock.at(midnight + 7)
	s.Observe(cfg, nil, true)
	clock.at(midnight + 10)
	s.Detach()
	cfg.Universe = "futures"
	clock.at(midnight + 15)
	s.Observe(cfg, []model.SymbolMeta{{Symbol: "OTHER"}}, true)
	clock.at(midnight + 18)
	rows := mustRange(t, s, "spot", midnight-5, midnight+30)
	if len(rows) != 3 || rows[0].At > midnight-5 || rows[0].Until != midnight+5 || !slices.Equal(rows[0].Symbols, []string{"BTCUSDT", "ETHUSDT"}) || !slices.Equal(rows[0].Excluded, []string{"SOLUSDT"}) ||
		rows[1].At != midnight+5 || rows[1].Until != midnight+7 || len(rows[1].Symbols) != 1 ||
		rows[2].At != midnight+7 || rows[2].Until != midnight+10 || rows[2].Symbols == nil || len(rows[2].Symbols) > 0 || rows[2].Unknown {
		t.Fatalf("history=%+v", rows)
	}
	// Reading the second day's file needs no previous day to decode it.
	sub := mustRange(t, s, "spot", midnight+1, midnight+1)
	if len(sub) != 1 || !slices.Equal(sub[0].Symbols, rows[0].Symbols) {
		t.Fatalf("day 2: %+v", sub)
	}
	sub[0].Symbols[0] = "CHANGED"
	if got := mustRange(t, s, "futures", 0, 0); len(got) != 1 || got[0].Until != midnight+19 || got[0].Symbols[0] != "OTHER" {
		t.Fatalf("live history=%+v", got)
	}
	s.Close()
	clock.at(midnight + 400)
	restored := newStore(dir, clock.now)
	defer restored.Close()
	start, end, err := restored.Info("spot")
	if err != nil || start != midnight-7 || end != midnight+9 {
		t.Fatalf("archive range: %d %d %v", start, end, err)
	}
	if got := mustRange(t, restored, "spot", 0, 0); len(got) != 3 || got[0].Symbols[0] != "BTCUSDT" {
		t.Fatalf("restart lost intervals: %+v", got)
	}
	if got := mustRange(t, restored, "futures", midnight+18, midnight+400); len(got) != 0 {
		t.Fatalf("restart carried stale data: %+v", got)
	}
	if _, _, err := restored.Info("../spot"); err == nil {
		t.Fatal("invalid archive market accepted")
	}
	files, err := filepath.Glob(filepath.Join(dir, "universe-history", "spot", "*.jsonl"))
	if err != nil || len(files) != 2 {
		t.Fatal(files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil || strings.Contains(string(data), "do-not-store") || strings.Contains(string(data), "456789") || !strings.Contains(string(data), `"repeat":true`) {
		t.Fatalf("unexpected archive data %s err=%v", data, err)
	}
}

func TestExpiredOrDisconnectedNeverExtendsByRefresh(t *testing.T) {
	var clock testClock
	clock.at(1000)
	s := newStore(t.TempDir(), clock.now)
	defer s.Close()
	cfg := config.MarketConfig{Universe: "margin", RefreshIntervalSec: 10}
	s.Observe(cfg, []model.SymbolMeta{{Symbol: "ETHUSDT"}}, true)
	clock.at(1010)
	s.Observe(cfg, nil, false)
	clock.at(1200)
	s.Observe(cfg, nil, false)
	clock.at(1300)
	s.Observe(cfg, nil, true)
	clock.at(1350)
	rows := mustRange(t, s, "margin", 0, 0)
	if len(rows) != 3 || rows[1].Until != 1140 || rows[2].At != 1300 {
		t.Fatalf("stale data extended: %+v", rows)
	}
	history, err := strategyx.NewPoolHistory(rows)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := history.At(1140); ok {
		t.Fatal("used expired membership")
	}
	if p, ok := history.At(1139); !ok || len(p.Symbols) > 0 {
		t.Fatal("known empty pool missing")
	}
	if _, ok := history.At(1351); ok {
		t.Fatal("current row leaked into future")
	}
}

func TestReadersAndSlowDiskDoNotBlockObserve(t *testing.T) {
	var clock testClock
	clock.at(180)
	s := newStore(t.TempDir(), clock.now)
	defer s.Close()
	cfg := config.MarketConfig{Universe: "coinm"}
	s.disk.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 8 {
			clock.at(int64(180 + i))
			s.Observe(cfg, []model.SymbolMeta{{Symbol: "BNBUSD_PERP"}}, true)
		}
	}()
	select {
	case <-done:
		s.disk.Unlock()
	case <-time.After(2 * time.Second):
		s.disk.Unlock()
		t.Fatal("archive IO blocked observation")
	}
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 12 {
				rows, err := s.Range("coinm", 180, 186)
				if err != nil || len(rows) != 1 || rows[0].At != 180 || rows[0].Until <= 186 || !slices.Equal(rows[0].Symbols, []string{"BNBUSD_PERP"}) {
					t.Errorf("inconsistent archive %+v %v", rows, err)
					return
				}
				rows[0].Symbols[0] = "NEW"
			}
		}()
	}
	wg.Wait()
}

func TestCorruptHistoryRejectedAndUnavailableDiskDoesNotStop(t *testing.T) {
	var clock testClock
	clock.at(12345)
	dir := t.TempDir()
	path := filepath.Join(dir, "universe-history", "spot")
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "1970-01-01.jsonl"), []byte(`{"at":10,"until":20,"repeat":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	s := newStore(dir, clock.now)
	defer s.Close()
	if _, err := s.Range("spot", 0, 0); err == nil {
		t.Fatal("missing prior pool treated as empty")
	}
	if err := os.WriteFile(filepath.Join(dir, "universe-history", "margin"), []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	s.Observe(config.MarketConfig{Universe: "margin"}, []model.SymbolMeta{{Symbol: "ETHUSDT"}}, true)
	clock.at(13000)
	s.Close()
	if _, err := s.Range("margin", 0, 0); err == nil {
		t.Fatal("unreadable archive treated as valid")
	}
}
