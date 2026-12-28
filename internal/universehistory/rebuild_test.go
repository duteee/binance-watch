package universehistory

import (
	"context"
	"errors"
	"math"
	"slices"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

func volumeBars(count int, start, step int64, amount float64) []model.Candle {
	out := make([]model.Candle, count)
	for i := range out {
		out[i] = model.Candle{TS: start + int64(i)*step, Open: 1, High: 2, Low: 1, Close: 2, Vol: 1, QuoteVolume: amount}
	}
	return out
}

func TestRebuildUsesOnlyVisible24HoursAndScannerRules(t *testing.T) {
	cfg := config.Config{Market: config.MarketConfig{Universe: "spot", MaxSymbols: 1, MinQuoteVolume24h: 20, MaxQuoteVolume24h: 100, ExcludeStable: true, ExcludeSymbols: []string{"SOL"}}}
	bars := map[string][]model.Candle{
		"BTCUSDT":    volumeBars(30, 0, 3600, 1),
		"ethusdt":    volumeBars(30, 0, 3600, 1),
		"SOLUSDT":    volumeBars(30, 0, 3600, 3),
		"DOGEUPUSDT": volumeBars(30, 0, 3600, 3),
		"USDCUSDT":   volumeBars(30, 0, 3600, 3),
		"LINKUSDC":   volumeBars(30, 0, 3600, 3),
		"BTCBRL":     volumeBars(30, 0, 3600, 3),
	}
	// The 24th hourly close is tied. One hour later ETH takes the lead, then exceeds the maximum.
	bars["ethusdt"][24].QuoteVolume = 3
	bars["ethusdt"][25].QuoteVolume = 100
	bars["BTCUSDT"][27].QuoteVolume = 100
	bars["BTCUSDT"][29].QuoteVolume = 10000
	slices.Reverse(bars["ethusdt"])
	const first = 24 * 3600
	got, err := Rebuild(t.Context(), cfg, "1h", first-10, first+5*3600-1, bars)
	if err != nil || len(got) != 4 {
		t.Fatalf("rows=%+v err=%v", got, err)
	}
	want := []strategyx.PoolSnapshot{
		{At: first, Until: first + 3600, Symbols: []string{"BTCUSDT"}},
		{At: first + 3600, Until: first + 7200, Symbols: []string{"ETHUSDT"}},
		{At: first + 7200, Until: first + 14400, Symbols: []string{"BTCUSDT"}},
		{At: first + 14400, Until: first + 18000, Symbols: []string{}},
	}
	for i, row := range got {
		if row.At != want[i].At || row.Until != want[i].Until || row.Unknown || !slices.Equal(row.Symbols, want[i].Symbols) {
			t.Fatalf("row %d: %+v", i, row)
		}
	}
	if bars["ethusdt"][0].TS == 0 {
		t.Fatal("mutated provided input")
	}
	cfg.Market.IncludeSymbols = []string{"eth", "SOL", "BTC"}
	got, err = Rebuild(t.Context(), cfg, "1h", first, first+5*3600, bars)
	if err != nil || len(got) != 1 || !slices.Equal(got[0].Symbols, []string{"BTCUSDT", "ETHUSDT"}) {
		t.Fatalf("include vs exclude: %+v %v", got, err)
	}
}

func TestRebuildMissingAndSampledRowsBlockWholePool(t *testing.T) {
	cfg := config.Config{Market: config.MarketConfig{Universe: "futures", MaxSymbols: 1}}
	const first = 24 * 3600
	for _, bad := range []string{"missing", "ticker", "duplicate", "invalid", "zeroWithTrades"} {
		t.Run(bad, func(t *testing.T) {
			eth := volumeBars(51, 0, 3600, 3)
			switch bad {
			case "missing":
				eth = slices.Delete(eth, 24, 25)
			case "ticker":
				eth[24].FromTicks = true
			case "duplicate":
				eth = append(eth, eth[24])
			case "invalid":
				eth[24].QuoteVolume = math.NaN()
			case "zeroWithTrades":
				eth[24].QuoteVolume = 0
			}
			bars := map[string][]model.Candle{"ETHUSDT": eth, "BTCUSDT": volumeBars(51, 0, 3600, 1)}
			rows, err := Rebuild(t.Context(), cfg, "1h", first, first+27*3600, bars)
			if err != nil || len(rows) != 3 || rows[0].Unknown || !rows[1].Unknown || rows[2].Unknown || rows[1].At != first+3600 || rows[2].At != first+25*3600 || !slices.Equal(rows[2].Symbols, []string{"ETHUSDT"}) {
				t.Fatalf("%+v err=%v", rows, err)
			}
		})
	}
	noData, err := Rebuild(t.Context(), cfg, "1h", first, first+3600, map[string][]model.Candle{"MISSING": nil, "BTCUSDT": volumeBars(25, 0, 3600, 1)})
	if err != nil || len(noData) != 1 || !noData[0].Unknown {
		t.Fatal("missing candidate silently dropped", err, noData)
	}
}

func TestRebuildDailyWindowOnWeeklyClock(t *testing.T) {
	cfg := config.Config{Market: config.MarketConfig{Universe: "coinm", MinQuoteVolume24h: 50, IncludeSymbols: []string{"BNB"}}}
	day := int64(86400)
	bars := map[string][]model.Candle{"BNBUSD_PERP": volumeBars(12, 0, day, 2), "BTCUSD_270101": volumeBars(12, 0, day, 4)}
	rows, err := Rebuild(t.Context(), cfg, "1w", 4*day, 11*day, bars)
	if err != nil || len(rows) != 1 || rows[0].Unknown || rows[0].At != 4*day || rows[0].Until != 11*day+1 || !slices.Equal(rows[0].Symbols, []string{"BNBUSD_PERP"}) {
		t.Fatal(rows, err)
	}
	cfg.Market = config.MarketConfig{Universe: "options", IncludeSymbols: []string{"BTC"}}
	rows, err = Rebuild(t.Context(), cfg, "1d", day, day, map[string][]model.Candle{"BTC-301231-100-C": volumeBars(1, 0, day, 3)})
	if err != nil || len(rows) != 1 || !slices.Equal(rows[0].Symbols, []string{"BTC-301231-100-C"}) {
		t.Fatal(rows, err)
	}
}

func TestRebuildBoundsAndCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cfg := config.Config{Market: config.MarketConfig{Universe: "spot"}}
	series := map[string][]model.Candle{"A": {}}
	if _, err := Rebuild(ctx, cfg, "1m", 60, 120, series); !errors.Is(err, context.Canceled) {
		t.Fatal("cancel ignored", err)
	}
	if _, err := Rebuild(t.Context(), cfg, "1m", 60, 60+60*15000, series); err == nil {
		t.Fatal("too many decisions")
	}
	if _, err := Rebuild(t.Context(), cfg, "1m", 60, 120, map[string][]model.Candle{"A": {}, "a": {}}); err == nil {
		t.Fatal("duplicate candidate")
	}
	if _, err := Rebuild(t.Context(), cfg, "2m", 60, 120, series); err == nil {
		t.Fatal("unsupported timeframe")
	}
}
