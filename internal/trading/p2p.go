package trading

import (
	"context"
	"errors"
	"maps"
	"math"
	"slices"
	"time"

	"binance-trader/internal/model"
)

// P2P uses its own funding wallet. Never infer a fiat deposit or move spot
// collateral based on an advertisement or a buyer's payment notification.
type P2PRequest struct {
	Mode      string   `json:"mode"`
	Action    string   `json:"action"`
	RequestID string   `json:"requestId,omitempty"`
	Confirm   string   `json:"confirm,omitempty"`
	ID        string   `json:"id,omitempty"`
	Asset     string   `json:"asset,omitempty"`
	Fiat      string   `json:"fiat,omitempty"`
	Side      string   `json:"side,omitempty"`
	Method    string   `json:"method,omitempty"`
	MethodIDs []string `json:"methodIds,omitempty"`
	Methods   []string `json:"methods,omitempty"`
	Amount    float64  `json:"amount,omitempty"`
	Price     float64  `json:"price,omitempty"`
	NewPrice  float64  `json:"newPrice,omitempty"`
	Minimum   float64  `json:"minimum,omitempty"`
	Maximum   float64  `json:"maximum,omitempty"`
	Page      int      `json:"page,omitempty"`
	Start     int64    `json:"startTimestamp,omitempty"`
	End       int64    `json:"endTimestamp,omitempty"`
}
type P2POrder struct {
	ID       string  `json:"id"`
	Side     string  `json:"side"`
	Status   string  `json:"status"`
	Asset    string  `json:"asset"`
	Fiat     string  `json:"fiat"`
	Price    float64 `json:"price"`
	Amount   float64 `json:"amount"`
	Total    float64 `json:"total"`
	At       int64   `json:"at"`
	Deadline int64   `json:"deadline,omitempty"`
}
type P2PAd struct {
	ID        string   `json:"id"`
	Side      string   `json:"side"`
	Asset     string   `json:"asset"`
	Fiat      string   `json:"fiat"`
	Price     float64  `json:"price"`
	Minimum   float64  `json:"minimum"`
	Maximum   float64  `json:"maximum"`
	Available float64  `json:"available"`
	MethodIDs []string `json:"methodIds,omitempty"`
	Methods   []string `json:"methods"`
	Status    int      `json:"status,omitempty"`
	Fixed     bool     `json:"fixed"`
}
type P2PMethod struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
type P2PResult struct {
	Orders  []P2POrder         `json:"orders"`
	Ads     []P2PAd            `json:"ads"`
	Methods []P2PMethod        `json:"methods,omitempty"`
	Wallet  map[string]float64 `json:"wallet,omitempty"`
	Locked  map[string]float64 `json:"locked,omitempty"`
	More    bool               `json:"more"`
	Message string             `json:"message,omitempty"`
}
type p2pState struct {
	// Paper balances are cents of CNY and ten-thousandths of USDT.
	Yuan     int64
	Coins    int64
	Orders   []P2POrder
	Unknown  string
	Requests map[string]bool
}

