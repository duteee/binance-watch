import { create } from "zustand";

/**
 * Dock 布局状态：以「停靠树」为核心的窗口系统（参考 VS Code / TradingView 的 docking 模型），
 * 而非绝对定位的自由画布——自由画布重叠不可控、图表尺寸难维护；停靠树保证任意时刻
 * 每个面板有唯一归属、任意拖拽结果都可由结构合法地表示，代价是停靠区内不允许重叠，
 * 需要重叠/悬浮时该面板切到浮动窗模式（FloatWin）。
 *
 * 持久化：整份布局（树 + 浮窗 + 预设）写入 localStorage(bt-dock-v1)，刷新恢复；
 * 旧版布局的 bt-left-frac / bt-logs-h / bt-chart-h 键不再读取（一次性迁移到大屏预设）。
 */

export type PanelId = "watchlist" | "active" | "chart" | "positions" | "logs";
export type DropZone = "center" | "left" | "right" | "top" | "bottom";
export type WatchlistMode = "compact" | "full";

export interface LeafNode {
  kind: "leaf";
  id: string;
  /** 页签组内的面板（>1 时标题栏渲染页签） */
  tabs: PanelId[];
  active: PanelId;
}

export interface SplitNode {
  kind: "split";
  id: string;
  /** row=左右分栏，col=上下分栏；sizes 与 children 一一对应（占比，和为 1） */
  dir: "row" | "col";
  sizes: number[];
  children: DockNode[];
}

export type DockNode = LeafNode | SplitNode;

export interface FloatWin {
  panel: PanelId;
  x: number;
  y: number;
  w: number;
  h: number;
  z: number;
  minimized: boolean;
  maximized: boolean;
}

export interface LayoutSnapshot {
  name: string;
  tree: DockNode | null;
  floats: FloatWin[];
  watchlistMode: WatchlistMode;
  maximizedLeaf: string | null;
}

export interface PresetDef extends LayoutSnapshot {
  id: string;
  desc: string;
}

const uid = () => "n" + Math.random().toString(36).slice(2, 9);
export const leaf = (tabs: PanelId[], id?: string): LeafNode => ({
  kind: "leaf",
  id: id ?? uid(),
  tabs: [...tabs],
  active: tabs[0]
});
export const split = (dir: "row" | "col", sizes: number[], children: DockNode[], id?: string): SplitNode => ({
  kind: "split",
  id: id ?? uid(),
  dir,
  sizes: [...sizes],
  children: [...children]
});

const WB = "watchlist";
const AC = "active";
const CH = "chart";
const PO = "positions";
const LO = "logs";

/** 内置预设（叶 id 用固定串便于定位/测试） */
export const BUILTIN_PRESETS: PresetDef[] = [
  {
    id: "bigscreen",
    name: "大屏走势",
    desc: "左侧活跃目标池 + 紧凑币种条，主图占满中央，持仓/复盘留痕在右下",
    watchlistMode: "compact",
    maximizedLeaf: null,
    floats: [],
    tree: split("row", [0.19, 0.81], [
      split("col", [0.44, 0.56], [leaf([AC], "p-big-active"), leaf([WB], "p-big-watch")], "p-big-left"),
      split("col", [0.64, 0.36], [
        leaf([CH], "p-big-chart"),
        split("row", [0.46, 0.54], [leaf([PO], "p-big-pos"), leaf([LO], "p-big-logs")], "p-big-bottomrow")
      ], "p-big-main")
    ], "p-big-root")
  },
  {
    id: "classic",
    name: "经典终端",
    desc: "全字段雷达表与活跃目标池在左，右列图表+持仓，底部复盘留痕",
    watchlistMode: "full",
    maximizedLeaf: null,
    floats: [],
    tree: split("col", [0.72, 0.28], [
      split("row", [0.6, 0.4], [
        split("col", [0.38, 0.62], [leaf([AC], "p-cls-active"), leaf([WB], "p-cls-watch")], "p-cls-left"),
        split("col", [0.55, 0.45], [leaf([CH], "p-cls-chart"), leaf([PO], "p-cls-pos")], "p-cls-right")
      ], "p-cls-top"),
      leaf([LO], "p-cls-logs")
    ], "p-cls-root")
  },
  {
    id: "focus",
    name: "纯图表",
    desc: "只留走势图全屏看回测，其余窗口全部关闭（面板可随时从工具栏唤回）",
    watchlistMode: "compact",
    maximizedLeaf: null,
    floats: [],
    tree: leaf([CH], "p-foc-chart")
  },
  {
    id: "trading",
    name: "异动盯盘",
    desc: "活跃目标池独立左栏 + 图表在上、持仓与复盘留痕在下并排",
    watchlistMode: "compact",
    maximizedLeaf: null,
    floats: [],
    tree: split("row", [0.22, 0.78], [
      split("col", [0.6, 0.4], [leaf([AC], "p-trd-active"), leaf([WB], "p-trd-watch")], "p-trd-left"),
      split("col", [0.62, 0.38], [
        leaf([CH], "p-trd-chart"),
        split("row", [0.46, 0.54], [leaf([PO], "p-trd-pos"), leaf([LO], "p-trd-logs")], "p-trd-bottom")
      ], "p-trd-main")
    ], "p-trd-root")
  }
];

