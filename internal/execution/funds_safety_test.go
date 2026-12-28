package execution

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
)

func TestLegacyNonpositiveDayStartCannotRecoverAsNewCapital(t *testing.T) {
	_, st, market := executionDB(t)
	if err := st.SaveState(model.RuntimeState{Cash: 100, DayStart: -1, RealizedDay: todayKey()}); err != nil {
		t.Fatal(err)
	}
	m := NewManager(config.Default, market, &DisabledBroker{}, st, nil, nil)
	if r := m.RiskSnapshot(); r.DayStart != -1 || r.Locks["daily"] == "" || r.CanResume {
		t.Fatal(r)
	}
}

func TestLegacyControlFailureRetainsLocks(t *testing.T) {
	for _, reset := range []bool{false, true} {
		db, st, market := executionDB(t)
		m := NewManager(config.Default, market, &DisabledBroker{}, st, nil, nil)
		m.locks["manual"] = "pause"
		if reset {
			m.peak *= 2
			m.locks["drawdown"] = "drawdown"
		}
		peak := m.peak
		if _, err := db.SQL().Exec("CREATE TRIGGER fail_control BEFORE INSERT ON snapshots BEGIN SELECT RAISE(ABORT,'offline'); END"); err != nil {
			t.Fatal(err)
		}
		var err error
		if reset {
			err = m.ResetDrawdown()
		} else {
			err = m.Resume("test")
		}
		if err == nil || m.locks["storage"] == "" || m.locks["manual"] == "" || reset && (m.peak != peak || m.locks["drawdown"] == "") {
			t.Fatal("failed control changed state", m.RiskSnapshot(), err)
		}
	}
}

func TestLegacySignedProxyRequiresExplicitScope(t *testing.T) {
	t.Setenv("BT_EXEC_MODE", "live")
	t.Setenv("BT_UNIVERSE", "futures")
	t.Setenv("BT_API_BASE", "")
	t.Setenv("socks5_proxy", "127.0.0.1:1080")
	t.Setenv("no_proxy", ".corp.example")
	t.Setenv("BINANCE_API_KEY", "fixture")
	t.Setenv("BINANCE_API_SECRET", "fixture")
	for _, scope := range []string{"", "all"} {
		t.Setenv("BT_PROXY_SCOPE", scope)
		m, err := config.Load("")
		if err != nil {
			t.Fatal(err)
		}
		c := m.Get()
		c.Binance.LiveTrading = true
		b := NewBinanceBroker(c)
		if b.Enabled() != (scope == "all") {
			t.Fatalf("unexpected broker state for scope %q", scope)
		}
		if b.Enabled() {
			req, _ := http.NewRequest("GET", c.Binance.APIBase, nil)
			u, err := b.client.Transport.(*http.Transport).Proxy(req)
			if err != nil || u == nil || u.String() != "socks5://127.0.0.1:1080" {
				t.Fatalf("legacy signed proxy: %v, %v", u, err)
			}
		}
	}
}

func TestLegacySignedTargetAndAutoOptIn(t *testing.T) {
	c := config.Default()
	c.Execution.Mode, c.Binance.LiveTrading = "live", true
	t.Setenv(c.Binance.APIKeyEnv, "fixture")
	t.Setenv(c.Binance.APISecretEnv, "fixture")
	t.Setenv("BT_AUTO_TRADE", "0")
	for market, base := range map[string]string{"spot": "https://api.binance.com", "futures": "https://fapi.binance.com"} {
		c.Market.Universe = market
		for _, address := range []string{"https://data-api.binance.vision:443", "http://api.binance.com", "https://example.invalid", base + "@example.invalid", base + "/proxy"} {
			c.Binance.APIBase = address
			if NewBinanceBroker(c).Enabled() {
				t.Fatal("untrusted signed target", address)
			}
		}
		c.Binance.APIBase = base
		if b := NewBinanceBroker(c); !b.Enabled() || b.auto {
			t.Fatal("manual and automatic authorization conflated")
		}
	}
	m, _, _, sig := safetyPrepare()
	tr := safetyResponse(m, "futures", "{}")
	m.broker.(*BinanceBroker).auto = false
	if _, err := m.OpenFromSignal(t.Context(), sig); err == nil || tr.posts != 0 || len(m.pending) > 0 {
		t.Fatal("strategy entry without opt-in", err)
	}
	t.Setenv("BT_AUTO_TRADE", "1")
	m.broker.(*BinanceBroker).auto = true
	sig.StrategyID = ""
	if _, err := m.OpenFromSignalWithSize(t.Context(), sig, 100); err == nil || tr.posts != 0 || len(m.pending) > 0 {
		t.Fatal("anonymous signal treated as a manual order", err)
	}
	if !NewBinanceBroker(c).auto {
		t.Fatal("explicit authorization ignored")
	}
}

