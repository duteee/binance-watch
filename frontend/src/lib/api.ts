import type {
  ActiveTarget, AppConfig, AuditEvent, BacktestResult, Candle, IndicatorMeta,
  LogEntry, Order, Position, Signal, Snapshot, Status, StrategyDef, TradeRecord,
} from "./types";
import { clientLog } from "./logger";

import type { RiskSnapshot } from "./risk";
import type { Drill, WorkerReply } from "./supervision";

// Memory only. Never put the token into query keys, persisted settings or URLs.
let controlToken = "";
export function setControlToken(token: string) { controlToken = token; }
export function hasControlToken() { return !!controlToken; }

const httpLogAt = new Map<string, number>();
function logHttpFailure(path: string, status: number, msg: string): void {
  const key = path + "|" + status;
  const now = Date.now();
  if (now - (httpLogAt.get(key) ?? 0) < 30000) return;
  httpLogAt.set(key, now);
  clientLog("WARN", "http", "HTTP 请求失败", { path, status, error: msg });
}

async function req<T>(path: string, init?: RequestInit): Promise<T> {
  const r = await fetch(path, {
    headers: { "Content-Type": "application/json", ...(controlToken ? { Authorization: "Bearer " + controlToken } : {}) },
    ...init
  });
  if (!r.ok) {
    let msg = "HTTP " + r.status;
    try {
      const b = await r.json();
      if (b && b.error) msg += ": " + b.error;
    } catch { /* ignore */ }
    logHttpFailure(path, r.status, msg);
    throw new Error(msg);
  }
  return (await r.json()) as T;
}

