package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"

	"binance-trader/internal/model"
	"binance-trader/internal/strategyx"
)

// 策略相关接口：策略定义 CRUD + 校验 + 指标元数据 + 回测。
// 定义的合法性唯一来源是 strategyx.Compile，handlers 只做协议适配。

func (s *Server) stratStoreOr503() (strategyx.StrategyStore, error) {
	st := s.strategies()
	if st == nil {
		return nil, echo.NewHTTPError(http.StatusServiceUnavailable, "策略存储未就绪")
	}
	return st, nil
}

func (s *Server) handleListStrategies(c echo.Context) error {
	st, err := s.stratStoreOr503()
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
	st, err := s.stratStoreOr503()
	if err != nil {
		return err
	}
	def, err := st.Get(c.Param("id"))
	if err != nil {
		return jsonErr(c, http.StatusNotFound, err.Error())
	}
	return c.JSON(http.StatusOK, def)
}

func (s *Server) validateLiveTriggers(def *strategyx.Strategy) error {
	if err := def.ValidateLiveTriggers(s.cfg.Get().Market.Universe); err != nil {
		return err
	}
	if def.Scope.Type != "symbol" || def.SupportsContract("") {
		return nil
	}
	contracts := make(map[string]string)
	for _, meta := range s.engine.Metas() {
		contracts[meta.Symbol] = meta.ContractType
	}
	for _, symbol := range def.Scope.Symbols {
		if !def.SupportsContract(contracts[strings.ToUpper(strings.TrimSpace(symbol))]) {
			return fmt.Errorf("%s 未确认为永续合约，无法使用资金费率事件，请核对监控池与标的", symbol)
		}
	}
	return nil
}

