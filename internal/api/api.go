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
	"binance-trader/internal/execution"
	"binance-trader/internal/hedge"
	"binance-trader/internal/model"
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
	SetHalted(halted bool, reason string)
	ExitPosition(ctx context.Context, exit execution.ExitRequest) (*model.Order, float64, error)
	CloseAll(ctx context.Context, reason string) int
	OpenManual(ctx context.Context, universe, symbol, side string, usdt float64) (*model.Order, error)
}

// KlinesFetcher 按需 K 线拉取接口（走势图数据源；权重受行情层统一追踪）。
// endTimeMs>0 时仅返回开盘时间 <= endTime 的 K 线，供前端向历史翻页。
type KlinesFetcher interface {
	Klines(ctx context.Context, symbol, interval string, limit int, endTimeMs int64) ([]model.Candle, error)
}

// Server REST + WS 门面（Echo）。仅做协议适配与路由编排，状态组装在 status.go。
type brokerBox struct {
	broker execution.Broker
	bal    *balanceCache
}
type Server struct {
	pair        *hedge.Service
	pairAccount *account.Monitor
	changeMu    sync.Mutex
	cfg         *config.Manager
	engine      MarketReader
	mgr         TradeManager
	store       store.Store
	hub         *Hub
	klinesVal   atomic.Value            // klinesBox，按需 K 线拉取（组合根注入当前行情源，原子替换防并发数据竞争）
	stratStore  strategyx.StrategyStore // 策略定义存储（组合根注入；nil 时策略接口 503）
	brokerVal   atomic.Value            // execution.Broker，SetBroker 运行时可换（市场切换）
	e           *echo.Echo
	feedMode    atomic.Value // string: binance (real market feed)
	feedStatus  atomic.Value // connected | connecting | reconnecting
	// weightUsed/weightLimit 由组合根经 SetWeightFuncs 注入（实例字段，原为包级全局变量，
	// 多 Server/测试场景互相覆盖；atomic.Value 保证并发读写安全）。
	weightUsed  atomic.Value // func() int
	weightLimit atomic.Value // func() int

	// OnUniverseRefresh 配置变更后由组合根注入：按新过滤阈值重建监控池。
	OnUniverseRefresh func()

	// OnUniverseSwitch 市场切换回调（组合根负责停旧流、重建通道与发现）。
	OnUniverseSwitch func(universe string) error

	// OnExecutionSwitch 执行模式变更回调（组合根负责按新配置重建 Broker）。
	OnExecutionSwitch func()

	// ActiveTargetsFn 返回策略活跃目标池（组合根从 liveRunner 注入）。
	activeTargetsVal atomic.Value // func() []model.ActiveTarget
}

func NewServer(cfg *config.Manager, eng MarketReader, mgr TradeManager, st store.Store, hub *Hub, broker execution.Broker) *Server {
	s := &Server{cfg: cfg, engine: eng, mgr: mgr, store: st, hub: hub}
	s.SetBroker(broker)
	s.feedMode.Store("binance")
	s.feedStatus.Store("connecting")
	DefaultLogHub().Subscribe(s.hub.broadcastLogEntry)
	s.e = s.buildEcho()
	return s
}

// Echo 返回已装配路由与中间件的 Echo 实例（组合根负责 Start/Shutdown）。
func (s *Server) Echo() *echo.Echo { return s.e }

type klinesBox struct {
	f KlinesFetcher
}

// SetKlinesFetcher 注入当前行情源的 K 线拉取器（市场切换重建行情源时组合根同步更新）。
func (s *Server) SetKlinesFetcher(f KlinesFetcher) { s.klinesVal.Store(klinesBox{f: f}) }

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
	s.riskRoutes(e)
	e.GET("/api/risk", func(c echo.Context) error { return c.JSON(http.StatusOK, s.mgr.RiskSnapshot()) })
	e.GET("/api/health", s.handleHealth)
	e.GET("/api/status", s.handleStatus)
	e.GET("/api/snapshot", s.handleSnapshot)
	e.GET("/api/symbols", s.handleSymbols)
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
	e.POST("/api/backtests", s.handleBacktest)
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
			ctx2, cancel := context.WithTimeout(ctx, 2*time.Second)
			frame, ok := s.terminalSnapshot(ctx2)
			cancel()
			if ok {
				s.hub.BroadcastEvent("snapshot", frame)
			}
		}
	}
}
