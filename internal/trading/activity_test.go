package trading

import (
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"binance-trader/internal/model"
	"binance-trader/internal/store"
)

func recordDeskJournal(t *testing.T, db *store.Database, d *Desk, saved, live *[]model.Activity) {
	t.Helper()
	db.SetJournalAnnotator(func(account string, record any) []byte {
		var facts *[]model.Activity
		switch v := record.(type) {
		case model.Order:
			facts = v.JournalActivities
		case model.TradeRecord:
			if v.Publication == nil || !v.Publication.CaptureFirst {
				t.Error("missing trade publication")
			} else {
				v.Publication.Snapshot.Store(v.ID)
			}
		case model.AuditEvent:
			if v.JournalMode != d.Mode() {
				t.Error("missing audit mode", v.Kind)
			}
			if v.Publication == nil || !v.Publication.CaptureFirst {
				t.Error("missing audit publication")
			} else {
				v.Publication.Snapshot.Store(v.ID)
			}
			facts = v.JournalActivities
		case model.Signal:
			if v.JournalMode != d.Mode() {
				t.Error("missing signal mode")
			}
		}
		if facts != nil {
			for _, a := range *facts {
				if a.Original == nil {
					t.Error("missing publication binding", a.Key)
					continue
				}
				if a.Original.CaptureFirst && a.Original.Snapshot.Load() == nil {
					a.Original.Snapshot.Store(a.Key)
				}
				if a.Original.Snapshot.Load() != a.Key {
					t.Error("journal lost original publication", a.Key)
				}
			}
			*saved = append(*saved, (*facts)...)
			raw, err := json.Marshal(facts)
			if err != nil {
				t.Error(err)
			}
			return raw
		}
		return nil
	})
	recordDeskActivity(t, d, live)
	emit := d.emit
	d.emit = func(kind string, value any) {
		if a, ok := value.(model.Activity); ok {
			if a.Original != nil && !a.Original.CaptureFirst {
				a.Original.Snapshot.Store(a.Key)
			} else if a.Original == nil || a.Original.Snapshot.Load() != a.Key {
				t.Error("publication lost journal binding", a.Key)
			}
		}
		if kind == "order" && value.(model.Order).JournalActivities != nil ||
			kind == "audit" && value.(model.AuditEvent).JournalActivities != nil {
			t.Fatal("journal metadata exposed on public callback", kind)
		}
		switch v := value.(type) {
		case model.TradeRecord:
			if v.Publication == nil || v.Publication.Snapshot.Load() != v.ID {
				t.Fatal("trade lost journal binding")
			}
		case model.AuditEvent:
			if v.Publication == nil || v.Publication.Snapshot.Load() != v.ID {
				t.Fatal("audit lost journal binding")
			}
		}
		emit(kind, value)
	}
}

func TestDeskJournalPreservesWaitingTriggerAndSplitFills(t *testing.T) {
	d, _, _, sig, db := strategyOrderFixture(t, Paper)
	var saved, live []model.Activity
	recordDeskJournal(t, db, d, &saved, &live)
	sig.StrategyName, sig.RuleID, sig.Reason = "test", "entry", "private"
	if err := d.RecordSignal(sig); err != nil {
		t.Fatal(err)
	}
	entry, err := d.OpenFromSignalWithSize(t.Context(), sig, 100)
	if err != nil || entry.JournalActivities != nil {
		t.Fatal(entry, err)
	}
	exit := ticket(Paper, "spot")
	exit.Action, exit.Type, exit.Trigger = "CLOSE", "STOP", 105
	exit.EntryID, exit.ExpectedQty = entry.ClientID, entry.FilledQty
	stop := mustPlace(t, d, exit)
	if stop.Status != "WAITING" || stop.JournalActivities != nil || len(saved) != 2 {
		t.Fatal("unexpected waiting order report", stop, saved)
	}
	d.pollOrder(t.Context(), stop.ClientID)
	in := ticket(Paper, "spot")
	in.Type, in.TIF, in.Price, in.Qty = "LIMIT", "IOC", 100, 3
	ioc := mustPlace(t, d, in)
	if ioc.Status != "EXPIRED" || ioc.FilledQty != 2 || len(saved) != 8 ||
		saved[2].Original.CaptureFirst || saved[3].Original.CaptureFirst || !saved[4].Original.CaptureFirst ||
		saved[2].Price != exit.Trigger || saved[2].Status != "WAITING" ||
		saved[3].Price != 99 || saved[4].StrategyID != sig.StrategyID ||
		saved[6].Key != ioc.ClientID+"/PARTIALLY_FILLED/2" || saved[7].Key != ioc.ClientID+"/EXPIRED/2" ||
		!slices.Equal(saved, live) {
		t.Fatal("replay mismatch", saved, live)
	}
	for _, o := range d.s.Recent {
		if o.JournalActivities != nil {
			t.Fatal("metadata entered the trading snapshot")
		}
	}
}