// ---------- 树操作（纯函数） ----------

export function collectPanels(node: DockNode | null): PanelId[] {
  if (!node) return [];
  if (node.kind === "leaf") return [...node.tabs];
  return node.children.flatMap(collectPanels);
}

export function findLeaf(node: DockNode | null, leafId: string): LeafNode | null {
  if (!node) return null;
  if (node.kind === "leaf") return node.id === leafId ? node : null;
  for (const c of node.children) {
    const f = findLeaf(c, leafId);
    if (f) return f;
  }
  return null;
}

export function findLeafByPanel(node: DockNode | null, panel: PanelId): LeafNode | null {
  if (!node) return null;
  if (node.kind === "leaf") return node.tabs.includes(panel) ? node : null;
  for (const c of node.children) {
    const f = findLeafByPanel(c, panel);
    if (f) return f;
  }
  return null;
}

function renorm(sizes: number[]): number[] {
  const sum = sizes.reduce((a, b) => a + b, 0);
  if (sum <= 0) return sizes.map(() => 1 / sizes.length);
  return sizes.map((s) => s / sum);
}

/** 归一化：去掉空叶/单子分栏、拍平同向嵌套分栏、占比重归一到 1。 */
export function normalize(node: DockNode | null): DockNode | null {
  if (!node) return null;
  if (node.kind === "leaf") {
    if (node.tabs.length === 0) return null;
    const active = node.tabs.includes(node.active) ? node.active : node.tabs[0];
    return { ...node, tabs: [...node.tabs], active };
  }
  const kids: { node: DockNode; size: number }[] = [];
  node.children.forEach((c, i) => {
    const n = normalize(c);
    if (!n) return;
    const sz = node.sizes[i] ?? 1;
    if (n.kind === "split" && n.dir === node.dir) {
      n.children.forEach((nc, j) => kids.push({ node: nc, size: sz * (n.sizes[j] ?? 0) }));
    } else {
      kids.push({ node: n, size: sz });
    }
  });
  if (kids.length === 0) return null;
  if (kids.length === 1) return kids[0].node;
  return {
    kind: "split",
    id: node.id,
    dir: node.dir,
    children: kids.map((k) => k.node),
    sizes: renorm(kids.map((k) => k.size))
  };
}

function clone(node: DockNode | null): DockNode | null {
  return node ? (JSON.parse(JSON.stringify(node)) as DockNode) : null;
}

const cloneAny = <T,>(v: T): T => JSON.parse(JSON.stringify(v)) as T;

