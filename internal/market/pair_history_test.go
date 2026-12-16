package market

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/config"
)

func TestPairHistoryClosedBarsOnly(t *testing.T) {
	var requests atomic.Int32
	now := time.Date(2026, 12, 15, 5, 12, 30, 0, time.UTC)
	end := now.Truncate(5 * time.Minute).Unix()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != "GET" || r.Header.Get("X-MBX-APIKEY") != "" || r.URL.Query().Has("signature") {
			t.Error("unexpected signed or non-public request")
		}
		q := r.URL.Query()
		stop, _ := strconv.ParseInt(q.Get("endTime"), 10, 64)
		if stop >= end*1000 || stop%300000 != 299999 {
			t.Error("unfinished bar", stop)
		}
		switch r.URL.Path {
		case "/fapi/v1/klines", "/api/v3/klines":
			count, _ := strconv.Atoi(q.Get("limit"))
			if count != 1 || q.Get("symbol") != "TESTUSDT" || q.Get("interval") != "5m" {
				t.Errorf("unexpected request %v", q)
			}
			var result [][]any
			for i := count; i > 0; i-- {
				ts := stop + 1 - int64(i)*300000
				result = append(result, []any{ts, "1", "1.01", "0.99", "1", "123", ts + 299999, "321"})
			}
			json.NewEncoder(w).Encode(result)
		default:
			t.Error("unknown endpoint", r.URL.Path)
			http.Error(w, "bad route", 404)
		}
	}))
	defer srv.Close()
	feed := func(u string) *BinanceFeed {
		cfg := config.Default()
		cfg.Binance.APIBase = srv.URL
		cfg.Market.Universe = u
		return NewBinanceFeed(cfg)
	}
	h := PairHistory{futures: feed("futures"), spot: feed("spot")}
	value, err := h.ClosedBasis(context.Background(), "TESTUSDT", end)
	if err != nil || value != 0 {
		t.Fatal(err, value)
	}
	for _, sym := range []string{"TESTUSDT&extra=X", "", "TEST"} {
		if _, e := h.ClosedBasis(context.Background(), sym, end); e == nil {
			t.Fatal("invalid symbol")
		}
	}
	if _, e := h.ClosedBasis(context.Background(), "TESTUSDT", end+1); e == nil {
		t.Fatal("invalid deadline")
	}
	if requests.Load() != 2 {
		t.Fatal("unexpected requests", requests.Load())
	}
}
