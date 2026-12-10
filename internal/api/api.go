package api

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"

	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
)

// MarketReader 行情只读接口（DIP：api 层不直接依赖 market 引擎实现）。
type MarketReader interface {
	Metas() []model.SymbolMeta
	Snapshots(now time.Time, volWindowMin int, hasPos map[string]bool) []model.Snapshot
	Candles(symbol string, limit int) []model.Candle
	LastTickAge() time.Duration
}

// TradeManager 交易门面接口（DIP：api 层只依赖行为契约，不感知 Manager 实现）。
type TradeManager interface {
	Positions() []model.Position
	HasPositionMap() map[string]bool
	DailyPnL() float64
	Cash() float64
	Equity() float64
	Halted() bool
	SetHalted(halted bool, reason string)
	ClosePosition(ctx context.Context, symbol, reason string) (*model.Order, float64, error)
	CloseAll(ctx context.Context, reason string) int
	OpenManual(ctx context.Context, symbol, side string, usdt float64) (*model.Order, error)
}

// Server REST + WS 门面（Echo）。仅做协议适配与路由编排，状态组装在 status.go。
type Server struct {
	cfg        *config.Manager
	engine     MarketReader
	mgr        TradeManager
	store      store.Store
	hub        *Hub
	broker     execution.Broker
	bal        *balanceCache
	e          *echo.Echo
	FeedMode   atomic.Value // string: binance (real market feed)
	FeedStatus atomic.Value // connected | connecting | reconnecting

	// OnUniverseRefresh 配置变更后由组合根注入：按新过滤阈值重建监控池。
	OnUniverseRefresh func(ctx context.Context)
}

func NewServer(cfg *config.Manager, eng MarketReader, mgr TradeManager, st store.Store, hub *Hub, broker execution.Broker) *Server {
	s := &Server{cfg: cfg, engine: eng, mgr: mgr, store: st, hub: hub, broker: broker, bal: &balanceCache{}}
	s.FeedMode.Store("binance")
	s.FeedStatus.Store("connecting")
	s.e = s.buildEcho()
	return s
}

// Echo 返回已装配路由与中间件的 Echo 实例（组合根负责 Start/Shutdown）。
func (s *Server) Echo() *echo.Echo { return s.e }

func (s *Server) Hub() *Hub { return s.hub }

func (s *Server) SetFeed(mode, status string) {
	s.FeedMode.Store(mode)
	s.FeedStatus.Store(status)
}

func (s *Server) buildEcho() *echo.Echo {
	e := echo.New()
	e.HideBanner = true
	e.Use(middleware.Recover())
	e.Use(middleware.CORSWithConfig(middleware.CORSConfig{
		AllowOrigins: []string{"*"},
		AllowMethods: []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodOptions},
		AllowHeaders: []string{echo.HeaderContentType},
	}))
	e.GET("/api/health", s.handleHealth)
	e.GET("/api/status", s.handleStatus)
	e.GET("/api/symbols", s.handleSymbols)
	e.GET("/api/symbols/:symbol/candles", s.handleCandles)
	e.GET("/api/config", s.handleGetConfig)
	e.PUT("/api/config", s.handlePutConfig)
	e.POST("/api/strategy/toggle", s.handleStrategyToggle)
	e.POST("/api/killswitch", s.handleKillswitch)
	e.GET("/api/positions", s.handlePositions)
	e.POST("/api/positions/:symbol/close", s.handleClosePosition)
	e.POST("/api/positions/close-all", s.handleCloseAll)
	e.POST("/api/orders/manual", s.handleManualOrder)
	e.GET("/api/orders", s.handleOrders)
	e.GET("/api/signals", s.handleSignals)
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
			cfg := s.cfg.Get()
			ctx2, cancel := context.WithTimeout(ctx, 2*time.Second)
			st := s.Status(ctx2)
			cancel()
			s.hub.BroadcastEvent("snapshot", map[string]any{
				"symbols": s.engine.Snapshots(time.Now(), cfg.Strategy.VolumeSurgeWindowMin, s.mgr.HasPositionMap()),
				"status":  st,
			})
		}
	}
}
