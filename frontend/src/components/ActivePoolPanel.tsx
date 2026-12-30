import { useContext, useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Flame, Radar, SlidersHorizontal } from "lucide-react";
import { api } from "../lib/api";
import { radarConfig } from "../lib/settings";
import { formatSpread, formatVolumeRatio, optionVolumeNote, radarFeedNote } from "../lib/radar";
import { fmtPct, fmtPriceTick, fmtSymbol, fmtTaipeiDate, fmtTime } from "../lib/format";
import { useStore } from "../lib/store";
import { Badge } from "./ui/badge";
import { OpenRadar, RadarLinks } from "./RadarLinks";
import { cn } from "../lib/utils";
import type { RadarReading, Snapshot } from "../lib/types";

type FilterMode = "all" | "strategy" | "radar" | "history";
type RadarRow = RadarReading & Pick<Snapshot, "symbol" | "price" | "tickSize" | "optionRadarVolumeStatus">;

// 策略状态和异动均由后端产生。客户端只做选择、排序和展示。
export default function ActivePoolPanel() {
  const activeTargets = useStore((s) => s.activeTargets);
  const symbols = useStore((s) => s.symbols);
  const selected = useStore((s) => s.selected);
  const select = useStore((s) => s.select);
  const [mode, setMode] = useState<FilterMode>("all");
  const openRadar = useContext(OpenRadar);

  const universe = useStore((s) => s.status?.universe ?? "");
  const connected = useStore((s) => s.wsConnected);
  const config = useQuery({ queryKey: ["config"], queryFn: api.config, enabled: mode === "radar", refetchInterval: 5000 });
  const radar = config.data?.scanner && radarConfig(config.data.scanner);
  const recoveryNote = (mode === "all" || mode === "radar") && optionVolumeNote(universe, symbols);
  const feedNote = mode === "radar" && radar && radarFeedNote(universe, radar, config.data?.scanner.subscriptions);
  const paused = radar && (!radar.enabled || !(radar.riseEnabled || radar.dropEnabled || radar.volumeEnabled || radar.spreadEnabled));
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
        hits.push({ ...s.radar, symbol: s.symbol, price: s.radar.referencePrice ?? s.price, tickSize: s.tickSize, optionRadarVolumeStatus: s.optionRadarVolumeStatus });
      }
    }
    return hits.sort((a, b) => Math.abs(b.change1mPct) - Math.abs(a.change1mPct));
  }, [symbols]);
  const rows: RadarRow[] = mode === "history" ? history.data?.events ?? [] : radarHits;
  const showStrategy = mode === "all" || mode === "strategy";
  const showRadar = mode !== "strategy";

  return (
    <div className="flex h-full min-h-0 flex-col bg-panel" data-radar-panel>
      <div className="flex shrink-0 items-center justify-between gap-1.5 border-b border-line px-2 py-1">
        <div className="flex flex-wrap items-center gap-0.5">
          {([
            ["all", `全部 (${activeTargets.length + radarHits.length})`],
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
        <button type="button" className="p-1 shrink-0 text-muted hover:text-accent cursor-pointer"
          aria-label="设置异动雷达" title="设置异动雷达 · 全账户共享" aria-haspopup="dialog" onClick={() => openRadar()}>
          <SlidersHorizontal size={14} />
        </button>
      </div>

      <div key={mode} className="min-h-0 flex-1 overflow-auto divide-y divide-line">
        {recoveryNote ? <div className="px-2 py-1.5 text-[10px] text-warn" role="status">{recoveryNote}</div>
          : feedNote && <div className="px-2 py-1.5 text-[10px] text-muted">{feedNote}</div>}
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
            {mode === "all" && <div className="text-[10px] text-faint px-2 py-1">当前账户 · 策略池</div>}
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
            {mode === "all" && <div className="text-[10px] text-faint px-2 py-1">共享行情 · 实时异动</div>}
            {rows.map((snap, i) => {
              const available = tickOf.has(snap.symbol);
              const isSel = snap.symbol === selected;
              return (
                <div
                  key={mode === "history" ? snap.ts + "|" + snap.symbol + "|" + i : snap.symbol}
                  className={cn(
                    "w-full text-left px-2 py-1.5 border-l-2 hover:bg-panel2",
                    isSel ? "border-l-accent bg-panel2" : "border-l-transparent"
                  )}
                >
                  <button disabled={!available} type="button" onClick={() => select(snap.symbol)}
                    className="flex w-full items-center justify-between gap-1.5 enabled:cursor-pointer hover:text-accent">
                    <span className="flex items-center gap-1 min-w-0">
                      <Radar className="w-3 h-3 text-warn shrink-0" />
                      <span className="text-[12px] font-semibold text-body truncate">{fmtSymbol(snap.symbol)}</span>
                    </span>
                    <span className="text-[11px] tabular-nums font-medium">{fmtPriceTick(snap.price, snap.tickSize)}</span>
                  </button>
                  {mode === "history" && (
                    <div className="mt-0.5 text-[10px] tabular-nums text-faint">
                      {fmtTaipeiDate(Date.parse(snap.ts) / 1000)} {fmtTime(snap.ts)}
                      {!available && " · 已移出监控池"}
                    </div>
                  )}
                  <RadarLinks reading={snap} />
                  {!snap.hits?.length && <div className="mt-1 text-[10px] text-muted tabular-nums">
                    <span>
                      1 分钟 {fmtPct(snap.change1mPct)} · 5 分钟 {fmtPct(snap.change5mPct)}
                      {" · "}量比 {formatVolumeRatio({ volumeRatio: snap.volumeRatio, optionVolumeStatus: snap.optionRadarVolumeStatus }, 1)}
                      {snap.tags.includes("价差异动") && <> · 价差 {formatSpread(snap)}</>}
                    </span>
                    {mode === "history" && <div className="text-faint">旧记录未保存触发阈值</div>}
                  </div>}
                </div>
              );
            })}
          </div>
        ) : null}

        {mode !== "history" && !((showStrategy && activeTargets.length) || (showRadar && rows.length)) ? (
          <div className="px-3 py-5 text-center text-[11px] leading-relaxed text-faint">
            {mode !== "radar" ? "当前暂无活跃目标。" : paused
              ? <button className="text-accent cursor-pointer" onClick={() => openRadar()}>异动雷达已关闭 · 前往设置</button>
              : "当前没有正在触发的异动，可在「历史」回看。"}
          </div>
        ) : null}
      </div>
    </div>
  );
}
