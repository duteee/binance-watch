import { forwardRef, type InputHTMLAttributes } from "react";
import { cn } from "../../lib/utils";

export const Input = forwardRef<HTMLInputElement, InputHTMLAttributes<HTMLInputElement>>(
  ({ className, ...props }, ref) => (
    <input
      ref={ref}
      className={cn(
        "h-7 w-full border border-[#2b3139] bg-[#0e1116] px-2 text-xs text-slate-100 placeholder:text-[#5e6673] outline-none focus:border-[#f0b90b] focus:ring-1 focus:ring-[#f0b90b]/25 transition-colors",
        className
      )}
      {...props}
    />
  )
);
Input.displayName = "Input";

export function Label({ className, ...props }: { className?: string } & React.LabelHTMLAttributes<HTMLLabelElement>) {
  return <label className={cn("block text-[10px] font-semibold uppercase tracking-[0.12em] text-[#848e9c] mb-1", className)} {...props} />;
}
