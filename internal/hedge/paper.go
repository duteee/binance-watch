package hedge

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"binance-trader/internal/venue"
)

type wallet struct {
	Spot, Perp, Entry, Long, Free, Principal, Rate float64
	BorrowMS, LastMS                               int64
}

func (w wallet) owed(t int64) float64 {
	if w.Principal == 0 {
		return 0
	}
	hours := max(1, (t-w.BorrowMS+3599999)/3600000)
	return math.Round(w.Principal*(1+float64(hours)*w.Rate/2400)*1e8) / 1e8
}

// The drill venue has no key, storage or feed. It only holds pre-existing
// synthetic inventory and supports the same three unwind operations as Book.
type paperVenue struct {
	Cash     float64
	Assets   map[string]*wallet
	Reports  map[string]venue.Result
	IDs      []string
	cfg      Config
	now      func() time.Time
	fault    venue.Leg
	behavior string
}

func (v *paperVenue) Inspect(_ context.Context, s string) (venue.Snapshot, error) {
	t := v.now().UnixMilli()
	w := v.Assets[s]
	if w == nil || !okQty(w.Spot) || !okQty(w.Perp) || t-w.LastMS > 360000 {
		return venue.Snapshot{}, errors.New("模拟盘口没有最新完整行情")
	}
	p := v.cfg.Policy
	available := max(v.Cash, 0)
	x := venue.Snapshot{TimeMS: t, Symbol: s, PerpAsk: w.Perp, PerpBid: w.Perp, SpotAsk: w.Spot, SpotBid: w.Spot,
		PerpStep: p.Step, SpotStep: p.Step, BorrowStep: p.Step, RepayStep: 1e-8, PerpMin: p.MinOrder, SpotMin: p.MinOrder, PerpTick: 1e-10, SpotTick: 1e-10,
		PerpAskQty: p.Depth / w.Perp, PerpBidQty: p.Depth / w.Perp, SpotAskQty: p.Depth / w.Spot, SpotBidQty: p.Depth / w.Spot,
		PerpMaxQty: 1e12, SpotMaxQty: 1e12, AvailableMargin: available, AvailablePerp: available, Borrowable: p.Borrow / w.Spot, MarginLevel: 9,
		PerpQty: w.Long, Debt: w.owed(t), DebtPrincipal: w.Principal, FreeBase: w.Free, PerpEquity: v.Cash, OtherPositions: map[string]float64{}, OtherDebts: map[string]float64{}}
	for sym, a := range v.Assets {
		x.PerpEquity += a.Long * (a.Perp - a.Entry)
		x.MarginEquity += a.Spot * (a.Free - a.owed(t))
		if sym != s {
			if a.Long != 0 {
				x.OtherPositions[sym] = a.Long
			}
			if a.Principal != 0 {
				x.OtherDebts[sym[:len(sym)-4]] = a.Principal
			}
		}
	}
	return x, nil
}
func (v *paperVenue) Query(_ context.Context, r venue.Request) (venue.Result, error) {
	if f, ok := v.Reports[r.ID]; ok {
		return f, nil
	}
	return venue.Result{}, venue.ErrUnknown
}
func (v *paperVenue) Submit(ctx context.Context, r venue.Request) (venue.Result, error) {
	if _, ok := v.Reports[r.ID]; ok {
		return v.Query(ctx, r)
	}
	x, err := v.Inspect(ctx, r.Symbol)
	if err != nil {
		return venue.Result{}, err
	}
	q := r.Qty
	var fault string
	if r.Leg == v.fault {
		fault = v.behavior
		v.fault = ""
	}
	if fault == "reject" {
		return venue.Result{}, errors.New("模拟交易所明确拒绝")
	}
	if fault == "partial" {
		q = quant(q*.4, x.PerpStep, false)
	}
	if !okQty(q) {
		return venue.Result{}, errors.New("无成交")
	}
	w := v.Assets[r.Symbol]
	f := venue.Result{ID: "paper-" + r.ID, Qty: q, FeesKnown: true}
	rate := .001 + v.cfg.Policy.ExtraBps/10000
	switch r.Leg {
	case venue.PerpSell:
		if q > w.Long+1e-10 || w.Perp < r.Limit {
			return venue.Result{}, errors.New("只减仓拒绝")
		}
		v.Cash += q * (w.Perp - w.Entry)
		// Keep inventory on the synthetic venue's integer lot grid. E.g.
		// subtracting 4.45 twice from 10 in binary can leave 1.099999…
		// and manufacture an untradeable remainder when rounding down.
		w.Long = max(0, math.Round((w.Long-q)/x.PerpStep)*x.PerpStep)
		f.Price = w.Perp
	case venue.MarginBuy:
		if w.Spot > r.Limit {
			return venue.Result{}, errors.New("回购拒绝")
		}
		w.Free += q
		v.Cash -= q * w.Spot
		f.Price = w.Spot
		rate += .0005
	case venue.Repay:
		if q > w.Free+1e-10 || !almost(q, x.Debt) {
			return venue.Result{}, fmt.Errorf("还币数量与本息不符 %g / %g", q, x.Debt)
		}
		w.Principal = 0
		w.Free = max(0, w.Free-q)
	default:
		return venue.Result{}, errors.New("无效方向")
	}
	if f.Price > 0 {
		f.Fee = q * f.Price * rate
		f.FeeAsset = "USDT"
		v.Cash -= f.Fee
	}
	v.Reports[r.ID] = f
	v.IDs = append(v.IDs, r.ID)
	if len(v.IDs) > 256 {
		delete(v.Reports, v.IDs[0])
		v.IDs = v.IDs[1:]
	}
	if fault == "unknown" {
		return venue.Result{}, venue.ErrUnknown
	}
	return f, nil
}
