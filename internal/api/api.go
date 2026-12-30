package api

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"

	"binance-trader/internal/account"
	"binance-trader/internal/config"
	"binance-trader/internal/control"
	"binance-trader/internal/execution"
	"binance-trader/internal/hedge"
	"binance-trader/internal/model"
	"binance-trader/internal/modelsignal"
	"binance-trader/internal/portfolios"
	"binance-trader/internal/review"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
)

// MarketReader 行情只读接口（DIP：api 层不直接依赖 market 引擎实现）。
type MarketReader interface {
	Metas() []model.SymbolMeta
	Snapshots(now time.Time, volWindowMin int, windows []time.Duration, volatilityWindow time.Duration, hasPos map[string]bool) []model.Snapshot
	Candles(symbol string, limit int) []model.Candle
	LastTickAge() time.Duration
}

// TradeManager 交易门面接口（DIP：api 层只依赖行为契约，不感知 Manager 实现）。
type TradeManager interface {
	RiskSnapshot() execution.RiskSnapshot
	Resume(string) error
	WithRoutingChange(func() (execution.Broker, error)) error
	Positions() []model.Position
	HasPositionMap() map[string]bool
	Cash() float64
	PauseEntries(reason string) error
	ExitPosition(ctx context.Context, exit execution.ExitRequest) (*model.Order, float64, error)
	CloseAll(ctx context.Context, reason string) int
	OpenManual(ctx context.Context, universe, symbol, side string, usdt float64) (*model.Order, error)
}

// KlinesFetcher 按需 K 线拉取接口（走势图数据源；权重受行情层统一追踪）。
// endTimeMs>0 时仅返回开盘时间 <= endTime 的 K 线，供前端向历史翻页。
type KlinesFetcher interface {
	Klines(ctx context.Context, symbol, interval string, limit int, endTimeMs int64) ([]model.Candle, error)
}

// PoolHistoryReader 返回与主周期收盘区间 [from,to] 相交的历史监控池记录，单位为 UTC 秒。
type PoolHistoryReader interface {
	Range(universe string, from, to int64) ([]strategyx.PoolSnapshot, error)
}

// 本地归档额外支持只查询首末时间，避免为显示提示加载整段成分历史。
type poolHistoryInfo interface {
	Info(universe string) (first, last int64, err error)
}

// Server REST + WS 门面（Echo）。仅做协议适配与路由编排，状态组装在 status.go。
type brokerBox struct {
	broker execution.Broker
	bal    *balanceCache
}
type Server struct {
	models        *modelsignal.Store
	access        *control.Store
	accounts      *portfolios.Manager
	accountGate   sync.RWMutex
	commands      commandScope
	backtests     backtestJobs
	accountJobs   sync.Map // account ID -> *backtestJobs, including jobs running during a switch
	pair          *hedge.Service
	pairAccount   *account.Monitor
	changeMu      sync.Mutex
	limitsVersion atomic.Uint64 // per-desk policy edits do not alter the shared market config
	cfg           *config.Manager
	engine        MarketReader
	radar         *store.RadarLog
	mgr           TradeManager
	store         store.Store
	hub           *Hub
	klinesVal     atomic.Value            // klinesBox，按需 K 线拉取（组合根注入当前行情源，原子替换防并发数据竞争）
	stratStore    strategyx.StrategyStore // 策略定义存储（组合根注入；nil 时策略接口 503）
	poolHistory   PoolHistoryReader
	reviewRanges  review.Ranges
	brokerVal     atomic.Value // execution.Broker，SetBroker 运行时可换（市场切换）
	e             *echo.Echo
	feedMode      atomic.Value // string: binance (real market feed)
	feedStatus    atomic.Value // connected | connecting | reconnecting
	// weightUsed/weightLimit 由组合根经 SetWeightFuncs 注入（实例字段，原为包级全局变量，
	// 多 Server/测试场景互相覆盖；atomic.Value 保证并发读写安全）。
	weightUsed  atomic.Value // func() int
	weightLimit atomic.Value // func() int

	// OnUniverseRefresh 配置变更后由组合根注入：按新过滤阈值重建监控池。
	OnUniverseRefresh func()

	// OnRadarUpdate 只替换实时雷达规则，保留订阅、回填和持仓。
	OnRadarUpdate func()
	// Reconcile only the optional U-margined book plan after a committed edit.
	OnSubscriptionsUpdate func()

	// MarketSubscriptions returns the shared public feed plan, without account identifiers.
	MarketSubscriptions func(activeID string) any

	// OnUniverseSwitch 市场切换回调（组合根负责停旧流、重建通道与发现）。
	OnUniverseSwitch func(universe string) error

	// OnExecutionSwitch 执行模式变更回调（组合根负责按新配置重建 Broker）。
	OnExecutionSwitch func()

	// ActiveTargetsFn 返回策略活跃目标池（组合根从 liveRunner 注入）。
	activeTargetsVal atomic.Value // func() []model.ActiveTarget
}

