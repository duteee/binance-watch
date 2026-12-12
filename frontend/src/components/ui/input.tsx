import { forwardRef, type InputHTMLAttributes } from "react";
import { cn } from "../../lib/utils";

export const Input = forwardRef<HTMLInputElement, InputHTMLAttributes<HTMLInputElement>>(
  ({ className, ...props }, ref) => (
    <input
      ref={ref}
      className={cn(
        "h-7 w-full border border-line2 bg-input px-2 text-xs text-primary placeholder:text-faint outline-none focus:border-accent focus:ring-1 focus:ring-accent/25 transition-colors",
        className
      )}
      {...props}
    />
  )
);
Input.displayName = "Input";

export function Label({ className, ...props }: { className?: string } & React.LabelHTMLAttributes<HTMLLabelElement>) {
  return <label className={cn("block text-[10px] font-semibold uppercase tracking-[0.12em] text-muted mb-1", className)} {...props} />;
}
