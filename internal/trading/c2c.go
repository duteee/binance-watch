package trading

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"binance-trader/internal/model"
)

const c2cAgent = "/sapi/v1/c2c/agent/"

var c2cNumber = regexp.MustCompile("^[0-9]{1,40}$")
var c2cMethod = regexp.MustCompile("^[a-zA-Z0-9_-]{1,64}$")
var invalidC2C = errors.New("P2P 参数或交易所回报不匹配")

// Agent POST uses signed query parameters and a separate JSON body. Restrict
// paths to the operations below. Never proxy arbitrary C2C fields or evidence.
func (x *exchange) c2c(ctx context.Context, path string, params url.Values, body, dst any) (int, error) {
	method := "GET"
	var payload []byte
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, invalidC2C
		}
		payload = raw
		method = "POST"
	}
	var envelope struct {
		Code    string
		Success *bool
		Data    json.RawMessage
		Total   int
	}
	if err := x.request(ctx, "spot", method, path, params, true, payload, &envelope); err != nil {
		return 0, err
	}
	if envelope.Code != "000000" || envelope.Success != nil && !*envelope.Success {
		return 0, errors.New("P2P 请求未确认，请核查账户权限与订单")
	}
	if string(envelope.Data) == "null" || json.Unmarshal(envelope.Data, dst) != nil {
		return 0, invalidC2C
	}
	return envelope.Total, nil
}

type c2cOrder struct {
	OrderNumber, TradeType, Asset, Fiat, FiatUnit   string
	OrderStatus                                     json.RawMessage
	Amount, TotalPrice, UnitPrice, Price            json.Number
	CreateTime, NotifyPayEndTime, ConfirmPayEndTime int64
}

func (v c2cOrder) public() (P2POrder, error) {
	status := strings.Trim(string(v.OrderStatus), "\"")
	if s := map[string]string{"1": "UNPAID", "2": "PAID", "3": "APPEALING", "4": "COMPLETED", "6": "CANCELED", "7": "SYSTEM_CANCELED"}[status]; s != "" {
		status = s
	}
	if v.Fiat == "" {
		v.Fiat = v.FiatUnit
	}
	side := v.TradeType
	if side == "0" {
		side = "BUY"
	} else if side == "1" {
		side = "SELL"
	}
	if !c2cNumber.MatchString(v.OrderNumber) || !assetPattern.MatchString(v.Asset) || !assetPattern.MatchString(v.Fiat) || status == "" || side != "BUY" && side != "SELL" || !valid(number(v.Amount)) {
		return P2POrder{}, invalidC2C
	}
	price := max(number(v.Price), number(v.UnitPrice))
	if price == 0 {
		price = number(v.TotalPrice) / number(v.Amount)
	}
	deadline := int64(0)
	switch status {
	case "UNPAID":
		deadline = v.NotifyPayEndTime
	case "PAID":
		deadline = v.ConfirmPayEndTime
	}
	return P2POrder{ID: v.OrderNumber, Side: side, Asset: v.Asset, Fiat: v.Fiat, Price: price, Amount: number(v.Amount), Total: number(v.TotalPrice), Status: status, At: v.CreateTime, Deadline: deadline}, nil
}

type c2cAd struct {
	AdvNo, Asset, FiatUnit, TradeType                                                              string
	Price, MinSingleTransAmount, MaxSingleTransAmount, InitAmount, SurplusAmount, TradableQuantity json.Number
	PriceType, AdvStatus                                                                           int
	TradeMethods                                                                                   []struct {
		Identifier, TradeMethodName string
		PayID                       json.Number
	}
}

