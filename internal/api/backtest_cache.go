package api

import (
	"bytes"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// Persist only presentation metadata and output, never the submitted draft.
// A result is fetched on demand so inactive accounts do not pin 64 MiB each.
type backtestCache struct {
	db        *sql.DB
	accountID string
}

const backtestSchema = `
CREATE TABLE IF NOT EXISTS backtest_runs (
	seq INTEGER PRIMARY KEY,
	account_id TEXT NOT NULL,
	job_id TEXT NOT NULL,
	info TEXT NOT NULL CHECK(json_valid(info) AND json_extract(info,'$.id')=job_id),
	result_size INTEGER NOT NULL CHECK(result_size BETWEEN 0 AND 67108864),
	report BLOB,
	CHECK((result_size=0 AND report IS NULL) OR (result_size>0 AND report IS NOT NULL)),
	UNIQUE(account_id,job_id)
);
CREATE INDEX IF NOT EXISTS backtest_recent ON backtest_runs(account_id,seq);`

func (b *backtestJobs) attach(db *sql.DB, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if db == nil || strings.TrimSpace(id) == "" {
		return errors.New("回测缺少账户或数据库")
	}
	if b.cache != nil && b.cache.db == db && b.cache.accountID == id {
		return nil
	}
	if b.cache != nil || len(b.recent) > 0 {
		return errors.New("回测记录已绑定其他会话")
	}
	c := &backtestCache{db: db, accountID: id}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(backtestSchema); err != nil {
		return err
	}
	// An unfinished job after a process restart cannot be replayed without the
	// draft. Mark it terminal; a new request must get its own job ID.
	if _, err = tx.Exec(`UPDATE backtest_runs
	    SET info=json_set(info,'$.state','failed','$.error','服务重启时回测尚未完成，请重新提交')
	    WHERE account_id=? AND json_extract(info,'$.state')='running'`, id); err != nil {
		return err
	}
	recent, err := c.load(tx)
	if err != nil {
		return err
	}
	if err = c.prune(tx, recent); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	b.cache, b.recent = c, recent
	return nil
}

func (c *backtestCache) load(tx *sql.Tx) ([]*backtestJob, error) {
	rows, err := tx.Query(`SELECT info,result_size FROM backtest_runs WHERE account_id=?
		ORDER BY seq DESC LIMIT ?`, c.accountID, maxRecentBacktests+maxRunningBacktests)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []*backtestJob
	for rows.Next() {
		job := new(backtestJob)
		var raw []byte
		if err := rows.Scan(&raw, &job.size); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &job.info); err != nil {
			return nil, errors.New("回测记录格式无效")
		}
		if job.size < 0 || job.size > maxBacktestBytes || (job.info.State == "completed") != (job.size > 0) {
			return nil, errors.New("回测结果长度与记录不符")
		}
		jobs = append(jobs, job)
	}
	return retainBacktests(jobs), rows.Err()
}

func (c *backtestCache) start(info backtestInfo) error {
	raw, err := json.Marshal(info)
	if err != nil {
		return err
	}
	_, err = c.db.Exec(`INSERT INTO backtest_runs(account_id,job_id,info,result_size) VALUES(?,?,?,0)`, c.accountID, info.ID, string(raw))
	return err
}

func (c *backtestCache) finish(job *backtestJob, packed []byte, recent []*backtestJob) error {
	raw, err := json.Marshal(job.info)
	if err != nil {
		return err
	}
	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Replace allocates a fresh sequence number to match completion order,
	// including when an older job finishes later than a newer one.
	if _, err = tx.Exec(`INSERT OR REPLACE INTO backtest_runs(account_id,job_id,info,result_size,report)
		VALUES(?,?,?,?,?)`, c.accountID, job.info.ID, string(raw), job.size, packed); err != nil {
		return err
	}
	if err := c.prune(tx, recent); err != nil {
		return err
	}
	return tx.Commit()
}

func (c *backtestCache) prune(tx *sql.Tx, recent []*backtestJob) error {
	args := []any{c.accountID}
	query := "DELETE FROM backtest_runs WHERE account_id=?"
	if len(recent) > 0 {
		for _, job := range recent {
			args = append(args, job.info.ID)
		}
		query += " AND job_id NOT IN (?" + strings.Repeat(",?", len(recent)-1) + ")"
	}
	_, err := tx.Exec(query, args...)
	return err
}

func packBacktest(data []byte) []byte {
	var buf bytes.Buffer
	// bytes.Buffer cannot reject a write and BestSpeed is a valid gzip level.
	zipper, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	_, _ = zipper.Write(data)
	_ = zipper.Close()
	return buf.Bytes()
}

func (c *backtestCache) result(id string, size int) ([]byte, error) {
	var packed []byte
	err := c.db.QueryRow(`SELECT report FROM backtest_runs
		WHERE account_id=? AND job_id=? AND result_size=?`, c.accountID, id, size).Scan(&packed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} // evicted during a concurrent completion
	if err != nil {
		return nil, err
	}
	stream, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	raw, err := io.ReadAll(io.LimitReader(stream, int64(size)+1))
	if err != nil || len(raw) != size || !json.Valid(raw) {
		return nil, errors.New("回测报告损坏")
	}
	return raw, nil
}
