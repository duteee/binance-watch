import { useEffect, useState } from "react";
import { useMutation } from "@tanstack/react-query";
import { Wallet, X } from "lucide-react";
import { api, fmtPct, fmtPrice, fmtUsdt } from "../lib/api";
import { useStore } from "../lib/store";
import { Badge } from "./ui/badge";
import { Button } from "./ui/button";
import { Card, CardHeader, CardTitle } from "./ui/card";
import { cn } from "../lib/utils";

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
  const m = Math.floor(sec / 60);
  const s = sec % 60;
  return m > 0 ? m + "m" + s + "s" : s + "s";
}

export default function PositionsPanel() {
  const positions = useStore((s) => s.positions);
  const now = useNow();
  const [errMsg, setErrMsg] = useState("");

  const closeMut = useMutation({
    mutationFn: (symbol: string) => api.closePosition(symbol, "手动平仓"),
    onError: (e) => setErrMsg(e instanceof Error ? e.message : String(e))
  });

  return (
    <Card className="flex flex-col min-h-0 flex-1">
      <CardHeader>
        <div className="flex items-center gap-2">
          <Wallet className="w-4 h-4 text-[#f0b90b]" />
          <CardTitle>当前持仓</CardTitle>
          <Badge tone="muted">{positions.length} 个</Badge>
          {errMsg ? <span className="text-xs text-[#f6465d]">{errMsg}</span> : null}
        </div>
        <span className="text-[11px] text-slate-500">TP/SL 与移动止损由后端实时监控</span>
      </CardHeader>
      <div className="overflow-auto flex-1 min-h-0">
        {positions.length === 0 ? (
          <div className="px-3 py-6 text-center text-xs text-slate-500">
            空仓 — 等待异动信号触发（价格急涨 / 量价齐升 / 急跌）
          </div>
        ) : (
          <table className="w-full text-[11px]">
            <thead>
              <tr className="text-slate-500 text-[11px] border-b border-[#21262e]">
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
                  <tr key={p.symbol} className="border-b border-[#1c2129] hover:bg-[#1a1e24]">
                    <td className="px-2 py-1.5">
                      <span className="font-semibold">{p.symbol.replace("USDT", "")}</span>
                      <Badge tone={p.side === "SHORT" ? "down" : "up"} className="ml-1.5">{p.side === "SHORT" ? "空" : "多"}</Badge>
                      {p.signalType ? <span className="block text-[10px] text-slate-500">{p.signalType}</span> : null}
                    </td>
                    <td className="px-2 py-1.5 text-right tabular-nums">{p.qty.toLocaleString("en-US", { maximumFractionDigits: 4 })}</td>
                    <td className="px-2 py-1.5 text-right tabular-nums whitespace-nowrap">
                      {fmtPrice(p.entryPrice)} → {fmtPrice(p.currentPrice)}
                    </td>
                    <td className={cn("px-2 py-1.5 text-right tabular-nums font-medium", up ? "text-[#0ecb81]" : "text-[#f6465d]")}>
                      {fmtPct(p.unrealizedPnlPct)}
                      <span className="block text-[10px]">{fmtUsdt(p.unrealizedPnlUsdt)}</span>
                    </td>
                    <td className="px-2 py-1.5 text-right tabular-nums text-slate-400 whitespace-nowrap">
                      <span className="text-[#0ecb81]/90">{fmtPrice(p.takeProfitPrice)}</span>
                      {" / "}
                      <span className="text-[#f6465d]/90">{fmtPrice(p.stopLossPrice)}</span>
                    </td>
                    <td className="px-2 py-1.5 text-right tabular-nums text-slate-400">{holdText(p.entryTs, now)}</td>
                    <td className="px-2 py-1.5 text-right">
                      <Button
                        size="xs"
                        variant="destructive"
                        disabled={closeMut.isPending}
                        onClick={() => {
                          setErrMsg("");
                          closeMut.mutate(p.symbol);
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
    </Card>
  );
}
