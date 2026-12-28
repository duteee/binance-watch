import { useMemo, useState } from "react";
import { ChevronDown, ChevronRight, Download, ScrollText } from "lucide-react";
import { fmtPct, fmtPrice, fmtSymbol, fmtTaipeiDate, fmtTaipeiFull, fmtTime, fmtUsdt } from "../lib/format";
import { useStore } from "../lib/store";
import { Badge } from "./ui/badge";
import { Card, CardHeader, CardTitle } from "./ui/card";
import { Input } from "./ui/input";
import { Segmented } from "./ui/segmented";
import { Tooltip } from "./ui/tooltip";
import { cn } from "../lib/utils";
import { fmtNotionalUsdt, formatReasonCodeZh, sideLabelZh, tradeNotional } from "../lib/tradeFormat";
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

const METRIC_LABELS: [string, string, (v: number) => string][] = [
  ["close", "收盘价", fmtPrice],
  ["ma5", "MA5", fmtPrice],
  ["ma10", "MA10", fmtPrice],
  ["ma20", "MA20", fmtPrice],
  ["rsi14", "RSI14", (v) => v.toFixed(1)],
  ["atr14", "ATR14", fmtPrice],
  ["change1mPct", "1m涨跌", fmtPct],
  ["change5mPct", "5m涨跌", fmtPct],
  ["volatilityPct", "波动率", (v) => v.toFixed(2) + "%"],
  ["barVol12Pct", "12根振幅", (v) => v.toFixed(2) + "%"],
  ["volumeRatio", "量比", (v) => v.toFixed(2) + "x"],
  ["spreadPct", "价差", (v) => v.toFixed(3) + "%"],
];

function fmtHoldSec(sec: number): string {
  if (sec < 60) return `${sec}s`;
  const m = Math.floor(sec / 60);
  const s = sec % 60;
  if (m < 60) return `${m}m${s > 0 ? s + "s" : ""}`;
  const h = Math.floor(m / 60);
  return `${h}h${String(m % 60).padStart(2, "0")}m`;
}

