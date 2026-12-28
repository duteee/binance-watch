import { useEffect, useState } from "react";
import { useMutation } from "@tanstack/react-query";
import { Wallet, X } from "lucide-react";
import { api } from "../lib/api";
import { marketLabels, modeLabels } from "../lib/trading";
import { fmtBase, fmtPct, fmtPrice, fmtPriceTick, fmtSymbol, fmtUsdt } from "../lib/format";
import type { Position } from "../lib/types";
import { useStore } from "../lib/store";
import { Badge } from "./ui/badge";
import { Button } from "./ui/button";
import { Card, CardHeader, CardTitle } from "./ui/card";
import { cn } from "../lib/utils";
import ConfirmDialog from "./ConfirmDialog";

function useNow(stepMs = 1000): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const t = window.setInterval(() => setNow(Date.now()), stepMs);
    return () => window.clearInterval(t);
  }, [stepMs]);
  return now;
}

function holdText(entryTs: string, now: number): string {
  const sec = Math.max(0, Math.floor((now - new Date(entryTs).getTime()) / 1000));
  const h = Math.floor(sec / 3600);
  const m = Math.floor((sec % 3600) / 60);
  const s = sec % 60;
  if (h > 0) return `${h}h${String(m).padStart(2, "0")}m`;
  return m > 0 ? m + "m" + s + "s" : s + "s";
}

// 到目标价还差的涨跌幅（带符号：正=需上涨到该价，负=需下跌到该价，多空通用）。
function distTo(cur: number, target: number): number {
  return cur > 0 ? ((target - cur) / cur) * 100 : 0;
}

