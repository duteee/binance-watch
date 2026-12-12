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

func TestLedgerPartialClose(t *testing.T) {
	l := NewLedger(100000)
	l.OpenCharge("TESTUSDT", 10, 100, false) // fee 1
	// 分批平一半 @110：毛盈 50，开仓费分摊 0.5，平仓费 5*110*0.001=0.55
	r1 := l.SettlePartial("TESTUSDT", "LONG", 5, 100, 110)
	approx(t, "partial realized", r1, 50-0.5-0.55)
	rec := l.fees["TESTUSDT"]
	approx(t, "remaining fee", rec.amount, 0.5)
	approx(t, "remaining qty", rec.qty, 5)
	// 余下一半全平 @110：与分两笔结果一致于一次性全平（100-1-1.1=97.9）
	r2 := l.SettleClose("TESTUSDT", "LONG", 5, 100, 110)
	approx(t, "rest realized", r2, 50-0.5-0.55)
	approx(t, "total == full close", r1+r2, 100-1-1.1)
	approx(t, "cash == capital+realized", l.Cash(), 100000+r1+r2)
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
