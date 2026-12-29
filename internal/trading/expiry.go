package trading

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	"binance-trader/internal/execution"
	"binance-trader/internal/model"
	"binance-trader/internal/store"
)

// A settlement closes one managed entry. The exchange settles automatically;
// neither the paper nor the signed path ever creates an offsetting order.
type Settlement struct {
	Symbol    string  `json:"symbol"`
	Universe  string  `json:"universe"`
	EntryID   string  `json:"entryClientId"`
	Reference string  `json:"reference"`
	Kind      string  `json:"kind"`
	At        int64   `json:"expiry"`
	Qty       float64 `json:"qty"`
	Price     float64 `json:"price"`
	Index     float64 `json:"index,omitempty"`
	Fees      float64 `json:"feesUsdt"`
	Net       float64 `json:"netUsdt"`
}

var missingSettlement = errors.New("等待交易所交割价格或完整结算回报")

func (i instrument) hasExpiry(u, symbol string) bool {
	if i.Expiry <= 0 {
		return false
	}
	if u == "options" {
		return true
	}
	// Old snapshots lack ContractType. A dated symbol ends with _YYMMDD.
	if !futures(u) || strings.Contains(i.ContractType, "PERPETUAL") {
		return false
	}
	_, suffix, ok := strings.Cut(symbol, "_")
	if !ok || len(suffix) != 6 {
		return false
	}
	_, err := time.Parse("060102", suffix)
	return err == nil
}
func (i instrument) expired(u, symbol string, now time.Time) bool {
	return i.hasExpiry(u, symbol) && now.UnixMilli() >= i.Expiry
}

func (x *exchange) publicDelivery(ctx context.Context, u string, i instrument) (float64, error) {
	var rows []struct {
		DeliveryTime  int64
		DeliveryPrice json.Number
	}
	q := url.Values{"pair": {i.pair()}}
	if err := x.call(ctx, u, "GET", "/futures/data/delivery-price", q, false, &rows); err != nil {
		return 0, err
	}
	var px float64
	for _, row := range rows {
		if row.DeliveryTime != i.Expiry {
			continue
		}
		if px != 0 || !valid(number(row.DeliveryPrice)) {
			return 0, missingSettlement
		}
		px = number(row.DeliveryPrice)
	}
	if !valid(px) {
		return 0, missingSettlement
	}
	return px, nil
}

func (i instrument) option(symbol string) (side string, strike float64, err error) {
	parts := strings.Split(symbol, "-")
	if len(parts) != 4 {
		return "", 0, missingSettlement
	}
	side = map[string]string{"C": "CALL", "P": "PUT"}[parts[3]]
	strike, err = strconv.ParseFloat(parts[2], 64)
	if err != nil || !valid(strike) || side == "" || i.Strike > 0 && i.Strike != strike || i.OptionSide != "" && side != i.OptionSide {
		return "", 0, missingSettlement
	}
	return side, strike, nil
}
func (x *exchange) publicExercise(ctx context.Context, symbol string, i instrument) (float64, float64, error) {
	side, strike, err := i.option(symbol)
	if err != nil {
		return 0, 0, err
	}
	// The public API may return no rows for a sub-second range. Match the exact expiry below.
	q := url.Values{"underlying": {i.Underlying}, "startTime": {strconv.FormatInt(i.Expiry-10000, 10)}, "endTime": {strconv.FormatInt(i.Expiry+10000, 10)}, "limit": {"100"}}
	var rows []struct {
		Symbol, StrikeResult         string
		StrikePrice, RealStrikePrice json.Number
		ExpiryDate                   int64
	}
	if err = x.call(ctx, "options", "GET", "/eapi/v1/exerciseHistory", q, false, &rows); err != nil {
		return 0, 0, err
	}
	var index, price float64
	for _, row := range rows {
		if row.Symbol != symbol || row.ExpiryDate != i.Expiry {
			continue
		}
		if index != 0 || number(row.StrikePrice) != strike || !valid(number(row.RealStrikePrice)) {
			return 0, 0, missingSettlement
		}
		index = number(row.RealStrikePrice)
		price = max(index-strike, 0)
		if side == "PUT" {
			price = max(strike-index, 0)
		}
		if price == 0 && row.StrikeResult != "EXTRINSIC_VALUE_EXPIRED" || price > 0 && row.StrikeResult != "REALISTIC_VALUE_STRICKEN" {
			return 0, 0, missingSettlement
		}
	}
	if index == 0 {
		return 0, 0, missingSettlement
	}
	return price, index, nil
}

func settlementWindow(symbol string, expiry int64) url.Values {
	p := params(symbol)
	p.Set("startTime", strconv.FormatInt(expiry-60000, 10))
	p.Set("endTime", strconv.FormatInt(min(expiry+3600000, time.Now().UnixMilli()), 10))
	p.Set("limit", "100")
	return p
}

