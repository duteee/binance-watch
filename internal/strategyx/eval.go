package strategyx

import (
	"math"

	"binance-trader/internal/model"
)

// Evaluator 单次评估会话：持有 K 线窗口与指标计算缓存，对某根 bar 求值条件树。
// Extra 为实盘快照上下文（指标名 → 值，如 spreadPct），回测中可为空。
type Evaluator struct {
	Candles []model.Candle
	Extra   map[string]float64
	cache   map[string][][]float64
}

func NewEvaluator(candles []model.Candle, extra map[string]float64) *Evaluator {
	return &Evaluator{Candles: candles, Extra: extra, cache: map[string][][]float64{}}
}

// series 返回指标全序列（缓存：同名同参只算一次）。
func (e *Evaluator) series(name string, params map[string]float64) ([][]float64, IndicatorDef, error) {
	def, ok := indicatorDef(name)
	if !ok {
		return nil, def, errUnknownIndicator(name)
	}
	if def.LiveOnly {
		return nil, def, nil
	}
	key := name + "|" + paramKey(params)
	if s, ok := e.cache[key]; ok {
		return s, def, nil
	}
	s, err := def.Compute(e.Candles, params)
	if err != nil {
		return nil, def, err
	}
	e.cache[key] = s
	return s, def, nil
}

type unknownIndicatorError string

func (e unknownIndicatorError) Error() string { return "unknown indicator " + string(e) }
func errUnknownIndicator(n string) error      { return unknownIndicatorError(n) }

// valueAt 取左/右指标在 idx 的输出值；LiveOnly 从 Extra 取（与 bar 无关）。
func (e *Evaluator) valueAt(name string, params map[string]float64, outIdx, idx int) (float64, bool) {
	def, ok := indicatorDef(name)
	if !ok {
		return 0, false
	}
	if def.LiveOnly {
		v, ok := e.Extra[name]
		return v, ok
	}
	ser, _, err := e.series(name, params)
	if err != nil || idx < 0 || idx >= len(e.Candles) || outIdx >= len(ser) {
		return 0, false
	}
	v := ser[outIdx][idx]
	if math.IsNaN(v) {
		return 0, false
	}
	return v, true
}

// SnapshotMetrics 采集某根 K 线收盘时的常用技术指标快照（供交易复盘与决策留痕记录）。
func (e *Evaluator) SnapshotMetrics(idx int) map[string]float64 {
	if idx < 0 || idx >= len(e.Candles) {
		return nil
	}
	out := map[string]float64{
		"close":  e.Candles[idx].Close,
		"volume": e.Candles[idx].Vol,
	}
	if v, ok := e.valueAt("ma", map[string]float64{"period": 5}, 0, idx); ok {
		out["ma5"] = v
	}
	if v, ok := e.valueAt("ma", map[string]float64{"period": 10}, 0, idx); ok {
		out["ma10"] = v
	}
	if v, ok := e.valueAt("ma", map[string]float64{"period": 20}, 0, idx); ok {
		out["ma20"] = v
	}
	if v, ok := e.valueAt("rsi", map[string]float64{"period": 14}, 0, idx); ok {
		out["rsi14"] = v
	}
	if v, ok := e.valueAt("atr", map[string]float64{"period": 14}, 0, idx); ok {
		out["atr14"] = v
	}
	if v, ok := e.valueAt("changePct", map[string]float64{"window": 1}, 0, idx); ok {
		out["barChangePct"] = v
	}
	if v, ok := e.valueAt("volatility", map[string]float64{"window": 12}, 0, idx); ok {
		out["barVol12Pct"] = v
	}
	if v, ok := e.valueAt("volumeRatio", map[string]float64{"window": 20}, 0, idx); ok {
		out["barVolRatio20"] = v
	}
	for k, v := range e.Extra {
		out[k] = v
	}
	return out
}

// AtomResult 单原子条件的判定明细（含可读描述），供前端「为什么没进场」调试展示。
type AtomResult struct {
	Desc  string  `json:"desc"`
	Left  float64 `json:"left"`
	Right float64 `json:"right"`
	Op    string  `json:"op"`
	Hit   bool    `json:"hit"`
	Valid bool    `json:"valid"` // 两值均可得（预热不足则 false）
}

// EvalAtom 对单原子条件在 idx 求值。
func (e *Evaluator) EvalAtom(a *CompiledAtom, idx int) AtomResult {
	li := idx - a.BarsAgo
	left, lok := e.valueAt(a.Indicator, a.Params, a.OutputIdx, li)
	var right float64
	rok := true
	if a.RightInd != "" {
		right, rok = e.valueAt(a.RightInd, a.RightParams, a.RightOutputIdx, li)
	} else {
		right = a.Const
	}
	res := AtomResult{Desc: a.Desc, Left: left, Right: right, Op: a.Op, Valid: lok && rok}
	if !res.Valid {
		return res
	}
	if a.Op == "crossUp" || a.Op == "crossDown" {
		pl, ok1 := e.valueAt(a.Indicator, a.Params, a.OutputIdx, li-1)
		pr, ok2 := right, true
		if a.RightInd != "" {
			pr, ok2 = e.valueAt(a.RightInd, a.RightParams, a.RightOutputIdx, li-1)
		}
		if !ok1 || !ok2 {
			res.Valid = false
			return res
		}
		if a.Op == "crossUp" {
			res.Hit = pl <= pr && left > right
		} else {
			res.Hit = pl >= pr && left < right
		}
		return res
	}
	res.Hit = compare(a.Op, left, right)
	return res
}

func compare(op string, l, r float64) bool {
	switch op {
	case "gt":
		return l > r
	case "ge":
		return l >= r
	case "lt":
		return l < r
	case "le":
		return l <= r
	case "eq":
		return math.Abs(l-r) <= 1e-9*math.Max(1, math.Max(math.Abs(l), math.Abs(r)))
	case "ne":
		return math.Abs(l-r) > 1e-9*math.Max(1, math.Max(math.Abs(l), math.Abs(r)))
	}
	return false
}

// Eval 递归求值条件树；全量子树都求值以产出完整 AtomResult（解释需要），命中与否按树语义汇总。
func (e *Evaluator) Eval(c *CompiledCondition, idx int) (bool, []AtomResult) {
	if c == nil {
		return false, nil
	}
	switch c.Kind {
	case "atom":
		r := e.EvalAtom(c.Atom, idx)
		hit := r.Valid && r.Hit
		return hit, []AtomResult{r}
	case "not":
		hit, rs := e.Eval(c.Child, idx)
		return !hit, rs
	case "all":
		ok := true
		var all []AtomResult
		for _, ch := range c.Children {
			h, rs := e.Eval(ch, idx)
			ok = ok && h
			all = append(all, rs...)
		}
		return ok, all
	case "any":
		ok := false
		var all []AtomResult
		for _, ch := range c.Children {
			h, rs := e.Eval(ch, idx)
			ok = ok || h
			all = append(all, rs...)
		}
		return ok, all
	}
	return false, nil
}
