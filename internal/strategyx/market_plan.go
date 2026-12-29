package strategyx

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"unicode"

	"binance-trader/internal/model"
	"github.com/expr-lang/expr/ast"
)

// SeriesKey 标识同一交易市场中的一列行情。市场切换时必须更换整个 MarketData。
type SeriesKey struct {
	Symbol    string
	Timeframe string
}

// MarketClosedAt 返回决策时刻可见的最后一个周期收盘边界。周线从 UTC 周一开始。
func MarketClosedAt(asOf int64, timeframe string) int64 {
	width := int64(IntervalMinutes(timeframe)) * 60
	if width == 0 {
		return 0
	}
	var epoch int64
	if timeframe == "1w" {
		epoch = 4 * 86400
	}
	return asOf - ((asOf-epoch)%width+width)%width
}

type marketInput struct {
	name       string
	symbol     string
	timeframe  string
	mainPeriod int64
	program    *compiledExpr
	ranking    *Ranking
	def        *Strategy
	invalid    error
}

type marketInputs map[string]*marketInput

func (inputs *marketInputs) merge(other marketInputs) {
	if len(other) == 0 {
		return
	}
	if *inputs == nil {
		*inputs = make(marketInputs)
	}
	maps.Copy(*inputs, other)
}

func marketSymbol(symbol string) string { return strings.ToUpper(strings.TrimSpace(symbol)) }

func validMarketSymbol(symbol string) bool {
	if symbol == "" || len(symbol) > 64 {
		return false
	}
	for _, c := range symbol {
		if !unicode.IsLetter(c) && !unicode.IsDigit(c) && !strings.ContainsRune("_-.+", c) {
			return false
		}
	}
	return true
}

// 独立的行情公式只允许所在序列的字段、指标和策略参数。不能回读主标的、持仓、快照或另一条行情。
func (s *formulaScope) prepareInputs(exitsOnly bool) error {
	if len(s.def.Sources)+len(s.def.Rankings) == 0 {
		return nil
	}
	if len(s.def.Sources)+len(s.def.Rankings) > 32 {
		return fmt.Errorf("sources + rankings: max 32")
	}
	s.inputs = marketInputs{}
	local := formulaScope{def: &Strategy{Params: s.def.Params}, outputs: s.outputs, seriesByKey: s.seriesByKey}
	add := func(kind, name string, source MarketSource, ranking *Ranking) error {
		input := &marketInput{name: name, def: s.def, mainPeriod: int64(IntervalMinutes(s.def.Timeframe)) * 60, ranking: ranking}
		_, variable := s.def.Variables[name]
		_, param := s.def.Params[name]
		if !validFormulaName(name) || s.reserved(name) || variable || param || s.inputs[name] != nil {
			input.invalid = fmt.Errorf("%s.%s: invalid, reserved or duplicate name", kind, name)
		} else if err := input.compile(&local, source); err != nil {
			input.invalid = fmt.Errorf("%s.%s.%w", kind, name, err)
		}
		if input.invalid != nil && !exitsOnly {
			return input.invalid
		}
		s.inputs[name] = input
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(s.def.Sources)) {
		if err := add("sources", name, s.def.Sources[name], nil); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.def.Rankings)) {
		r := s.def.Rankings[name]
		if err := add("rankings", name, MarketSource{Timeframe: r.Timeframe, Expr: r.Expr}, &r); err != nil {
			return err
		}
	}
	return nil
}

func (in *marketInput) compile(local *formulaScope, source MarketSource) error {
	in.symbol = marketSymbol(source.Symbol)
	if source.Symbol != "" && !validMarketSymbol(in.symbol) {
		return fmt.Errorf("symbol is invalid")
	}
	in.timeframe = source.Timeframe
	if in.timeframe == "" {
		in.timeframe = in.def.Timeframe
	}
	if IntervalMinutes(in.timeframe) == 0 {
		return fmt.Errorf("timeframe %q unsupported", in.timeframe)
	}
	if r := in.ranking; r != nil {
		if r.Order == "" {
			r.Order = "desc"
		}
		if r.Order != "desc" && r.Order != "asc" {
			return fmt.Errorf("order must be asc or desc")
		}
		if len(r.Symbols) > 128 {
			return fmt.Errorf("symbols: max 128")
		}
		symbols, field := r.Symbols, "symbols"
		if len(symbols) == 0 && in.def.Scope.Type == "symbol" {
			symbols, field = in.def.Scope.Symbols, "scope.symbols"
		}
		if r.MinMembers < 0 || len(symbols) > 0 && r.MinMembers > len(symbols) {
			return fmt.Errorf("minMembers is outside the comparison group")
		}
		seen := map[string]bool{}
		for i, sym := range symbols {
			key := marketSymbol(sym)
			if !validMarketSymbol(key) || seen[key] {
				return fmt.Errorf("%s[%d] invalid or duplicate", field, i)
			}
			seen[key] = true
		}
	}
	ce, err := local.build(source.Expr)
	if err != nil {
		return fmt.Errorf("expr: %w", err)
	}
	if ce.holder.needsPosition || ce.holder.needsSnapshot {
		return fmt.Errorf("expr: only K-line fields, indicators and $parameters are available")
	}
	if in.ranking != nil && ce.prog.Node().Type().Kind() != reflect.Float64 {
		return fmt.Errorf("expr: ranking score must be a number")
	}
	in.program = ce
	return nil
}

