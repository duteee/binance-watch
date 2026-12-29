package strategyx

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// SQLiteStore shares immutable definitions but never an account's activation.
// The owner provides a single-writer SQLite pool and holds the data-directory lock.
type SQLiteStore struct {
	db        *sql.DB
	accountID string
}

var _ StrategyStore = (*SQLiteStore)(nil)

var (
	ErrStrategyVersionConflict = errors.New("策略已更改或已删除，请刷新后核对版本")
	ErrActivationConflict      = errors.New("该账户的策略启用状态已变化，请刷新后重新核对")
	ErrInactiveStrategy        = errors.New("本账户策略已停用、删除或换版，取消本次开仓")
	ErrStrategyInUse           = errors.New("其他账户已启用该策略。请先克隆另存，或在其他账户分别停用后再修改或删除共享策略")
)

const strategySchema = `
CREATE TABLE strategy_versions (
	strategy_id TEXT NOT NULL,
	version INTEGER NOT NULL CHECK(version>=0),
	body TEXT NOT NULL CHECK(json_valid(body) AND json_type(body)='object'),
	PRIMARY KEY(strategy_id,version)
) WITHOUT ROWID;
CREATE TABLE strategies (
	id TEXT PRIMARY KEY NOT NULL,
	version INTEGER NOT NULL,
	deleted INTEGER NOT NULL DEFAULT 0 CHECK(deleted IN (0,1)),
	FOREIGN KEY(id,version) REFERENCES strategy_versions(strategy_id,version)
) WITHOUT ROWID;
CREATE TABLE strategy_instances (
	account_id TEXT NOT NULL CHECK(length(account_id)>0),
	strategy_id TEXT NOT NULL,
	version INTEGER NOT NULL,
	enabled INTEGER NOT NULL CHECK(enabled IN (0,1)),
	switch_revision INTEGER NOT NULL DEFAULT 0 CHECK(switch_revision>=0),
	PRIMARY KEY(account_id,strategy_id,version),
	FOREIGN KEY(strategy_id,version) REFERENCES strategy_versions(strategy_id,version)
) WITHOUT ROWID;
CREATE TABLE strategy_import (
	singleton INTEGER PRIMARY KEY CHECK(singleton=1),
	account_id TEXT NOT NULL,
	imported INTEGER NOT NULL
);`

type strategyReader interface {
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}

func strategyTableCount(db strategyReader) (int, error) {
	var tables int
	err := db.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE type='table' AND
		name IN ('strategies','strategy_versions','strategy_instances','strategy_import')`).Scan(&tables)
	return tables, err
}

// EnabledCounts excludes retired definitions and previous versions. Passing
// the caller's write transaction keeps archive checks and the update together.
func EnabledCounts(db strategyReader) (map[string]int, error) {
	counts := make(map[string]int)
	tables, err := strategyTableCount(db)
	if err != nil || tables == 0 {
		return counts, err
	}
	if tables != 4 {
		return nil, errors.New("策略表不完整，请先检查数据库")
	}
	rows, err := db.Query(`SELECT i.account_id,count(*) FROM strategy_instances i
		JOIN strategies h ON h.id=i.strategy_id AND h.version=i.version
		WHERE i.enabled=1 AND h.deleted=0 GROUP BY i.account_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var account string
		var count int
		if err := rows.Scan(&account, &count); err != nil {
			return nil, err
		}
		counts[account] = count
	}
	return counts, rows.Err()
}

