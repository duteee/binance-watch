package notify

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/model"
	"binance-trader/internal/store"
)

type mockDelivery func(context.Context, string, string, string) result

func (f mockDelivery) deliver(ctx context.Context, key, text, receipt string) result {
	return f(ctx, key, text, receipt)
}

func mockChannel(id string, adapter mockDelivery, accounts ...string) destination {
	return destination{Channel: Channel{ID: id, Name: id}, accounts: accounts, adapter: adapter, endpoint: "mock"}
}

func notificationDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db.SQL()
}

func startCenter(t *testing.T, db *sql.DB, channels ...destination) *Center {
	t.Helper()
	c, err := newCenter(db, channels)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func centerView(t *testing.T, c *Center, account string) View {
	t.Helper()
	v, err := c.View(account)
	if err != nil || v.Dropped != 0 {
		t.Fatalf("unexpected notification error %v, dropped %d", err, v.Dropped)
	}
	return v
}

// Wait for durable progress, not just a callback that has yet to return.
func awaitView(t *testing.T, c *Center, account string, ready func(View) bool) View {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		v := centerView(t, c, account)
		if ready(v) {
			return v
		}
		if time.Now().After(deadline) {
			t.Fatalf("no progress for %s: suppressed=%d recent=%+v", account, v.Suppressed, v.Recent)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func submitted(key string) model.Activity {
	return model.Activity{
		Kind: "order.submitting", Key: key, ClientID: key, Status: "SUBMITTING",
		Universe: "spot", Mode: "paper", Symbol: "BTCUSDT", Side: "SELL", Action: "CLOSE",
		StrategyID: "trend", StrategyName: "趋势", RuleID: "breakout", Price: 99.5,
	}
}

func subscription(ids ...string) Rule {
	return Rule{Name: "exits", Enabled: true, Events: []string{"order.submitting"}, Channels: ids, Template: "{clientId}"}
}

func TestCenterAccountIsolationFiltersAndOverlappingSubscriptions(t *testing.T) {
	var private, shared atomic.Int32
	count := func(n *atomic.Int32) mockDelivery {
		return func(context.Context, string, string, string) result {
			n.Add(1)
			return result{state: "sent"}
		}
	}
	c := startCenter(t, notificationDB(t),
		mockChannel(channelID, count(&private), "alpha"),
		mockChannel(otherID, count(&shared), "alpha", "beta"))
	r := subscription(channelID, otherID)
	r.Symbols, r.Markets, r.Modes = []string{"btcusdt"}, []string{"spot"}, []string{"paper"}
	r.Strategies, r.RuleIDs, r.Sides, r.Actions = []string{"trend"}, []string{"breakout"}, []string{"SELL"}, []string{"CLOSE"}
	r.Template = "{account} {strategyId} {rule} {symbol} {price}"
	overlap := r
	overlap.Name, overlap.Template, overlap.Channels = "also matches", "duplicate", []string{otherID}
	if err := c.Save("alpha", Settings{Rules: []Rule{r, overlap}}); err != nil {
		t.Fatal(err)
	}
	if c.Save("beta", Settings{Rules: []Rule{r}}) == nil || c.Test("beta", "paper", channelID) == nil {
		t.Fatal("private destination was available to a different account")
	}
	if err := c.Save("beta", Settings{Rules: []Rule{subscription(otherID)}}); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*model.Activity){
		func(a *model.Activity) { a.StrategyID = "other" },
		func(a *model.Activity) { a.RuleID = "other" },
		func(a *model.Activity) { a.Symbol = "ETHUSDT" },
		func(a *model.Activity) { a.Mode = "live" },
		func(a *model.Activity) { a.Universe = "futures" },
		func(a *model.Activity) { a.Side = "BUY" },
		func(a *model.Activity) { a.Action = "OPEN" },
		func(a *model.Activity) { a.Kind = "order.filled" },
	} {
		a := submitted("ignored")
		mutate(&a)
		c.Publish("alpha", a)
	}
	c.Publish("alpha", submitted("same-id"))
	c.Publish("alpha", submitted("same-id"))
	c.Publish("beta", submitted("same-id"))
	b := awaitView(t, c, "beta", func(v View) bool { return len(v.Recent) == 1 && v.Recent[0].State == "sent" })
	a := awaitView(t, c, "alpha", func(v View) bool {
		return len(v.Recent) == 2 && v.Recent[0].State == "sent" && v.Recent[1].State == "sent"
	})
	if len(b.Channels) != 1 || b.Channels[0].ID != otherID || b.Recent[0].Message != "same-id" || private.Load() != 1 || shared.Load() != 2 {
		t.Fatal("incorrect account scope or duplicate delivery", b, private.Load(), shared.Load())
	}
	for _, record := range a.Recent {
		if record.Message != "alpha trend breakout BTCUSDT 99.5" || record.Attempts != 1 {
			t.Fatal("first matching template did not win", record)
		}
	}
}

func TestCenterValidationSnapshotAndConcurrentEdits(t *testing.T) {
	db := notificationDB(t)
	ch := mockChannel(channelID, func(context.Context, string, string, string) result { return result{state: "sent"} }, "*")
	c := startCenter(t, db, ch)
	r := subscription(channelID)
	for _, invalid := range []string{"{unknown}", "{account", "{{symbol}}", "{side.unknown}"} {
		r.Template = invalid
		if c.Save("a", Settings{Rules: []Rule{r}}) == nil {
			t.Fatal("invalid template persisted", invalid)
		}
	}
	r.Template, r.Symbols = "{account}", []string{"BTCUSDT", "btcusdt"}
	if c.Save("a", Settings{Rules: []Rule{r}}) == nil {
		t.Fatal("duplicate normalized symbols were accepted")
	}
	r.Symbols = []string{"btcusdt"}
	if err := c.Save("a", Settings{Rules: []Rule{r}}); err != nil {
		t.Fatal(err)
	}
	r.Channels[0] = otherID
	edit := centerView(t, c, "a")
	edit.Rules[0].Enabled = false
	edit.Rules[0].Symbols[0] = "ETHUSDT"
	if v := centerView(t, c, "a"); !v.Rules[0].Enabled || v.Rules[0].Symbols[0] != "BTCUSDT" || v.Rules[0].Channels[0] != channelID {
		t.Fatal("a caller mutated live settings without saving", v.Settings)
	}
	type outcome struct {
		name string
		err  error
	}
	begin, done := make(chan struct{}), make(chan outcome, 2)
	for _, name := range []string{"edit one", "edit two"} {
		go func() {
			rule := subscription(channelID)
			rule.Name = name
			<-begin
			done <- outcome{name, c.Save("a", Settings{Version: 1, Rules: []Rule{rule}})}
		}()
	}
	close(begin)
	winner, loser := <-done, <-done
	if winner.err != nil {
		winner, loser = loser, winner
	}
	if winner.err != nil || !errors.Is(loser.err, ErrConflict) {
		t.Fatal("optimistic update did not reject exactly one editor", winner, loser)
	}
	c.Close()
	restored := centerView(t, startCenter(t, db, ch), "a")
	if restored.Version != 2 || len(restored.Rules) != 1 || restored.Rules[0].Name != winner.name {
		t.Fatal("winning edit was not durable", restored.Settings)
	}
}

func TestCenterCooldownDoesNotFallThroughOrHideOppositeSide(t *testing.T) {
	db := notificationDB(t)
	var calls atomic.Int32
	ch := mockChannel(channelID, func(context.Context, string, string, string) result {
		calls.Add(1)
		return result{state: "sent"}
	}, "*")
	c := startCenter(t, db, ch)
	first, fallback := subscription(channelID), subscription(channelID)
	first.Cooldown, fallback.Name = 60, "lower priority"
	if err := c.Save("a", Settings{Rules: []Rule{first, fallback}}); err != nil {
		t.Fatal(err)
	}
	c.Publish("a", submitted("sell"))
	awaitView(t, c, "a", func(v View) bool { return len(v.Recent) == 1 && v.Recent[0].State == "sent" })
	c.Close()
	c = startCenter(t, db, ch)
	c.Publish("a", submitted("still cooling down"))
	buy := submitted("buy")
	buy.Side = "BUY"
	c.Publish("a", buy)
	v := awaitView(t, c, "a", func(v View) bool {
		return v.Suppressed == 1 && len(v.Recent) == 2 && v.Recent[0].State == "sent"
	})
	if calls.Load() != 2 || v.Recent[0].Message != "buy" {
		t.Fatal("cooldown affected another direction or fell through", v.Recent)
	}
}

func TestCenterSlowChannelAndDisabledSubscription(t *testing.T) {
	release, started := make(chan struct{}), make(chan struct{}, 2)
	var fast atomic.Int32
	c := startCenter(t, notificationDB(t),
		mockChannel(channelID, func(ctx context.Context, _, _, _ string) result {
			started <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
			return result{state: "sent"}
		}, "*"),
		mockChannel(otherID, func(context.Context, string, string, string) result {
			fast.Add(1)
			return result{state: "sent"}
		}, "*"))
	r := subscription(channelID, otherID)
	if err := c.Save("a", Settings{Rules: []Rule{r}}); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		c.Publish("a", submitted("first"))
		c.Publish("a", submitted("second"))
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("slow channel never started")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the trading caller waited for delivery")
	}
	awaitView(t, c, "a", func(v View) bool { return len(v.Recent) == 4 && fast.Load() == 2 })
	r.Enabled = false
	if err := c.Save("a", Settings{Version: 1, Rules: []Rule{r}}); err != nil {
		t.Fatal(err)
	}
	c.Publish("a", submitted("disabled"))
	close(release)
	awaitView(t, c, "a", func(v View) bool {
		for _, rec := range v.Recent {
			if rec.Channel == channelID && rec.Message == "second" {
				return rec.State == "cancelled" && rec.Code == "subscription_changed" && rec.Attempts == 0
			}
		}
		return false
	})
	c.Close()
	if len(started) != 0 || fast.Load() != 2 || len(centerView(t, c, "a").Recent) != 4 {
		t.Fatal("queued or new events escaped the disabled rule")
	}
}

func TestFailedLookupIsNotADeliveryFailure(t *testing.T) {
	ch := mockChannel(channelID, func(_ context.Context, key, text, id string) result {
		if id == "" {
			return result{state: "accepted", receipt: receiptID, expires: time.Now().Add(time.Hour)}
		}
		return result{state: "failed", code: "http_401"}
	}, "a")
	c := startCenter(t, notificationDB(t), ch)
	if err := c.Test("a", "paper", channelID); err != nil {
		t.Fatal(err)
	}
	v := awaitView(t, c, "a", func(v View) bool { return len(v.Recent) == 1 && v.Recent[0].State == "unconfirmed" })
	if r := v.Recent[0]; r.Receipt != receiptID || r.Code != "http_401" || r.Attempts != 2 {
		t.Fatal(r)
	}
}

func TestCenterRetryKeepsKeyAndRestartsWithReceipt(t *testing.T) {
	db := notificationDB(t)
	type request struct{ key, text, receipt string }
	var attempts []request // One worker for this channel. Inspect after Close.
	ch := mockChannel(channelID, func(_ context.Context, key, text, id string) result {
		attempts = append(attempts, request{key, text, id})
		switch len(attempts) {
		case 1:
			return result{state: "retrying", code: "http_503"}
		case 2:
			return result{state: "accepted", receipt: receiptID, expires: time.Now().Add(2 * time.Hour), retryAfter: time.Hour}
		default:
			return result{state: "sent"}
		}
	}, "a")
	c := startCenter(t, db, ch)
	if err := c.Save("a", Settings{Rules: []Rule{subscription(channelID)}}); err != nil {
		t.Fatal(err)
	}
	c.Publish("a", submitted("original"))
	awaitView(t, c, "a", func(v View) bool {
		return len(v.Recent) == 1 && v.Recent[0].State == "accepted" && v.Recent[0].Receipt == receiptID
	})
	c.Close()
	// Simulate the receipt check becoming due while the process is down.
	if _, err := db.Exec("UPDATE notification_outbox SET due=1 WHERE receipt=?", receiptID); err != nil {
		t.Fatal(err)
	}
	c = startCenter(t, db, ch)
	c.Publish("a", submitted("original"))
	v := awaitView(t, c, "a", func(v View) bool { return len(v.Recent) == 1 && v.Recent[0].State == "sent" })
	c.Close()
	if len(attempts) != 3 || attempts[0].key == "" || attempts[0].text != "original" || attempts[0].receipt != "" ||
		attempts[0] != attempts[1] || attempts[2].key != attempts[0].key || attempts[2].receipt != receiptID || v.Recent[0].Attempts != 3 {
		t.Fatal("retry changed the submission or lost the accepted receipt", attempts, v.Recent)
	}
}