func (d *Desk) initP2P() error {
	if d.x.mode == Demo {
		return nil
	}
	if d.s.P2P == nil {
		d.s.P2P = &p2pState{Requests: map[string]bool{}}
		if d.x.mode == Paper {
			d.s.P2P.Yuan = 1000000
			d.s.P2P.Coins = 1000000
		}
		return d.save()
	}
	s := d.s.P2P
	if s.Yuan < 0 || s.Coins < 0 || s.Requests == nil || d.x.mode != Paper && (s.Yuan != 0 || s.Coins != 0 || len(s.Orders) != 0) {
		return errors.New("P2P 钱包异常")
	}
	for idx, v := range s.Orders {
		if !valid(v.Amount) || !valid(v.Total) || v.Asset != "USDT" || v.Fiat != "CNY" || v.Side != "BUY" && v.Side != "SELL" || !s.Requests[v.ID] ||
			!slices.Contains([]string{"UNPAID", "PAID", "CANCELED", "EXPIRED", "COMPLETED"}, v.Status) || idx != len(s.Orders)-1 && (v.Status == "UNPAID" || v.Status == "PAID") {
			return errors.New("P2P 订单记录异常")
		}
	}
	return nil
}
func (d *Desk) P2P(ctx context.Context, q P2PRequest) (P2PResult, error) {
	var out P2PResult
	if q.Mode != d.x.mode || q.Mode == Demo {
		return out, errors.New("当前环境不支持此 P2P 请求")
	}
	if q.Page == 0 {
		q.Page = 1
	}
	if q.Page < 1 || q.Page > 10000 || q.Side != "" && q.Side != "BUY" && q.Side != "SELL" {
		return out, errors.New("P2P 分页或方向无效")
	}
	d.p2pMu.Lock()
	defer d.p2pMu.Unlock()
	if q.Mode == Paper {
		d.mu.Lock()
		now := time.Now().UnixMilli()
		var expired, changed P2POrder
		// Writes between polls must still enforce the escrow deadline.
		if q.Action != "HISTORY" && q.Action != "SEARCH" {
			var err error
			expired, err = d.expireP2P(now)
			if err != nil {
				d.mu.Unlock()
				return P2PResult{}, err
			}
		}
		out, err := d.paperP2P(q, now)
		if err == nil && out.Message != "" {
			orders := d.s.P2P.Orders
			changed = orders[len(orders)-1]
		}
		d.mu.Unlock()
		prior := d.emitPaperP2P(expired)
		if changed.ID != "" {
			d.recordTradeActivity(model.AuditEvent{Kind: "P2P_PAPER", Symbol: "USDT/CNY", Reason: out.Message}, d.paperP2PActivity(changed), prior...)
		}
		return out, err
	}
	return d.liveP2P(ctx, q)
}

func paperAds() []P2PAd {
	return []P2PAd{
		{ID: "sim-buy", Side: "BUY", Asset: "USDT", Fiat: "CNY", Price: 7.02, Minimum: 1, Maximum: 10000, Available: 2000, Methods: []string{"模拟转账"}, Fixed: true},
		{ID: "sim-sell", Side: "SELL", Asset: "USDT", Fiat: "CNY", Price: 6.98, Minimum: 1, Maximum: 10000, Available: 2000, Methods: []string{"模拟转账"}, Fixed: true},
	}
}
func (s *p2pState) active() *P2POrder {
	if n := len(s.Orders); n > 0 {
		o := &s.Orders[n-1]
		if o.Status == "UNPAID" || o.Status == "PAID" {
			return o
		}
	}
	return nil
}
func (s *p2pState) refund(o *P2POrder) {
	if o.Side == "BUY" {
		s.Yuan += int64(math.Round(o.Total * 100))
	} else {
		s.Coins += int64(math.Round(o.Amount * 10000))
	}
}