// NewSQLiteStore imports the legacy library exactly once. Only the original
// account inherits enabled flags. Schema, history, flags and marker commit together.
func NewSQLiteStore(db *sql.DB, dir, accountID string) (*SQLiteStore, error) {
	if db == nil || strings.TrimSpace(accountID) == "" {
		return nil, errors.New("策略库缺少数据库或账户编号")
	}
	if dir == "" {
		dir = "configs/strategies"
	}
	s := &SQLiteStore{db: db, accountID: accountID}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	tables, err := strategyTableCount(tx)
	if err != nil {
		return nil, err
	}
	switch tables {
	case 0:
		if _, err = tx.Exec(strategySchema); err != nil {
			return nil, err
		}
		if err = s.importFiles(tx, dir); err != nil {
			return nil, err
		}
	case 4:
		var ready bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM strategy_import WHERE singleton=1
			AND imported<=(SELECT count(*) FROM strategy_versions))`).Scan(&ready); err != nil || !ready {
			return nil, errors.New("策略迁移记录异常，请先检查数据库")
		}
		// Revision zero keeps pre-upgrade orders attached to their current
		// activation. A later stop/start cannot revive those orders.
		var migrated bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('strategy_instances') WHERE name='switch_revision')`).Scan(&migrated); err != nil {
			return nil, err
		}
		if !migrated {
			if _, err := tx.Exec(`ALTER TABLE strategy_instances ADD COLUMN switch_revision INTEGER NOT NULL DEFAULT 0 CHECK(switch_revision>=0)`); err != nil {
				return nil, err
			}
		}
	default:
		return nil, errors.New("策略表不完整，请先检查数据库")
	}
	if _, err = tx.Exec(`CREATE INDEX IF NOT EXISTS strategy_active
		ON strategy_instances(strategy_id,version,account_id) WHERE enabled=1`); err != nil {
		return nil, err
	}
	if _, err = tx.Exec(memorySchema); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *SQLiteStore) importFiles(tx *sql.Tx, dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if !e.Type().IsRegular() {
			return fmt.Errorf("策略文件 %q 不是普通文件", e.Name())
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return err
		}
		var def Strategy
		if err = json.Unmarshal(raw, &def); err == nil {
			err = validateStoredStrategy(&def)
		}
		if err == nil {
			// Preserve original fields, version (including historic zero), timestamps
			// and unknown extension data. Reads override enabled from the instance.
			err = s.insert(tx, &def, raw, false)
		}
		if err != nil {
			return fmt.Errorf("策略 %q 迁移失败，原文件已保留，%w", e.Name(), err)
		}
		n++
	}
	_, err = tx.Exec("INSERT INTO strategy_import VALUES(1,?,?)", s.accountID, n)
	return err
}

// EmptyHistory permits seeding a new installation, never resurrecting a deleted strategy.
func (s *SQLiteStore) EmptyHistory() (bool, error) {
	var empty bool
	err := s.db.QueryRow("SELECT NOT EXISTS(SELECT 1 FROM strategy_versions)").Scan(&empty)
	return empty, err
}

func validateStoredStrategy(def *Strategy) error {
	if def == nil || def.Version < 0 {
		return errors.New("策略或版本号无效")
	}
	if err := sanitizeID(def.ID); err != nil {
		return err
	}
	if err := def.ValidateLiveTimeframe(); err != nil {
		return err
	}
	if _, err := Compile(def); err != nil {
		return fmt.Errorf("invalid strategy: %w", err)
	}
	return nil
}

const versionQuery = `SELECT v.strategy_id,v.version,v.body,coalesce(i.enabled,0),coalesce(i.switch_revision,0)
	FROM strategy_versions v
	LEFT JOIN strategy_instances i ON i.strategy_id=v.strategy_id AND i.version=v.version AND i.account_id=?`

const currentQuery = versionQuery + ` JOIN strategies h ON h.id=v.strategy_id AND h.version=v.version WHERE h.deleted=0`

func scanDefinition(row interface{ Scan(...any) error }) (*Strategy, error) {
	var id string
	var version int
	var raw []byte
	var enabled bool
	var revision int64
	if err := row.Scan(&id, &version, &raw, &enabled, &revision); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, os.ErrNotExist
		}
		return nil, err
	}
	var def Strategy
	if err := json.Unmarshal(raw, &def); err != nil || def.ID != id || def.Version != version {
		return nil, fmt.Errorf("策略 %q 版本 %d 数据异常", id, version)
	}
	def.Enabled = enabled
	def.SwitchRevision = revision
	return &def, nil
}

func (s *SQLiteStore) query(q string, args ...any) ([]*Strategy, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	defs := []*Strategy{}
	for rows.Next() {
		def, err := scanDefinition(rows)
		if err != nil {
			return nil, err
		}
		defs = append(defs, def)
	}
	return defs, rows.Err()
}

