package notify

import (
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"binance-trader/internal/store"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func spoolLedger(t *testing.T) *sql.DB {
	t.Helper()
	ledger, err := store.OpenSQLite(filepath.Join(t.TempDir(), "通知 #1%20"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ledger.Close() })
	db := ledger.SQL()
	if _, err := db.Exec(notificationSchema); err != nil {
		t.Fatal(err)
	}
	return db
}

func testSpool(t *testing.T, db *sql.DB) *spool {
	t.Helper()
	s, err := openSpool(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.close() })
	return s
}

func spoolFilename(t *testing.T, db *sql.DB) string {
	t.Helper()
	var file string
	if err := db.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&file); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestSpoolIsIndependentAndAcknowledgesExactRows(t *testing.T) {
	db := spoolLedger(t)
	s := testSpool(t, db)
	file := spoolFilename(t, s.db)
	if filepath.Dir(file) != filepath.Dir(spoolFilename(t, db)) {
		t.Fatal("spool outside ledger directory")
	}
	info, err := os.Stat(file)
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("insecure or missing spool: %v %v", info, err)
	}
	// Discard the connection used to initialize the database. Limits and
	// durability are connection-scoped and must survive pool reconnection.
	s.db.SetMaxIdleConns(0)
	s.db.SetMaxIdleConns(1)
	var mode string
	if err := s.db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal mode %q: %v", mode, err)
	}
	for name, want := range map[string]int{
		"synchronous": 2, "busy_timeout": 250,
		"page_size": 4096, "max_page_count": 65536, "journal_size_limit": 4 << 20,
	} {
		var got int
		if err := s.db.QueryRow("PRAGMA " + name).Scan(&got); err != nil || got != want {
			t.Fatalf("%s after reconnect = %d, want %d: %v", name, got, want, err)
		}
	}

	// Hold the only ledger connection for the entire spool write.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	done := make(chan error, 1)
	go func() { done <- s.putBatch([][]byte{{1}, {0xff, 0}, {3}}) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("spool write blocked on ledger")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	first, err := s.peekBatch(2)
	if err != nil || len(first) != 2 || first[0].seq >= first[1].seq || string(first[1].payload) != "\xff\x00" {
		t.Fatalf("incorrect first batch: %v", err)
	}
	last, err := s.peekAfter(first[1].seq, 2)
	if err != nil || len(last) != 1 || string(last[0].payload) != "\x03" {
		t.Fatalf("incorrect subsequent batch: %v", err)
	}
	if found, err := s.hasQuarantine(); err != nil || found {
		t.Fatalf("unexpected quarantine: %v", err)
	}
	if err := s.quarantine([]int64{first[1].seq}); err != nil {
		t.Fatal(err)
	}
	remaining, err := s.peekBatch(3)
	if err != nil || len(remaining) != 2 || remaining[0].seq != first[0].seq || remaining[1].seq != last[0].seq {
		t.Fatalf("isolating malformed row affected another row: %v", err)
	}
	if err := s.ackBatch([]int64{first[0].seq, first[1].seq, last[0].seq}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.peek(); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected empty spool: %v", err)
	}
	if err := s.close(); err != nil {
		t.Fatal(err)
	}
	s = testSpool(t, db)
	if found, err := s.hasQuarantine(); err != nil || !found {
		t.Fatalf("lost quarantined entry: %v", err)
	}
	var raw []byte
	if err := s.db.QueryRow("SELECT payload FROM pending WHERE quarantined=1").Scan(&raw); err != nil || string(raw) != "\xff\x00" {
		t.Fatalf("lost quarantined bytes: %v", err)
	}
	seq, err := s.put([]byte{4})
	if err != nil || seq <= last[0].seq {
		t.Fatalf("sequence did not advance across restart: %d %v", seq, err)
	}
	if err := s.ack(last[0].seq); err != nil {
		t.Fatal(err)
	}
	if got, _, err := s.peek(); err != nil || got != seq {
		t.Fatalf("late ack deleted new message: %d %v", got, err)
	}
}

func TestSpoolBatchFailureIsAtomicAndRetryable(t *testing.T) {
	s := testSpool(t, spoolLedger(t))
	if _, err := s.db.Exec(`CREATE TRIGGER fail_insert BEFORE INSERT ON pending
 WHEN NEW.payload=X'02' BEGIN SELECT RAISE(ABORT,'insert failed'); END;
 CREATE TRIGGER fail_ack BEFORE DELETE ON pending
 WHEN OLD.payload=X'02' BEGIN SELECT RAISE(ABORT,'ack failed'); END`); err != nil {
		t.Fatal(err)
	}
	payloads := [][]byte{{1}, {2}, {3}}
	if err := s.putBatch(payloads); err == nil {
		t.Fatal("failed insert reported success")
	}
	if _, _, err := s.peek(); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("failed insert left a partial batch: %v", err)
	}
	if _, err := s.db.Exec("DROP TRIGGER fail_insert"); err != nil {
		t.Fatal(err)
	}
	if err := s.putBatch(payloads); err != nil {
		t.Fatal(err)
	}
	rows, err := s.peekBatch(4)
	if err != nil || len(rows) != 3 {
		t.Fatalf("retry lost messages: %v", err)
	}
	ids := []int64{rows[0].seq, rows[1].seq, rows[2].seq}
	if err := s.ackBatch(ids); err == nil {
		t.Fatal("failed ack reported success")
	}
	if rows, err := s.peekBatch(4); err != nil || len(rows) != 3 {
		t.Fatalf("failed ack removed messages: %v", err)
	}
	if _, err := s.db.Exec("DROP TRIGGER fail_ack"); err != nil {
		t.Fatal(err)
	}
	if err := s.ackBatch(ids); err != nil {
		t.Fatal(err)
	}
}

