package market

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"binance-trader/internal/model"
	"github.com/gorilla/websocket"
)

func TestBookOnlyValidFramesKeepShardAlive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		emit, stop := watchFuturesBook(cancel, func(string, float64, float64) {})
		defer stop()
		g := derivativeGroups("", "futures", []string{"A"})[0]
		s := newBookSession(&g)
		seen := map[string]int64{}
		push := func() {
			data := fmt.Sprintf(`{"stream":"a@bookTicker","data":{"e":"bookTicker","s":"A","E":%d,"u":3,"b":"98","a":"99"}}`, time.Now().UnixMilli())
			g.readBook([]byte(data), "futures", seen, emit, s)
		}
		time.Sleep(45 * time.Second)
		push()
		time.Sleep(45 * time.Second)
		synctest.Wait()
		if ctx.Err() != nil {
			t.Fatal("rotated a healthy shard")
		}
		push() // duplicate sequence
		emit("A", 0, 0)
		g.readBook([]byte(`{"id":1,"result":null}`), "futures", seen, emit, s)
		time.Sleep(16 * time.Second)
		synctest.Wait()
		if ctx.Err() == nil {
			t.Fatal("duplicate, empty, or receipt frame refreshed a stale shard")
		}
	})
}

// A missing reply to a display-only removal must not stall newly protected
// contracts or cause a second, already pending addition to be sent again.
func TestBookDemandOvertakesMissingAck(t *testing.T) {
	messages := make(chan bookRequest, 12)
	ready := make(chan struct{}, 1)
	f := derivativeTestFeed(t, "futures", func(c *websocket.Conn, u *url.URL) {
		if u.Path == "/market/stream" {
			c.ReadMessage()
			return
		}
		ready <- struct{}{}
		for {
			var message bookRequest
			if c.ReadJSON(&message) != nil {
				return
			}
			messages <- message
		}
	})
	updates := make(chan struct{}, 1)
	var mode atomic.Int32
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	defer func() { stop(); nextStreamValue(t, done) }()
	go func() {
		defer close(done)
		f.RunFuturesWS(ctx, nil, nil, func() []string { return []string{"A", "B", "C", "D"} }, nil, BookDemand{
			Changed: updates,
			Ordinary: func([]string) map[string]bool {
				switch mode.Load() {
				case 1:
					return map[string]bool{"B": true, "C": true, "D": true}
				case 2:
					return map[string]bool{"C": true, "D": true}
				default:
					return map[string]bool{"D": true}
				}
			},
		})
	}()
	check := func(phase int32, method string, names ...string) {
		t.Helper()
		mode.Store(phase)
		updates <- struct{}{}
		select {
		case m := <-messages:
			if m.Method != method || !slices.Equal(m.Params, names) {
				t.Fatalf("phase %d: %+v", phase, m)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("phase %d waiting for ACK on unrelated symbols", phase)
		}
	}
	// Wait until the first URL is in use before moving any demand.
	nextStreamValue(t, ready)
	check(1, "UNSUBSCRIBE", "b@bookTicker", "c@bookTicker")
	check(2, "SUBSCRIBE", "b@bookTicker")
	check(3, "SUBSCRIBE", "c@bookTicker")
}

func TestBookRapidReturnIgnoresOldFramesAndOutOfOrderReceipts(t *testing.T) {
	now := time.Now()
	all := derivativeGroups("", "futures", []string{"A", "B"})[0]
	one := all.selectBooks(map[string]bool{"B": true})
	s := newBookSession(&all)
	seen := map[string]int64{"B": 10}
	var accepted []string
	deliver := func(symbol string, seq int) {
		data := fmt.Sprintf(`{"stream":"%s","data":{"e":"bookTicker","s":"%s","E":%d,"u":%d,"b":"98","a":"99"}}`, all.symbols[symbol], symbol, now.UnixMilli(), seq)
		all.readBook([]byte(data), "futures", seen, func(sym string, _, _ float64) { accepted = append(accepted, sym) }, s)
	}
	removed, _ := s.plan(one, now)
	deliver("B", 11)
	added, _ := s.plan(&all, now)
	s.confirm(bookReceipt{ID: removed[0].ID, Result: json.RawMessage("null")}, now)
	deliver("B", 11)
	deliver("A", 1)
	if !slices.Equal(accepted, []string{"A"}) || seen["B"] != 10 {
		t.Fatal("old generation entered a strategy book", accepted, seen)
	}
	s.confirm(bookReceipt{ID: added[0].ID, Result: json.RawMessage("null")}, now)
	deliver("B", 12)
	deliver("B", 12)
	if !slices.Equal(accepted, []string{"A", "B"}) || seen["B"] != 12 {
		t.Fatal("expected one confirmed quote", accepted)
	}
}

func TestBookReceiptLossChecksServerMembershipBeforeRetry(t *testing.T) {
	now := time.Now()
	all := derivativeGroups("", "futures", []string{"A", "B", "C"})[0]
	s := newBookSession(all.selectBooks(map[string]bool{"B": true, "C": true}))
	first, _ := s.plan(&all, now)
	if len(first) != 1 || len(first[0].Params) != 2 {
		t.Fatal(first)
	}
	if before, _ := s.plan(&all, now.Add(time.Second)); len(before) != 0 {
		t.Fatal("duplicate before timeout", before)
	}
	query, _ := s.plan(&all, now.Add(7*time.Second))
	if len(query) != 1 || query[0].Method != "LIST_SUBSCRIPTIONS" {
		t.Fatal("blind subscription retry", query)
	}
	s.confirm(bookReceipt{ID: query[0].ID, Result: json.RawMessage(`["a@bookTicker","b@bookTicker"]`)}, now)
	retry, _ := s.plan(&all, now.Add(8*time.Second))
	if len(retry) != 1 || retry[0].Method != "SUBSCRIBE" || !slices.Equal(retry[0].Params, []string{"c@bookTicker"}) {
		t.Fatal("wrong delta after verification", retry)
	}
	s.confirm(bookReceipt{ID: first[0].ID, Code: 2}, now)
	s.confirm(bookReceipt{ID: retry[0].ID, Result: json.RawMessage("null")}, now)
	if more, busy := s.plan(&all, now.Add(20*time.Second)); busy || len(more) != 0 {
		t.Fatal("late receipt disturbed confirmed state", more)
	}
}

func TestBookOppositeRejectionsRecheckBeforeAssumingMembership(t *testing.T) {
	now := time.Now()
	all := derivativeGroups("", "futures", []string{"A", "B"})[0]
	one := all.selectBooks(map[string]bool{"B": true})
	for _, tc := range []struct {
		from, to       *derivativeGroup
		members, delta string
	}{
		{one, &all, `["a@bookTicker"]`, "SUBSCRIBE"},
		{&all, one, `["a@bookTicker","b@bookTicker"]`, "UNSUBSCRIBE"},
	} {
		s := newBookSession(tc.from)
		first, _ := s.plan(tc.to, now)
		second, _ := s.plan(tc.from, now)
		s.confirm(bookReceipt{ID: first[0].ID, Code: 2}, now)
		s.confirm(bookReceipt{ID: second[0].ID, Code: 2}, now)
		verify, _ := s.plan(tc.to, now.Add(2*time.Second))
		if s.accepts("b@bookTicker") || len(verify) != 1 || verify[0].Method != "LIST_SUBSCRIPTIONS" {
			t.Fatalf("%s assumed state from a rejected command: %+v", tc.delta, verify)
		}
		s.confirm(bookReceipt{ID: verify[0].ID, Result: json.RawMessage(tc.members)}, now)
		retry, _ := s.plan(tc.to, now.Add(3*time.Second))
		if len(retry) != 1 || retry[0].Method != tc.delta || !slices.Equal(retry[0].Params, []string{"b@bookTicker"}) {
			t.Fatal(retry)
		}
		s.confirm(bookReceipt{ID: retry[0].ID, Result: json.RawMessage("null")}, now)
		if more, busy := s.plan(tc.to, now.Add(4*time.Second)); busy || len(more) != 0 {
			t.Fatal(more)
		}
	}
}

func TestBookMembershipCheckTimeoutRetriesCurrentIntentOnly(t *testing.T) {
	now := time.Now()
	all := derivativeGroups("", "futures", []string{"A", "B"})[0]
	one := all.selectBooks(map[string]bool{"B": true})
	s := newBookSession(one)
	s.plan(&all, now)
	list, _ := s.plan(&all, now.Add(7*time.Second))
	if len(list) != 1 || list[0].Method != "LIST_SUBSCRIPTIONS" {
		t.Fatal(list)
	}
	if cmds, _ := s.plan(&all, now.Add(14*time.Second)); len(cmds) > 0 {
		t.Fatal("ignored retry backoff", cmds)
	}
	// Demand changed while the wire state was unknown. The uncertain
	// subscription still needs to be withdrawn and late receipts ignored.
	cancel, _ := s.plan(one, now.Add(16*time.Second))
	if len(cancel) != 1 || cancel[0].Method != "UNSUBSCRIBE" || !slices.Equal(cancel[0].Params, []string{"b@bookTicker"}) {
		t.Fatal(cancel)
	}
	s.confirm(bookReceipt{ID: list[0].ID, Result: json.RawMessage(`["a@bookTicker","b@bookTicker"]`)}, now)
	if cmds, _ := s.plan(one, now.Add(17*time.Second)); len(cmds) != 0 || s.accepts("b@bookTicker") {
		t.Fatal("stale verification or duplicate request", cmds)
	}
	s.confirm(bookReceipt{ID: cancel[0].ID, Result: json.RawMessage("null")}, now)
	if cmds, busy := s.plan(one, now.Add(18*time.Second)); busy || len(cmds) != 0 {
		t.Fatal(cmds)
	}
}

func TestBookShardPausePreservesWatermarkAndRestoresLatestSubset(t *testing.T) {
	var phase, attempts, prices atomic.Int32
	got := make(chan float64, 16)
	closed := make(chan struct{}, 4)
	priceReady := make(chan struct{}, 4)
	f := derivativeTestFeed(t, "futures", func(c *websocket.Conn, u *url.URL) {
		if u.Path == "/market/stream" {
			prices.Add(1)
			priceReady <- struct{}{}
			c.ReadMessage()
			return
		}
		n := attempts.Add(1)
		stream := u.Query().Get("streams")
		if stream != "a@bookTicker" {
			t.Errorf("restored wrong subset %q", stream)
			return
		}
		send := func(seq int) {
			data := fmt.Sprintf(`{"stream":"a@bookTicker","data":{"e":"bookTicker","s":"A","E":%d,"u":%d,"b":"%d","a":"120"}}`, time.Now().UnixMilli(), seq, seq)
			_ = c.WriteMessage(websocket.TextMessage, []byte(data))
		}
		send(90)
		if n > 1 {
			send(100)
		}
		c.ReadMessage()
		closed <- struct{}{}
	})
	change := make(chan struct{}, 1)
	done := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer func() { cancel(); nextStreamValue(t, done) }()
	go func() {
		defer close(done)
		f.RunFuturesWS(ctx, func(model.Tick) {}, func(_ string, bid, _ float64) {
			if bid != 0 {
				got <- bid
			}
		},
			func() []string { return []string{"A", "B"} }, nil, BookDemand{Changed: change, Ordinary: func([]string) map[string]bool {
				if phase.Load() == 1 {
					return map[string]bool{"A": true, "B": true}
				}
				return map[string]bool{"B": true}
			}})
	}()
	if nextStreamValue(t, got) != 90 {
		t.Fatal("no initial quote")
	}
	nextStreamValue(t, priceReady)
	phase.Store(1)
	change <- struct{}{}
	nextStreamValue(t, closed)
	phase.Store(2)
	change <- struct{}{}
	if v := nextStreamValue(t, got); v != 100 || prices.Load() != 1 || attempts.Load() != 2 {
		t.Fatal("duplicate after pause, or price reconnected", v, prices.Load(), attempts.Load())
	}
}