func (s *SQLiteStore) List() ([]*Strategy, error) {
	defs, err := s.query(currentQuery, s.accountID)
	if err != nil {
		return nil, err
	}
	sort.Slice(defs, func(i, j int) bool {
		if defs[i].UpdatedAt.Equal(defs[j].UpdatedAt) {
			return defs[i].ID < defs[j].ID
		}
		return defs[i].UpdatedAt.After(defs[j].UpdatedAt)
	})
	return defs, nil
}

func (s *SQLiteStore) Get(id string) (*Strategy, error) {
	if err := sanitizeID(id); err != nil {
		return nil, err
	}
	return scanDefinition(s.db.QueryRow(currentQuery+" AND h.id=?", s.accountID, id))
}

// Versions includes retired definitions for audit. Each flag describes the
// selected account's choice on that version, not its current execution status.
func (s *SQLiteStore) Versions(id string) ([]*Strategy, error) {
	if err := sanitizeID(id); err != nil {
		return nil, err
	}
	return s.query(versionQuery+" WHERE v.strategy_id=? ORDER BY v.version DESC", s.accountID, id)
}

type strategyWrite int

const (
	saveDefinition strategyWrite = iota
	createDefinition
	updateDefinition
	editDraft
)

// CheckEntryActivation executes in the ledger transaction, after the last
// market/account request. Exits must never depend on the activation switch.
func CheckEntryActivation(tx *sql.Tx, accountID, strategyID string, version int, revision int64) error {
	var active bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM strategy_instances i
		JOIN strategies h ON h.id=i.strategy_id AND h.version=i.version
		WHERE i.account_id=? AND i.strategy_id=? AND i.version=? AND i.switch_revision=? AND i.enabled=1 AND h.deleted=0)`,
		accountID, strategyID, version, revision).Scan(&active)
	if err != nil {
		return err
	}
	if !active {
		return ErrInactiveStrategy
	}
	return nil
}

func (s *SQLiteStore) Create(def *Strategy) error { return s.save(def, createDefinition, nil) }
func (s *SQLiteStore) Save(def *Strategy) error   { return s.save(def, saveDefinition, nil) }

// UpdateVersion handles edits to a previously read definition. A missing ID
// (e.g. after an offline restore) must not turn a stale PUT into a creation.
func (s *SQLiteStore) UpdateVersion(def *Strategy) error { return s.save(def, updateDefinition, nil) }

// UpdateDraft also compares the account-local switch read by the editor.
// A pure switch does not increment the shared definition's version.
func (s *SQLiteStore) UpdateDraft(def *Strategy, expectedEnabled *bool) error {
	return s.save(def, editDraft, expectedEnabled)
}

// Historical flags are retained for audit. Only an activation on the exact
// current version participates in execution or blocks a shared edit.
func (s *SQLiteStore) checkSharedWrite(tx *sql.Tx, id string, version int) error {
	var profiles, active bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='profiles')").Scan(&profiles); err != nil {
		return err
	}
	q := `SELECT EXISTS(SELECT 1 FROM strategy_instances i
		WHERE i.strategy_id=? AND i.version=? AND i.account_id<>? AND i.enabled=1`
	if profiles {
		// Older installations could archive enabled accounts. Preserve their
		// history without letting an unreachable profile lock a definition.
		// A missing profile (including the legacy channel) is still protected.
		q += " AND NOT EXISTS(SELECT 1 FROM profiles p WHERE p.id=i.account_id AND p.archived=1)"
	}
	if err := tx.QueryRow(q+")", id, version, s.accountID).Scan(&active); err != nil {
		return err
	}
	if active {
		return ErrStrategyInUse
	}
	return nil
}

func (s *SQLiteStore) save(def *Strategy, action strategyWrite, expectedEnabled *bool) error {
	if err := validateStoredStrategy(def); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	next := *def
	now := time.Now()
	var version int
	var deleted bool
	err = tx.QueryRow("SELECT version,deleted FROM strategies WHERE id=?", def.ID).Scan(&version, &deleted)
	exists := err == nil
	switch {
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return err
	case exists && !deleted && action == createDefinition:
		return fmt.Errorf("strategy %q: %w", def.ID, os.ErrExist)
	case !exists && (action == updateDefinition || action == editDraft):
		return ErrStrategyVersionConflict
	case exists && action != createDefinition && (deleted || def.Version != version):
		return ErrStrategyVersionConflict
	case exists && !deleted:
		old, err := scanDefinition(tx.QueryRow(currentQuery+" AND h.id=?", s.accountID, def.ID))
		if err != nil {
			return err
		}
		next.CreatedAt, next.UpdatedAt = old.CreatedAt, old.UpdatedAt
		// Legacy switch-only requests can be retried idempotently, but an
		// old enable request must not undo a subsequent stop.
		reenabling := action == editDraft && !old.Enabled && next.Enabled
		if expectedEnabled != nil && *expectedEnabled != old.Enabled ||
			(expectedEnabled != nil || reenabling) && next.SwitchRevision != old.SwitchRevision {
			return ErrActivationConflict
		}
		next.SwitchRevision = old.SwitchRevision
		// The editor sends the full definition even for a switch. Repeated
		// requests must be idempotent too, including after a lost response.
		toggle := old.Enabled != next.Enabled
		old.Enabled = next.Enabled
		before, err := json.Marshal(old)
		if err != nil {
			return err
		}
		after, err := json.Marshal(next)
		if err != nil {
			return err
		}
		if bytes.Equal(before, after) {
			if toggle {
				if err := s.setEnabled(tx, &next); err != nil {
					return err
				}
				if _, err := tx.Exec("DELETE FROM strategy_memory WHERE account_id=? AND strategy_id=?", s.accountID, def.ID); err != nil {
					return err
				}
			}
			if err := tx.Commit(); err != nil {
				return err
			}
			*def = next
			return nil
		}
		if err = s.checkSharedWrite(tx, def.ID, version); err != nil {
			return err
		}
		// Older clients can still send an explicit on/off switch. Do not
		// implicitly re-enable a stopped account when saving a changed draft.
		if action == editDraft && expectedEnabled == nil && toggle && next.Enabled {
			return ErrActivationConflict
		}
	default:
		next.CreatedAt = now
	}
	next.Version = version + 1
	next.SwitchRevision = 0
	next.UpdatedAt = now
	body := next
	body.Enabled = false
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	if err = s.insert(tx, &next, raw, exists); err != nil {
		return err
	}
	if exists {
		if _, err = tx.Exec("DELETE FROM strategy_memory WHERE strategy_id=?", def.ID); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	*def = next
	return nil
}

func (s *SQLiteStore) insert(tx *sql.Tx, def *Strategy, raw []byte, replace bool) error {
	if _, err := tx.Exec("INSERT INTO strategy_versions(strategy_id,version,body) VALUES(?,?,?)", def.ID, def.Version, string(raw)); err != nil {
		return err
	}
	q := "INSERT INTO strategies(id,version) VALUES(?,?)"
	if replace {
		q += " ON CONFLICT(id) DO UPDATE SET version=excluded.version,deleted=0"
	}
	if _, err := tx.Exec(q, def.ID, def.Version); err != nil {
		return err
	}
	return s.setEnabled(tx, def)
}

func (s *SQLiteStore) setEnabled(tx *sql.Tx, def *Strategy) error {
	return tx.QueryRow(`INSERT INTO strategy_instances(account_id,strategy_id,version,enabled) VALUES(?,?,?,?)
		ON CONFLICT(account_id,strategy_id,version) DO UPDATE SET
			enabled=excluded.enabled, switch_revision=switch_revision+(enabled<>excluded.enabled)
		RETURNING switch_revision`, s.accountID, def.ID, def.Version, def.Enabled).Scan(&def.SwitchRevision)
}

func (s *SQLiteStore) Delete(id string) error {
	return s.deleteVersion(id, nil)
}

func (s *SQLiteStore) DeleteVersion(id string, expected int) error {
	return s.deleteVersion(id, &expected)
}

func (s *SQLiteStore) deleteVersion(id string, expected *int) error {
	if err := sanitizeID(id); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	err = tx.QueryRow("SELECT version FROM strategies WHERE id=? AND deleted=0", id).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return os.ErrNotExist
	}
	if err != nil {
		return err
	}
	if expected != nil && version != *expected {
		return ErrStrategyVersionConflict
	}
	if err = s.checkSharedWrite(tx, id, version); err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE strategies SET deleted=1 WHERE id=? AND version=? AND deleted=0", id, version); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM strategy_memory WHERE strategy_id=?", id); err != nil {
		return err
	}
	return tx.Commit()
}
