package notify

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"slices"
	"time"
)

// One writer process already owns the terminal database. Delivery never holds
// a transaction over HTTP. Keep logical keys beyond the remote 7 day window.
const notificationSchema = `
CREATE TABLE IF NOT EXISTS notification_instance(id INTEGER PRIMARY KEY CHECK(id=1), token TEXT NOT NULL);
INSERT OR IGNORE INTO notification_instance VALUES(1,lower(hex(randomblob(16))));
CREATE TABLE IF NOT EXISTS notification_cursor(source TEXT PRIMARY KEY, last_seq INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS notification_muted(event_key TEXT PRIMARY KEY, created INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS notify_muted_retention ON notification_muted(created);
CREATE TABLE IF NOT EXISTS notification_config(
 account TEXT PRIMARY KEY, version INTEGER NOT NULL, rules BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS notification_outbox(
 seq INTEGER PRIMARY KEY, event_key TEXT UNIQUE NOT NULL, account TEXT NOT NULL,
 channel TEXT NOT NULL, endpoint TEXT NOT NULL, channel_name TEXT NOT NULL,
 kind TEXT NOT NULL, rule_key TEXT NOT NULL, throttle TEXT NOT NULL,
 message TEXT NOT NULL, created INTEGER NOT NULL, updated INTEGER NOT NULL,
 state TEXT NOT NULL, due INTEGER NOT NULL, expires INTEGER NOT NULL,
 attempts INTEGER NOT NULL DEFAULT 0, receipt TEXT NOT NULL DEFAULT '', code TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS notify_pending ON notification_outbox(channel,due,seq) WHERE due>0;
CREATE INDEX IF NOT EXISTS notify_expiration ON notification_outbox(expires) WHERE due>0;
CREATE INDEX IF NOT EXISTS notify_recent ON notification_outbox(account,seq);
CREATE INDEX IF NOT EXISTS notify_throttle ON notification_outbox(throttle,created);
CREATE INDEX IF NOT EXISTS notify_retention ON notification_outbox(created);
`

type sender struct {
	destination
	endpointKey string
	center      *Center
	wake        chan struct{}
}
type pending struct {
	seq, due, expires                                 int64
	key, account, endpoint, kind, rule, text, receipt string
	attempts                                          int
}

// Yield the single SQLite connection between small batches. A backlog after
// downtime must not turn startup or hourly maintenance into one long write.
func (c *Center) prune(ctx context.Context) time.Duration {
	const batch = 128
	now := time.Now()
	expired, err := c.db.ExecContext(ctx, `UPDATE notification_outbox SET
 state=CASE WHEN receipt='' THEN 'expired' ELSE 'unconfirmed' END,code='expired',due=0,updated=?
 WHERE seq IN (SELECT seq FROM notification_outbox WHERE due>0 AND expires<=? ORDER BY expires LIMIT ?)`,
		now.UnixMilli(), now.UnixMilli(), batch)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("通知过期清理失败")
		}
		return time.Minute
	}
	deleted, err := c.db.ExecContext(ctx, `DELETE FROM notification_outbox
 WHERE seq IN (SELECT seq FROM notification_outbox WHERE due=0 AND created<? ORDER BY created LIMIT ?)`,
		now.Add(-8*24*time.Hour).UnixMilli(), batch)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("通知历史清理失败")
		}
		return time.Minute
	}
	muted, err := c.db.ExecContext(ctx, `DELETE FROM notification_muted WHERE rowid IN
 (SELECT rowid FROM notification_muted WHERE created<? ORDER BY created LIMIT ?)`, now.Add(-8*24*time.Hour).UnixMilli(), batch)
	if err != nil {
		return time.Minute
	}
	n, _ := expired.RowsAffected()
	k, _ := muted.RowsAffected()
	m, _ := deleted.RowsAffected()
	if n == batch || m == batch || k == batch {
		return 100 * time.Millisecond
	}
	return time.Hour
}

