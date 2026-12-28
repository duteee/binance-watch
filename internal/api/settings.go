package api

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"

	"binance-trader/internal/config"
	"binance-trader/internal/execution"
	"binance-trader/internal/portfolios"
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

// Compare only writable shared fields. Empty symbol lists can arrive as []
// even when the file omitted them. Editing one desk must not re-discover the
// market or depend on write access to the shared config file.
func sharedSettingsChanged(cur, patch config.Config) bool {
	a, b := cur.Market, patch.Market
	return a.MaxQuoteVolume24h != b.MaxQuoteVolume24h || a.MinQuoteVolume24h != b.MinQuoteVolume24h ||
		a.MaxSymbols != b.MaxSymbols || a.ExcludeStable != b.ExcludeStable ||
		!slices.Equal(a.ExcludeSymbols, b.ExcludeSymbols) || !slices.Equal(a.IncludeSymbols, b.IncludeSymbols) ||
		!reflect.DeepEqual(cur.Scanner, config.NormalizeScanner(patch.Scanner))
}

var errStaleSettings = errors.New("账户风控或共享行情设置已变化，请刷新后重新核对")

// Bind an editor to the exact redacted view it loaded, including local risk
// overrides. Independent edits need not invalidate another account's form.
func settingsTag(c config.Config) string {
	body, _ := json.Marshal(publicConfig(c))
	return fmt.Sprintf(`"%x"`, sha256.Sum256(body))
}

func (s *Server) applySettings(patch config.Config) (config.Config, error) {
	return s.applySettingsIfCurrent(patch, "")
}

func (s *Server) applySettingsIfCurrent(patch config.Config, expected string) (config.Config, error) {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	cur := s.cfg.Get()
	before := cur
	var selected *portfolios.Session
	var local config.Config
	var limitsChanged bool
	if s.accounts != nil {
		selected = s.accounts.Active()
		if patch.Execution.Mode != selected.Mode {
			return config.Config{}, fmt.Errorf("请通过账户管理切换交易环境")
		}
		// The file provides initial defaults. A paper edit must not change a
		// live worker's caps, stops or execution method.
		before = selected.Config(cur)
		local = patch
		limitsChanged = before.Risk != local.Risk || before.Execution != local.Execution
		patch.Risk, patch.Execution = cur.Risk, cur.Execution
	}
	if expected != "" && expected != settingsTag(before) {
		return config.Config{}, errStaleSettings
	}
	if cur.Execution.Mode != patch.Execution.Mode && (cur.Execution.Mode == "paper" || cur.Execution.Mode == "demo" || patch.Execution.Mode == "paper" || patch.Execution.Mode == "demo" || cur.Binance.MultiMarket) {
		return config.Config{}, fmt.Errorf("请通过账户管理切换交易环境，当前通道不支持直接更换账本")
	}
	saveShared := selected == nil || sharedSettingsChanged(cur, patch)
	updated := cur
	apply := func() (execution.Broker, error) {
		if !saveShared {
			return nil, nil
		}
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
	if limitsChanged {
		err = selected.Desk.WithRoutingChange(func() (execution.Broker, error) {
			sharedSaved := false
			err := selected.Limits.Update(local.Risk, local.Execution, func() error {
				_, saveErr := apply()
				sharedSaved = saveShared && saveErr == nil
				return saveErr
			})
			if err != nil && sharedSaved {
				// SQLite commit failed after writing the shared market settings.
				// Restore their original values before returning the error.
				_, undoErr := s.cfg.Update(cur)
				err = errors.Join(err, undoErr)
			}
			return nil, err
		})
	} else if cur.Execution != patch.Execution {
		err = s.withRoutingChange(apply)
	} else {
		_, err = apply()
	}
	if err != nil {
		return config.Config{}, err
	}
	if limitsChanged {
		s.limitsVersion.Add(1)
		slog.Info("账户风控与委托参数已更新", "account", selected.ID)
	}
	if saveShared && s.OnUniverseRefresh != nil {
		s.OnUniverseRefresh()
	}
	if selected != nil {
		updated = selected.Config(updated)
		s.hub.BroadcastAccountEvent(selected.Revision, "config", publicConfig(updated))
	} else {
		s.hub.BroadcastEvent("config", publicConfig(updated))
	}
	return updated, nil
}

func publicConfig(c config.Config) config.Config {
	c.Notify.WebhookURL = ""
	c.Market.ProxyURL = ""
	c.Market.NoProxy = nil
	if c.Market.ExcludeSymbols == nil {
		c.Market.ExcludeSymbols = []string{}
	}
	if c.Market.IncludeSymbols == nil {
		c.Market.IncludeSymbols = []string{}
	}
	return c
}
