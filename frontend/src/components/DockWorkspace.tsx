import { Fragment, lazy, Suspense, useCallback, useEffect, useRef, useState } from "react";
import { Activity, ArrowDownToLine, Crosshair, Flame, GripVertical, Minus, Maximize2, Minimize2, PictureInPicture2, ScrollText, Wallet, X } from "lucide-react";
import {
  BUILTIN_PRESETS,
  findLeaf,
  useLayoutStore,
  type DockNode,
  type DropZone,
  type FloatWin,
  type PanelId,
  type SplitNode
} from "../lib/layoutStore";
import ActivePoolPanel from "./ActivePoolPanel";
import WatchlistPanel from "./WatchlistPanel";
import PositionsPanel from "./PositionsPanel";
import LogsPanel from "./LogsPanel";
import { ModalSurface } from "./ui/dialog";
import { useStore } from "../lib/store";
import { cn } from "../lib/utils";

const ChartPanel = lazy(() => import("./ChartPanel"));

export const PANEL_META: Record<PanelId, { title: string; icon: typeof Activity }> = {
  active: { title: "活跃目标池", icon: Flame },
  watchlist: { title: "币种监控", icon: Crosshair },
  chart: { title: "走势图 / 回测", icon: Activity },
  positions: { title: "当前持仓", icon: Wallet },
  logs: { title: "复盘与日志", icon: ScrollText }
};
export const PANEL_IDS = Object.keys(PANEL_META) as PanelId[];

function PanelBody({ panel }: { panel: PanelId }) {
  if (panel === "active") return <ActivePoolPanel />;
  if (panel === "watchlist") return <WatchlistPanel />;
  if (panel === "chart") {
    return (
      <Suspense fallback={<div className="flex h-full items-center justify-center bg-panel text-xs text-muted">K 线图加载中…</div>}>
        <ChartPanel embedded />
      </Suspense>
    );
  }
  if (panel === "positions") return <PositionsPanel embedded />;
  return <LogsPanel embedded />;
}

interface DragState {
  panel: PanelId;
  x: number;
  y: number;
  targetLeafId: string | null;
  zone: DropZone;
}

function zoneFromPoint(rect: DOMRect, x: number, y: number): DropZone {
  const rx = (x - rect.left) / Math.max(1, rect.width);
  const ry = (y - rect.top) / Math.max(1, rect.height);
  const edge = 0.22;
  if (rx < edge) return "left";
  if (rx > 1 - edge) return "right";
  if (ry < edge) return "top";
  if (ry > 1 - edge) return "bottom";
  return "center";
}

const ZONE_LABEL: Record<DropZone, string> = {
  center: "并入页签",
  left: "停靠左侧",
  right: "停靠右侧",
  top: "停靠顶部",
  bottom: "停靠底部"
};

