package strategyx

import (
	"strings"
	"testing"
)

func stageFixture(t *testing.T, def *Strategy, closes ...float64) (*Engine, *State, *Evaluator) {
	t.Helper()
	cs, err := Compile(def)
	if err != nil {
		t.Fatal(err)
	}
	candles := flatCandles(len(closes), 100)
	for i, p := range closes {
		c := &candles[i]
		c.Open, c.High, c.Low, c.Close = p, p, p, p
	}
	return NewEngine(cs), NewState("TESTUSDT"), NewEvaluator(candles, nil)
}

func TestStagesConfirmThenOrderedWindows(t *testing.T) {
	def := surgeStrategy()
	def.EntryRules = []EntryRule{{
		ID: "long", Side: SideLong, WhenExpr: "close == 100", CooldownMin: 2,
		ConfirmExpr: "close >= 102", ConfirmWithinBars: 2,
		Stages: []EntryStage{
			{Name: "突破", WithinBars: 2, When: &Condition{Atom: &Atom{
				Indicator: "close", Op: "ge", Value: ValueRef{Const: constVal(103)},
			}}},
			{Name: "站稳", WithinBars: 1, WhenExpr: "close >= 103"},
		},
	}}
	eng, st, ev := stageFixture(t, def, 100, 101, 103, 102, 103, 103, 100, 100)
	for _, s := range []struct{ idx, stage, start, end int }{
		{0, 0, 0, 2}, {1, 0, 0, 2}, {2, 1, 2, 4}, {2, 1, 2, 4}, {3, 1, 2, 4}, {4, 2, 4, 5},
	} {
		events := eng.Step(st, ev, s.idx)
		a := st.Armed
		if len(events) != 0 || len(st.RuleLastIdx) != 0 || a == nil || a.StageIdx != s.stage ||
			a.StageCount != 3 || a.ArmedIdx != s.start || a.ExpireIdx != s.end {
			t.Fatalf("bar %d: armed=%+v, events=%+v", s.idx, a, events)
		}
	}
	if text := st.Armed.Description(); !strings.Contains(text, "站稳") || !strings.Contains(text, "3/3") {
		t.Fatalf("unexpected stage description %q", text)
	}
	if events := eng.Step(st, ev, 5); len(events) != 1 || events[0].RuleID != "long" || st.Armed != nil || st.RuleLastIdx["long"] != 5 {
		t.Fatalf("final stage should emit exactly once, got %+v", events)
	}
	eng.Step(st, ev, 6)
	if st.Armed != nil {
		t.Fatal("rejected entry rearmed during cooldown")
	}
	eng.Step(st, ev, 7)
	if st.Armed == nil || st.Armed.StageIdx != 0 {
		t.Fatalf("should restart at legacy confirmation after cooldown, got %+v", st.Armed)
	}
}

func TestStagesExpiryAndLostEligibility(t *testing.T) {
	def := surgeStrategy()
	def.EntryRules = []EntryRule{{
		ID: "setup", Side: SideLong, WhenExpr: "close == 100",
		Stages: []EntryStage{{WithinBars: 3, WhenExpr: "close == 101"}, {WithinBars: 1, WhenExpr: "close == 102"}},
	}}
	eng, st, ev := stageFixture(t, def, 100, 101, 99, 102, 100, 101, 102, 100, 101, 102)
	for i := range ev.Candles {
		events := eng.StepWithEligibility(st, ev, i, i != 5)
		if len(events) > 0 && i != 9 || i == 9 && len(events) != 1 {
			t.Fatalf("bar %d: expired or ineligible observation affected entries: %+v", i, events)
		}
		if (i == 3 || i == 5) && st.Armed != nil {
			t.Fatalf("bar %d: stale observation %+v", i, st.Armed)
		}
	}
}

func TestStagesIndependentRulesPriorityAndShift(t *testing.T) {
	def := surgeStrategy()
	rule := func(id string, priority int, when, confirm string) EntryRule {
		return EntryRule{ID: id, Side: SideLong, Priority: priority, WhenExpr: when,
			Stages: []EntryStage{{WithinBars: 3, WhenExpr: confirm}}}
	}
	def.EntryRules = []EntryRule{
		rule("early", 1, "close == 100", "close == 103"),
		rule("first", 5, "close == 101", "close == 103"),
		rule("second", 5, "close == 101", "close == 103"),
		rule("waiting", 9, "close == 100", "close > 200"),
	}
	eng, st, ev := stageFixture(t, def, 100, 101, 102, 103)
	for i := 0; i < 3; i++ {
		if got := eng.Step(st, ev, i); len(got) != 0 {
			t.Fatalf("unexpected entry %+v", got)
		}
	}
	st.ShiftArmed(2)
	st.LastEvalIdx -= 2
	var order []string
	for a := st.Armed; a != nil; a = a.Next() {
		order = append(order, a.RuleID)
		if a.ExpireIdx != 1 && a.ExpireIdx != 2 {
			t.Fatalf("missing shift for %+v", a)
		}
	}
	if got := strings.Join(order, ","); got != "waiting,first,second,early" {
		t.Fatalf("pending order=%s", got)
	}
	ev = NewEvaluator(ev.Candles[2:], nil)
	if got := eng.Step(st, ev, 1); len(got) != 1 || got[0].RuleID != "first" || st.Armed != nil {
		t.Fatalf("priority or declaration order lost: %+v", got)
	}
}

func TestStagesReverseRequiresFullConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name string
		want string
	}{
		{"normal", ReasonReverse}, {"expired activation", ReasonSignalExit},
		{"exit only", ReasonSignalExit}, {"hard exit", ReasonStopLoss},
		{"gap", ""}, {"disabled", ""}, {"same side", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def := surgeStrategy()
			def.Position.ReverseOnOpposite = tc.name != "disabled"
			def.EntryRules = []EntryRule{{
				ID: "short", Side: SideShort, WhenExpr: "close == 100",
				ConfirmExpr: "close == 99", ConfirmWithinBars: 1,
				Stages: []EntryStage{{WithinBars: 2, WhenExpr: "close == 98"}},
			}}
			switch tc.name {
			case "same side":
				def.EntryRules[0].Side = SideLong
			case "expired activation":
				def.Activation = &ActivationConfig{HoldBars: 1, WhenExpr: "close > 200"}
			case "hard exit":
				def.Exits.StopLoss.Value = 2
			}
			eng, st, ev := stageFixture(t, def, 100, 99, 98, 98)
			st.ConfirmEntry(SideLong, "held", -1, ev.Candles[0].TS, 100)
			if def.Activation != nil {
				st.ActiveUntilIdx = 1
			}
			if tc.name == "gap" {
				ev.Candles[2].TS += 60
				ev.Candles[3].TS += 60
			}
			for i := 0; i < 2; i++ {
				if events := eng.Step(st, ev, i); len(events) != 0 || st.Phase() != "IN_POSITION" {
					t.Fatalf("premature reverse at %d: %+v", i, events)
				}
			}
			events := eng.StepWithEligibility(st, ev, 2, tc.name != "exit only")
			if st.Armed != nil || st.Position.Side != SideLong {
				t.Fatalf("unexpected state after decision %+v", st)
			}
			switch tc.want {
			case ReasonReverse:
				if len(events) != 2 || events[0].Kind != "exit" || events[0].Reason != ReasonReverse ||
					events[1].Kind != "entry" || events[1].Side != SideShort || events[1].RuleID != "short" {
					t.Fatalf("wrong reversal %+v", events)
				}
				// Simulate a rejected exit. The old confirmation cannot be reused.
				if retry := eng.Step(st, ev, 3); len(retry) != 0 {
					t.Fatalf("unexpected retry %+v", retry)
				}
			case "":
				if len(events) != 0 {
					t.Fatalf("unexpected reverse %+v", events)
				}
			default:
				if len(events) != 1 || events[0].Kind != "exit" || events[0].Reason != tc.want || len(st.RuleLastIdx) != 0 {
					t.Fatalf("expected only %s, got %+v", tc.want, events)
				}
			}
		})
	}
}

func TestStagesPositionFormulaWaitsForFill(t *testing.T) {
	def := surgeStrategy()
	def.Exits.ScaleOut = []ScaleOut{{AtPct: 1, Fraction: 0.5}}
	def.Exits.OnSignalExpr = "isLong && entryPrice == 100 && barsHeld >= 2 && scaledOut(1)"
	eng, st, ev := stageFixture(t, def, 102, 102, 102)
	st.ConfirmEntry(SideLong, "held", -1, ev.Candles[0].TS, 100)
	if got := eng.Step(st, ev, 0); len(got) != 1 || got[0].Kind != "scaleOut" || !st.Position.ScaleOutDone[0] || st.Position.ScaleOutFilled[0] {
		t.Fatalf("expected unfilled scale-out signal, got %+v", got)
	}
	if got := eng.Step(st, ev, 1); len(got) != 0 {
		t.Fatalf("pending scale-out was treated as filled: %+v", got)
	}
	st.Position.ConfirmScaleOut(0)
	if got := eng.Step(st, ev, 2); len(got) != 1 || got[0].Reason != ReasonSignalExit {
		t.Fatalf("expected signal exit after scale-out fill: %+v", got)
	}
}
