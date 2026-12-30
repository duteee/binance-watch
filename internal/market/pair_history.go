package market

import (
	"context"
	"fmt"
	"math"
	"regexp"

	"binance-trader/internal/config"
	"binance-trader/internal/network"
)

// PairHistory uses only public endpoints. It cannot read account credentials,
// change the selected trading universe or submit orders.
type PairHistory struct {
	futures, spot *BinanceFeed
}

func NewPairHistory(policy network.Policy, meter *TrafficMeter) *PairHistory {
	feed := func(market string) *BinanceFeed {
		cfg := config.Default()
		cfg.Market.Universe = market
		cfg.Binance.APIBase, cfg.Binance.WSBase = config.UniverseBases(market)
		return newMeteredFeed(cfg, policy.Transport(false), meter)
	}
	return &PairHistory{futures: feed("futures"), spot: feed("spot")}
}

var usdtSymbol = regexp.MustCompile("^[A-Z0-9]{1,24}USDT$")

// ClosedBasis is a mark for an existing position, never a scan or signal.
// Ask for exactly the last completed 5-minute bar on both venues.
func (h *PairHistory) ClosedBasis(ctx context.Context, sym string, end int64) (float64, error) {
	if !usdtSymbol.MatchString(sym) || end <= 0 || end%300 != 0 {
		return 0, fmt.Errorf("无效标的或截止时间")
	}
	read := func(f *BinanceFeed) (float64, error) {
		rows, err := f.Klines(ctx, sym, "5m", 1, end*1000-1)
		if err != nil || len(rows) != 1 || rows[0].TS != end-300 || !(rows[0].Close > 0) || math.IsInf(rows[0].Close, 0) {
			return 0, fmt.Errorf("%s 存量退出缺少对齐收盘价", sym)
		}
		return rows[0].Close, nil
	}
	p, err := read(h.futures)
	if err != nil {
		return 0, err
	}
	s, err := read(h.spot)
	if err != nil {
		return 0, err
	}
	if math.IsInf(p/s, 0) || !(p/s > 0) {
		return 0, fmt.Errorf("%s 无效基差", sym)
	}
	return p/s - 1, nil
}
