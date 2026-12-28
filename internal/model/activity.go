package model

import (
	"sync/atomic"
	"time"
)

// ActivityPublication links a synchronous event to a later report without
// persisting subscriber configuration in the trading snapshot. The publisher
// owns the opaque immutable value. An empty link authorizes no replay.
type ActivityPublication struct {
	CaptureFirst bool
	Snapshot     atomic.Value
}

// Activity is a fact observed in one account. Key is stable across repeated
// reports of the same fact. Keep raw requests, exchange errors, credentials,
// mutable maps and position snapshots out of the event stream.
type Activity struct {
	Kind, Key, Universe, Mode, Symbol string
	StrategyID, StrategyName, RuleID  string
	Side, Action, ClientID, Status    string
	Reason                            string
	Price, Qty, FilledQty, PnL        float64
	TS                                time.Time
	Original                          *ActivityPublication `json:"-"`
}
