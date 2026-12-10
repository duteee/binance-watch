package model

import "time"

// SymbolMeta 交易对元数据（来自 exchangeInfo + 24h ticker）。
type SymbolMeta struct {
	Symbol         string  `json:"symbol"`
	BaseAsset      string  `json:"baseAsset"`
	QuoteAsset     string  `json:"quoteAsset"`
	Status         string  `json:"status"`
	TickSize       float64 `json:"tickSize"`
	StepSize       float64 `json:"stepSize"`
	MinNotional    float64 `json:"minNotional"`
	QuoteVolume24h float64 `json:"quoteVolume24h"`
	PriceChange24h float64 `json:"priceChange24hPct"`
	LastPrice      float64 `json:"lastPrice"`
}

// Point 滑动窗口采样点。
type Point struct {
	TS    time.Time `json:"ts"`
	Price float64   `json:"price"`
	Vol   float64   `json:"vol"`
}

// Tick 一次行情推送。
type Tick struct {
	Symbol   string
	Price    float64
	Bid      float64
	Ask      float64
	VolDelta float64
	TS       time.Time
}

// Snapshot 扫描器一行。
type Snapshot struct {
	Symbol         string    `json:"symbol"`
	Price          float64   `json:"price"`
	Change1mPct    float64   `json:"change1mPct"`
	Change5mPct    float64   `json:"change5mPct"`
	Change15mPct   float64   `json:"change15mPct"`
	Change24hPct   float64   `json:"change24hPct"`
	Volume1m       float64   `json:"volume1m"`
	VolumeRatio    float64   `json:"volumeRatio"`
	SpreadPct      float64   `json:"spreadPct"`
	QuoteVolume24h float64   `json:"quoteVolume24h"`
	VolatilityPct  float64   `json:"volatilityPct"`
	InCooldown     bool      `json:"inCooldown"`
	CooldownRemain int64     `json:"cooldownRemainSec"`
	HasPosition    bool      `json:"hasPosition"`
	SignalType     string    `json:"signalType,omitempty"`
	TS             time.Time `json:"ts"`
}

type Candle struct {
	TS    int64   `json:"ts"`
	Open  float64 `json:"open"`
	High  float64 `json:"high"`
	Low   float64 `json:"low"`
	Close float64 `json:"close"`
	Vol   float64 `json:"volume"`
}

type SignalType string

const (
	SignalPriceSurge    SignalType = "价格急涨"
	SignalPriceCrash    SignalType = "价格急跌"
	SignalVolumeSurge   SignalType = "量价齐升"
	SignalSpreadBlowout SignalType = "盘口异动"
	SignalManual        SignalType = "手动触发"
)

type Signal struct {
	ID        int64      `json:"id"`
	Symbol    string     `json:"symbol"`
	Type      SignalType `json:"type"`
	Side      string     `json:"side"`
	Price     float64    `json:"price"`
	Reason    string     `json:"reason"`
	Change1m  float64    `json:"change1mPct"`
	Change5m  float64    `json:"change5mPct"`
	VolRatio  float64    `json:"volumeRatio"`
	SpreadPct float64    `json:"spreadPct"`
	TS        time.Time  `json:"ts"`
}

type Order struct {
	ID        int64     `json:"id"`
	Symbol    string    `json:"symbol"`
	Side      string    `json:"side"`
	Type      string    `json:"type"`
	Qty       float64   `json:"qty"`
	Price     float64   `json:"price"`
	FilledQty float64   `json:"filledQty"`
	FilledPx  float64   `json:"filledPrice"`
	Status    string    `json:"status"`
	Mode      string    `json:"mode"`
	Reason    string    `json:"reason,omitempty"`
	Err       string    `json:"error,omitempty"`
	TS        time.Time `json:"ts"`
	UpdateTS  time.Time `json:"updateTs"`
}

type Position struct {
	Symbol        string    `json:"symbol"`
	Side          string    `json:"side"`
	Qty           float64   `json:"qty"`
	EntryPrice    float64   `json:"entryPrice"`
	CurrentPrice  float64   `json:"currentPrice"`
	HighestPrice  float64   `json:"highestPrice"`
	LowestPrice   float64   `json:"lowestPrice"`
	TPPrice       float64   `json:"takeProfitPrice"`
	SLPrice       float64   `json:"stopLossPrice"`
	UnrealizedPct float64   `json:"unrealizedPnlPct"`
	UnrealizedPnL float64   `json:"unrealizedPnlUsdt"`
	SignalType    string    `json:"signalType,omitempty"`
	EntryTS       time.Time `json:"entryTs"`
}

type Status struct {
	Running        bool      `json:"running"`
	Halted         bool      `json:"halted"`
	FeedMode       string    `json:"feedMode"`
	FeedStatus     string    `json:"feedStatus"`
	LastTickAgeMs  int64     `json:"lastTickAgeMs"`
	WeightPerMin   int       `json:"weightPerMin"`
	WeightLimit    int       `json:"weightLimitPerMin"`
	BalanceUSDT    float64   `json:"balanceUsdt"`
	EquityUSDT     float64   `json:"equityUsdt"`
	DailyPnL       float64   `json:"dailyPnlUsdt"`
	DailyLossLimit float64   `json:"dailyLossLimitUsdt"`
	OpenPositions  int       `json:"openPositions"`
	Monitored      int       `json:"monitoredSymbols"`
	Universe       string    `json:"universe"`
	ExecMode       string    `json:"execMode"`
	ConfigVersion  int       `json:"configVersion"`
	TS             time.Time `json:"ts"`
}