func TestDeskJournalDoesNotRebindRestoredWaitingOrder(t *testing.T) {
	d, _, _, _, db := strategyOrderFixture(t, Paper)
	var saved, live []model.Activity
	recordDeskJournal(t, db, d, &saved, &live)
	in := ticket(Paper, "spot")
	in.Type, in.Trigger = "STOP", 120
	stop := mustPlace(t, d, in)
	if len(live) != 1 || live[0].Original == nil || live[0].Status != "WAITING" {
		t.Fatal("missing original waiting publication", live)
	}
	restarted, err := New(d.cfg, "", d.st, nil)
	if err != nil {
		t.Fatal(err)
	}
	restarted.x = d.x
	live = nil
	recordDeskJournal(t, db, restarted, &saved, &live)
	if _, err := restarted.Cancel(t.Context(), Paper, stop.ClientID); err != nil {
		t.Fatal(err)
	}
	if len(saved) != 1 || saved[0].Kind != "order.cancelled" || !slices.Equal(saved, live) {
		t.Fatal("restored waiting order rebound to a new subscription", saved, live)
	}
}

func TestDeskJournalSkipsDuplicateFillsAndKeepsTradeAuditPrivate(t *testing.T) {
	d, _, _, _, db := strategyOrderFixture(t, Paper)
	var saved, live []model.Activity
	recordDeskJournal(t, db, d, &saved, &live)
	in := ticket(Paper, "spot")
	in.Type, in.TIF, in.Price = "LIMIT", "GTC", 80
	id := mustPlace(t, d, in).ClientID
	for _, status := range []string{"PARTIALLY_FILLED", "PARTIALLY_FILLED", "EXPIRED"} {
		if _, err := d.apply(d.s.Pending[id], status, .3, 80, ""); err != nil {
			t.Fatal(err)
		}
	}
	q, err := d.Quote(t.Context(), Paper, "USDT", "ETH", 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Accept(t.Context(), Paper, q.ID); err != nil {
		t.Fatal(err)
	}
	p := P2PRequest{Mode: Paper, Action: "PLACE", RequestID: requestID(), Asset: "USDT", Fiat: "CNY", Side: "BUY", Amount: 10, Price: 7.02, ID: "sim-buy"}
	if _, err := d.P2P(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	originalID := p.RequestID
	d.s.P2P.active().Deadline = 1
	p.RequestID = requestID()
	if _, err := d.P2P(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if len(saved) != 8 || saved[2].Kind != "order.partial" || saved[3].Kind != "order.cancelled" ||
		saved[4].Kind != "trade.convert" || strings.Contains(saved[4].Key, q.ID) ||
		saved[5].Kind != "trade.p2p" || strings.Contains(saved[5].Key, originalID) ||
		saved[6].Status != "EXPIRED" || saved[6].Original.CaptureFirst || !saved[7].Original.CaptureFirst ||
		!slices.Equal(saved, live) {
		t.Fatal("replay mismatch", saved, live)
	}
}

func recordDeskActivity(t *testing.T, d *Desk, out *[]model.Activity) {
	t.Helper()
	d.emit = func(kind string, data any) {
		if kind != "activity" {
			return
		}
		if !d.mu.TryLock() {
			t.Fatal("activity callback ran under the ledger lock")
		}
		d.mu.Unlock()
		*out = append(*out, data.(model.Activity))
	}
}

func TestOrderActivityWaitsForTriggerAndKeepsPositionStrategy(t *testing.T) {
	c := tradingConfig(t, Paper)
	c.Market.Universe, c.Execution.OrderType = "spot", "MARKET"
	var q atomic.Int64
	q.Store(100)
	d := fakeDesk(t, &c, t.TempDir(), &q)
	var got []model.Activity
	recordDeskActivity(t, d, &got)
	s := model.Signal{Universe: "spot", Symbol: "BTCUSDT", Side: "LONG", StrategyID: "s", StrategyName: "test", RuleID: "breakout", Reason: "private"}
	entry, err := d.OpenFromSignalWithSize(t.Context(), s, 100)
	if err != nil {
		t.Fatal(err)
	}
	// A manual stop belongs to the original holding even after a feed switch.
	exit := ticket(Paper, "spot")
	exit.Type, exit.Trigger, exit.Action = "STOP", 95, "CLOSE"
	exit.EntryID, exit.ExpectedQty = entry.ClientID, entry.FilledQty
	stop := mustPlace(t, d, exit)
	d.pollOrder(t.Context(), stop.ClientID)
	if len(got) != 3 || got[2].Kind != "order.accepted" || got[2].Status != "WAITING" || got[2].Price != exit.Trigger {
		t.Fatal("waiting condition was reported as a sale", got)
	}
	c.Market.Universe = "futures"
	q.Store(93)
	d.pollOrder(t.Context(), stop.ClientID)
	d.pollOrder(t.Context(), stop.ClientID)
	if len(got) != 5 || got[4].Price != 92 || got[4].FilledQty != entry.FilledQty {
		t.Fatal("wrong execution", got)
	}
	for i, kind := range []string{"order.submitting", "order.filled", "order.accepted", "order.submitting", "order.filled"} {
		a := got[i]
		side, action, id := "BUY", "OPEN", entry.ClientID
		if i >= 2 {
			side, action, id = "SELL", "CLOSE", stop.ClientID
		}
		if a.Kind != kind || a.Side != side || a.Action != action || a.ClientID != id || a.Universe != "spot" || a.Mode != Paper ||
			a.StrategyID != s.StrategyID || a.StrategyName != s.StrategyName || a.RuleID != s.RuleID || a.TS.IsZero() || strings.Contains(a.Reason, "private") {
			t.Fatalf("wrong attribution at %d: %+v", i, a)
		}
	}
}

func TestOrderActivityOnlyPublishesCumulativeChanges(t *testing.T) {
	c := tradingConfig(t, Paper)
	var q atomic.Int64
	q.Store(100)
	d := fakeDesk(t, &c, t.TempDir(), &q)
	var got []model.Activity
	recordDeskActivity(t, d, &got)
	in := ticket(Paper, "futures")
	in.Type, in.TIF, in.Price = "LIMIT", "GTC", 80
	id := mustPlace(t, d, in).ClientID
	d.pollOrder(t.Context(), id)
	for _, qty := range []float64{.3, .3, .6} {
		if _, err := d.apply(d.s.Pending[id], "PARTIALLY_FILLED", qty, 80, ""); err != nil {
			t.Fatal(err)
		}
	}
	// A contradictory cancellation is ambiguous. Subsequent inconclusive
	// lookups may change the error, but they never change the booked amount.
	if _, err := d.apply(d.s.Pending[id], "CANCELED", .6, 90, ""); err == nil {
		t.Fatal("contradictory report accepted")
	}
	if _, err := d.apply(d.s.Pending[id], "UNKNOWN", .6, 80, "private"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.apply(d.s.Pending[id], "PARTIALLY_FILLED", .6, 80, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := d.apply(d.s.Pending[id], "EXPIRED", .6, 80, ""); err != nil {
		t.Fatal(err)
	}
	if len(got) != 6 || got[2].FilledQty != .3 || got[3].FilledQty != .6 || got[5].Status != "EXPIRED" {
		t.Fatal("duplicate or missing order transition", got)
	}
	keys := map[string]bool{}
	for i, kind := range []string{"order.submitting", "order.accepted", "order.partial", "order.partial", "order.unknown", "order.cancelled"} {
		a := got[i]
		if a.Kind != kind || keys[a.Key] || !strings.HasPrefix(a.Key, id+"/") || strings.Contains(a.Reason, "private") ||
			i >= 3 && (a.FilledQty != .6 || a.Price != 80) {
			t.Fatalf("unexpected transition %d: %+v", i, a)
		}
		keys[a.Key] = true
	}
}

func TestExpiredOrderCompletesFill(t *testing.T) {
	c := tradingConfig(t, Paper)
	var q atomic.Int64
	q.Store(100)
	d := fakeDesk(t, &c, t.TempDir(), &q)
	in := ticket(Paper, "futures")
	in.Type, in.TIF, in.Price = "LIMIT", "GTC", 80
	id := mustPlace(t, d, in).ClientID
	var got []model.Activity
	recordDeskActivity(t, d, &got)
	if _, err := d.apply(d.s.Pending[id], "PARTIALLY_FILLED", .3, 80, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := d.apply(d.s.Pending[id], "EXPIRED_IN_MATCH", in.Qty, 80, ""); err != nil {
		t.Fatal(err)
	}
	d.pollOrder(t.Context(), id)
	if len(got) != 3 || got[0].Kind != "order.partial" || got[1].Kind != "order.filled" || got[2].Kind != "order.cancelled" ||
		got[1].Status != "EXPIRED_IN_MATCH" || got[1].FilledQty != in.Qty || got[1].Key == got[2].Key || d.Positions()[0].Qty != in.Qty {
		t.Fatal(got)
	}
}
