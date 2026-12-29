import type { RuleTrigger, SignalTrigger, StrategyDef } from "./types";
import { strategyIntervals } from "./timeframes.ts";

export type TriggerType = RuleTrigger["type"];
export const modelIdentifier = /^[A-Za-z_][A-Za-z0-9_]{0,31}$/;
export const triggerLabels: Record<TriggerType, string> = {
  barClose: "K 线收盘", trade: "实时最新价", mark: "实时标记价", timer: "定时",
  fill: "订单成交", position: "持仓变动", funding: "资金费率", external: "外部模型信号",
};

export const eventValues: Partial<Record<TriggerType, string>> = {
  trade: "本次成交量", mark: "标记价", fill: "订单累计成交量", position: "剩余持仓量", funding: "资金费率 %",
};

export function isTick(type?: TriggerType) {
  return type === "trade" || type === "mark";
}

export function defaultEdge(type?: TriggerType) {
  return isTick(type) ? "rising" : "level";
}

export function triggerFor(type: TriggerType): RuleTrigger {
  if (type === "timer") return { type, everySec: 60 };
  if (type === "external") return { type, model: "alpha" };
  return { type };
}

export function triggerError(trigger?: SignalTrigger, exit = false) {
  if (trigger === undefined) return "";
  if (!trigger || typeof trigger.type !== "string" || !Object.hasOwn(triggerLabels, trigger.type)) return "请选择有效触发事件";
  if (Object.keys(trigger).some(k => !["type", "edge", "model", "everySec", "timeframe", "profitOnly"].includes(k))) return "触发事件包含未知字段";
  if (trigger.edge !== undefined && !["level", "rising"].includes(trigger.edge)) return "请选择有效触发方式";
  if (trigger.profitOnly !== undefined && typeof trigger.profitOnly !== "boolean") return "仅浮盈时平仓应为开关值";
  if (!exit && trigger.profitOnly) return "仅信号离场可限制浮盈";
  if (trigger.type !== "barClose" && trigger.timeframe !== undefined) return "仅 K 线收盘可指定周期";
  if (trigger.type !== "external" && trigger.model !== undefined) return "仅外部模型信号可指定模型名";
  if (trigger.type !== "timer" && trigger.everySec !== undefined) return "仅定时触发可指定间隔";
  if (trigger.type === "barClose" && trigger.timeframe !== undefined && !strategyIntervals.includes(trigger.timeframe)) return "请选择有效收盘周期";
  if (trigger.type === "external" && (typeof trigger.model !== "string" || !modelIdentifier.test(trigger.model))) {
    return "模型名限 1–32 位英文字母、数字、下划线，首位不能为数字";
  }
  if (trigger.type === "timer" && !(Number.isInteger(trigger.everySec) && trigger.everySec! >= 1 && trigger.everySec! <= 86400)) {
    return "定时间隔应为 1–86400 的整数秒";
  }
  return "";
}

export function triggers(draft: StrategyDef) {
  const clocks = [...(draft.entryRules ?? []).map(r => r.trigger), draft.exits.trigger].filter((t): t is RuleTrigger => !!t);
  if (draft.exits.intrabar && !clocks.some(t => t.type === "trade")) clocks.push({ type: "trade" });
  return clocks;
}

export function modelNames(draft: StrategyDef) {
  return [...new Set(triggers(draft).flatMap(t => t.type === "external" && t.model ? [t.model] : []))];
}

export const metricLabels = {
  changePct: "滚动涨跌幅 %", highest: "滚动最高价", lowest: "滚动最低价", volumeRatio: "滚动量比",
  price: "事件价格", eventValue: "事件数值", feature: "模型字段", pnlPct: "浮盈率 %", entryPrice: "开仓价", barsHeld: "持仓根数",
};

type MetricName = keyof typeof metricLabels;
export interface Metric {
  name: MetricName;
  op: string;
  threshold: string;
  window: string;
  unit: string;
  periods: string;
  feature: string;
}

export function initialMetric(type?: TriggerType): Metric {
  const name = isTick(type) ? "changePct" : type === "external" ? "feature" : eventValues[type ?? "barClose"] ? "eventValue" :
    type === "timer" || type === "barClose" ? "price" : "pnlPct";
  return {
    name, op: name === "changePct" || name === "feature" ? ">=" : ">",
    threshold: name === "changePct" ? "20" : name === "feature" ? "0.8" : "0",
    window: "1", unit: "h", periods: "20", feature: "score",
  };
}

export function windowed(name: MetricName) {
  return ["changePct", "highest", "lowest", "volumeRatio"].includes(name);
}

// Only recognize the simple comparisons emitted by the picker. Other expressions stay editable as code.
export function parseMetric(expr?: string): Metric | undefined {
  const match = expr?.match(/^(?:(changePct|highest|lowest)\("(\d+)([smh])"\)|volumeRatio\("(\d+)([smh])", (\d+)\)|feature\("([A-Za-z_][A-Za-z0-9_]{0,31})"\)|(price|eventValue|pnlPct|entryPrice|barsHeld)) (>=|<=|==|!=|>|<) (-?(?:\d+(?:\.\d*)?|\.\d+)|\$[\p{L}_][\p{L}\p{Nd}_]*)$/u);
  if (!match) return;
  const [, rolling, amount, unit, duration, scale, periods, feature, simple, op, threshold] = match;
  const name = (rolling || (periods ? "volumeRatio" : feature ? "feature" : simple)) as MetricName;
  return { name, op, threshold, window: amount || duration || "1", unit: unit || scale || "h", periods: periods || "20", feature: feature || "score" };
}

export function metricExpression(m: Metric) {
  let field: string = m.name;
  if (windowed(m.name)) {
    field += '("' + m.window + m.unit + '"' + (m.name === "volumeRatio" ? ", " + m.periods : "") + ")";
  }
  if (m.name === "feature") field += "(" + JSON.stringify(m.feature) + ")";
  return field + " " + m.op + " " + m.threshold;
}
