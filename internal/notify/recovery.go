package notify

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"time"
)

// Only these append-only journals carry annotated facts. Imported/old rows,
// snapshots and unannotated order states must never generate new messages.
var journals = [...]string{"signals", "orders", "trades", "audit"}

func (c *Center) maintain(ctx context.Context) {
	prune := time.NewTimer(0)
	defer prune.Stop()
	replay := time.NewTimer(0)
	defer replay.Stop()
	started := time.Now()
	delay := 100 * time.Millisecond
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-prune.C:
			prune.Reset(c.prune(ctx))
		case <-replay.C:
			// Give live publication first chance. Only the previous process's
			// entries are eligible immediately at boot.
			cutoff := time.Now().Add(-5 * time.Second)
			if cutoff.Before(started) {
				cutoff = started
			}
			more, err := c.recoverPage(ctx, cutoff.UnixMilli())
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				if !c.replayError.Swap(true) {
					slog.Warn("通知流水恢复失败，将从原位置重试")
				}
				replay.Reset(delay)
				delay = min(5*time.Second, 2*delay)
				continue
			}
			c.replayError.Store(false)
			delay = 100 * time.Millisecond
			if more {
				replay.Reset(20 * time.Millisecond)
			} else {
				replay.Reset(15 * time.Second)
			}
		}
	}
}

// A cursor is advanced only after every applicable destination in the page
// is committed. A crash in the gap simply reuses the existing delivery keys.
func (c *Center) recoverPage(ctx context.Context, cutoff int64) (bool, error) {
	var batch []envelope
	progress := map[string]int64{}
	more := false
	for _, source := range journals {
		facts, seq, full, err := c.readJournal(ctx, source, cutoff)
		if err != nil {
			return false, err
		}
		if seq != 0 {
			progress[source] = seq
		}
		more = more || full
		batch = append(batch, facts...)
	}
	if len(progress) == 0 {
		return false, nil
	}
	slices.SortStableFunc(batch, func(a, b envelope) int { return cmp.Compare(a.created.UnixMilli(), b.created.UnixMilli()) })
	if err := c.enqueueBatch(batch, true); err != nil {
		c.retried(batch)
		return false, err
	}
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	for source, seq := range progress {
		if _, err = tx.ExecContext(ctx, `INSERT INTO notification_cursor(source,last_seq) VALUES(?,?)
 ON CONFLICT(source) DO UPDATE SET last_seq=max(last_seq,excluded.last_seq)`, source, seq); err != nil {
			return false, err
		}
	}
	return more, tx.Commit()
}

func (c *Center) readJournal(ctx context.Context, source string, cutoff int64) ([]envelope, int64, bool, error) {
	const limit = 32
	rows, err := c.reader.QueryContext(ctx, `SELECT seq,account_id,json_extract(body,'$._notice') FROM `+source+`
 WHERE seq>coalesce((SELECT last_seq FROM notification_cursor WHERE source=?),0) ORDER BY seq LIMIT ?`, source, limit)
	if err != nil {
		return nil, 0, false, err
	}
	defer rows.Close()
	// Release the read snapshot before decoding or matching.
	type record struct {
		seq     int64
		account string
		data    []byte
	}
	var page []record
	for rows.Next() {
		var r record
		if err := rows.Scan(&r.seq, &r.account, &r.data); err != nil {
			return nil, 0, false, err
		}
		page = append(page, r)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, false, err
	}
	rows.Close()
	var batch []envelope
	var last int64
	for _, r := range page {
		var facts []durableEvent
		if len(r.data) > 0 && json.Unmarshal(r.data, &facts) != nil {
			// Keep the actual ledger unchanged and advance past this row.
			c.quarantined.Store(true)
			slog.Error("流水通知数据无法识别，原记录已保留", "source", source, "seq", r.seq)
			last = r.seq
			continue
		}
		var current []envelope
		for _, f := range facts {
			if f.Account != r.account {
				continue
			}
			if f.Created > cutoff && f.Created <= time.Now().UnixMilli() {
				return batch, last, false, nil
			}
			if env, ok := c.restore(f); ok {
				current = append(current, env)
			}
		}
		batch = append(batch, current...)
		last = r.seq
	}
	return batch, last, len(page) == limit, nil
}
