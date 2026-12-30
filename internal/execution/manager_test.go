package execution

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
)

type fakeMarket struct {
	mu     sync.RWMutex
	prices map[string]float64
	metas  map[string]model.SymbolMeta
}

func newFakeMarket() *fakeMarket {
	return &fakeMarket{
		prices: map[string]float64{},
		metas:  map[string]model.SymbolMeta{},
	}
}

func (f *fakeMarket) Price(symbol string) (float64, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	p, ok := f.prices[symbol]
	return p, ok
}

func (f *fakeMarket) BidAsk(symbol string) (float64, float64) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	p := f.prices[symbol]
	return p, p
}

func (f *fakeMarket) Metas() []model.SymbolMeta {
	f.mu.RLock()
	defer f.mu.RUnlock()
	out := make([]model.SymbolMeta, 0, len(f.metas))
	for _, m := range f.metas {
		out = append(out, m)
	}
	return out
}

func (f *fakeMarket) Meta(symbol string) (model.SymbolMeta, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	m, ok := f.metas[symbol]
	return m, ok
}

type fakeBroker struct {
	mu          sync.Mutex
	mode        string
	tpslCalls   []model.Position
	cancelCalls []string
	orders      []string
	failClose   bool
	remotePos   []model.ExchangePosition
	fetchErr    error
}

func (b *fakeBroker) Mode() string { return b.mode }

func (b *fakeBroker) MarketOrder(_ context.Context, symbol, side string, qty, refPrice float64) (float64, float64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failClose && side == "SELL" {
		return 0, 0, fmt.Errorf("mock close error")
	}
	b.orders = append(b.orders, fmt.Sprintf("%s:%s:%v", symbol, side, qty))
	return refPrice, qty, nil
}

func (b *fakeBroker) PlaceTPSL(_ context.Context, pos model.Position) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tpslCalls = append(b.tpslCalls, pos)
	return nil
}

func (b *fakeBroker) CancelOpenOrders(_ context.Context, symbol string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cancelCalls = append(b.cancelCalls, symbol)
	return nil
}

func (b *fakeBroker) FetchPositions(_ context.Context) ([]model.ExchangePosition, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.remotePos, b.fetchErr
}

func (b *fakeBroker) BalanceUSDT(_ context.Context) (float64, error) { return 100000, nil }

func TestOpenSignalStrategySkipsGlobalTPSL(t *testing.T) {
	cfg := config.Default()
	cfg.Market.Universe = "futures"
	cfg.Risk.TakeProfitPct = 8
	cfg.Risk.StopLossPct = 4
	mkt := newFakeMarket()
	mkt.prices["BTCUSDT"] = 100
	mkt.prices["ETHUSDT"] = 100
	mkt.metas["BTCUSDT"] = model.SymbolMeta{Symbol: "BTCUSDT", TickSize: 0.01, StepSize: 0.01}
	mkt.metas["ETHUSDT"] = model.SymbolMeta{Symbol: "ETHUSDT", TickSize: 0.01, StepSize: 0.01}
	br := &fakeBroker{mode: "live"}
	mgr := NewManager(func() config.Config { return cfg }, mkt, br, nil, nil, nil)

	// 1) 策略仓位不挂全局 TP/SL，也不受 MonitorTick 全局 TP/SL 干预
	_, err := mgr.OpenFromSignalWithSize(context.Background(), model.Signal{
		Symbol: "BTCUSDT", Side: "LONG", Price: 100, StrategyID: "strat-1",
	}, 1000)
	if err != nil {
		t.Fatalf("open strategy signal: %v", err)
	}
	if len(br.tpslCalls) != 0 {
		t.Fatalf("strategy order must NOT call global PlaceTPSL, got %d", len(br.tpslCalls))
	}
	pos := mgr.Positions()[0]
	if pos.TPPrice != 0 || pos.SLPrice != 0 {
		t.Fatalf("strategy position should have 0 global TP/SL, got %v/%v", pos.TPPrice, pos.SLPrice)
	}
	mkt.prices["BTCUSDT"] = 50 // -50% 暴跌，全局止损不得触发
	mgr.MonitorTick(context.Background())
	if len(mgr.Positions()) != 1 {
		t.Fatal("MonitorTick must not auto-close strategy position")
	}

	// 2) 手动单（StrategyID 为空）走全局 TP/SL 并挂交易所条件单
	_, err = mgr.OpenManual(context.Background(), mgr.cfg().Market.Universe, "ETHUSDT", "LONG", 1000)
	if err != nil {
		t.Fatalf("open manual: %v", err)
	}
	if len(br.tpslCalls) != 1 || br.tpslCalls[0].Symbol != "ETHUSDT" {
		t.Fatalf("manual order must call PlaceTPSL, got %+v", br.tpslCalls)
	}
	if br.tpslCalls[0].TickSize != 0.01 {
		t.Fatalf("position should carry TickSize=0.01, got %v", br.tpslCalls[0].TickSize)
	}
}

