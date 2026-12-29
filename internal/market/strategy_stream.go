package market

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/gorilla/websocket"
)

var errStrategySubscription = errors.New("交易所拒绝策略行情订阅")

// StrategyQuote is a public exchange observation. Reset invalidates temporal
// predicates on an interrupted subscription before a new socket can emit.
type StrategyQuote struct {
	Symbol, Kind     string
	TimeMS, Sequence int64
	Price, Volume    float64
	FundingPct       *float64
	Reset            bool
}

type QuoteSubscription struct{ Symbol, Kind string }

func (s QuoteSubscription) stream(universe string) string {
	sym := strings.ToLower(s.Symbol)
	if sym == "" || len(sym) > 128 {
		return ""
	}
	for _, c := range sym {
		if !unicode.IsLetter(c) && !unicode.IsDigit(c) && !strings.ContainsRune("-_.", c) {
			return ""
		}
	}
	switch universe {
	case "options":
		// Both option feeds accept an underlying. Dispatch only the exact
		// requested contracts from the underlying's stream.
		base, _, ok := strings.Cut(sym, "-")
		if !ok || base == "" {
			return ""
		}
		if s.Kind == "trade" {
			return base + "usdt@optionTrade"
		}
		if s.Kind == "mark" {
			return base + "usdt@optionMarkPrice"
		}
	case "spot", "margin":
		if s.Kind == "trade" {
			return sym + "@trade"
		}
	case "futures", "coinm":
		if s.Kind == "trade" {
			return sym + "@aggTrade"
		}
		if s.Kind == "mark" {
			return sym + "@markPrice@1s"
		}
	}
	return ""
}

func strategyPath(universe, kind string) string {
	if universe == "options" && kind == "trade" {
		return "/public/stream"
	}
	if universe == "futures" || universe == "options" {
		return "/market/stream"
	}
	return "/stream"
}

// Case-sensitive keys distinguish T/t, E/e, s/S, p/P and q/Q. Only the
// configured product can publish, including after the UM/CM stream merger.
type quoteFields map[string]json.RawMessage

func (m quoteFields) str(key string) string {
	v := m[key]
	if len(v) > 1 && v[0] == '"' {
		var s string
		if json.Unmarshal(v, &s) == nil {
			return s
		}
		return ""
	}
	return string(v)
}

func (m quoteFields) integer(key string) int64 {
	v, err := strconv.ParseInt(m.str(key), 10, 64)
	if err != nil {
		return 0
	}
	return v
}

func (m quoteFields) number(key string) (float64, bool) {
	v, err := strconv.ParseFloat(m.str(key), 64)
	if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
		return 0, false
	}
	return v, true
}

func (m quoteFields) quote(universe string) (StrategyQuote, bool) {
	q := StrategyQuote{Symbol: strings.ToUpper(m.str("s"))}
	if len(m["s"]) == 0 || m["s"][0] != '"' || q.Symbol == "" {
		return q, false
	}
	if _, ok := m["st"]; ok && (universe == "futures" && m.integer("st") != 1 || universe == "coinm" && m.integer("st") != 2) {
		return q, false
	}
	q.Price, _ = m.number("p")
	derivative := universe == "futures" || universe == "coinm"
	switch m.str("e") {
	case "trade", "aggTrade":
		agg := m.str("e") == "aggTrade"
		if derivative != agg {
			return q, false
		}
		q.Kind, q.TimeMS = "trade", m.integer("T")
		q.Volume, _ = m.number("q")
		key := "t"
		if agg {
			key = "a"
		}
		q.Sequence = m.integer(key)
		if q.Volume <= 0 || q.Sequence <= 0 {
			return q, false
		}
	case "markPriceUpdate":
		if !derivative {
			return q, false
		}
		q.Kind, q.TimeMS = "mark", m.integer("E")
		if rate, ok := m.number("r"); ok && math.Abs(rate) <= 1 && m.integer("T") > 0 {
			pct := rate * 100
			q.FundingPct = &pct
		}
	case "markPrice":
		if universe != "options" {
			return q, false
		}
		q.Kind, q.TimeMS = "mark", m.integer("E")
		q.Price, _ = m.number("mp")
	default:
		return q, false
	}
	return q, q.TimeMS > 0 && q.Price > 0
}