export const api = {
  pairWorker:()=>req<WorkerReply>("/api/pairs/worker"),
  drill:(scenario:string)=>req<Drill>("/api/pairs/drill",{method:"POST",body:JSON.stringify({scenario})}),
  workerCommand:(mode:string,action:string,symbol?:string,txId?:string,requestId?:string)=>req<WorkerReply>("/api/pairs/command",{method:"POST",body:JSON.stringify({action,symbol,txId,requestId,confirm:mode+"-"+action})}),
  accountControl:(action:string,symbol?:string,orderId?:string)=>req<RiskSnapshot>("/api/risk/review",{method:"POST",body:JSON.stringify({action,symbol,orderId,confirm:"account-"+action})}),
  risk: () => req<RiskSnapshot>("/api/risk"),
  status: () => req<Status>("/api/status"),
  symbols: () => req<Snapshot[]>("/api/symbols"),
  candles: (symbol: string, limit = 90) =>
    req<Candle[]>("/api/symbols/" + encodeURIComponent(symbol) + "/candles?limit=" + limit),
  config: () => req<AppConfig>("/api/config"),
  putConfig: (cfg: AppConfig) =>
    req<AppConfig>("/api/config", { method: "PUT", body: JSON.stringify(cfg) }),
  killswitch: (halted: boolean) =>
    req<Status>("/api/killswitch", { method: "POST", body: JSON.stringify({ halted }) }),
  // endTimeMs>0 时仅返回开盘时间 <= endTime 的 K 线（供图表向历史翻页）。
  klines: (symbol: string, interval = "15m", limit = 96, endTimeMs = 0) =>
    req<Candle[]>(
      "/api/symbols/" + encodeURIComponent(symbol) + "/klines?interval=" + interval + "&limit=" + limit +
        (endTimeMs > 0 ? "&endTime=" + endTimeMs : "")
    ),
  switchUniverse: (universe: string) =>
    req<Status>("/api/universe", { method: "POST", body: JSON.stringify({ universe }) }),
  positions: () => req<Position[]>("/api/positions"),
  closePosition: (symbol: string, reason = "手动平仓") =>
    req<{ order: Order; realizedPnlUsdt: number }>("/api/positions/" + encodeURIComponent(symbol) + "/close", {
      method: "POST",
      body: JSON.stringify({ reason })
    }),
  closeAll: () =>
    req<{ closed: number; risk: RiskSnapshot }>("/api/positions/close-all", { method: "POST", body: "{}" }),
  manualOrder: (symbol: string, side: string, usdt: number) =>
    req<Order>("/api/orders/manual", { method: "POST", body: JSON.stringify({ symbol, side, usdt }) }),
  orders: (limit = 100) => req<Order[]>("/api/orders?limit=" + limit),
  signals: (limit = 100) => req<Signal[]>("/api/signals?limit=" + limit),
  trades: (limit = 200) => req<TradeRecord[]>("/api/trades?limit=" + limit),
  audit: (limit = 300) => req<AuditEvent[]>("/api/audit?limit=" + limit),
  activeTargets: () => req<ActiveTarget[]>("/api/strategies/active"),
  // 系统日志快照回填（抽屉打开时调用；实时增量走 WS "log" 事件）
  logs: (limit = 500) => req<LogEntry[]>("/api/logs?limit=" + limit),
  // 策略库
  strategies: () => req<StrategyDef[]>("/api/strategies"),
  strategy: (id: string) => req<StrategyDef>("/api/strategies/" + encodeURIComponent(id)),
  createStrategy: (def: StrategyDef) =>
    req<StrategyDef>("/api/strategies", { method: "POST", body: JSON.stringify(def) }),
  updateStrategy: (def: StrategyDef) =>
    req<StrategyDef>("/api/strategies/" + encodeURIComponent(def.id), { method: "PUT", body: JSON.stringify(def) }),
  deleteStrategy: (id: string) =>
    req<{ ok: boolean }>("/api/strategies/" + encodeURIComponent(id), { method: "DELETE" }),
  cloneStrategy: (id: string, newId?: string, name?: string) =>
    req<StrategyDef>("/api/strategies/" + encodeURIComponent(id) + "/clone", {
      method: "POST", body: JSON.stringify({ id: newId ?? "", name: name ?? "" })
    }),
  validateStrategy: (def: StrategyDef) =>
    req<{ ok: boolean; error?: string }>("/api/strategies/validate", { method: "POST", body: JSON.stringify(def) }),
  indicators: () => req<IndicatorMeta[]>("/api/indicators"),
  backtest: (body: {
    strategyId?: string; strategy?: StrategyDef; symbol: string; interval?: string;
    startTime?: number; endTime?: number; capital?: number; feeRate?: number; slippageBps?: number;
    includeCandles?: boolean;
  }) => req<BacktestResult>("/api/backtests", { method: "POST", body: JSON.stringify(body) })
};

// tickSize 的小数位数（0.05→2、0.0001→4、1e-08→8、整数步→0），非法 tick 返回 -1。
export function tickDecimals(tickSize?: number): number {
  if (!tickSize || !isFinite(tickSize) || tickSize <= 0) return -1;
  const s = String(tickSize);
  const eIdx = s.indexOf("e");
  if (eIdx >= 0) {
    const exp = parseInt(s.slice(eIdx + 1), 10);
    const mant = s.slice(0, eIdx);
    const dot = mant.indexOf(".");
    const fracDigits = dot >= 0 ? mant.slice(dot + 1).replace(/0+$/, "").length : 0;
    const dec = -(exp) + fracDigits;
    return Math.max(0, Math.min(12, dec));
  }
  const dot = s.indexOf(".");
  if (dot < 0) return 0;
  return Math.min(12, s.slice(dot + 1).replace(/0+$/, "").length || 0);
}

// 按交易对真实 tick 精度格式化价格；无 tick 信息时回退 fmtPrice 的量级规则。
export function fmtPriceTick(v: number, tickSize?: number): string {
  const dec = tickDecimals(tickSize);
  if (dec < 0 || !isFinite(v) || v === 0) return fmtPrice(v);
  return v.toLocaleString("en-US", { minimumFractionDigits: dec, maximumFractionDigits: dec });
}