func (v c2cAd) public(own bool) P2PAd {
	avail := number(v.SurplusAmount)
	if v.TradableQuantity != "" && (!own || v.SurplusAmount == "") {
		avail = number(v.TradableQuantity)
	}
	ad := P2PAd{ID: v.AdvNo, Asset: v.Asset, Fiat: v.FiatUnit, Side: v.TradeType, Status: v.AdvStatus, Fixed: v.PriceType == 1, Price: number(v.Price), Minimum: number(v.MinSingleTransAmount), Maximum: number(v.MaxSingleTransAmount), Available: avail, Methods: []string{}}
	for _, m := range v.TradeMethods {
		name := m.TradeMethodName
		if name == "" {
			name = m.Identifier
		}
		ad.Methods = append(ad.Methods, name)
		if own {
			id := m.Identifier
			if !c2cMethod.MatchString(id) || m.PayID != "" && !c2cNumber.MatchString(m.PayID.String()) {
				id = ""
			} else if m.PayID != "" {
				// Bind a specific account without exporting its payId.
				id = fmt.Sprintf("%s-%x", id, sha256.Sum256([]byte(v.AdvNo+"/"+m.PayID.String())))
			}
			ad.MethodIDs = append(ad.MethodIDs, id)
		}
	}
	return ad
}
func (x *exchange) ownAds(ctx context.Context, page int) ([]P2PAd, bool, error) {
	var rows []c2cAd
	total, err := x.c2c(ctx, c2cAgent+"ads/listWithPagination", nil, map[string]int{"page": page, "rows": 20}, &rows)
	if err != nil {
		return nil, false, err
	}
	out := []P2PAd{}
	for _, v := range rows {
		if !c2cNumber.MatchString(v.AdvNo) {
			return nil, false, invalidC2C
		}
		out = append(out, v.public(true))
	}
	return out, total > page*20 || total == 0 && len(out) == 20, nil
}
func (x *exchange) methods(ctx context.Context, side string) ([]P2PMethod, error) {
	var rows []struct {
		PayID                       json.Number
		Identifier, TradeMethodName string
	}
	path := c2cAgent + "ads/getPayMethodByUserId"
	var body any
	if side == "BUY" {
		path = c2cAgent + "ads/listAllTradeMethods"
		body = struct{}{}
	}
	if _, err := x.c2c(ctx, path, nil, body, &rows); err != nil {
		return nil, err
	}
	out := []P2PMethod{}
	for _, v := range rows {
		id := v.PayID.String()
		if side == "BUY" {
			id = v.Identifier
		}
		if c2cMethod.MatchString(id) {
			out = append(out, P2PMethod{ID: id, Name: v.TradeMethodName})
		}
	}
	return out, nil
}
func (d *Desk) liveP2P(ctx context.Context, q P2PRequest) (P2PResult, error) {
	out := P2PResult{Ads: []P2PAd{}, Orders: []P2POrder{}}
	p := d.permissions()
	if q.Action != "HISTORY" && !p.P2PAgent {
		return out, errors.New("未授权币安 P2P Agent 接口")
	}
	switch q.Action {
	case "HISTORY", "ORDERS", "DETAIL":
		var orders []c2cOrder
		var err error
		var total int
		switch q.Action {
		case "HISTORY":
			p := url.Values{"page": {strconv.Itoa(q.Page)}, "rows": {"20"}}
			if q.Side != "" {
				p.Set("tradeType", q.Side)
			}
			if q.Start != 0 || q.End != 0 {
				if q.Start <= 0 || q.End <= q.Start || q.End-q.Start > 30*86400000 {
					return out, errors.New("P2P 历史查询跨度最多 30 天")
				}
				p.Set("startTimestamp", strconv.FormatInt(q.Start, 10))
				p.Set("endTimestamp", strconv.FormatInt(q.End, 10))
			}
			total, err = d.x.c2c(ctx, "/sapi/v1/c2c/orderMatch/listUserOrderHistory", p, nil, &orders)
		case "ORDERS":
			req := map[string]any{"page": q.Page, "rows": 20, "orderStatusList": []int{1, 2, 3}}
			total, err = d.x.c2c(ctx, c2cAgent+"orderMatch/listOrders", nil, req, &orders)
		case "DETAIL":
			if !c2cNumber.MatchString(q.ID) {
				return out, invalidC2C
			}
			var item c2cOrder
			_, err = d.x.c2c(ctx, c2cAgent+"orderMatch/getUserOrderDetail", nil, map[string]string{"orderNumber": q.ID}, &item)
			if item.OrderNumber != q.ID {
				return out, invalidC2C
			}
			orders = []c2cOrder{item}
		}
		if err != nil {
			return out, err
		}
		for _, v := range orders {
			row, err := v.public()
			if err != nil {
				return out, err
			}
			out.Orders = append(out.Orders, row)
		}
		out.More = total > q.Page*20 || total == 0 && len(orders) == 20
	case "SEARCH":
		if !assetPattern.MatchString(q.Asset) || !assetPattern.MatchString(q.Fiat) || q.Side == "" || q.Amount < 0 || q.Method != "" && !c2cMethod.MatchString(q.Method) {
			return out, invalidC2C
		}
		req := map[string]any{"asset": q.Asset, "fiat": q.Fiat, "tradeType": q.Side, "page": q.Page, "rows": 20}
		if q.Amount > 0 {
			req["transAmount"] = q.Amount
		}
		if q.Method != "" {
			req["payTypes"] = []string{q.Method}
		}
		var rows []struct{ Adv c2cAd }
		total, err := d.x.c2c(ctx, c2cAgent+"ads/search", nil, req, &rows)
		if err != nil {
			return out, err
		}
		for _, v := range rows {
			ad := v.Adv.public(false)
			if !c2cNumber.MatchString(ad.ID) || ad.Asset != q.Asset || ad.Fiat != q.Fiat || !valid(ad.Price) {
				return out, invalidC2C
			}
			ad.Side = q.Side // the user takes the other side of the advertiser
			out.Ads = append(out.Ads, ad)
		}
		out.More = total > q.Page*20 || total == 0 && len(rows) == 20
	case "MY_ADS":
		var err error
		out.Ads, out.More, err = d.x.ownAds(ctx, q.Page)
		if err != nil {
			return out, err
		}
		d.mu.Lock()
		d.reviewedP2P = d.s.P2P.Unknown
		d.mu.Unlock()
	case "METHODS":
		if q.Side == "" {
			return out, invalidC2C
		}
		var err error
		out.Methods, err = d.x.methods(ctx, q.Side)
		if err != nil {
			return out, err
		}
	case "CREATE_AD", "REPRICE", "ONLINE", "OFFLINE", "CLOSE_AD", "REVIEW":
		if !p.P2PMerchant || q.Confirm != "live-"+q.Action {
			return out, errors.New("商家广告操作未授权或缺少明确确认")
		}
		return d.adCommand(ctx, q)
	default:
		return out, errors.New("请在币安官方页面完成下单、付款、放币或申诉")
	}
	return out, nil
}

