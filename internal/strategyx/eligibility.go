package strategyx

import (
	"fmt"
	"math"
	"strings"

	"binance-trader/internal/model"
)

func validateEligibility(def *Strategy) error {
	switch def.Scope.Type {
	case "", "universe": // 未指定作用域的旧策略按监控池处理
	case "symbol":
		if len(def.Scope.Symbols) == 0 {
			return fmt.Errorf("scope.symbols must not be empty for symbol scope")
		}
		for i, symbol := range def.Scope.Symbols {
			if strings.TrimSpace(symbol) == "" {
				return fmt.Errorf("scope.symbols[%d] is empty", i)
			}
		}
	default:
		return fmt.Errorf("scope.type %q unsupported", def.Scope.Type)
	}
	if v := def.Filters.MinQuoteVolume24h; v != nil && (*v < 0 || math.IsNaN(*v) || math.IsInf(*v, 0)) {
		return fmt.Errorf("filters.minQuoteVolume24h must be nonnegative")
	}
	return nil
}

func hasSymbol(list []string, symbol string) bool {
	for _, item := range list {
		if strings.EqualFold(strings.TrimSpace(item), symbol) {
			return true
		}
	}
	return false
}

// SupportsContract gates new exposure only. A required funding clock must
// also exist when it is used exclusively by a future exit.
func (s *Strategy) SupportsContract(contractType string) bool {
	if contractType == "PERPETUAL" {
		return true
	}
	if t := s.Exits.Trigger; t != nil && t.Type == TriggerFunding {
		return false
	}
	for i := range s.EntryRules {
		if t := s.EntryRules[i].Trigger; t != nil && t.Type == TriggerFunding {
			return false
		}
	}
	return true
}

// EntryRestriction 只限制开仓，持仓的止损、减仓及其他退出仍需执行。
func (s *Strategy) EntryRestriction(symbol string, quoteVolume24h *float64) string {
	if s.Scope.Type == "symbol" && !hasSymbol(s.Scope.Symbols, symbol) {
		return symbol + " 不在指定交易对范围内，禁止开仓"
	}
	if hasSymbol(s.Filters.ExcludeSymbols, symbol) {
		return symbol + " 已被策略排除，禁止开仓"
	}
	if min := s.Filters.MinQuoteVolume24h; min != nil && *min > 0 {
		if quoteVolume24h == nil || math.IsNaN(*quoteVolume24h) || math.IsInf(*quoteVolume24h, 0) {
			return "缺少完整的 24 小时成交额，数据不足期间禁止开仓"
		}
		if *quoteVolume24h < *min {
			return "24 小时成交额低于策略门槛，未达标期间禁止开仓"
		}
	}
	return ""
}

// quoteWindow 仅供历史成交额过滤，按顺序加入已收盘的连续 K 线，不用当前快照回填历史。
type quoteWindow struct {
	count int
	sum   float64
}

func (q *quoteWindow) push(candles []model.Candle, i, minutes int) *float64 {
	if minutes <= 0 || 1440%minutes != 0 {
		return nil
	}
	bar := candles[i]
	if i > 0 && bar.TS-candles[i-1].TS != int64(minutes*60) {
		*q = quoteWindow{}
	}
	v := bar.QuoteVolume
	if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) || v == 0 && bar.Vol > 0 {
		*q = quoteWindow{}
		return nil
	}
	n := 1440 / minutes
	if q.count == n {
		q.sum -= candles[i-n].QuoteVolume
	} else {
		q.count++
	}
	q.sum += v
	if q.count < n {
		return nil
	}
	return &q.sum
}
