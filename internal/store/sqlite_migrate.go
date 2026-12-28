package store

import (
	"bufio"
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"binance-trader/internal/model"
)

// importFiles is a single schema + data transaction. Version zero means
// no previous import committed. After success the originals remain untouched
// and must never become a second source of truth.
func (db *Database) importFiles() error {
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(schemaV1); err != nil {
		return fmt.Errorf("创建交易数据库: %w", err)
	}
	for _, mode := range []string{"legacy", "paper", "demo", "live"} {
		dir, id, filename := db.root, "legacy", "state.json"
		if mode != "legacy" {
			dir = filepath.Join(db.root, "trading", mode)
			id, filename = "default-"+mode, "portfolio.json"
		}
		path := filepath.Join(dir, filename)
		if err = importSnapshot(tx, db.root, path, id, mode); err != nil {
			return fmt.Errorf("迁移账本 %s: %w", path, err)
		}
		for _, table := range []string{"orders", "trades", "signals", "audit", "events"} {
			path = filepath.Join(dir, table+".jsonl")
			if err = importJournal(tx, db.root, path, id, table); err != nil {
				return fmt.Errorf("迁移流水 %s: %w", path, err)
			}
		}
	}
	// Detect orphaned journals before committing the migration marker. A
	// restored snapshot must still be picked up on the next startup.
	if err = checkJournalSnapshots(tx); err != nil {
		return err
	}
	// The import marker and every imported row cross the same commit boundary.
	if _, err = tx.Exec(fmt.Sprintf("PRAGMA application_id=%d; PRAGMA user_version=%d", applicationID, schemaVersion)); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	slog.Info("交易账本迁移完成，原始文件已保留", "schema", schemaVersion)
	return nil
}

func recordSource(tx *sql.Tx, source, id string, imported, skipped int) error {
	_, err := tx.Exec("INSERT INTO import_sources(source,account_id,imported,rejected) VALUES(?,?,?,?)", source, id, imported, skipped)
	return err
}

func importSnapshot(tx *sql.Tx, root, path, id, mode string) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	kind := "runtime"
	if mode == "legacy" {
		if _, err = decodeRuntime(raw); err != nil {
			return err
		}
	} else {
		kind = "portfolio"
		var p struct {
			exposureView
			Mode     string
			Locks    map[string]string
			Rates    map[string]float64
			DayStart *float64
			Peak     float64
		}
		if err = json.Unmarshal(raw, &p); err != nil {
			return err
		}
		if p.Mode != mode || p.Locks == nil || p.Quotes == nil || p.Assets == nil || p.Rates == nil || p.DayStart == nil || p.Peak <= 0 {
			return errors.New("交易账本环境不符或字段缺失，请先核对源文件")
		}
		if _, err = p.hasExposure(); err != nil {
			return err
		}
	}
	if err = saveSnapshot(tx, id, kind, raw, ""); err != nil {
		return err
	}
	name, err := filepath.Rel(root, path)
	if err != nil {
		return err
	}
	return recordSource(tx, filepath.ToSlash(name), id, 1, 0)
}

func validRecord(raw []byte, table string) bool {
	if len(raw) == 0 || raw[0] != '{' {
		return false
	}
	var dst any
	switch table {
	case "orders":
		dst = new(model.Order)
	case "trades":
		dst = new(model.TradeRecord)
	case "signals":
		dst = new(model.Signal)
	case "audit":
		dst = new(model.AuditEvent)
	case "events":
		dst = new(eventRec)
	default:
		return false
	}
	return json.Unmarshal(raw, dst) == nil
}

func importJournal(tx *sql.Tx, root, path, id, table string) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	name, err := filepath.Rel(root, path)
	if err != nil {
		return err
	}
	name = filepath.ToSlash(name)
	stmt, err := tx.Prepare("INSERT INTO " + table + "(account_id,body) VALUES(?,?)")
	if err != nil {
		return err
	}
	defer stmt.Close()
	n, bad, line := 0, 0, 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), maxLogLine)
	for sc.Scan() {
		line++
		raw := bytes.TrimSpace(sc.Bytes())
		if len(raw) == 0 {
			continue
		}
		// As with the old replay, an interrupted final write does not discard
		// valid history. Keep each rejected line and its source for inspection.
		if !validRecord(raw, table) {
			if _, err = tx.Exec("INSERT INTO import_rejects(source,line,raw) VALUES(?,?,?)", name, line, sc.Bytes()); err != nil {
				return err
			}
			bad++
			continue
		}
		if _, err = stmt.Exec(id, string(raw)); err != nil {
			return fmt.Errorf("第 %d 行: %w", line, err)
		}
		n++
	}
	if err = sc.Err(); err != nil {
		return err
	}
	if bad > 0 {
		slog.Warn("异常旧流水已隔离至 import_rejects", "file", name, "rows", bad)
	}
	return recordSource(tx, name, id, n, bad)
}
