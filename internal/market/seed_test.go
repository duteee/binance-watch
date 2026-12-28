package market

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

func TestSeedHistoryFreezesMinuteBoundary(t *testing.T) {
	var calls atomic.Int32
	var cutoff atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		end, err := strconv.ParseInt(r.URL.Query().Get("endTime"), 10, 64)
		if err != nil || end <= 0 || (end+1)%60000 != 0 {
			t.Errorf("not pinned to last completed minute: %s", r.URL)
		}
		if !cutoff.CompareAndSwap(0, end) && cutoff.Load() != end {
			t.Errorf("pages use different cutoffs: %d vs %d", cutoff.Load(), end)
		}
		// Even if the upstream includes a forming candle, neither path may seed it.
		fmt.Fprintf(w, `[[%d,"1","2","1","2","1"],[%d,"2","8","2","8","9"]]`, end-59999, end+1)
	}))
	defer server.Close()
	cfg := config.Default()
	cfg.Binance.APIBase = server.URL
	cfg.Scanner.VolatilityWindowSec = 7200
	engine := NewEngine()
	engine.SetUniverse([]model.SymbolMeta{{Symbol: "BTCUSDT"}})
	NewBinanceFeed(cfg).SeedHistory(t.Context(), engine, []string{"BTCUSDT"})
	bars := engine.Candles("BTCUSDT", 5)
	if calls.Load() != 2 || len(bars) != 1 || bars[0].Close != 2 || bars[0].FromTicks || bars[0].TS*1000+59999 != cutoff.Load() {
		t.Fatalf("short and long seed results: %d calls bars=%+v", calls.Load(), bars)
	}
}
