import type { SeriesMarker, UTCTimestamp } from "lightweight-charts";
import type { BacktestResult, BtMarker, Candle, Position, TradeRecord } from "./types";
import { strategyIntervals, TF_SECONDS } from "./timeframes.ts";
import { tickDecimals } from "./format.ts";

// Pairs that have left the scanner lack a tick size. Ignore floating point noise in feed data.
export function candlePrecision(bars: Candle[], tick?: number) {
  if (tick && tick > 0) return tickDecimals(tick);
  const price = bars.at(-1)?.close;
  if (!price || price <= 0) return 2;
  const observed = bars.slice(-30).reduce((n, c) => Math.max(n, tickDecimals(c.close), tickDecimals(c.low)), 2);
  if (observed <= 8) return observed;
  return Math.min(12, Math.max(2, 4 - Math.floor(Math.log10(price))));
}

export type TradePoint = {
  time: number;
  price: number;
  high: number;
  low: number;
  side: "B" | "S";
  leg: "entry" | "exit";
};

// The ledger records a position's opening time and average cost, not individual add orders.
export function tradePoints(bars: Candle[], tf: string, records: (Position | TradeRecord)[]): TradePoint[] {
  const points = new Map<string, TradePoint>();
  function add(iso: string, price: number, buy: boolean, leg: TradePoint["leg"]) {
    const sec = Date.parse(iso) / 1000;
    if (!Number.isFinite(sec) || !(price > 0)) return;
    let lo = 0, hi = bars.length;
    while (lo < hi) {
      const mid = (lo + hi) >>> 1;
      if (bars[mid].ts <= sec) lo = mid + 1;
      else hi = mid;
    }
    const bar = bars[lo - 1];
    if (!bar || sec >= bar.ts + TF_SECONDS[tf]) return;
    const side = buy ? "B" : "S";
    const key = bar.ts + side;
    if (!points.has(key)) points.set(key, { time: bar.ts, high: bar.high, low: bar.low, price, side, leg });
  }
  for (const t of records) {
    if (t.side !== "LONG" && t.side !== "SHORT") continue;
    add(t.entryTs, t.entryPrice, t.side === "LONG", "entry");
    if ("exitTs" in t) add(t.exitTs, t.exitPrice, t.side === "SHORT", "exit");
  }
  return [...points.values()].sort((a, b) => a.time - b.time);
}

export function reviewInterval(trade: TradeRecord, preferred: string) {
  const seconds = (Date.parse(trade.exitTs) - Date.parse(trade.entryTs)) / 1000;
  const n = seconds / TF_SECONDS[preferred];
  if (n >= 8 && n <= 120) return preferred;
  return strategyIntervals.find(tf => seconds / TF_SECONDS[tf] <= 80) ?? "1w";
}

// Reserve candles on both sides and enough warmup history for indicators. The API caps each page at 1000.
export function reviewWindow(trade: TradeRecord, tf: string) {
  const entry = Date.parse(trade.entryTs), exit = Date.parse(trade.exitTs);
  if (!(entry > 0 && exit >= entry)) return;
  const width = TF_SECONDS[tf] * 1000;
  const span = Math.ceil((exit - entry) / width);
  const padding = Math.max(24, Math.ceil(span * 0.18));
  if (span + padding + 1 > 1000) return;
  return { endTime: exit + padding * width, limit: Math.min(1000, span + padding + 160) };
}

export function backtestEndNote(result: Pick<BacktestResult, "openAtEnd" | "unclosedPositions">) {
  if (result.unclosedPositions) return "期末缺少行情，持仓按最近收盘价估值，包含未实现盈亏";
  return result.openAtEnd ? "期末持仓已按收盘价模拟平仓" : "";
}

// 隐藏的副图将高度让给主图，成交量始终有独立的空间。
export function chartPaneSizes(showMacd: boolean, showKdj: boolean) {
  const volume = 13;
  const macd = showMacd ? 20 : 0;
  const kdj = showKdj ? 20 : 0;
  return { price: 100 - volume - macd - kdj, volume, macd, kdj };
}

export type BtRangeKey = "2000b" | "24h" | "3d" | "7d" | "14d" | "30d" | "custom";
export const BT_RANGE_OPTS: { key: BtRangeKey; label: string; sec?: number }[] = [
  { key: "2000b", label: "近2000根" },
  { key: "24h", label: "24小时", sec: 86400 },
  { key: "3d", label: "3天", sec: 3 * 86400 },
  { key: "7d", label: "7天", sec: 7 * 86400 },
  { key: "14d", label: "14天", sec: 14 * 86400 },
  { key: "30d", label: "30天", sec: 30 * 86400 },
  { key: "custom", label: "自定义" },
];

export function backtestRange(key: BtRangeKey, timeframe: string, custom: { startSec: number; endSec: number }, nowSec: number) {
  if (key === "custom") return { startTime: custom.startSec, endTime: custom.endSec };
  const preset = BT_RANGE_OPTS.find((item) => item.key === key);
  const span = preset?.sec ?? 2000 * (TF_SECONDS[timeframe] ?? 900);
  return { startTime: nowSec - span, endTime: 0 };
}

