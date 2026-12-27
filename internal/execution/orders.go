package execution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"

	"binance-trader/internal/model"
	"binance-trader/internal/orderreport"
	"binance-trader/internal/util"
)

var errUnknown = errors.New("委托结果未知")

type exchangeError struct {
	status, code int
}

func (e *exchangeError) Error() string {
	return fmt.Sprintf("交易所 HTTP %d (%d)", e.status, e.code)
}

func (b *BinanceBroker) tradeEndpoint() (string, error) {
	switch b.cfg.Market.Universe {
	case "spot":
		return "/api/v3/order", nil
	case "futures":
		return "/fapi/v1/order", nil
	}
	return "", fmt.Errorf("不支持该市场的执行")
}

func (b *BinanceBroker) Query(ctx context.Context, in model.OrderIntent) (model.Order, error) {
	path, err := b.tradeEndpoint()
	if err != nil {
		return model.Order{}, err
	}
	raw, err := b.signedDo(ctx, http.MethodGet, path, url.Values{"symbol": {in.Symbol}, "origClientOrderId": {in.ClientID}})
	if err != nil {
		return model.Order{}, fmt.Errorf("%w，查单未确认", errUnknown)
	}
	return parseExecution(raw, in)
}

func parseExecution(body []byte, in model.OrderIntent) (model.Order, error) {
	var r struct {
		orderResp
		Side, OrigQty string
		ClientID      string                        `json:"clientOrderId"`
		Quote         string                        `json:"cummulativeQuoteQty"`
		Fills         []struct{ Price, Qty string } `json:"fills"`
	}
	if json.Unmarshal(body, &r) != nil || r.Symbol != in.Symbol || r.ClientID == "" || r.ClientID != in.ClientID || r.Side == "" || r.Side != in.Side || r.OrderID <= 0 {
		return model.Order{}, errUnknown
	}
	if r.OrigQty != "" {
		if original, err := strconv.ParseFloat(r.OrigQty, 64); err != nil || original != in.Qty {
			return model.Order{}, errUnknown
		}
	}
	o := model.Order{ExchangeID: r.OrderID, ClientID: in.ClientID, Status: r.Status}
	qty, final := orderreport.TerminalQuantity(r.Status, r.ExecutedQty, in.Qty)
	if !final {
		return o, errUnknown
	}
	if qty == 0 {
		if !orderreport.ConsistentZero(len(r.Fills), r.AvgPrice, r.CumQuote, r.Quote) {
			return o, errUnknown
		}
		return o, fmt.Errorf("委托已终止且未成交 (%s)", r.Status)
	}
	px := util.ParseFloat(r.AvgPrice)
	if !positive(px) {
		px = util.ParseFloat(r.CumQuote) / qty
	}
	if !positive(px) {
		px = util.ParseFloat(r.Quote) / qty
	}
	if !positive(px) && len(r.Fills) > 0 {
		var cash, volume float64
		for _, f := range r.Fills {
			v, p := util.ParseFloat(f.Qty), util.ParseFloat(f.Price)
			if !positive(v) || !positive(p) {
				return o, errUnknown
			}
			cash += v * p
			volume += v
		}
		if math.Abs(volume-qty) <= qty*1e-9 {
			px = cash / volume
		}
	}
	if !positive(px) {
		return o, errUnknown
	}
	o.FilledQty = qty
	o.FilledPx = px
	return o, nil
}
func isZero(v string) bool { n, err := strconv.ParseFloat(v, 64); return err == nil && n == 0 }