// Call with d.mu held. Failed writes must not release escrow in memory.
func (d *Desk) savePaperWallet(next p2pState) error {
	previous := d.s.P2P
	d.s.P2P = &next
	if err := d.save(); err != nil {
		d.s.P2P = previous
		return err
	}
	return nil
}
func (d *Desk) expireP2P(now int64) (P2POrder, error) {
	s := d.s.P2P
	if s == nil {
		return P2POrder{}, nil
	}
	if o := s.active(); o != nil && o.Status == "UNPAID" && now >= o.Deadline {
		next := *s
		next.Orders = slices.Clone(s.Orders)
		next.refund(o)
		expired := next.active()
		expired.Status = "EXPIRED"
		if err := d.savePaperWallet(next); err != nil {
			return P2POrder{}, err
		}
		return *expired, nil
	}
	return P2POrder{}, nil
}
func (d *Desk) paperP2P(q P2PRequest, now int64) (P2PResult, error) {
	out := P2PResult{Wallet: map[string]float64{}, Locked: map[string]float64{}, Orders: []P2POrder{}, Ads: paperAds()}
	s := *d.s.P2P
	active := s.active()
	switch q.Action {
	case "HISTORY", "SEARCH":
	case "PLACE":
		if active != nil || d.risk().Halted || !idPattern.MatchString(q.RequestID) || s.Requests[q.RequestID] {
			return out, errors.New("存在进行中的订单、风险暂停或重复请求")
		}
		var ad P2PAd
		for _, v := range out.Ads {
			if v.ID == q.ID {
				ad = v
			}
		}
		if ad.ID == "" || q.Asset != ad.Asset || q.Fiat != ad.Fiat || q.Side != ad.Side || q.Price != ad.Price ||
			!multiple(q.Amount, 0.0001) || q.Amount > ad.Available || q.Amount > d.cfg().Risk.MaxOrderUSDT {
			return out, errors.New("请核对模拟广告、价格、数量和单笔上限")
		}
		coins := int64(math.Round(q.Amount * 10000))
		cents := (coins*int64(math.Round(ad.Price*100)) + 5000) / 10000
		if cents < int64(ad.Minimum*100) || cents > int64(ad.Maximum*100) {
			return out, errors.New("超出广告限额")
		}
		if q.Side == "BUY" {
			if cents > s.Yuan {
				return out, errors.New("虚拟法币不足")
			}
			s.Yuan -= cents
		} else {
			if coins > s.Coins {
				return out, errors.New("模拟资金钱包 USDT 不足")
			}
			s.Coins -= coins
		}
		s.Requests = maps.Clone(s.Requests)
		s.Requests[q.RequestID] = true
		s.Orders = slices.Clip(s.Orders)
		s.Orders = append(s.Orders, P2POrder{ID: q.RequestID, Asset: ad.Asset, Fiat: ad.Fiat, Price: ad.Price, Amount: float64(coins) / 10000, Total: float64(cents) / 100, Side: q.Side, Status: "UNPAID", At: now, Deadline: now + 900000})
		out.Message = "模拟订单已锁定资金"
	case "CANCEL", "PAY", "RELEASE":
		if active == nil || active.ID != q.ID {
			return out, errors.New("订单已变化，请刷新")
		}
		s.Orders = slices.Clone(s.Orders)
		active = s.active()
		switch {
		case active.Status == "UNPAID" && q.Action == "CANCEL":
			s.refund(active)
			active.Status = "CANCELED"
			out.Message = "模拟订单已取消并解除冻结"
		case active.Status == "UNPAID" && q.Action == "PAY":
			active.Status = "PAID"
			active.Deadline = 0
			out.Message = "已模拟付款，等待确认收款"
		case active.Status == "PAID" && q.Action == "RELEASE":
			if active.Side == "BUY" {
				s.Coins += int64(math.Round(active.Amount * 10000))
			} else {
				s.Yuan += int64(math.Round(active.Total * 100))
			}
			active.Status = "COMPLETED"
			out.Message = "模拟交易已完成"
		default:
			return out, errors.New("当前订单状态不允许此操作")
		}
	default:
		return out, errors.New("本地 P2P 不支持此操作")
	}
	if out.Message != "" {
		if err := d.savePaperWallet(s); err != nil {
			return P2PResult{}, err
		}
	}
	out.Wallet["USDT"] = float64(s.Coins) / 10000
	out.Wallet["CNY"] = float64(s.Yuan) / 100
	if o := s.active(); o != nil {
		if o.Side == "BUY" {
			out.Locked["CNY"] = o.Total
		} else {
			out.Locked["USDT"] = o.Amount
		}
	}
	end := max(0, len(s.Orders)-(q.Page-1)*20)
	out.Orders = append(out.Orders, s.Orders[max(0, end-20):end]...)
	slices.Reverse(out.Orders)
	out.More = end > 20
	return out, nil
}
