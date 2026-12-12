// Package strategyx 新策略域：策略定义（纯数据）+ 条件/指标注册表 + 纯函数评估状态机
// + 回测引擎。同一套评估核心同时驱动回测与实盘信号（见 docs/STRATEGY_DESIGN.md）。
//
// 扩展点全部注册表化：新指标实现 IndicatorDef 并 RegisterIndicator，
// 新策略只是 JSON 数据，不需要改代码。
package strategyx

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Strategy 一个可保存/可复制/可导入导出的策略定义（模板）。
type Strategy struct {
	ID          string             `json:"id"`
	Name        string             `json:"name"`
	Version     int                `json:"version"`
	Description string             `json:"description,omitempty"`
	Enabled     bool               `json:"enabled"` // 是否参与实盘信号扫描（策略级开关）
	Timeframe   string             `json:"timeframe"`
	Scope       Scope              `json:"scope"`
	Params      map[string]float64 `json:"params,omitempty"` // 命名参数池（供 "$name" 引用）
	EntryRules  []EntryRule        `json:"entryRules"`
	Exits       ExitRules          `json:"exits"`
	Position    PositionConfig     `json:"position"`
	Filters     Filters            `json:"filters,omitempty"`
	CreatedAt   time.Time          `json:"createdAt,omitempty"`
	UpdatedAt   time.Time          `json:"updatedAt,omitempty"`
}

// Scope 策略作用域：universe=监控池全量扫描；symbol=仅指定币种（图表回测/单币盯盘）。
type Scope struct {
	Type    string   `json:"type"` // universe | symbol
	Symbols []string `json:"symbols,omitempty"`
}

// EntryRule 一条入场规则：方向 + 条件（条件树或表达式，二选一）+ 冷却。
type EntryRule struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Side        string     `json:"side"` // LONG | SHORT
	Priority    int        `json:"priority"`
	When        *Condition `json:"when,omitempty"` // 条件树
	WhenExpr    string     `json:"whenExpr,omitempty"`
	CooldownMin int        `json:"cooldownMin,omitempty"`
	Note        string     `json:"note,omitempty"`
}

// ExitRules 退出规则集（结构化而非散规则）：任一触发即离场，实际判定顺序见 Engine.Step。
type ExitRules struct {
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

// PositionConfig 仓位与重复信号语义。
type PositionConfig struct {
	Sizing            Sizing `json:"sizing"`
	AllowPyramid      bool   `json:"allowPyramid"`      // 持仓中同向信号是否加仓（实盘与回测当前均按单仓位执行，保留字段待加仓实现）
	ReverseOnOpposite bool   `json:"reverseOnOpposite"` // 反向信号直接反手
}

type Sizing struct {
	Mode  string  `json:"mode"` // fixedUsdt | pctEquity
	Value float64 `json:"value"`
}

// Filters 前置过滤（与入场条件分开表达，不满足整根 bar 跳过评估）。
type Filters struct {
	MinQuoteVolume24h *float64 `json:"minQuoteVolume24h,omitempty"`
	ExcludeSymbols    []string `json:"excludeSymbols,omitempty"`
}

// ---- 条件模型 ----

// Condition 条件树：叶子为 Atom，组合为 All/Any/Not（恰一）。
type Condition struct {
	All  []Condition `json:"all,omitempty"`
	Any  []Condition `json:"any,omitempty"`
	Not  *Condition  `json:"not,omitempty"`
	Atom *Atom       `json:"atom,omitempty"`
}

// Atom 原子条件：指标（输出列）与右值按算符比较。
// BarsAgo 把左值回溯到 N 根之前（如「MA5>3根前的MA5」/「现价>昨收」）。
type Atom struct {
	Indicator string                `json:"indicator"`
	Params    map[string]ParamValue `json:"params,omitempty"`
	Output    string                `json:"output,omitempty"` // 输出列名，缺省第一列
	Op        string                `json:"op"`               // gt|ge|lt|le|eq|ne|crossUp|crossDown
	Value     ValueRef              `json:"value"`
	BarsAgo   int                   `json:"barsAgo,omitempty"`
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

// Reasons（退出/事件原因码，前端按此着色与展示）。
const (
	ReasonSignal     = "signal"
	ReasonTakeProfit = "takeProfit"
	ReasonStopLoss   = "stopLoss"
	ReasonTrailing   = "trailing"
	ReasonTimeStop   = "timeStop"
	ReasonSignalExit = "signalExit"
	ReasonReverse    = "reverse"
	ReasonScaleOut   = "scaleOut"
	ReasonEndOfData  = "endOfData"
)
