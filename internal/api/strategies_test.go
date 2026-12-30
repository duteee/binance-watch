package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/market"
	"binance-trader/internal/model"
	"binance-trader/internal/review"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
)

type stubKlines struct{}

func (stubKlines) Klines(_ context.Context, _, _ string, _ int, _ int64) ([]model.Candle, error) {
	return nil, nil
}

func newTestServer(t *testing.T) (*Server, *config.Manager, strategyx.StrategyStore) {
	t.Helper()
	dir := t.TempDir()
	cfgMgr, err := config.Load(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	stratStore, err := strategyx.NewFileStore(filepath.Join(dir, "strategies"))
	if err != nil {
		t.Fatal(err)
	}
	if err := stratStore.Save(strategyx.DefaultStrategy(cfgMgr.Get())); err != nil {
		t.Fatal(err)
	}
	eng := market.NewEngine()
	hub := NewHub()
	mgr := execution.NewManager(cfgMgr.Get, eng, &execution.DisabledBroker{}, nil, nil, nil)
	srv := NewServer(cfgMgr, eng, mgr, nil, hub, &execution.DisabledBroker{})
	srv.SetStrategyStore(stratStore)
	return srv, cfgMgr, stratStore
}

func TestStatusActiveStrategiesCount(t *testing.T) {
	srv, _, stratStore := newTestServer(t)

	checkCount := func(want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
		rec := httptest.NewRecorder()
		srv.Echo().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var st model.Status
		if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
			t.Fatal(err)
		}
		if st.ActiveStrategies != want {
			t.Fatalf("expected activeStrategies=%d, got %d", want, st.ActiveStrategies)
		}
	}

	// 默认策略不再自动篡改启用态，初始启用数以 store 为准
	def, err := stratStore.Get(strategyx.DefaultStrategyID)
	if err != nil {
		t.Fatal(err)
	}
	initialEnabled := 0
	if def.Enabled {
		initialEnabled = 1
	}
	checkCount(initialEnabled)

	// 切换内置策略启用状态，/api/status 应实时反映
	def.Enabled = !def.Enabled
	b, _ := json.Marshal(def)
	req := httptest.NewRequest(http.MethodPut, "/api/strategies/"+strategyx.DefaultStrategyID, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Echo().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("update strategy status=%d body=%s", rec.Code, rec.Body.String())
	}
	wantAfterToggle := 0
	if def.Enabled {
		wantAfterToggle = 1
	}
	checkCount(wantAfterToggle)
}

func TestCloneStrategyDeepCopy(t *testing.T) {
	srv, _, stratStore := newTestServer(t)
	def := strategyx.DefaultStrategy(config.Default())
	def.ID = "src-strat"
	def.Scope = strategyx.Scope{Type: "symbol", Symbols: []string{"BTCUSDT"}}
	def.Params = map[string]float64{"fast": 5}
	def.Filters = strategyx.Filters{ExcludeSymbols: []string{"DOGEUSDT"}}
	if err := stratStore.Save(def); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/strategies/src-strat/clone", bytes.NewBufferString(`{"id":"dst-strat"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Echo().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("clone status=%d body=%s", rec.Code, rec.Body.String())
	}
	cloned, err := stratStore.Get("dst-strat")
	if err != nil {
		t.Fatal(err)
	}
	cloned.Scope.Symbols[0] = "ETHUSDT"
	cloned.Params["fast"] = 99
	srcAfter, _ := stratStore.Get("src-strat")
	if srcAfter.Scope.Symbols[0] != "BTCUSDT" || srcAfter.Params["fast"] != 5 {
		t.Fatalf("clone mutated source strategy references: %+v", srcAfter)
	}
}

func TestSetKlinesFetcherConcurrentSafe(t *testing.T) {
	srv, _, _ := newTestServer(t)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			srv.SetKlinesFetcher(stubKlines{})
		}()
		go func() {
			defer wg.Done()
			_ = srv.currentKlines()
		}()
	}
	wg.Wait()
}

