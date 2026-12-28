package notify

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/model"
	"binance-trader/internal/store"
)

func runSQL(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func subscribe(t *testing.T, c *Center, account string, r Rule) {
	t.Helper()
	if err := c.Save(account, Settings{Rules: []Rule{r}, Version: centerView(t, c, account).Version}); err != nil {
		t.Fatal(err)
	}
}

const blockOutbox = `CREATE TRIGGER block_outbox BEFORE INSERT ON notification_outbox
 BEGIN SELECT RAISE(ABORT,'temporary outage'); END`

func TestBurstBeyondFastQueueDoesNotWaitForEitherDatabase(t *testing.T) {
	db := notificationDB(t)
	ch := mockChannel(channelID, func(ctx context.Context, _, _, _ string) result {
		<-ctx.Done()
		return result{state: "retrying"}
	}, "a")
	c := startCenter(t, db, ch)
	subscribe(t, c, "a", subscription(channelID))
	if c.disk.Load() == nil {
		t.Fatal("missing independent queue")
	}
	// Deliberately block both single-connection databases until every
	// callback has returned. A synchronous overflow or fallback would hang.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	staged, err := c.disk.Load().db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer staged.Rollback()
	const n = fastCapacity + 1000
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < n; i++ {
			c.Publish("a", submitted(fmt.Sprint(i)))
		}
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("trading waited on a notification write")
	}
	st := c.state("a")
	if st.overflow.Load() == 0 || st.dropped.Load() != 0 || st.buffered.Load() != n {
		t.Fatalf("incorrect overflow: %+v", c.reliability(st))
	}
	_ = staged.Rollback()
	// Main ledger remains blocked; the independent writer can still flush.
	deadline := time.Now().Add(15 * time.Second)
	for st.staged.Load() != n {
		if time.Now().After(deadline) {
			t.Fatalf("stalled behind ledger: %+v", c.reliability(st))
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = tx.Rollback()
	c.Close()
	rows, err := db.Query("SELECT message FROM notification_outbox ORDER BY seq")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var msg string
		if err := rows.Scan(&msg); err != nil || msg != fmt.Sprint(count) {
			t.Fatalf("message %d = %q, %v", count, msg, err)
		}
		count++
	}
	if rows.Err() != nil || count != n || st.staged.Load() != 0 || st.buffered.Load() != 0 || st.dropped.Load() != 0 {
		t.Fatalf("lost a buffered fact: count=%d, %v, %+v", count, rows.Err(), c.reliability(st))
	}
}

func TestOutboxOutageAndRestartPreserveStagedEvents(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprint("restart=", restart), func(t *testing.T) {
			root := t.TempDir()
			open := func() *store.Database {
				db, err := store.OpenSQLite(root)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { db.Close() })
				return db
			}
			db := open()
			var calls atomic.Int32
			ch := mockChannel(channelID, func(context.Context, string, string, string) result {
				calls.Add(1)
				return result{state: "sent"}
			}, "a", "b")
			c := startCenter(t, db.SQL(), ch)
			subscribe(t, c, "a", subscription(channelID))
			runSQL(t, db.SQL(), blockOutbox)
			c.Publish("a", submitted("to recover"))
			awaitView(t, c, "a", func(v View) bool {
				return v.Reliability.Degraded && v.Reliability.Retries > 0 && v.Reliability.Staged == 1 && len(v.Recent) == 0
			})
			if b := centerView(t, c, "b"); b.Reliability.Staged != 0 || b.Reliability.Retries != 0 || len(b.Recent) != 0 {
				t.Fatal("counters leaked", b)
			}
			if err := db.Account("a").SaveStateWithReport(model.RuntimeState{}, &model.Order{ClientID: "trading continues", Status: "FILLED", FilledQty: 1}, nil); err != nil {
				t.Fatal(err)
			}
			if restart {
				c.Close()
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
				db = open()
				c = startCenter(t, db.SQL(), ch)
				awaitView(t, c, "a", func(v View) bool { return v.Reliability.Staged == 1 && v.Reliability.Retries > 0 })
			}
			runSQL(t, db.SQL(), "DROP TRIGGER block_outbox")
			awaitView(t, c, "a", func(v View) bool {
				return !v.Reliability.Degraded && v.Reliability.Staged == 0 && len(v.Recent) == 1 && v.Recent[0].State == "sent"
			})
			c.Close()
			if calls.Load() != 1 {
				t.Fatalf("unexpected deliveries %d", calls.Load())
			}
		})
	}
}

