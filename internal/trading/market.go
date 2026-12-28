package trading

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	"binance-trader/internal/execution"
)

var symbolPattern = regexp.MustCompile("^[A-Z0-9][A-Z0-9_-]{1,63}$")
var assetPattern = regexp.MustCompile("^[A-Z0-9]{1,24}$")
var errEmptyBook = errors.New("双边盘口缺失")

func (d *Desk) Book(ctx context.Context, u, symbol string) (map[string]any, error) {
	if u == "convert" {
		return nil, errors.New("闪兑请使用询价接口")
	}
	i, err := d.x.instrument(ctx, u, symbol)
	if err != nil {
		return nil, err
	}
	b, err := d.x.depth(ctx, u, symbol, i)
	if err != nil {
		return nil, err
	}
	return map[string]any{"mode": d.x.mode, "symbol": symbol, "universe": u, "bid": b.price(false), "ask": b.price(true), "tick": i.Tick, "step": i.Step, "minQty": i.MinQty, "minValue": i.MinValue, "unit": i.Unit, "quote": i.Quote, "base": i.Base, "fx": b.fx, "underlying": b.underlying, "expiry": i.Expiry}, nil
}

func valid(v float64) bool { return v > 0 && !math.IsInf(v, 0) }
func multiple(v, step float64) bool {
	return valid(v) && valid(step) && math.Abs(v/step-math.Round(v/step)) < 1e-7
}

type instrument struct {
	Pair, ContractType, OptionSide             string
	Strike                                     float64
	Base, Quote, Underlying                    string
	Tick, Step, MinQty, MaxQty, MinValue, Unit float64
	MarketStep, MarketMin, MarketMax           float64
	Expiry                                     int64
	Inverse, Naked                             bool
}
type ruleCache struct {
	at    time.Time
	items map[string]instrument
}
type exchangeSymbol struct {
	Pair, ContractType, Side                                          string
	StrikePrice                                                       json.Number
	Symbol, Status, ContractStatus, BaseAsset, QuoteAsset, Underlying string
	IsMarginTradingAllowed                                            *bool
	ContractSize, Unit, MinQty, MaxQty                                json.Number
	ExpiryDate, DeliveryDate                                          int64
	NakedSell                                                         bool
	Filters                                                           []struct {
		FilterType                                                string
		TickSize, StepSize, MinQty, MaxQty, Notional, MinNotional json.Number
	}
}

func (x *exchange) instrument(ctx context.Context, u, symbol string) (instrument, error) {
	if !symbolPattern.MatchString(symbol) {
		return instrument{}, errors.New("交易对格式无效")
	}
	r, err := x.route(u)
	if err != nil {
		return instrument{}, err
	}
	x.mu.Lock()
	c := x.rules[u]
	x.mu.Unlock()
	if time.Since(c.at) > 10*time.Minute {
		var info struct{ Symbols, OptionSymbols []exchangeSymbol }
		if err = x.call(ctx, u, "GET", r.prefix+"/exchangeInfo", nil, false, &info); err != nil {
			return instrument{}, err
		}
		if u == "options" {
			info.Symbols = info.OptionSymbols
		}
		c = ruleCache{time.Now(), map[string]instrument{}}
		for _, s := range info.Symbols {
			if (s.Status != "TRADING" && s.ContractStatus != "TRADING" && !(u == "options" && s.Status == "")) || (u == "margin" && s.IsMarginTradingAllowed != nil && !*s.IsMarginTradingAllowed) {
				continue
			}
			i := instrument{Base: s.BaseAsset, Quote: s.QuoteAsset, Underlying: s.Underlying, MinQty: number(s.MinQty), MaxQty: number(s.MaxQty), Unit: 1, Inverse: u == "coinm", Naked: s.NakedSell}
			if i.Inverse {
				i.Unit = number(s.ContractSize)
			}
			if futures(u) && !strings.Contains(s.ContractType, "PERPETUAL") && !strings.HasSuffix(s.Symbol, "_PERP") {
				i.Pair = s.Pair
				i.ContractType = s.ContractType
				i.Expiry = s.DeliveryDate
			}
			if u == "options" {
				i.Base = strings.TrimSuffix(s.Underlying, s.QuoteAsset)
				i.Unit = number(s.Unit)
				i.Expiry = s.ExpiryDate
				i.Strike = number(s.StrikePrice)
				i.OptionSide = s.Side
			}
			for _, f := range s.Filters {
				switch f.FilterType {
				case "PRICE_FILTER":
					i.Tick = number(f.TickSize)
				case "MARKET_LOT_SIZE":
					i.MarketStep = number(f.StepSize)
					i.MarketMin = number(f.MinQty)
					i.MarketMax = number(f.MaxQty)
				case "MIN_NOTIONAL", "NOTIONAL":
					i.MinValue = max(i.MinValue, number(f.MinNotional), number(f.Notional))
				}
				if f.FilterType == "LOT_SIZE" || (u == "options" && number(f.StepSize) > 0) {
					i.Step = number(f.StepSize)
					i.MinQty = max(i.MinQty, number(f.MinQty))
					if number(f.MaxQty) > 0 {
						i.MaxQty = number(f.MaxQty)
					}
				}
			}
			if valid(i.Unit) && valid(i.Tick) && valid(i.Step) && i.Base != "" && i.Quote != "" {
				c.items[s.Symbol] = i
			}
		}
		x.mu.Lock()
		x.rules[u] = c
		x.mu.Unlock()
	}
	i, ok := c.items[symbol]
	if !ok || (i.Expiry > 0 && i.Expiry <= time.Now().UnixMilli()) {
		return i, fmt.Errorf("%s 暂不可交易或缺少交易规则", symbol)
	}
	return i, nil
}

