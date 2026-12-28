package universehistory

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/strategyx"
)

const historySchema = `
CREATE TABLE universe_history (
	market TEXT NOT NULL,
	at INTEGER NOT NULL CHECK(at>=0),
	until INTEGER NOT NULL CHECK(at<until AND until<=253402300800),
	members TEXT NOT NULL CHECK(json_valid(members) AND json_type(members,'$.symbols') IS 'array'),
	PRIMARY KEY(market,at)
) WITHOUT ROWID;
CREATE TABLE universe_history_import (
	singleton INTEGER PRIMARY KEY CHECK(singleton=1),
	files INTEGER NOT NULL CHECK(files>=0),
	records INTEGER NOT NULL CHECK(records>=0)
);`

// NewSQLite shares the observed public universe across accounts. Only the first
// open reads the old directories. The caller closes the database after Close.
func NewSQLite(db *sql.DB, root string) (*Store, error) {
	return newSQLite(db, root, time.Now)
}

func newSQLite(db *sql.DB, root string, now func() time.Time) (*Store, error) {
	if db == nil || root == "" {
		return nil, errors.New("监控池历史缺少数据库或数据目录")
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var tables int
	if err := tx.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE type='table'
		AND name IN ('universe_history','universe_history_import')`).Scan(&tables); err != nil {
		return nil, err
	}
	switch tables {
	case 0:
		if _, err = tx.Exec(historySchema); err != nil {
			return nil, err
		}
		if err = importHistory(tx, root); err != nil {
			return nil, err
		}
	case 2:
		var ready bool
		if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM universe_history_import
			WHERE singleton=1 AND (records=0 OR EXISTS(SELECT 1 FROM universe_history)))`).Scan(&ready); err != nil || !ready {
			return nil, errors.New("监控池历史迁移记录异常，请检查数据库备份")
		}
	default:
		return nil, errors.New("监控池历史表不完整，请检查数据库备份")
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return startStore("", db, now), nil
}

func importHistory(tx *sql.Tx, root string) error {
	dirs := []string{root}
	for _, mode := range []string{"paper", "demo", "live"} {
		dirs = append(dirs, filepath.Join(root, "trading", mode))
	}
	files, records := 0, 0
	for _, dir := range dirs {
		base := filepath.Join(dir, "universe-history")
		markets, err := os.ReadDir(base)
		if errors.Is(err, os.ErrNotExist) {
			// On Windows a regular file used as a directory can also give ENOENT.
			if _, statErr := os.Lstat(base); errors.Is(statErr, os.ErrNotExist) {
				continue
			}
		}
		if err != nil {
			return err
		}
		for _, market := range markets {
			if !config.ValidUniverse(market.Name()) {
				continue
			}
			path := filepath.Join(base, market.Name())
			if !market.IsDir() {
				return fmt.Errorf("监控池历史 %q 不是普通目录", path)
			}
			entries, err := os.ReadDir(path)
			if err != nil {
				return err
			}
			for _, entry := range entries {
				date, ok := strings.CutSuffix(entry.Name(), ".jsonl")
				if !ok {
					continue
				}
				file := filepath.Join(path, entry.Name())
				if _, err := time.Parse(time.DateOnly, date); err != nil || !entry.Type().IsRegular() {
					return fmt.Errorf("监控池历史文件 %q 无效，请核对后重试", file)
				}
				n, err := importDay(tx, market.Name(), file)
				if err != nil {
					return fmt.Errorf("监控池历史 %q 迁移失败，源文件已保留，请核对各环境同一时段记录后重试，%w", file, err)
				}
				files++
				records += n
			}
		}
	}
	_, err := tx.Exec("INSERT INTO universe_history_import VALUES(1,?,?)", files, records)
	return err
}

func importDay(tx *sql.Tx, market, file string) (int, error) {
	// Stream one validated repeat chain at a time. The interactive query
	// budget is inapplicable here; readDay still bounds each source record.
	n := 0
	var prev strategyx.PoolSnapshot
	err := readDay(file, nil, func(p strategyx.PoolSnapshot) error {
		n++
		if prev.Until != 0 {
			if prev.Until == p.At && samePool(prev, p) {
				prev.Until = p.Until
				return nil
			}
			if err := mergeHistory(tx, market, prev); err != nil {
				return err
			}
		}
		prev = p
		return nil
	})
	if err == nil && n > 0 {
		err = mergeHistory(tx, market, prev)
	}
	return n, err
}

