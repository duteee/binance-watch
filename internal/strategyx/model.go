// Package strategyx 新策略域：策略定义（纯数据）+ 条件/指标注册表 + 纯函数评估状态机
// + 回测引擎。同一套评估核心同时驱动回测与实盘信号（见 docs/STRATEGY_DESIGN.md）。
//
// 扩展点全部注册表化：新指标实现 IndicatorDef 并 RegisterIndicator，
// 新策略只是 JSON 数据，不需要改代码。
package strategyx

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Strategy 一个可保存/可复制/可导入导出的策略定义（模板）。
type Strategy struct {
	ID             string                  `json:"id"`
	Name           string                  `json:"name"`
	Version        int                     `json:"version"`
	Description    string                  `json:"description,omitempty"`
	Enabled        bool                    `json:"enabled"`                  // 是否参与实盘信号扫描（策略级开关）
	SwitchRevision int64                   `json:"switchRevision,omitempty"` // 账户内启停序号，不参与共享版本比较
	Timeframe      string                  `json:"timeframe"`
	Scope          Scope                   `json:"scope"`
	Activation     *ActivationConfig       `json:"activation,omitempty"` // 动态异动激活（Hot Pool）：命中后维持 HoldBars 根 K 线活跃期
	Workflow       *Workflow               `json:"workflow,omitempty"`
	Params         map[string]float64      `json:"params,omitempty"`    // 命名参数池（供 "$name" 引用）
	Variables      map[string]string       `json:"variables,omitempty"` // 命名公式，按依赖编译，可供多个条件引用
	Sources        map[string]MarketSource `json:"sources,omitempty"`
	Rankings       map[string]Ranking      `json:"rankings,omitempty"`
	EntryRules     []EntryRule             `json:"entryRules"`
	Exits          ExitRules               `json:"exits"`
	Position       PositionConfig          `json:"position"`
	Filters        Filters                 `json:"filters,omitempty"`
	CreatedAt      time.Time               `json:"createdAt,omitempty"`
	UpdatedAt      time.Time               `json:"updatedAt,omitempty"`
}

// MarketSource 在同一市场的指定交易对、周期上计算只读行情公式。省略的字段沿用主图标的和策略周期。
type MarketSource struct {
	Symbol    string `json:"symbol,omitempty"`
	Timeframe string `json:"timeframe,omitempty"`
	Expr      string `json:"expr"`
}

// Ranking 在共同收盘时点比较不同标的。MinMembers 为 0 时要求符合条件的全部标的都有有效分数。
type Ranking struct {
	Symbols    []string `json:"symbols,omitempty"`
	Timeframe  string   `json:"timeframe,omitempty"`
	Expr       string   `json:"expr"`
	Order      string   `json:"order,omitempty"`
	MinMembers int      `json:"minMembers,omitempty"`
}

// 拼错选池、触发或编排字段会改变实际下单行为，不能退回默认值。
func decodeStrictField(raw []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(out)
}

func (s *MarketSource) UnmarshalJSON(raw []byte) error {
	type source MarketSource
	return decodeStrictField(raw, (*source)(s))
}

func (r *Ranking) UnmarshalJSON(raw []byte) error {
	type ranking Ranking
	return decodeStrictField(raw, (*ranking)(r))
}

// ActivationConfig 动态异动激活（Hot Pool）：
// 默认横盘币种休眠不评估普通入场/反手；只有满足激活条件时进入活跃目标池并保持 HoldBars 根，
// 有效期内允许策略规则自由执行与多空反手，超时且无持仓后自动移出活跃池。
// 支持两种配置模式：
//   - 统一条件：When / WhenExpr，配合 EntrySide = ""|"NONE" | "LONG" | "SHORT" | "AUTO"
//   - 分多空独立条件：LongWhen / LongWhenExpr 与 ShortWhen / ShortWhenExpr（与 When 互斥），
//     EntrySide != "NONE" 时命中开多条件当场开多、命中开空条件当场开空（设为 "NONE" 则仅分条件入池）
type ActivationConfig struct {
	When          *Condition `json:"when,omitempty"`
	WhenExpr      string     `json:"whenExpr,omitempty"`
	LongWhen      *Condition `json:"longWhen,omitempty"`
	LongWhenExpr  string     `json:"longWhenExpr,omitempty"`
	ShortWhen     *Condition `json:"shortWhen,omitempty"`
	ShortWhenExpr string     `json:"shortWhenExpr,omitempty"`
	HoldBars      int        `json:"holdBars,omitempty"`
	Permanent     bool       `json:"permanent,omitempty"`
	FirstSide     string     `json:"firstSide,omitempty"`
	EntrySide     string     `json:"entrySide,omitempty"`
}

