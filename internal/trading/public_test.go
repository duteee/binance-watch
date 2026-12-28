package trading

import (
	"context"
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"binance-trader/internal/config"
)

// Public reads only. Construct an unsigned client even for Demo endpoint checks.
func TestPublicBooks(t *testing.T) {
	verifyBooks(t, Paper, []string{"spot", "margin", "futures", "coinm", "options"})
}
func TestPublicDemoBooks(t *testing.T) {
	verifyBooks(t, Demo, []string{"spot", "futures", "coinm", "options"})
}
func verifyBooks(t *testing.T, mode string, markets []string) {
	if os.Getenv("BT_PUBLIC_SMOKE") != "1" {
		t.Skip("opt-in public instrument and depth check")
	}
	c := config.Default()
	c.Execution.Mode = Paper
	x, err := newExchange(c)
	if err != nil {
		t.Fatal(err)
	}
	x.mode = mode
	for _, u := range markets {
		t.Run(u, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 22*time.Second)
			defer cancel()
			symbols := []string{"BTCUSDT"}
			empty, quoted := 0, 0
			if u == "coinm" {
				symbols = []string{"BTCUSD_PERP"}
			}
			if u == "options" {
				// Far out-of-the-money options can be one-sided. Try the most active contracts.
				var tickers []struct {
					Symbol                     string
					Volume, BidPrice, AskPrice json.Number
				}
				if err := x.call(ctx, u, "GET", "/eapi/v1/ticker", nil, false, &tickers); err != nil {
					t.Fatal(err)
				}
				score := func(i int) float64 {
					v := tickers[i]
					if number(v.BidPrice) > 0 && number(v.AskPrice) >= number(v.BidPrice) {
						return 1e15 + number(v.Volume)
					}
					return number(v.Volume)
				}
				sort.Slice(tickers, func(i, j int) bool { return score(i) > score(j) })
				for i := range tickers {
					if score(i) >= 1e15 {
						quoted++
					}
				}
				t.Logf("options with two-sided tickers: %d/%d", quoted, len(tickers))
				symbols = nil
				for _, v := range tickers {
					if strings.HasPrefix(v.Symbol, "BTC-") || strings.HasPrefix(v.Symbol, "ETH-") {
						symbols = append(symbols, v.Symbol)
						if len(symbols) == 5 {
							break
						}
					}
				}
			}
			for _, sym := range symbols {
				i, err := x.instrument(ctx, u, sym)
				if err != nil {
					t.Log(sym, err)
					continue
				}
				if _, err = x.depth(ctx, u, sym, i); err != nil {
					if err == errEmptyBook {
						empty++
					}
					t.Log(sym, err)
					continue
				}
				t.Logf("%s tick=%g step=%g unit=%g", sym, i.Tick, i.Step, i.Unit)
				return
			}
			if mode == Demo && u == "options" && quoted == 0 && empty > 0 && empty == len(symbols) {
				t.Skip("demo returned valid option instruments and empty books, cannot verify executable prices")
			}
			t.Fatal("no tradable two-sided book")
		})
	}
}
