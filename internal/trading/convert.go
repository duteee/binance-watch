package trading

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"time"

	"binance-trader/internal/model"
)

// A quote is not an order. Only an unexpired, server-stored quote can be accepted.
type Quote struct {
	ID      string  `json:"quoteId"`
	From    string  `json:"fromAsset"`
	To      string  `json:"toAsset"`
	Amount  float64 `json:"fromAmount"`
	Receive float64 `json:"toAmount"`
	Value   float64 `json:"valueUsdt"`
	Expires int64   `json:"validTimestamp"`
	Status  string  `json:"status"`
	OrderID string  `json:"orderId,omitempty"`
}
type conversion struct {
	QuoteID, FromAsset, ToAsset, OrderStatus string
	OrderID, FromAmount, ToAmount            json.Number
	ValidTimestamp                           int64
}

// Returning managed assets to cash is a reduction, even while entries are
// paused. An unresolved conversion must still block any reuse of its assets.
func (d *Desk) canConvert(rHalted bool, from, to string, amount float64) bool {
	if !rHalted {
		return true
	}
	if to != "USDT" || d.s.Assets[from] < amount || d.s.Locks["storage"] != "" {
		return false
	}
	for _, q := range d.s.Quotes {
		if q.Status == "UNKNOWN" || q.Status == "PROCESS" {
			return false
		}
	}
	return true
}

