package market

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"binance-trader/internal/config"
)

func TestCoinMAmountFromContractSize(t *testing.T) {
	var refreshed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dapi/v1/exchangeInfo":
			if refreshed.Load() {
				fmt.Fprint(w, `{"symbols":[{"symbol":"BTCUSD_PERP"}]}`)
				return
			}
			fmt.Fprint(w, `{"symbols":[
				{"symbol":"BTCUSD_PERP","contractSize":100,"contractType":"PERPETUAL"},
				{"symbol":"ETHUSD_PERP","contractSize":"10"},
				{"symbol":"XUSD_PERP","contractSize":0},
				{"symbol":"YUSD_PERP","contractSize":"bad"},
				{"symbol":"ZUSD_PERP","contractSize":10},
				{"symbol":"OLDUSD","contractSize":25}
			]}`)
		case "/dapi/v1/ticker/24hr":
			fmt.Fprint(w, `[
				{"symbol":"BTCUSD_PERP","volume":"11","quoteVolume":"0.025","priceChangePercent":"0"},
				{"symbol":"ETHUSD_PERP","volume":0},
				{"symbol":"XUSD_PERP","volume":"7"},
				{"symbol":"YUSD_PERP","volume":"5"},
				{"symbol":"ZUSD_PERP","quoteVolume":"111"}
			]`)
		case "/dapi/v1/klines":
			fmt.Fprint(w, `[[100000,"100","105","91","102","11",159999,"0.025"]]`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := config.Default()
	cfg.Market.Universe, cfg.Binance.APIBase = "coinm", srv.URL
	f := NewBinanceFeed(cfg)
	ctx := context.Background()
	checkBar := func(symbol string, want float64) {
		t.Helper()
		bars, err := f.Klines(ctx, symbol, "1m", 1, 0)
		if err != nil || len(bars) != 1 || bars[0].Vol != 11 || bars[0].QuoteVolume != want {
			t.Fatalf("%s: expected 11 contracts and amount %g, got %+v err=%v", symbol, want, bars, err)
		}
	}
	checkBar("BTCUSD_PERP", 0) // 尚未发现面值
	metas, err := f.DiscoverAll(ctx)
	if err != nil || len(metas) != 6 {
		t.Fatal(metas, err)
	}
	if metas[0].ContractType != "PERPETUAL" {
		t.Fatal("contract type lost before funding eligibility check")
	}
	for i, m := range metas {
		if m.HasQuoteVolume24h != (i < 2) || m.QuoteVolume24h != []float64{1100, 0, 0, 0, 0, 0}[i] {
			t.Errorf("ticker amount: %+v", m)
		}
	}
	if !metas[0].HasChange24h || metas[0].PriceChange24h != 0 {
		t.Fatal("real zero change lost")
	}
	checkBar("BTCUSD_PERP", 1100)
	checkBar("ETHUSD_PERP", 110)
	checkBar("XUSD_PERP", 0)
	checkBar("YUSD_PERP", 0)
	checkBar("OLDUSD", 275) // 没有当前 ticker 的标的仍可根据交易规则计算历史成交额
	refreshed.Store(true)
	metas, err = f.DiscoverAll(ctx)
	if err != nil || len(metas) != 1 || metas[0].HasQuoteVolume24h {
		t.Fatal(metas, err)
	}
	checkBar("BTCUSD_PERP", 0)
	checkBar("ETHUSD_PERP", 0)
}

func TestLinearAmountUsesQuoteColumn(t *testing.T) {
	rows := [][]any{{100000.0, "100", "105", "91", "102", "11", 159999.0, "1100.5"}}
	bars := ParseKlineRows(rows)
	if len(bars) != 1 || bars[0].QuoteVolume != 1100.5 || bars[0].Vol != 11 {
		t.Fatalf("linear candle changed: %+v", bars)
	}
}