function exportTradesCsv(rows: TradeRecord[]) {
  const header = [
    "ID", "Symbol", "Side", "Strategy", "Version", "Qty", "NotionalUSDT",
    "EntryTime", "EntryPrice", "ExitTime", "ExitPrice", "HoldSec",
    "GrossPnL", "Fees", "NetPnL", "PnLPct", "MFEPct", "MAEPct",
    "EntryReason", "ExitReason", "Mode"
  ];
  const esc = (v: unknown) => `"${String(v ?? "").replace(/"/g, '""')}"`;
  const lines = [header.join(",")];
  for (const t of rows) {
    const notional = tradeNotional(t);
    const entryReason = t.entryReason ? formatReasonCodeZh(t.entryReason, t.side) : "";
    const exitReason = formatReasonCodeZh(t.exitReason, t.side);
    lines.push([
      t.id, t.symbol, t.side, t.strategyName || t.strategyId || "", t.strategyVersion || "",
      t.qty, notional > 0 ? notional.toFixed(2) : "",
      t.entryTs, t.entryPrice, t.exitTs, t.exitPrice, t.holdSec,
      t.grossPnlUsdt.toFixed(4), t.feesUsdt.toFixed(4), t.netPnlUsdt.toFixed(4),
      t.pnlPct.toFixed(2), t.mfePct.toFixed(2), t.maePct.toFixed(2),
      entryReason, exitReason, t.mode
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
  const [expandedTradeId, setExpandedTradeId] = useState<number | null>(null);
  const [expandedAuditId, setExpandedAuditId] = useState<number | null>(null);

  const q = filter.trim().toUpperCase();

  const fTrades = useMemo(() => {
    if (!q) return trades;
    return trades.filter((t) =>
      t.symbol.includes(q) ||
      t.side.includes(q) ||
      (t.strategyName ?? "").toUpperCase().includes(q) ||
      (t.entryReason ?? "").toUpperCase().includes(q) ||
      (t.exitReason ?? "").toUpperCase().includes(q) ||
      formatReasonCodeZh(t.exitReason, t.side).toUpperCase().includes(q)
    );
  }, [trades, q]);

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

  const reviewStats = useMemo(() => {
    let wins = 0, grossWin = 0, grossLoss = 0, netTotal = 0, holdSum = 0, mfeSum = 0, maeSum = 0;
    for (const t of fTrades) {
      netTotal += t.netPnlUsdt;
      holdSum += t.holdSec;
      mfeSum += t.mfePct;
      maeSum += t.maePct;
      if (t.netPnlUsdt > 0) {
        wins++;
        grossWin += t.netPnlUsdt;
      } else if (t.netPnlUsdt < 0) {
        grossLoss += -t.netPnlUsdt;
      }
    }
    const n = fTrades.length;
    return {
      count: n,
      winRate: n > 0 ? (wins / n) * 100 : 0,
      netTotal,
      pf: grossLoss > 0 ? grossWin / grossLoss : grossWin > 0 ? Infinity : 0,
      avgHoldSec: n > 0 ? Math.round(holdSum / n) : 0,
      avgMfe: n > 0 ? mfeSum / n : 0,
      avgMae: n > 0 ? maeSum / n : 0,
    };
  }, [fTrades]);

  const stats = useMemo(() => {
    const todayKey = fmtTaipeiDate(Date.now() / 1000);
    const todaySignals = signals.filter((s) => {
      const t = Date.parse(s.ts) / 1000;
      return isFinite(t) && fmtTaipeiDate(t) === todayKey;
    }).length;
    const filled = orders.filter((o) => o.status === "FILLED").length;
    const rejected = orders.filter((o) => o.status === "REJECTED").length;
    const liveOrders = orders.filter((o) => o.mode === "live").length;
    const byType = new Map<string, { count: number; long: number; short: number }>();
    const bySymbol = new Map<string, number>();
    for (const s of signals) {
      const cur = byType.get(s.type) ?? { count: 0, long: 0, short: 0 };
      cur.count++;
      if (s.side === "SHORT") cur.short++; else cur.long++;
      byType.set(s.type, cur);
      bySymbol.set(s.symbol, (bySymbol.get(s.symbol) ?? 0) + 1);
    }
    return {
      todaySignals,
      filled,
      rejected,
      liveOrders,
      fillRate: orders.length > 0 ? (filled / orders.length) * 100 : 0,
      byType: [...byType.entries()].sort((a, b) => b[1].count - a[1].count),
      topSymbols: [...bySymbol.entries()].sort((a, b) => b[1] - a[1]).slice(0, 6)
    };
  }, [signals, orders]);

  return (
    <Card className={embedded ? "flex h-full flex-col min-h-0 border-0 bg-transparent" : "flex h-full flex-col min-h-0"}>
      <CardHeader className={embedded ? "flex-wrap gap-x-2 gap-y-1" : undefined}>
        <div className="flex items-center gap-2">
          {embedded ? null : (<><ScrollText className="w-4 h-4 text-accent" /><CardTitle>交易复盘与决策留痕</CardTitle></>)}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Input
            className="w-36 text-[11px]"
            placeholder="按币种/策略/原因过滤"
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
          />
          {tab === "trades" && fTrades.length > 0 ? (
            <button
              type="button"
              onClick={() => exportTradesCsv(fTrades)}
              title="导出复盘台账 CSV"
              className="flex h-6 items-center gap-1 border border-line2 px-2 text-[10px] font-semibold text-muted hover:text-body hover:bg-panel2 cursor-pointer"
            >
              <Download className="w-3 h-3" /> 导出 CSV
            </button>
          ) : null}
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
      </CardHeader>

      <div className="overflow-auto flex-1 min-h-0 px-2 py-1.5 space-y-1">
        {tab === "trades" ? (
          <>
            {fTrades.length > 0 ? (
              <div className="flex flex-wrap gap-2 pb-1.5 mb-1 border-b border-line">
                <StatCard label="已平仓" value={String(reviewStats.count)} />
                <StatCard label="胜率" value={reviewStats.winRate.toFixed(1) + "%"} valueClass={reviewStats.winRate >= 50 ? "text-up" : "text-down"} />
                <StatCard
                  label="净盈亏"
                  value={fmtUsdt(reviewStats.netTotal) + "U"}
                  valueClass={reviewStats.netTotal >= 0 ? "text-up" : "text-down"}
                />
                <StatCard
                  label="盈利因子"
                  value={reviewStats.pf === Infinity ? "∞" : reviewStats.pf.toFixed(2)}
                />
                <StatCard label="均持仓" value={fmtHoldSec(reviewStats.avgHoldSec)} />
                <StatCard
                  label="均MFE / MAE"
                  value={`${fmtPct(reviewStats.avgMfe)} / ${fmtPct(reviewStats.avgMae)}`}
                />
              </div>
            ) : null}
            {fTrades.length === 0 ? (
              <Empty text={filter ? "过滤条件下暂无平仓复盘记录" : "暂无已平仓复盘记录 — 每笔开平仓完成后会自动记录入场/出场价、MFE/MAE、净盈亏与指标快照"} />
            ) : (
              fTrades.map((t) => {
                const open = expandedTradeId === t.id;
                const win = t.netPnlUsdt >= 0;
                const notional = tradeNotional(t);
                const sideZh = sideLabelZh(t.side);
                const entryDesc = t.entryReason ? formatReasonCodeZh(t.entryReason, t.side) : `策略信号开${sideZh}`;
                const exitDesc = formatReasonCodeZh(t.exitReason, t.side);
                return (
                  <div key={t.id} className="border border-line bg-input/40">
                    <div
                      onClick={() => setExpandedTradeId(open ? null : t.id)}
                      className="flex flex-wrap items-center gap-2 text-[11px] px-2 py-1.5 hover:bg-panel2 cursor-pointer"
                    >
                      {open ? <ChevronDown className="w-3.5 h-3.5 text-faint shrink-0" /> : <ChevronRight className="w-3.5 h-3.5 text-faint shrink-0" />}
                      <Tooltip placement="bottom" label={fmtTaipeiFull(Date.parse(t.exitTs) / 1000)}>
                        <span className="text-faint tabular-nums shrink-0">{fmtTime(t.exitTs)}</span>
                      </Tooltip>
                      <button
                        type="button"
                        onClick={(e) => { e.stopPropagation(); select(t.symbol); }}
                        className="font-bold text-accent-hover hover:underline cursor-pointer shrink-0"
                      >
                        {fmtSymbol(t.symbol)}
                      </button>
                      <Badge tone={t.side === "SHORT" ? "down" : "up"} className="shrink-0">{t.side === "SHORT" ? "空" : "多"}</Badge>
                      {t.strategyName ? (
                        <span className="text-[10px] px-1 border border-line2 text-muted shrink-0">{t.strategyName}</span>
                      ) : null}
                      <span className="tabular-nums text-body shrink-0">
                        {fmtPrice(t.entryPrice)} → {fmtPrice(t.exitPrice)}
                      </span>
                      <span className="text-[10px] px-1 border border-line text-body tabular-nums shrink-0" title={`开仓数量 ${t.qty}`}>
                        开仓 {fmtNotionalUsdt(notional)}
                      </span>
                      <span className="text-[10px] text-faint tabular-nums shrink-0">持 {fmtHoldSec(t.holdSec)}</span>
                      <span className="text-[10px] text-muted tabular-nums shrink-0" title="持仓期间最大有利/不利波动">
                        MFE <span className="text-up">{fmtPct(t.mfePct)}</span> / MAE <span className="text-down">{fmtPct(t.maePct)}</span>
                      </span>
                      <Tooltip placement="bottom" label={`开${sideZh}原因：${entryDesc} | 平${sideZh}原因：${exitDesc}`}>
                        <span className="text-[10px] text-muted max-w-[260px] truncate">
                          平{sideZh}：<span className="text-body">{exitDesc}</span>
                        </span>
                      </Tooltip>
                      <span className={cn("ml-auto font-bold tabular-nums shrink-0", win ? "text-up" : "text-down")}>
                        {fmtUsdt(t.netPnlUsdt)}U ({fmtPct(t.pnlPct)})
                      </span>
                    </div>
                    {open ? (
                      <div className="border-t border-line px-3 py-2 bg-panel/80 text-[10px] space-y-2">
                        <div className="flex flex-wrap gap-x-4 gap-y-1 text-muted">
                          <span>入场：<b className="text-body">{fmtTaipeiFull(Date.parse(t.entryTs) / 1000)}</b>（开{sideZh}原因：{entryDesc}）</span>
                          <span>平仓：<b className="text-body">{fmtTaipeiFull(Date.parse(t.exitTs) / 1000)}</b>（平{sideZh}原因：{exitDesc}）</span>
                        </div>
                        <div className="flex flex-wrap gap-x-4 gap-y-1 text-muted tabular-nums">
                          <span>开仓金额：<b className="text-body">{fmtNotionalUsdt(notional)}</b></span>
                          <span>数量：<b className="text-body">{t.qty}</b></span>
                          <span>毛盈亏：<b className="text-body">{fmtUsdt(t.grossPnlUsdt)}U</b></span>
                          <span>双边手续费：<b className="text-body">{t.feesUsdt.toFixed(3)}U</b></span>
                          <span>净盈亏：<b className={win ? "text-up" : "text-down"}>{fmtUsdt(t.netPnlUsdt)}U</b></span>
                        </div>
                        <div className="grid grid-cols-1 md:grid-cols-2 gap-2">
                          <MetricsSnapshot title="入场瞬间指标快照" metrics={t.entryMetrics} />
                          <MetricsSnapshot title="平仓瞬间指标快照" metrics={t.exitMetrics} />
                        </div>
                      </div>
                    ) : null}
                  </div>
                );
              })
            )}
          </>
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
          <div className="space-y-2.5 px-1 py-1">
            <div className="flex flex-wrap gap-2">
              <StatCard label="信号（已加载）" value={String(signals.length)} sub={"今日 " + stats.todaySignals} />
              <StatCard label="订单（已加载）" value={String(orders.length)} sub={"实盘 " + stats.liveOrders} />
              <StatCard label="已成交" value={String(stats.filled)} sub={"成交率 " + stats.fillRate.toFixed(1) + "%"} />
              <StatCard label="已拒绝" value={String(stats.rejected)} sub="见决策留痕 / 订单页" valueClass={stats.rejected > 0 ? "text-danger" : undefined} />
            </div>
            <div className="flex flex-wrap gap-4">
              <div className="min-w-[220px] flex-1">
                <div className="text-[11px] font-semibold text-muted mb-1">信号类型分布（多/空）</div>
                {stats.byType.length === 0 ? (
                  <div className="text-[11px] text-faint">暂无信号流水</div>
                ) : (
                  stats.byType.map(([type, v]) => (
                    <div key={type} className="flex items-center gap-2 text-[11px] py-0.5">
                      <span className="w-20 shrink-0 text-body truncate">{type}</span>
                      <span className="h-[6px] bg-line flex-1">
                        <span className="block h-full bg-accent" style={{ width: (signals.length ? (v.count / signals.length) * 100 : 0).toFixed(1) + "%" }} />
                      </span>
                      <span className="tabular-nums text-muted shrink-0">{v.count} <span className="text-up">多{v.long}</span> <span className="text-down">空{v.short}</span></span>
                    </div>
                  ))
                )}
              </div>
              <div className="min-w-[220px] flex-1">
                <div className="text-[11px] font-semibold text-muted mb-1">信号最频繁币种（点击查看图表）</div>
                {stats.topSymbols.length === 0 ? (
                  <div className="text-[11px] text-faint">暂无信号流水</div>
                ) : (
                  stats.topSymbols.map(([sym, count]) => (
                    <div key={sym} className="flex items-center gap-2 text-[11px] py-0.5">
                      <button onClick={() => select(sym)} className="w-24 shrink-0 text-left font-semibold text-accent-hover hover:underline cursor-pointer truncate">
                        {fmtSymbol(sym)}
                      </button>
                      <span className="h-[6px] bg-line flex-1">
                        <span className="block h-full bg-info" style={{ width: (stats.topSymbols[0][1] ? (count / stats.topSymbols[0][1]) * 100 : 0).toFixed(1) + "%" }} />
                      </span>
                      <span className="tabular-nums text-muted shrink-0">{count} 次</span>
                    </div>
                  ))
                )}
              </div>
            </div>
          </div>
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

function StatCard({ label, value, sub, valueClass }: { label: string; value: string; sub?: string; valueClass?: string }) {
  return (
    <div className="border border-line bg-input px-2.5 py-1.5 min-w-[96px]">
      <div className="text-[9px] uppercase tracking-[0.14em] text-faint">{label}</div>
      <div className={cn("text-sm font-bold tabular-nums leading-tight", valueClass ?? "text-primary")}>{value}</div>
      {sub ? <div className="text-[10px] text-faint tabular-nums">{sub}</div> : null}
    </div>
  );
}

function Empty({ text }: { text: string }) {
  return <div className="px-3 py-3 text-center text-[11px] text-faint">{text}</div>;
}
