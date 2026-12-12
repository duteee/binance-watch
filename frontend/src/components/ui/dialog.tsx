import { useEffect, useRef, type ReactNode } from "react";
import { X } from "lucide-react";
import { cn } from "../../lib/utils";
import { Button } from "./button";

// Dialog 原生 <dialog> 弹窗：showModal 自带焦点陷阱与背景遮罩，Esc/点遮罩关闭，
// 替代手写遮罩层与全局 keydown 监听。标题栏 + 内容区 + 可选页脚。
export function Dialog({
  open,
  onClose,
  title,
  children,
  footer,
  widthClass = "w-[420px]"
}: {
  open: boolean;
  onClose: () => void;
  title: string;
  children: ReactNode;
  footer?: ReactNode;
  widthClass?: string;
}) {
  const ref = useRef<HTMLDialogElement>(null);

  useEffect(() => {
    const dlg = ref.current;
    if (!dlg) return;
    if (open && !dlg.open) dlg.showModal();
    else if (!open && dlg.open) dlg.close();
  }, [open]);

  if (!open) return null;
  return (
    <dialog
      ref={ref}
      aria-label={title}
      onCancel={(e) => {
        e.preventDefault();
        onClose();
      }}
      onClick={(e) => {
        if (e.target === ref.current) onClose();
      }}
      className={cn("m-auto max-h-[92vh] w-full overflow-auto border border-line2 bg-panel p-0 text-primary shadow-2xl max-w-[94vw] backdrop:bg-black/70", widthClass)}
    >
      <div className="flex items-center justify-between gap-3 px-4 h-11 border-b border-line">
        <div className="text-[11px] font-bold tracking-[0.14em] uppercase">{title}</div>
        <Button variant="ghost" size="icon" onClick={onClose} className="shrink-0">
          <X className="w-4 h-4" />
        </Button>
      </div>
      <div className="px-4 py-3">{children}</div>
      {footer ? <div className="px-4 py-3 border-t border-line flex gap-2 justify-end">{footer}</div> : null}
    </dialog>
  );
}