func TestRiskReadsCannotRollDayOrAdvanceLegacyPeak(t *testing.T) {
	cfg := config.Default()
	m := NewManager(func() config.Config { return cfg }, newFakeMarket(), &fakeBroker{mode: "paper"}, nil, nil, nil)
	m.ledger.realizedDay = "2001-01-01"
	m.ledger.realizedToday = -123
	m.peak = 1
	m.locks["daily"] = "prior day"
	for i := 0; i < 50; i++ {
		if m.DailyPnL() != 0 || !m.RiskSnapshot().Halted || m.peak != 1 || m.ledger.realizedToday != -123 {
			t.Fatal("read changed the ledger")
		}
	}
	m.MonitorTick(t.Context())
	if m.ledger.realizedDay != todayKey() || m.ledger.realizedToday != 0 || m.peak <= 1 || m.Halted() {
		t.Fatal("monitor did not roll the day and advance the peak")
	}
}

func TestOpenSignalChecksCashAndZeroTPSL(t *testing.T) {
	cfg := config.Default()
	cfg.Risk.CapitalUSDT = 500
	cfg.Risk.MaxOrderUSDT = 1000
	cfg.Risk.TakeProfitPct = 0
	cfg.Risk.StopLossPct = 0
	mkt := newFakeMarket()
	mkt.prices["BTCUSDT"] = 100
	mkt.metas["BTCUSDT"] = model.SymbolMeta{Symbol: "BTCUSDT", TickSize: 0.01, StepSize: 0.01}
	br := &fakeBroker{mode: "live"}
	mgr := NewManager(func() config.Config { return cfg }, mkt, br, nil, nil, nil)

	// 超出可用资金 500 必须被拒
	if _, err := mgr.OpenManual(context.Background(), mgr.cfg().Market.Universe, "BTCUSDT", "LONG", 1000); err == nil {
		t.Fatal("expected insufficient cash rejection")
	}
	// TakeProfitPct=0 / StopLossPct=0 时 TPPrice/SLPrice 必须为 0（而非等于 filledPx）
	if _, err := mgr.OpenManual(context.Background(), mgr.cfg().Market.Universe, "BTCUSDT", "LONG", 200); err != nil {
		t.Fatalf("open manual within cash: %v", err)
	}
	p := mgr.Positions()[0]
	if p.TPPrice != 0 || p.SLPrice != 0 {
		t.Fatalf("zero TP/SL pct must produce 0 prices, got %v/%v", p.TPPrice, p.SLPrice)
	}
}

