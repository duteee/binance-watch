import type { RadarConfig, RadarHit, RadarReading, Snapshot, SubscriptionConfig } from "./types";
import { bookImpact } from "./subscriptions.ts";

export const radarFields = {
  rise: "alertChange1mPct", drop: "alertDrop5mPct",
  volume: "alertVolumeRatio", spread: "alertSpreadPct",
} as const;
export type RadarField = typeof radarFields[keyof typeof radarFields];
const legacy: Record<string, RadarHit["rule"] | undefined> = {
  "1m急涨": "rise", "5m急跌": "drop", "量价齐升": "volume", "价差异动": "spread",
};

export function radarPeriod(seconds: number) {
  return seconds % 60 === 0 ? seconds / 60 + " 分钟" : seconds + " 秒";
}

// 切换扫描市场只改变数据来源，不改变用户的开关。
export function radarFeedNote(universe: string, radar: RadarConfig, subscriptions?: SubscriptionConfig) {
  if (!radar.enabled) return "";
  if (universe === "futures" && radar.spreadEnabled) {
    if (subscriptions && subscriptions.mode !== "realtime")
      return "U 本位 · " + bookImpact(subscriptions) + "可在「行情订阅」调整。";
    return "U 本位价差来自实时买卖一。盘口断开或过期时暂停价差提示。";
  }
  if (universe === "options" && radar.volumeEnabled)
    return "期权按盘口中间价计算涨幅，近 1 分钟成交量按合约逐笔累加。";
  return "";
}

type Spread = Pick<Snapshot, "hasSpread" | "spreadPct" | "bookSource" | "bookAt">;
export function formatSpread(s: Spread, compact = false) {
  if (s.bookSource === "paused") return "已暂停";
  if (s.hasSpread === false || !Number.isFinite(s.spreadPct)) return "—";
  const value = s.spreadPct.toFixed(2) + "%";
  return s.bookSource === "snapshot" ? compact ? "≈" + value : value + "（快照）" : value;
}

export function spreadHint(s: Spread) {
  if (s.bookSource === "paused") return "节流模式下已暂停此标的的买卖一价差";
  if (s.hasSpread === false) return "暂无有效盘口";
  if (s.bookSource === "snapshot")
    return "盘口快照" + (s.bookAt ? " · " + new Date(s.bookAt).toLocaleTimeString() : "") + " · 仅用于展示和价差异动提醒";
}

type VolumeStatus = NonNullable<Snapshot["optionVolumeStatus"]>;
const volumeMessages: Record<VolumeStatus, { label: string; hint: string; summary: string }> = {
  syncing: {
    label: "回补中", summary: "正在回补成交",
    hint: "正在恢复期权逐笔成交，补齐后自动显示量比。",
  },
  incomplete: {
    label: "重试中", summary: "正在重试",
    hint: "期权逐笔成交尚未补齐，正在自动重试。",
  },
  partial: {
    label: "等待窗口更新", summary: "等待窗口更新",
    hint: "当前只有整分钟成交量，无法精确计算窗口内的部分成交量。窗口边界移过该分钟后，量比会自动恢复。",
  },
};
const volumeStatuses = Object.keys(volumeMessages) as VolumeStatus[];

// 新版后端若返回未知状态，仍需隐藏占位量比。
function volumeState(status?: VolumeStatus) {
  return status && !Object.hasOwn(volumeMessages, status) ? "syncing" : status;
}

export function formatVolumeRatio(s: Pick<Snapshot, "optionVolumeStatus" | "volumeRatio">, decimals = 2) {
  const state = volumeState(s.optionVolumeStatus);
  return state ? "— " + volumeMessages[state].label : s.volumeRatio.toFixed(decimals) + "x";
}

export function volumeStatusHint(status?: VolumeStatus) {
  const state = volumeState(status);
  return state && volumeMessages[state].hint;
}

type VolumeCounts = Partial<Record<VolumeStatus, number>>;

function volumeNotice(counts: VolumeCounts, impact: string) {
  const affected = volumeStatuses.reduce((sum, state) => sum + (counts[state] ?? 0), 0);
  if (!affected) return "";
  const detail = volumeStatuses.filter(state => counts[state]).map(state => {
    const count = counts[state];
    return (count === affected ? "" : `${count} 个`) + volumeMessages[state].summary;
  }).join("，");
  return `${affected} 个期权合约${impact}，${detail}。`;
}

export function optionVolumeNote(universe: string, symbols: Pick<Snapshot, "optionVolumeStatus" | "optionRadarVolumeStatus">[]) {
  if (universe !== "options") return "";
  const table: VolumeCounts = {}, radar: VolumeCounts = {};
  let same = true;
  for (const s of symbols) {
    const row = volumeState(s.optionVolumeStatus), rule = volumeState(s.optionRadarVolumeStatus);
    if (row) table[row] = (table[row] ?? 0) + 1;
    if (rule) radar[rule] = (radar[rule] ?? 0) + 1;
    // 数量相同也可能是不同合约，只有逐行一致时才合并说明。
    if (s.optionVolumeStatus !== s.optionRadarVolumeStatus) same = false;
  }
  const unavailable = "暂不显示行情量比", paused = "暂停「量价齐升」提醒";
  if (same) return volumeNotice(table, unavailable + "，并" + paused);
  return volumeNotice(table, unavailable) + volumeNotice(radar, paused);
}

// Preserve a small positive change and avoid rounding a hit below its threshold.
function value(n: number, min: number) {
  const rounded = +n.toFixed(3);
  return rounded < min || (rounded === 0 && n !== 0) ? String(n) : String(rounded);
}

function explain(h: RadarHit) {
  const n = value(h.value, h.threshold);
  if (h.rule === "volume") {
    const ratio = `量比 ${n} ≥ ${h.threshold} 倍`;
    if (!h.windowSec || h.risePct === undefined) return ratio;
    const min = h.minRisePct ?? 0;
    return `${ratio} · ${radarPeriod(h.windowSec)}涨幅 ${value(h.risePct, min)}% ${min > 0 ? "≥" : ">"} ${min}%`;
  }
  const measure = h.rule === "spread" ? "买卖价差" : h.rule === "drop" ? "跌幅" : "涨幅";
  return `${measure} ${n}% ≥ ${h.threshold}%`;
}

// A historical row describes the rule at that instant. Never infer its
// threshold from the current settings, including on pre-upgrade events.
export function radarItems(reading: RadarReading) {
  return reading.tags.map((tag, i) => {
    const hit = reading.hits?.[i];
    const rule = hit?.rule ?? legacy[tag];
    const label = rule === "spread" && reading.bookSource === "snapshot" ? "价差异动 · 快照"
      : hit?.windowSec && (rule === "rise" || rule === "drop")
      ? radarPeriod(hit.windowSec) + (rule === "rise" ? "急涨" : "急跌")
      : tag.replace(/^(\d+)m/, "$1 分钟");
    const detail = hit ? explain(hit) : "";
    const baseline = hit?.baselineMin ? `最近 1 分钟成交量 ÷ ${hit.baselineMin} 分钟窗口内每分钟均量` : "";
    const cooldown = hit?.cooldownSec ? "重复记录冷却 " + radarPeriod(hit.cooldownSec) : "";
    return { rule, field: rule && radarFields[rule], label, detail, hint: [detail, baseline, cooldown].filter(Boolean).join(" · ") };
  });
}
