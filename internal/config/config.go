package config

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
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
	Scanner      ScannerConfig   `json:"scanner"`
	FeedMode     string          `json:"feedModeEffective,omitempty"`
	UniverseType string          `json:"universeType,omitempty"`
}

// ScannerConfig 扫描器指标窗口（可配置复用）：涨跌幅窗口列表（秒）与波动率窗口（秒）。
// 窗口受 tick 序列 70 分钟跨度限制，上限钳至 3600s；列表归一化为升序去重。
// ShowChange24h：是否显示交易所 24h ticker 涨跌幅列（24h 不在 tick 窗口内，单独开关）。
type ScannerConfig struct {
	ChangeWindowsSec    []int `json:"changeWindowsSec"`
	VolatilityWindowSec int   `json:"volatilityWindowSec"`
	ShowChange24h       bool  `json:"showChange24h"`
}

const (
	scannerWindowMinSec = 10
	scannerWindowMaxSec = 86400 // 最长 24h（24h 窗口走交易所 ticker 数据，见 market 引擎）
)

// NormalizeScanner 归一化扫描器窗口：空回退默认 [60,300,900]/900，逐项钳位、升序去重。
func NormalizeScanner(s ScannerConfig) ScannerConfig {
	clamp := func(v, def int) int {
		if v <= 0 {
			return def
		}
		if v < scannerWindowMinSec {
			return scannerWindowMinSec
		}
		if v > scannerWindowMaxSec {
			return scannerWindowMaxSec
		}
		return v
	}
	windows := make([]int, 0, len(s.ChangeWindowsSec))
	seen := map[int]bool{}
	for _, w := range s.ChangeWindowsSec {
		w = clamp(w, 0)
		if w == 0 || seen[w] {
			continue
		}
		seen[w] = true
		windows = append(windows, w)
	}
	if len(windows) == 0 {
		windows = []int{60, 300, 900}
	}
	// 兼容迁移：旧配置的独立 24h 列开关并入窗口列表（86400），此后只认窗口列表。
	if s.ShowChange24h && !seen[86400] {
		windows = append(windows, 86400)
		seen[86400] = true
	}
	slices.Sort(windows)
	return ScannerConfig{ChangeWindowsSec: windows, VolatilityWindowSec: clamp(s.VolatilityWindowSec, 900), ShowChange24h: s.ShowChange24h}
}

// ScannerWindows 返回涨跌幅窗口（time.Duration 列表，归一化后）。
func (c Config) ScannerWindows() []time.Duration {
	n := NormalizeScanner(c.Scanner)
	out := make([]time.Duration, len(n.ChangeWindowsSec))
	for i, w := range n.ChangeWindowsSec {
		out[i] = time.Duration(w) * time.Second
	}
	return out
}

// VolatilityWindow 返回波动率窗口（归一化后）。
func (c Config) VolatilityWindow() time.Duration {
	return time.Duration(NormalizeScanner(c.Scanner).VolatilityWindowSec) * time.Second
}

type MarketConfig struct {
	Feed               string   `json:"feed"`
	Universe           string   `json:"universe"`
	MaxQuoteVolume24h  float64  `json:"maxQuoteVolume24h"`
	MinQuoteVolume24h  float64  `json:"minQuoteVolume24h"`
	MaxSymbols         int      `json:"maxSymbols"`
	ExcludeStable      bool     `json:"excludeStable"`
	ExcludeSymbols     []string `json:"excludeSymbols,omitempty"` // 黑名单：币种代码或完整交易对，优先级最高
	IncludeSymbols     []string `json:"includeSymbols,omitempty"` // 白名单：非空时只监控名单内币种（绕过成交额粗筛与截断）
	RefreshIntervalSec int      `json:"refreshIntervalSec"`
	WsCompression      bool     `json:"wsCompression"` // WS 协议层 permessage-deflate 压缩协商（默认开，省流量；服务端不接受时自动回退明文）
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
	c.Market = MarketConfig{Feed: "binance", Universe: "spot", MaxQuoteVolume24h: 5000000, MinQuoteVolume24h: 200000, MaxSymbols: 120, ExcludeStable: true, RefreshIntervalSec: 300, WsCompression: true}
	c.Strategy = StrategyConfig{Enabled: true, PriceChange1mPct: 3.0, PriceDrop5mPct: 4.0, VolumeSurgeRatio: 5.0, VolumeSurgeWindowMin: 60, SpreadExpandPct: 1.5, CooldownMin: 10}
	c.Risk = RiskConfig{CapitalUSDT: 100000, MaxOrderUSDT: 2000, MaxOpenPositions: 5, DailyLossLimitUSDT: 3000, TakeProfitPct: 8, StopLossPct: 4, TrailingStopPct: 3}
	c.Execution = ExecutionConfig{Mode: "live", OrderType: "MARKET"}
	c.Binance = BinanceConfig{LiveTrading: false, APIKeyEnv: "BINANCE_API_KEY", APISecretEnv: "BINANCE_API_SECRET", WeightLimitPerMin: 1200, APIBase: "https://data-api.binance.vision", WSBase: "wss://data-stream.binance.vision"}
	c.Scanner = ScannerConfig{ChangeWindowsSec: []int{60, 300, 900}, VolatilityWindowSec: 900, ShowChange24h: true}
	return c
}

