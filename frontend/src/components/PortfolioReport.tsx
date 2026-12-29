import { useMemo, useState, type ReactNode } from "react";
import { Download } from "lucide-react";
import type { BtTrade, PortfolioResult } from "../lib/types";
import { fmtPct, fmtTaipeiDate, fmtTaipeiFull, fmtTaipeiTime, fmtUsdt } from "../lib/format";
import { formatBtEntryReason, formatBtExitReason, sideLabelZh, tradeNotional } from "../lib/tradeFormat";
import { allocationNames, membershipNames } from "../lib/portfolio";
import { cn } from "../lib/utils";
import { Button } from "./ui/button";
import { ExecutionSummary } from "./ReplaySettings";
import { WorkflowTrace } from "./WorkflowTrace";

const money = (v: number) => v.toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 });
const sign = (v: number) => v > 0 ? "text-up" : v < 0 ? "text-down" : "text-primary";

export function download(name: string, data: unknown) {
  const blob = new Blob([JSON.stringify(data, null, 2)], { type: "application/json" });
  const url = URL.createObjectURL(blob);
  const link = document.createElement("a");
  link.href = url;
  link.download = name + ".json";
  link.click();
  URL.revokeObjectURL(url);
}

function EquityCurve({ result }: { result: PortfolioResult }) {
  const [selected, select] = useState<number>();
  const data = result.equityCurve;
  const graph = useMemo(() => {
    let low = result.initialCapital, high = low;
    for (const row of data) {
      low = Math.min(low, row.equity);
      high = Math.max(high, row.equity);
    }
    const y = (v: number) => low === high ? 50 : 96 - 92 * (v - low) / (high - low);
    const x = (i: number) => data.length < 2 ? 50 : 100 * i / (data.length - 1);
    const line = data.map((row, i) => x(i).toFixed(4) + "," + y(row.equity).toFixed(3)).join(" ");
    return { low, high, x, y, line };
  }, [result.initialCapital, data]);
  if (!data.length) return null;
  const index = Math.min(selected ?? data.length - 1, data.length - 1);
  const row = data[index];
  const label = fmtTaipeiFull(row.time) + " · 权益 " + money(row.equity);
  const cursor = graph.x(index);
  return (
    <section aria-label="组合权益曲线" className="space-y-1.5 border border-line2 bg-base/50 px-3 py-2 text-[11px]">
      <div className="flex flex-wrap items-center gap-x-3">
        <h3 className="font-semibold text-primary">组合权益 · USDT</h3>
        <span className="text-accent">{label}</span>
      </div>
      <div className="flex gap-2">
        <div className="relative flex-1 h-32 min-w-0 focus-within:ring-1 focus-within:ring-accent">
          <svg aria-hidden className="absolute inset-0 w-full h-full" viewBox="0 0 100 100" preserveAspectRatio="none">
            {[4, 50, 96].map((y) => <line key={y} x1="0" x2="100" y1={y} y2={y} stroke="var(--c-line2)" vectorEffect="non-scaling-stroke" />)}
            <line x1="0" x2="100" y1={graph.y(result.initialCapital)} y2={graph.y(result.initialCapital)}
              stroke="var(--c-muted)" strokeDasharray="3 4" vectorEffect="non-scaling-stroke" />
            <polygon points={"0,100 " + graph.line + " 100,100"} fill="var(--c-accent)" opacity=".07" />
            <polyline points={graph.line} fill="none" stroke="var(--c-accent)" strokeWidth="1.75" strokeLinejoin="round" vectorEffect="non-scaling-stroke" />
            <line x1={cursor} x2={cursor} y1="0" y2="100" stroke="var(--c-muted)" vectorEffect="non-scaling-stroke" />
          </svg>
          <span className="absolute size-1.5 bg-accent -translate-1/2" style={{ left: cursor + "%", top: graph.y(row.equity) + "%" }} />
          <input aria-label="查看各期组合权益" aria-valuetext={label} type="range" min="0" max={data.length - 1} value={index}
            className="absolute inset-0 w-full h-full opacity-0 cursor-crosshair"
            onChange={(e) => select(Number(e.target.value))}
            onPointerMove={(e) => {
              if (e.pointerType !== "mouse" || e.buttons) return;
              const bounds = e.currentTarget.getBoundingClientRect();
              const t = Math.max(0, Math.min(1, (e.clientX - bounds.left) / bounds.width));
              select(Math.round(t * (data.length - 1)));
            }} />
        </div>
        <div className="flex flex-col justify-between text-muted text-right">
          <span>{money(graph.high)}</span><span>{money(graph.low)}</span>
        </div>
      </div>
      <div className="flex flex-wrap gap-x-2 justify-between text-muted text-[10px]">
        <span>{fmtTaipeiFull(data[0].time)}</span><span>{fmtTaipeiFull(data[data.length - 1].time)}</span>
      </div>
      <div className="flex flex-wrap gap-x-4 gap-y-1 pt-1 border-t border-line">
        <span>现金 {money(row.cash)}</span><span>持仓占用 {money(row.invested)}</span>
        <span>持仓 {row.positions} 个</span>
        <button type="button" className="ml-auto cursor-pointer text-muted hover:text-accent" onClick={() => select(undefined)}>回到末根</button>
      </div>
    </section>
  );
}

