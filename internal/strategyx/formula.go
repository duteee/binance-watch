package strategyx

import (
	"fmt"
	"math"
	"reflect"
	"strings"

	"binance-trader/internal/modelsignal"

	"github.com/expr-lang/expr/ast"
)

// 仅允许数值与布尔运算。所有数字统一为 float64，比较前检查运算结果，
// 避免 NaN != 0 或 !(NaN > 0) 被误判命中。
func (b *formulaBuilder) lower(node *ast.Node) error {
	// 解析器可能让多个分支共享同一个子树，转译时也限制展开后的规模。
	b.visited++
	if b.visited > maxFormulaNodes {
		return fmt.Errorf("formula exceeds %d nodes", maxFormulaNodes)
	}
	switch n := (*node).(type) {
	case *ast.BoolNode, *ast.FloatNode:
		return nil
	case *ast.IntegerNode:
		ast.Patch(node, &ast.FloatNode{Value: float64(n.Value)})
	case *ast.IdentifierNode:
		return b.identifier(node, n.Value)
	case *ast.ConditionalNode:
		b.branches = append(b.branches, n)
		for _, branch := range []*ast.Node{&n.Cond, &n.Exp1, &n.Exp2} {
			if err := b.lower(branch); err != nil {
				return err
			}
		}
	case *ast.UnaryNode:
		switch n.Operator {
		case "-", "+", "!", "not":
			return b.lower(&n.Node)
		default:
			return fmt.Errorf("unsupported unary operator %q", n.Operator)
		}
	case *ast.BinaryNode:
		if err := b.lower(&n.Left); err != nil {
			return err
		}
		if err := b.lower(&n.Right); err != nil {
			return err
		}
		switch n.Operator {
		case "&&", "and", "||", "or":
			return b.logical(node, n)
		case "==", "!=", ">", ">=", "<", "<=":
			return nil
		case "+", "-", "*", "/", "**", "^":
			b.bind(node, new(func(float64) float64), func(args ...any) (any, error) {
				return formulaNumber(args[0].(float64))
			}, n)
		case "%":
			b.bind(node, new(func(float64, float64) float64), func(args ...any) (any, error) {
				return formulaNumber(math.Mod(args[0].(float64), args[1].(float64)))
			}, n.Left, n.Right)
		default:
			return fmt.Errorf("unsupported binary operator %q", n.Operator)
		}
	case *ast.MemberNode:
		if n.Optional || n.Method {
			return fmt.Errorf("only series[index] is supported")
		}
		s, err := b.seriesArgument(n.Node)
		if err != nil {
			return err
		}
		offset := 0
		relative := false
		if id, ok := n.Property.(*ast.IdentifierNode); ok {
			relative = id.Value == "idx" || id.Value == "i"
		}
		if op, ok := n.Property.(*ast.BinaryNode); ok && op.Operator == "-" {
			if id, ok := op.Left.(*ast.IdentifierNode); ok && (id.Value == "idx" || id.Value == "i") {
				if v, err := b.constant(op.Right); err == nil && v >= 0 && v < math.MaxInt32 && math.Trunc(v) == v {
					offset = int(v)
					relative = true
				}
			}
		}
		b.holder.noteWindow(s.window() + offset)
		windowRelative := b.holder.windowRelative
		if err := b.lower(&n.Property); err != nil {
			return err
		}
		// idx - 常量只依赖固定长度的历史。其他下标可能依赖整个可见窗口。
		b.holder.windowRelative = windowRelative || !relative
		h := b.holder
		b.bind(node, new(func(float64) float64), func(args ...any) (any, error) {
			idx := args[0].(float64)
			if idx < 0 || idx > float64(h.frame.idx) || math.Trunc(idx) != idx {
				return nil, fmt.Errorf("序列下标必须为 0 到 idx 之间的整数")
			}
			return s.at(h.frame, int(idx))
		}, n.Property)
	case *ast.CallNode:
		id, ok := n.Callee.(*ast.IdentifierNode)
		if !ok {
			return fmt.Errorf("expected a named function")
		}
		return b.call(node, id.Value, n.Arguments)
	default:
		return fmt.Errorf("unsupported formula syntax %T", n)
	}
	return nil
}

