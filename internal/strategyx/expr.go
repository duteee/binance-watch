package strategyx

import (
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/checker"
	"github.com/expr-lang/expr/compiler"
	"github.com/expr-lang/expr/conf"
	"github.com/expr-lang/expr/file"
	"github.com/expr-lang/expr/parser"
	"github.com/expr-lang/expr/parser/utils"
	"github.com/expr-lang/expr/vm"
)

// 公式只向 expr 的虚拟机提供标量和布尔值。历史序列仅由编译器识别，
// 不能通过切片、反射、容器或内置集合函数绕过下标和预热检查。
const (
	maxFormulaBytes     = 4096
	maxFormulaNodes     = 256
	maxFormulaVariables = 64
)

type formulaScope struct {
	observationCount int
	inputs           marketInputs
	def              *Strategy
	outputs          map[string]formulaOutput
	variables        map[string]*compiledExpr
	visiting         map[string]bool
	seriesByKey      map[string]*formulaSeries
}

type formulaOutput struct {
	def   IndicatorDef
	index int
}

func newFormulaScope(def *Strategy) (*formulaScope, error) {
	return prepareFormulas(def, false)
}

func prepareFormulas(def *Strategy, exitsOnly bool) (*formulaScope, error) {
	if len(def.Variables) > maxFormulaVariables {
		return nil, fmt.Errorf("variables: max %d", maxFormulaVariables)
	}
	s := &formulaScope{
		def:         def,
		outputs:     make(map[string]formulaOutput),
		variables:   make(map[string]*compiledExpr),
		visiting:    make(map[string]bool),
		seriesByKey: make(map[string]*formulaSeries),
	}
	for _, d := range ListIndicators() {
		for i, name := range d.ExprNames {
			if _, dup := s.outputs[name]; dup {
				return nil, fmt.Errorf("duplicate indicator formula name %q", name)
			}
			s.outputs[name] = formulaOutput{d, i}
		}
	}
	for _, alias := range []string{"sma", "SMA"} {
		s.outputs[alias] = s.outputs["ma"]
	}
	if err := s.prepareInputs(exitsOnly); err != nil {
		return nil, err
	}
	// 历史持仓可能包含与离场无关的旧参数或草稿公式，只校验被离场实际引用的依赖。
	if exitsOnly {
		return s, nil
	}
	for _, name := range slices.Sorted(maps.Keys(def.Params)) {
		if !validFormulaName(name) || !formulaFinite(def.Params[name]) {
			return nil, fmt.Errorf("params.%s: expected valid name and finite number", name)
		}
	}
	names := slices.Sorted(maps.Keys(def.Variables))
	for _, name := range names {
		if !validFormulaName(name) || s.reserved(name) {
			return nil, fmt.Errorf("variables.%s: invalid or reserved name", name)
		}
	}
	// 深度优先编译保证正向引用可用，也检查未被规则引用的变量。
	for _, name := range names {
		if _, err := s.variable(name); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func validFormulaName(name string) bool {
	return len(name) <= 64 && !strings.Contains(name, "$") && utils.IsValidIdentifier(name)
}

func (s *formulaScope) reserved(name string) bool {
	// 旧策略仍可使用同名变量。事件策略中字段选择器和公式必须指向同一事实。
	if (name == "price" || name == "eventValue") && s.def.UsesEvents() {
		return true
	}
	// 新指标仍允许旧策略的同名变量和行情引用，函数调用与裸变量可区分。
	switch strings.TrimSuffix(name, "S") {
	case "vwap", "mfi", "roc", "obv", "stddev", "bollWidth":
		return false
	}
	switch name {
	case "true", "false", "nil", "let", "if", "else", "and", "or", "not", "in", "matches", "contains", "startsWith", "endsWith",
		"idx", "i", "prevClose", "entryPrice", "barsHeld", "pnlPct", "isLong", "isShort", "peak", "trough", "scaledOut",
		"crossUp", "crossDown", "smaOn", "smaOnS", "emaOn", "emaOnS", "len", "first", "last":
		return true
	}
	_, indicator := s.outputs[strings.TrimSuffix(name, "S")]
	_, scalar := s.outputs[name]
	return indicator || scalar || numericFunctions[name] != nil || name == "min" || name == "max"
}

func (s *formulaScope) variable(name string) (*compiledExpr, error) {
	if v := s.variables[name]; v != nil {
		return v, nil
	}
	src, ok := s.def.Variables[name]
	if !ok {
		return nil, fmt.Errorf("unknown variable %q", name)
	}
	if !validFormulaName(name) || s.reserved(name) {
		return nil, fmt.Errorf("variables.%s: invalid or reserved name", name)
	}
	if s.visiting[name] {
		return nil, fmt.Errorf("cyclic variable reference %q", name)
	}
	s.visiting[name] = true
	v, err := s.build(src)
	delete(s.visiting, name)
	if err != nil {
		return nil, fmt.Errorf("variables.%s: %w", name, err)
	}
	s.variables[name] = v
	return v, nil
}

func compileExprStr(src string) (*compiledExpr, error) {
	s, err := newFormulaScope(&Strategy{})
	if err != nil {
		return nil, err
	}
	return s.compile(src)
}

func (s *formulaScope) compile(src string) (*compiledExpr, error) {
	ce, err := s.compileExit(src)
	if err == nil && ce.holder.needsPosition {
		return nil, fmt.Errorf("position values are only available in exit expressions")
	}
	return ce, err
}

func (s *formulaScope) compileExit(src string) (*compiledExpr, error) {
	ce, err := s.build(src)
	if err != nil {
		return nil, err
	}
	if ce.prog.Node().Type().Kind() != reflect.Bool {
		return nil, fmt.Errorf("expression must return bool")
	}
	return ce, nil
}

type formulaBuilder struct {
	*formulaScope
	cfg      *conf.Config
	source   file.Source
	holder   *exprHolder
	branches []*ast.ConditionalNode
	visited  int
}

func (s *formulaScope) build(src string) (*compiledExpr, error) {
	if len(src) > maxFormulaBytes || strings.TrimSpace(src) == "" {
		return nil, fmt.Errorf("formula must contain 1..%d bytes", maxFormulaBytes)
	}
	cfg := conf.New(map[string]any{})
	cfg.MaxNodes = maxFormulaNodes
	expr.DisableAllBuiltins()(cfg)
	cfg.Builtins = nil
	tree, err := parser.ParseWithConfig(src, cfg)
	if err != nil {
		return nil, err
	}
	b := &formulaBuilder{formulaScope: s, cfg: cfg, source: tree.Source, holder: &exprHolder{}}
	if err := b.lower(&tree.Node); err != nil {
		return nil, err
	}
	t, err := checker.Check(tree, cfg)
	if err != nil {
		return nil, err
	}
	if t.Kind() != reflect.Bool && t.Kind() != reflect.Float64 {
		return nil, fmt.Errorf("formula must return a number or bool")
	}
	for _, branch := range b.branches {
		if branch.Exp1.Type() != branch.Exp2.Type() {
			return nil, fmt.Errorf("conditional branches must have the same type")
		}
	}
	prog, err := compiler.Compile(tree, cfg)
	if err != nil {
		return nil, err
	}
	return &compiledExpr{holder: b.holder, prog: prog, src: src}, nil
}

// 每个程序有自己的持有器。变量程序间没有环，按需求值，短路分支不读取缺失数据。
// 逻辑运算的两侧分别编译，与同一份只读求值上下文绑定。左侧缺数据时，
// 右侧的真可确定 OR，右侧的假可确定 AND，避免交换条件顺序改变结果。
func (b *formulaBuilder) logical(node *ast.Node, n *ast.BinaryNode) error {
	operand := func(child ast.Node) (*vm.Program, error) {
		tree := &parser.Tree{Node: child, Source: b.source}
		t, err := checker.Check(tree, b.cfg)
		if err != nil {
			return nil, err
		}
		if t.Kind() != reflect.Bool {
			return nil, fmt.Errorf("%s expects two boolean conditions", n.Operator)
		}
		return compiler.Compile(tree, b.cfg)
	}
	left, err := operand(n.Left)
	if err != nil {
		return err
	}
	right, err := operand(n.Right)
	if err != nil {
		return err
	}
	decisive := n.Operator == "||" || n.Operator == "or"
	b.read(node, true, func(f *formulaFrame) (any, error) {
		l, lerr := expr.Run(left, nil)
		if lerr == nil && l == decisive {
			return decisive, nil
		}
		r, rerr := expr.Run(right, nil)
		if lerr == nil {
			return r, rerr
		}
		if rerr == nil && r == decisive {
			f.ev.warnExpr(lerr)
			return decisive, nil
		}
		return nil, lerr
	})
	return nil
}

// 缓存只存活于一次规则求值，避免同一根 K 线重新绑定持仓或快照后读到旧值。
type exprHolder struct {
	historyPlan
	needsEvent    bool
	needsFeature  bool
	needsValue    bool
	window        windowPlan
	observations  []eventObservation
	observeVars   []*compiledExpr
	inputs        marketInputs
	frame         *formulaFrame
	needsPosition bool
	needsSnapshot bool
	needsBook     bool
}

type formulaFrame struct {
	ev   *Evaluator
	idx  int
	memo map[*compiledExpr]formulaResult
}

func (ce *compiledExpr) run(f *formulaFrame) (any, error) {
	return ce.evaluate(f, false)
}

func (ce *compiledExpr) evaluate(f *formulaFrame, observeOnly bool) (any, error) {
	if ce.holder.needsEvent && (f.ev.event == nil || f.ev.event.rule == nil || f.ev.event.stream == nil) {
		return nil, fmt.Errorf("公式缺少事件上下文")
	}
	ce.mu.Lock()
	defer ce.mu.Unlock()
	ce.holder.frame = f
	defer func() { ce.holder.frame = nil }()
	// 逻辑短路不应跳过持续时间的采样，否则会把缺失的一段误认为一直成立。
	if f.ev.event != nil {
		for _, v := range ce.holder.observeVars {
			f.variable(v)
		}
		for _, p := range ce.holder.observations {
			f.ev.event.observe(p)
		}
	}
	if observeOnly {
		return nil, nil
	}
	return expr.Run(ce.prog, nil)
}

func (ce *compiledExpr) eval(ev *Evaluator, idx int) (bool, error) {
	if ev == nil || idx < 0 && ev.event == nil || idx >= len(ev.Candles) {
		return false, fmt.Errorf("bar %d unavailable", idx)
	}
	out, err := ce.run(&formulaFrame{ev: ev, idx: idx})
	if err != nil {
		return false, err
	}
	v, ok := out.(bool)
	if !ok {
		return false, fmt.Errorf("expression must return bool, got %T", out)
	}
	return v, nil
}

type formulaResult struct {
	value any
	err   error
}

func (f *formulaFrame) variable(v *compiledExpr) (any, error) {
	if saved, ok := f.memo[v]; ok {
		return saved.value, saved.err
	}
	val, err := v.run(f)
	if f.memo == nil {
		f.memo = make(map[*compiledExpr]formulaResult)
	}
	f.memo[v] = formulaResult{val, err}
	return val, err
}

func formulaFinite(n float64) bool { return !math.IsNaN(n) && !math.IsInf(n, 0) }

func formulaNumber(n float64) (any, error) {
	if !formulaFinite(n) {
		return nil, fmt.Errorf("公式运算结果不是有限数")
	}
	return n, nil
}

// 用有类型的只读函数替换原节点，保留原表达式的位置供 VM 报错。
func (b *formulaBuilder) bind(node *ast.Node, signature any, fn func(...any) (any, error), args ...ast.Node) {
	name := fmt.Sprintf("__read%d", len(b.cfg.Functions))
	expr.Function(name, fn, signature)(b.cfg)
	ast.Patch(node, &ast.CallNode{Callee: &ast.IdentifierNode{Value: name}, Arguments: args})
}

func (b *formulaBuilder) read(node *ast.Node, boolean bool, fn func(*formulaFrame) (any, error)) {
	h := b.holder
	var signature any = new(func() float64)
	if boolean {
		signature = new(func() bool)
	}
	b.bind(node, signature, func(...any) (any, error) { return fn(h.frame) })
}

func (b *formulaBuilder) identifier(node *ast.Node, name string) error {
	// 老策略可能已把 price 用作变量或行情引用，仍按原定义解释。
	if _, exists := b.def.Variables[name]; !exists && b.inputs[name] == nil && (name == "price" || name == "eventValue") {
		return b.eventField(node, name, "")
	}
	switch name {
	case "idx", "i":
		b.holder.windowRelative = true
		b.read(node, false, func(f *formulaFrame) (any, error) { return float64(f.idx), nil })
	case "prevClose":
		b.holder.noteWindow(2)
		b.read(node, false, func(f *formulaFrame) (any, error) {
			if f.idx <= 0 {
				return nil, fmt.Errorf("缺少前一根 K 线，无法读取 prevClose")
			}
			return formulaNumber(f.ev.Candles[f.idx-1].Close)
		})
	case "entryPrice", "barsHeld", "pnlPct", "isLong", "isShort", "peak", "trough":
		b.holder.needsPosition = true
		b.read(node, name == "isLong" || name == "isShort", func(f *formulaFrame) (any, error) { return f.positionValue(name) })
	default:
		if strings.HasPrefix(name, "$") {
			v, ok := b.def.Params[name[1:]]
			if !ok || !formulaFinite(v) {
				return fmt.Errorf("unknown strategy param %q", name)
			}
			ast.Patch(node, &ast.FloatNode{Value: v})
			return nil
		}
		_, variable := b.def.Variables[name]
		if out, ok := b.outputs[name]; ok && len(out.def.Params) == 0 && !variable && b.inputs[name] == nil {
			return b.indicator(node, name, nil)
		}
		if dep, ok := b.inputs[name]; ok {
			return b.readInput(node, dep)
		}
		v, err := b.variable(name)
		if err != nil {
			return err
		}
		b.holder.needsPosition = b.holder.needsPosition || v.holder.needsPosition
		b.holder.needsSnapshot = b.holder.needsSnapshot || v.holder.needsSnapshot
		b.holder.needsBook = b.holder.needsBook || v.holder.needsBook
		b.holder.needsEvent = b.holder.needsEvent || v.holder.needsEvent
		b.holder.needsFeature = b.holder.needsFeature || v.holder.needsFeature
		b.holder.needsValue = b.holder.needsValue || v.holder.needsValue
		b.holder.window = b.holder.window.merge(v.holder.window)
		if len(v.holder.observations) > 0 || len(v.holder.observeVars) > 0 {
			b.holder.observeVars = append(b.holder.observeVars, v)
		}
		b.holder.inputs.merge(v.holder.inputs)
		b.holder.inheritHistory(v.holder.historyPlan)
		b.read(node, v.prog.Node().Type().Kind() == reflect.Bool, func(f *formulaFrame) (any, error) {
			return f.variable(v)
		})
	}
	return nil
}

func (f *formulaFrame) positionValue(name string) (any, error) {
	p := f.ev.position
	if p == nil || p.EntryPrice <= 0 || !formulaFinite(p.EntryPrice) || (p.Side != SideLong && p.Side != SideShort) {
		return nil, fmt.Errorf("缺少有效持仓信息")
	}
	switch name {
	case "isLong":
		return p.Side == SideLong, nil
	case "isShort":
		return p.Side == SideShort, nil
	case "entryPrice":
		return p.EntryPrice, nil
	case "barsHeld":
		if e := f.ev.event; e != nil {
			return float64(max(0, e.mainIdx-p.EntryIdx)), nil
		}
		return float64(max(0, f.idx-p.EntryIdx)), nil
	case "pnlPct":
		if e := f.ev.event; e != nil {
			return formulaNumber(pnlPctOf(p.Side, p.EntryPrice, e.input.Price))
		}
		return formulaNumber(pnlPctOf(p.Side, p.EntryPrice, f.ev.Candles[f.idx].Close))
	case "peak":
		if p.Peak > 0 {
			return formulaNumber(p.Peak)
		}
	case "trough":
		if p.Trough > 0 {
			return formulaNumber(p.Trough)
		}
	}
	return nil, fmt.Errorf("缺少持仓字段 %s", name)
}
