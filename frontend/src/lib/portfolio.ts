import type { EventReplay, MembershipMode, PoolSnapshot, PortfolioAllocation, PortfolioRequest, StrategyDef } from "./types";
import { eventRange, needsReplay, selectedReplay } from "./eventReplay.ts";
import { BT_RANGE_OPTS, type BtRangeKey } from "./chartData.ts";
import { draftError, parseSymbols, type PreviewOptions } from "./strategyDraft.ts";
import { validSymbol } from "./strategyMarket.ts";
import { TF_SECONDS } from "./timeframes.ts";
import { fmtTaipeiDate, fmtTaipeiTime } from "./format.ts";
import { api } from "./api.ts";

export const membershipNames: Record<MembershipMode, string> = {
  fixed: "固定组合", recorded: "监控池历史记录", inline: "自带成分快照", rebuild: "历史成交额重建",
};
export const allocationNames: Record<PortfolioAllocation, string> = {
  equal: "等额分配", strategy: "按策略定容", weights: "自定义权重",
};

export async function recordedCoverage(universe: string, signal?: AbortSignal) {
  const row = await api.membershipCoverage(universe, signal);
  if (row.universe !== universe) throw new Error("行情市场已切换，请刷新记录范围");
  if (!row.enabled || !row.available) return { enabled: row.enabled, range: null };
  const timestamp = (at: number) => fmtTaipeiDate(at) + " " + fmtTaipeiTime(at, true);
  return { enabled: true, range: { first: timestamp(row.firstAt), last: timestamp(row.lastAt) } };
}

// Keep editable input strings and the inactive modes until the user leaves this draft.
export interface PortfolioForm {
  execution?: PreviewOptions["execution"];
  additionalStrategies?: StrategyDef[];
  eventReplay?: EventReplay;
  replayTailBars?: number;
  mode: MembershipMode;
  allocation: PortfolioAllocation;
  fixedSymbols: string;
  tradeSymbols: string;
  candidates: string;
  snapshots: string;
  weights: Record<string, string>;
  range: BtRangeKey;
  start: string;
  end: string;
  capital: string;
  feePct: string;
  slippageBps: string;
  maxPositions: string;
  maxPositionPct: string;
  reservePct: string;
}

// The input and report both use UTC+8, even in a browser with a different time zone.
function inputDate(seconds: number) {
  return new Date((seconds + 8 * 3600) * 1000).toISOString().slice(0, 16);
}

function parseDate(value: string) {
  const seconds = Date.parse(value + "+08:00") / 1000;
  if (!Number.isInteger(seconds) || seconds <= 0 || inputDate(seconds) !== value) throw new Error("请填写有效的起止时间（UTC+8）");
  return seconds;
}

export function portfolioDefaults(draft: StrategyDef, options: PreviewOptions, now = Math.floor(Date.now() / 1000)): PortfolioForm {
  const allowed = draft.scope.type === "symbol" ? draft.scope.symbols?.join(", ") : "";
  const symbols = options.eventReplay?.mode === "events" ? [...new Set(options.eventReplay.events.map(e => e.symbol))].join(", ") : allowed || options.symbol;
  const range = options.eventReplay && eventRange(options.eventReplay, draft.timeframe, options.replayTailBars);
  return {
    mode: "fixed", allocation: "equal", fixedSymbols: symbols, tradeSymbols: allowed ?? "",
    candidates: symbols, snapshots: "", weights: {},
    execution: options.execution, eventReplay: options.eventReplay, replayTailBars: options.replayTailBars, range: range ? "custom" : options.range,
    start: inputDate(range?.startTime ?? now - 3 * 86400), end: inputDate(range?.endTime ?? now),
    capital: String(options.capital || 100000), feePct: "0.1", slippageBps: "0",
    maxPositions: "0", maxPositionPct: "0", reservePct: "0",
  };
}

