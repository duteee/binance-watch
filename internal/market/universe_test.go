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
		meta("BIGUSDT", "BIG", 9000000),      // 超成交额上限剔除
		meta("DUSTUSDT", "DUST", 1000),       // 低于下限剔除
		meta("USDCUSDT", "USDC", 1000000),    // 稳定币剔除
		meta("BTCUPUSDT", "BTCUP", 1000000),  // 杠杆代币剔除
		meta("ZEROUSDT", "ZERO", 0),          // 无成交数据剔除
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