type switchAfterReserve struct {
	*store.SQLiteStore
	after func()
}

func (s switchAfterReserve) SaveStateIf(st model.RuntimeState, check func(*sql.Tx, string) error) error {
	if err := s.SQLiteStore.SaveStateIf(st, check); err != nil {
		return err
	}
	s.after()
	return nil
}

func TestLegacyAdmissionRejectsStoppedAndRestartedSignals(t *testing.T) {
	for _, when := range []string{"quote", "reserved", "enabled"} {
		t.Run(when, func(t *testing.T) {
			db, journal, mkt := executionDB(t)
			cfg := config.Default()
			cfg.Market.Universe = "futures"
			cfg.Risk.MaxOrderUSDT = 100
			cfg.Risk.CapitalUSDT = 10000
			lib, err := strategyx.NewSQLiteStore(db.SQL(), t.TempDir(), "legacy")
			if err != nil {
				t.Fatal(err)
			}
			def := strategyx.DefaultStrategy(cfg)
			def.Enabled = true
			if err = lib.Create(def); err != nil {
				t.Fatal(err)
			}
			sig := model.Signal{Symbol: "BTCUSDT", StrategyID: def.ID, StrategyVersion: def.Version, SwitchRevision: def.SwitchRevision, Side: "LONG", Price: 100}
			swap := func() {
				for _, on := range []bool{false, true} {
					def.Enabled = on
					if err := lib.UpdateVersion(def); err != nil {
						t.Fatal(err)
					}
				}
			}
			var st store.Store = journal
			if when == "reserved" {
				st = switchAfterReserve{journal, swap}
			}
			m := NewManager(func() config.Config { return cfg }, mkt, &fakeBroker{mode: "live"}, st, nil, nil)
			if when == "quote" {
				m.mkt = changingMarket{mkt, swap}
			}
			tr := safetyResponse(m, "futures", `{"symbol":"BTCUSDT","orderId":1,"status":"FILLED","executedQty":"1","avgPrice":"100"}`)
			_, err = m.OpenFromSignal(t.Context(), sig)
			if when == "enabled" {
				if err != nil || tr.posts != 1 || len(m.Positions()) != 1 {
					t.Fatal(err, tr.posts)
				}
			} else if !errors.Is(err, strategyx.ErrInactiveStrategy) || tr.posts != 0 || len(m.pending) > 0 || m.Halted() {
				t.Fatal("stale signal, stale reservation or spurious storage fault", err, tr.posts, m.RiskSnapshot())
			}
			if state, e := journal.LoadState(); e != nil || state != nil && len(state.Pending) > 0 {
				t.Fatal("persisted stale intent", state, e)
			}
		})
	}
}

