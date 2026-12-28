package store

import (
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"binance-trader/internal/model"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

//go:embed sqlite_schema.sql
var schemaV1 string

const (
	databaseName    = "trader.sqlite3"
	migrationMarker = ".sqlite-migrated"
	applicationID   = 0x42545452
	schemaVersion   = 1
)

// Database owns the process-wide writer. Production callers must hold LockWriter
// for the lifetime of the database (including the initial file import).
type Database struct {
	sql       *sql.DB
	root      string
	dailyMu   sync.Mutex
	dailyPath string
	annotator atomic.Pointer[JournalAnnotator]
}

// JournalAnnotator returns optional private JSON metadata for the same
// journal row. It must be pure, bounded, and never perform I/O.
type JournalAnnotator func(account string, record any) []byte

func (db *Database) SetJournalAnnotator(fn JournalAnnotator) {
	if fn == nil {
		db.annotator.Store(nil)
		return
	}
	db.annotator.Store(&fn)
}

// PortfolioStore atomically commits a recovery image and any corresponding order
// and closed trade. The trading package owns the private snapshot format.
type PortfolioStore interface {
	LoadPortfolio() ([]byte, error)
	SavePortfolio(state any, order *model.Order, trade *model.TradeRecord) error
	SavePortfolioIf(state any, order *model.Order, check func(tx *sql.Tx, accountID string) error) error
	CheckPortfolio(check func(tx *sql.Tx, accountID string) error) error
}

// StateReportStore extends the legacy execution snapshot with atomic settlement.
type StateReportStore interface {
	StateStore
	SaveStateWithReport(st model.RuntimeState, order *model.Order, trade *model.TradeRecord) error
}

// SQLiteStore binds every operation to one account. Closing one account does
// not interrupt another account's commands or the process-wide writer.
type SQLiteStore struct {
	db        *sql.DB
	id        string
	closed    atomic.Bool
	annotator *atomic.Pointer[JournalAnnotator]
}

var (
	_ Store            = (*SQLiteStore)(nil)
	_ StateStore       = (*SQLiteStore)(nil)
	_ StateReportStore = (*SQLiteStore)(nil)
	_ AuditStore       = (*SQLiteStore)(nil)
	_ PortfolioStore   = (*SQLiteStore)(nil)
)

func (db *Database) SQL() *sql.DB { return db.sql }
func (db *Database) Close() error { return db.sql.Close() }
func (db *Database) Account(id string) *SQLiteStore {
	return &SQLiteStore{db: db.sql, id: id, annotator: &db.annotator}
}
func (s *SQLiteStore) Close() error { s.closed.Store(true); return nil }
func (s *SQLiteStore) ready() error {
	if s.closed.Load() {
		return os.ErrClosed
	}
	if strings.TrimSpace(s.id) == "" {
		return errors.New("未指定交易账户")
	}
	return nil
}

type accessMode int

const (
	writerConnection accessMode = iota
	backupReader
	imageReader
)

// OpenLedgerReader sees committed WAL pages without occupying the trading
// connection. An unnamed in-memory database has no second connection.
func OpenLedgerReader(db *sql.DB) (*sql.DB, error) {
	var path string
	if err := db.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		return nil, err
	}
	if path == "" {
		return nil, nil
	}
	reader, err := openConnection(path, backupReader)
	if err != nil {
		return nil, err
	}
	if err := reader.Ping(); err != nil {
		_ = reader.Close()
		return nil, err
	}
	return reader, nil
}

// Apply connection-scoped options through the DSN, even after driver reconnects.
// Escaping is important on Windows and for directories containing # or ?.
func openConnection(path string, mode accessMode) (*sql.DB, error) {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	u := url.URL{Scheme: "file", Path: p}
	q := u.Query()
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "foreign_keys(ON)")
	if mode != writerConnection {
		q.Set("mode", "ro")
		if mode == imageReader {
			q.Set("immutable", "1")
		} // Only for closed, standalone VACUUM INTO images.
	} else {
		q.Set("mode", "rw")
		q.Add("_pragma", "synchronous(FULL)")
	}
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	return db, nil
}