func TestCloseAndPartialCloseCancelOrdersAndStepSize(t *testing.T) {
	cfg := config.Default()
	mkt := newFakeMarket()
	mkt.prices["BTCUSDT"] = 100
	mkt.metas["BTCUSDT"] = model.SymbolMeta{Symbol: "BTCUSDT", TickSize: 0.01, StepSize: 1, MinNotional: 150}
	br := &fakeBroker{mode: "live"}
	var closedSyms []string
	mgr := NewManager(func() config.Config { return cfg }, mkt, br, nil, nil, func(kind string, v any) {
		if kind == "positionClosed" {
			closedSyms = append(closedSyms, v.(string))
		}
	})
	if _, err := mgr.OpenFromSignalWithSize(context.Background(), model.Signal{
		Symbol: "BTCUSDT", Side: "LONG", Price: 100, StrategyID: "s1",
	}, 500); err != nil {
		t.Fatal(err)
	}
	// 5 币，平 20% = 1 币 = 100 USDT < MinNotional(150) -> 拒绝
	if _, _, err := mgr.ClosePositionFraction(context.Background(), "BTCUSDT", "scaleOut", 0.2); err == nil {
		t.Fatal("expected MIN_NOTIONAL rejection for partial close")
	}
	// 平 50% = 2.5 -> 按 StepSize=1 向下取整为 2 币（200 USDT >= 150）
	ord, _, err := mgr.ClosePositionFraction(context.Background(), "BTCUSDT", "scaleOut", 0.5)
	if err != nil {
		t.Fatalf("partial close failed: %v", err)
	}
	if ord.FilledQty != 2 {
		t.Fatalf("want step-rounded partial qty 2, got %v", ord.FilledQty)
	}
	if len(br.cancelCalls) != 1 || br.cancelCalls[0] != "BTCUSDT" {
		t.Fatalf("expected CancelOpenOrders before partial close, got %v", br.cancelCalls)
	}
	// 剩余 3 币，全平触发 CancelOpenOrders 与 positionClosed 事件
	if _, _, err := mgr.ClosePosition(context.Background(), "BTCUSDT", "exit"); err != nil {
		t.Fatalf("full close failed: %v", err)
	}
	if len(br.cancelCalls) != 2 {
		t.Fatalf("expected CancelOpenOrders before full close, got %v", br.cancelCalls)
	}
	if len(closedSyms) != 1 || closedSyms[0] != "BTCUSDT" {
		t.Fatalf("expected positionClosed event, got %v", closedSyms)
	}
}

func TestShortEquityConsistentWithClose(t *testing.T) {
	cfg := config.Default()
	cfg.Risk.CapitalUSDT = 10000
	cfg.Market.Universe = "futures"
	mkt := newFakeMarket()
	mkt.prices["BTCUSDT"] = 100
	mkt.metas["BTCUSDT"] = model.SymbolMeta{Symbol: "BTCUSDT", TickSize: 0.01, StepSize: 0.01}
	br := &fakeBroker{mode: "live"}
	mgr := NewManager(func() config.Config { return cfg }, mkt, br, nil, nil, nil)

	if _, err := mgr.OpenFromSignalWithSize(context.Background(), model.Signal{
		Symbol: "BTCUSDT", Side: "SHORT", Price: 100, StrategyID: "s1",
	}, 1000); err != nil {
		t.Fatal(err)
	}
	// 1000 USDT 空头开仓费 1 USDT：价格不变时净值应为 9999（含未结算开仓费）
	approx(t, "short equity includes open fee", mgr.Equity(), 9999)
}

func TestRoundDownAndRoundPriceNoFloatNoise(t *testing.T) {
	if got := RoundDown(0.30000000000000004, 0.1); got != 0.3 {
		t.Fatalf("RoundDown float noise: got %.17g want 0.3", got)
	}
	if got := RoundPrice(1.2345, 0.01); got != 1.23 {
		t.Fatalf("RoundPrice float noise: got %.17g want 1.23", got)
	}
}

