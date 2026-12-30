package market

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"binance-trader/internal/model"
)

// tickerCombinedLoop 单连接组合订阅逐币种 @ticker（字段完整，含买卖一）：
// 池指纹变化或连接满 23h50m 时关闭重连换订阅；拨号失败指数退避。
// 适用于现货/杠杆镜像端点（全市场 !ticker@arr 在该端点无数据）。
func (f *BinanceFeed) tickerCombinedLoop(ctx context.Context, onTick func(model.Tick), getSymbols func() []string, onStatus func(string)) {
	backoff := time.Second
	for ctx.Err() == nil {
		var syms []string
		if getSymbols != nil {
			syms = getSymbols()
		}
		if len(syms) == 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			continue
		}
		suffix := f.adapter().tickerSuffix
		if suffix == "" {
			suffix = "@ticker"
		}
		parts := make([]string, len(syms))
		for i, s := range syms {
			parts[i] = strings.ToLower(s) + suffix
		}
		url := f.combinedURL(parts)
		c, err := f.dialWS(ctx, url)
		if err != nil || c == nil {
			onStatus("reconnecting")
			slog.Warn("ticker combined dial failed, backing off", "err", err, "streams", len(syms))
			if !waitBackoff(ctx, backoff) {
				return
			}
			backoff = backoffStep(backoff)
			continue
		}
		onStatus("connected")
		backoff = time.Second
		anchor := symHash(syms)
		done := make(chan struct{})
		go watchPool(ctx, done, c, anchor, getSymbols, 23*time.Hour+50*time.Minute)
		for ctx.Err() == nil {
			_, data, err := c.ReadMessage()
			if err != nil {
				break
			}
			f.emitTickerMsg(data, onTick)
		}
		close(done)
		closeQuiet(c)
		onStatus("reconnecting")
	}
}

// emitTickerMsg 解析组合流的单条 ticker 消息（data 对象优先，其次数组/单对象，兼容不同端点形态）。
func (f *BinanceFeed) emitTickerMsg(data []byte, onTick func(model.Tick)) {
	f.emitTickerMsgAt(data, time.Now(), onTick)
}

func (f *BinanceFeed) emitTickerMsgAt(data []byte, now time.Time, onTick func(model.Tick)) {
	forEachCombinedMsg(data,
		func(m tickerMsg) bool { return m.Symbol != "" },
		func(m tickerMsg) {
			if m.Event > 0 && !staleMarketTime(m.Event, now) {
				f.emitTicker(m, now, onTick)
			}
		})
}