const tabNames = { contributions: "标的贡献", allocations: "资金分配", trades: "成交明细", membership: "历史成分" };
type Tab = keyof typeof tabNames;

function PageTable<T>({ title, headers, rows, cells }: {
  title: string; headers: string[]; rows: T[]; cells: (row: T) => ReactNode[];
}) {
  const [page, setPage] = useState(0);
  const size = 12, count = Math.ceil(rows.length / size);
  const start = Math.min(page, Math.max(0, count - 1)) * size;
  return (
    <div className="space-y-2">
      <div key={start} className="overflow-auto sm:max-h-64">
        <table className="w-full text-[11px] sm:text-right sm:whitespace-nowrap max-sm:block" aria-label={title}>
          <thead className="sticky top-0 bg-panel2 text-muted max-sm:sr-only">
            <tr>{headers.map((s) => <th key={s} className="font-medium py-1.5 px-2 first:text-left">{s}</th>)}</tr>
          </thead>
          <tbody className="max-sm:block">
            {rows.slice(start, start + size).map((row, i) => (
              <tr key={start + i} className="border-b border-line hover:bg-panel2/50 max-sm:grid max-sm:grid-cols-2 max-sm:gap-1 max-sm:py-2">
                {cells(row).map((cell, j) => <td key={j} className="px-2 sm:py-2 first:text-left max-sm:min-w-0">
                  <div aria-hidden className="sm:hidden text-muted text-[10px]">{headers[j]}</div>
                  {cell}
                </td>)}
              </tr>
            ))}
          </tbody>
        </table>
        {!rows.length && <div className="py-4 px-2 text-muted">暂无{title}记录</div>}
      </div>
      {count > 1 && <div className="flex items-center justify-end gap-2 text-[11px] text-muted">
        <Button size="xs" variant="outline" disabled={page <= 0} onClick={() => setPage(page - 1)}>上一页</Button>
        <span>{page + 1} / {count} · {rows.length} 条</span>
        <Button size="xs" variant="outline" disabled={page + 1 >= count} onClick={() => setPage(page + 1)}>下一页</Button>
      </div>}
    </div>
  );
}

function tradeClock(seconds: number, signal?: number, fill?: number) {
  const stamp = (ms: number) => fmtTaipeiDate(ms / 1000) + " " + fmtTaipeiTime(ms / 1000, true) + "." + String(ms % 1000).padStart(3, "0");
  return <span className="inline-block sm:min-w-17 whitespace-normal tabular-nums">
    {signal && <span className="block text-muted">信号 {stamp(signal)}</span>}
    {fill ? "模拟成交 " + stamp(fill) : fmtTaipeiFull(seconds)}
  </span>;
}