function LeafView({
  node,
  drag,
  onHeaderDown
}: {
  node: Extract<DockNode, { kind: "leaf" }>;
  drag: DragState | null;
  onHeaderDown: (panel: PanelId, leafId: string, e: React.PointerEvent) => void;
}) {
  const locked = useLayoutStore((s) => s.locked);
  const setActiveTab = useLayoutStore((s) => s.setActiveTab);
  const closePanel = useLayoutStore((s) => s.closePanel);
  const floatPanel = useLayoutStore((s) => s.floatPanel);
  const maximizedLeaf = useLayoutStore((s) => s.maximizedLeaf);
  const setMaximizedLeaf = useLayoutStore((s) => s.setMaximizedLeaf);
  const isMax = maximizedLeaf === node.id;
  const active = node.tabs.includes(node.active) ? node.active : node.tabs[0];
  const Meta = PANEL_META[active];
  const Icon = Meta.icon;
  const showDrop = !!drag && drag.targetLeafId === node.id && drag.panel !== active;

  return (
    <div data-dock-leaf={node.id} className="relative flex h-full min-h-0 min-w-0 flex-col border border-line bg-panel">
      <div
        className={cn(
          "@container/header flex h-[30px] shrink-0 select-none items-stretch border-b border-line bg-input",
          !locked && "cursor-grab active:cursor-grabbing"
        )}
        onPointerDown={(e) => onHeaderDown(active, node.id, e)}
        onDoubleClick={() => { if (!locked) setMaximizedLeaf(isMax ? null : node.id); }}
        title={locked ? "布局已锁定" : "拖动移动窗口 · 拖到其他窗口边缘可吸附停靠 · 双击最大化"}
      >
        <span className="flex items-center pl-1.5 text-faint">
          <GripVertical className="h-3.5 w-3.5" />
        </span>
        {node.tabs.length > 1 ? (
          <div className="flex min-w-0 items-stretch">
            {node.tabs.map((t) => {
              const M = PANEL_META[t];
              const TI = M.icon;
              return (
                <button
                  key={t}
                  type="button"
                  onClick={() => setActiveTab(node.id, t)}
                  className={cn(
                    "flex items-center gap-1 border-r border-line px-2 text-[11px] font-semibold cursor-pointer whitespace-nowrap",
                    t === active ? "bg-panel text-primary shadow-[inset_0_-2px_0_var(--c-accent)]" : "text-muted hover:bg-panel2 hover:text-body"
                  )}
                >
                  <TI className="h-3 w-3" />
                  {M.title}
                </button>
              );
            })}
          </div>
        ) : (
          <span className="flex min-w-0 items-center gap-1.5 px-1.5 text-[11px] font-bold tracking-wide text-body whitespace-nowrap">
            <Icon className="hidden h-3.5 w-3.5 text-accent @[184px]/header:block" />
            <span className="truncate">{Meta.title}</span>
          </span>
        )}
        <span className="ml-auto flex items-center gap-0.5 pr-1">
          <IconBtn title="弹出为浮动窗口" onClick={() => floatPanel(active)} disabled={locked}>
            <PictureInPicture2 className="h-3.5 w-3.5" />
          </IconBtn>
          <IconBtn title={isMax ? "还原" : "最大化"} onClick={() => setMaximizedLeaf(isMax ? null : node.id)} disabled={locked}>
            {isMax ? <Minimize2 className="h-3.5 w-3.5" /> : <Maximize2 className="h-3.5 w-3.5" />}
          </IconBtn>
          <IconBtn title="关闭窗口（可从上方工具栏重新打开）" onClick={() => closePanel(active)}>
            <X className="h-3.5 w-3.5" />
          </IconBtn>
        </span>
      </div>
      <div className="relative flex min-h-0 flex-1 flex-col overflow-hidden">
        <PanelBody panel={active} />
      </div>
      {showDrop && drag ? (
        <div className="pointer-events-none absolute inset-0 z-20">
          <div className={cn("absolute bg-accent/15 border-2 border-accent", zoneClass(drag.zone))} />
          <div className="absolute left-1/2 top-2 -translate-x-1/2 bg-accent px-2 py-0.5 text-[11px] font-bold text-black">
            {PANEL_META[drag.panel].title} → {ZONE_LABEL[drag.zone]}
          </div>
        </div>
      ) : null}
    </div>
  );
}

function zoneClass(z: DropZone): string {
  switch (z) {
    case "left": return "left-0 top-0 h-full w-[30%]";
    case "right": return "right-0 top-0 h-full w-[30%]";
    case "top": return "left-0 top-0 w-full h-[30%]";
    case "bottom": return "left-0 bottom-0 w-full h-[30%]";
    default: return "inset-[18%]";
  }
}

function IconBtn({
  children,
  title,
  onClick,
  disabled
}: {
  children: React.ReactNode;
  title: string;
  onClick: () => void;
  disabled?: boolean;
}) {
  return (
    <button
      type="button"
      title={title}
      disabled={disabled}
      onClick={(e) => { e.stopPropagation(); onClick(); }}
      onPointerDown={(e) => e.stopPropagation()}
      className="flex h-6 w-6 items-center justify-center text-muted hover:bg-panel2 hover:text-primary cursor-pointer disabled:opacity-30 disabled:pointer-events-none"
    >
      {children}
    </button>
  );
}

