package market

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/config"
)

const optionHistorySymbol = "BTC-270326-50000-C"

func optionHistoryFeed(t *testing.T, serve http.HandlerFunc) *BinanceFeed {
	t.Helper()
	srv := httptest.NewServer(serve)
	t.Cleanup(srv.Close)
	cfg := config.Default()
	cfg.Market.Universe, cfg.Binance.APIBase = "options", srv.URL
	return NewBinanceFeed(cfg)
}

func TestOptionTradeHistoryPublicOverlap(t *testing.T) {
	// 不同成交可共享同一毫秒，且 WS 与 REST 的合约 ID 必须精确对应。
	const payload = `[
		{"symbol":"BTC-270326-50000-C","id":2305843262698196412,"tradeId":9007199254740994,"qty":"0.24","price":"25","side":-1,"time":1700000000000},
		{"symbol":"BTC-270326-50000-C","id":2305843262698128695,"tradeId":"9007199254740993","qty":"0.01","price":"25","side":1,"time":1700000000000},
		{"symbol":"BTC-270326-50000-C","id":2305843262698196412,"tradeId":9007199254740994,"qty":0.24,"price":25,"side":-1,"time":1700000000000}
	]`
	f := optionHistoryFeed(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/eapi/v1/trades" || len(q) != 2 ||
			q.Get("symbol") != optionHistorySymbol || q.Get("limit") != "500" ||
			r.Header.Get("X-MBX-APIKEY") != "" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected public history request %s %s", r.Method, r.URL)
		}
		w.Header().Set("X-MBX-USED-WEIGHT-1M", "123")
		fmt.Fprint(w, payload)
	})
	since := time.UnixMilli(1700000000000)
	got, err := f.OptionTradeHistory(t.Context(), optionHistorySymbol, since, 9007199254740993)
	if err != nil || len(got) != 2 || got[0].ID != 9007199254740993 || got[0].Qty != .01 ||
		got[1].ID != 9007199254740994 || got[1].Qty != .24 || got[1].Price != 25 ||
		got[1].Symbol != optionHistorySymbol || !got[1].TS.Equal(since) || f.Weight().Used() != 123 {
		t.Fatalf("invalid trade history %+v, weight %d, %v", got, f.Weight().Used(), err)
	}
}

func optionHistoryRow(id, ms int64) string {
	return fmt.Sprintf(`{"symbol":%q,"tradeId":%d,"time":%d,"qty":"0.1","price":"100"}`, optionHistorySymbol, id, ms)
}

func TestOptionTradeHistoryCoverage(t *testing.T) {
	const ms = 1700000000000
	for _, tc := range []struct {
		name                 string
		first, lastID, since int64
		truncated            bool
	}{
		{"new contract", 1, 0, ms - 1, false},
		{"exact ID overlap", 15, 15, ms - 1, false},
		{"next ID contiguous", 15, 14, ms - 1, false},
		{"older than range", 15, 0, ms + 1, false},
		{"same millisecond unknown prefix", 15, 0, ms, true},
		{"short page omits known predecessor", 15, 13, ms - 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := optionHistoryFeed(t, func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, "[%s]", optionHistoryRow(tc.first, ms))
			})
			got, err := f.OptionTradeHistory(t.Context(), optionHistorySymbol, time.UnixMilli(tc.since).Add(10*time.Microsecond), tc.lastID)
			if len(got) != 1 || got[0].ID != tc.first || (err != nil) != tc.truncated || errors.Is(err, ErrOptionHistoryTruncated) != tc.truncated {
				t.Fatalf("wrong coverage: %+v, %v", got, err)
			}
		})
	}
}

func TestOptionTradeHistoryRejectsCorruption(t *testing.T) {
	const ms = 1700000000000
	row := optionHistoryRow(11, ms)
	for name, raw := range map[string]string{
		"null":                    "null",
		"empty after known trade": "[]",
		"stale":                   "[" + optionHistoryRow(9, ms) + "]",
		"missing id":              "[" + strings.Replace(row, "tradeId", "id", 1) + "]",
		"wrong contract":          "[" + strings.Replace(row, "BTC", "ETH", 1) + "]",
		"duplicate conflict":      "[" + row + "," + strings.Replace(row, "0.1", "0.2", 1) + "]",
		"skipped id":              "[" + row + "," + optionHistoryRow(13, ms) + "]",
		"reversed clock":          "[" + row + "," + optionHistoryRow(12, ms-1) + "]",
		"negative qty":            "[" + strings.Replace(row, "0.1", "-0.1", 1) + "]",
		"not finite":              "[" + strings.Replace(row, "0.1", "NaN", 1) + "]",
		"zero price":              "[" + strings.Replace(row, `"100"`, `"0"`, 1) + "]",
		"zero time":               "[" + optionHistoryRow(11, 0) + "]",
		"future":                  "[" + optionHistoryRow(11, time.Now().Add(time.Hour).UnixMilli()) + "]",
		"invalid tail":            "[" + row + ",null]",
	} {
		t.Run(name, func(t *testing.T) {
			f := optionHistoryFeed(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, raw) })
			got, err := f.OptionTradeHistory(t.Context(), optionHistorySymbol, time.UnixMilli(ms), 10)
			if err == nil || errors.Is(err, ErrOptionHistoryTruncated) || got != nil {
				t.Fatalf("invalid response accepted: %+v, %v", got, err)
			}
		})
	}
}

func TestOptionTradeHistoryRespectsBudgetAndCancellation(t *testing.T) {
	var calls atomic.Int32
	f := optionHistoryFeed(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, "[]")
	})
	query := func(ctx context.Context) error {
		_, err := f.OptionTradeHistory(ctx, optionHistorySymbol, time.Now(), 0)
		return err
	}
	if err := query(t.Context()); err != nil {
		t.Fatal("new silent contract", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := query(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal("cancel ignored", err)
	}
	f.Weight().Observe("899") // 已达非核心请求限额，不挤占核心请求
	if err := query(t.Context()); err == nil {
		t.Fatal("used core budget")
	}
	cfg := f.getCfg()
	cfg.Market.Universe = "futures"
	f.SetConfig(cfg)
	f.Weight().Observe("0")
	if err := query(t.Context()); err == nil || calls.Load() != 1 {
		t.Fatal("unexpected history request", calls.Load(), err)
	}
}

func TestOptionTradeHistoryDropsRetiredResponse(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	f := optionHistoryFeed(t, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
		case <-release:
			fmt.Fprintf(w, "[%s]", optionHistoryRow(1, 1700000000000))
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := f.OptionTradeHistory(ctx, optionHistorySymbol, time.Now(), 0)
		done <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cfg := f.getCfg()
	cfg.Market.Universe = "futures"
	f.SetConfig(cfg)
	close(release)
	if err := <-done; err == nil || errors.Is(err, ErrOptionHistoryTruncated) {
		t.Fatal("accepted a response from a retired market")
	}
}

func TestOptionTradeHistoryReturnsRetryDeadline(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusTeapot} {
		f := optionHistoryFeed(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "120")
			http.Error(w, "throttled", status)
		})
		before := time.Now()
		got, err := f.OptionTradeHistory(t.Context(), optionHistorySymbol, before, 0)
		var limit *marketRateLimit
		if got != nil || !errors.As(err, &limit) || limit.until.Before(before.Add(120*time.Second)) {
			t.Fatalf("HTTP %d lost retry deadline: %v", status, err)
		}
	}
}