// A flat position alone cannot distinguish settlement from liquidation or
// an external close. Require the actual auto-close and its own trade fees.
func (x *exchange) signedDelivery(ctx context.Context, h holding, s *Settlement, fx float64) error {
	p, i := h.Position, h.Info
	rt, err := x.orderRoute(p.Universe)
	if err != nil {
		return err
	}
	q := settlementWindow(p.Symbol, i.Expiry)
	type deliveryOrder struct {
		Symbol, Status, ClientOrderID, Side, PositionSide string
		OrderID, ExecutedQty, AvgPrice                    json.Number
		UpdateTime                                        int64
	}
	var orders []deliveryOrder
	if err = x.get(ctx, p.Universe, rt.prefix+"/allOrders", q, &orders); err != nil {
		return err
	}
	side, posSide := "SELL", "BOTH"
	if p.Side == "SHORT" {
		side = "BUY"
	}
	if h.Hedge {
		posSide = p.Side
	}
	var match deliveryOrder
	for _, v := range orders {
		if v.Symbol != p.Symbol || v.PositionSide != posSide || !strings.HasPrefix(v.ClientOrderID, "settlement_autoclose-") {
			continue
		}
		if match.OrderID != "" || v.Side != side || v.Status != "FILLED" || v.UpdateTime < i.Expiry || v.UpdateTime > i.Expiry+3600000 ||
			math.Abs(number(v.ExecutedQty)-p.Qty) > i.Step*1e-6 || !valid(number(v.AvgPrice)) || !valid(number(v.OrderID)) {
			return missingSettlement
		}
		match = v
	}
	if match.OrderID == "" {
		return missingSettlement
	}
	var trades []struct {
		Symbol, CommissionAsset, Side, PositionSide      string
		OrderID, ID, Commission, Qty, Price, RealizedPnL json.Number
	}
	if err = x.get(ctx, p.Universe, rt.prefix+"/userTrades", settlementWindow(p.Symbol, i.Expiry), &trades); err != nil {
		return err
	}
	feeAsset, feeRateFX := i.Quote, fx
	if i.Inverse {
		feeAsset, feeRateFX = i.Base, number(match.AvgPrice)
	}
	var qty, fee, avg, realized float64
	reportedPnL := 0
	ids := map[json.Number]bool{}
	for _, v := range trades {
		if v.OrderID != match.OrderID {
			continue
		}
		commission, e := v.Commission.Float64()
		if e != nil || !valid(number(v.Price)) || commission < 0 || v.Symbol != p.Symbol || v.ID == "" || ids[v.ID] || v.PositionSide != posSide || v.Side != side || !valid(number(v.Qty)) || commission != 0 && v.CommissionAsset != feeAsset {
			return missingSettlement
		}
		if v.RealizedPnL != "" {
			value, e := v.RealizedPnL.Float64()
			if e != nil {
				return missingSettlement
			}
			realized += value
			reportedPnL++
		}
		ids[v.ID] = true
		avg = i.avg(qty, avg, number(v.Qty), number(v.Price))
		qty += number(v.Qty)
		fee += commission * feeRateFX
	}
	if math.Abs(qty-p.Qty) > i.Step*1e-6 || !samePrice(avg, number(match.AvgPrice)) {
		return missingSettlement
	}
	if reportedPnL > 0 {
		expected := i.pnl(qty, p.EntryPrice, avg, fx, p.Side == "SHORT") / feeRateFX
		// userTrades reports PnL in quote currency for linear contracts
		// and in the base coin for inverse contracts.
		if reportedPnL != len(ids) || math.Abs(realized-expected) > float64(reportedPnL)*1e-8+math.Abs(expected)*1e-7 {
			return missingSettlement
		}
	}
	s.Price = number(match.AvgPrice)
	s.Reference = match.OrderID.String()
	s.Fees = fee
	return nil
}
func (x *exchange) signedExercise(ctx context.Context, h holding, s *Settlement, fx float64) error {
	i, p := h.Info, h.Position
	option, _, err := i.option(p.Symbol)
	if err != nil {
		return err
	}
	var rows []struct {
		ID, Quantity, Amount, Fee                  json.Number
		Currency, Symbol, OptionSide, PositionSide string
		CreateDate                                 int64
	}
	if err = x.get(ctx, "options", "/eapi/v1/exerciseRecord", settlementWindow(p.Symbol, i.Expiry), &rows); err != nil {
		return err
	}
	for _, v := range rows {
		if v.Symbol != p.Symbol || v.PositionSide != p.Side || v.OptionSide != option || v.Currency != i.Quote || v.CreateDate < i.Expiry || v.CreateDate > i.Expiry+3600000 {
			continue
		}
		amount, e1 := v.Amount.Float64()
		fee, e2 := v.Fee.Float64()
		if s.Reference != "" || !valid(number(v.ID)) || math.Abs(math.Abs(number(v.Quantity))-p.Qty) > i.Step*1e-6 || e1 != nil || e2 != nil || p.Side == "LONG" && amount < 0 {
			return missingSettlement
		}
		s.Price = math.Abs(amount) / (p.Qty * i.Unit)
		s.Reference = v.ID.String()
		s.Fees = math.Abs(fee) * fx
	}
	if s.Reference == "" {
		return missingSettlement
	}
	return nil
}