// A plan groups wire subscriptions, with an exact set of requested contracts
// for each stream. The maps are immutable once published to a socket.
type quotePlan map[string]map[QuoteSubscription]bool

func (p quotePlan) resetMissing(next quotePlan, emit func(StrategyQuote)) {
	for stream, subs := range p {
		for sub := range subs {
			if !next[stream][sub] {
				emit(StrategyQuote{Symbol: sub.Symbol, Kind: sub.Kind, Reset: true})
			}
		}
	}
}

func (p quotePlan) changed(next quotePlan) bool {
	return !maps.EqualFunc(p, next, func(a, b map[QuoteSubscription]bool) bool { return maps.Equal(a, b) })
}

// Handle raw and combined stream frames, including option mark arrays.
// A non-zero return identifies a successful subscription acknowledgement.
func (p quotePlan) consume(raw []byte, universe string, emit func(StrategyQuote)) (int64, error) {
	var msg quoteFields
	var stream string
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return 0, nil
	}
	if raw[0] != '[' {
		if err := json.Unmarshal(raw, &msg); err != nil {
			return 0, err
		}
		if _, failed := msg["code"]; failed || len(msg["error"]) > 0 {
			return 0, errStrategySubscription
		}
		if result, ack := msg["result"]; ack {
			if string(result) != "null" {
				return 0, errStrategySubscription
			}
			return msg.integer("id"), nil
		}
		if data := msg["data"]; len(data) > 0 {
			stream = msg.str("stream")
			if p[stream] == nil {
				return 0, nil
			}
			raw = bytes.TrimSpace(data)
			msg = nil
		}
	}
	send := func(m quoteFields) {
		q, ok := m.quote(universe)
		if !ok {
			return
		}
		sub := QuoteSubscription{q.Symbol, q.Kind}
		key := sub.stream(universe)
		if (stream == "" || key == stream) && p[key][sub] {
			emit(q)
		}
	}
	if len(raw) > 0 && raw[0] == '[' {
		var rows []quoteFields
		if err := json.Unmarshal(raw, &rows); err != nil {
			return 0, err
		}
		for _, m := range rows {
			send(m)
		}
	} else {
		if msg == nil {
			if err := json.Unmarshal(raw, &msg); err != nil {
				return 0, err
			}
		}
		send(msg)
	}
	return 0, nil
}

// Keep active streams on the same socket across monitor pool changes.
func (f *BinanceFeed) RunStrategyWS(ctx context.Context, demand func() []QuoteSubscription, emit func(StrategyQuote)) {
	cfg := f.getCfg()
	universe, base := cfg.Market.Universe, strings.TrimRight(cfg.Binance.WSBase, "/")
	type group struct {
		path    string
		current quotePlan
		updates chan quotePlan
		stop    context.CancelFunc
	}
	var groups []*group
	var workers sync.WaitGroup
	ctx, cancel := context.WithCancel(ctx)
	defer workers.Wait()
	defer cancel()
	poll := time.NewTicker(2 * time.Second)
	defer poll.Stop()
	current := func() bool {
		cfg := f.getCfg()
		return cfg.Market.Universe == universe && strings.TrimRight(cfg.Binance.WSBase, "/") == base
	}
	publish := func(q StrategyQuote) {
		if ctx.Err() == nil && current() {
			emit(q)
		}
	}
	for ctx.Err() == nil && current() {
		need := quotePlan{}
		for _, sub := range demand() {
			sub.Symbol = strings.ToUpper(sub.Symbol)
			if key := sub.stream(universe); key != "" {
				if need[key] == nil {
					need[key] = map[QuoteSubscription]bool{}
				}
				need[key][sub] = true
			}
		}
		next := make([]quotePlan, len(groups))
		for i, g := range groups {
			next[i] = quotePlan{}
			for key := range g.current {
				if subs, keep := need[key]; keep {
					next[i][key] = subs
					delete(need, key)
				}
			}
		}
		for key, subs := range need {
			var path string
			for sub := range subs {
				path = strategyPath(universe, sub.Kind)
				break
			}
			i := 0
			for i < len(next) && (groups[i].path != path || len(next[i]) >= 256) {
				i++
			}
			if i == len(next) {
				next = append(next, quotePlan{})
				child, stop := context.WithCancel(ctx)
				g := &group{path: path, updates: make(chan quotePlan, 1), stop: stop}
				groups = append(groups, g)
				workers.Go(func() {
					f.strategySocket(child, base+path, universe, g.updates, func(q StrategyQuote) {
						if child.Err() == nil {
							publish(q)
						}
					})
				})
			}
			next[i][key] = subs
		}
		live := groups[:0]
		for i, g := range groups {
			if len(next[i]) == 0 {
				g.stop()
				g.current.resetMissing(nil, publish)
				continue
			}
			if g.current.changed(next[i]) {
				g.current = next[i]
				// Do not block unrelated sockets behind a reconnect backoff.
				// A superseded update must still invalidate removed members.
				select {
				case old := <-g.updates:
					old.resetMissing(g.current, publish)
				default:
				}
				select {
				case g.updates <- g.current:
				case <-ctx.Done():
					return
				}
			}
			live = append(live, g)
		}
		groups = live
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
		}
	}
}

