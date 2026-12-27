package api

import (
	"encoding/json"
	"fmt"
	"log/slog"

	"binance-trader/internal/config"
	"binance-trader/internal/execution"
)

// PUT replaces all writable settings. Explicit zero, false and empty lists
// may disable protections, so never infer them from absent or null fields.
var settingsFields = map[string][]string{
	"risk":      {"capitalUsdt", "maxOrderUsdt", "maxOpenPositions", "dailyLossLimitUsdt", "dailyLossLimitPct", "maxGrossPct", "maxDrawdownPct", "maxSpreadPct", "takeProfitPct", "stopLossPct", "trailingStopPct"},
	"market":    {"maxQuoteVolume24h", "minQuoteVolume24h", "maxSymbols", "excludeStable", "excludeSymbols", "includeSymbols"},
	"scanner":   {"changeWindowsSec", "volatilityWindowSec", "volumeSurgeWindowMin", "alertChange1mPct", "alertDrop5mPct", "alertVolumeRatio", "alertSpreadPct", "showChange24h"},
	"execution": {"mode", "orderType", "maxSlippageBps"},
}

func decodeSettings(body map[string]json.RawMessage) (config.Config, error) {
	var patch config.Config
	sections := map[string]any{"risk": &patch.Risk, "market": &patch.Market, "scanner": &patch.Scanner, "execution": &patch.Execution}
	for name, dest := range sections {
		raw := body[name]
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil || fields == nil {
			return config.Config{}, fmt.Errorf("缺少或无效的配置段 %s", name)
		}
		for _, key := range settingsFields[name] {
			if value := fields[key]; len(value) == 0 || string(value) == "null" {
				return config.Config{}, fmt.Errorf("缺少配置项 %s.%s，请刷新后重新提交完整配置", name, key)
			}
		}
		if err := json.Unmarshal(raw, dest); err != nil {
			return config.Config{}, fmt.Errorf("配置段 %s 格式有误: %w", name, err)
		}
	}
	return patch, nil
}

func (s *Server) applySettings(patch config.Config) (config.Config, error) {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	cur := s.cfg.Get()
	var updated config.Config
	apply := func() (execution.Broker, error) {
		var err error
		updated, err = s.cfg.Update(patch)
		if err != nil {
			return nil, err
		}
		if cur.Execution != updated.Execution && s.OnExecutionSwitch != nil {
			s.OnExecutionSwitch()
			return s.CurrentBroker(), nil
		}
		return nil, nil
	}
	var err error
	if cur.Execution != patch.Execution {
		err = s.mgr.WithRoutingChange(apply)
	} else {
		_, err = apply()
	}
	if err != nil {
		return config.Config{}, err
	}
	slog.Info("config hot-updated", "version", s.cfg.Version())
	if s.OnUniverseRefresh != nil {
		s.OnUniverseRefresh()
	}
	s.hub.BroadcastEvent("config", publicConfig(updated))
	return updated, nil
}

func publicConfig(c config.Config) config.Config {
	c.Notify.WebhookURL = ""
	c.Market.ProxyURL = ""
	if c.Market.ExcludeSymbols == nil {
		c.Market.ExcludeSymbols = []string{}
	}
	if c.Market.IncludeSymbols == nil {
		c.Market.IncludeSymbols = []string{}
	}
	return c
}
