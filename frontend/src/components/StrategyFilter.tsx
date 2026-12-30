import { useId, useMemo, useRef } from "react";
import { ChevronDown, ListFilter } from "lucide-react";
import { strategyKey, strategyLabel } from "../lib/tradeMetrics";
import type { TradeRecord } from "../lib/types";
import { cn } from "../lib/utils";

export function StrategyFilter({ trades, selected, onChange }: {
  trades: TradeRecord[];
  selected: string[];
  onChange: (keys: string[]) => void;
}) {
  const id = useId();
  const button = useRef<HTMLButtonElement>(null);
  const options = useMemo(() => {
    const groups = new Map<string, { label: string; id?: string; count: number }>();
    for (const trade of trades) {
      const key = strategyKey(trade);
      const row = groups.get(key);
      if (row) row.count++;
      else groups.set(key, { label: strategyLabel(trade), id: trade.strategyId, count: 1 });
    }
    return groups;
  }, [trades]);
  const label = !selected.length ? "全部策略" : selected.length === 1
    ? options.get(selected[0])?.label ?? "已选 1 项" : "已选 " + selected.length + " 项";

  function position(menu: HTMLDivElement) {
    const anchor = button.current!;
    const rect = anchor.getBoundingClientRect();
    const scale = rect.height / anchor.offsetHeight;
    const below = innerHeight - rect.bottom;
    const above = below < 220 && rect.top > below;
    menu.style.left = Math.max(6, Math.min(rect.left / scale, innerWidth / scale - 250)) + "px";
    menu.style.top = above ? "auto" : (rect.bottom / scale + 4) + "px";
    menu.style.bottom = above ? (below + rect.height) / scale + 4 + "px" : "auto";
    menu.style.maxHeight = Math.min(310, (above ? rect.top : below) / scale - 10) + "px";
  }

  return <>
    <button type="button" ref={button} popoverTarget={id} aria-label="按策略筛选" title={label}
      className={cn("inline-flex items-center gap-1 border px-2 h-7 w-28 shrink-0 text-[11px] cursor-pointer hover:bg-panel2",
        selected.length ? "border-accent/60 text-accent-hover bg-accent/5" : "border-line2 text-body")}>
      <ListFilter className="size-3 shrink-0" /><span className="truncate">{label}</span><ChevronDown className="ml-auto size-3 shrink-0" />
    </button>
    <div id={id} popover="auto" role="group" aria-label="策略多选"
      onBeforeToggle={e => { if (e.newState === "open") position(e.currentTarget); }}
      className="fixed m-0 w-[244px] overflow-auto border border-line2 bg-raised text-body text-[11px] shadow-2xl">
      <div className="sticky top-0 flex items-center justify-between border-b border-line2 bg-panel2 py-2 px-2.5">
        <span>按策略筛选 · 可多选</span>
        <button type="button" onClick={() => onChange([])} disabled={!selected.length}
          className="text-accent-hover cursor-pointer disabled:text-faint disabled:cursor-default">全部策略</button>
      </div>
      {Array.from(options, ([key, opt]) => (
        <label key={key} className="flex items-center gap-2 cursor-pointer hover:bg-active py-1.5 px-2.5">
          <input type="checkbox" className="accent-accent shrink-0" checked={selected.includes(key)} aria-label={opt.label}
            onChange={e => onChange(e.target.checked ? [...selected, key] : selected.filter(k => k !== key))} />
          <span className="min-w-0 [overflow-wrap:anywhere]">{opt.label}
            {opt.id && opt.id !== opt.label && <small className="block text-[10px] text-muted">{opt.id}</small>}
          </span>
          <span className="ml-auto text-muted tabular-nums">{opt.count}</span>
        </label>
      ))}
    </div>
  </>;
}
