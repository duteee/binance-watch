import type { ActivationConfig, AtomCond, Condition, EntryRule, EventReplay, IndicatorMeta, ParamValue, ReplayExecution, StrategyDef, ValueRef } from "./types";
import { activationThreshold, defaultAtom } from "./strategyTemplates.ts";
import { backtestRange, type BtRangeKey } from "./chartData.ts";
import { api } from "./api.ts";
import { marketError } from "./strategyMarket.ts";
import { workflowError } from "./strategyWorkflow.ts";
import { triggerError, triggers } from "./eventRules.ts";
import { eventRange, selectedReplay } from "./eventReplay.ts";

export type ConditionPair = Pick<EntryRule, "when" | "whenExpr">;
export type RightOperand = Pick<AtomCond, "value" | "rightBarsAgo">;

export function indicatorCatalog(data?: IndicatorMeta[]) {
  if (!Array.isArray(data)) return [];
  return data.map((m) => ({
    ...m, params: m.params ?? [], outputs: m.outputs?.length ? m.outputs : ["value"],
  }));
}

export function hasCondition(when?: Condition, whenExpr?: string) {
  return when !== undefined || whenExpr !== undefined;
}

export function splitActivation(a: ActivationConfig) {
  return hasCondition(a.longWhen, a.longWhenExpr) || hasCondition(a.shortWhen, a.shortWhenExpr);
}

// Each mode retains its own conditions and entry action. The holding window is shared.
export function switchActivation(a: ActivationConfig, other?: ActivationConfig): ActivationConfig {
  const timing = a.permanent ? { permanent: true } : { holdBars: a.holdBars };
  if (other) {
    const { permanent: _permanent, holdBars: _holdBars, firstSide: _first, ...settings } = other;
    return a.firstSide ? { ...settings, ...timing, entrySide: "NONE", firstSide: a.firstSide } : { ...settings, ...timing };
  }
  const shared = a.firstSide ? { ...timing, firstSide: a.firstSide } : timing;
  if (splitActivation(a)) {
    const long = hasCondition(a.longWhen, a.longWhenExpr);
    return {
      ...shared, entrySide: a.entrySide || "AUTO",
      when: long ? a.longWhen : a.shortWhen, whenExpr: long ? a.longWhenExpr : a.shortWhenExpr,
    };
  }
  return {
    ...shared, entrySide: !a.entrySide || a.entrySide === "NONE" ? "NONE" : "AUTO",
    longWhen: a.when, longWhenExpr: a.whenExpr, shortWhen: activationThreshold(false),
  };
}

// Disabled fields are omitted by JSON.stringify, never embedded in the strategy.
export function optionalCondition(enabled: boolean, paused?: ConditionPair, initial?: Condition): ConditionPair {
  return enabled ? paused ?? { when: initial ?? { atom: defaultAtom() } } : { when: undefined, whenExpr: undefined };
}

export function thresholdValue(input: ParamValue): ValueRef {
  if (typeof input === "number") return { const: input };
  return input.startsWith("$") ? { param: input.slice(1) } : {};
}

export function switchOperand(current: RightOperand, previous?: RightOperand): RightOperand {
  if (previous && !!current.value?.indicator !== !!previous.value?.indicator) return previous;
  return {
    value: current.value?.indicator ? { const: 0 } : { indicator: { indicator: "close" } },
    rightBarsAgo: undefined,
  };
}

function invalidParamValue(value: ParamValue) {
  return typeof value === "string" ? !/^\$[\p{L}_][\p{L}\p{Nd}_]*$/u.test(value) : !Number.isFinite(value);
}

// Seed both formula editors from the operands, independent of the rule name
// and trade side. crossUp/crossDown on series cannot express shifted operands.
export function maCrossExpression(c?: Condition) {
  const a = c?.atom;
  const right = a?.value?.indicator;
  if (a?.indicator !== "ma" || right?.indicator !== "ma" || (a.op !== "crossUp" && a.op !== "crossDown")) return;
  if (a.barsAgo || a.leftBarsAgo || a.rightBarsAgo) return "";
  const periods = [a.params?.period, right.params?.period];
  if (periods.some(p => p !== undefined && invalidParamValue(p))) return "";
  return a.op + "(maS(" + (periods[0] ?? "") + "), maS(" + (periods[1] ?? "") + "))";
}

