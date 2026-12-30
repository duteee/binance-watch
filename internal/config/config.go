package config

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"binance-trader/internal/network"
)

// Config 是全系统唯一的配置投影：文件 config.json 为基线，环境变量可覆盖。
// 交易凭据、渠道令牌与控制口令均不属于公开配置。
type Config struct {
	// Runtime permissions are supplied by the server, never by a configuration patch.
	Permissions func(accountID string) Permissions `json:"-"`
	AccountID   string                             `json:"-"`
	Server      struct {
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

type Permissions struct {
	Controlled  bool `json:"-"`
	AutoTrade   bool `json:"autoTrade"`
	Borrow      bool `json:"borrow"`
	OptionShort bool `json:"optionShort"`
	Leverage    bool `json:"leverage"`
	P2PAgent    bool `json:"p2pAgent"`
	P2PMerchant bool `json:"p2pMerchant"`
}

// Legacy access settings are defaults for deployments predating the settings UI.
// The server captures them once, before it restores the first account.
func LegacyControlToken() string { return strings.TrimSpace(os.Getenv("BT_CONTROL_TOKEN")) }

func LegacyPermissions() Permissions {
	on := func(name string) bool { return os.Getenv(name) == "1" }
	return Permissions{
		Controlled: LegacyControlToken() != "",
		AutoTrade:  on("BT_AUTO_TRADE"), Borrow: on("BT_ALLOW_BORROW"),
		OptionShort: on("BT_ALLOW_OPTION_SHORT"), Leverage: on("BT_ALLOW_LEVERAGE"),
		P2PAgent: on("BT_P2P_AGENT"), P2PMerchant: on("BT_P2P_AGENT") && on("BT_P2P_MERCHANT"),
	}
}

func (c Config) AccountPermissions(id string) Permissions {
	if c.Permissions != nil {
		return c.Permissions(id)
	}
	return LegacyPermissions()
}

// ScannerConfig 扫描器指标窗口与雷达高亮阈值：
// - ChangeWindowsSec/VolatilityWindowSec/VolumeSurgeWindowMin 控制市场快照与量比列计算；
// - Alert* 沿用历史字段名，实际检测窗口和开关由 Radar 指定，不触发交易。
type ScannerConfig struct {
	ChangeWindowsSec     []int             `json:"changeWindowsSec"`
	VolatilityWindowSec  int               `json:"volatilityWindowSec"`
	VolumeSurgeWindowMin int               `json:"volumeSurgeWindowMin"`
	AlertChange1mPct     float64           `json:"alertChange1mPct"`
	AlertDrop5mPct       float64           `json:"alertDrop5mPct"`
	AlertVolumeRatio     float64           `json:"alertVolumeRatio"`
	AlertSpreadPct       float64           `json:"alertSpreadPct"`
	Radar                RadarConfig       `json:"radar"`
	Subscriptions        BookSubscriptions `json:"subscriptions"`
	ShowChange24h        bool              `json:"showChange24h"`
}

const (
	scannerWindowMinSec = 10
	scannerWindowMaxSec = 86400 // 最长 24h（24h 窗口走交易所 ticker 数据，见 market 引擎）
)

// NormalizeScanner 归一化扫描器窗口与雷达参数：空回退默认 [60,300,900]/900/60，逐项钳位、升序去重。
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
	volMin := s.VolumeSurgeWindowMin
	if volMin <= 0 {
		volMin = 60
	}
	s.ChangeWindowsSec = windows
	s.VolatilityWindowSec = clamp(s.VolatilityWindowSec, 900)
	s.VolumeSurgeWindowMin = volMin
	if s.Radar == (RadarConfig{}) {
		s.Radar = s.legacyRadar()
	}
	if s.Subscriptions == (BookSubscriptions{}) {
		s.Subscriptions = DefaultBookSubscriptions()
	}
	return s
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
	Feed               string              `json:"feed"`
	ProxyURL           string              `json:"proxyUrl"`
	NoProxy            []string            `json:"noProxy,omitempty"`
	proxyEnv           network.Environment // 启动时采集，保存配置时不写回环境变量。
	Universe           string              `json:"universe"`
	MaxQuoteVolume24h  float64             `json:"maxQuoteVolume24h"`
	MinQuoteVolume24h  float64             `json:"minQuoteVolume24h"`
	MaxSymbols         int                 `json:"maxSymbols"`
	ExcludeStable      bool                `json:"excludeStable"`
	ExcludeSymbols     []string            `json:"excludeSymbols"` // 黑名单：币种代码或完整交易对，优先级最高
	IncludeSymbols     []string            `json:"includeSymbols"` // 白名单：非空时只监控名单内币种（绕过成交额粗筛与截断）
	RefreshIntervalSec int                 `json:"refreshIntervalSec"`
	WsCompression      bool                `json:"wsCompression"` // WS 协议层 permessage-deflate 压缩协商（默认开，省流量；服务端不接受时自动回退明文）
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
	MaxGrossPct        float64 `json:"maxGrossPct"`
	MaxDrawdownPct     float64 `json:"maxDrawdownPct"`
	CapitalUSDT        float64 `json:"capitalUsdt"`
	MaxOrderUSDT       float64 `json:"maxOrderUsdt"`
	MaxOpenPositions   int     `json:"maxOpenPositions"`
	DailyLossLimitUSDT float64 `json:"dailyLossLimitUsdt"`
	DailyLossLimitPct  float64 `json:"dailyLossLimitPct"` // 日内最大回撤比例%（0 = 关闭）
	MaxSpreadPct       float64 `json:"maxSpreadPct"`      // 异常插针/盘口价差保护上限%（0 = 关闭）
	TakeProfitPct      float64 `json:"takeProfitPct"`
	StopLossPct        float64 `json:"stopLossPct"`
	TrailingStopPct    float64 `json:"trailingStopPct"`
}

type ExecutionConfig struct {
	Mode           string `json:"mode"`
	OrderType      string `json:"orderType"`
	MaxSlippageBps int    `json:"maxSlippageBps"` // LIMIT_IOC 模式下允许的最大滑点基点（100 bps = 1%）
}

type BinanceConfig struct {
	PortfolioMargin   bool   `json:"portfolioMargin,omitempty"`
	MultiMarket       bool   `json:"multiMarket,omitempty"`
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
	authorize               func(*Config)
	mu                      sync.RWMutex
	cfg                     Config
	file                    Config // 不含环境变量和运行时派生字段
	version                 int
	path                    string
	apiOverride, wsOverride string // 启动时固定，不随热更新落盘
}

func Default() Config {
	var c Config
	c.Server.Addr = ":8080"
	c.Market = MarketConfig{Feed: "binance", Universe: "spot", MaxQuoteVolume24h: 5000000, MinQuoteVolume24h: 200000, MaxSymbols: 120, ExcludeStable: true, RefreshIntervalSec: 300, WsCompression: true}
	c.Strategy = StrategyConfig{Enabled: true, PriceChange1mPct: 3.0, PriceDrop5mPct: 4.0, VolumeSurgeRatio: 5.0, VolumeSurgeWindowMin: 60, SpreadExpandPct: 1.5, CooldownMin: 10}
	c.Risk = RiskConfig{CapitalUSDT: 100000, MaxOrderUSDT: 2000, MaxOpenPositions: 5, DailyLossLimitUSDT: 3000, TakeProfitPct: 8, StopLossPct: 4, TrailingStopPct: 3}
	c.Execution = ExecutionConfig{Mode: "live", OrderType: "MARKET"}
	c.Binance = BinanceConfig{LiveTrading: false, APIKeyEnv: "BINANCE_API_KEY", APISecretEnv: "BINANCE_API_SECRET", WeightLimitPerMin: 1200, APIBase: "https://data-api.binance.vision", WSBase: "wss://data-stream.binance.vision"}
	c.Scanner = ScannerConfig{
		ChangeWindowsSec:     []int{60, 300, 900},
		VolatilityWindowSec:  900,
		VolumeSurgeWindowMin: 60,
		AlertChange1mPct:     3.0,
		AlertDrop5mPct:       4.0,
		AlertVolumeRatio:     5.0,
		AlertSpreadPct:       1.5,
		ShowChange24h:        true,
	}
	c.Scanner.Radar = c.Scanner.legacyRadar()
	c.Scanner.Subscriptions = DefaultBookSubscriptions()
	return c
}

// Load 以 Default 为底合并配置文件，再以环境变量覆盖，最后归一化 Feed=binance。
func Load(path string) (*Manager, error) {
	cfg := Default()
	if path != "" {
		if b, err := os.ReadFile(path); err == nil {
			var raw map[string]json.RawMessage
			_ = json.Unmarshal(b, &raw)
			if err := json.Unmarshal(b, &cfg); err != nil {
				return nil, fmt.Errorf("parse %s: %w", path, err)
			}
			// 兼容旧配置：若原 config.json 尚未把扫描器雷达阈值迁入 scanner 段，则从 strategy 段继承一次
			var rawScan map[string]json.RawMessage
			if scRaw, ok := raw["scanner"]; ok {
				_ = json.Unmarshal(scRaw, &rawScan)
			}
			if rawScan["volumeSurgeWindowMin"] == nil && cfg.Strategy.VolumeSurgeWindowMin > 0 {
				cfg.Scanner.VolumeSurgeWindowMin = cfg.Strategy.VolumeSurgeWindowMin
			}
			if rawScan["alertChange1mPct"] == nil && cfg.Strategy.PriceChange1mPct >= 0 {
				cfg.Scanner.AlertChange1mPct = cfg.Strategy.PriceChange1mPct
			}
			if rawScan["alertDrop5mPct"] == nil && cfg.Strategy.PriceDrop5mPct >= 0 {
				cfg.Scanner.AlertDrop5mPct = cfg.Strategy.PriceDrop5mPct
			}
			if rawScan["alertVolumeRatio"] == nil && cfg.Strategy.VolumeSurgeRatio >= 0 {
				cfg.Scanner.AlertVolumeRatio = cfg.Strategy.VolumeSurgeRatio
			}
			if rawScan["alertSpreadPct"] == nil && cfg.Strategy.SpreadExpandPct >= 0 {
				cfg.Scanner.AlertSpreadPct = cfg.Strategy.SpreadExpandPct
			}
			// 先按旧阈值推导缺省开关，再合并文件中明确指定的 false、0 和自定义窗口。
			cfg.Scanner.Radar = cfg.Scanner.legacyRadar()
			if radar := rawScan["radar"]; radar != nil {
				if err := json.Unmarshal(radar, &cfg.Scanner.Radar); err != nil {
					return nil, fmt.Errorf("parse %s scanner.radar: %w", path, err)
				}
				if err := cfg.Scanner.ValidateRadar(); err != nil {
					return nil, fmt.Errorf("invalid configuration: %w", err)
				}
			}
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	cfg.Market.Feed = "binance" // 行情恒为真实币安，旧配置里的 feed 值统一归一
	cfg.Scanner = NormalizeScanner(cfg.Scanner)
	cfg.FeedMode, cfg.UniverseType = "", ""
	m := &Manager{file: cfg, path: path, apiOverride: os.Getenv("BT_API_BASE"), wsOverride: os.Getenv("BT_WS_BASE")}
	applyEnv(&cfg)
	m.setRuntimeEndpoints(&cfg)
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid configuration: %w", err)
	}
	m.cfg = cfg
	return m, nil
}

func applyEnv(c *Config) {
	c.Market.proxyEnv = network.ReadEnvironment()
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
}

// Runtime REST and WS overrides are independent. Switching a market changes
// only the default endpoint of each transport without an explicit override.
func (m *Manager) setRuntimeEndpoints(c *Config) {
	api, ws := UniverseBases(c.Market.Universe)
	c.Binance.APIBase = cmp.Or(m.apiOverride, api)
	c.Binance.WSBase = cmp.Or(m.wsOverride, ws)
}

// Get 返回配置副本；切片字段单独克隆，避免调用方拿到与内部共享底层数组后
// 原地修改污染现行配置（或与并发 Update 的赋值竞态）。
func (m *Manager) Get() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	c := m.cfg.clone()
	if m.authorize != nil {
		m.authorize(&c)
	}
	return c
}

// BindPermissions installs a runtime-only authorization source at startup.
func (m *Manager) BindPermissions(apply func(*Config)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.authorize = apply
}

func (c Config) clone() Config {
	c.Market.NoProxy = slices.Clone(c.Market.NoProxy)
	c.Market.ExcludeSymbols = slices.Clone(c.Market.ExcludeSymbols)
	c.Market.IncludeSymbols = slices.Clone(c.Market.IncludeSymbols)
	c.Scanner.ChangeWindowsSec = slices.Clone(c.Scanner.ChangeWindowsSec)
	return c
}
func (m *Manager) Version() int { m.mu.RLock(); defer m.mu.RUnlock(); return m.version }

// commitLocked 先校验生效配置，文件替换成功后才发布配置与版本。
func (m *Manager) commitLocked(next, file Config) error {
	if err := next.Validate(); err != nil {
		return err
	}
	if err := m.persistLocked(file); err != nil {
		return err
	}
	m.cfg, m.file = next, file
	m.version++
	return nil
}

func (m *Manager) persistLocked(file Config) error {
	if m.path == "" {
		return nil
	}
	b, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.path + ".tmp"
	if err = os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, m.path)
}

