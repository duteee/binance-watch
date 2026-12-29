import { useState } from "react";
import { useMutation, useQuery } from "@tanstack/react-query";
import { CheckCheck, Play, X } from "lucide-react";
import { api } from "../lib/api";
import { useStore } from "../lib/store";
import { backtestEndNote, BT_RANGE_OPTS, type BtRangeKey } from "../lib/chartData";
import { backtestDraft, compilerHint, errorLocation, isPreviewStale, validateDraft, type PreviewOptions } from "../lib/strategyDraft";
import type { EventReplay, StrategyDef } from "../lib/types";
import { canSample, eventRange, needsReplay } from "../lib/eventReplay";
import { fmtTaipeiFull } from "../lib/format";
import { marketLabels } from "../lib/trading";
import { EventReplayInput } from "./EventReplayInput";
import { WorkflowTrace } from "./WorkflowTrace";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { selCls } from "./ConditionEditor";
import { MarketSnapshotPanel } from "./MarketSnapshotPanel";
import { PortfolioPreview } from "./PortfolioPreview";
import { EventTradeTimes } from "./PortfolioReport";
import { ExecutionSummary, ReplaySettings } from "./ReplaySettings";

export function StrategyPreview({ draft, existingIds, saving, error, clearError, onSave, onClose, isNew }: {
  draft: StrategyDef;
  existingIds: string[];
  saving: boolean;
  error: string;
  clearError: () => void;
  onSave: () => void;
  onClose: () => void;
  isNew: boolean;
}) {
  const universe = useStore((s) => s.status?.universe ?? "");
  const selected = useStore((s) => s.selected);
  const config = useQuery({ queryKey: ["config"], queryFn: api.config });
  const capital = config.data?.risk.capitalUsdt ?? 100000;
  const [symbol, setSymbol] = useState<string>();
  const [range, setRange] = useState<BtRangeKey>("2000b");
  const [replay, setReplay] = useState<EventReplay>();
  const [execution, setExecution] = useState<PreviewOptions["execution"]>();
  const [tail, setTail] = useState(0);
  const requiresEvents = needsReplay(draft);
  const eventReplay = requiresEvents && (replay?.mode !== "sampled" || canSample(draft)) ? replay : undefined;
  const missingReplay = requiresEvents && !eventReplay;
  const defaultSymbol = draft.scope.type === "symbol" ? draft.scope.symbols?.[0] : selected;
  const times = eventReplay && eventRange(eventReplay, draft.timeframe, tail);
  const options = { universe, symbol: symbol ?? (defaultSymbol || selected || "BTCUSDT"), range, capital, execution, eventReplay, replayTailBars: times ? tail : undefined };
  const preview = useMutation({
    gcTime: 0,
    mutationFn: async (input: { draft: StrategyDef; universe: string; options?: PreviewOptions }) => {
      if (input.options) return backtestDraft(input.draft, existingIds, input.options);
      return validateDraft(input.draft, existingIds);
    },
  });
  const run = (backtest: boolean) => {
    clearError();
    preview.mutate({ draft, universe, options: backtest ? options : undefined });
  };
  const checked = preview.variables;
  const stale = checked && (checked.universe !== universe || isPreviewStale(checked, draft, options));
  const result = preview.data && "metrics" in preview.data ? preview.data : undefined;
  const message = error || preview.error?.message;
  const location = message && errorLocation(message);
  const hint = message && compilerHint(message);
  const disabled = saving || preview.isPending;
  const market = marketLabels[universe] || universe || "等待市场";
  return (
    <div className="px-2 sm:px-4 py-2 border-t border-line2 bg-panel shrink-0 max-h-[46%] overflow-y-auto space-y-2 text-[11px]">
      {(message || preview.isSuccess) && (
        <div role="status" className="flex items-start gap-2 max-h-[18vh] overflow-auto bg-panel2 px-2.5 py-1.5">
          <div className="flex-1 min-w-0 space-y-1 leading-relaxed">
            {!error && stale && <div className="text-warn font-semibold">结果已过期，请重新{checked.options ? "回测" : "校验"}。</div>}
            {message ? (
              <div className="text-danger whitespace-pre-wrap [overflow-wrap:anywhere]">
                {location && <Button variant="outline" className="mr-2" size="xs" onClick={() =>
                  ((location.target && document.getElementById("strategy-" + location.target)) || document.getElementById("strategy-" + location.id))
                    ?.scrollIntoView({ block: "start" })
                }>定位到{location.label}</Button>}
                {hint ? <>{hint}<div className="text-muted">{message}</div></> : message}
              </div>
            ) : result ? (
              <>
                <div className="flex flex-wrap gap-x-3 tabular-nums">
                  <span className="font-medium">{result.symbol} · {result.interval} · {result.bars} 根</span>
                  <span className={result.metrics.totalReturnPct >= 0 ? "text-up" : "text-down"}>
                    总收益 {result.metrics.totalReturnPct.toFixed(2)}%
                  </span>
                  <span>最大回撤 {result.metrics.maxDrawdownPct.toFixed(2)}%</span>
                  <span>胜率 {result.metrics.winRatePct.toFixed(2)}%</span>
                  <span>交易 {result.metrics.tradeCount} 笔</span>
                  <ExecutionSummary result={result} />
                  {result.metrics.tradeCount < 10 && <span className="text-warn">样本不足 10 笔</span>}
                  {result.openAtEnd && <span className="text-warn">{backtestEndNote(result)}</span>}
                </div>
              </>
            ) : !stale && <span className="text-ok">草稿校验通过</span>}
            {!message && !stale && preview.data?.warnings?.map((w, i) => (
              <div key={i} className="text-warn [overflow-wrap:anywhere]">{w}</div>
            ))}
          </div>
          <Button size="icon" variant="ghost" className="h-5 w-5" title="收起结果"
            onClick={() => { clearError(); preview.reset(); }}><X size={13} /></Button>
        </div>
      )}
      {result && !message && !stale && <MarketSnapshotPanel snapshot={result.marketSnapshot} symbol={result.symbol} />}
      {result && !message && !stale && <EventTradeTimes trades={result.trades} />}
      {result && !message && !stale && <WorkflowTrace report={result} />}
      <ReplaySettings value={execution} onChange={setExecution} />
      {requiresEvents && <EventReplayInput draft={draft} value={eventReplay} onChange={file => {
        setReplay(file);
        setTail(0);
        if (file?.mode === "events") setSymbol(file.events[0].symbol);
      }} />}
      {times && <div className="flex items-center flex-wrap gap-2 text-muted">
        <span>{fmtTaipeiFull(times.startTime)} – {fmtTaipeiFull(times.endTime)} · UTC+8</span>
        <label className="flex items-center gap-1">末条事件后再回放
          <Input type="number" aria-label="延长回放根数" min="0" max="14999" value={tail} className="h-6 w-20 text-[11px]"
            onChange={e => setTail(Math.min(14999, Math.max(0, Math.trunc(Number(e.target.value)))))} /> 根主周期 K 线
        </label>
      </div>}
      <div className="flex items-center gap-2 flex-wrap">
        <Button size="sm" variant="outline" disabled={disabled} onClick={() => run(false)}>
          <CheckCheck size={13} /> {preview.isPending && !checked?.options ? "校验中…" : "校验草稿"}
        </Button>
        <div className="flex items-center gap-1.5 sm:gap-2 min-w-0 max-sm:order-first max-sm:w-full">
          <span className="text-muted sm:border-l border-line sm:pl-2 shrink-0">{market} · {draft.timeframe}</span>
          <Input aria-label="回测标的" className="h-7 min-w-0 sm:w-28 text-[11px]" placeholder="回测标的" value={options.symbol}
            onChange={(e) => setSymbol(e.target.value.trim().toUpperCase())} />
          {eventReplay?.mode !== "events" && <select aria-label="回测区间" className={selCls + " h-7"} value={range} onChange={(e) => setRange(e.target.value as BtRangeKey)}>
            {BT_RANGE_OPTS.filter((r) => r.key !== "custom").map((r) => <option value={r.key} key={r.key}>{r.label}</option>)}
          </select>}
          <Button size="sm" variant="secondary" disabled={disabled || missingReplay || !universe || !options.symbol} onClick={() => run(true)}>
            <Play size={12} /> {preview.isPending && checked?.options ? "回测中…" : "草稿回测"}
          </Button>
        </div>
        <PortfolioPreview draft={draft} existingIds={existingIds} options={options} market={config.data?.market} disabled={disabled || missingReplay} />
        <div className="ml-auto flex items-center gap-2">
          <Button size="sm" variant="outline" onClick={onClose}>关闭</Button>
          <Button size="sm" disabled={disabled} onClick={() => { preview.reset(); onSave(); }}>
            {saving ? "保存中…" : isNew ? "创建策略" : "保存策略"}
          </Button>
        </div>
      </div>
      <div className="flex flex-wrap items-center justify-between gap-x-2 text-faint text-[10px]">
        <span>校验和草稿回测不会保存或下单。初始资金 {capital.toLocaleString()} USDT · 费率 0.1%</span>
        <span className="hidden sm:inline">{isNew ? "新策略默认停用" : "当前版本 v" + draft.version}</span>
      </div>
    </div>
  );
}