func (i instrument) pair() string {
	if i.Pair != "" {
		return i.Pair
	}
	return i.Base + i.Quote
}

type level struct{ price, qty float64 }
type book struct {
	bids, asks     []level
	fx, underlying float64
	at             time.Time
}

func (b book) price(buy bool) float64 {
	if buy {
		return b.asks[0].price
	}
	return b.bids[0].price
}
func (b book) mid() float64 { return (b.price(true) + b.price(false)) / 2 }
func (x *exchange) rate(ctx context.Context, asset string) (float64, error) {
	if asset == "USDT" {
		return 1, nil
	}
	var t struct{ Price json.Number }
	if err := x.call(ctx, "spot", "GET", "/api/v3/ticker/price", params(asset+"USDT"), false, &t); err != nil {
		return 0, err
	}
	if !valid(number(t.Price)) {
		return 0, errors.New("缺少 USDT 汇率")
	}
	return number(t.Price), nil
}
func (x *exchange) depth(ctx context.Context, u, symbol string, i instrument) (book, error) {
	r, err := x.route(u)
	if err != nil {
		return book{}, err
	}
	p := params(symbol)
	p.Set("limit", "10")
	var raw struct{ Bids, Asks [][]json.Number }
	at := time.Now()
	if err = x.call(ctx, u, "GET", r.prefix+"/depth", p, false, &raw); err != nil {
		return book{}, err
	}
	parse := func(rows [][]json.Number) []level {
		out := []level{}
		for _, v := range rows {
			if len(v) >= 2 && valid(number(v[0])) && valid(number(v[1])) {
				out = append(out, level{number(v[0]), number(v[1])})
			}
		}
		return out
	}
	b := book{bids: parse(raw.Bids), asks: parse(raw.Asks), fx: 1, at: at}
	if (len(raw.Bids) == 0 || len(raw.Asks) == 0) && raw.Bids != nil && raw.Asks != nil {
		return b, errEmptyBook
	}
	if len(b.bids) == 0 || len(b.asks) == 0 || b.price(true) < b.price(false) {
		return b, errors.New("盘口异常或倒挂")
	}
	if !i.Inverse {
		b.fx, err = x.rate(ctx, i.Quote)
	}
	if u == "options" && err == nil {
		b.underlying, err = x.rate(ctx, i.Base)
	}
	if time.Since(at) > 10*time.Second {
		return b, errors.New("行情已过期")
	}
	return b, err
}

// COIN-M is quoted in contracts of a fixed USD face value. Other markets use
// a base quantity multiplied by the option unit (one for linear products).
func (i instrument) value(q, px, fx float64) float64 {
	if i.Inverse {
		return q * i.Unit
	}
	return q * i.Unit * px * fx
}
func (i instrument) pnl(q, entry, exit, fx float64, short bool) float64 {
	v := q * i.Unit * (exit - entry) * fx
	if i.Inverse {
		v = q * i.Unit * (1/entry - 1/exit) * exit
	}
	if short {
		return -v
	}
	return v
}
func (i instrument) avg(q, px, d, p float64) float64 {
	if q == 0 {
		return p
	}
	if i.Inverse {
		return (q + d) / (q/px + d/p)
	}
	return (q*px + d*p) / (q + d)
}
func (i instrument) size(amount, price, fx float64, market bool) float64 {
	step := i.Step
	if market {
		step = max(step, i.MarketStep)
	}
	return execution.RoundDown(amount/i.value(1, price, fx), step)
}
func (i instrument) check(q, px float64, market bool) error {
	if !multiple(q, i.Step) || q < i.MinQty || (i.MaxQty > 0 && q > i.MaxQty) ||
		(market && ((i.MarketStep > 0 && !multiple(q, i.MarketStep)) || q < i.MarketMin || (i.MarketMax > 0 && q > i.MarketMax))) {
		return fmt.Errorf("数量不符合交易规则，步长 %s，最小数量 %s", num(i.Step), num(i.MinQty))
	}
	if i.value(q, px, 1) < i.MinValue {
		return fmt.Errorf("名义价值小于 %s %s", num(i.MinValue), i.Quote)
	}
	return nil
}
