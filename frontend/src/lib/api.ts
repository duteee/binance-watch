import type {
  ActiveTarget, AppConfig, AuditEvent, BacktestResult, Candle, EventReplay, IndicatorMeta, MembershipCoverage, PortfolioRequest, PortfolioResult,
  LogEntry, MarketSubscriptions, ModelGrant, ModelScope, Order, Position, RadarHistory, Signal, Snapshot, Status, StrategyDef, TerminalFrame, TradeRecord,
} from "./types";
import { clientLog } from "./logger.ts";
import { useStore } from "./store.ts";

import type { RiskSnapshot } from "./risk";
import type { Drill, WorkerReply } from "./supervision";

// Memory only. Never put the token into query keys, persisted settings or URLs.
let controlToken = "";
export function setControlToken(token: string) { controlToken = token; }
export function hasControlToken() { return !!controlToken; }
useStore.subscribe(state => {
  if (state.accountChanging) controlToken = "";
});

export interface CloseAllResult { closed: number; risk: RiskSnapshot }

export class APIError extends Error {
  readonly status: number;
  readonly closeResult?: CloseAllResult;
  constructor(status: number, message: string, closeResult?: CloseAllResult) {
    super(message);
    this.status = status;
    this.closeResult = closeResult;
  }
}

const httpLogAt = new Map<string, number>();
function logHttpFailure(path: string, status: number, msg: string): void {
  const key = path + "|" + status;
  const now = Date.now();
  if (now - (httpLogAt.get(key) ?? 0) < 30000) return;
  httpLogAt.set(key, now);
  clientLog("WARN", "http", "HTTP 请求失败", { path, status, error: msg });
}

function requireCurrentPage() {
  const session = useStore.getState();
  if (session.accountChanging) throw new Error("账户已切换，等待页面刷新");
  return session;
}

async function request<T>(path: string, init?: RequestInit) {
  const session = requireCurrentPage();
  const headers = new Headers(init?.headers);
  headers.set("Content-Type", "application/json");
  if (controlToken) headers.set("Authorization", "Bearer " + controlToken);
  const revision = session.status?.accountRevision;
  if (init?.method && !["GET", "HEAD"].includes(init.method.toUpperCase())) {
    if (!revision && session.initialRevision && path !== "/api/control/unlock") throw new Error("请等待当前账户加载完成后重新确认");
    if (revision) headers.set("X-Account-Revision", revision);
  }
  const r = await fetch(path, { cache: "no-store", redirect: "error", ...init, headers });
  const serverRevision = r.headers?.get("X-Account-Revision");
  const current = useStore.getState();
  const pinned = current.status?.accountRevision ?? current.initialRevision;
  if (serverRevision && (current.status || pinned !== undefined) && serverRevision !== pinned) {
    current.reloadAccount();
    // 切换命令成功时，响应头已经是目标版本。其余旧请求的结果一律丢弃。
    if (r.ok && path.startsWith("/api/accounts/") && path.endsWith("/activate")) {
      return { data: (await r.json()) as T, headers: r.headers };
    }
    throw new Error("当前账户已更改，请刷新后重试");
  }
  requireCurrentPage();
  if (serverRevision && !current.status && pinned === undefined) useStore.setState({ initialRevision: serverRevision });
  if (!r.ok) {
    let msg = "HTTP " + r.status;
    let closeResult: CloseAllResult | undefined;
    try {
      const b = await r.json();
      if (b?.error || b?.message) msg += ": " + (b.error || b.message);
      if (path === "/api/positions/close-all" && r.status === 409 && Number.isInteger(b?.closed)
        && Array.isArray(b.risk?.positions) && Array.isArray(b.risk?.pending)) {
        closeResult = { closed: b.closed, risk: b.risk };
      }
    } catch { /* ignore */ }
    const latest = requireCurrentPage();
    if (closeResult && serverRevision !== (latest.status?.accountRevision ?? latest.initialRevision ?? null)) {
      throw new Error("全平响应账户版本不匹配，请刷新核对原账户");
    }
    // 账户管理请求涉及私密凭据，错误响应不得进入终端日志。
    if (!/^\/api\/(accounts|notifications|control|models)(\/|$)/.test(path)) logHttpFailure(path, r.status, msg);
    throw new APIError(r.status, msg, closeResult);
  }
  const data = (await r.json()) as T;
  // fetch 只等响应头。读取大段订单历史或回测结果时，另一标签页可能已切换了账户。
  const latest = requireCurrentPage();
  const expected = latest.status?.accountRevision ?? latest.initialRevision;
  if (!serverRevision && !isSharedEndpoint(path)) {
    if (expected) throw new Error("响应缺少账户版本，请刷新核对当前账户");
    // 旧单账户服务的历史可能先于重启后新服务的第一帧到达。
    if (!latest.status && expected === undefined) useStore.setState({ initialRevision: null });
  }
  return { data, headers: r.headers };
}

function isSharedEndpoint(path: string) {
  const endpoint = path.split("?")[0];
  return endpoint === "/api/logs" || endpoint === "/api/strategies/validate" ||
    endpoint === "/api/backtests/membership" || endpoint.endsWith("/klines");
}

export async function req<T>(path: string, init?: RequestInit): Promise<T> {
  return (await request<T>(path, init)).data;
}

async function settingsRequest(update?: AppConfig) {
  const { data, headers } = await request<AppConfig>("/api/config", update ? {
    method: "PUT",
    headers: update.settingsETag ? { "If-Match": update.settingsETag } : undefined,
    body: JSON.stringify({ risk: update.risk, market: update.market, scanner: update.scanner, execution: update.execution }),
  } : undefined);
  return { ...data, settingsETag: headers.get("ETag") ?? undefined };
}

