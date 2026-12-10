package strategy

import (
	"fmt"

	"binance-trader/internal/config"
	"binance-trader/internal/model"
)

// Rule 单条触发规则（开闭原则：新增规则实现本接口并注册到 DefaultRules，不改 Evaluate）。
type Rule interface {
	Name() model.SignalType
	Evaluate(snap model.Snapshot, cfg config.StrategyConfig) *model.Signal
}

// DefaultRules 规则优先级顺序：先命中先返回。
var DefaultRules = []Rule{
	PriceSurgeRule{},
	VolumeSurgeRule{},
	PriceCrashRule{},
	SpreadBlowoutRule{},
}

// Evaluate 依次执行规则链，返回首个命中信号。
// 冷却与启停由调用方（主循环）统一处理，这里只做纯规则判定，便于单测。
func Evaluate(snap model.Snapshot, cfg config.StrategyConfig) *model.Signal {
	if !cfg.Enabled || snap.Price <= 0 {
		return nil
	}
	for _, r := range DefaultRules {
		if sig := r.Evaluate(snap, cfg); sig != nil {
			return sig
		}
	}
	return nil
}

func baseSignal(snap model.Snapshot, typ model.SignalType, side, reason string) *model.Signal {
	return &model.Signal{
		Symbol: snap.Symbol, Type: typ, Side: side, Price: snap.Price,
		Reason:   reason,
		Change1m: snap.Change1mPct, Change5m: snap.Change5mPct, VolRatio: snap.VolumeRatio, SpreadPct: snap.SpreadPct,
	}
}

// PriceSurgeRule 价格急涨：1 分钟涨幅达到阈值。
type PriceSurgeRule struct{}

func (PriceSurgeRule) Name() model.SignalType { return model.SignalPriceSurge }

func (PriceSurgeRule) Evaluate(snap model.Snapshot, cfg config.StrategyConfig) *model.Signal {
	if cfg.PriceChange1mPct > 0 && snap.Change1mPct >= cfg.PriceChange1mPct {
		return baseSignal(snap, model.SignalPriceSurge, "LONG", fmt.Sprintf("1分钟涨幅 %.2f%% >= %.2f%%", snap.Change1mPct, cfg.PriceChange1mPct))
	}
	return nil
}

// VolumeSurgeRule 量价齐升：量比达到阈值且价格上涨。
type VolumeSurgeRule struct{}

func (VolumeSurgeRule) Name() model.SignalType { return model.SignalVolumeSurge }

func (VolumeSurgeRule) Evaluate(snap model.Snapshot, cfg config.StrategyConfig) *model.Signal {
	win := cfg.VolumeSurgeWindowMin
	if win <= 0 {
		win = 60
	}
	if cfg.VolumeSurgeRatio > 0 && snap.VolumeRatio >= cfg.VolumeSurgeRatio && snap.Change1mPct > 0 {
		return baseSignal(snap, model.SignalVolumeSurge, "LONG", fmt.Sprintf("量比 %.2fx >= %.2fx 且价格上涨 %.2f%%（窗口 %d 分钟）", snap.VolumeRatio, cfg.VolumeSurgeRatio, snap.Change1mPct, win))
	}
	return nil
}

// PriceCrashRule 价格急跌：5 分钟跌幅达到阈值（反向信号）。
type PriceCrashRule struct{}

func (PriceCrashRule) Name() model.SignalType { return model.SignalPriceCrash }

func (PriceCrashRule) Evaluate(snap model.Snapshot, cfg config.StrategyConfig) *model.Signal {
	if cfg.PriceDrop5mPct > 0 && snap.Change5mPct <= -cfg.PriceDrop5mPct {
		return baseSignal(snap, model.SignalPriceCrash, "SHORT", fmt.Sprintf("5分钟跌幅 %.2f%% <= -%.2f%%", snap.Change5mPct, cfg.PriceDrop5mPct))
	}
	return nil
}

// SpreadBlowoutRule 盘口异动：买卖价差达到阈值，方向随 1m 涨跌。
type SpreadBlowoutRule struct{}

func (SpreadBlowoutRule) Name() model.SignalType { return model.SignalSpreadBlowout }

func (SpreadBlowoutRule) Evaluate(snap model.Snapshot, cfg config.StrategyConfig) *model.Signal {
	if cfg.SpreadExpandPct > 0 && snap.SpreadPct >= cfg.SpreadExpandPct {
		side := "LONG"
		if snap.Change1mPct < 0 {
			side = "SHORT"
		}
		return baseSignal(snap, model.SignalSpreadBlowout, side, fmt.Sprintf("买卖价差 %.2f%% >= %.2f%%（盘口异动）", snap.SpreadPct, cfg.SpreadExpandPct))
	}
	return nil
}
