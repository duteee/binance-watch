package execution

import (
	"fmt"
	"log/slog"
	"math"
	"strings"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

// RiskContext 事前风控评估上下文（职责链各节点只读写该上下文，不碰外部 IO）。
type RiskContext struct {
	Cfg           config.Config
	Sig           model.Signal
	BrokerMode    string
	Halted        bool
	OpenPositions int
	HasSymbol     bool
	scaleIn       bool
	Bid, Ask      float64
	RefPrice      float64
	Meta          model.SymbolMeta
	HasMeta       bool
	Cash          float64
	Equity        float64
	DayStart      float64
	DailyPnL      float64
	RequestedUSDT float64

	// 由风控定容规则写入，供后续规则与下单通道使用
	ResolvedQty      float64
	LimitPrice       float64
	ResolvedNotional float64
	RequiredCash     float64
}

// RiskRule 单条事前风控规则（一票否决，Chain of Responsibility 模式）。
type RiskRule interface {
	Name() string
	Check(rc *RiskContext) error
}

// RiskEngine 独立风控管道：按固定优先级顺序执行事前风控链，任一规则拒绝即终止开仓。
type RiskEngine struct {
	rules []RiskRule
}

func NewRiskEngine(rules ...RiskRule) *RiskEngine {
	return &RiskEngine{rules: rules}
}

// DefaultRiskEngine 默认事前风控责任链：熔断/回撤 → 持仓上限 → 市场方向 → 异常插针价差 → 精度定容 → 现金校验。
func DefaultRiskEngine() *RiskEngine {
	return NewRiskEngine(
		KillSwitchRiskRule{},
		PositionLimitRiskRule{},
		UniverseSideRiskRule{},
		SpreadGuardRiskRule{},
		OrderSizingRiskRule{},
		CashRiskRule{},
	)
}

func (e *RiskEngine) Evaluate(rc *RiskContext) error {
	for _, r := range e.rules {
		if err := r.Check(rc); err != nil {
			slog.Warn("open rejected by risk rule", "rule", r.Name(), "symbol", rc.Sig.Symbol, "signal", rc.Sig.Type, "reason", err.Error())
			return err
		}
	}
	return nil
}

// KillSwitchRiskRule 拦截全局熔断、固定日内亏损上限及百分比日内回撤上限。
type KillSwitchRiskRule struct{}

func (KillSwitchRiskRule) Name() string { return "killswitch" }

func (KillSwitchRiskRule) Check(rc *RiskContext) error {
	if rc.Halted {
		return fmt.Errorf("全局熔断已触发，拒绝新开仓")
	}
	if rc.Cfg.Risk.DailyLossLimitUSDT > 0 && rc.DailyPnL <= -rc.Cfg.Risk.DailyLossLimitUSDT {
		return fmt.Errorf("当日亏损 %.2f 已触及熔断上限 %.2f USDT", rc.DailyPnL, rc.Cfg.Risk.DailyLossLimitUSDT)
	}
	if rc.Cfg.Risk.DailyLossLimitPct > 0 && rc.Equity > 0 {
		base := rc.DayStart
		if base <= 0 {
			base = rc.Equity
		}
		limit := base * rc.Cfg.Risk.DailyLossLimitPct / 100
		if rc.DailyPnL <= -limit {
			return fmt.Errorf("当日回撤已触及权益上限 %.2f%%", rc.Cfg.Risk.DailyLossLimitPct)
		}
	}
	return nil
}

// PositionLimitRiskRule 同币种防重开与全局最大持仓数硬上限。
type PositionLimitRiskRule struct{}

func (PositionLimitRiskRule) Name() string { return "position_limit" }

func (PositionLimitRiskRule) Check(rc *RiskContext) error {
	if rc.HasSymbol && !rc.scaleIn {
		return fmt.Errorf("该币种已有持仓，跳过重复下单")
	}
	if rc.OpenPositions > rc.Cfg.Risk.MaxOpenPositions || !rc.scaleIn && rc.OpenPositions == rc.Cfg.Risk.MaxOpenPositions {
		return fmt.Errorf("已达最大同时持仓数 %d", rc.Cfg.Risk.MaxOpenPositions)
	}
	return nil
}

// EntryExcluded is checked at reservation even while the market pool is
// refreshing. Retained symbols can still be used to exit a position.
func EntryExcluded(excluded []string, symbol, base string) bool {
	for _, raw := range excluded {
		v := strings.TrimSpace(raw)
		if v != "" && (strings.EqualFold(v, symbol) || strings.EqualFold(v, base)) {
			return true
		}
	}
	return false
}

// UniverseSideRiskRule 现货/杠杆实盘禁止做空。
type UniverseSideRiskRule struct{}

func (UniverseSideRiskRule) Name() string { return "universe_side" }

func (UniverseSideRiskRule) Check(rc *RiskContext) error {
	if rc.Sig.Side == "SHORT" && (rc.Cfg.Market.Universe == "spot" || rc.Cfg.Market.Universe == "margin") && rc.BrokerMode == "live" {
		return fmt.Errorf("现货模式不支持做空，已仅记录信号")
	}
	return nil
}

// SpreadGuardRiskRule 异常插针 / 流动性枯竭保护：盘口价差超过 MaxSpreadPct 时拒绝吃单开仓。
type SpreadGuardRiskRule struct{}

func (SpreadGuardRiskRule) Name() string { return "spread_guard" }

func (SpreadGuardRiskRule) Check(rc *RiskContext) error {
	maxSpread := rc.Cfg.Risk.MaxSpreadPct
	if maxSpread <= 0 {
		return nil
	}
	if !positive(rc.Bid) || !positive(rc.Ask) || rc.Bid > rc.Ask {
		return fmt.Errorf("盘口价差未知或买卖倒挂，拒绝开仓")
	}
	mid := (rc.Bid + rc.Ask) / 2
	if mid <= 0 {
		return nil
	}
	spreadPct := (rc.Ask - rc.Bid) / mid * 100
	if spreadPct > maxSpread {
		return fmt.Errorf("盘口价差 %.2f%% 超过保护上限 %.2f%%（防异常插针）", spreadPct, maxSpread)
	}
	return nil
}

// OrderSizingRiskRule 按 MaxOrderUSDT 钳制下单额，执行 LOT_SIZE 步长向下取整与 MIN_NOTIONAL 校验。
type OrderSizingRiskRule struct{}

func (OrderSizingRiskRule) Name() string { return "order_sizing" }

func (OrderSizingRiskRule) Check(rc *RiskContext) error {
	if !positive(rc.RefPrice) {
		return fmt.Errorf("无可用价格，放弃下单")
	}
	usdt := rc.Cfg.Risk.MaxOrderUSDT
	if !positive(rc.RequestedUSDT) || !positive(usdt) || !positive(rc.Equity) || !positive(rc.Cash) {
		return fmt.Errorf("定仓金额或可用权益无效，拒绝开仓")
	}
	if rc.RequestedUSDT > usdt {
		slog.Warn("strategy order size capped by global maxOrderUsdt", "symbol", rc.Sig.Symbol, "requested", rc.RequestedUSDT, "maxOrderUsdt", usdt)
	}
	usdt = min(usdt, rc.RequestedUSDT)
	budget, minPrice := rc.RefPrice, rc.RefPrice
	if rc.Cfg.Execution.OrderType == "LIMIT_IOC" {
		rc.LimitPrice = IOCPrice(rc.RefPrice, rc.Meta.TickSize, rc.Cfg.Execution.MaxSlippageBps, rc.Sig.Side == "LONG")
		if !positive(rc.LimitPrice) {
			return fmt.Errorf("无法确认 IOC 限价")
		}
		budget, minPrice = max(budget, rc.LimitPrice), min(minPrice, rc.LimitPrice)
	}
	qty := usdt / budget
	if rc.HasMeta && rc.Meta.StepSize > 0 {
		qty = RoundDown(qty, rc.Meta.StepSize)
	}
	if !positive(qty) {
		return fmt.Errorf("数量步长过滤后数量为 0")
	}
	notional := qty * budget
	if !positive(notional) || notional > usdt+1e-9 {
		return fmt.Errorf("委托名义金额超出预算")
	}
	if rc.HasMeta && rc.Meta.MinNotional > 0 && qty*minPrice < rc.Meta.MinNotional {
		return fmt.Errorf("名义价值 %.2f < MIN_NOTIONAL %.2f", qty*minPrice, rc.Meta.MinNotional)
	}
	rc.ResolvedQty = qty
	rc.ResolvedNotional = notional
	rc.RequiredCash = notional
	if rc.Sig.Side != "SHORT" {
		rc.RequiredCash += notional * feeRate
	}
	return nil
}

// CashRiskRule 影子可用现金检查。
type CashRiskRule struct{}

func (CashRiskRule) Name() string { return "cash" }

func (CashRiskRule) Check(rc *RiskContext) error {
	if rc.Cash < rc.RequiredCash {
		return fmt.Errorf("可用资金不足（需要 %.2f，可用 %.2f USDT）", rc.RequiredCash, rc.Cash)
	}
	return nil
}

func positive(v float64) bool { return v > 0 && !math.IsInf(v, 0) }
