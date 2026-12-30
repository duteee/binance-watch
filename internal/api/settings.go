package api

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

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

var radarFields = []string{
	"enabled", "riseEnabled", "dropEnabled", "volumeEnabled", "spreadEnabled",
	"riseWindowSec", "dropWindowSec", "volumeWindowSec", "volumeBaselineMin", "volumeMinRisePct",
	"riseCooldownSec", "dropCooldownSec", "volumeCooldownSec", "spreadCooldownSec",
}

func requireSettingsFields(name string, raw json.RawMessage, required []string) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, fmt.Errorf("缺少或无效的配置段 %s", name)
	}
	for _, key := range required {
		if value := fields[key]; len(value) == 0 || string(value) == "null" {
			return nil, fmt.Errorf("缺少配置项 %s.%s，请刷新后重新提交完整配置", name, key)
		}
	}
	return fields, nil
}

func decodeSettings(body map[string]json.RawMessage) (config.Config, error) {
	var patch config.Config
	sections := map[string]any{"risk": &patch.Risk, "market": &patch.Market, "scanner": &patch.Scanner, "execution": &patch.Execution}
	for name, dest := range sections {
		raw := body[name]
		fields, err := requireSettingsFields(name, raw, settingsFields[name])
		if err != nil {
			return config.Config{}, err
		}
		if err := json.Unmarshal(raw, dest); err != nil {
			return config.Config{}, fmt.Errorf("配置段 %s 格式有误: %w", name, err)
		}
		if sub, ok := fields["subscriptions"]; name == "scanner" && (ok || patch.Scanner.Subscriptions != (config.BookSubscriptions{})) {
			if _, err := requireSettingsFields("scanner.subscriptions", sub, []string{"mode", "intervalSec", "followSelection"}); err != nil {
				return config.Config{}, err
			}
			if err := patch.Scanner.Subscriptions.Validate(); err != nil {
				return config.Config{}, err
			}
		}
		if radar, ok := fields["radar"]; name == "scanner" && (ok || patch.Scanner.Radar != (config.RadarConfig{})) {
			if _, err := requireSettingsFields("scanner.radar", radar, radarFields); err != nil {
				return config.Config{}, err
			}
			if err := patch.Scanner.ValidateRadar(); err != nil {
				return config.Config{}, err
			}
		}
	}
	return patch, nil
}

// 旧客户端不带 radar，保留当前开关和参数。零阈值仍会关闭该项，正值不能重开已关闭的规则。
func mergeLegacyRadar(patch *config.ScannerConfig, current config.RadarConfig) {
	current.RiseEnabled = current.RiseEnabled && patch.AlertChange1mPct != 0
	current.DropEnabled = current.DropEnabled && patch.AlertDrop5mPct != 0
	current.VolumeEnabled = current.VolumeEnabled && patch.AlertVolumeRatio != 0
	current.SpreadEnabled = current.SpreadEnabled && patch.AlertSpreadPct != 0
	patch.Radar = current
}

func radarSettingsChanged(a, b config.ScannerConfig) bool {
	return a.Radar != b.Radar || a.AlertChange1mPct != b.AlertChange1mPct ||
		a.AlertDrop5mPct != b.AlertDrop5mPct || a.AlertVolumeRatio != b.AlertVolumeRatio ||
		a.AlertSpreadPct != b.AlertSpreadPct
}

var errStaleSettings = errors.New("账户风控或共享行情设置已变化，请刷新后重新核对")

// Bind an editor to the exact redacted view it loaded, including local risk
// overrides. Independent edits need not invalidate another account's form.
func settingsTag(c config.Config) string {
	body, _ := json.Marshal(publicConfig(c))
	return fmt.Sprintf(`"%x"`, sha256.Sum256(body))
}

func (s *Server) applySettings(patch config.Config) (config.Config, error) {
	updated, _, err := s.applySettingsIfCurrent(patch, "")
	return updated, err
}

func (s *Server) applySettingsIfCurrent(patch config.Config, expected string) (config.Config, bool, error) {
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
			return config.Config{}, false, fmt.Errorf("请通过账户管理切换交易环境")
		}
		// The file provides initial defaults. A paper edit must not change a
		// live worker's caps, stops or execution method.
		before = selected.Config(cur)
		local = patch
		limitsChanged = before.Risk != local.Risk || before.Execution != local.Execution
		patch.Risk, patch.Execution = cur.Risk, cur.Execution
	}
	if expected != "" && expected != settingsTag(before) {
		return config.Config{}, false, errStaleSettings
	}
	if cur.Execution.Mode != patch.Execution.Mode && (cur.Execution.Mode == "paper" || cur.Execution.Mode == "demo" || patch.Execution.Mode == "paper" || patch.Execution.Mode == "demo" || cur.Binance.MultiMarket) {
		return config.Config{}, false, fmt.Errorf("请通过账户管理切换交易环境，当前通道不支持直接更换账本")
	}
	if patch.Scanner.Radar == (config.RadarConfig{}) {
		mergeLegacyRadar(&patch.Scanner, cur.Scanner.Radar)
	}
	if patch.Scanner.Subscriptions == (config.BookSubscriptions{}) {
		patch.Scanner.Subscriptions = cur.Scanner.Subscriptions
	}
	patch.Scanner = config.NormalizeScanner(patch.Scanner)
	refreshFeed := cur.FeedSettingsChanged(patch)
	updateRadar := radarSettingsChanged(cur.Scanner, patch.Scanner)
	updateSubscriptions := cur.Scanner.Subscriptions != patch.Scanner.Subscriptions
	saveShared := selected == nil || refreshFeed || updateRadar || updateSubscriptions
	apply := func() (execution.Broker, error) {
		if !saveShared {
			return nil, nil
		}
		updated, err := s.cfg.Update(patch)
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
		return config.Config{}, false, err
	}
	if limitsChanged {
		s.limitsVersion.Add(1)
		slog.Info("账户风控与委托参数已更新", "account", selected.ID)
	}
	if refreshFeed && s.OnUniverseRefresh != nil {
		s.OnUniverseRefresh()
	} else if updateRadar && s.OnRadarUpdate != nil {
		s.OnRadarUpdate()
	}
	if updateSubscriptions && s.OnSubscriptionsUpdate != nil {
		s.OnSubscriptionsUpdate()
	}
	// 与 GET 使用同一份运行时权限投影，确保保存回显及 ETag 与下一次读取一致。
	updated := s.cfg.Get()
	if selected != nil {
		updated = selected.Config(updated)
		s.hub.BroadcastAccountEvent(selected.Revision, "config", publicConfig(updated))
	} else {
		s.hub.BroadcastEvent("config", publicConfig(updated))
	}
	// 只改雷达时无需读取账户余额、持仓和策略来推送交易状态。
	refreshStatus := refreshFeed || before.Risk != updated.Risk || before.Execution != updated.Execution
	return updated, refreshStatus, nil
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