function SplitView({
  node,
  drag,
  onHeaderDown
}: {
  node: SplitNode;
  drag: DragState | null;
  onHeaderDown: (panel: PanelId, leafId: string, e: React.PointerEvent) => void;
}) {
  const locked = useLayoutStore((s) => s.locked);
  const resizeSplit = useLayoutStore((s) => s.resizeSplit);
  const boxRef = useRef<HTMLDivElement>(null);
  const row = node.dir === "row";

  const onSplitterDown = (idx: number) => (e: React.PointerEvent<HTMLDivElement>) => {
    if (locked) return;
    e.preventDefault();
    const el = e.currentTarget;
    el.setPointerCapture(e.pointerId);
    const move = (ev: PointerEvent) => {
      const rect = boxRef.current?.getBoundingClientRect();
      if (!rect || rect.width === 0 || rect.height === 0) return;
      const dim = row ? rect.width : rect.height;
      const posRatio = (row ? ev.clientX - rect.left : ev.clientY - rect.top) / dim;
      const before = node.sizes.slice(0, idx).reduce((a, b) => a + b, 0);
      const pair = (node.sizes[idx] ?? 0) + (node.sizes[idx + 1] ?? 0);
      const min = Math.max(0.06, 56 / dim);
      const nextA = Math.min(pair - min, Math.max(min, posRatio - before));
      const sizes = [...node.sizes];
      sizes[idx] = nextA;
      sizes[idx + 1] = pair - nextA;
      resizeSplit(node.id, sizes);
    };
    const up = () => {
      el.removeEventListener("pointermove", move);
      el.removeEventListener("pointerup", up);
      el.removeEventListener("pointercancel", up);
    };
    el.addEventListener("pointermove", move);
    el.addEventListener("pointerup", up);
    el.addEventListener("pointercancel", up);
  };

  return (
    <div ref={boxRef} className={cn("flex h-full min-h-0 min-w-0", row ? "flex-row" : "flex-col")}>
      {node.children.map((c, i) => (
        <Fragment key={c.id}>
          <div className="relative min-h-0 min-w-0" style={{ flex: String(node.sizes[i] ?? 1) + " 1 0%" }}>
            <div className="absolute inset-0 flex min-h-0 min-w-0 flex-col">
              <NodeView node={c} drag={drag} onHeaderDown={onHeaderDown} />
            </div>
          </div>
          {i < node.children.length - 1 ? (
            <div
              role="separator"
              aria-orientation={row ? "vertical" : "horizontal"}
              onPointerDown={onSplitterDown(i)}
              className={cn(
                "group flex shrink-0 touch-none select-none items-center justify-center",
                row ? "w-[7px] cursor-col-resize" : "h-[7px] w-full cursor-row-resize"
              )}
            >
              <div className={cn(row ? "h-8 w-[3px]" : "h-[3px] w-8", "bg-line2 group-hover:bg-accent")} />
            </div>
          ) : null}
        </Fragment>
      ))}
    </div>
  );
}

function NodeView({
  node,
  drag,
  onHeaderDown
}: {
  node: DockNode;
  drag: DragState | null;
  onHeaderDown: (panel: PanelId, leafId: string, e: React.PointerEvent) => void;
}) {
  if (node.kind === "leaf") return <LeafView node={node} drag={drag} onHeaderDown={onHeaderDown} />;
  return <SplitView node={node} drag={drag} onHeaderDown={onHeaderDown} />;
}

function snapVal(v: number, lo: number, hi: number, mid: number): number {
  const T = 14;
  if (Math.abs(v - lo) < T) return lo;
  if (Math.abs(v - hi) < T) return hi;
  if (Math.abs(v - mid) < T) return mid;
  return v;
}