func TestManagerStatePersistenceAndRestore(t *testing.T) {
	dir := t.TempDir()
	st1, err := store.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Risk.CapitalUSDT = 10000
	mkt := newFakeMarket()
	mkt.prices["BTCUSDT"] = 100
	mkt.metas["BTCUSDT"] = model.SymbolMeta{Symbol: "BTCUSDT", TickSize: 0.01, StepSize: 0.01}
	br := &fakeBroker{mode: "live"}

	mgr1 := NewManager(func() config.Config { return cfg }, mkt, br, st1, nil, nil)
	if _, err := mgr1.OpenFromSignalWithSize(context.Background(), model.Signal{
		Symbol: "BTCUSDT", Side: "LONG", Price: 100, StrategyID: "s1", RuleID: "r1",
	}, 1000); err != nil {
		t.Fatal(err)
	}
	mgr1.SetHalted(true, "测试熔断持久化")
	wantCash := mgr1.Cash()
	_ = st1.Close()

	// 模拟进程重启：重新打开 FileStore 与 NewManager
	st2, err := store.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	mgr2 := NewManager(func() config.Config { return cfg }, mkt, br, st2, nil, nil)
	if !mgr2.Halted() {
		t.Fatal("expected halted=true restored after restart")
	}
	approx(t, "restored cash", mgr2.Cash(), wantCash)
	positions := mgr2.Positions()
	if len(positions) != 1 || positions[0].Symbol != "BTCUSDT" || positions[0].StrategyID != "s1" {
		t.Fatalf("expected restored BTCUSDT position, got %+v", positions)
	}

	// 模拟跨日恢复：state.json 仅日计数归零，人工熔断继续有效
	saved, err := st2.LoadState()
	if err != nil || saved == nil {
		t.Fatalf("LoadState err=%v saved=%v", err, saved)
	}
	saved.RealizedDay = "2000-01-01"
	saved.RealizedToday = -1500
	saved.Halted = true
	if err := st2.SaveState(*saved); err != nil {
		t.Fatal(err)
	}
	mgr3 := NewManager(func() config.Config { return cfg }, mkt, br, st2, nil, nil)
	if !mgr3.Halted() || mgr3.DailyPnL() != 0 {
		t.Fatalf("cross-day restore must retain manual halt and reset daily PnL, got halted=%v dailyPnL=%v", mgr3.Halted(), mgr3.DailyPnL())
	}
}

func TestRiskEngineSpreadGuardAndDailyLossPct(t *testing.T) {
	cfg := config.Default()
	cfg.Risk.MaxSpreadPct = 1.0
	cfg.Risk.DailyLossLimitUSDT = 0
	cfg.Risk.DailyLossLimitPct = 5.0
	cfg.Risk.CapitalUSDT = 10000

	mkt := newFakeMarket()
	mkt.prices["BTCUSDT"] = 100
	mkt.metas["BTCUSDT"] = model.SymbolMeta{Symbol: "BTCUSDT", TickSize: 0.01, StepSize: 0.01}
	br := &fakeBroker{mode: "live"}
	mgr := NewManager(func() config.Config { return cfg }, mkt, br, nil, nil, nil)

	// 1) 盘口价差 4% > 1% -> SpreadGuardRiskRule 拦截异常插针
	rc := RiskContext{
		Cfg: cfg, Sig: model.Signal{Symbol: "BTCUSDT", Side: "LONG", Price: 100},
		BrokerMode: "live", Bid: 98, Ask: 102, RefPrice: 100, Cash: 10000, Equity: 10000,
	}
	if err := mgr.risk.Evaluate(&rc); err == nil || !strings.Contains(err.Error(), "盘口价差") {
		t.Fatalf("expected spread guard rejection, got %v", err)
	}

	// 2) 当日回撤 >= 5% -> KillSwitchRiskRule 拦截且 MonitorTick 自动熔断
	rc2 := rc
	rc2.Bid, rc2.Ask = 100, 100
	rc2.DailyPnL = -500 // 5% of 10000
	if err := mgr.risk.Evaluate(&rc2); err == nil || !strings.Contains(err.Error(), "回撤") {
		t.Fatalf("expected daily drawdown pct rejection, got %v", err)
	}
}

