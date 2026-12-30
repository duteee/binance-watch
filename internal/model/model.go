package model

import (
	"errors"
	"maps"
	"slices"
	"time"
)

// SymbolMeta 交易对元数据（来自 exchangeInfo + 24h ticker）。
type SymbolMeta struct {
	HasQuoteVolume24h bool     `json:"-"`
	HasChange24h      bool     `json:"-"`
	ExitOnly          bool     `json:"exitOnly,omitempty"` // 保留行情以便核账与退出，禁止新增风险
	ContractType      string   `json:"contractType,omitempty"`
	Symbol            string   `json:"symbol"`
	BaseAsset         string   `json:"baseAsset"`
	QuoteAsset        string   `json:"quoteAsset"`
	Permissions       []string `json:"permissions,omitempty"`
	Status            string   `json:"status"`
	TickSize          float64  `json:"tickSize"`
	StepSize          float64  `json:"stepSize"`
	MinNotional       float64  `json:"minNotional"`
	QuoteVolume24h    float64  `json:"quoteVolume24h"`
	PriceChange24h    float64  `json:"priceChange24hPct"`
	LastPrice         float64  `json:"lastPrice"`
}

// Point 滑动窗口采样点。
type Point struct {
	TS    time.Time `json:"ts"`
	Price float64   `json:"price"`
	Vol   float64   `json:"vol"`
	// 期权断流兜底的最新成交价可供持仓估值，不能充当实时盘口中间价。
	OptionLastPrice bool `json:"-"`
}

// Tick 一次行情推送。
type Tick struct {
	OptionLastPrice bool
	Symbol          string
	Price           float64
	Bid             float64
	Ask             float64
	VolDelta        float64
	TS              time.Time
}

// WindowChange 一个可配置窗口的涨跌幅（窗口由 config.scanner.changeWindowsSec 定义）。
type WindowChange struct {
	WindowSec   int     `json:"windowSec"`
	Pct         float64 `json:"pct"`
	Unavailable bool    `json:"unavailable,omitempty"` // 展示时区分未取得基准价和真实零涨跌
}

// Snapshot 扫描器一行。
type Snapshot struct {
	// 零价差与缺少有效盘口的语义不同，策略与终端都需要区分。
	HasSpread               bool           `json:"hasSpread"`
	BookSource              string         `json:"bookSource,omitempty"`
	BookAt                  int64          `json:"bookAt,omitempty"`
	HasQuoteVolume24h       bool           `json:"hasQuoteVolume24h"`
	HasChange24h            bool           `json:"hasChange24h"`
	ExitOnly                bool           `json:"exitOnly,omitempty"`
	ContractType            string         `json:"-"`
	Symbol                  string         `json:"symbol"`
	Price                   float64        `json:"price"`
	Changes                 []WindowChange `json:"changes,omitempty"` // 可配置窗口涨跌幅（新口径，前端动态列）
	Change1mPct             float64        `json:"change1mPct"`       // 旧固定字段：窗口含 60s 时镜像同步，兼容旧消费方
	Change5mPct             float64        `json:"change5mPct"`
	Change15mPct            float64        `json:"change15mPct"`
	Change24hPct            float64        `json:"change24hPct"`
	Volume1m                float64        `json:"volume1m"`
	VolumeRatio             float64        `json:"volumeRatio"`
	SpreadPct               float64        `json:"spreadPct"`
	QuoteVolume24h          float64        `json:"quoteVolume24h"`
	VolatilityPct           float64        `json:"volatilityPct"`
	VolatilityWindowSec     int            `json:"volatilityWindowSec,omitempty"`  // 本快照实际使用的波动率窗口（秒）
	VolatilityIncomplete    bool           `json:"volatilityIncomplete,omitempty"` // 历史未覆盖窗口，保留原计算值供兼容使用
	VolatilityGapped        bool           `json:"volatilityGapped,omitempty"`     // 长窗首尾已覆盖，中间缺少分钟线，振幅仅供参考
	InCooldown              bool           `json:"inCooldown"`
	CooldownRemain          int64          `json:"cooldownRemainSec"`
	TickSize                float64        `json:"tickSize"` // 交易所最小价格变动（前端按其精度展示价格）
	HasPosition             bool           `json:"hasPosition"`
	SignalType              string         `json:"signalType,omitempty"`
	Radar                   *RadarReading  `json:"radar,omitempty"`
	VolumeAlert             bool           `json:"volumeAlert,omitempty"`
	OptionVolumeStatus      string         `json:"optionVolumeStatus,omitempty"`
	OptionRadarVolumeStatus string         `json:"optionRadarVolumeStatus,omitempty"`
	TS                      time.Time      `json:"ts"`
}