// Keep the inactive representation in the editor only. A serialized rule always has one mode.
export function switchCondition(current: ConditionPair, previous: ConditionPair, expression: boolean, example: string): ConditionPair {
  return expression
    ? { when: undefined, whenExpr: current.whenExpr ?? current.when?.expr ?? previous.whenExpr ?? maCrossExpression(current.when) ?? example }
    : { when: current.when ?? (previous.when && previous.when.expr === undefined ? previous.when :
        current.whenExpr !== undefined ? { expr: current.whenExpr } : { atom: defaultAtom() }), whenExpr: undefined };
}

export function nextName(prefix: string, names: string[]) {
  const used = new Set(names);
  let i = used.size + 1;
  while (used.has(prefix + i)) i++;
  return prefix + i;
}

export function nextFormulaName(draft: StrategyDef, prefix: string) {
  const names = [draft.params, draft.variables, draft.sources, draft.rankings].flatMap((group) => Object.keys(group ?? {}));
  return nextName(prefix, names.filter((name) => name.startsWith(prefix)));
}

export function newDraft(def: StrategyDef, ids: string[]): StrategyDef {
  const id = ids.includes(def.id) ? nextName(def.id + "-", ids) : def.id;
  return { ...def, id, enabled: false, version: 1, createdAt: undefined, updatedAt: undefined };
}

export function renameField<T>(fields: Record<string, T>, old: string, name: string, reserved: (object | undefined)[] = []) {
  if (old !== name && [fields, ...reserved].some((group) => group && Object.hasOwn(group, name))) return null;
  return Object.fromEntries(Object.entries(fields).map(([k, v]) => [k === old ? name : k, v]));
}

export function parseSymbols(text: string) {
  return [...new Set(text.toUpperCase().split(/[,，\s]+/).filter(Boolean))];
}

export function moveItem<T>(items: T[], from: number, to: number) {
  const result = [...items];
  const [item] = result.splice(from, 1);
  result.splice(to, 0, item);
  return result;
}

function invalidTree(c: Condition): boolean {
  if (c.expr !== undefined) return !c.expr.trim();
  if (c.atom) {
    const value = c.atom.value;
    if (!value || value.const === undefined && !value.indicator && !value.param) return true;
    return [c.atom.params, value.indicator?.params].some((params) =>
      Object.values(params ?? {}).some(invalidParamValue));
  }
  if (c.not) return invalidTree(c.not);
  const children = c.all ?? c.any;
  return !children?.length || children.some(invalidTree);
}