type delivery struct {
	target                              *sender
	rule                                *route
	account, kind                       string
	key, throttle, message, state, code string
	due, created                        int64
}

// Pick each channel's first matching rule and render only winning templates.
// No transaction or ledger connection is held during matching or rendering.
func (c *Center) prepare(env envelope) []delivery {
	used := make(map[string]bool)
	var jobs []delivery
	for _, r := range env.routes {
		var message string
		for _, id := range r.Channels {
			if used[id] {
				continue
			}
			used[id] = true
			ch := c.channels()[id]
			if ch == nil || !ch.allows(env.account) {
				continue
			}
			if message == "" {
				message = render(env.account, env.event, r.Template)
			}
			job := delivery{target: ch, rule: r, message: message, state: "queued", due: env.created.UnixMilli(),
				account: env.account, kind: env.event.Kind, created: env.created.UnixMilli(),
				key:      notificationKey(env.account, env.event, id),
				throttle: cooldownKey(env.account, env.event, id, r.key)}
			if !validMessage(message) {
				job.state, job.code, job.due, job.message = "failed", "invalid_text", 0, ""
			}
			jobs = append(jobs, job)
		}
	}
	return jobs
}

func (c *Center) enqueue(env envelope) error {
	return c.enqueueBatch([]envelope{env}, false)
}

// A crash after commit but before acknowledging the spool (or advancing
// a ledger cursor) is normal. Both deliveries and cooldown decisions need
// durable identities, including when the earlier delivery later fails.
func (c *Center) enqueueBatch(batch []envelope, replay bool) error {
	var jobs []delivery
	now := time.Now()
	for _, env := range batch {
		for _, j := range c.prepare(env) {
			if j.due != 0 && now.Sub(env.created) >= 15*time.Minute {
				// Only facts never enqueued get a new submission window.
				prefix := "【延迟补发 · " + env.created.UTC().Format("2006-01-02 15:04:05 UTC") + "】\n"
				msg := []rune(prefix + j.message)
				if len(msg) > 2000 {
					msg = append(msg[:1999], '…')
				}
				j.message = string(msg)
			}
			jobs = append(jobs, j)
		}
	}
	// Return the writer to trading between small chunks. A retry of a
	// partly committed batch will see existing idempotency keys.
	for group := range slices.Chunk(jobs, 24) {
		if err := c.commitDeliveries(group, replay); err != nil {
			return ErrUnavailable
		}
	}
	return nil
}

