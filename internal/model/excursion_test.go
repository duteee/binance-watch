package model

import (
	"math"
	"testing"
)

func TestTradeExcursions(t *testing.T) {
	for _, tc := range []struct {
		side            string
		exit, high, low float64
		source          string
		mfe, mae        float64
	}{
		{"LONG", 100, 100, 100, "tracked", 0, 0},
		{"LONG", 100, 0, 0, "endpoints", 0, 0},
		{"LONG", 105, 115, 90, "tracked", 15, -10},
		{"SHORT", 85, 110, 95, "tracked", 15, -10},
		{"SHORT", 105, 90, 90, "tracked", 10, -5},
		{"LONG", 95, 120, 0, "endpoints", 0, -5},
		{"SHORT", 95, math.Inf(1), 80, "endpoints", 5, 0},
		{"LONG", 0, 110, 90, "", 0, 0},
		{"LONG", math.NaN(), 110, 90, "", 0, 0},
		{"BUY", 120, 110, 90, "", 0, 0},
	} {
		tr := TradeRecord{Side: tc.side, EntryPrice: 100, ExitPrice: tc.exit}
		tr.SetExcursions(tc.high, tc.low)
		if tr.ExcursionSource != tc.source || tr.MfePct != tc.mfe || tr.MaePct != tc.mae {
			t.Errorf("wrong excursions for %+v: %+v", tc, tr)
		}
	}
}

func TestExcursionRangeIncludesPricesBeforeScaleIn(t *testing.T) {
	p := Position{InitialPrice: 100, HighestPrice: 125, LowestPrice: 100, EntryPrice: 110}
	p.ObservePrice(99)
	tr := TradeRecord{Side: "LONG", EntryPrice: p.EntryPrice, ExitPrice: 110}
	tr.SetExcursions(p.ExcursionRange())
	if tr.ExcursionSource != "tracked" || math.Abs(tr.MfePct-15./110*100) > 1e-9 || tr.MaePct != -10 ||
		p.HighestPrice != 125 || p.LowestPrice != 100 {
		t.Fatal("wrong average basis or changed risk extrema", tr, p)
	}
}