export function portfolioRange(form: PortfolioForm, timeframe: string, now: number) {
  const width = TF_SECONDS[timeframe];
  if (!width) throw new Error("策略周期无效");
  const origin = timeframe === "1w" ? 4 * 86400 : 0;
  const floor = (ts: number) => ts - ((ts - origin) % width + width) % width;
  const latest = floor(now) - width;
  if (form.range === "custom") {
    const startTime = parseDate(form.start), endTime = parseDate(form.end);
    if (startTime >= endTime) throw new Error("组合回测的起始时间须早于结束时间");
    const first = floor(startTime - 1) + width;
    const last = Math.min(floor(endTime), latest);
    if (last < first) throw new Error("区间内没有已收盘的主周期 K 线");
    if (last - first >= 15000 * width) throw new Error("组合回测最多 15,000 根主周期 K 线，请缩短区间");
    return { startTime, endTime };
  }
  const span = BT_RANGE_OPTS.find((o) => o.key === form.range)?.sec;
  const bars = span ? Math.ceil(span / width) : 2000;
  if (bars > 15000) throw new Error("组合回测最多 15,000 根主周期 K 线，请缩短区间");
  return { startTime: Math.max(1, latest - (bars - 1) * width), endTime: 0 };
}

function symbolGroup(members: unknown, field: string, limit = Infinity): string[] {
  if (!Array.isArray(members) || !members.every(validSymbol)) throw new Error(field + "须使用完整交易对代码，例如 BTCUSDT");
  if (members.length > limit) throw new Error(field + "最多 " + limit + " 个");
  const names = members.map((s) => s.toUpperCase());
  if (new Set(names).size !== members.length) throw new Error(field + "包含重复交易对");
  return names;
}

function parseGroup(text: string, field: string) {
  return symbolGroup(text.split(/[,，\s]+/).filter(Boolean), field, 128);
}

export function poolSnapshots(raw: string): PoolSnapshot[] {
  let rows: unknown;
  try { rows = JSON.parse(raw); } catch { throw new Error("请粘贴有效的成分快照 JSON 数组，或导入文件"); }
  if (!Array.isArray(rows) || !rows.length || rows.length > 15000) throw new Error("成分快照应为 1 至 15,000 条记录的数组");
  const timestamps = new Set<number>();
  const isSeconds = (v: number) => Number.isSafeInteger(v) && v >= 0 && v <= 253402300800;
  return rows.map((row, i) => {
    const label = "第 " + (i + 1) + " 条快照";
    if (!row || typeof row !== "object" || Object.keys(row).some((k) => !["at", "until", "symbols", "excluded", "unknown"].includes(k))) {
      throw new Error(label + "字段无效");
    }
    const { at, until, unknown } = row;
    if (!isSeconds(at) || at >= 253402300800 || until !== undefined && until !== 0 && (!isSeconds(until) || until <= at)) {
      throw new Error(label + "请使用 Unix 秒时间戳，until 须晚于 at");
    }
    if (timestamps.has(at)) throw new Error(label + "的 at 不可重复");
    timestamps.add(at);
    if (unknown !== undefined && typeof unknown !== "boolean") throw new Error(label + "的 unknown 须为布尔值");
    const symbols = symbolGroup(row.symbols ?? (unknown ? [] : undefined), label + "的 symbols ");
    const excluded = row.excluded === undefined ? undefined : symbolGroup(row.excluded, label + "的 excluded ");
    const active = new Set(symbols);
    if (excluded?.some((s) => active.has(s))) throw new Error(label + "的可交易和仅跟踪标的不可重叠");
    if (unknown && (symbols.length || excluded?.length)) throw new Error(label + "标为缺失时请清空成分");
    return { at, until, symbols, excluded, unknown };
  }).sort((a, b) => a.at - b.at);
}

function amount(value: string, label: string, min: number, upperExclusive = Infinity) {
  const n = Number(value);
  if (!value.trim() || !Number.isFinite(n) || n < min || n >= upperExclusive) throw new Error(label);
  return n;
}

