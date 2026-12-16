// Package hedge owns a dedicated pair account. Only the worker goroutine
// mutates the book. Readers receive immutable, serialized snapshots.
package hedge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"

	"binance-trader/internal/venue"
)

type Config struct {
	PaperScan         int          `json:"paperScan,omitempty"`
	ParticipationPct  float64      `json:"participationPct"`
	Symbols           []string     `json:"symbols"`
	Policy            LedgerPolicy `json:"policy"`
	SlippageBps       float64      `json:"slippageBps"`
	MaxSpreadBps      float64      `json:"maxSpreadBps"`
	MinMarginLevel    float64      `json:"minMarginLevel"`
	MinLiquidationPct float64      `json:"minLiquidationPct"`
	MaxAgeSec         int64        `json:"maxAgeSec"`
}

func (c Config) Validate() error {
	if c.PaperScan != 0 {
		return errors.New("模拟预筛已移除")
	}
	validPct := func(v float64) bool { return v > 0 && v <= 100 }
	if !okQty(c.Policy.Equity) || c.Policy.Equity > 1e12 ||
		!validPct(c.Policy.DailyLossPct) || !validPct(c.Policy.DrawdownPct) ||
		!validPct(c.SlippageBps) || !validPct(c.MinLiquidationPct) ||
		!okQty(c.MinMarginLevel) || c.MinMarginLevel <= 1 {
		return errors.New("存量退出需要有效的权益、亏损预算、滑点上限、保证金与强平距离限制")
	}
	if len(c.Symbols) < 1 || len(c.Symbols) > 6 {
		return errors.New("每个配对账户需配置 1 至 6 个交易对")
	}
	seen := map[string]bool{}
	for _, s := range c.Symbols {
		if seen[s] || len(s) < 5 || len(s) > 28 || !strings.HasSuffix(s, "USDT") || s == "FIGHTUSDT" || strings.Trim(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") != "" {
			return fmt.Errorf("不支持或重复的交易对 %q", s)
		}
		seen[s] = true
	}
	return nil
}

type Position struct {
	MarkGross      float64            `json:"markGross"`
	Plan           Decision           `json:"plan"`
	Phase          string             `json:"phase"`
	Reason         string             `json:"reason"`
	BaseStart      float64            `json:"baseStart"`
	Loan           float64            `json:"loan"`
	Sold           float64            `json:"sold"`
	Bought         float64            `json:"bought"`
	Perp           float64            `json:"perp"`
	Repaid         float64            `json:"repaid"`
	BaseFees       float64            `json:"baseFees"`
	SpotCash       float64            `json:"spotCash"`
	PerpPnL        float64            `json:"perpPnl"`
	PerpEntry      float64            `json:"perpEntry"`
	Fees           map[string]float64 `json:"fees"`
	FeesUnverified bool               `json:"feesUnverified"`
	Debt           float64            `json:"debt"`
	Dust           float64            `json:"dust"`
	Attempts       int                `json:"attempts"`
	LastTry        int64              `json:"lastTry"`
}

type Event struct {
	At      int64          `json:"at"`
	Symbol  string         `json:"symbol"`
	Type    string         `json:"type"`
	Text    string         `json:"text"`
	Request *venue.Request `json:"request,omitempty"`
	Result  *venue.Result  `json:"result,omitempty"`
}
type State struct {
	// Keep opaque observations in the disk copy, never publish or act on them.
	Screen       json.RawMessage           `json:"screen,omitempty"`
	Capacity     json.RawMessage           `json:"capacity,omitempty"`
	Version      int                       `json:"version"`
	Sequence     uint64                    `json:"sequence"`
	Mode         string                    `json:"mode"`
	AsOf         int64                     `json:"asOf"`
	LastBar      int64                     `json:"lastBar"`
	Positions    map[string]*Position      `json:"positions"`
	Pending      *venue.Request            `json:"pending,omitempty"`
	Waiting      map[string]*venue.Request `json:"waiting,omitempty"`
	Cooldowns    map[string]int64          `json:"cooldowns"`
	Paused       bool                      `json:"paused"`
	Emergency    bool                      `json:"emergency"`
	Review       string                    `json:"review,omitempty"`
	Problem      string                    `json:"problem,omitempty"`
	DailyStop    bool                      `json:"dailyStop"`
	DrawdownStop bool                      `json:"drawdownStop"`
	Day          int64                     `json:"day"`
	DayStart     float64                   `json:"dayStart"`
	Equity       float64                   `json:"equity"`
	Peak         float64                   `json:"peak"`
	Gross        float64                   `json:"gross"`
	Recent       []Event                   `json:"recent"`
	Completed    []Position                `json:"completed"`
	Candidates   json.RawMessage           `json:"candidates,omitempty"`
}