export function EventTradeTimes({ trades }: { trades?: BtTrade[] }) {
  if (!trades?.some(row => row.entryTimeMs || row.exitTimeMs)) return null;
  return <details className="text-[11px]">
    <summary className="text-accent cursor-pointer mb-1">信号与模拟成交 · UTC+8</summary>
    <PageTable title="信号与模拟成交" rows={trades} headers={["方向", "开仓", "平仓", "平仓依据"]}
      cells={r => [sideLabelZh(r.side), tradeClock(r.entryTime, r.entrySignalTimeMs, r.entryTimeMs),
        tradeClock(r.exitTime, r.exitSignalTimeMs, r.exitTimeMs), <span className="whitespace-normal">{formatBtExitReason(r)}</span>]} />
  </details>;
}

function Ledger({ result }: { result: PortfolioResult }) {
  const [tab, setTab] = useState<Tab>("contributions");
  const showFloating = result.unclosedPositions > 0;
  const instrument = (r: { symbol: string; strategyId?: string }) =>
    result.strategyIds?.length && r.strategyId ? r.symbol + " · " + r.strategyId : r.symbol;
  return (
    <section className="space-y-2">
      <nav className="flex gap-x-2 gap-y-1 flex-wrap text-[11px] border-b border-line2" aria-label="组合明细">
        {(Object.keys(tabNames) as Tab[]).map((name) =>
          <button type="button" key={name} aria-pressed={tab === name} onClick={() => setTab(name)} className={cn(
            "py-1.5 border-b-2 font-medium cursor-pointer hover:text-accent",
            tab === name ? "border-accent text-accent" : "border-transparent text-muted",
          )}>{tabNames[name]}</button>)}
      </nav>
      {tab === "contributions" && <PageTable key={tab} title={tabNames[tab]} rows={result.contributions ?? []}
        headers={["标的", "盈亏", ...(showFloating ? ["其中未实现"] : []), "手续费", "峰值名义金额", "开仓", "平仓", "跳过"]}
        cells={(r) => [instrument(r), <span className={sign(r.pnlUsdt)}>{fmtUsdt(r.pnlUsdt)}</span>,
          ...(showFloating ? [fmtUsdt(r.unrealizedUsdt ?? 0)] : []), money(r.feesUsdt), money(r.peakNotionalUsdt),
          r.entries, r.tradeCount, r.skipped]} />}
      {tab === "allocations" && <PageTable key={tab} title={tabNames[tab]} rows={result.allocations ?? []}
        headers={["时间", "标的", "方向", "申请金额", "实际分配", "说明"]}
        cells={(r) => [fmtTaipeiFull(r.time), instrument(r), (r.kind === "add" ? "加仓 · " : "") + sideLabelZh(r.side), money(r.requestedUsdt), money(r.allocatedUsdt),
          <span className={cn("whitespace-normal", r.allocatedUsdt === 0 && "text-warn")}>{r.reason || (r.allocatedUsdt > 0 ? "已分配" : "未分配")}</span>]} />}
      {tab === "trades" && <PageTable key={tab} title={tabNames[tab]} rows={result.trades ?? []}
        headers={["标的", "开仓", "平仓", "名义金额", "盈亏", "手续费", "开仓依据", "平仓依据"]}
        cells={(r) => [instrument(r) + " · " + sideLabelZh(r.side), tradeClock(r.entryTime, r.entrySignalTimeMs, r.entryTimeMs),
          tradeClock(r.exitTime, r.exitSignalTimeMs, r.exitTimeMs), money(tradeNotional(r)),
          <span className={sign(r.pnlUsdt)}>{fmtUsdt(r.pnlUsdt)}</span>, money(r.feesUsdt),
          <span className="whitespace-normal">{formatBtEntryReason(r)}</span>, <span className="whitespace-normal">{formatBtExitReason(r)}</span>]} />}
      {tab === "membership" && <>
        <div className="flex flex-wrap gap-2 justify-between items-center text-[11px]">
          <span className="text-muted">按成分变化列出 · {result.membership?.length ?? 0} 条 · 缺失 {result.unknownBars} 根</span>
          <Button size="xs" variant="outline" disabled={!result.membership?.length}
            onClick={() => download("membership-" + result.endTime, result.membership)}>导出成分快照</Button>
        </div>
        <PageTable key={tab} title={tabNames[tab]} rows={result.membership ?? []}
          headers={["生效收盘", "可开仓", "成分", "仅跟踪"]}
          cells={(r) => [fmtTaipeiFull(r.at), r.unknown ? "—" : r.symbols?.length ?? 0,
            <div className="sm:min-w-36 sm:max-w-80 whitespace-normal">
              {r.unknown ? <span className="text-warn">成分缺失，暂停开仓</span> : r.symbols?.join("、") || "空池"}
            </div>, <div className="max-w-44 whitespace-normal">{r.excluded?.join("、") || "—"}</div>]} />
      </>}
    </section>
  );
}

