import { useRef, useState } from "react";
import { cn } from "../lib/utils";

// ResizeSplitter 可拖拽分隔条：按下并捕获指针，移动时以客户端坐标回调父级换算新尺寸。
export default function ResizeSplitter({
  orientation,
  onMove
}: {
  orientation: "vertical" | "horizontal";
  onMove: (clientX: number, clientY: number) => void;
}) {
  const draggingRef = useRef(false);
  const [dragging, setDragging] = useState(false);
  const vertical = orientation === "vertical";

  const endDrag = (e: React.PointerEvent<HTMLDivElement>) => {
    draggingRef.current = false;
    setDragging(false);
    try {
      e.currentTarget.releasePointerCapture(e.pointerId);
    } catch {
      /* 已释放 */
    }
  };

  return (
    <div
      role="separator"
      aria-orientation={vertical ? "vertical" : "horizontal"}
      className={cn(
        "group flex shrink-0 items-center justify-center touch-none select-none",
        vertical ? "w-[7px] cursor-col-resize" : "h-[7px] w-full cursor-row-resize"
      )}
      onPointerDown={(e) => {
        e.preventDefault();
        draggingRef.current = true;
        setDragging(true);
        e.currentTarget.setPointerCapture(e.pointerId);
      }}
      onPointerMove={(e) => {
        if (draggingRef.current) onMove(e.clientX, e.clientY);
      }}
      onPointerUp={endDrag}
      onPointerCancel={endDrag}
    >
      <div
        className={cn(
          vertical ? "h-8 w-[3px]" : "h-[3px] w-8",
          dragging ? "bg-accent" : "bg-line2 group-hover:bg-accent"
        )}
      />
    </div>
  );
}
