package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"binance-trader/internal/model"
)

func acceptedChannel(id string, accounts ...string) destination {
	return mockChannel(id, func(context.Context, string, string, string) result {
		return result{state: "sent"}
	}, accounts...)
}

func TestCanStopOneSubscriptionAfterAnotherChannelIsRemoved(t *testing.T) {
	db := notificationDB(t)
	c := startCenter(t, db, acceptedChannel(channelID, "a"), acceptedChannel(otherID, "a"))
	one := subscription(channelID, otherID)
	two := one
	two.Name = "second"
	if err := c.Save("a", Settings{Rules: []Rule{one, two}}); err != nil {
		t.Fatal(err)
	}
	c.Close()
	// The first channel is no longer authorized for this account.
	c = startCenter(t, db, acceptedChannel(channelID, "b"), acceptedChannel(otherID, "a"))
	view := centerView(t, c, "a")
	if view.Warning == "" {
		t.Fatal("missing destination not visible to the subscriber")
	}
	s := view.Settings
	s.Rules[1].Enabled = false
	if err := c.Save("a", s); err != nil {
		t.Fatalf("cannot disable a subscription: %v", err)
	}
	s = centerView(t, c, "a").Settings
	s.Rules[1].Enabled = true
	if c.Save("a", s) == nil {
		t.Fatal("reactivated a rule with a revoked channel")
	}
	s = centerView(t, c, "a").Settings
	s.Rules[0].Template = "changed"
	if c.Save("a", s) == nil {
		t.Fatal("changed an enabled rule with a revoked destination")
	}
	c.Publish("a", submitted("allowed"))
	v := awaitView(t, c, "a", func(v View) bool { return len(v.Recent) > 0 && v.Recent[0].State == "sent" })
	if len(v.Recent) != 1 || v.Recent[0].Channel != otherID {
		t.Fatal("routed to an unauthorized channel", v.Recent)
	}
}

func TestRestoredOutboxCannotFollowReassignedChannel(t *testing.T) {
	db := notificationDB(t)
	ch := mockChannel(channelID, func(context.Context, string, string, string) result {
		return result{state: "retrying", code: "http_503", retryAfter: time.Hour}
	}, "a")
	c := startCenter(t, db, ch)
	if err := c.Save("a", Settings{Rules: []Rule{subscription(channelID)}}); err != nil {
		t.Fatal(err)
	}
	c.Publish("a", submitted("private"))
	awaitView(t, c, "a", func(v View) bool { return len(v.Recent) == 1 && v.Recent[0].State == "retrying" })
	c.Close()
	if _, err := db.Exec("UPDATE notification_outbox SET due=1 WHERE due>0"); err != nil {
		t.Fatal(err)
	}
	ch = mockChannel(channelID, func(_ context.Context, key, msg, receipt string) result {
		if msg != "b-only" {
			t.Error("reassigned channel received another account's message")
		}
		return result{state: "sent"}
	}, "b")
	c = startCenter(t, db, ch)
	awaitView(t, c, "a", func(v View) bool { return len(v.Recent) == 1 && v.Recent[0].State == "cancelled" })
	if err := c.Save("b", Settings{Rules: []Rule{subscription(channelID)}}); err != nil {
		t.Fatal(err)
	}
	c.Publish("b", submitted("b-only"))
	awaitView(t, c, "b", func(v View) bool { return len(v.Recent) == 1 && v.Recent[0].State == "sent" })
}

func TestOriginalStoredRuleRemainsBoundAfterUnrelatedEdit(t *testing.T) {
	db := notificationDB(t)
	c := startCenter(t, db, acceptedChannel(channelID, "a"))
	c.Close()
	r := subscription(channelID)
	r.RuleIDs = []string{" buy, high "}
	raw, err := json.Marshal([]Rule{r})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO notification_config(account,version,rules) VALUES('a',7,?)", raw); err != nil {
		t.Fatal(err)
	}
	c = startCenter(t, db, acceptedChannel(channelID, "a"))
	next := subscription(channelID)
	next.Name = "new"
	next.Events = []string{"strategy.entry"}
	if err = c.Save("a", Settings{Version: 7, Rules: []Rule{next, r}}); err != nil {
		t.Fatal(err)
	}
	c.Close()
	c = startCenter(t, db, acceptedChannel(channelID, "a"))
	if !c.channels()[channelID].enabled(pending{account: "a", endpoint: "mock", kind: "order.submitting", rule: r.fingerprint()}) {
		t.Fatal("editing an unrelated rule invalidated a pending delivery from a previous database")
	}
	a := submitted("expected")
	a.RuleID = " buy, high "
	c.Publish("a", a)
	awaitView(t, c, "a", func(v View) bool { return len(v.Recent) == 1 && v.Recent[0].State == "sent" })
}