export function PortfolioReport({ result }: { result: PortfolioResult }) {
  const { metrics } = result;
  const allocation = result.portfolio?.allocation;
  const values = [
    ["期末权益", money(result.finalEquity)],
    ["总收益", fmtPct(metrics.totalReturnPct), sign(metrics.totalReturnPct)],
    ["组合盈亏", fmtUsdt(metrics.totalPnlUsdt), sign(metrics.totalPnlUsdt)],
    ["最大回撤", metrics.maxDrawdownPct.toFixed(2) + "%"],
    ["手续费", money(result.totalFeesUsdt)],
    ["峰值持仓", result.peakPositions + " 个"],
    ["平仓笔数", metrics.tradeCount + " 笔"],
    ["胜率", metrics.winRatePct.toFixed(2) + "%"],
  ];
  return (
    <section className="space-y-3 tabular-nums text-[11px] min-w-0" aria-label="组合回测结果">
      <div className="flex items-center gap-2 flex-wrap">
        <h3 className="font-semibold text-primary text-xs">组合回测结果</h3>
        <span className="text-muted">
          {membershipNames[result.membershipMode]} · {allocation && allocationNames[allocation] + " · "}
          {result.symbols.length} 个标的 · {result.bars} 根 · USDT
        </span>
        <Button size="xs" variant="outline" className="ml-auto" onClick={() => download("portfolio-" + result.endTime, result)}>
          <Download size={12} /> 导出结果
        </Button>
      </div>
      <dl className="grid grid-cols-2 sm:grid-cols-4 gap-px border border-line2 bg-line2">
        {values.map(([label, value, color]) => (
          <div key={label} className="p-2.5 space-y-1 bg-panel2">
            <dt className="text-muted">{label}</dt>
            <dd className={cn("text-sm font-semibold text-primary", color)}>{value}</dd>
          </div>
        ))}
      </dl>
      <div className="flex items-center gap-x-3 gap-y-1 flex-wrap text-muted">
        <span>期初 {money(result.initialCapital)}</span><span>持仓 K 线占比 {metrics.exposurePct.toFixed(2)}%</span>
        {result.strategyIds && <span>{result.strategyIds.length} 个策略共用资金</span>}
        <ExecutionSummary result={result} />
        <span className={result.unknownBars ? "text-warn" : ""}>成分缺失 {result.unknownBars} 根</span>
        {result.unclosedPositions > 0 ? <span className="text-warn">期末仍有 {result.unclosedPositions} 个未平仓位，按最近收盘估值，盈亏含未实现部分</span>
          : result.openAtEnd && <span className="text-warn">期末持仓已按收盘价结算</span>}
      </div>
      {!!result.warnings?.length && <div className="text-warn max-h-20 overflow-auto space-y-1 px-2.5 py-2 bg-warn/5" role="status">
        {result.warnings.map((warning, i) => <p key={i}>{warning}</p>)}
      </div>}
      <EquityCurve result={result} />
      <WorkflowTrace report={result} />
      <Ledger result={result} />
    </section>
  );
}
