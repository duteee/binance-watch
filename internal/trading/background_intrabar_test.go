package trading

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

// Deliberately leave out explicit entry and exit subscriptions. The frozen
// price protection alone must bring the original market's trade feed online.
func intrabarDesk(t *testing.T, enabled bool, mode string) (*Desk, string) {
	t.Helper()
	d, key := eventDesk(t, strategyx.Trigger{Type: "trade"}, "false")
	h := d.s.Open[key]
	var def strategyx.Strategy
	if err := json.Unmarshal(h.Position.ExitPolicy, &def); err != nil {
		t.Fatal(err)
	}
	def.Timeframe = "1m"
	def.Exits = strategyx.ExitRules{Intrabar: enabled, StopLoss: &strategyx.PriceRule{Mode: mode, Value: 2}}
	raw, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	h.Position.ExitPolicy, h.background = raw, nil
	d.s.Open[key] = h
	return d, key
}

func TestBackgroundIntrabarFrozenTradeOnly(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		d, key := intrabarDesk(t, enabled, "percent")
		p := d.s.Open[key].Position
		now := time.Now().UnixMilli() - 100
		send := func(market, kind string, ms int64) error {
			return d.StrategyEvent(t.Context(), market, strategyx.MarketEvent{Type: kind, Symbol: p.Symbol, TimeMS: ms, Price: 90})
		}
		if err := send("futures", "trade", now); err != nil {
			t.Fatal(err)
		}
		if err := send("spot", "mark", now); err != nil {
			t.Fatal(err)
		}
		if err := send("spot", "trade", now-6000); (err != nil) != enabled || len(d.s.Open) != 1 {
			t.Fatalf("stale or unrelated input closed the position: enabled=%v err=%v", enabled, err)
		}
		if err := send("spot", "trade", now+1); err != nil {
			t.Fatal(err)
		}
		if (len(d.s.Open) == 0) != enabled || (len(d.s.Recent) == 2) != enabled {
			t.Fatalf("intrabar=%v: open=%v orders=%+v", enabled, len(d.s.Open), d.s.Recent)
		}
	}
}

func TestBackgroundRetainedPriceBindsOriginalPosition(t *testing.T) {
	d, key := intrabarDesk(t, true, "percent")
	p := d.s.Open[key].Position
	// An overflow can delay an otherwise timely protective trade. Its price
	// remains usable only on the original holding, without issuing a signal.
	e := strategyx.MarketEvent{Type: "trade", Symbol: p.Symbol, TimeMS: time.Now().Add(-10 * time.Second).UnixMilli(), Price: 90}
	check := func(id string, at time.Time) error {
		return d.ProtectBackgroundTrade(t.Context(), p.Universe, id, at, e)
	}
	if check("replacement", p.EntryTS) == nil || check(p.EntryClientID, p.EntryTS.Add(time.Nanosecond)) == nil || len(d.s.Open) != 1 {
		t.Fatal("a retained price was applied to the wrong holding")
	}
	if err := check(p.EntryClientID, p.EntryTS); err != nil || len(d.s.Open) != 0 || len(d.s.Recent) != 2 {
		t.Fatalf("retained stop lost: %v %+v", err, d.s.Recent)
	}
}

func TestBackgroundRetainedPricesNeverSampleSignal(t *testing.T) {
	d, key := intrabarDesk(t, true, "percent")
	h := d.s.Open[key]
	var def strategyx.Strategy
	if err := json.Unmarshal(h.Position.ExitPolicy, &def); err != nil {
		t.Fatal(err)
	}
	def.Exits.Trigger = &strategyx.Trigger{Type: "trade", Edge: "rising"}
	def.Exits.OnSignalExpr = "price < 101"
	raw, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	h.Position.ExitPolicy = raw
	d.s.Open[key] = h
	p := h.Position
	e := strategyx.MarketEvent{Type: "trade", Symbol: p.Symbol, TimeMS: time.Now().UnixMilli() - 100, Price: 110}
	if err := d.ProtectBackgroundTrade(t.Context(), p.Universe, p.EntryClientID, p.EntryTS, e); err != nil {
		t.Fatal(err)
	}
	e.Price, e.TimeMS = 100, e.TimeMS+1
	if err := d.StrategyEvent(t.Context(), p.Universe, e); err != nil || len(d.s.Open) != 1 {
		t.Fatalf("retained price armed an ordinary signal after a gap: %v", err)
	}
}

