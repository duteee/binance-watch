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
	"strings"

	"binance-trader/internal/model"
	"binance-trader/internal/orderreport"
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
	return b.executionReport(ctx, raw, in)
}

type executionFill struct {
	Price, Qty, Commission, CommissionAsset, Symbol string
	TradeID, ID, OrderID                            json.Number
}

type executionReport struct {
	orderResp
	Side, OrigQty string
	ClientID      string `json:"clientOrderId"`
	Quote         string `json:"cummulativeQuoteQty"`
	Fills         []executionFill
}

func parseExecution(body []byte, in model.OrderIntent) (model.Order, error) {
	var r executionReport
	if json.Unmarshal(body, &r) != nil {
		return model.Order{}, errUnknown
	}
	return r.parse(in)
}

func (r executionReport) parse(in model.OrderIntent) (model.Order, error) {
	if r.Symbol != in.Symbol || r.ClientID == "" || r.ClientID != in.ClientID || r.Side == "" || r.Side != in.Side || r.OrderID <= 0 {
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
	var weighted float64
	if len(r.Fills) > 0 {
		var cash, volume float64
		seen := map[json.Number]bool{}
		for _, f := range r.Fills {
			v, qe := strconv.ParseFloat(f.Qty, 64)
			p, pe := strconv.ParseFloat(f.Price, 64)
			id := f.TradeID
			if id == "" {
				id = f.ID
			}
			if qe != nil || pe != nil || !positive(v) || !positive(p) || id != "" && seen[id] ||
				in.LimitPrice > 0 && (in.Side == "BUY" && p > in.LimitPrice || in.Side == "SELL" && p < in.LimitPrice) ||
				f.Symbol != "" && f.Symbol != r.Symbol || f.OrderID != "" && f.OrderID.String() != strconv.FormatInt(r.OrderID, 10) {
				return o, errUnknown
			}
			seen[id] = true
			cash += v * p
			volume += v
		}
		if math.Abs(volume-qty) > qty*1e-9 || !positive(cash) {
			return o, errUnknown
		}
		weighted = cash / volume
	}
	px, ok := orderreport.LinearPrice(qty, weighted, r.AvgPrice, r.CumQuote, r.Quote)
	if !ok || in.LimitPrice > 0 && !orderreport.WithinLimit(in.Side, px, in.LimitPrice) {
		return o, errUnknown
	}
	o.FilledQty = qty
	o.FilledPx = px
	return o, nil
}

// A spot BUY pays some commissions in the purchased asset. GET order
// responses omit fills, so recover only trades belonging to that order.
func (b *BinanceBroker) executionReport(ctx context.Context, body []byte, in model.OrderIntent) (model.Order, error) {
	var r executionReport
	if json.Unmarshal(body, &r) != nil {
		return model.Order{}, errUnknown
	}
	o, err := r.parse(in)
	if err != nil || b.cfg.Market.Universe != "spot" || in.Kind != "OPEN" || in.Side != "BUY" {
		return o, err
	}
	base, ok := strings.CutSuffix(in.Symbol, "USDT")
	if !ok || base == "" {
		return o, errUnknown
	}
	if len(r.Fills) == 0 {
		id := strconv.FormatInt(r.OrderID, 10)
		raw, e := b.signedDo(ctx, http.MethodGet, "/api/v3/myTrades", url.Values{"symbol": {r.Symbol}, "orderId": {id}, "limit": {"1000"}})
		if e != nil || json.Unmarshal(raw, &r.Fills) != nil || len(r.Fills) == 0 {
			return o, errUnknown
		}
		for _, f := range r.Fills {
			if f.Symbol != r.Symbol || f.OrderID.String() != id || f.ID == "" {
				return o, errUnknown
			}
		}
		if _, e = r.parse(in); e != nil {
			return o, errUnknown
		}
	}
	for _, f := range r.Fills {
		fee, e := strconv.ParseFloat(f.Commission, 64)
		if e != nil || fee != 0 && (!positive(fee) || f.CommissionAsset == "") {
			return o, errUnknown
		}
		if f.CommissionAsset == base {
			o.BaseFeeQty = addQty(o.BaseFeeQty, fee)
		}
	}
	if o.BaseFeeQty >= o.FilledQty {
		return o, errUnknown
	}
	return o, nil
}
func isZero(v string) bool { n, err := strconv.ParseFloat(v, 64); return err == nil && n == 0 }
