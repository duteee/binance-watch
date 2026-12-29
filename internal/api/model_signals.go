package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"binance-trader/internal/control"
	"binance-trader/internal/model"
	"binance-trader/internal/modelsignal"
	"binance-trader/internal/strategyx"
	"binance-trader/internal/trading"
	"github.com/labstack/echo/v4"
)

func (s *Server) SetModelSignals(store *modelsignal.Store) { s.models = store }

func modelEndpoint(c echo.Context) bool {
	return c.Path() == "/api/model/input" && c.Request().Method == http.MethodGet ||
		c.Path() == "/api/model/output" && c.Request().Method == http.MethodPost
}

func isModelToken(token string) bool { return strings.HasPrefix(token, modelsignal.TokenPrefix) }

// Reject case aliases, missing fields and repeated assignments.
func modelPayload(c echo.Context, fields map[string]any) bool {
	r := http.MaxBytesReader(c.Response(), c.Request().Body, 8192)
	return modelsignal.DecodeObject(r, func(key string, d *json.Decoder) bool {
		field, ok := fields[key]
		delete(fields, key)
		return ok && d.Decode(field) == nil
	}) && len(fields) == 0
}

func modelError(c echo.Context, err error) error {
	switch err {
	case modelsignal.ErrDenied:
		return jsonErr(c, 403, err.Error())
	case modelsignal.ErrConflict, modelsignal.ErrReplay, modelsignal.ErrDispatch:
		return jsonErr(c, 409, err.Error())
	case modelsignal.ErrSlow:
		return jsonErr(c, 429, err.Error())
	case modelsignal.ErrValues:
		return jsonErr(c, 400, err.Error())
	case modelsignal.ErrUncertain:
		return jsonErr(c, 503, err.Error())
	}
	return jsonErr(c, 503, "模型授权或信号记录暂不可用")
}

func (s *Server) modelRoutes(e *echo.Echo) {
	protect := func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			r := c.Request()
			c.Response().Header().Set("Cache-Control", "no-store")
			if r.TLS == nil && !directLocal(r) {
				return jsonErr(c, 403, "仅允许本机直连或 HTTPS")
			}
			if r.URL.RawQuery != "" {
				return jsonErr(c, 400, "模型接口不接受 URL 参数")
			}
			if s.models == nil || s.access == nil {
				return jsonErr(c, 503, "模型服务未就绪")
			}
			if !modelEndpoint(c) && !s.access.Valid(bearer(r)) {
				return jsonErr(c, 403, control.ErrDenied.Error())
			}
			return next(c)
		}
	}
	e.GET("/api/models", s.modelAdmin, protect)
	e.POST("/api/models", s.modelAdmin, protect)
	e.DELETE("/api/models/:id", s.modelAdmin, protect)
	e.GET("/api/model/input", s.modelData, protect)
	e.POST("/api/model/output", s.modelData, protect)
}

func (s *Server) modelAdmin(c echo.Context) error {
	account := "legacy"
	if s.accounts != nil {
		account = s.accounts.Active().ID
	}
	if c.Request().Method == http.MethodGet {
		grants, err := s.models.List(account)
		if err != nil {
			return modelError(c, err)
		}
		return c.JSON(200, grants)
	}
	if c.Request().Method == http.MethodDelete {
		_, done, err := s.acceptCommand(c)
		if err != nil {
			return err
		}
		defer done()
		if err := s.models.Revoke(account, c.Param("id")); err != nil {
			return modelError(c, err)
		}
		return c.JSON(200, echo.Map{"ok": true})
	}
	scope := modelsignal.Scope{AccountID: account, Version: -1}
	valid := modelPayload(c, map[string]any{
		"strategyId": &scope.StrategyID, "version": &scope.Version, "model": &scope.Model,
		"universe": &scope.Universe, "symbol": &scope.Symbol,
	})
	if !valid || scope.Version < 0 || scope.StrategyID == "" || scope.Universe == "" || !modelsignal.ValidName(scope.Model) || !strategyx.ValidMarketSymbol(scope.Symbol) {
		return jsonErr(c, 400, "请指定已保存的策略、版本、模型名、市场和标的")
	}
	if !s.access.Valid(bearer(c.Request())) {
		return jsonErr(c, 403, control.ErrDenied.Error())
	}
	_, done, err := s.acceptCommand(c)
	if err != nil {
		return err
	}
	defer done()
	st, _ := s.modelOwner(account)
	s.changeMu.Lock()
	_, err = s.modelStrategy(scope, st, false)
	s.changeMu.Unlock()
	if err != nil {
		return jsonErr(c, 409, err.Error())
	}
	g, token, err := s.models.Issue(scope)
	if err != nil {
		return modelError(c, err)
	}
	return c.JSON(201, echo.Map{"grant": g, "token": token})
}