func (c *Center) commitDeliveries(group []delivery, replay bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now()
	var added, muted []int
	for i, j := range group {
		if replay || j.rule.Cooldown > 0 {
			// Recovery reads every annotated ledger record. Most of those
			// events have already been handled by the live intake.
			var known bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM notification_outbox WHERE event_key=?)
 OR EXISTS(SELECT 1 FROM notification_muted WHERE event_key=?)`, j.key, j.key).Scan(&known); err != nil {
				return err
			}
			if known {
				continue
			}
		}
		if j.rule.Cooldown > 0 {
			// An older fact may arrive late from the other queue.
			var cooling bool
			window := int64(j.rule.Cooldown) * 1000
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM notification_outbox WHERE throttle=?
 AND created>? AND created<? AND state NOT IN ('failed','cancelled','expired'))`,
				j.throttle, j.created-window, j.created+window).Scan(&cooling); err != nil {
				return err
			}
			if cooling {
				result, err := tx.ExecContext(ctx, "INSERT INTO notification_muted(event_key,created) VALUES(?,?)", j.key, j.created)
				if err != nil {
					return err
				}
				if n, err := result.RowsAffected(); err != nil || n != 1 {
					return ErrUnavailable
				}
				muted = append(muted, i)
				continue
			}
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO notification_outbox
 (event_key,account,channel,endpoint,channel_name,kind,rule_key,throttle,message,created,updated,state,code,due,expires)
 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(event_key) DO NOTHING`,
			j.key, j.account, j.target.ID, j.target.endpoint, j.target.Name, j.kind, j.rule.key, j.throttle, j.message,
			j.created, now.UnixMilli(), j.state, j.code, j.due, now.Add(15*time.Minute).UnixMilli())
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			// Only a confirmed conflict counts as success. An ignored insert
			// without an existing row must not acknowledge the durable fact.
			var found int
			if err := tx.QueryRowContext(ctx, "SELECT 1 FROM notification_outbox WHERE event_key=?", j.key).Scan(&found); err != nil {
				return err
			}
			continue
		}
		added = append(added, i)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, i := range muted {
		c.state(group[i].account).suppressed.Add(1)
	}
	for _, i := range added {
		if replay {
			c.state(group[i].account).recovered.Add(1)
		}
		wake(group[i].target.wake)
	}
	return nil
}

func (s *sender) enabled(p pending) bool {
	if !s.allows(p.account) || s.endpoint != p.endpoint {
		return false
	}
	if p.kind == "test" || p.receipt != "" {
		return true
	}
	for _, r := range s.center.state(p.account).rules.Load().byKind[p.kind] {
		if r.key == p.rule && slices.Contains(r.Channels, s.ID) {
			return true
		}
	}
	return false
}
func (c *Center) runChannel(id string) {
	ctx := c.ctx
	for ctx.Err() == nil {
		s := c.channels()[id]
		if s == nil {
			return
		}
		delay, err := s.step(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Warn("通知投递状态暂不可用")
			delay = 5 * time.Second
		}
		if delay <= 0 {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-time.After(delay):
		}
	}
}
func (s *sender) step(ctx context.Context) (time.Duration, error) {
	var p pending
	err := s.center.reader.QueryRowContext(ctx, `SELECT seq,event_key,account,endpoint,kind,rule_key,message,receipt,attempts,due,expires
 FROM notification_outbox WHERE channel=? AND due>0 ORDER BY due,seq LIMIT 1`, s.ID).
		Scan(&p.seq, &p.key, &p.account, &p.endpoint, &p.kind, &p.rule, &p.text, &p.receipt, &p.attempts, &p.due, &p.expires)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Hour, nil
	}
	if err != nil {
		return 0, err
	}
	if delay := time.Until(time.UnixMilli(p.due)); delay > 0 {
		return delay, nil
	}
	var res result
	switch {
	case time.Now().UnixMilli() >= p.expires:
		res = result{state: "expired", code: "expired"}
	case !s.enabled(p):
		res = result{state: "cancelled", code: "subscription_changed"}
	default:
		if s.center.channels()[s.ID] != s {
			return 0, nil
		}
		res = s.adapter.deliver(ctx, p.key, p.text, p.receipt)
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		p.attempts++
	}
	now := time.Now()
	if res.receipt != "" {
		p.receipt = res.receipt
		p.expires = min(res.expires.UnixMilli(), now.Add(24*time.Hour).UnixMilli())
	} else if p.receipt != "" && (res.state == "failed" || res.state == "expired" || res.state == "cancelled") {
		// A failed lookup says nothing about what the remote channel delivered.
		res.state = "unconfirmed"
	}
	next := int64(0)
	if res.state == "retrying" || res.state == "accepted" {
		// An accepted receipt always stays a GET, even after a transient error.
		if p.receipt != "" {
			res.state = "accepted"
		}
		delay := time.Second << min(5, max(0, p.attempts-1))
		next = min(p.expires, now.Add(max(delay, res.retryAfter)).UnixMilli())
	}
	_, err = s.center.db.ExecContext(ctx, `UPDATE notification_outbox SET state=?,code=?,receipt=?,attempts=?,updated=?,due=?,expires=? WHERE seq=? AND due>0`,
		res.state, res.code, p.receipt, p.attempts, now.UnixMilli(), next, p.expires, p.seq)
	if err == nil && res.code == "http_429" {
		// Back off this channel only. New arrivals cannot bypass the rate limit.
		select {
		case <-ctx.Done():
		case <-time.After(max(time.Second, res.retryAfter)):
		}
	}
	return 0, err
}
