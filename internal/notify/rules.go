package notify

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"binance-trader/internal/model"
)

type EventType struct {
	Kind  string `json:"kind"`
	Title string `json:"title"`
}

var catalog = []EventType{
	{"strategy.activated", "异动激活"}, {"strategy.armed", "进入观察"}, {"strategy.entry", "入场规则命中"}, {"strategy.skipped", "信号未执行或待核对"},
	{"strategy.exit", "退出规则命中"}, {"strategy.scale_out", "分批止盈触发"}, {"strategy.exit_failed", "策略退出未完成"}, {"strategy.warning", "策略计算提醒"},
	{"order.submitting", "开始提交委托"}, {"order.accepted", "委托已挂起或触发"}, {"order.partial", "委托部分成交"}, {"order.filled", "委托已成交"},
	{"order.cancelled", "委托撤销或过期"}, {"order.rejected", "委托被拒绝"}, {"order.unknown", "委托结果待核对"}, {"order.reconciled", "委托已核对"},
	{"trade.settled", "退出成交记账"}, {"trade.expiry", "到期交割结算"}, {"trade.convert", "闪兑记录"}, {"trade.p2p", "P2P 操作记录"},
	{"risk.halted", "账户停开"}, {"risk.resumed", "停开限制解除"}, {"risk.emergency", "紧急退出停开"}, {"risk.reset", "重置回撤基准"},
	{"risk.warning", "风险预算提醒"}, {"risk.recovered", "风险预算恢复"}, {"market.warning", "行情监控提醒"}, {"market.recovered", "行情监控恢复"},
}
var titles = func() map[string]string {
	out := map[string]string{"test": "渠道测试"}
	for _, v := range catalog {
		out[v.Kind] = v.Title
	}
	return out
}()

type Rule struct {
	Name       string   `json:"name"`
	Enabled    bool     `json:"enabled"`
	Channels   []string `json:"channels"`
	Events     []string `json:"events"`
	Symbols    []string `json:"symbols,omitempty"`
	Strategies []string `json:"strategies,omitempty"`
	RuleIDs    []string `json:"ruleIds,omitempty"`
	Markets    []string `json:"markets,omitempty"`
	Sides      []string `json:"sides,omitempty"`
	Actions    []string `json:"actions,omitempty"`
	Modes      []string `json:"modes,omitempty"`
	Cooldown   int      `json:"cooldownSeconds,omitempty"`
	Template   string   `json:"template,omitempty"`
}
type Settings struct {
	Version int64  `json:"version"`
	Rules   []Rule `json:"rules"`
}

// Since is the configuration version at which this exact rule became active.
// Keep it private to SQLite. Clients cannot revive tasks by supplying a version.
type storedRule struct {
	Rule
	Since int64 `json:"_since,omitempty"`
}

type route struct {
	Rule
	key string
}

// Immutable after installation. Precompute bindings outside the trading path
// so Publish only checks filters for events this account actually subscribes to.
type subscriptions struct {
	Settings
	since  map[string]int64
	byKind map[string][]*route
}

func compileSubscriptions(version int64, stored []storedRule) *subscriptions {
	s := &subscriptions{
		Settings: Settings{Version: version, Rules: make([]Rule, len(stored))},
		since:    map[string]int64{}, byKind: map[string][]*route{},
	}
	for i, v := range stored {
		s.Rules[i] = v.Rule
		if !v.Enabled {
			continue
		}
		fp := v.fingerprint()
		s.since[fp] = v.Since
		key := fp // Tasks written before activation tracking used just the fingerprint.
		if v.Since != 0 {
			key = hash(fp, strconv.FormatInt(v.Since, 10))
		}
		binding := &route{Rule: v.Rule, key: key}
		for _, kind := range v.Events {
			s.byKind[kind] = append(s.byKind[kind], binding)
		}
	}
	return s
}