// 已加载 K 线总量上限（防止长时间向历史翻页后内存与指标计算无界增长）。
export const MAX_BARS = 20000;

// 按时间戳合并新旧 K 线（新数据覆盖同时间戳旧值），按时间升序，超上限丢弃最旧的。
function mergeCandles(oldCandles: Candle[], incoming: Candle[]): Candle[] {
  if (incoming.length === 0) return oldCandles;
  const byTs = new Map<number, Candle>();
  for (const c of oldCandles) byTs.set(c.ts, c);
  for (const c of incoming) byTs.set(c.ts, c);
  const merged = [...byTs.values()].sort((a, b) => a.ts - b.ts);
  return merged.length > MAX_BARS ? merged.slice(merged.length - MAX_BARS) : merged;
}

export interface CandleWindow {
  key: string;
  rows: Candle[];
}

// Data that belongs to another symbol or time interval never participates in a merge.
export function mergePage(prev: CandleWindow, key: string, page: Candle[]): CandleWindow {
  return { key, rows: mergeCandles(prev.key === key ? prev.rows : [], page) };
}

/** 回测交易标记 → lightweight-charts markers（保留已加载 K 线窗内；合并同根反手为单一 反多/反空 标记，避免同根叠出双 B/双 S）。 */
export function mapBtMarkers(raw: BtMarker[] | undefined, candles: Candle[], showPoolMarkers = true): SeriesMarker<UTCTimestamp>[] {
  if (!raw?.length) return [];
  const have = new Set(candles.map((c) => c.ts));
  const byTime = new Map<number, BtMarker[]>();
  for (const m of raw) {
    if (!have.has(m.time)) continue;
    const arr = byTime.get(m.time);
    if (arr) arr.push(m);
    else byTime.set(m.time, [m]);
  }
  const out: SeriesMarker<UTCTimestamp>[] = [];
  const sortedTimes = [...byTime.keys()].sort((a, b) => a - b);
  for (const t of sortedTimes) {
    const group = byTime.get(t)!;
    // 若同一时间戳同时存在反手离场与反向入场（兼容旧数据源），合并为单一 reverseLong/reverseShort。
    const normalized: BtMarker[] = [];
    const skip = new Set<number>();
    for (let i = 0; i < group.length; i++) {
      if (skip.has(i)) continue;
      const m = group[i];
      if (m.reason === "reverse" && (m.kind === "exitLong" || m.kind === "exitShort")) {
        const pairIdx = group.findIndex((x, j) =>
          j > i && !skip.has(j) &&
          ((m.kind === "exitLong" && x.kind === "entryShort") || (m.kind === "exitShort" && x.kind === "entryLong"))
        );
        if (pairIdx >= 0) {
          skip.add(pairIdx);
          normalized.push({
            ...m,
            kind: m.kind === "exitLong" ? "reverseShort" : "reverseLong",
            side: m.kind === "exitLong" ? "SHORT" : "LONG",
            price: group[pairIdx].price,
          });
          continue;
        }
      }
      normalized.push(m);
    }
    let sawActivated = false;
    for (const m of normalized) {
      const base = { time: m.time as UTCTimestamp, size: 1.3 };
      switch (m.kind) {
        case "entryLong":
          out.push({ ...base, position: "belowBar", shape: "arrowUp", color: "#0ecb81", text: "B" });
          break;
        case "entryShort":
          out.push({ ...base, position: "aboveBar", shape: "arrowDown", color: "#f6465d", text: "S" });
          break;
        case "reverseLong":
          out.push({ ...base, size: 1.4, position: "belowBar", shape: "arrowUp", color: "#0ecb81", text: "反多" });
          break;
        case "reverseShort":
          out.push({ ...base, size: 1.4, position: "aboveBar", shape: "arrowDown", color: "#f6465d", text: "反空" });
          break;
        case "exitLong":
          out.push({ ...base, size: 1.1, position: "aboveBar", shape: "circle", color: "#fb923c", text: "平多" });
          break;
        case "exitShort":
          out.push({ ...base, size: 1.1, position: "belowBar", shape: "circle", color: "#38bdf8", text: "平空" });
          break;
        case "addLong":
        case "addShort":
          out.push({ ...base, position: m.kind === "addLong" ? "belowBar" : "aboveBar", shape: "circle",
            color: m.kind === "addLong" ? "#0ecb81" : "#f6465d", text: m.kind === "addLong" ? "加多" : "加空" });
          break;
        case "scaleOut":
          out.push({ ...base, size: 1.0, position: "aboveBar", shape: "circle", color: "#eab308", text: "减" });
          break;
        case "activated":
          if (showPoolMarkers && !sawActivated) {
            sawActivated = true;
            out.push({ ...base, size: 1.1, position: "belowBar", shape: "square", color: "#f0b90b", text: "入池" });
          }
          break;
        case "armed":
          if (showPoolMarkers) {
            out.push({
              ...base, size: 1.0,
              position: m.side === "SHORT" ? "aboveBar" : "belowBar",
              shape: "circle", color: "#a855f7",
              text: m.stage && m.stageCount && m.stageCount > 1 ? "观" + m.stage + "/" + m.stageCount : "观",
            });
          }
          break;
      }
    }
  }
  return out;
}