func (q P2PRequest) matchesOffline(ad P2PAd) bool {
	if len(ad.MethodIDs) == 0 || len(ad.Methods) != len(ad.MethodIDs) || !slices.Equal(ad.MethodIDs, q.MethodIDs) {
		return false
	}
	for n, id := range ad.MethodIDs {
		if id == "" || strings.TrimSpace(ad.Methods[n]) == "" {
			return false
		}
	}
	return ad.ID == q.ID && ad.Fixed && ad.Status == 3 && ad.Asset == q.Asset && ad.Fiat == q.Fiat &&
		ad.Side == q.Side && ad.Price == q.Price && ad.Available == q.Amount && ad.Minimum == q.Minimum &&
		ad.Maximum == q.Maximum && slices.Equal(ad.Methods, q.Methods) &&
		q.Side != "" && assetPattern.MatchString(q.Asset) && assetPattern.MatchString(q.Fiat) &&
		valid(q.Amount) && valid(q.Price) && valid(q.Minimum) && q.Maximum >= q.Minimum
}

// Binance requires the complete ad for an edit. Only round-trip the owner's
// original object on the server. The client can change just the fixed price.
func (x *exchange) repriceDraft(ctx context.Context, q P2PRequest) (map[string]json.RawMessage, error) {
	if !c2cNumber.MatchString(q.ID) || !valid(q.NewPrice) || q.NewPrice == q.Price || math.IsInf(q.NewPrice*q.Amount, 0) {
		return nil, invalidC2C
	}
	var raw json.RawMessage
	if _, err := x.c2c(ctx, c2cAgent+"ads/getDetailByNo", url.Values{"advNo": {q.ID}}, struct{}{}, &raw); err != nil {
		return nil, err
	}
	var ad c2cAd
	var draft map[string]json.RawMessage
	if json.Unmarshal(raw, &ad) != nil || json.Unmarshal(raw, &draft) != nil || !q.matchesOffline(ad.public(true)) ||
		len(ad.TradeMethods) == 0 || !valid(number(ad.InitAmount)) || q.Maximum > number(ad.InitAmount)*q.NewPrice+1e-8 {
		return nil, errors.New("请核对原广告、付款方式和限额，仅支持下线的固定价广告改价")
	}
	draft["price"] = json.RawMessage(num(q.NewPrice))
	draft["tradeType"] = json.RawMessage(map[string]string{"BUY": `"0"`, "SELL": `"1"`}[q.Side])
	draft["advStatus"] = json.RawMessage("3")
	delete(draft, "onlineNow")
	return draft, nil
}