type Journal interface{ Save(State) error }
type Book struct {
	State
	cfg    Config
	v      venue.Venue
	log    Journal
	now    func() time.Time
	onSave func()
	failed error
}

func newBook(c Config, v venue.Venue, j Journal, mode string) *Book {
	return &Book{cfg: c, v: v, now: time.Now, log: j, State: State{Version: 1, Mode: mode, Positions: map[string]*Position{}, Cooldowns: map[string]int64{}, Paused: true, Recent: []Event{}, Completed: []Position{}}}
}
func (b *Book) save() error {
	if b.onSave != nil {
		defer b.onSave()
	}
	if b.failed != nil {
		return b.failed
	}
	b.AsOf = b.now().Unix()
	b.revalueGross()
	if b.log != nil {
		if err := b.log.Save(b.State); err != nil {
			b.Paused = true
			b.Problem = "配对账本写入失败，立即人工核对"
			b.failed = fmt.Errorf("%s %w", b.Problem, err)
			return b.failed
		}
	}
	return nil
}

// A lost response for one pair freezes all new entries. Other symbols
// still need to be able to reduce their own independently verified legs.
func (b *Book) selectSymbol(sym string) {
	if b.Pending != nil {
		if b.Pending.Symbol == sym {
			return
		}
		if b.Waiting == nil {
			b.Waiting = map[string]*venue.Request{}
		}
		b.Waiting[b.Pending.Symbol] = b.Pending
	}
	b.Pending = b.Waiting[sym]
	delete(b.Waiting, sym)
}
func (b *Book) uncertain(sym string) bool {
	return b.Pending != nil && b.Pending.Symbol == sym || b.Waiting[sym] != nil
}
func (b *Book) event(sym, kind, msg string, req *venue.Request, res *venue.Result) error {
	b.Sequence++
	b.Recent = append(b.Recent, Event{b.now().Unix(), sym, kind, msg, req, res})
	if len(b.Recent) > 120 {
		b.Recent = b.Recent[len(b.Recent)-120:]
	}
	return b.save()
}
func (b *Book) freeze(sym, reason string) error {
	b.Review = reason
	b.Paused = true
	if err := b.event(sym, "HALT", reason, nil, nil); err != nil {
		return err
	}
	return errors.New(reason)
}
func okQty(x float64) bool { return x > 0 && !math.IsInf(x, 0) }
func almost(x, y float64) bool {
	return math.Abs(x-y) <= max(1e-12, max(math.Abs(x), math.Abs(y))*1e-10)
}
func quant(x, step float64, up bool) float64 {
	if !okQty(x) || !okQty(step) {
		return 0
	}
	// Compare decimal values without accidentally dropping one lot at high
	// precision (e.g. a 1e-8 repayment step on a double-digit balance).
	a, _ := new(big.Rat).SetString(strconv.FormatFloat(x, 'f', -1, 64))
	d, _ := new(big.Rat).SetString(strconv.FormatFloat(step, 'f', -1, 64))
	r := new(big.Rat).Quo(a, d)
	n, rem := new(big.Int).QuoRem(r.Num(), r.Denom(), new(big.Int))
	if up && rem.Sign() != 0 {
		n.Add(n, big.NewInt(1))
	}
	value, _ := new(big.Rat).Mul(new(big.Rat).SetInt(n), d).Float64()
	return value
}

