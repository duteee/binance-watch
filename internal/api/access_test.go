package api

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/market"
	"binance-trader/internal/store"
)

func TestOfflineControlAndRetiredRoutes(t *testing.T) {
	cfg := config.NewOffline()
	eng := market.NewEngine()
	st, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	b := &execution.DisabledBroker{}
	m := execution.NewManager(cfg.Get, eng, b, st, nil, nil)
	s := NewServer(cfg, eng, m, st, NewHub(), b)
	s.Echo().Use(ControlAccess("demo-token", true))
	run := func(method, path, body, auth, origin, addr string, code int) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if auth != "" {
			r.Header.Set("Authorization", "Bearer "+auth)
		}
		r.Header.Set("Origin", origin)
		r.RemoteAddr = addr + ":32000"
		w := httptest.NewRecorder()
		s.Echo().ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s %s expected %d got %d %.200s", method, path, code, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	const local = "127.0.0.1"
	const path = "/api/killswitch"
	const valid = "demo-token"
	const halt = `{"halted":true}`
	run("GET", "/api/risk", "", "", "", "192.0.2.1", 403)
	run("GET", "/api/risk", "", "", "", local, 200)
	run("GET", "/api/backtests/jobs", "", "", "", local, 403)
	run("GET", "/api/backtests/jobs", "", valid, "", local, 200)
	run("POST", path, halt, "", "", local, 403)
	run("POST", path, halt, valid, "http://other.example", local, 403)
	run("POST", path, halt, valid, "http://example.com", local, 200)
	run("POST", path, "{}", valid, "", local, 400)
	if !m.Halted() {
		t.Fatal("missing command cleared halt")
	}
	run("POST", path, `{"halted":false}`, valid, "", local, 200)
	if m.Halted() {
		t.Fatal("resume rejected")
	}
	run("POST", "/api/pairs/drill", `{"scenario":"normal"}`, "", "", local, 403)
	run("POST", "/api/pairs/drill", `{"scenario":"borrow"}`, valid, "", local, 422)
	out := run("POST", "/api/pairs/drill", `{"scenario":"unknown-perp"}`, valid, "", local, 200)
	if !strings.Contains(out, `"verified":true`) {
		t.Fatal("unverified drill")
	}
	if body := run("GET", "/api/pairs/worker", "", "", "", local, 200); !strings.Contains(body, `"enabled":false`) {
		t.Fatal("unexpected worker")
	}
	run("POST", "/api/pairs/command", `{"action":"resume","confirm":"live-resume"}`, valid, "", local, 409)
	run("POST", "/api/risk/review", `{"action":"ack"}`, valid, "", local, 400)
	run("POST", "/api/risk/review", `{"action":"ack","confirm":"account-ack"}`, valid, "", local, 409)
	run("GET", "/api/pairs/validation", "", valid, "", local, 404)
	for _, retired := range []string{"E", "F", "EF"} {
		run("POST", "/api/pairs/replay", `{"source":"nov14","policy":{"strategies":"`+retired+`"}}`, valid, "", local, 404)
	}
	if len(m.Positions()) != 0 || len(st.LoadRecentOrders(0)) != 0 || m.Equity() != cfg.Get().Risk.CapitalUSDT {
		t.Fatal("simulation escaped into real ledger")
	}
}

type testBalance struct {
	execution.DisabledBroker
	err error
}

func (b testBalance) Mode() string                                 { return "live" }
func (b testBalance) BalanceUSDT(context.Context) (float64, error) { return 0, b.err }
func TestUnknownAndZeroBalancesAreDistinct(t *testing.T) {
	cache := balanceCache{}
	fallback := func() float64 { t.Fatal("shadow fallback for live account"); return 1000 }
	if v, s := cache.balance(context.Background(), &testBalance{err: errors.New("offline")}, fallback); s != "unknown" || v != 0 {
		t.Fatal(v, s)
	}
	cache.reset()
	if v, s := cache.balance(context.Background(), &testBalance{}, fallback); s != "exchange_available" || v != 0 {
		t.Fatal(v, s)
	}
}
