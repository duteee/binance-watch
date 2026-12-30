import { radarFields, radarPeriod } from "./radar.ts";
import { bookModes, subscriptionConfig, subscriptionIntervals } from "./subscriptions.ts";
import type { AppConfig, RadarConfig, ScannerConfig, SubscriptionConfig } from "./types";

export type Scope = "account" | "shared";
export type EditorPage = "limits" | "manual" | "execution" | "market" | "scanner" | "radar" | "subscriptions";
type Sections = Pick<AppConfig, "risk" | "execution" | "market" | "scanner"> & { radar: RadarConfig; subscriptions: SubscriptionConfig };
type Section = keyof Sections;
type Field = {
  [S in Section]: {
    section: S;
    key: Exclude<keyof Sections[S], "radar" | "subscriptions"> & string;
    page: EditorPage;
    label: string;
    hint: string;
    unit?: string;
    kind?: "symbols" | "windows" | "toggle" | "order" | "bookMode" | "bookInterval";
    min?: number;
    max?: number;
    integer?: boolean;
    positive?: boolean;
  }
}[Section];

// Legacy responses have only the four thresholds. Keep the inferred settings
// out of unrelated PUTs, including when the statistics window is edited.
export function radarConfig(s: ScannerConfig): RadarConfig {
  return s.radar ?? {
    enabled: true, riseEnabled: s.alertChange1mPct > 0, dropEnabled: s.alertDrop5mPct > 0,
    volumeEnabled: s.alertVolumeRatio > 0, spreadEnabled: s.alertSpreadPct > 0,
    riseWindowSec: 60, dropWindowSec: 300, volumeWindowSec: 60,
    volumeBaselineMin: s.volumeSurgeWindowMin > 0 ? Math.min(70, s.volumeSurgeWindowMin) : 60,
    volumeMinRisePct: 0, riseCooldownSec: 0, dropCooldownSec: 0, volumeCooldownSec: 0, spreadCooldownSec: 0,
  };
}

const period = (key: Extract<keyof RadarConfig, `${string}WindowSec`>, label: string): Field => ({
  page: "radar", section: "radar", key, label, unit: "秒", min: 10, max: 3600, integer: true, hint: "10 至 3600 秒，须为整数",
});
function radarRule(id: keyof typeof radarFields, name: string, fallback: number, label: string, params: Field[]) {
  const enabled = `${id}Enabled` as const;
  const cooldown = `${id}CooldownSec` as const;
  const threshold = radarFields[id];
  const fields: Field[] = [
    ...params,
    { page: "radar", section: "scanner", key: threshold, label, unit: id === "volume" ? "倍" : "%", positive: true, hint: "填写正数，停用请使用规则开关" },
    { page: "radar", section: "radar", key: cooldown, label: "冷却时间", unit: "秒", min: 0, max: 86400, integer: true, hint: "0 至 86400 秒，须为整数" },
  ];
  return { name, enabled, threshold, fallback, cooldown, fields };
}

export const radarRules = [
  radarRule("rise", "价格急涨", 3, "涨幅下限", [period("riseWindowSec", "涨幅周期")]),
  radarRule("drop", "价格急跌", 4, "跌幅下限", [period("dropWindowSec", "跌幅周期")]),
  radarRule("volume", "量价齐升", 5, "量比下限", [
    period("volumeWindowSec", "涨幅周期"),
    { page: "radar", section: "radar", key: "volumeMinRisePct", label: "涨幅下限", unit: "%", hint: "填 0 时要求涨幅大于 0" },
    { page: "radar", section: "radar", key: "volumeBaselineMin", label: "量比基准", unit: "分钟", min: 1, max: 70, integer: true, hint: "1 至 70 分钟，须为整数" },
  ]),
  radarRule("spread", "价差异动", 1.5, "价差下限", []),
];

