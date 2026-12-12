package market

import (
	"slices"
	"sort"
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

// symbolSet 把名单（币种代码或完整交易对，大小写不敏感）预建成集合，
// 供池过滤时 O(1) 查「交易对或基础币是否在名单内」。
func symbolSet(list []string) map[string]bool {
	set := make(map[string]bool, len(list))
	for _, e := range list {
		if u := strings.ToUpper(strings.TrimSpace(e)); u != "" {
			set[u] = true
		}
	}
	return set
}

func listedIn(m model.SymbolMeta, set map[string]bool) bool {
	return set[strings.ToUpper(m.Symbol)] || set[strings.ToUpper(m.BaseAsset)]
}

// FilterSmallCaps 按配置过滤监控池：仅该市场计价币种交易对（现货/U本位/期权/杠杆=USDT，币本位=USD）、TRADING 状态；
// 黑名单（ExcludeSymbols，支持币种代码或完整交易对）优先级最高；
// 白名单非空时只保留名单内币种并绕过成交额粗筛与数量截断；
// 无白名单时排除稳定币与杠杆代币UP/DOWN，24h 成交额落在 [Min,Max] 区间内再截断。
func FilterSmallCaps(metas []model.SymbolMeta, c config.Config) []model.SymbolMeta {
	ad := adapterFor(c.Market.Universe)
	excludeSet := symbolSet(c.Market.ExcludeSymbols)
	includeSet := symbolSet(c.Market.IncludeSymbols)
	hasInclude := len(c.Market.IncludeSymbols) > 0
	out := []model.SymbolMeta{}
	for _, m := range metas {
		if m.Status != "" && m.Status != "TRADING" {
			continue
		}
		if m.QuoteAsset != "" && !ad.quoteAssets[m.QuoteAsset] {
			continue
		}
		// 杠杆现货池：只保留有 MARGIN 交易权限的标的（permissions 为空时不按此条过滤）。
		if c.Market.Universe == "margin" && len(m.Permissions) > 0 && !slices.Contains(m.Permissions, "MARGIN") {
			continue
		}
		if listedIn(m, excludeSet) {
			continue
		}
		if hasInclude {
			if listedIn(m, includeSet) {
				out = append(out, m)
			}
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
	if !hasInclude && c.Market.MaxSymbols > 0 && len(out) > c.Market.MaxSymbols {
		sort.Slice(out, func(i, j int) bool { return out[i].QuoteVolume24h > out[j].QuoteVolume24h })
		out = out[:c.Market.MaxSymbols]
	}
	return out
}
