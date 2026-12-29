import type { IndicatorMeta, RuleTrigger, StrategyDef } from "./types";
import { eventValues, isTick } from "./eventRules.ts";

type Example = "condition" | "number";
type Snippet = [code: string, label: string, example?: Example];
type Group = [title: string, items: Snippet[]];
export type FormulaSource = Pick<StrategyDef, "params" | "variables" | "sources" | "rankings"> & {
  metas: IndicatorMeta[];
  scaleOutCount: number;
};

export function formulaGroups(source: FormulaSource, exit: boolean, editing?: string, seriesOnly = false, trigger?: RuleTrigger) {
  const { metas, params, variables, scaleOutCount } = source;
  const fields: Snippet[] = [
    ["open", "开盘价"], ["high", "最高价"], ["low", "最低价"], ["close", "收盘价", "number"],
    ["volume", "成交量"], ["prevClose", "前收盘价"], ["idx", "当前下标"],
  ];
  const indicators: Snippet[] = [];
  const series: Snippet[] = [];
  const live: Snippet[] = [];
  for (const m of metas) {
    if (m.liveOnly) {
      live.push([m.name, m.label]);
      continue;
    }
    const args = "(" + (m.params ?? []).map((p) => p.default).join(", ") + ")";
    m.outputs.forEach((out, i) => {
      const base = m.name === "bollinger" ? "boll" : m.name;
      const multi = m.outputs.length > 1;
      const name = m.exprNames?.[i] ?? base + (multi ? out[0].toUpperCase() + out.slice(1) : "");
      const label = multi ? m.label + " · " + out : m.label;
      if (!fields.some(([key]) => key === name)) {
        const example = ["changePct", "ma", "volumeRatio"].includes(name);
        indicators.push([name + args, label, example ? "number" : undefined]);
      }
      series.push([name + "S" + args, label]);
    });
  }
  const named: Snippet[] = [];
  for (const [name, value] of Object.entries(params ?? {})) named.push(["$" + name, String(value)]);
  const sources: Snippet[] = [];
  const rankings: Snippet[] = [];
  if (!seriesOnly) {
    for (const name of Object.keys(variables ?? {})) if (name !== editing) named.push([name, "命名公式"]);
    for (const [name, def] of Object.entries(source.sources ?? {})) {
      if (name) sources.push([name, (def.symbol || "当前标的") + " · " + (def.timeframe || "主周期")]);
    }
    for (const [name, def] of Object.entries(source.rankings ?? {})) {
      if (name) rankings.push([name, (def.timeframe || "主周期") + (def.order === "asc" ? " · 升序" : " · 降序")]);
    }
  }
  const position: Snippet[] = [
    ["pnlPct >= 3", "持仓浮盈达到 3%", "condition"],
    ["entryPrice", "开仓价"], ["barsHeld", "持仓根数"], ["pnlPct", "浮盈率 %"],
    ["isLong", "多仓"], ["isShort", "空仓"], ["peak", "持仓最高价"], ["trough", "持仓最低价"],
  ];
  for (let i = 1; i <= scaleOutCount; i++) position.push(["scaledOut(" + i + ")", "第 " + i + " 档已成交"]);
  const operators: Snippet[] = [
    [" && ", "并且"], [" || ", "或者"], ["!", "取反"], [" >= ", "大于等于"], [" <= ", "小于等于"],
    [" == ", "等于"], [" != ", "不等于"],
    ["close >= open * 1.2", "本根 K 线涨幅 ≥ 20%（开盘到收盘）", "condition"],
    ["crossUp(maS(5), maS(20))", "均线金叉 · MA5 上穿 MA20", "condition"],
    ["crossDown(maS(5), maS(20))", "均线死叉 · MA5 下穿 MA20", "condition"],
    ["volumeRatio(20) >= 2", "放量 · 20 根 K 线量比达到 2 倍", "condition"],
    ["idx >= 20 && close > highestS(20)[idx-1]", "收盘突破前 20 根最高价", "condition"],
    ["idx >= 10 && close > maS(10)[idx-1]", "高于前一根均线"],
    ["smaOn(rsiS(14), 5)", "RSI 的 5 期均值", "number"], ["emaOn(atrS(14), 5)", "对序列取指数均值"],
    ["crossUp(rsiS(14), 30)", "上穿常数阈值"], ["[idx-1]", "上一根的数值"],
    ["abs(changePct(1))", "涨跌幅绝对值", "number"], ["max(open, close)", "较大值"], ["min(open, close)", "较小值"],
  ];
  const events: Snippet[] = [];
  if (trigger && !seriesOnly && editing === undefined) {
    const description = eventValues[trigger.type];
    events.push(["price", "事件价格"]);
    if (description) events.push(["eventValue", description]);
    if (trigger.type === "external") events.push(['feature("score")', "模型分数"]);
    if (isTick(trigger.type)) {
      events.push(['changePct("1h") >= 20', "滚动 1 小时涨幅达到 20%", "condition"],
        ['highest("30m")', "滚动最高价"], ['lowest("30m")', "滚动最低价"]);
      if (trigger.type === "trade") events.push(['volumeRatio("5m", 20)', "滚动量比"]);
    }
    events.push(['sustained(price > 100, "30s")', "持续满足"], ['occurred(price > 100, "30s")', "窗口内曾满足"],
      ['cooldown("30s")', "距上次触发已过 30 秒"]);
  }
  const groups: Group[] = [
    ["当前触发事件", events],
    [seriesOnly ? "参数" : "参数与公式", named], ["行情引用", sources], ["横截面排名", rankings],
    ["持仓（仅离场）", exit && !seriesOnly ? position : []], ["当前 K 线", fields],
    ["运算与示例", operators], ["指标", indicators], ["序列", series], ["实时快照", seriesOnly ? [] : live],
  ];
  return groups.filter(([, items]) => items.length);
}

// Suggested examples are a view of the same context-checked snippets. Searching
// the original groups avoids showing a suggestion twice or bypassing its scope.
export function formulaExamples(groups: Group[], numeric: boolean): Group {
  const kind: Example = numeric ? "number" : "condition";
  const items = groups.flatMap(([, snippets]) => snippets.filter(([, , example]) => example === kind));
  return [numeric ? "常用数值" : "常用条件", items];
}

export function findFormulas(groups: Group[], query: string): Group[] {
  const words = query.trim().toLowerCase().split(/\s+/);
  const matches = groups.map(([title, items]): Group => [
    title,
    items.filter(([code, label]) => {
      let haystack = (title + " " + code + " " + label).toLowerCase().replace(/\s+/g, "");
      if (haystack.includes("涨幅") || haystack.includes("涨跌幅")) haystack += "上涨涨幅";
      if (haystack.includes("涨跌幅")) haystack += "下跌跌幅";
      return words.every(word => haystack.includes(word));
    }),
  ]).filter(([, items]) => items.length);
  // A direct lookup for "ma" should lead with ma(20), ahead of the many
  // snippets that happen to contain the letters (ema, macd, max, etc.).
  const key = words.join("");
  const direct = ([code]: Snippet) => {
    const raw = code.toLowerCase().replace(/\s+/g, "");
    return raw === key || raw.startsWith(key + "(");
  };
  for (const [, items] of matches) items.sort((a, b) => Number(direct(b)) - Number(direct(a)));
  return matches.sort((a, b) => Number(direct(b[1][0])) - Number(direct(a[1][0])));
}
