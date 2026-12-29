import type { ActivationConfig, Condition, EntryRule, IndicatorMeta, IndicatorRef, StrategyDef, StrategyWorkflow } from "./types";
import { defaultEdge, triggerLabels } from "./eventRules.ts";

export function opensImmediately(a?: ActivationConfig) {
  if (!a) return false;
  if (a.entrySide) return a.entrySide !== "NONE";
  return !!(a.longWhen || a.shortWhen || a.longWhenExpr !== undefined || a.shortWhenExpr !== undefined);
}

export function workflowShortWarning(draft: StrategyDef, universe?: string) {
  if (!draft.entryRules?.some(r => r.side === "SHORT")) return "";
  switch (universe) {
    case "spot": return "现货实盘不支持开空，反手时可能只平多。";
    case "margin": return "杠杆实盘启用自动开仓并授权借币后，策略可能使用全仓借币开空，包括平多后的反手开空。";
    case "options": return "期权实盘开空需要单独授权期权卖方交易。";
    default: return "";
  }
}

// Reconcile by ID. Newly added rules start without permission in an existing
// workflow until the author selects a source state. A new workflow wraps the
// current rules in a single state without changing the existing strategy.
export function workflowForRules(rules: EntryRule[], previous?: StrategyWorkflow): StrategyWorkflow {
  const flow = previous ?? { initial: "运行中", states: ["运行中"], routes: [] };
  const byId = new Map(flow.routes.map(route => [route.ruleId, route]));
  return { ...flow, routes: rules.map(({ id }) => byId.get(id) ?? {
    ruleId: id, from: previous ? [] : [flow.initial], to: flow.initial,
  }) };
}

export function renameState(flow: StrategyWorkflow, from: string, to: string): StrategyWorkflow {
  if (from === to || flow.states.includes(to)) return flow;
  const rename = (s: string) => s === from ? to : s;
  return {
    ...flow, states: flow.states.map(rename), initial: rename(flow.initial),
    onExit: flow.onExit === undefined ? undefined : rename(flow.onExit),
    routes: flow.routes.map(r => ({ ...r, from: r.from.map(rename), to: rename(r.to) })),
    moves: flow.moves?.map(m => ({ ...m, from: rename(m.from), to: m.to === undefined ? undefined : rename(m.to) })),
  };
}

export function stateInUse(flow: StrategyWorkflow, state: string) {
  return flow.initial === state || flow.onExit === state ||
    flow.routes.some(r => r.from.includes(state) || r.to === state) ||
    flow.moves?.some(m => m.from === state || m.to === state);
}

function fields(value: object, allowed: string[]) {
  return value && typeof value === "object" && !Array.isArray(value) && Object.keys(value).every(k => allowed.includes(k));
}

// An import is untyped. A typo in a top-level gate can otherwise silently
// remove its restrictions before the compiler gets a chance to inspect it.
const strategyKeys: (keyof StrategyDef)[] = [
  "id", "name", "version", "description", "enabled", "switchRevision", "timeframe", "scope", "activation", "workflow",
  "params", "variables", "sources", "rankings", "entryRules", "exits", "position", "filters", "createdAt", "updatedAt",
];
const activationKeys: (keyof ActivationConfig)[] = [
  "holdBars", "permanent", "firstSide", "entrySide", "when", "whenExpr", "longWhen", "longWhenExpr", "shortWhen", "shortWhenExpr",
];
function unknownField(value: object, allowed: string[], prefix = "") {
  const key = Object.keys(value).find(k => !allowed.includes(k));
  if (key === undefined) return "";
  const expected = allowed.find(k => k.toLowerCase() === key.toLowerCase());
  return prefix + key + " 是未识别的字段" + (expected ? "，请使用 " + expected : "，请检查拼写和层级");
}
export function workflowImportError(draft: StrategyDef) {
  return unknownField(draft, strategyKeys) || workflowError(draft);
}

