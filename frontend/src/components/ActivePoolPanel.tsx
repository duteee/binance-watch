import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Flame, Radar } from "lucide-react";
import { api } from "../lib/api";
import { fmtPct, fmtPriceTick, fmtSymbol, fmtTime } from "../lib/format";
import { useStore } from "../lib/store";
import { Badge } from "./ui/badge";
import { cn } from "../lib/utils";
import type { Snapshot } from "../lib/types";

type FilterMode = "all" | "strategy" | "radar";

interface RadarHit {
  snap: Snapshot;
  tags: string[];
}

/**
 * 活跃目标池独立窗口：
 *   1) 策略活跃池（后端 liveRunner）：展示通过策略「动态异动激活（Hot Pool）」进入活跃期、观察期（ARMED）或持仓中的标的；
 *   2) 实时异动雷达（前端即时计算）：展示此刻正在触发急涨/急跌/放量阈值的标的（即使尚未到收盘或未开启实盘也能第一时间捕捉）。
 * 点击任意行自动联动走势图切换到该标的。
 */
export default function ActivePoolPanel() {
  const activeTargets = useStore((s) => s.activeTargets);
  const symbols = useStore((s) => s.symbols);
  const selected = useStore((s) => s.selected);
  const select = useStore((s) => s.select);
  const [mode, setMode] = useState<FilterMode>("all");

  const cfgQ = useQuery({ queryKey: ["config"], queryFn: api.config, refetchInterval: 5000 });
  const sc = cfgQ.data?.scanner;
  const legacyThr = cfgQ.data?.strategy;
  const thr = sc?.alertChange1mPct != null
    ? {
        priceChange1mPct: sc.alertChange1mPct,
        priceDrop5mPct: sc.alertDrop5mPct ?? 4,
        volumeSurgeRatio: sc.alertVolumeRatio ?? 5,
        spreadExpandPct: sc.alertSpreadPct ?? 1.5,
      }
    : legacyThr;

  const tickOf = useMemo(() => {
    const m = new Map<string, number>();
    for (const s of symbols) {
      if (s.tickSize) m.set(s.symbol, s.tickSize);
    }
    return m;
  }, [symbols]);

  const radarHits = useMemo<RadarHit[]>(() => {
    if (!thr) return [];
    const activeSet = new Set(activeTargets.map((t) => t.symbol));
    const hits: RadarHit[] = [];
    for (const s of symbols) {
      const tags: string[] = [];
      if (thr.priceChange1mPct > 0 && s.change1mPct >= thr.priceChange1mPct) tags.push("1m急涨");
      if (thr.priceDrop5mPct > 0 && s.change5mPct <= -thr.priceDrop5mPct) tags.push("5m急跌");
      if (thr.volumeSurgeRatio > 0 && s.volumeRatio >= thr.volumeSurgeRatio && s.change1mPct > 0) tags.push("量价齐升");
      if (thr.spreadExpandPct > 0 && s.spreadPct >= thr.spreadExpandPct) tags.push("价差异动");
      if (tags.length > 0 && !activeSet.has(s.symbol)) {
        hits.push({ snap: s, tags });
      }
    }
    hits.sort((a, b) => Math.abs(b.snap.change1mPct) - Math.abs(a.snap.change1mPct));
    return hits;
  }, [symbols, thr, activeTargets]);

  const showStrategy = mode === "all" || mode === "strategy";
  const showRadar = mode === "all" || mode === "radar";

  return (
    <div className="flex h-full min-h-0 flex-col bg-panel">
      <div className="flex shrink-0 items-center justify-between gap-1.5 border-b border-line px-2 py-1">
        <div className="flex items-center gap-1">
          {([
            ["all", `全部 (${activeTargets.length + radarHits.length})`],
            ["strategy", `策略池 (${activeTargets.length})`],
            ["radar", `实时异动 (${radarHits.length})`],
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

      <div className="min-h-0 flex-1 overflow-auto divide-y divide-line">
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
                      <Badge tone="accent" className="shrink-0">活跃 · 余{t.remainBars}根</Badge>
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
                  <div className="mt-0.5 flex items-center justify-between text-[9px] text-faint">
                    <span className="truncate">{t.reason}</span>
                    {t.activatedAt ? <span className="shrink-0 tabular-nums">{fmtTime(t.activatedAt)}</span> : null}
                  </div>
                </button>
              );
            })}
          </div>
        ) : null}

        {showRadar && radarHits.length > 0 ? (
          <div className="divide-y divide-line">
            {radarHits.map(({ snap, tags }) => {
              const isSel = snap.symbol === selected;
              return (
                <button
                  key={"radar|" + snap.symbol}
                  type="button"
                  onClick={() => select(snap.symbol)}
                  className={cn(
                    "w-full text-left px-2 py-1.5 border-l-2 hover:bg-panel2 cursor-pointer",
                    isSel ? "border-l-accent bg-panel2" : "border-l-transparent"
                  )}
                >
                  <div className="flex items-center justify-between gap-1.5">
                    <span className="flex items-center gap-1 min-w-0">
                      <Radar className="w-3 h-3 text-warn shrink-0" />
                      <span className="text-[12px] font-semibold text-body truncate">{fmtSymbol(snap.symbol)}</span>
                    </span>
                    <span className="flex items-center gap-1 shrink-0">
                      {tags.map((tag) => (
                        <Badge key={tag} tone={tag.includes("跌") ? "down" : "warn"}>{tag}</Badge>
                      ))}
                    </span>
                  </div>
                  <div className="mt-0.5 flex items-center justify-between text-[10px] text-muted tabular-nums">
                    <span>
                      1m <span className={snap.change1mPct >= 0 ? "text-up" : "text-down"}>{fmtPct(snap.change1mPct)}</span>
                      {" · "}5m <span className={snap.change5mPct >= 0 ? "text-up" : "text-down"}>{fmtPct(snap.change5mPct)}</span>
                      {" · "}量比 {snap.volumeRatio.toFixed(1)}x
                    </span>
                    <span className="text-body font-medium">{fmtPriceTick(snap.price, snap.tickSize)}</span>
                  </div>
                </button>
              );
            })}
          </div>
        ) : null}

        {((showStrategy ? activeTargets.length : 0) + (showRadar ? radarHits.length : 0)) === 0 ? (
          <div className="px-3 py-5 text-center text-[11px] leading-relaxed text-faint">
            当前暂无活跃目标标的。
            <div className="mt-1 text-[10px]">
              启用带「动态异动激活」的策略后，只有突发拉升/暴跌的币种才会进入此窗口跟踪，横盘死水票自动过滤。
            </div>
          </div>
        ) : null}
      </div>
    </div>
  );
}
