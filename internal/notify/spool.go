package notify

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Only the background workers access the spool. They share one SQLite
// connection independent of the ledger, and never hold it across a handoff.
type spool struct {
	db *sql.DB
}

type spoolEntry struct {
	seq     int64
	payload []byte
}

func openSpool(db *sql.DB) (*spool, error) {
	// An instance token keeps an unrelated database restored at the same
	// path from picking up this ledger's notifications.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var path, token string
	if err := db.QueryRowContext(ctx, `SELECT file, token FROM pragma_database_list, main.notification_instance
 WHERE name='main' AND id=1`).Scan(&path, &token); err != nil {
		return nil, err
	}
	dsn, err := spoolDSN(path, token)
	if err != nil {
		return nil, err
	}
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(1)
	conn.SetMaxIdleConns(1)
	if err := initializeSpool(conn, path != ""); err != nil {
		conn.Close()
		return nil, err
	}
	return &spool{db: conn}, nil
}

func initializeSpool(conn *sql.DB, onDisk bool) error {
	if onDisk {
		var size int
		if err := conn.QueryRow("PRAGMA page_size").Scan(&size); err != nil {
			return err
		}
		if size != 4096 {
			return errors.New("unexpected notification spool page size")
		}
		var mode string
		if err := conn.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode); err != nil {
			return err
		}
		if mode != "wal" {
			return errors.New("notification spool requires WAL")
		}
	}
	// Never reuse an acknowledged sequence number, even after draining to
	// zero. A retried acknowledgement must not delete a newer message.
	_, err := conn.Exec(`CREATE TABLE IF NOT EXISTS pending(
 seq INTEGER PRIMARY KEY AUTOINCREMENT, payload BLOB NOT NULL, quarantined INTEGER NOT NULL DEFAULT 0);
 CREATE INDEX IF NOT EXISTS pending_status ON pending(quarantined,seq)`)
	return err
}

func spoolDSN(ledger, token string) (string, error) {
	// Never share a file between unnamed in-memory ledgers.
	u := url.URL{Scheme: "file", Opaque: ":memory:"}
	q := u.Query()
	if ledger != "" {
		if len(token) != 32 || strings.Trim(token, "0123456789abcdef") != "" {
			return "", errors.New("invalid notification database identity")
		}
		path := ledger + ".notify-" + token + ".sqlite3"
		if err := prepareSpoolFile(ledger, path); err != nil {
			return "", err
		}
		p := filepath.ToSlash(path)
		if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		u = url.URL{Scheme: "file", Path: p}
		q.Set("mode", "rw") // Never recreate a missing file on reconnect.
	}
	// Reapply connection-local settings after a driver reconnect. Limit the
	// database to 256 MiB without evicting pending entries. The WAL requires
	// separate space and is trimmed on reuse after checkpoints.
	q.Add("_pragma", "page_size(4096)")
	q.Add("_pragma", "max_page_count(65536)")
	q.Add("_pragma", "journal_size_limit(4194304)")
	q.Add("_pragma", "busy_timeout(250)")
	q.Add("_pragma", "synchronous(FULL)")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func prepareSpoolFile(ledger, path string) error {
	main, err := os.Stat(ledger)
	if err != nil {
		return err
	}
	var exists, empty bool
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		info, err := os.Lstat(path + suffix)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || os.SameFile(main, info) || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
			return errors.New("unsafe notification spool file")
		}
		if suffix == "" {
			exists, empty = true, info.Size() == 0
		} else if !exists || empty {
			// Recreating the database could discard a surviving journal.
			return errors.New("orphaned notification spool journal")
		}
	}
	if exists {
		return nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	return f.Close()
}

const (
	spoolInsert = "INSERT INTO pending(payload) VALUES (?)"
	spoolAck    = "DELETE FROM pending WHERE seq=? AND quarantined=0"
)

func (s *spool) put(payload []byte) (int64, error) {
	r, err := s.db.Exec(spoolInsert, payload)
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

func (s *spool) putBatch(payloads [][]byte) error {
	return execSpoolBatch(s.db, spoolInsert, payloads)
}

func (s *spool) peek() (int64, []byte, error) {
	var row spoolEntry
	err := s.db.QueryRow("SELECT seq,payload FROM pending WHERE quarantined=0 ORDER BY seq LIMIT 1").Scan(&row.seq, &row.payload)
	return row.seq, row.payload, err
}

func (s *spool) peekBatch(limit int) ([]spoolEntry, error) {
	return s.peekAfter(0, limit)
}

func (s *spool) peekAfter(seq int64, limit int) ([]spoolEntry, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := s.db.Query("SELECT seq,payload FROM pending WHERE quarantined=0 AND seq>? ORDER BY seq LIMIT ?", seq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []spoolEntry
	for rows.Next() {
		var entry spoolEntry
		if err := rows.Scan(&entry.seq, &entry.payload); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func (s *spool) ack(seq int64) error {
	_, err := s.db.Exec(spoolAck, seq)
	return err
}

// Acknowledge only explicitly handled entries. A malformed or skipped row
// elsewhere in the batch must never result in a prefix deletion.
func (s *spool) ackBatch(seqs []int64) error {
	return execSpoolBatch(s.db, spoolAck, seqs)
}

// Retain unreadable bytes for diagnosis without blocking later notifications.
func (s *spool) quarantine(seqs []int64) error {
	return execSpoolBatch(s.db, "UPDATE pending SET quarantined=1 WHERE seq=?", seqs)
}

func (s *spool) hasQuarantine() (bool, error) {
	var found bool
	err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM pending WHERE quarantined=1)").Scan(&found)
	return found, err
}

func execSpoolBatch[T []byte | int64](db *sql.DB, query string, values []T) error {
	if len(values) == 0 {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(query)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, value := range values {
		result, err := stmt.Exec(value)
		if err != nil {
			return err
		}
		if query == spoolInsert {
			if n, err := result.RowsAffected(); err != nil || n != 1 {
				return errors.New("notification staging insert not confirmed")
			}
		}
	}
	return tx.Commit()
}

func (s *spool) close() error {
	return s.db.Close()
}