function validChoice(c: Condition, depth = 0): boolean {
  if (depth > 128 || !fields(c, ["expr", "all", "any", "not", "atom"]) ||
      Object.values(c).filter(v => v !== undefined).length !== 1) return false;
  if (typeof c.expr === "string") return !!c.expr.trim();
  if (c.atom) return typeof c.atom.indicator === "string" && !!c.atom.value;
  if (c.not) return validChoice(c.not, depth + 1);
  const children = c.all ?? c.any;
  return Array.isArray(children) && !!children.length && children.every(child => validChoice(child, depth + 1));
}

export function workflowError(draft: StrategyDef) {
  const { workflow: f, activation: a } = draft;
  const rules = draft.entryRules ?? [];
  if (a !== undefined) {
    if (!a || typeof a !== "object" || Array.isArray(a)) return "activation 请填写有效的激活配置";
    const typo = unknownField(a, activationKeys, "activation.");
    if (typo) return typo;
    if (a.entrySide !== undefined && !["", "NONE", "AUTO", "LONG", "SHORT"].includes(a.entrySide)) return "activation 入池动作无效";
    const unified = a.when !== undefined || a.whenExpr !== undefined;
    const split = a.longWhen !== undefined || a.longWhenExpr !== undefined || a.shortWhen !== undefined || a.shortWhenExpr !== undefined;
    if (unified === split) return "activation 请设置统一条件或分多空独立条件，两种只能使用一种";
    if (split && (a.entrySide === "LONG" || a.entrySide === "SHORT")) return "activation 分多空条件仅支持仅入池或自动方向";
    for (const [tree, expr] of [[a.when, a.whenExpr], [a.longWhen, a.longWhenExpr], [a.shortWhen, a.shortWhenExpr]] as const) {
      if (tree !== undefined && (!validChoice(tree) || expr !== undefined) ||
          expr !== undefined && (typeof expr !== "string" || !expr.trim())) return "activation 请补全入池条件，每个条件只能使用一种写法";
    }
    if (a.permanent !== undefined && typeof a.permanent !== "boolean") return "activation.permanent 永久激活应为开关值";
    if (a.permanent ? a.holdBars !== undefined && a.holdBars !== 0 : !Number.isSafeInteger(a.holdBars) || !(a.holdBars! >= 1 && a.holdBars! <= 2147483647)) {
      return a.permanent ? "activation 请移除永久激活的根数限制" : "activation.holdBars 活跃窗口应在 1 至 2147483647 根之间";
    }
    if (a.firstSide !== undefined) {
      if (!["LONG", "SHORT"].includes(a.firstSide)) return "activation.firstSide 首次方向仅支持开多或开空";
      if (opensImmediately(a)) return "activation.firstSide 指定首次方向时请选择仅入池";
      if (!rules.some(r => r.side === a.firstSide)) return "activation.firstSide 请添加与首次入场方向一致的规则";
    }
  }
  if (f === undefined) return "";
  if (!fields(f, ["states", "initial", "onExit", "routes", "moves"])) return "workflow 编排格式错误或含未识别字段";
  if (opensImmediately(a)) return "workflow 使用编排时入池动作请选择仅入池";
  if (!Array.isArray(f.states) || !f.states.length || f.states.length > 32) return "workflow.states 请设置 1–32 个状态";
  const states = new Set(f.states);
  if (states.size !== f.states.length || f.states.some(s => typeof s !== "string" || !s || s !== s.trim() || /\p{Cc}/u.test(s) || [...s].length > 32)) {
    return "workflow.states 状态名须唯一，限 1–32 个字符，首尾不留空格且不含控制字符";
  }
  if (!states.has(f.initial)) return "workflow.initial 请选择初始状态";
  if (f.onExit !== undefined && !states.has(f.onExit)) return "workflow.onExit 请选择完全平仓后的状态";
  if (!Array.isArray(f.routes)) return "workflow.routes 请配置入场连线";
  const pending = new Set(rules.map(r => r.id));
  for (const [i, r] of f.routes.entries()) {
    const path = "workflow.routes[" + i + "]";
    if (!fields(r, ["ruleId", "from", "to"]) || !pending.delete(r.ruleId)) return path + " 入场规则不存在、重复或字段错误";
    if (!Array.isArray(r.from) || !r.from.length || r.from.some(s => !states.has(s)) || new Set(r.from).size !== r.from.length) {
      return path + " 请为「" + (rules.find(rule => rule.id === r.ruleId)?.name || r.ruleId) + "」选择可触发的状态，不可重复";
    }
    if (!states.has(r.to)) return path + " 请选择开仓成交后的状态";
  }
  if (pending.size) return "workflow.routes 每条入场规则都需要配置一条连线";
  if (f.moves !== undefined && (!Array.isArray(f.moves) || f.moves.length > 64)) return "workflow.moves 最多支持 64 条条件动作";
  for (const [i, move] of (f.moves ?? []).entries()) {
    const path = "workflow.moves[" + i + "]";
    if (!fields(move, ["from", "action", "to", "when", "whenExpr"]) || !states.has(move.from)) return path + " 起点不存在或动作字段错误";
    if (move.action === "move") {
      if (!move.to || !states.has(move.to) || move.to === move.from) return path + " 请选择不同的目标状态";
    } else if (move.action !== "close" || move.to !== undefined) return path + " 请选择空仓切换或持仓平仓，平仓动作不可指定目标";
    if ((move.when !== undefined) === (move.whenExpr !== undefined) || (move.when !== undefined && !validChoice(move.when)) ||
        (move.whenExpr !== undefined && (typeof move.whenExpr !== "string" || !move.whenExpr.trim()))) {
      return path + " 请选择一种写法并补全条件";
    }
  }
  const reachable = new Set([f.initial]);
  for (const state of reachable) {
    for (const m of f.moves ?? []) if (m.action === "move" && m.from === state && m.to) reachable.add(m.to);
  }
  if (!f.routes.some(r => r.from.some(s => reachable.has(s)) && (!a?.firstSide || rules.find(rule => rule.id === r.ruleId)?.side === a.firstSide))) {
    return "workflow 从初始状态无法触发符合首次方向的规则，请核对起点、入场连线和空仓切换。";
  }
  return "";
}

