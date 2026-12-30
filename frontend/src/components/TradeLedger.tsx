import { useLayoutEffect, useMemo, useRef, useState } from "react";
import { ArrowRight, ChartCandlestick, ChevronRight } from "lucide-react";
import { fmtPct, fmtPrice, fmtSymbol, fmtUsdt } from "../lib/format";
import { useStore } from "../lib/store";
import { fmtNotionalUsdt, formatReasonCodeZh, sideLabelZh, tradeNotional } from "../lib/tradeFormat";
import { measuredRange, METRIC_LABELS, rangeLabel, summarizeTrades, tradeLegs, tradeTime } from "../lib/tradeMetrics";
import { marketLabels, modeLabels } from "../lib/trading";
import type { TradeRecord } from "../lib/types";
import { cn } from "../lib/utils";
import "./tradeLedger.css";

function fmtHoldSec(sec: number): string {
  if (sec < 60) return `${sec}s`;
  const m = Math.floor(sec / 60);
  const s = sec % 60;
  if (m < 60) return `${m}m${s > 0 ? s + "s" : ""}`;
  const h = Math.floor(m / 60);
  return `${h}h${String(m % 60).padStart(2, "0")}m`;
}

function tone(value: number) {
  return value > 0 ? "text-up" : value < 0 ? "text-down" : "text-primary";
}

function showChart(trade: TradeRecord) {
  // A hidden tab, a maximized ledger or an overlapping float must not swallow navigation.
  const chart = document.querySelector<HTMLElement>("[data-market-chart]");
  const box = chart?.getBoundingClientRect();
  const visible = chart && box && chart.clientWidth >= 530 && chart.clientHeight >= 340 &&
    [0.2, 0.5, 0.8].every(x => chart.contains(document.elementFromPoint(box.left + x * box.width, box.top + box.height * 0.56)));
  useStore.getState().reviewTrade(trade, !visible);
}

function LedgerSummary({ trades }: { trades: TradeRecord[] }) {
  const s = useMemo(() => summarizeTrades(trades), [trades]);
  const rate = s.wins * 100 / trades.length;
  const flat = trades.length - s.wins - s.losses;
  return (
    <dl className="ledger-summary">
      <div>
        <dt>净盈亏 <span className="text-faint">· USDT</span></dt>
        <dd className={cn("text-sm font-bold", tone(s.net))}>{fmtUsdt(s.net)}</dd>
      </div>
      <div>
        <dt>胜率 <span className="ml-1 text-faint">{trades.length} 笔平仓</span></dt>
        <dd className="flex items-center gap-2">
          {rate.toFixed(1)}%
          <div className="flex-1">
            <div className="text-[10px] font-medium text-muted">{s.wins} 盈 · {s.losses} 亏{flat ? " · " + flat + " 平" : ""}</div>
            <div className="flex h-[3px] mt-1 bg-line2">
              <div className="bg-up" style={{ width: rate + "%" }} />
              <div className="bg-down" style={{ width: s.losses * 100 / trades.length + "%" }} />
            </div>
          </div>
        </dd>
      </div>
      <div title="盈利记录净收益之和 / 亏损记录净亏损之和"><dt>盈利因子</dt><dd>{s.pf}</dd></div>
      <div><dt>平均持仓</dt><dd>{fmtHoldSec(s.avgHold)}</dd></div>
      <div><dt>手续费 · USDT</dt><dd>{s.fees.toFixed(3)}</dd></div>
      {s.measured > 0 && <div title="按持仓采样、分钟补算及有记录的历史波动取平均，不包含仅按开平价估计的记录">
        <dt>平均 MFE / MAE · {s.measured} 笔</dt><dd>{s.avgRange}</dd>
      </div>}
    </dl>
  );
}

export function TradeLedger({ trades }: { trades: TradeRecord[] }) {
  const [expanded, setExpanded] = useState<number>();
  const focused = useStore(s => s.review?.trade.id);
  return (
    <div className="trade-ledger tabular-nums text-[11px] text-body">
      <LedgerSummary trades={trades} />
      <div className="ledger-row ledger-head sticky top-0 z-10 bg-input text-muted text-[10px]">
        <span /><span>标的 / 方向</span><span>平仓时间 · UTC+8</span><span>策略</span>
        <span>开仓均价 → 平仓价</span><span>持仓时长</span><span>开仓金额</span>
        <span>净盈亏 · USDT</span><span>收益率</span>
      </div>
      {trades.map(t => {
        const name = fmtSymbol(t.symbol);
        const closedAt = tradeTime(t.exitTs);
        const open = expanded === t.id;
        const isShort = t.side === "SHORT";
        const strategy = t.strategyName || t.strategyId || "—";
        const toggle = () => setExpanded(open ? undefined : t.id);
        return (
          <section key={t.id} className={cn("border-b border-line", (open || focused === t.id) && "ledger-selected")}>
            <div onClick={toggle} className={cn("ledger-row cursor-pointer hover:bg-panel2", open && "bg-panel2")}>
              <button type="button" aria-label={name + " 交易详情"} aria-expanded={open} data-testid={"expand-trade-" + t.id} onClick={e => { e.stopPropagation(); toggle(); }}
                className="grid place-items-center cursor-pointer h-full text-muted hover:text-primary">
                <ChevronRight className={cn("size-3.5", open && "rotate-90 text-accent")} />
              </button>
              <button type="button" title={"在走势图查看 " + name + " 买卖点"} data-testid={"review-trade-" + t.id}
                onClick={e => { e.stopPropagation(); showChart(t); }}
                className="flex min-w-0 items-center gap-1.5 font-bold cursor-pointer text-primary hover:text-accent">
                <span className="truncate">{name}</span>
                <span className={cn("px-1 text-[10px] shrink-0 leading-4", isShort ? "bg-down/12 text-down" : "bg-up/12 text-up")}>{sideLabelZh(t.side)}</span>
                <ChartCandlestick className={cn("size-3.5 shrink-0", focused === t.id ? "text-accent" : "text-muted")} />
                <small className="ledger-time text-muted font-medium">{closedAt}</small>
              </button>
              <span className="text-muted" title={tradeTime(t.exitTs, true)}>{closedAt}</span>
              <span className="truncate" title={strategy}>{strategy}</span>
              <span className="flex items-center justify-end gap-1.5" title={t.entryPrice + " → " + t.exitPrice}>
                <span className="truncate">{fmtPrice(t.entryPrice)}</span><ArrowRight className="size-3 text-faint shrink-0" /><span className="truncate">{fmtPrice(t.exitPrice)}</span>
              </span>
              <span>{fmtHoldSec(t.holdSec)}</span>
              <span>{fmtNotionalUsdt(tradeNotional(t))}</span>
              <strong className={tone(t.netPnlUsdt)}>{fmtUsdt(t.netPnlUsdt)}</strong>
              <span className={cn("font-semibold", tone(t.pnlPct))}>{fmtPct(t.pnlPct)}</span>
            </div>
            {open && <TradeDetails trade={t} />}
          </section>
        );
      })}
    </div>
  );
}

