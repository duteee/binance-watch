package market

import (
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

func meta(sym, base string, qv float64) model.SymbolMeta {
	return model.SymbolMeta{Symbol: sym, BaseAsset: base, QuoteAsset: "USDT", Status: "TRADING", QuoteVolume24h: qv}
}

func TestFilterSmallCaps(t *testing.T) {
	cfg := config.Default()
	cfg.Market.MaxSymbols = 2
	in := []model.SymbolMeta{
		meta("AAAUSDT", "AAA", 1000000),
		meta("BBBUSDT", "BBB", 4000000),
		meta("CCCUSDT", "CCC", 3000000),
		meta("BIGUSDT", "BIG", 9000000),     // 超成交额上限剔除
		meta("DUSTUSDT", "DUST", 1000),      // 低于下限剔除
		meta("USDCUSDT", "USDC", 1000000),   // 稳定币剔除
		meta("BTCUPUSDT", "BTCUP", 1000000), // 杠杆代币剔除
		meta("ZEROUSDT", "ZERO", 0),         // 无成交数据剔除
	}
	got := FilterSmallCaps(in, cfg)
	if len(got) != 2 {
		t.Fatalf("expected truncated to 2, got %d (%v)", len(got), got)
	}
	// 按成交额降序截断：BBB(4M) 在前，CCC(3M) 在后。
	if got[0].Symbol != "BBBUSDT" || got[1].Symbol != "CCCUSDT" {
		t.Fatalf("unexpected truncation order: %s, %s", got[0].Symbol, got[1].Symbol)
	}
}

func TestFilterExcludeBySymbolAndBase(t *testing.T) {
	cfg := config.Default()
	cfg.Market.MaxQuoteVolume24h = 0
	cfg.Market.MinQuoteVolume24h = 0
	cfg.Market.MaxSymbols = 0
	cfg.Market.ExcludeSymbols = []string{"pepe", "DOGEUSDT"}
	in := []model.SymbolMeta{
		meta("PEPEUSDT", "PEPE", 1000000),
		meta("DOGEUSDT", "DOGE", 1000000),
		meta("KEEPUSDT", "KEEP", 1000000),
	}
	got := FilterSmallCaps(in, cfg)
	if len(got) != 1 || got[0].Symbol != "KEEPUSDT" {
		t.Fatalf("expected only KEEPUSDT, got %v", got)
	}
}

func TestFilterWhitelistBypassesVolumeBand(t *testing.T) {
	cfg := config.Default()
	cfg.Market.MaxQuoteVolume24h = 5000000
	cfg.Market.MinQuoteVolume24h = 200000
	cfg.Market.IncludeSymbols = []string{"BIGUSDT"}
	in := []model.SymbolMeta{
		meta("BIGUSDT", "BIG", 90000000),
		meta("SMALLUSDT", "SMALL", 1000000),
	}
	got := FilterSmallCaps(in, cfg)
	if len(got) != 1 || got[0].Symbol != "BIGUSDT" {
		t.Fatalf("whitelist should keep only BIGUSDT despite volume band, got %v", got)
	}
	// 黑名单优先级高于白名单
	cfg.Market.ExcludeSymbols = []string{"BIG"}
	got = FilterSmallCaps(in, cfg)
	if len(got) != 0 {
		t.Fatalf("blacklist must win over whitelist, got %v", got)
	}
}

func TestFilterCoinMQuoteUSD(t *testing.T) {
	cfg := config.Default()
	cfg.Market.Universe = "coinm"
	cfg.Market.MaxSymbols = 0
	cfg.Market.MinQuoteVolume24h = 0
	cfg.Market.MaxQuoteVolume24h = 0
	perp := meta("BTCUSD_PERP", "BTC", 1000000)
	perp.QuoteAsset = "USD"
	usdtQ := meta("ETHUSDT", "ETH", 1000000)
	got := FilterSmallCaps([]model.SymbolMeta{perp, usdtQ}, cfg)
	if len(got) != 1 || got[0].Symbol != "BTCUSD_PERP" {
		t.Fatalf("coinm should keep USD-quoted only, got %v", got)
	}
}

func TestFilterMarginRequiresPermission(t *testing.T) {
	cfg := config.Default()
	cfg.Market.Universe = "margin"
	cfg.Market.MaxSymbols = 0
	cfg.Market.MinQuoteVolume24h = 0
	cfg.Market.MaxQuoteVolume24h = 0
	yes := meta("AAAUSDT", "AAA", 1000000)
	yes.Permissions = []string{"SPOT", "MARGIN"}
	no := meta("BBBUSDT", "BBB", 1000000)
	no.Permissions = []string{"SPOT"}
	got := FilterSmallCaps([]model.SymbolMeta{yes, no}, cfg)
	if len(got) != 1 || got[0].Symbol != "AAAUSDT" {
		t.Fatalf("margin pool should require MARGIN permission, got %v", got)
	}
}
