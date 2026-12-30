import type { ScannerConfig, Snapshot } from "./types";

export type WatchKey = `chg:${number}` | "volatilityPct" | "volumeRatio" | "quoteVolume24h" | "spreadPct";
export type Metric = { key: WatchKey; label: string; title: string; period?: string };
export type SortChoice = { key: WatchKey; desc: boolean; changeKey?: WatchKey };

function period(sec: number) {
  return sec % 3600 === 0 ? sec / 3600 + "h" : sec % 60 === 0 ? sec / 60 + "m" : sec + "s";
}

// 始终按快照中的周期命名。旧服务未提供动态窗口时才读取配置。
export function watchMetrics(rows: Snapshot[], scanner?: ScannerConfig): Metric[] {
  const actual = rows.find(s => s.changes?.length)?.changes?.map(c => c.windowSec);
  const configured = scanner?.changeWindowsSec;
  const windows = actual ?? (configured?.length ? configured : [60, 300, 900]);
  const times = [...new Set(windows)].sort((a, b) => a - b);
  const vol = period(rows.find(s => s.volatilityWindowSec)?.volatilityWindowSec || scanner?.volatilityWindowSec || 900);
  return [
    ...times.map((sec): Metric => ({
      key: `chg:${sec}`, period: period(sec), label: period(sec) + "%",
      title: sec === 86400 ? "交易所 24h 涨跌幅，随行情池更新" : `近${period(sec)}涨跌幅`,
    })),
    { key: "volatilityPct", label: vol + "波动", title: `近${vol}高低价差 ÷ 窗口起始采样价，长周期按分钟统计` },
    { key: "volumeRatio", label: "量比", title: "近 1 分钟成交量 ÷ 统计窗口分钟均量" },
    { key: "quoteVolume24h", label: "24h额", title: "24 小时成交额（计价币）" },
    { key: "spreadPct", label: "价差", title: "买卖一价差率，≈ 表示定时快照" },
  ];
}

export function watchSort(metrics: Metric[], choice?: SortChoice) {
  const changes = metrics.filter(m => m.period);
  const selected = metrics.find(m => m.key === choice?.key);
  const primary = changes.filter(m => m.period?.endsWith("h")).at(-1) ?? changes[0];
  const change = selected?.period ? selected : changes.find(m => m.key === choice?.changeKey) ?? primary;
  const volatility = metrics.find(m => m.key === "volatilityPct")!;
  return { active: selected ?? change, primary, change, volatility, desc: selected ? choice?.desc !== false : true };
}
export type WatchSort = ReturnType<typeof watchSort>;

// 保留核心双列的相对位置。空间不足时优先显示排序列，避免排序后找不到数值。
export function visibleMetrics(metrics: Metric[], { active, primary, change, volatility }: WatchSort, slots: number) {
  if (slots <= 1) return [active];
  const others = metrics.filter(m => m !== primary && m !== volatility);
  // 有额外空间时优先补齐小时周期，其后显示量比、短周期和流动性指标。
  const priority = (m: Metric) => m.period?.endsWith("h") ? 0 : m.key === "volumeRatio" ? 1 : m.period ? 2 : 3;
  others.sort((a, b) => priority(a) - priority(b));
  const cols = [primary, volatility, ...others].slice(0, slots);
  // 已可见的表头位置保持稳定，方便连续点击切换方向。
  if (!cols.includes(change)) cols[0] = change;
  if (!cols.includes(active)) {
    if (cols.at(-1) === change && slots > 2) cols[0] = active;
    else cols[cols.length - 1] = active;
  }
  return cols;
}

export function readMetric(s: Snapshot, key: WatchKey): number | undefined {
  let value: number | undefined;
  switch (key) {
    case "volumeRatio": value = s.optionVolumeStatus ? undefined : s.volumeRatio; break;
    case "volatilityPct": value = s.volatilityIncomplete ? undefined : s.volatilityPct; break;
    case "quoteVolume24h": value = s.hasQuoteVolume24h === false ? undefined : s.quoteVolume24h; break;
    case "spreadPct": value = s.hasSpread === false || s.bookSource === "paused" ? undefined : s.spreadPct; break;
    default: {
      const sec = Number(key.slice(4));
      if (sec === 86400 && s.hasChange24h === false) return;
      const hit = s.changes?.find(c => c.windowSec === sec);
      if (hit) value = hit.unavailable ? undefined : hit.pct;
      else if (sec === 86400) value = s.change24hPct;
      else if (!s.changes?.length) {
        if (sec === 60) value = s.change1mPct;
        if (sec === 300) value = s.change5mPct;
        if (sec === 900) value = s.change15mPct;
      }
    }
  }
  return Number.isFinite(value) ? value : undefined;
}

export function rankWatchlist(symbols: Snapshot[], search: string, sort: WatchSort) {
  const query = search.trim().toUpperCase().replace(/[/_]/g, "");
  const matched = query ? symbols.filter(s => s.symbol.replaceAll("_", "").includes(query)) : symbols;
  let up = 0, down = 0, flat = 0, max = 0;
  // 每帧每个币只取一次排序值。缺测不计入涨跌家数，升序降序都置底。
  const ranked = matched.map(s => {
    const change = readMetric(s, sort.change.key);
    if (change !== undefined) {
      if (change > 0) up++;
      else if (change < 0) down++;
      else flat++;
    }
    const value = sort.active === sort.change ? change : readMetric(s, sort.active.key);
    if (value !== undefined) max = Math.max(max, Math.abs(value));
    const gapped = sort.active.key === "volatilityPct" && !!s.volatilityGapped;
    return { s, value, gapped };
  });
  ranked.sort((a, b) => {
    if (a.value === undefined || b.value === undefined) {
      return Number(a.value === undefined) - Number(b.value === undefined) || a.s.symbol.localeCompare(b.s.symbol);
    }
    // 缺分钟的区间振幅仅为观测值，单独排在完整数据之后。
    if (a.gapped !== b.gapped) return a.gapped ? 1 : -1;
    if (a.value === b.value) return a.s.symbol.localeCompare(b.s.symbol);
    return sort.desc ? b.value - a.value : a.value - b.value;
  });
  return { rows: ranked.map(item => item.s), up, down, flat, max };
}