export function fmtPrice(v: number): string {
  if (!isFinite(v) || v === 0) return "-";
  if (v >= 1000) return v.toLocaleString("en-US", { maximumFractionDigits: 2 });
  if (v >= 1) return v.toFixed(4);
  if (v >= 0.01) return v.toFixed(5);
  return v.toPrecision(4);
}

export function fmtPct(v: number): string {
  const sign = v > 0 ? "+" : "";
  return sign + v.toFixed(2) + "%";
}

export function fmtUsdt(v: number): string {
  const sign = v > 0 ? "+" : "";
  return sign + v.toLocaleString("en-US", { maximumFractionDigits: 2 });
}

export function fmtVol(v: number): string {
  if (v >= 1e9) return (v / 1e9).toFixed(2) + "B";
  if (v >= 1e6) return (v / 1e6).toFixed(2) + "M";
  if (v >= 1e3) return (v / 1e3).toFixed(1) + "K";
  return v.toFixed(0);
}

export function fmtTime(iso: string): string {
  return fmtTaipeiTime(new Date(iso).getTime() / 1000, true);
}

// 台湾习惯的时间显示：固定 Asia/Taipei 时区（UTC+8、无夏令时），与使用者浏览器时区无关；
// 日期用斜杠（2026/12/11）、时间为 24 小时制（21:17），月/日刻度为 12/11、跨月为 2026/12、跨年为 2026年。
// 用 formatToParts 手工拼装，避免不同浏览器 Intl 对 zh-TW 标点的差异（如输出横杠或「年/月」字面）。
const taipeiPartsFmt = new Intl.DateTimeFormat("zh-TW", {
  timeZone: "Asia/Taipei",
  year: "numeric",
  month: "2-digit",
  day: "2-digit",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  hourCycle: "h23"
});

function taipeiParts(tsSec: number): Record<string, string> {
  const out: Record<string, string> = {};
  for (const p of taipeiPartsFmt.formatToParts(new Date(tsSec * 1000))) out[p.type] = p.value;
  return out;
}

/** 24 小时制时间 HH:mm（withSeconds 时 HH:mm:ss），Asia/Taipei。 */
export function fmtTaipeiTime(tsSec: number, withSeconds = false): string {
  const p = taipeiParts(tsSec);
  return withSeconds ? `${p.hour}:${p.minute}:${p.second}` : `${p.hour}:${p.minute}`;
}

/** 斜杠日期 YYYY/MM/DD，Asia/Taipei。 */
export function fmtTaipeiDate(tsSec: number): string {
  const p = taipeiParts(tsSec);
  return `${p.year}/${p.month}/${p.day}`;
}

/** X 轴刻度：year→2026年、month→2026/12、day→12/11、time→21:17、timeSec→21:17:05，Asia/Taipei。 */
export function fmtTaipeiTick(tsSec: number, kind: "year" | "month" | "day" | "time" | "timeSec"): string {
  const p = taipeiParts(tsSec);
  switch (kind) {
    case "year": return `${p.year}年`;
    case "month": return `${p.year}/${p.month}`;
    case "day": return `${p.month}/${p.day}`;
    case "timeSec": return `${p.hour}:${p.minute}:${p.second}`;
    default: return `${p.hour}:${p.minute}`;
  }
}

/** 完整时间 YYYY/MM/DD HH:mm（dateOnly 时只显示日期，如日线图），Asia/Taipei。 */
export function fmtTaipeiFull(tsSec: number, dateOnly = false): string {
  const d = fmtTaipeiDate(tsSec);
  return dateOnly ? d : `${d} ${fmtTaipeiTime(tsSec)}`;
}

export function fmtSymbol(s: string): string {
  if (s.includes("USDT")) return s.replace("USDT", "/USDT");
  if (s.includes("_")) return s.replace("_", "/");
  return s;
}

export function fmtBase(s: string): string {
  if (s.endsWith("USDT")) return s.slice(0, -4);
  if (s.includes("_")) return s.split("_")[0];
  const dash = s.indexOf("-");
  return dash > 0 ? s.slice(0, dash) : s;
}
