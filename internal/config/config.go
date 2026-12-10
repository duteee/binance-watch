package config

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"
)

// Config 是全系统唯一的配置投影：文件 config.json 为基线，环境变量可覆盖。
// API 密钥只从环境变量读取，严禁进入前端。
type Config struct {
	Server struct {
		Addr string `json:"addr"`
	} `json:"server"`
	Market       MarketConfig    `json:"market"`
	Strategy     StrategyConfig  `json:"strategy"`
	Risk         RiskConfig      `json:"risk"`
	Execution    ExecutionConfig `json:"execution"`
	Binance      BinanceConfig   `json:"binance"`
	Notify       NotifyConfig    `json:"notify"`
	FeedMode     string          `json:"feedModeEffective,omitempty"`
	UniverseType string          `json:"universeType,omitempty"`
}

type MarketConfig struct {
	Feed               string  `json:"feed"`
	Universe           string  `json:"universe"`
	MaxQuoteVolume24h  float64 `json:"maxQuoteVolume24h"`
	MinQuoteVolume24h  float64 `json:"minQuoteVolume24h"`
	MaxSymbols         int     `json:"maxSymbols"`
	ExcludeStable      bool    `json:"excludeStable"`
	RefreshIntervalSec int     `json:"refreshIntervalSec"`
}

type StrategyConfig struct {
	Enabled              bool    `json:"enabled"`
	PriceChange1mPct     float64 `json:"priceChange1mPct"`
	PriceDrop5mPct       float64 `json:"priceDrop5mPct"`
	VolumeSurgeRatio     float64 `json:"volumeSurgeRatio"`
	VolumeSurgeWindowMin int     `json:"volumeSurgeWindowMin"`
	SpreadExpandPct      float64 `json:"spreadExpandPct"`
	CooldownMin          int     `json:"cooldownMin"`
}

type RiskConfig struct {
	CapitalUSDT        float64 `json:"capitalUsdt"`
	MaxOrderUSDT       float64 `json:"maxOrderUsdt"`
	MaxOpenPositions   int     `json:"maxOpenPositions"`
	DailyLossLimitUSDT float64 `json:"dailyLossLimitUsdt"`
	TakeProfitPct      float64 `json:"takeProfitPct"`
	StopLossPct        float64 `json:"stopLossPct"`
	TrailingStopPct    float64 `json:"trailingStopPct"`
}

type ExecutionConfig struct {
	Mode      string `json:"mode"`
	OrderType string `json:"orderType"`
}

type BinanceConfig struct {
	LiveTrading       bool   `json:"liveTrading"`
	APIKeyEnv         string `json:"apiKeyEnv"`
	APISecretEnv      string `json:"apiSecretEnv"`
	WeightLimitPerMin int    `json:"weightLimitPerMin"`
	APIBase           string `json:"apiBase"`
	WSBase            string `json:"wsBase"`
}

type NotifyConfig struct {
	WebhookURL string `json:"webhookUrl"`
}

// Manager 持有可热更新的配置，前端修改后无需重启。
type Manager struct {
	mu      sync.RWMutex
	cfg     Config
	version int
	path    string
}

func Default() Config {
	var c Config
	c.Server.Addr = ":8080"
	c.Market = MarketConfig{Feed: "binance", Universe: "spot", MaxQuoteVolume24h: 5000000, MinQuoteVolume24h: 200000, MaxSymbols: 120, ExcludeStable: true, RefreshIntervalSec: 300}
	c.Strategy = StrategyConfig{Enabled: true, PriceChange1mPct: 3.0, PriceDrop5mPct: 4.0, VolumeSurgeRatio: 5.0, VolumeSurgeWindowMin: 60, SpreadExpandPct: 1.5, CooldownMin: 10}
	c.Risk = RiskConfig{CapitalUSDT: 100000, MaxOrderUSDT: 2000, MaxOpenPositions: 5, DailyLossLimitUSDT: 3000, TakeProfitPct: 8, StopLossPct: 4, TrailingStopPct: 3}
	c.Execution = ExecutionConfig{Mode: "live", OrderType: "MARKET"}
	c.Binance = BinanceConfig{LiveTrading: false, APIKeyEnv: "BINANCE_API_KEY", APISecretEnv: "BINANCE_API_SECRET", WeightLimitPerMin: 1200, APIBase: "https://data-api.binance.vision", WSBase: "wss://data-stream.binance.vision"}
	return c
}

