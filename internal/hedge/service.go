package hedge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"sync/atomic"
	"time"

	"binance-trader/internal/market"
	"binance-trader/internal/network"
	"binance-trader/internal/venue"
)

type Control struct {
	RequestID string `json:"requestId,omitempty"`
	Action    string `json:"action"`
	Symbol    string `json:"symbol,omitempty"`
	TxID      string `json:"txId,omitempty"`
	Confirm   string `json:"confirm"`
}
type command struct {
	Control
	reply chan error
	ctx   context.Context
}
type feedResult struct {
	basis map[string]float64
	end   int64
	err   error
}
type Service struct {
	network  network.Policy
	book     *Book
	j        *journal
	commands chan command
	state    atomic.Value
	active   atomic.Bool
	closing  chan struct{}
}
type View struct {
	State
	ExitOnly bool `json:"exitOnly"`
}

func Load(path string) (Config, error) {
	var c Config
	raw, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err = d.Decode(&c); err != nil {
		return c, err
	}
	if d.Decode(new(any)) != io.EOF {
		return c, errors.New("配置中存在多余内容")
	}
	return c, c.Validate()
}

// NewService requires a bound, nonempty legacy live ledger. The isolated
// synthetic exit drills have no access to this worker.
func NewService(c Config, dir, id string, v venue.Venue, policy network.Policy) (*Service, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if v == nil {
		return nil, errors.New("配对模拟已移除，退出服务需要既有实盘账本")
	}
	b := newBook(c, v, nil, "live")
	j, err := b.attach(dir, id)
	if err != nil {
		return nil, err
	}
	h := &Service{book: b, j: j, commands: make(chan command, 8), closing: make(chan struct{}), network: policy}
	b.onSave = func() {
		state := b.State
		state.Screen, state.Candidates, state.Capacity = nil, nil, nil
		raw, e := json.Marshal(View{State: state, ExitOnly: true})
		if e == nil {
			h.state.Store(json.RawMessage(raw))
		}
	}
	b.onSave()
	return h, nil
}
func (s *Service) Snapshot() json.RawMessage { return s.state.Load().(json.RawMessage) }

func (s *Service) Current() (View, error) {
	var v View
	if err := json.Unmarshal(s.Snapshot(), &v); err != nil {
		return v, err
	}
	if v.Problem == "" && len(v.Positions) > 0 && v.LastBar > 0 {
		age := time.Now().Unix() - v.LastBar
		if age < 0 || age > 360 {
			v.Problem = "最近完整收盘已过期或时钟异常"
		}
	}
	return v, nil
}
func (s *Service) Mode() string { return s.book.Mode }
func (s *Service) Command(ctx context.Context, c Control) error {
	switch c.Action {
	case "pause", "emergency", "resolve", "retry":
	default:
		return errors.New("不支持的控制指令")
	}
	if c.Confirm != s.Mode()+"-"+c.Action {
		return errors.New("需确认目标账户模式和操作")
	}
	if !s.active.Load() {
		return errors.New("配对任务未运行")
	}
	m := command{Control: c, reply: make(chan error, 1), ctx: ctx}
	select {
	case s.commands <- m:
	case <-s.closing:
		return errors.New("配对任务已停止")
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-m.reply:
		return err
	case <-ctx.Done():
		return fmt.Errorf("已交给配对任务，请重新查询状态")
	case <-s.closing:
		return errors.New("配对任务已停止")
	}
}