export function draftError(draft: StrategyDef, existingIds: string[]) {
  if (!draft.id?.trim()) return "id 请填写策略 ID";
  if (existingIds.includes(draft.id)) return "id 已存在，请更换策略 ID";
  if (!draft.name?.trim()) return "name 请填写策略名称";
  if (draft.scope.type === "symbol" && !draft.scope.symbols?.some((s) => s.trim())) return "scope 请至少填写一个标的";
  if ((draft.filters?.minQuoteVolume24h ?? 0) < 0) return "filters 最低成交额不能为负数";
  for (const name of Object.keys(draft.params ?? {})) {
    if (!name.trim()) return "params 请填写参数名";
    if (!Number.isFinite(draft.params?.[name])) return "params." + name + " 请填写有限数值";
  }
  for (const [name, formula] of Object.entries(draft.variables ?? {})) {
    if (!name.trim() || !formula.trim()) return "variables 请补全变量名和公式";
  }
  if (triggers(draft).length) {
    for (const field of ["variables", "sources", "rankings"] as const) {
      for (const name of ["price", "eventValue"]) {
        if (Object.hasOwn(draft[field] ?? {}, name)) return field + "." + name + " 与事件字段重名，请改名并同步修改引用";
      }
    }
  }
  const issue = marketError(draft) || workflowError(draft);
  if (issue) return issue;
  for (const [i, action] of (draft.workflow?.moves ?? []).entries()) {
    if (action.when && invalidTree(action.when)) return "workflow.moves[" + i + "] 请补全动作条件";
  }
  const a = draft.activation;
  if (a) {
    for (const [tree, expr] of [[a.when, a.whenExpr], [a.longWhen, a.longWhenExpr], [a.shortWhen, a.shortWhenExpr]] as const) {
      if (tree && invalidTree(tree) || expr !== undefined && !expr.trim()) return "activation 请补全入池条件或表达式";
    }
  }
  const ids = new Set<string>();
  for (const [i, rule] of (draft.entryRules ?? []).entries()) {
    const path = "entryRules[" + i + "]";
    if (!rule.id?.trim() || ids.has(rule.id)) return path + ".id 规则 ID 缺失或重复";
    ids.add(rule.id);
    const eventIssue = triggerError(rule.trigger);
    if (eventIssue) return path + ".trigger " + eventIssue;
    if (rule.confirmClock === "event" && !rule.trigger) return path + ".confirmClock 请先选择触发事件";
    if (rule.when ? invalidTree(rule.when) : !rule.whenExpr?.trim()) return path + ".when 请补全触发条件";
    if (rule.confirm && invalidTree(rule.confirm) || rule.confirmExpr !== undefined && !rule.confirmExpr.trim()) {
      return path + ".confirm 请补全二次确认条件";
    }
    for (const [j, stage] of (rule.stages ?? []).entries()) {
      const location = path + ".stages[" + j + "]";
      if (!(stage.withinBars > 0)) return location + " 观察窗口至少为 1 根";
      if (stage.when ? invalidTree(stage.when) : !stage.whenExpr?.trim()) return location + " 请补全阶段条件";
    }
  }
  const ex = draft.exits;
  if (ex.intrabar && !ex.stopLoss && !ex.takeProfit && !ex.trailing) return "exits.intrabar 请先设置止盈、止损或移动保护";
  const { sizing, scaleIn = [], allowPyramid } = draft.position;
  if (sizing.mode && (!(sizing.value > 0) || !Number.isFinite(sizing.value))) return "position.sizing 请填写大于 0 的定仓数值";
  if (sizing.mode === "riskPct" && (sizing.value > 100 || !ex.stopLoss)) return "position.sizing 以损定仓需要止损，风险预算不能超过 100%";
  const buffer = sizing.riskBufferPct ?? 0;
  if (!(buffer >= 0 && buffer < 100) || buffer > 0 && sizing.mode !== "riskPct") return "position.sizing 交易成本预留仅适用于以损定仓，范围为 0 至不足 100%";
  if (!Array.isArray(scaleIn) || !!allowPyramid !== (scaleIn.length > 0) || scaleIn.length > 8) return "position.scaleIn 分批加仓须设置 1 至 8 档";
  if (scaleIn.some((s, i) => !(s.atPct > (scaleIn[i-1]?.atPct ?? 0) && s.fraction > 0 && s.fraction <= 1))) {
    return "position.scaleIn 浮盈阈值须为递增正数，加仓比例须大于 0 且不超过首笔的 100%";
  }
  const exitIssue = triggerError(ex.trigger, true);
  if (exitIssue) return "exits.trigger " + exitIssue;
  if (ex.trigger && !hasCondition(ex.onSignal, ex.onSignalExpr)) return "exits.trigger 请补全信号离场条件";
  if (ex.onSignal && invalidTree(ex.onSignal) || ex.onSignalExpr !== undefined && !ex.onSignalExpr.trim()) {
    return "exits.onSignal 请补全离场条件";
  }
  return "";
}

// The compiler reports field paths such as entryRules[1].stages[0].whenExpr.
export function errorLocation(error: string) {
  if (error.includes("workflow")) return { id: "workflow", label: "策略编排" };
  const market = error.match(/(?:^|:\s+)(sources|rankings)\b(?:\.([\p{L}_][\p{L}\p{Nd}_]*))?/u);
  if (market) {
    const [, id, name] = market;
    return { id, label: id === "sources" ? "行情引用" : "横截面排名", target: name && id + "-" + name };
  }
  const entry = error.match(/entryRules\[(\d+)\](?:\.stages\[(\d+)\])?/);
  if (entry) {
    const [, rule, stage] = entry;
    return stage !== undefined
      ? { id: "stage-" + rule + "-" + stage, label: "规则 " + (+rule + 1) + " · 追加阶段 " + (+stage + 1) }
      : { id: "entry-" + rule, label: "入场规则 " + (+rule + 1) };
  }
  const labels = { variables: "命名公式", params: "命名参数", activation: "激活池", entryRules: "入场规则", exits: "退出规则", position: "仓位规则" };
  for (const [id, label] of Object.entries(labels)) {
    if (error.includes(id)) return { id, label };
  }
  if (/^(id|name|scope|filters|timeframe)\b/.test(error)) return { id: "basic", label: "基本信息" };
}

