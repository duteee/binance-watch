package strategyx

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"

	"github.com/expr-lang/expr/vm"
)

// CompiledStrategy 策略编译产物：参数引用已解析、指标参数已校验、表达式已编译。
// 回测与实盘共用；并发评估表达式时以 exprMu 串行（函数闭包绑定运行时持有器）。
type CompiledStrategy struct {
	Def                 *Strategy
	ActivationCond      *CompiledCondition
	ActivationExpr      *compiledExpr
	ActivationLongCond  *CompiledCondition
	ActivationLongExpr  *compiledExpr
	ActivationShortCond *CompiledCondition
	ActivationShortExpr *compiledExpr
	Entry               []CompiledRule
	ExitCond            *CompiledCondition
	ExitExpr            *compiledExpr // onSignalExpr（与 ExitCond 二选一）
	EntryByIdx          map[string]int
}

type CompiledRule struct {
	Rule        EntryRule
	When        *CompiledCondition
	Expr        *compiledExpr
	Confirm     *CompiledCondition
	ConfirmExpr *compiledExpr
}

// compiledExpr 表达式程序 + 运行时持有器（函数闭包在求值时经持有器取当前评估器/下标）。
type compiledExpr struct {
	prog   *vm.Program
	holder *exprHolder
	src    string
	mu     sync.Mutex // 串行化求值（holder 可变状态）；compiledExpr 只以指针使用
}

type CompiledCondition struct {
	Kind     string // atom | all | any | not
	Atom     *CompiledAtom
	Children []*CompiledCondition
	Child    *CompiledCondition
}

type CompiledAtom struct {
	Indicator string
	Params    map[string]float64
	OutputIdx int
	Output    string
	Op        string
	BarsAgo   int
	// 右值三选一
	Const          float64
	IsConst        bool
	RightInd       string
	RightParams    map[string]float64
	RightOutputIdx int
	RightOutput    string
	Desc           string // 可读描述：左值 操作 右值
}

var validOps = map[string]bool{
	"gt": true, "ge": true, "lt": true, "le": true, "eq": true, "ne": true,
	"crossUp": true, "crossDown": true,
}

var opSymbol = map[string]string{
	"gt": ">", "ge": "≥", "lt": "<", "le": "≤", "eq": "=", "ne": "≠",
	"crossUp": "上穿", "crossDown": "下穿",
}

