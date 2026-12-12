import type { HTMLAttributes } from "react";
import { cn } from "../../lib/utils";

type Tone = "up" | "down" | "warn" | "info" | "muted";

const tones: Record<Tone, string> = {
  up: "bg-up/10 text-up border-up/30",
  down: "bg-down/10 text-down border-down/30",
  warn: "bg-warn/10 text-warn border-warn/35",
  info: "bg-info/10 text-info-soft border-info/30",
  muted: "bg-white/[0.04] text-muted border-line"
};

export function Badge({ tone, className, ...props }: HTMLAttributes<HTMLSpanElement> & { tone: Tone }) {
  return (
    <span
      className={cn("inline-flex items-center gap-1 px-1.5 py-px text-[10px] font-semibold tracking-wide uppercase border leading-[14px]", tones[tone], className)}
      {...props}
    />
  );
}