func TestConfigUpdateScannerAndExecutionSwitch(t *testing.T) {
	srv, cfgMgr, stratStore := newTestServer(t)
	switched := false
	srv.OnExecutionSwitch = func() { switched = true }

	defBefore, err := stratStore.Get(strategyx.DefaultStrategyID)
	if err != nil {
		t.Fatal(err)
	}
	origThreshold := *defBefore.EntryRules[0].When.Atom.Value.Const

	// PUT /api/config 修改扫描展示阈值与 execution.mode -> 不覆盖策略库中的 default-momentum，且触发 broker 重建
	patch := cfgMgr.Get()
	patch.Scanner.VolumeSurgeWindowMin = 10
	patch.Scanner.AlertChange1mPct = 6.5
	patch.Execution.Mode = "off"
	b, _ := json.Marshal(publicConfig(patch))
	req := httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Echo().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("put config status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !switched {
		t.Fatal("expected OnExecutionSwitch triggered when execution.mode changed")
	}
	if cfgMgr.Get().Scanner.VolumeSurgeWindowMin != 10 || cfgMgr.Get().Scanner.AlertChange1mPct != 6.5 {
		t.Fatalf("expected scanner thresholds updated, got %+v", cfgMgr.Get().Scanner)
	}
	defAfter, err := stratStore.Get(strategyx.DefaultStrategyID)
	if err != nil {
		t.Fatal(err)
	}
	if *defAfter.EntryRules[0].When.Atom.Value.Const != origThreshold {
		t.Fatalf("expected default-momentum threshold unchanged (%v), got %v", origThreshold, *defAfter.EntryRules[0].When.Atom.Value.Const)
	}
}

func TestActiveTargetsTradesAndAuditEndpoints(t *testing.T) {
	dir := t.TempDir()
	cfgMgr, _ := config.Load(filepath.Join(dir, "config.json"))
	st, err := store.NewFileStore(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	_ = st.AppendTrade(model.TradeRecord{ID: 1, Symbol: "BTCUSDT", Side: "LONG", NetPnL: 25,
		Universe: "futures", Mode: "paper", EntryPrice: 100, ExitPrice: 125,
		EntryTS: time.Unix(25, 0), ExitTS: time.Unix(142, 0)})
	_ = st.AppendAudit(model.AuditEvent{ID: 1, Kind: "ACTIVATED", Symbol: "BTCUSDT", Reason: "test"})

	eng := market.NewEngine()
	mgr := execution.NewManager(cfgMgr.Get, eng, &execution.DisabledBroker{}, st, nil, nil)
	srv := NewServer(cfgMgr, eng, mgr, st, NewHub(), &execution.DisabledBroker{})
	srv.SetActiveTargetsFunc(func() []model.ActiveTarget {
		return []model.ActiveTarget{{StrategyID: "s1", Symbol: "BTCUSDT", Phase: "ACTIVE", RemainBars: 12}}
	})
	srv.SetReviewRanges(review.Ranges{"futures/BTCUSDT/60/120": {High: 130, Low: 92}})

	for _, tc := range []struct {
		path string
		want string
	}{
		{"/api/strategies/active", "BTCUSDT"},
		{"/api/trades", `"netPnlUsdt":25`},
		{"/api/trades", `"excursionSource":"klines"`},
		{"/api/trades", `"mfePct":30`},
		{"/api/trades", `"maePct":-8`},
		{"/api/audit", `"kind":"ACTIVATED"`},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		rec := httptest.NewRecorder()
		srv.Echo().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(tc.want)) {
			t.Fatalf("%s failed: code=%d body=%s", tc.path, rec.Code, rec.Body.String())
		}
	}
	if saved := st.LoadRecentTrades(1)[0]; saved.MfePct != 0 || saved.MaePct != 0 || saved.ExcursionSource != "" {
		t.Fatal("review changed original ledger")
	}
}

type rangeKlinesStub struct {
	candles []model.Candle
}

