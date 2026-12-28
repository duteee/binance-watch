package trading

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/model"
)

// CheckStartup is for file-backed callers. The production SQLite entry point
// applies the same safeguards through portfolios.Open and CheckOtherLive.
func CheckStartup(root string, c config.Config, multi bool) error {
	if multi {
		b, err := os.ReadFile(filepath.Join(root, "state.json"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil {
			var old model.RuntimeState
			if json.Unmarshal(b, &old) != nil || len(old.Positions)+len(old.Pending)+len(old.Locks) > 0 || old.Halted {
				return errors.New("旧通道有持仓、风控锁或未决记录，请先用原配置核账")
			}
		}
	}
	if !multi || c.Execution.Mode != Live {
		b, err := os.ReadFile(filepath.Join(root, "trading", Live, "portfolio.json"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil {
			var s state
			if json.Unmarshal(b, &s) != nil || s.Version != 1 || s.Mode != Live || len(s.Open)+len(s.Pending) > 0 {
				return errors.New("多市场实盘账本尚未结清，请先核查")
			}
			for _, q := range s.Quotes {
				if q.Status == "UNKNOWN" || q.Status == "PROCESS" {
					return errors.New("多市场实盘闪兑尚未核账")
				}
			}
			if s.P2P != nil && s.P2P.Unknown != "" {
				return errors.New("实盘 P2P 广告操作尚未核对")
			}
		}
	}
	return nil
}

type Pending struct {
	CanReview bool        `json:"canReview,omitempty"`
	Ticket    Ticket      `json:"ticket"`
	Order     model.Order `json:"order"`
	Local     bool        `json:"local"`
}
type View struct {
	Dust        map[string]Residual    `json:"dust"`
	P2PAgent    bool                   `json:"p2pAgent"`
	P2PMerchant bool                   `json:"p2pMerchant"`
	P2PUnknown  string                 `json:"p2pUnknown,omitempty"`
	Settlements []Settlement           `json:"settlements"`
	Expiries    map[string]int64       `json:"expiries"`
	Portfolio   *PortfolioRisk         `json:"portfolio,omitempty"`
	Mode        string                 `json:"mode"`
	Markets     []string               `json:"markets"`
	Auto        bool                   `json:"auto"`
	Borrow      bool                   `json:"borrow"`
	OptionShort bool                   `json:"optionShort"`
	Leverage    bool                   `json:"leverage"`
	Leverages   map[string]int         `json:"leverages"`
	Risk        execution.RiskSnapshot `json:"risk"`
	Exposure    map[string]float64     `json:"exposure"`
	Pending     []Pending              `json:"pending"`
	Recent      []model.Order          `json:"recent"`
	Assets      map[string]float64     `json:"assets"`
	Quotes      []Quote                `json:"quotes"`
}

func (d *Desk) View() View {
	d.mu.Lock()
	defer d.mu.Unlock()
	p := d.permissions()
	v := View{Mode: d.x.mode, Auto: p.AutoTrade, Borrow: p.Borrow, OptionShort: p.OptionShort, Leverage: p.Leverage, Leverages: maps.Clone(d.s.Leverages),
		Risk: d.riskView(), Exposure: map[string]float64{}, Pending: []Pending{}, Recent: []model.Order{}, Assets: maps.Clone(d.s.Assets), Quotes: []Quote{}}
	if d.x.portfolio {
		pm := d.portfolioRisk(v.Risk)
		v.Portfolio = &pm
	}
	v.Dust = maps.Clone(d.s.Dust)
	for _, item := range v.Dust {
		v.Exposure[item.Universe] += item.Cost
	}
	v.P2PAgent = p.P2PAgent
	v.P2PMerchant = p.P2PMerchant
	if d.s.P2P != nil {
		v.P2PUnknown = d.s.P2P.Unknown
	}
	for _, u := range []string{"spot", "margin", "futures", "coinm", "options", "convert"} {
		if _, err := d.x.route(u); err == nil {
			v.Markets = append(v.Markets, u)
		}
	}
	if d.x.mode != Demo {
		v.Markets = append(v.Markets, "p2p")
	}
	for _, h := range d.s.Open {
		v.Exposure[h.Position.Universe] += h.Exposure
	}
	v.Expiries = map[string]int64{}
	for _, h := range d.s.Open {
		if h.Info.hasExpiry(h.Position.Universe, h.Position.Symbol) {
			v.Expiries[h.Position.EntryClientID] = h.Info.Expiry
		}
	}
	v.Settlements = append([]Settlement{}, d.s.Settlements...)
	slices.Reverse(v.Settlements)
	for asset, qty := range d.s.Assets {
		v.Exposure["convert"] += qty * d.s.Rates[asset]
	}
	for _, o := range d.s.Pending {
		v.Pending = append(v.Pending, Pending{Ticket: o.Ticket, Order: o.Order, Local: o.localTrigger() && !o.Triggered, CanReview: o.canReview(time.Now())})
		if o.Ticket.Action == "OPEN" {
			v.Exposure[o.Ticket.Universe] += o.Exposure
		}
	}
	sort.Slice(v.Pending, func(i, j int) bool { return v.Pending[i].Order.TS.After(v.Pending[j].Order.TS) })
	for _, q := range d.s.Quotes {
		if q.Status != "QUOTED" {
			v.Quotes = append(v.Quotes, q)
		}
	}
	sort.Slice(v.Quotes, func(i, j int) bool { return v.Quotes[i].Expires > v.Quotes[j].Expires })
	if len(v.Quotes) > 50 {
		v.Quotes = v.Quotes[:50]
	}
	v.Recent = append(v.Recent, d.s.Recent[max(len(d.s.Recent)-100, 0):]...)
	slices.Reverse(v.Recent)
	return v
}
