import type { ReactNode } from "react";
import { cn } from "../../lib/utils";

// 轻量 Tooltip：纯 CSS group-hover / focus-within 显隐（带 150ms 延迟），键盘聚焦同样可见。
// placement 默认在上方；位于页面顶部/表头等上方无空间处用 "bottom" 避免被裁剪。
export function Tooltip({
  label,
  placement = "top",
  children,
  className
}: {
  label: string;
  placement?: "top" | "bottom";
  children: ReactNode;
  className?: string;
}) {
  return (
    <span className={cn("group relative inline-flex", className)}>
      <span
        className={cn(
          "pointer-events-none absolute left-1/2 z-50 -translate-x-1/2 whitespace-nowrap border border-line2 bg-raised px-1.5 py-0.5 text-[10px] leading-relaxed text-body opacity-0 shadow-lg transition-opacity duration-150 delay-150 group-hover:opacity-100 group-focus-within:opacity-100",
          placement === "bottom" ? "top-full mt-1.5" : "bottom-full mb-1.5"
        )}
      >
        {label}
      </span>
      {children}
    </span>
  );
}
