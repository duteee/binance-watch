package market

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// Keep the original bounded shard membership. Changing the view or the
// subscription mode sends only a delta on a shard with retained consumers.
func (g derivativeGroup) selectBooks(ordinary map[string]bool) *derivativeGroup {
	if len(ordinary) == 0 {
		return &g
	}
	selected := make(map[string]string, len(g.symbols))
	var streams []string
	for symbol, stream := range g.symbols {
		if !ordinary[symbol] {
			selected[symbol] = stream
			base, _, _ := strings.Cut(stream, "@")
			streams = append(streams, url.QueryEscape(base)+"@bookTicker")
		}
	}
	if len(selected) == 0 {
		return nil
	}
	if len(selected) == len(g.symbols) {
		return &g
	}
	slices.Sort(streams)
	base, _, _ := strings.Cut(g.url, "?streams=")
	return &derivativeGroup{url: base + "?streams=" + strings.Join(streams, "/"), book: true, symbols: selected}
}

type bookReceipt struct {
	ID     int64           `json:"id"`
	Result json.RawMessage `json:"result"`
	Code   int             `json:"code"`
}

type bookFilter struct {
	want    atomic.Pointer[derivativeGroup]
	changed chan struct{}
}

func newBookFilter(initial *derivativeGroup) *bookFilter {
	b := &bookFilter{changed: make(chan struct{}, 1)}
	b.want.Store(initial)
	return b
}

func (b *bookFilter) update(next *derivativeGroup) {
	if b.want.Load().url == next.url {
		return
	}
	b.want.Store(next)
	select {
	case b.changed <- struct{}{}:
	default:
	}
}

// Acknowledgements can arrive after a symbol has changed direction again.
// Keep one outstanding intent per stream. A lost ACK must never hold up a
// different symbol in the same shard, especially a new strategy requirement.
type bookIntent struct {
	on              bool
	uncertain       bool // an earlier change has no confirmed outcome
	id              int64
	deadline, retry time.Time
	delay           time.Duration
}

type bookRequest struct {
	ID     int64    `json:"id"`
	Method string   `json:"method"`
	Params []string `json:"params,omitempty"`
}

type bookSession struct {
	mu           sync.Mutex // bounded to one shard; never held across socket I/O
	streams      map[string]bookIntent
	seq, listing int64
	listBy       time.Time
}

func newBookSession(initial *derivativeGroup) *bookSession {
	s := &bookSession{streams: make(map[string]bookIntent, len(initial.symbols))}
	for _, name := range initial.symbols {
		s.streams[name] = bookIntent{on: true}
	}
	return s
}

func (s *bookSession) accepts(stream string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	item := s.streams[stream]
	return item.on && !item.uncertain
}

func (s *bookSession) confirm(ack bookReceipt, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ack.ID == s.listing && s.listing > 0 {
		var items []string
		if ack.Code != 0 || json.Unmarshal(ack.Result, &items) != nil || items == nil {
			return
		}
		s.listing = 0
		for name, item := range s.streams {
			// A snapshot taken before a newer command cannot undo that command.
			if item.id != 0 && item.id < ack.ID {
				s.streams[name] = bookIntent{on: slices.Contains(items, name)}
			}
		}
		return
	}
	for name, item := range s.streams {
		if item.id != ack.ID || ack.ID == 0 {
			continue
		}
		if ack.Code == 0 && string(ack.Result) == "null" {
			s.streams[name] = bookIntent{on: item.on}
		} else if ack.Code != 0 {
			// A rejected reversal says nothing about the in-flight command
			// it replaced. Both may have failed. Verify either direction.
			if item.uncertain {
				item.deadline = now
				s.streams[name] = item
				continue
			}
			// A rejected command did not take effect. Retry only this delta.
			item.delay = min(30*time.Second, max(time.Second, item.delay*2))
			item.id, item.on, item.retry = 0, !item.on, now.Add(item.delay)
			s.streams[name] = item
		}
	}
}

// Apply changes in wire order. An unacknowledged change is checked with
// LIST_SUBSCRIPTIONS before retrying, avoiding blind double subscriptions.
func (s *bookSession) plan(next *derivativeGroup, now time.Time) ([]bookRequest, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	want := make(map[string]bool, len(next.symbols))
	for _, name := range next.symbols {
		want[name] = true
		if _, ok := s.streams[name]; !ok {
			s.streams[name] = bookIntent{}
		}
	}
	var add, drop []string
	var busy, verify bool
	// If even the membership query went unanswered, retry only ambiguous
	// streams once per backoff period. A newer request wins over this query.
	expired := s.listing != 0 && !now.Before(s.listBy)
	for name, item := range s.streams {
		if expired && item.id != 0 && item.id < s.listing {
			item.uncertain = true
			item.delay = min(30*time.Second, max(time.Second, item.delay*2))
			item.retry = now.Add(item.delay)
			item.id = 0
			s.streams[name] = item
		}
		if item.uncertain && item.id != 0 && !now.Before(item.deadline) {
			busy, verify = true, true
		} else if item.on != want[name] || (item.uncertain && item.id == 0) {
			busy = true
			if now.Before(item.retry) {
				continue
			}
			if want[name] {
				add = append(add, name)
			} else {
				drop = append(drop, name)
			}
		} else if item.id != 0 {
			busy = true
			if !now.Before(item.deadline) {
				verify = true
			}
		} else if !item.on {
			delete(s.streams, name)
		}
	}
	if expired {
		s.listing = 0
	}
	var requests []bookRequest
	change := func(method string, names []string, on bool) {
		if len(names) == 0 {
			return
		}
		slices.Sort(names)
		s.seq++
		for _, name := range names {
			item := s.streams[name]
			// A new SUBSCRIBE may overtake the preceding UNSUBSCRIBE ACK.
			// A buffered quote from the old subscription is not a new book.
			item.uncertain = item.uncertain || item.id != 0
			item.id, item.on, item.deadline = s.seq, on, now.Add(6*time.Second)
			item.retry = time.Time{}
			s.streams[name] = item
		}
		requests = append(requests, bookRequest{s.seq, method, names})
	}
	change("SUBSCRIBE", add, true)
	change("UNSUBSCRIBE", drop, false)
	if verify && s.listing == 0 {
		s.seq++
		s.listing, s.listBy = s.seq, now.Add(6*time.Second)
		requests = append(requests, bookRequest{ID: s.seq, Method: "LIST_SUBSCRIPTIONS"})
	}
	return requests, busy
}

func (b *bookFilter) reconcile(ctx context.Context, c *websocket.Conn, session *bookSession) {
	defer closeQuiet(c)
	// A burst of changes produces at most one add, one remove and one
	// reconciliation per pass. Wait for a change when everything is settled.
	var wake <-chan time.Time
	for {
		if wake == nil {
			select {
			case <-ctx.Done():
				return
			case <-b.changed:
			}
		} else {
			select {
			case <-ctx.Done():
				return
			case <-wake:
			}
		}
		reqs, busy := session.plan(b.want.Load(), time.Now())
		for _, req := range reqs {
			if c.SetWriteDeadline(time.Now().Add(4*time.Second)) != nil || c.WriteJSON(req) != nil {
				return
			}
		}
		wake = nil
		if busy {
			wake = time.After(400 * time.Millisecond)
		}
	}
}
