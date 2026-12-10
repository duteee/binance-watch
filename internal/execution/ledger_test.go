package execution

import "testing"

func approx(t *testing.T, name string, got, want float64) {
	t.Helper()
	if got < want-1e-9 || got > want+1e-9 {
		t.Fatalf("%s: got %v want %v", name, got, want)
	}
}

func TestLedgerLongRoundTrip(t *testing.T) {
	l := NewLedger(100000)
	fee := l.OpenCharge("TESTUSDT", 10, 100, false)
	approx(t, "open fee", fee, 1)
	approx(t, "cash after open", l.Cash(), 98999)
	realized := l.SettleClose("TESTUSDT", "LONG", 10, 100, 110)
	approx(t, "realized", realized, 100-1-1.1)
	approx(t, "cash after close == capital+realized", l.Cash(), 100000+realized)
	approx(t, "realizedToday", l.RealizedToday(), realized)
	if len(l.fees) != 0 {
		t.Fatalf("fees should be cleared after settle, got %v", l.fees)
	}
}

func TestLedgerShortRoundTrip(t *testing.T) {
	l := NewLedger(100000)
	l.OpenCharge("TESTUSDT", 10, 100, true)
	approx(t, "cash after short open (margin only)", l.Cash(), 99000)
	realized := l.SettleClose("TESTUSDT", "SHORT", 10, 100, 90)
	approx(t, "realized", realized, 100-1-0.9)
	approx(t, "cash after close == capital+realized", l.Cash(), 100000+realized)
}

func TestLedgerRollDayResets(t *testing.T) {
	l := NewLedger(50000)
	l.OpenCharge("AUSDT", 1, 100, false)
	l.SettleClose("AUSDT", "LONG", 1, 100, 120)
	if l.RealizedToday() == 0 {
		t.Fatal("realizedToday should be non-zero before roll")
	}
	l.realizedDay = "2000-01-01"
	if !l.RollDayIfNeeded() {
		t.Fatal("expected rollover to report true")
	}
	approx(t, "realizedToday after roll", l.RealizedToday(), 0)
	if l.RollDayIfNeeded() {
		t.Fatal("second roll same day should be false")
	}
}