func (m *MarketConfig) applyFilters(patch MarketConfig) {
	m.MaxQuoteVolume24h = patch.MaxQuoteVolume24h
	m.MinQuoteVolume24h = patch.MinQuoteVolume24h
	m.MaxSymbols = patch.MaxSymbols
	m.ExcludeStable = patch.ExcludeStable
	m.ExcludeSymbols = slices.Clone(patch.ExcludeSymbols)
	m.IncludeSymbols = slices.Clone(patch.IncludeSymbols)
}

// FeedSettingsChanged 比较可热改的筛选与历史回填参数。nil 和空名单等价。
// 雷达直接使用引擎内的数据，修改规则无需重新发现或回填。
func (c Config) FeedSettingsChanged(patch Config) bool {
	a, b := c.Market, patch.Market
	x, y := c.Scanner, patch.Scanner
	return a.MaxQuoteVolume24h != b.MaxQuoteVolume24h || a.MinQuoteVolume24h != b.MinQuoteVolume24h ||
		a.MaxSymbols != b.MaxSymbols || a.ExcludeStable != b.ExcludeStable ||
		!slices.Equal(a.ExcludeSymbols, b.ExcludeSymbols) || !slices.Equal(a.IncludeSymbols, b.IncludeSymbols) ||
		!slices.Equal(x.ChangeWindowsSec, y.ChangeWindowsSec) || x.VolatilityWindowSec != y.VolatilityWindowSec ||
		x.VolumeSurgeWindowMin != y.VolumeSurgeWindowMin || x.ShowChange24h != y.ShowChange24h
}