func (b *Book) check(ctx context.Context, sym string) (venue.Snapshot, error) {
	x, err := b.v.Inspect(ctx, sym)
	if err != nil {
		return x, fmt.Errorf("%s 查账失败 %w", sym, err)
	}
	age := b.now().UnixMilli() - x.TimeMS
	if age > 5000 || age < -2000 || x.Symbol != sym {
		return x, fmt.Errorf("%s 快照过期或错配", sym)
	}
	for _, v := range []float64{x.PerpAsk, x.PerpBid, x.SpotAsk, x.SpotBid, x.SpotStep, x.PerpStep, x.SpotTick, x.PerpTick, x.RepayStep} {
		if !okQty(v) {
			return x, fmt.Errorf("%s 行情或交易规则缺失", sym)
		}
	}
	if x.PerpBid > x.PerpAsk || x.SpotBid > x.SpotAsk || x.PerpOpenOrders != 0 || x.MarginOpenOrders != 0 || x.OtherOrderCount != 0 {
		return x, errors.New("盘口倒挂或存在未处理的挂单")
	}
	for other, q := range x.OtherPositions {
		p := b.Positions[other]
		if q != 0 && (p == nil || !almost(q, p.Perp) && !b.uncertain(other)) {
			return x, fmt.Errorf("发现账户外部持仓 %s", other)
		}
	}
	for asset, q := range x.OtherDebts {
		if q != 0 && b.Positions[asset+"USDT"] == nil {
			return x, fmt.Errorf("发现账户外部负债 %s", asset)
		}
	}
	p := b.Positions[sym]
	if p == nil {
		if x.PerpQty != 0 || x.Debt != 0 {
			return x, errors.New("已有外部持仓或借币负债")
		}
	} else {
		if !almost(x.PerpQty, p.Perp) || x.Debt < 0 || x.DebtPrincipal < 0 || x.DebtPrincipal > p.Loan+1e-10 || x.DebtPrincipal+1e-10 < max(0, p.Loan-p.Repaid) {
			return x, errors.New("合约数量或借币本金与流水不一致")
		}
		if p.Phase == "OPEN" && (!almost(x.DebtPrincipal, p.Loan) || !almost(x.FreeBase, p.BaseStart-p.BaseFees)) {
			return x, errors.New("持有期间现货数量或本金变动")
		}
		p.Debt = x.Debt
	}
	return x, nil
}

// Retain the last successful mark for an unverified leg. Pending entries
// reserve the entire two-leg notional until their outcome is known.
func (b *Book) revalueGross() {
	b.Gross = 0
	for sym, p := range b.Positions {
		value := p.MarkGross
		if b.uncertain(sym) || p.Phase == "OPENING" || value == 0 {
			value = max(value, p.Plan.Gross)
		}
		b.Gross += value
	}
}
func (b *Book) risk(x venue.Snapshot) string {
	if x.Debt > 0 && x.MarginLevel < b.cfg.MinMarginLevel {
		return "全仓杠杆风险率触线"
	}
	if x.PerpQty > 0 && (x.LiquidationPrice < 0 || 100*(x.PerpBid-x.LiquidationPrice)/x.PerpBid <= b.cfg.MinLiquidationPct) {
		return "合约距强平价过近"
	}
	return ""
}