// Poll only symbols which already carry exposure. A failed public quote
// cannot delay forced exits or the independent risk checks in Run.
func (s *Service) poll(ctx context.Context, out chan<- feedResult, h *market.PairHistory) {
	var sent int64
	for ctx.Err() == nil {
		now := time.Now()
		end := now.Unix() / 300 * 300
		delay := 10 * time.Second
		if sent != end && now.Unix()-end >= 2 {
			view, err := s.Current()
			if err == nil && len(view.Positions) == 0 {
				return
			}
			result := feedResult{end: end, basis: map[string]float64{}, err: err}
			fctx, cancel := context.WithTimeout(ctx, 35*time.Second)
			for _, sym := range slices.Sorted(maps.Keys(view.Positions)) {
				basis, e := h.ClosedBasis(fctx, sym, end)
				if e != nil {
					result.err = errors.Join(result.err, e)
					continue
				}
				result.basis[sym] = basis
			}
			cancel()
			if result.err == nil {
				sent = end
			}
			select {
			case out <- result:
			case <-ctx.Done():
				return
			}
		}
		if sent == end {
			delay = max(time.Second, time.Until(time.Unix(end+302, 0)))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func (s *Service) Run(ctx context.Context, meter *market.TrafficMeter) {
	if !s.active.CompareAndSwap(false, true) {
		return
	}
	defer s.j.lock.Close()
	defer close(s.closing)
	defer s.active.Store(false)
	b := s.book
	input := make(chan feedResult, 1)
	go s.poll(ctx, input, market.NewPairHistory(s.network, meter))
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	if b.Mode == "live" && len(b.Positions) > 0 {
		b.manage(ctx, nil)
	}
	for {
		select {
		case <-ctx.Done():
			b.Paused = true
			b.event("", "STOP", "已停止，未平仓和负债仍需管理", nil, nil)
			return
		case m := <-s.commands:
			if m.ctx.Err() != nil && m.Action != "emergency" && m.Action != "pause" {
				m.reply <- m.ctx.Err()
				continue
			}
			m.reply <- s.control(ctx, m.Control)
		case f := <-input:
			b.process(ctx, f)
		case <-t.C:
			if len(b.Positions) > 0 || b.Pending != nil {
				b.manage(ctx, nil)
			}
		}
	}
}

func (b *Book) manage(ctx context.Context, basis map[string]float64) error {
	var problems []error
	b.revalueGross()
	for _, sym := range slices.Sorted(maps.Keys(b.Positions)) {
		p := b.Positions[sym]
		b.selectSymbol(sym)
		if b.Pending != nil {
			if err := b.Resolve(ctx, ""); err != nil {
				problems = append(problems, err)
				continue
			}
		}
		why := ""
		if p.Phase != "OPEN" {
			why = p.Reason
			if why == "" {
				why = "回收未完成指令"
			}
		}
		if b.now().Unix() >= p.Plan.Deadline() {
			why = "到期"
		}
		if value, ok := basis[sym]; ok && b.LastBar > p.Plan.TS && p.Phase == "OPEN" {
			if hit := p.Plan.ExitSignal(b.LastBar, value); hit != "" {
				why = hit
			}
		}
		if b.Emergency {
			why = "紧急退出"
		}
		x, err := b.check(ctx, sym)
		if err != nil {
			problems = append(problems, b.freeze(sym, err.Error()))
			continue
		}
		if err = b.mark(x); err != nil {
			problems = append(problems, err)
		}
		if msg := b.risk(x); msg != "" {
			why = msg
			b.freeze(sym, msg)
		}
		if why != "" {
			if p.Attempts >= 12 {
				problems = append(problems, b.freeze(sym, "退出次数达到上限，需人工核实"))
				continue
			}
			if err = b.exit(ctx, sym, why); err != nil {
				problems = append(problems, err)
			}
		}
		if b.Positions[sym] != nil {
			p.MarkGross = p.Perp*x.PerpAsk + max(0, p.Sold-p.Bought)*x.SpotAsk
		}
	}
	if err := b.save(); err != nil {
		return err
	}
	return errors.Join(problems...)
}

func (b *Book) process(ctx context.Context, f feedResult) {
	if f.end < b.LastBar || f.end%300 != 0 || f.end > b.now().Unix() || b.now().Unix()-f.end > 360 {
		b.Problem = "退出监控行情过期或回退"
		b.manage(ctx, nil)
		return
	}
	b.LastBar = f.end
	b.Problem = ""
	if f.err != nil {
		b.Problem = f.err.Error()
		b.event("", "DATA", b.Problem, nil, nil)
	}
	b.manage(ctx, f.basis)
}

func (s *Service) control(ctx context.Context, c Control) error {
	b := s.book
	if b.failed != nil {
		return b.failed
	}
	switch c.Action {
	case "pause":
		b.Paused = true
		return b.event("", "PAUSE", "人工停开", nil, nil)
	case "emergency":
		b.Paused = true
		b.Emergency = true
		if err := b.event("", "EMERGENCY", "停开并尝试回收本账户所有配对", nil, nil); err != nil {
			return err
		}
		return b.manage(ctx, nil)
	case "resolve":
		if !b.uncertain(c.Symbol) {
			return errors.New("没有匹配的未决回报")
		}
		b.selectSymbol(c.Symbol)
		if b.Pending == nil || b.Pending.ID != c.RequestID {
			return errors.New("未决指令已变更，请重新核查")
		}
		if err := b.Resolve(ctx, c.TxID); err != nil {
			return err
		}
		return b.manage(ctx, nil)
	case "retry":
		p := b.Positions[c.Symbol]
		if p == nil || p.Phase != "EXITING" || b.uncertain(c.Symbol) {
			return errors.New("仅可重试已核实的退出")
		}
		p.Attempts = 0
		return b.exit(ctx, c.Symbol, "人工确认后重试退出")
	}
	return errors.New("配对已退役，仅可处理存量退出")
}
