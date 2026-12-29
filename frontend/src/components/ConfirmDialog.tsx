import type { ReactNode } from "react";
import { TriangleAlert } from "lucide-react";
import { Button } from "./ui/button";
import { Dialog } from "./ui/dialog";

// 操作对象与影响分开展示，长名称和标识符可在窄屏换行。
export default function ConfirmDialog({
  open,
  title,
  subject,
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
  subject?: ReactNode;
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
      scrollBody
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
      <div className="flex items-start gap-3 text-xs leading-relaxed text-body whitespace-normal [overflow-wrap:anywhere]">
        {danger && <TriangleAlert aria-hidden size={18} className="mt-0.5 shrink-0 text-danger" />}
        <div className="min-w-0">
          {subject && <div className="mb-1.5 font-semibold text-primary">{subject}</div>}
          {description}
        </div>
      </div>
    </Dialog>
  );
}