// RadarHit 保存命中时的实测值和规则参数，历史回看不依赖当前配置。
// 急跌按正的跌幅记录。量价齐升的窗口指涨幅周期，量比分子固定为近一分钟量。
type RadarHit struct {
	Rule        string  `json:"rule"`
	Value       float64 `json:"value"`
	Threshold   float64 `json:"threshold"`
	WindowSec   int     `json:"windowSec,omitempty"`
	BaselineMin int     `json:"baselineMin,omitempty"`
	RisePct     float64 `json:"risePct,omitempty"`
	MinRisePct  float64 `json:"minRisePct,omitempty"`
	CooldownSec int     `json:"cooldownSec"`
}

// RadarReading 的 Hits 与 Tags 按序对应。旧记录仅有标签，1m/5m 指标始终保留原口径。
type RadarReading struct {
	BookSource     string     `json:"bookSource,omitempty"`
	ReferencePrice float64    `json:"referencePrice,omitempty"` // 比价格采样更早到达的盘口中间价，仅用于解释异动
	Tags           []string   `json:"tags"`
	Hits           []RadarHit `json:"hits,omitempty"`
	Change1mPct    float64    `json:"change1mPct"`
	Change5mPct    float64    `json:"change5mPct"`
	VolumeRatio    float64    `json:"volumeRatio"`
	SpreadPct      float64    `json:"spreadPct"`
	TS             time.Time  `json:"ts"`
}

// RadarEvent 只用于回看异动，不能进入交易信号队列。
type RadarEvent struct {
	RadarReading
	Universe string  `json:"universe"`
	Symbol   string  `json:"symbol"`
	Price    float64 `json:"price"`
	TickSize float64 `json:"tickSize"`
}

// MinuteHistoryLimit is the number of source minutes available for live resampling.
const MinuteHistoryLimit = 1500

type Candle struct {
	FromTicks   bool    `json:"-"` // 本地 ticker 采样桶，成交量并非交易所完整 K 线成交量。
	QuoteVolume float64 `json:"quoteVolume,omitempty"`
	TS          int64   `json:"ts"`
	Open        float64 `json:"open"`
	High        float64 `json:"high"`
	Low         float64 `json:"low"`
	Close       float64 `json:"close"`
	Vol         float64 `json:"volume"`
}

type SignalType string

const (
	SignalPriceSurge    SignalType = "价格急涨"
	SignalPriceCrash    SignalType = "价格急跌"
	SignalVolumeSurge   SignalType = "量价齐升"
	SignalSpreadBlowout SignalType = "盘口异动"
	SignalManual        SignalType = "手动触发"
)

const EventEntryTTL = 5 * time.Second

type Signal struct {
	// Only unsent entries have a deadline. Reconciliation of orders already
	// sent must be independent of the age of the originating event.
	EntryDeadlineMS int64                `json:"-"`
	Publication     *ActivityPublication `json:"-"`
	JournalMode     string               `json:"-"`

	AddEntryID      string             `json:"addEntryId,omitempty"`
	AddEntryTS      time.Time          `json:"addEntryTs,omitzero"`
	AddStep         int                `json:"addStep,omitempty"`
	Universe        string             `json:"universe,omitempty"`
	ExitPolicy      []byte             `json:"exitPolicy,omitempty"`
	ID              int64              `json:"id"`
	Symbol          string             `json:"symbol"`
	Type            SignalType         `json:"type"`
	Side            string             `json:"side"`
	StrategyID      string             `json:"strategyId,omitempty"`
	StrategyName    string             `json:"strategyName,omitempty"`
	StrategyVersion int                `json:"strategyVersion,omitempty"`
	SwitchRevision  int64              `json:"switchRevision,omitempty"`
	RuleID          string             `json:"ruleId,omitempty"`
	Price           float64            `json:"price"`
	Reason          string             `json:"reason"`
	Change1m        float64            `json:"change1mPct"`
	Change5m        float64            `json:"change5mPct"`
	VolRatio        float64            `json:"volumeRatio"`
	SpreadPct       float64            `json:"spreadPct"`
	Metrics         map[string]float64 `json:"metrics,omitempty"`
	TS              time.Time          `json:"ts"`
}

