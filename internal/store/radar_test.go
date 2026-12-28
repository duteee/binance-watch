package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"binance-trader/internal/model"
)

func TestRadarLogRestartAndBoundedHistory(t *testing.T) {
	dir := t.TempDir()
	l := NewRadarLog(dir)
	ev := model.RadarEvent{Universe: "spot", Symbol: "BTCUSDT", Price: 90,
		RadarReading: model.RadarReading{TS: time.Now().UTC(), Tags: []string{"5m急跌"}}}
	l.Record(ev)
	ev.Tags[0] = "1m急涨"
	ev.Universe = "futures"
	for i := 1; i <= maxRecent+10; i++ {
		ev.Price = float64(i)
		l.Record(ev)
	}
	l.Close()
	l.Record(ev) // A late callback cannot race shutdown or append another event.
	l.Close()
	f, err := os.OpenFile(filepath.Join(dir, "radar", "spot.jsonl"), os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("{"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	second := NewRadarLog(dir)
	defer second.Close()
	spot, failed := second.Recent("spot", 10)
	if failed || len(spot) != 1 || spot[0].Tags[0] != "5m急跌" || !spot[0].TS.Equal(ev.TS) {
		t.Fatal("failed to recover spot history", spot)
	}
	spot[0].Tags[0] = "changed"
	again, _ := second.Recent("spot", 10)
	if again[0].Tags[0] != "5m急跌" {
		t.Fatal("returned shared tags")
	}
	history, failed := second.Recent("futures", maxRecent+100)
	if failed || len(history) != maxRecent || history[0].Price != maxRecent+10 || history[maxRecent-1].Price != 11 {
		t.Fatalf("unexpected history size/order: %d", len(history))
	}
	ev.Universe = "spot"
	ev.Price = 200
	second.Record(ev)
	second.Close()
	third := NewRadarLog(dir)
	defer third.Close()
	last, _ := third.Recent("spot", 1)
	if len(last) != 1 || last[0].Price != 200 {
		t.Fatal(last)
	}
}

func TestRadarLogStorageFailureKeepsMemoryAndRetries(t *testing.T) {
	dir := t.TempDir()
	// Simulate a storage outage with a regular file in place of the directory.
	block := filepath.Join(dir, "radar")
	if err := os.WriteFile(block, []byte("blocked"), 0600); err != nil {
		t.Fatal(err)
	}
	l := NewRadarLog(dir)
	defer l.Close()
	l.Record(model.RadarEvent{Universe: "futures", Symbol: "ETHUSDT", Price: 100})
	until := time.Now().Add(4 * time.Second)
	for {
		rows, failed := l.Recent("futures", 1)
		if len(rows) != 1 {
			t.Fatal("lost live record", rows)
		}
		if failed {
			break
		}
		if time.Now().After(until) {
			t.Fatal("write error not reported")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := os.Rename(block, filepath.Join(dir, "offline")); err != nil {
		t.Fatal(err)
	}
	l.Record(model.RadarEvent{Universe: "futures", Symbol: "ETHUSDT", Price: 90})
	l.Close()
	again := NewRadarLog(dir)
	defer again.Close()
	rows, failed := again.Recent("futures", 10)
	if failed || len(rows) != 2 || rows[0].Price != 90 || rows[1].Price != 100 {
		t.Fatalf("retry did not persist the complete buffer: %+v", rows)
	}
}
