package strategyx

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"binance-trader/internal/model"
)

func marketBar(ts int64, price float64) model.Candle {
	return model.Candle{TS: ts, Open: 100, High: max(100, price), Low: min(100, price), Close: price, Vol: 1, QuoteVolume: price}
}

func TestSourceUsesExactClosedBar(t *testing.T) {
	def := semanticsStrategy()
	def.Timeframe = "5m"
	def.Params = map[string]float64{"floorPrice": 100}
	def.Sources = map[string]MarketSource{
		"btcUp":  {Symbol: " btcusdt ", Timeframe: "1h", Expr: "close > $floorPrice"},
		"local":  {Timeframe: "15m", Expr: "close"},
		"unused": {Timeframe: "1d", Expr: "ma(12)"},
	}
	def.Variables = map[string]string{"setup": "btcUp && local > open"}
	def.EntryRules[0].WhenExpr = "!setup"
	cs := compileSemantics(t, def)
	// Decision times are 01:55, 02:00, 02:05, 03:00 and 04:00 UTC.
	ev := NewEvaluator([]model.Candle{marketBar(6600, 100), marketBar(6900, 100), marketBar(7200, 100), marketBar(10500, 100), marketBar(14100, 100)}, nil)
	btc, eth := SeriesKey{"BTCUSDT", "1h"}, SeriesKey{"ETHUSDT", "15m"}
	m := &MarketData{Series: map[SeriesKey][]model.Candle{
		btc: {marketBar(10800, 200), marketBar(0, 99), marketBar(3600, 101)},
		eth: {marketBar(5400, 101), marketBar(6300, 102), marketBar(9900, 104), marketBar(13500, 103)},
	}}
	if got := NewEngine(cs).MarketRequestsFor([]string{"ETHUSDT", "SOLUSDT"}, m); !slices.Equal(got, []SeriesKey{btc, eth, {"SOLUSDT", "15m"}}) {
		t.Fatalf("batch requests: %+v", got)
	}
	if req := cs.MarketRequests("ethusdt", m); !slices.Equal(req, []SeriesKey{btc, eth}) || cs.UsesMarketUniverse() {
		t.Fatalf("unexpected requests: %+v", req)
	}
	if got, ok := ev.evalExpr(cs.Entry[0].Expr, 0); ok || got {
		t.Fatal("unbound source resolved")
	}
	ev.SetMarket("ethusdt", m)
	for i, expected := range []struct{ hit, valid bool }{{true, true}, {false, true}, {false, true}, {false, false}, {false, true}} {
		got, ok := ev.evalExpr(cs.Entry[0].Expr, i)
		if got != expected.hit || ok != expected.valid {
			t.Fatalf("i=%d got %v,%v, warnings=%v", i, got, ok, ev.Warnings())
		}
	}
	if m.Series[btc][0].TS != 10800 {
		t.Fatal("sorted shared input in place")
	}
	snapshot := cs.marketSnapshot(ev, 0)
	if snapshot.AsOf != 6900 || snapshot.Sources[0].Value != false || snapshot.Sources[0].ClosedAt != 3600 || snapshot.Sources[1].ClosedAt != 6300 {
		t.Fatalf("%+v", snapshot)
	}
	data, err := json.Marshal(snapshot)
	if err != nil || !strings.Contains(string(data), `"value":false`) {
		t.Fatalf("lost false source %s %v", data, err)
	}
	ev.SetMarket("ethusdt", &MarketData{})
	if hit, ok := ev.evalExpr(cs.Entry[0].Expr, 0); hit || ok {
		t.Fatal("stale source used after market switch")
	}
}

