package api

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/gorilla/websocket"
	"github.com/labstack/echo/v4"

	"binance-trader/internal/execution"
	"binance-trader/internal/hedge"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
	"binance-trader/internal/strategyx"
)

// 本文件均为 Echo 处理函数：只做参数绑定与响应组装，业务调用收敛到 MarketReader/TradeManager 接口。
func (s *Server) handleHealth(c echo.Context) error {
	return c.JSON(http.StatusOK, map[string]any{"ok": true, "ts": time.Now()})
}

func (s *Server) handleStatus(c echo.Context) error {
	return c.JSON(http.StatusOK, s.Status(c.Request().Context()))
}

func (s *Server) handleSnapshot(c echo.Context) error {
	frame, ok := s.terminalSnapshot(c.Request().Context())
	if !ok {
		return jsonErr(c, http.StatusConflict, "配置更新中，请刷新行情")
	}
	return c.JSON(http.StatusOK, frame)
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
	var body map[string]json.RawMessage
	if err := c.Bind(&body); err != nil {
		return jsonErr(c, http.StatusBadRequest, fmt.Sprintf("bad json: %v", err))
	}
	patch, err := decodeSettings(body)
	if err != nil {
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	updated, err := s.applySettings(patch)
	if err != nil {
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	s.hub.BroadcastEvent("status", s.Status(c.Request().Context()))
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
	status := s.Status(c.Request().Context())
	s.hub.BroadcastEvent("status", status)
	return c.JSON(http.StatusOK, status)
}

func (s *Server) handlePositions(c echo.Context) error {
	return c.JSON(http.StatusOK, s.mgr.Positions())
}

func (s *Server) handleClosePosition(c echo.Context) error {
	sym := c.Param("symbol")
	var body struct {
		Reason        string    `json:"reason"`
		EntryTS       time.Time `json:"entryTs"`
		EntryClientID string    `json:"entryClientId"`
	}
	if err := c.Bind(&body); err != nil || body.EntryTS.IsZero() {
		return jsonErr(c, http.StatusBadRequest, "请刷新持仓后重新确认平仓，缺少有效的 entryTs")
	}
	reason := body.Reason
	if reason == "" {
		reason = "手动平仓"
	}
	order, realized, err := s.mgr.ExitPosition(c.Request().Context(), execution.ExitRequest{
		Symbol: sym, Reason: reason, Fraction: 1, EntryTS: body.EntryTS, EntryClientID: body.EntryClientID,
	})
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
		Universe string  `json:"universe"`
		Symbol   string  `json:"symbol"`
		Side     string  `json:"side"`
		USDT     float64 `json:"usdt"`
	}
	if err := c.Bind(&body); err != nil || body.Symbol == "" {
		return jsonErr(c, http.StatusBadRequest, "symbol required")
	}
	order, err := s.mgr.OpenManual(c.Request().Context(), body.Universe, body.Symbol, body.Side, body.USDT)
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
	if frame, ok := s.terminalSnapshot(c.Request().Context()); ok {
		client.sendEvent("snapshot", frame)
	}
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
	if err := s.switchUniverse(body.Universe); err != nil {
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	return c.JSON(http.StatusOK, s.Status(c.Request().Context()))
}

func (s *Server) switchUniverse(universe string) error {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	return s.mgr.WithRoutingChange(func() (execution.Broker, error) {
		if err := s.OnUniverseSwitch(universe); err != nil {
			return nil, err
		}
		return s.CurrentBroker(), nil
	})
}

func (s *Server) handleKlines(c echo.Context) error {
	kf, err := s.marketKlines(c.QueryParam("universe"))
	if err != nil {
		return err
	}
	sym := c.Param("symbol")
	interval := c.QueryParam("interval")
	if strategyx.IntervalMinutes(interval) == 0 {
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