function FloatWinView({ f }: { f: FloatWin }) {
  const updateFloat = useLayoutStore((s) => s.updateFloat);
  const dockPanel = useLayoutStore((s) => s.dockPanel);
  const closePanel = useLayoutStore((s) => s.closePanel);
  const focusFloat = useLayoutStore((s) => s.focusFloat);
  const locked = useLayoutStore((s) => s.locked);
  const Meta = PANEL_META[f.panel];
  const Icon = Meta.icon;

  const startDrag = (mode: "move" | "resize-x" | "resize-y" | "resize-xy") => (e: React.PointerEvent) => {
    if (locked || f.maximized) return;
    e.preventDefault();
    e.stopPropagation();
    focusFloat(f.panel);
    const host = (e.currentTarget as HTMLElement).closest("[data-dock-workspace]") as HTMLElement | null;
    const wsW = host?.clientWidth ?? 1200;
    const wsH = host?.clientHeight ?? 800;
    const sx = e.clientX, sy = e.clientY;
    const o = { x: f.x, y: f.y, w: f.w, h: f.h };
    const move = (ev: PointerEvent) => {
      const dx = ev.clientX - sx, dy = ev.clientY - sy;
      if (mode === "move") {
        updateFloat(f.panel, {
          x: snapVal(o.x + dx, 0, wsW - o.w, (wsW - o.w) / 2),
          y: snapVal(o.y + dy, 0, wsH - 30, 0)
        });
      } else {
        const patch: Partial<FloatWin> = {};
        if (mode.indexOf("x") >= 0) patch.w = Math.max(280, Math.min(wsW - o.x, o.w + dx));
        if (mode.indexOf("y") >= 0) patch.h = Math.max(160, Math.min(wsH - o.y, o.h + dy));
        updateFloat(f.panel, patch);
      }
    };
    const up = () => {
      window.removeEventListener("pointermove", move);
      window.removeEventListener("pointerup", up);
      window.removeEventListener("pointercancel", up);
    };
    window.addEventListener("pointermove", move);
    window.addEventListener("pointerup", up);
    window.addEventListener("pointercancel", up);
  };

  if (f.minimized) return null;

  return (
    <div
      className={cn("absolute flex flex-col border border-line2 bg-panel shadow-2xl", f.maximized ? "inset-0" : "")}
      style={f.maximized ? { zIndex: 40 } : { left: f.x, top: f.y, width: f.w, height: f.h, zIndex: f.z }}
      onPointerDown={() => focusFloat(f.panel)}
    >
      <div
        className={cn("flex h-[30px] shrink-0 select-none items-center border-b border-line bg-input", !locked && !f.maximized && "cursor-grab active:cursor-grabbing")}
        onPointerDown={(e) => { if (!(e.target as HTMLElement).closest("button")) startDrag("move")(e); }}
        onDoubleClick={() => updateFloat(f.panel, { maximized: !f.maximized })}
      >
        <span className="flex items-center pl-1.5 text-faint"><GripVertical className="h-3.5 w-3.5" /></span>
        <span className="flex items-center gap-1.5 px-1.5 text-[11px] font-bold text-body whitespace-nowrap">
          <Icon className="h-3.5 w-3.5 text-accent" />
          {Meta.title}
          <span className="text-[9px] font-normal text-faint">浮窗</span>
        </span>
        <span className="ml-auto flex items-center gap-0.5 pr-1">
          <IconBtn title="最小化到工作区底部托盘" onClick={() => updateFloat(f.panel, { minimized: true })}>
            <Minus className="h-3.5 w-3.5" />
          </IconBtn>
          <IconBtn title={f.maximized ? "还原浮窗尺寸" : "铺满工作区"} onClick={() => updateFloat(f.panel, { maximized: !f.maximized })}>
            {f.maximized ? <Minimize2 className="h-3.5 w-3.5" /> : <Maximize2 className="h-3.5 w-3.5" />}
          </IconBtn>
          <IconBtn title="停靠回布局（并入页签组）" onClick={() => dockPanel(f.panel)}>
            <ArrowDownToLine className="h-3.5 w-3.5" />
          </IconBtn>
          <IconBtn title="关闭窗口" onClick={() => closePanel(f.panel)}>
            <X className="h-3.5 w-3.5" />
          </IconBtn>
        </span>
      </div>
      <div className="relative flex min-h-0 flex-1 flex-col overflow-hidden">
        <PanelBody panel={f.panel} />
      </div>
      {!f.maximized && !locked ? (
        <>
          <div className="absolute right-0 top-[30px] h-[calc(100%-44px)] w-[8px] cursor-col-resize" onPointerDown={startDrag("resize-x")} />
          <div className="absolute bottom-0 left-0 h-[8px] w-[calc(100%-14px)] cursor-row-resize" onPointerDown={startDrag("resize-y")} />
          <div className="absolute bottom-0 right-0 h-[14px] w-[14px] cursor-nwse-resize" onPointerDown={startDrag("resize-xy")} />
        </>
      ) : null}
    </div>
  );
}