// Update 合并可热更新字段（风控/池过滤/扫描器/执行模式）；服务器地址与 Binance 段
// （基址/密钥环境变量名/实盘开关）保持现行值，禁止经 HTTP 修改。校验通过后回写配置文件并递增版本号。
func (m *Manager) Update(patch Config) (Config, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.cfg
	next.Risk = patch.Risk
	next.Market.applyFilters(patch.Market)
	next.Scanner = NormalizeScanner(patch.Scanner)
	next.Execution = patch.Execution
	// 热更新表单会回显生效的 mode。只有显式切换模式时才改写文件中的值。
	file := m.file
	file.Risk, file.Scanner, file.Execution = next.Risk, next.Scanner, next.Execution
	if next.Execution.Mode == m.cfg.Execution.Mode {
		file.Execution.Mode = m.file.Execution.Mode
	}
	file.Market.applyFilters(next.Market)
	err := m.commitLocked(next, file)
	return m.cfg.clone(), err
}

func (m *Manager) SetRuntime(feedMode string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg.FeedMode = feedMode
	m.cfg.UniverseType = m.cfg.Market.Universe
}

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
	m.mu.Lock()
	defer m.mu.Unlock()
	next, file := m.cfg, m.file
	file.Market.Universe = u
	file.Binance.APIBase, file.Binance.WSBase = UniverseBases(u)
	next.Market.Universe, next.UniverseType = u, u
	m.setRuntimeEndpoints(&next)
	return m.commitLocked(next, file)
}