function TradeDetails({ trade: t }: { trade: TradeRecord }) {
  const ref = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const row = ref.current?.parentElement;
    const viewport = row?.parentElement?.parentElement;
    if (row && viewport && row.getBoundingClientRect().bottom > viewport.getBoundingClientRect().bottom) {
      row.scrollIntoView({ block: "start" });
    }
  }, []);

  const metrics = METRIC_LABELS.filter(([k]) => Number.isFinite(t.entryMetrics?.[k]) || Number.isFinite(t.exitMetrics?.[k]));
  return (
    <div ref={ref} data-testid={"trade-details-" + t.id} className="ledger-details">
      <div className="flex items-center gap-2 flex-wrap">
        <strong className="text-primary break-all">{t.strategyName || t.strategyId || "交易详情"}{t.strategyVersion ? " v" + t.strategyVersion : ""}</strong>
        <span className="text-muted">{t.universe ? marketLabels[t.universe] ?? t.universe : "未记录市场"} · {modeLabels[t.mode] ?? t.mode} · 持仓 {fmtHoldSec(t.holdSec)}</span>
        <button type="button" onClick={() => showChart(t)} className="ml-auto inline-flex gap-1 items-center text-accent-hover cursor-pointer hover:underline">
          <ChartCandlestick className="size-3.5" /> 查看买卖点
        </button>
      </div>
      <div className="ledger-breakdown">
        <div className="ledger-path">
          {tradeLegs(t).map(({ buy, label, ts, price, reason }) => (
            <div key={label} className="relative flex items-start gap-2.5">
              <b className={cn("grid place-items-center size-5 shrink-0", buy ? "bg-up text-base" : "bg-down text-base")}>{buy ? "B" : "S"}</b>
              <div>
                <div className="flex items-baseline flex-wrap gap-x-2">
                  <strong className={buy ? "text-up" : "text-down"}>{label}</strong>
                  <b className="text-primary">{fmtPrice(price)}</b>
                  <time className="text-muted" dateTime={ts}>{tradeTime(ts, true)}</time>
                </div>
                <p className="mt-0.5 [overflow-wrap:anywhere]">{reason ? formatReasonCodeZh(reason, t.side) : "未记录原因"}</p>
              </div>
            </div>
          ))}
        </div>
        <dl className="ledger-settlement">
          <div><dt>开仓金额</dt><dd>{fmtNotionalUsdt(tradeNotional(t))}</dd></div>
          <div><dt>平仓数量</dt><dd>{t.qty}</dd></div>
          <div><dt>毛盈亏</dt><dd>{fmtUsdt(t.grossPnlUsdt)} U</dd></div>
          <div><dt>双边手续费</dt><dd>{t.feesUsdt.toFixed(4)} U</dd></div>
          <div title="相对入场均价的最大有利 / 不利波动。采样可能遗漏瞬时波动。补算只用完整持仓分钟和开平价。仅开平价代表已知波动下限，不计入均值。">
            <dt>MFE / MAE{t.excursionSource && <small className="block text-[10px]">{rangeLabel(t)}</small>}</dt>
            <dd>{measuredRange(t) || t.excursionSource === "endpoints" ? fmtPct(t.mfePct) + " / " + fmtPct(t.maePct) : "未确认"}</dd>
          </div>
          <div><dt>净盈亏</dt><dd className={tone(t.netPnlUsdt)}>{fmtUsdt(t.netPnlUsdt)} U</dd></div>
        </dl>
      </div>
      {metrics.length > 0 && <div className="overflow-x-auto border-t border-line">
        <table className="ledger-indicators w-full text-right whitespace-nowrap">
          <thead><tr><th>指标快照</th>{metrics.map(([k, label]) => <th key={k}>{label}</th>)}</tr></thead>
          <tbody>{[t.entryMetrics, t.exitMetrics].map((values, i) => <tr key={i}>
            <th>{i === 0 ? "开仓" : "平仓"}</th>
            {metrics.map(([k, , fmt]) => <td key={k}>{values && Number.isFinite(values[k]) ? fmt(values[k]) : "—"}</td>)}
          </tr>)}</tbody>
        </table>
      </div>}
    </div>
  );
}
