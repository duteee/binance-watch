package store

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"binance-trader/internal/model"
)

func radarSample(n int) model.RadarEvent {
	return model.RadarEvent{Universe: "spot", Symbol: "BTCUSDT", Price: float64(n),
		RadarReading: model.RadarReading{TS: time.Unix(int64(n), 0).UTC(), Tags: []string{"1m急涨"}}}
}

func openRadarDB(t *testing.T, db *Database) *RadarLog {
	t.Helper()
	log, err := NewSQLiteRadarLog(db.SQL(), db.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(log.Close)
	return log
}

func TestRadarEvidenceIsolatedAndPreservedAcrossRestart(t *testing.T) {
	root := t.TempDir()
	want := []model.RadarHit{
		{Rule: "rise", Threshold: 2, Value: 4, WindowSec: 30, CooldownSec: 5},
		{Rule: "volume", Threshold: 3, Value: 8, WindowSec: 15, BaselineMin: 10, RisePct: 2, MinRisePct: 1, CooldownSec: 30},
	}
	record := func(l *RadarLog) {
		l.Record(radarSample(1)) // 仅有标签的旧事件
		ev := radarSample(2)
		ev.Tags, ev.Hits = []string{"30s急涨", "量价齐升"}, slices.Clone(want)
		l.Record(ev)
		ev.Hits[0].Value = 999
		rows, _ := l.Recent("spot", 1)
		if len(rows) != 1 || !slices.Equal(rows[0].Hits, want) {
			t.Fatalf("shared input or lost evidence: %+v", rows)
		}
		rows[0].Hits[1].MinRisePct = 999
		if again, _ := l.Recent("spot", 1); !slices.Equal(again[0].Hits, want) {
			t.Fatal("Recent returned shared evidence")
		}
		l.Close()
	}
	check := func(l *RadarLog) {
		rows, failed := l.Recent("spot", 2)
		if failed || len(rows) != 2 || !slices.Equal(rows[0].Hits, want) ||
			rows[1].Hits != nil || !slices.Equal(rows[1].Tags, []string{"1m急涨"}) {
			t.Fatalf("incomplete replay of mixed versions: %+v", rows)
		}
	}
	record(NewRadarLog(root))
	legacy := NewRadarLog(root)
	check(legacy)
	legacy.Close()
	db := openTestDB(t, root)
	imported := openRadarDB(t, db)
	check(imported)
	record(imported)
	check(openRadarDB(t, db))
}

func TestSQLiteRadarGlobalImportOnce(t *testing.T) {
	root := t.TempDir()
	dir := func(mode string) string {
		if mode == "" {
			return filepath.Join(root, "radar")
		}
		return filepath.Join(root, "trading", mode, "radar")
	}
	files := map[string][]byte{}
	for mode, n := range map[string]int{"": 40, "paper": 20, "demo": 10, "live": 30} {
		var b bytes.Buffer
		for _, price := range []int{n, 1} { // shared historical sample across environments
			if err := json.NewEncoder(&b).Encode(radarSample(price)); err != nil {
				t.Fatal(err)
			}
		}
		b.WriteString("{") // an interrupted append should not modify the source file
		path := filepath.Join(dir(mode), "spot.jsonl")
		files[path] = b.Bytes()
		writeSource(t, path, b.Bytes())
	}
	db := openTestDB(t, root)
	if _, err := db.SQL().Exec(radarSchema + `CREATE TRIGGER fail_import BEFORE INSERT ON radar_import
		BEGIN SELECT RAISE(ABORT,'injected'); END`); err != nil {
		t.Fatal(err)
	}
	if l, err := NewSQLiteRadarLog(db.SQL(), root); err == nil {
		l.Close()
		t.Fatal("partial import accepted")
	}
	countRows(t, db, "SELECT count(*) FROM radar_events", 0)
	if _, err := db.SQL().Exec("DROP TRIGGER fail_import"); err != nil {
		t.Fatal(err)
	}
	log := openRadarDB(t, db)
	rows, failed := log.Recent("spot", 0)
	if failed || len(rows) != 5 {
		t.Fatal(rows, failed)
	}
	for i, price := range []float64{40, 30, 20, 10, 1} {
		if rows[i].Price != price {
			t.Fatal("market history in wrong order", rows)
		}
	}
	log.Record(radarSample(50))
	log.Close()
	for path, body := range files {
		if raw, err := os.ReadFile(path); err != nil || !bytes.Equal(raw, body) {
			t.Fatal("radar source was modified", path, err)
		}
	}
	raw, _ := json.Marshal(radarSample(60))
	writeSource(t, filepath.Join(dir("live"), "spot.jsonl"), raw)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openTestDB(t, root)
	again := openRadarDB(t, db)
	rows, failed = again.Recent("spot", 0)
	if failed || len(rows) != 6 || rows[0].Price != 50 {
		t.Fatal("stale source replayed", rows)
	}
	countRows(t, db, "SELECT retained FROM radar_import", 5)
}

func TestSQLiteRadarFullHistoryMigrationAndIndexedWindow(t *testing.T) {
	const observations = maxRecent + 118
	dir := t.TempDir()
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for i := 1; i <= observations; i++ {
		if err := enc.Encode(radarSample(i)); err != nil {
			t.Fatal(err)
		}
	}
	writeSource(t, filepath.Join(dir, "trading", "paper", "radar", "spot.jsonl"), b.Bytes())
	duplicate, err := json.Marshal(radarSample(1))
	if err != nil {
		t.Fatal(err)
	}
	writeSource(t, filepath.Join(dir, "radar", "spot.jsonl"), duplicate)
	db := openTestDB(t, dir)
	l := openRadarDB(t, db)
	rows, failed := l.Recent("spot", observations)
	if failed || len(rows) != maxRecent || rows[0].Price != observations || rows[len(rows)-1].Price != 119 {
		t.Fatal("unexpected migration window", len(rows), failed)
	}
	countRows(t, db, "SELECT retained FROM radar_import", observations)
	countRows(t, db, "SELECT count(*) FROM radar_events WHERE json_extract(body,'$.price')=1", 1)
	l.Record(radarSample(observations + 1))
	l.Close()
	// An unreadable historical row outside the window must not even be decoded.
	if _, err = db.SQL().Exec("UPDATE radar_events SET body='{}' WHERE seq=1"); err != nil {
		t.Fatal(err)
	}
	again := openRadarDB(t, db)
	if rows, failed = again.Recent("spot", 0); failed || len(rows) != maxRecent || rows[0].Price != observations+1 {
		t.Fatal("wrong restart window", len(rows), failed)
	}
	countRows(t, db, "SELECT count(*) FROM radar_events", observations+1)
}

func TestSQLiteRadarBoundsEachMarketAndRetainsNewAppends(t *testing.T) {
	db := openTestDB(t, t.TempDir())
	log := openRadarDB(t, db)
	for i := 0; i <= maxRecent; i++ {
		log.Record(radarSample(i))
	}
	f := radarSample(10)
	f.Universe = "futures"
	log.Record(f)
	log.Close()
	second := openRadarDB(t, db)
	second.Record(radarSample(maxRecent + 1))
	second.Close()
	third := openRadarDB(t, db)
	rows, failed := third.Recent("spot", 0)
	if failed || len(rows) != maxRecent || rows[0].Price != maxRecent+1 || rows[len(rows)-1].Price != 2 {
		t.Fatal("unexpected retained spot history", len(rows), failed)
	}
	countRows(t, db, "SELECT count(*) FROM radar_events WHERE universe='spot'", maxRecent+2)
	countRows(t, db, "SELECT count(*) FROM radar_events WHERE universe='futures'", 1)
	if _, err := os.Stat(filepath.Join(db.root, "radar")); !os.IsNotExist(err) {
		t.Fatal("unexpected radar files", err)
	}
}

func TestSQLiteRadarFailedWriteRetriedAsOneBatch(t *testing.T) {
	db := openTestDB(t, t.TempDir())
	openRadarDB(t, db).Close()
	// Drive the worker synchronously to avoid a timer race around the failure.
	log := newRadarLog()
	log.db = db.SQL()
	log.Record(radarSample(1))
	log.flush()
	if _, err := db.SQL().Exec(`CREATE TRIGGER fail_radar BEFORE INSERT ON radar_events
		WHEN json_extract(NEW.body,'$.price')=3 BEGIN SELECT RAISE(ABORT,'injected'); END`); err != nil {
		t.Fatal(err)
	}
	log.Record(radarSample(2))
	log.Record(radarSample(3))
	log.flush()
	if rows, failed := log.Recent("spot", 0); !failed || len(rows) != 3 {
		t.Fatal("lost live history after SQLite failure", rows)
	}
	countRows(t, db, "SELECT count(*) FROM radar_events", 1)
	if _, err := db.SQL().Exec("DROP TRIGGER fail_radar"); err != nil {
		t.Fatal(err)
	}
	log.Record(radarSample(4))
	log.flush()
	again := openRadarDB(t, db)
	if rows, failed := again.Recent("spot", 0); failed || len(rows) != 4 || rows[0].Price != 4 || rows[3].Price != 1 {
		t.Fatal("retry incomplete", rows)
	}
}

func TestSQLiteRadarRetriesOnlyUncommittedSuffix(t *testing.T) {
	db := openTestDB(t, t.TempDir())
	openRadarDB(t, db).Close()
	log := newRadarLog()
	log.db = db.SQL()
	if _, err := db.SQL().Exec(`CREATE TRIGGER fail_radar BEFORE INSERT ON radar_events
		WHEN json_extract(NEW.body,'$.price')=-1 BEGIN SELECT RAISE(ABORT,'injected'); END`); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= maxRecent; i++ {
		log.Record(radarSample(i))
	}
	log.Record(radarSample(-1))
	log.flush()
	countRows(t, db, "SELECT count(*) FROM radar_events", maxRecent)
	if _, err := db.SQL().Exec("DROP TRIGGER fail_radar"); err != nil {
		t.Fatal(err)
	}
	log.Record(radarSample(0))
	log.flush()
	countRows(t, db, "SELECT count(*) FROM radar_events", maxRecent+2)
	countRows(t, db, "SELECT count(*) FROM radar_events WHERE json_extract(body,'$.price')=-1", 1)
}

func TestSQLiteRadarDiskFailureBoundsRetryMemory(t *testing.T) {
	db := openTestDB(t, t.TempDir())
	openRadarDB(t, db).Close()
	log := newRadarLog()
	log.db = db.SQL()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	log.Record(radarSample(1))
	log.flush()
	for i := 2; i <= maxRadarRetry+2; i++ {
		log.Record(radarSample(i))
	}
	b := log.markets["spot"]
	if !b.failed || len(b.queued) != maxRadarRetry || b.dropped != 2 {
		t.Fatal("unbounded or silent retry overflow")
	}
	if rows, _ := log.Recent("spot", 1); len(rows) != 1 || rows[0].Price != maxRadarRetry+2 {
		t.Fatal("live window lost during disk failure")
	}
}