// IsAdd treats even an incomplete binding as a scale-in. It must never
// become a fresh entry after the original position closes.
func (s Signal) IsAdd() bool {
	return s.AddStep != 0 || s.AddEntryID != "" || !s.AddEntryTS.IsZero()
}

// MatchesScaleIn binds each report to the original position. The first fill
// consumes a step even if the remainder is subsequently cancelled.
func (s Signal) MatchesScaleIn(p *Position, filled bool) bool {
	if p == nil || s.AddEntryID == "" || s.AddEntryTS.IsZero() || s.AddEntryID != p.EntryClientID ||
		!s.AddEntryTS.Equal(p.EntryTS) || s.Universe != p.Universe || s.Symbol != p.Symbol || s.Side != p.Side ||
		s.StrategyID == "" || s.StrategyID != p.StrategyID || s.StrategyVersion <= 0 || s.StrategyVersion != p.StrategyVersion ||
		s.AddStep <= 0 || s.AddStep > 8 || p.Reduced || len(p.ScaleOutSteps) != 0 {
		return false
	}
	for i, step := range p.ScaleInSteps {
		if step != i+1 {
			return false
		}
	}
	if filled {
		return len(p.ScaleInSteps) == s.AddStep
	}
	return len(p.ScaleInSteps) == s.AddStep-1
}

func (s Signal) CheckEntryTime(now time.Time) error {
	if s.EntryDeadlineMS > 0 && now.UnixMilli() > s.EntryDeadlineMS {
		return errors.New("策略事件已过期，跳过开仓")
	}
	return nil
}

type Order struct {
	BaseFeeQty float64   `json:"baseFeeQty,omitempty"`
	Universe   string    `json:"universe,omitempty"`
	ClientID   string    `json:"clientOrderId,omitempty"`
	ExchangeID int64     `json:"exchangeOrderId,omitempty"`
	ID         int64     `json:"id"`
	Symbol     string    `json:"symbol"`
	Side       string    `json:"side"`
	Type       string    `json:"type"`
	Qty        float64   `json:"qty"`
	Price      float64   `json:"price"`
	FilledQty  float64   `json:"filledQty"`
	FilledPx   float64   `json:"filledPrice"`
	Status     string    `json:"status"`
	Mode       string    `json:"mode"`
	Reason     string    `json:"reason,omitempty"`
	Err        string    `json:"error,omitempty"`
	TS         time.Time `json:"ts"`
	UpdateTS   time.Time `json:"updateTs"`

	// Only the order journal receives these facts. Keep runtime snapshots,
	// public JSON and the comparability of Order unchanged.
	JournalActivities *[]Activity `json:"-"`
}

// SettledFill is an internal, post-commit observation. The order carries
// cumulative quantity, Price is the incremental execution price and the
// position snapshot belongs to that same ledger update.
type SettledFill struct {
	Order           Order
	Price           float64
	PositionQty     float64
	PositionChanged bool
}

// StrategyClose is an internal ledger fact, never a market input. The original
// position identifies its rule and frozen strategy even after the book is flat.
type StrategyClose struct {
	Position Position
	At       time.Time
}

