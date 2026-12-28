import type { ReactNode } from "react";
import { Button } from "./ui/button";
import { Dialog } from "./ui/dialog";

// ConfirmDialog 全站统一确认弹窗：替代 window.confirm，视觉与终端风格一致（直角/黑金）。
export default function ConfirmDialog({
  open,
  title,
  description,
  confirmText = "确认",
  danger = false,
  loading = false,
  disabled = false,
  onConfirm,
  onClose
}: {
  open: boolean;
  title: string;
  description: ReactNode;
  confirmText?: string;
  danger?: boolean;
  loading?: boolean;
  disabled?: boolean;
  onConfirm: () => void;
  onClose: () => void;
}) {
  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={title}
      footer={
        <>
          <Button variant="outline" onClick={onClose} disabled={loading}>
            取消
          </Button>
          <Button variant={danger ? "destructive" : "default"} onClick={onConfirm} disabled={loading || disabled}>
            {loading ? "处理中…" : confirmText}
          </Button>
        </>
      }
    >
      <p className="text-xs leading-relaxed text-body whitespace-normal [overflow-wrap:anywhere]">{description}</p>
    </Dialog>
  );
}
