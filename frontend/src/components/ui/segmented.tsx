import type { ReactNode } from "react";
import { cn } from "../../lib/utils";

// 全站统一分段控件：替代此前页头市场切换/日志页签/缩放按钮等三处重复实现。
// variant="primary"：描边容器 + 强调色填充（页头一级切换）；variant="subtle"：弱填充页签（面板内次级切换）。

export interface SegmentedOption<T extends string> {
  value: T;
  label: ReactNode;
  disabled?: boolean;
}

export function Segmented<T extends string>({
  options,
  value,
  onChange,
  variant = "subtle",
  ariaLabel,
  disabled = false,
  className
}: {
  options: SegmentedOption<T>[];
  value: T;
  onChange: (v: T) => void;
  variant?: "primary" | "subtle";
  ariaLabel?: string;
  disabled?: boolean;
  className?: string;
}) {
  const primary = variant === "primary";
  return (
    <div
      role="group"
      aria-label={ariaLabel}
      className={cn(
        primary ? "inline-flex items-center border border-line2 shrink-0" : "inline-flex items-center gap-1 shrink-0",
        className
      )}
    >
      {options.map((o) => {
        const active = o.value === value;
        return (
          <button
            key={o.value}
            type="button"
            aria-pressed={active}
            disabled={disabled || o.disabled}
            onClick={() => onChange(o.value)}
            className={cn(
              "cursor-pointer transition-colors disabled:opacity-50 disabled:cursor-not-allowed whitespace-nowrap select-none",
              primary
                ? cn("h-7 px-2 text-[11px] tracking-wide", active ? "bg-accent text-black font-bold" : "text-muted hover:bg-panel2 hover:text-body")
                : cn("px-2.5 py-1 text-xs font-medium", active ? "bg-active text-primary" : "text-muted hover:text-body")
            )}
          >
            {o.label}
          </button>
        );
      })}
    </div>
  );
}