type Position struct {
	InitialQty      float64            `json:"initialQty,omitempty"`
	InitialPrice    float64            `json:"initialPrice,omitempty"`
	InitialNotional float64            `json:"initialNotional,omitempty"`
	ScaleInSteps    []int              `json:"scaleInSteps,omitempty"`
	Reduced         bool               `json:"reduced,omitempty"`
	ExposureUSDT    float64            `json:"exposureUsdt,omitempty"`
	MarginMode      string             `json:"marginMode,omitempty"`
	Leverage        int                `json:"leverage,omitempty"`
	ScaleOutSteps   []int              `json:"scaleOutSteps,omitempty"` // 已有成交的分批止盈档位，从 1 开始
	Universe        string             `json:"universe,omitempty"`
	Protection      string             `json:"protection,omitempty"`
	EntryClientID   string             `json:"entryClientId,omitempty"`
	ExitPolicy      []byte             `json:"exitPolicy,omitempty"`
	Symbol          string             `json:"symbol"`
	Side            string             `json:"side"`
	StrategyID      string             `json:"strategyId,omitempty"`
	StrategyName    string             `json:"strategyName,omitempty"`
	StrategyVersion int                `json:"strategyVersion,omitempty"`
	RuleID          string             `json:"ruleId,omitempty"`
	Qty             float64            `json:"qty"`
	EntryPrice      float64            `json:"entryPrice"`
	CurrentPrice    float64            `json:"currentPrice"`
	HighestPrice    float64            `json:"highestPrice"`
	LowestPrice     float64            `json:"lowestPrice"`
	ObservedHigh    float64            `json:"observedHigh,omitempty"` // 复盘采样独立于移动止损峰谷，不用入场价初始化
	ObservedLow     float64            `json:"observedLow,omitempty"`
	TPPrice         float64            `json:"takeProfitPrice"`
	SLPrice         float64            `json:"stopLossPrice"`
	TickSize        float64            `json:"tickSize,omitempty"` // 交易所价格步长，供挂止盈止损单与重启恢复规整精度
	UnrealizedPct   float64            `json:"unrealizedPnlPct"`
	UnrealizedPnL   float64            `json:"unrealizedPnlUsdt"`
	SignalType      string             `json:"signalType,omitempty"`
	EntryReason     string             `json:"entryReason,omitempty"`
	EntryMetrics    map[string]float64 `json:"entryMetrics,omitempty"`
	EntryTS         time.Time          `json:"entryTs"`
}

// MatchesFrozenStrategy checks the exit policy of an existing holding.
// Legacy ledgers may omit either version. Never use this for entry admission.
func (p Position) MatchesFrozenStrategy(id string, version int) bool {
	return id != "" && id == p.StrategyID &&
		(version == 0 || p.StrategyVersion == 0 || version == p.StrategyVersion)
}

// Clone isolates the frozen policy, risk budget and executed steps from readers.
func (p Position) Clone() Position {
	p.ExitPolicy = slices.Clone(p.ExitPolicy)
	p.EntryMetrics = maps.Clone(p.EntryMetrics)
	p.ScaleInSteps = slices.Clone(p.ScaleInSteps)
	p.ScaleOutSteps = slices.Clone(p.ScaleOutSteps)
	return p
}

// HealthLevels 描述后台观测到的提示，实际准入由交易管理器独立校验。
type HealthLevels struct {
	Tick      string `json:"tick"`
	Weight    string `json:"weight"`
	Positions string `json:"positions"`
	DailyLoss string `json:"dailyLoss"`
}

type Status struct {
	RiskCause        string       `json:"-"` // 后端监控使用的固定分类，不含账户或交易所错误原文
	AccountID        string       `json:"accountId,omitempty"`
	AccountName      string       `json:"accountName,omitempty"`
	AccountRevision  string       `json:"accountRevision,omitempty"`
	Health           HealthLevels `json:"health"`
	MaxOpenPositions int          `json:"maxOpenPositions"`
	BudgetWarning    string       `json:"budgetWarning,omitempty"`
	MultiMarket      bool         `json:"multiMarket,omitempty"`
	PairMode         string       `json:"pairMode,omitempty"`
	BalanceSource    string       `json:"balanceSource"`
	Running          bool         `json:"running"`
	Halted           bool         `json:"halted"`
	ManuallyPaused   bool         `json:"manuallyPaused"`
	EmergencyHalted  bool         `json:"emergencyHalted"`
	FeedMode         string       `json:"feedMode"`
	FeedStatus       string       `json:"feedStatus"`
	LastTickAgeMs    int64        `json:"lastTickAgeMs"`
	WeightPerMin     int          `json:"weightPerMin"`
	WeightLimit      int          `json:"weightLimitPerMin"`
	BalanceUSDT      float64      `json:"balanceUsdt"`
	EquityUSDT       float64      `json:"equityUsdt"`
	DailyPnL         float64      `json:"dailyPnlUsdt"`
	DailyLossLimit   float64      `json:"dailyLossLimitUsdt"`
	OpenPositions    int          `json:"openPositions"`
	ActiveStrategies int          `json:"activeStrategies"`
	Monitored        int          `json:"monitoredSymbols"`
	Universe         string       `json:"universe"`
	ExecMode         string       `json:"execMode"`
	ConfigVersion    int          `json:"configVersion"`
	TS               time.Time    `json:"ts"`
}