func TestMarketRunGapsDuplicatesAndHistory(t *testing.T) {
	def := semanticsStrategy()
	def.Sources = map[string]MarketSource{"strength": {Expr: "changePct(1)"}}
	def.EntryRules[0].WhenExpr = "strength > 0"
	cs := compileSemantics(t, def)
	key := SeriesKey{"A", "1m"}
	if cs.MarketHistory(key) != 2 {
		t.Fatalf("unexpected history %v", cs.MarketHistory(key))
	}
	bars := []model.Candle{marketBar(0, 99), marketBar(60, 100), marketBar(180, 101), marketBar(240, 102), marketBar(300, 103), marketBar(360, 104), marketBar(420, 105)}
	aux := append(slices.Clone(bars), marketBar(300, 55))
	ev := NewEvaluator(bars, nil)
	ev.SetMarket("A", &MarketData{Series: map[SeriesKey][]model.Candle{key: aux}})
	for i, want := range []bool{false, true, false, true, false, false, true} {
		if got, valid := ev.evalExpr(cs.Entry[0].Expr, i); got != want || valid != want {
			t.Fatalf("%d: %v %v", i, got, valid)
		}
	}
	// A future index is unknown even when the full series is already in memory.
	def.Sources["strength"] = MarketSource{Expr: "closeS()[idx+1]"}
	cs = compileSemantics(t, def)
	if got, valid := ev.evalExpr(cs.Entry[0].Expr, 0); got || valid {
		t.Fatal("future index leaked")
	}
	def.Sources["strength"] = MarketSource{Expr: "maS(5)[idx-3]"}
	if n := compileSemantics(t, def).MarketHistory(key); n != 8 {
		t.Fatalf("wanted 8 source bars got %d", n)
	}
	for _, expr := range []string{"ema(5)", "rsi(5)", "emaOn(closeS(), 5)", "macdDif(5,10,5)"} {
		def.Sources["strength"] = MarketSource{Expr: expr}
		if n := compileSemantics(t, def).MarketHistory(key); n <= 10 {
			t.Fatalf("%s repeatedly reseeded: %d", expr, n)
		}
	}
	def.Sources["strength"] = MarketSource{Expr: "first(closeS()) + idx"}
	if n := compileSemantics(t, def).MarketHistory(key); n != model.MinuteHistoryLimit {
		t.Fatalf("missing source history: %d", n)
	}
}

func TestWeeklyMarketAlignmentAndCompleteMinutes(t *testing.T) {
	const monday = 4 * 86400
	const week = 7 * 86400
	if MarketClosedAt(monday+week-1, "1w") != monday || MarketClosedAt(monday+week, "1w") != monday+week {
		t.Fatal("week must roll at Monday 00:00 UTC")
	}
	bars := make([]model.Candle, week/60)
	for i := range bars {
		bars[i] = marketBar(monday+int64(i)*60, 123)
	}
	if got := Resample(bars, "1w"); len(got) != 1 || got[0].TS != monday {
		t.Fatal("lost complete week")
	}
	def := semanticsStrategy()
	def.Sources = map[string]MarketSource{"higher": {Timeframe: "5m", Expr: "close"}}
	def.EntryRules[0].WhenExpr = "higher > 0"
	cs := compileSemantics(t, def)
	res := RunBacktest(cs, "A", bars[:7], BacktestOptions{})
	if len(res.Trades) != 1 || res.Trades[0].EntryIndex != 5 {
		t.Fatalf("lookahead or late fill: %+v", res.Trades)
	}
	res = RunBacktest(cs, "A", slices.Delete(slices.Clone(bars[:7]), 2, 3), BacktestOptions{})
	if len(res.Trades) > 0 || res.MarketSnapshot.Sources[0].Error == "" {
		t.Fatal("partial 5m bucket treated as complete")
	}
}

func TestRankByClosedColumn(t *testing.T) {
	def := semanticsStrategy()
	def.EntryRules[0].WhenExpr = "leader <= 2"
	def.Rankings = map[string]Ranking{"leader": {Timeframe: "5m", Expr: "changePct(1)"}}
	def.Filters.ExcludeSymbols = []string{"D"}
	cs := compileSemantics(t, def)
	if !cs.UsesMarketUniverse() {
		t.Fatal("lost default pool")
	}
	data := &MarketData{Universe: []string{"E", "d", "B", "a", "C", "B"}, Excluded: []string{"E"}, Series: map[SeriesKey][]model.Candle{}}
	for symbol, price := range map[string]float64{"A": 120, "B": 120, "C": 101, "D": 300, "E": 400} {
		data.Series[SeriesKey{symbol, "5m"}] = []model.Candle{marketBar(0, 100), marketBar(300, price), marketBar(600, 500-price)}
	}
	if len(cs.MarketRequests("B", data)) != 3 {
		t.Fatal("did not deduplicate and exclude members")
	}
	// 1-minute main decisions share the same 5-minute cross section. On the boundary the leader changes.
	shared := func(symbol string, idx int) (bool, bool) {
		ev := NewEvaluator([]model.Candle{marketBar(540, 1), marketBar(780, 1), marketBar(840, 1)}, nil)
		ev.SetMarket(symbol, data)
		return ev.evalExpr(cs.Entry[0].Expr, idx)
	}
	var wg sync.WaitGroup
	for j := range 24 {
		for _, symbol := range []string{"C", "B", "A"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				i := j % 3
				want := symbol != "C"
				if i == 2 {
					want = symbol != "B" // C 排第一，A 和 B 同分，A 排第二。
				}
				hit, ok := shared(symbol, i)
				if hit != want || !ok {
					t.Errorf("target %s at %d got %v,%v", symbol, i, hit, ok)
				}
			}()
		}
	}
	wg.Wait()
	ev := NewEvaluator([]model.Candle{marketBar(540, 1)}, nil)
	ev.SetMarket("B", data)
	for _, order := range []string{"desc", "asc"} {
		def.Rankings["leader"] = Ranking{Timeframe: "5m", Expr: "changePct(1)", Order: order}
		cs = compileSemantics(t, def)
		got := cs.marketSnapshot(ev, 0).Rankings[0]
		if len(got.Rows) != 3 || !slices.Equal(got.Excluded, []string{"D", "E"}) {
			t.Fatalf("%+v", got)
		}
		want := []string{"A", "B", "C"}
		if order == "asc" {
			want = []string{"C", "A", "B"}
		}
		for i, row := range got.Rows {
			if row.Symbol != want[i] || row.Rank != i+1 {
				t.Fatalf("%+v", got)
			}
		}
	}
}

