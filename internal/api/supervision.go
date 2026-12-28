package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"binance-trader/internal/account"
	"binance-trader/internal/hedge"
	"github.com/labstack/echo/v4"
)

func (s *Server) SetPairs(p *hedge.Service, m *account.Monitor) { s.pair = p; s.pairAccount = m }

type accountControls interface {
	AcknowledgeAccount() error
	ResetDrawdown() error
	ImportExit(context.Context, string, int64) error
}

func (s *Server) riskRoutes(e *echo.Echo) {
	e.POST("/api/pairs/drill", func(c echo.Context) error {
		var d struct {
			Scenario string `json:"scenario"`
		}
		c.Request().Body = http.MaxBytesReader(c.Response(), c.Request().Body, 1024)
		if c.Bind(&d) != nil {
			return jsonErr(c, 400, "演练请求格式错误")
		}
		r, err := hedge.Drill(d.Scenario)
		if err != nil {
			return jsonErr(c, 422, err.Error())
		}
		return c.JSON(200, r)
	})
	e.GET("/api/pairs/worker", s.pairView)
	e.POST("/api/pairs/command", func(c echo.Context) error {
		if s.pair == nil {
			return jsonErr(c, 409, "未启用存量退出服务")
		}
		var req hedge.Control
		c.Request().Body = http.MaxBytesReader(c.Response(), c.Request().Body, 2048)
		if c.Bind(&req) != nil {
			return jsonErr(c, 400, "指令格式错误")
		}
		if req.Action == "resume" || req.Action == "reset-drawdown" {
			return jsonErr(c, http.StatusGone, "配对策略已退役，禁止恢复开仓")
		}
		ctx, done, err := s.acceptCommand(c)
		if err != nil {
			return err
		}
		defer done()
		if req.Action == "ack-account" {
			if s.pairAccount == nil || req.Confirm != "live-ack-account" {
				return jsonErr(c, 409, "无对应账户或缺少明确确认")
			}
			if err := s.pair.Command(ctx, hedge.Control{Action: "pause", Confirm: "live-pause"}); err != nil {
				return jsonErr(c, 409, err.Error())
			}
			if err := s.pairAccount.Acknowledge(); err != nil {
				return jsonErr(c, 409, err.Error())
			}
		} else if err := s.pair.Command(ctx, req); err != nil {
			return jsonErr(c, 409, err.Error())
		}
		return s.pairView(c)
	})
	e.POST("/api/risk/review", func(c echo.Context) error {
		var r struct{ Action, Confirm, Symbol, OrderID string }
		c.Request().Body = http.MaxBytesReader(c.Response(), c.Request().Body, 2048)
		if c.Bind(&r) != nil || r.Action == "" || r.Confirm != "account-"+r.Action {
			return jsonErr(c, 400, "缺少操作确认")
		}
		ctx, done, err := s.acceptCommand(c)
		if err != nil {
			return err
		}
		defer done()
		if d, ok := s.tradingDesk(); ok && r.Action == "reset-drawdown" {
			if err := d.ResetDrawdown(); err != nil {
				return jsonErr(c, 409, err.Error())
			}
			return c.JSON(200, d.RiskSnapshot())
		}
		ctl, ok := s.manager().(accountControls)
		if !ok {
			return jsonErr(c, 409, "账户管理器不支持此操作")
		}
		switch r.Action {
		case "ack":
			err = ctl.AcknowledgeAccount()
		case "reset-drawdown":
			err = ctl.ResetDrawdown()
		case "import-exit":
			id, e := strconv.ParseInt(r.OrderID, 10, 64)
			if e != nil || id <= 0 || r.Symbol == "" {
				return jsonErr(c, 400, "需要成交标的与交易所订单号")
			}
			err = ctl.ImportExit(ctx, r.Symbol, id)
		default:
			err = errors.New("无效账户操作")
		}
		if err != nil {
			return jsonErr(c, 409, err.Error())
		}
		return c.JSON(200, s.manager().RiskSnapshot())
	})
}
func (s *Server) pairView(c echo.Context) error {
	if s.pair == nil {
		return c.JSON(200, echo.Map{"enabled": false})
	}
	view, err := s.pair.Current()
	if err != nil {
		return jsonErr(c, 503, "配对状态不可读，请保持停开")
	}
	result := echo.Map{"enabled": true, "worker": view}
	if s.pairAccount != nil {
		result["account"] = s.pairAccount.Snapshot()
	}
	return c.JSON(200, result)
}