// FeeRecord 单个持仓尚未结算的开仓手续费记录（分批平仓按数量比例分摊）。
type FeeRecord struct {
	Amount float64 `json:"amount"`
	Qty    float64 `json:"qty"`
}

// ExchangePosition 交易所 REST 对账返回的真实持仓（合约持仓或现货非零余额）。
type ExchangePosition struct {
	Symbol     string  `json:"symbol"`
	Side       string  `json:"side"` // LONG | SHORT | SPOT
	Qty        float64 `json:"qty"`
	EntryPrice float64 `json:"entryPrice"`
}

// RuntimeState 交易运行态快照（持仓、账本余额/当日盈亏、熔断开关），用于进程重启后恢复风控与持仓管辖。
// OrderIntent is persisted before submission and held until terminal settlement.
type OrderIntent struct {
	LimitPrice   float64   `json:"limitPrice,omitempty"`
	StepSize     float64   `json:"stepSize,omitempty"`
	ScaleOutStep int       `json:"scaleOutStep,omitempty"` // 0 表示未指定档位，兼容历史委托
	ClientID     string    `json:"clientOrderId"`
	Symbol       string    `json:"symbol"`
	Side         string    `json:"side"`
	Universe     string    `json:"universe"`
	Mode         string    `json:"mode"`
	Kind         string    `json:"kind"`
	Qty          float64   `json:"qty"`
	RefPrice     float64   `json:"refPrice"`
	TickSize     float64   `json:"tickSize"`
	OrderType    string    `json:"orderType"`
	Reason       string    `json:"reason"`
	Signal       Signal    `json:"signal"`
	TS           time.Time `json:"ts"`
}
type SpotResidual struct {
	Qty  float64 `json:"qty"`
	Cost float64 `json:"costUsdt"`
}

type RuntimeState struct {
	SpotDust        map[string]SpotResidual `json:"spotDust,omitempty"`
	AccountKey      string                  `json:"accountKey,omitempty"`
	AccountStart    float64                 `json:"accountStart,omitempty"`
	AccountPeak     float64                 `json:"accountPeak,omitempty"`
	Imported        map[string]bool         `json:"imported,omitempty"`
	DayStart        float64                 `json:"dayStartEquity,omitempty"`
	Peak            float64                 `json:"peakEquity,omitempty"`
	Locks           map[string]string       `json:"locks,omitempty"`
	Pending         map[string]OrderIntent  `json:"pending,omitempty"`
	AccountUniverse string                  `json:"accountUniverse,omitempty"`

	Cash          float64              `json:"cash"`
	RealizedToday float64              `json:"realizedToday"`
	RealizedDay   string               `json:"realizedDay"`
	Halted        bool                 `json:"halted"`
	Fees          map[string]FeeRecord `json:"fees,omitempty"`
	Positions     []Position           `json:"positions,omitempty"`
	UpdatedAt     time.Time            `json:"updatedAt"`
}