export interface BacktestJob {
  id: string; name: string; universe: string; interval: string; symbol?: string;
  portfolio: boolean; startedAt: number;
  state: "running" | "completed" | "cancelled" | "failed" | "uncached";
  error?: string;
}

export function newBacktestId() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), b => b.toString(16).padStart(2, "0")).join("");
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
  subscriptions: (signal?: AbortSignal) => req<MarketSubscriptions>("/api/market/subscriptions", { signal }),
  radar: (universe: string, signal?: AbortSignal) =>
    req<RadarHistory>("/api/radar?universe=" + encodeURIComponent(universe) + "&limit=200", { signal }),
  candles: (symbol: string, limit = 90) =>
    req<Candle[]>("/api/symbols/" + encodeURIComponent(symbol) + "/candles?limit=" + limit),
  config: () => settingsRequest(),
  putConfig: (cfg: AppConfig) => settingsRequest(cfg),
  killswitch: (halted: boolean, mode?: string) =>
    req<Status>("/api/killswitch", { method: "POST", body: JSON.stringify({ halted, mode }) }),
  // endTimeMs>0 时仅返回开盘时间 <= endTime 的 K 线（供图表向历史翻页）。
  klines: (universe: string, symbol: string, interval = "15m", limit = 96, endTimeMs = 0) =>
    req<Candle[]>(
      "/api/symbols/" + encodeURIComponent(symbol) + "/klines?universe=" + encodeURIComponent(universe) + "&interval=" + interval + "&limit=" + limit +
        (endTimeMs > 0 ? "&endTime=" + endTimeMs : "")
    ),
  switchUniverse: (universe: string) =>
    req<Status>("/api/universe", { method: "POST", body: JSON.stringify({ universe }) }),
  positions: () => req<Position[]>("/api/positions"),
  closePosition: ({ symbol, entryTs, entryClientId, qty }: Position, reason = "手动平仓") =>
    req<{ order: Order; realizedPnlUsdt: number }>("/api/positions/" + encodeURIComponent(symbol) + "/close", {
      method: "POST",
      body: JSON.stringify({ reason, entryTs, entryClientId, expectedQty: qty })
    }),
  closeAll: (mode: string) =>
    req<CloseAllResult>("/api/positions/close-all", { method: "POST", body: JSON.stringify({ mode }) }),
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
  modelGrants: () => req<ModelGrant[]>("/api/models"),
  grantModel: (scope: ModelScope) =>
    req<{ grant: ModelGrant; token: string }>("/api/models", { method: "POST", body: JSON.stringify(scope) }),
  revokeModel: (id: string) => req<{ ok: boolean }>("/api/models/" + encodeURIComponent(id), { method: "DELETE" }),
  strategy: (id: string) => req<StrategyDef>("/api/strategies/" + encodeURIComponent(id)),
  createStrategy: (def: StrategyDef) =>
    req<StrategyDef>("/api/strategies", { method: "POST", body: JSON.stringify(def) }),
  updateStrategy: (def: StrategyDef, expectedEnabled: boolean) =>
    req<StrategyDef>("/api/strategies/" + encodeURIComponent(def.id), {
      method: "PUT", body: JSON.stringify({ ...def, expectedEnabled }),
    }),
  deleteStrategy: (id: string, version: number) =>
    req<{ ok: boolean }>("/api/strategies/" + encodeURIComponent(id) + "?version=" + version, { method: "DELETE" }),
  cloneStrategy: (id: string, newId?: string, name?: string) =>
    req<StrategyDef>("/api/strategies/" + encodeURIComponent(id) + "/clone", {
      method: "POST", body: JSON.stringify({ id: newId ?? "", name: name ?? "" })
    }),
  validateStrategy: (def: StrategyDef) =>
    req<{ ok: boolean; error?: string; warnings?: string[] }>("/api/strategies/validate", { method: "POST", body: JSON.stringify(def) }),
  indicators: () => req<IndicatorMeta[]>("/api/indicators"),
  membershipCoverage: (universe: string, signal?: AbortSignal) =>
    req<MembershipCoverage>("/api/backtests/membership?universe=" + encodeURIComponent(universe), { method: "GET", signal }),
  backtestJobs: () => req<BacktestJob[]>("/api/backtests/jobs"),
  backtestResult: (id: string) => req<PortfolioResult | BacktestResult>("/api/backtests/jobs/" + encodeURIComponent(id)),
  cancelBacktest: (id: string) =>
    req<{ok: boolean}>("/api/backtests/jobs/" + encodeURIComponent(id) + "/cancel", { method: "POST" }),
  portfolioBacktest: (body: PortfolioRequest, signal?: AbortSignal, id = newBacktestId()) =>
    req<PortfolioResult>("/api/backtests", { method: "POST", body: JSON.stringify(body), headers: { "X-Backtest-Id": id }, signal }),
  backtest: (body: {
    strategyId?: string; strategy?: StrategyDef; universe: string; symbol: string; interval?: string;
    startTime?: number; endTime?: number; capital?: number; feeRate?: number; slippageBps?: number;
    includeCandles?: boolean;
    eventReplay?: EventReplay;
    execution?: PortfolioRequest["execution"];
  }) => req<BacktestResult>("/api/backtests", {
    method: "POST", body: JSON.stringify(body),
    // 图表的自动刷新只为当前视图服务，不占用后台任务名额。
    headers: body.strategy ? { "X-Backtest-Id": newBacktestId() } : undefined,
  })
};
