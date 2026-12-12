import { useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { useQuery } from "@tanstack/react-query";
import { Check, ChevronDown } from "lucide-react";
import { createChart, LineStyle, TickMarkType, type IChartApi, type IPriceLine, type ISeriesApi, type SeriesMarker, type UTCTimestamp } from "lightweight-charts";
import { api, fmtPct, fmtPrice, fmtPriceTick, fmtSymbol, fmtTaipeiDate, fmtTaipeiFull, fmtTaipeiTick, fmtUsdt, fmtVol, tickDecimals } from "../lib/api";
import type { BtMarker, Candle } from "../lib/types";
import { atr as calcAtr, bollinger as calcBollinger, kdj as calcKdj, macd as calcMacd, smaSeries, smaValues } from "../lib/indicators";
import { useStore } from "../lib/store";
import { clientLog } from "../lib/logger";
import { chartColors, useThemeStore } from "../lib/theme";

/** #rrggbb + 透明度 → rgba()（供成交量/MACD 柱按当前主题涨跌色着色）。 */
function hexToRgba(hex: string, alpha: number): string {
  const m = hex.trim().match(/^#([0-9a-f]{6})$/i);
  if (!m) return hex;
  const n = parseInt(m[1], 16);
  return `rgba(${(n >> 16) & 255},${(n >> 8) & 255},${n & 255},${alpha})`;
}
import { Badge } from "./ui/badge";
import { Card, CardHeader, CardTitle } from "./ui/card";
import { cn } from "../lib/utils";

/** 回测交易标记 → lightweight-charts markers（仅保留已加载 K 线时间窗内、时间精确命中者）。 */
function mapBtMarkers(raw: BtMarker[] | undefined, candles: Candle[]): SeriesMarker<UTCTimestamp>[] {
  if (!raw?.length) return [];
  const have = new Set(candles.map((c) => c.ts));
  const out: SeriesMarker<UTCTimestamp>[] = [];
  for (const m of raw) {
    if (!have.has(m.time)) continue;
    const base = { time: m.time as UTCTimestamp, size: 1.3 };
    switch (m.kind) {
      case "entryLong":
        out.push({ ...base, position: "belowBar", shape: "arrowUp", color: "#0ecb81", text: "B" });
        break;
      case "entryShort":
        out.push({ ...base, position: "aboveBar", shape: "arrowDown", color: "#f6465d", text: "S" });
        break;
      case "exitLong":
        out.push({ ...base, position: "aboveBar", shape: "arrowDown", color: "#f6465d", text: "S" });
        break;
      case "exitShort":
        out.push({ ...base, position: "belowBar", shape: "arrowUp", color: "#0ecb81", text: "B" });
        break;
      case "scaleOut":
        out.push({ ...base, position: "aboveBar", shape: "circle", color: "#f0b90b", text: "减" });
        break;
    }
  }
  return out;
}

const TF_SECONDS: Record<string, number> = { "1m": 60, "5m": 300, "15m": 900, "1h": 3600, "1d": 86400 };

// 统一时间周期：全部走同一 K 线接口（按市场端点拉取）。limit 为首屏条数，
// 也是向左滑动到已加载边缘时一次向前翻页的条数（后端单次上限 1000）。
// 覆盖下限：5m ≥3 天（864 根）、15m ≥5 天（480 根）、1h ≥10 天（240 根）。
type Tf = "1m" | "5m" | "15m" | "1h" | "1d";

const TF_CONFIG: Record<Tf, { limit: number; refetchMs: number }> = {
  "1m": { limit: 1000, refetchMs: 5000 },
  "5m": { limit: 864, refetchMs: 10000 },
  "15m": { limit: 480, refetchMs: 30000 },
  "1h": { limit: 240, refetchMs: 60000 },
  "1d": { limit: 120, refetchMs: 300000 }
};

// 已加载 K 线总量上限（防止长时间向历史翻页后内存与指标计算无界增长）。
const MAX_BARS = 20000;
// 可见范围左边缘在多少根以内视为「滑到已加载数据的开头」，触发向前加载一页。
const LOAD_OLDER_THRESHOLD = 10;

// 按时间戳合并新旧 K 线（新数据覆盖同时间戳旧值），按时间升序，超上限丢弃最旧的。
function mergeCandles(oldCandles: Candle[], incoming: Candle[]): Candle[] {
  if (incoming.length === 0) return oldCandles;
  const byTs = new Map<number, Candle>();
  for (const c of oldCandles) byTs.set(c.ts, c);
  for (const c of incoming) byTs.set(c.ts, c);
  const merged = [...byTs.values()].sort((a, b) => a.ts - b.ts);
  return merged.length > MAX_BARS ? merged.slice(merged.length - MAX_BARS) : merged;
}

const TF_LIST: Tf[] = ["1m", "5m", "15m", "1h", "1d"];
const MA_DEFS = [
  { period: 5, color: "#f0b90b", label: "MA5" },
  { period: 10, color: "#4da3ff", label: "MA10" },
  { period: 20, color: "#ff7ab8", label: "MA20" }
] as const;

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
  return tf === "1d" ? fmtTaipeiDate(tsSec) : fmtTaipeiFull(tsSec);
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
  ma?: (number | undefined)[];
  dif?: number;
  dea?: number;
  hist?: number;
  k?: number;
  d?: number;
  j?: number;
}

export default function ChartPanel({ embedded = false }: { embedded?: boolean } = {}) {
  const selected = useStore((s) => s.selected);
  const snap = useStore((s) => s.symbols.find((x) => x.symbol === s.selected));
  const [tf, setTf] = useState<Tf>("15m");
  // 图表回测所选策略（空=不显示 B/S 点），选择持久化到 localStorage。
  const [btStrategyId, setBtStrategyId] = useState<string>(() => {
    try { return localStorage.getItem("bt-chart-strategy") ?? ""; } catch { return ""; }
  });
  const [showMacd, setShowMacd] = useState(true);
  const [showKdj, setShowKdj] = useState(false);
  const [showBoll, setShowBoll] = useState(false);
  const [showVolMa, setShowVolMa] = useState(true);
  // MA 按周期独立可选（如下拉多选），数组与 MA_DEFS 顺序对齐。
  const [maOn, setMaOn] = useState([true, true, true]);
  const [maMenuOpen, setMaMenuOpen] = useState(false);
  const [maMenuPos, setMaMenuPos] = useState<{ x: number; y: number } | null>(null);
  const maBtnRef = useRef<HTMLButtonElement>(null);
  const maPanelRef = useRef<HTMLDivElement>(null);
  // MA 下拉经 portal 以 fixed 定位渲染（见下方）：工具栏是 overflow-x-auto 容器，
  // 原 absolute 子菜单会被容器裁掉看不见，且后续兄弟层会遮盖。
  const toggleMaMenu = () => {
    if (maMenuOpen) { setMaMenuOpen(false); return; }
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
      const x = Math.min(rect.left / zoom, Math.max(0, window.innerWidth / zoom - 160));
      setMaMenuPos({ x, y: rect.bottom / zoom + 4 });
    }
    setMaMenuOpen(true);
  };
  const positions = useStore((s) => s.positions);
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

  const hostRef = useRef<HTMLDivElement>(null);
  const chartRef = useRef<IChartApi | null>(null);
  const candleRef = useRef<ISeriesApi<"Candlestick"> | null>(null);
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
  const maRefs = useRef<(ISeriesApi<"Line"> | null)[]>([null, null, null]);
  const lastViewKeyRef = useRef("");
  const hoverIndexRef = useRef<Map<number, HoverInfo>>(new Map());
  const lastBarRef = useRef<HoverInfo | null>(null);
  // 图表只创建一次，回调里读最新周期需走 ref（避免闭包捕获初值 "15m"）。
  const tfRef = useRef(tf);
  tfRef.current = tf;
  const selectedRef = useRef(selected);
  selectedRef.current = selected;
  const viewKeyRef = useRef(`${selected}|${tf}`);
  viewKeyRef.current = `${selected}|${tf}`;

  // 全部已加载 K 线（最新页轮询结果与向历史翻页结果合并在此，轮询只更新尾部不丢历史）。
  const [candles, setCandles] = useState<Candle[]>([]);
  const [loadingOlder, setLoadingOlder] = useState(false);
  const candlesRef = useRef<Candle[]>([]);
  candlesRef.current = candles;
  const loadingOlderRef = useRef(false);
  const exhaustedRef = useRef(false); // 已翻到该币种上市以来的最早数据
  const pendingShiftRef = useRef(0); // 待应用的视图偏移条数（向前补了多少根）
  const suppressRangeRef = useRef(false); // 程序性调整视图（补数据后偏移）时不触发加载
  const btRawRef = useRef<BtMarker[] | undefined>(undefined); // 回测原始标记（合并渲染时按已加载窗过滤）
  const posMarkerRef = useRef<SeriesMarker<UTCTimestamp> | null>(null); // 当前持仓入场标记（与回测合并用）

  // 策略回测：选中策略后按当前币种/周期取最近约 2000 根回测，标记与绩效驱动图层。
  const strategiesQ = useQuery({ queryKey: ["strategies"], queryFn: api.strategies, refetchInterval: 30000 });
  const cfgQ = useQuery({ queryKey: ["config"], queryFn: api.config });
  const btCapital = cfgQ.data?.risk.capitalUsdt ?? 100000;
  const btQ = useQuery({
    queryKey: ["backtest", btStrategyId, selected, tf, btCapital],
    enabled: !!btStrategyId && !!selected,
    refetchInterval: 300000,
    queryFn: () => {
      const tfSec = TF_SECONDS[tf] ?? 900;
      const startTime = Math.floor(Date.now() / 1000) - 2000 * tfSec;
      return api.backtest({
        strategyId: btStrategyId, symbol: selected, interval: tf,
        startTime, capital: btCapital, feeRate: 0.001,
      });
    },
  });
  const btLoggedRef = useRef<Set<string>>(new Set());
  // 回测成败上报到系统日志（失败是重点：如权重用尽时后端 502，抽屉里能看到原文与币种/策略）
  useEffect(() => {
    if (btQ.isError && btQ.error) {
      const msg = btQ.error instanceof Error ? btQ.error.message : String(btQ.error);
      const key = "err|" + selected + "|" + tf + "|" + btStrategyId + "|" + msg;
      if (!btLoggedRef.current.has(key)) {
        btLoggedRef.current.add(key);
        clientLog("ERROR", "backtest", "回测失败", { symbol: selected, interval: tf, strategyId: btStrategyId, err: msg });
      }
    }
  }, [btQ.isError, btQ.error, selected, tf, btStrategyId]);
  useEffect(() => {
    const d = btQ.data;
    if (d) {
      const key = "ok|" + selected + "|" + tf + "|" + btStrategyId + "|" + d.bars + "|" + d.trades.length;
      if (!btLoggedRef.current.has(key)) {
        btLoggedRef.current.add(key);
        clientLog("INFO", "backtest", "回测完成", { symbol: selected, interval: tf, strategyId: btStrategyId, bars: d.bars, trades: d.trades.length, totalReturnPct: d.metrics.totalReturnPct });
      }
    }
  }, [btQ.data, selected, tf, btStrategyId]);
  useEffect(() => {
    btRawRef.current = btQ.data?.markers;
    const series = candleRef.current;
    if (!series || candlesRef.current.length === 0) return;
    const merged: SeriesMarker<UTCTimestamp>[] = [
      ...(posMarkerRef.current ? [posMarkerRef.current] : []),
      ...mapBtMarkers(btRawRef.current, candlesRef.current),
    ];
    merged.sort((a, b) => (a.time as number) - (b.time as number));
    series.setMarkers(merged);
  }, [btQ.data]);

  // 向历史加载一页：以已加载最早一根的开盘时间为界（endTime = 该时间ms - 1）向前取一页。
  // 期间切换了币种/周期则丢弃结果；加载期间再次滑动由 loadingOlderRef 防重复请求。
  const loadOlder = async () => {
    if (loadingOlderRef.current || exhaustedRef.current || suppressRangeRef.current) return;
    const cur = candlesRef.current;
    const chart = chartRef.current;
    if (cur.length === 0 || !chart) return;
    const key = viewKeyRef.current;
    const curTf = tfRef.current;
    const pageSize = TF_CONFIG[curTf].limit;
    const earliest = cur[0].ts;
    loadingOlderRef.current = true;
    setLoadingOlder(true);
    try {
      const older = await api.klines(selectedRef.current, curTf, pageSize, earliest * 1000 - 1);
      if (viewKeyRef.current !== key) return;
      const fresh = older.filter((c) => c.ts < earliest);
      if (fresh.length === 0 || older.length < pageSize) exhaustedRef.current = true;
      if (fresh.length > 0) {
        // 前置插入新 K 线后逻辑索引整体右移，记偏移条数，数据 effect 在 setData 后按当时可见范围应用，
        // 保持当前画面不变（加载期间用户继续滑动也不会跳）。
        pendingShiftRef.current = fresh.length;
        setCandles((prev) => mergeCandles(prev, fresh));
      }
    } catch (e) {
      // 拉取失败不标记耗尽，下次滑动到边缘可重试（同时上报系统日志便于排查）
      clientLog("WARN", "chart", "向历史加载K线失败（下次滑动到边缘时重试）", { symbol: selectedRef.current, interval: curTf, err: e instanceof Error ? e.message : String(e) });
    } finally {
      loadingOlderRef.current = false;
      setLoadingOlder(false);
    }
  };

  const candlesQ = useQuery({
    queryKey: ["klines", selected, tf],
    queryFn: () => api.klines(selected, tf, TF_CONFIG[tf].limit),
    refetchInterval: TF_CONFIG[tf].refetchMs
  });
  const candlesData = candlesQ.data;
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

  // 最新一页轮询结果与已加载的历史合并（只更新尾部，已向左加载的历史不被轮询冲掉）。
  useEffect(() => {
    if (!candlesData || candlesData.length === 0) return;
    setCandles((prev) => mergeCandles(prev, candlesData));
  }, [candlesData]);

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
        timeFormatter: (time: UTCTimestamp) => fmtTaipeiFull(time as number, tfRef.current === "1d")
      },
      timeScale: {
        timeVisible: true,
        secondsVisible: false,
        tickMarkFormatter: (time: UTCTimestamp, tickMarkType: TickMarkType) => fmtAxisTick(time as number, tickMarkType)
      },
      rightPriceScale: { borderColor: cc0.line }
    });
    const candles = chart.addCandlestickSeries({
      upColor: cc0.up,
      downColor: cc0.down,
      borderVisible: false,
      wickUpColor: cc0.up,
      wickDownColor: cc0.down
    });
    const vols = chart.addHistogramSeries({
      priceFormat: { type: "volume" },
      priceScaleId: "",
      color: cc0.line2
    });
    const maSeries = MA_DEFS.map((m) => chart.addLineSeries({ color: m.color, lineWidth: 1, priceLineVisible: false, lastValueVisible: false }));
    const bollUpper = chart.addLineSeries({ color: "#8b93a7", lineWidth: 1, lineStyle: LineStyle.Dashed, priceLineVisible: false, lastValueVisible: false });
    const bollMid = chart.addLineSeries({ color: "#5e6673", lineWidth: 1, priceLineVisible: false, lastValueVisible: false });
    const bollLower = chart.addLineSeries({ color: "#8b93a7", lineWidth: 1, lineStyle: LineStyle.Dashed, priceLineVisible: false, lastValueVisible: false });
    const volMa = chart.addLineSeries({ priceScaleId: "", color: "#e6b800", lineWidth: 1, lineStyle: LineStyle.Dashed, priceLineVisible: false, lastValueVisible: false });
    const macdHist = chart.addHistogramSeries({
      priceScaleId: "macd",
      color: cc0.up
    });
    const dif = chart.addLineSeries({ priceScaleId: "macd", color: cc0.accent, lineWidth: 2 });
    const dea = chart.addLineSeries({ priceScaleId: "macd", color: "#4da3ff", lineWidth: 1 });
    const kdjAuto = () => ({ priceRange: { minValue: 0, maxValue: 100 } });
    const kLine = chart.addLineSeries({ priceScaleId: "kdj", color: "#f0b90b", lineWidth: 2, autoscaleInfoProvider: kdjAuto });
    const dLine = chart.addLineSeries({ priceScaleId: "kdj", color: "#4da3ff", lineWidth: 1, autoscaleInfoProvider: kdjAuto });
    const jLine = chart.addLineSeries({ priceScaleId: "kdj", color: "#a06bff", lineWidth: 1, autoscaleInfoProvider: kdjAuto });
    chartRef.current = chart;
    candleRef.current = candles;
    volRef.current = vols;
    maRefs.current = maSeries;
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
        setBarInfo(lastBarRef.current);
        return;
      }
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
      ro.disconnect();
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
      maRefs.current = [null, null, null];
    };
  }, []);

  // 主题/强调色/红绿交换变化时，把 Canvas 配色同步到新令牌（成交量与标记在数据 effect 里随 themeKey 重绘）。
  useEffect(() => {
    const chart = chartRef.current;
    const series = candleRef.current;
    if (!chart || !series) return;
    const cc = chartColors();
    chart.applyOptions({
      layout: { textColor: cc.faint },
      grid: { vertLines: { color: cc.line }, horzLines: { color: cc.line } },
      crosshair: {
        vertLine: { color: cc.accent, labelBackgroundColor: cc.accent },
        horzLine: { color: cc.line2, labelBackgroundColor: cc.line2 }
      },
      rightPriceScale: { borderColor: cc.line }
    });
    series.applyOptions({ upColor: cc.up, downColor: cc.down, wickUpColor: cc.up, wickDownColor: cc.down });
  }, [themeKey]);

  // 按选中交易对的真实 tickSize 设置价格轴精度，避免小价币种在轴上被四舍五入成 0.00。
  useEffect(() => {
    const series = candleRef.current;
    const tick = snap?.tickSize;
    if (!series || !tick || tick <= 0) return;
    const dec = tickDecimals(tick);
    if (dec < 0) return;
    series.applyOptions({ priceFormat: { type: "price", precision: Math.min(8, dec), minMove: tick } });
  }, [snap?.tickSize, selected]);

  // 快捷键：1-5 切换周期，R 回到最新（输入框中不拦截）。
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const t = e.target as HTMLElement | null;
      if (t && (t.tagName === "INPUT" || t.tagName === "TEXTAREA" || t.tagName === "SELECT")) return;
      if (e.key >= "1" && e.key <= "5") {
        setTf(TF_LIST[Number(e.key) - 1]);
      } else if (e.key === "r" || e.key === "R") {
        chartRef.current?.timeScale().scrollToRealTime();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  // 当前选中币种有持仓时，在图上画入场/止盈/止损三条价格线，持仓变化时先移除旧线再重建。
  const selPos = positions.find((p) => p.symbol === selected);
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

  // 指标开关变化时重新分配各价格标尺占比：K 线主图（含均线）在上，MACD/KDJ 分区在下，成交量贴主图底部。
  useEffect(() => {
    const chart = chartRef.current;
    if (!chart) return;
    const macdH = showMacd ? 0.2 : 0;
    const kdjH = showKdj ? 0.2 : 0;
    const ind = macdH + kdjH;
    chart.priceScale("right").applyOptions({ scaleMargins: { top: 0.02, bottom: ind + 0.02 } });
    chart.priceScale("").applyOptions({ scaleMargins: { top: Math.max(0, 1 - ind - 0.13), bottom: ind } });
    if (showMacd) {
      chart.priceScale("macd").applyOptions({ scaleMargins: { top: 1 - ind + 0.015, bottom: kdjH + 0.015 } });
    }
    if (showKdj) {
      chart.priceScale("kdj").applyOptions({ scaleMargins: { top: 1 - kdjH + 0.015, bottom: 0.015 } });
    }
  }, [showMacd, showKdj]);

  // 切换币种/周期先清空悬浮栏与索引，等新数据到达后由数据 effect 回落到最新一根。
  useEffect(() => {
    hoverIndexRef.current = new Map();
    lastBarRef.current = null;
    setBarInfo(null);
    candlesRef.current = [];
    setCandles([]);
    exhaustedRef.current = false;
    pendingShiftRef.current = 0;
  }, [selected, tf]);

  // 数据刷新只替换 series 数据；开关关闭的均线/指标分区清空，并重建悬停索引。
  useEffect(() => {
    const data = candles;
    if (!data || data.length === 0) return;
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
    const maArrs = MA_DEFS.map((m, idx) => (maOn[idx] ? smaSeries(data, m.period) : []));

    MA_DEFS.forEach((_m, idx) => {
      maRefs.current[idx]?.setData(maArrs[idx].map((p) => ({ time: p.time as UTCTimestamp, value: p.value })));
    });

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

    // 交易标记：只保留当前持仓入场点（圆点，时间就近映射到已加载的 K 线上）；
    // 信号箭头不画在图上（信号本身在日志面板可查，图面只留价格与持仓上下文）。
    {
      const markers: SeriesMarker<UTCTimestamp>[] = [];
      const posNow = positions.find((p) => p.symbol === selected);
      if (posNow) {
        const t = Date.parse(posNow.entryTs) / 1000;
        if (isFinite(t)) {
          // 二分查找 time <= t 的最后一根 K 线
          let lo = 0;
          let hi = data.length - 1;
          let bt: number | null = null;
          while (lo <= hi) {
            const mid = (lo + hi) >> 1;
            if (data[mid].ts <= t) { bt = data[mid].ts; lo = mid + 1; } else { hi = mid - 1; }
          }
          if (bt !== null) {
            const isShort = posNow.side === "SHORT";
            markers.push({
              time: bt as UTCTimestamp,
              position: isShort ? "aboveBar" : "belowBar",
              shape: "circle",
              color: ccTheme.accent,
              size: 1.6,
              text: "入场"
            });
          }
        }
      }
      // 持仓入场标记与回测 B/S 标记合并（按时间升序，图表 markers 契约要求有序）。
      posMarkerRef.current = markers.length ? markers[0] : null;
      const merged: SeriesMarker<UTCTimestamp>[] = [
        ...markers,
        ...mapBtMarkers(btRawRef.current, data),
      ];
      merged.sort((a, b) => (a.time as number) - (b.time as number));
      candleRef.current.setMarkers(merged);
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
      for (const p of arr) {
        const e = idx.get(p.time);
        if (e) {
          if (!e.ma) e.ma = [undefined, undefined, undefined];
          e.ma[mi] = p.value;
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

    const viewKey = selected + "|" + tf;
    if (lastViewKeyRef.current !== viewKey) {
      lastViewKeyRef.current = viewKey;
      chartRef.current?.timeScale().scrollToRealTime();
    }
  }, [candles, selected, tf, showMacd, showKdj, showBoll, showVolMa, maOn, positions, themeKey]);

  return (
    <Card className={embedded ? "flex h-full flex-col min-h-0 border-0 bg-transparent" : "flex h-full flex-col min-h-0"}>
      <CardHeader>
        <div className="flex items-center gap-2 min-w-0">
          {embedded ? null : <CardTitle>{fmtSymbol(selected)} · {tf.toUpperCase()}</CardTitle>}
          {snap ? (
            <>
              <span className="text-sm font-semibold tabular-nums">{fmtPriceTick(snap.price, snap.tickSize)}</span>
              <Badge tone={snap.change1mPct >= 0 ? "up" : "down"}>{fmtPct(snap.change1mPct)} 1m</Badge>
              <Badge tone={snap.change24hPct >= 0 ? "up" : "down"}>{fmtPct(snap.change24hPct)} 24h</Badge>
              <span className="text-[11px] text-faint">量比 {snap.volumeRatio.toFixed(2)}x · 价差 {snap.spreadPct.toFixed(2)}%{lastAtrPct !== null ? " · ATR% " + lastAtrPct.toFixed(2) : ""}</span>
            </>
          ) : (
            <span className="text-[11px] text-faint">在左侧点击币种切换图表</span>
          )}
        </div>
        <span className="text-[10px] text-faint shrink-0">{loadingOlder ? "加载更早数据…" : candlesQ.isFetching ? "刷新中…" : tf + " · 已加载 " + candles.length + " 根"} · 台北 UTC+8</span>
      </CardHeader>
      <div className="flex items-center gap-1 px-3 py-1.5 border-b border-line shrink-0 overflow-x-auto">
        {TF_LIST.map((t) => (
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
              maOn.some(Boolean)
                ? "bg-accent text-black border-accent"
                : "bg-transparent text-muted border-line2 hover:bg-panel2 hover:text-body"
            )}
          >
            MA {maOn.filter(Boolean).length}/3
            <ChevronDown className={cn("w-3 h-3 transition-transform", maMenuOpen && "rotate-180")} />
          </button>
          {maMenuOpen && maMenuPos ? createPortal(
            <div ref={maPanelRef}
              style={{ position: "fixed", left: maMenuPos.x, top: maMenuPos.y, zIndex: 80 }}
              className="w-36 border border-line2 bg-panel py-1 shadow-xl">
              <div className="px-2.5 py-1 text-[10px] uppercase tracking-wider text-faint">均线周期</div>
              {MA_DEFS.map((m, idx) => (
                <button
                  key={m.label}
                  type="button"
                  onClick={() => setMaOn((prev) => prev.map((v, i) => (i === idx ? !v : v)))}
                  className="flex w-full items-center gap-2 px-2.5 py-1.5 text-left text-[11px] hover:bg-panel2 cursor-pointer"
                >
                  <span
                    className="h-2.5 w-2.5 shrink-0 border"
                    style={{ background: maOn[idx] ? m.color : "transparent", borderColor: m.color }}
                  />
                  <span className={maOn[idx] ? "text-body" : "text-faint"}>{m.label}</span>
                  {maOn[idx] ? <Check className="ml-auto w-3.5 h-3.5 text-accent" /> : null}
                </button>
              ))}
            </div>, document.body) : null}
        </div>
        <span className="mx-1 h-4 w-px bg-line2 shrink-0" />
        <Chip active={showBoll} onClick={() => setShowBoll((v) => !v)}>BOLL20</Chip>
        <Chip active={showVolMa} onClick={() => setShowVolMa((v) => !v)}>量MA20</Chip>
        <Chip active={showMacd} onClick={() => setShowMacd((v) => !v)}>MACD</Chip>
        <Chip active={showKdj} onClick={() => setShowKdj((v) => !v)}>KDJ</Chip>
        <span className="mx-1 h-4 w-px bg-line2 shrink-0" />
        <label className="inline-flex items-center gap-1 shrink-0 text-[10px] text-faint">
          回测策略
          <select
            className="bg-input border border-line2 text-[10px] font-semibold px-1.5 h-5 text-body cursor-pointer max-w-[170px]"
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
        </label>
        <span className="ml-auto pl-2 text-[10px] text-faint shrink-0">快捷键 1–5 切周期 · R 回到最新</span>
      </div>
      {/* OHLC/指标信息放在图表上方的文档流条里（预留固定最小高度），
          不再绝对定位浮在 Canvas 上，避免上涨行情中最新/最高 candle 被遮挡而看不全。
          窄宽度下允许换行增高，图表由 ResizeObserver 自动适配，不会裁掉信息。 */}
      <div className="shrink-0 border-b border-line bg-base px-3 py-1.5 text-[11px] tabular-nums min-h-[52px]">
        {barInfo ? (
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
              {barInfo.ma?.map((v, i) => v !== undefined ? (
                <span key={i} style={{ color: MA_DEFS[i].color }}>{MA_DEFS[i].label} {fmtPrice(v)}</span>
              ) : null)}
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
        <div ref={hostRef} className="absolute inset-0" />
      </div>
      {btStrategyId ? (
        <div className="shrink-0 border-t border-line px-3 py-1.5 text-[11px] tabular-nums bg-panel">
          {btQ.isLoading ? (
            <span className="text-faint">回测计算中…（拉取历史 K 线）</span>
          ) : btQ.isError ? (
            <span className="text-danger">回测失败：{btQ.error instanceof Error ? btQ.error.message : String(btQ.error)}</span>
          ) : btQ.data ? (
            (() => {
              const bt = btQ.data;
              const m = bt.metrics;
              const pf = m.grossLossUsdt > 0 ? m.profitFactor.toFixed(2) : m.grossProfitUsdt > 0 ? "∞" : "—";
              const scrollToTime = (ts: number) => {
                const idx = candlesRef.current.findIndex((c) => c.ts === ts);
                if (idx >= 0 && chartRef.current) {
                  chartRef.current.timeScale().setVisibleLogicalRange({ from: idx - 25, to: idx + 25 });
                }
              };
              return (
                <>
                  <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5">
                    <span className="text-muted font-semibold">
                      回测 · {strategiesQ.data?.find((s) => s.id === btStrategyId)?.name ?? btStrategyId} · {bt.interval} · {bt.bars} 根
                    </span>
                    <span className={m.totalReturnPct >= 0 ? "text-up font-semibold" : "text-down font-semibold"}>
                      总收益 {fmtPct(m.totalReturnPct)}（{fmtUsdt(m.totalPnlUsdt)} USDT）
                    </span>
                    <span className="text-muted">胜率 {m.winRatePct.toFixed(1)}%</span>
                    <span className="text-muted">盈亏比 {pf}</span>
                    <span className="text-muted">期望/笔 {fmtUsdt(m.expectancyUsdt)}</span>
                    <span className={m.maxDrawdownPct > 10 ? "text-danger" : "text-muted"}>最大回撤 -{m.maxDrawdownPct.toFixed(2)}%</span>
                    <span className="text-muted">夏普 {m.sharpe.toFixed(2)}</span>
                    <span className="text-muted">交易 {m.tradeCount} 笔（腿）</span>
                    {bt.openAtEnd ? <span className="text-warn">末尾持仓已强制平仓</span> : null}
                    {m.tradeCount < 10 ? <span className="text-warn">样本不足 {m.tradeCount} 笔，指标仅供参考</span> : null}
                  </div>
                  <details className="mt-1">
                    <summary className="text-[10px] text-faint cursor-pointer hover:text-body">交易明细（点击定位 K 线）</summary>
                    <div className="max-h-36 overflow-auto mt-1 border border-line">
                      <table className="w-full text-[10px]">
                        <thead>
                          <tr className="text-faint text-left border-b border-line">
                            <th className="px-1.5 py-1 font-medium">时间</th>
                            <th className="px-1.5 py-1 font-medium">方向</th>
                            <th className="px-1.5 py-1 font-medium">开仓价</th>
                            <th className="px-1.5 py-1 font-medium">平仓价</th>
                            <th className="px-1.5 py-1 font-medium">盈亏%</th>
                            <th className="px-1.5 py-1 font-medium">盈亏</th>
                            <th className="px-1.5 py-1 font-medium">离场原因</th>
                          </tr>
                        </thead>
                        <tbody>
                          {[...bt.trades].reverse().slice(0, 80).map((t, i) => (
                            <tr key={i} className="border-b border-line/50 hover:bg-panel2 cursor-pointer"
                              onClick={() => scrollToTime(t.entryTime)}>
                              <td className="px-1.5 py-0.5 whitespace-nowrap">{fmtTaipeiFull(t.entryTime)}</td>
                              <td className={cn("px-1.5 py-0.5", t.side === "SHORT" ? "text-down" : "text-up")}>{t.side === "SHORT" ? "空" : "多"}</td>
                              <td className="px-1.5 py-0.5">{fmtPrice(t.entryPrice)}</td>
                              <td className="px-1.5 py-0.5">{fmtPrice(t.exitPrice)}</td>
                              <td className={cn("px-1.5 py-0.5", t.pnlPct >= 0 ? "text-up" : "text-down")}>{fmtPct(t.pnlPct)}</td>
                              <td className={cn("px-1.5 py-0.5", t.pnlUsdt >= 0 ? "text-up" : "text-down")}>{fmtUsdt(t.pnlUsdt)}</td>
                              <td className="px-1.5 py-0.5 text-faint">{t.exitReason}</td>
                            </tr>
                          ))}
                          {bt.trades.length === 0 ? (
                            <tr><td colSpan={7} className="px-1.5 py-2 text-faint">区间内无交易（条件未触发或样本不足以预热指标）</td></tr>
                          ) : null}
                        </tbody>
                      </table>
                    </div>
                  </details>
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