// ActiveTarget 策略活跃目标池中的单条标的投影（满足异动激活 / 观察待确认 / 持仓中）。
type ActiveTarget struct {
	StrategyID       string    `json:"strategyId"`
	StrategyName     string    `json:"strategyName"`
	Timeframe        string    `json:"timeframe"`
	Symbol           string    `json:"symbol"`
	Phase            string    `json:"phase"` // ACTIVE | ARMED | IN_POSITION
	ActivatedAt      time.Time `json:"activatedAt"`
	ExpiresAt        time.Time `json:"expiresAt"`
	RemainBars       int       `json:"remainBars"`
	PermanentActive  bool      `json:"permanentActive,omitempty"`
	FirstFilled      bool      `json:"firstFilled,omitempty"`
	WorkflowState    string    `json:"workflowState,omitempty"`
	TriggerPrice     float64   `json:"triggerPrice"`
	CurrentPrice     float64   `json:"currentPrice"`
	ChangeFromActPct float64   `json:"changeFromActPct"`
	PositionSide     string    `json:"positionSide,omitempty"`
	PositionPnLPct   float64   `json:"positionPnlPct,omitempty"`
	Reason           string    `json:"reason,omitempty"`
}

// TradeRecord 已平仓复盘台账：完整关联一次开仓→平仓闭环（MFE/MAE、净盈亏、持仓时长与指标上下文）。
type TradeRecord struct {
	Publication *ActivityPublication `json:"-"`

	EntryNotionalUSDT float64            `json:"entryNotionalUsdt,omitempty"`
	Universe          string             `json:"universe,omitempty"`
	ID                int64              `json:"id"`
	Symbol            string             `json:"symbol"`
	Side              string             `json:"side"` // LONG | SHORT
	StrategyID        string             `json:"strategyId,omitempty"`
	StrategyName      string             `json:"strategyName,omitempty"`
	StrategyVersion   int                `json:"strategyVersion,omitempty"`
	RuleID            string             `json:"ruleId,omitempty"`
	Qty               float64            `json:"qty"`
	EntryPrice        float64            `json:"entryPrice"`
	ExitPrice         float64            `json:"exitPrice"`
	EntryTS           time.Time          `json:"entryTs"`
	ExitTS            time.Time          `json:"exitTs"`
	HoldSec           int64              `json:"holdSec"`
	GrossPnL          float64            `json:"grossPnlUsdt"`
	Fees              float64            `json:"feesUsdt"`
	NetPnL            float64            `json:"netPnlUsdt"`
	PnLPct            float64            `json:"pnlPct"`
	MfePct            float64            `json:"mfePct"`
	MaePct            float64            `json:"maePct"`
	ExcursionSource   string             `json:"excursionSource,omitempty"`
	EntryReason       string             `json:"entryReason,omitempty"`
	ExitReason        string             `json:"exitReason,omitempty"`
	Mode              string             `json:"mode"`
	EntryMetrics      map[string]float64 `json:"entryMetrics,omitempty"`
	ExitMetrics       map[string]float64 `json:"exitMetrics,omitempty"`
}

// AuditEvent 全链路决策留痕事件（激活/观察/入场/风控拒单/反手/分批/退出/对账），供事后逐笔复盘。
type AuditEvent struct {
	Publication       *ActivityPublication `json:"-"`
	JournalMode       string               `json:"-"`
	JournalActivities *[]Activity          `json:"-"`
	// ObservationKey identifies a strategy bar and stage across runner restarts.
	// It is projected into the private delivery key, not the public audit fields.
	ObservationKey string             `json:"-"`
	Universe       string             `json:"universe,omitempty"`
	ID             int64              `json:"id"`
	TS             time.Time          `json:"ts"`
	Kind           string             `json:"kind"` // ACTIVATED|ARMED|ENTRY_FILLED|ENTRY_REJECTED|REVERSE|SCALE_OUT|EXIT_FILLED|EXIT_FAILED|RECONCILE|HALT
	Symbol         string             `json:"symbol"`
	Side           string             `json:"side,omitempty"`
	StrategyID     string             `json:"strategyId,omitempty"`
	RuleID         string             `json:"ruleId,omitempty"`
	Price          float64            `json:"price,omitempty"`
	Qty            float64            `json:"qty,omitempty"`
	PnL            float64            `json:"pnlUsdt,omitempty"`
	Reason         string             `json:"reason"`
	Detail         string             `json:"detail,omitempty"`
	Metrics        map[string]float64 `json:"metrics,omitempty"`
}
