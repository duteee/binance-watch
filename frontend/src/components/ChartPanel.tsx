import { useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { formatSpread, formatVolumeRatio, spreadHint, volumeStatusHint } from "../lib/radar";
import { useQuery } from "@tanstack/react-query";
import { Check, ChevronDown, ChevronRight, Download, Flame, Plus, RotateCcw, Ruler, Trash2, X } from "lucide-react";
import {
  CandlestickSeries, createChart, createSeriesMarkers, HistogramSeries, LineSeries, LineStyle, TickMarkType,
  type IChartApi, type IPriceLine, type ISeriesApi, type ISeriesMarkersPluginApi, type Time, type UTCTimestamp,
} from "lightweight-charts";
import { api } from "../lib/api";
import { MarketSnapshotPanel } from "./MarketSnapshotPanel";
import { backtestEndNote, backtestRange, BT_RANGE_OPTS, candlePrecision, chartPaneSizes, mapBtMarkers, MAX_BARS, mergePage, reviewInterval, reviewWindow, tradePoints, type BtRangeKey, type CandleWindow } from "../lib/chartData";
import { tradePins } from "../lib/tradePins";
import { marketLabels, modeLabels } from "../lib/trading";
import { tradeLegs, tradeTime } from "../lib/tradeMetrics";
import { TF_SECONDS } from "../lib/timeframes";
import { needsReplay } from "../lib/eventReplay";
import { fmtPct, fmtPrice, fmtPriceTick, fmtSymbol, fmtTaipeiDate, fmtTaipeiFull, fmtTaipeiTick, fmtUsdt, fmtVol } from "../lib/format";
import type { BtActivation, BtTrade, Candle } from "../lib/types";
import { atr as calcAtr, bollinger as calcBollinger, kdj as calcKdj, macd as calcMacd, smaSeries, smaValues } from "../lib/indicators";
import { useStore } from "../lib/store";
import { clientLog } from "../lib/logger";
import { chartColors, useThemeStore } from "../lib/theme";
import { fmtNotionalUsdt, formatBtEntryReason, formatBtExitReason, sideLabelZh, tradeNotional } from "../lib/tradeFormat";

/** #rrggbb + 透明度 → rgba()（供成交量/MACD 柱按当前主题涨跌色着色）。 */
function hexToRgba(hex: string, alpha: number): string {
  const m = hex.trim().match(/^#([0-9a-f]{6})$/i);
  if (!m) return hex;
  const n = parseInt(m[1], 16);
  return `rgba(${(n >> 16) & 255},${(n >> 8) & 255},${n & 255},${alpha})`;
}
import { Badge } from "./ui/badge";
import { Card, CardHeader } from "./ui/card";
import { cn } from "../lib/utils";

const EMPTY_CANDLES: Candle[] = [];

function toLocalInputVal(ms: number): string {
  const d = new Date(ms);
  const p = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`;
}

function parseLocalInputSec(s: string): number {
  if (!s) return 0;
  const ms = new Date(s).getTime();
  return Number.isFinite(ms) ? Math.floor(ms / 1000) : 0;
}

// 统一时间周期：全部走同一 K 线接口（按市场端点拉取）。limit 为首屏条数，
// 也是向左滑动到已加载边缘时一次向前翻页的条数（后端单次上限 1000）。
type Tf = "1m" | "3m" | "5m" | "15m" | "30m" | "1h" | "2h" | "4h" | "6h" | "12h" | "1d" | "1w";

const TF_CONFIG: Record<Tf, { limit: number; refetchMs: number }> = {
  "1m": { limit: 1000, refetchMs: 5000 },
  "3m": { limit: 960, refetchMs: 10000 },
  "5m": { limit: 864, refetchMs: 10000 },
  "15m": { limit: 480, refetchMs: 30000 },
  "30m": { limit: 360, refetchMs: 30000 },
  "1h": { limit: 240, refetchMs: 60000 },
  "2h": { limit: 200, refetchMs: 120000 },
  "4h": { limit: 180, refetchMs: 120000 },
  "6h": { limit: 180, refetchMs: 180000 },
  "12h": { limit: 160, refetchMs: 300000 },
  "1d": { limit: 120, refetchMs: 300000 },
  "1w": { limit: 120, refetchMs: 300000 }
};

// 可见范围左边缘在多少根以内视为「滑到已加载数据的开头」，触发向前加载一页。
const LOAD_OLDER_THRESHOLD = 10;

const TF_LIST = Object.keys(TF_CONFIG) as Tf[];
const HOTKEY_TFS: Tf[] = ["1m", "5m", "15m", "1h", "1d"];

interface MaItem {
  period: number;
  color: string;
  enabled: boolean;
}

const MA_PALETTE = ["#f0b90b", "#4da3ff", "#ff7ab8", "#a06bff", "#00d4aa", "#fb923c", "#38bdf8", "#e5e7eb"];
const DEFAULT_MAS: MaItem[] = [
  { period: 5, color: "#f0b90b", enabled: true },
  { period: 10, color: "#4da3ff", enabled: true },
  { period: 20, color: "#ff7ab8", enabled: true },
];
const QUICK_MA_PERIODS = [7, 26, 30, 60, 120];
const MA_STORAGE_KEY = "bt-chart-mas";

function loadMaConfigs(): MaItem[] {
  try {
    const raw = localStorage.getItem(MA_STORAGE_KEY);
    if (!raw) return DEFAULT_MAS;
    const arr = JSON.parse(raw);
    if (!Array.isArray(arr)) return DEFAULT_MAS;
    const seen = new Set<number>();
    const out: MaItem[] = [];
    for (const item of arr) {
      const p = Math.round(Number(item?.period));
      if (!Number.isFinite(p) || p < 1 || p > 500 || seen.has(p)) continue;
      seen.add(p);
      out.push({
        period: p,
        color: typeof item?.color === "string" && item.color ? item.color : MA_PALETTE[out.length % MA_PALETTE.length],
        enabled: item?.enabled !== false,
      });
    }
    return out.length > 0 ? out.slice(0, 10) : DEFAULT_MAS;
  } catch {
    return DEFAULT_MAS;
  }
}

function saveMaConfigs(mas: MaItem[]) {
  try {
    localStorage.setItem(MA_STORAGE_KEY, JSON.stringify(mas));
  } catch { /* ignore */ }
}

// X 轴与悬浮栏的台湾习惯时间格式（Asia/Taipei）：日内 HH:mm、跨日 MM/DD、跨月 YYYY/MM、跨年 YYYY年。
function fmtAxisTick(tsSec: number, tickMarkType: TickMarkType): string {
  switch (tickMarkType) {
    case TickMarkType.Year: return fmtTaipeiTick(tsSec, "year");
    case TickMarkType.Month: return fmtTaipeiTick(tsSec, "month");
    case TickMarkType.DayOfMonth: return fmtTaipeiTick(tsSec, "day");
    case TickMarkType.TimeWithSeconds: return fmtTaipeiTick(tsSec, "timeSec");
    default: return fmtTaipeiTick(tsSec, "time");
  }
}

function fmtHoverTime(tsSec: number, tf: Tf): string {
  return TF_SECONDS[tf] >= 86400 ? fmtTaipeiDate(tsSec) : fmtTaipeiFull(tsSec);
}

interface HoverInfo {
  time: number;
  open: number;
  high: number;
  low: number;
  close: number;
  volume: number;
  /** 相对前一根收盘的涨跌额（首根为相对自身开盘） */
  change: number;
  /** 相对前一根收盘的涨跌幅 %（首根为相对自身开盘） */
  changePct: number;
  /** 振幅 %：(高-低)/前收（首根用开盘作分母） */
  amplitudePct: number;
  /** 前一根收盘价（首根无，用开盘） */
  prevClose: number;
  bollUpper?: number;
  bollMid?: number;
  bollLower?: number;
  /** ATR(14) 占收盘价比例 %（当前周期波动状态） */
  atrPct?: number;
  ma?: { label: string; color: string; value: number }[];
  dif?: number;
  dea?: number;
  hist?: number;
  k?: number;
  d?: number;
  j?: number;
}

function loadBoolPref(key: string, def: boolean): boolean {
  try {
    const v = localStorage.getItem(key);
    return v === null ? def : v === "1";
  } catch {
    return def;
  }
}

export default function ChartPanel({ embedded, popup = false }: { embedded?: boolean; popup?: boolean } = {}) {
  const universe = useStore((s) => s.status?.universe ?? "");
  const review = useStore((s) => s.review);
  if (!!review?.popup !== popup) return null;
  // Isolate historical windows from live pagination, saved backtest state and delayed responses.
  return <MarketChart key={universe + "|" + (review?.trade.id ?? "live")} universe={universe} embedded={embedded} />;
}

function MarketChart({ universe, embedded }: { universe: string; embedded?: boolean }) {
  const review = useStore((s) => s.review);
  const trade = review?.trade;
  const exitReview = useStore((s) => s.reviewTrade);
  const selected = useStore((s) => trade?.symbol ?? s.selected);
  const snap = useStore((s) => trade ? undefined : s.symbols.find((x) => x.symbol === s.selected));
  const trades = useStore((s) => trade ? undefined : s.trades);
  const mode = useStore((s) => s.status?.execMode);
  const activeTargets = useStore((s) => trade ? undefined : s.activeTargets);
  const [tf, setTfState] = useState<Tf>(() => {
    let preferred: Tf = "15m";
    try {
      const v = localStorage.getItem("bt-chart-tf") as Tf | null;
      if (v && TF_LIST.includes(v)) preferred = v;
    } catch { /* ignore */ }
    return trade ? reviewInterval(trade, preferred) as Tf : preferred;
  });
  const history = trade && reviewWindow(trade, tf);
  const reviewError = trade?.universe && trade.universe !== universe
    ? `交易市场不匹配，请切换至${marketLabels[trade.universe] ?? trade.universe}市场后查看`
    : trade && !history ? "台账时间无效，无法定位开平仓" : "";
  const setTf = (next: Tf) => {
    if (trade && !reviewWindow(trade, next)) return;
    setTfState(next);
    if (trade) return;
    try { localStorage.setItem("bt-chart-tf", next); } catch { /* ignore */ }
  };
  // 复盘期间只画台账买卖点，保留用户原来的回测偏好。
  const [btStrategyId, setBtStrategyId] = useState<string>(() => {
    if (trade) return "";
    try { return localStorage.getItem("bt-chart-strategy") ?? ""; } catch { return ""; }
  });
  const [btRangeKey, setBtRangeKey] = useState<BtRangeKey>(() => {
    try { return (localStorage.getItem("bt-chart-range") as BtRangeKey) || "2000b"; } catch { return "2000b"; }
  });
  const [customStartInput, setCustomStartInput] = useState<string>(() => toLocalInputVal(Date.now() - 3 * 86400 * 1000));
  const [customEndInput, setCustomEndInput] = useState<string>(() => toLocalInputVal(Date.now()));
  const [appliedCustom, setAppliedCustom] = useState<{ startSec: number; endSec: number }>(() => ({
    startSec: Math.floor(Date.now() / 1000) - 3 * 86400,
    endSec: Math.floor(Date.now() / 1000),
  }));
  const [customRangeErr, setCustomRangeErr] = useState("");
  const [showPoolMarkers, setShowPoolMarkers] = useState(() => loadBoolPref("bt-chart-pool-markers", true));
  const [btDetailsOpen, setBtDetailsOpen] = useState(false);
  const [showMacd, setShowMacd] = useState(() => loadBoolPref("bt-chart-macd", true));
  const [showKdj, setShowKdj] = useState(() => loadBoolPref("bt-chart-kdj", false));
  const [showBoll, setShowBoll] = useState(() => loadBoolPref("bt-chart-boll", false));
  const [showVolMa, setShowVolMa] = useState(() => loadBoolPref("bt-chart-volma", true));
  const togglePref = (setter: React.Dispatch<React.SetStateAction<boolean>>, key: string) => {
    setter((prev) => {
      const next = !prev;
      try { localStorage.setItem(key, next ? "1" : "0"); } catch { /* ignore */ }
      return next;
    });
  };
  // 自定义 MA 均线列表（周期、颜色、开关），持久化到 localStorage。
  const [mas, setMas] = useState<MaItem[]>(loadMaConfigs);
  const [newMaPeriod, setNewMaPeriod] = useState("26");
  const [maErr, setMaErr] = useState("");
  const updateMas = (updater: (prev: MaItem[]) => MaItem[]) => {
    setMas((prev) => {
      const next = updater(prev);
      saveMaConfigs(next);
      return next;
    });
  };
  const addCustomMa = (rawPeriod: number) => {
    const p = Math.round(rawPeriod);
    if (!Number.isFinite(p) || p < 1 || p > 500) {
      setMaErr("周期须为 1~500 的整数");
      return;
    }
    if (mas.some((m) => m.period === p)) {
      updateMas((prev) => prev.map((m) => (m.period === p ? { ...m, enabled: true } : m)));
      setMaErr("");
      return;
    }
    if (mas.length >= 10) {
      setMaErr("最多支持 10 条均线");
      return;
    }
    const usedColors = new Set(mas.map((m) => m.color));
    const color = MA_PALETTE.find((c) => !usedColors.has(c)) ?? MA_PALETTE[mas.length % MA_PALETTE.length];
    updateMas((prev) => [...prev, { period: p, color, enabled: true }].sort((a, b) => a.period - b.period));
    setMaErr("");
  };
  const [maMenuOpen, setMaMenuOpen] = useState(false);
  const [maMenuPos, setMaMenuPos] = useState<{ x: number; y: number } | null>(null);
  const maBtnRef = useRef<HTMLButtonElement>(null);
  const maPanelRef = useRef<HTMLDivElement>(null);
  // MA 下拉经 portal 以 fixed 定位渲染（见下方）：工具栏是 overflow-x-auto 容器，
  // 原 absolute 子菜单会被容器裁掉看不见，且后续兄弟层会遮盖。
  const toggleMaMenu = () => {
    if (maMenuOpen) { setMaMenuOpen(false); return; }
    setMaErr("");
    const btn = maBtnRef.current;
    const rect = btn?.getBoundingClientRect();
    if (btn && rect) {
      // App 根节点可能设 zoom：rect 为缩放后视觉坐标，portal 到 body 的 fixed 坐标需除以 zoom 还原。
      let zoom = 1;
      let el: HTMLElement | null = btn;
      while (el) {
        if (el.style?.zoom) { zoom = parseFloat(el.style.zoom) || 1; break; }
        el = el.parentElement;
      }
      const x = Math.min(rect.left / zoom, Math.max(0, window.innerWidth / zoom - 256));
      setMaMenuPos({ x, y: rect.bottom / zoom + 4 });
    }
    setMaMenuOpen(true);
  };
  const themeName = useThemeStore((s) => s.theme);
  const themeAccent = useThemeStore((s) => s.accent);
  const themeScheme = useThemeStore((s) => s.scheme);
  const themeKey = `${themeName}|${themeAccent}|${themeScheme}`;

  // MA 下拉菜单：展开时监听外部点击 / Esc / 滚动 / 窗口尺寸变化关闭（fixed 定位须随布局失效而关）。
  useEffect(() => {
    if (!maMenuOpen) return;
    const onDown = (e: MouseEvent) => {
      const t = e.target as Node;
      if (maBtnRef.current?.contains(t) || maPanelRef.current?.contains(t)) return;
      setMaMenuOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setMaMenuOpen(false);
    };
    const onScrollOrResize = () => setMaMenuOpen(false);
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    window.addEventListener("scroll", onScrollOrResize, true);
    window.addEventListener("resize", onScrollOrResize);
    return () => {
      document.removeEventListener("mousedown", onDown);
      document.removeEventListener("keydown", onKey);
      window.removeEventListener("scroll", onScrollOrResize, true);
      window.removeEventListener("resize", onScrollOrResize);
    };
  }, [maMenuOpen]);

  const [barInfo, setBarInfo] = useState<HoverInfo | null>(null);
  const [lastAtrPct, setLastAtrPct] = useState<number | null>(null);
  // 区间测量：开启后点击定起点、移动光标实时预览、再次点击固定终点（口径：起根收盘 → 止根收盘）。
  const [measureMode, setMeasureMode] = useState(false);
  const [measureAnchorTs, setMeasureAnchorTs] = useState<number | null>(null);
  const [measureEndTs, setMeasureEndTs] = useState<number | null>(null);
  const hoverTimeRef = useRef<number | null>(null);
  const measureStartLineRef = useRef<IPriceLine | null>(null);
  const measureEndLineRef = useRef<IPriceLine | null>(null);

  const hostRef = useRef<HTMLDivElement>(null);
  const chartRef = useRef<IChartApi | null>(null);
  const candleRef = useRef<ISeriesApi<"Candlestick"> | null>(null);
  const markersRef = useRef<ISeriesMarkersPluginApi<Time> | null>(null);
  const volRef = useRef<ISeriesApi<"Histogram"> | null>(null);
  const macdHistRef = useRef<ISeriesApi<"Histogram"> | null>(null);
  const difRef = useRef<ISeriesApi<"Line"> | null>(null);
  const deaRef = useRef<ISeriesApi<"Line"> | null>(null);
  const kRef = useRef<ISeriesApi<"Line"> | null>(null);
  const dRef = useRef<ISeriesApi<"Line"> | null>(null);
  const jRef = useRef<ISeriesApi<"Line"> | null>(null);
  const bollUpperRef = useRef<ISeriesApi<"Line"> | null>(null);
  const bollMidRef = useRef<ISeriesApi<"Line"> | null>(null);
  const bollLowerRef = useRef<ISeriesApi<"Line"> | null>(null);
  const volMaRef = useRef<ISeriesApi<"Line"> | null>(null);
  const maSeriesMapRef = useRef<Map<number, ISeriesApi<"Line">>>(new Map());
  const lastViewKeyRef = useRef("");
  const hoverIndexRef = useRef<Map<number, HoverInfo>>(new Map());
  const lastBarRef = useRef<HoverInfo | null>(null);
  // 图表只创建一次，回调里读最新周期需走 ref（避免闭包捕获初值 "15m"）。
  const tfRef = useRef(tf);
  tfRef.current = tf;
  const selectedRef = useRef(selected);
  selectedRef.current = selected;
  const viewKey = selected + "|" + tf;
  const viewKeyRef = useRef(viewKey);
  viewKeyRef.current = viewKey;

  // 全部已加载 K 线（最新页轮询结果与向历史翻页结果合并在此，轮询只更新尾部不丢历史）。
  const [loaded, setLoaded] = useState<CandleWindow>({ key: viewKey, rows: [] });
  const candles = loaded.key === viewKey ? loaded.rows : EMPTY_CANDLES;
  const [loadingOlder, setLoadingOlder] = useState(false);
  const candlesRef = useRef<Candle[]>([]);
  candlesRef.current = candles;
  const loadingOlderRef = useRef(false);
  const exhaustedRef = useRef(false); // 已翻到该币种上市以来的最早数据
  const pendingShiftRef = useRef(0); // 待应用的视图偏移条数（向前补了多少根）
  const suppressRangeRef = useRef(false); // 程序性调整视图（补数据后偏移）时不触发加载
  // 回测周期 = 策略定义周期（与图表显示周期解耦）：切换图表周期只改看图粒度，
  // 不再改变回测的 K 线聚合、按根计数的冷却/持有期与「近2000根」的实际时间段。
  const strategiesQ = useQuery({ queryKey: ["strategies"], queryFn: api.strategies, refetchInterval: 30000 });
  const cfgQ = useQuery({ queryKey: ["config"], queryFn: api.config });
  const btStratDef = strategiesQ.data?.find((s) => s.id === btStrategyId);
  const manualReplay = !!btStratDef && needsReplay(btStratDef);
  const btInterval = btStratDef?.timeframe || undefined;
  // 自定义历史模式仅当回测周期与图表周期一致时接管图表（回测 K 线即图表周期）；
  // 两者不一致时图表照常走实时/轮询 K 线，回测只驱动明细列表、不回灌不同周期的 K 线。
  const isCustomHist = !!btStrategyId && !manualReplay && btRangeKey === "custom" && btInterval === tf;
  const isCustomHistRef = useRef(isCustomHist);
  isCustomHistRef.current = isCustomHist;
  const prevCustomHistRef = useRef(isCustomHist);

  // 策略回测：按当前币种、策略定义周期与选定时间范围回测；随回测一并返回 K 线（免额外消耗权重），
  // 仅当回测周期与图表周期一致时才驱动入池/B/S/反手标记与图表 K 线同步。
  const btCapital = cfgQ.data?.risk.capitalUsdt ?? 100000;
  const btQ = useQuery({
    queryKey: [
      "backtest", universe, btStrategyId, btStratDef?.version, selected, btInterval ?? "none", btCapital, btRangeKey,
      btRangeKey === "custom" ? appliedCustom.startSec : 0,
      btRangeKey === "custom" ? appliedCustom.endSec : 0,
    ],
    enabled: !!universe && !!btStrategyId && !!selected && !!btInterval && !manualReplay,
    refetchInterval: btRangeKey === "custom" ? false : 300000,
    queryFn: () => {
      const { startTime, endTime } = backtestRange(btRangeKey, btInterval ?? "", appliedCustom, Math.floor(Date.now() / 1000));
      return api.backtest({
        universe, strategyId: btStrategyId, symbol: selected, interval: btInterval,
        startTime, endTime, capital: btCapital, feeRate: 0.001, includeCandles: true,
      });
    },
  });
  const btValid = useMemo(
    () => (btQ.data && btStrategyId && btQ.data.symbol === selected && btInterval && btQ.data.interval === btInterval ? btQ.data : undefined),
    [btQ.data, btStrategyId, selected, btInterval],
  );
  const btLoggedRef = useRef<Set<string>>(new Set());
  // 回测成败上报到系统日志（失败是重点：如权重用尽时后端 502，抽屉里能看到原文与币种/策略）
  useEffect(() => {
    if (btQ.isError && btQ.error) {
      const msg = btQ.error instanceof Error ? btQ.error.message : String(btQ.error);
      const key = "err|" + selected + "|" + (btInterval ?? "") + "|" + btStrategyId + "|" + msg;
      if (!btLoggedRef.current.has(key)) {
        btLoggedRef.current.add(key);
        clientLog("ERROR", "backtest", "回测失败", { symbol: selected, interval: btInterval, strategyId: btStrategyId, err: msg });
      }
    }
  }, [btQ.isError, btQ.error, selected, btInterval, btStrategyId]);
  useEffect(() => {
    const d = btValid;
    if (d) {
      const key = "ok|" + selected + "|" + d.interval + "|" + btStrategyId + "|" + d.bars + "|" + d.trades.length + "|" + (d.activations?.length ?? 0);
      if (!btLoggedRef.current.has(key)) {
        btLoggedRef.current.add(key);
        clientLog("INFO", "backtest", "回测完成", { symbol: selected, interval: d.interval, strategyId: btStrategyId, bars: d.bars, trades: d.trades.length, activations: d.activations?.length ?? 0, totalReturnPct: d.metrics.totalReturnPct });
      }
    }
  }, [btValid, selected, btStrategyId]);

  // 同步回测区间 K 线到主图：预设模式向历史合并（保留实时尾部）；自定义历史模式直接展示所选区间并自动适配视口。
  useEffect(() => {
    if (!btValid?.candles?.length) return;
    // 回测周期 ≠ 图表周期时不回灌 K 线（异周期 K 线会污染图表序列），明细仍照常展示。
    if (btValid.interval !== tf) return;
    if (isCustomHist) {
      lastViewKeyRef.current = selected + "|" + tf + "|custom|" + btValid.startTime + "|" + btValid.endTime;
      setLoaded({ key: viewKey, rows: btValid.candles });
      window.requestAnimationFrame(() => chartRef.current?.timeScale().fitContent());
    } else {
      setLoaded((prev) => mergePage(prev, viewKey, btValid.candles!));
    }
  }, [btValid, isCustomHist, selected, tf]);

  // 向历史加载一页：以已加载最早一根的开盘时间为界（endTime = 该时间ms - 1）向前取一页。
  // 期间切换了币种/周期则丢弃结果；加载期间再次滑动由 loadingOlderRef 防重复请求。
  const loadOlder = async () => {
    if (trade || isCustomHistRef.current || loadingOlderRef.current || exhaustedRef.current || suppressRangeRef.current) return;
    const cur = candlesRef.current;
    const chart = chartRef.current;
    if (cur.length === 0 || cur.length >= MAX_BARS || !chart) return;
    const key = viewKeyRef.current;
    const curTf = tfRef.current;
    const pageSize = TF_CONFIG[curTf].limit;
    const earliest = cur[0].ts;
    loadingOlderRef.current = true;
    setLoadingOlder(true);
    try {
      const older = await api.klines(universe, selectedRef.current, curTf, pageSize, earliest * 1000 - 1);
      if (chartRef.current !== chart || viewKeyRef.current !== key || isCustomHistRef.current) return;
      const remaining = MAX_BARS - cur.length;
      const fresh = older.filter((c) => c.ts < earliest).slice(-remaining);
      if (fresh.length === 0 || older.length < pageSize) exhaustedRef.current = true;
      if (fresh.length > 0) {
        // 前置插入新 K 线后逻辑索引整体右移，记偏移条数，数据 effect 在 setData 后按当时可见范围应用，
        // 保持当前画面不变（加载期间用户继续滑动也不会跳）。
        pendingShiftRef.current = fresh.length;
        setLoaded((prev) => mergePage(prev, key, fresh));
      }
    } catch (e) {
      // 拉取失败不标记耗尽，下次滑动到边缘可重试（同时上报系统日志便于排查）
      clientLog("WARN", "chart", "向历史加载K线失败（下次滑动到边缘时重试）", { symbol: selectedRef.current, interval: curTf, err: e instanceof Error ? e.message : String(e) });
    } finally {
      if (viewKeyRef.current === key && chartRef.current === chart) {
        loadingOlderRef.current = false;
        setLoadingOlder(false);
      }
    }
  };

  const candlesQ = useQuery({
    queryKey: ["klines", universe, selected, tf, history],
    enabled: !!universe && !!selected && !isCustomHist && !reviewError,
    queryFn: () => api.klines(universe, selected, tf, history?.limit ?? TF_CONFIG[tf].limit,
      history ? Math.min(Date.now(), history.endTime) : 0),
    refetchInterval: trade ? false : TF_CONFIG[tf].refetchMs
  });
  const candlesData = reviewError ? undefined : candlesQ.data;
  const klinesErrRef = useRef("");
  useEffect(() => {
    if (candlesQ.isError && candlesQ.error) {
      const msg = candlesQ.error instanceof Error ? candlesQ.error.message : String(candlesQ.error);
      const key = selected + "|" + tf + "|" + msg;
      if (klinesErrRef.current !== key) {
        klinesErrRef.current = key;
        clientLog("ERROR", "chart", "K线拉取失败", { symbol: selected, interval: tf, err: msg });
      }
    }
  }, [candlesQ.isError, candlesQ.error, selected, tf]);

  // 退出「自定义历史范围」回测时切回实时最新 K 线。
  useEffect(() => {
    if (prevCustomHistRef.current && !isCustomHist) {
      lastViewKeyRef.current = "";
      setLoaded({ key: viewKey, rows: candlesData ?? [] });
    }
    prevCustomHistRef.current = isCustomHist;
  }, [isCustomHist, candlesData, viewKey]);

  // 最新一页轮询结果与已加载的历史合并（只更新尾部，已向左加载的历史不被轮询冲掉）。
  useEffect(() => {
    if (isCustomHist || !candlesData || candlesData.length === 0) return;
    setLoaded((prev) => mergePage(prev, viewKey, candlesData));
  }, [candlesData, isCustomHist, viewKey]);

  // 图表只创建一次（宽高跟随容器并由 ResizeObserver 同步），后续数据变化只替换 series 数据。
  useEffect(() => {
    const el = hostRef.current;
    if (!el) return;
    const cc0 = chartColors();
    const chart = createChart(el, {
      width: el.clientWidth,
      height: el.clientHeight || 230,
      layout: {
        background: { color: "transparent" },
        panes: { separatorColor: cc0.line, separatorHoverColor: cc0.line2 },
        textColor: cc0.faint,
        fontSize: 11
      },
      grid: {
        vertLines: { color: cc0.line },
        horzLines: { color: cc0.line }
      },
      crosshair: {
        vertLine: { color: cc0.accent, labelBackgroundColor: cc0.accent },
        horzLine: { color: cc0.line2, labelBackgroundColor: cc0.line2 }
      },
      localization: {
        locale: "zh-TW",
        // 十字光标在 X 轴上的时间标签：同样走台北时间；日线只显示日期，避免北八时出现 08:00 造成误读。
        timeFormatter: (time: UTCTimestamp) => fmtHoverTime(time as number, tfRef.current)
      },
      timeScale: {
        lockVisibleTimeRangeOnResize: !!trade,
        timeVisible: true,
        secondsVisible: false,
        tickMarkFormatter: (time: UTCTimestamp, tickMarkType: TickMarkType) => fmtAxisTick(time as number, tickMarkType)
      },
      rightPriceScale: { borderColor: cc0.line, scaleMargins: { top: 0.04, bottom: 0.04 } }
    });
    const candles = chart.addSeries(CandlestickSeries, {
      upColor: cc0.up,
      downColor: cc0.down,
      borderVisible: false,
      wickUpColor: cc0.up,
      wickDownColor: cc0.down
    });
    markersRef.current = createSeriesMarkers(candles);
    const bollUpper = chart.addSeries(LineSeries, { color: "#8b93a7", lineWidth: 1, lineStyle: LineStyle.Dashed, priceLineVisible: false, lastValueVisible: false });
    const bollMid = chart.addSeries(LineSeries, { color: "#5e6673", lineWidth: 1, priceLineVisible: false, lastValueVisible: false });
    const bollLower = chart.addSeries(LineSeries, { color: "#8b93a7", lineWidth: 1, lineStyle: LineStyle.Dashed, priceLineVisible: false, lastValueVisible: false });

    // 分区共享时间轴，分别裁剪价格、成交量和指标，拖动价格轴也不会跨区绘制。
    const volumePane = chart.addPane();
    const vols = volumePane.addSeries(HistogramSeries, {
      priceFormat: { type: "volume" },
      color: cc0.line2
    });
    const volMa = volumePane.addSeries(LineSeries, { color: "#e6b800", lineWidth: 1, lineStyle: LineStyle.Dashed, priceLineVisible: false, lastValueVisible: false });
    vols.priceScale().applyOptions({ scaleMargins: { top: 0.08, bottom: 0 } });
    const macdPane = chart.addPane();
    const macdHist = macdPane.addSeries(HistogramSeries, { color: cc0.up });
    const dif = macdPane.addSeries(LineSeries, { color: cc0.accent, lineWidth: 2 });
    const dea = macdPane.addSeries(LineSeries, { color: "#4da3ff", lineWidth: 1 });
    const kdjPane = chart.addPane();
    const kdjAuto = () => ({ priceRange: { minValue: 0, maxValue: 100 } });
    const kLine = kdjPane.addSeries(LineSeries, { color: "#f0b90b", lineWidth: 2, autoscaleInfoProvider: kdjAuto });
    const dLine = kdjPane.addSeries(LineSeries, { color: "#4da3ff", lineWidth: 1, autoscaleInfoProvider: kdjAuto });
    const jLine = kdjPane.addSeries(LineSeries, { color: "#a06bff", lineWidth: 1, autoscaleInfoProvider: kdjAuto });
    chartRef.current = chart;
    candleRef.current = candles;
    volRef.current = vols;
    macdHistRef.current = macdHist;
    difRef.current = dif;
    deaRef.current = dea;
    kRef.current = kLine;
    dRef.current = dLine;
    jRef.current = jLine;
    bollUpperRef.current = bollUpper;
    bollMidRef.current = bollMid;
    bollLowerRef.current = bollLower;
    volMaRef.current = volMa;

    // 十字光标移动：按时间戳查预建索引，更新浮层信息；离开图表时回落到最新一根。
    const onCrosshairMove = (param: { time?: unknown }) => {
      if (param.time === undefined) {
        hoverTimeRef.current = null;
        setBarInfo(lastBarRef.current);
        return;
      }
      hoverTimeRef.current = param.time as number;
      const hit = hoverIndexRef.current.get(param.time as number);
      setBarInfo(hit ?? lastBarRef.current);
    };
    chart.subscribeCrosshairMove(onCrosshairMove);

    // 向左滑动到已加载数据边缘时，自动向前加载一页更早的 K 线。
    const onVisibleRangeChange = (range: { from: number; to: number } | null) => {
      if (range && range.from < LOAD_OLDER_THRESHOLD) void loadOlder();
    };
    chart.timeScale().subscribeVisibleLogicalRangeChange(onVisibleRangeChange);

    const ro = new ResizeObserver(() => {
      if (hostRef.current && chartRef.current) {
        chartRef.current.resize(hostRef.current.clientWidth, hostRef.current.clientHeight || 230);
      }
    });
    ro.observe(el);
    return () => {
      chart.timeScale().unsubscribeVisibleLogicalRangeChange(onVisibleRangeChange);
      chart.unsubscribeCrosshairMove(onCrosshairMove);
      // 价格线随图表销毁，引用一并清掉避免后续对已移除图表操作。
      measureStartLineRef.current = null;
      measureEndLineRef.current = null;
      ro.disconnect();
      markersRef.current?.detach();
      markersRef.current = null;
      chart.remove();
      chartRef.current = null;
      candleRef.current = null;
      volRef.current = null;
      macdHistRef.current = null;
      difRef.current = null;
      deaRef.current = null;
      kRef.current = null;
      dRef.current = null;
      jRef.current = null;
      bollUpperRef.current = null;
      bollMidRef.current = null;
      bollLowerRef.current = null;
      volMaRef.current = null;
      maSeriesMapRef.current.clear();
    };
  }, []);

  // 主题/强调色/红绿交换变化时，把 Canvas 配色同步到新令牌（成交量与标记在数据 effect 里随 themeKey 重绘）。
  useEffect(() => {
    const chart = chartRef.current;
    const series = candleRef.current;
    if (!chart || !series) return;
    const cc = chartColors();
    chart.applyOptions({
      layout: { textColor: cc.faint, panes: { separatorColor: cc.line, separatorHoverColor: cc.line2 } },
      grid: { vertLines: { color: cc.line }, horzLines: { color: cc.line } },
      crosshair: {
        vertLine: { color: cc.accent, labelBackgroundColor: cc.accent },
        horzLine: { color: cc.line2, labelBackgroundColor: cc.line2 }
      },
      rightPriceScale: { borderColor: cc.line }
    });
    series.applyOptions({ upColor: cc.up, downColor: cc.down, wickUpColor: cc.up, wickDownColor: cc.down });
  }, [themeKey]);

  const tick = useStore(s => s.symbols.find(x => x.symbol === selected)?.tickSize);
  const precision = useMemo(() => candlePrecision(candles, tick), [candles, tick]);
  useEffect(() => {
    candleRef.current?.applyOptions({ priceFormat: { type: "price", precision, minMove: tick || 10 ** -precision } });
  }, [precision, tick]);

  // 快捷键：1-5 切换常用周期（1m/5m/15m/1h/1d），R 回到最新（输入框中不拦截）。
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (document.querySelector("dialog:modal")) return;
      const t = e.target as HTMLElement | null;
      if (t && (t.tagName === "INPUT" || t.tagName === "TEXTAREA" || t.tagName === "SELECT")) return;
      if (e.key >= "1" && e.key <= "5") {
        setTf(HOTKEY_TFS[Number(e.key) - 1]);
      } else if (!trade && (e.key === "r" || e.key === "R")) {
        chartRef.current?.timeScale().scrollToRealTime();
      } else if (e.key === "Escape") {
        setMeasureAnchorTs(null);
        setMeasureEndTs(null);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  // 区间测量：切换币种/周期时清掉旧区间（时间戳在新数据里无意义）。
  useEffect(() => {
    setMeasureAnchorTs(null);
    setMeasureEndTs(null);
  }, [selected, tf]);

  // 测量模式下禁用拖拽平移（点击要用于选点），保留滚轮缩放。
  useEffect(() => {
    chartRef.current?.applyOptions({
      handleScroll: { pressedMouseMove: !measureMode, horzTouchDrag: !measureMode, vertTouchDrag: !measureMode },
      handleScale: { axisPressedMouseMove: !measureMode, mouseWheel: true, pinch: !measureMode },
    });
  }, [measureMode]);

  // 测量起/止价格线：起根收盘价（强调色虚线）与固定终点根收盘价（涨绿跌红），随选择变化重绘。
  useEffect(() => {
    const series = candleRef.current;
    if (measureStartLineRef.current) { series?.removePriceLine(measureStartLineRef.current); measureStartLineRef.current = null; }
    if (measureEndLineRef.current) { series?.removePriceLine(measureEndLineRef.current); measureEndLineRef.current = null; }
    if (!series || !measureMode || measureAnchorTs === null) return;
    const anchor = candles.find((c) => c.ts === measureAnchorTs);
    if (!anchor) return;
    const cc = chartColors();
    measureStartLineRef.current = series.createPriceLine({
      price: anchor.close, color: cc.accent, lineWidth: 1, lineStyle: LineStyle.Dashed,
      axisLabelVisible: true, title: `测量点收 ${fmtPrice(anchor.close)}`,
    });
    if (measureEndTs !== null) {
      const end = candles.find((c) => c.ts === measureEndTs);
      if (end) {
        measureEndLineRef.current = series.createPriceLine({
          price: end.close, color: end.close >= anchor.close ? cc.up : cc.down, lineWidth: 1, lineStyle: LineStyle.Dashed,
          axisLabelVisible: true, title: `测量点收 ${fmtPrice(end.close)}`,
        });
      }
    }
  }, [measureMode, measureAnchorTs, measureEndTs, candles]);

  // 当前选中币种有持仓时，在图上画入场/止盈/止损三条价格线，持仓变化时先移除旧线再重建。
  const selPos = useStore(s => trade || isCustomHist ? undefined :
    s.positions.find(p => p.symbol === selected && (!p.universe || p.universe === universe)));
  useEffect(() => {
    const series = candleRef.current;
    if (!series || !selPos) return;
    const lines: IPriceLine[] = [];
    const add = (price: number, color: string, title: string, style: LineStyle) => {
      if (price > 0) lines.push(series.createPriceLine({ price, color, lineWidth: 1, lineStyle: style, title }));
    };
    add(selPos.entryPrice, "#4da3ff", "入场 " + fmtPrice(selPos.entryPrice), LineStyle.Solid);
    add(selPos.takeProfitPrice, "#0ecb81", "止盈 " + fmtPrice(selPos.takeProfitPrice), LineStyle.Dashed);
    add(selPos.stopLossPrice, "#f6465d", "止损 " + fmtPrice(selPos.stopLossPrice), LineStyle.Dashed);
    return () => {
      for (const l of lines) {
        try { series.removePriceLine(l); } catch { /* series 已销毁时忽略 */ }
      }
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [selPos?.symbol, selPos?.entryPrice, selPos?.takeProfitPrice, selPos?.stopLossPrice]);

  // 开关只调整分区可见性和比例，保留当前的时间窗口与各序列引用。
  useEffect(() => {
    const chart = chartRef.current;
    if (!chart) return;
    const [price, volume, macd, kdj] = chart.panes();
    const sizes = chartPaneSizes(showMacd, showKdj);
    price.setStretchFactor(sizes.price);
    volume.setStretchFactor(sizes.volume);
    macd.setVisible(showMacd);
    kdj.setVisible(showKdj);
    if (showMacd) macd.setStretchFactor(sizes.macd);
    if (showKdj) kdj.setStretchFactor(sizes.kdj);
  }, [showMacd, showKdj]);

  // 切换币种/周期先清空悬浮栏与索引，等新数据到达后由数据 effect 回落到最新一根。
  useEffect(() => {
    hoverIndexRef.current = new Map();
    lastBarRef.current = null;
    setBarInfo(null);
    loadingOlderRef.current = false;
    setLoadingOlder(false);
    exhaustedRef.current = false;
    pendingShiftRef.current = 0;
  }, [selected, tf]);

  // 数据刷新只替换 series 数据；开关关闭的均线/指标分区清空，并重建悬停索引。
  useEffect(() => {
    const data = candles;
    if (!data.length) {
      // Do not display the previous symbol's prices under a new heading.
      for (const ref of [candleRef, volRef, macdHistRef, difRef, deaRef, kRef, dRef, jRef,
        bollUpperRef, bollMidRef, bollLowerRef, volMaRef]) ref.current?.setData([]);
      for (const line of maSeriesMapRef.current.values()) line.setData([]);
      return;
    }
    // 向历史补了一页时，先取下待应用的视图偏移条数（前置 K 线让逻辑索引整体右移）。
    const shiftBars = pendingShiftRef.current;
    pendingShiftRef.current = 0;
    if (shiftBars > 0) suppressRangeRef.current = true;
    if (!candleRef.current || !volRef.current) { suppressRangeRef.current = false; return; }
    const mapped = data.map((c) => ({
      time: c.ts as UTCTimestamp,
      open: c.open,
      high: c.high,
      low: c.low,
      close: c.close
    }));
    const ccTheme = chartColors();
    const vmap = data.map((c) => ({
      time: c.ts as UTCTimestamp,
      value: c.volume,
      color: c.close >= c.open ? hexToRgba(ccTheme.up, 0.4) : hexToRgba(ccTheme.down, 0.4)
    }));
    candleRef.current.setData(mapped);
    volRef.current.setData(vmap);

    const bollArr = showBoll ? calcBollinger(data) : [];
    const atrArr = calcAtr(data);
    if (bollUpperRef.current && bollMidRef.current && bollLowerRef.current) {
      bollUpperRef.current.setData(showBoll ? bollArr.map((p) => ({ time: p.time as UTCTimestamp, value: p.upper })) : []);
      bollMidRef.current.setData(showBoll ? bollArr.map((p) => ({ time: p.time as UTCTimestamp, value: p.mid })) : []);
      bollLowerRef.current.setData(showBoll ? bollArr.map((p) => ({ time: p.time as UTCTimestamp, value: p.lower })) : []);
    }
    if (volMaRef.current) {
      const vm = smaValues(data.map((c) => c.volume), 20);
      volMaRef.current.setData(
        showVolMa
          ? data.flatMap((c, i) => (vm[i] !== null ? [{ time: c.ts as UTCTimestamp, value: vm[i] as number }] : []))
          : []
      );
    }

    const macdArr = showMacd ? calcMacd(data) : [];
    const kdjArr = showKdj ? calcKdj(data) : [];
    const maArrs = mas.map((m) => (m.enabled ? smaSeries(data, m.period) : []));

    const chart = chartRef.current;
    const seriesMap = maSeriesMapRef.current;
    if (chart) {
      const wanted = new Set(mas.map((m) => m.period));
      for (const [p, s] of seriesMap.entries()) {
        if (!wanted.has(p)) {
          try { chart.removeSeries(s); } catch { /* chart destroyed */ }
          seriesMap.delete(p);
        }
      }
      mas.forEach((m, mi) => {
        let s = seriesMap.get(m.period);
        if (!s) {
          s = chart.addSeries(LineSeries, {
            color: m.color,
            lineWidth: 1,
            priceLineVisible: false,
            lastValueVisible: false,
          });
          seriesMap.set(m.period, s);
        } else {
          s.applyOptions({ color: m.color });
        }
        s.setData(maArrs[mi].map((p) => ({ time: p.time as UTCTimestamp, value: p.value })));
      });
    }

    if (showMacd && macdHistRef.current && difRef.current && deaRef.current) {
      macdHistRef.current.setData(macdArr.map((p) => ({ time: p.time as UTCTimestamp, value: p.hist, color: p.hist >= 0 ? hexToRgba(ccTheme.up, 0.55) : hexToRgba(ccTheme.down, 0.55) })));
      difRef.current.setData(macdArr.map((p) => ({ time: p.time as UTCTimestamp, value: p.dif })));
      deaRef.current.setData(macdArr.map((p) => ({ time: p.time as UTCTimestamp, value: p.dea })));
    } else {
      macdHistRef.current?.setData([]);
      difRef.current?.setData([]);
      deaRef.current?.setData([]);
    }

    if (showKdj && kRef.current && dRef.current && jRef.current) {
      kRef.current.setData(kdjArr.map((p) => ({ time: p.time as UTCTimestamp, value: p.k })));
      dRef.current.setData(kdjArr.map((p) => ({ time: p.time as UTCTimestamp, value: p.d })));
      jRef.current.setData(kdjArr.map((p) => ({ time: p.time as UTCTimestamp, value: p.j })));
    } else {
      kRef.current?.setData([]);
      dRef.current?.setData([]);
      jRef.current?.setData([]);
    }

    // 补历史页后把可见范围按新增条数右移，画面停留在原位置、不跳回最新。
    if (shiftBars > 0 && chartRef.current) {
      const ts = chartRef.current.timeScale();
      const r = ts.getVisibleLogicalRange();
      if (r) ts.setVisibleLogicalRange({ from: r.from + shiftBars, to: r.to + shiftBars });
      suppressRangeRef.current = false;
    }

    // 悬停索引：时间戳 → 该根全部数值（K 线本体 + 已开启指标的对应值）。
    // 涨跌幅以「前一根收盘」为基准（盘面习惯口径），首根无前收时回退到相对开盘；振幅同理。
    const idx = new Map<number, HoverInfo>();
    data.forEach((c, i) => {
      const prevClose = i > 0 ? data[i - 1].close : undefined;
      const base = prevClose && prevClose > 0 ? prevClose : c.open;
      idx.set(c.ts, {
        time: c.ts,
        open: c.open,
        high: c.high,
        low: c.low,
        close: c.close,
        volume: c.volume,
        change: c.close - base,
        changePct: base > 0 ? ((c.close - base) / base) * 100 : 0,
        amplitudePct: base > 0 ? ((c.high - c.low) / base) * 100 : 0,
        prevClose: base,
        atrPct: atrArr[i] !== null && c.close > 0 ? (atrArr[i] as number) / c.close * 100 : undefined
      });
    });
    maArrs.forEach((arr, mi) => {
      const m = mas[mi];
      if (!m) return;
      for (const p of arr) {
        const e = idx.get(p.time);
        if (e) {
          if (!e.ma) e.ma = [];
          e.ma.push({ label: `MA${m.period}`, color: m.color, value: p.value });
        }
      }
    });
    for (const p of macdArr) {
      const e = idx.get(p.time);
      if (e) { e.dif = p.dif; e.dea = p.dea; e.hist = p.hist; }
    }
    for (const p of kdjArr) {
      const e = idx.get(p.time);
      if (e) { e.k = p.k; e.d = p.d; e.j = p.j; }
    }
    for (const p of bollArr) {
      const e = idx.get(p.time);
      if (e) { e.bollUpper = p.upper; e.bollMid = p.mid; e.bollLower = p.lower; }
    }
    hoverIndexRef.current = idx;
    const last = idx.get(data[data.length - 1].ts) ?? null;
    lastBarRef.current = last;
    setLastAtrPct(last?.atrPct ?? null);
    // 刷新后按当前悬停时间取新索引中的值，避免继续显示上一版算出的旧数值。
    setBarInfo((prev) => (prev && idx.has(prev.time) ? idx.get(prev.time)! : last));

    if (!isCustomHist && !trade) {
      const viewKey = selected + "|" + tf;
      if (lastViewKeyRef.current !== viewKey) {
        lastViewKeyRef.current = viewKey;
        chartRef.current?.timeScale().scrollToRealTime();
      }
    }
  }, [candles, selected, tf, showMacd, showKdj, showBoll, showVolMa, mas, isCustomHist, themeKey]);

  // The strategy overlay describes a simulation. Never mix its signals with ledger fills.
  useEffect(() => {
    markersRef.current?.setMarkers(btValid?.interval === tf ? mapBtMarkers(btValid.markers, candles, showPoolMarkers) : []);
  }, [btValid, candles, tf, showPoolMarkers]);

  const records = useMemo(() => {
    if (trade) return [trade];
    if (isCustomHist || btValid?.interval === tf) return [];
    const history = trades?.filter(t => t.symbol === selected && t.universe === universe && t.mode === mode) ?? [];
    return selPos ? [selPos, ...history] : history;
  }, [trade, isCustomHist, btValid, tf, selected, universe, mode, trades, selPos]);

  const points = useMemo(() => tradePoints(candles, tf, records), [candles, tf, records]);

  useEffect(() => {
    const chart = chartRef.current, series = candleRef.current;
    if (!chart || !series || !points.length) return;
    const pins = tradePins(chart, series, points, !!trade);
    series.attachPrimitive(pins);
    return () => {
      if (series === candleRef.current) series.detachPrimitive(pins);
    };
  }, [points, trade, themeKey]);

  const locateReview = () => {
    const scale = chartRef.current?.timeScale();
    if (!scale || !points.length) return;
    const from = candles.findIndex(c => c.ts === points[0].time);
    const to = candles.findIndex(c => c.ts === points[points.length - 1].time);
    const pad = Math.max(22, Math.ceil((to - from) * 0.18));
    scale.setVisibleLogicalRange({ from: from - pad, to: to + pad });
  };
  useEffect(() => {
    if (review) locateReview();
  }, [review, points]);

  const missing = trade && !reviewError && !candlesQ.isFetching && !candlesQ.isError && points.length < 2
    ? !points.length ? "缺少开平仓时段的 K 线" : points[0].leg === "entry" ? "缺少平仓时段的 K 线" : "缺少开仓时段的 K 线"
    : "";

  const selStrat = btStratDef;
  const symTargets = activeTargets?.filter((t) => t.symbol === selected) ?? [];
  const intervals = TF_LIST.filter(t => {
    if (trade) return !!reviewWindow(trade, t);
    return t === tf || t === btInterval || !["2h", "6h", "12h", "1w"].includes(t);
  });
  const universeKey = universe || cfgQ.data?.market.universe || "—";
  const universeLabel = marketLabels[universeKey] ?? universeKey;
  const applyCustomRange = () => {
    const s = parseLocalInputSec(customStartInput);
    const e = parseLocalInputSec(customEndInput);
    if (!s || !e) {
      setCustomRangeErr("请选择完整的起止时间");
      return;
    }
    if (s >= e) {
      setCustomRangeErr("开始时间必须早于结束时间");
      return;
    }
    setCustomRangeErr("");
    setAppliedCustom({ startSec: s, endSec: e });
  };

  // 区间测量统计：从起根收盘价到止根（预览时为止根=光标根）收盘价的涨跌，含区间高低与总量。
  const measureStats = useMemo(() => {
    if (!measureMode || measureAnchorTs === null) return null;
    const endTs = measureEndTs ?? barInfo?.time;
    if (endTs === undefined || endTs === null) return null;
    const aIdx = candles.findIndex((c) => c.ts === measureAnchorTs);
    const bIdx = candles.findIndex((c) => c.ts === endTs);
    if (aIdx < 0 || bIdx < 0) return null;
    const lo = Math.min(aIdx, bIdx);
    const hi = Math.max(aIdx, bIdx);
    const start = candles[lo];
    const end = candles[hi];
    let high = -Infinity;
    let low = Infinity;
    let vol = 0;
    for (let i = lo; i <= hi; i++) {
      if (candles[i].high > high) high = candles[i].high;
      if (candles[i].low < low) low = candles[i].low;
      vol += candles[i].volume;
    }
    const base = start.close;
    return {
      fromTs: candles[lo].ts,
      toTs: candles[hi].ts,
      bars: hi - lo + 1,
      startClose: base,
      endClose: end.close,
      change: end.close - base,
      changePct: base > 0 ? ((end.close - base) / base) * 100 : 0,
      high,
      low,
      amplitudePct: base > 0 ? ((high - low) / base) * 100 : 0,
      peakPct: base > 0 ? ((high - base) / base) * 100 : 0,
      troughPct: base > 0 ? ((low - base) / base) * 100 : 0,
      volume: vol,
      fixed: measureEndTs !== null,
    };
  }, [measureMode, measureAnchorTs, measureEndTs, barInfo, candles]);

  // 测量模式下在图上点击选点：无起/已有固定终点 → 新起点；已有起点未固定 → 固定终点。
  const onChartClickMeasure = () => {
    if (!measureMode) return;
    const ts = hoverTimeRef.current ?? barInfo?.time;
    if (ts === undefined || ts === null || !hoverIndexRef.current.has(ts)) return;
    if (measureAnchorTs === null || measureEndTs !== null) {
      setMeasureAnchorTs(ts);
      setMeasureEndTs(null);
    } else if (ts !== measureAnchorTs) {
      setMeasureEndTs(ts);
    }
  };

  return (
    <Card data-market-chart="" className={embedded ? "flex h-full flex-col min-h-0 border-0 bg-transparent" : "flex h-full flex-col min-h-0"}>
      {trade ? (
        <CardHeader data-testid="trade-review" className="flex-wrap justify-start gap-x-3 gap-y-1 text-[11px] tabular-nums">
          <span className="font-bold text-accent">台账复盘</span>
          <strong className="text-[13px]">{fmtSymbol(trade.symbol)}</strong>
          <span className="text-muted">{trade.universe ? marketLabels[trade.universe] ?? trade.universe : "未记录市场 · 按" + universeLabel + "查看"} · {modeLabels[trade.mode] ?? trade.mode} · {tf}</span>
          {history && tradeLegs(trade).map(({ buy, ts, label, price }) => (
            <span key={label} className="whitespace-nowrap" title={tradeTime(ts, true) + " UTC+8"}>
              <b className={buy ? "text-up" : "text-down"}>{buy ? "B" : "S"} {label}</b>
              {" "}{fmtPrice(price)} <span className="text-muted">{tradeTime(ts)}</span>
            </span>
          ))}
          <b className={trade.netPnlUsdt >= 0 ? "text-up" : "text-down"}>{fmtUsdt(trade.netPnlUsdt)} U</b>
          <div className="flex items-center gap-2 ml-auto">
            {points.length > 0 && <button type="button" onClick={locateReview} className="cursor-pointer text-muted hover:text-primary">重新定位</button>}
            <button type="button" className="inline-flex items-center gap-1 cursor-pointer border border-line2 px-2 py-1 hover:bg-panel2" onClick={() => exitReview()}>
              <X className="size-3" /> 退出复盘
            </button>
          </div>
        </CardHeader>
      ) : (
      <CardHeader className="flex-wrap gap-x-3 gap-y-1 py-1.5">
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1 min-w-0">
          <span className="text-[13px] font-bold tracking-wider text-primary shrink-0">
            {selected ? fmtSymbol(selected) : "未选币种"}
          </span>
          <span className="text-[10px] px-1 border border-line2 text-faint shrink-0">
            {universeLabel} · {tf.toUpperCase()}
          </span>
          {snap ? (
            <>
              <span className="text-sm font-semibold tabular-nums text-primary">{fmtPriceTick(snap.price, snap.tickSize)}</span>
              <Badge tone={snap.change1mPct >= 0 ? "up" : "down"}>{fmtPct(snap.change1mPct)} 1m</Badge>
              <Badge tone={snap.change5mPct >= 0 ? "up" : "down"}>{fmtPct(snap.change5mPct)} 5m</Badge>
              <Badge tone={snap.change24hPct >= 0 ? "up" : "down"}>{fmtPct(snap.change24hPct)} 24h</Badge>
              <span className="text-[11px] text-faint tabular-nums">
                24h额 {fmtVol(snap.quoteVolume24h)} · <span title={volumeStatusHint(snap.optionVolumeStatus)}>量比 {formatVolumeRatio(snap)}</span> · <span title={spreadHint(snap)}>价差 {formatSpread(snap)}</span> · 波动 {snap.volatilityPct.toFixed(2)}%{lastAtrPct !== null ? " · ATR% " + lastAtrPct.toFixed(2) : ""}
              </span>
              {snap.inCooldown ? <Badge tone="warn">冷却 {snap.cooldownRemainSec}s</Badge> : null}
            </>
          ) : selected ? (
            <span className="text-[11px] text-faint">等待币种快照数据…</span>
          ) : (
            <span className="text-[11px] text-faint">在左侧行情表或活跃目标池点击币种</span>
          )}
          {symTargets.map((t) => (
            <Badge
              key={`${t.strategyId}|${t.symbol}`}
              tone={t.phase === "IN_POSITION" ? (t.positionSide === "SHORT" ? "down" : "up") : t.phase === "ARMED" ? "warn" : "accent"}
              title={`${t.strategyName} · ${t.reason ?? ""}${t.workflowState ? " · " + t.workflowState : ""}${t.triggerPrice > 0 ? ` · 激活价 ${fmtPriceTick(t.triggerPrice, snap?.tickSize)}` : ""}`}
            >
              <Flame className="w-3 h-3 mr-0.5 inline" />
              {t.phase === "IN_POSITION" ? "池内持仓" : t.phase === "ARMED" ? "池内观察" :
                t.permanentActive ? "永久激活" : t.workflowState && !t.triggerPrice ? "编排中" : `活跃池 · 余${t.remainBars}根`}
            </Badge>
          ))}
          {selPos ? (
            <Badge tone={selPos.unrealizedPnlPct >= 0 ? "up" : "down"}>
              持{selPos.side === "SHORT" ? "空" : "多"} {fmtPct(selPos.unrealizedPnlPct)}（{fmtUsdt(selPos.unrealizedPnlUsdt)}U）
            </Badge>
          ) : null}
        </div>
        <span className="text-[10px] text-faint shrink-0 ml-auto">
          {loadingOlder ? "加载更早数据…" : btQ.isFetching ? "回测计算中…" : candlesQ.isFetching ? "刷新中…" : tf + " · " + candles.length + " 根"} · 台北 UTC+8
        </span>
      </CardHeader>
      )}
      <div className="flex items-center gap-1 px-3 py-1.5 border-b border-line shrink-0 overflow-x-auto">
        {intervals.map((t) => (
          <Chip key={t} active={tf === t} onClick={() => setTf(t)}>{t === "1d" ? "1D" : t}</Chip>
        ))}
        <span className="mx-1 h-4 w-px bg-line2 shrink-0" />
        <div className="relative shrink-0">
          <button
            ref={maBtnRef}
            type="button"
            aria-haspopup="true"
            aria-expanded={maMenuOpen}
            onClick={toggleMaMenu}
            className={cn(
              "inline-flex h-5 items-center justify-center leading-none gap-0.5 px-1.5 text-[10px] font-semibold tracking-wide border cursor-pointer transition-colors shrink-0",
              mas.some((m) => m.enabled)
                ? "bg-accent text-black border-accent"
                : "bg-transparent text-muted border-line2 hover:bg-panel2 hover:text-body"
            )}
          >
            MA {mas.filter((m) => m.enabled).length}/{mas.length}
            <ChevronDown className={cn("w-3 h-3 transition-transform", maMenuOpen && "rotate-180")} />
          </button>
          {maMenuOpen && maMenuPos ? createPortal(
            <div ref={maPanelRef}
              style={{ position: "fixed", left: maMenuPos.x, top: maMenuPos.y, zIndex: 80 }}
              className="w-64 border border-line2 bg-panel py-1.5 shadow-xl text-[11px]">
              <div className="flex items-center justify-between px-2.5 pb-1 border-b border-line">
                <span className="text-[10px] uppercase tracking-wider text-faint">自定义均线（自动记忆）</span>
                <button
                  type="button"
                  onClick={() => { updateMas(() => DEFAULT_MAS); setMaErr(""); }}
                  className="inline-flex items-center gap-0.5 text-[10px] text-muted hover:text-body cursor-pointer"
                  title="恢复默认 MA5 / MA10 / MA20"
                >
                  <RotateCcw className="w-3 h-3" /> 重置
                </button>
              </div>
              <div className="max-h-48 overflow-auto py-1">
                {mas.map((m) => (
                  <div key={m.period} className="flex items-center gap-1.5 px-2.5 py-1 hover:bg-panel2">
                    <button
                      type="button"
                      onClick={() => updateMas((prev) => prev.map((x) => (x.period === m.period ? { ...x, enabled: !x.enabled } : x)))}
                      className="flex flex-1 items-center gap-2 text-left cursor-pointer"
                    >
                      <span
                        className="h-3 w-3 shrink-0 border flex items-center justify-center"
                        style={{ background: m.enabled ? m.color : "transparent", borderColor: m.color }}
                      >
                        {m.enabled ? <Check className="w-2.5 h-2.5 text-black stroke-[3]" /> : null}
                      </span>
                      <span className={m.enabled ? "text-body font-medium" : "text-faint"}>MA{m.period}</span>
                    </button>
                    <input
                      type="color"
                      value={m.color}
                      onChange={(e) => updateMas((prev) => prev.map((x) => (x.period === m.period ? { ...x, color: e.target.value } : x)))}
                      title="修改均线颜色"
                      className="w-4 h-4 p-0 border border-line2 bg-transparent cursor-pointer shrink-0"
                    />
                    <button
                      type="button"
                      onClick={() => updateMas((prev) => prev.filter((x) => x.period !== m.period))}
                      title={`删除 MA${m.period}`}
                      className="p-0.5 text-faint hover:text-danger cursor-pointer shrink-0"
                    >
                      <Trash2 className="w-3 h-3" />
                    </button>
                  </div>
                ))}
                {mas.length === 0 ? (
                  <div className="px-2.5 py-1.5 text-[10px] text-faint">当前无均线，可在下方新增或点重置</div>
                ) : null}
              </div>
              <div className="border-t border-line px-2.5 pt-1.5 space-y-1.5">
                <div className="flex items-center gap-1">
                  <span className="text-[10px] text-faint shrink-0">MA</span>
                  <input
                    type="number"
                    min={1}
                    max={500}
                    value={newMaPeriod}
                    onChange={(e) => setNewMaPeriod(e.target.value)}
                    onKeyDown={(e) => { if (e.key === "Enter") addCustomMa(Number(newMaPeriod)); }}
                    placeholder="如 26"
                    className="w-16 h-5 bg-input border border-line2 px-1.5 text-[11px] text-body"
                  />
                  <button
                    type="button"
                    onClick={() => addCustomMa(Number(newMaPeriod))}
                    className="inline-flex h-5 items-center gap-0.5 px-2 text-[10px] font-semibold bg-accent text-black border border-accent cursor-pointer hover:opacity-90"
                  >
                    <Plus className="w-3 h-3" /> 添加
                  </button>
                </div>
                <div className="flex flex-wrap items-center gap-1">
                  {QUICK_MA_PERIODS.filter((p) => !mas.some((m) => m.period === p)).map((p) => (
                    <button
                      key={p}
                      type="button"
                      onClick={() => addCustomMa(p)}
                      className="px-1.5 py-0.5 text-[10px] border border-line2 text-muted hover:text-body hover:border-accent cursor-pointer"
                    >
                      +MA{p}
                    </button>
                  ))}
                </div>
                {maErr ? <div className="text-[10px] text-danger">{maErr}</div> : null}
              </div>
            </div>, document.body) : null}
        </div>
        <span className="mx-1 h-4 w-px bg-line2 shrink-0" />
        <Chip active={showBoll} onClick={() => togglePref(setShowBoll, "bt-chart-boll")}>BOLL20</Chip>
        <Chip active={showVolMa} onClick={() => togglePref(setShowVolMa, "bt-chart-volma")}>量MA20</Chip>
        <Chip active={showMacd} onClick={() => togglePref(setShowMacd, "bt-chart-macd")}>MACD</Chip>
        <Chip active={showKdj} onClick={() => togglePref(setShowKdj, "bt-chart-kdj")}>KDJ</Chip>
        <button
          type="button"
          onClick={() => {
            setMeasureMode((v) => !v);
            setMeasureAnchorTs(null);
            setMeasureEndTs(null);
          }}
          title="区间测量：在图上点击选起点，移动光标看实时涨跌幅，再次点击固定终点（Esc 清除）"
          aria-pressed={measureMode}
          className={cn(
            "inline-flex h-5 items-center justify-center leading-none gap-1 px-1.5 text-[10px] font-semibold tracking-wide border cursor-pointer transition-colors shrink-0",
            measureMode
              ? "bg-accent text-black border-accent"
              : "bg-transparent text-muted border-line2 hover:bg-panel2 hover:text-body"
          )}
        >
          <Ruler className="w-3 h-3" /> 区间测量
        </button>
        <span className="mx-1 h-4 w-px bg-line2 shrink-0" />
        {!trade && <label className="inline-flex items-center gap-1 shrink-0 text-[10px] text-faint">
          回测策略
          <select
            className="bg-input border border-line2 text-[10px] font-semibold px-1.5 h-5 text-body cursor-pointer max-w-[165px]"
            value={btStrategyId}
            onChange={(e) => {
              setBtStrategyId(e.target.value);
              try { localStorage.setItem("bt-chart-strategy", e.target.value); } catch { /* ignore */ }
            }}
          >
            <option value="">不显示</option>
            {(strategiesQ.data ?? []).map((s) => (
              <option key={s.id} value={s.id}>{s.name}（{s.timeframe}）</option>
            ))}
          </select>
        </label>}
        {btStrategyId ? (
          <>
            <label className="inline-flex items-center gap-1 shrink-0 text-[10px] text-faint">
              范围
              <select
                className="bg-input border border-line2 text-[10px] font-semibold px-1.5 h-5 text-body cursor-pointer"
                value={btRangeKey}
                onChange={(e) => {
                  const next = e.target.value as BtRangeKey;
                  setBtRangeKey(next);
                  setCustomRangeErr("");
                  try { localStorage.setItem("bt-chart-range", next); } catch { /* ignore */ }
                }}
              >
                {BT_RANGE_OPTS.map((o) => (
                  <option key={o.key} value={o.key}>{o.label}</option>
                ))}
              </select>
            </label>
            <Chip active={showPoolMarkers} onClick={() => togglePref(setShowPoolMarkers, "bt-chart-pool-markers")}>入池/观</Chip>
            {selStrat && selStrat.timeframe !== tf && (selStrat.timeframe in TF_CONFIG) ? (
              <button
                type="button"
                onClick={() => setTf(selStrat.timeframe as Tf)}
                title={`回测固定按策略周期 ${selStrat.timeframe} 运行，与图表周期无关；点击仅把图表切到该周期查看回测标记`}
                className="inline-flex h-5 items-center px-1.5 text-[10px] font-semibold border border-warn/60 text-warn bg-warn/10 hover:bg-warn/20 cursor-pointer shrink-0"
              >
                图表切到策略周期 {selStrat.timeframe} 看标记
              </button>
            ) : null}
          </>
        ) : null}
        <span className="ml-auto pl-2 text-[10px] text-faint shrink-0">{trade ? "B 买入 · S 卖出 · UTC+8" : "快捷键 1–5 切周期 · R 回到最新"}</span>
      </div>
      {btStrategyId && btRangeKey === "custom" ? (
        <div className="flex flex-wrap items-center gap-2 px-3 py-1 border-b border-line bg-base/70 text-[10px] shrink-0">
          <span className="text-faint font-semibold">自定义回测区间：</span>
          <label className="inline-flex items-center gap-1 text-faint">
            起始
            <input
              type="datetime-local"
              value={customStartInput}
              onChange={(e) => setCustomStartInput(e.target.value)}
              className="bg-input border border-line2 px-1.5 h-5 text-[10px] text-body"
            />
          </label>
          <label className="inline-flex items-center gap-1 text-faint">
            结束
            <input
              type="datetime-local"
              value={customEndInput}
              onChange={(e) => setCustomEndInput(e.target.value)}
              className="bg-input border border-line2 px-1.5 h-5 text-[10px] text-body"
            />
          </label>
          <button
            type="button"
            onClick={applyCustomRange}
            className="inline-flex h-5 items-center px-2 text-[10px] font-semibold bg-accent text-black border border-accent cursor-pointer hover:opacity-90"
          >
            执行回测
          </button>
          <span className="text-faint">单次最多拉取 15,000 根 K 线</span>
          {customRangeErr ? <span className="text-danger font-semibold">{customRangeErr}</span> : null}
        </div>
      ) : null}
      {/* OHLC/指标信息放在图表上方的文档流条里（预留固定最小高度），
          不再绝对定位浮在 Canvas 上，避免上涨行情中最新/最高 candle 被遮挡而看不全。
          窄宽度下允许换行增高，图表由 ResizeObserver 自动适配，不会裁掉信息。 */}
      <div className={cn("shrink-0 border-b border-line bg-base px-3 py-1.5 text-[11px] tabular-nums", trade ? "max-h-[24%] overflow-auto" : "min-h-[52px]")}>
        {measureMode ? (
          measureStats ? (
            <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5 border border-accent/40 bg-accent/10 px-2 py-1 mb-1.5">
              <span className="inline-flex items-center gap-1 font-semibold text-accent"><Ruler className="w-3 h-3" />区间涨跌幅</span>
              <span className="text-muted font-medium">{fmtHoverTime(measureStats.fromTs, tf)} → {fmtHoverTime(measureStats.toTs, tf)} · {measureStats.bars} 根</span>
              <span className={measureStats.changePct >= 0 ? "text-up font-semibold" : "text-down font-semibold"}>
                {fmtPct(measureStats.changePct)}（{measureStats.change > 0 ? "+" : ""}{fmtPrice(measureStats.change)}）
              </span>
              <span className="text-faint">起收 <b className="text-body">{fmtPriceTick(measureStats.startClose, snap?.tickSize)}</b> → 止收 <b className="text-body">{fmtPriceTick(measureStats.endClose, snap?.tickSize)}</b></span>
              <span className="text-faint">区间高 <b className="text-up">{fmtPriceTick(measureStats.high, snap?.tickSize)}</b> · 低 <b className="text-down">{fmtPriceTick(measureStats.low, snap?.tickSize)}</b> · 振幅 {measureStats.amplitudePct.toFixed(2)}%</span>
              <span className="text-faint">峰 <span className="text-up">+{measureStats.peakPct.toFixed(2)}%</span> · 谷 <span className="text-down">{measureStats.troughPct.toFixed(2)}%</span> · 量 {fmtVol(measureStats.volume)}</span>
              <span className="text-warn">{measureStats.fixed ? "已固定 · 点击图表重新选起点" : "预览中 · 再次点击固定终点"}</span>
              <button
                type="button"
                title="清除区间（Esc）"
                onClick={() => { setMeasureAnchorTs(null); setMeasureEndTs(null); }}
                className="inline-flex items-center text-faint hover:text-body cursor-pointer ml-auto"
              >
                <X className="w-3.5 h-3.5" />
              </button>
            </div>
          ) : (
            <div className="flex flex-wrap items-center gap-x-2 border border-accent/40 bg-accent/10 px-2 py-1 mb-1.5 text-faint">
              <span className="inline-flex items-center gap-1 font-semibold text-accent"><Ruler className="w-3 h-3" />区间测量已开启</span>
              <span>在图上点击选择起点，移动光标实时预览涨跌幅，再次点击固定终点；Esc 清除，测量中暂禁用拖拽平移（滚轮可缩放）。</span>
            </div>
          )
        ) : null}
        {trade && (reviewError || missing || candlesQ.isError) ? (
          <span className="text-warn" role="status">
            {reviewError || missing || "历史 K 线加载失败"}
            {!reviewError && <button type="button" className="ml-2 cursor-pointer text-primary underline" onClick={() => void candlesQ.refetch()}>重试</button>}
          </span>
        ) : barInfo ? (
          <div className="space-y-1">
            <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5">
              <span className="text-muted font-semibold">{fmtHoverTime(barInfo.time, tf)}</span>
              <span className="text-faint">开 <b className="font-semibold text-body">{fmtPriceTick(barInfo.open, snap?.tickSize)}</b></span>
              <span className="text-faint">高 <b className="font-semibold text-up">{fmtPriceTick(barInfo.high, snap?.tickSize)}</b></span>
              <span className="text-faint">低 <b className="font-semibold text-down">{fmtPriceTick(barInfo.low, snap?.tickSize)}</b></span>
              <span className="text-faint">收 <b className="font-semibold text-body">{fmtPriceTick(barInfo.close, snap?.tickSize)}</b></span>
              <span className={barInfo.changePct >= 0 ? "text-up font-semibold" : "text-down font-semibold"}>
                涨跌幅 {fmtPct(barInfo.changePct)}（{barInfo.change > 0 ? "+" : ""}{fmtPrice(barInfo.change)}）
              </span>
            </div>
            <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5 border-t border-line pt-1">
              <span className="text-faint">前收 <b className="font-medium text-body">{fmtPriceTick(barInfo.prevClose, snap?.tickSize)}</b></span>
              <span className="text-muted">振幅 {barInfo.amplitudePct.toFixed(2)}%</span>
              {barInfo.atrPct !== undefined ? <span className="text-muted">ATR% {barInfo.atrPct.toFixed(2)}</span> : null}
              <span className="text-muted">量 {fmtVol(barInfo.volume)}</span>
              {barInfo.ma?.map((m) => (
                <span key={m.label} style={{ color: m.color }}>{m.label} {fmtPrice(m.value)}</span>
              ))}
              {barInfo.bollUpper !== undefined ? (
                <span className="text-muted">
                  BOLL上 {fmtPrice(barInfo.bollUpper)} · 中 {fmtPrice(barInfo.bollMid ?? 0)} · 下 {fmtPrice(barInfo.bollLower ?? 0)}
                </span>
              ) : null}
              {barInfo.dif !== undefined ? (
                <>
                  <span style={{ color: "#f0b90b" }}>DIF {barInfo.dif.toFixed(4)}</span>
                  <span style={{ color: "#4da3ff" }}>DEA {barInfo.dea?.toFixed(4)}</span>
                  <span className={(barInfo.hist ?? 0) >= 0 ? "text-up" : "text-down"}>MACD {barInfo.hist?.toFixed(4)}</span>
                </>
              ) : null}
              {barInfo.k !== undefined ? (
                <>
                  <span style={{ color: "#f0b90b" }}>K {barInfo.k.toFixed(1)}</span>
                  <span style={{ color: "#4da3ff" }}>D {barInfo.d?.toFixed(1)}</span>
                  <span style={{ color: "#a06bff" }}>J {barInfo.j?.toFixed(1)}</span>
                </>
              ) : null}
            </div>
          </div>
        ) : (
          <span className="text-faint">等待行情数据…</span>
        )}
      </div>
      <div className="relative flex-1 min-h-0">
        <div ref={hostRef} className={cn("absolute inset-0", measureMode && "cursor-crosshair")} onClick={onChartClickMeasure} />
      </div>
      {btStrategyId ? (
        <div className="shrink-0 border-t border-line px-3 py-1.5 text-[11px] tabular-nums bg-panel">
          {manualReplay ? (
            <span className="text-warn">此策略依赖盘中事件，请在策略库选择事件回放方式后运行草稿或组合回测。</span>
          ) : btQ.isLoading ? (
            <span className="text-faint">回测计算中…（拉取历史 K 线）</span>
          ) : btQ.isError ? (
            <span className="text-danger">回测失败：{btQ.error instanceof Error ? btQ.error.message : String(btQ.error)}</span>
          ) : btValid ? (
            (() => {
              const bt = btValid;
              const m = bt.metrics;
              const acts = bt.activations ?? [];
              const stratName = selStrat?.name ?? btStrategyId;
              const pf = m.grossLossUsdt > 0 ? m.profitFactor.toFixed(2) : m.grossProfitUsdt > 0 ? "∞" : "—";
              const scrollToTime = (ts: number) => {
                const list = candlesRef.current;
                if (!chartRef.current || list.length === 0) return;
                // 优先精确匹配，不命中时（如策略周期 ≠ 图表周期）二分定位包含该时间戳的最新 K 线。
                let lo = 0;
                let hi = list.length - 1;
                let idx = -1;
                while (lo <= hi) {
                  const mid = (lo + hi) >> 1;
                  if (list[mid].ts <= ts) {
                    idx = mid;
                    lo = mid + 1;
                  } else {
                    hi = mid - 1;
                  }
                }
                const maxSpan = TF_SECONDS[tf] ?? 900;
                if (idx >= 0 && ts <= list[idx].ts + maxSpan) {
                  chartRef.current.timeScale().setVisibleLogicalRange({ from: idx - 25, to: idx + 25 });
                }
              };
              type TimelineRow =
                | { kind: "trade"; time: number; seq: number; t: BtTrade }
                | { kind: "activation"; time: number; seq: number; a: BtActivation };
              const ascRows: TimelineRow[] = [
                ...acts.map((a, seq) => ({ kind: "activation" as const, time: a.time, seq, a })),
                ...bt.trades.map((t, seq) => ({ kind: "trade" as const, time: t.entryTime, seq, t })),
              ].sort((x, y) => {
                if (x.time !== y.time) return x.time - y.time;
                // 同时间戳先入池后成交
                if (x.kind !== y.kind) return x.kind === "activation" ? -1 : 1;
                return x.seq - y.seq;
              });
              const descRows = [...ascRows].reverse();
              const downloadFile = (content: string, mime: string, ext: string) => {
                const safeName = `${bt.symbol}-${bt.interval}-${stratName}`.replace(/[\\/:*?"<>|\s]+/g, "_");
                const blob = new Blob([content], { type: mime });
                const url = URL.createObjectURL(blob);
                const link = document.createElement("a");
                link.href = url;
                link.download = `backtest-${safeName}.${ext}`;
                link.click();
                URL.revokeObjectURL(url);
              };
              const exportCsv = () => {
                const cell = (v: unknown) => {
                  const s = String(v ?? "");
                  return /[",\r\n]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s;
                };
                const header = [
                  "序号", "触发/开仓时间", "结束/平仓时间", "操作类型",
                  "开仓金额USDT", "开仓/入池价", "平仓价", "数量",
                  "盈亏%", "净盈亏USDT", "手续费USDT", "持仓/保持根数",
                  "开仓/入池原因", "平多/平空原因",
                ];
                const lines = [header.map(cell).join(",")];
                ascRows.forEach((r, idx) => {
                  if (r.kind === "trade") {
                    const t = r.t;
                    const opLabel = `${t.side === "SHORT" ? "做空" : "做多"}${t.entryReason === "activation" ? "(入池开)" : ""}`;
                    const notional = tradeNotional(t);
                    lines.push([
                      idx + 1,
                      fmtTaipeiFull(t.entryTime),
                      fmtTaipeiFull(t.exitTime),
                      opLabel,
                      notional > 0 ? notional.toFixed(2) : "",
                      t.entryPrice,
                      t.exitPrice,
                      t.qty,
                      t.pnlPct.toFixed(4),
                      t.pnlUsdt.toFixed(4),
                      t.feesUsdt.toFixed(4),
                      t.barsHeld,
                      formatBtEntryReason(t),
                      formatBtExitReason(t),
                    ].map(cell).join(","));
                  } else {
                    const a = r.a;
                    lines.push([
                      idx + 1,
                      fmtTaipeiFull(a.time),
                      a.endTime ? fmtTaipeiFull(a.endTime) : "",
                      "入池激活",
                      "",
                      a.price,
                      "",
                      "",
                      "",
                      "",
                      "",
                      a.permanent ? "永久" : a.holdBars,
                      `${a.reason} | 池内交易${a.tradesDuring}笔`,
                      "—",
                    ].map(cell).join(","));
                  }
                });
                downloadFile("\uFEFF" + lines.join("\r\n"), "text/csv;charset=utf-8", "csv");
              };
              const exportJson = () => {
                const payload = {
                  strategyId: bt.strategyId,
                  strategyName: stratName,
                  symbol: bt.symbol,
                  interval: bt.interval,
                  startTime: bt.startTime,
                  endTime: bt.endTime,
                  bars: bt.bars,
                  metrics: bt.metrics,
                  trades: bt.trades,
                  activations: acts,
                  warnings: bt.warnings,
                  marketSnapshot: bt.marketSnapshot,
                };
                downloadFile(JSON.stringify(payload, null, 2), "application/json;charset=utf-8", "json");
              };
              return (
                <>
                  {bt.warnings?.length ? (
                    <div role="status" className="mb-1 max-h-16 overflow-y-auto text-warn">
                      {bt.warnings.map((warning, i) => <div key={i}>{warning}</div>)}
                    </div>
                  ) : null}
                  <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5">
                    <span className="text-muted font-semibold">
                      回测 · {fmtSymbol(bt.symbol)} · {stratName} · {bt.interval} · {bt.bars} 根
                    </span>
                    <span className="text-[10px] text-faint">
                      {fmtTaipeiFull(bt.startTime)} ~ {fmtTaipeiFull(bt.endTime)}
                    </span>
                    <span className={m.totalReturnPct >= 0 ? "text-up font-semibold" : "text-down font-semibold"}>
                      总收益 {fmtPct(m.totalReturnPct)}（{fmtUsdt(m.totalPnlUsdt)} USDT）
                    </span>
                    <span className="text-muted">胜率 {m.winRatePct.toFixed(1)}%</span>
                    <span className="text-muted">盈亏比 {pf}</span>
                    <span className="text-muted">期望/笔 {fmtUsdt(m.expectancyUsdt)}</span>
                    <span className={m.maxDrawdownPct > 10 ? "text-danger" : "text-muted"}>最大回撤 -{m.maxDrawdownPct.toFixed(2)}%</span>
                    <span className="text-muted">夏普 {m.sharpe.toFixed(2)}</span>
                    <span className="text-muted">交易 {m.tradeCount} 笔</span>
                    {(acts.length > 0 || selStrat?.activation) ? (
                      <span className="text-accent">入池 {acts.length} 次</span>
                    ) : null}
                    {bt.openAtEnd ? <span className="text-warn">{backtestEndNote(bt)}</span> : null}
                    {m.tradeCount < 10 ? <span className="text-warn">样本不足 {m.tradeCount} 笔，指标仅供参考</span> : null}
                    <span className="ml-auto text-[10px] text-faint">
                      标记: <b className="text-up">B</b>开多 <b className="text-down">S</b>开空 <b className="text-up">反多</b>/<b className="text-down">反空</b> 平多/平空 <b className="text-accent">入池</b> <span style={{ color: "#a855f7" }}>观</span>
                    </span>
                  </div>
                  <MarketSnapshotPanel snapshot={bt.marketSnapshot} symbol={bt.symbol} />
                  <div className="mt-1 flex flex-wrap items-center justify-between gap-2">
                    <button
                      type="button"
                      onClick={() => setBtDetailsOpen((v) => !v)}
                      className="inline-flex items-center gap-1 text-[10px] text-faint hover:text-body cursor-pointer"
                    >
                      {btDetailsOpen ? <ChevronDown className="w-3 h-3" /> : <ChevronRight className="w-3 h-3" />}
                      交易与入池明细（{bt.trades.length} 笔交易 · {acts.length} 次入池，点击行定位 K 线）
                    </button>
                    <div className="inline-flex items-center gap-1.5">
                      <button
                        type="button"
                        onClick={exportCsv}
                        disabled={ascRows.length === 0}
                        className="inline-flex h-5 items-center gap-1 px-2 text-[10px] border border-line2 text-muted hover:text-body hover:border-accent cursor-pointer disabled:opacity-40 disabled:pointer-events-none"
                        title="导出包含交易与入池记录的 CSV 文件（Excel 可直接打开）"
                      >
                        <Download className="w-3 h-3" /> 导出 CSV
                      </button>
                      <button
                        type="button"
                        onClick={exportJson}
                        disabled={ascRows.length === 0}
                        className="inline-flex h-5 items-center gap-1 px-2 text-[10px] border border-line2 text-muted hover:text-body hover:border-accent cursor-pointer disabled:opacity-40 disabled:pointer-events-none"
                        title="导出完整回测明细与指标 JSON"
                      >
                        <Download className="w-3 h-3" /> 导出 JSON
                      </button>
                    </div>
                  </div>
                  {btDetailsOpen ? (
                    <div className="max-h-40 overflow-auto mt-1 border border-line">
                      <table className="w-full text-[10px]">
                        <thead>
                          <tr className="text-faint text-left border-b border-line bg-base/50">
                            <th className="px-1.5 py-1 font-medium">时间</th>
                            <th className="px-1.5 py-1 font-medium">操作类型</th>
                            <th className="px-1.5 py-1 font-medium">开仓金额</th>
                            <th className="px-1.5 py-1 font-medium">开仓/入池价</th>
                            <th className="px-1.5 py-1 font-medium">平仓/结束</th>
                            <th className="px-1.5 py-1 font-medium">盈亏%</th>
                            <th className="px-1.5 py-1 font-medium">盈亏</th>
                            <th className="px-1.5 py-1 font-medium">原因说明（开仓 / 平多平空原因）</th>
                          </tr>
                        </thead>
                        <tbody>
                          {descRows.slice(0, 200).map((row, i) => {
                            if (row.kind === "trade") {
                              const t = row.t;
                              const notional = tradeNotional(t);
                              const entryTxt = formatBtEntryReason(t);
                              const exitTxt = formatBtExitReason(t);
                              const sZh = sideLabelZh(t.side);
                              return (
                                <tr key={`t-${row.seq}-${i}`} className="border-b border-line/50 hover:bg-panel2 cursor-pointer"
                                  onClick={() => scrollToTime(t.entryTime)}>
                                  <td className="px-1.5 py-0.5 whitespace-nowrap" title={`离场: ${fmtTaipeiFull(t.exitTime)}`}>{fmtTaipeiFull(t.entryTime)}</td>
                                  <td className={cn("px-1.5 py-0.5 font-semibold whitespace-nowrap", t.side === "SHORT" ? "text-down" : "text-up")}>
                                    {t.side === "SHORT" ? "做空" : "做多"}
                                    {t.entryReason === "activation" ? <span className="ml-1 text-[9px] text-accent font-normal">·入池开</span> : null}
                                  </td>
                                  <td className="px-1.5 py-0.5 whitespace-nowrap text-body" title={`成交数量 ${t.qty}`}>
                                    {fmtNotionalUsdt(notional)}
                                  </td>
                                  <td className="px-1.5 py-0.5">{fmtPriceTick(t.entryPrice, snap?.tickSize)}</td>
                                  <td className="px-1.5 py-0.5 whitespace-nowrap" title={fmtTaipeiFull(t.exitTime)}>{fmtPriceTick(t.exitPrice, snap?.tickSize)}</td>
                                  <td className={cn("px-1.5 py-0.5", t.pnlPct >= 0 ? "text-up" : "text-down")}>{fmtPct(t.pnlPct)}</td>
                                  <td className={cn("px-1.5 py-0.5", t.pnlUsdt >= 0 ? "text-up" : "text-down")}>{fmtUsdt(t.pnlUsdt)}</td>
                                  <td className="px-1.5 py-0.5 text-muted" title={`开仓：${entryTxt}\n平${sZh}：${exitTxt}\n持仓 ${t.barsHeld} 根`}>
                                    <span className="text-body font-medium">平{sZh}：</span>{exitTxt}
                                    <span className="text-faint">（开：{entryTxt} · 持 {t.barsHeld} 根）</span>
                                  </td>
                                </tr>
                              );
                            }
                            const a = row.a;
                            return (
                              <tr key={`a-${row.seq}-${i}`} className="border-b border-line/50 hover:bg-panel2 cursor-pointer bg-accent/5"
                                onClick={() => scrollToTime(a.time)}>
                                <td className="px-1.5 py-0.5 whitespace-nowrap">{fmtTaipeiFull(a.time)}</td>
                                <td className="px-1.5 py-0.5 font-semibold text-accent whitespace-nowrap">入池激活</td>
                                <td className="px-1.5 py-0.5 text-faint">—</td>
                                <td className="px-1.5 py-0.5">{fmtPriceTick(a.price, snap?.tickSize)}</td>
                                <td className="px-1.5 py-0.5 whitespace-nowrap text-faint">{a.endTime ? fmtTaipeiFull(a.endTime) : "—"}</td>
                                <td className="px-1.5 py-0.5 text-faint">—</td>
                                <td className="px-1.5 py-0.5 text-faint">—</td>
                                <td className="px-1.5 py-0.5 text-faint">{a.reason} · 池内成交 {a.tradesDuring} 笔</td>
                              </tr>
                            );
                          })}
                          {descRows.length === 0 ? (
                            <tr><td colSpan={8} className="px-1.5 py-2 text-faint">区间内无交易与入池记录（条件未触发或样本不足以预热指标）</td></tr>
                          ) : null}
                        </tbody>
                      </table>
                    </div>
                  ) : null}
                </>
              );
            })()
          ) : null}
        </div>
      ) : null}
    </Card>
  );
}

function Chip({ active, onClick, children }: { active: boolean; onClick: () => void; children: React.ReactNode }) {
  return (
    <button
      type="button"
      onClick={onClick}
      className={cn(
        "inline-flex h-5 items-center justify-center leading-none px-1.5 text-[10px] font-semibold tracking-wide border cursor-pointer transition-colors shrink-0",
        active
          ? "bg-accent text-black border-accent"
          : "bg-transparent text-muted border-line2 hover:bg-panel2 hover:text-body"
      )}
    >
      {children}
    </button>
  );
}