func OpenSQLite(root string) (*Database, error) {
	if root == "" {
		return nil, errors.New("未指定交易账本目录")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(root, databaseName)
	// A lost or truncated database must not silently recreate yesterday's
	// positions from the retained JSON sources. This external marker carries
	// no account data. The transaction marker remains SQLite user_version.
	marker := filepath.Join(root, migrationMarker)
	_, markerErr := os.Lstat(marker)
	migrated := markerErr == nil
	if markerErr != nil && !errors.Is(markerErr, os.ErrNotExist) {
		return nil, markerErr
	}
	if info, e := os.Lstat(path); e == nil && !info.Mode().IsRegular() {
		return nil, errors.New("数据库路径须为本机普通文件")
	} else if errors.Is(e, os.ErrNotExist) || e == nil && info.Size() == 0 {
		if migrated {
			return nil, errors.New("已迁移的交易数据库丢失或为空，请先恢复备份")
		}
		if err = checkSidecars(path); err != nil {
			return nil, err
		}
	} else if e != nil && !errors.Is(e, os.ErrNotExist) {
		return nil, e
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	conn, err := openConnection(path, writerConnection)
	if err != nil {
		return nil, err
	}
	db := &Database{sql: conn, root: root}
	if err = db.initialize(migrated); err == nil && !migrated {
		err = SaveJSON(marker, struct{ Version int }{schemaVersion})
	}
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("打开交易数据库 %s: %w", path, err)
	}
	return db, nil
}

func dbVersion(db *sql.DB) (int, error) {
	var app, version int
	if err := db.QueryRow("PRAGMA application_id").Scan(&app); err != nil {
		return 0, err
	}
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return 0, err
	}
	if app == 0 && version == 0 {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name NOT LIKE 'sqlite_%'").Scan(&n); err != nil {
			return 0, err
		}
		if n == 0 {
			return 0, nil
		}
	}
	if app != applicationID || version <= 0 || version > schemaVersion {
		return 0, fmt.Errorf("无法识别的数据库或版本不兼容 (app=%d version=%d)", app, version)
	}
	return version, nil
}

