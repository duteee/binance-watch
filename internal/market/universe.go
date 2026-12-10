package market

import (
	"strings"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

func stableOrLeveraged(base string) bool {
	d := strings.ToUpper(base)
	switch d {
	case "USDT", "USDC", "FDUSD", "TUSD", "DAI", "EUR", "GBP", "BUSD", "USDP":
		return true
	}
	for _, suf := range []string{"UP", "DOWN", "BULL", "BEAR"} {
		if strings.HasSuffix(d, suf) && len(d) > len(suf) {
			return true
		}
	}
	return false
}

// FilterSmallCaps 按配置过滤监控池：仅 USDT 交易对、TRADING 状态、
// 排除稳定币与杠杆代币UP/DOWN，24h 成交额落在 [Min,Max] 区间内。
func FilterSmallCaps(metas []model.SymbolMeta, c config.Config) []model.SymbolMeta {
	out := []model.SymbolMeta{}
	for _, m := range metas {
		if m.Status != "" && m.Status != "TRADING" {
			continue
		}
		if m.QuoteAsset != "" && m.QuoteAsset != "USDT" {
			continue
		}
		if c.Market.ExcludeStable && stableOrLeveraged(m.BaseAsset) {
			continue
		}
		if c.Market.MaxQuoteVolume24h > 0 && m.QuoteVolume24h > c.Market.MaxQuoteVolume24h {
			continue
		}
		if c.Market.MinQuoteVolume24h > 0 && m.QuoteVolume24h < c.Market.MinQuoteVolume24h {
			continue
		}
		out = append(out, m)
	}
	if c.Market.MaxSymbols > 0 && len(out) > c.Market.MaxSymbols {
		for i := 0; i < len(out); i++ {
			for j := i + 1; j < len(out); j++ {
				if out[j].QuoteVolume24h > out[i].QuoteVolume24h {
					out[i], out[j] = out[j], out[i]
				}
			}
		}
		out = out[:c.Market.MaxSymbols]
	}
	return out
}
