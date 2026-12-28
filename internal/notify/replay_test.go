package notify

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/model"
)

func TestTradeCommittedBeforeProtectionCannotPickUpNewChannel(t *testing.T) {
	db := notificationDB(t)
	c := startCenter(t, db, acceptedChannel(channelID, "a"), acceptedChannel(otherID, "a"))
	empty := submitted("no rule")
	empty.Original = &model.ActivityPublication{CaptureFirst: true}
	if len(c.Capture("a", empty)) != 0 {
		t.Fatal("unexpected projection")
	}
	subscribe(t, c, "a", subscription(channelID))
	a := submitted("before protection")
	a.Original = &model.ActivityPublication{CaptureFirst: true}
	if len(c.Capture("a", a)) == 0 {
		t.Fatal("missing first projection")
	}
	r := subscription(otherID)
	r.Name = "new rule"
	if err := c.Save("a", Settings{Version: 1, Rules: []Rule{r, subscription(channelID)}}); err != nil {
		t.Fatal(err)
	}
	c.Publish("a", empty)
	c.Publish("a", a)
	c.Close()
	v := centerView(t, c, "a")
	if len(v.Recent) != 1 || v.Recent[0].Channel != channelID || v.Recent[0].Message != a.ClientID {
		t.Fatal("new channel inherited a committed fact", v)
	}
}

func TestLateOrderReportCannotRebindEarlierPublication(t *testing.T) {
	db := notificationDB(t)
	c := startCenter(t, db, acceptedChannel(channelID, "a"), acceptedChannel(otherID, "a"))
	early := submitted("unsubscribed")
	early.Original = new(model.ActivityPublication)
	c.Publish("a", early)
	subscribe(t, c, "a", subscription(channelID))
	a := submitted("submission")
	a.Original = new(model.ActivityPublication)
	c.Publish("a", a)
	awaitView(t, c, "a", func(v View) bool { return len(v.Recent) == 1 && v.Recent[0].State == "sent" })
	first := c.Capture("a", a)
	subscribe(t, c, "a", subscription(otherID))
	if len(c.Capture("a", early)) != 0 {
		t.Fatal("activity before subscription was rebound")
	}
	late := c.Capture("a", a)
	if len(first) == 0 || string(first) != string(late) {
		t.Fatal("later report changed creation time or recipients")
	}
	if raw := c.Capture("b", a); len(raw) != 0 {
		t.Fatal("rebound account")
	}
	var events []durableEvent
	if err := json.Unmarshal(late, &events); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.restore(events[0]); ok {
		t.Fatal("revoked subscription still usable")
	}
}

func TestBadRecordCannotBlockOtherAccountsOrHealthyRecords(t *testing.T) {
	db := notificationDB(t)
	ch := acceptedChannel(channelID, "a", "b")
	c := startCenter(t, db, ch)
	subscribe(t, c, "a", subscription(channelID))
	subscribe(t, c, "b", subscription(channelID))
	c.Close()
	runSQL(t, db, `INSERT INTO orders(account_id,body) VALUES('a','{"_notice":{}}'),('b',json_object('_notice',json(?)))`, c.Capture("b", submitted("ledger")))
	s := testSpool(t, db)
	_, env := c.match("b", submitted("spool"))
	valid, _ := json.Marshal(c.freeze(env))
	if err := s.putBatch([][]byte{[]byte("invalid entry"), valid}); err != nil {
		t.Fatal(err)
	}
	s.close()
	c = startCenter(t, db, ch)
	awaitView(t, c, "b", func(v View) bool {
		return v.Reliability.Recovered == 1 && v.Reliability.Degraded && v.Reliability.Staged == 0 && len(v.Recent) == 2 && v.Recent[0].State == "sent" && v.Recent[1].State == "sent"
	})
	if len(centerView(t, c, "a").Recent) != 0 {
		t.Fatal("wrong account")
	}
}

func TestRecoverWithNoChannelThenOverlappingCooldown(t *testing.T) {
	db := notificationDB(t)
	ch := acceptedChannel(channelID, "a")
	c := startCenter(t, db, ch)
	r := subscription(channelID)
	r.Cooldown = 60
	subscribe(t, c, "a", r)
	c.Publish("a", submitted("new"))
	awaitView(t, c, "a", func(v View) bool { return len(v.Recent) == 1 && v.Recent[0].State == "sent" })
	c.Close()
	_, env := c.match("a", submitted("earlier"))
	env.created = env.created.Add(-10 * time.Second)
	data, _ := json.Marshal([]durableEvent{c.freeze(env)})
	runSQL(t, db, `INSERT INTO orders(account_id,body) VALUES('a',json_object('_notice',json(?)))`, data)
	off := startCenter(t, db)
	off.Close()
	c = startCenter(t, db, ch)
	awaitView(t, c, "a", func(v View) bool { return v.Suppressed == 1 && len(v.Recent) == 1 && v.Recent[0].Message == "new" })
}

func TestSpoolAndJournalCompeteAfterRestartWithoutDoubleDelivery(t *testing.T) {
	db := notificationDB(t)
	var calls atomic.Int32
	ch := mockChannel(channelID, func(context.Context, string, string, string) result {
		calls.Add(1)
		return result{state: "sent"}
	}, "a")
	c := startCenter(t, db, ch)
	subscribe(t, c, "a", subscription(channelID))
	runSQL(t, db, blockOutbox)
	a := submitted("present in both stores")
	a.Original = &model.ActivityPublication{CaptureFirst: true}
	data := c.Capture("a", a)
	runSQL(t, db, `INSERT INTO orders(account_id,body) VALUES('a',json_object('_notice',json(?)))`, data)
	c.Publish("a", a)
	awaitView(t, c, "a", func(v View) bool { return v.Reliability.Staged == 1 && v.Reliability.Retries > 0 })
	c.Close()
	runSQL(t, db, "DROP TRIGGER block_outbox")
	c = startCenter(t, db, ch)
	awaitView(t, c, "a", func(v View) bool {
		var cursor int64
		err := db.QueryRow("SELECT last_seq FROM notification_cursor WHERE source='orders'").Scan(&cursor)
		return err == nil && cursor == 1 && v.Reliability.Staged == 0 && len(v.Recent) == 1 && v.Recent[0].State == "sent"
	})
	c.Close()
	if calls.Load() != 1 {
		t.Fatal("recovery sent more than once", calls.Load())
	}
}