func hash(parts ...string) string {
	data, _ := json.Marshal(parts)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
func (r Rule) fingerprint() string { b, _ := json.Marshal(r); return hash(string(b)) }
func (r Rule) matches(a model.Activity) bool {
	return includes(r.Symbols, strings.ToUpper(a.Symbol)) && includes(r.Strategies, a.StrategyID) &&
		includes(r.RuleIDs, a.RuleID) && includes(r.Markets, a.Universe) && includes(r.Sides, a.Side) && includes(r.Actions, a.Action) && includes(r.Modes, a.Mode)
}
func includes(xs []string, value string) bool { return len(xs) == 0 || slices.Contains(xs, value) }

var templateField = regexp.MustCompile(`\{[a-zA-Z]+\}`)
var placeholders = []string{"event", "title", "time", "account", "mode", "market", "symbol", "strategy", "strategyId", "rule", "side", "action", "price", "qty", "filled", "pnl", "status", "reason", "clientId"}

func cloneRules(rules []Rule) []Rule {
	out := slices.Clone(rules)
	for i, r := range rules {
		out[i].Channels, out[i].Events = slices.Clone(r.Channels), slices.Clone(r.Events)
		out[i].Strategies, out[i].RuleIDs = slices.Clone(r.Strategies), slices.Clone(r.RuleIDs)
		out[i].Symbols, out[i].Markets = slices.Clone(r.Symbols), slices.Clone(r.Markets)
		out[i].Sides, out[i].Actions, out[i].Modes = slices.Clone(r.Sides), slices.Clone(r.Actions), slices.Clone(r.Modes)
	}
	return out
}

func checkRules(rules []Rule, available map[string]bool, previous map[string]int64) error {
	if len(rules) > 64 {
		return errors.New("每个账户最多 64 条订阅")
	}
	seen := map[string]bool{}
	for i, r := range rules {
		for j, v := range r.Symbols {
			r.Symbols[j] = strings.ToUpper(v)
		}
		bad := func(why string) error { return fmt.Errorf("订阅 %d，%s", i+1, why) }
		if r.Name == "" || r.Name != strings.TrimSpace(r.Name) || seen[r.Name] || utf8.RuneCountInString(r.Name) > 48 || strings.IndexFunc(r.Name, unicode.IsControl) >= 0 {
			return bad("名称为空、重复或过长")
		}
		seen[r.Name] = true
		if len(r.Channels) == 0 || len(r.Events) == 0 {
			return bad("请选择渠道和事件")
		}
		if r.Cooldown < 0 || r.Cooldown > 86400 {
			return bad("冷却时间须在 0 至 86400 秒之间")
		}
		// A channel may have been revoked since the previous save. Unchanged
		// rules must not prevent a user from disabling a different subscription.
		_, unchanged := previous[r.fingerprint()]
		for _, id := range r.Channels {
			if !channelUUID.MatchString(id) || r.Enabled && !available[id] && !unchanged {
				return bad("渠道未配置或当前账户不可用")
			}
		}
		for _, kind := range r.Events {
			if titles[kind] == "" || kind == "test" {
				return bad("未知事件")
			}
		}
		for _, group := range []struct {
			values, allowed []string
			literal         bool
		}{
			{r.Channels, nil, false}, {r.Events, nil, false}, {r.Symbols, nil, false}, {r.Strategies, nil, false}, {r.RuleIDs, nil, true},
			{r.Markets, []string{"spot", "margin", "futures", "coinm", "options", "convert", "p2p"}, false},
			{r.Sides, []string{"BUY", "SELL", "LONG", "SHORT"}, false}, {r.Actions, []string{"OPEN", "CLOSE"}, false}, {r.Modes, []string{"paper", "demo", "live", "off"}, false},
		} {
			if len(group.values) > 100 {
				return bad("过滤条件过多")
			}
			values := map[string]bool{}
			for _, v := range group.values {
				if strings.TrimSpace(v) == "" || (!group.literal && strings.TrimSpace(v) != v) || len(v) > 160 || values[v] || !includes(group.allowed, v) || strings.IndexFunc(v, unicode.IsControl) >= 0 {
					return bad("过滤条件为空、重复或无效")
				}
				values[v] = true
			}
		}
		if r.Template != "" {
			if !validMessage(r.Template) || strings.ContainsAny(templateField.ReplaceAllString(r.Template, ""), "{}") {
				return bad("模板无效，变量使用单层花括号，最多 2000 字")
			}
			for _, f := range templateField.FindAllString(r.Template, -1) {
				if !slices.Contains(placeholders, f[1:len(f)-1]) {
					return bad("模板包含未知变量")
				}
			}
		}
	}
	return nil
}

func render(account string, a model.Activity, template string) string {
	number := func(n float64) string { return strconv.FormatFloat(n, 'f', -1, 64) }
	clean := func(v string) string {
		v = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, v)
		if utf8.RuneCountInString(v) > 180 {
			return string([]rune(v)[:179]) + "…"
		}
		return v
	}
	strategy := a.StrategyName
	if strategy == "" {
		strategy = a.StrategyID
	}
	title := titles[a.Kind]
	when := a.TS.UTC().Format("2006-01-02 15:04:05 UTC")
	if template != "" {
		fields := map[string]string{
			"event": a.Kind, "title": title, "time": when, "account": account, "mode": a.Mode, "market": a.Universe, "symbol": a.Symbol, "strategy": strategy,
			"strategyId": a.StrategyID, "rule": a.RuleID, "side": a.Side, "action": a.Action, "price": number(a.Price), "qty": number(a.Qty),
			"filled": number(a.FilledQty), "pnl": number(a.PnL), "status": a.Status, "reason": a.Reason, "clientId": a.ClientID,
		}
		return templateField.ReplaceAllStringFunc(template, func(s string) string {
			v := clean(fields[s[1:len(s)-1]])
			if v == "" {
				return "—"
			}
			return v
		})
	}
	label := func(v string) string {
		if x := map[string]string{"paper": "本地模拟", "demo": "币安模拟", "live": "实盘 LIVE", "off": "仅监控", "OPEN": "开仓", "CLOSE": "平仓", "BUY": "买入", "SELL": "卖出", "LONG": "多", "SHORT": "空"}[v]; x != "" {
			return x
		}
		return v
	}
	lines := []string{"【" + label(a.Mode) + "】" + title + " · " + account}
	if target := strings.TrimSpace(strings.Join([]string{a.Universe, a.Symbol, label(a.Side), label(a.Action)}, " ")); target != "" {
		lines = append(lines, target)
	}
	if strategy != "" {
		lines = append(lines, "策略 "+clean(strategy)+"　"+clean(a.RuleID))
	}
	if a.Status != "" {
		lines = append(lines, "状态 "+clean(a.Status))
	}
	var nums []string
	if a.Price != 0 {
		nums = append(nums, "价格 "+number(a.Price))
	}
	if a.Qty != 0 {
		nums = append(nums, "数量 "+number(a.Qty))
	}
	if strings.HasPrefix(a.Kind, "order.") && a.FilledQty > 0 {
		nums = append(nums, "累计成交 "+number(a.FilledQty))
	}
	if a.Kind == "trade.settled" {
		nums = append(nums, "净盈亏 "+number(a.PnL)+" USDT")
	}
	if len(nums) > 0 {
		lines = append(lines, strings.Join(nums, "　"))
	}
	if a.Reason != "" {
		lines = append(lines, clean(a.Reason))
	}
	if a.ClientID != "" {
		lines = append(lines, "委托 "+clean(a.ClientID))
	}
	return strings.Join(append(lines, when), "\n")
}

// The in-memory buffer and SQLite use the same fact identity. A repeated poll
// can have a different observation time without establishing another fill.
type factIdentity [11]string

func identify(account string, a model.Activity, channel string) factIdentity {
	return factIdentity{account, a.Mode, a.Universe, a.Kind, a.Symbol, a.StrategyID, a.RuleID, a.Side, a.Action, a.Key, channel}
}

func notificationKey(account string, a model.Activity, id string) string {
	fields := identify(account, a, id)
	return hash(fields[:]...)
}

// A cooldown is narrower than a rule, so selling does not silence a later buy.
func cooldownKey(account string, a model.Activity, id, rule string) string {
	return hash(account, a.Mode, a.Universe, a.Kind, a.Symbol, a.StrategyID, a.RuleID, a.Side, a.Action, id, rule)
}
