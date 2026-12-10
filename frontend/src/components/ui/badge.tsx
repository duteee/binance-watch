import type { HTMLAttributes } from "react";
import { cn } from "../../lib/utils";

type Tone = "default" | "up" | "down" | "warn" | "accent" | "muted";

const tones: Record<Tone, string> = {
  default: "bg-[#1e242c] text-slate-300 border-[#2b3139]",
  up: "bg-[#0ecb81]/10 text-[#0ecb81] border-[#0ecb81]/30",
  down: "bg-[#f6465d]/10 text-[#f6465d] border-[#f6465d]/30",
  warn: "bg-[#f0b90b]/10 text-[#f0b90b] border-[#f0b90b]/35",
  accent: "bg-[#4da3ff]/10 text-[#6cb3f5] border-[#4da3ff]/30",
  muted: "bg-white/[0.04] text-[#848e9c] border-[#21262e]"
};

export function Badge({ tone = "default", className, ...props }: HTMLAttributes<HTMLSpanElement> & { tone?: Tone }) {
  return (
    <span
      className={cn("inline-flex items-center gap-1 px-1.5 py-px text-[10px] font-semibold tracking-wide uppercase border leading-[14px]", tones[tone], className)}
      {...props}
    />
  );
}
