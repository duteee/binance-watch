import { create } from "zustand";
import type { LogEntry } from "./types";

/**
 * 全局系统日志缓冲（前后端统一）：后端条目由 WS "log" 事件实时推送 + 打开抽屉时
 * REST /api/logs 回填；前端条目由 lib/logger.ts 捕获（window 错误、console.warn/error、显式调用）。
 * 只保留最近 CAP 条（环形），抽屉暂停滚动时这里仍继续流入，恢复后从最新继续看。
 */
const CAP = 800;

interface LogState {
  entries: LogEntry[];
  /** 后端条目入店（按 seq 去重，回填与 WS 实时可能重叠） */
  addBackend: (e: LogEntry) => void;
  /** 前端条目入店（id 由 logger 生成） */
  add: (e: LogEntry) => void;
  /** 打开抽屉时以 REST 快照回填后端条目，前端条目保留，整体按时间排序 */
  hydrateBackend: (list: LogEntry[]) => void;
  /** 清空本地缓冲（后端环形缓冲不受影响，重新打开抽屉会重新回填） */
  clear: () => void;
}

const seen = new Set<string>();

function trim(entries: LogEntry[]): LogEntry[] {
  if (entries.length <= CAP) return entries;
  const kept = entries.slice(entries.length - CAP);
  const keptIds = new Set(kept.map((e) => e.id ?? ""));
  for (const id of [...seen]) {
    if (!keptIds.has(id)) seen.delete(id);
  }
  return kept;
}

// 后端 seq 在进程重启后从 1 重计，key 必须带 ts 才能跨重启区分同名序号（同序号不同时刻=两条）
export const backendKeyOf = (e: LogEntry): string => "b" + e.seq + "-" + e.ts;

export const keyOf = (e: LogEntry): string =>
  e.id ?? (e.seq !== undefined ? backendKeyOf(e) : e.ts + "|" + e.source + "|" + e.msg);

export const useLogStore = create<LogState>((set, get) => ({
  entries: [],
  addBackend: (e) => {
    const entry: LogEntry = { ...e, id: backendKeyOf(e), origin: "backend" };
    get().add(entry);
  },
  add: (e) => {
    const id = keyOf(e);
    if (seen.has(id)) return;
    seen.add(id);
    set((s) => ({ entries: trim([...s.entries, { ...e, id }]) }));
  },
  hydrateBackend: (list) => {
    // A delayed REST response must preserve WS events received in the meantime.
    const merged = [...get().entries];
    for (const raw of list) {
      const e: LogEntry = { ...raw, id: backendKeyOf(raw), origin: "backend" };
      const eid = e.id ?? "";
      if (eid && !seen.has(eid)) {
        seen.add(eid);
        merged.push(e);
      }
    }
    merged.sort((a, b) => (a.ts < b.ts ? -1 : a.ts > b.ts ? 1 : 0));
    set({ entries: trim(merged) });
  },
  clear: () => {
    seen.clear();
    set({ entries: [] });
  }
}));
