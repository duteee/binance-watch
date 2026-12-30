import { Fragment, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { ArrowDown, ArrowUp, ChevronDown, ChevronUp, X } from "lucide-react";
import { fmtPct, fmtPriceTick, fmtSymbol, fmtVol } from "../lib/format";
import { formatSpread, formatVolumeRatio, spreadHint, volumeStatusHint } from "../lib/radar";
import { useStore } from "../lib/store";
import type { Snapshot } from "../lib/types";
import { cn } from "../lib/utils";
import { readMetric, visibleMetrics, type Metric, type WatchKey, type WatchSort } from "../lib/watchlist";
import { RadarLinks } from "./RadarLinks";
import Sparkline from "./Sparkline";
import { Badge } from "./ui/badge";

function MetricValue({ s, metric, max }: { s: Snapshot; metric: Metric; max?: number }) {
  const value = readMetric(s, metric.key);
  if (metric.key === "spreadPct" && value === undefined)
    return <span className="text-faint" title={spreadHint(s)}>{formatSpread(s)}</span>;
  if (value === undefined) return <span className="text-faint" title={
    metric.key === "volumeRatio" ? volumeStatusHint(s.optionVolumeStatus)
      : metric.key === "volatilityPct" && s.volatilityIncomplete ? "波动窗口历史不足，暂不排名" : "暂无有效数据"
  }>—</span>;

  let label: string, title: string | undefined;
  let color = "text-body";
  switch (metric.key) {
    case "volumeRatio": {
      // 雷达和行情量比可能使用不同基准，只有相同数值才强调。
      const hit = s.radar?.hits?.find(h => h.rule === "volume");
      if (hit && hit.value.toFixed(2) !== value.toFixed(2)) title = `行情统计窗口的量比，雷达命中量比为 ${hit.value.toFixed(2)} 倍`;
      else if (s.volumeAlert) color = "text-accent font-semibold";
      label = formatVolumeRatio(s);
      break;
    }
    case "spreadPct":
      color = s.radar?.tags.includes("价差异动") ? "text-danger font-semibold" : "text-muted";
      label = formatSpread(s, true);
      title = spreadHint(s);
      break;
    case "volatilityPct":
      label = (s.volatilityGapped ? "≈" : "") + value.toFixed(2) + "%";
      if (s.volatilityGapped) title = "期间有分钟线缺失，仅显示已观测振幅，排在完整数据之后";
      color = s.volatilityGapped ? "text-muted" : "text-info-soft";
      break;
    case "quoteVolume24h": label = fmtVol(value); break;
    default:
      color = value > 0 ? "text-up" : value < 0 ? "text-down" : "text-faint";
      label = fmtPct(value);
  }
  return <span title={title ?? label} className={cn("relative block truncate px-1.5 text-right leading-[18px]", color, max !== undefined && "font-semibold")}>
    {max !== undefined && max > 0 && <span aria-hidden className="absolute inset-y-0 right-0 bg-current opacity-[.12]"
      style={{ width: Math.abs(value) / max * 100 + "%" }} />}
    <span className="relative">{label}</span>
  </span>;
}

function Trend({ prices }: { prices?: number[] }) {
  if (!prices || prices.length < 4) return <span className="text-faint" title="正在积累价格变化">—</span>;
  const direction = prices[prices.length - 1] - prices[0];
  return <span title={`最近 ${prices.length} 个价格采样点，连续同价合并`}
    className={cn("inline-block align-middle", direction > 0 ? "text-up" : direction < 0 ? "text-down" : "text-muted")}>
    <Sparkline data={prices} width={60} height={16} color="currentColor" />
  </span>;
}

function hasStatus(s: Snapshot) {
  return !!(s.hasPosition || s.inCooldown || s.signalType || s.radar?.tags.length || s.exitOnly);
}

function RowStatus({ s }: { s: Snapshot }) {
  const sec = Math.ceil(s.cooldownRemainSec);
  return <>
    {s.hasPosition && <Badge tone="info">持仓</Badge>}
    {s.exitOnly && <Badge tone="warn">仅退出</Badge>}
    {s.inCooldown && <Badge tone="warn" className="normal-case">冷却 {sec < 60 ? sec + "s" : Math.ceil(sec / 60) + "m"}</Badge>}
    {s.signalType && <Badge tone="info" className="normal-case" title="当前账户最近一次策略信号">上次信号 · {s.signalType}</Badge>}
    {!!s.radar?.tags.length && <RadarLinks reading={s.radar} compact />}
  </>;
}

interface ScannerProps {
  rows: Snapshot[];
  history: Record<string, number[]>;
  metrics: Metric[];
  compact: boolean;
  search: string;
  sort: WatchSort;
  max: number;
  onSort: (key: WatchKey) => void;
  tradeButton: (s: Snapshot) => ReactNode;
}

export default function ScannerTable({ rows, history, metrics, compact, search, sort, max, onSort, tradeButton }: ScannerProps) {
  const selected = useStore(s => s.selected);
  const select = useStore(s => s.select);
  const [detail, setDetail] = useState("");
  const expanded = detail && rows.find(s => s.symbol === detail);
  const viewport = useRef<HTMLDivElement>(null);
  const [{ width, height }, resize] = useState({ width: 0, height: 0 });
  const [top, setTop] = useState(0);
  useLayoutEffect(() => {
    const view = viewport.current!;
    const observer = new ResizeObserver(() => resize({ width: view.clientWidth, height: view.clientHeight }));
    observer.observe(view);
    return () => observer.disconnect();
  }, []);
  useLayoutEffect(() => {
    viewport.current!.scrollTop = 0;
    setTop(0);
  }, [sort.active.key, sort.desc, search]);

  const stacked = width < 355;
  const sharedQuote = stacked && rows.length > 0 && rows.every(s => s.symbol.endsWith("USDT"));
  const rank = width >= 390;
  const trade = !compact && width >= 456;
  const trend = width >= (compact ? 465 : 535);
  const priceWidth = Math.max(96, width * 0.08);
  const fixed = (rank ? 30 : 0) + (stacked ? 0 : priceWidth) + (trade ? 60 : 0) + (trend ? 72 : 0) + 22;
  const symbolWidth = stacked ? 77 : 101;
  const minCell = compact || stacked ? 65 : 69;
  const available = width - fixed - symbolWidth;
  const slots = Math.floor(available / minCell);
  const columns = visibleMetrics(metrics, sort, slots);
  const extra = Math.max(0, available - columns.length * minCell);
  const cellWidth = minCell + (extra - Math.min(64, extra / 2)) / columns.length;
  const count = columns.length + 2 + Number(rank) + Number(!stacked) + Number(trade) + Number(trend);
  const Direction = sort.desc ? ArrowDown : ArrowUp;
  const base = (compact ? 24 : 32) + (stacked ? 8 : 0);
  // 全池每半秒刷新，只挂载可见行及上下缓冲。全表的持仓、信号、雷达占独立的一行。
  let before = 0, after = 0, offset = 0;
  const visible = [];
  for (let i = 0; i < rows.length; i++) {
    const s = rows[i];
    const showStatus = !compact && !!(s.signalType || s.inCooldown || s.radar?.tags.length || s.exitOnly);
    const size = base + (showStatus ? 26 : 0);
    if (offset + size < top - 180) before += size;
    else if (offset > top + height + 180) after += size;
    else visible.push({ s, index: i, showStatus });
    offset += size;
  }
  const selectRow = (symbol: string) => {
    if (detail && detail !== symbol) setDetail("");
    select(symbol);
  };
  return <>
    <div ref={viewport} onScroll={e => setTop(e.currentTarget.scrollTop)}
      className="min-h-0 flex-1 overflow-x-hidden overflow-y-auto [overflow-anchor:none]">
      <table className="w-full table-fixed border-separate border-spacing-0 whitespace-nowrap text-right text-[11px]">
        <colgroup>
          {rank && <col style={{ width: 30 }} />}
          <col />
          {!stacked && <col style={{ width: priceWidth }} />}
          {columns.map(m => <col key={m.key} style={{ width: cellWidth }} />)}
          {trend && <col style={{ width: 72 }} />}
          {trade && <col style={{ width: 60 }} />}
          <col style={{ width: 22 }} />
        </colgroup>
        <thead className="sticky top-0 z-10 bg-input text-[10px] text-muted">
          <tr className={cn("[&>th]:border-b [&>th]:border-line [&>th]:font-medium", compact ? "h-6" : "h-7")}>
            {rank && <th className="text-center">#</th>}
            <th className="truncate pl-1.5 text-left" title={rows.length + " 个币种"}>{sharedQuote ? "USDT" : "币种"} <span className="text-faint">{rows.length}</span></th>
            {!stacked && <th className="pr-2">最新价</th>}
            {columns.map(m => <th key={m.key} aria-sort={m === sort.active ? sort.desc ? "descending" : "ascending" : "none"}>
              <button type="button" title={m.title} onClick={() => onSort(m.key)}
                className={cn("flex h-full w-full cursor-pointer items-center justify-end gap-0.5 px-1.5 hover:text-primary",
                  m === sort.active && "bg-accent/10 font-semibold text-accent")}>
                {m === sort.active && <Direction size={11} />}{m.label}
              </button>
            </th>)}
            {trend && <th className="text-center" title="最近的价格变化，非固定周期">近期走势</th>}
            {trade && <th className="text-center">操作</th>}
            <th aria-label="详情" />
          </tr>
        </thead>
        <tbody>
          {before > 0 && <tr aria-hidden><td colSpan={count} style={{ height: before }} /></tr>}
          {visible.map(({ s, index, showStatus }) => {
            const name = fmtSymbol(s.symbol);
            const price = fmtPriceTick(s.price, s.tickSize);
            const isSelected = s.symbol === selected;
            const isOpen = expanded && expanded.symbol === s.symbol;
            return <Fragment key={s.symbol}>
              <tr data-symbol={s.symbol} style={{ height: base }} onClick={() => selectRow(s.symbol)}
                className={cn("group cursor-pointer hover:bg-raised", isSelected && "bg-panel2",
                  !showStatus && "[&>td]:shadow-[inset_0_-1px_var(--c-line)]")}>
                {rank && <td className="text-center text-[10px] text-faint">{index + 1}</td>}
                <td className="pl-1.5 text-left">
                  <button type="button" title={name + " · " + price} className={cn("block w-full cursor-pointer text-left leading-[15px]",
                    isSelected ? "text-accent" : "text-primary")}>
                    <span className="flex items-center gap-1">
                      <span className="truncate font-semibold">{name.endsWith("/USDT")
                        ? <>{name.slice(0, -5)}<span className={cn("text-[10px] font-normal text-muted", sharedQuote && "sr-only")}>/USDT</span></> : name}</span>
                      {!showStatus && s.hasPosition && <span className="shrink-0 bg-info/15 px-0.5 text-[10px] text-info-soft" title="持仓中">仓</span>}
                      {compact && !s.hasPosition && hasStatus(s) && <span className="size-1 shrink-0 bg-warn" title="展开查看状态" />}
                    </span>
                    {stacked && <span className="block truncate text-[10px] text-muted">{price}</span>}
                  </button>
                </td>
                {!stacked && <td className="truncate pr-2 text-body" title={price}>{price}</td>}
                {columns.map(m => <td key={m.key} data-column={m.key} className={m === sort.active ? "bg-raised/35" : ""}>
                  <MetricValue s={s} metric={m} max={m === sort.active ? max : undefined} />
                </td>)}
                {trend && <td className="text-center"><Trend prices={history[s.symbol]} /></td>}
                {trade && <td className="text-center">{tradeButton(s)}</td>}
                <td>
                  <button type="button" className={cn("flex h-5 w-full cursor-pointer items-center justify-center text-faint hover:text-primary",
                    isOpen && "text-accent")} aria-expanded={!!isOpen} aria-label={name + " 行情详情"}
                    title="查看全部周期、量比、价差和成交额"
                    onClick={e => { e.stopPropagation(); setDetail(isOpen ? "" : s.symbol); }}>
                    {isOpen ? <ChevronUp size={13} /> : <ChevronDown size={13} />}
                  </button>
                </td>
              </tr>
              {showStatus && <tr className={cn("cursor-pointer", isSelected && "bg-panel2")} onClick={() => selectRow(s.symbol)}>
                <td colSpan={count} className="shadow-[inset_0_-1px_var(--c-line)]">
                  <div className={cn("flex h-[26px] items-start gap-1 overflow-x-auto px-1.5 [&>div]:mt-0 [&>div]:max-w-none [&>div]:flex-nowrap",
                    rank && "pl-9")}><RowStatus s={s} /></div>
                </td>
              </tr>}
            </Fragment>;
          })}
          {after > 0 && <tr aria-hidden><td colSpan={count} style={{ height: after }} /></tr>}
        </tbody>
      </table>
      {!rows.length && <div className="px-2 py-5 text-center text-muted">{search ? "没有匹配的交易对" : "等待行情接入…"}</div>}
    </div>
    {expanded && <div className="max-h-[48%] shrink-0 overflow-y-auto border-t border-line2 bg-input p-2">
      <div className="mb-1 flex flex-wrap items-center gap-1.5">
        <span className="break-all font-semibold">{fmtSymbol(expanded.symbol)}</span>
        <span className="text-body">{fmtPriceTick(expanded.price, expanded.tickSize)}</span>
        <Trend prices={history[expanded.symbol]} />
        {!compact && !trade && tradeButton(expanded)}
        <button type="button" className="ml-auto cursor-pointer p-1 text-muted hover:text-primary" aria-label="关闭行情详情"
          onClick={() => setDetail("")}><X size={13} /></button>
      </div>
      {hasStatus(expanded) && <div className="mb-1 flex flex-wrap items-center gap-1 [&>div]:mt-0"><RowStatus s={expanded} /></div>}
      <div className="grid grid-cols-[repeat(auto-fit,minmax(118px,1fr))] gap-px bg-line">
        {metrics.map(m => <button key={m.key} type="button" title={m.title + "，点击排序"} onClick={() => onSort(m.key)}
          className="flex cursor-pointer items-center justify-between gap-1 bg-panel py-1 pl-1.5 hover:bg-raised">
          <span className={cn("text-[10px] text-muted", m === sort.active && "text-accent")}>{m.label}</span>
          <MetricValue s={expanded} metric={m} />
        </button>)}
      </div>
    </div>}
  </>;
}
