import type { AppConfig } from "./types";

export type Scope = "account" | "shared";
export type EditorPage = "limits" | "manual" | "execution" | "market" | "scanner";
type Section = "risk" | "execution" | "market" | "scanner";
type Field = {
  [S in Section]: {
    section: S;
    key: keyof AppConfig[S] & string;
    page: EditorPage;
    label: string;
    hint: string;
    unit?: string;
    kind?: "symbols" | "windows" | "toggle" | "order";
    min?: number;
    max?: number;
    integer?: boolean;
    positive?: boolean;
  }
}[Section];

// Only these fields can be changed. Execution mode and the original ledger capital
// are never inferred from a form, including when switching between accounts.
export const fields: Field[] = [
  { page: "limits", section: "risk", key: "maxOrderUsdt", label: "单笔名义额上限", unit: "USDT", positive: true, hint: "手动与策略开仓共用，必须大于 0。" },
  { page: "limits", section: "risk", key: "maxOpenPositions", label: "最大同时持仓", unit: "个", min: 1, integer: true, hint: "限制同时持有的仓位数量。" },
  { page: "limits", section: "risk", key: "maxGrossPct", label: "总名义敞口上限", unit: "%", max: 100, hint: "按权益计算，多空名义额合计。填 0 关闭。" },
  { page: "limits", section: "risk", key: "maxSpreadPct", label: "开仓价差上限", unit: "%", hint: "买卖价差超过阈值时拒绝开仓。填 0 关闭。" },
  { page: "limits", section: "risk", key: "dailyLossLimitUsdt", label: "当日亏损上限", unit: "USDT", hint: "与日初权益比例取更严格的限制。填 0 关闭固定额限制。" },
  { page: "limits", section: "risk", key: "dailyLossLimitPct", label: "日初权益亏损上限", unit: "%", max: 100, hint: "按 UTC 日初影子权益计算。填 0 关闭比例限制。" },
  { page: "limits", section: "risk", key: "maxDrawdownPct", label: "峰值回撤停开", unit: "%", max: 100, hint: "以历史权益峰值为基准，跨日保留。填 0 关闭。" },
  { page: "manual", section: "risk", key: "takeProfitPct", label: "止盈", unit: "%", hint: "浮盈达到设定比例时尝试退出。" },
  { page: "manual", section: "risk", key: "stopLossPct", label: "止损", unit: "%", hint: "实际成交价可能偏离触发价。" },
  { page: "manual", section: "risk", key: "trailingStopPct", label: "移动止损", unit: "%", hint: "多仓跟踪持仓后的最高价，空仓跟踪最低价，无需先盈利。" },
  { page: "execution", section: "execution", key: "orderType", label: "订单执行方式", kind: "order", hint: "限价 IOC 未成交部分立即取消。" },
  { page: "execution", section: "execution", key: "maxSlippageBps", label: "最大滑点保护", unit: "bps", max: 1000, integer: true, hint: "100 bps = 1%。限价 IOC 需要正的滑点上限。" },
  { page: "market", section: "market", key: "minQuoteVolume24h", label: "24h 成交额下限", unit: "USDT", hint: "低于此值则剔除，填 0 不限。" },
  { page: "market", section: "market", key: "maxQuoteVolume24h", label: "24h 成交额上限", unit: "USDT", hint: "高于此值则剔除，填 0 不限。" },
  { page: "market", section: "market", key: "maxSymbols", label: "最大监控币种数", unit: "种", integer: true, hint: "填 0 保留全部通过过滤的标的。" },
  { page: "market", section: "market", key: "excludeSymbols", label: "排除币种（黑名单）", kind: "symbols", hint: "币种或交易对用逗号分隔。黑名单优先。" },
  { page: "market", section: "market", key: "includeSymbols", label: "只监控（白名单）", kind: "symbols", hint: "只监控名单内币种，绕过成交额粗筛。留空按阈值筛选。" },
  { page: "market", section: "market", key: "excludeStable", label: "排除稳定币与杠杆代币", kind: "toggle", hint: "保存后按新条件重建监控池。" },
  { page: "scanner", section: "scanner", key: "changeWindowsSec", label: "涨跌幅窗口", unit: "秒", kind: "windows", hint: "输入 10 至 86400 的整数秒，逗号分隔，最多 12 项。86400 为 24h。" },
  { page: "scanner", section: "scanner", key: "volatilityWindowSec", label: "波动率窗口", unit: "秒", integer: true, min: 10, max: 86400, hint: "波动率统计区间，10 至 86400 秒。" },
  { page: "scanner", section: "scanner", key: "volumeSurgeWindowMin", label: "量比统计窗口", unit: "分钟", integer: true, min: 1, hint: "当前分钟量与过去窗口每分钟均量比较。" },
  { page: "scanner", section: "scanner", key: "alertChange1mPct", label: "1 分钟急涨高亮", unit: "%", hint: "达到阈值时记录异动。" },
  { page: "scanner", section: "scanner", key: "alertDrop5mPct", label: "5 分钟急跌高亮", unit: "%", hint: "填写跌幅绝对值。" },
  { page: "scanner", section: "scanner", key: "alertVolumeRatio", label: "量比高亮", unit: "倍", hint: "量比达到设定倍数时提醒。" },
  { page: "scanner", section: "scanner", key: "alertSpreadPct", label: "价差异动高亮", unit: "%", hint: "只影响提醒，不改变开仓价差限制。" },
];