func (c Config) Validate() error {
	if c.Binance.PortfolioMargin && (c.Execution.Mode == "demo" || c.Execution.Mode == "live" && !c.Binance.MultiMarket) {
		return fmt.Errorf("组合保证金仅适用于本地模拟或多市场实盘")
	}
	if err := c.Network().Validate(c.Binance.LiveTrading); err != nil {
		return err
	}
	if c.Risk.CapitalUSDT <= 0 {
		return fmt.Errorf("capitalUsdt must be > 0")
	}
	if c.Risk.MaxOrderUSDT <= 0 {
		return fmt.Errorf("maxOrderUsdt must be > 0")
	}
	if c.Risk.MaxOpenPositions <= 0 {
		return fmt.Errorf("maxOpenPositions must be > 0")
	}
	if c.Risk.DailyLossLimitUSDT < 0 || c.Risk.DailyLossLimitPct < 0 || c.Risk.MaxSpreadPct < 0 || c.Risk.TakeProfitPct < 0 || c.Risk.StopLossPct < 0 || c.Risk.TrailingStopPct < 0 {
		return fmt.Errorf("risk thresholds must be >= 0")
	}
	if c.Risk.MaxGrossPct < 0 || c.Risk.MaxGrossPct > 100 || c.Risk.MaxDrawdownPct < 0 || c.Risk.MaxDrawdownPct > 100 {
		return fmt.Errorf("组合敞口和回撤上限须在 0 到 100 之间")
	}
	if c.Risk.DailyLossLimitPct > 100 {
		return fmt.Errorf("dailyLossLimitPct must be <= 100")
	}
	if c.Scanner.VolumeSurgeWindowMin < 0 {
		return fmt.Errorf("scanner.volumeSurgeWindowMin must be >= 0")
	}
	if err := c.Scanner.Subscriptions.Validate(); err != nil {
		return err
	}
	if err := c.Scanner.ValidateRadar(); err != nil {
		return err
	}
	if err := c.Execution.Validate(); err != nil {
		return err
	}
	if !ValidUniverse(c.Market.Universe) {
		return fmt.Errorf("unsupported universe %q", c.Market.Universe)
	}
	if c.Market.MaxQuoteVolume24h < 0 || c.Market.MinQuoteVolume24h < 0 || c.Market.MaxSymbols < 0 {
		return fmt.Errorf("行情池成交额与数量限制不能为负数")
	}
	if c.Market.MaxQuoteVolume24h > 0 && c.Market.MinQuoteVolume24h > c.Market.MaxQuoteVolume24h {
		return fmt.Errorf("minQuoteVolume24h must be <= maxQuoteVolume24h")
	}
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

func (e ExecutionConfig) Validate() error {
	switch e.Mode {
	case "", "live", "off", "paper", "demo":
	default:
		return fmt.Errorf("unsupported execution.mode %q (off|paper|demo|live)", e.Mode)
	}
	if e.OrderType != "" && e.OrderType != "MARKET" && e.OrderType != "LIMIT_IOC" {
		return fmt.Errorf("unsupported execution.orderType %q (MARKET|LIMIT_IOC)", e.OrderType)
	}
	if e.OrderType == "LIMIT_IOC" && e.MaxSlippageBps <= 0 {
		return fmt.Errorf("LIMIT_IOC 必须指定正的滑点基点")
	}
	if e.MaxSlippageBps < 0 || e.MaxSlippageBps > 1000 {
		return fmt.Errorf("execution.maxSlippageBps must be in [0,1000]")
	}
	return nil
}

func (s StrategyConfig) Cooldown() time.Duration { return time.Duration(s.CooldownMin) * time.Minute }

// NewOffline avoids production configuration files and environment overrides.
func NewOffline() *Manager {
	c := Default()
	c.Market.Feed = "offline"
	c.Market.Universe = "futures"
	c.Execution.Mode = "off"
	c.Binance.LiveTrading = false
	return &Manager{cfg: c, file: c}
}