func (f *BinanceFeed) strategySocket(ctx context.Context, url, universe string, updates <-chan quotePlan, emit func(StrategyQuote)) {
	var want quotePlan
	select {
	case <-ctx.Done():
		return
	case want = <-updates:
	}
	delay := time.Second
	for ctx.Err() == nil {
		select {
		case want = <-updates:
		default:
		}
		child, stop := context.WithCancel(ctx)
		conn, err := f.dialWS(child, url)
		if err == nil {
			started := time.Now()
			want, err = readStrategySocket(child, conn, universe, want, updates, emit)
			if time.Since(started) > time.Minute {
				delay = time.Second
			}
			if ctx.Err() == nil {
				want.resetMissing(nil, emit)
			}
		}
		stop()
		if ctx.Err() != nil {
			return
		}
		slog.Warn("策略行情连接中断，正在重新订阅", "market", universe, "subscriptions", len(want), "err", err)
		if !waitBackoff(ctx, delay) {
			return
		}
		delay = backoffStep(delay)
	}
}

func readStrategySocket(ctx context.Context, conn *websocket.Conn, universe string, want quotePlan, updates <-chan quotePlan, emit func(StrategyQuote)) (quotePlan, error) {
	defer closeQuiet(conn)
	stopClose := context.AfterFunc(ctx, func() { closeQuiet(conn) })
	defer stopClose()
	conn.SetReadLimit(4 << 20)
	// This goroutine is the only data writer. dialWS uses WriteControl for pings.
	var id int64
	pending := map[int64]time.Time{}
	command := func(method string, from, to quotePlan) error {
		var names []string
		for key := range to {
			if _, ok := from[key]; !ok {
				names = append(names, key)
			}
		}
		if len(names) == 0 {
			return nil
		}
		slices.Sort(names)
		id++
		pending[id] = time.Now()
		if err := conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
			return err
		}
		var requestID any = id
		if universe == "spot" || universe == "margin" {
			requestID = strconv.FormatInt(id, 10)
		}
		return conn.WriteJSON(map[string]any{"method": method, "params": names, "id": requestID})
	}
	if err := command("SUBSCRIBE", nil, want); err != nil {
		return want, err
	}
	type packet struct {
		data []byte
		err  error
	}
	inbox := make(chan packet, 64)
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			_, raw, err := conn.ReadMessage()
			if err == nil {
				err = conn.SetReadDeadline(time.Now().Add(time.Minute))
			}
			select {
			case inbox <- packet{raw, err}:
			case <-done:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	check := time.NewTicker(time.Second)
	defer check.Stop()
	for {
		select {
		case <-ctx.Done():
			return want, ctx.Err()
		case now := <-check.C:
			for _, sent := range pending {
				if now.Sub(sent) > 15*time.Second {
					return want, errors.New("策略行情订阅确认超时")
				}
			}
		case next := <-updates:
			want.resetMissing(next, emit)
			if err := command("UNSUBSCRIBE", next, want); err != nil {
				return next, err
			}
			if err := command("SUBSCRIBE", want, next); err != nil {
				return next, err
			}
			want = next
		case m := <-inbox:
			if m.err != nil {
				return want, m.err
			}
			ack, err := want.consume(m.data, universe, emit)
			if err != nil {
				return want, err
			}
			delete(pending, ack)
		}
	}
}