func TestSpoolDiskFullAndLocked(t *testing.T) {
	db := spoolLedger(t)
	s := testSpool(t, db)
	existing, err := s.put([]byte{7})
	if err != nil {
		t.Fatal(err)
	}
	// Limit only this temporary database. SQLite cannot shrink below the
	// existing page count, so a large second insert must fail with SQLITE_FULL.
	payloads := [][]byte{{1}, make([]byte, 128<<10)}
	if _, err := s.db.Exec("PRAGMA max_page_count=1"); err != nil {
		t.Fatal(err)
	}
	var cause *sqlite.Error
	if err := s.putBatch(payloads); !errors.As(err, &cause) || cause.Code() != sqlite3.SQLITE_FULL {
		t.Fatalf("expected full database: %v", err)
	}
	if rows, err := s.peekBatch(2); err != nil || len(rows) != 1 || rows[0].seq != existing {
		t.Fatalf("full spool lost or added messages: %v", err)
	}
	if _, err := s.db.Exec("PRAGMA max_page_count=4096"); err != nil {
		t.Fatal(err)
	}
	locker := testSpool(t, db)
	tx, err := locker.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(spoolInsert, []byte{0}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := s.putBatch(payloads); !errors.As(err, &cause) || cause.Code()&255 != sqlite3.SQLITE_BUSY {
		t.Fatalf("expected busy database: %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("spool lock wait was excessive")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := s.putBatch(payloads); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.peekBatch(4); err != nil || len(rows) != 3 || rows[0].seq != existing {
		t.Fatalf("spool retry after full and busy failed: %v", err)
	}
}

func TestSpoolRejectsUnsafeFiles(t *testing.T) {
	db := spoolLedger(t)
	var token string
	if err := db.QueryRow("SELECT token FROM notification_instance").Scan(&token); err != nil {
		t.Fatal(err)
	}
	ledger := spoolFilename(t, db)
	if err := prepareSpoolFile(ledger, ledger); err == nil {
		t.Fatal("allowed spool to alias trading ledger")
	}
	path := ledger + ".notify-" + token + ".sqlite3"
	if err := os.WriteFile(path+"-wal", []byte("orphan"), 0600); err != nil {
		t.Fatal(err)
	}
	if s, err := openSpool(db); err == nil {
		s.close()
		t.Fatal("recreated spool despite orphaned journal")
	}
	if data, err := os.ReadFile(path + "-wal"); err != nil || string(data) != "orphan" {
		t.Fatalf("orphaned journal changed: %v", err)
	}
	if err := os.Remove(path + "-wal"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if s, err := openSpool(db); err == nil {
		s.close()
		t.Fatal("accepted non-regular spool path")
	}
	if runtime.GOOS != "windows" {
		file := filepath.Join(path, "insecure")
		if err := os.WriteFile(file, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(file, 0644); err != nil {
			t.Fatal(err)
		}
		if err := prepareSpoolFile(ledger, file); err == nil {
			t.Fatal("accepted a world-readable file")
		}
	}
}

func TestSpoolCrashRecovery(t *testing.T) {
	const helperEnv = "BT_TEST_SPOOL_CRASH_LEDGER"
	if path := os.Getenv(helperEnv); path != "" {
		ledger, err := store.OpenSQLite(path)
		if err != nil {
			t.Fatal(err)
		}
		s := testSpool(t, ledger.SQL())
		if err := s.putBatch([][]byte{{1}, {2}, {3}}); err != nil {
			t.Fatal(err)
		}
		seq, _, err := s.peek()
		if err != nil {
			t.Fatal(err)
		}
		if err := s.ack(seq); err != nil {
			t.Fatal(err)
		}
		os.Exit(23) // no Close, defers or testing cleanup
	}
	db := spoolLedger(t)
	root := filepath.Dir(spoolFilename(t, db))
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestSpoolCrashRecovery$")
	cmd.Env = append(os.Environ(), helperEnv+"="+root)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 23 {
		t.Fatalf("child did not reach abrupt exit: %v %s", err, out)
	}
	ledger, err := store.OpenSQLite(root)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	s := testSpool(t, ledger.SQL())
	rows, err := s.peekBatch(4)
	if err != nil || len(rows) != 2 || string(rows[0].payload) != "\x02" || string(rows[1].payload) != "\x03" {
		t.Fatalf("unexpected pending rows after unclean exit: %v", err)
	}
}

func TestSpoolIdentityAndMemoryIsolation(t *testing.T) {
	db := spoolLedger(t)
	s := testSpool(t, db)
	if _, err := s.put([]byte{1}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE notification_instance SET token=lower(hex(randomblob(16)))"); err != nil {
		t.Fatal(err)
	}
	other := testSpool(t, db)
	if _, _, err := other.peek(); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("another ledger inherited messages: %v", err)
	}
	if _, err := db.Exec("UPDATE notification_instance SET token='../untrusted'"); err != nil {
		t.Fatal(err)
	}
	if unsafe, err := openSpool(db); err == nil {
		unsafe.close()
		t.Fatal("accepted malformed identity")
	}
	mem, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer mem.Close()
	if _, err := mem.Exec(notificationSchema); err != nil {
		t.Fatal(err)
	}
	if name := spoolFilename(t, testSpool(t, mem).db); name != "" {
		t.Fatal("in-memory ledger wrote a spool file")
	}
}
