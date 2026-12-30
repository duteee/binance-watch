package market

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"
)

// ErrOptionHistoryTruncated 表示最近页本身可信，但不能覆盖缺口的左边界。
// 调用方可保留这一页的逐笔，仍须补齐更早的数据或标记缺口。
var ErrOptionHistoryTruncated = errors.New("期权最近成交未覆盖缺口起点")

// OptionTradeHistory 返回按合约成交 ID 升序排列的最近一页，包括与本地重叠的成交。
// 期权公开接口不提供 fromId 翻页，limit=500 也可能只返回 100 条。
// 不能根据页长判断完整性。lastID 是缺口前已确认的合约成交 ID，未知时传零。
func (f *BinanceFeed) OptionTradeHistory(ctx context.Context, symbol string, since time.Time, lastID int64) ([]OptionTrade, error) {
	cfg := f.getCfg()
	if cfg.Market.Universe != "options" || symbol == "" || lastID < 0 {
		return nil, errors.New("期权成交回补参数无效")
	}
	var rows []quoteFields
	path := "/eapi/v1/trades?symbol=" + url.QueryEscape(symbol) + "&limit=500"
	if err := f.getJSON(ctx, path, 5, false, &rows); err != nil {
		return nil, err
	}
	if latest := f.getCfg(); latest.Market.Universe != "options" || latest.Binance.APIBase != cfg.Binance.APIBase {
		return nil, errors.New("期权成交回补期间行情源已切换")
	}
	if rows == nil || len(rows) > 500 {
		return nil, errors.New("期权最近成交响应无效")
	}

	trades := make([]OptionTrade, 0, len(rows))
	maxMS := time.Now().Add(2 * time.Second).UnixMilli()
	for i, row := range rows {
		// tradeId 与 WS 的 t 一致；全局 id 不能参与合约去重。
		id, ms := row.integer("tradeId"), row.integer("time")
		price, validPrice := row.number("price")
		qty, validQty := row.number("qty")
		if row.str("symbol") != symbol || id <= 0 || ms <= 0 || ms > maxMS ||
			!validPrice || price <= 0 || !validQty || qty <= 0 {
			return nil, fmt.Errorf("期权 %s 最近成交第 %d 行无效", symbol, i+1)
		}
		trades = append(trades, OptionTrade{Symbol: symbol, ID: id, TS: time.UnixMilli(ms), Qty: qty, Price: price})
	}
	slices.SortFunc(trades, func(a, b OptionTrade) int { return cmp.Compare(a.ID, b.ID) })
	trades = slices.Compact(trades)
	for i := 1; i < len(trades); i++ {
		prev, cur := trades[i-1], trades[i]
		if cur.ID-prev.ID != 1 || cur.TS.Before(prev.TS) {
			return nil, fmt.Errorf("期权 %s 成交编号冲突、缺失或时间倒序 (%d, %d)", symbol, prev.ID, cur.ID)
		}
	}
	if lastID > 0 && (len(trades) == 0 || trades[len(trades)-1].ID < lastID) {
		return nil, fmt.Errorf("期权 %s 的最近成交落后于已确认编号 %d", symbol, lastID)
	}
	// 同一毫秒可有多笔成交。没有 ID 锚点时，最早一笔必须严格早于缺口。
	if len(trades) > 0 && trades[0].ID-1 > lastID && trades[0].TS.UnixMilli() >= since.UnixMilli() {
		return trades, ErrOptionHistoryTruncated
	}
	return trades, nil
}