/** 从树中摘除某面板（页签摘除；叶清空则移除该叶，分栏由 normalize 收敛）。 */
export function removePanel(node: DockNode | null, panel: PanelId): DockNode | null {
  if (!node) return null;
  if (node.kind === "leaf") {
    if (!node.tabs.includes(panel)) return clone(node);
    const tabs = node.tabs.filter((t) => t !== panel);
    if (tabs.length === 0) return null;
    return { ...node, tabs, active: tabs.includes(node.active) ? node.active : tabs[0] };
  }
  const children: DockNode[] = [];
  const sizes: number[] = [];
  node.children.forEach((c, i) => {
    const r = removePanel(c, panel);
    if (r) {
      children.push(r);
      sizes.push(node.sizes[i] ?? 1);
    }
  });
  if (children.length === 0) return null;
  if (children.length === 1) return children[0];
  return normalize({ kind: "split", id: node.id, dir: node.dir, children, sizes: renorm(sizes) });
}

/** 把面板插入目标叶：center=并入页签，edge=把该叶裹进新分栏（可吸附左/右/上/下）。 */
export function insertPanel(node: DockNode | null, targetLeafId: string, zone: DropZone, panel: PanelId): DockNode | null {
  const root = clone(node);
  if (!root) return leaf([panel]);
  const replace = (n: DockNode): DockNode => {
    if (n.kind === "leaf") {
      if (n.id !== targetLeafId) return n;
      if (zone === "center") {
        const tabs = n.tabs.includes(panel) ? [...n.tabs] : [...n.tabs, panel];
        return { ...n, tabs, active: panel };
      }
      const fresh = leaf([panel]);
      const isRow = zone === "left" || zone === "right";
      const first = zone === "left" || zone === "top";
      return split(isRow ? "row" : "col", first ? [0.3, 0.7] : [0.7, 0.3], first ? [fresh, n] : [n, fresh]);
    }
    return { ...n, children: n.children.map(replace) };
  };
  return normalize(replace(root));
}

function resizeInPlace(node: DockNode, splitId: string, sizes: number[]): boolean {
  if (node.kind === "split" && node.id === splitId) {
    node.sizes = renorm([...sizes]);
    return true;
  }
  if (node.kind === "split") return node.children.some((c) => resizeInPlace(c, splitId, sizes));
  return false;
}

// ---------- Store ----------

interface LayoutState {
  tree: DockNode | null;
  floats: FloatWin[];
  maximizedLeaf: string | null;
  locked: boolean;
  watchlistMode: WatchlistMode;
  activePresetId: string | null;
  customPresets: LayoutSnapshot[];
  __z: number;
  isOpen: (p: PanelId) => boolean;
  applyPreset: (p: PresetDef) => void;
  applyCustom: (name: string) => void;
  saveCustom: (name: string) => void;
  deleteCustom: (name: string) => void;
  resetToBuiltin: () => void;
  closePanel: (p: PanelId) => void;
  openPanel: (p: PanelId) => void;
  togglePanel: (p: PanelId) => void;
  movePanel: (p: PanelId, targetLeafId: string, zone: DropZone) => void;
  setActiveTab: (leafId: string, p: PanelId) => void;
  resizeSplit: (splitId: string, sizes: number[]) => void;
  setMaximizedLeaf: (id: string | null) => void;
  setLocked: (v: boolean) => void;
  setWatchlistMode: (m: WatchlistMode) => void;
  floatPanel: (p: PanelId) => void;
  dockPanel: (p: PanelId, targetLeafId?: string, zone?: DropZone) => void;
  updateFloat: (p: PanelId, patch: Partial<FloatWin>) => void;
  focusFloat: (p: PanelId) => void;
}

const LS_KEY = "bt-dock-v2";

function validTree(t: unknown): t is DockNode {
  if (!t || typeof t !== "object") return false;
  const n = t as DockNode;
  if (n.kind === "leaf") return Array.isArray(n.tabs) && n.tabs.length > 0;
  if (n.kind === "split") return Array.isArray(n.children) && n.children.length > 0 && n.children.every(validTree);
  return false;
}

