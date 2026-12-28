package store

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

const radarSchema = `
CREATE TABLE IF NOT EXISTS radar_events (
	seq INTEGER PRIMARY KEY,
	universe TEXT NOT NULL,
	body TEXT NOT NULL CHECK(json_valid(body))
);
CREATE INDEX IF NOT EXISTS radar_recent ON radar_events(universe,seq);
CREATE TABLE IF NOT EXISTS radar_import (
	id INTEGER PRIMARY KEY CHECK(id=1),
	imported_at INTEGER NOT NULL,
	retained INTEGER NOT NULL
);`

// NewSQLiteRadarLog 首次启动时合并旧环境的全部有效记录，保留源文件。
// SQLite 只追加，历史不裁剪。内存回放及 Recent 每个市场仅取最新 maxRecent 条。
// 关闭 db 前先调用 RadarLog.Close，等待后台写完待落库的事件。
func NewSQLiteRadarLog(db *sql.DB, root string) (*RadarLog, error) {
	if db == nil || root == "" {
		return nil, errors.New("雷达历史需要数据库和原始数据目录")
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(radarSchema); err != nil {
		return nil, err
	}
	var imported bool
	if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM radar_import WHERE id=1)").Scan(&imported); err != nil {
		return nil, err
	}
	if !imported {
		if err = importRadar(tx, root); err != nil {
			return nil, fmt.Errorf("迁移雷达历史失败: %w", err)
		}
	}
	log := newRadarLog()
	log.db = db
	if err = log.loadSQLite(tx); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	go log.run()
	return log, nil
}

func importRadar(tx *sql.Tx, root string) error {
	// Stream old logs into a temporary table. Preserve repeated observations
	// within each log, deduplicate exact copies from other environments, then
	// merge by timestamp with file order as a deterministic tie breaker.
	if _, err := tx.Exec(`CREATE TEMP TABLE radar_legacy (
		seq INTEGER PRIMARY KEY, source INTEGER, universe TEXT, seconds INTEGER, nanos INTEGER, body TEXT
	);
	CREATE INDEX radar_legacy_key ON radar_legacy(body,source)`); err != nil {
		return err
	}
	stmt, err := tx.Prepare(`INSERT INTO radar_legacy(source,universe,seconds,nanos,body)
		SELECT ?1,?2,?3,?4,?5
		WHERE NOT EXISTS (SELECT 1 FROM radar_legacy WHERE body=?5 AND source<?1)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for source, mode := range []string{"", "paper", "demo", "live"} {
		dir := filepath.Join(root, "radar")
		if mode != "" {
			dir = filepath.Join(root, "trading", mode, "radar")
		}
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			u, ok := strings.CutSuffix(entry.Name(), ".jsonl")
			if !ok || !config.ValidUniverse(u) {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			if err := stageRadar(stmt, source, u, path); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
		}
	}
	_, err = tx.Exec(`INSERT INTO radar_events(universe,body)
		SELECT universe,body FROM radar_legacy ORDER BY seconds,nanos,seq;
		INSERT INTO radar_import(id,imported_at,retained)
		SELECT 1,?,count(*) FROM radar_legacy;
		DROP TABLE radar_legacy`, time.Now().UnixMilli())
	return err
}

func stageRadar(stmt *sql.Stmt, source int, u, path string) error {
	f, err := os.Open(path) // openLog repairs truncated tails, so use a read-only handle.
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), maxLogLine)
	skipped := 0
	for sc.Scan() {
		var ev model.RadarEvent
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Symbol == "" || ev.Universe != "" && ev.Universe != u {
			skipped++
			continue
		}
		ev.Universe = u
		body, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		if _, err = stmt.Exec(source, u, ev.TS.Unix(), ev.TS.Nanosecond(), string(body)); err != nil {
			return err
		}
	}
	if skipped > 0 {
		slog.Warn("skipped invalid radar history", "file", path, "rows", skipped)
	}
	return sc.Err()
}

func (l *RadarLog) loadSQLite(tx *sql.Tx) error {
	// Index seeks instead of DISTINCT or window functions over the archive.
	var u string
	for {
		err := tx.QueryRow("SELECT universe FROM radar_events WHERE universe>? ORDER BY universe LIMIT 1", u).Scan(&u)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := l.loadMarket(tx, u); err != nil {
			return err
		}
	}
}

func (l *RadarLog) loadMarket(tx *sql.Tx, u string) error {
	rows, err := tx.Query("SELECT body FROM radar_events WHERE universe=? ORDER BY seq DESC LIMIT ?", u, maxRecent)
	if err != nil {
		return err
	}
	defer rows.Close()
	b := &radarBuffer{}
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			return err
		}
		var ev model.RadarEvent
		if err = json.Unmarshal(raw, &ev); err != nil {
			return err
		}
		if !config.ValidUniverse(u) || ev.Universe != u {
			return errors.New("雷达事件所属市场异常")
		}
		b.rows = append(b.rows, ev)
	}
	slices.Reverse(b.rows)
	l.markets[u] = b
	return rows.Err()
}

func insertRadar(tx *sql.Tx, u string, rows []model.RadarEvent) error {
	stmt, err := tx.Prepare("INSERT INTO radar_events(universe,body) VALUES(?,?)")
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, ev := range rows {
		body, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		if _, err = stmt.Exec(u, string(body)); err != nil {
			return err
		}
	}
	return nil
}

func (l *RadarLog) flushSQLite(u string, b *radarBuffer) {
	l.mu.Lock()
	pending := b.queued
	b.queued = nil
	l.mu.Unlock()
	if len(pending) == 0 {
		return
	}
	var err error
	for len(pending) > 0 {
		n := min(len(pending), maxRecent)
		if err = l.writeSQLite(u, pending[:n]); err != nil {
			break
		}
		pending = pending[n:]
	}
	l.mu.Lock()
	notify := err != nil && !b.failed
	lost := b.dropped
	b.dropped = 0
	b.failed = err != nil
	if err != nil {
		// A failed transaction rolled back. Retry only its unwritten suffix
		// followed by events collected while this batch was in flight.
		b.queued = append(pending, b.queued...)
		if n := len(b.queued) - maxRadarRetry; n > 0 {
			lost += n
			b.queued = slices.Clone(b.queued[n:])
		}
	}
	l.mu.Unlock()
	if lost > 0 {
		slog.Error("雷达历史重试队列已满，部分异动未能保存", "market", u, "dropped", lost)
	}
	if notify {
		slog.Warn("radar persist failed, retrying", "market", u, "err", err)
	}
}

func (l *RadarLog) writeSQLite(u string, rows []model.RadarEvent) error {
	tx, err := l.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = insertRadar(tx, u, rows); err != nil {
		return err
	}
	return tx.Commit()
}
