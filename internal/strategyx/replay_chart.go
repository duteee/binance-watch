package strategyx

import (
	"sort"

	"binance-trader/internal/model"
)

// A single-symbol chart observes the same portfolio decisions and fills.
// A trade list alone cannot recover unfilled setups or repeated fills on a bar.
type replayChart struct {
	bars        []model.Candle
	markers     []Marker
	activations []ActivationRecord
	armed       map[string]*ArmedState
}

func (c *replayChart) index(ts int64) int {
	return max(0, sort.Search(len(c.bars), func(i int) bool { return c.bars[i].TS > ts })-1)
}

func (c *replayChart) observe(a *portfolioAsset, price float64, activation *ActivationConfig) {
	st := a.state
	if activation != nil && st.ActivatedAt == a.bar.TS && st.ActivatedIdx >= 0 {
		i := c.index(a.bar.TS)
		reason := activation.description()
		c.markers = append(c.markers, Marker{Time: a.bar.TS, Index: i, Kind: "activated", Price: a.bar.Close, Reason: reason})
		c.activations = append(c.activations, ActivationRecord{Time: a.bar.TS, Index: i, Price: a.bar.Close, HoldBars: activation.HoldBars, Permanent: activation.Permanent, Reason: reason})
	}
	if activation != nil && len(c.activations) > 0 && st.ActiveUntilIdx >= 0 && st.LastEvalIdx <= st.ActiveUntilIdx {
		active := &c.activations[len(c.activations)-1]
		active.EndIndex, active.EndTime = c.index(a.bar.TS), a.bar.TS
	}
	for setup := st.Armed; setup != nil; setup = setup.Next() {
		if c.armed[setup.RuleID] == setup {
			continue
		}
		c.armed[setup.RuleID] = setup
		c.markers = append(c.markers, Marker{Time: a.bar.TS, Index: c.index(a.bar.TS), Kind: "armed", Side: setup.Side, Price: price, Reason: setup.Description(), Stage: setup.StageIdx + 1, StageCount: setup.StageCount})
	}
}

func (c *replayChart) fill(a *portfolioAsset, e Event, price, pnlPct float64) {
	direction := "Long"
	if e.Side == SideShort {
		direction = "Short"
	}
	kind := e.Kind + direction
	switch e.Kind {
	case "entry":
		if len(c.activations) > 0 {
			active := &c.activations[len(c.activations)-1]
			if active.Time == a.state.ActivatedAt && a.state.ActiveUntilIdx >= 0 && e.Index <= a.state.ActiveUntilIdx {
				active.TradesDuring++
			}
		}
		if n := len(c.markers); n > 0 && e.undo != nil {
			previous := &c.markers[n-1]
			if previous.Time == a.bar.TS && (previous.Kind == "exitLong" || previous.Kind == "exitShort") {
				previous.Kind, previous.Side, previous.Price = "reverse"+direction, e.Side, price
				previous.Reason = ReasonReverse
				return
			}
		}
	case "exit":
		// 只有配对的开仓实际成交才是反手。同根后续独立入场不能与它合并。
		if e.Reason == ReasonReverse {
			e.Reason = ReasonSignalExit
		}
		if a.fill.qty > 0 {
			kind = "scaleOut"
		}
	case "scaleOut":
		kind = "scaleOut"
	}
	c.markers = append(c.markers, Marker{Time: a.bar.TS, Index: c.index(a.bar.TS), Kind: kind, Side: e.Side, Price: price, Reason: e.Reason, PnLPct: pnlPct})
}