func TestRankMissingAndLiquidity(t *testing.T) {
	def := semanticsStrategy()
	def.Timeframe = "1h"
	def.Scope = Scope{Type: "symbol", Symbols: []string{"A", "B", "C", "D"}}
	def.EntryRules[0].WhenExpr = "!(leader > 1)"
	def.Rankings = map[string]Ranking{"leader": {Expr: "close"}}
	floor := 200.
	def.Filters.MinQuoteVolume24h = &floor
	cs := compileSemantics(t, def)
	if cs.UsesMarketUniverse() {
		t.Fatal("fixed scope used monitor")
	}
	data := &MarketData{Universe: []string{"B"}, Series: map[SeriesKey][]model.Candle{}, QuoteVolume24h: map[string]float64{"A": 300, "B": 1, "C": 500, "D": 300}}
	for symbol, price := range map[string]float64{"A": 12, "B": 99, "C": 11} {
		key := SeriesKey{symbol, "1h"}
		for i := range 26 {
			bar := marketBar(int64(i)*3600, price)
			if symbol == "B" {
				bar.QuoteVolume = 1
			}
			data.Series[key] = append(data.Series[key], bar)
		}
	}
	key := SeriesKey{"A", "1h"}
	if cs.MarketHistory(key) != 24 || NewEngine(cs).LiveMarketHistory(key) != 1 {
		t.Fatal("volume history should only affect historical fetch")
	}
	ev := NewEvaluator(data.Series[key], nil)
	ev.SetMarket("A", data)
	if hit, ok := ev.evalExpr(cs.Entry[0].Expr, 23); hit || ok {
		t.Fatal("incomplete ranking admitted a trade")
	}
	strict := cs.marketSnapshot(ev, 23).Rankings[0]
	if strict.Error == "" || len(strict.Rows) != 0 || !slices.Equal(strict.Missing, []string{"D"}) || !slices.Equal(strict.Excluded, []string{"B"}) {
		t.Fatalf("%+v", strict)
	}
	def.Rankings["leader"] = Ranking{Expr: "close", MinMembers: 2}
	cs = compileSemantics(t, def)
	if hit, ok := ev.evalExpr(cs.Entry[0].Expr, 23); !hit || !ok || len(ev.Warnings()) == 0 {
		t.Fatalf("partial rank not available: %+v", ev.Warnings())
	}
	for _, symbol := range []string{"D", "B", "OUT"} {
		ev.SetMarket(symbol, data)
		if hit, ok := ev.evalExpr(cs.Entry[0].Expr, 23); ok || hit {
			t.Fatal("excluded target received a rank")
		}
		if group := cs.marketSnapshot(ev, 23).Rankings[0]; group.Error != "" || len(group.Rows) != 2 {
			t.Fatalf("lost valid comparison group: %+v", group)
		}
	}
	// The live quote snapshot states the exact opposite of the historical data.
	data = &MarketData{Series: data.Series, QuoteVolume24h: map[string]float64{"A": 1, "B": 9999}}
	result := RunBacktest(cs, "A", data.Series[key][23:], BacktestOptions{Market: data})
	if len(result.Trades) != 1 || result.Trades[0].EntryIndex != 1 || result.MarketSnapshot.Rankings[0].Rows[0].Symbol != "A" {
		t.Fatalf("pre-roll or historical filters lost %+v", result)
	}
	def.Rankings["leader"] = Ranking{Expr: "close", MinMembers: 3}
	cs = compileSemantics(t, def)
	ev.SetMarket("A", cs.backtestMarket("A", ev.Candles, data))
	if hit, ok := ev.evalExpr(cs.Entry[0].Expr, 23); ok || hit {
		t.Fatal("minMembers ignored")
	}
}

