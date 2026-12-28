package trading

import (
	"bytes"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

func TestRiskReadsCannotMovePeakOrTripPersistentLocks(t *testing.T) {
	for _, queries := range []int{0, 50} {
		c := tradingConfig(t, Paper)
		c.Risk.CapitalUSDT = 1000
		c.Risk.MaxOrderUSDT = 1200
		c.Risk.DailyLossLimitUSDT = 100
		c.Risk.MaxDrawdownPct = 10
		d := fakeDesk(t, &c, t.TempDir(), &atomic.Int64{})
		d.lastReconcile = time.Now()
		before, err := os.ReadFile(d.path)
		if err != nil {
			t.Fatal(err)
		}
		d.s.Cash = 2000
		for i := 0; i < queries; i++ {
			if d.View().Risk.BudgetWarning == "" || d.RiskSnapshot().Halted {
				t.Fatal("advisory must not halt")
			}
		}
		d.s.Cash = 800
		for i := 0; i < queries; i++ {
			if !d.View().Risk.Halted || d.RiskSnapshot().CanResume {
				t.Fatal("unsafe projection")
			}
		}
		after, err := os.ReadFile(d.path)
		if err != nil || !bytes.Equal(before, after) || d.s.Peak != 1000 || len(d.s.Locks) != 0 {
			t.Fatal("a read mutated risk state")
		}
		d.poll(t.Context())
		d.s.Cash = 1000
		if d.s.Locks["daily"] == "" || d.s.Locks["drawdown"] == "" || d.s.Peak != 1000 || !d.Halted() {
			t.Fatalf("queries=%d: backend poll failed to retain risk locks: %+v", queries, d.s.Locks)
		}
	}
}

func TestRiskDayAndResumeAreOwnedByDesk(t *testing.T) {
	c := tradingConfig(t, Paper)
	d := fakeDesk(t, &c, t.TempDir(), &atomic.Int64{})
	d.s.Day = "2000-01-01"
	d.s.Locks["daily"] = "expired"
	d.SetHalted(true, "test")
	if !d.View().Risk.CanResume || d.s.Day != "2000-01-01" || d.s.Locks["daily"] == "" {
		t.Fatal("view advanced the ledger")
	}
	d.poll(t.Context())
	if d.s.Day != today() || d.s.Locks["daily"] != "" || !d.RiskSnapshot().CanResume {
		t.Fatal(d.RiskSnapshot())
	}
	d.closingAll++
	if d.RiskSnapshot().CanResume || d.Resume("early") == nil {
		t.Fatal("emergency exit still running")
	}
	d.closingAll--
	if d.Resume("review") != nil || d.RiskSnapshot().CanResume {
		t.Fatal(d.RiskSnapshot())
	}
}