func validateDatabase(db *sql.DB) error {
	version, err := dbVersion(db)
	if err != nil {
		return err
	}
	if version != schemaVersion {
		return fmt.Errorf("账本版本不符 %d", version)
	}
	var check string
	if err = db.QueryRow("PRAGMA quick_check").Scan(&check); err != nil {
		return err
	}
	if check != "ok" {
		return errors.New("SQLite 完整性检查失败，请核对备份")
	}
	var n int
	if err = db.QueryRow("SELECT count(*) FROM pragma_foreign_key_check").Scan(&n); err != nil {
		return err
	}
	if n != 0 {
		return errors.New("SQLite 关联数据异常，请核对备份")
	}
	// The SQLite integrity checks alone cannot detect an accidentally dropped
	// table or trigger. Independent modules may add tables of their own.
	if err = db.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE
		(type='table' AND name IN ('snapshots','orders','client_orders','fills','signals','trades','audit','events','ledger_entries','import_sources','import_rejects'))
		OR (type='view' AND name IN ('positions','order_intents','risk_locks'))
		OR (type='trigger' AND name='order_fills')`).Scan(&n); err != nil {
		return err
	}
	if n != 15 {
		return errors.New("交易数据库结构不完整，请恢复备份")
	}
	if err = db.QueryRow(`SELECT EXISTS(
		SELECT 1 FROM ledger_entries AS l LEFT JOIN snapshots AS s USING(account_id)
		WHERE s.account_id IS NULL)`).Scan(&n); err != nil {
		return err
	}
	if n != 0 {
		return errors.New("交易账本缺少恢复快照，请核对备份")
	}
	return checkJournalSnapshots(db)
}

func checkJournalSnapshots(db interface{ QueryRow(string, ...any) *sql.Row }) error {
	var missing bool
	err := db.QueryRow(`SELECT EXISTS (
		SELECT 1 FROM orders o WHERE NOT EXISTS (SELECT 1 FROM snapshots s WHERE s.account_id=o.account_id)
		AND (o.account_id IN ('default-live','default-demo') OR o.status IS NOT NULL
			OR json_extract(o.body,'$.filledQty')>0 OR json_extract(o.body,'$.mode') IN ('live','demo'))
		UNION ALL
		SELECT 1 FROM trades t WHERE NOT EXISTS (SELECT 1 FROM snapshots s WHERE s.account_id=t.account_id)
		UNION ALL
		SELECT 1 FROM import_sources i WHERE i.rejected>0
			AND (i.source LIKE '%orders.jsonl' OR i.source LIKE '%trades.jsonl')
			AND NOT EXISTS (SELECT 1 FROM snapshots s WHERE s.account_id=i.account_id)
	)`).Scan(&missing)
	if err != nil {
		return err
	}
	if missing {
		return errors.New("存在交易流水但缺少账本快照，请核对原文件和备份，禁止按空仓初始化")
	}
	return nil
}

func (db *Database) initialize(migrated bool) error {
	version, err := dbVersion(db.sql)
	if err != nil {
		return err
	}
	if version == 0 && migrated {
		return errors.New("已迁移的数据库没有版本信息，请先恢复备份")
	}
	var mode string
	if err = db.sql.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode); err != nil {
		return err
	}
	if !strings.EqualFold(mode, "wal") {
		return errors.New("无法启用 SQLite WAL")
	}
	if version == 0 {
		if err = db.importFiles(); err != nil {
			return err
		}
	}
	return validateDatabase(db.sql)
}

type executor interface {
	Exec(string, ...any) (sql.Result, error)
}

// An optional projection can never veto a trade. Prepare it before acquiring
// the writer and keep the original record on invalid or oversized metadata.
func (s *SQLiteStore) annotation(record any) (data []byte) {
	if s.annotator == nil {
		return nil
	}
	fn := s.annotator.Load()
	if fn == nil {
		return nil
	}
	defer func() {
		if recover() != nil {
			data = nil
		}
	}()
	data = (*fn)(s.id, record)
	if len(data) == 0 || len(data) > maxLogLine || data[0] != '[' || !json.Valid(data) {
		return nil
	}
	return data
}

// Only a failed statement, before any COMMIT, may request a retry without
// optional bytes. Do not retry an ambiguous write, a check or an I/O error.
func annotationTooLarge(err error) bool {
	var e *sqlite.Error
	return errors.As(err, &e) && (e.Code() == sqlite3.SQLITE_FULL || e.Code() == sqlite3.SQLITE_TOOBIG)
}

// table is always a constant from the journal list, never a request parameter.
func appendSQL(exec executor, id, table string, record any, annotation []byte) error {
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if len(raw)+1 > maxLogLine {
		return fmt.Errorf("record exceeds %d byte replay limit", maxLogLine)
	}
	const field = `,"_notice":`
	if len(annotation) > 0 && len(raw)+len(field)+len(annotation)+1 <= maxLogLine && raw[0] == '{' {
		raw = append(raw[:len(raw)-1], field...)
		raw = append(raw, annotation...)
		raw = append(raw, '}')
	}
	_, err = exec.Exec("INSERT INTO "+table+"(account_id,body) VALUES(?,?)", id, string(raw))
	return err
}
func (s *SQLiteStore) append(table string, record any) error {
	if err := s.ready(); err != nil {
		return err
	}
	note := s.annotation(record)
	err := appendSQL(s.db, s.id, table, record, note)
	if err != nil && len(note) > 0 && annotationTooLarge(err) {
		return appendSQL(s.db, s.id, table, record, nil)
	}
	return err
}
func (s *SQLiteStore) AppendOrder(o model.Order) error       { return s.append("orders", o) }
func (s *SQLiteStore) AppendSignal(v model.Signal) error     { return s.append("signals", v) }
func (s *SQLiteStore) AppendTrade(v model.TradeRecord) error { return s.append("trades", v) }
func (s *SQLiteStore) AppendAudit(v model.AuditEvent) error  { return s.append("audit", v) }
func (s *SQLiteStore) AppendEvent(kind, msg string) error {
	return s.append("events", eventRec{Kind: kind, Msg: msg, TS: time.Now()})
}

func recent[T any](s *SQLiteStore, table string, limit int) []T {
	if limit <= 0 || limit > maxRecent {
		limit = maxRecent
	}
	result := make([]T, 0)
	if s.ready() != nil {
		return result
	}
	rows, err := s.db.Query("SELECT body FROM "+table+" WHERE account_id=? ORDER BY seq DESC LIMIT ?", s.id, limit)
	if err != nil {
		slog.Error("账本历史读取失败", "table", table, "err", err)
		return result
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		var item T
		if err = rows.Scan(&raw); err != nil {
			break
		}
		if err = json.Unmarshal(raw, &item); err != nil {
			break
		}
		result = append(result, item)
	}
	if err = errors.Join(err, rows.Err()); err != nil {
		slog.Error("账本历史不完整", "table", table, "err", err)
		return []T{}
	}
	return result
}

func (s *SQLiteStore) LoadRecentOrders(n int) []model.Order {
	return recent[model.Order](s, "orders", n)
}
func (s *SQLiteStore) LoadRecentSignals(n int) []model.Signal {
	return recent[model.Signal](s, "signals", n)
}
func (s *SQLiteStore) LoadRecentTrades(n int) []model.TradeRecord {
	return recent[model.TradeRecord](s, "trades", n)
}
func (s *SQLiteStore) LoadRecentAudits(n int) []model.AuditEvent {
	return recent[model.AuditEvent](s, "audit", n)
}