func NewServer(cfg *config.Manager, eng MarketReader, mgr TradeManager, st store.Store, hub *Hub, broker execution.Broker) *Server {
	s := &Server{cfg: cfg, engine: eng, mgr: mgr, store: st, hub: hub}
	s.commands.root, s.commands.cancel = context.WithCancel(context.Background())
	s.SetBroker(broker)
	s.feedMode.Store("binance")
	s.feedStatus.Store("connecting")
	DefaultLogHub().Subscribe(s.hub.broadcastLogEntry)
	s.e = s.buildEcho()
	return s
}

// Echo 返回已装配路由与中间件的 Echo 实例（组合根负责 Start/Shutdown）。
func (s *Server) Echo() *echo.Echo { return s.e }

func (s *Server) SetRadarLog(log *store.RadarLog) { s.radar = log }

type klinesBox struct {
	f KlinesFetcher
}

// SetKlinesFetcher 注入当前行情源的 K 线拉取器（市场切换重建行情源时组合根同步更新）。
func (s *Server) SetKlinesFetcher(f KlinesFetcher) { s.klinesVal.Store(klinesBox{f: f}) }

// SetReviewRanges injects the immutable local price ranges before serving requests.
func (s *Server) SetReviewRanges(r review.Ranges) { s.reviewRanges = r }

func (s *Server) currentKlines() KlinesFetcher {
	if v := s.klinesVal.Load(); v != nil {
		return v.(klinesBox).f
	}
	return nil
}

// Capture the requested market and its fetcher together, releasing the
// routing lock before any network IO or pagination.
func (s *Server) marketKlines(universe string) (KlinesFetcher, error) {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	if universe != "" && universe != s.cfg.Get().Market.Universe {
		return nil, echo.NewHTTPError(http.StatusConflict, "行情市场已切换")
	}
	if f := s.currentKlines(); f != nil {
		return f, nil
	}
	return nil, echo.NewHTTPError(http.StatusServiceUnavailable, "行情源未就绪")
}

// SetStrategyStore 注入策略存储（组合根在装配时调用）。
func (s *Server) SetStrategyStore(st strategyx.StrategyStore) { s.stratStore = st }

// SetPoolHistory 由组合根在服务启动前注入。未注入时不能用当前池代替历史记录。
func (s *Server) SetPoolHistory(reader PoolHistoryReader) { s.poolHistory = reader }

// SetActiveTargetsFunc 注入活跃目标池查询函数（组合根从 liveRunner 注入）。
func (s *Server) SetActiveTargetsFunc(fn func() []model.ActiveTarget) {
	if fn != nil {
		s.activeTargetsVal.Store(fn)
	}
}

func (s *Server) currentActiveTargets() []model.ActiveTarget {
	if v := s.activeTargetsVal.Load(); v != nil {
		return v.(func() []model.ActiveTarget)()
	}
	return []model.ActiveTarget{}
}

// CurrentBroker 返回当前执行通道（市场切换后为新通道）。
func (s *Server) CurrentBroker() execution.Broker {
	if v := s.brokerVal.Load(); v != nil {
		return v.(brokerBox).broker
	}
	return nil
}

// SetBroker 运行时替换执行通道（与市场切换同步调用）。
func (s *Server) SetBroker(b execution.Broker) {
	s.brokerVal.Store(brokerBox{broker: b, bal: &balanceCache{}})
}

func (s *Server) Hub() *Hub { return s.hub }

func (s *Server) SetFeed(mode, status string) {
	s.feedMode.Store(mode)
	s.feedStatus.Store(status)
}

// SetWeightFuncs 注入权重观测函数（组合根在行情源启动/重建后调用，原包级全局版本已收编为实例字段）。
func (s *Server) SetWeightFuncs(used, limit func() int) {
	if used != nil {
		s.weightUsed.Store(used)
	}
	if limit != nil {
		s.weightLimit.Store(limit)
	}
}