func TestReadOnlyLedgerAtStartupStillStagesNotifications(t *testing.T) {
	db := notificationDB(t)
	ch := acceptedChannel(channelID, "a")
	c := startCenter(t, db, ch)
	subscribe(t, c, "a", subscription(channelID))
	c.Close()
	runSQL(t, db, "PRAGMA query_only=ON")
	c = startCenter(t, db, ch)
	c.Publish("a", submitted("during outage"))
	awaitView(t, c, "a", func(v View) bool {
		return v.Reliability.Staged == 1 && v.Reliability.Retries > 0 && v.Reliability.Degraded
	})
	runSQL(t, db, "PRAGMA query_only=OFF")
	awaitView(t, c, "a", func(v View) bool {
		return !v.Reliability.Degraded && v.Reliability.Staged == 0 && len(v.Recent) == 1 && v.Recent[0].State == "sent"
	})
}

func TestIgnoredWriteIsNotAnAcknowledgement(t *testing.T) {
	db := notificationDB(t)
	c := startCenter(t, db, acceptedChannel(channelID, "a"))
	subscribe(t, c, "a", subscription(channelID))
	disk := c.disk.Load().db
	runSQL(t, db, "CREATE TRIGGER ignored BEFORE INSERT ON notification_outbox BEGIN SELECT RAISE(IGNORE); END")
	runSQL(t, disk, "CREATE TRIGGER ignored BEFORE INSERT ON pending BEGIN SELECT RAISE(IGNORE); END")
	c.Publish("a", submitted("retry ignored"))
	awaitView(t, c, "a", func(v View) bool { return v.Reliability.Buffered == 1 && v.Reliability.Retries > 1 })
	runSQL(t, disk, "DROP TRIGGER ignored")
	awaitView(t, c, "a", func(v View) bool { return v.Reliability.Staged == 1 && v.Reliability.Retries > 3 })
	runSQL(t, db, "DROP TRIGGER ignored")
	awaitView(t, c, "a", func(v View) bool {
		return v.Reliability.Staged == 0 && len(v.Recent) == 1 && v.Recent[0].State == "sent"
	})
}

func TestShutdownRetriesShortDualOutage(t *testing.T) {
	db := notificationDB(t)
	c := startCenter(t, db, acceptedChannel(channelID, "a"))
	subscribe(t, c, "a", subscription(channelID))
	disk := c.disk.Load().db
	runSQL(t, db, blockOutbox)
	runSQL(t, disk, "CREATE TRIGGER blocked BEFORE INSERT ON pending BEGIN SELECT RAISE(ABORT,'locked'); END")
	c.Publish("a", submitted("preserve"))
	awaitView(t, c, "a", func(v View) bool { return v.Reliability.Buffered == 1 && v.Reliability.Retries > 1 })
	done := make(chan struct{})
	go func() { c.Close(); close(done) }()
	time.Sleep(100 * time.Millisecond)
	runSQL(t, db, "DROP TRIGGER block_outbox")
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown stalled")
	}
	if got := centerView(t, c, "a"); len(got.Recent) != 1 || got.Recent[0].Message != "preserve" {
		t.Fatal(got)
	}
}

func TestSpoolWriteFailureFallsBackAndRetriesBothStores(t *testing.T) {
	db := notificationDB(t)
	c := startCenter(t, db, acceptedChannel(channelID, "a"))
	subscribe(t, c, "a", subscription(channelID))
	disk := c.disk.Load().db
	runSQL(t, disk, `CREATE TRIGGER block_staging BEFORE INSERT ON pending BEGIN SELECT RAISE(ABORT,'full'); END`)
	c.Publish("a", submitted("direct"))
	awaitView(t, c, "a", func(v View) bool { return v.Reliability.Degraded && len(v.Recent) == 1 && v.Recent[0].State == "sent" })
	runSQL(t, db, blockOutbox)
	c.Publish("a", submitted("retained"))
	awaitView(t, c, "a", func(v View) bool { return v.Reliability.Buffered == 1 && v.Reliability.Retries >= 3 })
	runSQL(t, disk, "DROP TRIGGER block_staging")
	awaitView(t, c, "a", func(v View) bool { return v.Reliability.Staged == 1 && v.Reliability.Buffered == 0 })
	runSQL(t, db, "DROP TRIGGER block_outbox")
	awaitView(t, c, "a", func(v View) bool {
		return !v.Reliability.Degraded && len(v.Recent) == 2 && v.Recent[0].State == "sent" && v.Recent[0].Message == "retained"
	})
}

