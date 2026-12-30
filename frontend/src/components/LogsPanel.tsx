import { useMemo, useState } from "react";
import { Download, ScrollText } from "lucide-react";
import { fmtPrice, fmtSymbol, fmtTaipeiFull, fmtTime } from "../lib/format";
import { TradeLedger } from "./TradeLedger";
import { LogStats } from "./LogStats";
import { StrategyFilter } from "./StrategyFilter";
import { useStore } from "../lib/store";
import { Badge } from "./ui/badge";
import { Card, CardHeader, CardTitle } from "./ui/card";
import { Input } from "./ui/input";
import { Segmented } from "./ui/segmented";
import { Tooltip } from "./ui/tooltip";
import { cn } from "../lib/utils";
import { formatReasonCodeZh, tradeNotional } from "../lib/tradeFormat";
import { measuredRange, METRIC_LABELS, rangeLabel, strategyKey } from "../lib/tradeMetrics";
import type { TradeRecord } from "../lib/types";

type Tab = "trades" | "audit" | "signals" | "orders" | "stats";

const ORDER_STATUS_CN: Record<string, string> = {
  FILLED: "已成交",
  PARTIALLY_FILLED: "部分成交",
  NEW: "未成交",
  CANCELED: "已撤销",
  REJECTED: "已拒绝",
  EXPIRED: "已过期"
};

function orderStatusLabel(status: string): string {
  const cnLabel = ORDER_STATUS_CN[status];
  return cnLabel ? `${cnLabel} ${status}` : status;
}

const AUDIT_KIND_META: Record<string, { label: string; tone: "up" | "down" | "warn" | "accent" | "muted" }> = {
  ACTIVATED: { label: "异动激活", tone: "accent" },
  ARMED: { label: "观察待确认", tone: "warn" },
  STRATEGY_WARNING: { label: "策略数据提示", tone: "warn" },
  ENTRY_FILLED: { label: "开仓成交", tone: "up" },
  ENTRY_REJECTED: { label: "入场拦截", tone: "down" },
  REVERSE: { label: "多空反手", tone: "accent" },
  SCALE_OUT: { label: "分批止盈", tone: "up" },
  EXIT_FILLED: { label: "平仓成交", tone: "muted" },
  EXIT_FAILED: { label: "平仓失败", tone: "down" },
  RECONCILE: { label: "对账清理", tone: "warn" },
  HALT: { label: "风控熔断", tone: "down" },
};

function exportTradesCsv(rows: TradeRecord[]) {
  const header = [
    "ID", "Symbol", "Side", "Strategy", "Version", "Qty", "NotionalUSDT",
    "EntryTime", "EntryPrice", "ExitTime", "ExitPrice", "HoldSec",
    "GrossPnL", "Fees", "NetPnL", "PnLPct", "MFEPct", "MAEPct",
    "EntryReason", "ExitReason", "Mode", "ExcursionSource"
  ];
  const esc = (v: unknown) => `"${String(v ?? "").replace(/"/g, '""')}"`;
  const lines = [header.join(",")];
  for (const t of rows) {
    const notional = tradeNotional(t);
    const hasRange = measuredRange(t) || t.excursionSource === "endpoints";
    const entryReason = t.entryReason ? formatReasonCodeZh(t.entryReason, t.side) : "";
    const exitReason = formatReasonCodeZh(t.exitReason, t.side);
    lines.push([
      t.id, t.symbol, t.side, t.strategyName || t.strategyId || "", t.strategyVersion || "",
      t.qty, notional > 0 ? notional.toFixed(2) : "",
      t.entryTs, t.entryPrice, t.exitTs, t.exitPrice, t.holdSec,
      t.grossPnlUsdt.toFixed(4), t.feesUsdt.toFixed(4), t.netPnlUsdt.toFixed(4),
      t.pnlPct.toFixed(2), hasRange ? t.mfePct.toFixed(2) : "", hasRange ? t.maePct.toFixed(2) : "",
      entryReason, exitReason, t.mode, rangeLabel(t)
    ].map(esc).join(","));
  }
  const blob = new Blob(["\uFEFF" + lines.join("\n")], { type: "text/csv;charset=utf-8" });
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = `trades-review-${new Date().toISOString().slice(0, 10)}.csv`;
  a.click();
  URL.revokeObjectURL(url);
}

