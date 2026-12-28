package notify

import (
	"encoding/json"
	"slices"
	"time"

	"binance-trader/internal/model"
)

// Persist only the event and opaque authorization bindings. Replaying a fact
// must never apply today's subscriptions to yesterday's trades.
type durableEvent struct {
	Account string
	Event   model.Activity
	Created int64
	Targets []binding
}

type binding struct {
	Channel, Endpoint, Rule string
}

func (c *Center) match(account string, a model.Activity) (*accountState, envelope) {
	if !c.Configured() || account == "" || a.Key == "" || titles[a.Kind] == "" || a.Kind == "test" {
		return nil, envelope{}
	}
	v, ok := c.accounts.Load(account)
	if !ok {
		return nil, envelope{}
	}
	st := v.(*accountState)
	current := st.rules.Load()
	var matches []*route
	for _, r := range current.byKind[a.Kind] {
		if r.matches(a) {
			matches = append(matches, r)
		}
	}
	if len(matches) == 0 {
		return nil, envelope{}
	}
	now := time.Now()
	if a.TS.IsZero() {
		a.TS = now
	}
	return st, envelope{account: account, event: a, routes: matches, created: now, version: current.Version}
}

func (c *Center) freeze(env envelope) durableEvent {
	f := durableEvent{Account: env.account, Event: env.event, Created: env.created.UnixMilli()}
	seen := make(map[string]bool)
	for _, r := range env.routes {
		for _, id := range r.Channels {
			ch := c.channels()[id]
			if seen[id] || ch == nil || !ch.allows(env.account) {
				continue
			}
			seen[id] = true
			f.Targets = append(f.Targets, binding{Channel: id, Endpoint: ch.endpointKey, Rule: r.key})
		}
	}
	return f
}

// A submission is published before its first report. A fill may be committed
// before a slow protection request returns. Whichever comes first fixes the
// recipients and creation time, including the decision to send to nobody.
func (c *Center) bind(account string, a model.Activity, journal bool) (durableEvent, bool) {
	link := a.Original
	if link != nil {
		if stored := link.Snapshot.Load(); stored != nil {
			f, ok := stored.(*durableEvent)
			if ok && f.Account == account && identify(account, a, "") == identify(account, f.Event, "") {
				return *f, len(f.Targets) > 0
			}
			return durableEvent{}, false
		}
		if journal && !link.CaptureFirst {
			return durableEvent{}, false
		}
	}
	a.Original = nil
	var fact durableEvent
	if st, env := c.match(account, a); st != nil {
		fact = c.freeze(env)
	}
	if link != nil && !link.Snapshot.CompareAndSwap(nil, &fact) {
		// A retry raced the original callback. Use the winning snapshot.
		a.Original = link
		return c.bind(account, a, journal)
	}
	return fact, len(fact.Targets) > 0
}

// Capture makes a local projection for an existing ledger write. No
// notification transaction, renderer, disk, or callback is involved.
func (c *Center) Capture(account string, events ...model.Activity) []byte {
	var facts []durableEvent
	for _, a := range events {
		if f, ok := c.bind(account, a, true); ok {
			facts = append(facts, f)
		}
	}
	if len(facts) == 0 {
		return nil
	}
	data, _ := json.Marshal(facts)
	return data
}

func (c *Center) restore(f durableEvent) (envelope, bool) {
	st, env := c.match(f.Account, f.Event)
	// Beyond this window the local idempotency record may have been pruned.
	if st == nil || f.Created <= 0 || time.Since(time.UnixMilli(f.Created)) >= 8*24*time.Hour {
		return envelope{}, false
	}
	var selected []*route
	for _, target := range f.Targets {
		ch := c.channels()[target.Channel]
		if ch == nil || ch.endpointKey != target.Endpoint || !ch.allows(f.Account) {
			continue
		}
		for _, r := range env.routes {
			if r.key == target.Rule && slices.Contains(r.Channels, target.Channel) {
				winner := *r
				winner.Channels = []string{target.Channel}
				selected = append(selected, &winner)
				break
			}
		}
	}
	env.routes = selected
	env.created = time.UnixMilli(f.Created)
	return env, len(selected) > 0
}
