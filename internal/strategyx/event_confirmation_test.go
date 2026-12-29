package strategyx

import (
	"strings"
	"testing"

	"binance-trader/internal/model"
)

func TestConfirmClockValidation(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerTrade}, "price > 0")
	r := &d.EntryRules[0]
	r.ConfirmExpr, r.ConfirmWithinBars = "price > 1", 1
	for _, clock := range []string{"", "bar", "event", "tick", "Event"} {
		r.ConfirmClock = clock
		_, err := Compile(d)
		if valid := clock == "" || clock == "bar" || clock == "event"; (err == nil) != valid {
			t.Fatalf("confirmClock=%q: %v", clock, err)
		}
	}
	r.ConfirmClock, r.Trigger, r.WhenExpr, r.ConfirmExpr = "event", nil, "close > 0", "close > 1"
	if _, err := Compile(d); err == nil || !strings.Contains(err.Error(), "confirmClock") {
		t.Fatalf("event mode without an explicit trigger: %v", err)
	}
}

func TestEventConfirmationUsesOneAcceptedObservationPerStep(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerTrade, Edge: "level"}, "price >= 100")
	r := &d.EntryRules[0]
	r.ConfirmClock, r.ConfirmExpr, r.ConfirmWithinBars = "event", "price >= 100", 1
	r.Stages = []EntryStage{{WithinBars: 1, WhenExpr: "price >= 100"}}
	r.CooldownMin = 1
	e, st, ev := eventEngine(t, d), NewState("A"), NewEvaluator(nil, nil)
	tick := func(ms, sequence int64) []Event {
		return e.StepEvent(st, ev, -1, true, MarketEvent{Type: TriggerTrade, TimeMS: ms, Sequence: sequence, Price: 100})
	}
	for _, seq := range []int64{1, 1, 2, 2} {
		if got := tick(5000, seq); len(got) != 0 || st.Armed == nil || st.Armed.StageIdx != int(seq)-1 {
			t.Fatalf("sequence %d: %+v %+v", seq, got, st.Armed)
		}
	}
	if got := tick(5000, 3); len(got) != 1 || got[0].Kind != "entry" || st.Armed != nil {
		t.Fatalf("third distinct observation: %+v %+v", got, st.Armed)
	}
	if got := tick(64999, 4); len(got) != 0 || st.Armed != nil {
		t.Fatal("premature rearm in cooldown")
	}
	tick(65000, 5)
	if st.Armed == nil {
		t.Fatal("did not rearm at cooldown boundary")
	}
	st.ResetEventStream(TriggerTrade)
	if got := tick(65001, 6); len(got) != 0 || st.Armed == nil || st.Armed.StageIdx != 0 {
		t.Fatal("confirmation survived a stream break")
	}
}

func TestEventConfirmationRespectsTriggerIntervalAndExpiry(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerTimer, EverySec: 10}, "price == 100")
	d.EntryRules[0].ConfirmClock = "event"
	d.EntryRules[0].Stages = []EntryStage{{WithinBars: 1, WhenExpr: "price >= 101"}}
	e, ev := eventEngine(t, d), NewEvaluator(nil, nil)
	for _, end := range []int64{119999, 120000} {
		st := NewState("A")
		tick := func(ms int64, price float64) []Event {
			return e.StepEvent(st, ev, -1, true, MarketEvent{Type: TriggerTimer, TimeMS: ms, Price: price})
		}
		tick(51000, 100)
		if got := tick(52000, 101); len(got) != 0 || st.Armed == nil {
			t.Fatalf("timer not due: %+v", got)
		}
		if got := tick(end, 101); (len(got) == 1) != (end < 120000) || st.Armed != nil {
			t.Fatalf("expiry at %d with no fresh primary bars: %+v %+v", end, got, st.Armed)
		}
	}
}

func TestEventConfirmationSameBarReplayAndReverseExit(t *testing.T) {
	d := eventDefinition(Trigger{Type: TriggerTrade, Edge: "level"}, "price == 100")
	d.EntryRules[0].Stages = []EntryStage{{WithinBars: 1, WhenExpr: "price == 101"}}
	_, bars, _ := eventFixture(t)
	p := &EventReplay{Mode: "events"}
	for i, price := range []float64{100, 101, 102} {
		p.Events = append(p.Events, MarketEvent{Type: TriggerTrade, Symbol: "A", Price: price, TimeMS: startEpoch*1000 + 100 + int64(i)})
	}
	for _, clock := range []string{"", "bar", "event"} {
		d.EntryRules[0].ConfirmClock = clock
		cs := compileSemantics(t, d)
		result, err := RunBacktestContext(t.Context(), cs, "A", bars[:5], BacktestOptions{Capital: 1000, EventReplay: p})
		if err != nil {
			t.Fatal(err)
		}
		if clock != "event" {
			if len(result.Trades) != 0 {
				t.Fatalf("%q advanced in the same bar: %+v", clock, result.Trades)
			}
		} else if len(result.Trades) != 1 || result.Trades[0].EntrySignalTimeMS != p.Events[1].TimeMS || result.Trades[0].EntryTimeMS != p.Events[2].TimeMS {
			t.Fatalf("wrong confirmation or fill: %+v", result.Trades)
		}
	}
	d.Position.ReverseOnOpposite = true
	e, st := eventEngine(t, d), NewState("A")
	st.ConfirmEntry(SideShort, "old", -1, startEpoch, 100)
	ev := NewEvaluator([]model.Candle{}, nil)
	if got := e.StepEvent(st, ev, -1, false, p.Events[0]); len(got) != 0 {
		t.Fatal(got)
	}
	if got := e.StepEvent(st, ev, -1, false, p.Events[1]); len(got) != 1 || got[0].Kind != "exit" || got[0].Reason != ReasonSignalExit {
		t.Fatalf("exit-only reverse: %+v", got)
	}
}