func TestMarketPlanValidationAndFrozenExits(t *testing.T) {
	for _, raw := range []string{
		`{"sources":{"btc":{"symbols":["BTCUSDT"],"expr":"close"}}}`,
		`{"rankings":{"leaders":{"symbol":"BTCUSDT","expr":"close"}}}`,
	} {
		var d Strategy
		if err := json.Unmarshal([]byte(raw), &d); err == nil {
			t.Fatalf("silent fallback to a different market input: %s", raw)
		}
	}
	tests := []struct {
		path   string
		change func(*Strategy)
	}{
		{"sources.", func(d *Strategy) { d.Sources["close"] = MarketSource{Expr: "close"} }},
		{"sources.", func(d *Strategy) { d.Sources[""] = MarketSource{Expr: "1"} }},
		{"sources.", func(d *Strategy) { d.Sources["a"] = MarketSource{Timeframe: "10m", Expr: "close"} }},
		{"sources.", func(d *Strategy) { d.Sources["a"] = MarketSource{Symbol: "ETH&limit=1", Expr: "close"} }},
		{"sources.", func(d *Strategy) { d.Variables = map[string]string{"a": "close"} }},
		{"sources.", func(d *Strategy) { d.Params = map[string]float64{"a": 5} }},
		{"rankings.", func(d *Strategy) { d.Rankings["a"] = Ranking{Expr: "close"} }},
		{"rankings.", func(d *Strategy) { d.Rankings["r"] = Ranking{Expr: "close > 0"} }},
		{"rankings.", func(d *Strategy) { d.Rankings["r"] = Ranking{Expr: "a"} }},
		{"rankings.", func(d *Strategy) { d.Rankings["r"] = Ranking{Expr: "close", Order: "largest"} }},
		{"rankings.", func(d *Strategy) { d.Rankings["r"] = Ranking{Expr: "close", Symbols: []string{"A", "a"}} }},
		{"scope.symbols", func(d *Strategy) {
			d.Scope = Scope{Type: "symbol", Symbols: []string{"A", "BTC/USDT"}}
			d.Rankings["r"] = Ranking{Expr: "close"}
		}},
		{"rankings.", func(d *Strategy) { d.Rankings["r"] = Ranking{Expr: "close", MinMembers: -1} }},
		{"rankings.", func(d *Strategy) { d.Rankings["r"] = Ranking{Expr: "close", Symbols: []string{"A"}, MinMembers: 2} }},
		{"entryRules", func(d *Strategy) { d.Variables = map[string]string{"v": "a"}; d.EntryRules[0].WhenExpr = "v[idx]>0" }},
		{"sources + rankings", func(d *Strategy) {
			for i := range 33 {
				d.Sources[fmt.Sprintf("src%d", i)] = MarketSource{Expr: "1"}
			}
		}},
	}
	for _, bad := range []string{"pnlPct", "scaledOut(1)", "spreadPct", "quoteVolume24h", "a", "b", "$missing"} {
		tests = append(tests, struct {
			path   string
			change func(*Strategy)
		}{"sources.", func(d *Strategy) { d.Sources["a"] = MarketSource{Expr: bad} }})
	}
	for i, tc := range tests {
		d := semanticsStrategy()
		d.Sources = map[string]MarketSource{"a": {Expr: "close"}}
		d.Rankings = map[string]Ranking{}
		tc.change(d)
		if _, err := Compile(d); err == nil || !strings.Contains(err.Error(), tc.path) {
			t.Errorf("case %d: want %q got %v", i, tc.path, err)
		}
	}
	d := semanticsStrategy()
	d.Sources = map[string]MarketSource{"entryOnly": {Symbol: "BTC", Expr: "close"}}
	d.Variables = map[string]string{"falling": "leader > 1"}
	d.Rankings = map[string]Ranking{"leader": {Expr: "close"}}
	d.EntryRules[0].WhenExpr = "entryOnly > 0"
	d.Exits.OnSignal = &Condition{Expr: "falling"}
	cs := compileSemantics(t, d)
	data := &MarketData{Universe: []string{"A", "B"}}
	if len(cs.MarketRequests("A", data)) != 3 || len(cs.ExitMarketPlan().MarketRequests("A", data)) != 2 {
		t.Fatal("wrong exit dependencies")
	}
	data.Excluded = []string{"EXIT"}
	raw, err := FreezePolicy(d, data)
	if !strings.Contains(string(raw), "monitorExcluded") {
		t.Fatal("lost exit-only exclusions")
	}
	var copy Strategy
	if err != nil || json.Unmarshal(raw, &copy) != nil || !reflect.DeepEqual(*d, copy) || !strings.Contains(string(raw), "monitorSymbols") {
		t.Fatalf("bad frozen policy %s %v", raw, err)
	}
	copy.EntryRules[0].WhenExpr = "missing"
	frozen, err := CompileFrozen(&copy)
	if err != nil || frozen.FrozenWarning == "" || !frozen.ExitMarketPlan().UsesMarketUniverse() {
		t.Fatalf("lost linked exit during migration: %v %+v", err, frozen)
	}
}
