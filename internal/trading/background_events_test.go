package trading

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

func eventDesk(t *testing.T, trigger strategyx.Trigger, expr string) (*Desk, string) {
	t.Helper()
	c := tradingConfig(t, Paper)
	c.Market.Universe = "spot"
	var px atomic.Int64
	px.Store(100)
	d := fakeDesk(t, &c, t.TempDir(), &px)
	def := &strategyx.Strategy{ID: "original", Version: 2, Name: "original", Timeframe: "1h",
		EntryRules: []strategyx.EntryRule{{ID: "buy", Side: "LONG", WhenExpr: "true"}},
		Exits:      strategyx.ExitRules{Trigger: &trigger, OnSignalExpr: expr}}
	if _, err := strategyx.Compile(def); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	in := ticket(Paper, "spot")
	if _, err := d.submit(t.Context(), in, model.Signal{StrategyID: def.ID, StrategyVersion: 2, RuleID: "buy", ExitPolicy: raw}, 0, false); err != nil {
		t.Fatal(err)
	}
	c.Market.Universe = "futures"
	h := d.s.Open[in.key()]
	h.Position.EntryTS = time.Now().Add(-2 * time.Minute)
	h.Updated = time.Now()
	h.Position.CurrentPrice = 100
	d.s.Open[in.key()] = h
	wire := d.x.public.Transport
	d.x.public.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/api/v3/klines" {
			return wire.RoundTrip(r)
		}
		q := r.URL.Query()
		if q.Get("symbol") != in.Symbol || q.Has("signature") {
			t.Errorf("wrong market source %s", r.URL)
		}
		ms, _ := strconv.ParseInt(q.Get("endTime"), 10, 64)
		width := int64(strategyx.IntervalMinutes(q.Get("interval"))) * 60000
		closePrice := 110
		if width == 60000 {
			closePrice = 90
		}
		return reply(200, fmt.Sprintf(`[[%d,"100","110","90","%d","1"]]`, ms+1-width, closePrice))
	})
	return d, in.key()
}

func TestBackgroundEventClocks(t *testing.T) {
	for _, test := range []struct {
		trigger strategyx.Trigger
		expr    string
	}{
		{strategyx.Trigger{Type: "timer", EverySec: 5}, "price > 0"},
		{strategyx.Trigger{Type: "barClose", Timeframe: "1m"}, "close < 95"},
	} {
		t.Run(test.trigger.Type, func(t *testing.T) {
			d, key := eventDesk(t, test.trigger, test.expr)
			d.pollPosition(t.Context(), key, false)
			if len(d.s.Open) != 0 || len(d.s.Recent) != 2 {
				t.Fatalf("expected frozen exit %+v %+v", d.s.Recent, d.problems)
			}
		})
	}
}

func TestBackgroundFullClosePublishesOriginalStrategy(t *testing.T) {
	d, key := eventDesk(t, strategyx.Trigger{Type: "timer", EverySec: 5}, "price > 0")
	p := d.s.Open[key].Position
	var closed []model.StrategyClose
	d.emit = func(kind string, data any) {
		switch kind {
		case "strategyPositionClosed":
			if len(d.Positions()) != 0 {
				t.Fatal("close published before the position was removed")
			}
			closed = append(closed, data.(model.StrategyClose))
		case "positionClosed":
			t.Fatal("background close was sent to the selected market")
		}
	}
	d.pollPosition(t.Context(), key, false)
	if len(closed) != 1 || closed[0].At.Before(p.EntryTS) {
		t.Fatalf("missing background close: %+v", closed)
	}
	got := closed[0].Position
	if got.Universe != "spot" || got.EntryClientID != p.EntryClientID || got.RuleID != p.RuleID ||
		got.StrategyVersion != p.StrategyVersion || string(got.ExitPolicy) != string(p.ExitPolicy) {
		t.Fatalf("wrong closed entry: %+v", got)
	}
}

