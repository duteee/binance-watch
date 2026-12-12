package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/labstack/echo/v4"

	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

// 策略相关接口：策略定义 CRUD（文件存储）+ 校验 + 指标元数据 + 回测。
// 定义的合法性唯一来源是 strategyx.Compile，handlers 只做协议适配。

func (s *Server) stratStoreOr503(c echo.Context) (strategyx.StrategyStore, error) {
	if s.stratStore == nil {
		return nil, jsonErr(c, http.StatusServiceUnavailable, "策略存储未就绪")
	}
	return s.stratStore, nil
}

func (s *Server) handleListStrategies(c echo.Context) error {
	st, err := s.stratStoreOr503(c)
	if err != nil {
		return err
	}
	list, lerr := st.List()
	if lerr != nil {
		return jsonErr(c, http.StatusInternalServerError, lerr.Error())
	}
	if list == nil {
		list = []*strategyx.Strategy{}
	}
	return c.JSON(http.StatusOK, list)
}

func (s *Server) handleGetStrategy(c echo.Context) error {
	st, err := s.stratStoreOr503(c)
	if err != nil {
		return err
	}
	def, err := st.Get(c.Param("id"))
	if err != nil {
		return jsonErr(c, http.StatusNotFound, err.Error())
	}
	return c.JSON(http.StatusOK, def)
}

