package strategyx

import (
	"fmt"
	"math"
	"reflect"
	"time"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/checker"
	"github.com/expr-lang/expr/compiler"
	"github.com/expr-lang/expr/parser"
	"github.com/expr-lang/expr/vm"
)

func eventDuration(arg ast.Node) (int64, error) {
	if s, ok := arg.(*ast.StringNode); ok {
		d, err := time.ParseDuration(s.Value)
		if err == nil && d >= time.Second && d <= 24*time.Hour && d%time.Millisecond == 0 {
			return d.Milliseconds(), nil
		}
	}
	return 0, fmt.Errorf("expected a quoted duration between 1s and 24h")
}

// 事件值和持仓、盘口一样不能用于历史序列、行情引用或横截面打分。
func (b *formulaBuilder) eventField(node *ast.Node, name, key string) error {
	b.holder.needsEvent, b.holder.needsSnapshot = true, true
	b.holder.needsFeature = b.holder.needsFeature || name == "feature"
	b.holder.needsValue = b.holder.needsValue || name == "eventValue"
	b.read(node, false, func(f *formulaFrame) (any, error) {
		event := f.ev.event.input
		switch name {
		case "price":
			return formulaNumber(event.Price)
		case "eventValue":
			if event.Value != nil {
				return formulaNumber(*event.Value)
			}
		case "feature":
			if v, ok := event.Features[key]; ok {
				return formulaNumber(v)
			}
			return nil, fmt.Errorf("事件缺少特征 %s", key)
		}
		return nil, fmt.Errorf("事件缺少 %s", name)
	})
	return nil
}

func (b *formulaBuilder) eventWindow(node *ast.Node, name string, args []ast.Node) error {
	duration, err := eventDuration(args[0])
	if err != nil {
		return err
	}
	n := 0
	if name == "volumeRatio" {
		if len(args) != 2 {
			return fmt.Errorf("volumeRatio expects a duration and a comparison count")
		}
		count, err := b.constant(args[1])
		if err != nil || !formulaFinite(count) || count != math.Trunc(count) || count < 1 || count > 100 {
			return fmt.Errorf("volumeRatio comparison count must be an integer in 1..100")
		}
		n = int(count)
	} else if len(args) != 1 {
		return fmt.Errorf("%s expects one duration", name)
	}
	total := duration * int64(n+1)
	if total > 86400000 {
		return fmt.Errorf("rolling history cannot exceed 24h")
	}
	b.holder.needsEvent, b.holder.needsSnapshot = true, true
	b.holder.window = b.holder.window.merge(windowPlan{ms: total, volume: name == "volumeRatio", extremes: name == "highest" || name == "lowest"})
	b.read(node, false, func(f *formulaFrame) (any, error) {
		e := f.ev.event
		w, left := &e.stream.window, e.input.TimeMS-total
		if left < w.first && w.warning != "" {
			f.ev.warn(w.warning)
			// 分桶可能使边界早于本轮入池，不能借用上轮观察的价格。
			if e.rule.warmFrom > 0 {
				if i := w.archive.atOrBefore(left); i >= 0 {
					left = w.archive.point(i).ms
				}
			}
		}
		if e.rule.warmFrom > 0 && left < e.rule.warmFrom {
			return nil, fmt.Errorf("%s 重新入池后尚未预热", name)
		}
		return w.read(name, duration, n)
	})
	return nil
}

func (b *formulaBuilder) eventTime(node *ast.Node, name string, args []ast.Node) error {
	b.holder.needsEvent, b.holder.needsSnapshot = true, true
	if name == "cooldown" {
		if len(args) != 1 {
			return fmt.Errorf("cooldown expects one duration")
		}
		d, err := eventDuration(args[0])
		if err != nil {
			return err
		}
		b.read(node, true, func(f *formulaFrame) (any, error) {
			e := f.ev.event
			return e.rule.lastSignal == 0 || e.input.TimeMS-e.rule.lastSignal >= d, nil
		})
		return nil
	}
	if len(args) != 2 {
		return fmt.Errorf("%s expects a condition and a duration", name)
	}
	d, err := eventDuration(args[1])
	if err != nil {
		return err
	}
	if err := b.lower(&args[0]); err != nil {
		return err
	}
	tree := &parser.Tree{Node: args[0], Source: b.source}
	t, err := checker.Check(tree, b.cfg)
	if err != nil {
		return err
	}
	if t.Kind() != reflect.Bool {
		return fmt.Errorf("%s expects a boolean condition", name)
	}
	program, err := compiler.Compile(tree, b.cfg)
	if err != nil {
		return err
	}
	// 相同定义在定期对账时会重新编译，稳定序号让会话无需持有旧的 VM 程序。
	b.observationCount++
	id := b.observationCount
	b.holder.observations = append(b.holder.observations, eventObservation{id, program})
	b.read(node, true, func(f *formulaFrame) (any, error) {
		event := f.ev.event
		o := event.rule.observations[id]
		start := event.input.TimeMS - d
		if name == "occurred" {
			if o.lastTrue > 0 && o.lastTrue >= start {
				return true, nil
			}
			if o.first <= start && o.lastUnknown < start {
				return false, nil
			}
		} else {
			if o.lastFalse > 0 && (o.lastFalse >= start || o.lastFalse > o.lastUnknown && o.trueSince > start) {
				return false, nil
			}
			if o.trueSince > 0 && o.trueSince <= start {
				return true, nil
			}
		}
		return nil, fmt.Errorf("%s 观察时间不足或期间存在未知值", name)
	})
	return nil
}

// 以每次匹配事件为采样点。常量空间保存布尔窗口，未知不等价于假。
type observation struct {
	first, lastTrue, lastFalse, lastUnknown, trueSince int64
}

type eventObservation struct {
	id      int
	program *vm.Program
}

func (f *eventFrame) observe(p eventObservation) {
	if f.rule.observations == nil {
		f.rule.observations = make(map[int]*observation)
	}
	now := f.input.TimeMS
	o := f.rule.observations[p.id]
	if o == nil {
		o = &observation{first: now}
		f.rule.observations[p.id] = o
	}
	value, err := expr.Run(p.program, nil)
	switch {
	case err != nil:
		o.lastUnknown, o.trueSince = now, 0
	case value == true:
		o.lastTrue = now
		if o.trueSince == 0 {
			o.trueSince = now
		}
	default:
		o.lastFalse, o.trueSince = now, 0
	}
}