func TestBackgroundFrozenWorkflowVersion(t *testing.T) {
	def := strategyx.Strategy{ID: "original", Version: 2, Name: "original", Timeframe: "1h",
		EntryRules: []strategyx.EntryRule{{ID: "buy", Side: "LONG", WhenExpr: "true"}},
		Workflow: &strategyx.Workflow{Initial: "start", States: []string{"start", "held"},
			Routes: []strategyx.WorkflowRoute{{RuleID: "buy", From: []string{"start"}, To: "held"}}}}
	for _, tc := range []struct {
		book, frozen int
		wantError    bool
	}{{1, 2, true}, {2, 2, false}, {0, 2, false}, {2, 0, false}} {
		def.Version = tc.frozen
		policy, err := strategyx.FreezePolicy(&def, nil)
		if err != nil {
			t.Fatal(err)
		}
		p := model.Position{StrategyID: def.ID, StrategyVersion: tc.book, ExitPolicy: policy}
		if err := new(backgroundSession).prepare(p); (err != nil) != tc.wantError {
			t.Fatalf("ledger version %d, frozen version %d: %v", tc.book, tc.frozen, err)
		}
	}
}

func TestBackgroundLateExitUsesFirstConfirmedBoundary(t *testing.T) {
	d, key := eventDesk(t, strategyx.Trigger{Type: "barClose", Timeframe: "1m"}, "close < 95")
	p := d.s.Open[key].Position
	s := new(backgroundSession)
	if err := s.prepare(p); err != nil {
		t.Fatal(err)
	}
	start := time.Now().Truncate(time.Minute).Unix()
	if out, err := s.clockEvents(p, 100, start*1000); err == nil || len(out) != 0 {
		t.Fatal("missing close should wait")
	}
	s.linked = &strategyx.MarketData{Series: map[strategyx.SeriesKey][]model.Candle{
		{Symbol: p.Symbol, Timeframe: "1m"}: {{TS: start - 60, Close: 90}, {TS: start, Close: 110}},
	}}
	out, err := s.clockEvents(p, 110, (start+60)*1000)
	if err != nil || len(out) != 1 || out[0].TimeMS != start*1000 || out[0].Kind != "exit" {
		t.Fatalf("lost late close: %+v %v", out, err)
	}
}

func TestBackgroundRetryOnlyUnsentExit(t *testing.T) {
	d, key := eventDesk(t, strategyx.Trigger{Type: "trade", Edge: "rising"}, "price < 95")
	p := d.s.Open[key].Position
	id := p.EntryClientID
	d.s.Pending[id] = intent{Ticket: ticket(Paper, "spot"), Order: model.Order{ClientID: id, Status: "PARTIALLY_FILLED"}}
	d.busy[id] = true
	e := strategyx.MarketEvent{Type: "trade", Symbol: p.Symbol, TimeMS: time.Now().UnixMilli() - 100, Price: 100}
	if err := d.StrategyEvent(t.Context(), "spot", e); err != nil {
		t.Fatal(err)
	}
	e.TimeMS++
	e.Price = 90
	if err := d.StrategyEvent(t.Context(), "spot", e); err == nil || len(d.s.Open) != 1 {
		t.Fatal("cannot submit while entry is being reconciled", err)
	}
	// The cancellation has now been confirmed. No new edge is required.
	delete(d.s.Pending, id)
	delete(d.busy, id)
	d.pollPosition(t.Context(), key, false)
	if len(d.s.Open) != 0 || len(d.s.Recent) != 2 {
		t.Fatalf("lost unsent exit: %+v %v", d.s.Recent, d.problems)
	}
}

func TestBackgroundTimerSpacing(t *testing.T) {
	d, key := eventDesk(t, strategyx.Trigger{Type: "timer", EverySec: 10}, "price > 0")
	p := d.s.Open[key].Position
	s := new(backgroundSession)
	if err := s.prepare(p); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	for _, tc := range []struct {
		offset int64
		want   int
	}{{0, 1}, {0, 0}, {3000, 0}, {9999, 0}, {10000, 1}} {
		out, err := s.clockEvents(p, 100, now+tc.offset)
		if err != nil || len(out) != tc.want {
			t.Fatal(tc, out, err)
		}
	}
}

func TestBackgroundTimerRestartsAfterDepthFailure(t *testing.T) {
	d, key := eventDesk(t, strategyx.Trigger{Type: "timer", EverySec: 1}, `sustained(price > 90, "30s")`)
	d.pollPosition(t.Context(), key, false)
	h := d.s.Open[key]
	wire := d.x.public.Transport
	d.x.public.Transport = transport(func(*http.Request) (*http.Response, error) {
		return reply(503, `{"msg":"depth unavailable"}`)
	})
	d.pollPosition(t.Context(), key, false)
	d.x.public.Transport = wire
	s := h.background
	if out, err := s.clockEvents(h.Position, 100, s.sampleMS+40000); err != nil || len(out) != 0 {
		t.Fatal("timer crossed missing observation", out, err)
	}
}

