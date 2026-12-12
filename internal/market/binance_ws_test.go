package market

import (
	"testing"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

func TestAdapterTickerModes(t *testing.T) {
	// U 本位期货走组合 @ticker（2s、带买卖一与累计量），不再订实时 bookTicker；
	// 期权保留 bookmid（盘口中间价派生）；现货/币本位不变。
	if got := adapterFor("futures").tickerMode; got != "combined" {
		t.Fatalf("futures tickerMode = %q, want combined", got)
	}
	if got := adapterFor("futures").tickerSuffix; got != "@miniTicker" {
		t.Fatalf("futures tickerSuffix = %q, want @miniTicker （流量最优且带累计成交量）", got)
	}
	if got := adapterFor("spot").tickerSuffix; got != "@ticker" {
		t.Fatalf("spot tickerSuffix = %q, want @ticker", got)
	}
	if got := adapterFor("options").tickerMode; got != "bookmid" {
		t.Fatalf("options tickerMode = %q, want bookmid", got)
	}
	if got := adapterFor("spot").tickerMode; got != "combined" {
		t.Fatalf("spot tickerMode = %q, want combined", got)
	}
	if got := adapterFor("coinm").tickerMode; got != "arr" {
		t.Fatalf("coinm tickerMode = %q, want arr", got)
	}
}

func TestEmitMiniTickerPayload(t *testing.T) {
	// 期货 @miniTicker 真实 payload 子集（无买卖一）：同一 tickerMsg 解包应给出价格与累计量差分。
	f := NewBinanceFeed(config.Default())
	var ticks []model.Tick
	onTick := func(tk model.Tick) { ticks = append(ticks, tk) }
	f.emitTickerMsg([]byte(`{"stream":"btcusdt@miniTicker","data":{"e":"24hrMiniTicker","E":1,"s":"BTCUSDT","c":"100","o":"99","h":"101","l":"98","v":"500","q":"50000"}}`), onTick)
	f.emitTickerMsg([]byte(`{"stream":"btcusdt@miniTicker","data":{"e":"24hrMiniTicker","E":2,"s":"BTCUSDT","c":"102","o":"99","h":"103","l":"98","v":"650","q":"66300"}}`), onTick)
	if len(ticks) != 2 || ticks[1].Price != 102 || ticks[1].VolDelta != 150 {
		t.Fatalf("mini ticks wrong: %+v", ticks)
	}
	if ticks[1].Bid != 0 || ticks[1].Ask != 0 {
		t.Fatalf("mini ticker must have no bid/ask: %+v", ticks[1])
	}
}

func TestEmitTickerFuturesPayload(t *testing.T) {
	f := NewBinanceFeed(config.Default())
	var ticks []model.Tick
	onTick := func(tk model.Tick) { ticks = append(ticks, tk) }
	f.emitTickerMsg([]byte(`{"stream":"btcusdt@ticker","data":{"e":"24hrTicker","E":1,"s":"BTCUSDT","c":"100.5","b":"100.4","B":"2","a":"100.6","A":"3","v":"1000"}}`), onTick)
	f.emitTickerMsg([]byte(`{"stream":"btcusdt@ticker","data":{"e":"24hrTicker","E":2,"s":"BTCUSDT","c":"101","b":"100.9","B":"2","a":"101.1","A":"3","v":"1030"}}`), onTick)
	if len(ticks) != 2 {
		t.Fatalf("ticks = %d, want 2", len(ticks))
	}
	if ticks[0].Price != 100.5 || ticks[0].Bid != 100.4 || ticks[0].Ask != 100.6 {
		t.Fatalf("first tick fields wrong: %+v", ticks[0])
	}
	if ticks[1].VolDelta != 30 {
		t.Fatalf("cumVol delta = %v, want 30", ticks[1].VolDelta)
	}
}
