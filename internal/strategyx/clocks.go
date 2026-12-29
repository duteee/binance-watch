package strategyx

import (
	"fmt"
	"slices"

	"binance-trader/internal/model"
)

// A strategy can remain stored across market switches. Do not create risk
// on a market that cannot deliver its configured entry or exit clocks.
func (s *Strategy) ValidateLiveTriggers(universe string) error {
	if s.Position.AllowPyramid && (universe == "margin" || universe == "options") {
		a := s.Activation
		if slices.ContainsFunc(s.EntryRules, func(r EntryRule) bool { return r.Side == SideShort }) ||
			a != nil && (a.EntrySide == ActivationEntryShort || a.EntrySide == ActivationEntryAuto ||
				a.EntrySide != ActivationEntryNone && (a.ShortWhen != nil || a.ShortWhenExpr != "")) {
			return fmt.Errorf("杠杆和期权市场不支持空头加仓，请关闭分批加仓或仅保留多头")
		}
	}
	derivatives := universe == "futures" || universe == "coinm"
	for _, trigger := range s.Triggers() {
		switch trigger.Type {
		case TriggerMark:
			if !derivatives && universe != "options" {
				return fmt.Errorf("当前市场 %s 不支持标记价事件，请更换市场或触发方式", universe)
			}
		case TriggerFunding:
			if !derivatives {
				return fmt.Errorf("当前市场 %s 不支持资金费率变动事件，请选择永续合约或更换触发方式", universe)
			}
		}
	}
	return nil
}

// Triggers returns a deduplicated input plan. Implicit primary closes remain
// separate so enabling an event clock cannot change existing bar rules.
func (s *Strategy) Triggers() []Trigger {
	var out []Trigger
	add := func(t *Trigger) {
		if t == nil {
			return
		}
		x := *t
		if x.Type == TriggerBarClose && x.Timeframe == "" {
			x.Timeframe = s.Timeframe
		}
		x.Edge, x.ProfitOnly = "", false
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	add(s.Exits.Trigger)
	if s.Exits.Intrabar {
		add(&Trigger{Type: TriggerTrade})
	}
	for _, r := range s.EntryRules {
		add(r.Trigger)
	}
	return out
}

// NeedsCloseInput excludes exit-only clocks for flat symbols. Live and replay
// use the same set of dependencies when deciding whether a batch is complete.
func (s *Strategy) NeedsCloseInput(tf string, end int64, position *PosState) bool {
	matches := func(t *Trigger) bool {
		return t != nil && t.Type == TriggerBarClose && (t.Timeframe == tf || t.Timeframe == "" && tf == s.Timeframe)
	}
	if position != nil && position.EntryTime < end && matches(s.Exits.Trigger) {
		return true
	}
	for i := range s.EntryRules {
		if matches(s.EntryRules[i].Trigger) {
			return true
		}
	}
	return false
}

// ExitTriggers includes opposite-entry clocks only when they can close a holding.
func (s Strategy) ExitTriggers() []Trigger {
	if !s.Position.ReverseOnOpposite {
		s.EntryRules = nil
	}
	return s.Triggers()
}

func (s *Strategy) UsesEvents() bool {
	if s.Exits.Trigger != nil || s.Exits.Intrabar || s.Position.AllowPyramid {
		return true
	}
	for _, r := range s.EntryRules {
		if r.Trigger != nil {
			return true
		}
	}
	return false
}

// Candle clocks consume confirmed exchange bars. Sampled ticker candles do
// not count as closes, even for a trigger matching the primary timeframe.
func (cs *CompiledStrategy) clockHistory(tf string) int {
	if plan, ok := cs.eventWindows[eventKey{kind: TriggerBarClose, timeframe: tf}]; ok {
		return max(2, plan.bars)
	}
	return 0
}

func (e *Engine) OnlyClockInputs() bool {
	return e.cs.Def.UsesEvents() && len(e.cs.Def.Sources)+len(e.cs.Def.Rankings) == 0
}
func (e *Engine) UsesCloseClock(tf string) bool { return e.cs.clockHistory(tf) > 0 }

// CloseInput chooses only bars visible at this boundary. It is shared by
// current-market sessions, frozen exits and historical replays.
func CloseInput(symbol, tf string, end int64, bars []model.Candle) (MarketEvent, bool) {
	width := int64(IntervalMinutes(tf)) * 60
	if width <= 0 || end <= 0 || MarketClosedAt(end, tf) != end {
		return MarketEvent{}, false
	}
	n, _ := slices.BinarySearchFunc(bars, end, func(c model.Candle, t int64) int { return int(c.TS - t) })
	if n == 0 || bars[n-1].TS != end-width || bars[n-1].FromTicks {
		return MarketEvent{}, false
	}
	return MarketEvent{Symbol: symbol, Type: TriggerBarClose, Timeframe: tf, TimeMS: end * 1000, Price: bars[n-1].Close, Candles: bars[:n]}, true
}

// CloseBacklog counts missed boundaries between the last consumed close
// and the current one. A new subscription starts at the latest boundary.
func CloseBacklog(tf string, through, end int64) int {
	width := int64(IntervalMinutes(tf)) * 60
	if through <= 0 || width <= 0 || end <= through {
		return 0
	}
	return min(model.MinuteHistoryLimit, max(0, int((end-through)/width)-1))
}

// PendingCloses is bounded by the live history ring. Each event exposes
// only its own prefix. Absence of an older candle must not hide a newer exit.
func PendingCloses(symbol, tf string, through, end int64, bars []model.Candle) ([]MarketEvent, bool) {
	width := int64(IntervalMinutes(tf)) * 60
	if width <= 0 || end <= through {
		return nil, false
	}
	lag := CloseBacklog(tf, through, end)
	gap := lag == model.MinuteHistoryLimit
	var out []MarketEvent
	for at := end - int64(min(lag, model.MinuteHistoryLimit-1))*width; at <= end; at += width {
		if input, ok := CloseInput(symbol, tf, at, bars); ok {
			out = append(out, input)
		} else {
			gap = true
		}
	}
	return out, gap
}
