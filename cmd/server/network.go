package main

import (
	"log/slog"

	"binance-trader/internal/account"
	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/store"
	"binance-trader/internal/trading"
	"binance-trader/internal/venue"
)

// Validate all routes before the writer lock, SQLite recovery or first dial.
// The active profile alone cannot tell us whether a live desk might run.
func prepareNetwork(cfg config.Config, pairLive bool, redisAddr string) (*store.RedisPublisher, error) {
	p := cfg.Network()
	live := cfg.Binance.LiveTrading || pairLive
	if err := p.Validate(live); err != nil {
		return nil, err
	}
	var private []string
	switch {
	case pairLive:
		private = append(venue.LivePrivateHosts(), account.LivePrivateHosts()...)
	case live && cfg.Binance.MultiMarket:
		private = trading.LivePrivateHosts(cfg.Binance.PortfolioMargin)
	case live:
		private = append(execution.LivePrivateHosts(), account.LivePrivateHosts()...)
	}
	if err := p.CheckPrivate(private...); err != nil {
		return nil, err
	}
	pub, err := store.NewRedisPublisher(redisAddr, p)
	if err != nil {
		return nil, err
	}
	if u := p.URL(); u != nil {
		slog.Info("出站代理已配置", "scheme", u.Scheme, "source", p.Source(), "scope", p.Scope(), "exclusions", p.RuleCount())
	}
	return pub, nil
}