func TestBackgroundTimerWithoutPrimaryHistory(t *testing.T) {
	d, key := eventDesk(t, strategyx.Trigger{Type: "timer", EverySec: 10}, "price > 0")
	wire := d.x.public.Transport
	d.x.public.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/api/v3/klines" {
			return reply(200, "[]")
		}
		return wire.RoundTrip(r)
	})
	d.pollPosition(t.Context(), key, false)
	if len(d.s.Open) != 0 || len(d.s.Recent) != 2 {
		t.Fatalf("missing main bars prevented price-only timer exit: %v", d.problems)
	}
}

func TestBackgroundExecutionFailureIsNotARejectedModelInput(t *testing.T) {
	d, key := eventDesk(t, strategyx.Trigger{Type: "external", Model: "momentum"}, `feature("score") < 0.3`)
	p := d.s.Open[key].Position
	d.x.public.Transport = transport(func(*http.Request) (*http.Response, error) { return reply(400, `{"msg":"depth unavailable"}`) })
	event := strategyx.MarketEvent{Type: "external", Symbol: p.Symbol, Model: "momentum", TimeMS: time.Now().UnixMilli(), Features: map[string]float64{"score": 0}}
	err := d.ModelExitEvent(t.Context(), "spot", p.EntryClientID, event)
	var outcome interface{ Uncertain() bool }
	if !errors.As(err, &outcome) || !outcome.Uncertain() || len(d.s.Open) != 1 || d.s.Open[key].background.unsent != nil {
		t.Fatalf("unexpected outcome: %v", err)
	}
}

func TestBackgroundEventDisconnectAndIsolation(t *testing.T) {
	d, key := eventDesk(t, strategyx.Trigger{Type: "trade"}, "price < 95")
	p := d.s.Open[key].Position
	now := time.Now().UnixMilli() - 100
	send := func(u, symbol string, ms int64, price float64) {
		t.Helper()
		if err := d.StrategyEvent(t.Context(), u, strategyx.MarketEvent{Type: "trade", Symbol: symbol, TimeMS: ms, Price: price}); err != nil {
			t.Fatal(err)
		}
	}
	send("spot", p.Symbol, now, 100)
	send("futures", p.Symbol, now+1, 90)
	send("spot", "ETHUSDT", now+1, 90)
	send("spot", p.Symbol, 0, 0)
	send("spot", p.Symbol, now+2, 90)
	send("spot", p.Symbol, now+3, 100)
	send("spot", p.Symbol, now+3, 90)
	if len(d.s.Open) != 1 {
		t.Fatal("event crossed markets, gap or duplicate timestamp")
	}
	send("spot", p.Symbol, now+4, 90)
	if len(d.s.Open) != 0 || len(d.s.Recent) != 2 {
		t.Fatal("exit not delivered")
	}
}

func TestBackgroundModelExitOnly(t *testing.T) {
	d, key := eventDesk(t, strategyx.Trigger{Type: "external", Model: "momentum"}, `feature("score") < 0.3 && price > 95`)
	p := d.s.Open[key].Position
	d.pollPosition(t.Context(), key, true)
	if bars := d.BackgroundMinutes("spot", p.Symbol, p.EntryClientID); len(bars) != 1 || bars[0].Close != 90 {
		t.Fatal(bars, d.problems)
	}
	if bars := d.BackgroundMinutes("futures", p.Symbol, p.EntryClientID); len(bars) != 0 {
		t.Fatal(bars)
	}
	e := strategyx.MarketEvent{Type: "external", Symbol: p.Symbol, Model: "momentum", TimeMS: time.Now().UnixMilli(), Price: 1, Features: map[string]float64{"score": 0}}
	if err := d.StrategyEvent(t.Context(), "spot", e); err == nil {
		t.Fatal("accepted unscoped model")
	}
	if err := d.ModelExitEvent(t.Context(), "spot", "replacement", e); err == nil {
		t.Fatal("accepted wrong entry")
	}
	if err := d.ModelExitEvent(t.Context(), "spot", p.EntryClientID, e); err != nil {
		t.Fatal(err)
	}
	if len(d.s.Open) != 0 || len(d.s.Recent) != 2 {
		t.Fatal("model supplied price or no exit", d.problems)
	}
	if err := d.ModelExitEvent(t.Context(), "spot", p.EntryClientID, e); err == nil {
		t.Fatal("consumed model after exit")
	}
}
