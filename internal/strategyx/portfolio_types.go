package strategyx

import (
	"fmt"
	"math"
)

// PortfolioOptions 只影响回测。所有交易对共用一个现金账户，不向实际委托通道传递。
type PortfolioOptions struct {
	Symbols        []string           `json:"symbols,omitempty"`
	Allocation     string             `json:"allocation,omitempty"`
	Weights        map[string]float64 `json:"weights,omitempty"`
	MaxPositions   int                `json:"maxPositions,omitempty"`
	MaxPositionPct float64            `json:"maxPositionPct,omitempty"`
	ReservePct     float64            `json:"reservePct,omitempty"`
}

type PortfolioTrade struct {
	Symbol string `json:"symbol"`
	Trade
}

type PortfolioPoint struct {
	Time      int64   `json:"time"`
	Equity    float64 `json:"equity"`
	Cash      float64 `json:"cash"`
	Invested  float64 `json:"invested"`
	Positions int     `json:"positions"`
}

type AllocationRecord struct {
	StrategyID string  `json:"strategyId,omitempty"`
	Kind       string  `json:"kind,omitempty"`
	Time       int64   `json:"time"`
	Symbol     string  `json:"symbol"`
	Side       string  `json:"side"`
	Requested  float64 `json:"requestedUsdt"`
	Allocated  float64 `json:"allocatedUsdt"`
	Reason     string  `json:"reason,omitempty"`
}

type Contribution struct {
	StrategyID   string  `json:"strategyId,omitempty"`
	Funding      float64 `json:"fundingUsdt,omitempty"`
	Symbol       string  `json:"symbol"`
	PnL          float64 `json:"pnlUsdt"`
	Fees         float64 `json:"feesUsdt"`
	TradeCount   int     `json:"tradeCount"`
	Entries      int     `json:"entries"`
	Skipped      int     `json:"skipped"`
	PeakNotional float64 `json:"peakNotionalUsdt"`
	Unrealized   float64 `json:"unrealizedUsdt,omitempty"`
}

type PortfolioResult struct {
	ExecutionReport
	StrategyIDs       []string           `json:"strategyIds,omitempty"`
	StrategyID        string             `json:"strategyId"`
	Interval          string             `json:"interval"`
	Symbols           []string           `json:"symbols"`
	Portfolio         PortfolioOptions   `json:"portfolio"`
	Bars              int                `json:"bars"`
	StartTime         int64              `json:"startTime"`
	EndTime           int64              `json:"endTime"`
	InitialCapital    float64            `json:"initialCapital"`
	FinalEquity       float64            `json:"finalEquity"`
	OpenAtEnd         bool               `json:"openAtEnd"`
	UnclosedPositions int                `json:"unclosedPositions"`
	Metrics           Metrics            `json:"metrics"`
	Warnings          []string           `json:"warnings,omitempty"`
	MembershipMode    string             `json:"membershipMode"`
	Membership        []PoolSnapshot     `json:"membership"`
	UnknownBars       int                `json:"unknownBars"`
	PeakPositions     int                `json:"peakPositions"`
	TotalFees         float64            `json:"totalFeesUsdt"`
	Trades            []PortfolioTrade   `json:"trades"`
	EquityCurve       []PortfolioPoint   `json:"equityCurve"`
	Contributions     []Contribution     `json:"contributions"`
	Allocations       []AllocationRecord `json:"allocations"`
}

func (p *PortfolioOptions) UnmarshalJSON(body []byte) error {
	type options PortfolioOptions
	return decodeStrictField(body, (*options)(p))
}

func ValidatePortfolio(p PortfolioOptions) error {
	_, err := normalizePortfolio(p)
	return err
}

func normalizePortfolio(p PortfolioOptions) (PortfolioOptions, error) {
	symbols, err := NormalizeMarketSymbols(p.Symbols)
	if err != nil {
		return p, fmt.Errorf("portfolio.symbols: %w", err)
	}
	if len(symbols) == 0 || len(symbols) > 128 {
		return p, fmt.Errorf("portfolio.symbols 需要 1 至 128 个不同标的")
	}
	p.Symbols = symbols
	if p.MaxPositions < 0 || p.MaxPositions > 128 {
		return p, fmt.Errorf("portfolio.maxPositions 范围为 0 至 128")
	}
	if !formulaFinite(p.MaxPositionPct) || p.MaxPositionPct < 0 || p.MaxPositionPct > 100 {
		return p, fmt.Errorf("portfolio.maxPositionPct 范围为 0 至 100")
	}
	if !formulaFinite(p.ReservePct) || p.ReservePct < 0 || p.ReservePct >= 100 {
		return p, fmt.Errorf("portfolio.reservePct 需大于等于 0 且小于 100")
	}
	if p.Allocation == "" {
		p.Allocation = "equal"
	}
	switch p.Allocation {
	case "equal", "strategy":
		if len(p.Weights) > 0 {
			return p, fmt.Errorf("portfolio.weights 仅适用于 weights 分配")
		}
	case "weights":
		if len(p.Weights) != len(p.Symbols) {
			return p, fmt.Errorf("portfolio.weights 必须逐一覆盖组合标的")
		}
		weights := make(map[string]float64, len(symbols))
		for raw, v := range p.Weights {
			sym := marketSymbol(raw)
			if !formulaFinite(v) || v <= 0 || v > math.MaxFloat64/128 || weights[sym] != 0 {
				return p, fmt.Errorf("portfolio.weights.%s 必须为有限正数且不能重复", raw)
			}
			weights[sym] = v
		}
		for _, s := range symbols {
			if weights[s] == 0 {
				return p, fmt.Errorf("portfolio.weights 缺少 %s 的权重", s)
			}
		}
		p.Weights = weights
	default:
		return p, fmt.Errorf("portfolio.allocation 请选择 equal、strategy 或 weights")
	}
	return p, nil
}