var numericFunctions = map[string]func(float64) float64{
	"abs": math.Abs, "ceil": math.Ceil, "floor": math.Floor, "round": math.Round,
	"sqrt": math.Sqrt, "log": math.Log, "int": math.Trunc, "float": func(v float64) float64 { return v },
}

func (b *formulaBuilder) call(node *ast.Node, name string, args []ast.Node) error {
	if len(args) > 0 {
		if _, str := args[0].(*ast.StringNode); str {
			switch name {
			case "changePct", "highest", "lowest", "volumeRatio":
				return b.eventWindow(node, name, args)
			}
		}
	}
	switch name {
	case "feature":
		if len(args) == 1 {
			if key, ok := args[0].(*ast.StringNode); ok && modelsignal.ValidName(key.Value) {
				return b.eventField(node, name, key.Value)
			}
		}
		return fmt.Errorf("feature expects a quoted feature name")
	case "sustained", "occurred", "cooldown":
		return b.eventTime(node, name, args)
	case "crossUp", "crossDown":
		if len(args) != 2 {
			return fmt.Errorf("%s expects two operands", name)
		}
		a, err := b.crossOperand(args[0])
		if err != nil {
			return err
		}
		c, err := b.crossOperand(args[1])
		if err != nil {
			return err
		}
		if a.fixed != nil && c.fixed != nil {
			return fmt.Errorf("%s requires at least one series", name)
		}
		b.holder.noteWindow(max(a.window(), c.window()) + 1)
		b.read(node, true, func(f *formulaFrame) (any, error) {
			prevA, err := a.at(f, f.idx-1)
			if err != nil {
				return nil, err
			}
			prevB, err := c.at(f, f.idx-1)
			if err != nil {
				return nil, err
			}
			curA, err := a.at(f, f.idx)
			if err != nil {
				return nil, err
			}
			curB, err := c.at(f, f.idx)
			if err != nil {
				return nil, err
			}
			if name == "crossUp" {
				return prevA <= prevB && curA > curB, nil
			}
			return prevA >= prevB && curA < curB, nil
		})
	case "len", "first", "last":
		if len(args) != 1 {
			return fmt.Errorf("%s expects one series", name)
		}
		s, err := b.seriesArgument(args[0])
		if err != nil {
			return err
		}
		if name != "len" {
			b.holder.noteWindow(s.window())
		}
		if name != "last" {
			b.holder.windowRelative = true
		}
		b.read(node, false, func(f *formulaFrame) (any, error) {
			switch name {
			case "len":
				return float64(f.idx + 1), nil
			case "first":
				return s.at(f, 0)
			default:
				return s.at(f, f.idx)
			}
		})
	case "scaledOut":
		if len(args) != 1 {
			return fmt.Errorf("scaledOut expects one stage number")
		}
		stage, err := b.constant(args[0])
		if err != nil {
			return err
		}
		if stage != math.Trunc(stage) || stage < 1 || stage > float64(len(b.def.Exits.ScaleOut)) {
			return fmt.Errorf("scaledOut expects a declared stage number starting at 1")
		}
		b.holder.needsPosition = true
		b.read(node, true, func(f *formulaFrame) (any, error) {
			if f.ev.position == nil || f.ev.position.ScaleOutFilled == nil {
				return nil, fmt.Errorf("缺少持仓分批止盈成交记录")
			}
			return f.ev.position.ScaleOutFilled[int(stage)-1], nil
		})
	case "min", "max":
		if len(args) != 2 {
			return fmt.Errorf("%s expects two numbers", name)
		}
		for i := range args {
			if err := b.lower(&args[i]); err != nil {
				return err
			}
		}
		b.bind(node, new(func(float64, float64) float64), func(args ...any) (any, error) {
			a, c := args[0].(float64), args[1].(float64)
			if name == "min" {
				return math.Min(a, c), nil
			}
			return math.Max(a, c), nil
		}, args...)
	default:
		fn := numericFunctions[name]
		if fn == nil {
			return b.indicator(node, name, args)
		}
		if len(args) != 1 {
			return fmt.Errorf("%s expects one number", name)
		}
		if err := b.lower(&args[0]); err != nil {
			return err
		}
		b.bind(node, new(func(float64) float64), func(args ...any) (any, error) {
			return formulaNumber(fn(args[0].(float64)))
		}, args...)
	}
	return nil
}