func TestManagerReconcileQuarantinesUnexplainedClose(t *testing.T) {
	cfg := config.Default()
	cfg.Market.Universe = "futures"
	mkt := newFakeMarket()
	mkt.prices["BTCUSDT"] = 100
	mkt.metas["BTCUSDT"] = model.SymbolMeta{Symbol: "BTCUSDT", TickSize: 0.01, StepSize: 0.01}
	br := &fakeBroker{mode: "live"}
	var closed []string
	mgr := NewManager(func() config.Config { return cfg }, mkt, br, nil, nil, func(kind string, v any) {
		if kind == "positionClosed" {
			closed = append(closed, v.(string))
		}
	})
	if _, err := mgr.OpenFromSignalWithSize(context.Background(), model.Signal{
		Symbol: "BTCUSDT", Side: "LONG", Price: 100, StrategyID: "s1",
	}, 1000); err != nil {
		t.Fatal(err)
	}
	// 越过 5s 宽限期，模拟交易所侧已平仓
	mgr.mu.Lock()
	mgr.positions["BTCUSDT"].EntryTS = time.Now().Add(-10 * time.Second)
	mgr.mu.Unlock()

	// 先模拟网络拉取失败：不得误删持仓
	br.fetchErr = fmt.Errorf("timeout")
	if n := mgr.Reconcile(context.Background()); n != 0 || len(mgr.Positions()) != 1 {
		t.Fatalf("reconcile error must preserve local position, cleared=%d", n)
	}

	// 交易所快照为空，但无成交证据。锁住仓位，禁止再平或估算结算。
	br.fetchErr = nil
	br.remotePos = nil
	if n := mgr.Reconcile(context.Background()); n != 1 || len(mgr.Positions()) != 1 || !mgr.Halted() {
		t.Fatalf("unexplained discrepancy must remain visible and freeze entries: %+v", mgr.RiskSnapshot())
	}
	if len(closed) != 0 {
		t.Fatal("must not manufacture trade")
	}
	if _, _, err := mgr.ClosePosition(context.Background(), "BTCUSDT", "retry"); err == nil {
		t.Fatal("repeated exit was not blocked")
	}
}

