import { useState } from "react";
import { ScrollText } from "lucide-react";
import { fmtPrice, fmtTime } from "../lib/api";
import { useStore } from "../lib/store";
import { Badge } from "./ui/badge";
import { Card, CardHeader, CardTitle } from "./ui/card";
import { cn } from "../lib/utils";

type Tab = "signals" | "orders";

export default function LogsPanel() {
  const signals = useStore((s) => s.signals);
  const orders = useStore((s) => s.orders);
  const select = useStore((s) => s.select);
  const [tab, setTab] = useState<Tab>("signals");

  return (
    <Card className="flex flex-col min-h-0 h-48 shrink-0">
      <CardHeader className="py-2">
        <div className="flex items-center gap-2">
          <ScrollText className="w-4 h-4 text-[#f0b90b]" />
          <CardTitle>信号与执行日志</CardTitle>
        </div>
        <div className="flex gap-1">
          <button
            onClick={() => setTab("signals")}
            className={cn(
              "px-2.5 py-1 text-xs font-medium cursor-pointer",
              tab === "signals" ? "bg-[#262c35] text-slate-100" : "text-slate-400 hover:text-slate-200"
            )}
          >
            信号流 ({signals.length})
          </button>
          <button
            onClick={() => setTab("orders")}
            className={cn(
              "px-2.5 py-1 text-xs font-medium cursor-pointer",
              tab === "orders" ? "bg-[#262c35] text-slate-100" : "text-slate-400 hover:text-slate-200"
            )}
          >
            订单 ({orders.length})
          </button>
        </div>
      </CardHeader>
      <div className="overflow-auto flex-1 min-h-0 px-2 py-1.5 space-y-1">
        {tab === "signals" ? (
          signals.length === 0 ? (
            <Empty text="暂无信号 — 真实行情异动（价格急涨 / 急跌 / 量价齐升）会实时出现在这里" />
          ) : (
            signals.map((s) => (
              <div key={s.id} className="flex items-start gap-2 text-[11px] px-2 py-1 hover:bg-[#1a1e24]">
                <span className="text-slate-500 tabular-nums shrink-0">{fmtTime(s.ts)}</span>
                <button onClick={() => select(s.symbol)} className="font-semibold text-[#f8d33a] hover:underline cursor-pointer shrink-0">
                  {s.symbol.replace("USDT", "/USDT")}
                </button>
                <Badge tone={s.side === "SHORT" ? "down" : "up"} className="shrink-0">{s.type}</Badge>
                <span className="text-slate-400 tabular-nums shrink-0">@{fmtPrice(s.price)} 量比 {s.volumeRatio.toFixed(2)}x</span>
                <span className="text-slate-400 truncate">{s.reason}</span>
              </div>
            ))
          )
        ) : orders.length === 0 ? (
          <Empty text="暂无订单 — 信号成交、止盈/止损与手动平仓都会记录在这里" />
        ) : (
          orders.map((o) => (
            <div key={o.id} className="flex items-start gap-2 text-[11px] px-2 py-1 hover:bg-[#1a1e24]">
              <span className="text-slate-500 tabular-nums shrink-0">{fmtTime(o.ts)}</span>
              <button onClick={() => select(o.symbol)} className="font-semibold text-[#f8d33a] hover:underline cursor-pointer shrink-0">
                {o.symbol.replace("USDT", "/USDT")}
              </button>
              <Badge tone={o.side === "SELL" ? "down" : "up"} className="shrink-0">{o.side === "SELL" ? "卖出" : "买入"}</Badge>
              <span className="text-slate-300 tabular-nums shrink-0">
                {o.filledQty.toLocaleString("en-US", { maximumFractionDigits: 4 })} @ {fmtPrice(o.filledPrice)}
              </span>
              <Badge tone={o.status === "FILLED" ? "muted" : "warn"} className="shrink-0">
                {o.status}{o.mode === "live" ? " · 实盘" : ""}
              </Badge>
              {o.reason ? <span className="text-slate-400 truncate">{o.reason}</span> : null}
              {o.error ? <span className="text-[#f6465d] truncate">{o.error}</span> : null}
            </div>
          ))
        )}
      </div>
    </Card>
  );
}

function Empty({ text }: { text: string }) {
  return <div className="px-3 py-3 text-center text-[11px] text-slate-500">{text}</div>;
}