func (s *Store) appendSQLite(item interval) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := mergeHistory(tx, item.market, item.pool); err != nil {
		return err
	}
	return tx.Commit()
}

type members struct {
	Symbols  []string `json:"symbols"`
	Excluded []string `json:"excluded,omitempty"`
}

// Only the closest predecessor and rows starting inside or exactly at the end
// of the interval may overlap or touch it. Canonical lists ignore symbol order.
const firstPossible = `coalesce((SELECT max(at) FROM universe_history WHERE market=?1 AND at<=?2),?2)`

func mergeHistory(tx *sql.Tx, market string, p strategyx.PoolSnapshot) error {
	if p.Unknown || p.Until == 0 {
		return errors.New("监控池归档只能记录已确认的有限区间")
	}
	h, err := strategyx.NewPoolHistory([]strategyx.PoolSnapshot{p})
	if err != nil {
		return err
	}
	p = h.Snapshots()[0]
	raw, err := json.Marshal(members{p.Symbols, p.Excluded})
	if err != nil {
		return err
	}
	var first, last, conflict sql.NullInt64
	err = tx.QueryRow(`SELECT min(at) FILTER (WHERE members=?4), max(until) FILTER (WHERE members=?4),
		min(at) FILTER (WHERE members<>?4 AND at<?3 AND until>?2)
		FROM universe_history WHERE market=?1 AND at>=`+firstPossible+` AND at<=?3 AND until>=?2`,
		market, p.At, p.Until, string(raw)).Scan(&first, &last, &conflict)
	if err != nil {
		return err
	}
	if conflict.Valid {
		return fmt.Errorf("%s 在 UTC 秒 %d 的成分记录冲突", market, max(p.At, conflict.Int64))
	}
	if first.Valid {
		p.At, p.Until = min(p.At, first.Int64), max(p.Until, last.Int64)
		if _, err = tx.Exec("DELETE FROM universe_history WHERE market=? AND at>=? AND at<?", market, p.At, p.Until); err != nil {
			return err
		}
	}
	_, err = tx.Exec("INSERT INTO universe_history(market,at,until,members) VALUES(?,?,?,?)", market, p.At, p.Until, string(raw))
	return err
}

const pageSize = 128

type historyRow struct {
	at, until int64
	raw       []byte
}

// The archive lock keeps the timeline stable. Release the shared SQLite
// connection between pages and before decoding so trading writes can proceed.
func (s *Store) readSQLite(universe string, from, to int64, edgesOnly bool, add func(strategyx.PoolSnapshot) error) error {
	query := `SELECT at,until,members FROM universe_history WHERE market=?1 AND at>=` + firstPossible +
		` AND at<=?3 AND until>?2 AND at>?4 ORDER BY at LIMIT ?5`
	if edgesOnly {
		query = `SELECT at,until,members FROM universe_history WHERE market=?1 AND at IN (
			(SELECT min(at) FROM universe_history WHERE market=?1),
			(SELECT max(at) FROM universe_history WHERE market=?1 AND at<=?2)) ORDER BY at`
	}
	budget := 64 << 20
	cursor := int64(-1)
	for {
		args := []any{universe, from, to, cursor, pageSize}
		if edgesOnly {
			args = []any{universe, to}
		}
		page, err := s.historyPage(query, args, &budget)
		if err != nil {
			return err
		}
		for _, row := range page {
			var data members
			if err := json.Unmarshal(row.raw, &data); err != nil || data.Symbols == nil {
				return errors.New("监控池历史成分记录无效")
			}
			p := strategyx.PoolSnapshot{At: row.at, Until: row.until, Symbols: data.Symbols, Excluded: data.Excluded}
			if err := add(p); err != nil {
				return err
			}
			cursor = row.at
		}
		if len(page) < pageSize {
			return nil
		}
	}
}

func (s *Store) historyPage(query string, args []any, budget *int) ([]historyRow, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var page []historyRow
	for rows.Next() {
		var row historyRow
		if err := rows.Scan(&row.at, &row.until, &row.raw); err != nil {
			return nil, err
		}
		*budget -= len(row.raw)
		if *budget < 0 {
			return nil, errors.New("监控池历史读取超过 64 MiB，请缩短回测区间")
		}
		page = append(page, row)
	}
	return page, rows.Err()
}