func TestDeactivationInvalidatesQueuedWorkAcrossRestart(t *testing.T) {
	db := notificationDB(t)
	ch := mockChannel(channelID, func(context.Context, string, string, string) result {
		return result{state: "retrying", code: "connection", retryAfter: time.Hour}
	}, "a")
	c := startCenter(t, db, ch)
	r := subscription(channelID)
	r.Cooldown = 300
	if err := c.Save("a", Settings{Rules: []Rule{r}}); err != nil {
		t.Fatal(err)
	}
	c.Publish("a", submitted("old"))
	awaitView(t, c, "a", func(v View) bool { return len(v.Recent) == 1 && v.Recent[0].State == "retrying" })
	for i, on := range []bool{false, true} {
		r.Enabled = on
		if err := c.Save("a", Settings{Version: int64(i + 1), Rules: []Rule{r}}); err != nil {
			t.Fatal(err)
		}
	}
	c.Close()
	if _, err := db.Exec("UPDATE notification_outbox SET due=1 WHERE due>0"); err != nil {
		t.Fatal(err)
	}
	c = startCenter(t, db, acceptedChannel(channelID, "a"))
	v := awaitView(t, c, "a", func(v View) bool { return v.Recent[0].State != "retrying" })
	if got := v.Recent[0]; got.State != "cancelled" || got.Attempts != 1 {
		t.Fatalf("an old message escaped after reactivation: %+v", got)
	}
	c.Publish("a", submitted("new"))
	awaitView(t, c, "a", func(v View) bool { return len(v.Recent) == 2 && v.Recent[0].State == "sent" })
}

func TestConcurrentAccountsShareChannelButNotBufferedFacts(t *testing.T) {
	db := notificationDB(t)
	ch := mockChannel(channelID, func(ctx context.Context, _, _, _ string) result {
		<-ctx.Done()
		return result{state: "retrying"}
	}, "a", "b")
	c := startCenter(t, db, ch)
	r := subscription(channelID)
	r.Template = "{account}/{clientId}"
	const orders = 8
	var wg sync.WaitGroup
	for _, account := range []string{"a", "b"} {
		if err := c.Save(account, Settings{Rules: []Rule{r}}); err != nil {
			t.Fatal(err)
		}
		for range 4 {
			wg.Go(func() {
				for i := 0; i < orders; i++ {
					c.Publish(account, submitted(fmt.Sprint(i)))
				}
			})
		}
	}
	wg.Wait()
	c.Close() // drain pending facts while the shared destination is offline
	for _, account := range []string{"a", "b"} {
		if got := len(centerView(t, c, account).Recent); got != orders {
			t.Fatalf("account %s got %d distinct messages", account, got)
		}
	}
	var sent []string // one worker, inspected after shutdown
	c = startCenter(t, db, mockChannel(channelID, func(_ context.Context, _, msg, _ string) result {
		sent = append(sent, msg)
		return result{state: "sent"}
	}, "a", "b"))
	for _, account := range []string{"a", "b"} {
		awaitView(t, c, account, func(v View) bool {
			for _, record := range v.Recent {
				if record.State != "sent" {
					return false
				}
			}
			return len(v.Recent) == orders
		})
	}
	c.Close()
	counts := map[string]int{}
	for _, msg := range sent {
		counts[msg]++
	}
	for i := 0; i < orders; i++ {
		for _, account := range []string{"a", "b"} {
			if counts[fmt.Sprintf("%s/%d", account, i)] != 1 {
				t.Fatal("missing or duplicated account message", sent)
			}
		}
	}
}

func TestDuplicateAndUnsubscribedEventsCannotCrowdOutAnOrder(t *testing.T) {
	db := notificationDB(t)
	c := startCenter(t, db, acceptedChannel(channelID, "a"))
	r := subscription(channelID)
	r.Symbols = []string{"BTCUSDT"}
	if err := c.Save("a", Settings{Rules: []Rule{r}}); err != nil {
		t.Fatal(err)
	}
	// Keep the database busy while simulating a burst of unrelated scan results.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Publish("a", submitted("first"))
		for i := 0; i < 3000; i++ {
			c.Publish("a", model.Activity{Key: "noise", Kind: "strategy.entry"})
			unrelated := submitted("wrong symbol")
			unrelated.Symbol = "XRPUSDT"
			c.Publish("a", unrelated)
			repeated := submitted("first")
			repeated.TS = time.Now()
			c.Publish("a", repeated)
		}
		c.Publish("a", submitted("expected"))
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("trade callback blocked behind SQLite")
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	v := awaitView(t, c, "a", func(v View) bool { return len(v.Recent) == 2 && v.Recent[0].State == "sent" })
	if v.Recent[0].Message != "expected" {
		t.Fatal(v.Recent)
	}
}