func (b *formulaBuilder) constant(n ast.Node) (float64, error) {
	switch v := n.(type) {
	case *ast.IntegerNode:
		return float64(v.Value), nil
	case *ast.FloatNode:
		return v.Value, nil
	case *ast.IdentifierNode:
		if strings.HasPrefix(v.Value, "$") {
			if p, ok := b.def.Params[v.Value[1:]]; ok {
				return p, nil
			}
			return 0, fmt.Errorf("unknown strategy param %q", v.Value)
		}
	case *ast.UnaryNode:
		if v.Operator == "+" || v.Operator == "-" {
			x, err := b.constant(v.Node)
			if v.Operator == "-" {
				x = -x
			}
			return x, err
		}
	}
	return 0, fmt.Errorf("expected a numeric literal or $parameter")
}

func (b *formulaBuilder) indicator(node *ast.Node, name string, args []ast.Node) error {
	if out, ok := b.outputs[name]; ok && out.def.LiveOnly {
		b.holder.needsSnapshot = true
		b.holder.needsBook = b.holder.needsBook || out.def.Name == "spreadPct"
		if len(args) != 0 {
			return fmt.Errorf("%s expects no arguments", name)
		}
		b.read(node, false, func(f *formulaFrame) (any, error) {
			v, ok := f.ev.Extra[out.def.Name]
			if !ok || !formulaFinite(v) {
				return nil, fmt.Errorf("缺少实时快照指标 %s", name)
			}
			return v, nil
		})
		return nil
	}
	s, err := b.series(name, args)
	if err != nil {
		return err
	}
	b.holder.noteWindow(s.window())
	b.read(node, false, func(f *formulaFrame) (any, error) { return s.at(f, f.idx) })
	return nil
}

// 与表单中的交叉规则一致，允许一侧使用固定数值或策略参数。
func (b *formulaBuilder) crossOperand(node ast.Node) (*formulaSeries, error) {
	if value, err := b.constant(node); err == nil && formulaFinite(value) {
		return &formulaSeries{fixed: &value, name: "constant"}, nil
	}
	return b.seriesArgument(node)
}

// 历史引用只允许纯行情数值公式，不能把本次持仓或盘口回填到过去。
func (b *formulaBuilder) seriesArgument(node ast.Node) (*formulaSeries, error) {
	if id, ok := node.(*ast.IdentifierNode); ok {
		if b.inputs[id.Value] != nil {
			return nil, fmt.Errorf("%s is an aligned value, use history inside the source or ranking expression", id.Value)
		}
		if _, exists := b.def.Variables[id.Value]; exists {
			v, err := b.variable(id.Value)
			if err != nil {
				return nil, err
			}
			if v.holder.needsPosition || v.holder.needsSnapshot || len(v.holder.inputs) > 0 || v.prog.Node().Type().Kind() != reflect.Float64 {
				return nil, fmt.Errorf("%s must be a numeric formula based on K lines only", id.Value)
			}
			b.holder.inheritHistory(v.holder.historyPlan)
			return b.intern(&formulaSeries{key: "@variable:" + id.Value, name: id.Value, variable: v})
		}
	}
	if call, ok := node.(*ast.CallNode); ok {
		if fn, ok := call.Callee.(*ast.IdentifierNode); ok && strings.HasSuffix(fn.Value, "S") {
			return b.series(strings.TrimSuffix(fn.Value, "S"), call.Arguments)
		}
	}
	return nil, fmt.Errorf("expected a numeric K-line formula or a series call such as maS(5)")
}