export default function PositionsPanel({ embedded = false }: { embedded?: boolean } = {}) {
  const positions = useStore((s) => s.positions);
  const status = useStore((s) => s.status);
  const symbols = useStore((s) => s.symbols);
  const tickOf = (sym: string) => symbols.find((x) => x.symbol === sym)?.tickSize;
  const select = useStore((s) => s.select);
  const now = useNow();
  const [errMsg, setErrMsg] = useState("");
  const [pendingClose, setPendingClose] = useState<Position | null>(null);

  const closeMut = useMutation({
    mutationFn: (position: Position) => api.closePosition(position),
    onError: (e) => setErrMsg(e instanceof Error ? e.message : String(e))
  });

  return (
    <Card className={embedded ? "flex flex-col min-h-0 flex-1 border-0 bg-transparent" : "flex flex-col min-h-0 flex-1"}>
      <CardHeader>
        <div className="flex items-center gap-2">
          {embedded ? null : (<><Wallet className="w-4 h-4 text-accent" /><CardTitle>当前持仓</CardTitle></>)}
          <Badge tone="muted">{positions.length} 个</Badge>
          {errMsg ? <span className="text-xs text-danger">{errMsg}</span> : null}
        </div>
        {embedded ? null : <span className="text-[11px] text-faint">TP/SL 与移动止损由后端实时监控</span>}
      </CardHeader>
      <div className="overflow-auto flex-1 min-h-0">
        {positions.length === 0 ? (
          <div className={cn("px-3 text-center text-xs text-faint", embedded ? "py-2" : "py-6")}>
            当前空仓。可手动开仓，或启用并授权策略自动交易。
          </div>
        ) : (
          <table className="w-full text-[11px]">
            <thead>
              <tr className="text-faint text-[11px] border-b border-line">
                <th className="px-3 py-1.5 text-left font-medium">币种/方向</th>
                <th className="px-3 py-1.5 text-right font-medium">数量</th>
                <th className="px-3 py-1.5 text-right font-medium">入场→现价</th>
                <th className="px-3 py-1.5 text-right font-medium">浮盈</th>
                <th className="px-3 py-1.5 text-right font-medium">止盈/止损</th>
                <th className="px-3 py-1.5 text-right font-medium">持有</th>
                <th className="px-3 py-1.5 text-right font-medium" />
              </tr>
            </thead>
            <tbody>
              {positions.map((p) => {
                const up = p.unrealizedPnlUsdt >= 0;
                return (
                  <tr
                    key={p.entryClientId || p.symbol}
                    onClick={() => {if (!p.universe || p.universe === status?.universe) select(p.symbol)}}
                    className="border-b border-line hover:bg-panel2 cursor-pointer"
                  >
                    <td className="px-2 py-1.5">
                      <span className="font-semibold">{fmtBase(p.symbol)}</span>
                      {p.universe && <small className="text-muted ml-1">{marketLabels[p.universe]}{p.marginMode === "isolated" ? "逐仓" : ""}</small>}
                      <Badge tone={p.side === "SHORT" ? "down" : "up"} className="ml-1.5">{p.side === "SHORT" ? "空" : "多"}</Badge>
                      {p.signalType ? <span className="block text-[10px] text-faint">{p.signalType}</span> : null}
                    </td>
                    <td className="px-2 py-1.5 text-right tabular-nums">{p.qty.toLocaleString("en-US", { maximumFractionDigits: 12 })}</td>
                    <td className="px-2 py-1.5 text-right tabular-nums whitespace-nowrap">
                      {fmtPriceTick(p.entryPrice, tickOf(p.symbol))} → {fmtPriceTick(p.currentPrice, tickOf(p.symbol))}
                    </td>
                    <td className={cn("px-2 py-1.5 text-right tabular-nums font-medium", up ? "text-up" : "text-down")}>
                      {fmtPct(p.unrealizedPnlPct)}
                      <span className="block text-[10px]">{fmtUsdt(p.unrealizedPnlUsdt)}</span>
                    </td>
                    <td className="px-2 py-1.5 text-right tabular-nums text-muted whitespace-nowrap">
                      {p.takeProfitPrice > 0 || p.stopLossPrice > 0 ? (
                        <>
                          <span className="text-up/90">{p.takeProfitPrice > 0 ? fmtPriceTick(p.takeProfitPrice, tickOf(p.symbol)) : "-"}</span>
                          {" / "}
                          <span className="text-down/90">{p.stopLossPrice > 0 ? fmtPriceTick(p.stopLossPrice, tickOf(p.symbol)) : "-"}</span>
                          <span className="block text-[10px]">
                            <span className="text-up/80">{p.takeProfitPrice > 0 ? "需 " + fmtPct(distTo(p.currentPrice, p.takeProfitPrice)) : "-"}</span>
                            {" · "}
                            <span className="text-down/80">{p.stopLossPrice > 0 ? "需 " + fmtPct(distTo(p.currentPrice, p.stopLossPrice)) : "-"}</span>
                          </span>
                        </>
                      ) : (
                        <span className="text-[10px] text-faint">{p.strategyId ? "策略退出" : "本地风控"}</span>
                      )}
                    </td>
                    <td className="px-2 py-1.5 text-right tabular-nums text-muted">{holdText(p.entryTs, now)}</td>
                    <td className="px-2 py-1.5 text-right">
                      <Button
                        size="xs"
                        variant="destructive"
                        disabled={closeMut.isPending}
                        onClick={(e) => {
                          e.stopPropagation();
                          setErrMsg("");
                          setPendingClose(p);
                        }}
                      >
                        <X className="w-3 h-3" /> 平仓
                      </Button>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        )}
      </div>
      <ConfirmDialog
        open={pendingClose !== null}
        title="平仓确认"
        description={
          pendingClose ? (
            <>
              平掉 <b className="text-primary">{fmtSymbol(pendingClose.symbol)}</b> 的{pendingClose.side === "SHORT" ? "空" : "多"}头持仓（数量{" "}
              {pendingClose.qty.toLocaleString("en-US", { maximumFractionDigits: 12 })}，入场 {fmtPrice(pendingClose.entryPrice)} → 现价{" "}
              {fmtPrice(pendingClose.currentPrice)}，当前浮盈 {fmtPct(pendingClose.unrealizedPnlPct)} / {fmtUsdt(pendingClose.unrealizedPnlUsdt)}）。
              {modeLabels[status?.execMode ?? "off"]} · {status?.accountName && status.accountName + " · "}
              {marketLabels[pendingClose.universe ?? ""]}，确认执行平仓？
            </>
          ) : ""
        }
        confirmText="确认平仓"
        danger
        loading={closeMut.isPending}
        onClose={() => setPendingClose(null)}
        onConfirm={() => {
          if (pendingClose) closeMut.mutate(pendingClose);
          setPendingClose(null);
        }}
      />
    </Card>
  );
}
