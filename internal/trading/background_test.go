package trading

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/execution"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

func backgroundStrategy(t *testing.T) (*strategyx.CompiledStrategy, []byte) {
	t.Helper()
	frozen := []byte(`{
		"id":"orig","name":"original","timeframe":"1m",
		"position":{"reverseOnOpposite":true},
		"entryRules":[{"id":"short","side":"SHORT","whenExpr":"close == 100",
		  "confirmExpr":"close < 100","confirmWithinBars":1,
		  "stages":[{"withinBars":1,"whenExpr":"close < 100"}]}]
	}`)
	var def strategyx.Strategy
	if err := json.Unmarshal(frozen, &def); err != nil {
		t.Fatal(err)
	}
	cs, err := strategyx.CompileFrozen(&def)
	if err != nil || cs.FrozenWarning != "" {
		t.Fatalf("bad frozen policy: %v %+v", err, cs)
	}
	return cs, frozen
}

func backgroundWindow(ts int64, close float64) *strategyx.Evaluator {
	bars := make([]model.Candle, 500)
	for i := range bars {
		bars[i] = model.Candle{TS: ts - int64(499-i)*60, Open: close, High: close, Low: close, Close: close, Vol: 1}
	}
	return strategyx.NewEvaluator(bars, nil)
}

func TestBackgroundStagesRollingWindowAndExitRetry(t *testing.T) {
	c := tradingConfig(t, Paper)
	c.Market.Universe = "spot"
	var px atomic.Int64
	px.Store(100)
	d := fakeDesk(t, &c, t.TempDir(), &px)
	cs, frozen := backgroundStrategy(t)
	in, ctx := ticket(Paper, "spot"), context.Background()
	if _, err := d.submit(ctx, in, model.Signal{StrategyID: "orig", RuleID: "buy", ExitPolicy: frozen}, 0, false); err != nil {
		t.Fatal(err)
	}
	c.Market.Universe = "futures"
	h := d.s.Open[in.key()]
	ts := time.Now().Unix() - 80
	h.Position.EntryTS = time.Unix(ts-300, 0)
	h.syncBackground(c.Market.Universe)
	d.s.Open[in.key()] = h
	// A full window rolls once per minute, with the newest closed bar always at 499.
	for i, close := range []float64{100, 99} {
		for range 2 {
			got := h.background.step(cs, h.Position, backgroundWindow(ts-120+int64(i)*60, close))
			a := h.background.state.Armed
			if len(got) != 0 || a == nil || a.StageIdx != i || a.ArmedIdx != 499 || a.ExpireIdx != 500 {
				t.Fatalf("bar %d: armed=%+v events=%+v", i, a, got)
			}
		}
	}
	// The exchange now returns a shorter window. Fail the first exit by
	// withholding its order book, then poll the same closed bar again.
	wire := d.x.public.Transport
	gotBar, fail := false, true
	d.x.public.Transport = transport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/v3/klines":
			gotBar = true
			return reply(200, fmt.Sprintf(`[[%d,"98","98","98","98","1"]]`, ts*1000))
		case "/api/v3/depth":
			if gotBar && fail {
				fail = false
				return reply(400, `{"msg":"no exit book"}`)
			}
		}
		return wire.RoundTrip(r)
	})
	var activities []model.Activity
	d.emit = func(kind string, value any) {
		if kind == "activity" {
			a := value.(model.Activity)
			if a.Kind == "strategy.exit" || a.Kind == "strategy.exit_failed" {
				activities = append(activities, a)
			}
		}
	}
	d.pollPosition(ctx, in.key(), true)
	if fail || len(d.s.Open) != 1 || d.problems[in.key()] == "" || h.background.retry == nil {
		t.Fatalf("failed exit not retained: %v", d.problems)
	}
	d.pollPosition(ctx, in.key(), true)
	if len(d.s.Open) != 0 || len(d.s.Pending) != 0 || len(d.s.Recent) != 2 {
		t.Fatalf("expected only the original entry and its exit: %+v %+v", d.s.Recent, d.problems)
	}
	if len(activities) != 3 || activities[0].Kind != "strategy.exit" || activities[1].Kind != "strategy.exit_failed" ||
		activities[2].Kind != "strategy.exit" || activities[0].Key == "" || activities[2].Key != activities[0].Key {
		t.Fatalf("same-bar retry lost exit facts or changed their logical identity: %+v", activities)
	}
	for _, a := range activities {
		if a.Universe != "spot" || a.Symbol != in.Symbol || a.StrategyID != "orig" || a.Action != "CLOSE" {
			t.Fatalf("wrong background strategy attribution: %+v", a)
		}
	}
}