// Never fall back to the active account for a background or stopped owner.
func (s *Server) modelOwner(account string) (strategyx.StrategyStore, TradeManager) {
	if s.accounts != nil {
		for _, a := range s.accounts.Running() {
			if a.ID == account {
				return a.Strategies, a.Desk
			}
		}
	} else if account == "legacy" {
		return s.stratStore, s.mgr
	}
	return nil, nil
}

func matchesModel(t *strategyx.Trigger, model string) bool {
	return t != nil && t.Type == strategyx.TriggerExternal && t.Model == model
}

// A save never transfers the previous grant to the new version.
func (s *Server) modelStrategy(scope modelsignal.Scope, st strategyx.StrategyStore, submit bool) (int64, error) {
	if st == nil {
		return 0, errors.New("模型所属账户未运行")
	}
	def, err := st.Get(scope.StrategyID)
	if err != nil || def == nil || def.Version != scope.Version {
		return 0, errors.New("策略不存在或版本已变化，请重新授权")
	}
	if submit && !def.Enabled {
		return 0, errors.New("本账户未启用该策略")
	}
	if !matchesModel(def.Exits.Trigger, scope.Model) && !slices.ContainsFunc(def.EntryRules, func(r strategyx.EntryRule) bool { return matchesModel(r.Trigger, scope.Model) }) {
		return 0, errors.New("策略未配置该外部模型")
	}
	if def.Scope.Type == "symbol" && !slices.ContainsFunc(def.Scope.Symbols, func(v string) bool { return strings.EqualFold(strings.TrimSpace(v), scope.Symbol) }) {
		return 0, errors.New("标的不在策略范围内")
	}
	if s.cfg.Get().Market.Universe != scope.Universe {
		return 0, errors.New("授权市场与当前市场不一致")
	}
	for _, meta := range s.engine.Metas() {
		if meta.Symbol != scope.Symbol || meta.ExitOnly {
			continue
		}
		if !def.SupportsContract(meta.ContractType) {
			return 0, errors.New("资金费率事件仅支持永续合约")
		}
		return def.SwitchRevision, nil
	}
	return 0, errors.New("标的不在当前市场的监控池内")
}

type modelCandle struct {
	model.Candle
	Sampled bool `json:"sampled,omitempty"`
}

type modelTarget struct {
	revision    int64
	exitEntryID string
	background  *trading.Desk
}

// Only a previously issued grant may reach a frozen exit. The scope always
// comes from the bearer, never from the submitted observation.
func (s *Server) modelTarget(scope modelsignal.Scope, submit bool) (modelTarget, error) {
	st, manager := s.modelOwner(scope.AccountID)
	revision, err := s.modelStrategy(scope, st, submit)
	current := modelTarget{revision: revision}
	if manager == nil || err == nil && !submit {
		return current, err
	}
	// A stop/start changes the activation revision but leaves the position's
	// frozen revision untouched. Only its matching exit remains eligible.
	target, ok := frozenModelEntry(scope, manager.Positions())
	if !ok || err == nil && target.revision == revision {
		return current, err
	}
	if scope.Universe != s.cfg.Get().Market.Universe {
		desk, ok := manager.(*trading.Desk)
		if !ok {
			return modelTarget{}, errors.New("原市场未启用后台持仓管理")
		}
		target.background = desk
	}
	return target, nil
}