func (a *ActivationConfig) UnmarshalJSON(raw []byte) error {
	type config ActivationConfig
	return decodeStrictField(raw, (*config)(a))
}

// Scope 策略作用域：universe=监控池全量扫描；symbol=仅指定币种（图表回测/单币盯盘）。
type Scope struct {
	Type    string   `json:"type"` // universe | symbol
	Symbols []string `json:"symbols,omitempty"`
}

// EntryRule 一条入场规则：方向 + 条件（条件树或表达式，二选一）+ 可选二次确认（ARMED 观察窗口）+ 冷却。
type EntryRule struct {
	Trigger           *Trigger     `json:"trigger,omitempty"`
	ID                string       `json:"id"`
	Name              string       `json:"name"`
	Side              string       `json:"side"` // LONG | SHORT
	Priority          int          `json:"priority"`
	When              *Condition   `json:"when,omitempty"` // 条件树（或作为两阶段入场的 Setup 触发条件）
	WhenExpr          string       `json:"whenExpr,omitempty"`
	Confirm           *Condition   `json:"confirm,omitempty"`           // 可选二次确认条件（配置后先进入 ARMED 观察期）
	ConfirmExpr       string       `json:"confirmExpr,omitempty"`       // 可选二次确认表达式
	ConfirmWithinBars int          `json:"confirmWithinBars,omitempty"` // 观察窗口长度（K线根数，含触发后等待的最多根数）
	ConfirmClock      string       `json:"confirmClock,omitempty"`      // 默认 bar，显式触发器可选 event
	Stages            []EntryStage `json:"stages,omitempty"`            // 在初始条件及可选的二次确认之后依次等待
	CooldownMin       int          `json:"cooldownMin,omitempty"`
	Note              string       `json:"note,omitempty"`
}

// EntryStage 从下一根主周期 K 线或下一次匹配事件开始等待，最后一根也可确认。
type EntryStage struct {
	Name       string     `json:"name,omitempty"`
	WithinBars int        `json:"withinBars"`
	When       *Condition `json:"when,omitempty"`
	WhenExpr   string     `json:"whenExpr,omitempty"`
}

// ExitRules 退出规则集（结构化而非散规则）：任一触发即离场，实际判定顺序见 Engine.Step。
type ExitRules struct {
	Intrabar     bool       `json:"intrabar,omitempty"`   // 在主周期之外用最新成交价检查价格保护
	Trigger      *Trigger   `json:"trigger,omitempty"`    // 仅决定 onSignal 的求值时机
	TakeProfit   *PriceRule `json:"takeProfit,omitempty"` // mode percent|atr，value 为 %
	StopLoss     *PriceRule `json:"stopLoss,omitempty"`
	Trailing     *Trailing  `json:"trailing,omitempty"`
	TimeStop     *TimeStop  `json:"timeStop,omitempty"`
	OnSignal     *Condition `json:"onSignal,omitempty"` // 满足即离场（也可用 OnSignalExpr）
	OnSignalExpr string     `json:"onSignalExpr,omitempty"`
	ScaleOut     []ScaleOut `json:"scaleOut,omitempty"` // 分批止盈：浮盈达 atPct 平 fraction
}

type PriceRule struct {
	Mode  string  `json:"mode"` // percent | atr
	Value float64 `json:"value"`
}

type Trailing struct {
	ActivationPct float64 `json:"activationPct"`
	RetracePct    float64 `json:"retracePct"`
}

type TimeStop struct {
	Bars int `json:"bars"` // 持仓满 N 根（策略周期）K 线强制离场；0/缺省不限
}

type ScaleOut struct {
	AtPct    float64 `json:"atPct"`
	Fraction float64 `json:"fraction"` // 0~1，本档平掉当前剩余仓位比例
}

// ScaleIn 与减仓使用相同的阈值结构。加仓比例以首笔名义为基准。
type ScaleIn = ScaleOut

// PositionConfig 仓位与重复信号语义。
type PositionConfig struct {
	Sizing            Sizing    `json:"sizing"`
	AllowPyramid      bool      `json:"allowPyramid"`
	ScaleIn           []ScaleIn `json:"scaleIn,omitempty"`
	ReverseOnOpposite bool      `json:"reverseOnOpposite"` // 反向规则通过全部确认后平仓，允许开仓时反手
}

