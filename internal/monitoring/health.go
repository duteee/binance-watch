// Package monitoring 负责行情质量和预算提示，不下单、不改变风险锁。
package monitoring

import (
	"context"
	"log/slog"
	"time"

	"binance-trader/internal/market"
	"binance-trader/internal/model"
)

const (
	warn     = "warning"
	critical = "critical"
)

func Evaluate(s model.Status) model.HealthLevels {
	var v model.HealthLevels
	if s.FeedMode != "offline" {
		switch {
		case s.LastTickAgeMs > 5000:
			v.Tick = critical
		case s.LastTickAgeMs > 2000:
			v.Tick = warn
		}
	}
	if s.WeightLimit > 0 {
		switch {
		case !market.WeightAllowed(s.WeightPerMin, s.WeightLimit, true):
			v.Weight = critical
		case !market.WeightAllowed(s.WeightPerMin, s.WeightLimit, false):
			v.Weight = warn
		}
	}
	if s.MaxOpenPositions > 0 {
		switch {
		case s.OpenPositions >= s.MaxOpenPositions:
			v.Positions = critical
		case float64(s.OpenPositions) >= .7*float64(s.MaxOpenPositions):
			v.Positions = warn
		}
	}
	if s.DailyLossLimit > 0 && -s.DailyPnL >= .8*s.DailyLossLimit {
		v.DailyLoss = critical
	}
	return v
}

// 与快照推送分开运行。系统日志仅记录告警开始、级别变化和恢复，重连不会重放。
func Run(ctx context.Context, read func() (model.Status, bool)) {
	RunAll(ctx, func() ([]model.Status, bool) {
		st, ok := read()
		return []model.Status{st}, ok
	})
}

func RunAll(ctx context.Context, read func() ([]model.Status, bool)) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var last alertHistory
	for ctx.Err() == nil {
		if next, ok := read(); ok {
			last.observe(next)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type alertHistory struct {
	feed     model.Status
	accounts map[string]model.Status
}

// All accounts use one feed but have independent daily limits and budgets.
// A selector change must neither clear nor replay alerts for a running account.
func (h *alertHistory) observe(rows []model.Status) {
	if len(rows) == 0 {
		return
	}
	feed := rows[0]
	feed.Health.Positions, feed.Health.DailyLoss, feed.BudgetWarning, feed.AccountID = "", "", "", ""
	reportChanges(h.feed, feed)
	h.feed = feed
	next := make(map[string]model.Status, len(rows))
	for _, row := range rows {
		row.Health.Tick, row.Health.Weight = "", ""
		reportChanges(h.accounts[row.AccountID], row)
		next[row.AccountID] = row
	}
	h.accounts = next
}

func reportChanges(last, now model.Status) {
	change := func(name, from, to string, value any) {
		if from == to {
			return
		}
		if to == "" {
			slog.Info("监控恢复", "account", now.AccountID, "check", name, "market", now.Universe, "value", value)
		} else {
			slog.Warn("监控提醒", "account", now.AccountID, "check", name, "market", now.Universe, "severity", to, "value", value)
		}
	}
	if last.BudgetWarning != now.BudgetWarning {
		if now.BudgetWarning == "" {
			slog.Info("资金口径提醒已解除", "account", now.AccountID, "market", now.Universe)
		} else {
			slog.Warn(now.BudgetWarning, "account", now.AccountID, "market", now.Universe)
		}
	}
	change("日亏预算使用达到 80%", last.Health.DailyLoss, now.Health.DailyLoss, now.DailyPnL)
	change("持仓数量", last.Health.Positions, now.Health.Positions, now.OpenPositions)
	change("行情延迟毫秒", last.Health.Tick, now.Health.Tick, now.LastTickAgeMs)
	change("行情接口权重", last.Health.Weight, now.Health.Weight, now.WeightPerMin)
}