func TestLegacyIOCUsesLimitForSizingAndCash(t *testing.T) {
	rc := RiskContext{Cfg: config.Default(), Sig: model.Signal{Side: "LONG"}, RefPrice: 100,
		Cash: 1000, Equity: 1000, RequestedUSDT: 100, HasMeta: true, Meta: model.SymbolMeta{StepSize: 1, TickSize: .1}}
	rc.Cfg.Risk.MaxOrderUSDT = 100
	rc.Cfg.Execution.OrderType, rc.Cfg.Execution.MaxSlippageBps = "LIMIT_IOC", 1000
	if err := (OrderSizingRiskRule{}).Check(&rc); err == nil {
		t.Fatal("accepted 110 for a 100 budget")
	}
	rc.Meta.StepSize = .01
	if err := (OrderSizingRiskRule{}).Check(&rc); err != nil || rc.ResolvedQty != .9 || rc.LimitPrice != 110 || rc.ResolvedNotional != 99 {
		t.Fatal("incorrect limit sizing", err, rc)
	}
	rc.Cash = 99
	if err := (CashRiskRule{}).Check(&rc); err == nil {
		t.Fatal("fee exceeded available funds")
	}
}

func TestLegacySpotBaseFeeRecoveryAndDust(t *testing.T) {
	_, st, market := executionDB(t)
	cfg := config.Default()
	cfg.Market.Universe = "spot"
	cfg.Risk.CapitalUSDT, cfg.Risk.MaxOrderUSDT = 1000, 100
	cfg.Risk.TakeProfitPct, cfg.Risk.StopLossPct = 0, 0
	var posts atomic.Int32
	var entry atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v3/account":
			free := "0"
			if posts.Load() == 1 {
				free = "0.999"
			} else if posts.Load() == 2 {
				free = "0.009"
			}
			fmt.Fprintf(w, `{"balances":[{"asset":"BTC","free":%q,"locked":"0"}]}`, free)
		case "POST /api/v3/order":
			if posts.Add(1) == 1 {
				entry.Store(r.FormValue("newClientOrderId"))
				http.Error(w, "lost", 503)
				return
			}
			if r.FormValue("quantity") != "0.99" || r.FormValue("side") != "SELL" {
				t.Error("unsafe exit size")
			}
			fmt.Fprintf(w, `{"symbol":"BTCUSDT","side":"SELL","status":"FILLED","clientOrderId":%q,"orderId":2,"executedQty":"0.99","cummulativeQuoteQty":"99"}`, r.FormValue("newClientOrderId"))
		case "GET /api/v3/order":
			if r.FormValue("origClientOrderId") != entry.Load() {
				t.Error("changed id")
			}
			fmt.Fprintf(w, `{"symbol":"BTCUSDT","side":"BUY","clientOrderId":%q,"orderId":1,"status":"FILLED","executedQty":"1","cummulativeQuoteQty":"100"}`, entry.Load())
		case "GET /api/v3/myTrades":
			if r.FormValue("orderId") != "1" || r.FormValue("symbol") != "BTCUSDT" {
				t.Error("unscoped fills")
			}
			fmt.Fprint(w, `[{"symbol":"BTCUSDT","id":7,"orderId":1,"qty":"1","price":"100","commission":"0.001","commissionAsset":"BTC"}]`)
		default:
			t.Error(r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	cfg.Binance.APIBase = srv.URL
	start := func() *Manager {
		b := &BinanceBroker{cfg: cfg, enabled: true, client: srv.Client()}
		m := NewManager(func() config.Config { return cfg }, market, b, st, nil, nil)
		if m.Reconcile(t.Context()) != 0 {
			t.Fatal("unexpected discrepancy", m.RiskSnapshot())
		}
		return m
	}
	m := start()
	if _, err := m.OpenManual(t.Context(), "spot", "BTCUSDT", "LONG", 100); !errors.Is(err, errUnknown) {
		t.Fatal(err)
	}
	m = start()
	if len(m.Positions()) != 1 || m.Positions()[0].Qty != .99 || m.Cash() != 900 || math.Abs(m.Equity()-999.9) > 1e-8 {
		t.Fatal(m.RiskSnapshot())
	}
	if _, _, err := m.ClosePosition(t.Context(), "BTCUSDT", "review"); err != nil {
		t.Fatal(err)
	}
	m = start()
	if posts.Load() != 2 || len(m.Positions()) != 0 || m.spotDust["BTCUSDT"].Qty != .009 || math.Abs(m.Equity()-999.801) > 1e-8 {
		t.Fatal("unbalanced settlement after restart", m.RiskSnapshot())
	}
}
