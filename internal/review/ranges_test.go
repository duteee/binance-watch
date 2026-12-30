package review

import (
	"testing"
	"time"

	"binance-trader/internal/model"
)

func TestRebuildOnlyUsesCompleteMinutesAndPreservesRecordedExcursions(t *testing.T) {
	tr := model.TradeRecord{Mode: "paper", Universe: "futures", Symbol: "XYZ", Side: "SHORT", EntryPrice: 100, ExitPrice: 87,
		EntryTS: time.Unix(60, 1), ExitTS: time.Unix(241, 0)}
	cache := Ranges{}
	ok, err := cache.Collect(tr, func(limit int, end int64) ([]model.Candle, error) {
		if limit != 2 || end != 239999 {
			t.Fatalf("wrong bounds %d %d", limit, end)
		}
		return []model.Candle{{TS: 120, High: 111, Low: 90}, {TS: 180, High: 101, Low: 95}}, nil
	})
	if err != nil || !ok {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := cache.Save(dir); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := tr
	loaded.Apply(&got)
	if got.ExcursionSource != "klines" || got.MfePct != 13 || got.MaePct != -11 {
		t.Fatal(got)
	}
	for _, x := range []struct{ field, value string }{{"mode", "demo"}, {"universe", "spot"}, {"symbol", "OTHER"}} {
		got = tr
		switch x.field {
		case "mode":
			got.Mode = x.value
		case "universe":
			got.Universe = x.value
		case "symbol":
			got.Symbol = x.value
		}
		loaded.Apply(&got)
		if got.ExcursionSource != "endpoints" || got.MfePct != 13 || got.MaePct != 0 {
			t.Fatal(got)
		}
	}
	got = tr
	got.ExcursionSource = "tracked"
	loaded.Apply(&got)
	if got.MfePct != 0 || got.ExcursionSource != "tracked" {
		t.Fatal("overwrote measured zero")
	}
	got = tr
	got.MaePct = -3
	loaded.Apply(&got)
	if got.MaePct != -3 || got.MfePct != 0 {
		t.Fatal("overwrote historical values")
	}
}

func TestMissingMinuteDoesNotMasqueradeAsCompleteHistory(t *testing.T) {
	tr := model.TradeRecord{Mode: "live", Universe: "spot", Symbol: "XYZ", EntryTS: time.Unix(60, 0), ExitTS: time.Unix(180, 0)}
	for _, bad := range [][]model.Candle{
		{{TS: 60, High: 110, Low: 99}},
		{{TS: 0, High: 120, Low: 100}, {TS: 120, High: 110, Low: 99}},
		{{TS: 60, High: 90, Low: 99}, {TS: 120, High: 110, Low: 99}},
	} {
		cache := Ranges{}
		if _, err := cache.Collect(tr, func(int, int64) ([]model.Candle, error) { return bad, nil }); err == nil || len(cache) > 0 {
			t.Fatal(bad)
		}
	}
}
