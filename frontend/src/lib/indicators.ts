import type { Candle } from "./types";

interface MacdPoint {
  time: number;
  dif: number;
  dea: number;
  hist: number;
}

interface KdjPoint {
  time: number;
  k: number;
  d: number;
  j: number;
}

// emaSeries 指数移动平均：前 period 根以简单均值播种，其后 EMA 递推（k=2/(n+1)）。
function emaSeries(values: number[], period: number): number[] {
  const out = new Array<number>(values.length).fill(0);
  if (values.length === 0) return out;
  const k = 2 / (period + 1);
  const seedEnd = Math.min(period, values.length);
  let seed = 0;
  for (let i = 0; i < seedEnd; i++) seed += values[i];
  seed /= seedEnd;
  for (let i = 0; i < values.length; i++) {
    out[i] = i < seedEnd ? seed : values[i] * k + out[i - 1] * (1 - k);
  }
  return out;
}

// macd 标准参数 (12,26,9)：DIF=EMA12-EMA26，DEA=EMA9(DIF)，柱=HIST=(DIF-DEA)*2。
// 输出从 slow+signal-2 根之后开始（跳过预热段）。
export function macd(candles: Candle[], fast = 12, slow = 26, signal = 9): MacdPoint[] {
  if (candles.length < slow + signal) return [];
  const closes = candles.map((c) => c.close);
  const ef = emaSeries(closes, fast);
  const es = emaSeries(closes, slow);
  const dif = closes.map((_, i) => ef[i] - es[i]);
  const dea = emaSeries(dif, signal);
  const out: MacdPoint[] = [];
  for (let i = slow + signal - 2; i < candles.length; i++) {
    out.push({ time: candles[i].ts, dif: dif[i], dea: dea[i], hist: (dif[i] - dea[i]) * 2 });
  }
  return out;
}

// kdj 标准参数 (9,3,3)：RSV=(C-LLV)/(HHV-LLV)*100（HHV=LLV 时取 50），
// K/D 以 2/3-1/3 递推（初始 50），J=3K-2D。输出从第 n 根开始。
export function kdj(candles: Candle[], n = 9): KdjPoint[] {
  if (candles.length < n) return [];
  let k = 50;
  let d = 50;
  const out: KdjPoint[] = [];
  for (let i = 0; i < candles.length; i++) {
    const lo = Math.max(0, i - n + 1);
    let hh = -Infinity;
    let ll = Infinity;
    for (let j = lo; j <= i; j++) {
      if (candles[j].high > hh) hh = candles[j].high;
      if (candles[j].low < ll) ll = candles[j].low;
    }
    const rsv = hh === ll ? 50 : ((candles[i].close - ll) / (hh - ll)) * 100;
    k = (2 * k + rsv) / 3;
    d = (2 * d + k) / 3;
    if (i >= n - 1) {
      out.push({ time: candles[i].ts, k, d, j: 3 * k - 2 * d });
    }
  }
  return out;
}

interface BollingerPoint {
  time: number;
  upper: number;
  mid: number;
  lower: number;
}

// smaValues 通用简单移动平均：输出与输入等长，预热段为 null（供成交量均线等非收盘序列复用）。
export function smaValues(values: number[], period: number): (number | null)[] {
  const out: (number | null)[] = new Array(values.length).fill(null);
  if (period <= 0) return out;
  let sum = 0;
  for (let i = 0; i < values.length; i++) {
    sum += values[i];
    if (i >= period) sum -= values[i - period];
    if (i >= period - 1) out[i] = sum / period;
  }
  return out;
}

// bollinger 布林带（默认 20 根、2σ）：中轨为收盘 SMA，上下轨为中轨 ± mult 倍总体标准差。
// 滚动窗口同时维护和与平方和，O(n) 计算；从第 period 根开始输出。
export function bollinger(candles: Candle[], period = 20, mult = 2): BollingerPoint[] {
  if (candles.length < period || period <= 0) return [];
  const out: BollingerPoint[] = [];
  let sum = 0;
  let sumSq = 0;
  for (let i = 0; i < candles.length; i++) {
    const v = candles[i].close;
    sum += v;
    sumSq += v * v;
    if (i >= period) {
      const old = candles[i - period].close;
      sum -= old;
      sumSq -= old * old;
    }
    if (i >= period - 1) {
      const mid = sum / period;
      const variance = Math.max(0, sumSq / period - mid * mid);
      const sd = Math.sqrt(variance);
      out.push({ time: candles[i].ts, upper: mid + mult * sd, mid, lower: mid - mult * sd });
    }
  }
  return out;
}

// atr 平均真实波幅（Wilder 平滑，默认 14）：TR=max(H-L, |H-前收|, |L-前收|)；
// 前 period-1 根为 null，种子取前 period 根 TR 简单均值，其后 ATR=(前ATR*(p-1)+TR)/p 递推。
// 输出与 candles 等长（null 为预热段），供悬浮栏显示 ATR 占价格比例判断波动状态。
export function atr(candles: Candle[], period = 14): (number | null)[] {
  const out: (number | null)[] = new Array(candles.length).fill(null);
  if (candles.length === 0 || period <= 0) return out;
  const trs: number[] = candles.map((c, i) => {
    if (i === 0) return c.high - c.low;
    const pc = candles[i - 1].close;
    return Math.max(c.high - c.low, Math.abs(c.high - pc), Math.abs(c.low - pc));
  });
  let sum = 0;
  const seedEnd = Math.min(period, candles.length);
  for (let i = 0; i < seedEnd; i++) sum += trs[i];
  let cur = sum / seedEnd;
  for (let i = 0; i < candles.length; i++) {
    if (i < period - 1) continue;
    if (i >= period) cur = (cur * (period - 1) + trs[i]) / period;
    out[i] = cur;
  }
  return out;
}

// smaSeries 简单移动平均：从第 period 根开始输出（种子不足的预热段不输出）。
export function smaSeries(
  candles: Candle[],
  period: number
): { time: number; value: number }[] {
  if (candles.length < period || period <= 0) return [];
  const out: { time: number; value: number }[] = [];
  let sum = 0;
  for (let i = 0; i < candles.length; i++) {
    sum += candles[i].close;
    if (i >= period) sum -= candles[i - period].close;
    if (i >= period - 1) out.push({ time: candles[i].ts, value: sum / period });
  }
  return out;
}