func (s *Server) handleCreateStrategy(c echo.Context) error {
	st, err := s.stratStoreOr503(c)
	if err != nil {
		return err
	}
	var def strategyx.Strategy
	if err := c.Bind(&def); err != nil {
		return jsonErr(c, http.StatusBadRequest, fmt.Sprintf("bad json: %v", err))
	}
	if def.ID == "" {
		return jsonErr(c, http.StatusBadRequest, "id is required")
	}
	if _, err := st.Get(def.ID); err == nil {
		return jsonErr(c, http.StatusConflict, "strategy id already exists")
	}
	if err := st.Save(&def); err != nil {
		slog.Warn("strategy create failed", "id", def.ID, "err", err)
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	slog.Info("strategy created", "id", def.ID, "name", def.Name, "timeframe", def.Timeframe, "enabled", def.Enabled)
	return c.JSON(http.StatusCreated, def)
}

func (s *Server) handleUpdateStrategy(c echo.Context) error {
	st, err := s.stratStoreOr503(c)
	if err != nil {
		return err
	}
	var def strategyx.Strategy
	if err := c.Bind(&def); err != nil {
		return jsonErr(c, http.StatusBadRequest, fmt.Sprintf("bad json: %v", err))
	}
	def.ID = c.Param("id")
	if err := st.Save(&def); err != nil {
		slog.Warn("strategy update failed", "id", def.ID, "err", err)
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	slog.Info("strategy updated", "id", def.ID, "name", def.Name, "version", def.Version, "enabled", def.Enabled)
	return c.JSON(http.StatusOK, def)
}

func (s *Server) handleDeleteStrategy(c echo.Context) error {
	st, err := s.stratStoreOr503(c)
	if err != nil {
		return err
	}
	if err := st.Delete(c.Param("id")); err != nil {
		slog.Warn("strategy delete failed", "id", c.Param("id"), "err", err)
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	slog.Info("strategy deleted", "id", c.Param("id"))
	return c.JSON(http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleCloneStrategy(c echo.Context) error {
	st, err := s.stratStoreOr503(c)
	if err != nil {
		return err
	}
	var body struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	_ = c.Bind(&body)
	src, err := st.Get(c.Param("id"))
	if err != nil {
		return jsonErr(c, http.StatusNotFound, err.Error())
	}
	clone := *src
	clone.ID = body.ID
	if clone.ID == "" {
		clone.ID = src.ID + "-copy"
	}
	if _, err := st.Get(clone.ID); err == nil {
		clone.ID = clone.ID + "-" + time.Now().Format("150405")
	}
	if body.Name != "" {
		clone.Name = body.Name
	} else {
		clone.Name = src.Name + " 副本"
	}
	clone.Enabled = false // 复制默认停用，避免误启用双跑
	clone.EntryRules = append([]strategyx.EntryRule(nil), src.EntryRules...)
	if err := st.Save(&clone); err != nil {
		slog.Warn("strategy clone failed", "from", src.ID, "to", clone.ID, "err", err)
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	slog.Info("strategy cloned", "from", src.ID, "to", clone.ID)
	return c.JSON(http.StatusCreated, clone)
}

func (s *Server) handleValidateStrategy(c echo.Context) error {
	var def strategyx.Strategy
	if err := c.Bind(&def); err != nil {
		return c.JSON(http.StatusOK, map[string]any{"ok": false, "error": fmt.Sprintf("bad json: %v", err)})
	}
	if _, err := strategyx.Compile(&def); err != nil {
		return c.JSON(http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
	}
	return c.JSON(http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleIndicators(c echo.Context) error {
	return c.JSON(http.StatusOK, strategyx.ListIndicators())
}

// ---- 回测 ----

type backtestRequest struct {
	StrategyID  string              `json:"strategyId"`
	Strategy    *strategyx.Strategy `json:"strategy,omitempty"` // 内联定义（未保存也可回测，编辑器试跑走这里）
	Symbol      string              `json:"symbol"`
	Interval    string              `json:"interval,omitempty"`
	StartTime   int64               `json:"startTime,omitempty"` // 秒
	EndTime     int64               `json:"endTime,omitempty"`   // 秒，0=最新
	Capital     float64             `json:"capital,omitempty"`
	FeeRate     float64             `json:"feeRate,omitempty"`
	SlippageBps float64             `json:"slippageBps,omitempty"`
}

const (
	backtestMaxBars   = 15000
	backtestPageLimit = 1000
)

func (s *Server) handleBacktest(c echo.Context) error {
	if s.klines == nil {
		return jsonErr(c, http.StatusServiceUnavailable, "行情源未就绪")
	}
	var req backtestRequest
	if err := c.Bind(&req); err != nil {
		return jsonErr(c, http.StatusBadRequest, fmt.Sprintf("bad json: %v", err))
	}
	if req.Symbol == "" {
		return jsonErr(c, http.StatusBadRequest, "symbol is required")
	}
	var def *strategyx.Strategy
	if req.Strategy != nil {
		def = req.Strategy
	} else {
		st, err := s.stratStoreOr503(c)
		if err != nil {
			return err
		}
		if req.StrategyID == "" {
			return jsonErr(c, http.StatusBadRequest, "strategyId or strategy is required")
		}
		def, err = st.Get(req.StrategyID)
		if err != nil {
			return jsonErr(c, http.StatusNotFound, err.Error())
		}
	}
	interval := req.Interval
	if interval == "" {
		interval = def.Timeframe
	}
	if interval == "" {
		interval = "1m"
	}
	if _, err := strategyx.Compile(def); err != nil {
		return jsonErr(c, http.StatusBadRequest, "invalid strategy: "+err.Error())
	}
	btStart := time.Now()
	candles, err := s.fetchBacktestCandles(c.Request().Context(), req.Symbol, interval, req.StartTime, req.EndTime)
	if err != nil {
		slog.Warn("backtest failed", "strategy", def.ID, "symbol", req.Symbol, "interval", interval, "err", err, "durationMs", time.Since(btStart).Milliseconds())
		return jsonErr(c, http.StatusBadGateway, err.Error())
	}
	if len(candles) == 0 {
		return jsonErr(c, http.StatusBadRequest, "no kline data in range")
	}
	// 回测周期与策略定义周期不一致时以请求周期为准（state 机按根数计持仓与冷却，
	// 口径在结果 interval 中明示，前端据此展示）。
	resDef := *def
	resDef.Timeframe = interval
	cs2, err := strategyx.Compile(&resDef)
	if err != nil {
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	res := strategyx.RunBacktest(cs2, strings.ToUpper(req.Symbol), candles, strategyx.BacktestOptions{
		Capital: req.Capital, FeeRate: req.FeeRate, SlippageBps: req.SlippageBps,
	})
	slog.Info("backtest done", "strategy", def.ID, "symbol", res.Symbol, "interval", res.Interval, "bars", res.Bars, "trades", len(res.Trades), "durationMs", time.Since(btStart).Milliseconds())
	return c.JSON(http.StatusOK, res)
}

// fetchBacktestCandles 向历史分页拉取 K 线（endTime 游标），拼成升序完整区间。
func (s *Server) fetchBacktestCandles(ctx context.Context, symbol, interval string, startSec, endSec int64) ([]model.Candle, error) {
	endMs := int64(0)
	if endSec > 0 {
		endMs = endSec * 1000
	}
	var pages [][]model.Candle
	total := 0
	for {
		page, err := s.klines.Klines(ctx, symbol, interval, backtestPageLimit, endMs)
		if err != nil {
			return nil, err
		}
		if len(page) == 0 {
			break
		}
		pages = append(pages, page)
		total += len(page)
		if len(page) < backtestPageLimit || total >= backtestMaxBars {
			break
		}
		earliest := page[0].TS
		if startSec > 0 && earliest <= startSec {
			break
		}
		endMs = earliest*1000 - 1
		if endMs <= 0 {
			break
		}
	}
	var out []model.Candle
	for i := len(pages) - 1; i >= 0; i-- {
		for _, cd := range pages[i] {
			if endSec > 0 && cd.TS > endSec {
				continue
			}
			if startSec > 0 && cd.TS < startSec {
				continue
			}
			out = append(out, cd)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TS < out[j].TS })
	// 去重（分页边界可能重叠）。
	dedup := out[:0]
	var prev int64 = -1
	for _, cd := range out {
		if cd.TS == prev {
			continue
		}
		prev = cd.TS
		dedup = append(dedup, cd)
	}
	return dedup, nil
}