func Load(path string) (*Manager, error) {
	cfg := Default()
	if path != "" {
		if b, err := os.ReadFile(path); err == nil {
			if err := json.Unmarshal(b, &cfg); err != nil {
				return nil, fmt.Errorf("parse %s: %w", path, err)
			}
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	applyEnv(&cfg)
	cfg.Market.Feed = "binance" // 行情恒为真实币安，旧配置里的 feed 值统一归一
	return &Manager{cfg: cfg, path: path}, nil
}

func applyEnv(c *Config) {
	if v := os.Getenv("BT_ADDR"); v != "" {
		c.Server.Addr = v
	}
	// 行情源恒为真实币安（已删除模拟源）；BT_FEED 不再生效，保留兼容忽略。
	if v := os.Getenv("BT_UNIVERSE"); v != "" {
		c.Market.Universe = v
	}
	if v := os.Getenv("BT_EXEC_MODE"); v != "" {
		c.Execution.Mode = v
	}
	if v := os.Getenv("BT_WEBHOOK_URL"); v != "" {
		c.Notify.WebhookURL = v
	}
	if v := os.Getenv("BT_API_BASE"); v != "" {
		c.Binance.APIBase = v
	}
	if v := os.Getenv("BT_WS_BASE"); v != "" {
		c.Binance.WSBase = v
	}
	if c.Market.Universe == "spot" && os.Getenv("BT_API_BASE") == "" {
		c.Binance.APIBase = "https://data-api.binance.vision"
		c.Binance.WSBase = "wss://data-stream.binance.vision"
	}
	if c.Market.Universe == "futures" && os.Getenv("BT_API_BASE") == "" {
		c.Binance.APIBase = "https://fapi.binance.com"
		c.Binance.WSBase = "wss://fstream.binance.com"
	}
}

func (m *Manager) Get() Config  { m.mu.RLock(); defer m.mu.RUnlock(); return m.cfg }
func (m *Manager) Version() int { m.mu.RLock(); defer m.mu.RUnlock(); return m.version }

// Update 合并可热更字段；密钥与基址不允许经 HTTP 修改（安全硬约束）。
func (m *Manager) Update(patch Config) (Config, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.cfg
	next.Strategy = patch.Strategy
	next.Risk = patch.Risk
	next.Market.MaxQuoteVolume24h = patch.Market.MaxQuoteVolume24h
	next.Market.MinQuoteVolume24h = patch.Market.MinQuoteVolume24h
	next.Market.MaxSymbols = patch.Market.MaxSymbols
	next.Market.ExcludeStable = patch.Market.ExcludeStable
	next.Execution = patch.Execution
	if err := next.Validate(); err != nil {
		return m.cfg, err
	}
	m.cfg = next
	m.version++
	if m.path != "" {
		if b, err := json.MarshalIndent(m.cfg, "", "  "); err == nil {
			_ = os.WriteFile(m.path, b, 0o644)
		}
	}
	return m.cfg, nil
}

func (m *Manager) SetRuntime(feedMode string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg.FeedMode = feedMode
	m.cfg.UniverseType = m.cfg.Market.Universe
}

func (c Config) Validate() error {
	if c.Risk.MaxOrderUSDT <= 0 {
		return fmt.Errorf("maxOrderUsdt must be > 0")
	}
	if c.Risk.MaxOpenPositions <= 0 {
		return fmt.Errorf("maxOpenPositions must be > 0")
	}
	if c.Strategy.PriceChange1mPct <= 0 {
		return fmt.Errorf("priceChange1mPct must be > 0")
	}
	if c.Strategy.CooldownMin < 0 {
		return fmt.Errorf("cooldownMin must be >= 0")
	}
	if c.Market.MaxQuoteVolume24h > 0 && c.Market.MinQuoteVolume24h > c.Market.MaxQuoteVolume24h {
		return fmt.Errorf("minQuoteVolume24h must be <= maxQuoteVolume24h")
	}
	return nil
}

func (s StrategyConfig) Cooldown() time.Duration { return time.Duration(s.CooldownMin) * time.Minute }
