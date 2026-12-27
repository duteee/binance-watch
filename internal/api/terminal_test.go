package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTerminalRoutes(t *testing.T) {
	srv, cfg, _ := newTestServer(t)
	srv.SetKlinesFetcher(stubKlines{})
	if err := cfg.SetUniverseRuntime("futures"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path, body string
		code               int
	}{
		{"GET", "/api/snapshot", "", 200},
		{"GET", "/api/symbols/BTCUSDT/klines?universe=spot", "", 409},
		{"GET", "/api/symbols/BTCUSDT/klines?universe=futures", "", 200},
		{"POST", "/api/backtests", `{"symbol":"BTCUSDT","universe":"spot"}`, 409},
		{"POST", "/api/orders/manual", `{"symbol":"BTCUSDT","side":"LONG","usdt":10}`, 400},
		{"POST", "/api/positions/BTCUSDT/close", `{}`, 400},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Echo().ServeHTTP(rec, req)
		if rec.Code != tc.code {
			t.Fatalf("%s returned %d, %s", tc.path, rec.Code, rec.Body.String())
		}
		if tc.path == "/api/snapshot" {
			var frame terminalFrame
			if err := json.Unmarshal(rec.Body.Bytes(), &frame); err != nil || frame.Status.Universe != "futures" || frame.Positions == nil || frame.Symbols == nil {
				t.Fatalf("invalid terminal snapshot: %s", rec.Body.String())
			}
		}
	}
}

func TestUnavailableStrategyStore(t *testing.T) {
	srv, _, _ := newTestServer(t)
	srv.SetStrategyStore(nil)
	rec := httptest.NewRecorder()
	srv.Echo().ServeHTTP(rec, httptest.NewRequest("GET", "/api/strategies", nil))
	if rec.Code != 503 || !json.Valid(rec.Body.Bytes()) {
		t.Fatalf("unexpected response %d %s", rec.Code, rec.Body.String())
	}
}