export function radarCondition(rule: typeof radarRules[number], scanner: ScannerConfig) {
  const r = radarConfig(scanner);
  const value = scanner[rule.threshold] || rule.fallback;
  switch (rule.enabled) {
    case "riseEnabled":
      return radarPeriod(r.riseWindowSec) + "涨幅 ≥ " + value + "%";
    case "dropEnabled":
      return radarPeriod(r.dropWindowSec) + "跌幅 ≥ " + value + "%";
    case "volumeEnabled":
      return radarPeriod(r.volumeWindowSec) + "涨幅 " + (r.volumeMinRisePct > 0 ? "≥ " + r.volumeMinRisePct : "> 0") +
        "% 且量比 ≥ " + value + " 倍（" + r.volumeBaselineMin + " 分钟基准）";
    case "spreadEnabled":
      return "买卖价差 ≥ " + value + "%";
  }
}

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
  { page: "subscriptions", section: "subscriptions", key: "mode", label: "U 本位盘口模式", kind: "bookMode", hint: "只调整普通标的的买卖一报价。" },
  { page: "subscriptions", section: "subscriptions", key: "intervalSec", label: "均衡模式 · 盘口快照间隔", unit: "秒", kind: "bookInterval", hint: "仅均衡模式生效。" },
  { page: "subscriptions", section: "subscriptions", key: "followSelection", label: "选中标的时保留实时盘口", kind: "toggle", hint: "仅均衡和节流模式生效。" },
  { page: "radar", section: "radar", key: "enabled", label: "异动雷达总开关", kind: "toggle", hint: "关闭后保留各项设置。" },
  ...radarRules.flatMap(({ name, enabled, fields }): Field[] => [
    { page: "radar", section: "radar", key: enabled, label: name, kind: "toggle", hint: "关闭后保留参数。" },
    ...fields.map(f => ({ ...f, label: name + " · " + f.label })),
  ]),
];

export type SettingKey = Field["key"];
export type Inputs = Partial<Record<SettingKey, string>>;
export function scopeOf(page: EditorPage): Scope {
  return page === "market" || page === "scanner" || page === "radar" || page === "subscriptions" ? "shared" : "account";
}
export function settingHint(field: Field, config: AppConfig, multiMarket?: boolean) {
  if (field.key === "volumeSurgeWindowMin" && config.market.universe === "options")
    return "期权量比 = 近 1 分钟成交量 ÷ 窗口内每分钟均量。超过 70 分钟时保留原值，计算只用最近 70 分钟。";
  if (field.key === "trailingStopPct" && !multiMarket)
    return "单市场需峰值浮盈先达到阈值后才启用移动止损。";
  if (field.key === "maxSlippageBps" && config.execution.orderType !== "LIMIT_IOC")
    return "不限制市价单。多市场自动期权委托仍使用该值，填 0 时默认 50 bps。";
  return field.hint;
}
export function initialValue(cfg: AppConfig, field: Field): string {
  const value = field.section === "radar" ? radarConfig(cfg.scanner)[field.key]
    : field.section === "subscriptions" ? subscriptionConfig(cfg.scanner)[field.key]
    : (cfg[field.section] as Record<string, unknown>)[field.key];
  return Array.isArray(value) ? value.join(", ") : String(value ?? "");
}
const split = (value: string) => value.split(/[\s,，;|]+/).filter(Boolean);

function parse(field: Field, raw: string): number | string | boolean | string[] | number[] {
  switch (field.kind) {
    case "bookMode":
      if (!Object.hasOwn(bookModes, raw)) throw Error("请选择盘口模式");
      return raw;
    case "bookInterval":
      if (!subscriptionIntervals.some(n => String(n) === raw)) throw Error("请选择快照间隔");
      return Number(raw);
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
      if (!raw.trim() || !Number.isFinite(n)) throw Error(field.page === "radar" ? "请填写数值，停用请使用开关" : "请填写数值，清空不会关闭限制");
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
  const values = { ...inputs };
  if (scope === "shared") {
    for (const rule of radarRules) {
      if (values[rule.enabled] === "true" && !base.scanner[rule.threshold] && values[rule.threshold] === undefined)
        values[rule.threshold] = String(rule.fallback);
    }
  }
  for (const f of fields) {
    const raw = values[f.key];
    if (raw === undefined || scopeOf(f.page) !== scope || raw === initialValue(base, f)) continue;
    try {
      const parsed = parse(f, raw);
      if (f.section === "subscriptions") {
        const subscriptions = subscriptionConfig(next.scanner);
        next.scanner = { ...next.scanner, subscriptions: { ...subscriptions, [f.key]: parsed } };
      } else if (f.section === "radar") {
        if (String(parsed) === initialValue(base, f)) continue;
        const radar = next.scanner.radar ?? radarConfig(base.scanner);
        next.scanner = { ...next.scanner, radar: { ...radar, [f.key]: parsed } };
      } else {
        Object.assign(next, { [f.section]: { ...next[f.section], [f.key]: parsed } });
      }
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
  if (scope === "shared" && next.scanner.radar) {
    for (const rule of radarRules) {
      if (next.scanner.radar[rule.enabled] && !(next.scanner[rule.threshold] > 0))
        errors[rule.threshold] ??= "启用规则时阈值必须大于 0";
    }
  }
  if (scope === "account" && next.execution.orderType === "LIMIT_IOC" && !(next.execution.maxSlippageBps > 0))
    errors.maxSlippageBps = "限价 IOC 的滑点保护必须大于 0";
  return { next, changes, errors, valid: !Object.keys(errors).length };
}
