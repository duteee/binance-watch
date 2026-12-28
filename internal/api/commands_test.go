package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/trading"
)

// Simulate a disconnect between two steps of an already accepted command.
type disconnectManager struct {
	TradeManager
	drop             context.CancelFunc
	starts, finishes int
}

func (m *disconnectManager) execute(ctx context.Context) {
	m.starts++
	m.drop()
	if ctx.Err() == nil {
		m.finishes++
	}
}

func (m *disconnectManager) CloseAll(ctx context.Context, _ string) int {
	m.execute(ctx)
	return m.finishes
}

func (m *disconnectManager) ExitPosition(ctx context.Context, _ execution.ExitRequest) (*model.Order, float64, error) {
	m.execute(ctx)
	return &model.Order{}, 0, ctx.Err()
}

func (m *disconnectManager) OpenManual(ctx context.Context, _, _, _ string, _ float64) (*model.Order, error) {
	m.execute(ctx)
	return &model.Order{}, ctx.Err()
}

func commandRequest(ctx context.Context, path, body string) *http.Request {
	req := httptest.NewRequestWithContext(ctx, "POST", path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestCommandsSurviveDisconnectOnlyAfterAcceptance(t *testing.T) {
	for path, body := range map[string]string{
		"/api/positions/close-all":     "{}",
		"/api/positions/BTCUSDT/close": `{"entryTs":"2026-01-01T00:00:00Z"}`,
		"/api/orders/manual":           `{"symbol":"BTCUSDT","side":"LONG","usdt":10,"universe":"spot"}`,
	} {
		t.Run(path, func(t *testing.T) {
			s, _, _ := newTestServer(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			m := &disconnectManager{TradeManager: s.mgr, drop: cancel}
			s.mgr = m
			post := func(ctx context.Context, want int) {
				rec := httptest.NewRecorder()
				s.Echo().ServeHTTP(rec, commandRequest(ctx, path, body))
				if rec.Code != want {
					t.Fatalf("status=%d %s", rec.Code, rec.Body.String())
				}
			}
			post(ctx, 200)
			if ctx.Err() == nil {
				t.Fatal("request did not disconnect")
			}
			post(ctx, 408)
			s.StopCommands()
			post(t.Context(), 503)
			if m.starts != 1 || m.finishes != 1 {
				t.Fatalf("%d starts, %d finishes", m.starts, m.finishes)
			}
		})
	}
}

func TestMultiMarketCommandLifetimeAndShutdown(t *testing.T) {
	cfg := config.NewOffline()
	c := cfg.Get()
	c.Execution.Mode = trading.Paper
	d, err := trading.New(func() config.Config { return c }, t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfg, market.NewEngine(), d, nil, NewHub(), &execution.DisabledBroker{})
	check := func(action string, read bool) {
		ctx, drop := context.WithCancel(t.Context())
		defer drop()
		called := false
		run := tradingCommand(s, func(_ *trading.Desk, op context.Context, q trading.P2PRequest) (any, error) {
			called = true
			drop()
			if (op.Err() != nil) != read {
				t.Fatalf("%s wrong lifetime", action)
			}
			if !read {
				if _, ok := op.Deadline(); !ok {
					t.Fatal("single command needs a deadline")
				}
			}
			return nil, nil
		})
		req := commandRequest(ctx, "/api/trading/p2p", `{"action":"`+action+`"}`)
		if err := run(s.Echo().NewContext(req, httptest.NewRecorder())); err != nil || !called {
			t.Fatal(err)
		}
	}
	check("SEARCH", true)
	check("REPRICE", false)
	if tradingReadOnly(quoteRef{}) || tradingReadOnly(trading.Ticket{}) || !tradingReadOnly(quoteRequest{}) {
		t.Fatal("incorrect read/write classification")
	}
	op, done, err := s.acceptCommand(s.Echo().NewContext(commandRequest(t.Context(), "/api/test", "{}"), httptest.NewRecorder()))
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	go func() { s.StopCommands(); close(stopped) }()
	select {
	case <-op.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("service shutdown did not cancel work")
	}
	select {
	case <-stopped:
		t.Fatal("storage released before completion")
	default:
	}
	done()
	<-stopped
}

type dropOnFillBroker struct {
	execution.DisabledBroker
	drop             context.CancelFunc
	fills, protected atomic.Int32
}

func (*dropOnFillBroker) Mode() string { return "paper" }

func (b *dropOnFillBroker) MarketOrder(ctx context.Context, _, _ string, qty, price float64) (float64, float64, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	b.fills.Add(1)
	b.drop() // 成交回报到达时，浏览器已断线。
	return price, qty, nil
}

func (b *dropOnFillBroker) PlaceTPSL(ctx context.Context, _ model.Position) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b.protected.Add(1)
	return nil
}

func TestClientDisconnectAfterFillCannotInterruptProtectionOrOtherExits(t *testing.T) {
	cfg := config.NewOffline()
	c := cfg.Get()
	c.Market.Universe = "futures"
	c.Risk.TakeProfitPct, c.Risk.StopLossPct = 8, 4
	eng := market.NewEngine()
	eng.SetUniverse([]model.SymbolMeta{{Symbol: "BTCUSDT", TickSize: .01, StepSize: .01}, {Symbol: "ETHUSDT", TickSize: .01, StepSize: .01}})
	b := new(dropOnFillBroker)
	mgr := execution.NewManager(func() config.Config { return c }, eng, b, nil, nil, nil)
	s := NewServer(cfg, eng, mgr, nil, NewHub(), b)
	defer s.StopCommands()
	post := func(path, body string) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		b.drop = cancel
		rec := httptest.NewRecorder()
		s.Echo().ServeHTTP(rec, commandRequest(ctx, path, body))
		if rec.Code != 200 || ctx.Err() == nil {
			t.Fatalf("%s %d %s", path, rec.Code, rec.Body)
		}
	}
	for _, sym := range []string{"BTCUSDT", "ETHUSDT"} {
		eng.OnTick(model.Tick{Symbol: sym, Price: 100, Bid: 100, Ask: 100, TS: time.Now()})
		post("/api/orders/manual", `{"symbol":"`+sym+`","side":"LONG","usdt":100,"universe":"futures"}`)
	}
	if b.protected.Load() != 2 || mgr.Halted() || len(mgr.Positions()) != 2 {
		t.Fatal("lost post-fill protection", mgr.RiskSnapshot())
	}
	post("/api/positions/close-all", "{}")
	if len(mgr.Positions()) != 0 || b.fills.Load() != 4 || !mgr.Halted() {
		t.Fatal("incomplete emergency close", mgr.RiskSnapshot())
	}
}
