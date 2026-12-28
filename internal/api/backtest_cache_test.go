package api

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func newBacktestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func openBacktests(t *testing.T, db *sql.DB, account string) *backtestJobs {
	t.Helper()
	b := new(backtestJobs)
	if err := b.attach(db, account); err != nil {
		t.Fatal(err)
	}
	return b
}

func finishReport(t *testing.T, b *backtestJobs, id, report string) {
	t.Helper()
	ctx, job, err := b.start(t.Context(), backtestInfo{ID: id, Name: "策略", Portfolio: true})
	if err != nil {
		t.Fatal(err)
	}
	if msg := b.finish(ctx, job, []byte(report), ""); msg != "" {
		t.Fatal(msg)
	}
	if job.result != nil || job.size != len(report) || job.info.State != "completed" {
		t.Fatal("expected SQLite-backed metadata without retained report")
	}
}

func TestBacktestCacheScopedAndRestored(t *testing.T) {
	db := newBacktestDB(t)
	reports := map[string]string{"A": `{"bars":1}`, "B": `{"bars":2}`}
	for account, report := range reports {
		b := openBacktests(t, db, account)
		if len(b.recent) != 0 {
			t.Fatal("new account inherited history")
		}
		finishReport(t, b, exampleJobID, report)
	}
	for account, report := range reports {
		b := openBacktests(t, db, account)
		if len(b.recent) != 1 || !b.recent[0].info.Portfolio || b.recent[0].result != nil {
			t.Fatal("restart did not recover job metadata")
		}
		if data, err := b.result(exampleJobID); err != nil || string(data) != report {
			t.Fatalf("wrong account report %q, %v", data, err)
		}
		if _, _, err := b.start(t.Context(), backtestInfo{ID: exampleJobID}); err == nil {
			t.Fatal("duplicate job accepted after restart")
		}
		if err := b.attach(db, "other"); err == nil {
			t.Fatal("allowed account rebinding")
		}
	}
}

func TestBacktestCacheInterruptedAndCancelled(t *testing.T) {
	db := newBacktestDB(t)
	b := openBacktests(t, db, "A")
	_, active, err := b.start(t.Context(), backtestInfo{ID: "active"})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.attach(db, "A"); err != nil || b.recent[0].info.State != "running" {
		t.Fatal("idempotent attach interrupted a running task")
	}
	other := openBacktests(t, db, "B")
	finishReport(t, other, "active", `{"bars":3}`)
	ctx, job, err := b.start(t.Context(), backtestInfo{ID: "cancelled"})
	if err != nil {
		t.Fatal(err)
	}
	job.cancel()
	b.finish(ctx, job, []byte("{}"), "")
	active.cancel() // Simulate a process exit before the worker commits.
	b = openBacktests(t, db, "A")
	if len(b.recent) != 2 || b.recent[0].info.State != "cancelled" ||
		b.recent[1].info.State != "failed" || !strings.Contains(b.recent[1].info.Error, "重启") {
		t.Fatal("unexpected terminal states after restart")
	}
	for _, j := range b.recent {
		if data, err := b.result(j.info.ID); data != nil || err != nil {
			t.Fatal("unexpected report", err)
		}
	}
	if data, err := other.result("active"); err != nil || string(data) != `{"bars":3}` {
		t.Fatal("unrelated account report changed", err)
	}
}

func TestBacktestCachePrunesByCompletion(t *testing.T) {
	db := newBacktestDB(t)
	b := openBacktests(t, db, "A")
	other := openBacktests(t, db, "B")
	finishReport(t, other, "other", "{}")
	ctx, first, err := b.start(t.Context(), backtestInfo{ID: "oldest"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxRecentBacktests+2; i++ {
		finishReport(t, b, fmt.Sprint(i), "{}")
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM backtest_runs WHERE account_id='A'").Scan(&count); err != nil || count != maxRecentBacktests+1 {
		t.Fatal("did not keep exactly eight terminal jobs plus running", count, err)
	}
	b.finish(ctx, first, []byte("{}"), "")
	b = openBacktests(t, db, "A")
	if len(b.recent) != maxRecentBacktests || b.recent[0].info.ID != "oldest" {
		t.Fatal("completion order lost across restart")
	}
	if data, err := b.result("2"); data != nil || err != nil {
		t.Fatal("old result retained", err)
	}
	if data, err := other.result("other"); err != nil || string(data) != "{}" {
		t.Fatal("cross-account eviction", err)
	}
	full := &backtestJob{size: maxBacktestBytes}
	if jobs := retainBacktests([]*backtestJob{full, {size: 1}}); len(jobs) != 1 || jobs[0] != full {
		t.Fatal("uncompressed size limit not enforced")
	}
}

func TestBacktestCacheRejectsCorruptResults(t *testing.T) {
	db := newBacktestDB(t)
	b := openBacktests(t, db, "A")
	finishReport(t, b, exampleJobID, "{}")
	for _, invalid := range [][]byte{[]byte("invalid gzip"), packBacktest([]byte("xx")), packBacktest([]byte("[1]"))} {
		if _, err := db.Exec("UPDATE backtest_runs SET report=?", invalid); err != nil {
			t.Fatal(err)
		}
		if data, err := b.result(exampleJobID); err == nil || data != nil {
			t.Fatal("corrupt result served")
		}
	}
}

func TestBacktestCacheUnavailable(t *testing.T) {
	db := newBacktestDB(t)
	b := openBacktests(t, db, "A")
	ctx, j, err := b.start(t.Context(), backtestInfo{ID: "existing"})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err = b.start(t.Context(), backtestInfo{ID: "new"}); err == nil {
		t.Fatal("accepted unrecorded background job")
	}
	b.finish(ctx, j, []byte("{}"), "")
	if data, err := b.result("existing"); err != nil || string(data) != "{}" {
		t.Fatal("existing report unavailable despite in-memory fallback", err)
	}
}