// Load 以 Default 为底合并配置文件，再以环境变量覆盖，最后归一化 Feed=binance。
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
	cfg.Scanner = NormalizeScanner(cfg.Scanner)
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
	if os.Getenv("BT_API_BASE") == "" {
		if ab, wb := UniverseBases(c.Market.Universe); ab != "" {
			c.Binance.APIBase = ab
			c.Binance.WSBase = wb
		}
	}
}

// Get 返回配置副本；切片字段单独克隆，避免调用方拿到与内部共享底层数组后
// 原地修改污染现行配置（或与并发 Update 的赋值竞态）。
func (m *Manager) Get() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	c := m.cfg
	c.Market.ExcludeSymbols = slices.Clone(c.Market.ExcludeSymbols)
	c.Market.IncludeSymbols = slices.Clone(c.Market.IncludeSymbols)
	c.Scanner.ChangeWindowsSec = slices.Clone(c.Scanner.ChangeWindowsSec)
	return c
}
func (m *Manager) Version() int { m.mu.RLock(); defer m.mu.RUnlock(); return m.version }

// persistLocked 把当前配置整文件回写（须持写锁调用；Update/SetUniverseRuntime 共用，原两处重复）。
func (m *Manager) persistLocked() {
	if m.path == "" {
		return
	}
	if b, err := json.MarshalIndent(m.cfg, "", "  "); err == nil {
		_ = os.WriteFile(m.path, b, 0o644)
	}
}

// Update 合并可热更新字段（策略/风控/池过滤/执行模式）；服务器地址与 Binance 段
// （基址/密钥环境变量名/实盘开关）保持现行值，禁止经 HTTP 修改。校验通过后回写配置文件并递增版本号。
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
	next.Market.ExcludeSymbols = patch.Market.ExcludeSymbols
	next.Market.IncludeSymbols = patch.Market.IncludeSymbols
	next.Scanner = NormalizeScanner(patch.Scanner)
	next.Execution = patch.Execution
	if err := next.Validate(); err != nil {
		return m.cfg, err
	}
	m.cfg = next
	m.version++
	m.persistLocked()
	return m.cfg, nil
}

func (m *Manager) SetRuntime(feedMode string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg.FeedMode = feedMode
	m.cfg.UniverseType = m.cfg.Market.Universe
}

// Validate 只做防呆下限校验（金额/数量为正、区间不倒挂）；0 表示关闭的阈值由各消费点按 >0 语义解释。
// ValidUniverse 支持的市场类型：spot 现货、futures U 本位合约、coinm 币本位合约、options 期权、margin 杠杆现货。
func ValidUniverse(u string) bool {
	switch u {
	case "spot", "futures", "coinm", "options", "margin":
		return true
	}
	return false
}

// UniverseBases 市场默认端点：spot/margin 走官方公开数据镜像（主站不可达时可用），
// futures/coinm/options 走各自官方域名；BT_API_BASE/BT_WS_BASE 环境变量优先于此表。
func UniverseBases(u string) (apiBase, wsBase string) {
	switch u {
	case "futures":
		return "https://fapi.binance.com", "wss://fstream.binance.com"
	case "coinm":
		return "https://dapi.binance.com", "wss://dstream.binance.com"
	case "options":
		return "https://eapi.binance.com", "wss://fstream.binance.com"
	case "spot", "margin":
		return "https://data-api.binance.vision", "wss://data-stream.binance.vision"
	default:
		return "", ""
	}
}

// SetUniverseRuntime 运行时切换市场：改 Universe 与默认端点、版本号递增并回写配置文件。
// 调用方负责随后重连行情并重建监控池；密钥相关字段不变。
func (m *Manager) SetUniverseRuntime(u string) error {
	if !ValidUniverse(u) {
		return fmt.Errorf("unsupported universe %q", u)
	}
	apiBase, wsBase := UniverseBases(u)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg.Market.Universe = u
	m.cfg.Binance.APIBase = apiBase
	m.cfg.Binance.WSBase = wsBase
	m.cfg.UniverseType = u
	m.version++
	m.persistLocked()
	return nil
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
	if !ValidUniverse(c.Market.Universe) {
		return fmt.Errorf("unsupported universe %q", c.Market.Universe)
	}
	if c.Market.MaxQuoteVolume24h > 0 && c.Market.MinQuoteVolume24h > c.Market.MaxQuoteVolume24h {
		return fmt.Errorf("minQuoteVolume24h must be <= maxQuoteVolume24h")
	}
	// 扫描器窗口域校验（归一化后恒满足；直接构造 Config 校验时拦截越界请求）。
	if len(c.Scanner.ChangeWindowsSec) > 12 {
		return fmt.Errorf("scanner.changeWindowsSec at most 12 windows")
	}
	for _, w := range c.Scanner.ChangeWindowsSec {
		if w < scannerWindowMinSec || w > scannerWindowMaxSec {
			return fmt.Errorf("scanner.changeWindowsSec %d out of range [%d,%d]", w, scannerWindowMinSec, scannerWindowMaxSec)
		}
	}
	if c.Scanner.VolatilityWindowSec != 0 && (c.Scanner.VolatilityWindowSec < scannerWindowMinSec || c.Scanner.VolatilityWindowSec > scannerWindowMaxSec) {
		return fmt.Errorf("scanner.volatilityWindowSec out of range [%d,%d]", scannerWindowMinSec, scannerWindowMaxSec)
	}
	return nil
}

func (s StrategyConfig) Cooldown() time.Duration { return time.Duration(s.CooldownMin) * time.Minute }