// Compile 校验并编译策略定义；错误带字段路径信息。
func Compile(def *Strategy) (*CompiledStrategy, error) {
	if def == nil {
		return nil, fmt.Errorf("strategy is nil")
	}
	if def.ID == "" {
		return nil, fmt.Errorf("id is required")
	}
	if def.Name == "" {
		return nil, fmt.Errorf("name is required")
	}
	if !validTimeframe(def.Timeframe) {
		return nil, fmt.Errorf("timeframe %q unsupported", def.Timeframe)
	}
	if err := validateExits(def.Exits); err != nil {
		return nil, err
	}
	switch def.Position.Sizing.Mode {
	case "", "fixedUsdt", "pctEquity":
		if def.Position.Sizing.Mode != "" && def.Position.Sizing.Value <= 0 {
			return nil, fmt.Errorf("position.sizing.value must be > 0")
		}
	case "riskPct":
		if def.Position.Sizing.Value <= 0 || def.Position.Sizing.Value > 100 {
			return nil, fmt.Errorf("position.sizing.value for riskPct must be in (0,100]")
		}
		if def.Exits.StopLoss == nil || def.Exits.StopLoss.Value <= 0 {
			return nil, fmt.Errorf("position.sizing.mode=riskPct requires exits.stopLoss")
		}
	default:
		return nil, fmt.Errorf("position.sizing.mode %q unsupported (fixedUsdt|pctEquity|riskPct)", def.Position.Sizing.Mode)
	}
	if def.Position.AllowPyramid {
		return nil, fmt.Errorf("position.allowPyramid is not supported yet (single position per symbol)")
	}

	cs := &CompiledStrategy{Def: def, EntryByIdx: map[string]int{}}
	atomBudget := 0
	// compileCondPair 校验并编译二选一（Condition 条件树 / Expr 表达式），复用在统一与分多空激活分支。
	compileCondPair := func(cond *Condition, exprStr, path string) (*CompiledCondition, *compiledExpr, error) {
		if cond != nil && exprStr != "" {
			return nil, nil, fmt.Errorf("%s: cannot set both condition tree and expression", path)
		}
		if cond != nil {
			cc, err := compileCondition(cond, def.Params, 0, &atomBudget)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", path, err)
			}
			return cc, nil, nil
		}
		if exprStr != "" {
			ce, err := compileExprStr(exprStr)
			if err != nil {
				return nil, nil, fmt.Errorf("%sExpr: %w", path, err)
			}
			return nil, ce, nil
		}
		return nil, nil, nil
	}

	hasActEntry := false
	if act := def.Activation; act != nil {
		if act.HoldBars < 1 {
			return nil, fmt.Errorf("activation.holdBars must be >= 1")
		}
		switch act.EntrySide {
		case "", ActivationEntryNone, ActivationEntryLong, ActivationEntryShort, ActivationEntryAuto:
		default:
			return nil, fmt.Errorf("activation.entrySide %q unsupported (NONE|LONG|SHORT|AUTO)", act.EntrySide)
		}
		hasUnified := act.When != nil || act.WhenExpr != ""
		hasLong := act.LongWhen != nil || act.LongWhenExpr != ""
		hasShort := act.ShortWhen != nil || act.ShortWhenExpr != ""
		hasSplit := hasLong || hasShort
		if hasUnified && hasSplit {
			return nil, fmt.Errorf("activation: cannot combine unified when/whenExpr with longWhen/shortWhen")
		}
		if !hasUnified && !hasSplit {
			return nil, fmt.Errorf("activation must set when/whenExpr or at least one of longWhen/shortWhen")
		}
		if hasUnified {
			cc, ce, err := compileCondPair(act.When, act.WhenExpr, "activation.when")
			if err != nil {
				return nil, err
			}
			cs.ActivationCond, cs.ActivationExpr = cc, ce
			hasActEntry = act.EntrySide == ActivationEntryLong || act.EntrySide == ActivationEntryShort || act.EntrySide == ActivationEntryAuto
		} else {
			if act.EntrySide == ActivationEntryLong || act.EntrySide == ActivationEntryShort {
				return nil, fmt.Errorf("activation.entrySide %q cannot force a single side with longWhen/shortWhen (use AUTO or NONE)", act.EntrySide)
			}
			if hasLong {
				cc, ce, err := compileCondPair(act.LongWhen, act.LongWhenExpr, "activation.longWhen")
				if err != nil {
					return nil, err
				}
				cs.ActivationLongCond, cs.ActivationLongExpr = cc, ce
			}
			if hasShort {
				cc, ce, err := compileCondPair(act.ShortWhen, act.ShortWhenExpr, "activation.shortWhen")
				if err != nil {
					return nil, err
				}
				cs.ActivationShortCond, cs.ActivationShortExpr = cc, ce
			}
			hasActEntry = act.EntrySide != ActivationEntryNone
		}
	}
	if len(def.EntryRules) == 0 && !hasActEntry {
		return nil, fmt.Errorf("entryRules must not be empty (unless activation immediately opens on entry)")
	}
	for i, r := range def.EntryRules {
		if r.Side != SideLong && r.Side != SideShort {
			return nil, fmt.Errorf("entryRules[%d].side must be LONG or SHORT", i)
		}
		if (r.When == nil) == (r.WhenExpr == "") {
			return nil, fmt.Errorf("entryRules[%d] must set exactly one of when / whenExpr", i)
		}
		cr := CompiledRule{Rule: r}
		if r.When != nil {
			cc, err := compileCondition(r.When, def.Params, 0, &atomBudget)
			if err != nil {
				return nil, fmt.Errorf("entryRules[%d].when: %w", i, err)
			}
			cr.When = cc
		} else {
			ce, err := compileExprStr(r.WhenExpr)
			if err != nil {
				return nil, fmt.Errorf("entryRules[%d].whenExpr: %w", i, err)
			}
			cr.Expr = ce
		}
		if r.Confirm != nil && r.ConfirmExpr != "" {
			return nil, fmt.Errorf("entryRules[%d] must set at most one of confirm / confirmExpr", i)
		}
		if r.ConfirmWithinBars < 0 {
			return nil, fmt.Errorf("entryRules[%d].confirmWithinBars must be >= 0", i)
		}
		if r.Confirm != nil || r.ConfirmExpr != "" {
			if r.ConfirmWithinBars <= 0 {
				return nil, fmt.Errorf("entryRules[%d].confirmWithinBars must be >= 1 when confirm is set", i)
			}
			if r.Confirm != nil {
				cc, err := compileCondition(r.Confirm, def.Params, 0, &atomBudget)
				if err != nil {
					return nil, fmt.Errorf("entryRules[%d].confirm: %w", i, err)
				}
				cr.Confirm = cc
			} else {
				ce, err := compileExprStr(r.ConfirmExpr)
				if err != nil {
					return nil, fmt.Errorf("entryRules[%d].confirmExpr: %w", i, err)
				}
				cr.ConfirmExpr = ce
			}
		}
		cs.EntryByIdx[r.ID] = i
		cs.Entry = append(cs.Entry, cr)
	}
	cs.SortEntryByPriority()

	if def.Exits.OnSignal != nil && def.Exits.OnSignalExpr != "" {
		return nil, fmt.Errorf("exits: set only one of onSignal / onSignalExpr")
	}
	if def.Exits.OnSignal != nil {
		cc, err := compileCondition(def.Exits.OnSignal, def.Params, 0, &atomBudget)
		if err != nil {
			return nil, fmt.Errorf("exits.onSignal: %w", err)
		}
		cs.ExitCond = cc
	}
	if def.Exits.OnSignalExpr != "" {
		ce, err := compileExprStr(def.Exits.OnSignalExpr)
		if err != nil {
			return nil, fmt.Errorf("exits.onSignalExpr: %w", err)
		}
		cs.ExitExpr = ce
	}
	return cs, nil
}