func TestBackgroundResetsOnGapReplacementAndForeground(t *testing.T) {
	cs, frozen := backgroundStrategy(t)
	const ts = 1700000000
	h := holding{Position: model.Position{
		Symbol: "BTCUSDT", Universe: "spot", StrategyID: "orig", Side: "LONG",
		EntryClientID: "initial", EntryTS: time.Unix(ts-120, 0), EntryPrice: 100, ExitPolicy: frozen,
	}}
	h.syncBackground("futures")
	original := h.background
	original.step(cs, h.Position, backgroundWindow(ts, 100))
	if got := original.step(cs, h.Position, backgroundWindow(ts+120, 99)); len(got) != 0 || original.state.Armed != nil {
		t.Fatalf("observations survived gap: %+v %+v", got, original.state.Armed)
	}
	original.step(cs, h.Position, backgroundWindow(ts+180, 100))
	h.Position.EntryClientID = "replacement"
	h.syncBackground("futures")
	if h.background == original || h.background.state != nil {
		t.Fatal("new entry inherited old observation")
	}
	h.syncBackground("spot")
	if h.background != nil {
		t.Fatal("foreground still owns a background session")
	}
}

func TestBackgroundSameBarUsesConfirmedFills(t *testing.T) {
	cs, _ := backgroundStrategy(t)
	def := *cs.Def
	def.Exits = strategyx.ExitRules{
		ScaleOut:     []strategyx.ScaleOut{{AtPct: 1, Fraction: .5}},
		OnSignalExpr: "scaledOut(1) && barsHeld == 3",
	}
	cs, err := strategyx.Compile(&def)
	if err != nil {
		t.Fatal(err)
	}
	const ts = 1700000000
	p := model.Position{Symbol: "BTCUSDT", Side: "LONG", EntryTS: time.Unix(ts-120, 0), EntryPrice: 100}
	var s backgroundSession
	for range 2 {
		if got := s.step(cs, p, backgroundWindow(ts, 102)); len(got) != 1 || got[0].Kind != "scaleOut" {
			t.Fatalf("missing retry of unfilled scale-out: %+v", got)
		}
	}
	p.ScaleOutSteps = []int{1}
	if got := s.step(cs, p, backgroundWindow(ts, 102)); len(got) != 1 || got[0].Reason != strategyx.ReasonSignalExit {
		t.Fatalf("hard exit did not see fill: %+v", got)
	}
}

func TestBackgroundExitMetricsDistinguishMissingFromZero(t *testing.T) {
	c := tradingConfig(t, Paper)
	d := fakeDesk(t, &c, t.TempDir(), &atomic.Int64{})
	p := model.Position{Symbol: "BTCUSDT", Universe: "spot", ExitPolicy: []byte("spreadPct quoteVolume24h change24hPct")}
	body := `{"symbol":"BTCUSDT"}`
	d.x.public.Transport = transport(func(r *http.Request) (*http.Response, error) { return reply(200, body) })
	if got, err := d.x.exitMetrics(context.Background(), p, instrument{}, book{}); err == nil || len(got) != 0 {
		t.Fatalf("invalid metrics: got %v, err %v", got, err)
	}
	body = `{"symbol":"BTCUSDT","quoteVolume":"0","priceChangePercent":"0"}`
	b := book{asks: []level{{price: 100}}, bids: []level{{price: 100}}}
	if got, err := d.x.exitMetrics(context.Background(), p, instrument{}, b); err != nil || len(got) != 3 {
		t.Fatalf("real zero lost: got %v, err %v", got, err)
	}
}

func TestBackgroundLegacyPolicyKeepsStopLossAfterMarketSwitch(t *testing.T) {
	c := tradingConfig(t, Paper)
	c.Market.Universe = "spot"
	var px atomic.Int64
	px.Store(100)
	d := fakeDesk(t, &c, t.TempDir(), &px)
	frozen := []byte(`{"id":"legacy","name":"legacy","timeframe":"1m",
		"entryRules":[{"side":"LONG","whenExpr":"true"}],
		"exits":{"stopLoss":{"mode":"percent","value":5}}}`)
	in, ctx := ticket(Paper, "spot"), context.Background()
	if _, err := d.submit(ctx, in, model.Signal{StrategyID: "legacy", ExitPolicy: frozen}, 0, false); err != nil {
		t.Fatal(err)
	}
	h := d.s.Open[in.key()]
	h.Position.EntryTS = time.Now().Add(-5 * time.Minute)
	d.s.Open[in.key()] = h
	wire := d.x.public.Transport
	d.x.public.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/api/v3/klines" {
			return reply(200, fmt.Sprintf(`[[%d,"100","100","90","%d","1"]]`, time.Now().Add(-80*time.Second).UnixMilli(), px.Load()))
		}
		return wire.RoundTrip(r)
	})
	switchTo := func(universe string) {
		if err := d.WithRoutingChange(func() (execution.Broker, error) {
			c.Market.Universe = universe
			return nil, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	switchTo("futures")
	d.pollPosition(ctx, in.key(), true)
	if d.problems[in.key()] == "" || d.s.Open[in.key()].background == nil {
		t.Fatal("missing warning or background session for legacy policy")
	}
	switchTo("spot")
	if d.s.Open[in.key()].background != nil {
		t.Fatal("switching to foreground retained the background observation")
	}
	switchTo("futures")
	px.Store(90)
	d.pollPosition(ctx, in.key(), true)
	if len(d.s.Open) != 0 || len(d.s.Pending) != 0 {
		t.Fatalf("legacy stop loss was blocked: %+v", d.problems)
	}
}
