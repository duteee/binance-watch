import type {
  ActiveTarget, AppConfig, AuditEvent, BacktestResult, Candle, IndicatorMeta,
  LogEntry, Order, Position, Signal, Snapshot, Status, StrategyDef, TerminalFrame, TradeRecord,
} from "./types";
import { clientLog } from "./logger.ts";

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
      if (b?.error || b?.message) msg += ": " + (b.error || b.message);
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
  snapshot: (signal?: AbortSignal) => req<TerminalFrame>("/api/snapshot", { signal }),
  symbols: () => req<Snapshot[]>("/api/symbols"),
  candles: (symbol: string, limit = 90) =>
    req<Candle[]>("/api/symbols/" + encodeURIComponent(symbol) + "/candles?limit=" + limit),
  config: () => req<AppConfig>("/api/config"),
  putConfig: ({ risk, market, scanner, execution }: AppConfig) =>
    req<AppConfig>("/api/config", { method: "PUT", body: JSON.stringify({ risk, market, scanner, execution }) }),
  killswitch: (halted: boolean) =>
    req<Status>("/api/killswitch", { method: "POST", body: JSON.stringify({ halted }) }),
  // endTimeMs>0 时仅返回开盘时间 <= endTime 的 K 线（供图表向历史翻页）。
  klines: (universe: string, symbol: string, interval = "15m", limit = 96, endTimeMs = 0) =>
    req<Candle[]>(
      "/api/symbols/" + encodeURIComponent(symbol) + "/klines?universe=" + encodeURIComponent(universe) + "&interval=" + interval + "&limit=" + limit +
        (endTimeMs > 0 ? "&endTime=" + endTimeMs : "")
    ),
  switchUniverse: (universe: string) =>
    req<Status>("/api/universe", { method: "POST", body: JSON.stringify({ universe }) }),
  positions: () => req<Position[]>("/api/positions"),
  closePosition: ({ symbol, entryTs, entryClientId }: Position, reason = "手动平仓") =>
    req<{ order: Order; realizedPnlUsdt: number }>("/api/positions/" + encodeURIComponent(symbol) + "/close", {
      method: "POST",
      body: JSON.stringify({ reason, entryTs, entryClientId })
    }),
  closeAll: () =>
    req<{ closed: number; risk: RiskSnapshot }>("/api/positions/close-all", { method: "POST", body: "{}" }),
  manualOrder: (order: { universe: string; symbol: string; side: string; usdt: number }) =>
    req<Order>("/api/orders/manual", { method: "POST", body: JSON.stringify(order) }),
  orders: (limit = 100, signal?: AbortSignal) => req<Order[]>("/api/orders?limit=" + limit, { signal }),
  signals: (limit = 100, signal?: AbortSignal) => req<Signal[]>("/api/signals?limit=" + limit, { signal }),
  trades: (limit = 200, signal?: AbortSignal) => req<TradeRecord[]>("/api/trades?limit=" + limit, { signal }),
  audit: (limit = 300, signal?: AbortSignal) => req<AuditEvent[]>("/api/audit?limit=" + limit, { signal }),
  activeTargets: (signal?: AbortSignal) => req<ActiveTarget[]>("/api/strategies/active", { signal }),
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
    strategyId?: string; strategy?: StrategyDef; universe: string; symbol: string; interval?: string;
    startTime?: number; endTime?: number; capital?: number; feeRate?: number; slippageBps?: number;
    includeCandles?: boolean;
  }) => req<BacktestResult>("/api/backtests", { method: "POST", body: JSON.stringify(body) })
};
