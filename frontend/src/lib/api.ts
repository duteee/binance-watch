import type { AppConfig, Candle, Order, Position, Signal, Snapshot, Status } from "./types";

async function req<T>(path: string, init?: RequestInit): Promise<T> {
  const r = await fetch(path, {
    headers: { "Content-Type": "application/json" },
    ...init
  });
  if (!r.ok) {
    let msg = "HTTP " + r.status;
    try {
      const b = await r.json();
      if (b && b.error) msg += ": " + b.error;
    } catch { /* ignore */ }
    throw new Error(msg);
  }
  return (await r.json()) as T;
}

export const api = {
  status: () => req<Status>("/api/status"),
  symbols: () => req<Snapshot[]>("/api/symbols"),
  candles: (symbol: string, limit = 90) =>
    req<Candle[]>("/api/symbols/" + encodeURIComponent(symbol) + "/candles?limit=" + limit),
  config: () => req<AppConfig>("/api/config"),
  putConfig: (cfg: AppConfig) =>
    req<AppConfig>("/api/config", { method: "PUT", body: JSON.stringify(cfg) }),
  toggleStrategy: (enabled: boolean) =>
    req<AppConfig>("/api/strategy/toggle", { method: "POST", body: JSON.stringify({ enabled }) }),
  killswitch: (halted: boolean) =>
    req<Status>("/api/killswitch", { method: "POST", body: JSON.stringify({ halted }) }),
  positions: () => req<Position[]>("/api/positions"),
  closePosition: (symbol: string, reason = "手动平仓") =>
    req<{ order: Order; realizedPnlUsdt: number }>("/api/positions/" + encodeURIComponent(symbol) + "/close", {
      method: "POST",
      body: JSON.stringify({ reason })
    }),
  closeAll: () =>
    req<{ closed: number }>("/api/positions/close-all", { method: "POST", body: "{}" }),
  manualOrder: (symbol: string, side: string, usdt: number) =>
    req<Order>("/api/orders/manual", { method: "POST", body: JSON.stringify({ symbol, side, usdt }) }),
  orders: (limit = 100) => req<Order[]>("/api/orders?limit=" + limit),
  signals: (limit = 100) => req<Signal[]>("/api/signals?limit=" + limit)
};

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
  if (v >= 1e6) return (v / 1e6).toFixed(2) + "M";
  if (v >= 1e3) return (v / 1e3).toFixed(1) + "K";
  return v.toFixed(0);
}

export function fmtTime(iso: string): string {
  const d = new Date(iso);
  return d.toLocaleTimeString("zh-CN", { hour12: false });
}