func TestOutboxCommitBeforeSpoolAckDoesNotResend(t *testing.T) {
	db := notificationDB(t)
	var calls atomic.Int32
	ch := mockChannel(channelID, func(context.Context, string, string, string) result {
		calls.Add(1)
		return result{state: "sent"}
	}, "a")
	c := startCenter(t, db, ch)
	r := subscription(channelID)
	r.Cooldown = 60
	subscribe(t, c, "a", r)
	disk := c.disk.Load().db
	runSQL(t, disk, `CREATE TRIGGER block_ack BEFORE DELETE ON pending BEGIN SELECT RAISE(ABORT,'failed ack'); END`)
	c.Publish("a", submitted("sent once"))
	c.Publish("a", submitted("muted once"))
	awaitView(t, c, "a", func(v View) bool {
		return v.Reliability.Retries > 0 && v.Reliability.Staged == 2 && len(v.Recent) == 1 && v.Recent[0].State == "sent"
	})
	runSQL(t, disk, "DROP TRIGGER block_ack")
	awaitView(t, c, "a", func(v View) bool { return v.Reliability.Staged == 0 && !v.Reliability.Degraded && v.Suppressed == 1 })
	c.Close()
	if calls.Load() != 1 {
		t.Fatal("ack loss duplicated a completed notification")
	}
}

func TestLedgerReplayBindsOriginalAccountRuleAndEndpoint(t *testing.T) {
	db := notificationDB(t)
	ch := acceptedChannel(channelID, "a", "b")
	c := startCenter(t, db, ch, acceptedChannel(otherID, "a"))
	r := subscription(channelID)
	subscribe(t, c, "a", r)
	subscribe(t, c, "b", r)
	c.Close() // construct a persisted backlog while there is no recovery worker
	// Simulate a ledger commit without live publication. The same fact
	// copied under another ledger account must not become a valid route.
	data := c.Capture("a", submitted("before edit"))
	runSQL(t, db, `INSERT INTO orders(account_id,body) VALUES('a',json_object('_notice',json(?))),('b',json_object('_notice',json(?)))`, data, data)
	r.Enabled = false
	subscribe(t, c, "a", r)
	r.Enabled = true
	subscribe(t, c, "a", r)
	late := subscription(otherID)
	late.Name = "new"
	data = c.Capture("a", submitted("same subscription"))
	runSQL(t, db, `INSERT INTO orders(account_id,body) VALUES('a',json_object('_notice',json(?)))`, data)
	if err := c.Save("a", Settings{Version: 3, Rules: []Rule{late, r}}); err != nil {
		t.Fatal(err)
	}
	b := c.Capture("b", submitted("same client"))
	runSQL(t, db, `INSERT INTO orders(account_id,body) VALUES('b',json_object('_notice',json(?)))`, b)
	c.Close()
	c = startCenter(t, db, ch, acceptedChannel(otherID, "a"))
	a := awaitView(t, c, "a", func(v View) bool {
		return v.Reliability.Recovered == 1 && len(v.Recent) == 1 && v.Recent[0].State == "sent"
	})
	if a.Recent[0].Message != "same subscription" || a.Recent[0].Channel != channelID {
		t.Fatal("replay applied a different rule", a)
	}
	awaitView(t, c, "b", func(v View) bool {
		return v.Reliability.Recovered == 1 && len(v.Recent) == 1 && v.Recent[0].Message == "same client"
	})
	c.Close()
	ch.endpoint = "other"
	c = startCenter(t, db, ch)
	defer c.Close()
	var stored []durableEvent
	if err := json.Unmarshal(b, &stored); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.restore(stored[0]); ok {
		t.Fatal("reassigned endpoint accepted")
	}
}

func TestLateRecoveryMarkedAndCheckpointRetried(t *testing.T) {
	db := notificationDB(t)
	c := startCenter(t, db, acceptedChannel(channelID, "a"))
	subscribe(t, c, "a", subscription(channelID))
	c.Close()
	var events []durableEvent
	if err := json.Unmarshal(c.Capture("a", submitted("late")), &events); err != nil {
		t.Fatal(err)
	}
	events[0].Created = time.Now().Add(-time.Hour).UnixMilli()
	data, _ := json.Marshal(events)
	runSQL(t, db, `INSERT INTO orders(account_id,body) VALUES('a',json_object('_notice',json(?)))`, data)
	runSQL(t, db, `CREATE TRIGGER fail_progress BEFORE INSERT ON notification_cursor BEGIN SELECT RAISE(ABORT,'retry'); END`)
	c = startCenter(t, db, acceptedChannel(channelID, "a"))
	v := awaitView(t, c, "a", func(v View) bool {
		return v.Reliability.Degraded && v.Reliability.Recovered == 1 && len(v.Recent) == 1 && v.Recent[0].State == "sent"
	})
	if !strings.HasPrefix(v.Recent[0].Message, "【延迟补发") || !strings.HasSuffix(v.Recent[0].Message, "late") {
		t.Fatal("stale trade appeared current", v)
	}
	runSQL(t, db, "DROP TRIGGER fail_progress")
	awaitView(t, c, "a", func(v View) bool {
		return !v.Reliability.Degraded && v.Reliability.Recovered == 1 && len(v.Recent) == 1
	})
}