const ops: Record<string, string> = {
  crossUp: "上穿", crossDown: "下穿", gt: ">", ge: "≥", lt: "<", le: "≤", eq: "=", ne: "≠",
};

// This is a readable label only. Execution always uses the original condition
// tree, including parameter references, output names and historical offsets.
export function conditionLabel(c?: Condition, expr?: string, metas: IndicatorMeta[] = []): string {
  if (expr !== undefined || c?.expr !== undefined) return expr || c?.expr || "待填写";
  if (c?.atom) {
    const a = c.atom;
    const label = (ref: IndicatorRef, ago = 0) => {
      const meta = metas.find(m => m.name === ref.indicator);
      const params = meta?.params?.length ? meta.params.map(p => ref.params?.[p.name] ?? p.default) : Object.values(ref.params ?? {});
      const name = ref.indicator === "ma" ? "MA" : ref.indicator;
      const bars = (a.barsAgo ?? 0) + ago;
      return name + (params.length ? "(" + params.join(", ") + ")" : "") +
        (ref.output ? "." + ref.output : "") + (bars ? "〔前 " + bars + " 根〕" : "");
    };
    const right = a.value?.indicator ? label(a.value.indicator, a.rightBarsAgo) :
      a.value?.param ? "$" + a.value.param : a.value?.const ?? "待填写";
    return [label(a, a.leftBarsAgo), ops[a.op] || a.op, right].join(" ");
  }
  if (c?.not) return "非（" + conditionLabel(c.not, undefined, metas) + "）";
  const children = c?.all ?? c?.any;
  return children?.length ? "（" + children.map(item => conditionLabel(item, undefined, metas)).join(c?.all ? " 且 " : " 或 ") + "）" : "待填写";
}

export function triggerLabel(rule: EntryRule, timeframe: string) {
  const t = rule.trigger;
  if (!t) return timeframe + " 收盘";
  const time = t.type === "barClose" ? (t.timeframe || timeframe) + " 收盘" : t.type === "timer" ?
    "每 " + t.everySec + " 秒" : t.type === "external" ? "外部模型 " + t.model : triggerLabels[t.type];
  return time + ((t.edge || defaultEdge(t.type)) === "rising" ? " · 由假变真" : " · 每次满足");
}
