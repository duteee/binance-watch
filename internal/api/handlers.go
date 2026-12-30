package api

import (
	"encoding/json"
	"errors"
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
	now := time.Now()
	snaps := s.engine.Snapshots(now, cfg.Scanner.VolumeSurgeWindowMin, cfg.ScannerWindows(), cfg.VolatilityWindow(), s.manager().HasPositionMap())
	if s.accounts != nil {
		s.accounts.Active().Signals.Apply(snaps, cfg.Market.Universe, now)
	}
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
	s.changeMu.Lock()
	cfg := s.cfg.Get()
	if s.accounts != nil {
		cfg = s.accounts.Active().Config(cfg)
	}
	s.changeMu.Unlock()
	c.Response().Header().Set("ETag", settingsTag(cfg))
	return c.JSON(http.StatusOK, publicConfig(cfg))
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
	updated, refreshStatus, err := s.applySettingsIfCurrent(patch, c.Request().Header.Get("If-Match"))
	if errors.Is(err, errStaleSettings) {
		return jsonErr(c, http.StatusPreconditionFailed, err.Error())
	}
	if err != nil {
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	if refreshStatus {
		s.hub.BroadcastEvent("status", s.Status(c.Request().Context()))
	}
	c.Response().Header().Set("ETag", settingsTag(updated))
	return c.JSON(http.StatusOK, publicConfig(updated))
}

func (s *Server) handleKillswitch(c echo.Context) error {
	var body struct {
		Halted *bool  `json:"halted"`
		Mode   string `json:"mode"`
	}
	if err := c.Bind(&body); err != nil {
		return jsonErr(c, http.StatusBadRequest, fmt.Sprintf("bad json: %v", err))
	}
	if body.Halted == nil {
		return jsonErr(c, 400, "缺少明确的暂停或恢复指令")
	}
	if d, ok := s.tradingDesk(); ok && !*body.Halted && body.Mode != d.Mode() {
		return jsonErr(c, 409, "请确认当前交易环境后恢复")
	}
	ctx, done, err := s.acceptCommand(c)
	if err != nil {
		return err
	}
	defer done()
	if *body.Halted {
		pauseErr := s.manager().PauseEntries("前端手动暂停")
		if s.pair != nil {
			if err := s.pair.Command(ctx, hedge.Control{Action: "pause", Confirm: s.pair.Mode() + "-pause"}); err != nil {
				pauseErr = errors.Join(pauseErr, err)
			}
		}
		if pauseErr != nil {
			s.hub.BroadcastEvent("status", s.Status(ctx))
			return jsonErr(c, http.StatusConflict, pauseErr.Error())
		}
	} else if err := s.manager().Resume("前端人工核对"); err != nil {
		return jsonErr(c, 409, err.Error())
	}
	status := s.Status(c.Request().Context())
	s.hub.BroadcastEvent("status", status)
	return c.JSON(http.StatusOK, status)
}

func (s *Server) handlePositions(c echo.Context) error {
	return c.JSON(http.StatusOK, s.manager().Positions())
}

func (s *Server) handleClosePosition(c echo.Context) error {
	sym := c.Param("symbol")
	var body struct {
		Reason        string    `json:"reason"`
		EntryTS       time.Time `json:"entryTs"`
		EntryClientID string    `json:"entryClientId"`
		ExpectedQty   float64   `json:"expectedQty"`
	}
	if err := c.Bind(&body); err != nil || body.EntryTS.IsZero() {
		return jsonErr(c, http.StatusBadRequest, "请刷新持仓后重新确认平仓，缺少有效的 entryTs")
	}
	if _, multi := s.tradingDesk(); multi && body.ExpectedQty <= 0 {
		return jsonErr(c, 400, "缺少确认时的持仓数量")
	}
	reason := body.Reason
	if reason == "" {
		reason = "手动平仓"
	}
	ctx, done, err := s.acceptCommand(c)
	if err != nil {
		return err
	}
	defer done()
	order, realized, err := s.manager().ExitPosition(ctx, execution.ExitRequest{
		Symbol: sym, Reason: reason, Fraction: 1, EntryTS: body.EntryTS, EntryClientID: body.EntryClientID, ExpectedQty: body.ExpectedQty,
	})
	if err != nil {
		slog.Warn("manual close rejected", "symbol", sym, "reason", reason, "err", err)
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	slog.Info("manual close done", "symbol", sym, "reason", reason, "realizedPnlUsdt", realized)
	return c.JSON(http.StatusOK, map[string]any{"order": order, "realizedPnlUsdt": realized})
}

func (s *Server) handleCloseAll(c echo.Context) error {
	if d, ok := s.tradingDesk(); ok {
		var req struct {
			Mode string `json:"mode"`
		}
		if c.Bind(&req) != nil || req.Mode != d.Mode() {
			return jsonErr(c, 409, "请确认当前交易环境后全平")
		}
	}
	if s.pair != nil && s.pair.Mode() == "live" {
		return jsonErr(c, 409, "请在存量退出页面单独确认双腿紧急退出")
	}
	// 全平可能需要逐单撤销和逐仓退出，仅沿用各次网络调用的超时。
	ctx, done, err := s.acceptTimed(c, 0)
	if err != nil {
		return err
	}
	defer done()
	n := s.manager().CloseAll(ctx, "紧急全平")
	slog.Warn("close all executed from UI", "closed", n)
	risk := s.manager().RiskSnapshot()
	result := echo.Map{"closed": n, "risk": risk}
	if risk.Locks["storage"] != "" {
		// CloseAll must still attempt exits on a storage fault. Never invite
		// an automatic retry or report that its emergency lock is durable.
		result["error"] = "已尝试紧急退出，账本写入异常，停开或成交状态可能未保存，请核对委托和剩余持仓"
		return c.JSON(http.StatusConflict, result)
	}
	return c.JSON(http.StatusOK, result)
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
	ctx, done, err := s.acceptCommand(c)
	if err != nil {
		return err
	}
	defer done()
	order, err := s.manager().OpenManual(ctx, body.Universe, body.Symbol, body.Side, body.USDT)
	if err != nil {
		slog.Warn("manual order rejected", "symbol", body.Symbol, "side", body.Side, "usdt", body.USDT, "err", err)
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	slog.Info("manual order placed", "symbol", order.Symbol, "side", order.Side, "orderId", order.ID, "status", order.Status)
	return c.JSON(http.StatusOK, order)
}

func (s *Server) handleOrders(c echo.Context) error {
	return c.JSON(http.StatusOK, s.journal().LoadRecentOrders(queryLimit(c, 100)))
}

func (s *Server) handleSignals(c echo.Context) error {
	return c.JSON(http.StatusOK, s.journal().LoadRecentSignals(queryLimit(c, 100)))
}

func (s *Server) handleTrades(c echo.Context) error {
	if as, ok := s.journal().(store.AuditStore); ok {
		rows := as.LoadRecentTrades(queryLimit(c, 200))
		for i := range rows {
			s.reviewRanges.Apply(&rows[i])
		}
		return c.JSON(http.StatusOK, rows)
	}
	return c.JSON(http.StatusOK, []model.TradeRecord{})
}

func (s *Server) handleAudit(c echo.Context) error {
	if as, ok := s.journal().(store.AuditStore); ok {
		return c.JSON(http.StatusOK, as.LoadRecentAudits(queryLimit(c, 300)))
	}
	return c.JSON(http.StatusOK, []model.AuditEvent{})
}

func (s *Server) handleActiveTargets(c echo.Context) error {
	return c.JSON(http.StatusOK, s.currentActiveTargets())
}

func (s *Server) handleRadar(c echo.Context) error {
	c.Response().Header().Set("Cache-Control", "no-store")
	universe := s.cfg.Get().Market.Universe
	if requested := c.QueryParam("universe"); requested != "" && requested != universe {
		return jsonErr(c, http.StatusConflict, "行情市场已切换")
	}
	if s.radar == nil {
		return jsonErr(c, http.StatusServiceUnavailable, "异动历史未启用")
	}
	rows, failed := s.radar.Recent(universe, queryLimit(c, 200))
	return c.JSON(http.StatusOK, echo.Map{"universe": universe, "events": rows, "storageError": failed})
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

// handleWS 行情推送连接。仅接受当前浏览标的提示，断开即注销。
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
	wsConn.SetReadLimit(1024)
	// 立即向新连接下发一次全量快照（旧实现误用 BroadcastEvent 广播全场，每次新连接都扰动所有客户端）。
	func() {
		s.accountGate.RLock()
		defer s.accountGate.RUnlock()
		if frame, ok := s.terminalSnapshot(c.Request().Context()); ok {
			client.sendEvent(wsEvent{Type: "snapshot", Data: frame})
		}
		targets := wsEvent{Type: "activeTargets", Data: s.currentActiveTargets()}
		if s.accounts != nil {
			targets.AccountRevision = s.accounts.Active().Revision
		}
		client.sendEvent(targets)
	}()
	for {
		kind, data, err := wsConn.ReadMessage()
		if err != nil {
			return nil
		}
		if kind == websocket.TextMessage {
			s.hub.recordView(client, data)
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
	return s.withRoutingChange(func() (execution.Broker, error) {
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