func validateExits(e ExitRules) error {
	price := func(name string, r *PriceRule) error {
		if r == nil {
			return nil
		}
		if r.Mode != "percent" && r.Mode != "atr" {
			return fmt.Errorf("exits.%s.mode %q unsupported (percent|atr)", name, r.Mode)
		}
		if r.Value <= 0 {
			return fmt.Errorf("exits.%s.value must be > 0", name)
		}
		return nil
	}
	if err := price("takeProfit", e.TakeProfit); err != nil {
		return err
	}
	if err := price("stopLoss", e.StopLoss); err != nil {
		return err
	}
	if e.Trailing != nil && (e.Trailing.ActivationPct <= 0 || e.Trailing.RetracePct <= 0) {
		return fmt.Errorf("exits.trailing activationPct/retracePct must be > 0")
	}
	if e.TimeStop != nil && e.TimeStop.Bars < 0 {
		return fmt.Errorf("exits.timeStop.bars must be >= 0")
	}
	for i, s := range e.ScaleOut {
		if s.AtPct <= 0 || s.Fraction <= 0 || s.Fraction > 1 {
			return fmt.Errorf("exits.scaleOut[%d] requires atPct>0 and 0<fraction<=1", i)
		}
	}
	return nil
}

func validTimeframe(tf string) bool {
	switch tf {
	case "1m", "3m", "5m", "15m", "30m", "1h", "2h", "4h", "6h", "12h", "1d", "1w":
		return true
	}
	return false
}

const (
	maxConditionDepth = 20
	maxAtoms          = 200
)

func compileCondition(c *Condition, params map[string]float64, depth int, budget *int) (*CompiledCondition, error) {
	if c == nil {
		return nil, fmt.Errorf("empty condition")
	}
	if depth > maxConditionDepth {
		return nil, fmt.Errorf("condition nested too deep")
	}
	set := 0
	if c.All != nil {
		set++
	}
	if c.Any != nil {
		set++
	}
	if c.Not != nil {
		set++
	}
	if c.Atom != nil {
		set++
	}
	if set != 1 {
		return nil, fmt.Errorf("condition must set exactly one of all/any/not/atom")
	}
	out := &CompiledCondition{}
	switch {
	case c.Atom != nil:
		*budget++
		if *budget > maxAtoms {
			return nil, fmt.Errorf("too many atoms (max %d)", maxAtoms)
		}
		a, err := compileAtom(c.Atom, params)
		if err != nil {
			return nil, err
		}
		out.Kind, out.Atom = "atom", a
	case c.Not != nil:
		ch, err := compileCondition(c.Not, params, depth+1, budget)
		if err != nil {
			return nil, err
		}
		out.Kind, out.Child = "not", ch
	default:
		kids := c.All
		out.Kind = "all"
		if c.Any != nil {
			kids = c.Any
			out.Kind = "any"
		}
		if len(kids) == 0 {
			return nil, fmt.Errorf("empty %s group", out.Kind)
		}
		for i := range kids {
			ch, err := compileCondition(&kids[i], params, depth+1, budget)
			if err != nil {
				return nil, err
			}
			out.Children = append(out.Children, ch)
		}
	}
	return out, nil
}

