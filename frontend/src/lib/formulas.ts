import type { IndicatorMeta, StrategyDef } from "./types";

type Snippet = [code: string, label: string];
export type FormulaSource = Pick<StrategyDef, "params" | "variables" | "sources" | "rankings"> & {
  metas: IndicatorMeta[];
  scaleOutCount: number;
};

export function formulaGroups(source: FormulaSource, exit: boolean, editing?: string, seriesOnly = false) {
  const { metas, params, variables, scaleOutCount } = source;
  const fields: Snippet[] = [
    ["open", "开盘价"], ["high", "最高价"], ["low", "最低价"], ["close", "收盘价"],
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
      if (!fields.some(([key]) => key === name)) indicators.push([name + args, label]);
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
    ["entryPrice", "开仓价"], ["barsHeld", "持仓根数"], ["pnlPct", "浮盈率 %"],
    ["isLong", "多仓"], ["isShort", "空仓"], ["peak", "持仓最高价"], ["trough", "持仓最低价"],
  ];
  for (let i = 1; i <= scaleOutCount; i++) position.push(["scaledOut(" + i + ")", "第 " + i + " 档已成交"]);
  const operators: Snippet[] = [
    [" && ", "并且"], [" || ", "或者"], ["!", "取反"], [" >= ", "大于等于"], [" <= ", "小于等于"],
    [" == ", "等于"], [" != ", "不等于"], ["crossUp(maS(5), maS(20))", "上穿"],
    ["crossDown(maS(5), maS(20))", "下穿"], ["idx >= 10 && close > maS(10)[idx-1]", "高于前一根均线"],
    ["smaOn(rsiS(14), 5)", "对序列取均值"], ["emaOn(atrS(14), 5)", "对序列取指数均值"],
    ["crossUp(rsiS(14), 30)", "上穿常数阈值"], ["[idx-1]", "上一根的数值"],
    ["abs(changePct(1))", "涨跌幅绝对值"], ["max(open, close)", "较大值"], ["min(open, close)", "较小值"],
  ];
  const groups: [string, Snippet[]][] = [
    [seriesOnly ? "参数" : "参数与公式", named], ["行情引用", sources], ["横截面排名", rankings],
    ["持仓（仅离场）", exit && !seriesOnly ? position : []], ["当前 K 线", fields],
    ["运算与示例", operators], ["指标", indicators], ["序列", series], ["实时快照", seriesOnly ? [] : live],
  ];
  return groups.filter(([, items]) => items.length);
}