func (d *Desk) adCommand(ctx context.Context, q P2PRequest) (P2PResult, error) {
	out := P2PResult{Orders: []P2POrder{}, Ads: []P2PAd{}}
	if q.Action == "REVIEW" {
		d.mu.Lock()
		if q.ID == "" || q.ID != d.s.P2P.Unknown || q.ID != d.reviewedP2P {
			d.mu.Unlock()
			return out, errors.New("请先读取并核对我的广告")
		}
		d.s.P2P.Unknown = ""
		err := d.save()
		if err != nil {
			d.s.P2P.Unknown = q.ID
			d.mu.Unlock()
			return P2PResult{}, err
		}
		d.mu.Unlock()
		a := d.tradeStatus(q.ID, model.Activity{Kind: "trade.p2p", Universe: "p2p", Status: "P2P_REVIEW", Reason: "已记录人工核对"})
		d.recordTradeActivity(model.AuditEvent{Kind: "P2P_REVIEW", Reason: q.ID}, a)
		out.Message = "已记录人工核对"
		return out, err
	}
	if !idPattern.MatchString(q.RequestID) {
		return out, invalidC2C
	}
	status := map[string]int{"ONLINE": 1, "OFFLINE": 3, "CLOSE_AD": 4}[q.Action]
	notice := P2PAd{Asset: q.Asset, Fiat: q.Fiat, Side: q.Side, Price: q.Price, Available: q.Amount}
	var draft map[string]any
	var update map[string]json.RawMessage
	if q.Action == "REPRICE" {
		var err error
		update, err = d.x.repriceDraft(ctx, q)
		if err != nil {
			return out, err
		}
	} else if q.Action == "CREATE_AD" {
		if q.Side == "" || !assetPattern.MatchString(q.Asset) || !assetPattern.MatchString(q.Fiat) || !valid(q.Amount) || !valid(q.Price) || !valid(q.Minimum) || q.Maximum < q.Minimum || q.Maximum > q.Price*q.Amount+1e-8 || q.Method == "" {
			return out, invalidC2C
		}
		methods, err := d.x.methods(ctx, q.Side)
		if err != nil {
			return out, err
		}
		var method map[string]any
		for _, v := range methods {
			if v.ID != q.Method {
				continue
			}
			if q.Side == "SELL" {
				id, e := strconv.ParseInt(v.ID, 10, 64)
				if e == nil && id > 0 {
					method = map[string]any{"payId": id}
				}
			} else {
				method = map[string]any{"identifier": v.ID}
			}
		}
		if method == nil {
			return out, errors.New("无可用的 P2P 支付方式")
		}
		draft = map[string]any{"classify": "mass", "asset": q.Asset, "fiatUnit": q.Fiat, "tradeType": map[string]string{"BUY": "0", "SELL": "1"}[q.Side], "priceType": 1, "price": q.Price, "initAmount": q.Amount, "minSingleTransAmount": q.Minimum, "maxSingleTransAmount": q.Maximum, "tradeMethods": []any{method}, "buyerKycLimit": 1, "onlineNow": false}
	} else {
		if status == 0 || !c2cNumber.MatchString(q.ID) {
			return out, invalidC2C
		}
		ads, _, err := d.x.ownAds(ctx, q.Page)
		if err != nil {
			return out, err
		}
		found := false
		for _, ad := range ads {
			if ad.ID != q.ID {
				continue
			}
			if ad.Status == 4 || ad.Status == status {
				return out, errors.New("广告当前状态不允许此操作")
			}
			if status == 1 && !q.matchesOffline(ad) {
				return out, errors.New("请重新核对广告，仅支持上线已确认的固定价广告")
			}
			notice = ad
			found = true
		}
		if !found {
			return out, errors.New("未在当前商家广告中找到原广告")
		}
	}
	exposure := 0.0
	if status == 1 || draft != nil || update != nil {
		fx, err := d.x.rate(ctx, q.Asset)
		if err != nil {
			return out, err
		}
		exposure = q.Amount * fx
		if !valid(exposure) || math.IsInf(q.Price*q.Amount, 0) {
			return out, invalidC2C
		}
	}
	d.routeMu.RLock()
	defer d.routeMu.RUnlock()
	if !d.permissions().P2PMerchant {
		return out, errors.New("商家广告操作授权已关闭，未提交修改")
	}
	d.mu.Lock()
	s := d.s.P2P
	if s.Unknown != "" || s.Requests[q.RequestID] || exposure > 0 && (d.risk().Halted || exposure > d.cfg().Risk.MaxOrderUSDT) {
		d.mu.Unlock()
		return out, errors.New("广告操作待核查、重复请求或超过风控限制")
	}
	s.Requests[q.RequestID] = true
	s.Unknown = q.Action + "-" + q.RequestID
	d.reviewedP2P = ""
	err := d.save()
	d.mu.Unlock()
	if err != nil {
		return out, err
	}
	price := q.Price
	if update != nil {
		price = q.NewPrice
		notice.Price = price
	}
	d.RecordAudit(model.AuditEvent{Kind: "P2P_REQUEST", TS: time.Now(), Symbol: q.Asset + "/" + q.Fiat, Qty: q.Amount, Price: price, Reason: q.Action + " " + q.RequestID, Detail: q.ID})
	d.mu.Lock()
	storageFailed := d.s.Locks["storage"] != ""
	d.mu.Unlock()
	if storageFailed {
		return P2PResult{}, errors.New("广告审计写入失败，未提交，请核对账本和我的广告")
	}
	a := adActivity(notice)
	a.Status, a.Reason = "P2P_REQUEST", "开始提交广告操作"
	// Only the receipt can carry proof that we passed the pre-send gate.
	submitted := d.tradeStatus(q.RequestID, a)
	submitted.Original = new(model.ActivityPublication)
	d.emit("activity", submitted)
	revoked := !d.permissions().P2PMerchant
	if revoked {
		// No request was sent. Retain its ID and clear the review lock
		// through the same durable path as a confirmed exchange response.
		out.Message = "商家广告操作授权已关闭，未提交修改"
	} else if update != nil {
		var ok bool
		_, err = d.x.c2c(ctx, c2cAgent+"ads/update", nil, update, &ok)
		if err == nil && !ok {
			err = invalidC2C
		}
		out.Message = "已提交广告改价 " + q.ID + "，请复核价格和下线状态"
	} else if draft != nil {
		var id string
		_, err = d.x.c2c(ctx, c2cAgent+"ads/post", nil, draft, &id)
		if err == nil && !c2cNumber.MatchString(id) {
			err = invalidC2C
		}
		out.Message = "已提交固定价广告 " + id + "，请复核上线状态"
	} else {
		var result struct {
			Status   bool
			FailList []json.RawMessage
		}
		_, err = d.x.c2c(ctx, c2cAgent+"ads/updateStatus", nil, map[string]any{"advNos": []string{q.ID}, "advStatus": status}, &result)
		if err == nil && (!result.Status || len(result.FailList) > 0) {
			err = invalidC2C
		}
		out.Message = "广告状态已更新 " + q.ID
	}
	if err != nil {
		a.Status, a.Reason = "UNKNOWN", "广告操作未确认，请核对我的广告，勿重复提交"
		d.emit("activity", d.tradeStatus(q.RequestID, a))
		return P2PResult{}, errors.New("广告操作未确认，请核对我的广告，不要重复提交")
	}
	d.mu.Lock()
	s.Unknown = ""
	err = d.save()
	if err != nil {
		s.Unknown = q.Action + "-" + q.RequestID
	}
	d.mu.Unlock()
	a.Status, a.Reason = "P2P_RESULT", "广告操作已收到回执，请核对广告状态"
	if revoked {
		a.Status, a.Reason = "CANCELED", out.Message
		if err == nil {
			err = errors.New(out.Message)
		}
	}
	d.recordTradeActivity(model.AuditEvent{Kind: "P2P_RESULT", Reason: q.RequestID, Detail: out.Message}, d.tradeStatus(q.RequestID, a), submitted)
	return out, err
}