type Sizing struct {
	RiskBufferPct float64 `json:"riskBufferPct,omitempty"` // 双边费用和不利滑点的合计预留，占名义的百分比
	Mode          string  `json:"mode"`                    // fixedUsdt | pctEquity | riskPct
	Value         float64 `json:"value"`
}

// Filters 只过滤新增仓位，保留已持仓的退出判定。
type Filters struct {
	MinQuoteVolume24h *float64 `json:"minQuoteVolume24h,omitempty"`
	ExcludeSymbols    []string `json:"excludeSymbols,omitempty"`
}

// ---- 条件模型 ----

// Condition 条件树：叶子为 Atom 或 Expr，组合为 All/Any/Not（恰一）。
type Condition struct {
	Expr string      `json:"expr,omitempty"`
	All  []Condition `json:"all,omitempty"`
	Any  []Condition `json:"any,omitempty"`
	Not  *Condition  `json:"not,omitempty"`
	Atom *Atom       `json:"atom,omitempty"`
}

// Atom 原子条件：指标（输出列）与右值按算符比较。
// BarsAgo 保留旧版的整项偏移。LeftBarsAgo 和 RightBarsAgo 在此基础上分别偏移。
type Atom struct {
	Indicator    string                `json:"indicator"`
	Params       map[string]ParamValue `json:"params,omitempty"`
	Output       string                `json:"output,omitempty"` // 输出列名，缺省第一列
	Op           string                `json:"op"`               // gt|ge|lt|le|eq|ne|crossUp|crossDown
	Value        ValueRef              `json:"value"`
	LeftBarsAgo  int                   `json:"leftBarsAgo,omitempty"`
	RightBarsAgo int                   `json:"rightBarsAgo,omitempty"`
	BarsAgo      int                   `json:"barsAgo,omitempty"`
}

// ValueRef 右值：常量 / 策略参数引用 / 另一指标（同根比较，cross 类常用）。
type ValueRef struct {
	Const     *float64      `json:"const,omitempty"`
	Param     string        `json:"param,omitempty"`
	Indicator *IndicatorRef `json:"indicator,omitempty"`
}

type IndicatorRef struct {
	Indicator string                `json:"indicator"`
	Params    map[string]ParamValue `json:"params,omitempty"`
	Output    string                `json:"output,omitempty"`
}

// ParamValue 指标参数：数字字面量或 "$参数名" 引用策略 Params。
type ParamValue struct {
	Num float64
	Ref string
}

func (p ParamValue) MarshalJSON() ([]byte, error) {
	if p.Ref != "" {
		return json.Marshal("$" + p.Ref)
	}
	return json.Marshal(p.Num)
}

func (p *ParamValue) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		p.Ref = strings.TrimPrefix(s, "$")
		return nil
	}
	var n float64
	if err := json.Unmarshal(b, &n); err != nil {
		return fmt.Errorf("param value must be number or \"$name\": %s", string(b))
	}
	p.Num = n
	return nil
}

// resolved 依策略参数池解析（编译期）。
func (p ParamValue) resolved(params map[string]float64) (float64, error) {
	if p.Ref == "" {
		return p.Num, nil
	}
	v, ok := params[p.Ref]
	if !ok {
		return 0, fmt.Errorf("unknown strategy param %q", p.Ref)
	}
	return v, nil
}

// Side 常量（与 model.Signal.Side / Position.Side 对齐）。
const (
	SideLong  = "LONG"
	SideShort = "SHORT"
)

// 入池立即开仓模式与内部 RuleID 常量。
const (
	ActivationEntryNone  = "NONE"
	ActivationEntryLong  = "LONG"
	ActivationEntryShort = "SHORT"
	ActivationEntryAuto  = "AUTO"
	ActivationRuleID     = "activation-entry"
)

// Reasons（退出/事件原因码，前端按此着色与展示）。
const (
	ReasonSignal     = "signal"
	ReasonActivation = "activation"
	ReasonTakeProfit = "takeProfit"
	ReasonStopLoss   = "stopLoss"
	ReasonTrailing   = "trailing"
	ReasonTimeStop   = "timeStop"
	ReasonSignalExit = "signalExit"
	ReasonReverse    = "reverse"
	ReasonScaleOut   = "scaleOut"
	ReasonScaleIn    = "scaleIn"
	ReasonEndOfData  = "endOfData"
)
