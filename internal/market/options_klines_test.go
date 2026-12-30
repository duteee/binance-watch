package market

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

func TestOptionKlinesSeedQuantityNotPremium(t *testing.T) {
	const sym = "BTC-271231-90000-C"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		end, err := strconv.ParseInt(q.Get("endTime"), 10, 64)
		if r.URL.Path != "/eapi/v1/klines" || q.Get("symbol") != sym || q.Get("interval") != "1m" ||
			err != nil || end <= 0 || (end+1)%60000 != 0 {
			t.Errorf("unexpected options history request %s", r.URL)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		// 仅回填已收盘的两根。成交量、权利金成交额和主动买入量分别在下标 5、7 和 9。
		fmt.Fprintf(w, `[
			[%d,"1300","1300","1300","1300","0",%d,"0",0,"0","0","0"],
			[%d,"1300","1300","1300","1300","0.1000",%d,"130.0000",2,"0.04","52","0"],
			[%d,"1300","1300","1300","1300","80",%d,"104000",1,"0","0","0"]
		]`, end-119999, end-60000, end-59999, end, end+1, end+60000)
	}))
	defer srv.Close()
	cfg := config.Default()
	cfg.Market.Universe, cfg.Binance.APIBase = "options", srv.URL
	e := NewEngine()
	e.SetMonitoredUniverse([]model.SymbolMeta{{Symbol: sym}}, "options", cfg.Scanner, func(ev model.RadarEvent) {
		t.Errorf("backfill generated an event %+v", ev)
	})
	if n := NewBinanceFeed(cfg).SeedHistory(t.Context(), e, []string{sym}); n != 1 {
		t.Fatalf("seeded %d symbols", n)
	}
	bars := e.Candles(sym, 5)
	if len(bars) != 2 || bars[0].Vol != 0 || bars[1].Vol != .1 || bars[1].QuoteVolume != 130 {
		t.Fatalf("wrong option candles %+v", bars)
	}
	// 已收盘的期权量只用作基准，不能充当最新一分钟的逐笔量。
	s := e.seriesOf(sym)
	now := time.Unix(bars[1].TS+60, 0)
	base, live := s.VolumeSince(now, 2*time.Minute), s.VolumeSince(now, time.Minute)
	if base != .1 || live != 0 {
		t.Fatalf("option history leaked into live volume: baseline=%v live=%v", base, live)
	}
}

func TestOptionKlinesRejectCorruptVolumePage(t *testing.T) {
	for _, bad := range []string{"NaN", "Inf", "-1", "broken"} {
		t.Run(bad, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `[[60000,"1","1","1","1","0.1",119999,"0.1"],[120000,"1","1","1","1",%q,179999,"1"]]`, bad)
			}))
			defer srv.Close()
			cfg := config.Default()
			cfg.Market.Universe, cfg.Binance.APIBase = "options", srv.URL
			rows, err := NewBinanceFeed(cfg).Klines(t.Context(), "BTC-271231-90000-C", "1m", 2, 179999)
			if err == nil || len(rows) != 0 {
				t.Fatalf("bad volume %q entered history: %+v, %v", bad, rows, err)
			}
		})
	}
}