// buildEcho 路由与中间件装配唯一入口：Recover + 同源检查 后注册全部 REST/WS 路由。
func (s *Server) buildEcho() *echo.Echo {
	e := echo.New()
	e.HideBanner = true
	e.Use(middleware.Recover())
	e.Use(sameOrigin)
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			// A tab can outlive a restart into the original single-market
			// service. Never interpret an account-bound write as legacy.
			r := c.Request()
			if s.accounts == nil && r.Method != http.MethodGet && r.Header.Get(revisionHeader) != "" {
				return jsonErr(c, http.StatusConflict, "账户通道已变化，请刷新后重新确认")
			}
			return next(c)
		}
	})
	s.riskRoutes(e)
	s.accountRoutes(e)
	s.modelRoutes(e)
	s.tradingRoutes(e)
	e.GET("/api/risk", func(c echo.Context) error { return c.JSON(http.StatusOK, s.manager().RiskSnapshot()) })
	e.GET("/api/health", s.handleHealth)
	e.GET("/api/status", s.handleStatus)
	e.GET("/api/snapshot", s.handleSnapshot)
	e.GET("/api/symbols", s.handleSymbols)
	e.GET("/api/radar", s.handleRadar)
	e.GET("/api/market/subscriptions", func(c echo.Context) error {
		if s.MarketSubscriptions == nil {
			return jsonErr(c, http.StatusServiceUnavailable, "行情订阅未就绪")
		}
		c.Response().Header().Set("Cache-Control", "no-store")
		id := "legacy"
		if s.accounts != nil {
			id = s.accounts.Active().ID
		}
		return c.JSON(http.StatusOK, s.MarketSubscriptions(id))
	})
	e.GET("/api/symbols/:symbol/candles", s.handleCandles)
	e.GET("/api/config", s.handleGetConfig)
	e.PUT("/api/config", s.handlePutConfig)
	e.POST("/api/universe", s.handleSwitchUniverse)
	e.POST("/api/killswitch", s.handleKillswitch)
	e.GET("/api/positions", s.handlePositions)
	e.POST("/api/positions/:symbol/close", s.handleClosePosition)
	e.POST("/api/positions/close-all", s.handleCloseAll)
	e.POST("/api/orders/manual", s.handleManualOrder)
	e.GET("/api/orders", s.handleOrders)
	e.GET("/api/signals", s.handleSignals)
	e.GET("/api/trades", s.handleTrades)
	e.GET("/api/audit", s.handleAudit)
	e.GET("/api/symbols/:symbol/klines", s.handleKlines)
	e.GET("/api/strategies", s.handleListStrategies)
	e.GET("/api/strategies/active", s.handleActiveTargets)
	e.GET("/api/strategies/:id", s.handleGetStrategy)
	e.POST("/api/strategies", s.handleCreateStrategy)
	e.PUT("/api/strategies/:id", s.handleUpdateStrategy)
	e.DELETE("/api/strategies/:id", s.handleDeleteStrategy)
	e.POST("/api/strategies/:id/clone", s.handleCloneStrategy)
	e.POST("/api/strategies/validate", s.handleValidateStrategy)
	e.GET("/api/indicators", s.handleIndicators)
	e.GET("/api/backtests/membership", s.handleBacktestMembership)
	e.POST("/api/backtests", s.handleBacktest)
	e.GET("/api/backtests/jobs", s.handleBacktestJobs)
	e.GET("/api/backtests/jobs/:id", s.handleBacktestResult)
	e.POST("/api/backtests/jobs/:id/cancel", s.handleCancelBacktest)
	e.GET("/api/logs", s.handleLogs)
	e.GET("/ws", s.handleWS)
	return e
}

// StartSnapshotLoop 周期推送扫描器快照 + 状态（500ms）。
func (s *Server) StartSnapshotLoop(ctx context.Context) {
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			// 这里只构造界面推送。无订阅者时不扫描整张表，首帧由 handleWS 单发。
			if !s.hub.hasClients() {
				continue
			}
			s.broadcastSnapshot(ctx)
		}
	}
}

func (s *Server) broadcastSnapshot(ctx context.Context) {
	// Preserve WS ordering through delivery. Otherwise a delayed snapshot
	// could arrive after the new account's first status, reversing a switch.
	if s.accounts != nil {
		if !s.accountGate.TryRLock() {
			return
		}
		defer s.accountGate.RUnlock()
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if frame, ok := s.terminalSnapshot(ctx); ok {
		s.hub.BroadcastEvent("snapshot", frame)
	}
}
