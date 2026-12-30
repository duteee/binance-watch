import type { MarketSubscriptions, ScannerConfig, SubscriptionConfig } from "./types";

export const bookModes = { realtime: "实时", balanced: "均衡", economy: "节流" } as const;
export const subscriptionIntervals = [5, 10, 30] as const;
export function subscriptionConfig(scanner: ScannerConfig): SubscriptionConfig {
  return scanner.subscriptions ?? { mode: "realtime", intervalSec: 5, followSelection: true };
}

export function bookImpact({ mode, intervalSec }: SubscriptionConfig) {
  switch (mode) {
    case "realtime": return "全部标的订阅实时买卖一。";
    case "balanced": return `普通标的每 ${intervalSec} 秒更新一次盘口，可能漏掉短时价差异动。`;
    case "economy": return "普通标的暂停显示价差，也暂停价差异动提醒。";
  }
}

const sourceNames: Record<string, string> = {
  bookTicker: "实时买卖一", miniTicker: "价格与成交量", ticker: "市场行情",
  aggTrade: "策略成交（逐笔或聚合）", markPrice: "标记价格", strategy: "策略混合行情",
  optionTrade: "期权逐笔成交", wsOther: "其他实时行情", rest: "行情查询与历史回补",
};
export function sourceName(source: string) {
  return sourceNames[source] ?? source;
}

const reasonNames: Record<string, string> = {
  strategy: "策略需要盘口", position: "持仓", order: "委托", risk: "风控",
  view: "页面选中", all: "全池实时", guard: "交易保护", radar: "价差异动监测",
};
export function bookReasons(item: MarketSubscriptions["items"][number]) {
  const names = (item.reasons ?? []).map(reason => reasonNames[reason] ?? reason);
  if (!names.length && item.book === "snapshot") return "均衡模式";
  if (!names.length && item.book === "paused") return "节流模式";
  return names.join("、") || "—";
}

export function formatBytes(value: number) {
  if (!Number.isFinite(value) || value < 0) return "—";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  while (value >= 1024 && i < units.length - 1) { value /= 1024; i++; }
  return Number(value.toFixed(!i || value >= 100 ? 0 : value >= 10 ? 1 : 2)) + " " + units[i];
}