export default function DockWorkspace() {
  const reviewPopup = useStore(s => s.review?.popup);
  const reviewTrade = useStore(s => s.reviewTrade);
  const tree = useLayoutStore((s) => s.tree);
  const floats = useLayoutStore((s) => s.floats);
  const maximizedLeaf = useLayoutStore((s) => s.maximizedLeaf);
  const locked = useLayoutStore((s) => s.locked);
  const movePanel = useLayoutStore((s) => s.movePanel);
  const openPanel = useLayoutStore((s) => s.openPanel);
  const applyPreset = useLayoutStore((s) => s.applyPreset);
  const updateFloat = useLayoutStore((s) => s.updateFloat);

  const [drag, setDrag] = useState<DragState | null>(null);
  const pendingRef = useRef<{ panel: PanelId; leafId: string; sx: number; sy: number } | null>(null);
  const dragRef = useRef<DragState | null>(null);
  dragRef.current = drag;

  const onHeaderDown = useCallback((panel: PanelId, leafId: string, e: React.PointerEvent) => {
    if (useLayoutStore.getState().locked) return;
    if ((e.target as HTMLElement).closest("button")) return;
    pendingRef.current = { panel, leafId, sx: e.clientX, sy: e.clientY };
  }, []);

  useEffect(() => {
    const onMove = (e: PointerEvent) => {
      const p = pendingRef.current;
      if (!p && !dragRef.current) return;
      if (p && !dragRef.current) {
        if (Math.hypot(e.clientX - p.sx, e.clientY - p.sy) < 5) return;
        const d: DragState = { panel: p.panel, x: e.clientX, y: e.clientY, targetLeafId: null, zone: "center" };
        dragRef.current = d;
        setDrag(d);
      }
      const d = dragRef.current;
      if (!d) return;
      const els = document.elementsFromPoint(e.clientX, e.clientY);
      const leafEl = els.map((el) => el.closest("[data-dock-leaf]") as HTMLElement | null).find(Boolean);
      let targetLeafId: string | null = null;
      let zone: DropZone = "center";
      if (leafEl) {
        targetLeafId = leafEl.dataset.dockLeaf ?? null;
        zone = zoneFromPoint(leafEl.getBoundingClientRect(), e.clientX, e.clientY);
      }
      const nd: DragState = { ...d, x: e.clientX, y: e.clientY, targetLeafId, zone };
      dragRef.current = nd;
      setDrag(nd);
    };
    const onUp = () => {
      const d = dragRef.current;
      const p = pendingRef.current;
      pendingRef.current = null;
      dragRef.current = null;
      setDrag(null);
      if (d && p && d.targetLeafId && (d.targetLeafId !== p.leafId || d.zone !== "center")) {
        movePanel(d.panel, d.targetLeafId, d.zone);
      }
    };
    window.addEventListener("pointermove", onMove);
    window.addEventListener("pointerup", onUp);
    window.addEventListener("pointercancel", onUp);
    return () => {
      window.removeEventListener("pointermove", onMove);
      window.removeEventListener("pointerup", onUp);
      window.removeEventListener("pointercancel", onUp);
    };
  }, [movePanel]);

  const maximizedNode = maximizedLeaf ? findLeaf(tree, maximizedLeaf) : null;
  const minimizedFloats = floats.filter((f) => f.minimized);
  const empty = !tree && floats.length === 0;
  const DragIcon = drag ? PANEL_META[drag.panel].icon : Activity;

  return (
    <div data-dock-workspace className="relative h-full min-h-0 min-w-0 overflow-hidden">
      {reviewPopup && (
        <ModalSurface title="台账复盘" onDismiss={() => reviewTrade()} className="w-[1160px] h-[760px]">
          <Suspense fallback={<div className="p-4 text-xs text-muted">正在加载走势图…</div>}>
            <ChartPanel embedded popup />
          </Suspense>
        </ModalSurface>
      )}
      {empty ? (
        <div className="flex h-full flex-col items-center justify-center gap-3 border border-dashed border-line2 bg-panel text-center">
          <div className="text-sm font-semibold text-body">工作区为空 — 所有窗口都已关闭</div>
          <div className="text-[11px] text-faint">从上方工具栏打开任意窗口，或套用一个预设排版</div>
          <div className="flex flex-wrap items-center justify-center gap-1.5">
            {PANEL_IDS.map((id) => (
              <button key={id} type="button" onClick={() => openPanel(id)} className="border border-line2 px-2 py-1 text-[11px] font-semibold text-body hover:bg-panel2 cursor-pointer">
                打开{PANEL_META[id].title}
              </button>
            ))}
            {BUILTIN_PRESETS.map((p) => (
              <button key={p.id} type="button" onClick={() => applyPreset(p)} className="border border-accent px-2 py-1 text-[11px] font-semibold text-accent hover:bg-accent hover:text-black cursor-pointer">
                套用「{p.name}」
              </button>
            ))}
          </div>
        </div>
      ) : maximizedNode ? (
        <LeafView node={maximizedNode} drag={drag} onHeaderDown={onHeaderDown} />
      ) : tree ? (
        <NodeView node={tree} drag={drag} onHeaderDown={onHeaderDown} />
      ) : null}

      {floats.map((f) => (f.minimized ? null : <FloatWinView key={f.panel} f={f} />))}

      {minimizedFloats.length > 0 ? (
        <div className="absolute bottom-2 left-2 z-50 flex max-w-full flex-wrap items-center gap-1 border border-line bg-input px-1.5 py-1">
          <span className="px-1 text-[10px] font-semibold text-faint">已最小化</span>
          {minimizedFloats.map((f) => {
            const M = PANEL_META[f.panel];
            const TI = M.icon;
            return (
              <button
                key={f.panel}
                type="button"
                onClick={() => updateFloat(f.panel, { minimized: false })}
                className="flex items-center gap-1 border border-line2 px-1.5 py-0.5 text-[11px] text-body hover:bg-panel2 cursor-pointer"
              >
                <TI className="h-3 w-3 text-accent" />
                {M.title}
              </button>
            );
          })}
        </div>
      ) : null}

      {drag ? (
        <div
          className="pointer-events-none fixed z-[100] flex -translate-x-1/2 -translate-y-[140%] items-center gap-1.5 border border-accent bg-panel px-2 py-1 text-[11px] font-bold text-body shadow-xl"
          style={{ left: drag.x, top: drag.y }}
        >
          <DragIcon className="h-3.5 w-3.5 text-accent" />
          {PANEL_META[drag.panel].title}
          {drag.targetLeafId ? <span className="text-accent">→ {ZONE_LABEL[drag.zone]}</span> : null}
        </div>
      ) : null}

      {locked ? (
        <div className="pointer-events-none absolute right-2 top-2 z-50 border border-line2 bg-input px-2 py-0.5 text-[10px] font-semibold text-faint">
          布局已锁定
        </div>
      ) : null}
    </div>
  );
}
