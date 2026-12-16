package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/gorilla/websocket"
	"github.com/labstack/echo/v4"

	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/hedge"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
)

// 本文件均为 Echo 处理函数：只做参数绑定与响应组装，业务调用收敛到 MarketReader/TradeManager 接口。
func (s *Server) handleHealth(c echo.Context) error {
	return c.JSON(http.StatusOK, map[string]any{"ok": true, "ts": time.Now()})
}

func (s *Server) handleStatus(c echo.Context) error {
	return c.JSON(http.StatusOK, s.Status(c.Request().Context()))
}

func (s *Server) handleSymbols(c echo.Context) error {
	cfg := s.cfg.Get()
	snaps := s.engine.Snapshots(time.Now(), cfg.Scanner.VolumeSurgeWindowMin, cfg.ScannerWindows(), cfg.VolatilityWindow(), s.mgr.HasPositionMap())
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
	return c.JSON(http.StatusOK, publicConfig(s.cfg.Get()))
}

func (s *Server) handlePutConfig(c echo.Context) error {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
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
	var updated config.Config
	apply := func() (execution.Broker, error) {
		var err error
		updated, err = s.cfg.Update(patch)
		if err != nil {
			return nil, err
		}
		if cur.Execution != updated.Execution && s.OnExecutionSwitch != nil {
			s.OnExecutionSwitch()
			return s.CurrentBroker(), nil
		}
		return nil, nil
	}
	var err error
	if cur.Execution != patch.Execution {
		err = s.mgr.WithRoutingChange(apply)
	} else {
		_, err = apply()
	}
	if err != nil {
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	slog.Info("config hot-updated", "version", s.cfg.Version())
	s.hub.BroadcastEvent("status", s.Status(c.Request().Context()))
	s.hub.BroadcastEvent("config", publicConfig(updated))
	if s.OnUniverseRefresh != nil {
		// 用独立后台上下文：绑定请求上下文会在响应返回瞬间被取消，刷新必然失败。
		go s.OnUniverseRefresh(context.Background())
	}
	return c.JSON(http.StatusOK, publicConfig(updated))
}

func (s *Server) handleKillswitch(c echo.Context) error {
	var body struct {
		Halted *bool `json:"halted"`
	}
	if err := c.Bind(&body); err != nil {
		return jsonErr(c, http.StatusBadRequest, fmt.Sprintf("bad json: %v", err))
	}
	if body.Halted == nil {
		return jsonErr(c, 400, "缺少明确的暂停或恢复指令")
	}
	if *body.Halted {
		s.mgr.SetHalted(true, "前端手动暂停")
		if s.pair != nil {
			if err := s.pair.Command(c.Request().Context(), hedge.Control{Action: "pause", Confirm: s.pair.Mode() + "-pause"}); err != nil {
				return jsonErr(c, 409, err.Error())
			}
		}
	} else if err := s.mgr.Resume("前端人工核对"); err != nil {
		return jsonErr(c, 409, err.Error())
	}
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
	if c.Request().ContentLength > 0 {
		if err := c.Bind(&body); err != nil {
			return jsonErr(c, http.StatusBadRequest, fmt.Sprintf("bad json: %v", err))
		}
	}
	reason := body.Reason
	if reason == "" {
		reason = "手动平仓"
	}
	order, realized, err := s.mgr.ClosePosition(c.Request().Context(), sym, reason)
	if err != nil {
		slog.Warn("manual close rejected", "symbol", sym, "reason", reason, "err", err)
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	slog.Info("manual close done", "symbol", sym, "reason", reason, "realizedPnlUsdt", realized)
	return c.JSON(http.StatusOK, map[string]any{"order": order, "realizedPnlUsdt": realized})
}

func (s *Server) handleCloseAll(c echo.Context) error {
	if s.pair != nil && s.pair.Mode() == "live" {
		return jsonErr(c, 409, "请在存量退出页面单独确认双腿紧急退出")
	}
	n := s.mgr.CloseAll(c.Request().Context(), "紧急全平")
	slog.Warn("close all executed from UI", "closed", n)
	return c.JSON(http.StatusOK, map[string]any{"closed": n, "risk": s.mgr.RiskSnapshot()})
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
		slog.Warn("manual order rejected", "symbol", body.Symbol, "side", body.Side, "usdt", body.USDT, "err", err)
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	slog.Info("manual order placed", "symbol", order.Symbol, "side", order.Side, "orderId", order.ID, "status", order.Status)
	return c.JSON(http.StatusOK, order)
}

func (s *Server) handleOrders(c echo.Context) error {
	return c.JSON(http.StatusOK, s.store.LoadRecentOrders(queryLimit(c, 100)))
}

func (s *Server) handleSignals(c echo.Context) error {
	return c.JSON(http.StatusOK, s.store.LoadRecentSignals(queryLimit(c, 100)))
}

func (s *Server) handleTrades(c echo.Context) error {
	if as, ok := s.store.(store.AuditStore); ok {
		return c.JSON(http.StatusOK, as.LoadRecentTrades(queryLimit(c, 200)))
	}
	return c.JSON(http.StatusOK, []model.TradeRecord{})
}

func (s *Server) handleAudit(c echo.Context) error {
	if as, ok := s.store.(store.AuditStore); ok {
		return c.JSON(http.StatusOK, as.LoadRecentAudits(queryLimit(c, 300)))
	}
	return c.JSON(http.StatusOK, []model.AuditEvent{})
}

func (s *Server) handleActiveTargets(c echo.Context) error {
	return c.JSON(http.StatusOK, s.currentActiveTargets())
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
	CheckOrigin:    validOrigin,
	ReadBufferSize: 1024, WriteBufferSize: 4096,
}

// handleWS 单向推送连接：解包 ResponseWriter 后升级，存活期间只读客户端消息，断开即注销。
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
	client := s.hub.Register(wsConn)
	defer s.hub.Unregister(client)
	// 立即向新连接下发一次全量快照（旧实现误用 BroadcastEvent 广播全场，每次新连接都扰动所有客户端）。
	client.sendEvent("snapshot", map[string]any{
		"symbols": s.engine.Snapshots(time.Now(), s.cfg.Get().Scanner.VolumeSurgeWindowMin, s.cfg.Get().ScannerWindows(), s.cfg.Get().VolatilityWindow(), s.mgr.HasPositionMap()),
		"status":  s.Status(c.Request().Context()),
	})
	client.sendEvent("activeTargets", s.currentActiveTargets())
	for {
		if _, _, err := wsConn.ReadMessage(); err != nil {
			return nil
		}
	}
}

func (s *Server) handleSwitchUniverse(c echo.Context) error {
	var body struct {
		Universe string `json:"universe"`
	}
	if err := c.Bind(&body); err != nil || body.Universe == "" {
		return jsonErr(c, http.StatusBadRequest, "universe required")
	}
	if s.OnUniverseSwitch == nil {
		return jsonErr(c, http.StatusInternalServerError, "universe switching not wired")
	}
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	if err := s.mgr.WithRoutingChange(func() (execution.Broker, error) {
		if err := s.OnUniverseSwitch(body.Universe); err != nil {
			return nil, err
		}
		return s.CurrentBroker(), nil
	}); err != nil {
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	return c.JSON(http.StatusOK, s.Status(c.Request().Context()))
}

func (s *Server) handleKlines(c echo.Context) error {
	kf := s.currentKlines()
	if kf == nil {
		return jsonErr(c, http.StatusServiceUnavailable, "行情源未就绪")
	}
	sym := c.Param("symbol")
	interval := c.QueryParam("interval")
	switch interval {
	case "1m", "3m", "5m", "15m", "30m", "1h", "2h", "4h", "6h", "12h", "1d", "1w":
	default:
		interval = "15m"
	}
	limit := 96
	if v := c.QueryParam("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 1000 {
			limit = n
		}
	}
	// endTime（毫秒）：前端向历史翻页时传「已加载最早一根开盘时间-1ms」；缺省/非法则拉最新一页。
	var endTimeMs int64
	if v := c.QueryParam("endTime"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			endTimeMs = n
		}
	}
	candles, err := kf.Klines(c.Request().Context(), sym, interval, limit, endTimeMs)
	if err != nil {
		return jsonErr(c, http.StatusBadGateway, err.Error())
	}
	return c.JSON(http.StatusOK, candles)
}

func publicConfig(c config.Config) config.Config {
	c.Notify.WebhookURL = ""
	c.Market.ProxyURL = ""
	return c
}