export type SettingKey = Field["key"];
export type Inputs = Partial<Record<SettingKey, string>>;
export function scopeOf(page: EditorPage): Scope {
  return page === "market" || page === "scanner" ? "shared" : "account";
}
export function initialValue(cfg: AppConfig, field: Field): string {
  const value = (cfg[field.section] as Record<string, unknown>)[field.key];
  return Array.isArray(value) ? value.join(", ") : String(value ?? "");
}
const split = (value: string) => value.split(/[\s,，;|]+/).filter(Boolean);

function parse(field: Field, raw: string): number | string | boolean | string[] | number[] {
  switch (field.kind) {
    case "symbols": return [...new Set(split(raw.toUpperCase()))];
    case "windows": {
      const ns = split(raw).map(Number);
      if (!ns.length || ns.length > 12 || ns.some(n => !Number.isInteger(n) || n < 10 || n > 86400))
        throw Error("请填 1 至 12 个窗口，每项为 10 至 86400 的整数秒");
      return [...new Set(ns)].sort((a, b) => a - b);
    }
    case "toggle":
      if (raw !== "true" && raw !== "false") throw Error("请选择开关状态");
      return raw === "true";
    case "order":
      if (raw !== "MARKET" && raw !== "LIMIT_IOC") throw Error("请选择执行方式");
      return raw;
    default: {
      const n = Number(raw);
      if (!raw.trim() || !Number.isFinite(n)) throw Error("请填写数值，清空不会关闭限制");
      if (field.integer && !Number.isInteger(n)) throw Error("必须为整数");
      if (field.positive && n <= 0) throw Error("必须大于 0");
      if (n < (field.min ?? 0)) throw Error("不得低于 " + (field.min ?? 0));
      if (field.max !== undefined && n > field.max) throw Error("不得超过 " + field.max);
      return n;
    }
  }
}

// PUT requires all four sections. Never rebuild untouched values from displayed
// defaults, another editor or a newer poll. The original ETag travels with them.
export function prepareSettings(base: AppConfig, scope: Scope, inputs: Inputs) {
  const next = { ...base };
  const changes: { field: Field; before: string; after: string }[] = [];
  const errors: Inputs = {};
  for (const f of fields) {
    const raw = inputs[f.key];
    if (raw === undefined || scopeOf(f.page) !== scope || raw === initialValue(base, f)) continue;
    try {
      const parsed = parse(f, raw);
      Object.assign(next, { [f.section]: { ...next[f.section], [f.key]: parsed } });
      const before = initialValue(base, f), after = initialValue(next, f);
      if (before !== after) {
        if (f.key === "changeWindowsSec") next.scanner.showChange24h = next.scanner.changeWindowsSec.includes(86400);
        changes.push({ field: f, before, after });
      }
    } catch (e) {
      errors[f.key] = (e as Error).message;
    }
  }
  if (scope === "shared" && next.market.maxQuoteVolume24h > 0 && next.market.minQuoteVolume24h > next.market.maxQuoteVolume24h)
    errors.maxQuoteVolume24h = "成交额上限不能低于下限，或填 0 不限";
  if (scope === "account" && next.execution.orderType === "LIMIT_IOC" && !(next.execution.maxSlippageBps > 0))
    errors.maxSlippageBps = "限价 IOC 的滑点保护必须大于 0";
  return { next, changes, errors, valid: !Object.keys(errors).length };
}