func (b *formulaBuilder) readInput(node *ast.Node, in *marketInput) error {
	if in.invalid != nil {
		return in.invalid
	}
	b.holder.inputs.merge(marketInputs{in.name: in})
	b.read(node, in.program.prog.Node().Type().Kind() == reflect.Bool, func(f *formulaFrame) (any, error) {
		return in.value(f.ev, f.idx)
	})
	return nil
}

// 优先使用显式比较组，其次是固定交易对作用域，最后使用同一时刻冻结的监控池。
func (in *marketInput) members(data *MarketData, row *PoolSnapshot) (included, excluded []string) {
	symbols := in.ranking.Symbols
	var blocked []string
	if data != nil && data.History == nil {
		blocked = data.Excluded
	}
	if row != nil {
		blocked = row.Excluded
	}
	if len(symbols) == 0 {
		if row != nil {
			symbols = row.Symbols
		} else if data != nil && data.History != nil {
			symbols = data.History.all
		} else if in.def.Scope.Type == "symbol" {
			symbols = in.def.Scope.Symbols
		} else if data != nil {
			symbols = data.Universe
		}
	}
	seen := map[string]bool{}
	for _, raw := range symbols {
		sym := marketSymbol(raw)
		if seen[sym] || !validMarketSymbol(sym) {
			continue
		}
		seen[sym] = true
		if len(in.ranking.Symbols) == 0 && in.def.Scope.Type == "symbol" && !hasSymbol(in.def.Scope.Symbols, sym) {
			continue
		}
		if hasSymbol(in.def.Filters.ExcludeSymbols, sym) || hasSymbol(blocked, sym) {
			excluded = append(excluded, sym)
		} else {
			included = append(included, sym)
		}
	}
	slices.Sort(included)
	slices.Sort(excluded)
	return
}

func (in *marketInput) key(target string) SeriesKey {
	symbol := in.symbol
	if symbol == "" {
		symbol = marketSymbol(target)
	}
	return SeriesKey{Symbol: symbol, Timeframe: in.timeframe}
}

// MarketRequests 只请求最终条件实际依赖的序列，重复使用的指标、规则和公式共用数据。
func (cs *CompiledStrategy) MarketRequests(symbol string, data *MarketData) []SeriesKey {
	return cs.MarketRequestsFor([]string{symbol}, data)
}

func (cs *CompiledStrategy) MarketRequestsFor(symbols []string, data *MarketData) []SeriesKey {
	if len(cs.inputs) == 0 && len(cs.eventWindows) == 0 || len(symbols) == 0 {
		return nil
	}
	seen := map[SeriesKey]struct{}{}
	for key := range cs.eventWindows {
		if key.kind == TriggerBarClose {
			for _, symbol := range symbols {
				seen[SeriesKey{marketSymbol(symbol), key.timeframe}] = struct{}{}
			}
		}
	}
	for _, in := range cs.inputs {
		if in.ranking == nil {
			if in.symbol != "" {
				seen[in.key("")] = struct{}{}
			} else {
				for _, symbol := range symbols {
					seen[in.key(symbol)] = struct{}{}
				}
			}
			continue
		}
		members, _ := in.members(data, nil)
		for _, member := range members {
			seen[in.key(member)] = struct{}{}
			if data != nil && data.History != nil && in.needsDailyVolume() {
				seen[SeriesKey{member, "1d"}] = struct{}{}
			}
		}
	}
	return slices.SortedFunc(maps.Keys(seen), func(l, r SeriesKey) int {
		if l.Symbol != r.Symbol {
			return strings.Compare(l.Symbol, r.Symbol)
		}
		return strings.Compare(l.Timeframe, r.Timeframe)
	})
}

