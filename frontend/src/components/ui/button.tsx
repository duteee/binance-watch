import { forwardRef, type ButtonHTMLAttributes } from "react";
import { cn } from "../../lib/utils";

type Variant = "default" | "destructive" | "outline" | "ghost" | "secondary";
type Size = "default" | "sm" | "xs" | "icon";

const variants: Record<Variant, string> = {
  default: "bg-[#f0b90b] text-black font-bold hover:bg-[#f8d33a] disabled:bg-[#3a3421] disabled:text-[#8a7a3c]",
  destructive: "bg-[#f6465d] text-white font-semibold hover:bg-[#ff5c74] disabled:bg-[#3d1a22] disabled:text-[#8a4a56]",
  outline: "border border-[#2b3139] bg-transparent hover:bg-[#1a1e24] text-slate-200",
  ghost: "hover:bg-[#1a1e24] text-slate-300",
  secondary: "bg-[#1e242c] text-slate-200 hover:bg-[#262c35] border border-[#2b3139]"
};

const sizes: Record<Size, string> = {
  default: "h-8 px-3 text-xs",
  sm: "h-7 px-2 text-[11px]",
  xs: "h-5 px-1.5 text-[10px]",
  icon: "h-7 w-7"
};

export interface ButtonProps extends ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: Variant;
  size?: Size;
}

export const Button = forwardRef<HTMLButtonElement, ButtonProps>(
  ({ className, variant = "default", size = "default", type = "button", ...props }, ref) => (
    <button
      ref={ref}
      type={type}
      className={cn(
        "inline-flex items-center justify-center gap-1.5 font-medium tracking-wide transition-colors cursor-pointer select-none disabled:opacity-60 disabled:cursor-not-allowed whitespace-nowrap",
        variants[variant],
        sizes[size],
        className
      )}
      {...props}
    />
  )
);
Button.displayName = "Button";
