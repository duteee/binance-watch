package market

import (
	"context"
	"fmt"
	"strings"

	"binance-trader/internal/model"
	"binance-trader/internal/util"
)

// Klines 按需拉取指定周期 K 线（供前端走势图）：走当前市场适配器的 klines 端点，
// 不经本地窗口（本地窗口仅保留最近 70 分钟逐笔点位，无法覆盖所需跨度）。
// endTimeMs>0 时透传币安 endTime（毫秒）：只返回开盘时间 <= endTime 的 K 线，
// 前端以「最早一根时间-1ms」请求即可向历史翻页。
func (f *BinanceFeed) Klines(ctx context.Context, symbol, interval string, limit int, endTimeMs int64) ([]model.Candle, error) {
	if limit <= 0 || limit > 1000 {
		limit = 96
	}
	ad := f.adapter()
	var rows [][]any
	path := fmt.Sprintf("%s?symbol=%s&interval=%s&limit=%d", ad.klinesPath, strings.ReplaceAll(symbol, "+", "%2B"), interval, limit)
	if endTimeMs > 0 {
		path += fmt.Sprintf("&endTime=%d", endTimeMs)
	}
	if err := f.getJSON(ctx, path, 2, true, &rows); err != nil {
		return nil, err
	}
	out := make([]model.Candle, 0, len(rows))
	for _, row := range rows {
		if len(row) < 6 {
			continue
		}
		otF, ok1 := row[0].(float64)
		openS, ok2 := row[1].(string)
		highS, ok3 := row[2].(string)
		lowS, ok4 := row[3].(string)
		closeS, ok5 := row[4].(string)
		volS, ok6 := row[5].(string)
		if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 {
			continue
		}
		var quote float64
		if len(row) > 7 {
			raw, _ := row[7].(string)
			quote = util.ParseFloat(raw)
		}
		out = append(out, model.Candle{
			QuoteVolume: quote,
			TS:          int64(otF) / 1000,
			Open:        util.ParseFloat(openS),
			High:        util.ParseFloat(highS),
			Low:         util.ParseFloat(lowS),
			Close:       util.ParseFloat(closeS),
			Vol:         util.ParseFloat(volS),
		})
	}
	return out, nil
}