func (d *Desk) Quote(ctx context.Context, mode, from, to string, amount float64) (Quote, error) {
	var q Quote
	if mode != d.x.mode || from == to || !assetPattern.MatchString(from) || !assetPattern.MatchString(to) || !valid(amount) {
		return q, errors.New("闪兑参数无效")
	}
	if _, err := d.x.route("convert"); err != nil {
		return q, err
	}
	fx, err := d.x.rate(ctx, from)
	if err != nil {
		return q, err
	}
	d.mu.Lock()
	allowed := d.canConvert(d.riskView().Halted, from, to, amount)
	d.mu.Unlock()
	if amount*fx > d.cfg().Risk.MaxOrderUSDT || !allowed {
		return q, errors.New("闪兑超过限额或正在暂停")
	}
	q = Quote{From: from, To: to, Amount: amount, Value: amount * fx, Status: "QUOTED"}
	if mode == Paper {
		rate, err := d.x.rate(ctx, to)
		if err != nil {
			return Quote{}, err
		}
		q.ID = requestID()
		q.Expires = time.Now().Add(10 * time.Second).UnixMilli()
		q.Receive = q.Value / rate * (1 - feeRate)
	} else {
		var res conversion
		err = d.x.call(ctx, "convert", "POST", "/sapi/v1/convert/getQuote", url.Values{"fromAsset": {from}, "toAsset": {to}, "fromAmount": {num(amount)}, "walletType": {"SPOT"}, "validTime": {"10s"}}, true, &res)
		if err != nil {
			return Quote{}, err
		}
		q.ID = res.QuoteID
		q.Expires = res.ValidTimestamp
		q.Receive = number(res.ToAmount)
		if q.ID == "" || !valid(q.Receive) || number(res.FromAmount) != amount || q.Expires <= time.Now().UnixMilli() {
			return Quote{}, errors.New("闪兑报价不可用，请检查余额和报价时效")
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.s.Quotes[q.ID]; ok {
		return Quote{}, errors.New("重复报价编号")
	}
	d.s.Quotes[q.ID] = q
	return q, nil
}
func (d *Desk) Accept(ctx context.Context, mode, id string) (Quote, error) {
	d.routeMu.RLock()
	defer d.routeMu.RUnlock()
	d.mu.Lock()
	q, ok := d.s.Quotes[id]
	if !ok || mode != d.x.mode || q.Status != "QUOTED" || q.Expires <= time.Now().UnixMilli() {
		d.mu.Unlock()
		return Quote{}, errors.New("报价已过期、已使用或环境不符")
	}
	// Avoid spending assets already backing a different spot pair.
	if mode != Paper {
		spot := Ticket{Universe: "spot"}
		other := d.protectedAsset(spot, q.From, "") - d.s.Assets[q.From]
		if other > 0 {
			d.mu.Unlock()
			a, err := d.x.inspect(ctx, spot, instrument{Quote: q.From}, book{fx: 1})
			if err != nil {
				return Quote{}, err
			}
			d.mu.Lock()
			if d.s.Quotes[id] != q || q.Expires <= time.Now().UnixMilli() || a.available+1e-12 < d.protectedAsset(spot, q.From, "")-d.s.Assets[q.From]+q.Amount {
				d.mu.Unlock()
				return Quote{}, errors.New("闪兑报价已变化或余额已被其他交易占用")
			}
		}
	}
	r := d.risk()
	c := d.cfg().Risk
	if !d.canConvert(r.Halted, q.From, q.To, q.Amount) || q.Value > c.MaxOrderUSDT || q.From == "USDT" && q.Amount > r.Cash-r.Reserved || q.From != "USDT" && d.s.Assets[q.From] < q.Amount || q.From == "USDT" && c.MaxGrossPct > 0 && r.Gross+q.Value > r.Equity*c.MaxGrossPct/100 {
		d.mu.Unlock()
		return Quote{}, errors.New("闪兑余额不足或超出风险上限")
	}
	q.Status = "PROCESS"
	d.s.Quotes[id] = q
	if mode == Paper {
		d.settleQuote(q)
		q.Status = "SUCCESS"
		q.OrderID = id
		d.s.Quotes[id] = q
		d.advanceRiskLocked()
		err := d.save()
		d.mu.Unlock()
		ev := model.AuditEvent{Kind: "CONVERT", Symbol: q.From + "/" + q.To, Reason: "本地模拟闪兑 " + q.ID}
		if err == nil {
			d.recordQuoteActivity(ev, q)
		} else {
			d.RecordAudit(ev)
		}
		return q, err
	}
	if err := d.save(); err != nil {
		d.mu.Unlock()
		return Quote{}, err
	}
	d.busy["quote:"+id] = true
	d.mu.Unlock()
	defer d.release("quote:" + id)
	var res conversion
	err := d.x.call(ctx, "convert", "POST", "/sapi/v1/convert/acceptQuote", url.Values{"quoteId": {id}}, true, &res)
	if err != nil {
		res.OrderStatus = "UNKNOWN"
		if rejected(err) {
			res.OrderStatus = "FAIL"
		}
	}
	return d.recordQuote(q, res)
}
func (d *Desk) pollQuote(ctx context.Context, id string) {
	d.mu.Lock()
	q := d.s.Quotes[id]
	if d.busy["quote:"+id] || (q.Status != "UNKNOWN" && q.Status != "PROCESS") {
		d.mu.Unlock()
		return
	}
	d.busy["quote:"+id] = true
	d.mu.Unlock()
	defer d.release("quote:" + id)
	if d.x.mode == Paper {
		return
	}
	var res conversion
	if err := d.x.get(ctx, "convert", "/sapi/v1/convert/orderStatus", url.Values{"quoteId": {id}}, &res); err != nil {
		return
	}
	if !res.matches(q, true) {
		return
	}
	_, _ = d.recordQuote(q, res)
}
func (res conversion) matches(q Quote, full bool) bool {
	return (res.QuoteID == "" || res.QuoteID == q.ID) &&
		(q.OrderID == "" || res.OrderID.String() == q.OrderID) &&
		(!full && res.FromAsset == "" || res.FromAsset == q.From) &&
		(!full && res.ToAsset == "" || res.ToAsset == q.To) &&
		(!full && res.FromAmount == "" || number(res.FromAmount) == q.Amount) &&
		(!full && res.ToAmount == "" || number(res.ToAmount) == q.Receive)
}
func (d *Desk) recordQuote(q Quote, res conversion) (Quote, error) {
	if !res.matches(q, false) {
		res.OrderStatus = "UNKNOWN"
	}
	switch res.OrderStatus {
	case "FAIL":
		q.Status = "FAIL"
	case "SUCCESS", "PROCESS", "ACCEPT_SUCCESS":
		if id, e := res.OrderID.Int64(); e != nil || id <= 0 {
			q.Status = "UNKNOWN"
		} else {
			q.OrderID = res.OrderID.String()
			q.Status = "PROCESS"
			if res.OrderStatus == "SUCCESS" && res.matches(q, true) {
				q.Status = "SUCCESS"
			}
		}
	default:
		q.Status = "UNKNOWN"
	}
	d.mu.Lock()
	current := d.s.Quotes[q.ID]
	if current.Status != "PROCESS" && current.Status != "UNKNOWN" || current == q {
		d.mu.Unlock()
		return current, nil
	}
	if q.Status == "SUCCESS" {
		d.settleQuote(q)
	}
	d.s.Quotes[q.ID] = q
	if q.Status == "SUCCESS" {
		d.advanceRiskLocked()
	}
	err := d.save()
	d.mu.Unlock()
	if err == nil {
		d.recordQuoteActivity(model.AuditEvent{Kind: "CONVERT", Symbol: q.From + "/" + q.To, Reason: q.ID + " " + q.Status}, q)
	}
	return q, err
}

// Only swap assets managed by this book. Keep unrelated spot inventory separate.
func (d *Desk) settleQuote(q Quote) {
	if q.From == "USDT" {
		d.s.Cash -= q.Amount
	} else {
		d.s.Assets[q.From] -= q.Amount
		d.s.Rates[q.From] = q.Value / q.Amount
		if d.s.Assets[q.From] == 0 {
			delete(d.s.Assets, q.From)
			delete(d.s.Rates, q.From)
			delete(d.problems, "asset:"+q.From)
		}
	}
	if q.To == "USDT" {
		d.s.Cash += q.Receive
	} else {
		d.s.Assets[q.To] += q.Receive
		d.s.Rates[q.To] = q.Value / q.Receive
		if d.x.mode == Paper {
			d.s.Rates[q.To] *= 1 - feeRate
		}
	}
}
func (d *Desk) markAsset(ctx context.Context, asset string) {
	fx, err := d.x.rate(ctx, asset)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.s.Assets[asset] <= 0 {
		return
	}
	if err != nil {
		d.problems["asset:"+asset] = "闪兑资产估值失败"
		return
	}
	d.s.Rates[asset] = fx
	delete(d.problems, "asset:"+asset)
}