export function selectedSymbols(form: PortfolioForm) {
  return parseSymbols(form.mode === "fixed" ? form.fixedSymbols : form.tradeSymbols);
}

export function weightOf(form: PortfolioForm, symbol: string) {
  return Object.hasOwn(form.weights, symbol) ? form.weights[symbol] : "1";
}

export function portfolioBody(draft: StrategyDef, form: PortfolioForm, universe: string, now = Math.floor(Date.now() / 1000)): PortfolioRequest {
  if (!universe) throw new Error("请先选择市场");
  const { mode, allocation } = form;
  const symbols = parseGroup(mode === "fixed" ? form.fixedSymbols : form.tradeSymbols, "组合标的");
  if (!symbols.length && mode === "fixed") throw new Error("请填写固定组合标的");
  const membership: PortfolioRequest["membership"] = { mode };
  if (mode === "inline") membership.snapshots = poolSnapshots(form.snapshots);
  if (mode === "rebuild") {
    membership.candidates = parseGroup(form.candidates, "重建候选");
    if (!membership.candidates.length) throw new Error("请填写重建候选标的");
  }
  const capital = amount(form.capital, "初始资金须大于 0", Number.MIN_VALUE);
  const pct = amount(form.feePct, "手续费率应在 0% 到 100% 之间，不含 100%", 0, 100);
  const slippageBps = amount(form.slippageBps, "滑点须大于等于 0 且小于 10,000 个基点", 0, 10000);
  const maxPositions = amount(form.maxPositions, "最大持仓数须为非负整数", 0);
  if (!Number.isSafeInteger(maxPositions) || maxPositions > 128) throw new Error("最大持仓数须为 0 至 128 的整数");
  const maxPositionPct = amount(form.maxPositionPct, "单标的上限应在 0% 到 100% 之间", 0);
  if (maxPositionPct > 100) throw new Error("单标的上限不能超过 100%");
  const reservePct = amount(form.reservePct, "现金预留应在 0% 到 100% 之间，不含 100%", 0, 100);
  const portfolio: PortfolioRequest["portfolio"] = { allocation, maxPositions, maxPositionPct, reservePct };
  if (symbols.length) portfolio.symbols = symbols;
  if (allocation === "weights") {
    if (!symbols.length) throw new Error("自定义权重请先填写组合标的");
    portfolio.weights = Object.fromEntries(symbols.map((s) => {
      const weight = amount(weightOf(form, s), s + " 的权重须为正数", Number.MIN_VALUE);
      if (weight > Number.MAX_VALUE / 128) throw new Error(s + " 的权重过大，请等比例缩小权重");
      return [s, weight];
    }));
  }
  const strategies = [draft, ...(form.additionalStrategies ?? [])];
  if (strategies.length > 8 || new Set(strategies.map(s => s.id)).size !== strategies.length ||
      strategies.some(s => s.timeframe !== draft.timeframe)) throw new Error("请选择同主周期、ID 不重复的策略，合计最多 8 个");
  for (const s of strategies) selectedReplay(s, form.eventReplay);
  return {
    additionalStrategies: form.additionalStrategies, execution: form.execution,
    eventReplay: strategies.some(needsReplay) ? form.eventReplay : undefined,
    strategy: draft, universe, ...portfolioRange(form, draft.timeframe, now), capital,
    // At the API boundary zero means the default fee. -1 requests no fees.
    feeRate: pct === 0 ? -1 : pct / 100, slippageBps, portfolio, membership,
  };
}

export async function replayPortfolio(draft: StrategyDef, ids: string[], form: PortfolioForm, universe: string, signal?: AbortSignal, id?: string) {
  const issue = draftError(draft, ids);
  if (issue) throw new Error(issue);
  return api.portfolioBacktest(portfolioBody(draft, form, universe), signal, id);
}