/** 去重节点 id：持久化布局被异常操作写坏时（同 id 出现多次），给重复节点改名防 React key 冲突。 */
function dedupeIds(node: DockNode | null): DockNode | null {
  if (!node) return null;
  const seen = new Map<string, number>();
  const walk = (n: DockNode): DockNode => {
    const c = seen.get(n.id) ?? 0;
    seen.set(n.id, c + 1);
    const renamed: DockNode = c > 0 ? { ...n, id: n.id + "-dup" + c } : n;
    return renamed.kind === "split" ? { ...renamed, children: renamed.children.map(walk) } : renamed;
  };
  return walk(node);
}

function sanitizeLoaded(raw: unknown): Partial<LayoutState> | null {
  try {
    const o = raw as Partial<LayoutState>;
    if (!o || !("tree" in o)) return null;
    const tree = o.tree && validTree(o.tree) ? dedupeIds(normalize(o.tree)) : null;
    const floats = Array.isArray(o.floats) ? o.floats.filter((f) => f && typeof f.panel === "string") : [];
    // 面板唯一性：同一面板只能出现一次（树优先，浮窗里重复的丢弃）
    const seen = new Set(collectPanels(tree));
    const cleanFloats = (floats as FloatWin[]).filter((f) => !seen.has(f.panel) && (seen.add(f.panel), true));
    const customs = Array.isArray(o.customPresets) ? (o.customPresets as LayoutSnapshot[]).filter((c) => c && typeof c.name === "string" && (c.tree === null || validTree(c.tree))) : [];
    return {
      tree,
      floats: cleanFloats,
      maximizedLeaf: typeof o.maximizedLeaf === "string" ? o.maximizedLeaf : null,
      locked: !!o.locked,
      watchlistMode: o.watchlistMode === "full" ? "full" : "compact",
      activePresetId: typeof o.activePresetId === "string" ? o.activePresetId : null,
      customPresets: customs,
      __z: typeof o.__z === "number" ? o.__z : 10
    };
  } catch {
    return null;
  }
}

function loadInitial(): Partial<LayoutState> {
  try {
    const raw = localStorage.getItem(LS_KEY);
    if (raw) {
      const s = sanitizeLoaded(JSON.parse(raw));
      if (s) return s;
    }
  } catch { /* ignore */ }
  const p = BUILTIN_PRESETS[0];
  return { tree: clone(p.tree), floats: [], watchlistMode: p.watchlistMode, activePresetId: p.id };
}