func compileAtom(a *Atom, stratParams map[string]float64) (*CompiledAtom, error) {
	def, ok := indicatorDef(a.Indicator)
	if !ok {
		return nil, fmt.Errorf("unknown indicator %q", a.Indicator)
	}
	if !validOps[a.Op] {
		return nil, fmt.Errorf("unknown op %q", a.Op)
	}
	if a.BarsAgo < 0 {
		return nil, fmt.Errorf("barsAgo must be >= 0")
	}
	params, err := def.resolveParams(a.Params, stratParams)
	if err != nil {
		return nil, err
	}
	outIdx, err := outputIndex(def, a.Output)
	if err != nil {
		return nil, err
	}
	ca := &CompiledAtom{
		Indicator: a.Indicator, Params: params, OutputIdx: outIdx, Output: effectiveOutput(def, a.Output),
		Op: a.Op, BarsAgo: a.BarsAgo,
	}
	leftDesc := indicatorDesc(def, params, outIdx)
	if a.BarsAgo > 0 {
		leftDesc += fmt.Sprintf("(%d根前)", a.BarsAgo)
	}
	rightDesc := ""
	switch {
	case a.Value.Const != nil:
		ca.IsConst, ca.Const = true, *a.Value.Const
		rightDesc = trimNum(*a.Value.Const)
	case a.Value.Param != "":
		v, ok := stratParams[a.Value.Param]
		if !ok {
			return nil, fmt.Errorf("unknown value param %q", a.Value.Param)
		}
		ca.IsConst, ca.Const = true, v
		rightDesc = fmt.Sprintf("%s(%s)", a.Value.Param, trimNum(v))
	case a.Value.Indicator != nil:
		rd, ok := indicatorDef(a.Value.Indicator.Indicator)
		if !ok {
			return nil, fmt.Errorf("unknown right indicator %q", a.Value.Indicator.Indicator)
		}
		rp, err := rd.resolveParams(a.Value.Indicator.Params, stratParams)
		if err != nil {
			return nil, err
		}
		roi, err := outputIndex(rd, a.Value.Indicator.Output)
		if err != nil {
			return nil, err
		}
		ca.RightInd, ca.RightParams, ca.RightOutputIdx, ca.RightOutput = rd.Name, rp, roi, effectiveOutput(rd, a.Value.Indicator.Output)
		rightDesc = indicatorDesc(rd, rp, roi)
	default:
		return nil, fmt.Errorf("value must set one of const/param/indicator")
	}
	ca.Desc = leftDesc + opSymbol[a.Op] + rightDesc
	return ca, nil
}

func effectiveOutput(d IndicatorDef, output string) string {
	if output != "" {
		return output
	}
	if len(d.Outputs) > 0 {
		return d.Outputs[0]
	}
	return ""
}

// indicatorDesc 生成可读指标名：ma{period:5} → MA(5)；多输出列加 .dif 后缀。
func indicatorDesc(def IndicatorDef, params map[string]float64, outIdx int) string {
	name := def.Label
	// 已有中文标签时用「标签(参数)」；无参数指标直接用标签。
	if len(def.Params) == 0 {
		name = strings.TrimSuffix(name, "（仅实盘）")
	} else {
		parts := make([]string, 0, len(def.Params))
		for _, p := range def.Params {
			parts = append(parts, trimNum(params[p.Name]))
		}
		name = fmt.Sprintf("%s(%s)", strings.Split(name, " ")[0], strings.Join(parts, ","))
	}
	if len(def.Outputs) > 1 && outIdx < len(def.Outputs) {
		name += "." + def.Outputs[outIdx]
	}
	return name
}

func trimNum(v float64) string {
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		return fmt.Sprintf("%d", int64(v))
	}
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%f", v), "0"), ".")
}

// sortedKeys 稳定键序（参数缓存 key 用）。
func paramKey(params map[string]float64) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(trimNum(params[k]))
		b.WriteByte(';')
	}
	return b.String()
}