func (r rangeKlinesStub) Klines(_ context.Context, _, _ string, limit int, endTimeMs int64) ([]model.Candle, error) {
	var out []model.Candle
	for _, c := range r.candles {
		if endTimeMs > 0 && c.TS*1000 > endTimeMs {
			continue
		}
		out = append(out, c)
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

func TestSingleBacktestRejectsInvalidCostsBeforeFetching(t *testing.T) {
	s, _, _ := newTestServer(t)
	for _, field := range []string{`"slippageBps":-1`, `"slippageBps":10000`, `"feeRate":-2`, `"capital":-10`} {
		resp := httptest.NewRecorder()
		s.Echo().ServeHTTP(resp, commandRequest(t.Context(), "/api/backtests", `{"symbol":"BTCUSDT",`+field+"}"))
		if resp.Code != 400 {
			t.Fatal(field, resp.Code, resp.Body)
		}
	}
}

func TestBacktestRangeAndIncludeCandles(t *testing.T) {
	srv, _, stratStore := newTestServer(t)
	var base int64 = 1700000000
	candles := make([]model.Candle, 20)
	for i := range candles {
		px := 100.0
		if i >= 10 {
			px = 110.0
		}
		candles[i] = model.Candle{TS: base + int64(i*300), Open: px, High: px, Low: px, Close: px, Vol: 50}
	}
	srv.SetKlinesFetcher(rangeKlinesStub{candles: candles})

	strat := &strategyx.Strategy{
		ID: "bt-range-test", Name: "区间测试", Version: 1, Timeframe: "5m",
		Scope: strategyx.Scope{Type: "universe"},
		EntryRules: []strategyx.EntryRule{{
			ID: "r1", Name: "上涨入场", Side: strategyx.SideLong, Priority: 1,
			When: &strategyx.Condition{Atom: &strategyx.Atom{
				Indicator: "close", Op: "ge", Value: strategyx.ValueRef{Const: &[]float64{105}[0]},
			}},
		}},
		Position: strategyx.PositionConfig{Sizing: strategyx.Sizing{Mode: "fixedUsdt", Value: 1000}},
	}
	if err := stratStore.Save(strat); err != nil {
		t.Fatal(err)
	}

	// 1) 无效区间 startTime >= endTime 必须返回 400
	badReq := httptest.NewRequest(http.MethodPost, "/api/backtests", bytes.NewBufferString(
		`{"strategyId":"bt-range-test","symbol":"BTCUSDT","interval":"5m","startTime":1700003000,"endTime":1700001000,"includeCandles":true}`,
	))
	badReq.Header.Set("Content-Type", "application/json")
	badRec := httptest.NewRecorder()
	srv.Echo().ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on inverted range, got %d body=%s", badRec.Code, badRec.Body.String())
	}

	// 2) 合法区间 [candles[5].TS, candles[14].TS] 应精准截取 10 根 K 线并同步返回 candles
	startSec := candles[5].TS
	endSec := candles[14].TS
	body, _ := json.Marshal(map[string]any{
		"strategyId":     "bt-range-test",
		"symbol":         "BTCUSDT",
		"interval":       "5m",
		"startTime":      startSec,
		"endTime":        endSec,
		"includeCandles": true,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/backtests", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Echo().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	var res strategyx.BacktestResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.Bars != 10 || len(res.Candles) != 10 || res.StartTime != startSec || res.EndTime != endSec {
		t.Fatalf("expected 10 candles in [%d,%d], got bars=%d len(candles)=%d [%d,%d]", startSec, endSec, res.Bars, len(res.Candles), res.StartTime, res.EndTime)
	}
	if len(res.Trades) == 0 {
		t.Fatalf("expected at least 1 trade in range, got %+v", res)
	}
}

// 回归：请求周期与策略定义周期不一致必须 400（旧逻辑静默以请求周期重编译策略，
// 导致同一策略仅因前端图表周期切换就跑出完全不同的回测明细）。
func TestBacktestIntervalMustMatchStrategyTimeframe(t *testing.T) {
	srv, _, stratStore := newTestServer(t)
	var base int64 = 1700000000
	candles := make([]model.Candle, 20)
	for i := range candles {
		candles[i] = model.Candle{TS: base + int64(i*300), Open: 110, High: 110, Low: 110, Close: 110, Vol: 50}
	}
	srv.SetKlinesFetcher(rangeKlinesStub{candles: candles})
	strat := &strategyx.Strategy{
		ID: "bt-interval-test", Name: "周期口径测试", Version: 1, Timeframe: "5m",
		Scope: strategyx.Scope{Type: "universe"},
		EntryRules: []strategyx.EntryRule{{
			ID: "r1", Name: "上涨入场", Side: strategyx.SideLong, Priority: 1,
			When: &strategyx.Condition{Atom: &strategyx.Atom{
				Indicator: "close", Op: "ge", Value: strategyx.ValueRef{Const: &[]float64{105}[0]},
			}},
		}},
		Position: strategyx.PositionConfig{Sizing: strategyx.Sizing{Mode: "fixedUsdt", Value: 1000}},
	}
	if err := stratStore.Save(strat); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		interval string
		wantCode int
	}{
		{"mismatch rejected", "1d", http.StatusBadRequest},
		{"match accepted", "5m", http.StatusOK},
		{"omitted uses strategy timeframe", "", http.StatusOK},
	} {
		body, _ := json.Marshal(map[string]any{
			"strategyId": "bt-interval-test", "symbol": "BTCUSDT", "interval": tc.interval,
			"startTime": base, "endTime": base + 19*300,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/backtests", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Echo().ServeHTTP(rec, req)
		if rec.Code != tc.wantCode {
			t.Fatalf("%s: interval=%q expected %d, got %d body=%s", tc.name, tc.interval, tc.wantCode, rec.Code, rec.Body.String())
		}
		if tc.wantCode == http.StatusOK {
			var res strategyx.BacktestResult
			if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
				t.Fatalf("%s: decode: %v", tc.name, err)
			}
			if res.Interval != "5m" {
				t.Fatalf("%s: expected result interval 5m, got %q", tc.name, res.Interval)
			}
		}
	}
}
