import { useMemo } from "react";
import { cn } from "../lib/utils";

// Equal spacing represents sequence, independent of elapsed wall time.
export function ValueCurve({ data, baseline, index, select, format, label, ariaLabel, heightClass }: {
  data: number[];
  baseline: number;
  index: number;
  select: (index: number) => void;
  format: (value: number) => string;
  label: string;
  ariaLabel: string;
  heightClass: string;
}) {
  const graph = useMemo(() => {
    let low = baseline, high = low;
    for (const row of data) {
      low = Math.min(low, row);
      high = Math.max(high, row);
    }
    const y = (v: number) => low === high ? 50 : 96 - 92 * (v - low) / (high - low);
    const x = (i: number) => data.length < 2 ? 50 : 100 * i / (data.length - 1);
    const line = data.map((row, i) => x(i).toFixed(4) + "," + y(row).toFixed(3)).join(" ");
    return { low, high, x, y, line };
  }, [baseline, data]);
  if (!data.length) return null;
  const cursor = graph.x(index);
  return (
    <div className="flex gap-2">
      <div className={cn("relative flex-1 min-w-0 focus-within:ring-1 focus-within:ring-accent", heightClass)}>
        <svg aria-hidden className="absolute inset-0 w-full h-full" viewBox="0 0 100 100" preserveAspectRatio="none">
          {[4, 50, 96].map((y) => <line key={y} x1="0" x2="100" y1={y} y2={y} stroke="var(--c-line2)" vectorEffect="non-scaling-stroke" />)}
          <line x1="0" x2="100" y1={graph.y(baseline)} y2={graph.y(baseline)}
            stroke="var(--c-muted)" strokeDasharray="3 4" vectorEffect="non-scaling-stroke" />
          <polygon points={"0,100 " + graph.line + " 100,100"} fill="var(--c-accent)" opacity=".07" />
          <polyline points={graph.line} fill="none" stroke="var(--c-accent)" strokeWidth="1.75" strokeLinejoin="round" vectorEffect="non-scaling-stroke" />
          <line x1={cursor} x2={cursor} y1="0" y2="100" stroke="var(--c-muted)" vectorEffect="non-scaling-stroke" />
        </svg>
        <span className="absolute size-1.5 bg-accent -translate-1/2" style={{ left: cursor + "%", top: graph.y(data[index]) + "%" }} />
        <input aria-label={ariaLabel} aria-valuetext={label} type="range" min="0" max={data.length - 1} value={index}
          className="absolute inset-0 w-full h-full opacity-0 cursor-crosshair"
          onChange={(e) => select(Number(e.target.value))}
          onPointerMove={(e) => {
            if (e.pointerType !== "mouse" || e.buttons) return;
            const bounds = e.currentTarget.getBoundingClientRect();
            const t = Math.max(0, Math.min(1, (e.clientX - bounds.left) / Math.max(1, bounds.width)));
            select(Math.round(t * (data.length - 1)));
          }} />
      </div>
      <div className="flex flex-col justify-between text-muted text-right">
        <span>{format(graph.high)}</span><span>{format(graph.low)}</span>
      </div>
    </div>
  );
}
