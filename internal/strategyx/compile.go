package strategyx

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/expr-lang/expr/vm"
)

// CompiledStrategy 策略编译产物：参数引用已解析、指标参数已校验、表达式已编译。
// 回测与实盘共用；并发评估表达式时按表达式加锁（函数闭包绑定运行时持有器）。
type CompiledStrategy struct {
	primaryBars         int
	needsBook           bool
	exitWindow          windowPlan
	eventWindows        map[eventKey]windowPlan
	inputs              marketInputs
	exitInputs          marketInputs
	Warnings            []string
	FrozenWarning       string // 仅旧持仓恢复时使用，非空时禁止新增仓位。
	Def                 *Strategy
	moves               []compiledMove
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

// NeedsRealtimeBook 只由实际编译到条件中的盘口依赖决定。未引用的草稿公式、
// 最新成交触发器和外部模型同名特征都不需要订阅全市场盘口。
func (e *Engine) NeedsRealtimeBook() bool {
	return e == nil || e.cs == nil || e.cs.needsBook
}

type CompiledRule struct {
	route          *WorkflowRoute
	Rule           EntryRule
	When           *CompiledCondition
	Expr           *compiledExpr
	Confirm        *CompiledCondition
	ConfirmExpr    *compiledExpr
	Stages         []CompiledStage
	stageObservers []*compiledExpr
}

type CompiledStage struct {
	Stage EntryStage
	When  *CompiledCondition
	Expr  *compiledExpr
}

// compiledExpr 表达式程序 + 运行时持有器（函数闭包在求值时经持有器取当前评估器/下标）。
type compiledExpr struct {
	prog   *vm.Program
	holder *exprHolder
	src    string
	mu     sync.Mutex // 串行化求值（holder 可变状态）；compiledExpr 只以指针使用
}

type CompiledCondition struct {
	Kind     string // atom | expr | all | any | not
	Expr     *compiledExpr
	Atom     *CompiledAtom
	Children []*CompiledCondition
	Child    *CompiledCondition
}

type CompiledAtom struct {
	Indicator    string
	Params       map[string]float64
	OutputIdx    int
	Output       string
	Op           string
	BarsAgo      int
	LeftBarsAgo  int
	RightBarsAgo int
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
	return compileStrategy(def, false)
}

func compileStrategy(def *Strategy, exitsOnly bool) (*CompiledStrategy, error) {
	if def == nil {
		return nil, fmt.Errorf("strategy is nil")
	}
	if def.ID == "" {
		return nil, fmt.Errorf("id is required")
	}
	if def.Name == "" {
		return nil, fmt.Errorf("name is required")
	}
	if IntervalMinutes(def.Timeframe) == 0 {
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
	if err := def.Position.validatePlan(); err != nil {
		return nil, err
	}

	if err := validateEligibility(def); err != nil {
		return nil, err
	}
	formulas, err := prepareFormulas(def, exitsOnly)
	if err != nil {
		return nil, err
	}
	cs := &CompiledStrategy{Def: def, EntryByIdx: map[string]int{}}
	conditions := conditionCompiler{params: def.Params, compileExpr: formulas.compile}

	hasActEntry := false
	if act := def.Activation; act != nil {
		if act.Permanent && act.HoldBars != 0 {
			return nil, fmt.Errorf("activation.holdBars 永久激活不能同时设置有效根数")
		}
		if !act.Permanent && (act.HoldBars < 1 || act.HoldBars > math.MaxInt32) {
			return nil, fmt.Errorf("activation.holdBars must be >= 1 and <= 2147483647")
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
			cc, ce, err := conditions.pair(act.When, act.WhenExpr, "activation.when")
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
				cc, ce, err := conditions.pair(act.LongWhen, act.LongWhenExpr, "activation.longWhen")
				if err != nil {
					return nil, err
				}
				cs.ActivationLongCond, cs.ActivationLongExpr = cc, ce
			}
			if hasShort {
				cc, ce, err := conditions.pair(act.ShortWhen, act.ShortWhenExpr, "activation.shortWhen")
				if err != nil {
					return nil, err
				}
				cs.ActivationShortCond, cs.ActivationShortExpr = cc, ce
			}
			hasActEntry = act.EntrySide != ActivationEntryNone
		}
	}
	if !exitsOnly && len(def.EntryRules) == 0 && !hasActEntry {
		return nil, fmt.Errorf("entryRules must not be empty (unless activation immediately opens on entry)")
	}
	for i, r := range def.EntryRules {
		path := fmt.Sprintf("entryRules[%d]", i)
		if strings.TrimSpace(r.ID) == "" || r.ID == ActivationRuleID {
			return nil, fmt.Errorf("%s.id is empty or reserved", path)
		}
		if prev, exists := cs.EntryByIdx[r.ID]; exists {
			return nil, fmt.Errorf("%s.id duplicates entryRules[%d].id", path, prev)
		}
		if r.Side != SideLong && r.Side != SideShort {
			return nil, fmt.Errorf("%s.side must be LONG or SHORT", path)
		}
		if r.CooldownMin < 0 {
			return nil, fmt.Errorf("%s.cooldownMin must be >= 0", path)
		}
		if err := r.Trigger.validate(); err != nil {
			return nil, fmt.Errorf("%s.%w", path, err)
		}
		if r.Trigger != nil && r.Trigger.ProfitOnly {
			return nil, fmt.Errorf("%s.trigger.profitOnly is only valid for exits", path)
		}
		switch r.ConfirmClock {
		case "", "bar":
		case "event":
			if r.Trigger == nil {
				return nil, fmt.Errorf("%s.confirmClock event requires an explicit trigger", path)
			}
		default:
			return nil, fmt.Errorf("%s.confirmClock must be bar or event", path)
		}
		conditions.trigger, conditions.window = r.Trigger, windowPlan{}
		cr := CompiledRule{Rule: r}
		if r.When == nil && r.WhenExpr == "" {
			return nil, fmt.Errorf("%s must set exactly one of when / whenExpr", path)
		}
		cr.When, cr.Expr, err = conditions.pair(r.When, r.WhenExpr, path+".when")
		if err != nil {
			return nil, err
		}
		if r.ConfirmWithinBars < 0 || (r.Confirm != nil || r.ConfirmExpr != "") && r.ConfirmWithinBars < 1 {
			return nil, fmt.Errorf("%s.confirmWithinBars must be nonnegative and >= 1 when confirm is set", path)
		}
		conditions.observers = nil
		cr.Confirm, cr.ConfirmExpr, err = conditions.pair(r.Confirm, r.ConfirmExpr, path+".confirm")
		if err != nil {
			return nil, err
		}
		for j, stage := range r.Stages {
			step := fmt.Sprintf("%s.stages[%d]", path, j)
			if stage.WithinBars < 1 {
				return nil, fmt.Errorf("%s.withinBars must be >= 1", step)
			}
			if stage.When == nil && stage.WhenExpr == "" {
				return nil, fmt.Errorf("%s must set when or whenExpr", step)
			}
			when, expr, err := conditions.pair(stage.When, stage.WhenExpr, step+".when")
			if err != nil {
				return nil, err
			}
			cr.Stages = append(cr.Stages, CompiledStage{Stage: stage, When: when, Expr: expr})
		}
		cr.stageObservers = conditions.observers
		conditions.observers = nil
		cs.EntryByIdx[r.ID] = i
		cs.Entry = append(cs.Entry, cr)
		cs.noteEventWindow(r.Trigger, conditions.window)
	}
	cs.SortEntryByPriority()
	for i := range cs.Entry {
		cs.EntryByIdx[cs.Entry[i].Rule.ID] = i
	}
	if err := cs.compileWorkflow(&conditions, hasActEntry); err != nil {
		return nil, err
	}
	entryHistory := conditions.history
	cs.inputs = conditions.inputs
	conditions.inputs = nil
	conditions.history = 0
	conditions.compileExpr = formulas.compileExit
	if err := cs.compileMoves(&conditions, WorkflowClosePosition); err != nil {
		return nil, err
	}
	conditions.trigger, conditions.window = def.Exits.Trigger, windowPlan{}
	cs.ExitCond, cs.ExitExpr, err = conditions.pair(def.Exits.OnSignal, def.Exits.OnSignalExpr, "exits.onSignal")
	if err != nil {
		return nil, err
	}
	cs.exitWindow = conditions.window
	cs.primaryBars = conditions.primaryBars
	cs.needsBook = conditions.needsBook
	cs.noteEventWindow(def.Exits.Trigger, cs.exitWindow)
	if def.Exits.Intrabar {
		cs.noteEventWindow(&Trigger{Type: TriggerTrade}, windowPlan{})
	}
	cs.noteHistory(entryHistory, conditions.history)
	cs.exitInputs = conditions.inputs
	cs.inputs.merge(cs.exitInputs)
	if def.Position.ReverseOnOpposite {
		cs.exitInputs = cs.inputs
	}
	cs.noteMarketHistory()
	return cs, nil
}

func validateExits(e ExitRules) error {
	if e.Intrabar && e.StopLoss == nil && e.TakeProfit == nil && e.Trailing == nil {
		return fmt.Errorf("exits.intrabar 请至少配置止损、止盈或移动保护")
	}
	if err := e.Trigger.validate(); err != nil {
		return fmt.Errorf("exits.%w", err)
	}
	if e.Trigger != nil && e.OnSignal == nil && e.OnSignalExpr == "" {
		return fmt.Errorf("exits.trigger requires onSignal or onSignalExpr")
	}
	price := func(name string, r *PriceRule) error {
		if r == nil {
			return nil
		}
		if r.Mode != "percent" && r.Mode != "atr" {
			return fmt.Errorf("exits.%s.mode %q unsupported (percent|atr)", name, r.Mode)
		}
		if !formulaFinite(r.Value) || r.Value <= 0 {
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
	if e.Trailing != nil && (!formulaFinite(e.Trailing.ActivationPct) || !formulaFinite(e.Trailing.RetracePct) ||
		e.Trailing.ActivationPct <= 0 || e.Trailing.RetracePct <= 0) {
		return fmt.Errorf("exits.trailing activationPct/retracePct must be > 0")
	}
	if e.TimeStop != nil && e.TimeStop.Bars < 0 {
		return fmt.Errorf("exits.timeStop.bars must be >= 0")
	}
	for i, s := range e.ScaleOut {
		if !formulaFinite(s.AtPct) || !formulaFinite(s.Fraction) || s.AtPct <= 0 || s.Fraction <= 0 || s.Fraction > 1 {
			return fmt.Errorf("exits.scaleOut[%d] requires atPct>0 and 0<fraction<=1", i)
		}
	}
	return nil
}

const (
	maxConditionDepth = 20
	maxAtoms          = 200
)

// 所有条件共用同一份叶节点预算。整段表达式与树中的表达式叶节点走同一编译入口。
type conditionCompiler struct {
	primaryBars int
	needsBook   bool
	observers   []*compiledExpr
	trigger     *Trigger
	window      windowPlan
	inputs      marketInputs
	params      map[string]float64
	compileExpr func(string) (*compiledExpr, error)
	leaves      int
	history     int
}

func (cc *conditionCompiler) pair(cond *Condition, src, path string) (*CompiledCondition, *compiledExpr, error) {
	if cond != nil && src != "" {
		return nil, nil, fmt.Errorf("%s: cannot set both condition tree and expression", path)
	}
	if cond == nil && src == "" {
		return nil, nil, nil
	}
	if src != "" {
		cond = &Condition{Expr: src}
		path += "Expr"
	}
	tree, err := cc.tree(cond, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	if src != "" {
		return nil, tree.Expr, nil
	}
	return tree, nil, nil
}

func (cc *conditionCompiler) tree(c *Condition, depth int) (*CompiledCondition, error) {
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
	if c.Expr != "" {
		set++
	}
	if set != 1 {
		return nil, fmt.Errorf("condition must set exactly one of all/any/not/atom/expr")
	}
	out := &CompiledCondition{}
	if c.Atom != nil || c.Expr != "" {
		cc.leaves++
		if cc.leaves > maxAtoms {
			return nil, fmt.Errorf("too many atoms or expressions (max %d)", maxAtoms)
		}
	}
	switch {
	case c.Expr != "":
		ce, err := cc.compileExpr(c.Expr)
		if err != nil {
			return nil, err
		}
		out.Kind, out.Expr = "expr", ce
		cc.needsBook = cc.needsBook || ce.holder.needsBook
		if len(ce.holder.observations) != 0 || len(ce.holder.observeVars) != 0 {
			cc.observers = append(cc.observers, ce)
		}
		if ce.holder.needsEvent && cc.trigger == nil {
			return nil, fmt.Errorf("event expressions require an explicit trigger")
		}
		if ce.holder.needsFeature && cc.trigger.Type != TriggerExternal {
			return nil, fmt.Errorf("feature() 只能用于外部模型触发的条件")
		}
		if ce.holder.needsValue {
			switch cc.trigger.Type {
			case TriggerTrade:
				cc.window.tradeValue = true
			case TriggerMark, TriggerFill, TriggerPosition, TriggerFunding:
			default:
				return nil, fmt.Errorf("当前触发事件不提供 eventValue")
			}
		}
		if ce.holder.window.ms > 0 {
			if cc.trigger == nil || cc.trigger.Type != TriggerTrade && cc.trigger.Type != TriggerMark {
				return nil, fmt.Errorf("rolling price windows require a trade or mark trigger")
			}
			if ce.holder.window.volume && cc.trigger.Type != TriggerTrade {
				return nil, fmt.Errorf("按时间计算 volumeRatio 需要最新成交事件")
			}
			cc.window = cc.window.merge(ce.holder.window)
		}
		cc.inputs.merge(ce.holder.inputs)
		cc.noteHistory(ce.holder.historyPlan)
	case c.Atom != nil:
		a, err := compileAtom(c.Atom, cc.params)
		if err != nil {
			return nil, err
		}
		out.Kind, out.Atom = "atom", a
		cc.needsBook = cc.needsBook || a.Indicator == "spreadPct" || a.RightInd == "spreadPct"
		h := historyPlan{history: a.window()}
		h.noteIndicator(a.Indicator, a.Params, a.OutputIdx)
		h.noteIndicator(a.RightInd, a.RightParams, a.RightOutputIdx)
		cc.noteHistory(h)
	case c.Not != nil:
		ch, err := cc.tree(c.Not, depth+1)
		if err != nil {
			return nil, fmt.Errorf("not: %w", err)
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
			ch, err := cc.tree(&kids[i], depth+1)
			if err != nil {
				return nil, fmt.Errorf("%s[%d]: %w", out.Kind, i, err)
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
	if a.BarsAgo < 0 || a.LeftBarsAgo < 0 || a.RightBarsAgo < 0 ||
		a.LeftBarsAgo > math.MaxInt-a.BarsAgo || a.RightBarsAgo > math.MaxInt-a.BarsAgo {
		return nil, fmt.Errorf("barsAgo, leftBarsAgo and rightBarsAgo must be nonnegative valid offsets")
	}
	leftOffset, rightOffset := a.BarsAgo+a.LeftBarsAgo, a.BarsAgo+a.RightBarsAgo
	cross := a.Op == "crossUp" || a.Op == "crossDown"
	if def.LiveOnly && (cross || leftOffset > 0) {
		return nil, fmt.Errorf("%s has no historical values", def.Name)
	}
	if a.RightBarsAgo != 0 && a.Value.Indicator == nil {
		return nil, fmt.Errorf("rightBarsAgo requires an indicator")
	}
	if a.Value.Const != nil && a.Value.Param != "" || a.Value.Indicator != nil && (a.Value.Const != nil || a.Value.Param != "") {
		return nil, fmt.Errorf("value must set exactly one of const/param/indicator")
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
		Op: a.Op, BarsAgo: a.BarsAgo, LeftBarsAgo: a.LeftBarsAgo, RightBarsAgo: a.RightBarsAgo,
	}
	leftDesc := indicatorDesc(def, params, outIdx)
	if leftOffset > 0 {
		leftDesc += fmt.Sprintf("(%d根前)", leftOffset)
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
		if rd.LiveOnly && (cross || rightOffset > 0) {
			return nil, fmt.Errorf("%s has no historical values", rd.Name)
		}
		rightDesc = indicatorDesc(rd, rp, roi)
		if rightOffset > 0 {
			rightDesc += fmt.Sprintf("(%d根前)", rightOffset)
		}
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
		name = strings.TrimSuffix(name, "（实时快照）")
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
		b.WriteString(strconv.FormatFloat(params[k], 'g', -1, 64))
		b.WriteByte(';')
	}
	return b.String()
}
