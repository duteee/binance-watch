import { createContext, useContext } from "react";
import { radarItems, type RadarField } from "../lib/radar";
import type { RadarReading } from "../lib/types";
import { Badge } from "./ui/badge";
import { cn } from "../lib/utils";

export const OpenRadar = createContext<(field?: RadarField) => void>(() => {});

export function RadarLinks({ reading, compact = false }: { reading: RadarReading; compact?: boolean }) {
  const open = useContext(OpenRadar);
  return <div className={cn("mt-1 flex gap-1", compact ? "max-w-48 flex-wrap" : "flex-col")}>
    {radarItems(reading).map(({ label, field, rule, detail, hint }) => (
      <button key={label} type="button" aria-label={"调整" + label} aria-haspopup="dialog"
        className="group flex min-w-0 cursor-pointer items-start gap-1.5 text-left text-[10px] tabular-nums text-muted hover:text-body"
        title={[hint, "调整当前规则"].filter(Boolean).join(" · ")}
        onClick={event => { event.stopPropagation(); open(field); }}>
        <Badge tone={rule === "drop" ? "down" : "warn"} className="normal-case shrink-0 group-hover:border-accent">{label}</Badge>
        {!compact && detail && <span className="leading-4 break-words">{detail}</span>}
      </button>
    ))}
  </div>;
}