func TestBinanceBrokerLimitIOCClientOrderIDAndFetchPositions(t *testing.T) {
	var gotForm url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fapi/v1/order":
			_ = r.ParseForm()
			gotForm = r.PostForm
			fmt.Fprintf(w, `{"orderId":123,"symbol":"BTCUSDT","side":"BUY","clientOrderId":%q,"status":"FILLED","executedQty":"1","avgPrice":"100.2"}`, gotForm.Get("newClientOrderId"))
		case "/fapi/v2/positionRisk":
			_, _ = w.Write([]byte(`[{"symbol":"BTCUSDT","positionAmt":"2.5","entryPrice":"100"},{"symbol":"ETHUSDT","positionAmt":"0","entryPrice":"0"}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	t.Setenv("TEST_KEY", "k")
	t.Setenv("TEST_SEC", "s")
	cfg := config.Default()
	cfg.Market.Universe = "futures"
	cfg.Binance.LiveTrading = true
	cfg.Binance.APIKeyEnv = "TEST_KEY"
	cfg.Binance.APISecretEnv = "TEST_SEC"
	cfg.Binance.APIBase = "https://fapi.binance.com"
	cfg.Execution.Mode = "live"
	cfg.Execution.OrderType = "LIMIT_IOC"
	cfg.Execution.MaxSlippageBps = 50

	b := NewBinanceBroker(cfg)
	b.cfg.Binance.APIBase = srv.URL // loopback fixture after production endpoint validation
	px, qty, err := b.SmartOrder(context.Background(), "BTCUSDT", "BUY", 1, 100, 0.01)
	if err != nil {
		t.Fatalf("SmartOrder IOC failed: %v", err)
	}
	if px != 100.2 || qty != 1 {
		t.Fatalf("unexpected fill px=%v qty=%v", px, qty)
	}
	if gotForm.Get("type") != "LIMIT" || gotForm.Get("timeInForce") != "IOC" || gotForm.Get("price") != "100.5" {
		t.Fatalf("unexpected IOC form params: %v", gotForm)
	}
	if !strings.HasPrefix(gotForm.Get("newClientOrderId"), "bt-") {
		t.Fatalf("expected idempotent newClientOrderId prefix bt-, got %q", gotForm.Get("newClientOrderId"))
	}

	exPos, err := b.FetchPositions(context.Background())
	if err != nil || len(exPos) != 1 || exPos[0].Symbol != "BTCUSDT" || exPos[0].Qty != 2.5 {
		t.Fatalf("FetchPositions unexpected: %+v err=%v", exPos, err)
	}
}

func TestTradeRecordMfeMaeAndAuditTrail(t *testing.T) {
	dir := t.TempDir()
	st, err := store.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := config.Default()
	cfg.Market.Universe = "futures"
	cfg.Risk.CapitalUSDT = 10000
	cfg.Risk.MaxSpreadPct = 1.0
	mkt := newFakeMarket()
	mkt.prices["BTCUSDT"] = 100
	mkt.metas["BTCUSDT"] = model.SymbolMeta{Symbol: "BTCUSDT", TickSize: 0.01, StepSize: 0.01}
	br := &fakeBroker{mode: "live"}
	mgr := NewManager(func() config.Config { return cfg }, mkt, br, st, nil, nil)

	// 1) 开仓并携带策略指标快照
	_, err = mgr.OpenFromSignalWithSize(context.Background(), model.Signal{
		Symbol: "BTCUSDT", Side: "LONG", Price: 100, StrategyID: "hot-1", StrategyName: "异动策略",
		Reason: "MA5上穿MA10", Metrics: map[string]float64{"ma5": 100.5, "ma10": 99.8},
	}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	// 2) 模拟持仓期最高冲到 110 (+10% MFE)、最低跌到 95 (-5% MAE)，最后在 105 平仓
	mkt.prices["BTCUSDT"] = 110
	mgr.MonitorTick(context.Background())
	mkt.prices["BTCUSDT"] = 95
	mgr.MonitorTick(context.Background())
	mkt.prices["BTCUSDT"] = 105
	if _, _, err := mgr.ExitPosition(context.Background(), ExitRequest{Symbol: "BTCUSDT", Reason: "MA5下穿MA10", Fraction: 1, Metrics: map[string]float64{"ma5": 104, "ma10": 105}}); err != nil {
		t.Fatal(err)
	}

	trades := st.LoadRecentTrades(10)
	if len(trades) != 1 {
		t.Fatalf("expected 1 trade review record, got %d", len(trades))
	}
	tr := trades[0]
	approx(t, "mfePct", tr.MfePct, 10)
	approx(t, "maePct", tr.MaePct, -5)
	if tr.ExcursionSource != "tracked" {
		t.Fatal("lost observed price range", tr)
	}
	if tr.EntryMetrics["ma5"] != 100.5 || tr.ExitMetrics["ma10"] != 105 || tr.StrategyName != "异动策略" {
		t.Fatalf("unexpected trade review metadata/metrics: %+v", tr)
	}

	// 3) 验证风控拒单也会进入决策留痕
	cfg.Risk.MaxOrderUSDT = 50000
	_, _ = mgr.OpenManual(context.Background(), mgr.cfg().Market.Universe, "BTCUSDT", "LONG", 50000) // 超出现金 -> ENTRY_REJECTED
	audits := st.LoadRecentAudits(20)
	var hasEntry, hasExit, hasReject bool
	for _, a := range audits {
		switch a.Kind {
		case "ENTRY_FILLED":
			hasEntry = true
		case "EXIT_FILLED":
			hasExit = true
		case "ENTRY_REJECTED":
			hasReject = true
		}
	}
	if !hasEntry || !hasExit || !hasReject {
		t.Fatalf("missing audit trail events: entry=%v exit=%v reject=%v", hasEntry, hasExit, hasReject)
	}
}