func (s *Server) handleCreateStrategy(c echo.Context) error {
	st, err := s.stratStoreOr503()
	if err != nil {
		return err
	}
	var def strategyx.Strategy
	if err := bindStrategyDraft(c, &def); err != nil {
		return jsonErr(c, http.StatusBadRequest, fmt.Sprintf("bad json: %v", err))
	}
	if def.ID == "" {
		return jsonErr(c, http.StatusBadRequest, "id is required")
	}
	if def.Enabled && def.UsesEvents() {
		if err := s.validateLiveTriggers(&def); err != nil {
			return jsonErr(c, http.StatusBadRequest, err.Error())
		}
	}
	if err := st.Create(&def); err != nil {
		if errors.Is(err, os.ErrExist) {
			return jsonErr(c, http.StatusConflict, "strategy id already exists")
		}
		slog.Warn("strategy create failed", "id", def.ID, "err", err)
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	slog.Info("strategy created", "id", def.ID, "name", def.Name, "timeframe", def.Timeframe, "enabled", def.Enabled)
	s.hub.BroadcastEvent("status", s.Status(c.Request().Context()))
	return c.JSON(http.StatusCreated, def)
}

// The file-backed store still accepts its historical, unversioned commands.
type versionedStrategyStore interface {
	UpdateDraft(def *strategyx.Strategy, expectedEnabled *bool) error
	DeleteVersion(id string, version int) error
}

func strategyWriteError(c echo.Context, st strategyx.StrategyStore, err error) error {
	if _, ok := st.(versionedStrategyStore); !ok {
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	switch {
	case errors.Is(err, strategyx.ErrStrategyVersionConflict), errors.Is(err, strategyx.ErrStrategyInUse), errors.Is(err, strategyx.ErrActivationConflict):
		return jsonErr(c, http.StatusConflict, err.Error())
	case errors.Is(err, os.ErrNotExist):
		return jsonErr(c, http.StatusNotFound, "策略不存在或已删除")
	default:
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
}

func (s *Server) handleUpdateStrategy(c echo.Context) error {
	st, err := s.stratStoreOr503()
	if err != nil {
		return err
	}
	var body struct {
		strategyx.Strategy
		Version         *int  `json:"version"` // zero is a valid migrated version
		Enabled         *bool `json:"enabled"`
		ExpectedEnabled *bool `json:"expectedEnabled"`
	}
	if err := bindStrategyDraft(c, &body); err != nil {
		return jsonErr(c, http.StatusBadRequest, fmt.Sprintf("bad json: %v", err))
	}
	def := body.Strategy
	if body.Version != nil {
		def.Version = *body.Version
	}
	if body.Enabled != nil {
		def.Enabled = *body.Enabled
	}
	def.ID = c.Param("id")
	if def.Enabled && def.UsesEvents() {
		if err := s.validateLiveTriggers(&def); err != nil {
			return jsonErr(c, http.StatusBadRequest, err.Error())
		}
	}
	if library, ok := st.(versionedStrategyStore); ok {
		if body.Version == nil || def.Version < 0 || body.Enabled == nil {
			return jsonErr(c, http.StatusBadRequest, "请明确提交策略版本和当前账户的启用状态")
		}
		if body.ID != "" && body.ID != def.ID {
			return jsonErr(c, http.StatusBadRequest, "策略编号与请求路径不一致")
		}
		err = library.UpdateDraft(&def, body.ExpectedEnabled)
	} else {
		err = st.Save(&def)
	}
	if err != nil {
		slog.Warn("strategy update failed", "id", def.ID, "err", err)
		return strategyWriteError(c, st, err)
	}
	slog.Info("strategy updated", "id", def.ID, "name", def.Name, "version", def.Version, "enabled", def.Enabled)
	if desk, ok := s.tradingDesk(); ok {
		desk.RecheckStrategyEntries()
	}
	s.hub.BroadcastEvent("status", s.Status(c.Request().Context()))
	return c.JSON(http.StatusOK, def)
}

func (s *Server) handleDeleteStrategy(c echo.Context) error {
	st, err := s.stratStoreOr503()
	if err != nil {
		return err
	}
	if library, ok := st.(versionedStrategyStore); ok {
		values := c.QueryParams()["version"]
		if len(values) != 1 {
			return jsonErr(c, http.StatusBadRequest, "删除时请提供当前策略版本")
		}
		version, parseErr := strconv.Atoi(values[0])
		if parseErr != nil || version < 0 {
			return jsonErr(c, http.StatusBadRequest, "策略版本必须是非负整数")
		}
		err = library.DeleteVersion(c.Param("id"), version)
	} else {
		err = st.Delete(c.Param("id"))
	}
	if err != nil {
		slog.Warn("strategy delete failed", "id", c.Param("id"), "err", err)
		return strategyWriteError(c, st, err)
	}
	slog.Info("strategy deleted", "id", c.Param("id"))
	if desk, ok := s.tradingDesk(); ok {
		desk.RecheckStrategyEntries()
	}
	s.hub.BroadcastEvent("status", s.Status(c.Request().Context()))
	return c.JSON(http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleCloneStrategy(c echo.Context) error {
	st, err := s.stratStoreOr503()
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
	if body.Name != "" {
		clone.Name = body.Name
	} else {
		clone.Name = src.Name + " 副本"
	}
	clone.Enabled = false // 复制默认停用，避免误启用双跑
	err = st.Create(&clone)
	if errors.Is(err, os.ErrExist) && body.ID == "" {
		clone.ID += "-" + time.Now().Format("150405")
		err = st.Create(&clone)
	}
	if errors.Is(err, os.ErrExist) {
		return jsonErr(c, http.StatusConflict, "strategy id already exists")
	}
	if err != nil {
		slog.Warn("strategy clone failed", "from", src.ID, "to", clone.ID, "err", err)
		return jsonErr(c, http.StatusBadRequest, err.Error())
	}
	slog.Info("strategy cloned", "from", src.ID, "to", clone.ID)
	return c.JSON(http.StatusCreated, clone)
}

func (s *Server) handleValidateStrategy(c echo.Context) error {
	var def strategyx.Strategy
	if err := bindStrategyDraft(c, &def); err != nil {
		return c.JSON(http.StatusOK, map[string]any{"ok": false, "error": fmt.Sprintf("bad json: %v", err)})
	}
	cs, err := strategyx.Compile(&def)
	if err != nil {
		return c.JSON(http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
	}
	if err := def.ValidateLiveTimeframe(); err != nil {
		return c.JSON(http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
	}
	cs.NoteWorkflowMarket(s.cfg.Get().Market.Universe)
	if def.UsesEvents() {
		if err := s.validateLiveTriggers(&def); err != nil {
			if def.Enabled {
				return c.JSON(http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			}
			cs.Warnings = append(cs.Warnings, err.Error())
		}
	}
	if len(cs.Warnings) > 0 {
		return c.JSON(http.StatusOK, map[string]any{"ok": true, "warnings": cs.Warnings})
	}
	return c.JSON(http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleIndicators(c echo.Context) error {
	return c.JSON(http.StatusOK, strategyx.ListIndicators())
}

// ---- 回测 ----

// 返回归档覆盖的首尾 UTC 秒（含两端）。中间仍可能存在缺口，实际回测按每个收盘时刻检查。
func (s *Server) handleBacktestMembership(c echo.Context) error {
	c.Response().Header().Set("Cache-Control", "no-store")
	universe := s.cfg.Get().Market.Universe
	if requested := c.QueryParam("universe"); requested != "" && requested != universe {
		return jsonErr(c, http.StatusConflict, "行情市场已切换")
	}
	reader, enabled := s.poolHistory.(poolHistoryInfo)
	var first, last int64
	if enabled {
		var err error
		first, last, err = reader.Info(universe)
		if universe != s.cfg.Get().Market.Universe {
			return jsonErr(c, http.StatusConflict, "行情市场已切换")
		}
		if err != nil {
			slog.Warn("read monitoring pool history bounds failed", "universe", universe, "err", err)
			return jsonErr(c, http.StatusInternalServerError, "读取历史监控池时间范围失败")
		}
	}
	return c.JSON(http.StatusOK, echo.Map{
		"universe": universe, "enabled": enabled, "available": first != 0 || last != 0,
		"firstAt": first, "lastAt": last,
	})
}

type backtestRequest struct {
	Execution            *strategyx.ReplayExecution    `json:"execution,omitempty"`
	AdditionalStrategies []*strategyx.CompiledStrategy `json:"-"`
	EventReplay          *strategyx.EventReplay        `json:"eventReplay,omitempty"`
	Universe             string                        `json:"universe,omitempty"`
	StrategyID           string                        `json:"strategyId"`
	Strategy             *strategyx.Strategy           `json:"strategy,omitempty"` // 内联定义（未保存也可回测，编辑器试跑走这里）
	Symbol               string                        `json:"symbol"`
	Portfolio            *strategyx.PortfolioOptions   `json:"portfolio,omitempty"`
	Membership           *membershipRequest            `json:"membership,omitempty"`
	Interval             string                        `json:"interval,omitempty"`
	StartTime            int64                         `json:"startTime,omitempty"` // 秒
	EndTime              int64                         `json:"endTime,omitempty"`   // 秒，0=最新
	Capital              float64                       `json:"capital,omitempty"`
	FeeRate              float64                       `json:"feeRate,omitempty"`
	SlippageBps          float64                       `json:"slippageBps,omitempty"`
	IncludeCandles       bool                          `json:"includeCandles,omitempty"` // 同步返回回测区间 K 线，避免图表额外消耗权重重复拉取
}

const (
	backtestMaxBars   = 15000
	backtestPageLimit = 1000
)

func (s *Server) handleBacktest(c echo.Context) error {
	jobs, st, err := s.backtestScope(c)
	if err != nil {
		return err
	}
	var req backtestRequest
	c.Request().Body = http.MaxBytesReader(c.Response(), c.Request().Body, 64<<20)
	// Read the small inline definition separately. Do not scan the event
	// file twice or change the handling of saved strategies.
	body := struct {
		*backtestRequest
		Inline       json.RawMessage   `json:"strategy"`
		Additional   []json.RawMessage `json:"additionalStrategies"`
		ExecutionRaw json.RawMessage   `json:"execution"`
	}{backtestRequest: &req}
	if err := c.Bind(&body); err != nil {
		return jsonErr(c, http.StatusBadRequest, fmt.Sprintf("bad json: %v", err))
	}
	if len(body.Additional) > 7 || len(body.Additional) > 0 && req.Portfolio == nil {
		return jsonErr(c, 400, "additionalStrategies 仅适用于组合回测，最多附加 7 份策略")
	}
	for i, raw := range body.Additional {
		var d strategyx.Strategy
		if err := decodeStrategyDraft(raw, &d); err != nil {
			return jsonErr(c, 400, fmt.Sprintf("additionalStrategies[%d] 无效，%v", i, err))
		}
		cs, err := strategyx.Compile(&d)
		if err != nil {
			return jsonErr(c, 400, fmt.Sprintf("additionalStrategies[%d] 无效，%v", i, err))
		}
		req.AdditionalStrategies = append(req.AdditionalStrategies, cs)
	}
	if len(body.ExecutionRaw) > 0 {
		var execution strategyx.ReplayExecution
		if err := decodeStrategyDraft(body.ExecutionRaw, &execution); err != nil {
			return jsonErr(c, 400, "execution 无效，"+err.Error())
		}
		req.Execution = &execution
	}
	if len(body.Inline) != 0 {
		if err := decodeStrategyDraft(body.Inline, &req.Strategy); err != nil {
			return jsonErr(c, http.StatusBadRequest, fmt.Sprintf("bad strategy: %v", err))
		}
	}
	req.Symbol = strings.ToUpper(strings.TrimSpace(req.Symbol))
	if req.Portfolio == nil && req.Symbol == "" {
		return jsonErr(c, http.StatusBadRequest, "symbol is required")
	}
	if req.Portfolio == nil && req.Membership == nil {
		if _, err := req.replaySettings(); err != nil {
			return err
		}
	}
	if req.Universe == "" {
		req.Universe = s.cfg.Get().Market.Universe
	}
	kf, err := s.marketKlines(req.Universe)
	if err != nil {
		return err
	}
	if req.StartTime > 0 && req.EndTime > 0 && req.StartTime >= req.EndTime {
		return jsonErr(c, http.StatusBadRequest, "startTime must be before endTime")
	}
	var def *strategyx.Strategy
	if req.Strategy != nil {
		def = req.Strategy
	} else {
		if st == nil {
			return jsonErr(c, 503, "策略存储未就绪")
		}
		if req.StrategyID == "" {
			return jsonErr(c, http.StatusBadRequest, "strategyId or strategy is required")
		}
		def, err = st.Get(req.StrategyID)
		if err != nil {
			return jsonErr(c, http.StatusNotFound, err.Error())
		}
	}
	// 回测周期只能是策略定义周期：状态机按「根」计冷却、持有期与指标周期，
	// 换一个请求周期就等于把同一策略定义改成另一套策略（根数口径全变），
	// 曾导致前端切图表周期时同一策略回测结果静默变化。请求显式传了不一致的
	// interval 时直接拒绝，迫使调用方对齐，而不是静默覆盖 def.Timeframe。
	if req.Interval != "" && def.Timeframe != "" && req.Interval != def.Timeframe {
		return jsonErr(c, http.StatusBadRequest, fmt.Sprintf("interval %q must match strategy timeframe %q", req.Interval, def.Timeframe))
	}
	interval := def.Timeframe
	if interval == "" {
		interval = req.Interval
	}
	if interval == "" {
		interval = "1m"
	}
	resDef := *def
	resDef.Timeframe = interval
	cs2, err := strategyx.Compile(&resDef)
	if err != nil {
		return jsonErr(c, http.StatusBadRequest, "invalid strategy: "+err.Error())
	}
	if err := strategyx.ValidateReplayStrategies(cs2, req.AdditionalStrategies, req.EventReplay, req.Execution); err != nil {
		return jsonErr(c, 400, err.Error())
	}
	cs2.NoteWorkflowMarket(req.Universe)
	for _, other := range req.AdditionalStrategies {
		other.NoteWorkflowMarket(req.Universe)
	}
	btStart := time.Now()
	ctx := c.Request().Context()
	var job *backtestJob
	if id := c.Request().Header.Get("X-Backtest-Id"); id != "" {
		if !backtestID.MatchString(id) {
			return jsonErr(c, http.StatusBadRequest, "无效的回测编号")
		}
		root, done, err := s.acceptTimed(c, 30*time.Minute)
		if err != nil {
			return err
		}
		defer done()
		ctx, job, err = jobs.start(root, backtestInfo{
			ID: id, Name: def.Name, Universe: req.Universe, Symbol: req.Symbol,
			Interval: interval, Portfolio: req.Portfolio != nil, StartedAt: btStart.UnixMilli(),
		})
		if err != nil {
			return err
		}
		defer func() {
			if job.cancel != nil {
				jobs.finish(ctx, job, nil, "回测异常中断")
			}
		}()
	}
	res, err := s.computeBacktest(ctx, kf, cs2, req, btStart.Unix())
	var data []byte
	if err == nil {
		data, err = json.Marshal(res)
	}
	message, code := "", http.StatusOK
	if ctx.Err() != nil {
		message, code = "回测请求已取消或超时", http.StatusRequestTimeout
	} else if err != nil {
		var httpErr *echo.HTTPError
		if errors.As(err, &httpErr) {
			message, code = fmt.Sprint(httpErr.Message), httpErr.Code
		} else {
			message, code = err.Error(), http.StatusBadGateway
		}
	}
	if job != nil {
		// 先发布结果，再尝试向可能已经离线的请求者返回响应。
		message = jobs.finish(ctx, job, data, message)
		if message != "" && code == http.StatusOK {
			code = http.StatusRequestTimeout
		}
	}
	if message != "" {
		slog.Warn("backtest failed", "strategy", def.ID, "symbol", req.Symbol, "interval", interval, "err", message, "durationMs", time.Since(btStart).Milliseconds())
		return jsonErr(c, code, message)
	}
	log := slog.With("strategy", def.ID, "interval", interval, "durationMs", time.Since(btStart).Milliseconds())
	if single, ok := res.(*strategyx.BacktestResult); ok {
		log.Info("backtest done", "symbol", single.Symbol, "bars", single.Bars, "trades", len(single.Trades), "activations", len(single.Activations))
	} else {
		log.Info("pool backtest done", "portfolio", req.Portfolio != nil)
	}
	return c.JSONBlob(http.StatusOK, data)
}

func (s *Server) computeBacktest(ctx context.Context, kf KlinesFetcher, cs *strategyx.CompiledStrategy, req backtestRequest, now int64) (any, error) {
	if req.Portfolio != nil || req.Membership != nil {
		return s.runPoolBacktest(ctx, kf, cs, req, now)
	}
	history, err := s.backtestHistory(ctx, kf, cs, req, now)
	if err != nil {
		return nil, err
	}
	if len(history.candles) == 0 {
		return nil, echo.NewHTTPError(http.StatusBadRequest, "no kline data in range")
	}
	res, err := strategyx.RunBacktestContext(ctx, cs, req.Symbol, history.candles, strategyx.BacktestOptions{
		EventReplay: req.EventReplay, Execution: req.Execution,
		Market:  history.market,
		Capital: req.Capital, FeeRate: req.FeeRate, SlippageBps: req.SlippageBps,
	})
	if err != nil {
		if cs.Def.UsesEvents() || req.Execution != nil {
			return nil, echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		return nil, err
	}
	res.Warnings = append(history.warnings, res.Warnings...)
	if req.IncludeCandles {
		res.Candles = history.candles
	}
	return res, nil
}

// fetchBacktestCandles 用开盘时间倒序分页，返回已指定上下界的升序区间。
func fetchBacktestCandles(ctx context.Context, kf KlinesFetcher, key strategyx.SeriesKey, startSec, endSec int64, maxBars int) ([]model.Candle, error) {
	if startSec > endSec {
		return nil, ctx.Err()
	}
	endMs := endSec*1000 + 999
	var pages [][]model.Candle
	total := 0
	for total < maxBars {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		limit := min(backtestPageLimit, maxBars-total)
		page, err := kf.Klines(ctx, key.Symbol, key.Timeframe, limit, endMs)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(page) == 0 {
			break
		}
		pages = append(pages, page)
		total += len(page)
		if len(page) < limit {
			break
		}
		earliest := page[0].TS
		if earliest <= startSec {
			break
		}
		nextEndMs := earliest*1000 - 1
		if nextEndMs <= 0 || nextEndMs >= endMs {
			break
		}
		endMs = nextEndMs
	}
	out := make([]model.Candle, 0, total)
	for i := len(pages) - 1; i >= 0; i-- {
		for _, cd := range pages[i] {
			if cd.TS > endSec || cd.TS < startSec {
				continue
			}
			out = append(out, cd)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TS < out[j].TS })
	// 分页边界完全相同的 K 线可复用。同一时间的行情若相互矛盾，保留缺口，
	// 不能由返回顺序决定当时的成交额、监控池排序或成交价格。
	dedup := out[:0]
	for i := 0; i < len(out); {
		j, conflict := i+1, false
		for j < len(out) && out[j].TS == out[i].TS {
			if out[j] != out[i] {
				conflict = true
			}
			j++
		}
		if !conflict {
			dedup = append(dedup, out[i])
		}
		i = j
	}
	return dedup, nil
}
