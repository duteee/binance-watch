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
	return f.klines(ctx, symbol, interval, limit, endTimeMs, true)
}

func (f *BinanceFeed) klines(ctx context.Context, symbol, interval string, limit int, endTimeMs int64, core bool) ([]model.Candle, error) {
	if limit <= 0 || limit > 1000 {
		limit = 96
	}
	f.cfgMu.RLock()
	universe, size := f.cfg.Market.Universe, f.contractSizes[symbol]
	f.cfgMu.RUnlock()
	ad := adapterFor(universe)
	var rows [][]any
	path := fmt.Sprintf("%s?symbol=%s&interval=%s&limit=%d", ad.klinesPath, strings.ReplaceAll(symbol, "+", "%2B"), interval, limit)
	if endTimeMs > 0 {
		path += fmt.Sprintf("&endTime=%d", endTimeMs)
	}
	if err := f.getJSON(ctx, path, 2, core, &rows); err != nil {
		return nil, err
	}
	if universe == "options" {
		// 期权按第 6 列的成交数量与实时逐笔量衔接。坏量不能当零量或
		// 丢掉一根继续计算，否则会压低量比基准，导致虚假的放量提示。
		for i, row := range rows {
			if len(row) < 6 {
				return nil, fmt.Errorf("期权 K 线第 %d 行缺少成交量", i+1)
			}
			raw, _ := row[5].(string)
			if qty, ok := tickerNumber(raw); !ok || qty < 0 {
				return nil, fmt.Errorf("期权 K 线第 %d 行成交量无效", i+1)
			}
		}
	}
	return parseKlineRows(rows, universe == "coinm", size), nil
}

// ParseKlineRows decodes the public candle format shared by the scanner
// and the background monitor, each using its own market and environment.
func ParseKlineRows(rows [][]any) []model.Candle {
	return parseKlineRows(rows, false, 0)
}

// ParseInverseKlineRows 供原市场后台持仓按各自的合约面值换算成交额。
func ParseInverseKlineRows(rows [][]any, contractSize float64) []model.Candle {
	return parseKlineRows(rows, true, contractSize)
}

func parseKlineRows(rows [][]any, inverse bool, contractSize float64) []model.Candle {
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
		if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 {
			continue
		}
		var vol, quote float64
		if inverse {
			// COIN-M 的第 8 列是基础币成交量，美元成交额按第 6 列张数和合约面值计算。
			count, valid := contractNumber(row[5])
			if !valid || count < 0 {
				continue
			}
			vol = count
			quote, _ = contractAmount(count, contractSize)
		} else {
			volS, ok := row[5].(string)
			if !ok {
				continue
			}
			vol = util.ParseFloat(volS)
			if len(row) > 7 {
				raw, _ := row[7].(string)
				quote = util.ParseFloat(raw)
			}
		}
		out = append(out, model.Candle{
			QuoteVolume: quote,
			TS:          int64(otF) / 1000,
			Open:        util.ParseFloat(openS),
			High:        util.ParseFloat(highS),
			Low:         util.ParseFloat(lowS),
			Close:       util.ParseFloat(closeS),
			Vol:         vol,
		})
	}
	return out
}