func (x *exchange) settlement(ctx context.Context, h holding) (Settlement, float64, error) {
	i, p := h.Info, h.Position
	s := Settlement{Symbol: p.Symbol, Universe: p.Universe, EntryID: p.EntryClientID, At: i.Expiry, Qty: p.Qty, Kind: "交割"}
	fx := 1.0
	var err error
	if !i.Inverse {
		fx, err = x.rate(ctx, i.Quote)
		if err != nil {
			return s, 0, err
		}
	}
	if x.mode == Paper {
		s.Reference = "paper-" + s.EntryID
		if p.Universe == "options" {
			s.Price, s.Index, err = x.publicExercise(ctx, p.Symbol, i)
		} else {
			s.Price, err = x.publicDelivery(ctx, p.Universe, i)
		}
		s.Fees = i.value(p.Qty, s.Price, fx) * feeRate
	} else if p.Universe == "options" {
		err = x.signedExercise(ctx, h, &s, fx)
	} else {
		err = x.signedDelivery(ctx, h, &s, fx)
	}
	if p.Universe == "options" {
		s.Kind = "行权"
		if s.Price == 0 {
			s.Kind = "到期归零"
		}
	}
	return s, fx, err
}
func (d *Desk) settleExpired(ctx context.Context, key string, h holding) {
	d.routeMu.RLock()
	defer d.routeMu.RUnlock()
	d.mu.Lock()
	if time.Now().Before(d.nextSettlement[key]) || d.hasPending(key) {
		d.mu.Unlock()
		return
	}
	d.nextSettlement[key] = time.Now().Add(30 * time.Second)
	d.mu.Unlock()
	s, fx, err := d.x.settlement(ctx, h)
	if err != nil {
		d.problem(key, err)
		return
	}
	p := h.Position
	d.mu.Lock()
	current, ok := d.s.Open[key]
	if !ok || current.Position.EntryClientID != s.EntryID || current.Position.Qty != s.Qty || d.hasPending(key) {
		d.mu.Unlock()
		return
	}
	trade := d.closeTrade(h, p.Qty, s.Price, fx, h.Fee+s.Fees, time.UnixMilli(s.At).UTC(), s.Kind, nil)
	s.Net = trade.NetPnL
	// Save the cash movement, evidence and removal together. A second poll,
	// concurrent reconciliation or restart cannot credit a closed entry twice.
	old := d.s
	d.s.Open = maps.Clone(d.s.Open)
	d.s.Locks = maps.Clone(d.s.Locks)
	delete(d.s.Open, key)
	d.s.Cash += h.Margin + trade.GrossPnL - s.Fees
	d.s.Settlements = append(d.s.Settlements, s)
	if len(d.s.Settlements) > 500 {
		d.s.Settlements = d.s.Settlements[1:]
	}
	d.advanceRiskLocked()
	if d.commit(nil, &trade) != nil {
		d.s = old
		d.s.Locks["storage"] = "交割账本写入失败，请核查"
		d.mu.Unlock()
		return
	}
	delete(d.problems, key)
	delete(d.nextSettlement, key)
	d.mu.Unlock()
	execution.PublishStrategyClose(d.emit, p, time.Now())
	if st, ok := d.st.(store.AuditStore); d.portfolioStore == nil && ok && st.AppendTrade(trade) != nil {
		d.failLog()
	}
	d.RecordAudit(model.AuditEvent{Kind: "SETTLEMENT", Universe: p.Universe, StrategyID: p.StrategyID, RuleID: p.RuleID, Symbol: p.Symbol, Side: p.Side, Qty: p.Qty, Price: s.Price, PnL: s.Net, Reason: s.Kind, Detail: s.Reference})
	d.emit("trade", trade)
	if d.cfg().Market.Universe == p.Universe {
		d.emit("positionClosed", p.Symbol)
	}
}
func (d *Desk) hasPending(key string) bool {
	for _, v := range d.s.Pending {
		if v.Ticket.key() == key {
			return true
		}
	}
	return false
}
