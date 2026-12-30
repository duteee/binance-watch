import { fmtPct, fmtPrice, fmtTaipeiDate, fmtTaipeiTime } from "./format.ts";
import type { TradeRecord } from "./types";

export function strategyKey(t: TradeRecord) {
  return t.strategyId ? "id:" + t.strategyId : "name:" + (t.strategyName ?? "");
}

export function strategyLabel(t: TradeRecord) {
  return t.strategyName || t.strategyId || "未标注策略";
}

export const METRIC_LABELS: [string, string, (v: number) => string][] = [
  ["close", "收盘价", fmtPrice],
  ["ma5", "MA5", fmtPrice],
  ["ma10", "MA10", fmtPrice],
  ["ma20", "MA20", fmtPrice],
  ["rsi14", "RSI14", (v) => v.toFixed(1)],
  ["atr14", "ATR14", fmtPrice],
  ["change1mPct", "1m涨跌", fmtPct],
  ["change5mPct", "5m涨跌", fmtPct],
  ["volatilityPct", "波动率", (v) => v.toFixed(2) + "%"],
  ["barVol12Pct", "12根振幅", (v) => v.toFixed(2) + "%"],
  ["volumeRatio", "量比", (v) => v.toFixed(2) + "x"],
  ["spreadPct", "价差", (v) => v.toFixed(3) + "%"],
];

export function tradeTime(iso: string, full = false) {
  const sec = Date.parse(iso) / 1000;
  if (!Number.isFinite(sec)) return "—";
  const day = fmtTaipeiDate(sec);
  return (full ? day : day.slice(5)) + " " + fmtTaipeiTime(sec, true);
}

export function tradeLegs(t: TradeRecord) {
  const short = t.side === "SHORT";
  return [
    { label: short ? "开空" : "开多", buy: !short, ts: t.entryTs, price: t.entryPrice, reason: t.entryReason },
    { label: short ? "平空" : "平多", buy: short, ts: t.exitTs, price: t.exitPrice, reason: t.exitReason },
  ];
}

export function measuredRange(t: TradeRecord) {
  return Number.isFinite(t.mfePct) && Number.isFinite(t.maePct) &&
    (t.excursionSource === "tracked" || t.excursionSource === "klines" ||
      (!t.excursionSource && (t.mfePct !== 0 || t.maePct !== 0)));
}

export function rangeLabel(t: TradeRecord) {
  switch (t.excursionSource) {
    case "tracked": return "持仓采样";
    case "klines": return "分钟补算";
    case "endpoints": return "仅开平价";
    default: return measuredRange(t) ? "历史记录" : "未确认";
  }
}

export function summarizeTrades(trades: TradeRecord[]) {
  let wins = 0, losses = 0, grossWin = 0, grossLoss = 0, hold = 0, fees = 0;
  let measured = 0, mfe = 0, mae = 0;
  for (const t of trades) {
    hold += t.holdSec;
    fees += t.feesUsdt;
    if (measuredRange(t)) {
      measured++;
      mfe += t.mfePct;
      mae += t.maePct;
    }
    if (t.netPnlUsdt > 0) {
      wins++;
      grossWin += t.netPnlUsdt;
    } else if (t.netPnlUsdt < 0) {
      losses++;
      grossLoss -= t.netPnlUsdt;
    }
  }
  return {
    wins, losses, fees, measured,
    net: grossWin - grossLoss,
    pf: grossLoss ? (grossWin / grossLoss).toFixed(2) : grossWin ? "∞" : "—",
    avgHold: trades.length ? Math.round(hold / trades.length) : 0,
    avgRange: measured ? fmtPct(mfe / measured) + " / " + fmtPct(mae / measured) : "—",
  };
}