func (b *formulaBuilder) series(name string, args []ast.Node) (*formulaSeries, error) {
	if name == "smaOn" || name == "emaOn" {
		if len(args) != 2 {
			return nil, fmt.Errorf("%s expects (series, period)", name)
		}
		input, err := b.seriesArgument(args[0])
		if err != nil {
			return nil, err
		}
		period, err := b.constant(args[1])
		if err != nil {
			return nil, err
		}
		if period != math.Trunc(period) || period < 1 || period > maxIndicatorPeriod {
			return nil, fmt.Errorf("%s expects an integer period in 1..%d", name, maxIndicatorPeriod)
		}
		key := fmt.Sprintf("@%s(%s#%d,%d)", name, input.key, input.output, int(period))
		if name == "emaOn" {
			b.holder.seedBars = max(b.holder.seedBars, 10*int(period))
		}
		return b.intern(&formulaSeries{key: key, name: name, source: input, period: int(period)})
	}
	out, ok := b.outputs[name]
	if !ok || out.def.LiveOnly {
		return nil, fmt.Errorf("unknown indicator function %q", name)
	}
	d := out.def
	if len(args) > len(d.Params) {
		return nil, fmt.Errorf("%s accepts at most %d arguments", name, len(d.Params))
	}
	values := make(map[string]ParamValue, len(args))
	for i, arg := range args {
		v, err := b.constant(arg)
		if err != nil {
			return nil, fmt.Errorf("%s param %s: %w", name, d.Params[i].Name, err)
		}
		values[d.Params[i].Name] = ParamValue{Num: v}
	}
	params, err := d.resolveParams(values, b.def.Params)
	if err != nil {
		return nil, err
	}
	key := d.Name + "|" + paramKey(params)
	b.holder.noteIndicator(d.Name, params, out.index)
	return b.intern(&formulaSeries{key: key, name: d.Name, params: params, output: out.index})
}

type formulaSeries struct {
	key, name string
	params    map[string]float64
	output    int
	source    *formulaSeries
	variable  *compiledExpr
	fixed     *float64
	period    int
}

// 一条表达式可引用多列，按整个策略限制不同列的数量，避免展开后占用过多缓存。
func (s *formulaScope) intern(series *formulaSeries) (*formulaSeries, error) {
	key := fmt.Sprintf("%s#%d", series.key, series.output)
	if existing := s.seriesByKey[key]; existing != nil {
		return existing, nil
	}
	if len(s.seriesByKey) >= maxAtoms {
		return nil, fmt.Errorf("too many formula series (max %d)", maxAtoms)
	}
	s.seriesByKey[key] = series
	return series, nil
}

// 与条件树共用原始指标缓存。嵌套均线只在首次访问时按因果顺序计算一次，
// 完整列只供内部指标计算使用，用户公式没有获得切片或修改缓存的入口。
func (s *formulaSeries) compute(ev *Evaluator) ([]float64, error) {
	if cached, ok := ev.derived[s]; ok {
		return cached, nil
	}
	if s.variable != nil {
		// 每一项都按自己的下标求值，隔离该列计算期间未被请求的诊断信息。
		market := &Evaluator{Candles: ev.Candles, cache: ev.cache, derived: ev.derived}
		values := nanSeries(len(ev.Candles))
		for i := range values {
			result, err := s.variable.run(&formulaFrame{ev: market, idx: i})
			if n, ok := result.(float64); err == nil && ok && formulaFinite(n) {
				values[i] = n
			}
		}
		ev.derived[s] = values
		return values, nil
	}
	if s.source == nil {
		if cached, ok := ev.cache[s.key]; ok && s.output < len(cached) {
			return cached[s.output], nil
		}
		cols, _, err := ev.series(s.name, s.params)
		if err != nil {
			return nil, err
		}
		if s.output >= len(cols) {
			return nil, fmt.Errorf("%s output %d unavailable", s.name, s.output)
		}
		return cols[s.output], nil
	}
	src, err := s.source.compute(ev)
	if err != nil {
		return nil, err
	}
	smooth := smaSeries
	if s.name == "emaOn" {
		smooth = emaSeries
	}
	values := smooth(src, s.period)
	ev.derived[s] = values
	return values, nil
}

func (s *formulaSeries) at(f *formulaFrame, idx int) (float64, error) {
	if idx < 0 || idx > f.idx {
		return 0, fmt.Errorf("%s 需要更多历史 K 线", s.name)
	}
	if s.fixed != nil {
		return *s.fixed, nil
	}
	col, err := s.compute(f.ev)
	if err != nil {
		return 0, err
	}
	if idx >= len(col) || !formulaFinite(col[idx]) {
		return 0, fmt.Errorf("%s 预热不足或数据缺失", s.name)
	}
	return col[idx], nil
}
