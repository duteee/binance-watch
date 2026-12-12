import { useMemo, useState } from "react";
import { ScrollText } from "lucide-react";
import { fmtPrice, fmtSymbol, fmtTaipeiDate, fmtTaipeiFull, fmtTime } from "../lib/api";
import { useStore } from "../lib/store";
import { Badge } from "./ui/badge";
import { Card, CardHeader, CardTitle } from "./ui/card";
import { Input } from "./ui/input";
import { Segmented } from "./ui/segmented";
import { Tooltip } from "./ui/tooltip";
import { cn } from "../lib/utils";

type Tab = "signals" | "orders" | "stats";

// 订单状态中文化（括号保留原始码便于与后端流水对账）。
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

export default function LogsPanel({ embedded = false }: { embedded?: boolean } = {}) {
  const signals = useStore((s) => s.signals);
  const orders = useStore((s) => s.orders);
  const select = useStore((s) => s.select);
  const [tab, setTab] = useState<Tab>("signals");
  const [filter, setFilter] = useState("");

  // 按交易对/类型/理由过滤（信号与订单共用一个过滤框）。
  const fSignals = useMemo(() => {
    const q = filter.trim().toUpperCase();
    if (!q) return signals;
    return signals.filter((s) => s.symbol.includes(q) || s.type.toUpperCase().includes(q) || s.reason.toUpperCase().includes(q));
  }, [signals, filter]);
  const fOrders = useMemo(() => {
    const q = filter.trim().toUpperCase();
    if (!q) return orders;
    return orders.filter((o) =>
      o.symbol.includes(q) || o.status.toUpperCase().includes(q) || (o.reason ?? "").toUpperCase().includes(q) || (o.error ?? "").toUpperCase().includes(q)
    );
  }, [orders, filter]);

  // 统计页签：基于前端已加载流水的活动漏斗（信号→订单→成交），不含已实现盈亏（订单流水无此字段）。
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
          {embedded ? null : (<><ScrollText className="w-4 h-4 text-accent" /><CardTitle>信号与执行日志</CardTitle></>)}
        </div>
        <div className="flex items-center gap-2">
          <Input
            className="w-40 text-[11px]"
            placeholder="按交易对/类型/理由过滤"
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
          />
          <Segmented
            variant="subtle"
            ariaLabel="日志页签"
            value={tab}
            onChange={setTab}
            options={[
              { value: "signals", label: `信号流 (${fSignals.length})` },
              { value: "orders", label: `订单 (${fOrders.length})` },
              { value: "stats", label: "统计" }
            ]}
          />
        </div>
      </CardHeader>
      <div className="overflow-auto flex-1 min-h-0 px-2 py-1.5 space-y-1">
        {tab === "stats" ? (
          <div className="space-y-2.5 px-1 py-1">
            <div className="flex flex-wrap gap-2">
              <StatCard label="信号（已加载）" value={String(signals.length)} sub={"今日 " + stats.todaySignals} />
              <StatCard label="订单（已加载）" value={String(orders.length)} sub={"实盘 " + stats.liveOrders} />
              <StatCard label="已成交" value={String(stats.filled)} sub={"成交率 " + stats.fillRate.toFixed(1) + "%"} />
              <StatCard label="已拒绝" value={String(stats.rejected)} sub="见订单页签错误信息" valueClass={stats.rejected > 0 ? "text-danger" : undefined} />
            </div>
            <div className="flex flex-wrap gap-4">
              <div className="min-w-[220px] flex-1">
                <div className="text-[11px] font-semibold text-muted mb-1">信号类型分布（多/空）</div>
                {stats.byType.length === 0 ? (
                  <div className="text-[11px] text-faint">暂无信号流水</div>
                ) : (
                  stats.byType.map(([type, v]) => (
                    <div key={type} className="flex items-center gap-2 text-[11px] py-0.5">
                      <span className="w-16 shrink-0 text-body">{type}</span>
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
            <p className="text-[10px] leading-relaxed text-faint">
              口径：仅统计前端已加载流水（信号 ≤200 条、订单 ≤200 条），反映信号→下单→成交漏斗；已实现盈亏/胜率需后端平仓流水（订单记录暂无已实现盈亏字段），此处不作推算。
            </p>
          </div>
        ) : tab === "signals" ? (
          fSignals.length === 0 ? (
            <Empty text={filter ? "过滤条件下暂无信号 — 清空过滤框试试" : "暂无信号 — 真实行情异动（价格急涨 / 急跌 / 量价齐升）会实时出现在这里"} />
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
          <Empty text={filter ? "过滤条件下暂无订单 — 清空过滤框试试" : "暂无订单 — 信号成交、止盈/止损与手动平仓都会记录在这里"} />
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
                {fmtSymbol(o.symbol)}
              </button>
              <Badge tone={o.side === "SELL" ? "down" : "up"} className="shrink-0">{o.side === "SELL" ? "卖出" : "买入"}</Badge>
              <span className="text-body tabular-nums shrink-0">
                {o.filledQty > 0
                  ? o.filledQty.toLocaleString("en-US", { maximumFractionDigits: 4 }) + " @ " + fmtPrice(o.filledPrice)
                  : "委托 @ " + fmtPrice(o.price)}
              </span>
              <Badge tone={o.status === "FILLED" ? "muted" : "warn"} className="shrink-0">
                {orderStatusLabel(o.status)}{o.mode === "live" ? " · 实盘" : ""}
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

function StatCard({ label, value, sub, valueClass }: { label: string; value: string; sub?: string; valueClass?: string }) {
  return (
    <div className="border border-line bg-input px-3 py-2 min-w-[118px]">
      <div className="text-[9px] uppercase tracking-[0.14em] text-faint">{label}</div>
      <div className={cn("text-base font-bold tabular-nums leading-tight", valueClass ?? "text-primary")}>{value}</div>
      {sub ? <div className="text-[10px] text-faint tabular-nums">{sub}</div> : null}
    </div>
  );
}

function Empty({ text }: { text: string }) {
  return <div className="px-3 py-3 text-center text-[11px] text-faint">{text}</div>;
}
