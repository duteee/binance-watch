package market

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

func TestCapacityUsesBothClosedMinuteSeries(t *testing.T) {
	const end int64 = 1794614700
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "GET" || q.Get("interval") != "1m" || q.Get("symbol") != "BARDUSDT" || q.Get("limit") != "15" || q.Get("endTime") != fmt.Sprint(end*1000-1) || q.Has("signature") {
			t.Error("unsafe request", q)
		}
		var a [][]any
		add := 0
		if r.URL.Path == "/fapi/v1/klines" {
			add = 10
		} else if r.URL.Path != "/api/v3/klines" {
			t.Error(r.URL.Path)
		}
		for i := 15; i > 0; i-- {
			ts := (end - int64(i)*60) * 1000
			a = append(a, []any{ts, "1", "1", "1", "1", "50", ts + 59999, fmt.Sprint(add + i)})
		}
		json.NewEncoder(w).Encode(a)
	}))
	defer srv.Close()
	feed := func(u string) *BinanceFeed {
		c := config.Default()
		c.Market.Universe = u
		c.Binance.APIBase = srv.URL
		return NewBinanceFeed(c)
	}
	h := PairHistory{spot: feed("spot"), futures: feed("futures")}
	cap, err := h.CapacityAt(context.Background(), "BARDUSDT", end)
	if err != nil || cap.End != end || cap.Perp != 13.8 || cap.Spot != 3.8 {
		t.Fatal(cap, err)
	}
	if _, err = h.CapacityAt(context.Background(), "BARDUSDT", end+1); err == nil {
		t.Fatal("unaligned close")
	}
}
func TestBadMinutesAndZeros(t *testing.T) {
	const end int64 = 1794614700
	r := make([]model.Candle, 15)
	for i := range r {
		r[i] = model.Candle{TS: end - int64(15-i)*60, QuoteVolume: 1000}
	}
	for i := 0; i < 4; i++ {
		r[i].QuoteVolume = 0
	}
	if q, e := q20(r, end); q != 0 || e != nil {
		t.Fatal(q, e)
	}
	if _, e := q20(r[1:], end); e == nil {
		t.Fatal("gap")
	}
	r[14].TS = end
	if _, e := q20(r, end); e == nil {
		t.Fatal("unclosed minute")
	}
	r[14].TS -= 60
	for _, v := range []float64{-1, math.NaN(), math.Inf(1)} {
		r[4].QuoteVolume = v
		if _, e := q20(r, end); e == nil {
			t.Fatal("invalid quote")
		}
	}
}