export function compilerHint(message: string) {
  if (message.includes("rolling price windows require")) return "滚动窗口需要实时最新价或标记价，请核对该规则的触发事件。";
  if (message.includes("event expressions require")) return "事件公式需要明确的触发事件。按主周期计算时请选择「K 线收盘」并跟随主周期。";
  if (/expected a quoted duration|rolling history cannot exceed/.test(message)) return "窗口长度应为 1 秒至 24 小时，公式中使用带引号的时长，如 \"1h\"。量比还需计入对照窗口。";
  if (message.includes("volumeRatio comparison count")) return "滚动量比的对照窗口数需要填写 1 至 100 的整数。";
  if (message.includes("ranking score must be a number")) return "评分须返回数值，可试用 changePct(1)。比较条件请写在入场或退出规则中。";
  if (message.includes("invalid, reserved or duplicate name")) return "请使用唯一名称，避开参数、公式、指标、函数和系统字段名。";
  if (/(sources|rankings)\./.test(message) && /unknown variable|position values|live.only|only K-line fields/.test(message)) {
    return "请只使用本周期的 K 线字段、指标、函数和 $参数。这里不能引用命名公式、其他行情、排名、持仓或实时快照。";
  }
  if (message.includes("expression must return bool")) return "条件需要判断结果。请补上比较，例如 close > ma(5)。";
  if (message.includes("cyclic variable")) return "公式之间存在循环引用，请检查变量是否直接或间接引用了自己。";
  if (message.includes("invalid or reserved name")) return "变量请使用唯一名称，避开指标、函数和系统字段名。";
  if (message.includes("unknown variable")) return "请核对变量名和大小写。引用参数时要加 $。";
  if (/unknown (strategy|value) param/.test(message)) return "请先在命名参数中定义该参数。";
  if (message.includes("position values")) return "持仓字段及引用它们的公式只能用于信号离场。";
  if (message.includes("scaledOut expects")) return "请填写已配置的分批止盈档位编号，从 1 开始。";
  if (message.includes("expected a series") || message.includes("expected a numeric K-line") || message.includes("numeric formula based on K lines")) return "请使用指标序列，如 maS(5)，或只依赖 K 线的命名数值公式。";
  if (message.includes("has no historical values")) return "实时快照只支持当前值，请移除回看和交叉操作。";
  if (message.includes("entryRules must not be empty")) return "请添加入场规则，或在激活池中设置入池开仓。";
  if (message.includes("expected a numeric literal")) return "指标周期和窗口请用数字或 $参数名。";
}

export async function validateDraft(draft: StrategyDef, existingIds: string[]) {
  const issue = draftError(draft, existingIds);
  if (issue) throw new Error(issue);
  const validation = await api.validateStrategy(draft);
  if (!validation.ok) throw new Error(validation.error || "校验失败");
  return { warnings: validation.warnings ?? [] };
}

export interface PreviewOptions {
  execution?: ReplayExecution;
  universe: string;
  symbol: string;
  range: BtRangeKey;
  capital: number;
  eventReplay?: EventReplay;
  replayTailBars?: number;
}

export function isPreviewStale(checked: { draft: StrategyDef; options?: PreviewOptions }, draft: StrategyDef, options: PreviewOptions) {
  const previous = checked.options;
  return checked.draft !== draft || !!previous && (
    previous.symbol !== options.symbol || previous.universe !== options.universe ||
    previous.range !== options.range || previous.capital !== options.capital || previous.eventReplay !== options.eventReplay ||
    previous.replayTailBars !== options.replayTailBars || previous.execution !== options.execution
  );
}

export async function backtestDraft(draft: StrategyDef, existingIds: string[], options: PreviewOptions) {
  const eventReplay = selectedReplay(draft, options.eventReplay);
  await validateDraft(draft, existingIds);
  const { universe, symbol, range, capital } = options;
  if (!universe || !symbol.trim()) throw new Error("请选择市场并填写回测标的");
  const fileRange = eventReplay && eventRange(eventReplay, draft.timeframe, options.replayTailBars);
  if (eventReplay?.mode === "events" && eventReplay.events.some(row => row.symbol !== symbol.trim().toUpperCase())) {
    throw new Error("文件中有其他标的，请核对回测标的或使用组合回测");
  }
  return api.backtest({
    strategy: draft, universe, symbol: symbol.trim().toUpperCase(), interval: draft.timeframe,
    eventReplay, execution: options.execution,
    ...(fileRange ?? backtestRange(range, draft.timeframe, { startSec: 0, endSec: 0 }, Math.floor(Date.now() / 1000))),
    capital, feeRate: 0.001, includeCandles: false,
  });
}
