package market

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"binance-trader/internal/model"
	"binance-trader/internal/util"
)

type optSymbol struct {
	Symbol     string `json:"symbol"`
	Underlying string `json:"underlying"`
	QuoteAsset string `json:"quoteAsset"`
	Status     string `json:"status"`
}

func strField(m map[string]any, k string) string {
	switch v := m[k].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return ""
	}
}

func firstStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v := strField(m, k); v != "" {
			return v
		}
	}
	return ""
}

// discoverOptions 期权发现：exchangeInfo 的标的在 optionSymbols 下；
// 行情用 /eapi/v1/ticker（字段与现货 24hr ticker 不同，按通用 map 防御式解析）。
func (f *BinanceFeed) discoverOptions(ctx context.Context) ([]model.SymbolMeta, error) {
	raw, ticks, errEI, errTicker := parallel2(
		func() (map[string]json.RawMessage, error) {
			var v map[string]json.RawMessage
			return v, f.getJSON(ctx, f.exchangeInfoPath(), 10, false, &v)
		},
		func() ([]map[string]any, error) {
			var v []map[string]any
			return v, f.getJSON(ctx, f.ticker24Path(), 80, false, &v)
		})
	if errEI != nil {
		return nil, fmt.Errorf("options exchangeInfo: %w", errEI)
	}
	listRaw, ok := raw["optionSymbols"]
	if !ok {
		listRaw = raw["symbols"]
	}
	var syms []optSymbol
	if err := json.Unmarshal(listRaw, &syms); err != nil {
		return nil, fmt.Errorf("parse optionSymbols: %w", err)
	}
	if errTicker != nil {
		return nil, fmt.Errorf("options ticker: %w", errTicker)
	}
	bySym := map[string]map[string]any{}
	for _, t := range ticks {
		if s := strField(t, "symbol"); s != "" {
			bySym[s] = t
		}
	}
	metas := []model.SymbolMeta{}
	for _, s := range syms {
		base := s.Underlying
		if base == "" {
			if i := strings.Index(s.Symbol, "-"); i > 0 {
				base = s.Symbol[:i]
			}
		}
		status := s.Status
		if status == "" {
			status = "TRADING"
		}
		m := model.SymbolMeta{Symbol: s.Symbol, BaseAsset: base, QuoteAsset: s.QuoteAsset, Status: status}
		if t, ok := bySym[s.Symbol]; ok {
			last := util.ParseFloat(firstStr(t, "lastPrice", "markPrice"))
			m.LastPrice = last
			m.QuoteVolume24h, m.HasQuoteVolume24h = tickerNumber(strField(t, "quoteVolume"))
			if !m.HasQuoteVolume24h {
				if vol, valid := tickerNumber(strField(t, "volume")); valid && vol >= 0 && last > 0 {
					m.QuoteVolume24h, m.HasQuoteVolume24h = vol*last, true
				}
			}
			m.PriceChange24h, m.HasChange24h = tickerNumber(strField(t, "priceChangePercent"))
		}
		metas = append(metas, m)
	}
	return metas, nil
}

// pollOptionsOnce 期权断流补数：拉全量期权 ticker 并以最新价/买卖一生成 Tick。
// 期权无全市场 ticker 流时，实时价由本轮询兜底（看门狗在 WS 陈旧时周期调用）。
func (f *BinanceFeed) pollOptionsOnce(ctx context.Context, onTick func(model.Tick)) {
	var rows []map[string]any
	if err := f.getJSON(ctx, f.adapter().pricePath, 2, true, &rows); err != nil {
		slog.Warn("options ticker poll failed", "err", err)
		return
	}
	now := time.Now()
	for _, row := range rows {
		sym := strField(row, "symbol")
		px := util.ParseFloat(firstStr(row, "lastPrice", "markPrice"))
		if px <= 0 || sym == "" {
			continue
		}
		onTick(model.Tick{Symbol: sym, Price: px, Bid: util.ParseFloat(strField(row, "bidPrice")), Ask: util.ParseFloat(strField(row, "askPrice")), TS: now})
	}
}
