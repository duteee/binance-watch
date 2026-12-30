import { fmtTaipeiDate } from "./format.ts";
import { strategyKey, strategyLabel, summarizeTrades } from "./tradeMetrics.ts";
import type { Order, Signal, TradeRecord } from "./types";

export function countRate(count: number, total: number) {
  return total ? (count * 100 / total).toFixed(1) + "%" : "—";
}

export function realizedCurve(trades: TradeRecord[]) {
  const ordered = [...trades].sort((a, b) => Date.parse(a.exitTs) - Date.parse(b.exitTs) || a.id - b.id);
  const values = [0];
  let total = 0, peak = 0, drawdown = 0;
  for (const t of ordered) {
    total += t.netPnlUsdt;
    values.push(total);
    peak = Math.max(peak, total);
    drawdown = Math.max(drawdown, peak - total);
  }
  return { ordered, values, drawdown };
}

export function summarizeActivity(signals: Signal[], orders: Order[], today: string) {
  let todaySignals = 0, filled = 0, rejected = 0, live = 0;
  const types = new Map<string, { count: number; long: number; short: number }>();
  const symbols = new Map<string, number>();
  for (const s of signals) {
    const sec = Date.parse(s.ts) / 1000;
    if (Number.isFinite(sec) && fmtTaipeiDate(sec) === today) todaySignals++;
    const row = types.get(s.type) ?? { count: 0, long: 0, short: 0 };
    row.count++;
    if (s.side === "SHORT") row.short++;
    else if (s.side === "LONG") row.long++;
    types.set(s.type, row);
    symbols.set(s.symbol, (symbols.get(s.symbol) ?? 0) + 1);
  }
  for (const o of orders) {
    if (o.status === "FILLED") filled++;
    if (o.status === "REJECTED") rejected++;
    if (o.mode === "live") live++;
  }
  return {
    todaySignals, filled, rejected, live,
    byType: [...types].sort((a, b) => b[1].count - a[1].count),
    topSymbols: [...symbols].sort((a, b) => b[1] - a[1]).slice(0, 6),
  };
}

export function summarizeStrategies(trades: TradeRecord[]) {
  const groups = new Map<string, TradeRecord[]>();
  for (const t of trades) {
    const key = strategyKey(t);
    const rows = groups.get(key);
    if (rows) rows.push(t);
    else groups.set(key, [t]);
  }
  return [...groups].map(([key, rows]) => {
    const { net, wins, losses } = summarizeTrades(rows);
    return { key, label: strategyLabel(rows[0]), id: rows[0].strategyId, count: rows.length, net, wins, losses };
  }).sort((a, b) => b.net - a.net || b.count - a.count);
}
