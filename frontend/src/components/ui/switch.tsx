import { cn } from "../../lib/utils";

export function Switch({ checked, onChange, disabled }: { checked: boolean; onChange: (v: boolean) => void; disabled?: boolean }) {
  return (
    <button
      type="button"
      role="switch"
      aria-checked={checked}
      disabled={disabled}
      onClick={() => onChange(!checked)}
      className={cn(
        "relative inline-flex h-4 w-8 shrink-0 cursor-pointer items-center border transition-colors disabled:opacity-40",
        checked ? "bg-accent border-accent" : "bg-raised border-line2"
      )}
    >
      <span
        className={cn(
          "absolute top-px h-[14px] w-[14px] bg-white transition-all",
          checked ? "left-[17px]" : "left-px"
        )}
      />
    </button>
  );
}