func frozenModelEntry(scope modelsignal.Scope, positions []model.Position) (modelTarget, bool) {
	var target modelTarget
	for _, p := range positions {
		if p.Universe != scope.Universe || p.Symbol != scope.Symbol || p.StrategyID != scope.StrategyID || p.StrategyVersion != scope.Version || p.EntryClientID == "" {
			continue
		}
		var def strategyx.Strategy
		if json.Unmarshal(p.ExitPolicy, &def) != nil || def.ID != scope.StrategyID || def.Version != scope.Version {
			continue
		}
		if !matchesModel(def.Exits.Trigger, scope.Model) && !(def.Position.ReverseOnOpposite && slices.ContainsFunc(def.EntryRules, func(r strategyx.EntryRule) bool {
			return r.Side != p.Side && matchesModel(r.Trigger, scope.Model)
		})) {
			continue
		}
		if target.exitEntryID != "" {
			return modelTarget{}, false
		}
		target.exitEntryID, target.revision = p.EntryClientID, def.SwitchRevision
	}
	return target, target.exitEntryID != ""
}

// Pin the universe during the market read. No network requests are made for
// a model. The last, still-forming minute is never an input.
func (s *Server) modelInput(c echo.Context, g modelsignal.Grant) error {
	s.changeMu.Lock()
	target, err := s.modelTarget(g.Scope, false)
	now := time.Now().Unix()
	var bars []model.Candle
	if err == nil && target.background == nil {
		bars = strategyx.ResampleClosedBefore(s.engine.Candles(g.Symbol, 301), "1m", now)
	}
	s.changeMu.Unlock()
	if err != nil {
		return jsonErr(c, 409, err.Error())
	}
	if target.background != nil {
		bars = strategyx.ResampleClosedBefore(target.background.BackgroundMinutes(g.Universe, g.Symbol, target.exitEntryID), "1m", now)
	}
	if len(bars) == 0 || bars[len(bars)-1].TS+60 < now/60*60 {
		return jsonErr(c, 503, "最新已收盘分钟线未就绪")
	}
	data := make([]modelCandle, 0, min(len(bars), 300))
	for _, bar := range bars[max(0, len(bars)-300):] {
		data = append(data, modelCandle{bar, bar.FromTicks})
	}
	return c.JSON(200, echo.Map{"model": g.Model, "universe": g.Universe, "symbol": g.Symbol, "timestamp": now, "candles": data})
}

func (s *Server) modelData(c echo.Context) error {
	token := bearer(c.Request())
	g, err := s.models.Authorize(token)
	if err != nil {
		return modelError(c, err)
	}
	if c.Request().Method == http.MethodGet {
		return s.modelInput(c, g)
	}
	var timestamp int64
	var raw json.RawMessage
	if !modelPayload(c, map[string]any{"timestamp": &timestamp, "values": &raw}) || timestamp == 0 {
		return jsonErr(c, 400, "仅接受 timestamp 秒与 values 数值特征")
	}
	values, err := modelsignal.DecodeValues(raw)
	if err != nil {
		return modelError(c, err)
	}
	_, done, err := s.acceptCommand(c)
	if err != nil {
		return err
	}
	defer done()
	s.changeMu.Lock()
	target, err := s.modelTarget(g.Scope, true)
	s.changeMu.Unlock()
	if err != nil {
		return jsonErr(c, 409, err.Error())
	}
	id, err := s.models.SubmitScoped(token, target.revision, timestamp, values, target.exitEntryID)
	if err != nil {
		return modelError(c, err)
	}
	return c.JSON(200, echo.Map{"ok": true, "id": id})
}
