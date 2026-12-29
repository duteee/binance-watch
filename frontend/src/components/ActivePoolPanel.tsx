import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Flame, Radar } from "lucide-react";
import { api } from "../lib/api";
import { fmtPct, fmtPriceTick, fmtSymbol, fmtTaipeiDate, fmtTime } from "../lib/format";
import { useStore } from "../lib/store";
import { Badge } from "./ui/badge";
import { cn } from "../lib/utils";
import type { RadarReading } from "../lib/types";

type FilterMode = "all" | "strategy" | "radar" | "history";
type RadarRow = RadarReading & { symbol: string; price: number; tickSize?: number };

// 策略状态和异动均由后端产生。客户端只做选择、排序和展示。
export default function ActivePoolPanel() {
  const activeTargets = useStore((s) => s.activeTargets);
  const symbols = useStore((s) => s.symbols);
  const selected = useStore((s) => s.selected);
  const select = useStore((s) => s.select);
  const [mode, setMode] = useState<FilterMode>("all");

  const universe = useStore((s) => s.status?.universe ?? "");
  const connected = useStore((s) => s.wsConnected);
  const history = useQuery({
    queryKey: ["radar", universe, connected],
    queryFn: ({ signal }) => api.radar(universe, signal),
    enabled: mode === "history" && !!universe,
    refetchInterval: 3000,
    refetchOnWindowFocus: "always",
    refetchOnReconnect: "always",
    refetchOnMount: "always",
  });
  const tickOf = useMemo(() => new Map(symbols.map((s) => [s.symbol, s.tickSize])), [symbols]);
  const radarHits = useMemo(() => {
    const hits: RadarRow[] = [];
    for (const s of symbols) {
      if (s.radar?.tags.length) {
        hits.push({ ...s.radar, symbol: s.symbol, price: s.price, tickSize: s.tickSize });
      }
    }
    return hits.sort((a, b) => Math.abs(b.change1mPct) - Math.abs(a.change1mPct));
  }, [symbols]);
  const otherHits = useMemo(() => {
    const active = new Set(activeTargets.map((t) => t.symbol));
    return radarHits.filter((s) => !active.has(s.symbol));
  }, [activeTargets, radarHits]);
  const rows = mode === "history" ? history.data?.events ?? [] : mode === "all" ? otherHits : radarHits;
  const showStrategy = mode === "all" || mode === "strategy";
  const showRadar = mode !== "strategy";

  return (
    <div className="flex h-full min-h-0 flex-col bg-panel">
      <div className="flex shrink-0 items-center justify-between gap-1.5 border-b border-line px-2 py-1">
        <div className="flex flex-wrap items-center gap-0.5">
          {([
            ["all", `全部 (${activeTargets.length + otherHits.length})`],
            ["strategy", `策略池 (${activeTargets.length})`],
            ["radar", `实时异动 (${radarHits.length})`],
            ["history", "历史"],
          ] as [FilterMode, string][]).map(([k, label]) => (
            <button
              key={k}
              type="button"
              onClick={() => setMode(k)}
              className={cn(
                "px-1.5 py-0.5 text-[10px] font-semibold border cursor-pointer whitespace-nowrap",
                mode === k ? "border-accent bg-accent/15 text-accent" : "border-transparent text-muted hover:text-body"
              )}
            >
              {label}
            </button>
          ))}
        </div>
      </div>

      <div key={mode} className="min-h-0 flex-1 overflow-auto divide-y divide-line">
        {mode === "history" && (
          <div className="px-2 py-1.5 text-[10px] text-faint">
            <span>后端记录 · 当前市场最近 200 条 · UTC+8</span>
            {history.data?.storageError && <div className="text-warn">历史存储异常，部分记录可能仅保存在内存中。</div>}
            {history.isError ? (
              <div className="text-warn">历史同步失败，正在重试。{history.data && "当前为上次同步结果。"}</div>
            ) : !universe || history.isPending ? (
              <div>正在同步异动记录…</div>
            ) : !rows.length ? <div>当前市场暂无异动记录。</div> : null}
          </div>
        )}
        {showStrategy && activeTargets.length > 0 ? (
          <div className="divide-y divide-line">
            {activeTargets.map((t) => {
              const isSel = t.symbol === selected;
              const tick = tickOf.get(t.symbol);
              const chg = t.phase === "IN_POSITION" ? (t.positionPnlPct ?? 0) : t.changeFromActPct;
              return (
                <button
                  key={`${t.strategyId}|${t.symbol}`}
                  type="button"
                  onClick={() => select(t.symbol)}
                  className={cn(
                    "w-full text-left px-2 py-1.5 border-l-2 hover:bg-panel2 cursor-pointer transition-colors",
                    isSel ? "border-l-accent bg-panel2" : "border-l-transparent"
                  )}
                >
                  <div className="flex items-center justify-between gap-1.5">
                    <span className="flex items-center gap-1 min-w-0">
                      <Flame className="w-3 h-3 text-accent shrink-0" />
                      <span className="text-[12px] font-bold text-primary truncate">{fmtSymbol(t.symbol)}</span>
                      <span className="text-[9px] px-1 border border-line2 text-faint shrink-0">{t.timeframe}</span>
                    </span>
                    {t.phase === "IN_POSITION" ? (
                      <Badge tone={t.positionSide === "SHORT" ? "down" : "up"} className="shrink-0">
                        持仓 {t.positionSide === "SHORT" ? "空" : "多"}
                      </Badge>
                    ) : t.phase === "ARMED" ? (
                      <Badge tone="warn" className="shrink-0">观察待确认</Badge>
                    ) : (
                      <Badge tone="accent" className="shrink-0">
                        {t.permanentActive ? "永久激活" : t.workflowState && !t.triggerPrice ? "编排中" : "活跃 · 余" + t.remainBars + "根"}
                      </Badge>
                    )}
                  </div>
                  <div className="mt-0.5 flex items-center justify-between gap-2 text-[10px]">
                    <span className="text-muted truncate">{t.strategyName}</span>
                    <span className="tabular-nums shrink-0">
                      {t.triggerPrice > 0 ? `${fmtPriceTick(t.triggerPrice, tick)} → ` : ""}
                      <span className="text-body font-medium">{fmtPriceTick(t.currentPrice, tick)}</span>
                      <span className={cn("ml-1 font-semibold", chg >= 0 ? "text-up" : "text-down")}>
                        {fmtPct(chg)}
                      </span>
                    </span>
                  </div>
                  {(t.workflowState || t.permanentActive || t.firstFilled) && <div className="mt-0.5 flex flex-wrap items-center gap-x-2 text-[10px]">
                    {t.workflowState && <span className="break-all text-accent">状态 · {t.workflowState}</span>}
                    {t.permanentActive && t.phase !== "ACTIVE" && <span className="text-muted">永久激活</span>}
                    {(t.permanentActive || t.firstFilled) && <span className="text-muted">{t.firstFilled ? "首笔已成交" : "等待首笔成交"}</span>}
                  </div>}
                  <div className="mt-0.5 flex items-center justify-between text-[9px] text-faint">
                    <span className="truncate" title={t.reason}>{t.reason}</span>
                    {t.activatedAt && !t.activatedAt.startsWith("0001-") ? <span className="shrink-0 tabular-nums">{fmtTime(t.activatedAt)}</span> : null}
                  </div>
                </button>
              );
            })}
          </div>
        ) : null}

        {showRadar && rows.length > 0 ? (
          <div className="divide-y divide-line">
            {rows.map((snap, i) => {
              const available = tickOf.has(snap.symbol);
              const isSel = snap.symbol === selected;
              return (
                <button
                  key={mode === "history" ? snap.ts + "|" + snap.symbol + "|" + i : snap.symbol}
                  disabled={!available}
                  type="button"
                  onClick={() => select(snap.symbol)}
                  className={cn(
                    "w-full text-left px-2 py-1.5 border-l-2 enabled:hover:bg-panel2 enabled:cursor-pointer",
                    isSel ? "border-l-accent bg-panel2" : "border-l-transparent"
                  )}
                >
                  <div className="flex items-center justify-between gap-1.5">
                    <span className="flex items-center gap-1 min-w-0">
                      <Radar className="w-3 h-3 text-warn shrink-0" />
                      <span className="text-[12px] font-semibold text-body truncate">{fmtSymbol(snap.symbol)}</span>
                    </span>
                    <span className="flex flex-wrap justify-end gap-1">
                      {snap.tags.map((tag) => (
                        <Badge key={tag} tone={tag.includes("跌") ? "down" : "warn"}>{tag}</Badge>
                      ))}
                    </span>
                  </div>
                  {mode === "history" && (
                    <div className="mt-0.5 text-[10px] tabular-nums text-faint">
                      {fmtTaipeiDate(Date.parse(snap.ts) / 1000)} {fmtTime(snap.ts)}
                      {!available && " · 已移出监控池"}
                    </div>
                  )}
                  <div className="mt-0.5 flex flex-wrap items-center justify-between text-[10px] text-muted tabular-nums">
                    <span>
                      1m <span className={snap.change1mPct >= 0 ? "text-up" : "text-down"}>{fmtPct(snap.change1mPct)}</span>
                      {" · "}5m <span className={snap.change5mPct >= 0 ? "text-up" : "text-down"}>{fmtPct(snap.change5mPct)}</span>
                      {" · "}量比 {snap.volumeRatio.toFixed(1)}x
                      {snap.tags.includes("价差异动") && <> · 价差 {snap.spreadPct.toFixed(2)}%</>}
                    </span>
                    <span className="text-body font-medium">{fmtPriceTick(snap.price, snap.tickSize)}</span>
                  </div>
                </button>
              );
            })}
          </div>
        ) : null}

        {mode !== "history" && !((showStrategy && activeTargets.length) || (showRadar && rows.length)) ? (
          <div className="px-3 py-5 text-center text-[11px] leading-relaxed text-faint">
            {mode === "radar" ? "当前没有正在触发的异动，可在「历史」回看。" : "当前暂无活跃目标。"}
          </div>
        ) : null}
      </div>
    </div>
  );
}