export const useLayoutStore = create<LayoutState>((set, get) => {
  const init = loadInitial();
  return {
    tree: init.tree ?? clone(BUILTIN_PRESETS[0].tree),
    floats: init.floats ?? [],
    maximizedLeaf: init.maximizedLeaf ?? null,
    locked: init.locked ?? false,
    watchlistMode: init.watchlistMode ?? "compact",
    activePresetId: init.activePresetId ?? "bigscreen",
    customPresets: init.customPresets ?? [],
    __z: init.__z ?? 10,
    isOpen: (p) => {
      const s = get();
      return collectPanels(s.tree).includes(p) || s.floats.some((f) => f.panel === p);
    },
    applyPreset: (p) => set({
      tree: clone(p.tree), floats: cloneAny(p.floats), maximizedLeaf: p.maximizedLeaf,
      watchlistMode: p.watchlistMode, activePresetId: p.id
    }),
    applyCustom: (name) => {
      const c = get().customPresets.find((x) => x.name === name);
      if (!c) return;
      set({ tree: clone(c.tree), floats: cloneAny(c.floats), maximizedLeaf: c.maximizedLeaf, watchlistMode: c.watchlistMode, activePresetId: "custom:" + name });
    },
    saveCustom: (name) => {
      const s = get();
      const snap: LayoutSnapshot = { name, tree: clone(s.tree), floats: cloneAny(s.floats), watchlistMode: s.watchlistMode, maximizedLeaf: s.maximizedLeaf };
      set({ customPresets: [...s.customPresets.filter((c) => c.name !== name), snap], activePresetId: "custom:" + name });
    },
    deleteCustom: (name) => set((s) => ({ customPresets: s.customPresets.filter((c) => c.name !== name) })),
    resetToBuiltin: () => get().applyPreset(BUILTIN_PRESETS[0]),
    closePanel: (p) => set((s) => ({
      tree: removePanel(s.tree, p),
      floats: s.floats.filter((f) => f.panel !== p),
      maximizedLeaf: s.maximizedLeaf && findLeaf(removePanel(s.tree, p), s.maximizedLeaf) ? s.maximizedLeaf : null,
      activePresetId: null
    })),
    openPanel: (p) => {
      const s = get();
      if (s.isOpen(p)) return;
      // 并入首个叶的页签组；布局为空则新建单叶
      const first = s.tree && s.tree.kind === "leaf" ? s.tree.id : s.tree ? (findLeafByPanel(s.tree, collectPanels(s.tree)[0])?.id ?? null) : null;
      const tree = first ? insertPanel(s.tree, first, "center", p) : leaf([p]);
      set({ tree, activePresetId: null });
    },
    togglePanel: (p) => (get().isOpen(p) ? get().closePanel(p) : get().openPanel(p)),
    movePanel: (p, targetLeafId, zone) => {
      const s = get();
      const srcLeaf = findLeafByPanel(s.tree, p);
      if (!srcLeaf) return; // 浮窗面板走 dockPanel
      if (srcLeaf.id === targetLeafId && zone === "center") return;
      set((st) => ({
        tree: insertPanel(removePanel(st.tree, p), targetLeafId, zone, p),
        activePresetId: null
      }));
    },
    setActiveTab: (leafId, p) =>
      set((s) => {
        const t = clone(s.tree);
        const lf = findLeaf(t, leafId);
        if (lf && lf.tabs.includes(p)) lf.active = p;
        return { tree: t };
      }),
    resizeSplit: (splitId, sizes) =>
      set((s) => {
        const t = clone(s.tree);
        if (t) resizeInPlace(t, splitId, sizes);
        return { tree: t, activePresetId: null };
      }),
    setMaximizedLeaf: (id) => set({ maximizedLeaf: id }),
    setLocked: (v) => set({ locked: v }),
    setWatchlistMode: (m) => set({ watchlistMode: m, activePresetId: null }),
    floatPanel: (p) => {
      const s = get();
      if (s.floats.some((f) => f.panel === p)) return;
      const z = s.__z + 1;
      set({
        tree: removePanel(s.tree, p),
        floats: [...s.floats, { panel: p, x: 120 + (s.floats.length * 36) % 240, y: 64 + (s.floats.length * 28) % 160, w: p === "chart" ? 880 : 520, h: p === "chart" ? 520 : 340, z, minimized: false, maximized: false }],
        __z: z,
        activePresetId: null
      });
    },
    dockPanel: (p, targetLeafId, zone = "center") => {
      const s = get();
      const floats = s.floats.filter((f) => f.panel !== p);
      let tree = s.tree;
      if (targetLeafId && findLeaf(tree, targetLeafId)) {
        tree = insertPanel(tree, targetLeafId, zone, p);
      } else {
        const firstId = tree ? findLeafByPanel(tree, collectPanels(tree)[0])?.id : null;
        tree = firstId ? insertPanel(tree, firstId, "center", p) : leaf([p]);
      }
      set({ tree, floats, activePresetId: null });
    },
    updateFloat: (p, patch) => set((s) => ({ floats: s.floats.map((f) => (f.panel === p ? { ...f, ...patch } : f)), activePresetId: null })),
    focusFloat: (p) =>
      set((s) => {
        const z = s.__z + 1;
        return { floats: s.floats.map((f) => (f.panel === p ? { ...f, z } : f)), __z: z };
      })
  };
});

// 布局变更即落盘（整份状态很小，直接同步写）。
useLayoutStore.subscribe((s) => {
  try {
    localStorage.setItem(LS_KEY, JSON.stringify({
      tree: s.tree, floats: s.floats, maximizedLeaf: s.maximizedLeaf, locked: s.locked,
      watchlistMode: s.watchlistMode, activePresetId: s.activePresetId,
      customPresets: s.customPresets, __z: s.__z
    }));
  } catch { /* ignore */ }
});
