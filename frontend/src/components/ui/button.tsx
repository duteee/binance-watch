import { forwardRef, type ButtonHTMLAttributes } from "react";
import { cn } from "../../lib/utils";

type Variant = "default" | "destructive" | "outline" | "ghost" | "secondary";
type Size = "default" | "sm" | "xs" | "icon";

const variants: Record<Variant, string> = {
  default: "bg-accent text-black font-bold hover:bg-accent-hover disabled:bg-raised disabled:text-faint",
  destructive: "bg-danger text-white font-semibold hover:bg-danger-hover disabled:bg-raised disabled:text-faint",
  outline: "border border-line2 bg-transparent hover:bg-panel2 text-body",
  ghost: "hover:bg-panel2 text-body",
  secondary: "bg-raised text-body hover:bg-active border border-line2"
};

const sizes: Record<Size, string> = {
  default: "h-8 px-3 text-xs",
  sm: "h-7 px-2 text-[11px]",
  xs: "h-5 px-1.5 text-[10px]",
  icon: "h-7 w-7"
};

interface ButtonProps extends ButtonHTMLAttributes<HTMLButtonElement> {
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
