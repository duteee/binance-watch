package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	"binance-trader/internal/trading"
	"github.com/labstack/echo/v4"
)

func (s *Server) tradingDesk() (*trading.Desk, bool) {
	d, ok := s.manager().(*trading.Desk)
	return d, ok
}

func tradingCommand[T any](s *Server, run func(*trading.Desk, context.Context, T) (any, error)) echo.HandlerFunc {
	return func(c echo.Context) error {
		d, ok := s.tradingDesk()
		if !ok {
			return jsonErr(c, 409, "当前通道未启用多市场交易")
		}
		var req T
		dec := json.NewDecoder(http.MaxBytesReader(c.Response(), c.Request().Body, 8192))
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
			return jsonErr(c, 400, "交易参数缺失或格式无效")
		}
		ctx := c.Request().Context()
		if !tradingReadOnly(req) {
			accepted, done, err := s.acceptCommand(c)
			if err != nil {
				return err
			}
			defer done()
			ctx = accepted
		}
		res, err := run(d, ctx, req)
		if err != nil {
			return c.JSON(409, echo.Map{"error": err.Error(), "result": res})
		}
		return c.JSON(200, res)
	}
}

// 行情查询和询价可以随页面取消。原编号查单会推进未决订单结算，交给后端完成。
func tradingReadOnly(req any) bool {
	switch q := req.(type) {
	case quoteRequest:
		return true
	case trading.P2PRequest:
		switch q.Action {
		case "HISTORY", "ORDERS", "DETAIL", "SEARCH", "MY_ADS", "METHODS":
			return true
		}
	}
	return false
}

type orderRef struct{ Mode, ClientOrderID string }
type missingRef struct{ Mode, ClientOrderID, Confirm string }
type quoteRequest struct {
	Mode, FromAsset, ToAsset string
	FromAmount               float64
}
type quoteRef struct{ Mode, QuoteID string }
type leverageRequest struct {
	Mode, Universe, Symbol string
	Portfolio              bool
	Leverage               int
}

func (s *Server) tradingRoutes(e *echo.Echo) {
	e.POST("/api/trading/p2p", tradingCommand(s, func(d *trading.Desk, ctx context.Context, req trading.P2PRequest) (any, error) {
		return d.P2P(ctx, req)
	}))
	e.GET("/api/trading", func(c echo.Context) error {
		d, ok := s.tradingDesk()
		if !ok {
			return c.JSON(200, echo.Map{"mode": "off", "markets": []string{}})
		}
		return c.JSON(200, d.View())
	})
	e.GET("/api/trading/book", func(c echo.Context) error {
		d, ok := s.tradingDesk()
		if !ok {
			return jsonErr(c, 409, "交易通道未启用")
		}
		v, err := d.Book(c.Request().Context(), c.QueryParam("universe"), c.QueryParam("symbol"))
		if err != nil {
			return jsonErr(c, 400, err.Error())
		}
		return c.JSON(200, v)
	})
	e.POST("/api/trading/orders", tradingCommand(s, func(d *trading.Desk, ctx context.Context, r trading.Ticket) (any, error) { return d.Place(ctx, r) }))
	e.POST("/api/trading/query", tradingCommand(s, func(d *trading.Desk, ctx context.Context, r orderRef) (any, error) {
		return d.Query(ctx, r.Mode, r.ClientOrderID)
	}))
	e.POST("/api/trading/reconcile", tradingCommand(s, func(d *trading.Desk, ctx context.Context, r missingRef) (any, error) {
		return d.ReconcileMissing(ctx, r.Mode, r.ClientOrderID, r.Confirm)
	}))
	e.POST("/api/trading/cancel", tradingCommand(s, func(d *trading.Desk, ctx context.Context, r orderRef) (any, error) {
		return d.Cancel(ctx, r.Mode, r.ClientOrderID)
	}))
	e.POST("/api/trading/convert/quote", tradingCommand(s, func(d *trading.Desk, ctx context.Context, r quoteRequest) (any, error) {
		return d.Quote(ctx, r.Mode, r.FromAsset, r.ToAsset, r.FromAmount)
	}))
	e.POST("/api/trading/convert/accept", tradingCommand(s, func(d *trading.Desk, ctx context.Context, r quoteRef) (any, error) {
		return d.Accept(ctx, r.Mode, r.QuoteID)
	}))
	e.POST("/api/trading/leverage", tradingCommand(s, func(d *trading.Desk, ctx context.Context, r leverageRequest) (any, error) {
		if d.PortfolioEnabled() != r.Portfolio {
			return nil, echo.NewHTTPError(409, "保证金模式已变化，请重新确认")
		}
		err := d.Leverage(ctx, r.Mode, r.Universe, r.Symbol, r.Leverage)
		if err != nil {
			return nil, err
		}
		return echo.Map{"leverage": r.Leverage}, nil
	}))
}