func TestBackgroundIntrabarATRLoadsWithoutAccountReconciliation(t *testing.T) {
	d, key := intrabarDesk(t, true, "atr")
	wire := d.x.public.Transport
	var closeMS int64
	d.x.public.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/api/v3/klines" {
			return wire.RoundTrip(r)
		}
		end, err := strconv.ParseInt(r.URL.Query().Get("endTime"), 10, 64)
		if err != nil {
			return nil, err
		}
		closeMS = end + 1
		rows := make([]string, 0, 16)
		for i := int64(16); i > 0; i-- {
			rows = append(rows, fmt.Sprintf(`[%d,"100","101","99","100","1"]`, closeMS-i*60000))
		}
		return reply(200, "["+strings.Join(rows, ",")+"]")
	})
	d.pollPosition(t.Context(), key, false)
	if closeMS == 0 || len(d.s.Open) != 1 {
		t.Fatalf("did not prepare the first ATR: %v %v", closeMS, d.problems)
	}
	p := d.s.Open[key].Position
	e := strategyx.MarketEvent{Type: "trade", Symbol: p.Symbol, Price: 90, TimeMS: max(closeMS, time.Now().UnixMilli()-1000)}
	if err := d.StrategyEvent(t.Context(), p.Universe, e); err != nil || len(d.s.Open) != 0 {
		t.Fatalf("missed ATR risk exit: %v %v", err, d.problems)
	}
}

func TestBackgroundIntrabarTrailingSharesCausalExtremes(t *testing.T) {
	const ts = int64(1704067200)
	def := strategyx.Strategy{
		ID: "frozen", Name: "frozen", Timeframe: "1m",
		EntryRules: []strategyx.EntryRule{{ID: "entry", Side: strategyx.SideLong, WhenExpr: "true"}},
		Exits:      strategyx.ExitRules{Intrabar: true, Trailing: &strategyx.Trailing{ActivationPct: 5, RetracePct: 2}},
	}
	raw, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	for _, side := range []string{strategyx.SideLong, strategyx.SideShort} {
		p := model.Position{Symbol: "BTCUSDT", StrategyID: def.ID, Side: side, EntryPrice: 100, EntryTS: time.Unix(ts-120, 0), ExitPolicy: raw}
		run, near, back := 110., 109., 107.
		if side == strategyx.SideShort {
			run, near, back = 90, 91, 93
		}
		s := new(backgroundSession)
		if err := s.prepare(p); err != nil {
			t.Fatal(err)
		}
		bar := model.Candle{TS: ts, Open: 100, Close: near, High: max(run, 100), Low: min(run, 100)}
		if got := s.step(s.compiled, p, strategyx.NewEvaluator([]model.Candle{bar}, nil)); len(got) != 0 {
			t.Fatalf("early close: %+v", got)
		}
		trade := strategyx.MarketEvent{Type: "trade", TimeMS: (ts+60)*1000 + 1, Price: back}
		if got, _, _ := s.stepEvent(p, trade, false); len(got) != 1 || got[0].Reason != strategyx.ReasonTrailing {
			t.Fatalf("%s lost closed-bar extreme: %+v", side, got)
		}
		// A partially held bar cannot use its entire high/low. Only a
		// post-fill tick inside this bar may arm its trailing exit.
		p.EntryTS, bar.Close = time.Unix(ts+1, 0), back
		for _, delta := range []int64{-1, 0, 1} {
			s = new(backgroundSession)
			if err := s.prepare(p); err != nil {
				t.Fatal(err)
			}
			trade.Price, trade.TimeMS = run, (ts+60)*1000+delta
			if got, _, _ := s.stepEvent(p, trade, false); len(got) != 0 {
				t.Fatal(got)
			}
			got := s.step(s.compiled, p, strategyx.NewEvaluator([]model.Candle{bar}, nil))
			if (len(got) == 1) != (delta < 0) || len(got) > 0 && got[0].Reason != strategyx.ReasonTrailing {
				t.Fatalf("%s used wrong side of close at offset %d: %+v", side, delta, got)
			}
		}
	}
}
