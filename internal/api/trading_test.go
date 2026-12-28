package api

import (
	"net/http/httptest"
	"strings"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/market"
	"binance-trader/internal/trading"
)

func TestTradingEnvironmentAndControl(t *testing.T) {
	cfg := config.NewOffline()
	c := cfg.Get()
	c.Execution.Mode = trading.Paper
	desk, err := trading.New(func() config.Config { return c }, t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfg, market.NewEngine(), desk, nil, NewHub(), &execution.DisabledBroker{})
	s.Echo().Use(ControlAccess("test-control", true))
	run := func(path, body string, authorized bool, want int) string {
		t.Helper()
		method := "POST"
		if body == "" {
			method = "GET"
		}
		req := httptest.NewRequest(method, "/api/"+path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Content-Type", "application/json")
		if authorized {
			req.Header.Set("Authorization", "Bearer test-control")
		}
		rec := httptest.NewRecorder()
		s.Echo().ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s expected %d, got %d %s", path, want, rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	if !strings.Contains(run("trading", "", false, 200), `"mode":"paper"`) {
		t.Error("missing environment")
	}
	if !strings.Contains(run("status", "", false, 200), `"execMode":"paper"`) {
		t.Error("disabled broker hid paper state")
	}
	for _, path := range []string{"orders", "query", "reconcile", "cancel", "convert/quote", "convert/accept", "leverage", "p2p"} {
		run("trading/"+path, `{"mode":"live"}`, false, 403)
		run("trading/"+path, `{"mode":"live"}`, true, 409)
		run("trading/"+path, `{"mode":"paper","rogue":"x"}`, true, 400)
	}
	run("positions/close-all", `{"mode":"live"}`, true, 409)
	if desk.Halted() {
		t.Fatal("wrong environment changed state")
	}
	run("positions/close-all", `{"mode":"paper"}`, true, 200)
	run("killswitch", `{"halted":false,"mode":"demo"}`, true, 409)
	if !desk.Halted() {
		t.Fatal("stale page resumed trading")
	}
	run("killswitch", `{"halted":false,"mode":"paper"}`, true, 200)
	if desk.Halted() {
		t.Fatal("did not resume")
	}
}
