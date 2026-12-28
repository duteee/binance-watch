package api

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"binance-trader/internal/strategyx"
	"binance-trader/internal/universehistory"
)

type membershipEdges func(string) (int64, int64, error)

func (f membershipEdges) Info(universe string) (int64, int64, error) { return f(universe) }
func (membershipEdges) Range(string, int64, int64) ([]strategyx.PoolSnapshot, error) {
	panic("范围提示不应载入整段成分历史")
}

func TestBacktestMembershipInfo(t *testing.T) {
	s, cfg, _ := newTestServer(t)
	if err := cfg.SetUniverseRuntime("spot"); err != nil {
		t.Fatal(err)
	}
	get := func(query string, code int) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		s.Echo().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/backtests/membership"+query, nil))
		if rec.Code != code || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("response %d headers=%v: %s", rec.Code, rec.Header(), rec.Body)
		}
		return rec
	}
	check := func(query string, enabled, available bool, first, last int64) {
		t.Helper()
		rec := get(query, http.StatusOK)
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		want := map[string]any{"universe": "spot", "enabled": enabled, "available": available, "firstAt": float64(first), "lastAt": float64(last)}
		if !maps.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	// 尚未注入行情源或归档时也能查询，空档与关闭录制分开表示。
	check("", false, false, 0, 0)
	get("?universe=futures", http.StatusConflict)
	store := universehistory.New(t.TempDir())
	t.Cleanup(store.Close)
	s.SetPoolHistory(store)
	check("?universe=spot", true, false, 0, 0)
	calls := 0
	s.SetPoolHistory(membershipEdges(func(market string) (int64, int64, error) {
		calls++
		if market != "spot" {
			t.Fatalf("unexpected market %q", market)
		}
		return historyMonday, historyMonday + 3601, nil
	}))
	check("", true, true, historyMonday, historyMonday+3601)
	check("?universe=spot", true, true, historyMonday, historyMonday+3601)
	get("?universe=futures", http.StatusConflict)
	if calls != 2 {
		t.Fatalf("unexpected reads: %d", calls)
	}

	s.SetPoolHistory(membershipEdges(func(string) (int64, int64, error) { return 0, 0, errors.New("private-archive-path") }))
	if got := get("", http.StatusInternalServerError); strings.Contains(got.Body.String(), "private-archive-path") {
		t.Errorf("archive path exposed in response: %s", got.Body)
	}

	s.SetPoolHistory(membershipEdges(func(string) (int64, int64, error) {
		if err := cfg.SetUniverseRuntime("futures"); err != nil {
			t.Fatal(err)
		}
		return historyMonday, historyMonday, nil
	}))
	get("?universe=spot", http.StatusConflict)
}