func (b *Book) issue(ctx context.Context, sym string, leg venue.Leg, qty, limit float64) error {
	// Pending entry legs are query-only. Never put an entry intent in the
	// journal, even if an old profile or a stale browser requests one.
	if leg != venue.PerpSell && leg != venue.MarginBuy && leg != venue.Repay {
		return errors.New("配对已退役，仅可减仓、回购与还款")
	}
	if p := b.Positions[sym]; p == nil || p.Phase != "EXITING" {
		return errors.New("必须先确认在册存量退出")
	}
	if b.failed != nil {
		return b.failed
	}
	if b.Pending != nil || !okQty(qty) || b.Positions[sym] == nil {
		return errors.New("有未决指令或数量异常")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var id [12]byte
	rand.Read(id[:])
	r := venue.Request{ID: "hp-" + hex.EncodeToString(id[:]), Symbol: sym, Leg: leg, Qty: qty, Limit: limit, TimeMS: b.now().UnixMilli()}
	b.Pending = &r
	if err := b.event(sym, "INTENT", "已保存，待交易所确认", &r, nil); err != nil {
		return err
	}
	result, err := b.v.Submit(ctx, r)
	return b.apply(r, result, err)
}

func (b *Book) apply(r venue.Request, f venue.Result, err error) error {
	if b.Pending == nil || b.Pending.ID != r.ID {
		return errors.New("指令已处理")
	}
	p := b.Positions[r.Symbol]
	if p == nil {
		return b.freeze(r.Symbol, "未决指令找不到配对仓位")
	}
	transfer := r.Leg == venue.Borrow || r.Leg == venue.Repay
	if errors.Is(err, venue.ErrUnknown) || err == nil && (f.ID == "" || !okQty(f.Qty) || f.Qty > r.Qty && !almost(f.Qty, r.Qty) || !transfer && !okQty(f.Price)) {
		if transfer && f.ID != "" {
			b.Pending.TxID = f.ID
		}
		b.Paused = true
		b.Review = "回报未确认，仅查原编号，禁止重发"
		if e := b.event(r.Symbol, "UNKNOWN", b.Review, &r, &f); e != nil {
			return e
		}
		return venue.ErrUnknown
	}
	b.Pending = nil
	if err != nil {
		if e := b.event(r.Symbol, "REJECT", err.Error(), &r, nil); e != nil {
			return e
		}
		return err
	}
	q := f.Qty
	switch r.Leg {
	case venue.Borrow:
		p.Loan += q
		p.Debt += q
	case venue.MarginSell:
		p.Sold += q
		p.SpotCash += q * f.Price
	case venue.PerpBuy:
		p.PerpEntry = f.Price
		p.Perp += q
	case venue.PerpSell:
		p.PerpPnL += q * (f.Price - p.PerpEntry)
		p.Perp = max(0, p.Perp-q)
	case venue.MarginBuy:
		p.Bought += q
		p.SpotCash -= q * f.Price
	case venue.Repay:
		p.Repaid += q
		p.Debt = max(0, p.Debt-q)
	}
	if !transfer {
		if !f.FeesKnown {
			p.FeesUnverified = true
		}
		fees := f.Fees
		if len(fees) == 0 && f.FeeAsset != "" {
			fees = map[string]float64{f.FeeAsset: f.Fee}
		}
		for asset, v := range fees {
			p.Fees[asset] += v
			if asset == strings.TrimSuffix(r.Symbol, "USDT") && (r.Leg == venue.MarginBuy || r.Leg == venue.MarginSell) {
				p.BaseFees += v
			}
		}
	}
	if e := b.event(r.Symbol, "CONFIRMED", "已按实际回报记账", &r, &f); e != nil {
		return e
	}
	if !almost(r.Qty, q) {
		return fmt.Errorf("部分成交 %.12g / %.12g", q, r.Qty)
	}
	return nil
}

// Resolve never submits another order. For a loan with a lost response the
// user may supply a verified exchange transaction number for read-only lookup.
func (b *Book) Resolve(ctx context.Context, tx string) error {
	if b.Pending == nil {
		return errors.New("无未决指令")
	}
	r := *b.Pending
	if tx != "" {
		if r.TxID != "" && tx != r.TxID {
			return errors.New("禁止替换已有的交易所流水号")
		}
		if r.Leg != venue.Borrow && r.Leg != venue.Repay || strings.Trim(tx, "0123456789") != "" || len(tx) > 24 {
			return errors.New("无效借还流水号")
		}
		r.TxID = tx
	}
	f, err := b.v.Query(ctx, r)
	if errors.Is(err, venue.ErrUnknown) {
		return err
	}
	problem := b.apply(r, f, err)
	if b.Pending != nil || b.failed != nil {
		return problem
	}
	p := b.Positions[r.Symbol]
	p.Phase = "EXITING"
	p.Reason = "未决指令核实后回收风险"
	b.Review = "已取得终态，继续核账并退出存量"
	b.Paused = true
	return b.event(r.Symbol, "RESOLVED", b.Review, &r, &f)
}
