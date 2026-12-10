package api

import (
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/gorilla/websocket"
	"github.com/labstack/echo/v4"

	"binance-trader/internal/config"
)

func (s *Server) handleHealth(c echo.Context) error {
	return c.JSON(http.StatusOK, map[string]any{"ok": true, "ts": time.Now()})
}

func (s *Server) handleStatus(c echo.Context) error {
	return c.JSON(http.StatusOK, s.Status(c.Request().Context()))
}

func (s *Server) handleSymbols(c echo.Context) error {
	cfg := s.cfg.Get()
	snaps := s.engine.Snapshots(time.Now(), cfg.Strategy.VolumeSurgeWindowMin, s.mgr.HasPositionMap())
	return c.JSON(http.StatusOK, snaps)
}

func (s *Server) handleCandles(c echo.Context) error {
	sym := c.Param("symbol")
	limit := 60
	if v := c.QueryParam("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 300 {
			limit = n
		}
	}
	return c.JSON(http.StatusOK, s.engine.Candles(sym, limit))
}

func (s *Server) handleGetConfig(c echo.Context) error {
	return c.JSON(http.StatusOK, s.cfg.Get())
}

func (s *Server) handlePutConfig(c echo.Context) error {
	var patch config.Config
	if err := c.Bind(&patch); err != nil {
		return jsonErr(c, http.StatusBadRequest, fmt.Sprintf("bad json: %v", err))
	}
	// 以当前生效配置为基线合并前端提交字段（前端提交的是完整表单）；
	// 密钥与基址不接受 HTTP 修改（安全硬约束）。
	cur := s.cfg.Get()
	patch.Binance = cur.Binance
	patch.Server = cur.Server
	patch.Market.Feed = cur.Market.Feed
	patch.Market.Universe = cur.Market.Universe
	updated, err := s.cfg.Update(patch)
	if err != nil {
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	slog.Info("config hot-updated", "version", s.cfg.Version())
	s.hub.BroadcastEvent("status", s.Status(c.Request().Context()))
	s.hub.BroadcastEvent("config", updated)
	if s.OnUniverseRefresh != nil {
		go s.OnUniverseRefresh(c.Request().Context())
	}
	return c.JSON(http.StatusOK, updated)
}

func (s *Server) handleStrategyToggle(c echo.Context) error {
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := c.Bind(&body); err != nil {
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	cur := s.cfg.Get()
	cur.Strategy.Enabled = body.Enabled
	updated, err := s.cfg.Update(cur)
	if err != nil {
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	s.hub.BroadcastEvent("status", s.Status(c.Request().Context()))
	return c.JSON(http.StatusOK, updated)
}

func (s *Server) handleKillswitch(c echo.Context) error {
	var body struct {
		Halted bool `json:"halted"`
	}
	_ = c.Bind(&body)
	s.mgr.SetHalted(body.Halted, "前端手动操作")
	s.hub.BroadcastEvent("status", s.Status(c.Request().Context()))
	return c.JSON(http.StatusOK, s.Status(c.Request().Context()))
}

func (s *Server) handlePositions(c echo.Context) error {
	return c.JSON(http.StatusOK, s.mgr.Positions())
}

func (s *Server) handleClosePosition(c echo.Context) error {
	sym := c.Param("symbol")
	var body struct {
		Reason string `json:"reason"`
	}
	_ = c.Bind(&body)
	reason := body.Reason
	if reason == "" {
		reason = "手动平仓"
	}
	order, realized, err := s.mgr.ClosePosition(c.Request().Context(), sym, reason)
	if err != nil {
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	return c.JSON(http.StatusOK, map[string]any{"order": order, "realizedPnlUsdt": realized})
}

func (s *Server) handleCloseAll(c echo.Context) error {
	n := s.mgr.CloseAll(c.Request().Context(), "紧急全平")
	return c.JSON(http.StatusOK, map[string]any{"closed": n})
}

func (s *Server) handleManualOrder(c echo.Context) error {
	var body struct {
		Symbol string  `json:"symbol"`
		Side   string  `json:"side"`
		USDT   float64 `json:"usdt"`
	}
	if err := c.Bind(&body); err != nil || body.Symbol == "" {
		return jsonErr(c, http.StatusBadRequest, "symbol required")
	}
	order, err := s.mgr.OpenManual(c.Request().Context(), body.Symbol, body.Side, body.USDT)
	if err != nil {
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	return c.JSON(http.StatusOK, order)
}

func (s *Server) handleOrders(c echo.Context) error {
	return c.JSON(http.StatusOK, s.store.LoadRecentOrders(queryLimit(c, 100)))
}

func (s *Server) handleSignals(c echo.Context) error {
	return c.JSON(http.StatusOK, s.store.LoadRecentSignals(queryLimit(c, 100)))
}

func queryLimit(c echo.Context, def int) int {
	if v := c.QueryParam("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 1000 {
			return n
		}
	}
	return def
}

var upgrader = websocket.Upgrader{
	CheckOrigin:    func(r *http.Request) bool { return true },
	ReadBufferSize: 1024, WriteBufferSize: 4096,
}

func (s *Server) handleWS(c echo.Context) error {
	// Echo 的 ResponseWriter 需解包到真实连接才能 Hijack 升级 WebSocket。
	w := c.Response().Writer
	if u, ok := w.(interface{ Unwrap() http.ResponseWriter }); ok {
		w = u.Unwrap()
	}
	wsConn, err := upgrader.Upgrade(w, c.Request(), nil)
	if err != nil {
		slog.Warn("ws upgrade failed", "err", err)
		return nil
	}
	s.hub.Register(wsConn)
	defer s.hub.Unregister(wsConn)
	// 立即下发一次全量快照
	s.hub.BroadcastEvent("snapshot", map[string]any{
		"symbols": s.engine.Snapshots(time.Now(), s.cfg.Get().Strategy.VolumeSurgeWindowMin, s.mgr.HasPositionMap()),
		"status":  s.Status(c.Request().Context()),
	})
	for {
		if _, _, err := wsConn.ReadMessage(); err != nil {
			return nil
		}
	}
}
