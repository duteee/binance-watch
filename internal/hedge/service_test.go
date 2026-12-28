package hedge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"binance-trader/internal/network"
	"binance-trader/internal/venue"
)

func legacyJournal(t *testing.T, dir string, b *Book) {
	t.Helper()
	b.Mode = "live"
	b.Paused = false
	sum := sha256.Sum256([]byte("live|test-key"))
	d := diskBook{Binding: hex.EncodeToString(sum[:]), State: b.State}
	if err := writeJSON(filepath.Join(dir, "state.json"), d); err != nil {
		t.Fatal(err)
	}
}

func TestExitOnlyRequiresNonemptyOriginalJournal(t *testing.T) {
	dir := t.TempDir()
	b, v, c := setupDrill()
	if _, err := NewService(b.cfg, dir, "test-key", nil, network.Policy{}); err == nil {
		t.Fatal("paper wallet was allowed")
	}
	if _, err := NewService(b.cfg, dir, "test-key", v, network.Policy{}); err == nil {
		t.Fatal("missing ledger accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "state.json")); !os.IsNotExist(err) {
		t.Fatal("recovery created a new book")
	}
	delete(b.Positions, c.Symbol)
	legacyJournal(t, dir, b)
	if _, err := NewService(b.cfg, dir, "test-key", v, network.Policy{}); err == nil {
		t.Fatal("empty ledger accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "events.jsonl")); !os.IsNotExist(err) {
		t.Fatal("unexpected event log")
	}
}

func TestRestartQueriesEntryWithoutResubmission(t *testing.T) {
	// Simulate the last entry fill having happened before this upgrade, with
	// its response missing on disk. The worker can query but not reissue it.
	dir := t.TempDir()
	old, v, c := setupDrill()
	p := old.Positions[c.Symbol]
	p.Plan.Strategy = "E"
	p.Phase = "OPENING"
	p.Perp = 0
	old.Pending = &venue.Request{Symbol: c.Symbol, Leg: venue.PerpBuy, ID: "original", Qty: 10}
	old.Candidates = json.RawMessage(`[{"symbol":"TESTUSDT","strategy":"E"}]`)
	old.Screen = json.RawMessage(`{"symbols":["TESTUSDT"]}`)
	legacyJournal(t, dir, old)
	if _, err := NewService(old.cfg, dir, "other-key", v, network.Policy{}); err == nil {
		t.Fatal("account binding ignored")
	}
	s, err := NewService(old.cfg, dir, "test-key", v, network.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.j.lock.Close()
	if _, err := NewService(old.cfg, dir, "test-key", v, network.Policy{}); err == nil {
		t.Fatal("second writer allowed")
	}
	s.book.now = old.now
	view, err := s.Current()
	if err != nil || !view.ExitOnly || !view.Paused || len(view.Candidates) > 0 || len(view.Screen) > 0 || view.Positions[c.Symbol].Phase != "EXITING" {
		t.Fatal("unsafe restore", err, view)
	}
	if err = s.book.manage(context.Background(), nil); err == nil || len(v.IDs) > 0 {
		t.Fatal("unverified entry was resent")
	}
	v.Reports["original"] = venue.Result{ID: "order", Qty: 10, Price: 100, FeesKnown: true}
	if err = s.book.manage(context.Background(), nil); err != nil || len(v.IDs) != 3 || len(s.book.Positions) != 0 || s.book.Pending != nil {
		t.Fatal(err, s.book.Recent)
	}
	if len(s.book.Candidates) == 0 || len(s.book.Screen) == 0 {
		t.Fatal("lost archive metadata")
	}
	if err = s.book.manage(context.Background(), nil); err != nil || len(v.IDs) != 3 {
		t.Fatal("duplicate exit")
	}
}

func TestRetiredNoFreshEntries(t *testing.T) {
	b, v, c := setupDrill()
	ctx := context.Background()
	h := &Service{book: b}
	for _, action := range []string{"resume", "open", "reset-drawdown"} {
		ctl := Control{Action: action, Confirm: "drill-" + action}
		if h.Command(ctx, ctl) == nil || h.control(ctx, ctl) == nil {
			t.Fatal("reactivation allowed", action)
		}
	}
	b.Positions[c.Symbol].Phase = "EXITING"
	for _, leg := range []venue.Leg{venue.PerpBuy, venue.MarginSell, venue.Borrow, venue.Leg("NEW")} {
		if err := b.issue(ctx, c.Symbol, leg, 1, 10); err == nil || b.Pending != nil || len(b.Recent) != 0 || len(v.IDs) > 0 {
			t.Fatal("issued prohibited leg", leg)
		}
	}
	delete(b.Positions, c.Symbol)
	b.Paused = false
	b.process(ctx, feedResult{end: c.TS, basis: map[string]float64{c.Symbol: -.06}})
	if len(v.IDs) > 0 || len(b.Positions) != 0 {
		t.Fatal("a price update produced a new position")
	}
}

func TestExistingExitRulesAndDeadlines(t *testing.T) {
	for _, name := range []string{"E", "F"} {
		b, v, c := setupDrill()
		p := b.Positions[c.Symbol]
		p.Plan.Strategy = name
		p.Plan.Basis = -.04
		b.now = func() time.Time { return time.Unix(c.TS+300, 0) }
		v.now = b.now
		b.process(context.Background(), feedResult{end: c.TS + 300, basis: map[string]float64{c.Symbol: -.01}})
		if name == "F" {
			if len(v.IDs) != 0 || p.Plan.Deadline() != c.TS+8*3600 {
				t.Fatal("wrong legacy deadline")
			}
			b.now = func() time.Time { return time.Unix(p.Plan.Deadline(), 0) }
			v.now = b.now
			v.Assets[c.Symbol].LastMS = b.now().UnixMilli()
			if err := b.manage(context.Background(), nil); err != nil {
				t.Fatal(err)
			}
		}
		if len(v.IDs) != 3 || len(b.Positions) != 0 {
			t.Fatal(name, b.Recent)
		}
	}
}

func TestUnknownLegDoesNotBlockVerifiedExitElsewhere(t *testing.T) {
	b, v, c := setupDrill()
	ctx := context.Background()
	first := c.Symbol
	c.Symbol = "OTHERUSDT"
	b.Positions[c.Symbol] = &Position{Plan: Decision{EntryRecord: c, Qty: 3, Gross: 600}, Phase: "EXITING", Fees: map[string]float64{}}
	v.Assets[c.Symbol] = &wallet{Spot: 100, Perp: 100, Free: 3, Principal: 3, LastMS: c.TS * 1000, BorrowMS: c.TS * 1000}
	b.Pending = &venue.Request{Leg: venue.Borrow, Symbol: c.Symbol, ID: "old-loan", Qty: 3}
	b.Emergency = true
	if err := b.manage(ctx, nil); err == nil || b.Positions[first] != nil || !b.uncertain(c.Symbol) || !b.Paused {
		t.Fatal(err, b.Recent)
	}
	v.Reports["old-loan"] = venue.Result{ID: "receipt", Qty: 3}
	h := &Service{book: b}
	ctl := Control{Action: "resolve", Symbol: c.Symbol, RequestID: "wrong"}
	if h.control(ctx, ctl) == nil {
		t.Fatal("stale acknowledgement")
	}
	ctl.RequestID = "old-loan"
	if err := h.control(ctx, ctl); err != nil || len(b.Positions) > 0 || b.Gross != 0 {
		t.Fatal("failed to resolve", err)
	}
	if h.control(ctx, ctl) == nil {
		t.Fatal("double resolution")
	}
}

func TestRejectOldScannerAndUnknownOptions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profile.json")
	cfg := example()
	cfg.PaperScan = 2
	cfg.Symbols = nil
	if err := writeJSON(path, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("old scanner accepted")
	}
	if err := os.WriteFile(path, []byte(`{"resume":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("unknown option accepted")
	}
}
