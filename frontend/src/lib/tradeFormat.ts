import type { BtTrade } from "./types";

/** 返回方向中文简称（多 / 空）。 */
export function sideLabelZh(side?: string): string {
  return side === "SHORT" ? "空" : "多";
}

/** 格式化名义开仓金额（不带正负号，避免与盈亏混同）。 */
export function fmtNotionalUsdt(v: number): string {
  if (!Number.isFinite(v) || v <= 0) return "—";
  return `${v.toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 })} U`;
}

/** 计算开仓金额 USDT（优先后端回传字段，回退数量 × 开仓均价）。 */
export function tradeNotional(t: { qty: number; entryPrice: number; entryNotionalUsdt?: number }): number {
  if (t.entryNotionalUsdt != null && Number.isFinite(t.entryNotionalUsdt) && t.entryNotionalUsdt > 0) {
    return t.entryNotionalUsdt;
  }
  const n = t.qty * t.entryPrice;
  return Number.isFinite(n) && n > 0 ? n : 0;
}

const CODE_LABEL_MAP: Record<string, (s: string) => string> = {
  reverse: (s) => `触发反向信号平${s}并反手`,
  signalExit: (s) => `触发策略退出/反向信号平${s}`,
  stopLoss: (s) => `触发止损平${s}`,
  takeProfit: (s) => `触发止盈平${s}`,
  trailing: (s) => `触发移动止盈平${s}`,
  timeStop: (s) => `时间止损平${s}（持仓超时）`,
  scaleOut: (s) => `分批止盈平${s}`,
  liquidation: (s) => `逐仓强平${s}`,
  endOfData: (s) => `回测结束强制平${s}`,
  activation: (s) => `入池异动触发当场开${s}`,
  signal: (s) => `满足策略规则开${s}`,
  exit: (s) => `平${s}`,
};

/** 将原因码或旧格式（如 `策略退出:名称(reverse)`）统一转为可读中文说明，并明确平多/平空。 */
export function formatReasonCodeZh(reason?: string, side?: string): string {
  const raw = (reason ?? "").trim();
  const s = sideLabelZh(side);
  if (!raw) return `未知原因平${s}`;

  const direct = CODE_LABEL_MAP[raw];
  if (direct) return direct(s);

  // 兼容历史持久化记录：策略退出:策略名(reverse)
  const legacyMatch = raw.match(/^策略退出:(.+)\(([A-Za-z]+)\)$/);
  if (legacyMatch) {
    const [, stratName, code] = legacyMatch;
    const mapper = CODE_LABEL_MAP[code];
    return mapper ? `${mapper(s)}（${stratName}）` : raw;
  }

  // 全局风控简写（旧日志可能只写“止盈/止损/移动止损”）
  if (raw === "止盈" || raw === "止损" || raw === "移动止损") {
    return `触发全局${raw}平${s}`;
  }
  if (raw === "手动平仓") {
    return `手动平${s}`;
  }
  return raw;
}

/** 回测单笔交易的开仓原因文本。 */
export function formatBtEntryReason(t: BtTrade): string {
  const detail = (t.entryDetail ?? "").trim();
  if (detail) return detail;
  return formatReasonCodeZh(t.entryReason, t.side);
}

/** 回测单笔交易的平多/平空原因文本。 */
export function formatBtExitReason(t: BtTrade): string {
  const detail = (t.exitDetail ?? "").trim();
  if (detail) return detail;
  return formatReasonCodeZh(t.exitReason, t.side);
}
