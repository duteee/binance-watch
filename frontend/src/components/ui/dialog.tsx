import { useLayoutEffect, useRef, type ReactNode } from "react";
import { X } from "lucide-react";
import { cn } from "../../lib/utils";
import { Button } from "./button";

// 原生模态层负责遮罩、焦点和背景隔离。复杂工作台可以保留自己的标题栏。
// 未传 onDismiss 时只允许通过窗口内的显式操作关闭。
export function ModalSurface({ title, className, onDismiss, children }: {
  title: string;
  className?: string;
  onDismiss?: () => void;
  children: ReactNode;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  useLayoutEffect(() => {
    const dialog = ref.current!;
    dialog.showModal();
    return () => dialog.close();
  }, []);

  return <dialog ref={ref} aria-label={title} aria-modal="true"
    className={cn("terminal-dialog m-auto w-full overflow-auto overscroll-contain border border-line2 bg-panel p-0 text-primary shadow-2xl backdrop:bg-black/70", className)}
    onCancel={event => {
      // Esc 一次只关闭最上层的窗口。
      event.preventDefault();
      event.stopPropagation();
      onDismiss?.();
    }}
    onClick={event => {
      if (!onDismiss || event.target !== event.currentTarget) return;
      const box = event.currentTarget.getBoundingClientRect();
      const { clientX: x, clientY: y } = event;
      if (x < box.left || x >= box.right || y < box.top || y >= box.bottom) onDismiss();
    }}
  >{children}</dialog>;
}

export function Dialog({
  open,
  onClose,
  title,
  children,
  footer,
  widthClass = "w-[420px]",
  scrollBody = false
}: {
  open: boolean;
  onClose: () => void;
  title: string;
  children: ReactNode;
  footer?: ReactNode;
  widthClass?: string;
  scrollBody?: boolean;
}) {
  if (!open) return null;
  return (
    <ModalSurface title={title} onDismiss={onClose}
      className={cn(scrollBody && "open:flex open:flex-col", widthClass)}
    >
      <div className="flex items-center justify-between gap-3 px-4 h-11 shrink-0 border-b border-line">
        <div className="text-[11px] font-bold tracking-[0.14em] uppercase">{title}</div>
        <Button variant="ghost" size="icon" aria-label={"关闭" + title} onClick={onClose} className="shrink-0">
          <X className="w-4 h-4" />
        </Button>
      </div>
      <div className={cn("px-4 py-3", scrollBody && "min-h-0 overflow-y-auto")}>{children}</div>
      {footer ? <div className="px-4 py-3 border-t border-line flex gap-2 justify-end">{footer}</div> : null}
    </ModalSurface>
  );
}