func (e *Engine) MarketRequests(symbol string, data *MarketData) []SeriesKey {
	return e.cs.MarketRequests(symbol, data)
}

// MarketRequestsFor 每份策略统一规划各标的所需数据，同一比较组只需展开一次。
func (e *Engine) MarketRequestsFor(symbols []string, data *MarketData) []SeriesKey {
	return e.cs.MarketRequestsFor(symbols, data)
}

func (e *Engine) MarketHistory(key SeriesKey) int { return e.cs.MarketHistory(key) }

func (cs *CompiledStrategy) UsesMarketUniverse() bool {
	for _, in := range cs.inputs {
		if in.ranking != nil && len(in.ranking.Symbols) == 0 && cs.Def.Scope.Type != "symbol" {
			return true
		}
	}
	return false
}

// ExitMarketPlan 仅保留管理既有持仓需要的行情。反手仍需使用完整的入场条件。
func (cs *CompiledStrategy) ExitMarketPlan() *CompiledStrategy {
	view := *cs
	view.inputs = cs.exitInputs
	if !cs.Def.Position.ReverseOnOpposite {
		view.eventWindows = nil
		view.noteEventWindow(cs.Def.Exits.Trigger, cs.exitWindow)
	}
	return &view
}

type FrozenPolicy struct {
	Strategy
	MonitorSymbols  []string `json:"monitorSymbols,omitempty"`
	MonitorExcluded []string `json:"monitorExcluded,omitempty"`
}

// FreezePolicy 在持仓切换到后台时保留原市场的比较组。旧读取器可直接忽略附加字段。
func FreezePolicy(def *Strategy, data *MarketData) ([]byte, error) {
	if len(def.Rankings) == 0 || data == nil {
		return json.Marshal(def)
	}
	policy := FrozenPolicy{Strategy: *def, MonitorExcluded: data.Excluded}
	for _, r := range def.Rankings {
		if len(r.Symbols) == 0 && def.Scope.Type != "symbol" {
			policy.MonitorSymbols = data.Universe
			break
		}
	}
	return json.Marshal(policy)
}

func (in *marketInput) history(historical bool) int {
	n := in.program.holder.bars()
	minutes := IntervalMinutes(in.timeframe)
	if min := in.def.Filters.MinQuoteVolume24h; historical && in.ranking != nil && min != nil && *min > 0 && minutes > 0 && 1440%minutes == 0 {
		n = max(n, 1440/minutes)
	}
	return n
}

func (cs *CompiledStrategy) MarketHistory(key SeriesKey) int {
	return cs.marketHistory(key, true)
}

func (in *marketInput) needsDailyVolume() bool {
	minimum := in.def.Filters.MinQuoteVolume24h
	return in.ranking != nil && in.timeframe == "1w" && minimum != nil && *minimum > 0
}

func (cs *CompiledStrategy) marketHistory(key SeriesKey, historical bool) int {
	n := max(1, cs.clockHistory(key.Timeframe))
	for _, in := range cs.inputs {
		if historical && key.Timeframe == "1d" && in.needsDailyVolume() {
			// 第一次取值可能在周日，仍需上一个周一收盘时可见的最后一根日线。
			n = max(n, 7)
		}
		if in.timeframe == key.Timeframe && (in.symbol == "" || in.symbol == key.Symbol) {
			if in.ranking != nil && len(in.ranking.Symbols) > 0 && !hasSymbol(in.ranking.Symbols, key.Symbol) {
				continue
			}
			n = max(n, in.history(historical))
		}
	}
	return n
}

// LiveMarketHistory 的成交额由本批快照提供，无需额外加载一天的分钟线。
func (e *Engine) LiveMarketHistory(key SeriesKey) int { return e.cs.marketHistory(key, false) }

func (cs *CompiledStrategy) noteMarketHistory() {
	for _, name := range slices.Sorted(maps.Keys(cs.inputs)) {
		in := cs.inputs[name]
		if n := in.history(false); n > model.MinuteHistoryLimit {
			cs.Warnings = append(cs.Warnings, fmt.Sprintf("联动公式 %s 的 %s 窗口为 %d 根，超过实时缓存上限 %d 根", name, in.timeframe, n, model.MinuteHistoryLimit))
		}
	}
}