export default function LogsPanel({ embedded = false }: { embedded?: boolean } = {}) {
  const trades = useStore((s) => s.trades);
  const audits = useStore((s) => s.audits);
  const signals = useStore((s) => s.signals);
  const orders = useStore((s) => s.orders);
  const select = useStore((s) => s.select);
  const [tab, setTab] = useState<Tab>("trades");
  const [filter, setFilter] = useState("");
  const [strategies, setStrategies] = useState<string[]>([]);
  const [expandedAuditId, setExpandedAuditId] = useState<number | null>(null);

  const q = filter.trim().toUpperCase();

  const matchingTrades = useMemo(() => {
    if (!q) return trades;
    return trades.filter((t) =>
      t.symbol.includes(q) ||
      t.side.includes(q) ||
      (t.strategyName ?? "").toUpperCase().includes(q) ||
      (t.strategyId ?? "").toUpperCase().includes(q) ||
      (t.entryReason ?? "").toUpperCase().includes(q) ||
      (t.exitReason ?? "").toUpperCase().includes(q) ||
      formatReasonCodeZh(t.exitReason, t.side).toUpperCase().includes(q)
    );
  }, [trades, q]);

  const fTrades = useMemo(() => strategies.length
    ? matchingTrades.filter(t => strategies.includes(strategyKey(t))) : matchingTrades, [matchingTrades, strategies]);

  const fAudits = useMemo(() => {
    if (!q) return audits;
    return audits.filter((a) =>
      a.symbol.includes(q) ||
      a.kind.toUpperCase().includes(q) ||
      a.reason.toUpperCase().includes(q) ||
      (a.detail ?? "").toUpperCase().includes(q)
    );
  }, [audits, q]);

  const fSignals = useMemo(() => {
    if (!q) return signals;
    return signals.filter((s) => s.symbol.includes(q) || s.type.toUpperCase().includes(q) || s.reason.toUpperCase().includes(q));
  }, [signals, q]);

  const fOrders = useMemo(() => {
    if (!q) return orders;
    return orders.filter((o) =>
      o.symbol.includes(q) || o.status.toUpperCase().includes(q) || (o.reason ?? "").toUpperCase().includes(q) || (o.error ?? "").toUpperCase().includes(q)
    );
  }, [orders, q]);

  return (
    <Card className={embedded ? "flex h-full flex-col min-h-0 border-0 bg-transparent" : "flex h-full flex-col min-h-0"}>
      <CardHeader className="flex-wrap gap-x-3 gap-y-1 px-2">
        {!embedded && <div className="flex items-center gap-2"><ScrollText className="size-4 text-accent" /><CardTitle>交易复盘与决策留痕</CardTitle></div>}
        <div className="min-w-0 overflow-x-auto">
          <Segmented
            variant="subtle"
            ariaLabel="复盘与日志页签"
            value={tab}
            onChange={setTab}
            options={[
              { value: "trades", label: `复盘台账 (${fTrades.length})` },
              { value: "audit", label: `决策留痕 (${fAudits.length})` },
              { value: "signals", label: `信号 (${fSignals.length})` },
              { value: "orders", label: `订单 (${fOrders.length})` },
              { value: "stats", label: "统计" }
            ]}
          />
        </div>
        <div className="flex items-center gap-2 ml-auto min-w-0">
          {tab === "trades" && trades.length > 0 && (
            <StrategyFilter trades={trades} selected={strategies} onChange={setStrategies} />
          )}
          <Input
            className="w-40 min-w-0 text-[11px]"
            aria-label="搜索复盘与日志"
            placeholder="按币种/策略/原因过滤"
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
          />
          {tab === "trades" && trades.length > 0 ? (
            <button
              type="button"
              disabled={!fTrades.length}
              onClick={() => exportTradesCsv(fTrades)}
              title="导出复盘台账 CSV"
              className="flex shrink-0 h-7 items-center gap-1 border border-line2 px-2 text-[10px] font-semibold text-muted hover:text-body hover:bg-panel2 cursor-pointer disabled:opacity-50 disabled:cursor-default"
            >
              <Download className="w-3 h-3" /> 导出 CSV
            </button>
          ) : null}
        </div>
      </CardHeader>

      <div className={cn("overflow-auto flex-1 min-h-0", tab !== "trades" && tab !== "stats" && "px-2 py-1.5 space-y-1")}>
        {tab === "trades" ? (
          fTrades.length ? <TradeLedger trades={fTrades} /> : <Empty text={filter || strategies.length ? "没有符合筛选条件的平仓记录" : "暂无平仓记录，平仓后可在此查看交易详情和买卖点"} />
        ) : tab === "audit" ? (
          fAudits.length === 0 ? (
            <Empty text={filter ? "过滤条件下暂无决策留痕" : "暂无决策留痕 — 异动激活、观察确认、入场成交、风控拦截、反手与平仓均在此完整留痕"} />
          ) : (
            fAudits.map((a) => {
              const meta = AUDIT_KIND_META[a.kind] ?? { label: a.kind, tone: "muted" as const };
              const hasMetrics = a.metrics && Object.keys(a.metrics).length > 0;
              const open = expandedAuditId === a.id;
              return (
                <div key={a.id} className="border-b border-line">
                  <div
                    onClick={() => hasMetrics && setExpandedAuditId(open ? null : a.id)}
                    className={cn(
                      "flex flex-wrap items-center gap-2 text-[11px] px-2 py-1 hover:bg-panel2",
                      hasMetrics && "cursor-pointer",
                      a.kind === "ENTRY_REJECTED" || a.kind === "EXIT_FAILED" || a.kind === "HALT" ? "bg-danger/6" : ""
                    )}
                  >
                    <Tooltip placement="bottom" label={fmtTaipeiFull(Date.parse(a.ts) / 1000)}>
                      <span className="text-faint tabular-nums shrink-0">{fmtTime(a.ts)}</span>
                    </Tooltip>
                    <Badge tone={meta.tone} className="shrink-0">{meta.label}</Badge>
                    {a.symbol && a.symbol !== "SYSTEM" ? (
                      <button
                        type="button"
                        onClick={(e) => { e.stopPropagation(); select(a.symbol); }}
                        className="font-semibold text-accent-hover hover:underline cursor-pointer shrink-0"
                      >
                        {fmtSymbol(a.symbol)}
                      </button>
                    ) : <span className="font-semibold text-faint shrink-0">SYSTEM</span>}
                    {a.side ? (
                      <Badge tone={a.side === "SHORT" ? "down" : "up"} className="shrink-0">{a.side}</Badge>
                    ) : null}
                    {a.price ? <span className="tabular-nums text-body shrink-0">@{fmtPrice(a.price)}</span> : null}
                    <span className="text-body">{a.reason}</span>
                    {a.detail ? <span className="text-muted">— {a.detail}</span> : null}
                    {hasMetrics ? (
                      <span className="ml-auto text-[10px] text-accent shrink-0">{open ? "收起指标" : "指标快照"}</span>
                    ) : null}
                  </div>
                  {open && hasMetrics ? (
                    <div className="px-4 py-1.5 bg-panel/70">
                      <MetricsSnapshot title="触发时刻指标快照" metrics={a.metrics} />
                    </div>
                  ) : null}
                </div>
              );
            })
          )
        ) : tab === "stats" ? (
          <LogStats trades={matchingTrades} signals={fSignals} orders={fOrders} />
        ) : tab === "signals" ? (
          fSignals.length === 0 ? (
            <Empty text={filter ? "过滤条件下暂无信号" : "暂无信号 — 策略命中信号会实时出现在这里"} />
          ) : (
            fSignals.map((s, i) => (
              <div key={s.id + "|" + s.ts + "|" + i} className="flex items-start gap-2 text-[11px] px-2 py-1 hover:bg-panel2">
                <Tooltip placement="bottom" label={fmtTaipeiFull(Date.parse(s.ts) / 1000)}>
                  <span className="text-faint tabular-nums shrink-0">{fmtTime(s.ts)}</span>
                </Tooltip>
                <button onClick={() => select(s.symbol)} className="font-semibold text-accent-hover hover:underline cursor-pointer shrink-0">
                  {fmtSymbol(s.symbol)}
                </button>
                <Badge tone={s.side === "SHORT" ? "down" : "up"} className="shrink-0">{s.type}</Badge>
                <span className="text-muted tabular-nums shrink-0">@{fmtPrice(s.price)} 量比 {s.volumeRatio.toFixed(2)}x</span>
                <span className="text-muted truncate">{s.reason}</span>
              </div>
            ))
          )
        ) : fOrders.length === 0 ? (
          <Empty text={filter ? "过滤条件下暂无订单" : "暂无订单 — 信号成交、止盈/止损与手动平仓都会记录在这里"} />
        ) : (
          fOrders.map((o, i) => (
            <div
              key={o.id + "|" + o.ts + "|" + i}
              className={cn(
                "flex items-start gap-2 text-[11px] px-2 py-1 hover:bg-panel2",
                o.status === "REJECTED" || o.error ? "bg-danger/8" : ""
              )}
            >
              <Tooltip placement="bottom" label={fmtTaipeiFull(Date.parse(o.ts) / 1000)}>
                <span className="text-faint tabular-nums shrink-0">{fmtTime(o.ts)}</span>
              </Tooltip>
              <button onClick={() => select(o.symbol)} className="font-semibold text-accent-hover hover:underline cursor-pointer shrink-0">
                {o.universe ? o.universe + " · " : ""}{fmtSymbol(o.symbol)}
              </button>
              <Badge tone={o.side === "SELL" ? "down" : "up"} className="shrink-0">{o.side === "SELL" ? "卖出" : "买入"}</Badge>
              <span className="text-body tabular-nums shrink-0">
                {o.filledQty > 0
                  ? o.filledQty.toLocaleString("en-US", { maximumFractionDigits: 4 }) + " @ " + fmtPrice(o.filledPrice)
                  : "委托 @ " + fmtPrice(o.price)}
              </span>
              <Badge tone={o.status === "FILLED" ? "muted" : "warn"} className="shrink-0">
                {orderStatusLabel(o.status)}{o.mode === "live" ? " · 实盘" : o.mode === "paper" ? " · 本地模拟" : o.mode === "demo" ? " · 官方模拟" : ""}
              </Badge>
              {o.reason ? <span className="text-muted truncate">{o.reason}</span> : null}
              {o.error ? <span className="text-danger truncate">{o.error}</span> : null}
            </div>
          ))
        )}
      </div>
    </Card>
  );
}

function MetricsSnapshot({ title, metrics }: { title: string; metrics?: Record<string, number> }) {
  const entries = METRIC_LABELS.filter(([k]) => metrics && metrics[k] !== undefined && isFinite(metrics[k]));
  return (
    <div className="border border-line2 bg-input/50 px-2.5 py-1.5">
      <div className="text-[9px] font-bold uppercase tracking-wider text-faint mb-1">{title}</div>
      {entries.length === 0 ? (
        <div className="text-[10px] text-faint">无指标快照</div>
      ) : (
        <div className="flex flex-wrap gap-x-3 gap-y-0.5 tabular-nums text-[10px]">
          {entries.map(([k, label, fmt]) => (
            <span key={k} className="text-muted">
              {label} <b className="text-body font-medium">{fmt(metrics![k])}</b>
            </span>
          ))}
        </div>
      )}
    </div>
  );
}

function Empty({ text }: { text: string }) {
  return <div className="px-3 py-3 text-center text-[11px] text-faint">{text}</div>;
}
