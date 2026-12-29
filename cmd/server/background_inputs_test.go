package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

type protectionDesk struct {
	strategyManager
	entry                    backgroundEntry
	kept                     []float64
	resets, audits, ordinary int
	received                 chan struct{}
}

func (d *protectionDesk) RecordAudit(model.AuditEvent) { d.audits++ }
func (d *protectionDesk) StrategyEvent(_ context.Context, _ string, e strategyx.MarketEvent) error {
	if e.TimeMS == 0 {
		d.resets++
	} else {
		d.ordinary++
	}
	return nil
}

func (d *protectionDesk) ModelExitEvent(context.Context, string, string, strategyx.MarketEvent) error {
	d.ordinary++
	return nil
}

func (d *protectionDesk) ProtectBackgroundTrade(_ context.Context, market, id string, at time.Time, e strategyx.MarketEvent) error {
	if market != "spot" || e.Symbol != "BTCUSDT" || id != d.entry.id || !d.entry.ts.Equal(at) {
		return errors.New("wrong protection identity")
	}
	d.kept = append(d.kept, e.Price)
	if d.received != nil {
		select {
		case d.received <- struct{}{}:
		default:
		}
	}
	return nil
}

func overflowRunner(t *testing.T, cap int) (*liveRunner, *protectionDesk, *eventPlan) {
	t.Helper()
	p := model.Position{Universe: "spot", Symbol: "BTCUSDT", StrategyID: "original", EntryClientID: "original-entry",
		EntryTS: time.Now().Add(-time.Minute), ExitPolicy: []byte(`{"id":"original","exits":{"intrabar":true,"stopLoss":{"mode":"percent","value":2},"trigger":{"type":"external","model":"score"}}}`)}
	d := &protectionDesk{entry: backgroundEntry{p.EntryClientID, p.EntryTS.UTC()}}
	r := &liveRunner{mgr: d, accountID: t.Name(), clocks: newEventInbox()}
	r.clocks.background = make(chan backgroundInput, cap)
	plan := &eventPlan{route: strategyRoute{universe: "futures", epoch: 3}}
	plan.background, plan.backgroundProtect = exitSubscriptions("futures", []model.Position{p})
	r.clocks.plan.Store(plan)
	return r, d, plan
}

func TestBackgroundOverflowCombinesQueuedAndDroppedBeforeNewEpoch(t *testing.T) {
	r, d, p := overflowRunner(t, 2)
	ms := time.Now().UnixMilli() - 100
	quote := func(seq int64, px float64) bool {
		return r.sendBackground(p, "spot", strategyx.MarketEvent{Type: "trade", Symbol: "BTCUSDT", Price: px, TimeMS: ms, Sequence: seq}, "", nil)
	}
	ack := make(chan error, 1)
	modelEvent := strategyx.MarketEvent{Type: "external", Symbol: "BTCUSDT", TimeMS: ms, Model: "score"}
	if !quote(1, 110) || !r.sendBackground(p, "spot", modelEvent, "original-entry", ack) || quote(2, 80) || quote(3, 100) {
		t.Fatal("expected two queued observations and two retained prices")
	}
	item := <-r.clocks.background
	if !quote(4, 101) {
		t.Fatal("fresh observation should fit")
	}
	var epoch uint64
	r.recoverBackground(t.Context(), d, &item, &epoch)
	if !slices.Equal(d.kept, []float64{110, 80, 100}) || d.resets != 2 || d.audits != 1 || d.ordinary != 0 {
		t.Fatalf("wrong retained price order or stale observation: %+v", d)
	}
	if len(ack) != 1 || <-ack == nil || item.event.Sequence != 4 || item.epoch != epoch {
		t.Fatal("stale model was not rejected or a new input was discarded")
	}
}

func TestBackgroundOverflowDoesNotFollowReplacementOrMarketSwitch(t *testing.T) {
	for _, change := range []string{"entry", "timestamp", "route", "disabled"} {
		t.Run(change, func(t *testing.T) {
			r, d, p := overflowRunner(t, 0)
			e := strategyx.MarketEvent{Type: "trade", Symbol: "BTCUSDT", Price: 80, TimeMS: time.Now().UnixMilli()}
			if r.sendBackground(p, "spot", e, "", nil) || len(r.clocks.backgroundReady) != 1 {
				t.Fatal("the last protective quote did not wake the consumer")
			}
			newPlan := *p
			entry := d.entry
			switch change {
			case "entry":
				entry.id = "replacement"
			case "timestamp":
				entry.ts = entry.ts.Add(time.Nanosecond)
			case "route":
				newPlan.route.epoch++
			}
			newPlan.backgroundProtect = map[backgroundKey][]backgroundEntry{{"spot", "BTCUSDT", "trade"}: {entry}}
			if change == "disabled" {
				newPlan.backgroundProtect = nil
			}
			r.clocks.plan.Store(&newPlan)
			var epoch uint64
			r.recoverBackground(t.Context(), d, &backgroundInput{}, &epoch)
			if len(d.kept) > 0 || d.ordinary > 0 || len(r.clocks.backgroundOverflow.prices) > 0 {
				t.Fatalf("price crossed a protection boundary: %+v", d)
			}
		})
	}
}

func TestBackgroundOverflowWakesOnlyOwningAccount(t *testing.T) {
	r, desk, plan := overflowRunner(t, 0)
	other, otherDesk, _ := overflowRunner(t, 0)
	other.accountID = "another-account"
	other.clocks.plan.Store(plan)
	desk.received = make(chan struct{}, 1)
	e := strategyx.MarketEvent{Type: "trade", Symbol: "BTCUSDT", Price: 80, TimeMS: time.Now().UnixMilli()}
	if r.sendBackground(plan, "spot", e, "", nil) {
		t.Fatal("a queue without capacity should retain the price")
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.backgroundLoop(ctx, desk)
	}()
	select {
	case <-desk.received:
	case <-time.After(5 * time.Second):
		t.Error("no later quote arrived to wake the consumer")
	}
	cancel()
	<-done
	if !slices.Equal(desk.kept, []float64{80}) || desk.ordinary != 0 || other.clocks.backgroundLoss.Load() != 0 ||
		len(other.clocks.backgroundReady) != 0 || len(other.clocks.backgroundOverflow.prices) != 0 || len(otherDesk.kept) != 0 {
		t.Fatalf("wrong account handling: owner=%+v other=%+v", desk, otherDesk)
	}
}
