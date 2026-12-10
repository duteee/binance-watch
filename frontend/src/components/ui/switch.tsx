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
        checked ? "bg-[#0ecb81] border-[#0ecb81]" : "bg-[#1e242c] border-[#2b3139]"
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
